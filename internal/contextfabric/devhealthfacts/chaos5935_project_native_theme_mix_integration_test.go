package devhealthfacts_test

// CHAOS-5935: a project's investment theme mix attributed through its OWN
// work items, beside the owning-team roll-up. These tests execute
// InvestmentProvider.ReadFacts against a real ClickHouse over seeded
// projects, work items, ownership and work_unit_investments rows, and read
// back which source the served fact carries.

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/devhealthfacts"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/devhealthschema"
	"github.com/full-chaos/dev-health-acr/internal/storage"
)

func factString(t *testing.T, fact contextfabric.CanonicalFact, field string) string {
	t.Helper()
	value, ok := fact.Fields[field]
	if !ok || value.String == nil {
		t.Fatalf("field %q = %#v, want a string", field, value)
	}
	return *value.String
}

func TestQueryVersionMovedPastTheMultiPlacedExclusion(t *testing.T) {
	const prefix = "devhealthfacts.clickhouse.v"
	version, ok := strings.CutPrefix(devhealthfacts.QueryVersion, prefix)
	if !ok {
		t.Fatalf("QueryVersion = %q, want the %q<n> shape", devhealthfacts.QueryVersion, prefix)
	}
	if n, err := strconv.Atoi(version); err != nil || n < 15 {
		t.Fatalf("QueryVersion = %q: a candidate saved before project theme facts named their source (v14 and before, which excluded a multi-placed work item id) must not be served as though it did", devhealthfacts.QueryVersion)
	}
}

