package devhealthfacts

import (
	"sort"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	contractsv1 "github.com/full-chaos/dev-health-acr/internal/contracts/v1"
)

// Field declarations for direct fact reads (CHAOS-7073). factKindFields
// returns what a fact of one kind may carry: every scalar field and table
// column its provider emits, with type, nullability, unit, and which values
// name ANOTHER subject (those go through the subject gate before a direct
// read leaves acr-api).
//
// Every registered kind has an entry here (CHAOS-7120 declared the twelve
// entity kinds); a kind with none is not served by the direct read tools,
// and chaos7073_field_declarations_test.go fails on it.
// The catalogue-truth test drives every provider and fails when a provider
// emits a field or column that is not declared here, or when a declaration
// is never emitted.
//
// Conventions:
//   - Aggregate marks a scalar computed over every repository or team a team
//     or project subject reaches (decision K2).
//   - Score marks a judged value (decision K7); its DriversTable names the
//     declared table that explains it.
//   - A subject reference on a column applies to every row of the table; a
//     label column (team_name, scope_name) travels with its reference column
//     in the same row and declares none.

var (
	declTeamOnly         = []contextfabric.SubjectKind{contextfabric.SubjectTeam}
	declProjectOnly      = []contextfabric.SubjectKind{contextfabric.SubjectProject}
	declRepositoryOnly   = []contextfabric.SubjectKind{contextfabric.SubjectRepository}
	declTeamProject      = []contextfabric.SubjectKind{contextfabric.SubjectTeam, contextfabric.SubjectProject}
	declOrganizationOnly = []contextfabric.SubjectKind{contextfabric.SubjectOrganization}
	declRepoTeamOrg      = []contextfabric.SubjectKind{contextfabric.SubjectRepository, contextfabric.SubjectTeam, contextfabric.SubjectOrganization}
	declRepoTeam         = []contextfabric.SubjectKind{contextfabric.SubjectRepository, contextfabric.SubjectTeam}
	declWorkItemOnly     = []contextfabric.SubjectKind{contextfabric.SubjectWorkItem}
	declCIRunOnly        = []contextfabric.SubjectKind{contractsv1.ContextFabricSubjectCIRun}
	declDeploymentOnly   = []contextfabric.SubjectKind{contextfabric.SubjectDeployment}
	declIncidentOnly     = []contextfabric.SubjectKind{contextfabric.SubjectIncident}
	declPullRequestOnly  = []contextfabric.SubjectKind{contextfabric.SubjectPullRequest}
)

type fieldDecl = contextfabric.FactFieldDeclaration
type columnDecl = contextfabric.FactColumnDeclaration

func fStr(name string) fieldDecl { return fieldDecl{Name: name, Type: contextfabric.FactFieldString} }
func fInt(name, unit string) fieldDecl {
	return fieldDecl{Name: name, Type: contextfabric.FactFieldInteger, Unit: unit}
}
func fNum(name, unit string) fieldDecl {
	return fieldDecl{Name: name, Type: contextfabric.FactFieldNumber, Unit: unit}
}
func fBool(name string) fieldDecl { return fieldDecl{Name: name, Type: contextfabric.FactFieldBoolean} }

func fTable(name string, columns ...columnDecl) fieldDecl {
	return fieldDecl{Name: name, Type: contextfabric.FactFieldTable, Columns: columns}
}

func declNullable(d fieldDecl) fieldDecl { d.Nullable = true; return d }
func declFresh(d fieldDecl) fieldDecl    { d.Freshness = true; return d }

// declCallerScoped marks a count computed over the caller's authorized items
// only; it is served with a population-scope label.
func declCallerScoped(d fieldDecl) fieldDecl { d.CallerScoped = true; return d }

func declAggregate(d fieldDecl) fieldDecl {
	d.Aggregate = true
	return d
}
func declScore(drivers string, d fieldDecl) fieldDecl {
	d.Score = true
	d.DriversTable = drivers
	return d
}
func declRef(ref *contextfabric.FactSubjectRefDeclaration, d fieldDecl) fieldDecl {
	d.SubjectRef = ref
	return d
}

// on limits every declaration to the given subject kinds.
func declOn(kinds []contextfabric.SubjectKind, fields ...fieldDecl) []fieldDecl {
	out := make([]fieldDecl, len(fields))
	for i, field := range fields {
		field.SubjectKinds = kinds
		out[i] = field
	}
	return out
}

// fDaily declares a table field that is one row per day of one subject.
func fDaily(name string, columns ...columnDecl) fieldDecl {
	field := fTable(name, columns...)
	field.DailySeries = true
	return field
}

// cAdd classifies a daily count column additive: its sum over days is the
// count over the period. cNon classifies one that is not (a ratio, an
// average, a percentile, a gauge or a state).
func cAdd(c columnDecl) columnDecl { c.Additivity = contextfabric.FactAdditive; return c }
func cNon(c columnDecl) columnDecl { c.Additivity = contextfabric.FactNonAdditive; return c }

func cStr(name string) columnDecl { return columnDecl{Name: name, Type: contextfabric.FactFieldString} }
func cInt(name, unit string) columnDecl {
	return columnDecl{Name: name, Type: contextfabric.FactFieldInteger, Unit: unit}
}
func cNum(name, unit string) columnDecl {
	return columnDecl{Name: name, Type: contextfabric.FactFieldNumber, Unit: unit}
}
func cBool(name string) columnDecl {
	return columnDecl{Name: name, Type: contextfabric.FactFieldBoolean}
}
func cNullable(c columnDecl) columnDecl { c.Nullable = true; return c }

// cWord names the string column of the same row that carries this id column's
// served word (CHAOS-12639): a reader sees the word, never the id.
func cWord(word string, c columnDecl) columnDecl { c.WordColumn = word; return c }

// cVocab names the closed vocabulary this string column's values are tokens of
// (CHAOS-12639): an answer serves each value's word.
func cVocab(vocabulary contractsv1.ContextFabricVocabulary, c columnDecl) columnDecl {
	c.Vocabulary = vocabulary
	return c
}
func cRef(ref *contextfabric.FactSubjectRefDeclaration, c columnDecl) columnDecl {
	c.SubjectRef = ref
	return c
}

