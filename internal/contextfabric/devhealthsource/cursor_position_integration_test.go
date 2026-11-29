package devhealthsource_test

// The behavioral half of the cursor inventory
// (TestEveryProjectedTablePagesOnItsIngestColumnOrIsDisclosed reads the SQL
// text): every producer the inventory covers is run against real rows, and
// the position each scanned row takes in the shared cursor must be that row's
// INGEST stamp. Every provider/event timestamp in the fixture is a month older
// than every ingest stamp, and each table's ingest stamp is its own minute, so
// a producer that pages on any other column lands on a value no row was
// ingested at. A planted wrong column shows the check catches exactly that.

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric/devhealthsource"
	"github.com/full-chaos/dev-health-acr/internal/contextpacket"
)

// plantedColumn rewrites every statement it forwards, so one producer pages
// on a column other than the one it declares.
type plantedColumn struct {
	inner    contextpacket.ClickHouseQueryClient
	from, to string
	planted  int
}

func (p *plantedColumn) Query(ctx context.Context, statement string, bindings []contextpacket.ClickHouseBinding) (contextpacket.ClickHouseRowScanner, error) {
	p.planted += strings.Count(statement, p.from)
	return p.inner.Query(ctx, strings.ReplaceAll(statement, p.from, p.to), bindings)
}

// cursorPositionMismatch is empty when every scanned row sits at one of the
// table's seeded ingest stamps, in keyset order, and the page leaves the
// cursor at the newest of them; else it says what is wrong.
func cursorPositionMismatch(positions, ingest []time.Time) string {
	if len(positions) == 0 {
		return "the producer scanned no rows"
	}
	newest := ingest[0]
	for _, at := range ingest {
		if at.After(newest) {
			newest = at
		}
	}
	for i, at := range positions {
		seeded := false
		for _, want := range ingest {
			seeded = seeded || at.Equal(want)
		}
		if !seeded {
			return fmt.Sprintf("row %d sits at %s, which is no row's ingest stamp (ingest stamps %v)", i, at.Format(time.RFC3339Nano), ingest)
		}
		if i > 0 && at.Before(positions[i-1]) {
			return fmt.Sprintf("row %d sits at %s, before row %d at %s: the page is not in keyset order", i, at.Format(time.RFC3339Nano), i-1, positions[i-1].Format(time.RFC3339Nano))
		}
	}
	if last := positions[len(positions)-1]; !last.Equal(newest) {
		return fmt.Sprintf("the page leaves the cursor at %s, want the last row's ingest stamp %s", last.Format(time.RFC3339Nano), newest.Format(time.RFC3339Nano))
	}
	return ""
}

