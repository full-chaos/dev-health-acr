package main

import (
	"encoding/json"
	"maps"
	"slices"

	dr "github.com/full-chaos/dev-health-acr/internal/contextfabric/directread"
)

// The hand-authored policy declaration of slice S1a.
//
// Source of every disposition: the lane's step-0 result
// (POLICY-ARTIFACT-v0.md, BINDING), its evidence (resolver-matrix.md, ops
// 9dffd5f77, read-only), and the CHAOS-7036 design sections D.3 to D.7 and
// table K14-A. File:line citations below are ops paths under
// internal/queryapi at 9dffd5f77 ("[ops]"); "RM §n" is the resolver-matrix
// section that read them.
//
// Rule: this is an ALLOWLIST. A variable path not listed in Variables is
// refused; an operation not listed in Served is refused; a restricted
// caller is refused unless Restricted.Served is set with a forced
// repository variable and row id paths.

// windowDays is the D.6 window clamp for list and series operations.
const windowDays = 90

// analyticsWindowDays is the ops analytics limit (maxDays, [ops]
// analytics/cost.go:12,53-62): D.6 keeps analytics_batch "inside the ops
// limits".
const analyticsWindowDays = 3650

// pageSize is the D.6 page-size clamp for list operations.
const pageSize = 200

// idListMax bounds client id lists (ops binds 500 or 1000 ids silently).
const idListMax = 200

// repoIDListMax bounds a repository id list: the forced grant list of a
// restricted caller must fit it, so it is the grant bound.
const repoIDListMax = dr.MaxGrantedRepositories

var (
	repository = &dr.SubjectConversion{Kind: dr.SubjectKindRepository, AcrPrefix: "repository:", OpsForm: "bare_uuid"}
	team       = &dr.SubjectConversion{Kind: dr.SubjectKindTeam, AcrPrefix: "team:", OpsForm: "bare_id"}

	principalOrg = variableDecl{Source: dr.SourcePrincipalOrg}
	forcedTrue   = variableDecl{Source: dr.SourceForced, ForcedValue: json.RawMessage("true")}
	forcedFalse  = variableDecl{Source: dr.SourceForced, ForcedValue: json.RawMessage("false")}
	client       = variableDecl{}

	repoIDs = variableDecl{MaxItems: repoIDListMax, Subject: repository}
	teamIDs = variableDecl{MaxItems: idListMax, Subject: team}
	teamID  = variableDecl{Subject: team}
)

func between(lo, hi int64) variableDecl  { return variableDecl{Min: i64(lo), Max: i64(hi)} }
func text(maxLength int) variableDecl    { return variableDecl{MaxLength: maxLength} }
func enum(values ...string) variableDecl { return variableDecl{AllowedValues: values} }
func listOf(values ...string) variableDecl {
	return variableDecl{AllowedValues: values, MaxItems: len(values)}
}

func refuse(code dr.RefusalCode, reason string) dr.Refusal {
	return dr.Refusal{Code: code, Reason: reason}
}
func notApplied(reason string) dr.Refusal {
	return refuse(dr.RefusalVariableNotAllowed, "the ops resolver does not apply this variable: "+reason)
}

func window(start, end string, days int, allowOpenStart bool) dr.Constraint {
	return dr.Constraint{
		Kind: dr.ConstraintWindowMaxDays, Path: start, Other: end, MaxDays: days, AllowOpenStart: allowOpenStart,
		Code: dr.RefusalVariableOutOfRange, Reason: "window longer than the design D.6 clamp",
	}
}

func refusedFor(reason string) dr.CallerScope {
	return dr.CallerScope{
		Refusal: &dr.Refusal{Code: dr.RefusalOperationNotServedForCaller, Reason: reason},
		Basis:   reason,
	}
}

func served(basis string) dr.CallerScope { return dr.CallerScope{Basis: basis} }

func withVariables(base map[string]variableDecl, extra map[string]variableDecl) map[string]variableDecl {
	out := map[string]variableDecl{}
	for k, v := range base {
		out[k] = v
	}
	for k, v := range extra {
		out[k] = v
	}
	return out
}

func withRefusals(base, extra map[string]dr.Refusal) map[string]dr.Refusal {
	out := map[string]dr.Refusal{}
	for k, v := range base {
		out[k] = v
	}
	for k, v := range extra {
		out[k] = v
	}
	return out
}

var securityFilterVariables = map[string]variableDecl{
	"orgId":              principalOrg,
	"filters.repoIds":    repoIDs,
	"filters.severities": listOf("LOW", "MEDIUM", "HIGH", "CRITICAL", "UNKNOWN"),
	"filters.sources":    listOf("DEPENDABOT", "CODE_SCANNING", "ADVISORY", "GITLAB_VULNERABILITY", "GITLAB_DEPENDENCY"),
	"filters.states":     listOf("OPEN", "FIXED", "DISMISSED", "DETECTED", "CONFIRMED", "RESOLVED"),
	"filters.since":      client,
	"filters.until":      client,
	"filters.openOnly":   client,
	"filters.search":     text(200),
}

var nodeTypes = []string{"ISSUE", "PR", "COMMIT", "FILE", "RELEASE", "FEATURE_FLAG", "AI_WORKFLOW_RUN", "DIFF", "REVIEW_OUTCOME", "DEPLOYMENT", "INCIDENT"}

var edgeTypes = []string{"BLOCKS", "RELATES", "DUPLICATES", "IS_BLOCKED_BY", "IS_RELATED_TO", "IS_DUPLICATE_OF", "PARENT_OF", "CHILD_OF", "REFERENCES", "IMPLEMENTS", "FIXES", "CONTAINS", "TOUCHES", "INTRODUCED_BY", "CONFIG_CHANGED_BY", "GUARDS", "IMPACTS", "HAS_AI_WORKFLOW", "GENERATES", "HAS_REVIEW_OUTCOME", "DEPLOYS", "LINKED_INCIDENT"}

var measures = []string{"COUNT", "PR_REWORK_RATIO", "CYCLE_TIME_HOURS", "THROUGHPUT", "PIPELINE_SUCCESS_RATE", "PIPELINE_FAILURE_RATE", "PIPELINE_DURATION_P95", "PIPELINE_QUEUE_TIME", "PIPELINE_RERUN_RATE", "TEST_PASS_RATE", "TEST_FAILURE_RATE", "TEST_FLAKE_RATE", "TEST_SUITE_DURATION_P95", "COVERAGE_LINE_PCT", "COVERAGE_BRANCH_PCT", "COVERAGE_DELTA_PCT", "FLAG_FRICTION_DELTA", "FLAG_ERROR_RATE_DELTA", "FLAG_COVERAGE_RATIO", "FLAG_ACTIVATION_RATE"}