var (
	// declTeamRef: a team id column ("team:"+id is the stored canonical id).
	declTeamRef = &contextfabric.FactSubjectRefDeclaration{Kind: contextfabric.SubjectTeam, IDForm: contextfabric.FactSubjectIDTeamID}
	// declWorkScopeRef: a provider work scope (work_items.project_id), not a graph
	// id; the gate cannot resolve it, so it is opaque.
	declWorkScopeRef = &contextfabric.FactSubjectRefDeclaration{Kind: contextfabric.SubjectProject, IDForm: contextfabric.FactSubjectIDOpaque}
	// declProjectCanonicalRef: a project's own canonical id (project.v2:...).
	declProjectCanonicalRef = &contextfabric.FactSubjectRefDeclaration{Kind: contextfabric.SubjectProject, IDForm: contextfabric.FactSubjectIDCanonical}
	// declRepositoryRef: a repos.id uuid ("repository:"+uuid is the stored
	// canonical id).
	declRepositoryRef = &contextfabric.FactSubjectRefDeclaration{Kind: contextfabric.SubjectRepository, IDForm: contextfabric.FactSubjectIDRepositoryUUID}
	// declRepositoryCanonicalRef: a repository's stored canonical id
	// ("repository:"+uuid), as repository_theme_breakdown serves it (CHAOS-12580).
	declRepositoryCanonicalRef = &contextfabric.FactSubjectRefDeclaration{Kind: contextfabric.SubjectRepository, IDForm: contextfabric.FactSubjectIDCanonical}
	// declUnresolvedHandleRef: a reference no repository of the organization
	// resolves; the gate cannot decide it, so it is opaque.
	declUnresolvedHandleRef = &contextfabric.FactSubjectRefDeclaration{Kind: contextfabric.SubjectRepository, IDForm: contextfabric.FactSubjectIDOpaque}
	// declOrganizationRef: an organization id; the gate admits only the
	// caller's own organization.
	declOrganizationRef = &contextfabric.FactSubjectRefDeclaration{Kind: contextfabric.SubjectOrganization, IDForm: contextfabric.FactSubjectIDCanonical}
	// declWorkItemRef: a stored work item canonical id
	// ("work_item.v2:<repo_id>:<work_item_id>"); the gate decides it exactly
	// as it decides a work item root.
	declWorkItemRef = &contextfabric.FactSubjectRefDeclaration{Kind: contextfabric.SubjectWorkItem, IDForm: contextfabric.FactSubjectIDCanonical}
	// declBareWorkItemRef: a bare work_items.work_item_id. It carries no
	// repository and is not unique across repositories, so no canonical id
	// can be derived from the value alone: opaque (withheld for a
	// repository-restricted caller). The same row carries the canonical id
	// in a declWorkItemRef field when the provider could resolve it.
	declBareWorkItemRef = &contextfabric.FactSubjectRefDeclaration{Kind: contextfabric.SubjectWorkItem, IDForm: contextfabric.FactSubjectIDOpaque}
	// declHealthScopeRef: risk_breakdown.scope_id names a team or a repository
	// depending on the row's scope column.
	declHealthScopeRef = &contextfabric.FactSubjectRefDeclaration{
		KindColumn: "scope",
		KindByValue: map[string]contextfabric.SubjectKind{
			"repo": contextfabric.SubjectRepository,
			"team": contextfabric.SubjectTeam,
		},
		IDForm:     contextfabric.FactSubjectIDTeamID,
		FormByKind: map[contextfabric.SubjectKind]contextfabric.FactSubjectIDForm{contextfabric.SubjectRepository: contextfabric.FactSubjectIDRepositoryUUID},
	}
)

// factKindFields returns the field declarations of kind, or nil when the kind
// is not served by the direct read tools.
func factKindFields(kind contextfabric.FactKind) []contextfabric.FactFieldDeclaration {
	return withFieldScopes(kind, declaredKindFields(kind))
}

func declaredKindFields(kind contextfabric.FactKind) []contextfabric.FactFieldDeclaration {
	switch kind {
	case contextfabric.FactInvestment:
		return investmentFields()
	case contextfabric.FactHealth:
		return healthFields()
	case contextfabric.FactMetrics:
		return metricsFields()
	case contextfabric.FactFlow:
		return flowFields()
	case contextfabric.FactReadiness:
		return readinessFields()
	case contextfabric.FactWorkload:
		return workloadFields()
	case contextfabric.FactLandscape:
		return landscapeFields()
	case contextfabric.FactSecurityAlerts:
		return securityAlertsFields()
	case contextfabric.FactFileHotspots:
		return fileHotspotsFields()
	case contextfabric.FactOperationalDeficiencies:
		return deficiencyFields()
	case contextfabric.FactSourceHealth:
		return sourceHealthFields()
	case contextfabric.FactIdentity:
		return identityFields()
	case contextfabric.FactMembership:
		return membershipFields()
	case contextfabric.FactStatus:
		return statusFields()
	case contextfabric.FactWork:
		return workFields()
	case contextfabric.FactActualCompletion:
		return actualCompletionFields()
	case contextfabric.FactBlockers:
		return blockersFields()
	case contextfabric.FactRequiredChildren:
		return requiredChildrenFields()
	case contextfabric.FactPullRequests:
		return pullRequestFields()
	case contextfabric.FactReviews:
		return reviewFields()
	case contextfabric.FactContinuousIntegration:
		return continuousIntegrationFields()
	case contextfabric.FactDeployments:
		return deploymentFields()
	case contextfabric.FactIncidents:
		return incidentFields()
	case contextfabric.FactCommitment:
		return commitmentFieldDecls()
	default:
		return nil
	}
}

func declJoin(groups ...[]fieldDecl) []fieldDecl {
	var out []fieldDecl
	for _, group := range groups {
		out = append(out, group...)
	}
	return out
}

// ---- entity kinds (CHAOS-7120). Each fact is about one admitted root; its
// evidence reference is mapped to the root's canonical id by the embedded
// gate (directread/embedded_subject_gate.go resolveEvidence).

func identityFields() []fieldDecl {
	return declJoin(
		// id is the subject's own repos.id; declared as a reference so the
		// gate checks it against the admitted root rather than trusting it.
		declOn(declRepositoryOnly, declRef(declRepositoryRef, fStr("id")), declNullable(fStr("name")), fStr("provider")),
		// owning_teams: the teams that currently own this repository
		// (team_repo_ownership), one row per team. Absent, never empty, when
		// no team owns it.
		declOn(declRepositoryOnly,
			fTable("owning_teams", cWord("team_name", cRef(declTeamRef, cStr("team_id"))), cNullable(cStr("team_name"))),
			fInt("owning_teams_omitted_count", "count"),
		),
		// id is the subject's own bare work_item_id (the provider matches the
		// row to the subject on repo_id + work_item_id), not another subject.
		declOn(declWorkItemOnly, fStr("id"), declNullable(fStr("title"))),
	)
}

func membershipFields() []fieldDecl {
	return declJoin(
		declOn(declRepositoryOnly, declRef(declOrganizationRef, fStr("organization_id"))),
		// repository_id is the work item's own repository. A repo-less item
		// (the zero uuid) or an orphaned one has no repository node, so the
		// gate withholds the id for every caller; repository_name is then
		// null or the orphan's last slug.
		declOn(declWorkItemOnly, declRef(declRepositoryRef, fStr("repository_id")), declNullable(fStr("repository_name"))),
	)
}

func statusFields() []fieldDecl {
	return []fieldDecl{
		declNullable(fStr("status")),
		fStr("status_basis"),
		declNullable(fBool("status_in_vocabulary")),
		fStr("status_provenance"),
		// status_since is the latest recorded entry into the current status;
		// null when no transition into it is recorded (never a creation time,
		// never zero). status_duration_seconds is measured against the
		// request clock at read time.
		declNullable(fStr("status_since")),
		declNullable(fInt("status_duration_seconds", "seconds")),
		fStr("status_since_basis"),
	}
}

// created_at and updated_at are null when the source holds no real time.
func workFields() []fieldDecl {
	return []fieldDecl{declNullable(fStr("title")), declNullable(fStr("created_at")), declNullable(fStr("updated_at"))}
}

