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
	guard := h.statsOf(t, "work_items", "SELECT count() FROM (SELECT DISTINCT work_item_id FROM ", mark)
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

// TestScopeExpansionAtTheSupportedSizeStaysUnderTheReadBoundsOnRealClickHouse
// serves the as-of project repositories expansion at exactly the supported
// size: every statement is sent and stays under the read ceiling.
func TestScopeExpansionAtTheSupportedSizeStaysUnderTheReadBoundsOnRealClickHouse(t *testing.T) {
	h := newReadOnceHarness(t, "5f0e3c1d-7a2b-4c9e-8d61-0b3a9e7c2f45")
	fillScopeOrganization(t, h.ctx, h.direct, h.fixture, "large", 200_000)
	h.seedRequestedWorkItems(t, time.Now().UTC().Add(-7*24*time.Hour), 0, devhealthfacts.AsOfScopeSupportedRequestedWorkItemsForTest)
	mergeScopeTables(t, h.ctx, h.direct)
	h.recorder.reset()
	mark := serverNowMicros(t, h.ctx, h.direct)
	if _, err := h.expander.ExpandFactScope(h.ctx, h.asOfRequest(t)); err != nil {
		t.Fatalf("ExpandFactScope at the supported size: %v (%s)", err, readFailureCause(err))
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
