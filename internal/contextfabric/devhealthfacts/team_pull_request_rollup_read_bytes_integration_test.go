package devhealthfacts_test

import (
	"context"
	"testing"
	"time"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/devhealthfacts"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/devhealthschema"
	"github.com/full-chaos/dev-health-acr/internal/storage"
)

const (
	rollupMemoryOrg   = "7d3b9e25-1c48-4a06-b7f2-9e5a0d6c8b13"
	rollupOwnedPRs    = 400
	rollupFillerSmall = 50_000
	rollupFillerMore  = 150_000
	rollupSlope       = 1.15
)

// The team window-count statement reads the pull requests of the team's
// repositories only: its read_bytes follow those, never the organization's
// other pull requests. The counts are pinned, and a planted toString() filter
// must break the slope.
func TestTeamPullRequestRollupReadFollowsTeamRepositoriesNotOrganizationSizeOnRealClickHouse(t *testing.T) {
	ctx := context.Background()
	query, direct := newDedicatedClickHouseIntegrationClient(t, ctx)
	org := rollupMemoryOrg
	for _, statement := range devhealthschema.DDL(
		"repos", "teams", "team_repo_ownership", "git_pull_requests", "work_graph_issue_pr", "work_items",
		"projects", "project_membership_transitions", "team_project_ownership", "work_item_team_attributions",
	) {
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
	const teamID = "team-rollup"
	exec(`INSERT INTO repos (id, org_id, repo, provider, last_synced) VALUES (?,?,?,?,?)`, repoUUID("rollup-owned"), org, "acme/rollup-owned", "github", at)
	exec(`INSERT INTO repos (id, org_id, repo, provider, last_synced) VALUES (?,?,?,?,?)`, repoUUID("rollup-filler"), org, "acme/rollup-filler", "github", at)
	exec(`INSERT INTO team_repo_ownership (org_id, provider, team_id, repo_id, repo_full_name, match_type, source, is_primary, specificity, priority, valid_from, valid_to, updated_at) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		org, "github", teamID, repoUUID("rollup-owned"), "acme/rollup-owned", "exact", "native", uint8(1), uint16(1), int32(1), at.Add(-24*time.Hour), nil, at)
	exec(`INSERT INTO git_pull_requests (repo_id, org_id, number, title, state, last_synced, created_at, merged_at, closed_at, head_branch, body)
SELECT ?, ?, toUInt32(number + 1), 'pr', 'open', ?, ?, NULL, NULL, 'feat', '' FROM numbers(?)`,
		repoUUID("rollup-owned"), org, at, at, uint64(rollupOwnedPRs))
	addFiller := func(offset, items int) {
		t.Helper()
		exec(`INSERT INTO git_pull_requests (repo_id, org_id, number, title, state, last_synced, created_at, merged_at, closed_at, head_branch, body)
SELECT ?, ?, toUInt32(number + ?), 'pr', 'open', ?, ?, NULL, NULL, 'feat', '' FROM numbers(?)`,
			repoUUID("rollup-filler"), org, uint64(offset), at, at, uint64(items))
	}
	addFiller(1, rollupFillerSmall)

	provider := findProvider(t, devhealthfacts.NewProviders(query), contextfabric.FactPullRequests)
	measure := func() uint64 {
		var lowest uint64
		for read := 0; read < 4; read++ {
			mark := serverNowMicros(t, ctx, direct)
			result, err := provider.ReadFacts(ctx, storage.Principal{OrgID: org, RepositoryScopes: []string{"*"}}, contextfabric.FactQuery{
				Time: contractsv1TimeContext(ts(2026, 9, 1, 0, 0, 0), ts(2026, 9, 30, 23, 59, 59)), Kind: contextfabric.FactPullRequests,
				Subjects: []contextfabric.SubjectRef{teamSubject(teamID)},
			})
			if err != nil {
				t.Fatalf("ReadFacts: %v: %s", err, readFailureCause(err))
			}
			if read == 0 {
				continue
			}
			fields := factFor(t, result, teamSubject(teamID)).Fields
			wantInt(t, fields, "pull_requests_opened_window", rollupOwnedPRs)
			wantInt(t, fields, "pull_requests_merged_window", 0)
			wantInt(t, fields, "pull_requests_closed_unmerged_window", 0)
			if err := direct.Exec(ctx, `SYSTEM FLUSH LOGS`); err != nil {
				t.Fatalf("flush logs: %v", err)
			}
			var bytes uint64
			if err := direct.QueryRow(ctx, `SELECT max(read_bytes) FROM system.query_log
WHERE `+queryLogSinceMark+` AND type IN ('QueryFinish', 'ExceptionWhileProcessing') AND query_kind = 'Select'
  AND position(query, 'git_pull_requests FINAL') > 0 AND position(query, 'GROUP BY repo_id') > 0 AND position(query, 'countIf') > 0`, mark).Scan(&bytes); err != nil {
				t.Fatalf("read query_log: %v", err)
			}
			if bytes == 0 {
				var seen uint64
				var sample string
				_ = direct.QueryRow(ctx, `SELECT count(), any(substring(query, 1, 160)) FROM system.query_log
WHERE `+queryLogSinceMark+` AND query_kind = 'Select' AND position(query, 'git_pull_requests') > 0`, mark).Scan(&seen, &sample)
				t.Fatalf("read_bytes measurement did not happen: no rollup statement logged (%d git_pull_requests selects, e.g. %q)", seen, sample)
			}
			if lowest == 0 || bytes < lowest {
				lowest = bytes
			}
		}
		return lowest
	}
	small := measure()
	addFiller(1+rollupFillerSmall, rollupFillerMore)
	large := measure()
	t.Logf("rollup read_bytes: small=%d large=%d slope=%.2f", small, large, rollupSlope)
	if float64(large) > rollupSlope*float64(small) {
		t.Errorf("rollup read_bytes grew with the organization's pull requests: %d at the larger size, %d at the smaller, over the %.2fx slope", large, small, rollupSlope)
	}
	// Planted control: the toString() form of the same filter is the defect;
	// it must break the slope.
	mark := serverNowMicros(t, ctx, direct)
	var n uint64
	if err := direct.QueryRow(ctx, `SELECT count() FROM git_pull_requests FINAL WHERE org_id = ? AND toString(repo_id) IN (?)`, org, repoUUID("rollup-owned")).Scan(&n); err != nil {
		t.Fatalf("control read: %v", err)
	}
	if err := direct.Exec(ctx, `SYSTEM FLUSH LOGS`); err != nil {
		t.Fatalf("flush logs: %v", err)
	}
	var controlBytes uint64
	if err := direct.QueryRow(ctx, `SELECT max(read_bytes) FROM system.query_log
WHERE `+queryLogSinceMark+` AND type = 'QueryFinish' AND query_kind = 'Select' AND position(query, 'toString(repo_id) IN') > 0`, mark).Scan(&controlBytes); err != nil {
		t.Fatalf("read query_log: %v", err)
	}
	if float64(controlBytes) <= rollupSlope*float64(small) {
		t.Fatalf("planted toString() filter did not break the slope (%d bytes, small %d): the guard cannot fail", controlBytes, small)
	}
}