func actualCompletionFields() []fieldDecl {
	return declJoin(
		// completed_at is the event time of the completion, not freshness.
		declOn(declWorkItemOnly, fBool("completed"), fStr("completed_at")),
		// The project counts are computed over the work items the CALLER is
		// authorized for (the provider applies the work-item authorization
		// rule in SQL), not over every item the project reaches: they are
		// not Aggregate, and a restricted caller gets its own population.
		// They are CallerScoped: served with population_scope
		// "caller_authorized_items" so a client never reads a restricted
		// caller's subset as the project-wide ratio (codex r1 P1).
		declOn(declProjectOnly,
			fStr("rollup_basis"),
			fStr("member_kind"),
			declCallerScoped(fInt("work_item_count", "count")),
			declCallerScoped(fInt("cancelled_count", "count")),
			declCallerScoped(fInt("unknown_status_count", "count")),
			declCallerScoped(fInt("counted_work_items", "count")),
			declCallerScoped(fInt("completed_count", "count")),
			declCallerScoped(fNum("completion_ratio", "ratio")),
			fStr("archived_items"),
		),
	)
}

func blockersFields() []fieldDecl {
	return declJoin(
		declOn(declWorkItemOnly,
			declRef(declBareWorkItemRef, fStr("blocked_by_work_item_id")),
			// Emitted only when the blocking item resolves to exactly one
			// repository; gated like a work item root.
			declRef(declWorkItemRef, fStr("blocked_by_work_item_ref")),
			// Whether this link counts in the team blocker counts: true while
			// the blocking item is not done or canceled (blocker_status_basis
			// names that rule). false means the team counts list the link under
			// blocker_dependencies_excluded_by_status_current. Left out when the
			// blocking item has no work item row.
			fBool("blocker_active"),
			fStr("blocker_status_basis"),
		),
		teamRollupCommonFields(false),
		// Current axis only: a dependency row carries no event time, so the
		// counts name no window. Both ends pass the work-item authorization
		// rule, so they are the caller's authorized population.
		declOn(declTeamOnly,
			declCallerScoped(fInt("blocked_work_items_current", "count")),
			declCallerScoped(fInt("blocker_dependencies_current", "count")),
			declCallerScoped(fInt("blocker_dependencies_excluded_by_status_current", "count")),
			declCallerScoped(fInt("blocker_dependencies_writer_unresolved_current", "count")),
			fStr("blocker_status_basis"),
			// Age of the oldest open blocker edge in whole days at read time,
			// from the link's start (the provider's time, else the first sync
			// that saw it). The basis says whether every open edge carried the
			// provider's time (exact) or the age is a lower bound; the reason
			// is served instead of the age when there is no open edge or none
			// has a start.
			declCallerScoped(fInt("oldest_blocked_age_days", "days")),
			fStr("oldest_blocked_age_basis"),
			fStr("oldest_blocked_age_unavailable_reason"),
			// Emitted only when the team has a repository with counted links.
			// The weakest provenance tier (native > explicit_text >
			// heuristic) of the issue <> pull request links that placed the
			// blocked items in their repositories.
			fStr("repository_link_basis"),
			// Distinct blocked items in no link row: they reach no repository
			// and are counted under no team. Organization-wide for the
			// caller's authorized items; withheld from a repository-restricted
			// caller.
			declCallerScoped(fInt("blocked_work_items_without_link_count", "count")),
			// Emitted only when items of the team's owned projects reached a
			// repository through a linked pull request: how many of the
			// distinct blocked items in the total came through that arm (an
			// item also in an owned repository is counted once).
			declCallerScoped(fInt("project_blocked_work_items_current", "count")),
			// Served beside project_blocked_work_items_current: the breakdown
			// below lists owned repositories only.
			fStr("repository_breakdown_limitation"),
			fTable("repository_breakdown",
				cWord("repository_name", cRef(declRepositoryRef, cStr("repository_id"))),
				cNullable(cStr("repository_name")),
				cInt("blocked_work_items_current", "count"),
				cInt("blocker_dependencies_current", "count"),
				cNullable(cStr("link_tier")),
			),
		),
		// The project's own issues (project -> issue membership, no link
		// tier), current axis only, over the caller's authorized items.
		declOn(declProjectOnly,
			fStr("rollup_basis"),
			fStr("blocker_status_basis"),
			declCallerScoped(fInt("blocked_work_items_current", "count")),
			declCallerScoped(fInt("blocker_dependencies_current", "count")),
			declCallerScoped(fInt("blocker_dependencies_excluded_by_status_current", "count")),
			declCallerScoped(fInt("blocker_dependencies_writer_unresolved_current", "count")),
			declCallerScoped(fInt("oldest_blocked_age_days", "days")),
			fStr("oldest_blocked_age_basis"),
			fStr("oldest_blocked_age_unavailable_reason"),
		),
	)
}

// teamRollupCommonFields are the fields every team rollup of deployments,
// incidents, pull requests and blockers carries: the basis, the owned
// repository pointer and counts, and (windowed kinds) the echoed window.
func teamRollupCommonFields(windowed bool) []fieldDecl {
	fields := []fieldDecl{
		fStr("rollup_basis"),
		// included for a single-team read, omitted_multi_team_read when the
		// per-repository tables were left out to keep a many-team answer bounded.
		fStr("repository_tables_basis"),
		declAggregate(fInt("owned_repository_count", "count")),
		declAggregate(fInt("repositories_with_data_count", "count")),
		declAggregate(fInt("repositories_without_data_count", "count")),
		// The pointer: each row is a repository subject reference the gate
		// checks, so a client can continue per repository.
		fTable("owned_repositories",
			cWord("repository_name", cRef(declRepositoryRef, cStr("repository_id"))),
			cNullable(cStr("repository_name")),
		),
		fInt("owned_repositories_omitted_count", "count"),
		fInt("repository_breakdown_omitted_count", "count"),
		// Emitted only when the team also reaches repositories it does not
		// own, through the issues of its owned projects and their linked pull
		// requests. Owned repositories are counted in owned_repository_count.
		declAggregate(fInt("project_reached_repository_count", "count")),
	}
	if windowed {
		fields = append(fields, fStr("window_basis"), fStr("window_start"), fStr("window_end"))
	}
	return declOn(declTeamOnly, fields...)
}

func requiredChildrenFields() []fieldDecl {
	return []fieldDecl{
		declRef(declBareWorkItemRef, fStr("required_child_work_item_id")),
		// Emitted only when the child resolves to exactly one repository;
		// gated like a work item root.
		declRef(declWorkItemRef, fStr("required_child_work_item_ref")),
		fStr("relationship_type"),
	}
}

