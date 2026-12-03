package devhealthfacts_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	clickhousedriver "github.com/ClickHouse/clickhouse-go/v2/lib/driver"

	"github.com/full-chaos/dev-health-acr/internal/config"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/devhealthfacts"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/devhealthschema"
	"github.com/full-chaos/dev-health-acr/internal/contextpacket"
	"github.com/full-chaos/dev-health-acr/internal/storage"
	"github.com/full-chaos/dev-health-acr/internal/testsupport/statementthreads"
	runtimeclickhouse "github.com/full-chaos/dev-health-go/clickhouse"
	"github.com/full-chaos/dev-health-go/readers"
)

const (
	projectReachMemoryOrg            = "b7a41c9e-2d63-4f85-a1e0-6c93d8f20b47"
	projectReachInterleavedMemoryOrg = "3e9d17b2-5a48-4c06-9f1d-8b27c4e6a053"
	projectReachReadBytesSlope       = 1.15
	// The narrowed link rows statement's lowest warm read must be at least 2%
	// under the lowest of the statement it replaced. Lowest-of-3 reads of one
	// statement differ by under 1% between runs; the narrowing saves 5 to 7%.
	linkRowsNarrowedMargin = 0.98
	// teamLinkCandidatesInterleavedBound is the team link candidate statement's
	// absolute bound at the large interleaved organization. The statement holds
	// the organization's linked ids as fixed-width hashes and returns the few
	// candidates as one array, so its peak is the scan of the unmerged work
	// items; a set that grew with the organization would break the bound.
	teamLinkCandidatesInterleavedBound = uint64(8 << 20)
	// teamAmbiguousCandidatesInterleavedReadBound is the absolute read bound of
	// the statement that finds the candidates on several work item rows, at the
	// large interleaved organization. It reads every row of a candidate id in any
	// project, so the owned-project prune cannot help it, and it holds no slope:
	// its read grows with the granules the candidate ids spread over, a real cost.
	// The candidate statement peaked 3.3 MB at 250k work items and 4.4 MB at 625k
	// with this read inside it, about 1.7% of the 256 MiB read cap.
	teamAmbiguousCandidatesInterleavedReadBound = uint64(6 << 20)
)

// teamLinkCandidatesWithinBound is the candidate statement's absolute row.
func teamLinkCandidatesWithinBound(peak uint64) bool {
	return peak <= teamLinkCandidatesInterleavedBound
}

var projectReachFillerPrefix = "filler-" + strings.Repeat("x", 96) + "-"

// The repositories a team reaches through its owned projects' linked pull
// requests are read from the issues of those projects only. The cost of the
// reads follows the owned projects, not the size of the organization's work
// item table; work items of other teams' projects, and work items of no
// project, are never counted into the reach. The interleaved shape puts the
// linked issues in the filler's repository with ids inside the filler's id
// range and merges the table to one part, so linked and unlinked work items
// share granules.
func TestTeamProjectReachedRepositoriesFollowOwnedProjectsNotOrganizationSizeOnRealClickHouse(t *testing.T) {
	ctx := context.Background()
	rawQuery, direct := newDedicatedClickHouseIntegrationClientWithOptions(t, ctx, func(options *runtimeclickhouse.Options) {
		maxBytesToRead := config.DefaultClickHouseMaxBytesToRead
		options.MaxBytesToRead = &maxBytesToRead
	})
	query := statementthreads.API(rawQuery)
	for _, statement := range devhealthschema.DDL(
		"repos", "teams", "team_repo_ownership", "work_items", "work_item_dependencies", "work_item_relations_read", "work_item_link_reads", "work_item_dependency_first_seen", "work_graph_issue_pr",
		"git_pull_requests", "projects", "project_membership_transitions", "team_project_ownership", "work_item_team_attributions",
	) {
		if err := direct.Exec(ctx, statement); err != nil {
			t.Fatalf("create table: %v\n%s", err, statement)
		}
	}
	t.Run("clustered", func(t *testing.T) {
		measureProjectReachedRead(t, ctx, query, direct, projectReachMemoryOrg, false)
	})
	t.Run("interleaved", func(t *testing.T) {
		measureProjectReachedRead(t, ctx, query, direct, projectReachInterleavedMemoryOrg, true)
	})
	t.Run("empty project id and ambiguous project key", func(t *testing.T) {
		assertIdentityEdgeCaseLinkRowsIdentical(t, ctx, query, direct)
	})
}

