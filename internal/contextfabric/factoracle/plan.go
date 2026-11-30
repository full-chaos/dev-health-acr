package factoracle

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/directread"
)

// pathRule says what the value pair of a root does with one ops output path,
// or with a block of them.
type pathRule struct {
	// Path is an output path, or the prefix of a block of output paths.
	Path string
	// Reason is why the path is not compared with an acr fact. A rule with
	// no reason is a path the value pair compares: a run that compares
	// nothing on it is not a measurement.
	Reason string
}

func (r pathRule) covers(path string) bool {
	return path == r.Path || strings.HasPrefix(path, r.Path+".") || strings.HasPrefix(path, r.Path+"[*]")
}

const (
	byDesign = "forecast_by_design: computed on demand; acr has no on-demand forecast"
	noField  = "no acr fact field"
)

// valuePaths is, for every value root, the plan of every output path of the
// root's operations: compared, or excluded with a reason. checkValuePaths
// holds it against the production policy, so an output path the policy gains
// stops the run until it is compared or excluded here. A __typename path
// needs no rule: the shape pass types it.
var valuePaths = map[string][]pathRule{
	"analytics": {
		{Path: "analytics.breakdowns[*].dimension"},
		{Path: "analytics.breakdowns[*].measure"},
		{Path: "analytics.breakdowns[*].items[*].key"},
		{Path: "analytics.breakdowns[*].items[*].value"},
		{Path: "analytics.evidenceQualityDistribution", Reason: noField},
		{Path: "analytics.evidenceQualityStats.bandCounts", Reason: noField},
		{Path: "analytics.evidenceQualityStats.mean", Reason: noField},
		{Path: "analytics.evidenceQualityStats.stddev", Reason: noField},
		{Path: "analytics.evidenceQualityStats.total", Reason: noField},
		// The V2 count of evidence-gated units, against the units the store
		// reading gates (CHAOS-12836).
		{Path: "analytics.evidenceQualityStats.uncategorizedCount"},
		// Selected by the team and repository documents only.
		{Path: "analytics.evidenceQualityStats.sizedUnitCount", Reason: "not compared yet: the store reading counts no sized units (acr's mix fact carries unsized_unit_count)"},
		{Path: "analytics.sankey", Reason: "refused shape (design K14-A): sankey is null"},
	},
	"capacityForecasts": {
		{Path: "capacityForecasts.edges[*].node.forecastId"},
		{Path: "capacityForecasts.edges[*].node.computedAt"},
		{Path: "capacityForecasts.edges[*].node.workScopeId"},
		{Path: "capacityForecasts.edges[*].node.backlogSize"},
		{Path: "capacityForecasts.edges[*].node.backlogState", Reason: "how ops read the backlog against the window start (MEASURED, STALE, NO_ROWS); no acr fact"},
		{Path: "capacityForecasts.edges[*].node.backlogAsOfDay", Reason: "the oldest newest day the backlog is read from; no acr fact"},
		{Path: "capacityForecasts.edges[*].node.p50Days"},
		{Path: "capacityForecasts.edges[*].node.throughputMean"},
		{Path: "capacityForecasts.edges[*].node.throughputStddev"},
		{Path: "capacityForecasts.edges[*].node.insufficientHistory"},
		{Path: "capacityForecasts.edges[*].node.highVariance"},
		{Path: "capacityForecasts.edges[*].node.teamId", Reason: "the team of the request filter; the list is read team by team"},
		{Path: "capacityForecasts.edges[*].node.targetItems", Reason: "not compared yet (CHAOS-12638): the recorded venue capture of 2026-10-18 extracted no target_items column, so a replay cannot measure it; the recapture compares it"},
		{Path: "capacityForecasts.edges[*].node.targetDate", Reason: "forecast_by_design: the acr workload fact carries the fixed-scope forecast; the fixed-date mode and the run inputs are not served"},
		{Path: "capacityForecasts.edges[*].node.p50Date", Reason: "not compared yet (CHAOS-12638): the recorded venue capture of 2026-10-18 extracted no P85/P95/date column, so a replay cannot measure it; the recapture compares it"},
		{Path: "capacityForecasts.edges[*].node.p85Date", Reason: "not compared yet (CHAOS-12638): the recorded venue capture of 2026-10-18 extracted no P85/P95/date column, so a replay cannot measure it; the recapture compares it"},
		{Path: "capacityForecasts.edges[*].node.p95Date", Reason: "not compared yet (CHAOS-12638): the recorded venue capture of 2026-10-18 extracted no P85/P95/date column, so a replay cannot measure it; the recapture compares it"},
		{Path: "capacityForecasts.edges[*].node.p85Days", Reason: "not compared yet (CHAOS-12638): the recorded venue capture of 2026-10-18 extracted no P85/P95/date column, so a replay cannot measure it; the recapture compares it"},
		{Path: "capacityForecasts.edges[*].node.p95Days", Reason: "not compared yet (CHAOS-12638): the recorded venue capture of 2026-10-18 extracted no P85/P95/date column, so a replay cannot measure it; the recapture compares it"},
		{Path: "capacityForecasts.edges[*].node.p50Items", Reason: "forecast_by_design: the acr workload fact carries the fixed-scope forecast; the fixed-date mode and the run inputs are not served"},
		{Path: "capacityForecasts.edges[*].node.p85Items", Reason: "forecast_by_design: the acr workload fact carries the fixed-scope forecast; the fixed-date mode and the run inputs are not served"},
		{Path: "capacityForecasts.edges[*].node.p95Items", Reason: "forecast_by_design: the acr workload fact carries the fixed-scope forecast; the fixed-date mode and the run inputs are not served"},
		{Path: "capacityForecasts.edges[*].node.historyDays", Reason: "forecast_by_design: the acr workload fact carries the fixed-scope forecast; the fixed-date mode and the run inputs are not served"},
		{Path: "capacityForecasts.edges[*].cursor", Reason: "list paging; the acr fact is not a list"},
		{Path: "capacityForecasts.pageInfo", Reason: "list paging; the acr fact is not a list"},
		{Path: "capacityForecasts.totalCount", Reason: "list paging; the acr fact is not a list"},
	},
	"catalog": {
		{Path: "catalog.values[*].value"},
		{Path: "catalog.values[*].count", Reason: noField},
	},
	"compoundingRisk": {
		{Path: "compoundingRisk.rows[*].day"},
		{Path: "compoundingRisk.rows[*].scopeId"},
		{Path: "compoundingRisk.rows[*].score"},
		{Path: "compoundingRisk.rows[*].severity"},
		{Path: "compoundingRisk.rows[*].computedAt"},
		{Path: "compoundingRisk.rows[*].components.churnNorm"},
		{Path: "compoundingRisk.rows[*].components.complexityNorm"},
		{Path: "compoundingRisk.rows[*].components.ownershipNorm"},
		{Path: "compoundingRisk.rows[*].components.reviewNorm"},
		{Path: "compoundingRisk.rows[*].weights.churn"},
		{Path: "compoundingRisk.rows[*].weights.complexity"},
		{Path: "compoundingRisk.rows[*].weights.ownership"},
		{Path: "compoundingRisk.rows[*].weights.review"},
		{Path: "compoundingRisk.orgId", Reason: "request echo"},
		{Path: "compoundingRisk.breakout", Reason: "request echo"},
		{Path: "compoundingRisk.generatedAt", Reason: "the time of the request"},
		{Path: "compoundingRisk.rows[*].scope", Reason: "the breakout of the request; the acr fact is read by subject kind"},
		{Path: "compoundingRisk.rows[*].scopeLabel", Reason: "a name; the acr fact carries the subject id"},
		{Path: "compoundingRisk.rows[*].components.reworkChurn", Reason: "raw component; " + noField},
		{Path: "compoundingRisk.rows[*].components.complexityDelta", Reason: "raw component; " + noField},
		{Path: "compoundingRisk.rows[*].components.ownershipGini", Reason: "raw component; " + noField},
		{Path: "compoundingRisk.rows[*].components.singleOwnerRatio", Reason: "raw component; " + noField},
		{Path: "compoundingRisk.rows[*].components.reviewLatencyP90h", Reason: "raw component; " + noField},
		{Path: "compoundingRisk.rows[*].thresholds", Reason: noField},
		{Path: "compoundingRisk.rows[*].coverage", Reason: noField},
		{Path: "compoundingRisk.trend", Reason: "an organization average per day; no acr fact"},
	},
	"throughputForecast": {
		{Path: "throughputForecast.estimateCoverage.ratio"},
		{Path: "throughputForecast.estimateCoverage.estimatedCount"},
		{Path: "throughputForecast.estimateCoverage.unestimatedCount"},
		{Path: "throughputForecast.estimateCoverage.backlogSize"},
		{Path: "throughputForecast.estimateCoverage.grainCount"},
		{Path: "throughputForecast.estimateCoverage.state", Reason: "how the grains' newest days stand against the window start (MEASURED, STALE, NO_ROWS); no acr fact"},
		{Path: "throughputForecast.estimateCoverage.asOfDay", Reason: "the oldest newest day of the grains the counts are read from; no acr fact"},
		{Path: "throughputForecast.backlogState", Reason: "how ops read the backlog (MEASURED, STALE, NO_ROWS, SUPPLIED); no acr fact"},
		{Path: "throughputForecast.backlogAsOfDay", Reason: "the day ops read the backlog from; no acr fact"},
		{Path: "throughputForecast.wipCongestionState", Reason: "how ops read the current WIP of wipCongestion (MEASURED, NO_ROWS); no acr fact"},
		{Path: "throughputForecast.wipCongestionAsOfDay", Reason: "the oldest newest day inside the window the current WIP is read from; no acr fact"},
		{Path: "throughputForecast.wipCongestionGrainCount", Reason: "the measured work-item keys the current WIP sums; no acr fact"},
		{Path: "throughputForecast.degradedReason", Reason: "the backlogState value when it is STALE or NO_ROWS; acr discloses it as declared_partial, no acr fact"},
		{Path: "throughputForecast.forecastId", Reason: byDesign},
		{Path: "throughputForecast.computedAt", Reason: byDesign},
		{Path: "throughputForecast.teamId", Reason: "the team of the request"},
		{Path: "throughputForecast.workScopeId", Reason: "a variable acr refuses; always null"},
		{Path: "throughputForecast.backlogSize", Reason: byDesign},
		{Path: "throughputForecast.historyWeeks", Reason: "request echo"},
		{Path: "throughputForecast.p50Weeks", Reason: byDesign},
		{Path: "throughputForecast.p75Weeks", Reason: byDesign},
		{Path: "throughputForecast.p90Weeks", Reason: byDesign},
		{Path: "throughputForecast.insufficientHistory", Reason: byDesign},
		{Path: "throughputForecast.rollingWindows", Reason: byDesign},
		{Path: "throughputForecast.primaryRisk", Reason: "derived risk signal; no acr fact"},
		{Path: "throughputForecast.wipCongestion", Reason: "derived risk signal; no acr fact"},
		{Path: "throughputForecast.staleWip", Reason: "derived risk signal; no acr fact"},
		{Path: "throughputForecast.reviewBottleneck", Reason: "derived risk signal; no acr fact"},
		{Path: "throughputForecast.incidentLoad", Reason: "derived risk signal; no acr fact"},
		{Path: "throughputForecast.reviewBottleneckState", Reason: "how ops read the review latency of reviewBottleneck (MEASURED, NO_ROWS); no acr fact"},
		{Path: "throughputForecast.incidentLoadState", Reason: "how ops read the incident rate of incidentLoad (MEASURED, NO_ROWS); no acr fact"},
	},
}

