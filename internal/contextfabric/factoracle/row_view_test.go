package factoracle

import (
	"reflect"
	"strings"
	"testing"
)

func TestTheFlowWindowIgnoresTeamViewRows(t *testing.T) {
	rows := []Row{
		{"team_id": "t-legacy", "row_view": ""},
		{"team_id": "t-org", "row_view": "org"},
		{"team_id": "t-scope", "row_view": "scope"},
		{"team_id": "t-team-only", "row_view": "team"},
		{"team_id": "t-no-column"},
	}
	want := []string{"t-legacy", "t-no-column", "t-org", "t-scope"}
	if got := flowWindowTeamIDs(rows); !reflect.DeepEqual(got, want) {
		t.Fatalf("flowWindowTeamIDs = %v, want %v", got, want)
	}
}

func TestTheWorkItemMetricsExtractReadsOnlyOrgAndScopeViews(t *testing.T) {
	for _, spec := range extractTables {
		if spec.Table == tableWorkItemMetricsDaily {
			if !strings.Contains(spec.Where, "row_view IN ('', 'org', 'scope')") {
				t.Fatalf("work_item_metrics_daily extract Where has no row_view bound: %s", spec.Where)
			}
			return
		}
	}
	t.Fatal("no work_item_metrics_daily extract spec")
}
