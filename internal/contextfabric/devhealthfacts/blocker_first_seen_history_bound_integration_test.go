package devhealthfacts_test

import (
	"context"
	"fmt"
	"reflect"
	"testing"
	"time"

	clickhousedriver "github.com/ClickHouse/clickhouse-go/v2/lib/driver"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/devhealthfacts"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/devhealthschema"
	"github.com/full-chaos/dev-health-acr/internal/storage"
	"github.com/full-chaos/dev-health-acr/internal/testsupport/statementthreads"
)

// work_item_dependencies and work_item_dependency_first_seen are insert-only:
// a link the provider removed keeps its dependency row (the end rule drops it
// from every count) and its first-seen row. The age statements join each
// blocker edge to its first-seen rows. A hash join holds its build table in
// memory, so the rows the statement's joins build from
// (ProfileEvents JoinBuildTableRowCount, summed over its joins) are the work
// the joins keep. This organization keeps its current edges and endpoints
// fixed and grows only its removed-link history, so every other join of the
// statement builds the same rows at every size.
const (
	firstSeenHistoryOrg = "b8e4f1a6-3c29-4d75-9e02-6a7d5c3b1f84"

	// firstSeenHistoryEdges current blocks edges, b-i blocks t-i.
	firstSeenHistoryEdges = 100

	// firstSeenBuildGrowthBound is the frozen work bound: how many more rows
	// the age statement's joins may build from at the largest history than
	// with no history. The shipped joins build the same rows; the margin is a
	// quarter of the current edges.
	firstSeenBuildGrowthBound = firstSeenHistoryEdges / 4

	// firstSeenPlantedMargin is how far the planted control (the first-seen
	// rows of every key grouped into the join table) must clear the bound at
	// the largest history size, or it cannot show that the bound catches
	// growth with history.
	firstSeenPlantedMargin = 1000

	// firstSeenOldestDays is the oldest current edge's start in days.
	firstSeenOldestDays = 30
)

// firstSeenHistoryLevels are the removed-link history sizes measured. A
// removed link j is b-(j mod N) blocks t-((j mod N + 1 + j div N) mod N): a
// pair no current edge uses, so at most N*(N-1) of them.
var firstSeenHistoryLevels = []int{0, 2400, 9600}

