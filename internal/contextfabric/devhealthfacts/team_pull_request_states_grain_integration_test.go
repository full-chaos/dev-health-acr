package devhealthfacts_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/full-chaos/dev-health-acr/internal/config"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/devhealthfacts"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/devhealthschema"
	"github.com/full-chaos/dev-health-acr/internal/storage"
	"github.com/full-chaos/dev-health-acr/internal/testsupport/statementthreads"
	runtimeclickhouse "github.com/full-chaos/dev-health-go/clickhouse"
)

// A read over several teams serves the counts by state at the team_total
// grain: the table is keyed by state alone, every row says team_total, and the
// 64-row cap cuts the rows and discloses the cut in the omitted count. The
// per-repository grain (repository_id in the key) belongs to a one-team read.
func TestTeamPullRequestStatesMultiTeamReadServesTeamTotalGrainWithCapAndOmittedCount(t *testing.T) {
	ctx := context.Background()
	orgID := sharedTestOrgID(t)
	query, direct := sharedClickHouseFixture(t)
	for _, statement := range devhealthschema.DDL("repos", "teams", "team_repo_ownership", "git_pull_requests", "work_graph_issue_pr", "work_items",
		"projects", "project_membership_transitions", "team_project_ownership", "work_item_team_attributions") {
		if err := direct.Exec(ctx, statement); err != nil && !strings.Contains(err.Error(), "already exists") {
			t.Fatalf("create table: %v\n%s", err, statement)
		}
	}
	at := time.Now().UTC().Truncate(time.Second)
	exec := func(statement string, args ...any) {
		t.Helper()
		if err := direct.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("seed: %v\n%s", err, statement)
		}
	}
	const wide, narrow = "GRAIN-WIDE", "GRAIN-NARROW"
	distinctStates := contextfabric.MaxFactValueRows + 1
	for _, team := range []string{wide, narrow} {
		repo := repoUUID("grain-" + team)
		exec(`INSERT INTO repos (id, org_id, repo, provider, last_synced) VALUES (?, ?, ?, ?, ?)`, repo, orgID, "acme/"+strings.ToLower(team), "github", at)
		exec(`INSERT INTO team_repo_ownership (org_id, provider, team_id, repo_id, repo_full_name, match_type, source, is_primary, specificity, priority, valid_from, valid_to, updated_at) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			orgID, "github", team, repo, "acme/"+strings.ToLower(team), "exact", "native", uint8(1), uint16(1), int32(1), at.Add(-time.Hour), nil, at)
	}
	exec(`INSERT INTO git_pull_requests (repo_id, org_id, number, title, state, last_synced, created_at, merged_at, closed_at, head_branch, body)
SELECT ?, ?, toUInt32(number + 1), 'pr', concat('state-', lpad(toString(number), 3, '0')), ?, ?, NULL, NULL, 'feat/x', '' FROM numbers(?)`,
		repoUUID("grain-"+wide), orgID, at, at, uint64(distinctStates))
	exec(`INSERT INTO git_pull_requests (repo_id, org_id, number, title, state, last_synced, created_at, merged_at, closed_at, head_branch, body)
SELECT ?, ?, toUInt32(number + 1), 'pr', 'state-000', ?, ?, NULL, NULL, 'feat/x', '' FROM numbers(3)`,
		repoUUID("grain-"+narrow), orgID, at, at)

	provider := findProvider(t, devhealthfacts.NewProviders(query), contextfabric.FactPullRequests)
	result, err := provider.ReadFacts(ctx, storage.Principal{OrgID: orgID, RepositoryScopes: []string{"*"}}, contextfabric.FactQuery{
		Time: contextfabric.TimeContext{Axis: contextfabric.TemporalCurrent}, Kind: contextfabric.FactPullRequests,
		Subjects: []contextfabric.SubjectRef{teamSubject(wide), teamSubject(narrow)},
	})
	if err != nil {
		t.Fatalf("ReadFacts: %v: %s", err, readFailureCause(err))
	}

	fields := factFor(t, result, teamSubject(wide)).Fields
	value, ok := fields["pull_requests_by_state"]
	if !ok || value.Table == nil {
		t.Fatalf("pull_requests_by_state table missing: %#v", value)
	}
	if err := value.Validate(); err != nil {
		t.Fatalf("pull_requests_by_state fails FactValue.Validate: %v", err)
	}
	if !slices.Equal(value.Table.Key, []string{"state"}) {
		t.Fatalf("multi-team table key = %v, want [state]", value.Table.Key)
	}
	if len(value.Rows) != contextfabric.MaxFactValueRows {
		t.Fatalf("multi-team table carries %d rows, want the %d-row cap", len(value.Rows), contextfabric.MaxFactValueRows)
	}
	for _, row := range value.Rows {
		if basis := row.Fields["reach_basis"].String; basis == nil || *basis != "team_total" {
			t.Fatalf("multi-team row is not at the team_total grain: %#v", row.Fields)
		}
		if _, has := row.Fields["repository_id"]; has {
			t.Fatalf("multi-team row carries a repository_id: %#v", row.Fields)
		}
		if count := row.Fields["pull_request_count"].Integer; count == nil || *count != 1 {
			t.Fatalf("each state holds one pull request, row = %#v", row.Fields)
		}
	}
	wantInt(t, fields, "pull_requests_by_state_omitted_count", int64(distinctStates-contextfabric.MaxFactValueRows))

	narrowFields := factFor(t, result, teamSubject(narrow)).Fields
	narrowTable := narrowFields["pull_requests_by_state"]
	if narrowTable.Table == nil || !slices.Equal(narrowTable.Table.Key, []string{"state"}) || len(narrowTable.Rows) != 1 {
		t.Fatalf("narrow team table = %+v, want one state row keyed by state", narrowTable)
	}
	if count := narrowTable.Rows[0].Fields["pull_request_count"].Integer; count == nil || *count != 3 {
		t.Fatalf("narrow team count = %+v, want 3", narrowTable.Rows[0].Fields)
	}
	if _, has := narrowFields["pull_requests_by_state_omitted_count"]; has {
		t.Fatalf("an uncut table carries an omitted count: %#v", narrowFields)
	}
}

const (
	reachedStatesMemoryOrg    = "6e2a9d41-7b38-4c15-a0f6-3d8c1e5b9a72"
	reachedStatesLinkedPRs    = 400
	reachedStatesFillerSmall  = 50_000
	reachedStatesFillerMore   = 150_000
	reachedStatesStatementKey = "GROUP BY team_id, repo, st"
	reachedStatesMemorySlope  = 1.5
)

// The by-state statement of a repository the team reaches only through an
// owned project reads the linked pull requests of that repository. Its peak
// memory follows those, not the other pull requests the repository holds. The
// query client runs under the hosted API statement cap.
func TestTeamPullRequestStatesReachedOnlyStatementMemoryFollowsLinkedPullRequestsOnRealClickHouse(t *testing.T) {
	ctx := context.Background()
	rawQuery, direct := newDedicatedClickHouseIntegrationClientWithOptions(t, ctx, func(options *runtimeclickhouse.Options) {
		maxBytesToRead := config.DefaultClickHouseMaxBytesToRead
		options.MaxBytesToRead = &maxBytesToRead
	})
	query := statementthreads.API(rawQuery)
	org := reachedStatesMemoryOrg
	for _, statement := range devhealthschema.DDL("repos", "teams", "team_repo_ownership", "git_pull_requests", "work_graph_issue_pr", "work_items",
		"projects", "project_membership_transitions", "team_project_ownership", "work_item_team_attributions") {
		if err := direct.Exec(ctx, statement); err != nil {
			t.Fatalf("create table: %v\n%s", err, statement)
		}
	}
	at := ts(2026, 9, 29, 0, 0, 0)
	exec := func(statement string, args ...any) {
		t.Helper()
		if err := direct.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("seed: %v\n%s", err, statement)
		}
	}
	const teamID, project = "team-reached", "proj-reached"
	reached := repoUUID("reached-only")
	exec(`INSERT INTO repos (id, org_id, repo, provider, last_synced) VALUES (?,?,?,?,?)`, reached, org, "acme/reached-only", "github", at)
	exec(`INSERT INTO teams (id, name, description, updated_at, org_id, provider, project_keys, is_active, last_synced) VALUES (?, ?, NULL, ?, ?, ?, [], ?, ?)`, teamID, teamID, at, org, "linear", uint8(1), at)
	exec(`INSERT INTO projects (id, org_id, provider, project_key, name, is_active, state, url, updated_at, last_synced) VALUES (?,?,?,?,?,?,?,?,?, ?)`, project, org, "linear", nil, project, uint8(1), "active", "", at, at)
	exec(`INSERT INTO team_project_ownership (org_id, provider, team_id, project_id, project_key, source, valid_from, valid_to, updated_at, last_synced) VALUES (?,?,?,?,?,?,?,?,?, ?)`,
		org, "linear", teamID, project, nil, "native", ts(2026, 1, 1, 0, 0, 0), nil, at, at)
	exec(`INSERT INTO work_items (work_item_id, repo_id, org_id, title, status, url, updated_at, parent_id, provider, project_id, completed_at)
SELECT concat('wi-reached-', toString(number)), ?, ?, 'linked', 'open', '', ?, '', 'linear', ?, NULL FROM numbers(?)`,
		reached, org, at, project, uint64(reachedStatesLinkedPRs))
	exec(`INSERT INTO git_pull_requests (repo_id, org_id, number, title, state, last_synced, created_at, merged_at, closed_at, head_branch, body)
SELECT ?, ?, toUInt32(number + 1), 'pr', if(number % 2 = 0, 'open', 'merged'), ?, ?, NULL, NULL, 'feat', '' FROM numbers(?)`,
		reached, org, at, at, uint64(reachedStatesLinkedPRs))
	exec(`INSERT INTO work_graph_issue_pr (repo_id, work_item_id, pr_number, confidence, provenance, evidence, last_synced, org_id)
SELECT ?, concat('wi-reached-', toString(number)), toUInt32(number + 1), 1, 'native', '', ?, ? FROM numbers(?)`,
		reached, at, org, uint64(reachedStatesLinkedPRs))
	addFiller := func(offset, items int) {
		t.Helper()
		exec(`INSERT INTO git_pull_requests (repo_id, org_id, number, title, state, last_synced, created_at, merged_at, closed_at, head_branch, body)
SELECT ?, ?, toUInt32(number + ?), 'pr', 'open', ?, ?, NULL, NULL, 'feat', '' FROM numbers(?)`,
			reached, org, uint64(reachedStatesLinkedPRs+offset), at, at, uint64(items))
	}
	addFiller(1, reachedStatesFillerSmall)

	provider := findProvider(t, devhealthfacts.NewProviders(query), contextfabric.FactPullRequests)
	read := func() statementMemory {
		mark := serverNowMicros(t, ctx, direct)
		result, err := provider.ReadFacts(ctx, storage.Principal{OrgID: org, RepositoryScopes: []string{"*"}}, contextfabric.FactQuery{
			Time: contextfabric.TimeContext{Axis: contextfabric.TemporalCurrent}, Kind: contextfabric.FactPullRequests,
			Subjects: []contextfabric.SubjectRef{teamSubject(teamID)},
		})
		if err != nil {
			t.Fatalf("ReadFacts: %v: %s", err, readFailureCause(err))
		}
		table := factFor(t, result, teamSubject(teamID)).Fields["pull_requests_by_state"]
		counts := map[string]int64{}
		for _, row := range table.Rows {
			if state, count := row.Fields["state"].String, row.Fields["pull_request_count"].Integer; state != nil && count != nil {
				counts[*state] += *count
			}
		}
		if counts["open"] != reachedStatesLinkedPRs/2 || counts["merged"] != reachedStatesLinkedPRs/2 || len(counts) != 2 {
			t.Fatalf("project-reached counts by state = %v, want %d open and %d merged (the linked pull requests only)", counts, reachedStatesLinkedPRs/2, reachedStatesLinkedPRs/2)
		}
		return statementMemorySince(t, ctx, direct, statementFilter{Table: "git_pull_requests", QueryContains: reachedStatesStatementKey}, mark)
	}
	read() // warm-up
	small := read()
	addFiller(1+reachedStatesFillerSmall, reachedStatesFillerMore)
	large := read()
	if len(small) < 1 || len(large) != len(small) {
		t.Fatalf("measurement did not happen: %d and %d distinct statements logged, want the same count of 1 or more", len(small), len(large))
	}
	for hash, smallPeak := range small {
		largePeak, ok := large[hash]
		if !ok {
			t.Fatalf("statement %d ran at the smaller size only", hash)
		}
		// The filler pull requests sit in the reached repository itself, so
		// the statement's FINAL read of that repository grows with them
		// (measured 1.29x for a 4x larger repository): the slope is held at
		// 1.5x, and the absolute ceiling below is the real limit.
		if float64(largePeak) > reachedStatesMemorySlope*float64(smallPeak) {
			t.Errorf("statement %d grew with the reached repository: peak %d bytes at the larger size, %d at the smaller, over the %.2fx slope", hash, largePeak, smallPeak, reachedStatesMemorySlope)
		}
		for _, peak := range []uint64{smallPeak, largePeak} {
			if peak >= statementMemoryCeiling {
				t.Errorf("statement %d peaked at %d bytes, want under %d", hash, peak, statementMemoryCeiling)
			}
		}
	}
	for hash, peak := range large {
		t.Logf("project-reached pull request state statement %d peak memory: %d bytes (%.1f MiB) against the 256 MiB API cap", hash, peak, float64(peak)/(1<<20))
	}
}
