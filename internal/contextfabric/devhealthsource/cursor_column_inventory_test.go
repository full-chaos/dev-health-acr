package devhealthsource

// CHAOS-7263 inventory: every table either projection source reads must page
// on the row's INGEST column (the value ops stamps when it writes the row), or
// be one of the disclosed tables that have no ingest column yet. The table set
// is read from the two registries the sources themselves use, and each cursor
// expression is read from the SQL the producer actually sends -- so a table
// added to a registry, or a producer switched back to a provider timestamp,
// fails here without anyone editing this file first.

import (
	"context"
	"errors"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/full-chaos/dev-health-acr/internal/contextpacket"
)

// ingestCursorColumns is the declared cursor expression per table, with the
// ops writer that stamps it (file:line in the ops repository).
// devhealthschema:not-a-production-replica these keys are table NAMES matched against the producer registries; no column, type or engine is declared here.
var ingestCursorColumns = map[string]struct{ expr, writer string }{
	"repos":                                {"last_synced", "internal/providersync/stored_version.go:365 repos upsert; streamhandlers/external_clickhouse.go:185 (unchanged)"},
	"work_items":                           {"w.last_synced", "migrations/clickhouse/009_raw_work_items.sql:26; providersync/linear_work_items_route.go:883, gitlab_work_items_rows.go:232"},
	"work_items_project_membership":        {"c.membership_changed_at", "the newest of project_membership_transitions.ingested_at (ops migration 100, DEFAULT now64(3)) and projects.last_synced (migrations/clickhouse/051_team_attribution_dimensions.sql:13 DEFAULT now64(3)) over the work item's membership; CHAOS-12226"},
	"work_items_hierarchy":                 {hierarchyCursorExpr, "the child's own work_items.last_synced (same column as work_items) or the newest last_synced of any row carrying its parent id"},
	"git_pull_requests":                    {"p.last_synced", "providersync/github_prs_route.go:394 (unchanged)"},
	"deployments":                          {"d.last_synced", "providersync/github_deployments_route.go:303"},
	"operational_incidents":                {incidentCursorExpr, "i.last_synced: providersync/pagerduty_incidents_route.go:1009, gitlab_incidents_route.go:402; the service's mappings' last_synced: providersync/pagerduty_services_effects_clickhouse.go pagerDutyServiceMappingTombstone (an ended mapping is stamped at its write time)"},
	"work_graph_issue_pr":                  {"l.last_synced", "ops workgraph.build job (the link table's write stamp; version_rank folds it, so a tier upgrade re-stamps the row) -- UNSURE: ops file:line not verified from this repo"},
	"work_item_dependencies":               {dependencyCursorExpr(), "providersync/github_work_items_direct_effects_clickhouse.go:466 (d.last_synced; a removed link's end time from work_item_relations_read / work_items.last_synced, or for jira_dev_status from work_item_link_reads)"},
	"work_graph_deployment_incident_edges": {"e.computed_at", "migrations/clickhouse/037_ai_workgraph.sql:122 DEFAULT now64()"},
	"git_pull_request_reviews":             {"r.last_synced", "providersync/github_pr_reviews.go:58"},
	"ci_pipeline_runs":                     {"c.last_synced", "metrics/sinks/clickhouse/ci.py:116-134"},
	"teams":                                {queryTeamsIngestExpr, "teams.last_synced (011_ensure_teams.sql:8 DEFAULT now()) or the team_repo_ownership write-time watermark"},
	"projects":                             {"last_synced", "migrations/clickhouse/051_team_attribution_dimensions.sql:13 DEFAULT now64(3)"},
	"work_item_team_attributions":          {workItemTeamsWatermark, "migrations/clickhouse/051_team_attribution_dimensions.sql:89 ReplacingMergeTree(computed_at) (unchanged), max over the rows of one work item and team"},
	"team_project_ownership":               {"stored_at", "ops migration 147: project_team_ownership_groups_log.stored_at, now64(6) at the start of the refresh that stored the group (the refresh view); its commit lag is read through the trailing overlap"},
	"team_repo_ownership":                  {repositoryTeamsWatermark, "updated_at = write time on every writer (team_repo_ownership_derivation_clickhouse.go:89,692; github_team_catalog.go:269; linear_reference_catalog_route.go:487) folded with repos.last_synced"},
}

