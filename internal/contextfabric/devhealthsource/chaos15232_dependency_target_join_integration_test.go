package devhealthsource_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/devhealthsource"
	"github.com/full-chaos/dev-health-acr/internal/contextpacket"
	contractsv1 "github.com/full-chaos/dev-health-acr/internal/contracts/v1"
)

const (
	targetJoinOrg      = "75000000-0000-4000-8000-000000000152"
	targetJoinRepoOne  = "75000000-0000-4000-8000-0000000001a1"
	targetJoinRepoTwo  = "75000000-0000-4000-8000-0000000001b2"
	targetJoinRepoGone = "75000000-0000-4000-8000-0000000001c3"
)

// TestLiveDependencyTargetRepositoryJoinAddsNoRows pins CHAOS-15232 on a real
// ClickHouse: the target repository join adds no row to the dependency row
// source even when repos holds more than one row per key (a re-sync, and a
// rename), the dependency edge counts still equal the edges the producer
// asserts, the converged edge names both repositories (the newest slug), and a
// target whose repo_id has no repos row keeps the source scope only.
func TestLiveDependencyTargetRepositoryJoinAddsNoRows(t *testing.T) {
	ctx := context.Background()
	query, direct := newDevHealthClickHouseIntegrationClient(t, ctx)
	for _, statement := range productionSchemaDDL() {
		if err := direct.Exec(ctx, statement); err != nil {
			t.Fatalf("create table: %v", err)
		}
	}
	createProjectMembershipPresenceView(t, ctx, direct)
	seed := func(label, statement string, args ...any) {
		t.Helper()
		if err := direct.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("seed %s: %v", label, err)
		}
	}
	now := time.Now().UTC().Truncate(time.Second)
	first, later := now.Add(-5*time.Hour), now.Add(-4*time.Hour)
	repo := func(id, slug string, at time.Time) {
		seed("repo "+slug, `INSERT INTO repos (id, org_id, repo, provider, last_synced) VALUES (?, ?, ?, 'github', ?)`, id, targetJoinOrg, slug, at)
	}
	// Two rows per key in separate inserts: one unchanged re-sync, one rename.
	repo(targetJoinRepoOne, "example-org/repo-one", first)
	repo(targetJoinRepoOne, "example-org/repo-one", later)
	repo(targetJoinRepoTwo, "example-org/repo-two-old", first)
	repo(targetJoinRepoTwo, "example-org/repo-two", later)
	item := func(id, repoID string) {
		seed("item "+id, `INSERT INTO work_items (work_item_id, repo_id, org_id, title, status, url, parent_id, provider, project_id, created_at, updated_at, last_synced) VALUES (?, toUUID(?), ?, ?, 'open', '', '', 'github', '', ?, ?, ?)`,
			id, repoID, targetJoinOrg, "item "+id, first, first, first)
	}
	item("a:1", targetJoinRepoOne)
	item("b:1", targetJoinRepoTwo)
	item("c:1", targetJoinRepoOne)
	item("d:1", targetJoinRepoGone)
	dep := func(source, target, relType string) {
		seed("dependency "+source, `INSERT INTO work_item_dependencies (source_work_item_id, target_work_item_id, relationship_type, relationship_type_raw, org_id, last_synced) VALUES (?, ?, ?, ?, ?, ?)`,
			source, target, relType, relType, targetJoinOrg, later)
	}
	dep("a:1", "b:1", "BLOCKED_BY")
	dep("b:1", "a:1", "blocks")
	dep("c:1", "d:1", "blocks")

	var tableRows uint64
	if err := direct.QueryRow(ctx, `SELECT count() FROM work_item_dependencies FINAL WHERE org_id = ?`, targetJoinOrg).Scan(&tableRows); err != nil {
		t.Fatalf("count dependency rows: %v", err)
	}
	rows, err := query.Query(ctx, devhealthsource.DependencyRowSourceCountSQLForTest(), []contextpacket.ClickHouseBinding{
		{Name: "org_id", Value: targetJoinOrg}, {Name: "ended_links", Value: []string{}},
	})
	if err != nil {
		t.Fatalf("count the row source: %v", err)
	}
	var sourceRows uint64
	for rows.Next() {
		if err := rows.Scan(&sourceRows); err != nil {
			t.Fatalf("scan: %v", err)
		}
	}
	_ = rows.Close()
	if tableRows != 3 || sourceRows != tableRows {
		t.Fatalf("dependency row source = %d rows, table = %d, want 3 each: a join repeated a row", sourceRows, tableRows)
	}

	source, err := devhealthsource.NewClickHouseProjectionSource(query)
	if err != nil {
		t.Fatal(err)
	}
	counts, err := source.ProjectionSourceEdgeCounts(ctx, targetJoinOrg)
	if err != nil {
		t.Fatalf("ProjectionSourceEdgeCounts: %v", err)
	}
	edges := map[string]contractsv1.ContextFabricRelationshipProjection{}
	cursor := ""
	for page := 0; ; page++ {
		if page > 50 {
			t.Fatal("the source did not drain")
		}
		batch, ok, err := source.NextProjectionBatch(ctx, contextfabric.ProjectionCheckpoint{OrgID: targetJoinOrg, Source: devhealthsource.SourceName, Cursor: cursor})
		if err != nil {
			t.Fatalf("read page %d: %v", page, err)
		}
		if !ok {
			break
		}
		for _, r := range batch.Relationships {
			if r.Type == contractsv1.ContextFabricRelationshipBlocks {
				edges[r.RelationshipID] = r
			}
		}
		cursor = batch.NextCursor
	}
	if got := counts[contextfabric.EdgeCountKey{Relation: contractsv1.ContextFabricRelationshipBlocks}]; got != int64(len(edges)) || got != 2 {
		t.Fatalf("BLOCKS edge count = %d, producer asserts %d, want 2 each", got, len(edges))
	}
	for _, edge := range edges {
		want := []string{"example-org/repo-one", "example-org/repo-two"}
		if strings.Contains(edge.To.CanonicalID, targetJoinRepoGone) || strings.Contains(edge.From.CanonicalID, targetJoinRepoGone) {
			want = []string{"example-org/repo-one"}
		}
		if !slices.Equal(edge.Authorization.RepositorySlugs, want) {
			t.Errorf("edge %s -> %s: scope = %v, want %v", edge.From.Label, edge.To.Label, edge.Authorization.RepositorySlugs, want)
		}
	}
}