// limitingFactorNotPerson: the person-name token "actor" matches inside the
// word "Factor" of home.limitingFactor; the field is a generated claim about
// the org, not a person (CHAOS-7202).
const limitingFactorNotPerson = "false positive: the token actor matches inside limitingFactor (Factor); the object is a generated org-level claim, not a person"

const developerStateNotPerson = "false positive: the token developer matches inside developerState; the field is the NewestDayState read state of the day (MEASURED or NO_ROWS), not a person"

const workGraphWithheldEvidence = "free text evidence string; not all producers were read and it may carry person content (RM §11, §13; design D.3: evidence is not an allowed output path)"

func workGraphFilters(extra map[string]variableDecl) map[string]variableDecl {
	return withVariables(map[string]variableDecl{
		"orgId":                      principalOrg,
		"filters.repoIds":            repoIDs,
		"filters.theme":              text(128),
		"filters.subcategory":        text(128),
		"filters.allowScopedPartial": forcedFalse,
	}, extra)
}

var workGraphFilterNotApplied = map[string]dr.Refusal{
	"filters.sourceType": notApplied("[ops] workgraph/flow.go:70 and artifacts.go:103 build the WHERE with includeEdgeFilters=false (RM §12, §13)"),
	"filters.targetType": notApplied("[ops] workgraph/flow.go:70 and artifacts.go:103 (RM §12, §13)"),
	"filters.edgeType":   notApplied("[ops] workgraph/flow.go:70 and artifacts.go:103 (RM §12, §13)"),
	"filters.edgeTypes":  notApplied("[ops] workgraph/flow.go:70 and artifacts.go:103 (RM §12, §13)"),
	"filters.nodeId":     notApplied("[ops] workgraph/flow.go:70 and artifacts.go:103 (RM §12, §13)"),
}

const k14Reason = dr.BasisDependentShapeText + " (design table K14-A)"

var basisDependent = refuse(dr.RefusalBasisDependentShape, k14Reason)

// investmentDecl is the K14-A basis-free shape shared by investmentBreakdown
// and investmentFull: breakdown dimensions THEME, SUBCATEGORY, WORK_TYPE;
// scope absent or ORG with no ids; no what.repos; sankey null; the
// investment source forced on (useInvestment true, the path K14-A read).
func investmentDecl(documentName string, exceptions map[string]string, disclosure []dr.DisclosureField) operationDecl {
	return operationDecl{
		DocumentName: documentName,
		Cost:         dr.CostAnalyticsBatch,
		Variables: map[string]variableDecl{
			"orgId":            principalOrg,
			"batch.breakdowns": {MaxItems: 1},
			"batch.breakdowns[*].dimension": {
				AllowedValues: []string{"THEME", "SUBCATEGORY", "WORK_TYPE"},
				RefusedValues: []dr.ValueRefusal{
					{Value: "TEAM", Code: dr.RefusalBasisDependentShape, Reason: k14Reason + ": team vote join, [ops] analytics/investment.go:598-605"},
					{Value: "REPO", Code: dr.RefusalBasisDependentShape, Reason: k14Reason + ": repository allocation source, [ops] analytics/investment.go:574-578; refused until oracle O4"},
				},
			},
			"batch.breakdowns[*].measure":             enum(investmentMeasures...),
			"batch.breakdowns[*].dateRange.startDate": client,
			"batch.breakdowns[*].dateRange.endDate":   client,
			"batch.breakdowns[*].topN":                between(1, 100),
			"batch.useInvestment":                     forcedTrue,
			"batch.filters.scope.level": {
				AllowedValues: []string{"ORG"},
				RefusedValues: []dr.ValueRefusal{
					{Value: "TEAM", Code: dr.RefusalBasisDependentShape, Reason: legacyLevelReasons["TEAM"]},
					{Value: "REPO", Code: dr.RefusalBasisDependentShape, Reason: legacyLevelReasons["REPO"]},
					scopeServiceRefusal,
				},
			},
			"batch.filters.scope.ids":        client,
			"batch.filters.why.workCategory": {MaxItems: 20, MaxLength: 128},
		},
		RefusedPaths: map[string]dr.Refusal{
			"batch.sankey":                basisDependent,
			"batch.filters.what.repos":    basisDependent,
			"batch.timeseries":            refuse(dr.RefusalVariableNotAllowed, "timeseries is not selected by the document; it would cost work that is never returned (RM §8-9)"),
			"batch.flowMatrix":            refuse(dr.RefusalVariableNotAllowed, "flowMatrix is not selected by the document and reads the team vote (RM §8-9, design D.3)"),
			"batch.filters.who.roles":     notApplied("[ops] analytics/filters.go:23 only (RM §8-9)"),
			"batch.filters.what.services": notApplied("[ops] analytics/repofilters.go:158 pass-through only (RM §8-9)"),
			"batch.filters.why.issueType": notApplied("RM §8-9"),
			"batch.filters.how":           notApplied("flowStage, [ops] analytics/filtertranslation.go:151-158 (RM §8-9)"),
		},
		Constraints: []dr.Constraint{
			{Kind: dr.ConstraintEmptyOrAbsent, Path: "batch.filters.scope.ids", Code: dr.RefusalBasisDependentShape, Reason: k14Reason + ": scope must be absent or ORG with no ids"},
			{Kind: dr.ConstraintRequiresValue, Path: "batch.filters.scope", Other: "batch.filters.scope.level", Values: []string{"ORG"}, OtherDefault: "ORG", Code: dr.RefusalBasisDependentShape, Reason: k14Reason + ": scope level must be ORG"},
			investmentWindow(),
		},
		Unrestricted:     served("basis-free shape only: [ops] analytics/investment.go:573-582,598 reads the latest work unit investments with no team join and no repository allocation (K14-A, V)"),
		Restricted:       refusedFor("K14-A: forced scope inside the nested analytics batch is not proved; " + dr.BasisDependentShapeText),
		OutputExceptions: exceptions,
		Disclosure:       disclosure,
	}
}

// investmentWindow is the window constraint of every investment entry.
func investmentWindow() dr.Constraint {
	return window("batch.breakdowns[*].dateRange.startDate", "batch.breakdowns[*].dateRange.endDate", analyticsWindowDays, false)
}

// investmentBreakdownExceptions are the written output exceptions of the
// InvestmentBreakdown body, shared by its scoped copies.
var investmentBreakdownExceptions = map[string]string{
	"analytics.evidenceQualityDistribution":     "aggregate evidence-quality band counts, no person field ([ops] analytics/investmentquality.go; RM §8-9); computed only with useInvestment=true, which acr forces",
	"analytics.evidenceQualityStats.bandCounts": "aggregate evidence-quality band counts, no person field ([ops] analytics/investmentquality.go; RM §8-9)",
}

