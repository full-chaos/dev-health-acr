package falkorgraph

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	contractsv1 "github.com/full-chaos/dev-health-acr/internal/contracts/v1"
)

// The PART_OF retraction logs, per statement, how many edges the delete
// removed, read off the statement's own reply; a reply with no count says so
// instead of reading as zero.
func TestRetractOpenEdgesLogsTheDeletedEdgeCount(t *testing.T) {
	observed := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	batch := contextfabric.ProjectionBatch{OrgID: "org_1"}
	batch.Relationships = []contractsv1.ContextFabricRelationshipProjection{{
		RelationshipID: "rel-1", Type: contractsv1.ContextFabricRelationshipPartOf, ObservedAt: observed,
		From: contractsv1.ContextFabricSubjectRef{Kind: contractsv1.ContextFabricSubjectWorkItem, CanonicalID: "work_item:child-1"},
		To:   contractsv1.ContextFabricSubjectRef{Kind: contractsv1.ContextFabricSubjectWorkItem, CanonicalID: "work_item:parent-1"},
	}}
	batch.Tombstones = []contractsv1.ContextFabricProjectionTombstone{{
		Kind: contextfabric.TombstoneKindPartOfEdges, CanonicalID: "work_item:child-2", EffectiveAt: observed,
	}}
	replies := map[string][]row{"asserted": {{"deleted": int64(2)}}, "retracted": nil}
	var statements []string
	fake := &fakeConn{queryFunc: func(_ context.Context, _, cypher string, params map[string]interface{}, _ bool) ([]row, error) {
		statements = append(statements, cypher)
		rows := params["rows"].([]interface{})
		if rows[0].(map[string]interface{})["guard"] == true {
			return replies["retracted"], nil
		}
		return replies["asserted"], nil
	}}
	adapter := newFakeAdapter(t, fake)
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelInfo})))
	t.Cleanup(func() { slog.SetDefault(previous) })
	if err := adapter.retractPartOfEdges(context.Background(), "acr-cf-fake:org_1", batch); err != nil {
		t.Fatal(err)
	}
	if len(statements) != 2 {
		t.Fatalf("statements = %d, want 2", len(statements))
	}
	for _, statement := range statements {
		if !strings.HasSuffix(statement, "WITH DISTINCT r DELETE r RETURN count(*) AS deleted") {
			t.Fatalf("the delete does not return its count: %s", statement)
		}
	}
	got := map[string]map[string]interface{}{}
	for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		var record map[string]interface{}
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatal(err)
		}
		if record["msg"] == "context fabric: retracted open edges" {
			got[record["arm"].(string)] = record
		}
	}
	want := map[string][2]interface{}{"asserted": {float64(2), true}, "retracted": {float64(0), false}}
	for arm, w := range want {
		record, ok := got[arm]
		if !ok {
			t.Fatalf("no log line for the %s arm: %s", arm, logs.String())
		}
		if record["deleted_edges"] != w[0] || record["deleted_counted"] != w[1] || record["relationship"] != string(contractsv1.ContextFabricRelationshipPartOf) || record["work_items"] != float64(1) {
			t.Fatalf("%s arm: %v, want deleted_edges=%v deleted_counted=%v", arm, record, w[0], w[1])
		}
	}
}