func pullRequestFields() []fieldDecl {
	return declJoin(
		declOn(declPullRequestOnly, declNullable(fStr("state"))),
		// The projects the pull request reaches through the issue link of
		// record, one row per project; link_tier names the strongest link tier
		// (native, explicit_text, heuristic). scope_id is the project's
		// canonical id.
		declOn(declPullRequestOnly,
			fTable("project_breakdown",
				cStr("scope"),
				cWord("scope_name", cRef(declProjectCanonicalRef, cStr("scope_id"))),
				cNullable(cStr("scope_name")),
				cStr("link_tier"),
			),
		),
		teamRollupCommonFields(true),
		// Counted by each pull request's own event time inside the window.
		declOn(declTeamOnly,
			declAggregate(fInt("pull_requests_opened_window", "count")),
			declAggregate(fInt("pull_requests_merged_window", "count")),
			declAggregate(fInt("pull_requests_closed_unmerged_window", "count")),
			// Emitted only when a project-reached repository contributed: the
			// weakest provenance tier of the issue <> pull request links that
			// reached it. A reached repository counts only its linked pull
			// requests, never the repository's whole activity.
			fStr("repository_link_basis"),
			fTable("repository_breakdown",
				cWord("repository_name", cRef(declRepositoryRef, cStr("repository_id"))),
				cNullable(cStr("repository_name")),
				cInt("pull_requests_opened_window", "count"),
				cInt("pull_requests_merged_window", "count"),
				cInt("pull_requests_closed_unmerged_window", "count"),
				cStr("reach_basis"),
				cNullable(cStr("link_tier")),
			),
			// One row per repository and stored pull request state (the
			// state the per pull request fact serves, spelled as stored; a
			// bounded historical read derives merged / closed / open). A
			// state with no pull request has no row: absent is not zero. Not
			// windowed. Served in place of one fact per pull request unless
			// the question asks for the pull requests themselves. A multi-team
			// read serves one row per state over everything the team reaches
			// (no repository_id, reach_basis team_total).
			declAggregate(fInt("pull_requests_by_state_omitted_count", "count")),
			fStr("pull_requests_by_state_basis"),
			// Pull requests whose stored state is empty: not a state, so not a
			// row of the table.
			declAggregate(fInt("pull_requests_without_state_count", "count")),
			fTable("pull_requests_by_state",
				cNullable(cWord("repository_name", cRef(declRepositoryRef, cStr("repository_id")))),
				cNullable(cStr("repository_name")),
				cStr("state"),
				cInt("pull_request_count", "count"),
				cStr("reach_basis"),
				cNullable(cStr("link_tier")),
			),
		),
		// A project reaches pull requests only through its issues' linked
		// pull request rows; each pull request counts once, under its
		// strongest link tier. pull_request_link_basis is the weakest tier
		// counted. Open is current-axis only; the window counts use each pull
		// request's own event time.
		declOn(declProjectOnly,
			fStr("rollup_basis"),
			fStr("window_basis"),
			fStr("window_start"),
			fStr("window_end"),
			fStr("pull_request_link_basis"),
			declAggregate(fInt("pull_requests_open_current", "count")),
			declAggregate(fInt("pull_requests_opened_window", "count")),
			declAggregate(fInt("pull_requests_merged_window", "count")),
			declAggregate(fInt("pull_requests_closed_unmerged_window", "count")),
			fTable("link_tier_breakdown",
				cStr("link_tier"),
				cNullable(cInt("pull_requests_open_current", "count")),
				cInt("pull_requests_opened_window", "count"),
				cInt("pull_requests_merged_window", "count"),
				cInt("pull_requests_closed_unmerged_window", "count"),
			),
		),
	)
}

func reviewFields() []fieldDecl { return []fieldDecl{declNullable(fStr("state"))} }

func continuousIntegrationFields() []fieldDecl {
	return declJoin(
		declOn(declCIRunOnly, declNullable(fStr("status"))),
		// success_rate is a raw ratio, not a judged score.
		declOn(declRepositoryOnly,
			declFresh(fStr("day")),
			fInt("pipelines_count", "count"),
			fNum("success_rate", "ratio"),
			fNum("avg_duration_minutes", "minutes"),
			fNum("p90_duration_minutes", "minutes"),
			fNum("avg_queue_minutes", "minutes"),
		),
	)
}

func deploymentFields() []fieldDecl {
	return declJoin(
		// environment is a provider label, not a subject reference.
		declOn(declDeploymentOnly, declNullable(fStr("status")), fStr("environment")),
		declOn(declRepositoryOnly,
			declFresh(fStr("day")),
			fInt("deployments_count", "count"),
			fInt("failed_deployments_count", "count"),
			fStr("failed_deployments_basis"),
			fNum("deploy_time_p50_hours", "hours"),
			fNum("lead_time_p50_hours", "hours"),
		),
		teamRollupCommonFields(true),
		// Totals over the window's daily rows, summed across the owned
		// repositories; percentiles are per repository at its latest day in
		// the window and are never summed or averaged.
		declOn(declTeamOnly,
			declAggregate(fInt("deployments_count_window", "count")),
			declAggregate(fInt("failed_deployments_count_window", "count")),
			fStr("failed_deployments_basis"),
			fTable("repository_breakdown",
				cWord("repository_name", cRef(declRepositoryRef, cStr("repository_id"))),
				cNullable(cStr("repository_name")),
				cInt("deployments_count_window", "count"),
				cInt("failed_deployments_count_window", "count"),
				cInt("days_with_data_window", "count"),
				cStr("latest_day"),
				cNullable(cNum("deploy_time_p50_hours_latest_day", "hours")),
				cNullable(cNum("lead_time_p50_hours_latest_day", "hours")),
			),
		),
	)
}

func incidentFields() []fieldDecl {
	// severity is the source's own label, not a computed score (the same
	// ruling as operational_deficiencies.severity); it is omitted on a
	// historical read.
	return declJoin(
		declOn(declIncidentOnly, declNullable(fStr("status")), fStr("severity")),
		teamRollupCommonFields(true),
		// operational_incidents carries no repository: an incident reaches a
		// repository only through a deployment-incident edge, so the team
		// counts are deployment_linked and the unlinked remainder is an
		// org-wide figure, never a team's.
		declOn(declTeamOnly,
			fStr("incident_attribution_basis"),
			declAggregate(fInt("incidents_count_window", "count")),
			declAggregate(fInt("resolved_incidents_count_window", "count")),
			// Organization-wide, served only to a caller with no repository
			// restriction.
			declAggregate(fInt("org_incidents_not_attributable_count_window", "count")),
			fTable("repository_breakdown",
				cWord("repository_name", cRef(declRepositoryRef, cStr("repository_id"))),
				cNullable(cStr("repository_name")),
				cInt("incidents_count_window", "count"),
				cInt("resolved_incidents_count_window", "count"),
			),
		),
	)
}

func sourceHealthFields() []fieldDecl {
	return []fieldDecl{
		fStr("provider"),
		fStr("scope"),
		declNullable(declFresh(fStr("last_sync_at"))),
		declNullable(declFresh(fStr("last_failure_occurred_at"))),
		declNullable(fStr("last_failure_stage")),
	}
}

func deficiencyFields() []fieldDecl {
	// severity is the firing rule's own label, not a computed score: the rule
	// text (rationale, success_criterion) is its explanation.
	return []fieldDecl{
		declNullable(fStr("rule_id")),
		declNullable(fStr("rule_version")),
		declNullable(fStr("severity")),
		declNullable(fStr("title")),
		declNullable(fStr("rationale")),
		declNullable(fStr("success_criterion")),
		declFresh(fStr("window_start")),
		declFresh(fStr("window_end")),
		// compounding-risk rule only: the rule's own basis, read from its
		// rationale, beside the latest computation.
		declFresh(fStr("rule_computed_at")),
		fNum("rule_basis_compounding_risk", ""),
		fStr("rule_basis_severity"),
		fStr("rule_basis_as_of_day"),
		fNum("latest_compounding_risk", ""),
		fStr("latest_severity"),
		declFresh(fStr("latest_computed_at")),
		declFresh(fStr("latest_as_of_day")),
		fStr("latest_unavailable_reason"),
		fStr("latest_severity_unavailable_reason"),
		fStr("latest_score_unavailable_reason"),
		fStr("rule_basis_unavailable_reason"),
		fBool("score_moved_since_rule"),
	}
}