// cursorUnsoundTables are the tables that page on a provider/event time while
// the ingest columns (ops migrations 099 and 100) do not exist yet: a row
// stamped older than the cursor that lands after it can be skipped until a
// rebuild. The registry the source builds once the columns exist is checked in
// TestIngestColumnsRegistryPagesOnTheIngestStamp. The value is the expression
// they page on before the columns; the test fails when either one changes.
var cursorUnsoundTables = map[string]string{
	"project_membership_presence": "observed_at",
}

var errStatementRecorded = errors.New("statement recorded")

type statementRecorder struct{ statements []string }

type noRows struct{}

func (noRows) Next() bool        { return false }
func (noRows) Scan(...any) error { return nil }
func (noRows) Err() error        { return nil }
func (noRows) Close() error      { return nil }

func (r *statementRecorder) Query(_ context.Context, statement string, _ []contextpacket.ClickHouseBinding) (contextpacket.ClickHouseRowScanner, error) {
	if strings.Contains(statement, "AS ended_links") {
		return noRows{}, nil
	}
	r.statements = append(r.statements, statement)
	return nil, errStatementRecorded
}

// cursorExpression extracts the keyset expression from a statement built by
// sincePredicate/havingSincePredicate + orderBy, and checks both agree.
func cursorExpression(t *testing.T, table, statement string) string {
	t.Helper()
	gt := " > " + sinceBoundSQL + " OR ("
	i := strings.LastIndex(statement, gt)
	if i < 0 {
		t.Fatalf("%s: statement carries no keyset predicate with the microsecond-exact bound:\n%s", table, statement)
	}
	rest := statement[i+len(gt):]
	// The stored ownership group seek compares its String row_key column
	// itself (ownershipGroupsSeekSQL); every other producer compares
	// toString(<row key expression>).
	for _, tiebreak := range []struct{ eq, order string }{{" AND toString(", " ASC, toString("}, {" AND row_key > {after:String}", " ASC, row_key ASC"}} {
		j := strings.Index(rest, " = "+sinceBoundSQL+tiebreak.eq)
		if j < 0 {
			continue
		}
		expr := rest[:j]
		if !strings.Contains(statement, "ORDER BY "+expr+tiebreak.order) {
			t.Fatalf("%s: ORDER BY does not page on the predicate's expression %q:\n%s", table, expr, statement)
		}
		return expr
	}
	t.Fatalf("%s: keyset predicate has no equality arm:\n%s", table, statement)
	return ""
}

// cursorInventoryRegistries are the producer registries the inventory reads,
// by source; the behavioral guard runs the same producers.
func cursorInventoryRegistries() map[string][]entityTable {
	return map[string][]entityTable{
		"dev_health_clickhouse": entityTables,
		// The registry with work-item project membership on.
		"dev_health_clickhouse_membership": withWorkItemProjectMembership(entityTables),
		"teams_projects":                   teamsProjectsTables(&ambiguityLedger{}, &presenceTelemetryLedger{}, &teamAuthorizationLedger{}, &repositoryOwnershipLedger{}),
	}
}

func TestEveryProjectedTablePagesOnItsIngestColumnOrIsDisclosed(t *testing.T) {
	registries := cursorInventoryRegistries()
	cursor := cursorState{Since: time.Date(2026, 9, 30, 12, 0, 0, 0, time.UTC), After: "k", Space: cursorSpaceIngest}
	seen := map[string]bool{}
	for source, tables := range registries {
		if len(tables) == 0 {
			t.Fatalf("%s: empty registry -- nothing would be checked", source)
		}
		for _, table := range tables {
			seen[table.name] = true
			rec := &statementRecorder{}
			if _, _, err := table.query(context.Background(), rec, "org-1", cursor, 10); !errors.Is(err, errStatementRecorded) {
				t.Fatalf("%s/%s: producer did not reach its query (err=%v)", source, table.name, err)
			}
			if len(rec.statements) != 1 {
				t.Fatalf("%s/%s: %d statements, want exactly 1", source, table.name, len(rec.statements))
			}
			got := cursorExpression(t, table.name, rec.statements[0])
			if want, ok := ingestCursorColumns[table.name]; ok {
				if got != want.expr {
					t.Errorf("%s/%s pages on %q, want its ingest column %q (%s)", source, table.name, got, want.expr, want.writer)
				}
				continue
			}
			if legacy, ok := cursorUnsoundTables[table.name]; ok {
				if got != legacy {
					t.Errorf("%s/%s is disclosed as cursor-unsound on %q but now pages on %q: if it moved to an ingest column, move it to ingestCursorColumns", source, table.name, legacy, got)
				}
				continue
			}
			t.Errorf("%s/%s pages on %q and is in neither the ingest inventory nor the disclosed exemption list", source, table.name, got)
		}
	}
	var stale []string
	for name := range ingestCursorColumns {
		if !seen[name] {
			stale = append(stale, name)
		}
	}
	for name := range cursorUnsoundTables {
		if !seen[name] {
			stale = append(stale, name)
		}
		if _, both := ingestCursorColumns[name]; both {
			t.Errorf("%s is in both the ingest inventory and the exemption list", name)
		}
	}
	sort.Strings(stale)
	if len(stale) > 0 {
		t.Errorf("inventory names tables no registry reads: %v", stale)
	}
	if len(cursorUnsoundTables) != 1 {
		t.Errorf("the disclosed exemption list has %d tables, want exactly the 1 without an ingest column", len(cursorUnsoundTables))
	}
}

