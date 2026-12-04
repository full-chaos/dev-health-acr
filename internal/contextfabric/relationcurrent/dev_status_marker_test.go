package relationcurrent

import (
	"reflect"
	"strings"
	"testing"
)

// A jira_dev_status row ends by the dev-status read marker, so its kind is no
// longer kept as a kind of unknown writer; the other four kinds still are.
func TestUnknownWriterKindsLeaveJiraDevStatusToTheReadMarker(t *testing.T) {
	want := []string{"github_closing_reference", "github_comment_linear_url", "gitlab_closing_reference", "linear_attachment"}
	if !reflect.DeepEqual(unknownWriterKinds, want) {
		t.Fatalf("unknownWriterKinds = %q, want %q", unknownWriterKinds, want)
	}
	if strings.Contains(projectionKeptSQL("de"), "'"+DevStatusKind+"'") {
		t.Fatalf("the kept-kind expression still names %s:\n%s", DevStatusKind, projectionKeptSQL("de"))
	}
}

// The projection rule reads the marker, in the graph projection and in the
// non-blocks fact read that reuses it; the blocker fact and authorization arms
// read no new table.
func TestOnlyTheProjectionArmReadsTheLinkReadMarker(t *testing.T) {
	for name, statement := range map[string]string{
		"RowsSQL":                     RowsSQL(),
		"BlockerRowsSQL":              BlockerRowsSQL(),
		"BlockerRemovedByProviderSQL": BlockerRemovedByProviderSQL(),
		"BlockerCurrentSQL":           BlockerCurrentSQL("d"),
		"CurrentSQL":                  CurrentSQL("d"),
	} {
		if strings.Contains(statement, "work_item_link_reads") {
			t.Errorf("%s reads work_item_link_reads:\n%s", name, statement)
		}
	}
	if statement := NonBlockerCurrentSQL("d"); !strings.Contains(statement, "FROM work_item_link_reads WHERE org_id = {org_id:String} AND link_kind = 'jira_dev_status'") {
		t.Errorf("NonBlockerCurrentSQL does not read the dev-status marker:\n%s", statement)
	}
	projection := ProjectionRowsSQL(nil)
	for _, want := range []string{
		"FROM work_item_link_reads WHERE org_id = {org_id:String} AND link_kind = 'jira_dev_status'",
		"ON m.work_item_id = e.t",
		"e.ls < dread",
	} {
		if !strings.Contains(projection, want) {
			t.Errorf("ProjectionRowsSQL lacks %q:\n%s", want, projection)
		}
	}
}