func landscapeAreaColumns() []columnDecl {
	return []columnDecl{
		cInt("identity_count", "count"),
		cInt("churn_loc_30d", "loc"),
		cInt("delivery_units_30d", "count"),
		cNullable(cNum("cycle_p50_30d_hours_avg", "hours")),
		cInt("wip_max_30d", "count"),
	}
}

func landscapeFields() []fieldDecl {
	coordCols := []columnDecl{cStr("map_name"), cStr("as_of_day"), cNum("x_raw_mean", "axis"), cNum("y_raw_mean", "axis")}
	teamCoordCols := []columnDecl{cRef(declTeamRef, cStr("team_id")), cStr("map_name"), cStr("as_of_day"), cNum("x_raw_mean", "axis"), cNum("y_raw_mean", "axis")}
	areaCols := append([]columnDecl{cStr("as_of_day")}, landscapeAreaColumns()...)
	teamCols := append([]columnDecl{cRef(declTeamRef, cStr("team_id")), cStr("as_of_day")}, landscapeAreaColumns()...)
	return declJoin(
		declOn(declTeamOnly,
			declFresh(fStr("as_of_day")),
			fInt("identity_count", "count"),
			fInt("churn_loc_30d", "loc"),
			fInt("delivery_units_30d", "count"),
			fTable("area_breakdown", areaCols...),
			fStr("common_live_day"),
			// Each day holds rolling 30-day values, so no column adds up over days.
			fDaily("daily_landscape", cStr("day"), cNon(cInt("identity_count", "count")), cNon(cInt("churn_loc_30d", "loc")), cNon(cInt("delivery_units_30d", "count"))),
			fInt("daily_landscape_omitted_count", "count"),
			fTable("map_coordinates", coordCols...),
		),
		declOn(declProjectOnly,
			fStr("rollup_basis"),
			declAggregate(fInt("team_count", "count")),
			fTable("team_breakdown", teamCols...),
			fInt("team_breakdown_omitted_count", "count"),
			fTable("map_coordinates", teamCoordCols...),
			fInt("map_coordinates_omitted_count", "count"),
		),
	)
}

func readinessCoverageColumns() []columnDecl {
	return []columnDecl{
		cInt("estimated_count", "count"),
		cInt("unestimated_count", "count"),
		cInt("backlog_size", "count"),
		cNum("estimate_coverage_ratio", "ratio"),
	}
}

// readinessDailyColumns classifies the readiness coverage columns for the
// daily series: each is a snapshot of the backlog on that day, never a flow.
func readinessDailyColumns() []columnDecl {
	cols := readinessCoverageColumns()
	out := make([]columnDecl, len(cols))
	for i, c := range cols {
		out[i] = cNon(c)
	}
	return out
}

func commitmentFieldDecls() []fieldDecl {
	return declOn(declProjectOnly,
		fStr("as_of_day"),
		declCallerScoped(fStr("commitment_status")),
		fStr("target_date"),
		fStr("target_date_provider"),
		fInt("days_to_target", "days"),
		declNullable(fStr("project_state")),
		declNullable(fStr("state_source")),
		declCallerScoped(fInt("items_total", "count")),
		declCallerScoped(fInt("items_open", "count")),
		declCallerScoped(fInt("items_closed", "count")),
		declCallerScoped(fInt("unknown_status_count", "count")),
		declCallerScoped(fInt("items_with_due_at", "count")),
		declCallerScoped(fInt("items_without_due_at", "count")),
		declCallerScoped(fInt("items_past_due_open", "count")),
		fStr("items_unavailable_reason"),
		fInt("items_unreadable_count", "count"),
		fStr("items_unreadable_reason"),
		fStr("iteration_basis"),
		declCallerScoped(fInt("sprint_refs_unresolved", "count")),
		fStr("sprint_refs_unresolved_reason"),
		declCallerScoped(fStr("sprint_kind")),
		declCallerScoped(fStr("next_sprint_end")),
		declCallerScoped(fStr("latest_sprint_end")),
		declCallerScoped(fTable("issue_due_dates",
			cStr("work_item_id"), cStr("due_at"), cStr("status"), cBool("past_due"),
		)),
		declCallerScoped(fBool("issue_due_dates_truncated")),
	)
}

func readinessFields() []fieldDecl {
	daily := fDaily("daily_readiness", append([]columnDecl{cStr("day")}, readinessDailyColumns()...)...)
	teamBreakdown := fTable("team_breakdown", append([]columnDecl{
		cNullable(cWord("team_name", cRef(declTeamRef, cStr("team_id")))),
		cNullable(cStr("team_name")),
		cNullable(cRef(declWorkScopeRef, cStr("work_scope_id"))),
		cNullable(cStr("provider")),
		cStr("day"),
	}, readinessCoverageColumns()...)...)
	return declJoin(
		[]fieldDecl{fStr("basis"), declFresh(fStr("day")), daily, fInt("daily_readiness_omitted_count", "count")},
		declOn(declTeamOnly,
			declNullable(declRef(declWorkScopeRef, fStr("work_scope_id"))),
			declNullable(fStr("provider")),
			fInt("estimated_count", "count"),
			fInt("unestimated_count", "count"),
			fInt("backlog_size", "count"),
			fNum("estimate_coverage_ratio", "ratio"),
		),
		declOn(declProjectOnly,
			fStr("rollup_basis"),
			declAggregate(fInt("team_count", "count")),
			declAggregate(fInt("estimated_count", "count")),
			declAggregate(fInt("unestimated_count", "count")),
			declAggregate(fInt("backlog_size", "count")),
			declAggregate(fNum("estimate_coverage_ratio", "ratio")),
			teamBreakdown,
			fInt("team_breakdown_omitted_count", "count"),
		),
	)
}