// Both sources refuse a non-positive overlap: a zero window would silently
// turn the late-arrival re-read off.
func TestWithOverlapRefusesANonPositiveWindow(t *testing.T) {
	for _, d := range []time.Duration{0, -time.Nanosecond, -15 * time.Minute} {
		if _, err := (&ClickHouseProjectionSource{}).WithOverlap(d); err == nil {
			t.Errorf("ClickHouseProjectionSource.WithOverlap(%s) accepted", d)
		}
		if _, err := (&TeamsProjectsSource{}).WithOverlap(d); err == nil {
			t.Errorf("TeamsProjectsSource.WithOverlap(%s) accepted", d)
		}
	}
	for _, d := range []time.Duration{time.Nanosecond, defaultReprojectOverlap} {
		src, err := (&ClickHouseProjectionSource{}).WithOverlap(d)
		if err != nil || src.overlap != d {
			t.Errorf("ClickHouseProjectionSource.WithOverlap(%s) = %v, overlap %s", d, err, src.overlap)
		}
		teams, err := (&TeamsProjectsSource{}).WithOverlap(d)
		if err != nil || teams.overlap != d {
			t.Errorf("TeamsProjectsSource.WithOverlap(%s) = %v, overlap %s", d, err, teams.overlap)
		}
	}
}

// With the ingest columns present the membership producer pages on the ingest
// stamp, selected as the statement's trailing column, and never on the
// provider time. The ownership producer pages on the stored groups' stored_at
// with or without them (the stored groups come with a later migration).
func TestIngestColumnsRegistryPagesOnTheIngestStamp(t *testing.T) {
	want := map[string]struct {
		expr   string
		always bool
	}{
		"team_project_ownership":      {"stored_at", true},
		"project_membership_presence": {"ingest_at", false},
	}
	cursor := cursorState{Since: time.Date(2026, 9, 30, 12, 0, 0, 0, time.UTC), After: "k", Space: cursorSpaceIngestColumns}
	for _, ingest := range []bool{false, true} {
		for _, table := range teamsProjectsTablesFor(&ambiguityLedger{}, &presenceTelemetryLedger{}, &teamAuthorizationLedger{}, &repositoryOwnershipLedger{}, ingest) {
			w, ok := want[table.name]
			if !ok {
				continue
			}
			expr := w.expr
			rec := &statementRecorder{}
			if _, _, err := table.query(context.Background(), rec, "org-1", cursor, 10); !errors.Is(err, errStatementRecorded) {
				t.Fatalf("%s: producer did not reach its query (err=%v)", table.name, err)
			}
			statement := rec.statements[0]
			got := cursorExpression(t, table.name, statement)
			if ingest || w.always {
				if got != expr {
					t.Errorf("%s pages on %q (ingest columns %v), want %q", table.name, got, ingest, expr)
				}
				if !strings.HasSuffix(strings.TrimSpace(strings.SplitN(statement, "\nFROM", 2)[0]), expr) {
					t.Errorf("%s does not select the ingest stamp as its trailing column", table.name)
				}
				continue
			}
			if got != cursorUnsoundTables[table.name] {
				t.Errorf("%s pages on %q before the ingest columns, want %q", table.name, got, cursorUnsoundTables[table.name])
			}
			for _, newColumn := range []string{"ingested_at", "project_ingest_at", "m.last_synced", "last_synced AS ingest_at"} {
				if strings.Contains(statement, newColumn) {
					t.Errorf("%s names %q before the ingest columns exist: the statement would fail on a pre-migration schema", table.name, newColumn)
				}
			}
		}
	}
}