func measureProjectReachedRead(t *testing.T, ctx context.Context, query contextpacket.ClickHouseQueryClient, direct clickhousedriver.Conn, org string, interleaved bool) {
	at := ts(2026, 9, 29, 0, 0, 0)
	exec := func(statement string, args ...any) {
		t.Helper()
		if err := direct.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("seed: %v\n%s", err, statement)
		}
	}
	itemID := func(label, interleavedNumber string) string {
		if interleaved {
			return projectReachFillerPrefix + interleavedNumber + "-" + label
		}
		return label
	}
	reachedItem, weakItem := itemID("i-reached", "31000"), itemID("i-weak", "92000")
	otherTeamItem, noProjectItem := itemID("i-other-team", "157000"), itemID("i-no-project", "218000")
	const teamID, otherTeamID, project, otherProject = "team-owner", "team-other", "proj-owner", "proj-other"
	for _, label := range []string{"repo-reached", "repo-other-team", "repo-filler"} {
		exec(`INSERT INTO repos (id, org_id, repo, provider, last_synced) VALUES (?,?,?,?,?)`, repoUUID(label), org, "acme/"+label, "github", at)
	}
	for _, team := range []string{teamID, otherTeamID} {
		exec(`INSERT INTO teams (id, name, description, updated_at, org_id, provider, project_keys, is_active, last_synced) VALUES (?, ?, NULL, ?, ?, ?, [], ?, ?)`,
			team, team, at, org, "linear", uint8(1), at)
	}
	for _, owned := range []struct{ team, project string }{{teamID, project}, {otherTeamID, otherProject}} {
		exec(`INSERT INTO projects (id, org_id, provider, project_key, name, is_active, state, url, updated_at, last_synced) VALUES (?,?,?,?,?,?,?,?,?, ?)`,
			owned.project, org, "linear", nil, owned.project, uint8(1), "active", "", at, at)
		exec(`INSERT INTO team_project_ownership (org_id, provider, team_id, project_id, project_key, source, valid_from, valid_to, updated_at, last_synced) VALUES (?,?,?,?,?,?,?,?,?, ?)`,
			org, "linear", owned.team, owned.project, nil, "native", ts(2026, 1, 1, 0, 0, 0), nil, at, at)
	}
	for _, item := range []struct{ id, project string }{{reachedItem, project}, {weakItem, project}, {otherTeamItem, otherProject}, {noProjectItem, ""}} {
		exec(`INSERT INTO work_items (work_item_id, repo_id, org_id, title, status, url, updated_at, parent_id, provider, project_id, completed_at) VALUES (?, ?, ?, ?, 'open', '', ?, '', 'linear', ?, NULL)`,
			item.id, repoUUID("repo-filler"), org, "title "+item.id, at, item.project)
	}
	for _, pr := range []struct {
		repo   string
		number uint32
	}{{"repo-reached", 1}, {"repo-reached", 2}, {"repo-other-team", 3}, {"repo-other-team", 4}} {
		exec(`INSERT INTO git_pull_requests (repo_id, org_id, number, title, state, last_synced, created_at, merged_at, closed_at, head_branch, body) VALUES (?,?,?,?,?,?,?,NULL,NULL,?,?)`,
			repoUUID(pr.repo), org, pr.number, "pr", "open", at, at, "feature", "")
	}
	for _, link := range []struct {
		item, repo, tier string
		number           uint32
	}{
		{reachedItem, "repo-reached", "native", 1},
		{weakItem, "repo-reached", "heuristic", 2},
		{otherTeamItem, "repo-other-team", "native", 3},
		{noProjectItem, "repo-other-team", "native", 4},
	} {
		exec(`INSERT INTO work_graph_issue_pr (repo_id, work_item_id, pr_number, confidence, provenance, evidence, last_synced, org_id) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			repoUUID(link.repo), link.item, link.number, float32(1), link.tier, "", at, org)
	}
	addFiller := func(suffix string, items int) {
		t.Helper()
		id := `concat('filler-` + suffix + `', repeat('x', 96), '-', toString(number))`
		if interleaved {
			id = `concat('` + projectReachFillerPrefix + `', toString(number), '` + suffix + `')`
		}
		exec(`INSERT INTO work_items (work_item_id, repo_id, org_id, title, status, url, updated_at, parent_id, provider, project_id, completed_at)
SELECT `+id+`, ?, ?, 'filler', 'open', '', ?, '', 'linear', '', NULL FROM numbers(?)`,
			repoUUID("repo-filler"), org, at, uint64(items))
		if interleaved {
			exec(`OPTIMIZE TABLE work_items FINAL`)
		}
	}
	addFiller("", blockerMemoryFillerItems)

	provider := findProvider(t, devhealthfacts.NewProviders(query), contextfabric.FactPullRequests)
	window := contractsv1TimeContext(ts(2026, 9, 1, 0, 0, 0), ts(2026, 9, 30, 23, 59, 59))
	var lastMark int64
	read := func() (statementMemory, contextfabric.FactProviderResult, error) {
		mark := serverNowMicros(t, ctx, direct)
		lastMark = mark
		result, err := provider.ReadFacts(ctx, storage.Principal{OrgID: org, RepositoryScopes: []string{"*"}}, contextfabric.FactQuery{
			Time: window, Kind: contextfabric.FactPullRequests, Subjects: []contextfabric.SubjectRef{teamSubject(teamID)},
		})
		// devhealthschema:not-a-production-replica the table names here select query_log rows of the statements under test; no schema is defined in this file
		measured := statementMemorySince(t, ctx, direct, statementFilter{Table: "team_project_ownership", QueryContains: "work_graph_issue_pr"}, mark)
		// The linked pull request reads join the sent link set and read no
		// ownership row; they are measured by their own text.
		for hash, peak := range statementMemorySince(t, ctx, direct, statementFilter{Table: "git_pull_requests", QueryContains: "lr.pr_repo_id"}, mark) {
			measured[hash] = peak
		}
		return measured, result, err
	}
	if _, _, err := read(); err != nil {
		t.Fatalf("warm-up ReadFacts: %v: %s", err, readFailureCause(err))
	}
	small, smallResult, smallErr := read()
	smallBytes := projectReachedReadBytes(t, ctx, direct, lastMark)
	smallAmbiguousBytes := teamAmbiguousCandidatesReadBytes(t, ctx, direct, lastMark)
	smallCandidates := takeTeamLinkCandidatesPeak(t, ctx, direct, lastMark, small)
	addFiller("more-", blockerMemoryMoreFillerItems)
	large, largeResult, largeErr := read()
	largeBytes := projectReachedReadBytes(t, ctx, direct, lastMark)
	largeAmbiguousBytes := teamAmbiguousCandidatesReadBytes(t, ctx, direct, lastMark)
	largeCandidates := takeTeamLinkCandidatesPeak(t, ctx, direct, lastMark, large)
	t.Logf("read_bytes of the project-reached statements: %d at %d filler work items, %d at %d", smallBytes, blockerMemoryFillerItems, largeBytes, blockerMemoryFillerItems+blockerMemoryMoreFillerItems)
	// The reach read and the linked pull request read run on every read.
	assertStatementMemoryFollowsEvidence(t, ctx, direct, "team project-reached repository statements", small, large, 2)
	t.Logf("CANDIDATES team link candidate statement peak %d bytes at %d filler work items, %d at %d (interleaved %v, bound %d)", smallCandidates, blockerMemoryFillerItems, largeCandidates, blockerMemoryFillerItems+blockerMemoryMoreFillerItems, interleaved, teamLinkCandidatesInterleavedBound)
	if interleaved {
		if !teamLinkCandidatesWithinBound(largeCandidates) {
			t.Errorf("team link candidate statement peaked at %d bytes at the large interleaved organization, want at most %d", largeCandidates, teamLinkCandidatesInterleavedBound)
		}
		if teamLinkCandidatesWithinBound(teamLinkCandidatesInterleavedBound + 1) {
			t.Errorf("control: a peak 1 byte over the %d-byte bound passed the team link candidate row", teamLinkCandidatesInterleavedBound)
		}
		t.Logf("AMBIGUOUS statement read_bytes %d at %d filler work items, %d at %d (bound %d)", smallAmbiguousBytes, blockerMemoryFillerItems, largeAmbiguousBytes, blockerMemoryFillerItems+blockerMemoryMoreFillerItems, teamAmbiguousCandidatesInterleavedReadBound)
		if !teamAmbiguousCandidatesReadWithinBound(largeAmbiguousBytes) {
			t.Errorf("the ambiguous candidate statement read %d bytes at the large interleaved organization, want at most %d", largeAmbiguousBytes, teamAmbiguousCandidatesInterleavedReadBound)
		}
		if teamAmbiguousCandidatesReadWithinBound(teamAmbiguousCandidatesInterleavedReadBound + 1) {
			t.Errorf("control: a read 1 byte over the %d-byte bound passed the ambiguous candidate row", teamAmbiguousCandidatesInterleavedReadBound)
		}
	}
	if smallBytes == 0 {
		t.Fatalf("read_bytes measurement did not happen: no project-reached statement logged at the smaller size")
	}
	if float64(largeBytes) > projectReachReadBytesSlope*float64(smallBytes) {
		t.Errorf("project-reached statements' read_bytes grew with the organization's work items: %d at the larger size, %d at the smaller, over the %.2fx slope", largeBytes, smallBytes, projectReachReadBytesSlope)
	}
	assertLinkRowsNarrowedWithIdenticalRows(t, ctx, query, direct, org, teamID)
	for _, read := range []struct {
		result contextfabric.FactProviderResult
		err    error
	}{{smallResult, smallErr}, {largeResult, largeErr}} {
		if read.err != nil {
			t.Fatalf("ReadFacts: %v: %s", read.err, readFailureCause(read.err))
		}
		fields := factFor(t, read.result, teamSubject(teamID)).Fields
		wantInt(t, fields, "project_reached_repository_count", 1)
		wantInt(t, fields, "pull_requests_opened_window", 2)
		rows := wantTableRows(t, fields, "repository_breakdown")
		if len(rows) != 1 {
			t.Fatalf("repository_breakdown has %d rows, want only the owned project's reached repository", len(rows))
		}
		if _, ok := rows[repoUUID("repo-reached")]; !ok {
			t.Fatalf("repository_breakdown lacks the reached repository: %v", rows)
		}
		tier := rows[repoUUID("repo-reached")]["link_tier"]
		if tier.String == nil || *tier.String != "heuristic" {
			t.Fatalf("link_tier = %v, want the weakest tier heuristic", tier)
		}
	}
}

// projectReachedReadBytes is the peak read_bytes of the SELECTs over
// team_project_ownership and work_graph_issue_pr logged after the mark.
// teamAmbiguousCandidatesReadWithinBound is that statement's absolute read row.
func teamAmbiguousCandidatesReadWithinBound(read uint64) bool {
	return read <= teamAmbiguousCandidatesInterleavedReadBound
}

// teamAmbiguousCandidatesReadBytes is the highest read of that statement. No
// statement logged is a measurement that did not happen.
func teamAmbiguousCandidatesReadBytes(t *testing.T, ctx context.Context, direct clickhousedriver.Conn, markMicros int64) uint64 {
	t.Helper()
	var statements, read uint64
	if err := direct.QueryRow(ctx, `SELECT count(), max(read_bytes) FROM system.query_log
WHERE `+queryLogSinceMark+` AND type IN ('QueryFinish', 'ExceptionWhileProcessing') AND query_kind = 'Select' AND position(query, ?) > 0`, markMicros, teamAmbiguousLinkCandidatesMarker).Scan(&statements, &read); err != nil {
		t.Fatalf("read query_log: %v", err)
	}
	if statements == 0 {
		t.Fatalf("the ambiguous candidate read was not measured (the measurement did not happen)")
	}
	return read
}

func projectReachedReadBytes(t *testing.T, ctx context.Context, direct clickhousedriver.Conn, markMicros int64) uint64 {
	t.Helper()
	if err := direct.Exec(ctx, `SYSTEM FLUSH LOGS`); err != nil {
		t.Fatalf("flush logs: %v", err)
	}
	var peak uint64
	if err := direct.QueryRow(ctx, `SELECT max(read_bytes) FROM system.query_log
WHERE `+queryLogSinceMark+` AND type IN ('QueryFinish', 'ExceptionWhileProcessing') AND query_kind = 'Select'
  AND has(tables, concat(currentDatabase(), '.team_project_ownership')) AND position(query, 'work_graph_issue_pr') > 0`, markMicros).Scan(&peak); err != nil {
		t.Fatalf("read query_log: %v", err)
	}
	return peak
}

// teamProjectLinkRowsSQL resolves the owned projects once and prunes the work
// item read from the named teams' ownership rows. The rows are the rows of the
// statement it replaced, and the statement's peak memory is lower. A single
// read of either form can peak a few MiB high, so each form is read three
// times warm, alternated, and the comparison uses each form's lowest read.
// The planted control puts the replaced statement in the narrowed slot: the
// same comparison must refuse it.
func assertLinkRowsNarrowedWithIdenticalRows(t *testing.T, ctx context.Context, query contextpacket.ClickHouseQueryClient, direct clickhousedriver.Conn, org, teamID string) {
	t.Helper()
	replaced, narrowed := devhealthfacts.TeamProjectLinkRowsTwoPassSQLForTest(), devhealthfacts.TeamProjectLinkRowsSQLForTest()
	if lower, line := linkRowsLowerOnLowestOfThree(t, ctx, query, direct, org, teamID, replaced, narrowed); !lower {
		t.Errorf("narrowed statement not under the statement it replaced: %s", line)
	} else {
		t.Logf("MEMORY team project link rows: %s", line)
	}
	if lower, line := linkRowsLowerOnLowestOfThree(t, ctx, query, direct, org, teamID, replaced, replaced); lower {
		t.Errorf("planted control: the replaced statement passed as narrowed against itself, so the comparison cannot tell a narrower statement: %s", line)
	} else {
		t.Logf("MEMORY team project link rows planted control (replaced statement in the narrowed slot) refused: %s", line)
	}
}

// linkRowsLowerOnLowestOfThree reads both statements once unmeasured, then
// three times each, alternated, and reports whether the lowest read of after
// is under linkRowsNarrowedMargin of the lowest read of before. Both
// statements must return the same rows on every read.
func linkRowsLowerOnLowestOfThree(t *testing.T, ctx context.Context, query contextpacket.ClickHouseQueryClient, direct clickhousedriver.Conn, org, teamID, before, after string) (bool, string) {
	t.Helper()
	runLinkRows(t, ctx, query, direct, org, teamID, "link-rows-before", before)
	runLinkRows(t, ctx, query, direct, org, teamID, "link-rows-after", after)
	var rows int
	var befores, afters []uint64
	for range 3 {
		beforeRows, peak := runLinkRows(t, ctx, query, direct, org, teamID, "link-rows-before", before)
		befores = append(befores, peak)
		afterRows, peak := runLinkRows(t, ctx, query, direct, org, teamID, "link-rows-after", after)
		afters = append(afters, peak)
		if len(beforeRows) == 0 || !slices.Equal(beforeRows, afterRows) {
			t.Fatalf("link rows differ: before %v, after %v", beforeRows, afterRows)
		}
		rows = len(afterRows)
	}
	bound := uint64(linkRowsNarrowedMargin * float64(slices.Min(befores)))
	line := fmt.Sprintf("before lowest %d highest %d bytes (reads %v), after lowest %d highest %d bytes (reads %v), bound under %d bytes (%.2f of the before lowest), %d rows",
		slices.Min(befores), slices.Max(befores), befores, slices.Min(afters), slices.Max(afters), afters, bound, linkRowsNarrowedMargin, rows)
	return slices.Min(afters) < bound, line
}

// Two identity edge cases the narrowed statement must keep exactly as the
// statement it replaced: a project key that resolves to two projects owns
// nothing (key_resolution_count), while the ids of those same projects still
// match; and a project whose id is the empty string is a real identity value: the
// ownership arm matches it, the identity resolution gives it the join key "",
// and an issue with no project id is then one of its issues. The narrowed
// statement must return exactly the rows of the statement it replaced.
func assertIdentityEdgeCaseLinkRowsIdentical(t *testing.T, ctx context.Context, query contextpacket.ClickHouseQueryClient, direct clickhousedriver.Conn) {
	t.Helper()
	const org, teamID = "c1d2e3f4-5a6b-4c7d-8e9f-0a1b2c3d4e5f", "team-empty-id"
	at := ts(2026, 9, 29, 0, 0, 0)
	exec := func(statement string, args ...any) {
		t.Helper()
		if err := direct.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("seed: %v\n%s", err, statement)
		}
	}
	exec(`INSERT INTO repos (id, org_id, repo, provider, last_synced) VALUES (?,?,?,?,?)`, repoUUID("repo-empty-id"), org, "acme/repo-empty-id", "github", at)
	exec(`INSERT INTO teams (id, name, description, updated_at, org_id, provider, project_keys, is_active, last_synced) VALUES (?, ?, NULL, ?, ?, ?, [], ?, ?)`,
		teamID, teamID, at, org, "linear", uint8(1), at)
	exec(`INSERT INTO projects (id, org_id, provider, project_key, name, is_active, state, url, updated_at, last_synced) VALUES (?,?,?,?,?,?,?,?,?, ?)`,
		"", org, "linear", nil, "empty id", uint8(1), "active", "", at, at)
	exec(`INSERT INTO team_project_ownership (org_id, provider, team_id, project_id, project_key, source, valid_from, valid_to, updated_at, last_synced) VALUES (?,?,?,?,?,?,?,?,?, ?)`,
		org, "linear", teamID, "", nil, "native", ts(2026, 1, 1, 0, 0, 0), nil, at, at)
	exec(`INSERT INTO work_items (work_item_id, repo_id, org_id, title, status, url, updated_at, parent_id, provider, project_id, completed_at) VALUES (?, ?, ?, ?, 'open', '', ?, '', 'linear', '', NULL)`,
		"i-empty-id", repoUUID("repo-empty-id"), org, "title", at)
	exec(`INSERT INTO git_pull_requests (repo_id, org_id, number, title, state, last_synced, created_at, merged_at, closed_at, head_branch, body) VALUES (?,?,?,?,?,?,?,NULL,NULL,?,?)`,
		repoUUID("repo-empty-id"), org, uint32(7), "pr", "open", at, at, "feature", "")
	exec(`INSERT INTO work_graph_issue_pr (repo_id, work_item_id, pr_number, confidence, provenance, evidence, last_synced, org_id) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		repoUUID("repo-empty-id"), "i-empty-id", uint32(7), float32(1), "native", "", at, org)
	for _, id := range []string{"dup-a", "dup-b"} {
		exec(`INSERT INTO projects (id, org_id, provider, project_key, name, is_active, state, url, updated_at, last_synced) VALUES (?,?,?,?,?,?,?,?,?, ?)`,
			id, org, "linear", "DUPKEY", id, uint8(1), "active", "", at, at)
	}
	exec(`INSERT INTO team_project_ownership (org_id, provider, team_id, project_id, project_key, source, valid_from, valid_to, updated_at, last_synced) VALUES (?,?,?,?,?,?,?,?,?, ?)`,
		org, "linear", teamID, "dup-a", "DUPKEY", "native", ts(2026, 1, 1, 0, 0, 0), nil, at, at)
	for _, item := range []struct {
		id, project string
		number      uint32
	}{{"i-dup-key", "DUPKEY", 8}, {"i-dup-id", "dup-a", 9}} {
		exec(`INSERT INTO work_items (work_item_id, repo_id, org_id, title, status, url, updated_at, parent_id, provider, project_id, completed_at) VALUES (?, ?, ?, ?, 'open', '', ?, '', 'linear', ?, NULL)`,
			item.id, repoUUID("repo-empty-id"), org, "title", at, item.project)
		exec(`INSERT INTO git_pull_requests (repo_id, org_id, number, title, state, last_synced, created_at, merged_at, closed_at, head_branch, body) VALUES (?,?,?,?,?,?,?,NULL,NULL,?,?)`,
			repoUUID("repo-empty-id"), org, item.number, "pr", "open", at, at, "feature", "")
		exec(`INSERT INTO work_graph_issue_pr (repo_id, work_item_id, pr_number, confidence, provenance, evidence, last_synced, org_id) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			repoUUID("repo-empty-id"), item.id, item.number, float32(1), "native", "", at, org)
	}
	beforeRows, _ := runLinkRows(t, ctx, query, direct, org, teamID, "link-rows-empty-before", devhealthfacts.TeamProjectLinkRowsTwoPassSQLForTest())
	afterRows, _ := runLinkRows(t, ctx, query, direct, org, teamID, "link-rows-empty-after", devhealthfacts.TeamProjectLinkRowsSQLForTest())
	if len(beforeRows) != 2 || !slices.Equal(beforeRows, afterRows) {
		t.Fatalf("identity edge case link rows differ: before %v, after %v, want the empty-id row and the dup-a id row, and no row for the ambiguous key, in both", beforeRows, afterRows)
	}
	for _, row := range afterRows {
		if strings.Contains(row, "i-dup-key") {
			t.Fatalf("a project key resolving to two projects reached an issue: %v", afterRows)
		}
	}
}

// takeTeamLinkCandidatesPeak removes the team link candidate statement from
// measured and returns its peak. Its memory follows the granules that hold the
// linked ids, not the organization, so it leaves the slope pairs for its own
// absolute row.
func takeTeamLinkCandidatesPeak(t *testing.T, ctx context.Context, direct clickhousedriver.Conn, markMicros int64, measured statementMemory) uint64 {
	t.Helper()
	rows, err := direct.Query(ctx, `SELECT DISTINCT normalized_query_hash FROM system.query_log
WHERE `+queryLogSinceMark+` AND type IN ('QueryFinish', 'ExceptionBeforeStart', 'ExceptionWhileProcessing') AND query_kind = 'Select' AND position(query, ?) > 0`, markMicros, teamLinkCandidatesMarker)
	if err != nil {
		t.Fatalf("read query_log: %v", err)
	}
	defer rows.Close()
	var peak uint64
	found := 0
	for rows.Next() {
		var hash uint64
		if err := rows.Scan(&hash); err != nil {
			t.Fatalf("scan query_log: %v", err)
		}
		if p, ok := measured[hash]; ok {
			peak = max(peak, p)
			delete(measured, hash)
			found++
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read query_log rows: %v", err)
	}
	if found == 0 {
		t.Fatalf("team link candidate statement not measured (the measurement did not happen)")
	}
	return peak
}

func runLinkRows(t *testing.T, ctx context.Context, query contextpacket.ClickHouseQueryClient, direct clickhousedriver.Conn, org, teamID, marker, rows string) ([]string, uint64) {
	t.Helper()
	statement := "SELECT /* " + marker + " */ team_id, work_item_id, toString(pr_repo_id), toInt64(pr_number), toInt64(link_rank) FROM " + rows + " AS lr ORDER BY team_id, work_item_id, toString(pr_repo_id), pr_number, link_rank"
	mark := serverNowMicros(t, ctx, direct)
	if strings.Contains(rows, devhealthfacts.TeamLinkCandidatesTableName) {
		sent, err := devhealthfacts.TeamLinkCandidatesContextForTest(ctx, query, org, []string{teamID})
		if err != nil {
			t.Fatalf("%s: team link candidates: %v", marker, err)
		}
		ctx = sent
	}
	var out []string
	err := readers.QueryOrgScopedNamed(ctx, query, "TeamProjectLinkRows", statement, org, []string{teamID}, func(row contextpacket.ClickHouseRowScanner) error {
		var team, item, repo string
		var number, rank int64
		if err := row.Scan(&team, &item, &repo, &number, &rank); err != nil {
			return err
		}
		out = append(out, fmt.Sprint(team, "|", item, "|", repo, "|", number, "|", rank))
		return nil
	})
	if err != nil {
		t.Fatalf("%s: %v", marker, err)
	}
	var worst uint64
	for _, bytes := range statementMemorySince(t, ctx, direct, statementFilter{Table: "team_project_ownership", QueryContains: "work_graph_issue_pr"}, mark) {
		if bytes > worst {
			worst = bytes
		}
	}
	if worst == 0 {
		t.Fatalf("%s: memory measurement did not happen", marker)
	}
	return out, worst
}