func workloadFields() []fieldDecl {
	daily := fDaily("daily_workload",
		cStr("day"), cNon(cInt("backlog_size", "count")), cNon(cNum("throughput_mean", "")), cNon(cNum("throughput_stddev", "")))
	daily.Aggregate = true
	teamBreakdown := fTable("team_breakdown",
		cNullable(cWord("team_name", cRef(declTeamRef, cStr("team_id")))),
		cNullable(cStr("team_name")),
		cNum("throughput_mean", ""),
		cNum("throughput_stddev", ""),
		cBool("insufficient_history"),
		cBool("high_variance"),
		cInt("backlog_size", "count"),
		cStr("computed_at"),
		cNullable(cRef(declWorkScopeRef, cStr("work_scope_id"))),
		cInt("forecast_p50_days", "days"),
	)
	return declJoin(
		[]fieldDecl{fStr("basis"), daily, fInt("daily_workload_omitted_count", "count")},
		declOn(declTeamOnly,
			declAggregate(fNum("throughput_mean", "")),
			declAggregate(fNum("throughput_stddev", "")),
			declAggregate(fBool("insufficient_history")),
			declAggregate(fBool("high_variance")),
			declAggregate(fInt("backlog_size", "count")),
			declFresh(fStr("computed_at")),
			declRef(declWorkScopeRef, fStr("work_scope_id")),
			declAggregate(fInt("forecast_p50_days", "days")),
			// CHAOS-12607: the rest of the same stored forecast row.
			declAggregate(fInt("forecast_p85_days", "days")),
			declAggregate(fInt("forecast_p95_days", "days")),
			fStr("forecast_p50_date"),
			fStr("forecast_p85_date"),
			fStr("forecast_p95_date"),
			fInt("simulation_count", "count"),
			// CHAOS-12634: the item target of the fixed-scope run.
			fInt("target_items", "count"),
			fInt("horizon_days", "days"),
			fInt("unfinished_runs", "count"),
			fStr("completion_distribution_state"),
			fTable("completion_distribution", cInt("completion_days", "days"), cInt("runs", "count"), cNum("cumulative_share", "ratio")),
		),
		declOn(declProjectOnly,
			fStr("rollup_basis"),
			declAggregate(fInt("team_count", "count")),
			fInt("team_breakdown_rows_shown", "count"),
			declAggregate(fInt("team_breakdown_rows_total", "count")),
			declAggregate(fInt("p50_known_count", "count")),
			declAggregate(fInt("p50_excluded_unattributed_count", "count")),
			declAggregate(fInt("p50_excluded_null_p50_count", "count")),
			declAggregate(fInt("forecast_p50_days", "days")),
			fStr("p50_basis"),
			declAggregate(fBool("insufficient_history")),
			declAggregate(fBool("high_variance")),
			fStr("p50_unavailable_reason"),
			declFresh(fStr("day")),
			fStr("latest_run_day"),
			declAggregate(fInt("backlog_size", "count")),
			declAggregate(fNum("throughput_mean", "")),
			declAggregate(fNum("throughput_stddev", "")),
			teamBreakdown,
		),
	)
}

func flowMeasureColumns() []columnDecl {
	return []columnDecl{
		cInt("items_started", "count"),
		cInt("items_completed", "count"),
		cInt("wip_count_end_of_day", "count"),
		cNum("bug_completed_ratio", "ratio"),
		cNum("story_points_completed", "points"),
		cNum("wip_age_p50_hours", "hours"),
		cNum("wip_age_p90_hours", "hours"),
		cNum("cycle_time_p50_hours", "hours"),
		cNum("cycle_time_p90_hours", "hours"),
		cNum("lead_time_p50_hours", "hours"),
		cNum("lead_time_p90_hours", "hours"),
		cNullable(cStr("bug_completed_ratio_unavailable_reason")),
		cNullable(cStr("story_points_completed_unavailable_reason")),
	}
}

func flowTeamBreakdownColumns() []columnDecl {
	cols := flowMeasureColumns()
	out := make([]columnDecl, 0, len(cols))
	for _, c := range cols {
		if c.Name == "items_started" || c.Name == "items_completed" {
			c.Name += "_latest_day"
		}
		out = append(out, c)
	}
	return out
}

func windowEchoFields() []fieldDecl {
	return []fieldDecl{
		fStr("window_mode"),
		fStr("window_start"),
		fStr("window_end"),
		fInt("window_days", "days"),
		fInt("window_days_with_data", "days"),
		fInt("items_started_window", "count"),
		fInt("items_completed_window", "count"),
	}
}

func flowFields() []fieldDecl {
	daily := fDaily("daily_flow",
		cStr("day"),
		cAdd(cInt("items_started", "count")),
		cAdd(cInt("items_completed", "count")),
		cNon(cInt("wip_count_end_of_day", "count")),
		cNon(cNum("bug_completed_ratio", "ratio")),
		cNon(cNum("story_points_completed", "points")),
		cNullable(cStr("bug_completed_ratio_unavailable_reason")),
		cNullable(cStr("story_points_completed_unavailable_reason")),
	)
	scopeBreakdown := fTable("scope_breakdown", append([]columnDecl{
		cStr("provider"),
		cRef(declWorkScopeRef, cStr("work_scope_id")),
		cStr("day"),
	}, flowMeasureColumns()...)...)
	teamBreakdown := fTable("team_breakdown", append([]columnDecl{cRef(declTeamRef, cStr("team_id"))}, flowTeamBreakdownColumns()...)...)
	return declJoin(
		declOn(declTeamProject, daily, fInt("daily_flow_omitted_count", "count"), fStr("daily_flow_omitted_reason")),
		declOn(declTeamProject, windowEchoFields()...),
		declOn(declTeamOnly,
			fInt("scope_count", "count"),
			fInt("items_started_latest_day", "count"),
			fInt("items_completed_latest_day", "count"),
			scopeBreakdown,
			fInt("scope_breakdown_omitted_count", "count"),
		),
		declOn(declProjectOnly,
			fStr("rollup_basis"),
			declAggregate(fInt("team_count", "count")),
			declAggregate(fInt("items_started_latest_day", "count")),
			declAggregate(fInt("items_completed_latest_day", "count")),
			teamBreakdown,
			fInt("team_breakdown_omitted_count", "count"),
		),
		declOn(declRepositoryOnly,
			declFresh(fStr("day")),
			fInt("prs_merged", "count"),
			fInt("prs_with_first_review", "count"),
			fNum("pr_pickup_time_p50_hours", "hours"),
			fNum("pr_review_time_p50_hours", "hours"),
			fNum("pr_first_review_p50_hours", "hours"),
			fNum("pr_first_review_p90_hours", "hours"),
		),
	)
}