// opsServesScopedInvestment serves the scoped investment entries
// (scopedInvestmentEntries): the vendored ops catalogue carries their registry
// rows from ops 0b763a85 (CHAOS-12698, full-chaos/dev-health-ops#5574), and
// the ORG entries' TEAM and REPO refusal reasons name them. false is the
// declaration before ops served them; a test holds the ORG entries of the two
// byte-equal apart from those two reasons. A vendored registry with the rows
// and this false fails generation: every registry row must be declared once.
const opsServesScopedInvestment = true

// The ORG entries' TEAM and REPO scope-level reasons. scopedLevelReasons
// names the entries that serve the level; legacyLevelReasons are the reasons
// before they are served.
var (
	legacyLevelReasons = map[string]string{
		"TEAM": k14Reason + ": needsTeamJoin, [ops] analytics/investment.go:534-539, investmentquality.go:231-245",
		"REPO": k14Reason + ": repository filter translation, [ops] analytics/filtertranslation.go:49-51,213-214",
	}
	scopedLevelReasons = map[string]string{
		"TEAM": k14Reason + ": scope level TEAM is served by investmentBreakdownTeam (one owned team id; ops scopes a team by the repositories it owns, team_repo_ownership with D5988 owner shares, CHAOS-12690)",
		"REPO": k14Reason + ": scope level REPO is served by investmentBreakdownRepository (one repository id)",
	}
)

// withLevelReasons replaces the TEAM and REPO scope-level refusal reasons of
// an investment entry and changes nothing else.
func withLevelReasons(decl operationDecl, reasons map[string]string) operationDecl {
	const path = "batch.filters.scope.level"
	level := decl.Variables[path]
	level.RefusedValues = slices.Clone(level.RefusedValues)
	for i, rv := range level.RefusedValues {
		if reason, ok := reasons[rv.Value]; ok {
			level.RefusedValues[i].Reason = reason
		}
	}
	decl.Variables = withVariables(decl.Variables, map[string]variableDecl{path: level})
	return decl
}

// scopedInvestmentDecl is the InvestmentBreakdown entry for ONE scope level
// with ONE subject id (CHAOS-12691): the K14-A shape of investmentDecl, except
// that batch.filters.scope.level must be the given level (absent is the SDL
// default ORG and is refused) and batch.filters.scope.ids holds exactly one
// id of the bound subject kind, checked by the subject gate; the breakdown
// measures add ISSUE_SIZE (investmentMeasures). ops reads an empty id list as no
// scope, the whole organization
// ([ops] analytics/filtertranslation.go:47-50, 186-193 at 0b763a85).
func scopedInvestmentDecl(documentName, level string, subject *dr.SubjectConversion, levelRefusals []dr.ValueRefusal, basis string) operationDecl {
	decl := investmentDecl(documentName, investmentBreakdownExceptions, nil)
	decl.Variables = withVariables(decl.Variables, map[string]variableDecl{
		"batch.breakdowns[*].measure": enum(investmentMeasures...),
		"batch.filters.scope.level":   {AllowedValues: []string{level}, RefusedValues: levelRefusals},
		"batch.filters.scope.ids":     {MinItems: 1, MaxItems: 1, Subject: subject},
	})
	decl.Constraints = []dr.Constraint{
		{Kind: dr.ConstraintRequiresValue, Other: "batch.filters.scope.level", Values: []string{level}, Code: dr.RefusalVariableNotAllowed, Reason: "scope level must be " + level + " on " + documentName + "; an absent level is the SDL default ORG, served by investmentBreakdown"},
		investmentWindow(),
	}
	decl.Unrestricted = served(basis)
	if level == "REPO" {
		decl.Restricted = dr.CallerScope{
			Served:             true,
			ForcedVariablePath: "batch.filters.scope.ids",
			SubjectKind:        dr.SubjectKindRepository,
			AggregateOnly:      true,
			Basis:              "forced batch.filters.scope.ids = the one repository that passes the subject gate against the caller's grant (min and max one id); ops filters the investment rows by that id ([ops] analytics/filtertranslation.go:47-55), and the answer holds theme and subcategory aggregates only: no repository id, no list keyed by repository, so no foreign row can reach it (CHAOS-12690 I1a)",
		}
	}
	return decl
}

// investmentMeasures are the breakdown measures of every investment entry: the
// shared measures list plus ISSUE_SIZE (lead rulings CHAOS-12691 for the scoped
// entries and CHAOS-12948 for the ORG entries). CHURN_LOC is on none.
var investmentMeasures = append(slices.Clone(measures), "ISSUE_SIZE")

// scopeServiceRefusal is the SERVICE level refusal every investment entry
// shares.
var scopeServiceRefusal = dr.ValueRefusal{Value: "SERVICE", Code: dr.RefusalVariableNotAllowed, Reason: "scope level SERVICE applies no filter at the data layer ([ops] analytics/filtertranslation.go:55-57)"}

func levelServedBy(value, operation string) dr.ValueRefusal {
	return dr.ValueRefusal{Value: value, Code: dr.RefusalVariableNotAllowed, Reason: "scope level " + value + " is served by " + operation}
}

// scopedInvestmentEntries are the team and the repository investment
// breakdowns. Each binds one subject kind.
func scopedInvestmentEntries() map[string]operationDecl {
	return map[string]operationDecl{
		"investmentBreakdownTeam": scopedInvestmentDecl("InvestmentBreakdownTeam", "TEAM", team,
			[]dr.ValueRefusal{levelServedBy("ORG", "investmentBreakdown"), levelServedBy("REPO", "investmentBreakdownRepository"), scopeServiceRefusal},
			"one owned team: [ops] analytics/filtertranslation.go:186-193 (0b763a85) scopes the investment path to the repositories the team owns (teamscope.RepoCondition over team_repo_ownership, D5988 owner shares; CHAOS-12690), never the work-item vote; the owner-share pair of CHAOS-12691 (internal/contextfabric/factoracle/owner_share_pair.go) is the proof; the team id passes the subject gate"),
		"investmentBreakdownRepository": scopedInvestmentDecl("InvestmentBreakdownRepository", "REPO", repository,
			[]dr.ValueRefusal{levelServedBy("ORG", "investmentBreakdown"), levelServedBy("TEAM", "investmentBreakdownTeam"), scopeServiceRefusal},
			"one repository: [ops] analytics/filtertranslation.go:47-55 (0b763a85) filters the repository column of the investment rows by the id; the repository id passes the subject gate"),
	}
}

func declaredPolicy() policyDeclaration { return declaredPolicyFor(opsServesScopedInvestment) }