// valueNotes are statements about a value pair that are not an output path.
var valueNotes = map[string]map[string]string{
	"analytics": {
		"analytics.breakdowns[*] (dimension SUBCATEGORY, WORK_TYPE)": "acr investment facts carry the theme mix only: shape only",
		"breakdown dimension TEAM, REPO":                             "refused by acr (design K14-A, basis_dependent_shape): not reachable through graphql_query",
	},
	"catalog": {
		"catalog (dimension TEAM)":          "no acr fact kind has a team identity (team is a graph subject): shape only",
		"catalog (THEME, SUBCATEGORY, ...)": "value sets of the investment source with org-wide counts; no acr organization fact: shape only",
	},
}

// rootOutputs lists the output paths of every operation behind a root.
func rootOutputs(policy *directread.GraphQLPolicy, root *directread.GraphQLRootPolicy) []string {
	seen := map[string]bool{}
	for _, name := range root.Operations() {
		if op, refusal := policy.Catalogue().Lookup(name); refusal == nil && op != nil {
			for _, out := range op.Outputs {
				if out.BeyondDocument {
					continue
				}
				seen[out.Path] = true
			}
		}
	}
	return sortedKeys(seen)
}

// checkValuePaths holds valuePaths against the production policy: every
// output path of a value root has exactly one rule, and every rule covers an
// output path.
func checkValuePaths(policy *directread.GraphQLPolicy) error {
	for _, root := range policy.Roots() {
		pair, ok := rootPairs[root.Field]
		if !ok || pair.Mode != ModeValue {
			if _, planned := valuePaths[root.Field]; planned {
				return fmt.Errorf("root %s has an output path plan and is not a value root", root.Field)
			}
			continue
		}
		rules := valuePaths[root.Field]
		used := make([]bool, len(rules))
		for _, path := range rootOutputs(policy, root) {
			if strings.HasSuffix(path, ".__typename") {
				continue
			}
			covering := 0
			for i, rule := range rules {
				if rule.covers(path) {
					covering++
					used[i] = true
				}
			}
			if covering != 1 {
				return fmt.Errorf("output path %s of value root %s has %d rules in valuePaths: compare it or exclude it with a reason", path, root.Field, covering)
			}
		}
		for i, rule := range rules {
			if !used[i] {
				return fmt.Errorf("valuePaths rule %s of root %s covers no output path of the policy", rule.Path, root.Field)
			}
		}
	}
	return nil
}