func metricsFields() []fieldDecl {
	dailyMetrics := fDaily("daily_metrics",
		cStr("day"),
		cAdd(cInt("commits_count", "count")),
		cAdd(cInt("prs_merged", "count")),
		cNon(cNum("median_pr_cycle_hours", "hours")),
		cNon(cNum("revert_rate", "ratio")),
		cNon(cInt("bus_factor", "count")),
		cNon(cNum("code_ownership_gini", "ratio")),
		cNon(cNum("mttr_hours", "hours")),
	)
	teamBreakdown := fTable("team_breakdown",
		cWord("team_name", cRef(declTeamRef, cStr("team_id"))),
		cStr("team_name"),
		cStr("day"),
		cNum("commits_count", "count"),
		cNum("after_hours_commits_count", "count"),
		cNum("weekend_commits_count", "count"),
		cNum("after_hours_commit_ratio", "ratio"),
		cNum("weekend_commit_ratio", "ratio"),
	)
	return declJoin(
		declOn(declRepoTeam, declFresh(fStr("day"))),
		// A repository's commit count is a whole number. A team's counters are
		// sums of its shares of the repositories it owns, so a co-owning team
		// can hold a fraction of a commit: they are numbers (a whole value
		// still serves as a number, never as an integer).
		declOn(declRepositoryOnly, fInt("commits_count", "count")),
		// The median of (merged_at - created_at) over every pull request
		// merged in the window, one weight per pull request, with the count
		// it stands on; both absent when no pull request merged. Never
		// average or take the median of the daily median_pr_cycle_hours to
		// build a weekly or monthly value: use this field.
		declOn(declRepositoryOnly, fNum("window_pr_cycle_hours_median", "hours"), fInt("window_pr_count", "count")),
		// A team value spans every repository the team owns, so a caller
		// restricted to some of them is told it is team-wide.
		declOn(declTeamOnly, declAggregate(fNum("window_pr_cycle_hours_median", "hours")), declAggregate(fInt("window_pr_count", "count"))),
		declOn(declRepositoryOnly,
			fInt("day_count", "days"),
			fInt("prs_merged", "count"),
			fNum("median_pr_cycle_hours", "hours"),
			fNum("revert_rate", "ratio"),
			fInt("revert_rate_days", "days"),
			fNum("change_failure_rate", "ratio"),
			fStr("change_failure_rate_state"),
			fInt("change_failure_deployments_count", "count"),
			fInt("change_failure_failed_deployments_count", "count"),
			fStr("change_failure_link_tier"),
			fStr("change_failure_unknown_reason"),
			fStr("change_failure_evidence_basis"),
			fInt("change_failure_status_failed_deployments_count", "count"),
			fInt("change_failure_incident_linked_failed_deployments_count", "count"),
			fInt("change_failure_status_known_deployments_count", "count"),
			fStr("change_failure_status_failed_deployments_basis"),
			fNum("change_failure_status_coverage", "ratio"),
			fInt("bus_factor", "count"),
			fNum("code_ownership_gini", "ratio"),
			fNum("mttr_hours", "hours"),
			dailyMetrics,
		),
		// A team value spans every repository the team owns.
		declOn(declTeamOnly,
			declAggregate(fNum("change_failure_rate", "ratio")),
			declAggregate(fStr("change_failure_rate_state")),
			declAggregate(fInt("change_failure_deployments_count", "count")),
			declAggregate(fInt("change_failure_failed_deployments_count", "count")),
			declAggregate(fStr("change_failure_link_tier")),
			declAggregate(fStr("change_failure_unknown_reason")),
			declAggregate(fStr("change_failure_evidence_basis")),
			declAggregate(fInt("change_failure_status_failed_deployments_count", "count")),
			declAggregate(fInt("change_failure_incident_linked_failed_deployments_count", "count")),
			declAggregate(fInt("change_failure_status_known_deployments_count", "count")),
			declAggregate(fStr("change_failure_status_failed_deployments_basis")),
			declAggregate(fNum("change_failure_status_coverage", "ratio")),
		),
		declOn(declTeamOnly,
			fStr("commit_counts_basis"),
			fNum("commits_count", "count"),
			fNum("after_hours_commits_count", "count"),
			fNum("weekend_commits_count", "count"),
			fNum("after_hours_commit_ratio", "ratio"),
			fNum("weekend_commit_ratio", "ratio"),
		),
		declOn(declProjectOnly,
			fStr("rollup_basis"),
			fStr("commit_counts_basis"),
			declAggregate(fInt("team_count", "count")),
			declAggregate(fNum("commits_count", "count")),
			declAggregate(fNum("after_hours_commits_count", "count")),
			declAggregate(fNum("weekend_commits_count", "count")),
			teamBreakdown,
		),
	)
}

func healthFields() []fieldDecl {
	rules := fTable("risk_rules",
		cStr("signal"),
		cNum("weight", ""),
		cNullable(cNum("norm_value", "")),
		cNullable(cNum("weighted_contribution", "")),
	)
	riskBreakdown := fTable("risk_breakdown",
		cStr("scope"),
		cWord("scope_name", cRef(declHealthScopeRef, cStr("scope_id"))),
		cNullable(cStr("scope_name")),
		cStr("computed_at"),
		cNum("compounding_risk", ""),
		cStr("severity"),
		cStr("severity_as_of"),
		cStr("severity_unavailable_reason"),
	)
	daily := fDaily("daily_health",
		cStr("day"),
		cNullable(cStr("severity")),
		cNon(cNum("compounding_risk", "")),
	)
	return declJoin(
		declOn(declTeamProject, daily, fInt("daily_health_omitted_count", "count")),
		[]fieldDecl{declFresh(fStr("severity_as_of")), fStr("severity_unavailable_reason"), fInt("severity_freshness_window_days", "days")},
		// Repository facts: a scope's own severity and risk; risk_rules explains them.
		declOn(declRepositoryOnly,
			declScore("risk_rules", fNum("compounding_risk", "")),
			declScore("risk_rules", fStr("severity")),
		),
		declOn(declRepoTeam, declFresh(fStr("computed_at")), rules),
		// Team facts: the team scope's own row, computed over every repository
		// the team owns.
		declOn(declTeamOnly,
			declAggregate(declScore("risk_rules", fNum("compounding_risk", ""))),
			declAggregate(declScore("risk_rules", fStr("severity"))),
		),
		declOn(declProjectOnly,
			fStr("rollup_basis"),
			declAggregate(fInt("team_count", "count")),
			declAggregate(fInt("repo_count", "count")),
			fInt("risk_breakdown_rows_shown", "count"),
			declAggregate(fInt("risk_breakdown_rows_total", "count")),
			declAggregate(declScore("risk_breakdown", fStr("severity"))),
			fStr("severity_basis"),
			declAggregate(declScore("risk_breakdown", fNum("compounding_risk", ""))),
			riskBreakdown,
		),
	)
}

func investmentThemeFields(aggregateShares bool) []fieldDecl {
	names := []string{"theme_feature_delivery", "theme_operational", "theme_maintenance", "theme_quality", "theme_risk", "theme_quality_bugfix"}
	out := make([]fieldDecl, 0, len(names))
	for _, name := range names {
		field := fNum(name, "ratio")
		if aggregateShares {
			field = declAggregate(field)
		}
		out = append(out, field)
	}
	return out
}

// investmentSizingDeclarations are the measure and sizing coverage a mix fact
// carries in ISSUE_SIZE (D6027, D6031), and its evidence-gated unit coverage. A
// team's counts are taken over every repository the team owns, like its shares,
// so they are aggregates.
func investmentSizingDeclarations(aggregate bool) []fieldDecl {
	fields := []fieldDecl{
		fStr("measure"),
		fNum("denominator", ""),
		declNullable(fNum("sizing_coverage", "ratio")),
		fInt("unsized_unit_count", "count"),
		declNullable(fStr("sizing_note")),
		declNullable(fInt("uncategorized_unit_count", "count")),
		declNullable(fNum("uncategorized_unit_share", "ratio")),
	}
	if aggregate {
		for i := range fields {
			fields[i] = declAggregate(fields[i])
		}
	}
	return fields
}

