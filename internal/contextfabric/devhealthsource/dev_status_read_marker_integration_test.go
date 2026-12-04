package devhealthsource_test

import (
	"context"
	"encoding/hex"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/devhealthsource"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/relationcurrent"
	"github.com/full-chaos/dev-health-acr/internal/contextpacket"
)

// A jira_dev_status link ends at the NEWEST full dev-status read of its issue,
// and a later read that reports the link again asserts its edge again.
func TestDevStatusLinkEndsAtTheNewestReadAndComesBack(t *testing.T) {
	ctx := context.Background()
	query, direct := orgIsolationClickHouseFixture(t)
	now := time.Now().UTC().Truncate(time.Second)
	linked, earlierRead, read, reReported := now.Add(-5*time.Hour), now.Add(-2*time.Hour), now.Add(-time.Hour), now.Add(-30*time.Minute)
	org, repo := "95290000-0000-4000-8000-000000000401", "95290000-0000-4000-8000-000000000402"
	source, target := "ghpr:acme/rdl#41", "jira:RDL-42"

	mustExec(t, ctx, direct, `INSERT INTO repos (id, repo, ref, created_at, tags, last_synced, org_id, provider) VALUES (?,?,?,?,?,?,?,?)`, repo, "acme/dev-status-marker", nil, now, nil, linked, org, "github")
	insertItem := func(id, provider string, at time.Time) {
		mustExec(t, ctx, direct, `INSERT INTO work_items (work_item_id, repo_id, org_id, title, status, url, parent_id, provider, project_id, updated_at, last_synced) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			id, repo, org, "item "+id, "open", "", "", provider, "", at, at)
	}
	insertRow := func(at time.Time) {
		mustExec(t, ctx, direct, `INSERT INTO work_item_dependencies (source_work_item_id, target_work_item_id, relationship_type, relationship_type_raw, org_id, last_synced, relation_writer) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			source, target, "relates_to", relationcurrent.DevStatusKind, org, at, nil)
	}
	insertMarker := func(at time.Time) {
		mustExec(t, ctx, direct, `INSERT INTO work_item_link_reads (org_id, provider, work_item_id, link_kind, read_at) VALUES (?, ?, ?, ?, ?)`,
			org, "jira", target, relationcurrent.DevStatusKind, at)
	}
	insertItem(source, "github", linked)
	insertItem(target, "jira", linked)
	insertRow(linked)
	insertMarker(linked)

	projection, err := devhealthsource.NewClickHouseProjectionSource(query)
	if err != nil {
		t.Fatal(err)
	}
	drain := func(cursor string) (string, map[string]bool, map[string]bool) {
		edges, tombstones := map[string]bool{}, map[string]bool{}
		for i := 0; i < 60; i++ {
			batch, ok, err := projection.NextProjectionBatch(ctx, contextfabric.ProjectionCheckpoint{OrgID: org, Source: devhealthsource.SourceName, Cursor: cursor})
			if err != nil {
				t.Fatalf("NextProjectionBatch: %v%s", err, rawCauses(err))
			}
			if !ok {
				return cursor, edges, tombstones
			}
			cursor = batch.NextCursor
			for _, r := range batch.Relationships {
				edges[r.RelationshipID] = true
			}
			for _, tomb := range batch.Tombstones {
				if tomb.Kind == "relationship" {
					tombstones[tomb.CanonicalID] = true
				}
			}
		}
		t.Fatal("did not converge")
		return "", nil, nil
	}
	edgeID := workItemDependencyRelationshipID(t, repo, source, repo, target, "relates_to")

	cursor, edges, _ := drain("")
	if !edges[edgeID] {
		t.Fatalf("the link was not projected: %v", edges)
	}

	insertItem(target, "jira", read)
	insertMarker(earlierRead)
	insertMarker(read)
	rows, err := query.Query(ctx, relationcurrent.EndedLinksSQL(relationcurrent.MaxEndedLinks, []string{"external_issue_key"}), []contextpacket.ClickHouseBinding{{Name: "org_id", Value: org}})
	if err != nil {
		t.Fatalf("EndedLinksSQL: %v", err)
	}
	var keys []string
	var total, twinLive, unknownWriter uint64
	for rows.Next() {
		if err := rows.Scan(&keys, &total, &twinLive, &unknownWriter); err != nil {
			t.Fatal(err)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()
	wantKey := strings.ToUpper(hex.EncodeToString([]byte(source))) + "." + strings.ToUpper(hex.EncodeToString([]byte(target))) + "." +
		strings.ToUpper(hex.EncodeToString([]byte("relates_to"))) + "." + strconv.FormatInt(read.UnixMicro(), 10)
	if len(keys) != 1 || keys[0] != wantKey || total != 1 || unknownWriter != 0 {
		t.Fatalf("removed-link set = %q total=%d unknown_writer=%d, want [%q] total=1 unknown_writer=0 (the end time is the newest read)", keys, total, unknownWriter, wantKey)
	}

	cursor, _, retracted := drain(cursor)
	if !retracted[edgeID] {
		t.Fatalf("incremental pass: the link read as removed was not retracted: %v", retracted)
	}

	insertItem(target, "jira", reReported)
	insertRow(reReported)
	insertMarker(reReported)
	_, edges, retracted = drain(cursor)
	if !edges[edgeID] || retracted[edgeID] {
		t.Fatalf("incremental pass after the link is reported again: asserted=%v retracted=%v, want asserted and not retracted", edges[edgeID], retracted[edgeID])
	}
}
