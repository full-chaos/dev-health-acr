package devhealthfacts

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	clickhousedriver "github.com/ClickHouse/clickhouse-go/v2"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
)

func TestReadFailureCarriesTheClickHouseCodeAndNotTheText(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	cause := fmt.Errorf("read: %w", &clickhousedriver.Exception{Code: 241, Message: "memory limit exceeded: would use 267.49 MiB"})
	var failure *contextfabric.FactReadFailure
	if !errors.As(readFailure("query team owned repositories", cause), &failure) {
		t.Fatal("readFailure must return a FactReadFailure")
	}
	if failure.SourceCode != 241 {
		t.Fatalf("SourceCode = %d, want 241", failure.SourceCode)
	}
	line := logs.String()
	if !strings.Contains(line, `"clickhouse_code":241`) {
		t.Fatalf("read_failed line lacks clickhouse_code: %s", line)
	}
	if strings.Contains(line, "267.49") || strings.Contains(line, "memory limit") {
		t.Fatalf("read_failed line carries the exception text: %s", line)
	}

	logs.Reset()
	if !errors.As(readFailure("query team owned repositories", errors.New("dial failed")), &failure) || failure.SourceCode != 0 {
		t.Fatalf("a failure without a ClickHouse exception must carry SourceCode 0, got %+v", failure)
	}
	if strings.Contains(logs.String(), "clickhouse_code") {
		t.Fatalf("a failure without a ClickHouse exception must not log clickhouse_code: %s", logs.String())
	}
}

// The fixed-scope marker and the budget (or the ClickHouse code) that decides
// the served sentence must sit on one chain of a joined error: a marker on
// another branch says nothing about the statement that was stopped.
func TestFixedScopeFollowsTheChainOfTheBudgetStopInAJoinedError(t *testing.T) {
	budget := func() error { return &BudgetExceededError{Code: 307, CapBytes: 1, Cause: errors.New("stopped")} }
	exception := func() error {
		return fmt.Errorf("read: %w", &clickhousedriver.Exception{Code: 307, Message: "too many bytes"})
	}
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"marker on another branch than the budget", errors.Join(fixedScopeRead(errors.New("other")), budget()), false},
		{"marker on the budget's own chain", errors.Join(errors.New("other"), fixedScopeRead(budget())), true},
		{"marker below the budget", errors.Join(errors.New("other"), &BudgetExceededError{Code: 307, Cause: fixedScopeRead(errors.New("stopped"))}), true},
		{"marker on another branch than the code", errors.Join(fixedScopeRead(errors.New("other")), exception()), false},
		{"marker on the code's own chain", errors.Join(errors.New("other"), fixedScopeRead(exception())), true},
		{"control plain marker", fixedScopeRead(budget()), true},
		{"control no marker", budget(), false},
	} {
		var failure *contextfabric.FactReadFailure
		if !errors.As(readFailure("query team blockers", tc.err), &failure) {
			t.Fatalf("%s: readFailure must return a FactReadFailure", tc.name)
		}
		if failure.FixedScope != tc.want {
			t.Errorf("%s: FixedScope = %v, want %v", tc.name, failure.FixedScope, tc.want)
		}
	}
}