func TestFirstSeenJoinWorkStaysBoundedAsRemovedLinkHistoryGrowsOnRealClickHouse(t *testing.T) {
	ctx := context.Background()
	rawQuery, direct := newDedicatedClickHouseIntegrationClient(t, ctx)
	query := statementthreads.API(rawQuery)
	for _, statement := range devhealthschema.DDL(
		"repos", "teams", "team_repo_ownership", "work_items", "work_item_dependencies", "work_item_relations_read", "work_item_dependency_first_seen", "work_graph_issue_pr",
		"git_pull_requests", "projects", "project_membership_transitions", "team_project_ownership", "work_item_team_attributions",
	) {
		if err := direct.Exec(ctx, statement); err != nil {
			t.Fatalf("create table: %v\n%s", err, statement)
		}
	}
	exec := func(statement string, args ...any) {
		t.Helper()
		if err := direct.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("seed: %v\n%s", err, statement)
		}
	}
	org := firstSeenHistoryOrg
	at := ts(2026, 1, 15, 0, 0, 0)
	itemExpr := func(side, number string) string {
		return fmt.Sprintf("concat('fsh:%s-', lpad(toString(%s), 3, '0'))", side, number)
	}
	exec(`INSERT INTO repos (id, org_id, repo, provider, last_synced) VALUES (?,?,?,?,?)`, repoUUID("repo-fsh"), org, "acme/repo-fsh", "github", at)
	exec(`INSERT INTO teams (id, name, description, updated_at, org_id, provider, project_keys, is_active) VALUES (?, ?, NULL, ?, ?, ?, [], ?)`,
		"team-fsh", "team-fsh", at, org, "linear", uint8(1))
	exec(`INSERT INTO team_repo_ownership (org_id, provider, team_id, repo_id, repo_full_name, match_type, source, is_primary, specificity, priority, valid_from, valid_to, updated_at) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		org, "linear", "team-fsh", repoUUID("repo-fsh"), "acme/repo-fsh", "exact", "native", uint8(1), uint16(100), int32(0), ts(2025, 6, 1, 0, 0, 0), nil, at)
	exec(`INSERT INTO git_pull_requests (repo_id, org_id, number, title, state, last_synced, created_at, merged_at, closed_at, head_branch, body) VALUES (?,?,?,?,?,?,?,NULL,NULL,?,?)`,
		repoUUID("repo-fsh"), org, uint32(1), "pr", "open", at, at, "feature", "")
	for _, side := range []string{"b", "t"} {
		exec(`INSERT INTO work_items (work_item_id, repo_id, org_id, title, type, status, url, updated_at, created_at, parent_id, provider, project_id, completed_at, last_synced)
SELECT `+itemExpr(side, "number")+`, ?, ?, 'title', 'issue', 'open', '', ?, ?, '', 'linear', '', NULL, ? FROM numbers(?)`, repoUUID("repo-fsh"), org, at, at, at, firstSeenHistoryEdges)
	}
	exec(`INSERT INTO work_graph_issue_pr (repo_id, work_item_id, pr_number, confidence, provenance, evidence, last_synced, org_id)
SELECT ?, `+itemExpr("t", "number")+`, 1, 1, 'native', '', ?, ? FROM numbers(?)`, repoUUID("repo-fsh"), at, org, firstSeenHistoryEdges)
	exec(`INSERT INTO work_item_dependencies (org_id, source_work_item_id, target_work_item_id, relationship_type, relationship_type_raw, last_synced, relation_started_at)
SELECT ?, `+itemExpr("b", "number")+`, `+itemExpr("t", "number")+`, 'blocks', 'blocks', ?, NULL FROM numbers(?)`, org, at, firstSeenHistoryEdges)
	exec(`INSERT INTO work_item_dependency_first_seen (org_id, source_work_item_id, target_work_item_id, relationship_type, first_seen_at)
SELECT ?, `+itemExpr("b", "number")+`, `+itemExpr("t", "number")+`, 'blocks', ? - toIntervalDay(number % ? + 1) FROM numbers(?)`, org, at, firstSeenOldestDays, firstSeenHistoryEdges)
	// Removed links: the dependency row was last written an hour before both
	// items' latest sync, so the end rule ends it; its first-seen row is older
	// than any current edge's start.
	seeded := 0
	growHistory := func(to int) {
		t.Helper()
		if to <= seeded {
			return
		}
		if to > firstSeenHistoryEdges*(firstSeenHistoryEdges-1) {
			t.Fatalf("history %d exceeds the %d distinct removed pairs", to, firstSeenHistoryEdges*(firstSeenHistoryEdges-1))
		}
		target := fmt.Sprintf("(number %% %d + 1 + intDiv(number, %d)) %% %d", firstSeenHistoryEdges, firstSeenHistoryEdges, firstSeenHistoryEdges)
		source := fmt.Sprintf("number %% %d", firstSeenHistoryEdges)
		exec(`INSERT INTO work_item_dependencies (org_id, source_work_item_id, target_work_item_id, relationship_type, relationship_type_raw, last_synced, relation_started_at)
SELECT ?, `+itemExpr("b", source)+`, `+itemExpr("t", target)+`, 'blocks', 'blocks', ? - toIntervalHour(1), NULL FROM numbers(?, ?)`, org, at, seeded, to-seeded)
		exec(`INSERT INTO work_item_dependency_first_seen (org_id, source_work_item_id, target_work_item_id, relationship_type, first_seen_at)
SELECT ?, `+itemExpr("b", source)+`, `+itemExpr("t", target)+`, 'blocks', ? - toIntervalDay(400) FROM numbers(?, ?)`, org, at, seeded, to-seeded)
		seeded = to
	}

	pinnedNow := at.Add(time.Hour)
	defer devhealthfacts.SetClockForTest(func() time.Time { return pinnedNow })()
	subject := teamSubject("team-fsh")
	provider := findProvider(t, devhealthfacts.NewProviders(query), contextfabric.FactBlockers)
	read := func() contextfabric.FactProviderResult {
		t.Helper()
		result, err := provider.ReadFacts(ctx, storage.Principal{OrgID: org, RepositoryScopes: []string{"*"}}, contextfabric.FactQuery{
			Time: contextfabric.TimeContext{Axis: contextfabric.TemporalCurrent}, Kind: contextfabric.FactBlockers, Subjects: []contextfabric.SubjectRef{subject},
		})
		if err != nil {
			t.Fatalf("ReadFacts: %v: %s", err, readFailureCause(err))
		}
		return result
	}
	type variantReading struct {
		buildRows, buildRowsLow uint64
		peakHigh, readRowsMax   uint64
		result                  contextfabric.FactProviderResult
	}
	measure := func(variant string) variantReading {
		t.Helper()
		defer devhealthfacts.SetBlockerStartVariantForTest(variant)()
		reading := variantReading{result: read()}
		for round := 0; round < 3; round++ {
			mark := serverNowMicros(t, ctx, direct)
			read()
			cost := firstSeenAgeStatementCost(t, ctx, direct, mark)
			if round == 0 || cost.buildRows < reading.buildRowsLow {
				reading.buildRowsLow = cost.buildRows
			}
			reading.buildRows = max(reading.buildRows, cost.buildRows)
			reading.peakHigh, reading.readRowsMax = max(reading.peakHigh, cost.peak), max(reading.readRowsMax, cost.readRows)
		}
		if reading.buildRowsLow != reading.buildRows {
			t.Errorf("variant %q: the join build rows moved between three reads of the same data (%d to %d): the work measure is not deterministic", variant, reading.buildRowsLow, reading.buildRows)
		}
		return reading
	}

	var shippedRows, plantedRows []uint64
	for _, level := range firstSeenHistoryLevels {
		growHistory(level)
		shipped := measure("")
		planted := measure("unrestricted")
		shippedRows, plantedRows = append(shippedRows, shipped.buildRows), append(plantedRows, planted.buildRows)
		t.Logf("FIRSTSEEN history %d: join build rows shipped %d planted %d; age statement highest of 3 shipped %.2f MiB read_rows %d, planted %.2f MiB read_rows %d",
			level, shipped.buildRows, planted.buildRows, float64(shipped.peakHigh)/(1<<20), shipped.readRowsMax, float64(planted.peakHigh)/(1<<20), planted.readRowsMax)

		fields := factFor(t, shipped.result, subject).Fields
		wantInt(t, fields, "blocker_dependencies_current", firstSeenHistoryEdges)
		wantInt(t, fields, "blocked_work_items_current", firstSeenHistoryEdges)
		wantInt(t, fields, "oldest_blocked_age_days", firstSeenOldestDays)
		if !reflect.DeepEqual(fields, factFor(t, planted.result, subject).Fields) {
			t.Errorf("history %d: the shipped first-seen join serves other values than the unrestricted one: %s", level, blockerFieldDiff(fields, factFor(t, planted.result, subject).Fields))
		}
	}
	if shippedRows[0] == 0 || plantedRows[0] == 0 {
		t.Fatalf("the age statement logged no join build rows (shipped %d, planted %d): the measurement did not happen", shippedRows[0], plantedRows[0])
	}

	last := len(firstSeenHistoryLevels) - 1
	span := float64(firstSeenHistoryLevels[last] - firstSeenHistoryLevels[0])
	growth := func(rows []uint64, level int) int64 { return int64(rows[level]) - int64(rows[0]) }
	t.Logf("FIRSTSEEN slope, join build rows per 1,000 removed links: shipped %.1f, planted %.1f",
		float64(growth(shippedRows, last))*1000/span, float64(growth(plantedRows, last))*1000/span)
	for level := 1; level <= last; level++ {
		if growth(shippedRows, level) > firstSeenBuildGrowthBound {
			t.Errorf("history %d removed links: the age statement's joins build from %d more rows than with no history, want at most %d: the first-seen join grows with the removed-link history", firstSeenHistoryLevels[level], growth(shippedRows, level), firstSeenBuildGrowthBound)
		}
	}
	// The planted control: the first-seen rows of every key in the join table
	// must break the bound by the margin at the largest history, or the bound
	// proves nothing about growth with history.
	if growth(plantedRows, last) < firstSeenBuildGrowthBound+firstSeenPlantedMargin {
		t.Errorf("planted control: the unrestricted first-seen join builds from %d more rows at history %d, want at least %d: the bound cannot catch growth with history", growth(plantedRows, last), firstSeenHistoryLevels[last], firstSeenBuildGrowthBound+firstSeenPlantedMargin)
	}
}

type firstSeenStatementCost struct {
	buildRows, peak, readRows uint64
}

// firstSeenAgeStatementCost is the join build rows, peak memory and read rows
// of the age statement (it reads the first-seen table and carries start_unix)
// logged after mark.
func firstSeenAgeStatementCost(t *testing.T, ctx context.Context, direct clickhousedriver.Conn, mark int64) firstSeenStatementCost {
	t.Helper()
	if err := direct.Exec(ctx, `SYSTEM FLUSH LOGS query_log`); err != nil {
		t.Fatalf("flush logs: %v", err)
	}
	var statements, unbound uint64
	var cost firstSeenStatementCost
	if err := direct.QueryRow(ctx, `SELECT count(), max(ProfileEvents['JoinBuildTableRowCount']), max(memory_usage), max(read_rows), `+statementthreads.UnboundThreadsCount+` FROM system.query_log
WHERE `+queryLogSinceMark+` AND type = 'QueryFinish' AND query_kind = 'Select'
  AND has(tables, concat(currentDatabase(), '.work_item_dependency_first_seen')) AND position(query, 'start_unix') > 0`, mark).Scan(&statements, &cost.buildRows, &cost.peak, &cost.readRows, &unbound); err != nil {
		t.Fatalf("read query_log: %v", err)
	}
	statementthreads.RequireThreadBound(t, ctx, direct, "first-seen age statement", unbound)
	if statements != 1 {
		t.Fatalf("%d age statements logged after the mark, want the one team totals statement; recent server statements:\n%s", statements, recentServerStatements(ctx, direct))
	}
	return cost
}
