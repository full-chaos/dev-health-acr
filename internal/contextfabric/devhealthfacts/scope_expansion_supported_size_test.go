package devhealthfacts_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/proto"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/devhealthfacts"
	"github.com/full-chaos/dev-health-acr/internal/contextpacket"
	contractsv1 "github.com/full-chaos/dev-health-acr/internal/contracts/v1"
)

const sizeGuardStatementMarker = "SELECT count() FROM (SELECT DISTINCT work_item_id FROM "

// sizeGuardClient answers the supported-size guard with requested and fails
// the as-of repositories statement with failRepositories; every other
// statement gets no rows.
type sizeGuardClient struct {
	requested        uint64
	failRepositories error
	// failWhileReading fails the repositories statement while its rows are
	// read, as the server does on a read budget, instead of when it is sent.
	failWhileReading bool
	mu               sync.Mutex
	statements       []string
}

// failingRows has no row and fails its iteration with err.
type failingRows struct {
	fakeScanner
	err error
}

func (r *failingRows) Err() error { return r.err }

func (c *sizeGuardClient) Query(_ context.Context, statement string, _ []contextpacket.ClickHouseBinding) (contextpacket.ClickHouseRowScanner, error) {
	c.mu.Lock()
	c.statements = append(c.statements, statement)
	c.mu.Unlock()
	switch {
	case strings.Contains(statement, sizeGuardStatementMarker):
		return &fakeScanner{rows: [][]any{{c.requested}}}, nil
	case c.failRepositories != nil && strings.Contains(statement, "max(a.via_history) AS via_history"):
		if c.failWhileReading {
			return &failingRows{err: c.failRepositories}, nil
		}
		return nil, c.failRepositories
	}
	return &fakeScanner{}, nil
}

func asOfRepositoriesRequest(t *testing.T) contextfabric.FactScopeExpansionRequest {
	t.Helper()
	asOf := time.Date(2025, 3, 1, 0, 0, 0, 0, time.UTC)
	return contextfabric.FactScopeExpansionRequest{
		Principal:       orgWidePrincipal(),
		RequirementKind: contextfabric.FactMetrics,
		Origins:         []contextfabric.SubjectRef{chaos5405ProjectOrigin(t)},
		Policy:          contextfabric.FactScopePolicyProjectWorkItemRepository,
		TargetKind:      contextfabric.SubjectRepository,
		TimeContext:     contextfabric.TimeContext{Axis: contractsv1.ContextFabricTemporalValidTime, AsOf: &asOf},
		Limit:           10,
	}
}

func captureDefaultLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return &logs
}

func TestAsOfScopeExpansionAboveTheSupportedSizeIsRefusedBeforeItsStatements(t *testing.T) {
	bound := uint64(devhealthfacts.AsOfScopeSupportedRequestedWorkItemsForTest)
	for _, cell := range []struct {
		name      string
		requested uint64
		refused   bool
	}{
		{"one above the bound", bound + 1, true},
		{"at the bound", bound, false},
	} {
		t.Run(cell.name, func(t *testing.T) {
			logs := captureDefaultLog(t)
			client := &sizeGuardClient{requested: cell.requested}
			_, err := devhealthfacts.NewScopeExpander(client).ExpandFactScope(context.Background(), asOfRepositoriesRequest(t))
			if len(client.statements) == 0 || !strings.Contains(client.statements[0], sizeGuardStatementMarker) {
				t.Fatalf("the first statement is not the supported-size guard: %q", client.statements)
			}
			if !strings.HasSuffix(client.statements[0], " LIMIT "+strconv.FormatUint(bound+1, 10)+")") {
				t.Errorf("the guard reads more than one id past the bound: %q", client.statements[0])
			}
			if !cell.refused {
				if err != nil {
					t.Fatalf("ExpandFactScope at the bound: %v", err)
				}
				if len(client.statements) < 2 {
					t.Fatalf("the expansion at the bound sent no statement after the guard")
				}
				if strings.Contains(logs.String(), devhealthfacts.ScopeExpansionSizeRefusedMessage) {
					t.Errorf("a refusal was logged at the bound:\n%s", logs.String())
				}
				return
			}
			if !errors.Is(err, contextfabric.ErrFactScopeReadLimitExceeded) || !errors.Is(err, devhealthfacts.ErrScopeExpansionAboveSupportedSize) {
				t.Fatalf("error = %v, want the supported-size refusal", err)
			}
			if len(client.statements) != 1 {
				t.Errorf("%d statements sent, want only the guard", len(client.statements))
			}
			line := logs.String()
			for _, want := range []string{
				devhealthfacts.ScopeExpansionSizeRefusedMessage,
				"reader=" + devhealthfacts.AsOfScopeRepositoriesReaderForTest,
				"requested_work_items=" + strconv.FormatUint(bound+1, 10),
				"supported_work_items=" + strconv.FormatUint(bound, 10),
			} {
				if !strings.Contains(line, want) {
					t.Errorf("refusal log lacks %q:\n%s", want, line)
				}
			}
		})
	}
}

func TestAsOfScopeStatementOverItsReadBudgetIsNamedAndClassified(t *testing.T) {
	for _, whileReading := range []bool{false, true} {
		t.Run("while reading rows "+strconv.FormatBool(whileReading), func(t *testing.T) {
			logs := captureDefaultLog(t)
			tooManyBytes := &proto.Exception{Code: 307, Name: "TOO_MANY_BYTES", Message: "Limit for rows or bytes to read exceeded"}
			client := &sizeGuardClient{requested: 1, failRepositories: tooManyBytes, failWhileReading: whileReading}
			_, err := devhealthfacts.NewScopeExpander(client).ExpandFactScope(context.Background(), asOfRepositoriesRequest(t))
			if !errors.Is(err, contextfabric.ErrFactScopeReadLimitExceeded) || !errors.Is(err, tooManyBytes) {
				t.Fatalf("error = %v, want the read-limit outcome carrying the exception", err)
			}
			if errors.Is(err, devhealthfacts.ErrScopeExpansionAboveSupportedSize) {
				t.Fatalf("a budget exception is reported as the supported-size refusal: %v", err)
			}
			line := logs.String()
			for _, want := range []string{
				devhealthfacts.ReadBudgetExceededMessage,
				"reason=" + devhealthfacts.ReadBudgetExceededReason,
				"reader=" + devhealthfacts.AsOfScopeRepositoriesReaderForTest,
				"clickhouse_code=307",
			} {
				if !strings.Contains(line, want) {
					t.Errorf("budget log lacks %q:\n%s", want, line)
				}
			}
			if strings.Contains(line, chaos5405OrgID) {
				t.Errorf("budget log carries the organization id:\n%s", line)
			}
		})
	}
}
