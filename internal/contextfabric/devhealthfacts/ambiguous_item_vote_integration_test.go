package devhealthfacts_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric/devhealthfacts"
)

// The owning-team evidence vote resolves an evidence ref through
// work_item_team_attributions keyed on work_item_id alone: an evidence ref
// carries no repository. An id whose primary rows sit under two repositories
// and name two teams cannot say which item it means, so it gives no vote
// (fail closed); before, the larger team id took the tie and the unit counted
// toward that team's project. Controls: an id under one repository votes, and
// two primary teams on one repository's item keep the tie-break.
func seedAmbiguousItemVote(t *testing.T, ctx context.Context, exec func(label, statement string, args ...any), orgID string) {
	t.Helper()
	at := ts(2026, 3, 2, 0, 0, 0)
	for _, team := range []string{"team-a", "team-b"} {
		project := "proj-" + team[len("team-"):]
		repo := "repo-" + team[len("team-"):]
		exec("team "+team, `INSERT INTO teams (id, name, description, updated_at, org_id, provider, project_keys, is_active, last_synced) VALUES (?, ?, NULL, ?, ?, ?, [], ?, ?)`,
			team, team, at, orgID, "linear", uint8(1), at)
		exec("project "+project, `INSERT INTO projects (id, org_id, provider, project_key, name, is_active, state, url, updated_at, last_synced) VALUES (?,?,?,?,?,?,?,?,?, ?)`,
			project, orgID, "linear", nil, project, uint8(1), "active", "", at, at)
		exec("ownership "+project, `INSERT INTO team_project_ownership (org_id, provider, team_id, project_id, project_key, source, valid_from, valid_to, updated_at, last_synced) VALUES (?,?,?,?,?,?,?,?,?, ?)`,
			orgID, "linear", team, project, nil, "native", at, nil, at, at)
		exec("repo "+repo, `INSERT INTO repos (id, org_id, repo, provider, last_synced) VALUES (?,?,?,?,?)`,
			repoUUID(repo), orgID, "acme/"+repo, "github", at)
		exec("repo ownership "+repo, `INSERT INTO team_repo_ownership (org_id, provider, team_id, repo_id, repo_full_name, match_type, source, is_primary, specificity, priority, valid_from, valid_to, updated_at) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			orgID, "linear", team, repoUUID(repo), "acme/"+repo, "exact", "native", uint8(1), uint16(100), int32(0), at, nil, at)
		// A repo-linked unit, so the project serves a roll-up row.
		exec("counted unit "+repo, `INSERT INTO work_unit_investments (work_unit_id, from_ts, to_ts, repo_id, effort_value, theme_distribution_json, subcategory_distribution_json, structural_evidence_json, computed_at, org_id) VALUES (?,?,?,?,?,?,?,?,?,?)`,
			"wu-counted-"+repo, at, at, repoUUID(repo), 1.0, map[string]float64{"feature_delivery": 1.0}, map[string]float64{}, "{}", at, orgID)
	}
	attribute := func(repo, item, team string) {
		exec("attribution "+item+" "+team, `INSERT INTO work_item_team_attributions (org_id, repo_id, work_item_id, team_id, team_name, source, is_primary, confidence, computed_at) VALUES (?,?,?,?,?,?,?,?,?)`,
			orgID, repoUUID(repo), item, team, team, "linked_issue", uint8(1), "high", at)
	}
	evidenceUnit := func(id, item string) {
		exec("evidence unit "+id, `INSERT INTO work_unit_investments (work_unit_id, from_ts, to_ts, effort_value, theme_distribution_json, subcategory_distribution_json, structural_evidence_json, computed_at, org_id) VALUES (?,?,?,?,?,?,?,?,?)`,
			id, at, at, 1.0, map[string]float64{"operational": 1.0}, map[string]float64{}, fmt.Sprintf(`{"issues":["%s"],"prs":[]}`, item), at, orgID)
	}
	attribute("repo-a", "linear:AMB-1", "team-a")
	attribute("repo-b", "linear:AMB-1", "team-b")
	evidenceUnit("wu-ambiguous", "linear:AMB-1")
	attribute("repo-a", "linear:CLEAN-1", "team-a")
	evidenceUnit("wu-clean", "linear:CLEAN-1")
	attribute("repo-a", "linear:TWO-1", "team-a")
	attribute("repo-a", "linear:TWO-1", "team-b")
	evidenceUnit("wu-two-primary", "linear:TWO-1")
}

func TestProjectRollupAmbiguousItemIDGivesNoVoteAgainstRealClickHouse(t *testing.T) {
	ctx := context.Background()
	query, direct := newCHAOS3780IntegrationClient(t, ctx)
	createCHAOS5930Tables(t, ctx, direct)
	const orgID = "org-ambiguous-item-vote"
	seedAmbiguousItemVote(t, ctx, func(label, statement string, args ...any) {
		t.Helper()
		if err := direct.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("seed %s: %v", label, err)
		}
	}, orgID)
	ids := []string{"linear:proj-a", "linear:proj-b"}
	// proj-a: wu-clean. proj-b: wu-two-primary (team-b takes the tie). The
	// ambiguous unit counts toward neither.
	want := map[string]uint64{"linear:proj-a": 1, "linear:proj-b": 1}
	check := func(t *testing.T, rows []rollupRow) {
		t.Helper()
		got := map[string]uint64{}
		for _, r := range rows {
			got[r.Key] = r.Excluded
		}
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("work units without a repo link = %v, want %v (an id two teams hold under two repositories gives no vote)", got, want)
		}
	}
	t.Run("phased evidence arm", func(t *testing.T) {
		check(t, runRollupPhased(t, ctx, query, orgID, ids, devhealthfacts.ProjectMixWindow{}))
	})
	t.Run("single statement", func(t *testing.T) {
		check(t, runRollupStatement(t, ctx, query, "ProjectRollup", devhealthfacts.ProjectRollupStatement(devhealthfacts.ProjectMixWindow{}), orgID, ids, devhealthfacts.ProjectMixWindow{}))
	})
}
