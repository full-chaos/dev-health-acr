package devhealthfacts_test

import (
	"errors"
	"testing"
	"time"

	"github.com/full-chaos/dev-health-acr/internal/config"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
)

// asOfExpansionStatements names every statement the as-of project
// repositories expansion sends, by a fragment only it carries and a table it
// reads.
var asOfExpansionStatements = []struct{ label, table, fragment string }{
	{"repositories", "work_graph_issue_pr", "max(a.via_history) AS via_history"},
	{"unlinked", "work_graph_issue_pr", "SELECT uniqExact(a.work_item_id)"},
	{"touch", "project_membership_transitions", "AS malformed_touches"},
	{"drop", "work_graph_issue_pr", "AS ever_matched"},
}

func (h *readOnceHarness) asOfRequest(t *testing.T) contextfabric.FactScopeExpansionRequest {
	t.Helper()
	for _, tc := range h.fixture.cases() {
		if tc.name == "project repositories as of" {
			return tc.request
		}
	}
	t.Fatal("no project repositories as of case")
	return contextfabric.FactScopeExpansionRequest{}
}

// TestScopeExpansionRefusesRequestedWorkItemsAboveTheSupportedSizeOnRealClickHouse
// requests the as-of project repositories expansion over 50,000 requested work
// items, a size that breaks the runtime's max_bytes_to_read. The expansion
// must refuse with the read-limit outcome before it sends any of its
// statements.
func TestScopeExpansionRefusesRequestedWorkItemsAboveTheSupportedSizeOnRealClickHouse(t *testing.T) {
	h := newReadOnceHarness(t, "beaaa2a6-0e55-4168-ab76-f4c521b844a5")
	fillScopeOrganization(t, h.ctx, h.direct, h.fixture, "large", 200_000)
	h.seedRequestedWorkItems(t, time.Now().UTC().Add(-7*24*time.Hour), 0, 50_000)
	mergeScopeTables(t, h.ctx, h.direct)
	h.recorder.reset()
	_, err := h.expander.ExpandFactScope(h.ctx, h.asOfRequest(t))
	if !errors.Is(err, contextfabric.ErrFactScopeReadLimitExceeded) {
		t.Fatalf("ExpandFactScope error = %v (%s), want the supported-size refusal (ErrFactScopeReadLimitExceeded)", err, readFailureCause(err))
	}
	for _, statement := range asOfExpansionStatements {
		if _, sent := h.recorder.find(statement.fragment); sent {
			t.Errorf("the %s statement was sent above the supported size", statement.label)
		}
	}
}

// TestDiagAsOfExpansionStatementCostsBySizeOnRealClickHouse prints the read
// bytes and peak memory of every as-of expansion statement at growing
// requested sizes. Diagnostic only: it fails so CI prints its lines.
func TestDiagAsOfExpansionStatementCostsBySizeOnRealClickHouse(t *testing.T) {
	h := newReadOnceHarness(t, "5f0e3c1d-7a2b-4c9e-8d61-0b3a9e7c2f45")
	since := time.Now().UTC().Add(-7 * 24 * time.Hour)
	fillScopeOrganization(t, h.ctx, h.direct, h.fixture, "large", 200_000)
	request := h.asOfRequest(t)
	var seeded uint64
	for _, size := range []uint64{20_000, 25_000, 30_000, 35_000, 40_000, 50_000} {
		h.seedRequestedWorkItems(t, since, seeded, size-seeded)
		seeded = size
		mergeScopeTables(t, h.ctx, h.direct)
		h.recorder.reset()
		mark := serverNowMicros(t, h.ctx, h.direct)
		_, err := h.expander.ExpandFactScope(h.ctx, request)
		t.Logf("DIAG %d requested: served error=%v", size, err)
		for _, statement := range asOfExpansionStatements {
			if _, sent := h.recorder.find(statement.fragment); !sent {
				t.Logf("DIAG %d requested, %s: not sent", size, statement.label)
				continue
			}
			s := h.statsOf(t, statement.table, statement.fragment, mark)
			t.Logf("DIAG %d requested, %s: read_bytes=%d (max_bytes_to_read %d) memory=%d read_rows=%d duration_ms=%d",
				size, statement.label, s.readBytes, config.DefaultClickHouseMaxBytesToRead, s.memory, s.readRows, s.durationMs)
		}
	}
	t.Errorf("diagnostic only")
}
