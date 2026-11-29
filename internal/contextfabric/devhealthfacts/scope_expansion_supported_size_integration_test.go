package devhealthfacts_test

import (
	"errors"
	"testing"
	"time"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/devhealthfacts"
)

// asOfExpansionStatements names every statement the as-of project
// repositories expansion sends, by a fragment only it carries and a table it
// reads.
// devhealthschema:not-a-production-replica: these names select query_log rows of the sent statements; they declare no table.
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
// items, a size that breaks the runtime's max_bytes_to_read (measured on hosted
// CI: code 307 on the repositories statement). The expansion must refuse with
// the read-limit outcome before it sends any of its statements, and the guard
// itself must read little.
func TestScopeExpansionRefusesRequestedWorkItemsAboveTheSupportedSizeOnRealClickHouse(t *testing.T) {
	h := newReadOnceHarness(t, "beaaa2a6-0e55-4168-ab76-f4c521b844a5")
	fillScopeOrganization(t, h.ctx, h.direct, h.fixture, "large", 200_000)
	h.seedRequestedWorkItems(t, time.Now().UTC().Add(-7*24*time.Hour), 0, 50_000)
	mergeScopeTables(t, h.ctx, h.direct)
	h.recorder.reset()
	mark := serverNowMicros(t, h.ctx, h.direct)
	_, err := h.expander.ExpandFactScope(h.ctx, h.asOfRequest(t))
	if !errors.Is(err, contextfabric.ErrFactScopeReadLimitExceeded) || !errors.Is(err, devhealthfacts.ErrScopeExpansionAboveSupportedSize) {
		t.Fatalf("ExpandFactScope error = %v (%s), want the supported-size refusal (ErrFactScopeReadLimitExceeded)", err, readFailureCause(err))
	}
	// devhealthschema:not-a-production-replica: this name selects the guard's query_log row; it declares no table.
	guard := h.statsOf(t, "work_items", sizeGuardStatementMarker, mark)
	t.Logf("GUARD 50000 requested: read_bytes=%d memory=%d read_rows=%d (ceiling %d)", guard.readBytes, guard.memory, guard.readRows, asOfSizeGuardReadCeiling)
	if guard.readBytes == 0 || guard.readBytes > asOfSizeGuardReadCeiling {
		t.Errorf("the guard read %d bytes, want above zero and at most %d", guard.readBytes, asOfSizeGuardReadCeiling)
	}
	for _, statement := range asOfExpansionStatements {
		if _, sent := h.recorder.find(statement.fragment); sent {
			t.Errorf("the %s statement was sent above the supported size", statement.label)
		}
	}
}

// asOfSupportedSizeReadCeiling is the most bytes any as-of expansion statement
// may read, and the most peak memory it may use, at the supported size.
// Measured on hosted CI at 25,000 requested work items (200k-row
// organization, merged parts): the highest read was 178,443,589 B (unlinked)
// and the highest peak 170,769,659 B (drop); 200 MiB is above both by more
// than 10% and below the runtime's 256 MiB read and memory bounds.
const asOfSupportedSizeReadCeiling = uint64(200 << 20)

// asOfSizeGuardReadCeiling is the most bytes the supported-size guard may
// read at twice the supported size.
const asOfSizeGuardReadCeiling = uint64(64 << 20)

// requestedCount sends the supported-size guard statement the last expansion
// sent and returns the requested work items it counts.
func (h *readOnceHarness) requestedCount(t *testing.T) uint64 {
	t.Helper()
	captured, ok := h.recorder.find(sizeGuardStatementMarker)
	if !ok {
		t.Fatal("the supported-size guard was not sent")
	}
	rows, err := h.query.Query(h.ctx, captured.statement, captured.bindings)
	if err != nil {
		t.Fatalf("send the guard: %v", err)
	}
	defer rows.Close()
	var count uint64
	if !rows.Next() {
		t.Fatalf("the guard returned no row: %v", rows.Err())
	}
	if err := rows.Scan(&count); err != nil {
		t.Fatalf("scan the guard: %v", err)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the guard: %v", err)
	}
	return count
}

// TestScopeExpansionAtTheSupportedSizeStaysUnderTheReadBoundsOnRealClickHouse
// serves the as-of project repositories expansion at exactly the supported
// size (the fixture's own requested work items plus the seeded ones): every
// statement is sent and stays under the read ceiling.
func TestScopeExpansionAtTheSupportedSizeStaysUnderTheReadBoundsOnRealClickHouse(t *testing.T) {
	h := newReadOnceHarness(t, "5f0e3c1d-7a2b-4c9e-8d61-0b3a9e7c2f45")
	fillScopeOrganization(t, h.ctx, h.direct, h.fixture, "large", 200_000)
	request := h.asOfRequest(t)
	h.recorder.reset()
	if _, err := h.expander.ExpandFactScope(h.ctx, request); err != nil {
		t.Fatalf("ExpandFactScope over the fixture: %v (%s)", err, readFailureCause(err))
	}
	const supported = uint64(devhealthfacts.AsOfScopeSupportedRequestedWorkItemsForTest)
	fixture := h.requestedCount(t)
	if fixture == 0 || fixture >= supported {
		t.Fatalf("the fixture holds %d requested work items, want above zero and below %d", fixture, supported)
	}
	h.seedRequestedWorkItems(t, time.Now().UTC().Add(-7*24*time.Hour), 0, supported-fixture)
	mergeScopeTables(t, h.ctx, h.direct)
	h.recorder.reset()
	mark := serverNowMicros(t, h.ctx, h.direct)
	if _, err := h.expander.ExpandFactScope(h.ctx, request); err != nil {
		t.Fatalf("ExpandFactScope at the supported size: %v (%s)", err, readFailureCause(err))
	}
	if got := h.requestedCount(t); got != supported {
		t.Fatalf("the guard counts %d requested work items, want exactly %d", got, supported)
	}
	for _, statement := range asOfExpansionStatements {
		if _, sent := h.recorder.find(statement.fragment); !sent {
			t.Fatalf("the %s statement was not sent at the supported size", statement.label)
		}
		s := h.statsOf(t, statement.table, statement.fragment, mark)
		t.Logf("SUPPORTED %d requested, %s: read_bytes=%d memory=%d read_rows=%d duration_ms=%d (ceiling %d)",
			devhealthfacts.AsOfScopeSupportedRequestedWorkItemsForTest, statement.label, s.readBytes, s.memory, s.readRows, s.durationMs, asOfSupportedSizeReadCeiling)
		if s.readBytes == 0 || s.memory == 0 {
			t.Fatalf("%s: measurement did not happen (%+v)", statement.label, s)
		}
		if s.readBytes > asOfSupportedSizeReadCeiling {
			t.Errorf("%s read %d bytes, want at most %d", statement.label, s.readBytes, asOfSupportedSizeReadCeiling)
		}
		if s.memory > asOfSupportedSizeReadCeiling {
			t.Errorf("%s peaked at %d bytes, want at most %d", statement.label, s.memory, asOfSupportedSizeReadCeiling)
		}
	}
}