func TestEveryProducerCursorSitsAtTheRowsIngestStamp(t *testing.T) {
	ctx := context.Background()
	const orgID = "30000000-0000-4000-8000-000000000003"
	const repoID = "30000000-0000-4000-8000-0000000000a3"
	const repoSlug = "acme/cursor-service"
	const projectID = "ghprojv2:acme#3"
	const teamID = "TEAM-CURSOR"
	ingestBase := time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
	ingested := func(minute int) time.Time { return ingestBase.Add(time.Duration(minute) * time.Minute) }
	provider := ingestBase.Add(-30 * 24 * time.Hour)

	query, direct := newDevHealthClickHouseIntegrationClient(t, ctx)
	for _, statement := range productionSchemaDDL() {
		mustExec(t, ctx, direct, statement)
	}
	createProjectMembershipPresenceView(t, ctx, direct)
	createOwnershipGroupsStore(t, ctx, direct)

	// devhealthschema:not-a-production-replica these are INSERT statements seeding rows into tables
	// devhealthschema.DDL already created; the table name only selects where
	// the row goes. No schema is declared here.
	mustExec(t, ctx, direct, `INSERT INTO repos (id, org_id, repo, provider, created_at, last_synced) VALUES (?, ?, ?, ?, ?, ?)`,
		repoID, orgID, repoSlug, "github", provider, ingested(1))
	mustExec(t, ctx, direct, `INSERT INTO work_items (work_item_id, repo_id, org_id, title, status, url, parent_id, provider, project_id, created_at, updated_at, last_synced) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		"WI-PARENT", repoID, orgID, "Parent work item", "open", "", "", "github", "", provider, provider, ingested(2))
	mustExec(t, ctx, direct, `INSERT INTO work_items (work_item_id, repo_id, org_id, title, status, url, parent_id, provider, project_id, created_at, updated_at, last_synced) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		"WI-CHILD", repoID, orgID, "Child work item", "open", "", "WI-PARENT", "github", projectID, provider, provider, ingested(3))
	mustExec(t, ctx, direct, `INSERT INTO project_membership_transitions (org_id, source_id, repo_id, subject_kind, subject_id, provider, from_project_id, to_project_id, from_project_key, to_project_key, actor, occurred_at, last_synced, event_id, ingested_at) VALUES (?, NULL, ?, 'work_item', ?, 'github', '', ?, '', '', '', ?, ?, ?, ?)`,
		orgID, repoID, "WI-CHILD", projectID, provider, provider, "ev-cursor-1", ingested(4))
	mustExec(t, ctx, direct, `INSERT INTO git_pull_requests (repo_id, org_id, number, title, state, created_at, last_synced) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		repoID, orgID, uint32(4243), "Cursor PR", "open", provider, ingested(5))
	mustExec(t, ctx, direct, `INSERT INTO deployments (repo_id, org_id, deployment_id, status, environment, deployed_at, started_at, last_synced) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		repoID, orgID, "deploy-cursor-1", "success", "production", provider, provider, ingested(6))
	mustExec(t, ctx, direct, `INSERT INTO operational_service_repository_mappings (org_id, service_id, repo_id, is_active, source_version_at, last_synced) VALUES (?, ?, ?, ?, ?, ?)`,
		orgID, "svc-cursor", repoID, uint8(1), provider, ingested(7))
	mustExec(t, ctx, direct, `INSERT INTO operational_incidents (id, org_id, service_id, title, normalized_status, raw_status, normalized_severity, raw_severity, started_at, source_event_at, observed_at, source_version_at, is_deleted, last_synced) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		"incident-cursor-1", orgID, "svc-cursor", "Cursor incident", "open", "open", "low", "low", provider, provider, provider, provider, uint8(0), ingested(8))
	mustExec(t, ctx, direct, `INSERT INTO work_item_dependencies (source_work_item_id, target_work_item_id, relationship_type, org_id, last_synced) VALUES (?, ?, ?, ?, ?)`,
		"WI-CHILD", "WI-PARENT", "blocks", orgID, ingested(9))
	mustExec(t, ctx, direct, `INSERT INTO work_graph_deployment_incident_edges (edge_id, deployment_id, incident_id, repo_id, org_id, observed_at, computed_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		"edge-cursor-1", "deploy-cursor-1", "incident-cursor-1", repoID, orgID, provider, ingested(10))
	mustExec(t, ctx, direct, `INSERT INTO work_graph_issue_pr (repo_id, work_item_id, pr_number, confidence, provenance, evidence, last_synced, org_id) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		repoID, "WI-CHILD", uint32(4243), float32(0.9), "native", "", ingested(11), orgID)
	mustExec(t, ctx, direct, `INSERT INTO git_pull_request_reviews (review_id, repo_id, org_id, number, state, submitted_at, last_synced) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		"review-cursor-1", repoID, orgID, uint32(4243), "approved", provider, ingested(12))
	mustExec(t, ctx, direct, `INSERT INTO ci_pipeline_runs (run_id, repo_id, org_id, branch, status, started_at, finished_at, last_synced) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		"run-cursor-1", repoID, orgID, "main", "success", provider, provider, ingested(13))
	// devhealthschema:not-a-production-replica the seeding block continues here: the same
	// INSERT-into-an-already-created-table shape. No schema is declared.
	mustExec(t, ctx, direct, `INSERT INTO team_repo_ownership (org_id, provider, team_id, repo_id, repo_full_name, match_type, source, is_primary, specificity, priority, valid_from, valid_to, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		orgID, "github", teamID, repoID, repoSlug, "exact", "native", uint8(1), uint16(100), int32(10), provider, nil, ingested(14))
	mustExec(t, ctx, direct, `INSERT INTO teams (id, name, description, updated_at, last_synced, org_id, provider, native_team_key, project_keys, is_active) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		teamID, "Cursor Team", "", provider, ingested(15), orgID, "github", "cursor-team", []string{}, uint8(1))
	mustExec(t, ctx, direct, `INSERT INTO projects (id, org_id, provider, project_key, name, is_active, state, url, updated_at, last_synced) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		projectID, orgID, "github", "CURSOR", "Cursor Project", uint8(1), "started", "https://example.invalid/cursor", provider, ingested(16))
	mustExec(t, ctx, direct, `INSERT INTO work_item_team_attributions (org_id, repo_id, work_item_id, team_id, source, is_primary, confidence, computed_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		orgID, repoID, "WI-CHILD", teamID, "native_team", uint8(1), "high", ingested(17))
	mustExec(t, ctx, direct, `INSERT INTO team_project_ownership (org_id, provider, team_id, project_id, project_key, source, valid_from, valid_to, updated_at, last_synced) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		orgID, "github", teamID, projectID, "CURSOR", "native", provider, nil, provider, provider)

	// devhealthschema:not-a-production-replica these keys are table NAMES selecting which seeded ingest stamps a producer's rows must sit at; no column, type or engine is declared.
	// The ingest stamps of the rows each table's producer reads. The hierarchy
	// producer reads every work item row (a row with no parent retracts the
	// edges it held), so the parent row sits at its own stamp. A folded
	// position (the newest of a row's own stamp and a stamp it joins) is
	// seeded so the row's own stamp is the newest: the parent's (2) under the
	// child's (3), the mapping's (7) under the incident's (8), the repository's
	// (1) under the ownership row's (14), the ownership row's under the team's
	// (15).
	ingestStamps := map[string][]time.Time{
		"repos":                                {ingested(1)},
		"work_items":                           {ingested(2), ingested(3)},
		"work_items_hierarchy":                 {ingested(2), ingested(3)},
		"work_items_project_membership":        {ingested(4)},
		"git_pull_requests":                    {ingested(5)},
		"deployments":                          {ingested(6)},
		"operational_incidents":                {ingested(8)},
		"work_item_dependencies":               {ingested(9)},
		"work_graph_deployment_incident_edges": {ingested(10)},
		"work_graph_issue_pr":                  {ingested(11)},
		"git_pull_request_reviews":             {ingested(12)},
		"ci_pipeline_runs":                     {ingested(13)},
		"team_repo_ownership":                  {ingested(14)},
		"teams":                                {ingested(15)},
		"projects":                             {ingested(16)},
		"work_item_team_attributions":          {ingested(17)},
		// Set below from the store: the refresh stamps it at write time.
		"team_project_ownership": nil,
	}
	storedGroups := newStoredGroupsClient(query, direct)
	clientFor := func(registry string) contextpacket.ClickHouseQueryClient {
		if registry == "teams_projects" {
			return storedGroups
		}
		return query
	}
	read := func(t *testing.T, client contextpacket.ClickHouseQueryClient, registry, table string) []time.Time {
		t.Helper()
		positions, err := devhealthsource.ReadCursorPositionsForTest(ctx, client, orgID, registry, table, 100)
		if err != nil {
			t.Fatalf("%s/%s: %v", registry, table, err)
		}
		return positions
	}

	registries := devhealthsource.CursorInventoryTablesForTest()
	sources := make([]string, 0, len(registries))
	for source := range registries {
		sources = append(sources, source)
	}
	sort.Strings(sources)
	covered := map[string]bool{}
	for _, registry := range sources {
		for _, table := range registries[registry] {
			if devhealthsource.CursorUnsoundTableForTest(table) {
				continue
			}
			t.Run(registry+"/"+table, func(t *testing.T) {
				stamps, ok := ingestStamps[table]
				if !ok {
					t.Fatalf("%s/%s has no seeded ingest stamp here: add its rows above and their stamps to ingestStamps", registry, table)
				}
				covered[table] = true
				positions := read(t, clientFor(registry), registry, table)
				if table == "team_project_ownership" {
					var storedUS int64
					if err := direct.QueryRow(ctx, `SELECT toUnixTimestamp64Micro(max(stored_at)) FROM project_team_ownership_groups_current FINAL WHERE org_id = ?`, orgID).Scan(&storedUS); err != nil {
						t.Fatal(err)
					}
					stored := time.UnixMicro(storedUS).UTC()
					if !stored.After(provider) {
						t.Fatalf("premise: the stored group's stamp %s is not after the provider time %s", stored, provider)
					}
					stamps = []time.Time{stored}
				}
				if msg := cursorPositionMismatch(positions, stamps); msg != "" {
					t.Errorf("%s/%s: %s", registry, table, msg)
				}
			})
		}
	}
	for table := range ingestStamps {
		if !covered[table] {
			t.Errorf("ingestStamps names %q, which no producer registry reads", table)
		}
	}

	t.Run("planted wrong column: git_pull_request_reviews pages on r.submitted_at", func(t *testing.T) {
		planted := &plantedColumn{inner: query, from: "r.last_synced", to: "r.submitted_at"}
		positions := read(t, planted, "dev_health_clickhouse", "git_pull_request_reviews")
		if planted.planted == 0 {
			t.Fatal("the plant matched nothing: the producer no longer names r.last_synced")
		}
		msg := cursorPositionMismatch(positions, ingestStamps["git_pull_request_reviews"])
		if msg == "" {
			t.Fatal("reviews paging on r.submitted_at passed the check: it cannot tell a provider time from an ingest stamp")
		}
		t.Logf("the plant is caught: %s", msg)
	})
}