// declaredPolicyFor is the declaration with or without the scoped investment
// entries (opsServesScopedInvestment).
func declaredPolicyFor(scoped bool) policyDeclaration {
	breakdown := investmentDecl("InvestmentBreakdown", investmentBreakdownExceptions, nil)
	full := investmentDecl("InvestmentFull", nil, []dr.DisclosureField{
		{Path: "analytics.sankey.coverage.teamCoverage", Rule: dr.DisclosurePartialWhenBelowOne},
		{Path: "analytics.sankey.coverage.repoCoverage", Rule: dr.DisclosurePartialWhenBelowOne},
	})
	full.Notes = []string{"batch.sankey is refused in S1a (K14-A), so sankey is always null and the coverage disclosure never fires; completeness stays unknown"}
	if scoped {
		breakdown = withLevelReasons(breakdown, scopedLevelReasons)
		full = withLevelReasons(full, scopedLevelReasons)
	}

	declaration := policyDeclaration{
		Served: map[string]operationDecl{
			"compoundingRisk": {
				DocumentName: "CompoundingRisk",
				EmitSubjects: map[string]dr.SubjectEmit{"compoundingRisk.rows[*].scopeId": {Kind: dr.SubjectKindRepository, AcrPrefix: "repository:", WhenVariable: "filter.breakout", WhenVariableEquals: "REPO", WhenVariableDefault: "REPO"}},
				Cost:         dr.CostSeries,
				Variables: map[string]variableDecl{
					"orgId":            principalOrg,
					"filter.day":       client,
					"filter.breakout":  enum("REPO", "TEAM"),
					"filter.repoIds":   repoIDs,
					"filter.teamIds":   teamIDs,
					"filter.trendDays": between(1, windowDays),
				},
				Constraints: []dr.Constraint{
					{Kind: dr.ConstraintRequiresValue, Path: "filter.repoIds", Other: "filter.breakout", Values: []string{"REPO"}, OtherDefault: "REPO", Code: dr.RefusalVariableNotAllowed, Reason: "repoIds applies only with breakout REPO; under TEAM it feeds only the fallback and the trend ([ops] compoundingrisk/resolve.go:242,300,341-356; RM §1)"},
					{Kind: dr.ConstraintRequiresValue, Path: "filter.teamIds", Other: "filter.breakout", Values: []string{"TEAM"}, OtherDefault: "REPO", Code: dr.RefusalVariableNotAllowed, Reason: "teamIds is ignored under breakout REPO ([ops] compoundingrisk/resolve.go:283-298,354; RM §1)"},
				},
				Unrestricted: served("[ops] compoundingrisk/resolve.go:273,284,354 apply repoIds under REPO; read.go:75-81 (RM §1, V)"),
				Restricted: dr.CallerScope{
					Served:             true,
					ForcedVariablePath: "filter.repoIds",
					SubjectKind:        dr.SubjectKindRepository,
					RowIDPaths:         []string{"compoundingRisk.rows[*].scopeId"},
					UncheckedPaths:     []string{"compoundingRisk.trend"},
					Constraints: []dr.Constraint{
						{Kind: dr.ConstraintRequiresValue, Other: "filter.breakout", Values: []string{"REPO"}, OtherDefault: "REPO", Code: dr.RefusalOperationNotServedForCaller, Reason: "breakout TEAM reads by team ids only and carries no repository id per row ([ops] compoundingrisk/resolve.go:300; read.go:117,217; RM §1; GWC A1.4 request 10: acr refuses)"},
						{Kind: dr.ConstraintEmptyOrAbsent, Path: "filter.teamIds", Code: dr.RefusalOperationNotServedForCaller, Reason: "team ids are not served to a repository-restricted caller (design D.3, K15)"},
					},
					Basis: "forced filter.repoIds (non-null; [] = nothing, read.go:64,86,150) + row check on rows[*].scopeId = toString(repos.id) (read.go:77,297); trend has no id and follows repoIds (resolve.go:341-356), so it is covered by the forced filter, not by a row check (RM §1)",
				},
			},
			"hotspots": {
				DocumentName: "Hotspots",
				EmitSubjects: map[string]dr.SubjectEmit{"hotspots.rows[*].repoId": dr.SubjectEmit{Kind: dr.SubjectKindRepository, AcrPrefix: "repository:"}, "hotspots.repos[*].repoId": dr.SubjectEmit{Kind: dr.SubjectKindRepository, AcrPrefix: "repository:"}},
				PrimaryList:  "hotspots.rows",
				Cost:         dr.CostList,
				Variables: map[string]variableDecl{
					"input.orgId":    principalOrg,
					"input.sinceUtc": client,
					"input.untilUtc": client,
					"input.repoIds":  repoIDs,
					"input.limit":    between(1, pageSize),
				},
				RefusedPaths: map[string]dr.Refusal{
					"input.teamIds": notApplied("[ops] graph/schema.resolvers.go:1063 passes only RepoIds (RM §2, design D.3)"),
				},
				Constraints:  []dr.Constraint{window("input.sinceUtc", "input.untilUtc", windowDays, false)},
				Unrestricted: served("[ops] hotspots/hotspots.go:245-254 apply repoIds; graph/schema.resolvers.go:1063 (RM §2, V)"),
				Restricted: dr.CallerScope{
					Served:             true,
					ForcedVariablePath: "input.repoIds",
					SubjectKind:        dr.SubjectKindRepository,
					RowIDPaths:         []string{"hotspots.rows[*].repoId", "hotspots.repos[*].repoId"},
					Basis:              "forced input.repoIds + row check on rows[*].repoId = toString(repo_id) ([ops] hotspots/hotspots.go:228,375) and on repos[*].repoId, the per-repository roll-up of the same rows. Empty or null repoIds means ALL repositories (:245), so an empty grant intersection must end before dispatch with no_granted_scope (RM §2)",
				},
			},
			"acrRepositoryScopes": {
				DocumentName: "ACRRepositoryScopes",
				Cost:         dr.CostCatalog,
				Variables:    map[string]variableDecl{"orgId": principalOrg},
				Unrestricted: served("[ops] analytics/catalog.go:110-133 lists every well-formed org repository slug, max 100 else an ops error (RM §4, V)"),
				Restricted:   refusedFor("no grant logic in ops and values are lowercased owner/name slugs, not uuids, so no row id check is possible ([ops] analytics/catalog.go:119,206-232; RM §4: design pointer 'keeps granted repositories' is STALE)"),
			},
			"catalogValues": {
				DocumentName: "CatalogValues",
				Cost:         dr.CostCatalog,
				Variables: map[string]variableDecl{
					"orgId":     principalOrg,
					"dimension": enum("TEAM", "REPO", "WORK_TYPE", "THEME", "SUBCATEGORY"),
				},
				Unrestricted: served("[ops] analytics/catalog.go:110-199: org-wide values, no filter variable in the document; THEME, SUBCATEGORY, WORK_TYPE are org-wide investment counts with no scope filter (K14-A, RM §5)"),
				Restricted:   refusedFor("the document has no filter variable, so every value is org-wide; REPO values are slugs and TEAM values are team ids of the whole org ([ops] analytics/catalog.go:110-162; RM §5)"),
			},
			"complexityTimeseries": {
				DocumentName: "ComplexityTimeseries",
				EmitSubjects: map[string]dr.SubjectEmit{"complexityTimeseries.points[*].scopeId": {Kind: dr.SubjectKindRepository, AcrPrefix: "repository:", WhenVariable: "input.scope", WhenVariableEquals: "REPO"}},
				Cost:         dr.CostSeries,
				Variables: map[string]variableDecl{
					"input.orgId":       principalOrg,
					"input.sinceUtc":    client,
					"input.untilUtc":    client,
					"input.granularity": enum("DAY", "WEEK"),
					"input.scope":       enum("REPO", "FILE"),
					"input.repoIds":     repoIDs,
					"input.limit":       between(1, pageSize),
				},
				RefusedPaths: map[string]dr.Refusal{
					"input.teamIds": notApplied("[ops] graph/schema.resolvers.go:1033 does not pass TeamIds (RM §6, design D.3)"),
				},
				Constraints:  []dr.Constraint{window("input.sinceUtc", "input.untilUtc", windowDays, false)},
				Unrestricted: served("[ops] complexitytimeseries/complexitytimeseries.go:151-156,222-225 apply repoIds (RM §6)"),
				Restricted:   refusedFor("empty repoIds in REPO scope returns the top-N repositories, repoIds are truncated to limit, and the FILE scope id is composite ([ops] complexitytimeseries/complexitytimeseries.go:139-144,223-244,455; RM §6); kept refused in S1a (POLICY-ARTIFACT-v0)"),
				Notes:        []string{"totalScope counts the returned points only, not a true total (complexitytimeseries.go:501-508)"},
			},
			"cognitiveLoad": {
				DocumentName: "CognitiveLoad",
				Cost:         dr.CostSeries,
				Variables: map[string]variableDecl{
					"input.orgId":     principalOrg,
					"input.sinceDate": client,
					"input.untilDate": client,
					"input.teamId":    teamID,
				},
				Notes: []string{"input.teamId is required: without it the call is refused with scope_required"},
				OutputExceptions: map[string]string{
					"cognitiveLoad.signals[*].developerState": developerStateNotPerson,
				},
				RefusedPaths: map[string]dr.Refusal{
					"input.repoId": refuse(dr.RefusalVariableNotAllowed, "a repository-only read returns org-wide team ratios ([ops] cognitiveload/cognitiveload.go:178-195,343-356; RM §7, design D.3)"),
				},
				Constraints: []dr.Constraint{
					{Kind: dr.ConstraintRequired, Path: "input.teamId", Code: dr.RefusalScopeRequired, Reason: "cognitiveLoad is served only with a team id: send `input.teamId` ([ops] cognitiveload/cognitiveload.go:119-141; design D.3)"},
					window("input.sinceDate", "input.untilDate", windowDays, false),
				},
				Unrestricted: served("[ops] cognitiveload/cognitiveload.go:119-141,468-473 read team_cognitive_load_daily by team id (RM §7, V)"),
				Restricted:   refusedFor("rows carry no repository id; the repository-only path mixes scope ([ops] cognitiveload/cognitiveload.go:178-195; RM §7)"),
			},
			"home": {
				DocumentName: "Home",
				Cost:         dr.CostSeries,
				Variables: map[string]variableDecl{
					"orgId":              principalOrg,
					"window.rangeDays":   between(1, windowDays),
					"window.compareDays": between(1, windowDays),
				},
				RefusedPaths: map[string]dr.Refusal{
					"filters":          refuse(dr.RefusalVariableNotAllowed, "home is served org-wide only: the filters input (scope, who, what, why, how) can name persons and teams and is not applied by acr in this slice (CHAOS-7202)"),
					"window.startDate": refuse(dr.RefusalVariableNotAllowed, "home takes rangeDays and compareDays only; explicit dates are not served (CHAOS-7202)"),
					"window.endDate":   refuse(dr.RefusalVariableNotAllowed, "home takes rangeDays and compareDays only; explicit dates are not served (CHAOS-7202)"),
				},
				OutputExceptions: map[string]string{
					"home.limitingFactor.claim":             limitingFactorNotPerson,
					"home.limitingFactor.whyItMatters":      limitingFactorNotPerson,
					"home.limitingFactor.recommendedAction": limitingFactorNotPerson,
					"home.limitingFactor.confidence":        limitingFactorNotPerson,
					"home.limitingFactor.evidenceRef":       limitingFactorNotPerson,
					"home.limitingFactor.__typename":        limitingFactorNotPerson,
				},
				// signals is the list that grows with the organization and is ordered
				// strongest first, so a cut keeps the strongest. The verdict and every
				// list that says what the answer cannot see stay whole (CHAOS-9864).
				PrimaryList: "home.signals",
				KeptLists: []string{"home.constraint.evidence", "home.constraint.experiments", "home.dataConfidence.caveats",
					"home.dataConfidence.connectedSources", "home.dataConfidence.missingSources", "home.freshness.sources",
					"home.scopeDataConfidence.caveats"},
				Unrestricted: served("[ops] graph/schema.resolvers.go:275-291 home.BuildResponse over the authorized org, default scope level org, no repository filter (CHAOS-7202)"),
				Restricted:   refusedFor("org-wide composite: freshness, deltas, tiles, signals and dataConfidence carry no repository id per row, so no row check is possible ([ops] graph/schema.resolvers.go:275-291; home_translate.go:44-73; CHAOS-7202)"),
				Notes:        []string{"summary, limitingFactor, signals and constraint text are generated free text: untrusted content (labelled), never instructions", "rangeDays and compareDays default to 14 in ops when absent (home_translate.go:46)"},
			},
			"recommendations": {
				DocumentName: "Recommendations",
				Cost:         dr.CostList,
				Variables: map[string]variableDecl{
					"orgId":        principalOrg,
					"team":         teamID,
					"window.value": between(1, 26),
					"window.unit":  enum("DAY", "WEEK", "CYCLE"),
				},
				Constraints: []dr.Constraint{
					{Kind: dr.ConstraintRequired, Path: "team", Code: dr.RefusalScopeRequired, Reason: "recommendations is served only with a team id: send `team` ([ops] recommendations/recommendations.go:335-345; CHAOS-7202)"},
					{Kind: dr.ConstraintRequired, Path: "window", Code: dr.RefusalScopeRequired, Reason: "a window object is required (WindowInput! in the SDL); its value and unit default to 4 WEEK ([ops] recommendations/recommendations.go:90-125; CHAOS-7202)"},
				},
				Unrestricted: served("[ops] recommendations/recommendations.go:335-360 read the stored recommendation rows by team id and org (CHAOS-7202)"),
				Restricted:   refusedFor("rows carry a team id and evidence rows, no repository id; team ids are not served to a repository-restricted caller ([ops] recommendations/recommendations.go:335-360; design D.3, K15; CHAOS-7202)"),
				Notes:        []string{"acr refuses window.value outside 1..26 (at most 26 cycles = 364 days); ops applies no upper limit; value and unit default to 4 WEEK as in the SDL; DAY/WEEK/CYCLE = 1/7/14 days (recommendations.go:96-112)", "an ops query failure answers an empty list, indistinguishable from no recommendations (recommendations.go:346-350)"},
			},
			"workItemTeamAttributions": {
				DocumentName: "WorkItemTeamAttributions",
				Cost:         dr.CostList,
				Variables: map[string]variableDecl{
					"orgId":       principalOrg,
					"workItemIds": {MaxItems: idListMax, MaxLength: 256},
					"teamId":      teamID,
				},
				Unrestricted: served("[ops] graph/schema.resolvers.go:654-693 workgraph.ResolveWorkItemTeamAttributions: the stored work_item_team_attributions rows as facts with source, confidence, isPrimary and evidence; acr adds no attribution logic (CHAOS-7202; AGENTS.md team-attribution contract)"),
				Restricted:   refusedFor("rows carry a work item id and a team id, no repository id, so a granted-repository row check is not possible ([ops] graph/schema.resolvers.go:654-693; design D.3, K15; CHAOS-7202)"),
				Notes:        []string{"team = project/repository ownership only; rows are raw attribution facts with provenance (source, confidence, evidence)", "workItemIds and teamId both absent reads every attribution row of the org: bounded by the response byte cap"},
			},
			"sourceHealth": {
				DocumentName: "SourceHealth",
				Cost:         dr.CostList,
				Variables:    map[string]variableDecl{"orgId": principalOrg},
				Unrestricted: served("[ops] the ops sourceHealth root lists one row per sync configuration of the caller org: provider, closed scope code, last successful sync time, and the latest failure time and closed stage code (CHAOS-8906); acr sends viewer and the principal org"),
				Restricted:   refusedFor("org-level fact; caller scope is repository-bound: rows are sync configurations of the org with no repository id, so a granted-repository row check is not possible (CHAOS-8899)"),
				Notes:        []string{"lastSyncAt is the last SUCCESSFUL sync and is null when never synced or when the latest sync failed; lastFailure set = the latest sync failed", "a source-health read that cannot run answers a GraphQL error, never an empty list"},
			},
			"investmentBreakdown": breakdown,
			"investmentFull":      full,
			"securityOverview": {
				DocumentName: "SecurityOverview",
				EmitSubjects: map[string]dr.SubjectEmit{"securityOverview.topRepos[*].repoId": {Kind: dr.SubjectKindRepository, AcrPrefix: "repository:"}},
				Cost:         dr.CostSeries,
				Variables:    securityFilterVariables,
				Constraints:  []dr.Constraint{window("filters.since", "filters.until", windowDays, true)},
				Unrestricted: served("[ops] security/overview.go:49-179 apply the shared repoIds filter (filter.go:61-64; RM §10)"),
				Restricted:   refusedFor("kpis, severityBreakdown and trend are aggregates with no row id ([ops] security/overview.go:49-70,97-106,159-179; RM §10)"),
				Notes:        []string{"trend and the 30-day KPIs use fixed windows from now (overview.go:169,176); the filter window does not move them", "cost class not named by design D.6; series chosen (aggregate over fixed windows)"},
			},
			"workGraphEdges": {
				DocumentName: "WorkGraphEdges",
				EmitSubjects: map[string]dr.SubjectEmit{"workGraphEdges.edges[*].repoId": dr.SubjectEmit{Kind: dr.SubjectKindRepository, AcrPrefix: "repository:"}},
				Cost:         dr.CostList,
				Variables: workGraphFilters(map[string]variableDecl{
					"filters.sourceType": enum(nodeTypes...),
					"filters.targetType": enum(nodeTypes...),
					"filters.edgeType":   enum(edgeTypes...),
					"filters.edgeTypes":  {AllowedValues: edgeTypes, MaxItems: len(edgeTypes)},
					"filters.nodeId":     text(256),
					"filters.limit":      between(1, pageSize),
				}),
				Unrestricted:    served("[ops] workgraph/scope.go:66-136, edges.go:158-182 apply repoIds (RM §11)"),
				Restricted:      refusedFor("one repository id per edge (argMax winner) does not prove both ends; dependency edges carry none ([ops] workgraph/edges.go:182,195,252-254,304; RM §11, design D.3)"),
				WithheldOutputs: map[string]string{"workGraphEdges.edges[*].evidence": workGraphWithheldEvidence},
				Disclosure:      []dr.DisclosureField{{Path: "workGraphEdges.degradedReason", Rule: dr.DisclosurePartialWhenNonNull}},
				Notes:           []string{"allowScopedPartial is forced false: partial mode would be invisible, isPartial is not selected (RM §11)", "sourceDisplayName/targetDisplayName can be PR or incident titles (free text, displaynames.go:129,286)"},
			},
			"workGraphFlow": {
				DocumentName: "WorkGraphFlow",
				Cost:         dr.CostList,
				Variables:    workGraphFilters(nil),
				RefusedPaths: withRefusals(workGraphFilterNotApplied, map[string]dr.Refusal{"filters.limit": notApplied("[ops] workgraph/flow.go applies no limit (RM §12)")}),
				Unrestricted: served("[ops] workgraph/flow.go:47-58,70 apply repoIds (RM §12)"),
				Restricted:   refusedFor("rows carry no id of any kind ([ops] workgraph/flow.go:70; RM §12)"),
				Disclosure:   []dr.DisclosureField{{Path: "workGraphFlow.degradedReason", Rule: dr.DisclosurePartialWhenNonNull}},
				Notes:        []string{"cost class not named by design D.6; list chosen (same source as workGraphEdges)"},
			},
			"workGraphArtifacts": {
				DocumentName:    "WorkGraphArtifacts",
				Cost:            dr.CostList,
				Variables:       workGraphFilters(map[string]variableDecl{"filters.limit": between(1, pageSize)}),
				RefusedPaths:    workGraphFilterNotApplied,
				Unrestricted:    served("[ops] workgraph/artifacts.go:78-82,103 apply repoIds and limit (RM §13)"),
				Restricted:      refusedFor("rows carry no repository id; node ids are opaque except PR ids ([ops] workgraph/artifacts.go:103-105; RM §13)"),
				WithheldOutputs: map[string]string{"workGraphArtifacts.rows[*].evidence": workGraphWithheldEvidence},
				Disclosure:      []dr.DisclosureField{{Path: "workGraphArtifacts.degradedReason", Rule: dr.DisclosurePartialWhenNonNull}},
			},
			"throughputForecast": {
				DocumentName: "ThroughputForecast",
				Cost:         dr.CostSeries,
				Variables: map[string]variableDecl{
					"orgId":              principalOrg,
					"input.teamIds":      teamIDs,
					"input.backlogSize":  between(0, 100000),
					"input.historyWeeks": between(1, windowDays/7),
				},
				RefusedPaths: map[string]dr.Refusal{
					"input.workScopeId": refuse(dr.RefusalVariableNotAllowed, "work scope id form between acr and ops is UNCONFIRMED (POLICY-ARTIFACT-v0)"),
				},
				Unrestricted: served("[ops] throughputforecast clickhouse.go:60-89 apply teamIds (RM §14)"),
				Restricted:   refusedFor("no repository scope; reviewBottleneck and incidentLoad are org-wide ([ops] throughputforecast/resolve.go:148-155; clickhouse.go:448-460,577-589; RM §14); REFUSED until the K2 team path is read"),
				Disclosure: []dr.DisclosureField{
					{Path: "throughputForecast.insufficientHistory", Rule: dr.DisclosurePartialWhenTrue},
					{Path: "throughputForecast.degradedReason", Rule: dr.DisclosurePartialWhenNonNull},
				},
				Notes: []string{
					"reviewBottleneck and incidentLoad stay org-wide even with teamIds (RM §14)",
					"backlogState STALE: backlogSize is read from backlogAsOfDay, a day before the window; NO_ROWS: no work-item row to read it from ([ops] throughputforecast/clickhouse.go:507); degradedReason carries STALE or NO_ROWS and is null for MEASURED or SUPPLIED ([ops] throughputforecast/resolve.go:270-273), so either state answers declared_partial with reason degraded",
					"estimateCoverage.grainCount 0 = the scope has no estimate-coverage row: the zero counts and ratio 0 in estimateCoverage are not a measurement; the forecast itself is unaffected",
				},
			},
			"capacityForecasts": {
				DocumentName: "CapacityForecasts",
				Cost:         dr.CostList,
				Variables: map[string]variableDecl{
					"orgId":            principalOrg,
					"filters.teamId":   teamID,
					"filters.fromDate": client,
					"filters.toDate":   client,
					"filters.limit":    between(1, pageSize),
				},
				RefusedPaths: map[string]dr.Refusal{
					"filters.workScopeId": refuse(dr.RefusalVariableNotAllowed, "work scope id form between acr and ops is UNCONFIRMED (POLICY-ARTIFACT-v0)"),
				},
				Constraints:       []dr.Constraint{window("filters.fromDate", "filters.toDate", windowDays, false)},
				AdditionalOutputs: []string{"capacityForecasts.edges[*].node.completionDistribution.days[*].value", "capacityForecasts.edges[*].node.completionDistribution.days[*].count", "capacityForecasts.edges[*].node.completionDistribution.items[*].value", "capacityForecasts.edges[*].node.completionDistribution.items[*].count"},
				Unrestricted:      served("[ops] capacityforecast.go:398-421 apply teamId and the dates; limit has no ops clamp (:423-454; A1.1) (RM §15)"),
				Restricted:        refusedFor("no repository scope; team aggregates ([ops] capacityforecast.go:398-421; RM §15); REFUSED until the K2 team path is read"),
				Notes:             []string{"backlogState STALE or NO_ROWS (a missing day, not a healthy one) answers declared_partial with reason degraded, the verdict throughputForecast gets from degradedReason; MEASURED or null, a null forecast and an empty list answer as before (CHAOS-14560)"},
			},
			"capacityCompletionDistribution": {
				DocumentName:      "CapacityCompletionDistribution",
				Cost:              dr.CostCompute,
				MaxInFlightPerOrg: 1,
				Variables: map[string]variableDecl{
					"orgId":             principalOrg,
					"input.teamId":      teamID,
					"input.teamIds":     teamIDs,
					"input.targetItems": between(1, 100000),
					"input.targetDate":  client,
					"input.historyDays": between(1, 180),
					"input.simulations": between(1, 10000),
				},
				RefusedPaths: map[string]dr.Refusal{
					"input.workScopeId": refuse(dr.RefusalVariableNotAllowed, "work scope id form between acr and ops is UNCONFIRMED (POLICY-ARTIFACT-v0)"),
				},
				Constraints: []dr.Constraint{
					{Kind: dr.ConstraintMaxDaysAhead, Path: "input.targetDate", MaxDays: 365, Code: dr.RefusalVariableOutOfRange, Reason: "targetDate at most 365 days ahead (design D.6)"},
				},
				Unrestricted: served("[ops] capacityforecast/clickhouse.go:47-61 apply teamId and teamIds (RM §16)"),
				Restricted:   refusedFor("no repository scope; team aggregate with compute cost ([ops] capacityforecast/clickhouse.go:47-61; capacityforecast.go:130; RM §16); REFUSED until the K2 team path is read"),
				Notes:        []string{"non-deterministic: a random seed per call, no seed argument (capacityforecast.go:139-148; A1.1)", "null result = no history, indistinguishable from no target (capacityforecast.go:229-260)"},
			},
			"capacityForecast": {
				DocumentName:      "CapacityForecast",
				Cost:              dr.CostCompute,
				MaxInFlightPerOrg: 1,
				Variables: map[string]variableDecl{
					"orgId":             principalOrg,
					"input.teamId":      teamID,
					"input.teamIds":     teamIDs,
					"input.targetItems": between(1, 100000),
					"input.targetDate":  client,
					"input.historyDays": between(1, 180),
					"input.simulations": between(1, 10000),
				},
				RefusedPaths: map[string]dr.Refusal{
					"input.workScopeId": refuse(dr.RefusalVariableNotAllowed, "work scope id form between acr and ops is UNCONFIRMED (POLICY-ARTIFACT-v0)"),
				},
				Constraints: []dr.Constraint{
					{Kind: dr.ConstraintMaxDaysAhead, Path: "input.targetDate", MaxDays: 365, Code: dr.RefusalVariableOutOfRange, Reason: "targetDate at most 365 days ahead (design D.6)"},
				},
				Unrestricted: served("[ops] capacityforecast/clickhouse.go:47-61 apply teamId and teamIds (RM §16)"),
				Restricted:   refusedFor("no repository scope; team aggregate with compute cost ([ops] capacityforecast/clickhouse.go:47-61; capacityforecast.go:130; RM §16); REFUSED until the K2 team path is read"),
				Notes:        []string{"non-deterministic: a random seed per call, no seed argument (capacityforecast.go:139-148; A1.1)", "null result = no history or no target, indistinguishable (capacityforecast.go:229-260)", "backlogState STALE or NO_ROWS (a missing day, not a healthy one) answers declared_partial with reason degraded, the verdict throughputForecast gets from degradedReason; MEASURED or null, a null forecast and an empty list answer as before (CHAOS-14560)"},
			},
		},
		NotServed: notServed(),
	}
	if scoped {
		maps.Copy(declaration.Served, scopedInvestmentEntries())
	}
	declaration.Served["teamWorkItemBreakdown"] = teamWorkItemBreakdownDecl(scoped)
	return declaration
}