func investmentFields() []fieldDecl {
	themeBreakdown := fTable("theme_breakdown",
		cVocab(contractsv1.ContextFabricVocabularyInvestmentTheme, cStr("theme")), cNum("share", "ratio"), cNum("weighted_effort", ""), cStr("source"), cStr("attribution"))
	var prior []fieldDecl
	for _, name := range []string{"prior_theme_feature_delivery", "prior_theme_operational", "prior_theme_maintenance", "prior_theme_quality", "prior_theme_risk"} {
		prior = append(prior, declAggregate(fNum(name, "ratio")))
	}
	return declJoin(
		declOn(declRepositoryOnly,
			investmentThemeFields(false)...,
		),
		declOn(declTeamProject, investmentThemeFields(true)...),
		declOn(declOrganizationOnly, investmentThemeFields(false)...),
		declOn(declRepoTeamOrg, themeBreakdown, fStr("mix_source"), fStr("attribution_basis")),
		// CHAOS-12554: the sunburst's detail table, served with
		// ACR_CONTEXT_FABRIC_INVESTMENT_SUNBURST_ENABLED on, on a team or a
		// repository (the subjects the ops breakdown entries serve). Its token
		// columns read the registry's words (CHAOS-12639).
		declOn(declRepoTeam, fTable(subcategoryBreakdownField,
			cVocab(contractsv1.ContextFabricVocabularySubcategory, cStr(contractsv1.ContextFabricRenderSubcategoryField)),
			cVocab(contractsv1.ContextFabricVocabularyInvestmentTheme, cStr(contractsv1.ContextFabricRenderThemeField)),
			cNum(contractsv1.ContextFabricRenderThemeShareField, "ratio"), cNum(contractsv1.ContextFabricRenderThemeTotalField, "ratio"))),
		declOn([]contextfabric.SubjectKind{contextfabric.SubjectRepository, contextfabric.SubjectOrganization, contextfabric.SubjectProject}, investmentSizingDeclarations(false)...),
		declOn(declTeamOnly, investmentSizingDeclarations(true)...),
		declOn(declRepoTeamOrg, investmentUnitFields()...),
		declOn(declOrganizationOnly, fStr("scope"), fInt("repositories_in_scope", "count"), fNum("unattributed_effort_share", "ratio")),
		declOn([]contextfabric.SubjectKind{contextfabric.SubjectRepository, contextfabric.SubjectOrganization}, fInt("work_unit_count", "count")),
		declOn(declTeamOnly, declAggregate(fInt("owned_repository_count", "count"))),
		// CHAOS-12580: the team's effort split by repository, a declared detail
		// table a claim gets only by naming it (single-team reads).
		declOn(declTeamOnly, fTable("repository_theme_breakdown",
			cWord("repository_label", cRef(declRepositoryCanonicalRef, cStr("repository"))),
			cStr("repository_label"),
			cVocab(contractsv1.ContextFabricVocabularyInvestmentTheme, cStr("theme")),
			cNum("weighted_effort", ""),
			cNum("theme_weighted_effort", ""),
		)),
		declOn(declTeamOnly, declAggregate(fInt("project_reached_repository_count", "count")), fStr("repository_link_basis"),
			fTable("project_reached_repositories",
				cWord("repository_name", cRef(declRepositoryRef, cStr("repository_id"))),
				cNullable(cStr("repository_name")),
				cStr("link_tier"),
			),
			fInt("project_reached_repositories_omitted_count", "count"),
		),
		declOn(declTeamOnly, prior...),
		declOn(declProjectOnly,
			fStr("rollup_basis"),
			declAggregate(fInt("team_count", "count")),
			declAggregate(fInt("repo_count", "count")),
			declAggregate(fInt("work_unit_count", "count")),
			declAggregate(fInt("work_units_without_repo_link", "count")),
			fStr("population_window"),
			fStr("investment_mix_source"),
			declAggregate(fInt("effort_unit_count", "count")),
			declAggregate(fInt("spanning_unit_count", "count")),
			declAggregate(fInt("native_multi_placed_unit_count", "count")),
			declAggregate(fInt("owning_team_rollup_work_unit_count", "count")),
			fInt("project_own_work_unit_count", "count"),
			fInt("project_own_uncategorized_unit_count", "count"),
		),
	)
}

// investmentUnitFields declares the work-unit listing facts (unit_kind
// work_unit_share and work_unit_page), served only when read_facts is asked
// for units. repository_id is a repository reference, so a unit whose
// repository the caller may not read has the field withheld and the fact is
// dropped by the reader.
func investmentUnitFields() []fieldDecl {
	fields := []fieldDecl{
		fStr("unit_kind"), fStr("unit_weight"), fStr("work_unit_id"),
		declRef(declRepositoryRef, fStr("repository_id")),
		fStr("unit_from"), fStr("unit_to"),
		fNum("share_in_scope", ""), fNum("unit_effort_value", ""), fNum("unit_issue_size", ""),
		fInt("unit_pull_request_count", "count"), fInt("unit_refs_unresolved", "count"),
		// The handles name issue keys that matched no repository of the
		// organization, so they can name a repository the caller has no grant
		// for: an opaque reference, withheld for a repository-restricted caller.
		declRef(declUnresolvedHandleRef, fStr("unit_unresolved_refs")), fStr("unit_mix_source"), fStr("unit_attribution_basis"),
		fInt("units_returned", "count"), fNum("page_share_total", ""), fInt("units_refs_unresolved", "count"),
		fNum("scope_share_total", ""), fInt("scope_unit_rows", "count"), fStr("next_cursor"), fStr("units_limitation"),
		fNum("scope_unattributed_total", ""), fInt("scope_unattributed_rows", "count"),
	}
	for _, theme := range canonicalInvestmentThemes {
		fields = append(fields, fNum("unit_"+contextfabric.FactFieldTheme(theme), "ratio"))
	}
	// The page fact's counts and totals are taken over every row of the page,
	// including rows the reader drops for a caller who may not read their
	// repository, so they are aggregates: served with the all-owned-
	// repositories label like the mix they sum to.
	pageAggregates := map[string]bool{
		"units_returned": true, "page_share_total": true, "units_refs_unresolved": true,
		"scope_share_total": true, "scope_unit_rows": true,
		"scope_unattributed_total": true, "scope_unattributed_rows": true,
	}
	for i := range fields {
		fields[i].Nullable = true
		fields[i].Aggregate = pageAggregates[fields[i].Name]
	}
	return fields
}

func securityAlertsFields() []fieldDecl {
	counts := []string{"open_alert_count", "open_critical_count", "open_high_count", "open_medium_count", "open_low_count", "open_other_severity_count"}
	for _, sources := range securitySourcesByProvider {
		for _, source := range sources {
			if source == securityAdvisorySource {
				counts = append(counts, "advisory_stored_count")
				continue
			}
			counts = append(counts, "open_"+source+"_count")
		}
	}
	sort.Strings(counts)
	fields := []fieldDecl{
		fStr("provider"),
		fStr("collection_basis"),
		fStr("closed_alert_basis"),
		fStr("secret_scanning_basis"),
		declNullable(fStr("alert_basis")),
		declNullable(fStr("oldest_open_created_at")),
		declNullable(fStr("newest_open_created_at")),
		declNullable(declFresh(fStr("latest_synced_at"))),
	}
	for _, name := range counts {
		fields = append(fields, declNullable(fInt(name, "count")))
	}
	return declOn(declRepositoryOnly, fields...)
}

func fileHotspotsFields() []fieldDecl {
	return declOn(declRepositoryOnly,
		fStr("hotspot_basis"),
		fStr("rank_basis"),
		fStr("complexity_basis"),
		declNullable(fStr("complexity_snapshot_day")),
		declNullable(fInt("hotspot_file_count", "count")),
		declNullable(fStr("latest_run_day")),
		declNullable(declFresh(fStr("latest_computed_at"))),
		declNullable(fTable("hotspot_files",
			cStr("file_path"),
			cNum("risk_score", "score"),
			cInt("churn_loc_30d", "lines"),
			cInt("churn_commits_30d", "count"),
			cNullable(cInt("cyclomatic_total", "count")),
			cNullable(cNum("cyclomatic_avg", "score")),
			cNullable(cNum("blame_concentration", "share")),
		)),
	)
}