// subcategoryBreakdownFromOps is why the investment fact's subcategory_breakdown
// columns are not compared: the table is built from ops's own
// investmentBreakdown{Team,Repository} SUBCATEGORY answer (CHAOS-12554), so a
// comparison with ops would compare ops with itself. It is served only with the
// sunburst switch on; the owner-share pair (CHAOS-12691) checks those scopes.
const subcategoryBreakdownFromOps = "a copy of ops's investmentBreakdown SUBCATEGORY answer (CHAOS-12554); comparing it with ops compares ops with itself"

// excludedPaths is the report form of a root's plan.
func excludedPaths(root string) map[string]string {
	out := map[string]string{}
	for _, rule := range valuePaths[root] {
		if rule.Reason != "" {
			out[rule.Path] = rule.Reason
		}
	}
	for note, reason := range valueNotes[root] {
		out[note] = reason
	}
	return out
}

// checkTouched holds what the value pair of a root compared against its
// plan: every compared path was compared at least once, and nothing outside
// the plan was compared. An acr-only check names its path "acr:...".
func checkTouched(rr *RootReport) {
	rules := valuePaths[rr.Root]
	for _, rule := range rules {
		if rule.Reason != "" {
			continue
		}
		if rr.touched[rule.Path] == 0 {
			rr.invalid("the output path %s is planned as compared and the run compared nothing on it", rule.Path)
		}
	}
	paths := make([]string, 0, len(rr.touched))
	for path := range rr.touched {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	for _, path := range paths {
		if strings.HasPrefix(path, "acr:") {
			continue
		}
		planned := false
		for _, rule := range rules {
			if rule.Reason == "" && rule.Path == path {
				planned = true
			}
		}
		if !planned {
			rr.invalid("the value pair compared %s, which is not a compared path of the plan", path)
		}
	}
}

// factPlan is, per fact kind, what the value pairs do with every field and
// every table column the real provider serves: "" for a compared one, else
// the reason it is not compared. checkFactPlan holds every fact the oracle
// reads against it, so a field a provider gains stops the run until it is
// compared or excluded here.
var factPlan = map[string]map[string]string{
	"investment": {
		"theme_breakdown.theme":                            "",
		"theme_breakdown.weighted_effort":                  "",
		"theme_breakdown.share":                            "the share of the compared weighted effort; ops serves no share",
		"theme_breakdown.source":                           "a label of the mix source",
		"theme_breakdown.attribution":                      "a label of the attribution basis",
		"repository_theme_breakdown.repository":            "a declared detail table, served on a single-team read only when a claim names it; the oracle compares theme_breakdown, which these rows sum to per theme",
		"repository_theme_breakdown.repository_label":      "a declared detail table, served on a single-team read only when a claim names it; the oracle compares theme_breakdown, which these rows sum to per theme",
		"repository_theme_breakdown.theme":                 "a declared detail table, served on a single-team read only when a claim names it; the oracle compares theme_breakdown, which these rows sum to per theme",
		"repository_theme_breakdown.weighted_effort":       "a declared detail table, served on a single-team read only when a claim names it; the oracle compares theme_breakdown, which these rows sum to per theme",
		"repository_theme_breakdown.theme_weighted_effort": "a declared detail table, served on a single-team read only when a claim names it; the oracle compares theme_breakdown, which these rows sum to per theme",
		"attribution_basis":                                "a label of the attribution basis",
		"mix_source":                                       "a label of the mix source",
		"theme_feature_delivery":                           "the share of the compared weighted effort; ops serves no share",
		"theme_maintenance":                                "the share of the compared weighted effort; ops serves no share",
		"theme_operational":                                "the share of the compared weighted effort; ops serves no share",
		"theme_quality":                                    "the share of the compared weighted effort; ops serves no share",
		"theme_quality_bugfix":                             "the bug fix share; the ops THEME breakdown has no such value",
		"theme_risk":                                       "the share of the compared weighted effort; ops serves no share",
		"work_unit_count":                                  "a count the ops THEME breakdown does not serve",
		"measure":                                          "the measure the shares are read in; the compared weighted effort is the oracle's own measure",
		"denominator":                                      "the sum of all themes the shares are taken over; the oracle compares the weighted effort per theme",
		"sizing_coverage":                                  "the share of the mix's work units that carry an issue size; ops serves it on its own response, not in the THEME breakdown",
		"unsized_unit_count":                               "the work units counted 1 because they carry no issue size; ops serves it on its own response, not in the THEME breakdown",
		"sizing_note":                                      "the mostly-unsized sentence; ops serves it on its own response, not in the THEME breakdown",
		"uncategorized_unit_count":                         "the evidence-gated work units the mix leaves out; ops serves it in its evidence-quality stats, not in the THEME breakdown",
		"uncategorized_unit_share":                         "the evidence-gated share of the scope's work units; ops serves it in its evidence-quality stats, not in the THEME breakdown",
		"unit_issue_size":                                  "the work-unit listing, served only when read_facts is asked for units; the oracle reads the mix, not the listing",
		"owned_repository_count":                           "a count of the ownership rows; the roll-up compares the mix of the owned repositories",
		"project_reached_repository_count":                 "a count of repositories reached only through an owned project's linked pull requests; the roll-up compares the mix of the owned repositories",
		"repository_link_basis":                            "the weakest link tier among those repositories; ops serves no tier",
		"project_reached_repositories.repository_id":       "a column of project_reached_repositories",
		"project_reached_repositories.repository_name":     "a column of project_reached_repositories",
		"project_reached_repositories.link_tier":           "a column of project_reached_repositories",
		"project_reached_repositories_omitted_count":       "the rows the project_reached_repositories bound dropped; ops serves no such table",
		"subcategory_breakdown.subcategory":                subcategoryBreakdownFromOps,
		"subcategory_breakdown.theme":                      subcategoryBreakdownFromOps,
		"subcategory_breakdown.share":                      subcategoryBreakdownFromOps,
		"subcategory_breakdown.theme_share":                subcategoryBreakdownFromOps,
		"prior_theme_feature_delivery":                     "the mix of the period before the window; not read",
		"prior_theme_maintenance":                          "the mix of the period before the window; not read",
		"prior_theme_operational":                          "the mix of the period before the window; not read",
		"prior_theme_quality":                              "the mix of the period before the window; not read",
		"prior_theme_risk":                                 "the mix of the period before the window; not read",
		"next_cursor":                                      "the work-unit listing, served only when read_facts is asked for units; the oracle reads the mix, not the listing",
		"units_limitation":                                 "the work-unit listing, served only when read_facts is asked for units and the page fact cannot fit beside the mix; the oracle reads the mix, not the listing",
		"page_share_total":                                 "the work-unit listing, served only when read_facts is asked for units; the oracle reads the mix, not the listing",
		"repository_id":                                    "the work-unit listing, served only when read_facts is asked for units; the oracle reads the mix, not the listing",
		"scope_share_total":                                "the work-unit listing, served only when read_facts is asked for units; the oracle reads the mix, not the listing",
		"scope_unit_rows":                                  "the work-unit listing, served only when read_facts is asked for units; the oracle reads the mix, not the listing",
		"scope_unattributed_rows":                          "the work-unit listing, served only when read_facts is asked for units; the oracle reads the mix, not the listing",
		"scope_unattributed_total":                         "the work-unit listing, served only when read_facts is asked for units; the oracle reads the mix, not the listing",
		"share_in_scope":                                   "the work-unit listing, served only when read_facts is asked for units; the oracle reads the mix, not the listing",
		"unit_attribution_basis":                           "the work-unit listing, served only when read_facts is asked for units; the oracle reads the mix, not the listing",
		"unit_effort_value":                                "the work-unit listing, served only when read_facts is asked for units; the oracle reads the mix, not the listing",
		"unit_from":                                        "the work-unit listing, served only when read_facts is asked for units; the oracle reads the mix, not the listing",
		"unit_kind":                                        "the work-unit listing, served only when read_facts is asked for units; the oracle reads the mix, not the listing",
		"unit_mix_source":                                  "the work-unit listing, served only when read_facts is asked for units; the oracle reads the mix, not the listing",
		"unit_pull_request_count":                          "the work-unit listing, served only when read_facts is asked for units; the oracle reads the mix, not the listing",
		"unit_refs_unresolved":                             "the work-unit listing, served only when read_facts is asked for units; the oracle reads the mix, not the listing",
		"unit_theme_feature_delivery":                      "the work-unit listing, served only when read_facts is asked for units; the oracle reads the mix, not the listing",
		"unit_theme_maintenance":                           "the work-unit listing, served only when read_facts is asked for units; the oracle reads the mix, not the listing",
		"unit_theme_operational":                           "the work-unit listing, served only when read_facts is asked for units; the oracle reads the mix, not the listing",
		"unit_theme_quality":                               "the work-unit listing, served only when read_facts is asked for units; the oracle reads the mix, not the listing",
		"unit_theme_risk":                                  "the work-unit listing, served only when read_facts is asked for units; the oracle reads the mix, not the listing",
		"unit_to":                                          "the work-unit listing, served only when read_facts is asked for units; the oracle reads the mix, not the listing",
		"unit_unresolved_refs":                             "the work-unit listing, served only when read_facts is asked for units; the oracle reads the mix, not the listing",
		"unit_weight":                                      "the work-unit listing, served only when read_facts is asked for units; the oracle reads the mix, not the listing",
		"units_refs_unresolved":                            "the work-unit listing, served only when read_facts is asked for units; the oracle reads the mix, not the listing",
		"units_returned":                                   "the work-unit listing, served only when read_facts is asked for units; the oracle reads the mix, not the listing",
		"work_unit_id":                                     "the work-unit listing, served only when read_facts is asked for units; the oracle reads the mix, not the listing",
	},
	"identity": {
		"name":                       "",
		"id":                         "the subject id of the read",
		"provider":                   "the ops catalogue value carries no provider",
		"owning_teams.team_id":       "the ops catalogue value carries no team ownership; ownership is held against team_repo_ownership by the team investment mix pairs",
		"owning_teams.team_name":     "the ops catalogue value carries no team ownership; ownership is held against team_repo_ownership by the team investment mix pairs",
		"owning_teams_omitted_count": "rows the provider row cap left out of the owning_teams table; the ops catalogue value carries no team ownership",
	},
	"health": {
		"compounding_risk":                 "",
		"computed_at":                      "",
		"severity":                         "",
		"severity_as_of":                   "",
		"risk_rules.signal":                "",
		"risk_rules.weight":                "",
		"risk_rules.norm_value":            "",
		"risk_rules.weighted_contribution": "the product of the two compared columns",
		"severity_freshness_window_days":   "a constant of the acr freshness rule",
		"severity_unavailable_reason":      "stated in the report for a fact with no day",
		"daily_health.day":                 "a series; the ops trend is an organization average",
		"daily_health.severity":            "a series; the ops trend is an organization average",
		"daily_health.compounding_risk":    "a series; the ops trend is an organization average",
		"daily_health_omitted_count":       "rows the provider row cap left out of a table; a windowed read that is cut is refused, and a cut table is not summed",
	},
	"workload": {
		"backlog_size":                     "",
		"computed_at":                      "",
		"forecast_p50_days":                "",
		"high_variance":                    "",
		"insufficient_history":             "",
		"throughput_mean":                  "",
		"throughput_stddev":                "",
		"work_scope_id":                    "",
		"daily_workload.day":               "",
		"daily_workload.backlog_size":      "",
		"daily_workload.throughput_mean":   "",
		"daily_workload.throughput_stddev": "",
		"basis":                            "a label of the fact's basis",
		"daily_workload_omitted_count":     "rows the provider row cap left out of a table; a windowed read that is cut is refused, and a cut table is not summed",
		// CHAOS-12607: the rest of the same stored forecast row.
		"forecast_p85_days":                        "not compared yet (CHAOS-12638): the recorded venue capture of 2026-10-18 extracted no P85/P95/date column, so a replay cannot measure it; the recapture compares it",
		"forecast_p95_days":                        "not compared yet (CHAOS-12638): the recorded venue capture of 2026-10-18 extracted no P85/P95/date column, so a replay cannot measure it; the recapture compares it",
		"forecast_p50_date":                        "not compared yet (CHAOS-12638): the recorded venue capture of 2026-10-18 extracted no P85/P95/date column, so a replay cannot measure it; the recapture compares it",
		"forecast_p85_date":                        "not compared yet (CHAOS-12638): the recorded venue capture of 2026-10-18 extracted no P85/P95/date column, so a replay cannot measure it; the recapture compares it",
		"forecast_p95_date":                        "not compared yet (CHAOS-12638): the recorded venue capture of 2026-10-18 extracted no P85/P95/date column, so a replay cannot measure it; the recapture compares it",
		"simulation_count":                         "the ops capacityForecasts operation does not select it",
		"target_items":                             "not compared yet (CHAOS-12638): the recorded venue capture of 2026-10-18 extracted no target_items column, so a replay cannot measure it; the recapture compares it",
		"horizon_days":                             "a constant of the ops forecast (numerical.ForecastHorizonDays)",
		"unfinished_runs":                          "derived from the distribution; held to ops binsToModel by the forecast-oracle CI job",
		"completion_distribution_state":            "a label of what the fact serves of the distribution",
		"completion_distribution.completion_days":  "the ops capacityForecasts operation does not select the distribution; held to ops binsToModel by the forecast-oracle CI job",
		"completion_distribution.runs":             "the ops capacityForecasts operation does not select the distribution; held to ops binsToModel by the forecast-oracle CI job",
		"completion_distribution.cumulative_share": "the ops capacityForecasts operation does not select the distribution; held to ops binsToModel by the forecast-oracle CI job",
	},
	"readiness": {
		"day":                     "",
		"estimated_count":         "",
		"unestimated_count":       "",
		"backlog_size":            "",
		"work_scope_id":           "the partition key of the fact",
		"provider":                "the partition key of the fact",
		"estimate_coverage_ratio": "the ratio of one work scope; the team ratio is made from the summed counts, as ops makes it",
		"basis":                   "a label of the fact's basis",
		// The daily series. The current read omits tables; with no window the
		// series runs over all time and the row cap cuts it, which the count
		// states. The compared facts are held against the store rows.
		"daily_readiness.day":                     "the daily series; the current read omits tables",
		"daily_readiness.estimated_count":         "the daily series; the current read omits tables",
		"daily_readiness.unestimated_count":       "the daily series; the current read omits tables",
		"daily_readiness.backlog_size":            "the daily series; the current read omits tables",
		"daily_readiness.estimate_coverage_ratio": "the daily series; the current read omits tables",
		"daily_readiness_omitted_count":           "rows the provider row cap left out of the daily series, which is not read; the compared facts are held against the store",
	},
	"flow": {
		"items_started_window":                                      "",
		"items_started_latest_day":                                  "",
		"items_completed_window":                                    "",
		"items_completed_latest_day":                                "",
		"daily_flow.items_started":                                  "",
		"daily_flow.items_completed":                                "",
		"scope_breakdown.items_started":                             "",
		"scope_breakdown.items_completed":                           "",
		"scope_count":                                               "a count of the scope table rows",
		"window_days":                                               "the read window, stated by the fact",
		"window_days_with_data":                                     "the read window, stated by the fact",
		"window_start":                                              "the read window, stated by the fact",
		"window_end":                                                "the read window, stated by the fact",
		"window_mode":                                               "the read window, stated by the fact",
		"daily_flow.day":                                            "the key of the summed series",
		"daily_flow.wip_count_end_of_day":                           "not a count the fact names for the window",
		"daily_flow.bug_completed_ratio":                            "not a count the fact names for the window",
		"daily_flow.story_points_completed":                         "not a count the fact names for the window",
		"daily_flow.bug_completed_ratio_unavailable_reason":         "names why a measure carries no value; not a count the fact names for the window",
		"daily_flow.story_points_completed_unavailable_reason":      "names why a measure carries no value; not a count the fact names for the window",
		"scope_breakdown.bug_completed_ratio_unavailable_reason":    "names why a measure carries no value; not a count the fact names for the window",
		"scope_breakdown.story_points_completed_unavailable_reason": "names why a measure carries no value; not a count the fact names for the window",
		"scope_breakdown.provider":                                  "the key of the scope table",
		"scope_breakdown.work_scope_id":                             "the key of the scope table",
		"scope_breakdown.day":                                       "the key of the scope table",
		"scope_breakdown.wip_count_end_of_day":                      "not a count the fact names for the window",
		"scope_breakdown.bug_completed_ratio":                       "not a count the fact names for the window",
		"scope_breakdown.story_points_completed":                    "not a count the fact names for the window",
		"scope_breakdown.wip_age_p50_hours":                         "not a count the fact names for the window",
		"scope_breakdown.wip_age_p90_hours":                         "not a count the fact names for the window",
		"scope_breakdown.cycle_time_p50_hours":                      "not a count the fact names for the window",
		"scope_breakdown.cycle_time_p90_hours":                      "not a count the fact names for the window",
		"scope_breakdown.lead_time_p50_hours":                       "not a count the fact names for the window",
		"scope_breakdown.lead_time_p90_hours":                       "not a count the fact names for the window",
		"daily_flow_omitted_count":                                  "rows the provider row cap left out of a table; a windowed read that is cut is refused, and a cut table is not summed",
		"daily_flow_omitted_reason":                                 "rows the provider row cap left out of a table; a windowed read that is cut is refused, and a cut table is not summed",
		"scope_breakdown_omitted_count":                             "rows the provider row cap left out of a table; a windowed read that is cut is refused, and a cut table is not summed",
		// A flow fact of an acr build from before the counts were named.
		"items_started":   "the headline count of an older acr build; such a fact is stated as not joined",
		"items_completed": "the headline count of an older acr build; such a fact is stated as not joined",
	},
}

// factReads are the fact kinds the value pairs read, and the subject kinds
// they read them for.
var factReads = map[string][]contextfabric.SubjectKind{
	"investment": {contextfabric.SubjectRepository, contextfabric.SubjectTeam},
	"identity":   {contextfabric.SubjectRepository},
	"health":     {contextfabric.SubjectRepository, contextfabric.SubjectTeam},
	"workload":   {contextfabric.SubjectTeam},
	"readiness":  {contextfabric.SubjectTeam},
	"flow":       {contextfabric.SubjectTeam},
}

// declaredFactFields lists, from the providers' own field declaration
// (FactCapability.Fields), every field and every table column a fact of the
// kinds and subject kinds of factReads can carry.
func declaredFactFields(providers []contextfabric.FactProvider) map[string]map[string]bool {
	out := map[string]map[string]bool{}
	for _, provider := range providers {
		capability := provider.Capability()
		kinds, read := factReads[string(capability.Kind)]
		if !read {
			continue
		}
		names := map[string]bool{}
		for _, field := range capability.Fields {
			applies := false
			for _, kind := range kinds {
				applies = applies || field.AppliesTo(kind)
			}
			if !applies {
				continue
			}
			if field.Type != contextfabric.FactFieldTable {
				names[field.Name] = true
				continue
			}
			for _, column := range field.Columns {
				names[field.Name+"."+column.Name] = true
			}
		}
		out[string(capability.Kind)] = names
	}
	return out
}

// checkFactPlanDeclared holds factPlan against the providers' declaration:
// every declared field and table column of a kind the oracle reads is
// compared or excluded in the plan, and the plan names nothing a provider
// does not declare. The one exception is a field of an older acr build, which
// the plan names so that a venue that runs that build can still be read.
func checkFactPlanDeclared(providers []contextfabric.FactProvider) error {
	declared := declaredFactFields(providers)
	for kind := range factReads {
		names, ok := declared[kind]
		if !ok {
			return fmt.Errorf("no provider declares the fact kind %s the oracle reads", kind)
		}
		var missing, stale []string
		for name := range names {
			if _, planned := factPlan[kind][name]; !planned {
				missing = append(missing, name)
			}
		}
		for name := range factPlan[kind] {
			if !names[name] && !olderBuildFields[kind+"."+name] {
				stale = append(stale, name)
			}
		}
		sort.Strings(missing)
		sort.Strings(stale)
		if len(missing) > 0 {
			return fmt.Errorf("the %s provider declares %s, which factPlan neither compares nor excludes", kind, strings.Join(missing, ", "))
		}
		if len(stale) > 0 {
			return fmt.Errorf("factPlan names %s for kind %s, which the provider does not declare", strings.Join(stale, ", "), kind)
		}
	}
	for kind := range factPlan {
		if _, read := factReads[kind]; !read {
			return fmt.Errorf("factPlan has a plan for kind %s, which no value pair reads", kind)
		}
	}
	return nil
}

// olderBuildFields are fact fields this build no longer declares and an
// older acr build still serves.
var olderBuildFields = map[string]bool{
	"flow.items_started":   true,
	"flow.items_completed": true,
}

// checkFactPlan refuses a fact with a field or a table column that factPlan
// does not name.
func checkFactPlan(fact ServedFact) error {
	plan, ok := factPlan[fact.Kind]
	if !ok {
		return fmt.Errorf("fact kind %s has no plan in factPlan", fact.Kind)
	}
	var unknown []string
	for name := range fact.Fields {
		if _, planned := plan[name]; !planned {
			unknown = append(unknown, name)
		}
	}
	for name, table := range fact.Tables {
		for _, column := range table.Columns {
			if _, planned := plan[name+"."+column]; !planned {
				unknown = append(unknown, name+"."+column)
			}
		}
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		return fmt.Errorf("a %s fact serves %s, which factPlan neither compares nor excludes", fact.Kind, strings.Join(unknown, ", "))
	}
	return nil
}

// temporaryAllowance is the allowance of the temporary class for one root.
type temporaryAllowance struct {
	// Operation serves the covered paths.
	Operation string
	// Paths are the covered output paths: a path, or the prefix of a block.
	Paths []string
	// Window is the client variable that sets how much history the operation
	// reads ("" when the operation takes no window), Narrow the second value
	// the probe asks for, and Echo the output path that states the history
	// the answer used.
	Window string
	Narrow int
	Echo   string
	// WideStated is the history the answer states for the request of the
	// case when the resolver rounds or clamps it (0: the answer states what was asked).
	// NarrowStated is the same for the second request.
	WideStated   int
	NarrowStated int
	// Contract is the digest of the operation's contract the allowance was
	// read against (contractDigest). A contract that changed is read again
	// before the allowance is renewed.
	Contract string
}

// temporaryAllowances are the ops output paths of the temporary class
// latest_day_vs_window: values of the latest day, or of all time, served
// beside a window with no label. Which paths they are is read from the code
// of the resolvers. What a run measures is that a covered value is the same
// for two different histories, while the answer states the two histories: the
// value does not follow the window the request names. A root with no window
// argument cannot be measured, and is stated as read from code, not counted.
// (The acr half of the class is gone: the flow fact names its window and its
// latest-day counts, and compareFlowWindow checks both.)
var temporaryAllowances = map[string]temporaryAllowance{
	"throughputForecast": {
		Operation: "throughputForecast", Window: "input.historyWeeks", Narrow: 4, Echo: "throughputForecast.historyWeeks",
		Paths:    []string{"throughputForecast.staleWip", "throughputForecast.estimateCoverage"},
		Contract: "sha256:c55cc3da9de54a6a658c95f618c2abe0eaae47cc0cb0fec266f018e2719e152c",
	},
	"capacityForecast": {
		Operation: "capacityForecast", Window: "input.historyDays", Narrow: 30, Echo: "capacityForecast.historyDays", WideStated: 91, NarrowStated: 31,
		Paths:    []string{"capacityForecast.backlogSize"},
		Contract: "sha256:4719c057465f190d479eef00468c48b49cfff7af7a8ffcfbd291057455941bde",
	},
	"workGraphFlow": {
		Operation: "workGraphFlow",
		Paths:     []string{"workGraphFlow.rows[*].inflow", "workGraphFlow.rows[*].outflow"},
		Contract:  "sha256:d442757b8633c7f9542f48a92a34ef1dbcfacdd994e68c76ad7a31cce1428cf1",
	},
}

// contractDigest is the digest of what a client can send to an operation and
// what it can get back: the registered document, the variable rules and the
// output paths.
func contractDigest(op *directread.OperationPolicy) string {
	h := sha256.New()
	h.Write([]byte(op.DocumentText))
	for _, v := range op.Variables {
		fmt.Fprintf(h, "\nV %s %s %t %s", v.Path, v.Type, v.Allowed, v.Source)
	}
	for _, o := range op.Outputs {
		fmt.Fprintf(h, "\nO %s %s", o.Path, o.Type)
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}

// temporaryPathsMissing lists the paths of spec that outputs no longer hold.
func temporaryPathsMissing(spec []string, outputs []string) []string {
	var missing []string
	for _, want := range spec {
		found := false
		for _, path := range outputs {
			if path == want || strings.HasPrefix(path, want+".") {
				found = true
			}
		}
		if !found {
			missing = append(missing, want)
		}
	}
	return missing
}
