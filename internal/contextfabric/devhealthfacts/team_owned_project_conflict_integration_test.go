package devhealthfacts_test

import (
	"context"
	"fmt"
	"sort"
	"testing"
	"time"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/devhealthfacts"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/devhealthschema"
	"github.com/full-chaos/dev-health-acr/internal/storage"
)

const teamReachConflictOrgID = "org-team-reach-conflict"

// An ownership row whose project_id names one project and whose project_key
// names another asserts at most one of the two ownerships, and nothing in the
// row says which. A team scope reaches neither project through it (fail
// closed), so the team reaches neither project's linked repository. Controls:
// a row whose two columns name the same project, and a row whose project_id
// names nothing while its project_key names a project, still reach.
func TestScopeExpander_TeamToRepository_ConflictingOwnershipIdentityReachesNoProject(t *testing.T) {
	ctx := context.Background()
	query, direct := newChaos4099ScopeExpanderClient(t, ctx)
	at := time.Now().UTC()
	for _, statement := range devhealthschema.DDL("teams", "work_items", "work_item_team_attributions", "repos", "git_pull_requests", "git_pull_request_reviews", "projects", "team_project_ownership", "team_repo_ownership", "work_graph_issue_pr") {
		if err := direct.Exec(ctx, statement); err != nil {
			t.Fatalf("create table: %v\n%s", err, statement)
		}
	}
	mustSeed := func(label, statement string, args ...any) {
		t.Helper()
		if err := direct.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("seed %s: %v", label, err)
		}
	}
	repoID := func(providerIndex, project int) string {
		return fmt.Sprintf("%08x-0000-4000-8000-%012x", providerIndex+1, project+1)
	}
	providers := []string{"github", "gitlab", "jira", "linear"}
	for i, provider := range providers {
		// Projects a..d, each with one issue whose pull request lives in the
		// project's own repository.
		for n, name := range []string{"a", "b", "c", "d"} {
			projectID := provider + "-p" + name
			mustSeed("project "+projectID, `INSERT INTO projects (id, org_id, name, project_key, provider, state, url, is_active, updated_at, last_synced) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				projectID, teamReachConflictOrgID, projectID, "grp/"+projectID, provider, "", "", uint8(1), at, at)
			mustSeed("repo "+projectID, `INSERT INTO repos (id, org_id, repo, provider, last_synced) VALUES (?, ?, ?, ?, ?)`,
				repoID(i, n), teamReachConflictOrgID, "acme/"+projectID, provider, at)
			issue := "wi-" + projectID
			mustSeed("issue "+issue, `INSERT INTO work_items (work_item_id, repo_id, org_id, title, status, url, parent_id, provider, project_id, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				issue, repoID(i, n), teamReachConflictOrgID, "issue "+issue, "open", "", "", provider, projectID, at)
			seedIssueLink(t, ctx, direct, teamReachConflictOrgID, issue, repoID(i, n), uint32(n+1), "native", at)
		}
		for _, o := range []struct {
			team, ref string
			key       any
		}{
			{provider + "-conflict", provider + "-pa", "grp/" + provider + "-pb"},
			{provider + "-same", provider + "-pc", "grp/" + provider + "-pc"},
			{provider + "-fallback", provider + "-no-such-project", "grp/" + provider + "-pd"},
		} {
			mustSeed("team "+o.team, `INSERT INTO teams (id, name, description, updated_at, org_id, provider, native_team_key, is_active, last_synced) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				o.team, o.team, "", at, teamReachConflictOrgID, provider, o.team, uint8(1), at)
			mustSeed("ownership "+o.team, `INSERT INTO team_project_ownership (org_id, provider, team_id, project_id, project_key, source, valid_from, valid_to, updated_at, last_synced) VALUES (?,?,?,?,?,?,?,?,?, ?)`,
				teamReachConflictOrgID, provider, o.team, o.ref, o.key, "native", at.Add(-time.Hour), nil, at, at)
		}
	}

	expander := devhealthfacts.NewScopeExpander(query)
	for i, provider := range providers {
		for _, c := range []struct {
			team string
			want []string
		}{
			{provider + "-conflict", nil},
			{provider + "-same", []string{"repository:" + repoID(i, 2)}},
			{provider + "-fallback", []string{"repository:" + repoID(i, 3)}},
		} {
			t.Run(c.team, func(t *testing.T) {
				result, err := expander.ExpandFactScope(ctx, contextfabric.FactScopeExpansionRequest{
					Principal:       storage.Principal{OrgID: teamReachConflictOrgID, RepositoryScopes: []string{"*"}},
					RequirementKind: contextfabric.FactMetrics,
					Origins:         []contextfabric.SubjectRef{{Kind: contextfabric.SubjectTeam, CanonicalID: "team:" + c.team, Label: c.team}},
					Policy:          contextfabric.FactScopePolicyTeamPrimaryAttributionRepository,
					TargetKind:      contextfabric.SubjectRepository,
					Limit:           20,
				})
				if err != nil {
					t.Fatalf("ExpandFactScope: %v", err)
				}
				var got []string
				for _, target := range result.Targets {
					got = append(got, target.CanonicalID)
				}
				sort.Strings(got)
				if fmt.Sprint(got) != fmt.Sprint(c.want) {
					t.Errorf("targets = %v, want %v", got, c.want)
				}
			})
		}
	}
}