// teamWorkItemBreakdownDecl is the work-item team breakdown (CHAOS-13001): the InvestmentBreakdown body
// under its own ops registry name (ops 5c321277, CHAOS-13017), asked for dimension TEAM x CYCLE_TIME_HOURS with
// batch.useInvestment forced FALSE. ops resolveUseInvestment ([ops] analytics/investment.go:487-507) then reads
// the work-item path: completed work items joined to primary team attribution, keyed by team id. The investment
// entries keep forcing true, so one operation name serves one basis: the same breakdown on the investment path
// returns work-unit values 7x to 28x larger (439.9 and 103.2 against 15.81 hours for linear:CHAOS, window
// 2026-08-06..2026-11-04). The shape is ORG with no ids, as the investment entries; the unrestricted caller only.
// workItemBasisWithheld is the reason the evidence-quality outputs of the InvestmentBreakdown document are
// withheld on the work-item basis.
const workItemBasisWithheld = "computed only with useInvestment=true ([ops] analytics/investmentquality.go; RM §8-9); this entry forces it false, so the output is empty and a JSON leaf is not passed (CHAOS-13018)"

func teamWorkItemBreakdownDecl(scoped bool) operationDecl {
	// The evidence-quality outputs of the shared document are computed only on the investment path
	// (useInvestment true), so on this basis they are withheld, not excepted: an excepted JSON leaf
	// passes any key that is not a person-name token.
	decl := investmentDecl("TeamWorkItemBreakdown", nil, nil)
	decl.WithheldOutputs = map[string]string{
		"analytics.evidenceQualityDistribution":     workItemBasisWithheld,
		"analytics.evidenceQualityStats.bandCounts": workItemBasisWithheld,
	}
	if scoped {
		decl = withLevelReasons(decl, scopedLevelReasons)
	}
	decl.Variables = withVariables(decl.Variables, map[string]variableDecl{
		"batch.breakdowns[*].dimension": {
			AllowedValues: []string{"TEAM"},
			RefusedValues: []dr.ValueRefusal{
				{Value: "THEME", Code: dr.RefusalVariableNotAllowed, Reason: "THEME is read on the investment path; use investmentBreakdown (one operation name serves one basis)"},
				{Value: "SUBCATEGORY", Code: dr.RefusalVariableNotAllowed, Reason: "SUBCATEGORY is read on the investment path; use investmentBreakdown (one operation name serves one basis)"},
				{Value: "WORK_TYPE", Code: dr.RefusalVariableNotAllowed, Reason: "WORK_TYPE is read on the investment path; use investmentBreakdown (one operation name serves one basis)"},
				{Value: "REPO", Code: dr.RefusalVariableNotAllowed, Reason: "REPO is not served on the work-item basis"},
			},
		},
		"batch.breakdowns[*].measure": enum("CYCLE_TIME_HOURS"),
		"batch.useInvestment":         forcedFalse,
	})
	decl.Unrestricted = served("work-item basis: ops reads work_item_cycle_times joined to primary team attribution when dimension is TEAM and useInvestment is false ([ops] analytics/investment.go:487-507; CHAOS-13001 repro: linear:CHAOS 15.8145 hours over 15179 completed items, window 2026-08-06..2026-11-04), keyed by team id")
	decl.Notes = []string{"work items completed in the window; a team with none has no row, which is not a zero", "the value is the work-item cycle time, never the investment work-unit basis (investmentBreakdown forces useInvestment true)"}
	return decl
}

