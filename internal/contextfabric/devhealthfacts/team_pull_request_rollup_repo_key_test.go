package devhealthfacts_test

import (
	"context"
	"strings"
	"testing"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/devhealthfacts"
	"github.com/full-chaos/dev-health-acr/internal/storage"
)

const rollupRepoKeyMatch = "GROUP BY repo_id\nORDER BY repo_id"

// The statements that filter git_pull_requests by repository compare the
// typed column, so ClickHouse can use the (org_id, repo_id, number) key. A
// toString() wrap on the column makes the read follow the organization.
func TestTeamPullRequestRollupFiltersTheTypedRepositoryColumn(t *testing.T) {
	const repoID = "00000000-0000-4000-8000-000000000051"
	client := &fakeClient{tables: []fakeTable{
		{match: "SELECT team_id, repo_key, any(repo_full_name) FROM", rows: [][]any{{"CHAOS", repoID, "acme/owned"}}},
		{match: rollupRepoKeyMatch, rows: [][]any{{repoID, int64(7), int64(4), int64(2)}}},
	}}
	provider := findProvider(t, devhealthfacts.NewProviders(client), contextfabric.FactPullRequests)
	result, err := provider.ReadFacts(context.Background(), storage.Principal{OrgID: "org-1"}, contextfabric.FactQuery{
		Time: contextfabric.TimeContext{Axis: contextfabric.TemporalCurrent}, Kind: contextfabric.FactPullRequests,
		Subjects: []contextfabric.SubjectRef{teamSubject("CHAOS")},
	})
	if err != nil {
		t.Fatalf("ReadFacts: %v", err)
	}
	var rollup *capturedQuery
	for i := range client.queries {
		if strings.Contains(client.queries[i].statement, rollupRepoKeyMatch) {
			rollup = &client.queries[i]
		}
	}
	if rollup == nil {
		t.Fatalf("no ReadTeamPullRequestRollup statement was sent")
	}
	if strings.Contains(rollup.statement, "toString(repo_id) IN") {
		t.Errorf("rollup filters toString(repo_id) IN ids, so the repo_id key is unused:\n%s", rollup.statement)
	}
	if !strings.Contains(rollup.statement, "repo_id IN (SELECT toUUIDOrZero(id) FROM (SELECT arrayJoin({ids:Array(String)}) AS id))") {
		t.Errorf("rollup does not compare the typed repo_id column:\n%s", rollup.statement)
	}
	var ids []string
	for _, binding := range rollup.bindings {
		if binding.Name == "ids" {
			ids, _ = binding.Value.([]string)
		}
	}
	if len(ids) != 1 || ids[0] != repoID {
		t.Errorf("ids binding = %v, want [%s]", ids, repoID)
	}
	if len(result.Facts) != 1 {
		t.Fatalf("facts = %d (state %q, reason %q), want 1", len(result.Facts), result.State, result.Reason)
	}
	fields := result.Facts[0].Fields
	wantInt(t, fields, "pull_requests_opened_window", 7)
	wantInt(t, fields, "pull_requests_merged_window", 4)
	wantInt(t, fields, "pull_requests_closed_unmerged_window", 2)
}

// The scope expander's pull request listing keeps its rows and order and
// filters the typed repo_id column.
func TestScopeExpanderPullRequestListingFiltersTheTypedRepositoryColumn(t *testing.T) {
	const repoID = "22222222-2222-2222-2222-222222222222"
	client := &fakeClient{tables: []fakeTable{
		{match: "argMin(source, source_rank)", rows: [][]any{{repoID, "example-org/repo", "team_repo_ownership", "CHAOS", []string{"CHAOS"}}}},
		{match: "FROM git_pull_requests AS p FINAL", rows: [][]any{{repoID, uint32(1)}, {repoID, uint32(2)}}},
	}}
	result, err := devhealthfacts.NewScopeExpander(client).ExpandFactScope(context.Background(), contextfabric.FactScopeExpansionRequest{
		Principal:       storage.Principal{OrgID: "org-listing", RepositoryScopes: []string{"*"}},
		RequirementKind: contextfabric.FactPullRequests,
		Origins:         []contextfabric.SubjectRef{teamSubject("CHAOS")},
		Policy:          contextfabric.FactScopePolicyTeamPrimaryAttributionPullRequest,
		TargetKind:      contextfabric.SubjectPullRequest,
		Limit:           5,
	})
	if err != nil {
		t.Fatalf("ExpandFactScope: %v", err)
	}
	if len(result.Targets) != 2 {
		t.Fatalf("targets = %d, want 2", len(result.Targets))
	}
	var listing string
	for _, query := range client.queries {
		if strings.Contains(query.statement, "FROM git_pull_requests AS p FINAL") {
			listing = query.statement
		}
	}
	if listing == "" {
		t.Fatalf("no pull request listing statement was sent")
	}
	if strings.Contains(listing, "toString(p.repo_id) IN") {
		t.Errorf("listing filters toString(p.repo_id) IN ids, so the repo_id key is unused:\n%s", listing)
	}
	if !strings.Contains(listing, "p.repo_id IN (SELECT toUUIDOrZero(id) FROM (SELECT arrayJoin({repo_ids:Array(String)}) AS id))") {
		t.Errorf("listing does not compare the typed p.repo_id column:\n%s", listing)
	}
}