func TestProjectNativeThemeMixAgainstRealClickHouse(t *testing.T) {
	ctx := context.Background()
	query, direct := newCHAOS3780IntegrationClient(t, ctx)
	for _, statement := range devhealthschema.DDL(
		"projects", "teams", "team_project_ownership", "team_repo_ownership", "repos",
		"work_unit_investments", "work_unit_issue_size", "work_unit_supersessions", "work_unit_membership_runs", "work_unit_membership",
		"work_item_team_attributions",
		"work_items", "project_membership_transitions",
	) {
		if err := direct.Exec(ctx, statement); err != nil {
			t.Fatalf("create table: %v\n%s", err, statement)
		}
	}
	if err := direct.Exec(ctx, devhealthschema.ProjectMembershipPresenceViewDDL); err != nil {
		t.Fatalf("create view: %v", err)
	}
	providers := devhealthfacts.NewProviders(query)
	at := ts(2026, 9, 18, 0, 0, 0)

	exec := func(what, statement string, args ...any) {
		t.Helper()
		if err := direct.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("seed %s: %v", what, err)
		}
	}
	seedProject := func(id, orgID string) {
		exec("project "+id, `INSERT INTO projects (id, org_id, provider, project_key, name, is_active, state, url, updated_at, last_synced) VALUES (?,?,?,?,?,?,?,?,?, ?)`,
			id, orgID, "linear", nil, "Project "+id, uint8(1), "active", "", at, at)
	}
	seedOwnedRepo := func(orgID, projectID, teamID, repoLabel string) {
		exec("team "+teamID, `INSERT INTO teams (id, name, description, updated_at, org_id, provider, project_keys, is_active, last_synced) VALUES (?, ?, NULL, ?, ?, ?, [], ?, ?)`,
			teamID, teamID, at, orgID, "linear", uint8(1), at)
		exec("ownership "+teamID, `INSERT INTO team_project_ownership (org_id, provider, team_id, project_id, project_key, source, valid_from, valid_to, updated_at, last_synced) VALUES (?,?,?,?,?,?,?,?,?, ?)`,
			orgID, "linear", teamID, projectID, nil, "native", at, nil, at, at)
		exec("repo "+repoLabel, `INSERT INTO repos (id, org_id, repo, provider, last_synced) VALUES (?,?,?,?,?)`, repoUUID(repoLabel), orgID, "acme/"+repoLabel, "github", at)
		exec("repo ownership "+repoLabel, `INSERT INTO team_repo_ownership (org_id, provider, team_id, repo_id, repo_full_name, match_type, source, is_primary, specificity, priority, valid_from, valid_to, updated_at) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			orgID, "linear", teamID, repoUUID(repoLabel), "acme/"+repoLabel, "exact", "native", uint8(1), uint16(100), int32(0), at, nil, at)
	}
	seedItem := func(orgID, itemID, projectID string) {
		exec("work item "+itemID, `INSERT INTO work_items (repo_id, work_item_id, provider, title, type, status, project_key, project_id, native_team_key, project_name, created_at, updated_at, completed_at, parent_id, url, last_synced, org_id) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			"00000000-0000-0000-0000-000000000000", itemID, "linear", "title", "issue", "open", "", projectID, "", "", at, at, nil, "", "", at, orgID)
	}
	seedItemInRepo := func(orgID, itemID, projectID, repoID string) {
		exec("work item "+itemID+" in "+repoID, `INSERT INTO work_items (repo_id, work_item_id, provider, title, type, status, project_key, project_id, native_team_key, project_name, created_at, updated_at, completed_at, parent_id, url, last_synced, org_id) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			repoID, itemID, "linear", "title", "issue", "open", "", projectID, "", "", at, at, nil, "", "", at, orgID)
	}
	seedRepoUnit := func(orgID, id, repoLabel string, effort float64, themes map[string]float64) {
		exec("repo unit "+id, `INSERT INTO work_unit_investments (work_unit_id, from_ts, to_ts, repo_id, effort_value, theme_distribution_json, subcategory_distribution_json, structural_evidence_json, computed_at, org_id) VALUES (?,?,?,?,?,?,?,?,?,?)`,
			id, at, at, repoUUID(repoLabel), effort, themes, map[string]float64{}, "{}", at, orgID)
	}
	seedIssueUnit := func(orgID, id string, effort float64, themes map[string]float64, issues ...string) {
		evidence := `{"issues":[`
		for i, issue := range issues {
			if i > 0 {
				evidence += ","
			}
			evidence += fmt.Sprintf("%q", issue)
		}
		evidence += `],"prs":[]}`
		exec("issue unit "+id, `INSERT INTO work_unit_investments (work_unit_id, from_ts, to_ts, effort_value, theme_distribution_json, subcategory_distribution_json, structural_evidence_json, computed_at, org_id) VALUES (?,?,?,?,?,?,?,?,?)`,
			id, at, at, effort, themes, map[string]float64{}, evidence, at, orgID)
	}
	read := func(orgID string, projects ...string) map[string]contextfabric.CanonicalFact {
		t.Helper()
		subjects := make([]contextfabric.SubjectRef, len(projects))
		for i, project := range projects {
			subjects[i] = projectSubject("linear", project)
		}
		provider := findProvider(t, providers, contextfabric.FactInvestment)
		result, err := provider.ReadFacts(ctx, storage.Principal{OrgID: orgID}, contextfabric.FactQuery{
			Time: investmentAllHistory(), Kind: contextfabric.FactInvestment, Subjects: subjects,
		})
		if err != nil {
			t.Fatalf("ReadFacts: %v", err)
		}
		out := map[string]contextfabric.CanonicalFact{}
		for _, fact := range result.Facts {
			if _, dup := out[fact.Subject.Label]; dup {
				t.Fatalf("two facts for %s: %#v", fact.Subject.Label, result.Facts)
			}
			out[fact.Subject.Label] = fact
		}
		return out
	}
	absent := func(t *testing.T, fact contextfabric.CanonicalFact, fields ...string) {
		t.Helper()
		for _, field := range fields {
			if _, has := fact.Fields[field]; has {
				t.Errorf("field %q present: %#v", field, fact.Fields[field])
			}
		}
	}

	t.Run("native_mix_replaces_the_rollup_and_moves_its_population_aside", func(t *testing.T) {
		const org = "org-native"
		seedProject("proj-n", org)
		seedOwnedRepo(org, "proj-n", "team-n", "repo-n")
		seedRepoUnit(org, "wu-rollup", "repo-n", 100, map[string]float64{"feature_delivery": 1.0})
		seedItem(org, "linear:N-1", "proj-n")
		seedIssueUnit(org, "wu-native", 10, map[string]float64{"operational": 1.0}, "linear:N-1")

		fact := read(org, "proj-n")["proj-n"]
		if got := factString(t, fact, "investment_mix_source"); got != "project_native" {
			t.Fatalf("investment_mix_source = %q, want project_native", got)
		}
		if got := factNumber(t, fact, "theme_operational"); got != 1.0 {
			t.Errorf("theme_operational = %v, want 1.0 (the roll-up's feature_delivery effort must not leak in)", got)
		}
		if got := factNumber(t, fact, "theme_feature_delivery"); got != 0.0 {
			t.Errorf("theme_feature_delivery = %v, want 0", got)
		}
		if got := factInt(t, fact, "work_unit_count"); got != 1 {
			t.Errorf("work_unit_count = %d, want the native population 1", got)
		}
		if got := factInt(t, fact, "effort_unit_count"); got != 1 {
			t.Errorf("effort_unit_count = %d, want 1", got)
		}
		if got := factInt(t, fact, "spanning_unit_count"); got != 0 {
			t.Errorf("spanning_unit_count = %d, want 0", got)
		}
		if got := factInt(t, fact, "owning_team_rollup_work_unit_count"); got != 1 {
			t.Errorf("owning_team_rollup_work_unit_count = %d, want the roll-up's own population 1", got)
		}
		if got := factString(t, fact, "rollup_basis"); got != "project_work_items_issue_evidence_work_unit_investments" {
			t.Errorf("rollup_basis = %q", got)
		}
		// CHAOS-12160: a project served its own mix carries no roll-up count
		// of its own units; work_unit_count is that count.
		absent(t, fact, "team_count", "repo_count", "work_units_without_repo_link", "project_own_work_unit_count")
	})

	t.Run("a_project_with_no_native_units_keeps_the_labelled_rollup", func(t *testing.T) {
		const org = "org-rollup-only"
		seedProject("proj-r", org)
		seedOwnedRepo(org, "proj-r", "team-r", "repo-r")
		seedRepoUnit(org, "wu-r", "repo-r", 40, map[string]float64{"quality": 1.0})

		fact := read(org, "proj-r")["proj-r"]
		if got := factString(t, fact, "investment_mix_source"); got != "owning_team_rollup" {
			t.Fatalf("investment_mix_source = %q, want owning_team_rollup", got)
		}
		if got := factNumber(t, fact, "theme_quality"); got != 1.0 {
			t.Errorf("theme_quality = %v, want 1.0", got)
		}
		absent(t, fact, "effort_unit_count", "spanning_unit_count", "owning_team_rollup_work_unit_count")
		if got := factInt(t, fact, "team_count"); got != 1 {
			t.Errorf("team_count = %d, want 1", got)
		}
		// CHAOS-12160: the disclosed roll-up names the project's own units
		// in the window, here none.
		if got := factInt(t, fact, "project_own_work_unit_count"); got != 0 {
			t.Errorf("project_own_work_unit_count = %d, want 0 (the project has no work unit of its own)", got)
		}
		if got := factInt(t, fact, "project_own_uncategorized_unit_count"); got != 0 {
			t.Errorf("project_own_uncategorized_unit_count = %d, want 0", got)
		}
	})

	// CHAOS-12181: a roll-up project whose own units in the window are all
	// evidence-gated counts them as its own, says how many are uncategorized,
	// and names them in the roll-up reason. On v258 it read 0 own units with
	// the reason of a project that has none.
	t.Run("a_project_whose_own_units_are_all_evidence_gated_counts_them", func(t *testing.T) {
		prior := map[string]float64{"feature_delivery": 0.2, "operational": 0.2, "maintenance": 0.2, "quality": 0.2, "risk": 0.2}
		seedGatedIssueUnit := func(orgID, id, status, issue string) {
			exec("gated issue unit "+id, `INSERT INTO work_unit_investments (work_unit_id, from_ts, to_ts, effort_value, theme_distribution_json, subcategory_distribution_json, structural_evidence_json, categorization_status, computed_at, org_id) VALUES (?,?,?,?,?,?,?,?,?,?)`,
				id, at, at, 1.0, prior, map[string]float64{}, fmt.Sprintf(`{"issues":[%q],"prs":[]}`, issue), status, at, orgID)
		}
		for _, c := range []struct {
			org, project string
			statuses     []string
		}{
			{"org-gated-insufficient", "proj-gi", []string{"insufficient_evidence", "insufficient_evidence"}},
			{"org-gated-notext", "proj-gn", []string{"no_text_sources"}},
		} {
			seedProject(c.project, c.org)
			seedOwnedRepo(c.org, c.project, "team-"+c.project, "repo-"+c.project)
			seedRepoUnit(c.org, "wu-rollup-"+c.project, "repo-"+c.project, 40, map[string]float64{"quality": 1.0})
			for i, status := range c.statuses {
				item := fmt.Sprintf("linear:%s-%d", c.project, i)
				seedItem(c.org, item, c.project)
				seedGatedIssueUnit(c.org, fmt.Sprintf("wu-gated-%s-%d", c.project, i), status, item)
			}
			subject := projectSubject("linear", c.project)
			result, err := findProvider(t, providers, contextfabric.FactInvestment).ReadFacts(ctx, storage.Principal{OrgID: c.org}, contextfabric.FactQuery{
				Time: investmentAllHistory(), Kind: contextfabric.FactInvestment, Subjects: []contextfabric.SubjectRef{subject},
			})
			if err != nil {
				t.Fatalf("%s: ReadFacts: %v", c.org, err)
			}
			if len(result.Facts) != 1 {
				t.Fatalf("%s: facts = %d, want 1", c.org, len(result.Facts))
			}
			fact := result.Facts[0]
			if got := factString(t, fact, "investment_mix_source"); got != "owning_team_rollup" {
				t.Fatalf("%s: investment_mix_source = %q, want owning_team_rollup (gated units carry no measurable work)", c.org, got)
			}
			gated := int64(len(c.statuses))
			if got := factInt(t, fact, "project_own_work_unit_count"); got != gated {
				t.Errorf("%s: project_own_work_unit_count = %d, want %d: the gated units are the project's own units in the window", c.org, got, gated)
			}
			if got := factInt(t, fact, "project_own_uncategorized_unit_count"); got != gated {
				t.Errorf("%s: project_own_uncategorized_unit_count = %d, want %d", c.org, got, gated)
			}
			if got := factInt(t, fact, "work_unit_count"); got != 1 {
				t.Errorf("%s: work_unit_count = %d, want the roll-up's 1", c.org, got)
			}
			reason := result.SubjectReasons[contextfabric.FactSubjectKey(subject)]
			want := fmt.Sprintf("the project has %d work units of its own in the window, %d of them uncategorized", gated, gated)
			if !strings.Contains(reason, want) {
				t.Errorf("%s: reason = %q, want it to name the gated units (%q)", c.org, reason, want)
			}
		}
	})

	t.Run("native_units_with_zero_persisted_effort_are_kept_and_weigh_one", func(t *testing.T) {
		const org = "org-zero-native"
		seedProject("proj-z", org)
		seedOwnedRepo(org, "proj-z", "team-z", "repo-z")
		seedRepoUnit(org, "wu-z-rollup", "repo-z", 25, map[string]float64{"risk": 1.0})
		seedItem(org, "linear:Z-1", "proj-z")
		seedIssueUnit(org, "wu-z-native", 0, map[string]float64{"operational": 1.0}, "linear:Z-1")

		fact := read(org, "proj-z")["proj-z"]
		if got := factString(t, fact, "investment_mix_source"); got != "project_native" {
			t.Fatalf("investment_mix_source = %q, want project_native (a unit with zero persisted effort is kept and weighs 1)", got)
		}
		if got := factNumber(t, fact, "theme_operational"); got != 1.0 {
			t.Errorf("theme_operational = %v, want the native unit's 1.0", got)
		}
		if got := factInt(t, fact, "effort_unit_count"); got != 1 {
			t.Errorf("effort_unit_count = %d, want 1", got)
		}
	})

	t.Run("a_zero_persisted_effort_rollup_still_discloses_its_population_beside_the_native_mix", func(t *testing.T) {
		const org = "org-zero-rollup"
		seedProject("proj-zr", org)
		seedOwnedRepo(org, "proj-zr", "team-zr", "repo-zr")
		seedRepoUnit(org, "wu-zr-rollup", "repo-zr", 0, map[string]float64{"risk": 1.0})
		seedItem(org, "linear:ZR-1", "proj-zr")
		seedIssueUnit(org, "wu-zr-native", 10, map[string]float64{"quality": 1.0}, "linear:ZR-1")

		fact := read(org, "proj-zr")["proj-zr"]
		if got := factString(t, fact, "investment_mix_source"); got != "project_native" {
			t.Fatalf("investment_mix_source = %q, want project_native", got)
		}
		if got := factInt(t, fact, "owning_team_rollup_work_unit_count"); got != 1 {
			t.Errorf("owning_team_rollup_work_unit_count = %d, want the displaced roll-up's 1 unit", got)
		}
		if got := factInt(t, fact, "work_unit_count"); got != 1 {
			t.Errorf("work_unit_count = %d, want the native population 1", got)
		}
	})

	t.Run("a_project_with_only_native_work_serves_a_standalone_native_fact", func(t *testing.T) {
		const org = "org-native-only"
		seedProject("proj-o", org)
		seedItem(org, "linear:O-1", "proj-o")
		seedIssueUnit(org, "wu-o", 8, map[string]float64{"maintenance": 0.5, "risk": 0.5}, "linear:O-1")

		fact := read(org, "proj-o")["proj-o"]
		if got := factString(t, fact, "investment_mix_source"); got != "project_native" {
			t.Fatalf("investment_mix_source = %q, want project_native", got)
		}
		if got := factNumber(t, fact, "theme_maintenance"); got != 0.5 {
			t.Errorf("theme_maintenance = %v, want 0.5", got)
		}
		absent(t, fact, "owning_team_rollup_work_unit_count", "team_count")
	})

	t.Run("native_mix_is_the_standalone_fact_and_a_legacy_row_is_never_read", func(t *testing.T) {
		const org = "org-native-legacy"
		seedProject("proj-l", org)
		seedOwnedRepo(org, "proj-l", "team-l", "repo-l")
		seedItem(org, "linear:L-1", "proj-l")
		seedIssueUnit(org, "wu-l", 10, map[string]float64{"quality": 1.0}, "linear:L-1")

		fact := read(org, "proj-l")["proj-l"]
		for _, legacy := range []string{"team_breakdown", "investment_area", "project_stream", "delivery_units"} {
			if _, has := fact.Fields[legacy]; has {
				t.Errorf("fields = %#v, want no legacy field %q: a legacy row is never read for a project (CHAOS-9195)", fact.Fields, legacy)
			}
		}
		if got := factString(t, fact, "investment_mix_source"); got != "project_native" {
			t.Errorf("investment_mix_source = %q, want project_native", got)
		}
		absent(t, fact, "owning_team_rollup_work_unit_count")
	})

	t.Run("a_unit_spanning_two_projects_counts_in_full_for_each_and_is_disclosed", func(t *testing.T) {
		const org = "org-span"
		seedProject("proj-s1", org)
		seedProject("proj-s2", org)
		seedItem(org, "linear:S-1", "proj-s1")
		seedItem(org, "linear:S-2", "proj-s2")
		seedIssueUnit(org, "wu-span", 10, map[string]float64{"feature_delivery": 1.0}, "linear:S-1", "linear:S-2")
		seedIssueUnit(org, "wu-s1-only", 30, map[string]float64{"quality": 1.0}, "linear:S-1")

		facts := read(org, "proj-s1", "proj-s2")
		s1, s2 := facts["proj-s1"], facts["proj-s2"]
		if got := factInt(t, s1, "work_unit_count"); got != 2 {
			t.Errorf("proj-s1 work_unit_count = %d, want 2", got)
		}
		if got := factNumber(t, s1, "theme_feature_delivery"); got != 0.5 {
			t.Errorf("proj-s1 theme_feature_delivery = %v, want 0.5 (1 of 2 units)", got)
		}
		if got := factInt(t, s1, "spanning_unit_count"); got != 1 {
			t.Errorf("proj-s1 spanning_unit_count = %d, want 1", got)
		}
		if got := factInt(t, s2, "work_unit_count"); got != 1 {
			t.Errorf("proj-s2 work_unit_count = %d, want 1", got)
		}
		if got := factNumber(t, s2, "theme_feature_delivery"); got != 1.0 {
			t.Errorf("proj-s2 theme_feature_delivery = %v, want 1.0", got)
		}
		if got := factInt(t, s2, "spanning_unit_count"); got != 1 {
			t.Errorf("proj-s2 spanning_unit_count = %d, want 1", got)
		}
	})

	t.Run("the_requested_range_bounds_native_units_and_is_disclosed", func(t *testing.T) {
		const org = "org-native-window"
		seedProject("proj-w", org)
		seedItem(org, "linear:W-1", "proj-w")
		seed := func(id string, validAt time.Time, effort float64, themes map[string]float64) {
			exec("windowed unit "+id, `INSERT INTO work_unit_investments (work_unit_id, from_ts, to_ts, effort_value, theme_distribution_json, subcategory_distribution_json, structural_evidence_json, computed_at, org_id) VALUES (?,?,?,?,?,?,?,?,?)`,
				id, validAt, validAt, effort, themes, map[string]float64{}, `{"issues":["linear:W-1"],"prs":[]}`, at, org)
		}
		seed("wu-w-in", ts(2026, 6, 10, 0, 0, 0), 10, map[string]float64{"feature_delivery": 1.0})
		seed("wu-w-out", ts(2026, 1, 5, 0, 0, 0), 40, map[string]float64{"risk": 1.0})
		rangeStart, rangeEnd := ts(2026, 6, 1, 0, 0, 0), ts(2026, 7, 1, 0, 0, 0)
		provider := findProvider(t, providers, contextfabric.FactInvestment)
		result, err := provider.ReadFacts(ctx, storage.Principal{OrgID: org}, contextfabric.FactQuery{
			Time: contextfabric.TimeContext{Axis: contextfabric.TemporalRange, Start: &rangeStart, End: &rangeEnd},
			Kind: contextfabric.FactInvestment, Subjects: []contextfabric.SubjectRef{projectSubject("linear", "proj-w")},
		})
		if err != nil || len(result.Facts) != 1 {
			t.Fatalf("facts = %#v err = %v, want exactly one", result.Facts, err)
		}
		fact := result.Facts[0]
		if got := factNumber(t, fact, "theme_feature_delivery"); got != 1.0 {
			t.Errorf("theme_feature_delivery = %v, want 1.0 (the out-of-range risk effort must not count)", got)
		}
		if got := factInt(t, fact, "work_unit_count"); got != 1 {
			t.Errorf("work_unit_count = %d, want 1", got)
		}
		if got := factString(t, fact, "population_window"); got != "requested_range" {
			t.Errorf("population_window = %q, want requested_range", got)
		}
	})

	t.Run("a_work_item_id_under_several_repositories_counts_for_each_project_and_is_disclosed", func(t *testing.T) {
		const org = "org-multi-placed-item"
		seedProject("proj-amb-a", org)
		seedProject("proj-amb-b", org)
		seedProject("proj-amb-c", org)
		seedItemInRepo(org, "linear:AMB-1", "proj-amb-a", "11111111-1111-4111-8111-000000000001")
		seedItemInRepo(org, "linear:AMB-1", "proj-amb-b", "11111111-1111-4111-8111-000000000002")
		seedItemInRepo(org, "linear:AMB-3", "proj-amb-a", "11111111-1111-4111-8111-000000000001")
		seedItemInRepo(org, "linear:AMB-3", "proj-amb-b", "11111111-1111-4111-8111-000000000002")
		seedItemInRepo(org, "linear:AMB-3", "proj-amb-c", "11111111-1111-4111-8111-000000000003")
		seedIssueUnit(org, "wu-amb", 10, map[string]float64{"risk": 1.0}, "linear:AMB-1")
		seedIssueUnit(org, "wu-amb3", 30, map[string]float64{"quality": 1.0}, "linear:AMB-3")

		facts := read(org, "proj-amb-a", "proj-amb-b", "proj-amb-c")
		if len(facts) != 3 {
			t.Fatalf("facts = %#v, want one fact per placed project", facts)
		}
		want := map[string]struct {
			units, multi int64
			risk         float64
		}{
			"proj-amb-a": {2, 2, 0.5},
			"proj-amb-b": {2, 2, 0.5},
			"proj-amb-c": {1, 1, 0},
		}
		for project, w := range want {
			fact := facts[project]
			if got := factInt(t, fact, "work_unit_count"); got != w.units {
				t.Errorf("%s work_unit_count = %d, want %d", project, got, w.units)
			}
			if got := factInt(t, fact, "native_multi_placed_unit_count"); got != w.multi {
				t.Errorf("%s native_multi_placed_unit_count = %d, want %d", project, got, w.multi)
			}
			if got := factNumber(t, fact, "theme_risk"); math.Abs(got-w.risk) > 1e-9 {
				t.Errorf("%s theme_risk = %v, want %v", project, got, w.risk)
			}
		}
	})

	t.Run("another_organizations_work_never_reaches_the_project", func(t *testing.T) {
		seedProject("proj-x", "org-x-a")
		seedProject("proj-x", "org-x-b")
		seedItem("org-x-a", "linear:X-1", "proj-x")
		seedItem("org-x-b", "linear:X-1", "proj-x")
		seedIssueUnit("org-x-a", "wu-x-a", 10, map[string]float64{"quality": 1.0}, "linear:X-1")
		seedIssueUnit("org-x-b", "wu-x-b", 90, map[string]float64{"risk": 1.0}, "linear:X-1")

		fact := read("org-x-a", "proj-x")["proj-x"]
		if got := factNumber(t, fact, "theme_quality"); got != 1.0 {
			t.Errorf("theme_quality = %v, want 1.0 (org-x-b's risk effort must not leak in)", got)
		}
		if got := factInt(t, fact, "work_unit_count"); got != 1 {
			t.Errorf("work_unit_count = %d, want 1", got)
		}
	})
}