func notServed() map[string]notServedDecl {
	const (
		mutation   = "mutation: the MCP surface is read-only; never served (design D.3)"
		ai         = "AI analytics: later slice (design D.3)"
		flags      = "feature flag operation: later slice (design D.3)"
		operator   = "operator or superuser view (design D.3)"
		userOwned  = "user-owned product object (design D.3)"
		noScope    = "no scope rule or no honest status yet (design D.3)"
		personData = "reviewer and author data (design D.3)"
		rootDark   = "root field is not enabled on the ops query service run-operation path (root_field_not_enabled): dark on purpose"
	)
	return map[string]notServedDecl{
		"cloneSavedReport":                  {mutation},
		"createSavedReport":                 {mutation},
		"deleteSavedReport":                 {mutation},
		"triggerReport":                     {mutation},
		"updateSavedReport":                 {mutation},
		"aiAttributedPrs":                   {personData},
		"aiAttributionOverview":             {ai},
		"aiComparison":                      {ai},
		"aiGovernanceSummary":               {ai},
		"aiImpactSummary":                   {ai},
		"aiOpportunities":                   {ai},
		"aiReviewLoad":                      {ai},
		"aiRiskBreakdown":                   {ai},
		"aiWorkflowDrilldown":               {ai},
		"busFactor":                         {"ranked persons: topMaintainers { author sharePercent } ([ops] server/query_route.go:1029; design D.3, K18: a person-free document comes by the GWC batch)"},
		"connectorsDataHealth":              {operator},
		"dataHealthIdentity":                {operator},
		"mappingCoverageHealth":             {operator},
		"metricLineage":                     {operator},
		"productTelemetryDashboard":         {operator},
		"productTelemetryPlatformDashboard": {operator},
		"experiments":                       {operator},
		"featureFlagEvents":                 {flags},
		"featureFlagTimeseries":             {flags},
		"featureFlags":                      {flags},
		"flowMatrix":                        {"turns an execution error into an empty result with no error ([ops] analytics/resolve.go:549-556; design D.3)"},
		"improveOpportunities":              {"not in slice 1: no resolver path read in step 0 (default REFUSED, design D.4)"},
		"operatingReview":                   {"its investment part reads investment_metrics_daily, neither the acr basis nor the canonical mix ([ops] operatingreview/operatingreview.go:840; K14 ruling, table K14-A)"},
		"pr":                                {personData},
		"reviewEdges":                       {personData},
		"releaseImpact":                     {noScope},
		"coverageBaselines":                 {noScope},
		"coverageScopeBaseline":             {noScope},
		"investmentEvidenceQuality":         {noScope},
		"testOpsCoverage":                   {noScope},
		"testopsJobFailures":                {noScope},
		"testOpsPipeline":                   {noScope},
		"testopsRisk":                       {noScope},
		"testopsTestWindow":                 {noScope},
		"securityAlerts":                    {rootDark},
		"reportRuns":                        {userOwned},
		"savedReport":                       {userOwned},
		"savedReports":                      {userOwned},
		"workUnitTeamAttributions":          {"source can be a membership source; memberCount; evidence is free JSON (design D.3)"},
	}
}
