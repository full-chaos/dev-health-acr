package devhealthfacts

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strconv"
	"strings"
	"time"

	clickhousedriver "github.com/ClickHouse/clickhouse-go/v2"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/identity"
	"github.com/full-chaos/dev-health-acr/internal/contextpacket"
	contractsv1 "github.com/full-chaos/dev-health-acr/internal/contracts/v1"
	"github.com/full-chaos/dev-health-go/readers"
)

// QueryVersion is this package's query_version-equivalent: every
// FactProviderResult and FactCapability this package produces carries it,
// so a consumer can tell exactly which SQL/column shape produced a fact.
//
// Exported (CHAOS-3810 codex round-1 P1) for the same reason
// devhealthsource.ClickHouseSourceVersion is: hosted composition stamps it
// into InvestigationResult.Versions.QueryVersion, and a result that reports
// "unwired" for a version whose authority exists in this repository cannot
// be attributed across a rebuild. There is deliberately ONE name for this
// value -- a second, unexported alias would be the anchor/alias drift this
// package's own comments warn about elsewhere.
//
// v1 -> v2 (CHAOS-4363, codex round-1 P1): QueryVersion is a CONJUNCTIVE
// answer-reuse key dimension (ports.go's ReuseKey/AnswerReuseGate). Every
// capability in this package shares the ONE constant, so bumping it on any
// SQL/capability shape change -- here, FactHealth/FactWorkload/
// FactInvestment/FactReadiness widening to answer for a project subject --
// invalidates every reuse candidate saved under the OLD shape, not only the
// four changed ones. That over-invalidation is the safe direction: leaving
// it unbumped would let an answer reuse gate serve a pre-deployment answer
// that never actually ran the new project readers, silently.
//
// v2 -> v3 (CHAOS-4418): FactMetrics' repository read widens from a flat
// scalar snapshot of the latest day to a real per-day series (Rows), and
// FactHealth's repo/team read widens to add the risk_rules per-component
// breakdown. Same over-invalidation rationale: a reuse candidate saved
// under the old flat/no-breakdown shape must not be served as if it
// carried the new Rows tables it never actually computed.
//
// v3 -> v4 (CHAOS-4521, codex round-1 P2): a read that reached ClickHouse
// and matched no rows now reports `no_data` with a reason instead of
// `available` with none. That changes what EVERY provider in this package
// reports, not what any one of them computes -- and the answer reuse gate
// runs BEFORE ReadFacts, so without this bump a candidate saved
// pre-deployment would keep being served with its old `available`-over-an-
// empty-bundle coverage, silently skipping both the fix and its ledger.
// Same over-invalidation rationale as v1->v2 and v2->v3 above: the safe
// direction is to invalidate more than strictly changed.
//
// v4 -> v5 (CHAOS-4521b, codex P1): the project reads changed SHAPE, not
// just their reported state. flow/readiness/workload now key on the
// project's own work_scope_id instead of its owning team's rows, and the
// ownership join underneath health/investment/landscape moved onto the
// project identity. A candidate saved under v4 was computed from a
// DIFFERENT row set -- empty, or another project's -- and answer reuse runs
// before any fact provider, so without this bump the gate would keep
// serving exactly the answers this change exists to replace.
//
// v5 -> v6 (CHAOS-5893): FactActualCompletion widens to SubjectProject, a
// new aggregate read (work_items grouped by project identity) that did not
// exist under v5 -- the same over-invalidation rationale as every prior
// bump: a candidate saved before this change never ran the new project
// query, so it must not be served as though it had.
//
// v6 -> v7: FactHealth's project rollup gains a top-level
// "severity" (the worst band across the project's own risk_breakdown rows,
// disclosed via a new "severity_basis"/"severity_unavailable_reason"
// field) it never served before -- no new query, but a candidate saved
// under v6 never computed this value and must not be served as though it
// carried it.
//
// v7 -> v8: FactInvestment's project rollup gains a top-level
// "theme_feature_delivery"/"theme_operational"/"theme_maintenance"/
// "theme_quality"/"theme_risk"/"theme_quality_bugfix" share, disclosed via
// new "rollup_basis"/"team_count"/"repo_count"/"work_unit_count"/
// "work_units_without_repo_link"/"population_window" fields, from a new
// query a candidate saved under v7 never ran -- same over-invalidation
// rationale as every prior bump.
//
// v8 -> v9: FactWorkload's project rollup gains a top-level
// "forecast_p50_days" (the worst/longest p50 across the project's own
// team_breakdown population that carries a contributing team, disclosed
// via new "p50_basis"/"p50_unavailable_reason"/"p50_known_count"/
// "p50_excluded_unattributed_count"/"p50_excluded_null_p50_count" fields,
// backed by a new server-side aggregate query) it never served before --
// same over-invalidation rationale as every prior bump: a candidate saved
// under v8 never ran this aggregate and must not be served as though it
// carried the promoted value.
//
// v9 -> v10: FactHealth's repo/team scalar, project risk_breakdown rows,
// and project-level severity aggregate all change which physical row
// backs a served band -- the latest KNOWN row within a freshness window,
// rather than the literal latest row regardless of band -- and gain new
// disclosed fields (severity_as_of, severity_freshness_window_days, a
// widened severity_unavailable_reason alphabet). A candidate saved under
// v9 never applied the freshness window and must not be served as though
// it had.
//
// v10 -> v11 (CHAOS-5990): a team/project FactHealth fact gains additive
// period_delta_* fields (period_delta_transition, period_delta_window_days,
// period_delta_prior_band, period_delta_prior_as_of) whenever the frame
// derives ObligationPeriodDelta -- see chaos5990_period_delta.go. A
// candidate saved under v10 never issued the second as-of read and must
// not be served as though its period_delta fields were computed.
//
// v11 -> v12: every work-item reader evaluates the shared authorization
// relation that admits a repo-less item through its project's owned
// repositories or a native pull-request link. A candidate saved under v11
// was authorized by the repository column alone and must not be served as
// though it had been authorized by the wider rule.
//
// v12 -> v13: a project's FactInvestment theme fields can come from the
// project's own work items instead of its owning teams' repositories, and
// every project theme fact carries investment_mix_source. A candidate saved
// under v12 carried the owning-team roll-up unlabelled and must not be served
// as though it named its source.
//
// v13 -> v14: the operational-deficiency read gains a per-team evaluation
// coverage aggregate over recommendations_daily and reports subjects whose
// rules were evaluated inside the freshness window with none fired as an
// available read. A candidate saved under v13 reports a clean team as no_data.
//
// v15 -> v16: a team's FactInvestment is only the canonical theme mix, one
// standalone fact per team; the legacy per-day investment_area/day rows are no
// longer served for a team and a team without a mix reports "investment mix
// unavailable" with the watermark. A candidate saved under v15 carries the
// legacy day rows (and a mix merged onto one of them) and must not be reused.
//
// v16 -> v17 (CHAOS-7073): the repository/team theme mix excludes superseded
// work units, reads only the current membership run, and keeps a NULL latest
// repo_id. A candidate saved under v16 may carry a mix over superseded /
// out-of-run units or a stale repository and must not be reused.
//
// v17 -> v18 (CHAOS-7120): blockers and required_children facts also carry
// the counterpart work item's canonical id (blocked_by_work_item_ref /
// required_child_work_item_ref) when it resolves to one repository. A
// candidate saved under v17 lacks that field and must not be reused.
//
// v18 -> v19 (CHAOS-7124): the project theme mix (owning-team roll-up and
// project-native) excludes superseded work units and reads only the current
// membership run; the roll-up keeps a NULL latest repo_id. A candidate saved
// under v18 may carry a project mix over superseded / out-of-run units and must
// not be reused.
//
// v19 -> v20 (CHAOS-7257): the project theme-mix statements (owning-team
// roll-up and project-native) read work_unit_investments once, inside
// acr-api's max_bytes_to_read. Under v19 they scanned it three times and, on a
// production-sized table, answered ClickHouse Code 307 -- so a candidate saved
// under v19 for a project investment question may hold the degraded answer
// ("query project theme mix failed") that answer reuse serves for Partial and
// Degraded results too, and must not be reused. The rows the statements return
// are unchanged (chaos7257_*_parity_integration_test.go).
//
// v20 -> v21 (CHAOS-7252): blockers and required_children facts cite the
// ".v2" work-item-dependency ref (source, target and relation key, each
// escaped). A candidate saved under v20 cites the retired bare-':' ref, which
// names no source row, and must not be reused.
//
// v21 -> v22: flow headline values name the window they cover. The old
// items_started / items_completed headline summed each scope's latest observed
// day; it is now items_*_latest_day, and a range request adds items_*_window
// totals with the window echoed. A candidate saved under v21 carries the old
// names and must not be reused.
//
// v22 -> v23: a team subject's deployments, incidents, pull_requests and
// blockers facts are served as a rollup over the team's owned repositories
// with an owned_repositories pointer; the window-bound counts are named
// *_window and echo the window. A candidate saved under v22 holds no team
// fact for these kinds and must not be reused.
//
// v23 -> v24: a work item's status fact adds status_basis,
// status_in_vocabulary and status_provenance beside status. A candidate saved
// under v23 holds a status fact without the vocabulary disclosure and must
// not be reused.
//
// v24 -> v25: the deployment members of a named team are served (the cohort
// anchor guard admits a team beside a repository). A candidate saved under v24
// for such a question may hold the member_kind_unservable refusal and must not
// be reused. Not pinned by a test.
//
// v26 -> v27: a pull-request number named in the question is attested by the
// source census even when a scope-anchor repository committed first, so the
// pull request is committed and its facts are served. A candidate saved under
// v26 for such a question holds the repository alone with the pull-request
// facts pruned, and must not be reused.
//
// v27 -> v28: a pull-request number named in the question is attested by the
// source census inside a caller's repository narrowing, so the one pull
// request in the narrowed repositories commits. A candidate saved under v27
// for such a question is a clarification and must not be reused.
//
// v28 -> v29: the handle census applies the caller's repository narrowing
// inside its query, so a number held in more repositories than the census cap
// commits the one pull request in the narrowed repositories. A candidate saved
// under v28 for such a question is a clarification and must not be reused.
//
// v29 -> v30: the deployment members of a named project are served, reached
// through the project's issues' linked pull requests. A candidate saved under
// v29 for such a question is the member-kind refusal and must not be reused.
//
// v30 -> v31: a scoped deployment question with no committed subject ends
// member_kind_unservable when the anchor kind is known (declared, else every
// offered candidate) and none can serve deployment members. A candidate saved
// under v30 for such a question holds a clarification or no_match and must not
// be reused.
//
// v31 -> v32: the work-item member read takes a status filter, so a project's
// members of one status are served. A candidate saved under v31 for such a
// question is the member-kind refusal and must not be reused.
//
// v32 -> v33: an exact repository hint beside a pull request handle in the
// question commits the census-attested pull request too, where it used to
// commit the repository alone. A candidate saved under v32 for such a question
// answers about the repository and must not be reused.
//
// v33 -> v34: the work-item member read takes a window on one bound time
// field (created, completed or updated), so a project's members of a period
// are served. A candidate saved under v33 for such a question is the
// member-kind refusal and must not be reused.
//
// v34 -> v35: a deployment cohort of a named anchor holds only the deployments
// reached from the anchor, and a project named by its label is served by the
// project walk. A candidate saved under v34 for such a question holds
// deployments the question text matched across the organization and must not
// be reused.
//
// v35 -> v36: a terminal answer whose stored reading the strict work-item
// validator refuses is now served (with a not-saved disclosure) instead of
// failing the turn.
//
// v36 -> v39 (v37 and v38 are held by changes in review): the project walk
// reads its issues' links first, so a project whose linked issues sort past
// the read budget is served, and a project with no link is unlinked with its
// exact issue count instead of cut. A candidate saved under v36 for such a
// question holds a cut or empty answer and must not be reused.
//
// v39 -> v40: the deployments of a named team are read from the repositories
// it owns and those of a named repository directly, not from the generic
// two-hop walk whose budget the anchor's work items could spend first. A
// candidate saved under v39 for such a question can hold an empty cohort and
// must not be reused.
//
// v40 -> v41: a work-item members question whose request committed a window is
// served by that window when the question binds one time field, and states that
// the period was not applied when it does not. A candidate saved under v40 for
// such a question holds members the period never filtered and must not be
// reused.
//
// v41 -> v42: the teams of a repository named by its label are read from its
// ownership records, and a team the question text matched is not one of
// them. A candidate saved under v41 for such a question can hold teams that
// do not own the repository and must not be reused.
//
// v42 -> v43: a synthesis no_match over a
// committed subject with a served cohort outcome or a read fact row is served
// as the status the service established, with the narrative withheld. A
// candidate saved under v42 for such a question can hold a no_match and must
// not be reused.
//
// v43 -> v44: a work item's status fact states its basis per item, from the
// item's own provider (status_mapping_configuration, issue_labels_and_state,
// workflow_state_type, or dev_health_normalized when the provider is not
// known), and its provenance note names that provider. A candidate saved under
// v43 carries one basis for every item and must not be reused.
//
// v46 -> v47: the time role of a work-item members period is bound from the
// predicate verb of the clause; a form that modifies the item noun ("closed
// issues created last month") no longer competes with it. A candidate saved
// under v46 for such a question holds a refusal or another role and must not
// be reused.
//
// v47 -> v48: canonical fact rows are served in one total order (a tie on
// kind, subject and source is broken by the facts' own content, not by the
// provider's row order), the readers' rows are sorted before facts are minted,
// and the scalar shares of a theme mix are rounded to eleven significant digits.
// A candidate saved under v47 carries facts in provider order and share values
// with last-digit noise; its stored input no longer equals the input a fresh
// read produces, so it must not be reused.
//
// v48 -> v49: the handle census of a work item applies the caller's
// repository narrowing inside its query, so a ticket key held by more work
// items than the census cap commits the one work item in the narrowed
// repositories. A candidate saved under v48 for such a question is a
// clarification and must not be reused.
//
// v49 -> v50: every LIMIT read of the fact store orders its rows by a total
// order (newest first on the time column, then the natural key) before the
// row limit cuts, so a question with more matching rows than the limit is
// served the same rows on every call. A candidate saved under v49 may hold a
// different arbitrary cut and must not be reused.
//
// v50 -> v51: an answer over the item budget with no time to re-synthesize is
// served with its member-attributed claimed facts cut and one fixed limitation
// naming the cut, where it was refused. An answer saved under v50 for such a
// question is a refusal and must not be reused.
//
// v51 -> v53: a count over a repository the question names by its label is
// stated when the label resolved to exactly one repository (the exact-label
// commit, an untruncated search and a complete alias lookup). A candidate
// saved under v51 for such a question withholds the count and must not be
// reused.
//
// v53 -> v54: a work-item members period no longer reads a status stated after
// a present copula ("items that are closed were created in the last 30 days")
// as the period's time role, and a question that names two roles for one
// period is told so, on a current frame as on a period frame. A candidate
// saved under v53 for such a question holds a refusal or an unfiltered read and
// must not be reused.
//
// v54 -> v55: on MCP, a question that states a trailing period ("in the last
// 30 days") runs on the current axis with that question_stated window whatever
// window class or range axis the interpretation carried, as the effective
// window already committed it. A candidate saved under v54 for a supplied
// range interpretation ran on the range axis with no window and must not be
// reused.
//
// v55 -> v59: a count whose frame reads the members of a kind under an anchor,
// when the one committed subject is itself of that kind and the only subject
// the label matched, is answered as a question about that subject with a
// stated reason and no member count, where it ended as an unresolved anchor.
// A candidate saved under v55 for such a question must not be reused.
//
// v59 -> v60: the first sentence of an answer states the status the answer is
// served with, not the status the model draft carried. A candidate saved under
// v59 can open with a stronger status than its own served status and must not
// be reused.
//
// v60 -> v61: a run_operation answer of an operation with one list of rows,
// over the response budget, is served as the largest whole-row page that fits,
// with the cut stated, where it was refused with response_budget. A candidate
// saved under v60 for such a question holds a refusal and must not be reused.
//
// v61 -> v62: a count about one named subject over a period is answered with
// the total of the subject's stored daily rows of every additive daily count
// column, with the days it rests on, where it was answered with the daily rows
// and no total. A candidate saved under v61 for such a question must not be
// reused.
//
// v62 -> v63: a period longer than the daily rows one read returns is answered
// with a named reason where it was answered with none, and a period of exactly
// that many days is totalled where it was refused as cut. A candidate saved
// under v62 for such a question must not be reused.
//
// v63 -> v65: a series or period-comparison question that states its period
// reads that period on the range axis, and a comparison names the period it is
// compared with as not read, where both ran as one current-state window. A
// candidate saved under v63 for such a question must not be reused.
//
// v65 -> v66: a count about one named repository whose label other
// repositories only share a word with is answered as a question about that one
// repository, where it was left as an unresolved anchor. A candidate saved
// under v65 for such a question must not be reused.
//
// v66 -> v67: a named anchor's deployments (a
// project's, and a repository's or team's issues) are walked over the link of
// record (LINKS_PULL_REQUEST, issue to pull request, native, explicit_text or
// heuristic tier) where the walk read the undirected RELATES_TO between work
// items, a repository-less issue is admitted to a restricted caller only by a
// native link, and a restricted caller's repository grants match as the
// per-row rule does (owner wildcard, case-insensitive slug). A candidate saved
// under v66 or earlier for such a question holds the deployments of the old
// topology and must not be reused.
//
// v67 -> v68: the work items of a named repository are the issues linked to
// its pull requests, walked from the repository in the graph store, with each
// member's link tier named and the status and completion filters read on the
// canonical facts of the walked members. Before it a repository anchor was
// refused as a work-item population. A candidate saved before v68 for such a
// question holds that refusal and must not be reused.
//
// v68 -> v69: a period total spans the N most recent completed UTC days for a
// trailing window (the last 30 days is 30 days ending at today 00:00 UTC, not
// 31 with partial edge days) and the whole days inside stated dates, and the
// answer's server-composed text, with the count sentence and the period
// total, is served on the answer. A candidate saved before v69 holds a total
// summed over partial edge days and must not be reused.
//
// v69 -> v70: a bare calendar phrase ("last month", "last quarter", "last
// year") on the MCP surface commits the previous calendar period as the
// question's window whatever the interpreter sampled, and a series reads that
// period on the range axis. A candidate saved before v70 holds a window taken
// from a sampled range, or none, and must not be reused.
//
// v70 -> v71: the two-period disclosure tells a client to ask about one period
// per call, and the row cut fits the answer against the document the route
// sends, late writers included. A candidate saved before v71 carries the old
// hint and a fit measured without the late writers and must not be reused.
//
// v71 -> v72: a requested repository scope follows the link of record. A
// work-item handle under a requested repository scope is counted among the
// issues linked to a pull request of a named repository, not by the work
// item's own repository; a project's deployments under a requested scope are
// reached through an issue of any repository linked to a pull request in the
// scope; and a work item the link admitted has its own facts read without the
// requested repository selector. A candidate saved under v71 or earlier for
// such a question holds the old relation and must not be reused.
//
// v72 -> v73: an exact label match of a repository, project or team commits
// only when the keyed identity read ran complete; a read that ran incomplete
// leaves the label for a clarification, since a same-label subject the caller
// can read may be missing from the pool. A candidate saved before v73 may hold
// a commit that rule would refuse and must not be reused.
//
// v73 -> v74: read_relationships on the current axis no longer drops the edges
// of an ended subject (a completed issue, a merged pull request); an edge that
// lasted until its first end node ended is served with its stored window. A
// candidate saved before v74 holds an edge set without those edges and must
// not be reused.
//
// v76 -> v77: a deployment walk cut before it reached any member is served
// with its own coverage code (graph_walk_cut_before_member) in place of
// kind_census_truncated. A candidate saved before v77 holds the old code and
// must not be reused.
//
// v77 -> v78: a work-item walk lists its members up to the request's
// max_cohort_members (at most 200) instead of the answer item ceiling less the
// synthesis headroom, and says so with its own N of M and summary-coverage
// sentences. A candidate saved before v78 holds the shorter list and the old
// wording and must not be reused.
//
// v79 -> v80: a computed requirement with no member set to run over is served
// with its own cause (computed_population_absent) in place of fact_pruned. A
// candidate saved before v80 holds the old cause and must not be reused.
//
// v80 -> v81: a clarification candidate and a find_subjects row name their
// provider when exactly one provider identifies the node. A candidate saved
// before v81 holds a clarification whose candidates read the same and must not
// be reused.
//
// v81 -> v83: a model no_match over a committed subject is floored on a read
// fact row only when the row's kind is one the question asked for. A candidate
// saved before v83 holds a degraded answer floored on an unasked kind and must
// not be reused.
//
// v83 -> v84: a read requirement every declared kind of which was pruned, and
// one the evaluator cannot evaluate (an undeclared cause code or an
// unrecognised quantifier), now carry a not_attempted assembled-result row.
// A candidate saved before v84 lacks that row and must not be reused.
//
// v84 -> v85: a model no_match whose own outcome rows record a truncated
// population that served nothing is served degraded. A candidate saved before
// v85 holds the no_match and must not be reused.
//
// v85 -> v86: a project investment row sums the newest row of every repository
// of its (team, area, stream) and serves cycle_p50_hours only for a single
// repository, with cycle_p50_hours_weighted_mean as an approximation. A
// candidate saved before v86 holds the one-repository figures and must not be
// reused.
//
// v86 -> v87: a team's metrics fact (and the per-team rows of a project's
// metrics rollup) sums the newest row of every repository of the team per
// day, drops the legacy empty-repository row beside real ones, and recomputes
// the two ratios from the summed counts. A candidate saved before v87 holds
// one repository's figures and must not be reused.
//
// v87 -> v88: a question for the members of one kind under an anchor that found
// none, with no fact kind planned, is served with a degrading
// graph_no_member_found row in place of an internal error. A candidate saved
// before v88 holds no such row and must not be reused.
//
// v88 -> v89: the same row is filed from the cohort census result when the plan
// did read a fact kind, so a project-less team asked with a planned fact read
// is served with it too. A candidate saved before v89 holds no such row and
// must not be reused.
//
// v89 -> v90: the vendored ops registry moves to ops 98322341: the served home
// document selects more fields and the investment operations gain a person
// variable path. A candidate saved before v90 holds the old shape and must not
// be reused.
//
// v92 -> v93: a team named as the scope anchor that resolution left
// uncommitted is served as a clarification naming its candidates, not as an
// organization-level project cohort. A candidate saved before v93 may hold that
// cohort answer and must not be reused.
//
// v93 -> v94: a cohort cut by authorization, wholly or in part, is served
// partial with one count row. A candidate saved before v94 holds a complete
// answer over a cut cohort and must not be reused.
//
// v94 -> v95: synthesis free text that states a calendar day the input does
// not hold is rejected. A candidate saved before v95 may hold such text and
// must not be reused.
//
// v95 -> v96: a work-item walk list cut to fit the byte ceiling keeps every
// member whose evidence the answer cites and carries only the kept members'
// evidence. A candidate saved before v96 may hold evidence of cut members and
// must not be reused.
//
// v96 -> v97: a daily series day whose row holds no non-null declared measure
// counts as missing, not returned: returned_points excludes it and
// missing_instants names it. A candidate saved before v97 may count such a day
// as returned and must not be reused.
//
// v98 -> v99: the projects of a committed team come only from the team's own
// reach, never from the question text or another committed subject, and the
// commit of a team under which none were found stands. A candidate saved before
// v99 may hold a cohort of a text-matched project and must not be reused.
//
// v99 -> v100: a member kind the caller is denied inside a committed anchor's
// own ownership reach is counted in the denied-cohort row and the answer is
// served partial, not as none found. A candidate saved before v100 holds the
// none-found answer and must not be reused.
//
// v100 -> v101: the repositories of a committed team come only from the team's
// own reach, never from the question text or another committed subject. A
// candidate saved before v101 may hold a cohort of text-matched repositories
// and must not be reused.
//
// v103 -> v104: a prior result that echoes a handle literal is readable by a
// follow-up turn from a scoped caller. A candidate saved before v104 may hold
// the no-match answer that refusal produced and must not be reused.
//
// v104 -> v105: a driver or finding of a work-item answer may name the
// committed anchor, and a draft that breaks a work-item tuple rule on model
// output is served as the facts-only degraded answer. A candidate saved before
// v105 may hold the failed or anchor-less answer and must not be reused.
//
// v105 -> v106: the repositories and projects of a committed team are read
// over the team's own ownership edges in full and as of now, so a former
// owner's repository is no longer served and a team with many other owned
// subjects is no longer cut at the shared walk budget. A candidate saved
// before v106 may hold a cut or former-owner cohort and must not be reused.
//
// v106 -> v107: a project or repository a team owns over an open ownership
// edge is served although its own validity ended (an archived project), and
// the row says so. A candidate saved before v107 may hold a cohort short of its
// archived owned projects and must not be reused.
//
// v107 -> v108: read_facts lists the work units behind an investment
// allocation (units argument) and the investment capability declares the unit
// fields. An answer saved before v108 cannot name a unit row or its weight and
// must not be reused.
//
// v108 -> v109: the hotspots operation also returns a per-repository roll-up
// (repos[]), row-checked against the caller's grant like rows[]. A candidate
// saved before v109 may hold a hotspots answer without it and must not be
// reused.
//
// v109 -> v110: the clarification prompt tells apart same-kind, same-provider,
// same-label candidates by a canonical id suffix (or an ordinal). A candidate
// saved before v110 may hold the older, identical-looking prompt and must not
// be reused.
//
// v110 -> v111: a team-scoped cohort (the team's repositories and work items)
// and the work item to team edges include a co-owner of the item (a second
// team owning its project), not only the primary team. A candidate saved
// before v111 may hold a cohort short of the co-owner team's items and must not
// be reused.
//
// v111 -> v114: a flat cohort listing serves every member within the caller's
// member budget (the plan derives its item ceiling from the members, and the
// member references are reserved before the driver references). An answer
// saved before v114 may hold the same listing cut at 14 members, or at the
// members that fit after the driver references, and must not be reused.
//
// v114 -> v115: source_health is read from the ops sourceHealth root and its
// fields are provider, scope, last_sync_at, last_failure_occurred_at and
// last_failure_stage (it was the backfill_log columns). A candidate saved
// before v115 may hold the old fields and must not be reused.
//
// v115 -> v117: run_operation and graphql_query refuse a Date value for a
// DateTime variable (and the reverse) before the upstream call, and carry the
// bounded upstream GraphQL error message and path in errors[]. A candidate
// saved before v117 may hold an answer served from a mistyped variable and
// must not be reused.
//
// v117 -> v118: the work-unit page fact (units_returned, next_cursor,
// coverage) is reserved before the unit rows under max_serialized_bytes; when
// even it does not fit, it is served as a limitation row with the minimum
// bytes and no cursor. An answer saved before v118 may hold a unit page whose
// page fact was dropped and must not be reused.
//
// v118 -> v119: an investment read may take a window up to 365 days in one
// read, and states the available span when the window starts before the
// earliest persisted work unit. A candidate saved before v119 may hold a
// refusal of such a window and must not be reused.
//
// v120 -> v121: a repository metrics day whose change_failure_rate is NULL
// serves no change_failure_rate (not applicable, never zero), the fact carries
// change_failure_rate_days, and the read's coverage reason names how many days
// were not applicable. A candidate saved before v121 may hold a zero served for
// such a day and must not be reused.
//
// v121 -> v122: the investment kind serves the organization subject as one
// fact over every repository once. A candidate saved before v122 may hold an
// investment answer that could not name the organization and must not be
// reused.
//
// v122 -> v123: a read_facts window refusal reaches the client with its
// per-kind advice. A candidate saved before v123 may hold a refusal without
// it and must not be reused.
//
// v123 -> v124: a repository or team metrics fact serves
// window_pr_cycle_hours_median and window_pr_count, the median over every pull
// request merged in the window. A candidate saved before v124 may hold only
// the repo-day median, from which a weekly value was averaged, and must not be
// reused.
//
// v124 -> v125: an investment read that exceeds the ClickHouse read budget is
// refused with its own failure class instead of "failed". The refusal text
// (budgetRefusalReason) is log-only: the registry serves a fixed sentence by
// class and code (classifyFactReadError) with no numbers. A candidate saved
// under v124 for an investment question may hold the bare failure text that
// answer reuse serves for Partial and Degraded results too, and must not be
// reused. The rows the statements return are unchanged.
//
// v125 -> v126: project metrics and project investment for a past window count a
// team's ownership of the project when it has not ended before the window
// start; ownership synced after the window end no longer empties the window. A
// candidate saved under v125 for such a window may hold an empty answer and
// must not be reused.
//
// v126 -> v127: a team is one subject: name resolution, project flow and
// readiness reads, the health roll-up and the theme mix admit active team rows
// only, and an inactive team id is absent to an explicit read. A candidate saved
// under v126 may hold a second team, a doubled or diluted aggregate, or a
// cohort refused as ambiguous, and must not be reused.
//
// v127 -> v128: a team id the caller may read whose team row is inactive
// answers team_inactive (read_facts, read_relationships, run_operation), naming
// the one active team of the same name when the caller may read it, instead of
// denied_or_not_found. A candidate saved under v127 may hold the plain denial
// and must not be reused.
//
// v128 -> v129: ownership is read as synced state by every window form. A past
// range window counts an ownership row that has not ended before the window
// start (valid_from, a sync stamp, is never a window filter), so a team,
// health, landscape and rollup read of a window that ended before the sync no
// longer returns no fact; an empty team investment window names
// investment_team_no_owned_repository or investment_team_no_unit_in_window,
// and a bounded team read states investment_ownership_as_synced. A fact is
// current when an open ownership row exists for its key, so a team whose
// newest row is a closed duplicate keeps its repositories. A candidate saved
// under v128 may hold an empty window or a team without its repositories, and
// must not be reused.
//
// v129 -> v130: a project investment read whose window starts before the
// project's earliest linked unit among the units overlapping the window names
// that start (investment_project_window_first_unit) and says the history before
// the window was not read; the organization-wide beyond-stored-history reason no
// longer ends with "this project's own span is not derived". A candidate saved
// under v129 carries the old wording or no per-project start and must not be
// reused.
//
// v130 -> v131: a refused run_operation or graphql_query reply reports the
// pinned schema digest of the policy that refused it, not a cached served
// digest that may be older than the last registry watch. A candidate saved
// under v130 may hold a refusal stamped with a stale digest and must not be
// reused.
//
// v131 -> v132: the organization subject has a work-unit listing (read_facts units
// for kind investment): every repository's unit rows plus rows with no
// repository_id and unit_attribution_basis unattributed_no_resolved_repository
// for effort that reaches no resolved repository; the page fact carries
// scope_unattributed_rows and scope_unattributed_total and the coverage reason
// states units_unattributed. A candidate saved under v131 holds the refusal "units
// takes a team or a repository subject" for an organization and must not be
// reused.
//
// v132 -> v133: repository and team metrics serve the incident-based change
// failure rate over the summed repo_change_failure_daily counts of the window
// (change_failure_rate, change_failure_rate_state, the two counts and the link
// tier), never the deprecated repo_metrics_daily.change_failure_rate; revert_rate
// replaces it in the daily series. A candidate saved under v132 may hold the
// deprecated value (often 0) as a change failure rate and must not be reused.
//
// v133 -> v134: a repository's validity start is its first-seen time (the
// earliest of its created_at while that is earlier than the sync, and its first
// pull request or work item), never the sync stamp, and never moves later; a
// read as of an instant before the last sync finds the repositories that
// existed then. A candidate saved under v133 may hold an as-of answer that
// missed them and must not be reused.
//
// v135: a team or repository without a team_metrics_daily or
// repo_metrics_daily row serves its window PR cycle and change failure
// fields; a candidate saved under v134 may hold an answer that lacked them.
//
// v136 (CHAOS-9092): a team hint answered team_inactive carries inactive_hints
// in the served contract and keeps its same-name active team out of cohort
// discovery; a candidate saved under v135 may hold an answer that served that
// twin or lacked the field.
//
// v136 -> v137: a project's FactInvestment is only the canonical theme mix (one standalone
// fact per project: the owning-team roll-up or the project's own attribution); the legacy
// per-team (investment_area, project_stream, day) breakdown of investment_metrics_daily
// (the deprecated rule classifier's keys: team_breakdown, investment_area, project_stream,
// delivery_units, work_items_completed, prs_merged, churn_loc) is no longer served for a
// project, and a project with no canonical mix has no investment fact (CHAOS-9195, D5932).
// A candidate saved under v136 carries the legacy breakdown (and a mix merged onto it) and
// must not be reused.
//
// v137 -> v138: the first project investment read after a pod start loads the
// membership scope before the capability clock starts, so it serves the full
// answer, not a partial "canonical fact capability timed out". A candidate saved
// under v137 may hold that partial answer and must not be reused.
//
// v139: a degraded answer for a failed model call serves the canonical values
// it read as claims; a candidate saved under an earlier version may hold one
// with none.
//
// v139 -> v143: served limitation sentences, coverage reasons and render labels name
// kinds by display noun and carry no basis token, so a candidate saved under an
// earlier version may hold the old wording and must not be reused.
//
// v146: an answer whose synthesis input was bounded serves one
// synthesis_input_bounded coverage detail per fact kind read (given N of M); a
// candidate saved under an earlier version carries only the prose limitation.
//
// v146 -> v147: a prior-period health read whose provider did not complete
// (failed, cancelled, rejected, unconfigured, gapped, pruned) is served as
// period_delta_transition=prior_read_failed with its reason, not as
// unknown_prior (CHAOS-7404). A candidate saved under v146 may carry the false
// unknown_prior and must not be reused.
//
// v147 -> v148: a team rollup kind declares answer obligations, so a team driver or
// remaining-work question plans the blockers, pull request, incident and deployment
// rollups; a candidate saved under an earlier version holds an answer without them.
//
// v148 -> v149: a repository count named by its label certifies when the identity read was
// complete and the only gap is a same-label claimant missing from the graph; a candidate
// saved under an earlier version may hold the uncertified count and must not be reused.
//
// v149 -> v150: a requirement row over a truncated fact source whose cause is a
// scope-expansion gap is admitted by the outcome validator, so an answer that was
// refused as an invalid result is served; a candidate saved under an earlier
// version cannot hold it.
//
// v151: a degraded answer for a failed model call serves one
// synthesis_model_failed coverage detail (failure class and retry hint) and is
// recognised by it; a no-facts failure serves its own limitation. A candidate
// saved under an earlier version carries only the warning.
//
// v151 -> v152: a repository count named by its label certifies when the lexical search was
// truncated and the identity read was complete; a candidate saved under an earlier version
// may hold the uncertified count and must not be reused.
//
// v152 -> v153: a stored answer is reused only when its project and team
// selector identity equals the request's; a candidate saved under an earlier
// version carries no selector identity and must not be reused for a request
// that names project or team selectors.
//
// v153 -> v154: a repository's identity fact carries owning_teams (its current
// team_repo_ownership teams), and a grouped repository answer groups under those
// teams and discloses members placed under more than one, under none, or whose
// owners the facts cut short. A candidate saved under v153 holds an ungrouped
// repository answer and must not be reused.
//
// v154 -> v155: a team rollup read over more than one team serves each team's totals and
// counts without the per-repository tables (repository_tables_basis names which), and a
// budget refusal names its stage and measured sections; a candidate saved under an
// earlier version carries the tables.
//
// v155 -> v156: the team blockers rollup counts only open blockers and serves the
// excluded-by-status count and the status basis; a candidate saved under an earlier
// version holds the unfiltered counts.
//
// v156 -> v157: a repository count with no current active owner over a complete ownership read
// serves 0 with the inactive and ended owners disclosed, where it served no count; a candidate
// saved under an earlier version may hold the unavailable count and must not be reused.
//
// v157 -> v158: a request whose repository selector is "*", or names a repository-absence
// sentinel, no longer admits a graph node that records only repository-absence sentinels
// (no repository, orphaned, unresolved, no ownership); an organization-wide caller receives
// fewer graph items under that scope.
//
// v158 -> v159: the reuse watermark check reads only the serving epoch's
// checkpoints. A candidate saved under v158 may carry a snapshot taken across
// epochs, where a building or grace epoch's watermark stood in for the serving
// one, and must not be reused.
//
// v159 -> v160: a continuation turn carrying a subject hint keeps the remembered confirmed-need
// ledger (the hint contests a carried anchor of its own kind instead of dropping the ledger);
// a candidate saved under an earlier version for such a turn was answered without it.
//
// v160 -> v161: the members of a project or repository anchor are the nodes
// with an entity-tree path to the anchor (and a team anchor's pull requests the
// ones of its repositories), each stating the tier of the issue and pull
// request link that reached it; a text-matched member with no path is no
// longer served. A candidate saved under v160 may hold such a member and must
// not be reused.
//
// v161 -> v162: a model call that ends on a transient class once the runtime's
// attempts are used, or that the composition reserve ends before the request
// deadline, is served as a degraded answer with failure class
// model_call_not_completed and retry_may_succeed, where it was an error with no
// stored answer; a candidate saved under an earlier version cannot hold it.
//
// v162 -> v163: an answer whose status the server's completeness authority
// replaced carries a status_correction record (the model's label, the served
// pair, the deciding outcome row) on the result and its completeness block; a
// candidate saved under v162 was served corrected with no such record and the
// model's label is not recoverable from it.
//
// v163 -> v164: an answer about one subject (no cohort) whose claimed facts
// overran the item ceiling is served partial with the claims cut and the cut
// disclosed, where it was refused; a candidate saved under an earlier version
// cannot hold it.
//
// v164 -> v165: every canonical fact the registry accepts carries a deterministic id and a
// synthesized claim may cite it (fact_id); a candidate saved under an earlier version holds
// facts and claims without ids.
//
// v165 -> v166: a work item's status fact adds status_since, status_duration_seconds and
// status_since_basis; a candidate saved under v165 holds a status fact without the time in
// the current status and must not be reused.
//
// v166 -> v167: a flow bug_completed_ratio or story_points_completed that the
// provider's items do not carry is omitted and named by
// <measure>_unavailable_reason (not_tracked_by_source, capability_unknown),
// where it was served as 0; a candidate saved under v166 holds that 0 and must
// not be reused.
//
// v167 -> v168: a read obligation no producer declares for the member kind of
// a cohort (health for pull requests or incidents) is judged not_applicable
// instead of unavailable, so the answer is no longer degraded by it; a
// candidate saved under v167 holds the degraded account and must not be reused.
//
// v168 -> v169: the repositories a project or team scope reaches follow the
// entity tree. A project reaches the repositories of its issues' linked pull
// request rows (work_graph_issue_pr), not the issue's own repository column; a
// team reaches the repositories it owns and those its owned projects' issues
// link to, not the repositories of its attributed issues. Issues with no link
// row are counted as a missing next hop. A project or team answer saved under
// v168 may rest on a repository the tree does not reach.
//
// v169 -> v170: a review fact reads its own pull request's review only (the
// key carries the pull request number; a review id recurs across one
// repository's pull requests) and cites review.v2. A candidate saved under
// v169 may hold another pull request's review state and must not be reused.
//
// v170 -> v171: a team or project question for continuous integration, deployments, incidents or
// operational deficiencies reaches those facts through the entity tree (ownership rows, and linked
// pull request rows) where it was pruned with no reach; a candidate saved under an earlier version
// carries the pruned answer for such a question. The census also sheds rows under a small byte
// budget and serves the count it cut.
//
// v171 -> v172: a scoped question whose anchor cannot be bound to one subject
// (several committed subjects of the anchor kind and no anchor term matched
// one, or none committed at that kind) is a clarification, not a generic
// cohort. An answer saved under v171 for such a question holds the cohort.
//
// v172 -> v173: a team's blockers fact places a blocked item in the repositories its
// linked pull request rows name (the link tier is on the fact) instead of the work item's own
// repository column; team totals count an item once across the team's repositories. A candidate
// saved under v172 holds the column-based repositories and totals.
//
// v173 -> v174: a not_applicable outcome row names why (fact_no_declaring_producer,
// observed), and a grouped question whose group axis the source cannot place
// states its group-axis requirement not_applicable with that cause instead of
// unavailable or not_attempted, so the answer is no longer degraded by it. A
// candidate saved under an earlier version holds the unexplained or degraded account and must not be
// reused.
//
// v174 -> v175: with the anchor binding count switch on, a follow-up whose
// admitted carried binding (or redeemed anchor receipt) names another anchor
// kind than the model states counts, discovers and captures under the
// binding's kind, so a stored count answer can differ.
//
// v175 -> v176: the compounding-risk operational-deficiency fact carries the
// rule's own basis (score, band, time) beside the team's latest
// compounding_risk_daily row and a moved-since-the-rule flag. An answer saved
// under v175 quotes the rule-time score as the team's current risk.
//
// v177 -> v178: with the anchor binding carry switch on, a same-question
// follow-up carries its anchor only from the admitted binding (never from the
// confirmed-need ledger's engine-committed entry, which is withheld from
// resolution when the binding does not carry it), and a carried anchor the
// resolver offered but did not commit is listed first in the clarification,
// so a stored answer can differ.
//
// v178 -> v179: every reader of the issue <> pull request link of record
// admits a link row the same way: the pull request it names exists and the
// work item is an issue. A team or project scope no longer reaches a
// repository through a link to a missing pull request or through a
// pull-request-typed work item, and such an issue is counted as a missing next
// hop (an issue whose only link row names a missing pull request is missing
// although a row exists; a pull-request-typed work item is not an issue and is
// no longer counted). An answer saved under v178 may rest on a repository so
// reached.
//
// v179 -> v180: with the anchor binding pending carry switch on (beside the
// carry switch), a binding pending window confirmation carries its anchor
// into the confirming turn; with it off such a binding carries nothing. With
// the carry switch on, an exit that ends before resolution (frame gate, graph
// not projected, window gate) discloses a withheld ledger anchor as withheld
// and does not pass it on. A stored answer can differ.
//
// v180 -> v181: a team reaches work through the projects it owns as well as the
// repositories it owns. The pull request rollup adds the pull requests linked to
// an owned project's issues (a reached repository counts its linked pull
// requests only), the blockers total is the union of owned repositories and
// owned-project items counted once, and deployments, incidents and metrics name
// the project-reached repositories they have no rows for. A candidate saved
// under v180 holds a team total over owned repositories alone.
//
// v181 -> v182: a pull request fact carries project_breakdown, one row per
// project its linked issues reach (work_graph_issue_pr, the shared link
// reader), each with the link tier; a pull request cohort grouped by project
// is grouped on those rows where it was served ungrouped. A candidate saved
// under v181 holds the ungrouped answer.
//
// v182 -> v183: with the anchor binding follow-up switch on (beside the carry
// switch), a continuation whose question changed is admitted onto a bound
// binding as a follow-up; when its own resolution commits nothing, it asks
// which subject was meant with the earlier answer's subject offered first,
// where it used to end without a match. A stored answer can differ.
//
// v183 -> v184: a team investment mix reads its owned repositories to
// completion. The read stopped at 200 ownership rows shared by every requested
// team, so a team past the cut was served over a partial repository set, or as
// owning no repository; it is now served over every owned repository, and a set
// above 2000 rows (per ownership window read) is a named failure. A candidate saved under v183 may hold the
// truncated mix.
//
// v184 -> v185: the compounding-risk deficiency rule basis is also read from
// the rule's partial-coverage sentence (", computed from N% of its inputs
// (...)"), which was served as rationale_not_in_rule_sentence_form. A stored
// answer can differ.
//
// v185 -> v186: a degraded cohort answer (the model call failed) leaves cohort
// driver narration its item grant. The degraded composition claimed that grant
// too, so composition and narration together overran the item budget: the
// answer was cut by the claim-depth lever, or refused when the byte budget was
// also exceeded. A candidate saved under v185 may hold the cut answer.
//
// v186 -> v187: pull request members whose question states a status of the
// closed set (open, merged, closed, awaiting_review, changes_requested,
// approved) are filtered by it before the cohort is cut, and the answer states
// the filter. The status used to be refused for a value of three words or
// more, and otherwise served as the whole unfiltered member set. A candidate
// saved under v186 may hold that unfiltered set.
//
// v187 -> v188: a team that owns no repository is served not_applicable with
// the cause on the health, operational deficiency and investment kinds, where
// a stored answer holds no_data.
//
// v188 -> v189: a cohort answer re-synthesized over fewer members (the cohort
// retry) no longer carries the relationship paths, driver candidates and
// evidence refs of the members it left out, and its kind_census_truncated
// raw text and degraded reason state the served member count (only Served did
// before). The narrowing disclosures no longer advise a larger response
// budget. A candidate saved under v188 may hold the stale fields.
//
// v189 -> v190: a project status answer now carries backlog, estimate coverage
// and risk severity as drivers with minted claims. An answer saved under v189
// has none.
//
// v190 -> v191: served prose (current_state and the direct-read coverage notes)
// names measures by display noun and shows numbers at display precision. A
// stored answer can differ.
//
// v191 -> v192: a cohort cut below the population retrieval reached serves that
// population and an N of M sentence. A stored answer lacks both.
//
// v192 -> v193: project and incident members whose question states a status of
// the closed set of their kind (project: backlog, planned, started, paused,
// completed, canceled; incident: active, open, acknowledged, resolved, closed,
// suppressed) are filtered by it before the cohort is cut, and the answer
// states the filter and how many members held a stored status outside the set.
// A team has no state, so a team status qualifier is refused. The status used
// to be admitted and served as the whole unfiltered member set. A candidate
// saved under v192 may hold that unfiltered set.
//
// v193 -> v194: a status the question states on pull request, project or
// incident members is applied inside the anchor's member read and the scope
// expansion to pull requests, before the member cap or the read limit, so the
// cap describes the members that hold the status. It used to filter the first
// members by id, which could serve no match while later members held it. A
// status decided over a cut pool says within how many members it ran. A
// candidate saved under v193 may hold the cut, mismatched set.
//
// v194 -> v195: pull requests and blockers also serve a project subject (a
// rollup over the project's issues and their linked pull requests), and an
// investigation of a project keeps that rollup beside the expanded per-item
// facts. A repository-restricted caller's investigation also labels the
// aggregate scope of a team or project fact whose capability declares no
// subject reference. A stored answer can differ.
//
// v195 -> v196: a partial or degraded answer is never served with an empty
// limitations list; a status question over projects or incidents that reached
// no member, or whose status no read applied, says which.
//
// v196 -> v197: a pull request status question anchored on the caller's
// organization, or naming no anchor, reads the organization's pull requests
// with the status inside the read (the status census), before the walk cap or
// the census bound. It used to filter the first pull requests the walk or the
// census reached, so matches past them were missed; with no anchor, a read
// that kept none served no_match. A read that keeps none is now a measured zero
// (complete), and an answer whose status was decided within a cut read is
// partial. A candidate saved under v196 may hold the cut, mismatched set, that
// no_match, or a complete status over a cut read.
//
// v197 -> v198: a project status answer serves a truncated readiness fact as a
// partial estimate coverage driver with source_state truncated. An answer saved
// under v197 has no such driver.
//
// v198 -> v199: a team cohort answer to a blockers question now carries each
// team's blocked work item count as a driver with a minted claim. An answer
// saved under v198 has none.
//
// v199 -> v200: a client synthesis answer with a caller byte budget is fitted
// to what the synthesis input leaves of that budget, and the input is cut to
// the budget with the cut stated. An answer saved under v199 was fitted to the
// whole budget.
//
// v200 -> v201: a team's health, deficiency and investment reads count the
// repositories its owned projects reach through linked pull requests, so a
// team that owns a project and no repository is no longer served "owns no
// repository", and its investment mix adds the work units of those linked
// pull requests (never the whole mix of a repository it does not own). A
// stored answer can differ.
//
// v201 -> v202: a coverage row carries the reason of its own subject. A
// sentence about some of the requested teams (N of M own no repository) is
// served once for the request and no longer on the row of a team it is false
// for; a team that owns nothing gets its own reason. A stored answer can
// differ.
//
// v202 -> v203: a pull request, project or incident list question that names no
// organization or parent now applies its stated status. An answer saved under
// v202 listed the unfiltered set.
//
// v203 -> v204: the scope expander names every requested origin that reached a
// target, so a multi-root answer derives each shared target from every root.
// An answer saved under v203 attributed it to one root only.
//
// v204 -> v205: a client synthesis driver whose source_state the service
// corrected carries source_state_note and summary_corrected beside its
// untouched summary. An answer saved under v204 has neither.
//
// v205 -> v206: team and project blockers facts serve the age of the oldest
// open blocker (oldest_blocked_age_days, with its basis or an unavailable
// reason). An answer saved under v205 carries no age.
//
// v206 -> v207: a cohort anchored to a team, repository, project or the
// caller's organization is no longer marked truncated by an unrelated
// subject's failed lookup. An answer saved under v206 can mark a complete set
// truncated.
//
// v207 -> v208: a client synthesis answer asked through a tool that widens the
// body bound names the caller's budget as the answer budget; the input is now
// cut to that budget, or served whole when its smallest form fits beside the
// answer. An answer saved under v207 carried the uncut input.
//
// v208 -> v209: a secondary caveat sentence (project-reach absence, unwindowed
// project links, revert-rate day count, investment units cursor, incident
// severity omission, owning-teams cut) is served on the rows it describes and
// no longer on every row of the kind. An answer saved under v208 carries each
// on rows it is false for.
//
// v209 -> v210: the revert-rate day count rides each repository's own row (the
// read-wide count only the request note), and owning_teams_truncated rides only
// the repositories whose owner table was cut. An answer saved under v209
// carries both on repositories they are false for.
//
// v210 -> v211: a team's workload forecast scalars are declared aggregate, so a
// repository-restricted caller admitted to the team gets them labelled
// all_owned_repositories. An answer saved under v210 carries them unlabelled.
//
// v211 -> v212: the repository and team investment mix, the repository and
// team unit listing and the team linked pull request mix fold each kept work
// unit's references once and expand only the requested repositories (or
// linked pull requests). The rows are the same; a sum may differ from a v211
// answer in its last digits (another summation order), and on two versions of
// one unit with equal computed_at the version kept can differ.
//
// v212 -> v213: a team or project landscape fact reads one copy of each
// identity's stats instead of the three per-map copies Ops writes, and its
// rows no longer carry map_name. An answer saved under v212 holds every
// churn, delivery and identity count three times.
//
// v213 -> v214: the security_alerts fact kind is served for a repository.
// An answer saved under v213 cannot carry it.
//
// v214 -> v215: the blocker statements authorize their edge endpoints without
// the library's organization-wide relation for an organization-wide grant, and
// read it once, apart from the statements, for any other caller. The rows are
// unchanged; the statements and their memory are not, so an answer saved under
// v214 is not reused as one produced by the new statements.
//
// v215 -> v216: a project subject serves the commitment kind (target date,
// sprint ends and the raw issue counts beside them). An answer saved under
// v215 has no commitment fact.
//
// v216 -> v217: a team whose owned repositories hold work units that all have
// zero persisted effort is named investment_team_effort_not_measurable, with
// the unit count, instead of investment_team_no_unit_in_window. Still no fact
// and no zero mix. An answer saved under v216 states the false reason that no
// effort was persisted.
//
// v217 -> v218: the team linked pull request mix takes a unit's reference
// count once per unit, not from the unit's reference array on every expanded
// row. The rows are unchanged; the statement and its memory are not.
//
// v218 -> v219: the team project link rows intersect the organization's linked
// work item ids with the owned projects' work items before the FINAL read, so
// the statements hold the owned projects' candidates and not every linked work
// item. The rows are unchanged; the statements and their memory are not, so an
// answer saved under v218 is not reused as one produced by the new statements.
//
// v219 -> v220: the team project link rows resolve the owned projects once, with
// the team restriction on the ownership rows, and prune both work item passes by
// the identity values the named teams' ownership rows name instead of resolving
// the owned set again in each pass. The rows are unchanged; the statements and
// their memory are not, so an answer saved under v219 is not reused as one
// produced by the new statements.
//
// v220 -> v221: a team with owned repositories and no mix is named by its
// cause: investment_team_units_outside_membership_run when a work unit on an
// owned repository is outside the latest complete membership run, or
// investment_team_units_unattributed when positive-effort units in scope were
// dropped (their references reach no repository the team owns). Still no fact. An
// answer saved under v220 names only the generic no-unit reason.
//
// v221 -> v222: the team linked pull request mix reads its linked set in a
// statement of its own and takes it, with the membership scope ids, as external
// tables instead of inlining the link chain four times and the ids in its text.
// The rows are unchanged; the statements and their memory are not, so an answer
// saved under v221 is not reused as one produced by the new statements.
//
// v222 -> v223: the team and project blocker statements read in blocks of
// 8,192 rows instead of the server default of 65,536, and the age
// statements read the first-seen rows of the organization without
// narrowing them to the blocker edges. The rows are unchanged; the
// statements served are not, so an answer saved under v222 is not reused as
// one produced by them.
//
// v223 -> v224: a team pull_requests read serves its pull requests counted by
// stored state (pull_requests_by_state) and no fact per pull request unless the
// question asks for the pull requests themselves. The answer changes; an answer
// saved under v223 is not reused as one produced by the new read.
//
// v224 -> v225: repository and team metrics serve the change failure rate by
// the ops rule that counts a deployment's own failed status: the failed count
// includes failures by status, a window with final-status deployments and no
// incident evidence is a measured rate (basis status, over the deployments with
// a final status), and change_failure_unknown_reason, change_failure_evidence_basis,
// the two status counts and change_failure_status_coverage are served. A
// candidate saved under v224 may hold an unknown rate that is now measured and
// must not be reused.
//
// v225 -> v226: the file_hotspots fact kind is served for a repository. An
// answer saved under v225 cannot carry it.
//
// v226 -> v227: every blocker read (team, project, work item) keeps only the
// links the provider still reports; a link it removed is no longer counted or
// named the oldest blocker. Team and project blockers facts carry
// blocker_dependencies_writer_unresolved_current. An answer saved under v226
// can count a removed link.
//
// v227 -> v228: the team and project commit counters (commits_count,
// after_hours_commits_count, weekend_commits_count, and the same three columns
// of the project team_breakdown table) are served as numbers instead of
// integers, because a team that co-owns a repository holds a share of the
// counters and can carry a fraction of a commit. An answer saved under v227
// carries integer counters and is not reused as one produced by this version.
//
// v228 -> v229: the blocker facts (work item, team and project) read a blocker
// stored under any spelling the graph projection maps onto a blocks edge
// (blocked_by, is_blocked_by), with the blocker and the blocked item taken from
// the direction the row states. An answer saved under v228 omits those pairs.
//
// v229 -> v230: a team that owns repositories and has no work unit in the
// window is named investment_team_prs_without_linked_work, with the pull
// request count, when it has pull requests in the window and none has an
// admitted link to tracked work. A team with no pull request, or with any
// linked pull request, keeps investment_team_no_unit_in_window. An answer
// saved under v229 gives both the old reason.
//
// v230 -> v231: every Investment weight is one per work unit (a unit with no
// size counts one); the served weighted_effort, share_in_scope, unit_effort_value
// and effort_unit_count are counts of work units, not lines of code. An answer
// saved under v230 carries the old weights and is not reused.
//
// v231 -> v232: the scoped as-of historical statements (the drop count and the
// touch count of the project chain) build their candidate set once per
// statement, as one scalar subquery, instead of once at every reference. Their
// rows are unchanged; the text changes so an answer saved under v231 is not
// reused as one produced by this version.
//
// v232 -> v233: incidents and service-repository mappings are read one row per
// id, the latest revision (devhealthschema.CurrentOperationalIncidents). An
// incident stored at several revisions counted once per revision, and one
// deleted, or a mapping deactivated, in its latest revision still counted
// through an earlier one; an answer saved under v232 is not reused.
//
// v233 -> v234: every served failed-deployment count names its basis. The
// deployments fact carries failed_deployments_basis (deployment_status); the
// metrics fact carries change_failure_incident_linked_failed_deployments_count
// and change_failure_status_failed_deployments_basis
// (status_failed_not_incident_linked). An answer saved under v233 lacks them.
//
// v234 -> v235: a refused run_operation or graphql_query reply, and the read
// log of every call, report the same stamped schema digest a served call
// reports, read when the reply is built, not the pinned digest. The query
// version is part of the answer reuse key, so an answer saved under v234 is not
// reused as one produced with the old digest rule; the digest itself is on the
// reply and the read log, not in a saved answer.
//
// v235 -> v236: the team metrics fact and the project rollup fact carry
// commit_counts_basis beside the commit counts (owner_share_weighted_latest_day);
// an answer saved under v235 lacks it.
//
// v236 -> v237: the repository, team and organization investment mix weighs
// every work unit by its issue size (D6027; a unit with none counts 1) and
// carries its measure and sizing coverage (measure, denominator,
// sizing_coverage, unsized_unit_count, sizing_note); the units listing weighs
// the same way and names unit_issue_size. The project mixes still read in
// COUNT and say so (measure). An answer saved under v236 holds shares of the
// old measure.
//
// v237 -> v238: the team linked pull request mix drops an explicit_text or
// heuristic link that a native link covers, by its issue or by its pull
// request, before the linked set is sent; a team's project-reached mix no
// longer counts a fallback link next to a native one. An answer saved under
// v237 can differ.
//
// v238 -> v239: the project mixes (the owning-team roll-up and the project
// native mix) weigh every work unit by its issue size and carry the same
// measure and sizing coverage. An answer saved under v237 holds a project
// share of the COUNT measure.
//
// v239 -> v240: a pull request counts as linked in the investment team link
// state only through a link that is native or whose issue has no native link
// in the repositories the read covers; a fallback link of an issue that
// carries a native link there no longer makes the pull request linked, so the
// "pull requests without linked work" reason can be given where v239 held it
// back. An answer saved under v239 can differ.
//
// v240 -> v241: a project a pull request reaches only through explicit_text or
// heuristic links that a native link covers (by the link's issue, or by the
// pull request) is no longer served in its project_breakdown, and a project
// kept by an uncovered fallback link is served at that link's tier. An answer
// saved under v240 can differ.
//
// v241 -> v242: a health read no longer marks the whole kind truncated because
// one team's daily_health table lost rows to the display cap; the fact names
// the loss (daily_health_omitted_count) and read_facts marks only that subject
// truncated, and only when the table is served. An answer saved under v241
// can carry a truncated state for every team of the read.
//
// v242 -> v243: the compounding-risk operational-deficiency fact serves
// rule_basis_as_of_day, the calendar day of the score the rule read, when the
// rule's rationale names it. An answer saved under v242 states the rule basis
// without that day.
//
// v243 -> v244: every Investment work-unit read dates a unit by its end stamp:
// the unit counts once, in the window that holds its to_ts, so adjacent
// windows add up. An answer saved under v243 counted a unit that spans a
// window boundary in every window it overlapped.
//
// v244 -> v245: a candidate receipt redeemed this turn resolves the subject it
// names. An answer saved under v244 for such a request holds the no-match
// that left the offered pool unresolved and must not be reused.
//
// v245 -> v246: a project's commitment fact serves a bounded table of its
// dated issues (id, due date, status, past due) beside the counts, with a
// truncated flag at 25 rows. An answer saved under v245 has no such table.
//
// v246 -> v247: a project past the shared row budget of a flow, readiness or
// landscape project read is served (its team count from the uncapped
// aggregate, its omitted rows named), and an investment project the row cap
// cut off is named cut, not as having no mix. An answer saved before omitted
// such a project or called it empty. The project population reads of flow,
// readiness, landscape, health, workload and the investment mix read up to 250
// projects, where they read 200.
//
// v247 -> v248: a graphql_query answer with one root field and one list over
// max_bytes is served as the largest whole-row page, declared_partial with
// page_cut, where it was refused response_budget. An answer saved under v247
// holds that refusal.
//
// v248 -> v249: a CI run whose stored pipeline name begins with the word CI in
// any letter case is labelled with the name alone, where it read "CI CI #run";
// a name padded or split by Unicode white space is trimmed and split the same
// way in Go and in SQL. An answer saved under v248 holds the doubled label.
//
// v249 -> v250: a pull request reached from a project carries a link tier only
// at the strongest tier any issue of any project holds for it (a native link
// covers every lower-tier link), the tier read is bounded to the target pull
// requests, and requested projects are matched by provider and id, so two
// providers sharing a raw project id keep separate roots on the current and
// the historical axis. An answer saved under v249 holds a lower-tier link a
// native link covers, or one root where two providers' projects were requested.
//
// v250 -> v251: a model refusal ends its draw: no redraw, no retry and no
// fallback leg. On a runtime with a fallback configured, a question the
// primary model refused was served by the fallback model; it now ends as a
// model-output failure. An answer saved under v250 holds a fallback model's
// answer to a question the primary refused.
//
// v251 -> v252: an answer about a committed team the source proved gone at its
// provider carries one fixed limitation, and a reused answer states it exactly
// when the fresh graph recheck proves the team gone. An answer saved under
// v251 holds no such limitation for a team gone at its provider.
//
// v252 -> v253: a trailing window ends at 00:00 UTC of today, exclusive, and the
// series read takes the days before its end, so today's partial day is not read.
// An answer saved under v252 holds today's rows.
//
// v253 -> v254: the team project link rows hold only the owned projects'
// work items, their links and those links' pull requests, and the team linked
// pull request counts read only the reached repositories' pull requests. The
// rows are unchanged; a team pull-request read for an organization with many
// links outside the team's owned projects, refused under v253 at the API
// statement memory cap, is served.
//
// v254 -> v255: the flow fact reads work_item_metrics_daily through its row_view
// column (ops migration 141, CHAOS-8863): the totals, the daily series, the
// window totals and the project rollups take the organization view (each item
// once) and the scope breakdown rows take the scope view (each item once per
// work scope), the legacy rows counting in both. Before the ops writer stores
// the views every row is a legacy row and every value is unchanged; an answer
// saved under v254 would hold the sum of two views once the writer runs.
//
// v255 -> v256: a team that owns a project but reaches no repository (its
// issues link no pull request) is told "the team owns project X; no linked pull
// request reaches a repository" in place of "owns no repository in synced
// ownership". A stored answer holds the old cause text.
// v256 -> v257: an Investment mix, its unit counts and its unit listing leave
// out a work unit whose latest categorization stopped at the evidence gate
// (insufficient_evidence, no_text_sources) and count it in
// uncategorized_unit_count. An answer saved under v256 holds the fixed uniform
// prior of those units in its theme shares.
// v257 -> v258: a current-axis Investment read takes the committed evidence
// window, else the trailing 90 days (CHAOS-12142), and a project served the
// owning teams' roll-up carries project_own_work_unit_count and the
// investment_project_owning_team_rollup reason, which the served claim's
// investment_mix discloses (CHAOS-12160). An answer saved under v257 holds an
// all-history mix for a question that named no period, and a roll-up claim
// with no disclosure.
// v258 -> v259: a project served the owning teams' roll-up counts its
// evidence-gated own units in project_own_work_unit_count, says how many in
// project_own_uncategorized_unit_count, and names them in the roll-up reason
// (CHAOS-12181). An answer saved under v258 says 0 own units for a project
// whose own units in the window were all gated.
// v259 -> v260: a read that is not a cohort read discloses a cut hop walk
// (graph_hop_walk_truncated) and path edges a team narrowing dropped on missing
// ownership (graph_team_narrowing_undecided_paths): its coverage is partial, and
// a complete answer is floored to partial with one sentence per cause. An answer
// saved under v259 holds no such disclosure and must not be reused.
// v260 -> v261: a stated window bounds every dated read on the current axis
// (CHAOS-12536). An answer saved under v260 can hold a row from before the window
// it states.
// v261 -> v262: a team landscape fact carries its row's values as scalars, and a
// claim on a landscape fact carries area_breakdown or team_breakdown, with no
// wip_max_30d (CHAOS-12533). An answer saved under v261 holds no landscape row.
//
// v262 -> v263: a pull request's label, an edge's fact and the clarification
// prompt no longer show a raw canonical id (CHAOS-12468). An answer saved under
// v262 can hold one.
//
// v263 -> v264: a hint of a kind the question does not ask for commits nothing
// (CHAOS-12555). An answer saved under v263 can speak for the organization on a
// question about a repository the request lost.
//
// v264 -> v265: a team landscape fact holds its cycle out of an answer: no
// scalar, and no cycle in a claim's row (CHAOS-12565). An answer saved under
// v264 can state a cycle that reads missing days as 0.
//
// v265 -> v266: a team landscape fact carries daily_landscape, its newest 64
// days as a declared time series, and a claim on it draws a trend (CHAOS-12534).
//
// v266 -> v267: a ticket key of any tracker binds a handle when the caller holds
// its prefix (CHAOS-12463). An answer saved under v266 answered such a question by
// search.
//
// v267 -> v268: a restricted caller's work item census admits a GitHub or GitLab
// issue by its own repository (CHAOS-12561). An answer saved under v267 can say
// such an issue is not in what the caller can read.
//
// v268 -> v269: an organization investment fact is served to every caller, a
// repository-bound or project-only grant included, and an organization
// allocation question is answered from it (CHAOS-12585). An answer saved under
// v268 for such a caller says the fact was refused.
//
// v269 -> v270: an organization allocation requirement is evaluated by the
// assembled answer, because the investment producer declares
// allocation_breakdown for the organization (CHAOS-12601). An answer saved under
// v269 can read complete with no breakdown served.
//
// v270 -> v271: an edge's fact and a stub node's label name a work item, project
// or team in reader words, not by its raw source id (CHAOS-12619). An answer saved
// earlier can show a raw id in a path's why_relevant.
//
// v271 -> v272: an evidence ref's label names its subject in reader words, or by
// the name the answer holds, never by a UUID or a raw provider id (CHAOS-12620).
// An answer saved earlier can carry such a label.
//
// v272 -> v273: a claimed table states where each cell's word comes from: the
// theme column's vocabulary and each id column's word column (CHAOS-12639). An
// answer saved under v272 serves raw theme tokens and ids with no word to show
// in their place.
//
// v273 -> v274: a stored issue-to-pull-request fact names its work item end by
// its key when the read has already given the pull request end its label
// (CHAOS-12715). An answer saved earlier can show the raw work item id in a
// path's why_relevant.
//
// v274 -> v275: a nameless project whose source id is org-scoped
// ("<org UUID>:gitlab:<id>") reads as its native id in a graph end and in an
// evidence label alike (CHAOS-12716). An answer saved earlier can carry the
// scoped id.
//
// v275 -> v276: a team investment fact on a single-team read carries
// repository_theme_breakdown, its effort split by repository (CHAOS-12580). An
// answer saved under v275 has no such table.
//
// v276 -> v277: a team's "split across its repositories" answer on the scope
// allocation route requires allocation_breakdown/subject/team, the team's own
// fact, never allocation_breakdown/member/repository (CHAOS-12885; requirement
// derivation v4). An answer saved under v276 was lowered to degraded by the
// member requirement, and answer reuse keys on this version, not on the
// derivation version.
//
// v277 -> v278: a team's "split across its repositories" answer on the scope
// allocation route that claims no repository_theme_breakdown table is floored
// to partial with ContextFabricRepositorySplitUnclaimedLimitation (CHAOS-12890).
// An answer saved under v277 reads complete without the split.
//
// v278 -> v279: current_state states "N rows" for a claim that carries a table
// and a null scalar, where it printed "null" (CHAOS-12951). An answer saved
// under v278 holds the old text.
//
// v279 -> v280: the ORG investment operations admit ISSUE_SIZE (CHAOS-12948).
//
// v280 -> v281: a team forecast claim that covers fewer of the team's work
// scopes than the read held carries scope_count and a limitation naming the
// scope and the count (CHAOS-12726). An answer saved under v280 presents one
// scope's forecast without either.
//
// v281 -> v282: a model limitation that cites a detail table the answer serves
// is replaced by the service's own sentence, and the synthesis prompt is v32
// (CHAOS-12887). An answer saved under v281 holds the model's "not supplied".
//
// v282 -> v283: a team landscape fact on a read of two or more teams whose own
// latest days differ carries common_live_day, the latest day every team holds
// live rows for at least the quadrant's person floor, and the answer serves a
// line naming each team's day and offering that window when it refuses the
// quadrant (CHAOS-12958). An answer saved under v282 refuses the quadrant
// without saying why.
//
// v284 -> v285: the team blocker edge-row statements carry their own 192 MiB
// memory cap, not the 64 MiB work item reader cap the prod read stopped at, and
// a read the server stops at a memory limit is served as stopped at its memory
// limit, not as "read failed" (CHAOS-13003). An answer saved under v284 holds
// the blockers as unavailable.
//
// v285 -> v286: two ISO dates in a question are read as its range when the
// interpreter read it as current (CHAOS-13010). An answer saved under v285 to
// such a question holds a current-state read.
//
// v286 -> v287: a quadrant refused for different days also offers the day the
// teams share as a window option the user picks (window_clarification and
// structure_needs), and the model is no longer shown common_live_day
// (CHAOS-13009). An answer saved under v286 holds the refusal without the option.
//
// v287 -> v288: when no fixed question family serves a question and the read
// fallback is on, the model plans which fact kinds the answer reads, and the
// plan carries answer_plan.fallback (CHAOS-13002). An answer saved under v287
// reads only the family's kinds.
//
// v288 -> v289: teamWorkItemBreakdown joins the served run_operation catalogue
// (a team's work-item cycle time, CHAOS-13001): the data catalogue lists it and a
// question that read the investment basis for a team cycle time can now be
// answered from the work-item basis. An answer saved under v288 cannot.
//
// v289 -> v290: a team's investment mix can be read from the ops
// investmentBreakdownTeam answers (CHAOS-12690 I2, behind a default-off switch;
// QueryVersionFor adds "+team_from_ops" while it is on). With the switch off the
// facts are unchanged, but the bump keeps one version per main merge.
//
// v290 -> v291: every pick of a work unit's latest version in
// work_unit_investments orders by ops' latest-row key (computed_at, then insert
// order), the row a merge keeps. An answer saved under v290 may hold an
// arbitrary pick of two versions stored in the same millisecond.
//
// v292 -> v294: the status_since of a work item whose last instant holds more than
// one transition is the status the chain of that instant ends on (as the ops
// readers order it), not the transition with the latest last_synced; an item
// whose last instant holds more than 16 transitions answers
// transition_inconsistent. v293 is the failed-read wording change that merges
// before it. An answer saved under v292 or v293 may hold the old status_since
// and must not be reused.
//
// v292 -> v293: a read stopped at the budget by a statement that reads the whole
// organization or the caller's whole grant is served without advice to narrow
// the window or the subject, and a contended read is served as one that did not
// complete because the system was busy. An answer saved under v292 holds the
// old wording and must not be reused.
//
// v291 -> v292: a pull request reached from a project carries a link tier only
// at the strongest tier its issue holds across every pull request (an issue's
// native link covers its lower-tier link to another pull request), as the pull
// request side already covered. The prod link writer stores no such row, so
// served answers move only for a store that holds one. An answer saved under
// v291 holds a lower-tier link its issue's native link covers.
//
// v294 -> v295: the library's project ownership join (dev-health-go v0.50.0)
// drops an ownership row whose project_id and project_key name different
// projects, so a team's project reach and every project rollup through that
// join lose the ownership such a row made up. An answer saved under v294 may
// hold it and must not be reused.
//
// v295 -> v296: the owning-team evidence vote gives no vote for a work item
// id whose primary attributions span more than one repository and more than
// one team (an evidence ref carries no repository), where the larger team id
// took the tie before. A project's work units without a repo link move for
// such ids only. An answer saved under v295 may hold the old vote.
//
// v296 -> v297: the team empty-cause text of investment_team_effort_not_measurable
// says "no theme weights" instead of "zero persisted effort" (a unit weighs 1).
// The token and the rows are unchanged. An answer saved under v296 states the
// old text.
//
// v297 -> v298: source_health serves a refusal about the caller
// (no_granted_scope, scope_required, operation_not_served_for_caller) as
// unauthorized, not unavailable. A row outside the grant and every other
// not-served reason stay unavailable. An answer saved under v297 states the
// old state.
//
// v298 -> v299: the repository and team investment mixes are read from ops
// unless a deployment turns a switch off (CHAOS-13070, default ON; QueryVersionFor
// still adds the suffixes while one is on), a team mix read from ops carries no
// investment_ownership_as_synced note, and its repository_theme_breakdown table
// is read by a narrow reader with the sankey switch on. An answer saved under
// v298 holds the SQL mix or the old note.
//
// v299 -> v300: a created or updated period over the work items of a
// repository is applied on each linked issue's work_items.created_at or
// updated_at (a new times read), where v299 refused it and listed no members.
// An answer saved under v299 holds the refusal.
//
// v300 -> v301: the work fact carries created_at and updated_at (null when the
// source holds no real time), read in the same statement as its title. An
// answer saved under v300 lacks them.
//
// v301 -> v302: required_children applies the graph projection's end rule
// (CHAOS-9829) to non-blocks links, so a link the provider removed is no longer
// served. An answer saved under v301 may name a removed link.
const QueryVersion = "devhealthfacts.clickhouse.v302"

// repositoryFromOpsVersionSuffix marks the version of a deployment that reads
// the repository investment mix from ops (CHAOS-12690): the numbers differ for
// a unit that spans repositories, so an answer stored under the other source
// must not be reused. With the switch off the version is QueryVersion itself.
const (
	repositoryFromOpsVersionSuffix = "+repository_from_ops"
	teamFromOpsVersionSuffix       = "+team_from_ops"
)

// QueryVersionFor is the version a deployment stamps and keys reuse by.
func QueryVersionFor(repositoryFromOps, teamFromOps bool) string {
	version := QueryVersion
	if repositoryFromOps {
		version += repositoryFromOpsVersionSuffix
	}
	if teamFromOps {
		version += teamFromOpsVersionSuffix
	}
	return version
}

// defaultTimeout is the FactCapability.Timeout this package advertises for
// every provider. The registry (fact_registry.go's readProvider) wraps each
// ReadFacts call in a context with this deadline; providers here never add
// a second timeout of their own -- they only ever propagate the ctx they
// are given into ClickHouseQueryClient.Query.
const defaultTimeout = 5 * time.Second

// maxFactRowsPerQuery bounds how many rows a single provider query is
// allowed to read from ClickHouse (H6/H7 adversarial finding: "unbounded
// fanout" -- a single subject with a pathological number of matching rows,
// e.g. thousands of work_item_dependencies rows, otherwise returns them all
// before any truncation happens). 200 gives generous headroom for any one
// subject's rows (the providers in this package never return more than a
// handful of rows per subject in the ordinary case) while still sitting
// well under CanonicalFactBundle's bundle-level bounds, so one pathological
// subject can't blow the whole investigation's fact budget.
const maxFactRowsPerQuery = 200

// withRowLimit appends a LIMIT clause bounding a provider's SELECT to
// maxFactRowsPerQuery. maxFactRowsPerQuery is an internal Go constant, never
// a caller-supplied value, so -- mirroring this package's existing
// convention for such constants (see dependencies.go's
// blockerRelationshipType, inlined the same way) -- it is safe to inline
// directly into the statement rather than route it through
// clickhouseFacts.query's bindings, which only ever carry caller/subject
// scoped values (org_id, ids).
// withRowLimitOf is withRowLimit with a caller-sized ceiling.
func withRowLimitOf(statement string, limit int) string {
	return statement + "\nLIMIT " + strconv.Itoa(limit)
}

// withRowLimitPerKey bounds each key's own rows to the display cap, the most
// rows a daily table keeps, so one subject that fills the cap cannot starve
// the next; the outer LIMIT only bounds the whole read at that cap times the
// number of keys.
func withRowLimitPerKey(statement, key string, keys int) string {
	return statement + "\nLIMIT " + strconv.Itoa(contextfabric.MaxFactValueRows) + " BY " + key + "\nLIMIT " + strconv.Itoa(contextfabric.MaxFactValueRows*max(keys, 1))
}

// dailySeriesTotalDaysSQL counts a key's days in the window. It must sit at
// the level of the per-day GROUP BY or dedup, so it counts days, and before
// the LIMIT BY, so the cap cannot saturate it.
func dailySeriesTotalDaysSQL(key string) string {
	return "toUInt64(count() OVER (PARTITION BY " + key + "))"
}

// capDailySeriesRows caps a daily table and counts every day the window holds
// that the table does not show; totalDays is the statement's own day count, and
// it is never fewer than the rows read.
func capDailySeriesRows(rows []contextfabric.FactValueRow, totalDays uint64) (capped []contextfabric.FactValueRow, omitted int) {
	capped, _ = capFactValueRows(rows)
	return capped, max(int(totalDays), len(rows)) - len(capped)
}

// factOmittedRowCount sums the integer daily_*_omitted_count fields a team or
// project fact carries: the rows a daily table lost. Both daily series are
// read per key, so a cut of one subject is that subject's own.
func factOmittedRowCount(fact contextfabric.CanonicalFact) int64 {
	if fact.Subject.Kind != contextfabric.SubjectTeam && fact.Subject.Kind != contextfabric.SubjectProject {
		return 0
	}
	return factDailyOmittedCount(fact)
}

// factDailyOmittedCount sums the daily_*_omitted_count fields of any fact.
func factDailyOmittedCount(fact contextfabric.CanonicalFact) int64 {
	var total int64
	for name, value := range fact.Fields {
		if strings.HasPrefix(name, "daily_") && strings.HasSuffix(name, "_omitted_count") && value.Integer != nil {
			total += *value.Integer
		}
	}
	return total
}

// markSubjectLocalCuts handles a read whose only truncation is rows the
// provider dropped and named on the facts that lost them: those facts say
// truncated, every other fact says available, and the result reports the
// truncation as subject-local. It reports false, changing nothing, when the
// daily tables do not account for every omitted row (a scope or team
// breakdown cut is not a daily cut).
func markSubjectLocalCuts(facts []contextfabric.CanonicalFact, omitted int) bool {
	if omitted <= 0 {
		return false
	}
	var named int64
	for _, fact := range facts {
		named += factOmittedRowCount(fact)
	}
	if named != int64(omitted) {
		return false
	}
	for index := range facts {
		if facts[index].SourceState != "" {
			continue
		}
		if factDailyOmittedCount(facts[index]) > 0 {
			facts[index].SourceState = contextfabric.SourceTruncated
		} else {
			facts[index].SourceState = contextfabric.SourceAvailable
		}
	}
	return true
}

func withRowLimit(statement string) string {
	return statement + "\nLIMIT " + strconv.Itoa(maxFactRowsPerQuery)
}

// maxFactRowsProbe is maxFactRowsPerQuery PLUS ONE, and it exists because
// reading exactly N rows under `LIMIT N` cannot distinguish "there were
// exactly N" from "there were more and we stopped" (CHAOS-5438).
//
// Every provider here reported `Truncated: len(rows) >= maxFactRowsPerQuery`
// against a statement bounded at that same 200, so a COMPLETE population of
// exactly 200 was served as a degraded, truncated answer -- the precise
// "a full page is indistinguishable from a truncated one" ambiguity
// fact_scope.go's own ruling invariant 8 forbids, and that the limit+1
// discipline exists to prevent. The scope expander one layer up already
// works this way: FactScopeExpansionRequest.Limit's doc comment requires it
// to "read up to Limit+1 rows and return ALL of them" so the resolver can
// confirm truncation from the overflow row rather than trusting a flag.
//
// The 201st row is EVIDENCE, never content: a provider reading this many
// rows still serves at most maxFactRowsPerQuery facts. The two bounds are
// deliberately separate -- see withRowProbeLimit.
const maxFactRowsProbe = maxFactRowsPerQuery + 1

// maxProjectPopulationRows is the most projects one project-grain read
// serves: the answer projection carries up to this many subjects, so a cohort
// of that size must be read in full. maxProjectPopulationProbe is that plus
// one, so a population exactly at the bound differs from one that overflowed it.
const (
	maxProjectPopulationRows  = contractsv1.ContextFabricProjectedSubjectsMaxCount
	maxProjectPopulationProbe = maxProjectPopulationRows + 1
)

// withProjectPopulationLimit bounds a project-grain SELECT (one row per
// project) to maxProjectPopulationProbe.
func withProjectPopulationLimit(statement string) string {
	return statement + "\nLIMIT " + strconv.Itoa(maxProjectPopulationProbe)
}

// withRowProbeLimit is withRowLimit's limit+1 twin: it bounds a provider's
// SELECT to maxFactRowsProbe so the caller can tell a full page from a
// truncated one. A provider using it MUST also bound its own output at
// maxFactRowsPerQuery -- reading the overflow row and then serving it would
// break the fact budget this cap exists to protect.
func withRowProbeLimit(statement string) string {
	return statement + "\nLIMIT " + strconv.Itoa(maxFactRowsProbe)
}

// clickhouseFacts is the shared ClickHouse query boundary every provider in
// this package embeds. It reuses internal/contextpacket.ClickHouseQueryClient
// -- the same query boundary internal/contextfabric/devhealthsource uses --
// rather than opening a second database path.
type clickhouseFacts struct {
	client contextpacket.ClickHouseQueryClient
}

// query runs statement scoped to orgID and the given raw ids, invoking scan
// once per returned row. It never adds its own timeout; ctx is propagated
// straight through to the query client.
// extra carries any additional bindings the statement references -- today
// only the CHAOS-3781 time bounds (timebound.go). Like org_id and ids,
// every one is a bound PARAMETER, never interpolated text, so a requested
// instant can no more reach the statement than a subject id can.
func (f clickhouseFacts) query(ctx context.Context, statement, orgID string, ids []string, scan func(contextpacket.ClickHouseRowScanner) error, extra ...timeBinding) error {
	if f.client == nil {
		return errors.New("devhealthfacts: clickhouse query client is required")
	}
	bindings := []contextpacket.ClickHouseBinding{
		{Name: "org_id", Value: orgID},
		{Name: "ids", Value: ids},
	}
	for _, binding := range extra {
		bindings = append(bindings, contextpacket.ClickHouseBinding{Name: binding.Name, Value: binding.Value})
	}
	rows, err := f.client.Query(ctx, statement, bindings)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := scan(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

// readFailure wraps a query/scan error into the *contextfabric.FactReadFailure
// shape the registry classifies (fact_registry.go's classifyFactReadError),
// rather than a bare error.
//
// Reason is a fixed, non-parameterized string built only from action (an
// internal Go string literal every caller controls -- never caller/request
// supplied) -- it deliberately never embeds err.Error() or "%v" of err (M6
// adversarial finding: fact_registry.go's classifyFactReadError copies this
// Reason straight into the PUBLIC context_fabric_investigation_result.v1
// response's coverage.sources[].reason, so a raw ClickHouse driver error --
// which can carry connection details, internal hostnames, or query
// fragments -- must never reach it). This mirrors
// internal/contextfabric/falkorgraph/client.go's safeDependencyError, which
// classifies to a fixed reason and never embeds the raw SDK error either.
// err rides on FactReadFailure.Cause for logs and tests (errors.Is/As reach
// it) but never in Error() or the served Reason, and the read_failed log line
// names only its Go type.
// mixReadFailure is readFailure for the project mix reads: a read that stayed
// contended through every attempt (ProjectMixContendedError) is a retryable
// unavailable source with a "contended" reason, not a generic failure.
func mixReadFailure(action string, err error) error {
	var contended *ProjectMixContendedError
	if errors.As(err, &contended) {
		return &contextfabric.FactReadFailure{
			State:  contextfabric.SourceUnavailable,
			Reason: "devhealthfacts: " + action + " contended: its inputs changed during every read attempt; retry",
			Class:  contextfabric.FactReadFailureContended,
			Cause:  err,
		}
	}
	return readFailure(action, err)
}

func readFailure(action string, err error) error {
	var budget *BudgetExceededError
	if errors.As(err, &budget) {
		return &contextfabric.FactReadFailure{
			State:      contextfabric.SourceUnavailable,
			Reason:     budgetRefusalReason(action, budget),
			Class:      contextfabric.FactReadFailureBudgetExceeded,
			Cause:      err,
			FixedScope: fixedScopeOnChainOf(err, budgetStopTarget),
		}
	}
	// The served reason is closed; the cause stays on the error for tests and
	// is named in the log by its Go type only (never the exception text).
	code, hasCode := clickHouseExceptionCode(err)
	var fixed *fixedScopeReadError
	fixedScope := errors.As(err, &fixed)
	if hasCode {
		fixedScope = fixedScopeOnChainOf(err, clickHouseExceptionTarget)
	}
	logReadFailure(action, err, code, hasCode)
	reason := "devhealthfacts: " + action + " failed"
	if hasCode && code == clickHouseMemoryLimitExceededCode {
		reason = contextfabric.FactReadMemoryLimitReason
	}
	return &contextfabric.FactReadFailure{
		State:      contextfabric.SourceUnavailable,
		Reason:     reason,
		Class:      contextfabric.FactReadFailureReadFailed,
		Cause:      err,
		SourceCode: code,
		FixedScope: fixedScope,
	}
}

func logReadFailure(action string, err error, code int32, hasCode bool) {
	attrs := []any{"action", contextfabric.SanitizeLogAttr(action), "error_type", contextfabric.SanitizeLogAttr(fmt.Sprintf("%T", err))}
	if hasCode {
		attrs = append(attrs, "clickhouse_code", int(code))
	}
	slog.Warn("devhealthfacts.read_failed", attrs...)
}

// fixedScopeReadError marks an error from a statement the request's window and
// subject do not bound (one that reads the whole organization or the caller's
// whole grant). It is set where the statement is built, so a budget stop of it
// is not served with advice to narrow the window or the subject.
type fixedScopeReadError struct{ err error }

func (e *fixedScopeReadError) Error() string { return e.err.Error() }

func (e *fixedScopeReadError) Unwrap() error { return e.err }

// chainTarget names the error a fixed-scope marker is looked for beside.
type chainTarget int

const (
	budgetStopTarget chainTarget = iota
	clickHouseExceptionTarget
)

func isChainTarget(err error, target chainTarget) bool {
	switch target {
	case budgetStopTarget:
		_, ok := err.(*BudgetExceededError)
		return ok
	case clickHouseExceptionTarget:
		_, ok := err.(*clickhousedriver.Exception)
		return ok
	}
	return false
}

// fixedScopeOnChainOf reports whether the first target in err (the one
// errors.As finds) sits on one chain with a fixed-scope marker: the marker
// wraps it or is wrapped by it. A joined error whose marker belongs to another
// branch says nothing about the statement that produced the target.
func fixedScopeOnChainOf(err error, target chainTarget) bool {
	fixed, _ := walkForTarget(err, target, false)
	return fixed
}

func walkForTarget(err error, target chainTarget, markedAbove bool) (fixed, found bool) {
	if err == nil {
		return false, false
	}
	if _, isMarker := err.(*fixedScopeReadError); isMarker {
		markedAbove = true
	}
	if isChainTarget(err, target) {
		var marker *fixedScopeReadError
		return markedAbove || errors.As(err, &marker), true
	}
	switch wrapped := err.(type) {
	case interface{ Unwrap() error }:
		return walkForTarget(wrapped.Unwrap(), target, markedAbove)
	case interface{ Unwrap() []error }:
		for _, branch := range wrapped.Unwrap() {
			if fixed, found := walkForTarget(branch, target, markedAbove); found {
				return fixed, true
			}
		}
	}
	return false, false
}

func fixedScopeRead(err error) error {
	if err == nil {
		return nil
	}
	return &fixedScopeReadError{err: err}
}

// clickHouseMemoryLimitExceededCode is the exception code of a statement that
// went over max_memory_usage (or the server's total memory).
const clickHouseMemoryLimitExceededCode = 241

// clickHouseExceptionCode is the numeric ClickHouse exception code err carries
// or wraps. The code is a closed value a log line may carry; the exception
// text never is.
func clickHouseExceptionCode(err error) (int32, bool) {
	var exception *clickhousedriver.Exception
	if errors.As(err, &exception) {
		return exception.Code, true
	}
	return 0, false
}

// The pre-CHAOS-3781 refusal (checkCurrentTimeOnly, timeUnsupportedReason)
// lived here. It returned SourceUnconfigured for every non-current axis,
// in every provider, because none of them had a historical query path.
// timebound.go replaces it with a per-provider answer: Tier A and Tier B
// providers now bound their queries and answer honestly, while Tier C
// providers -- whose facts have no recorded history -- still refuse, but
// as not_applicable rather than unconfigured. See timebound.go's package
// comment for the tier split and for why the observed_time axis degrades
// everywhere.

// requireOrgID validates principal.OrgID the same way every provider in this
// package must: org-scoping comes from storage.Principal, never from the
// query or any other caller-supplied value.
func requireOrgID(orgID string) (string, error) {
	orgID = strings.TrimSpace(orgID)
	if orgID == "" {
		return "", &contextfabric.FactReadFailure{State: contextfabric.SourceUnavailable, Reason: "devhealthfacts: authenticated organization is required", Class: contextfabric.FactReadFailureOrganizationRequired}
	}
	return orgID, nil
}

// subjectsOfKind filters subjects down to the ones matching kind, preserving
// order.
func subjectsOfKind(subjects []contextfabric.SubjectRef, kind contextfabric.SubjectKind) []contextfabric.SubjectRef {
	filtered := make([]contextfabric.SubjectRef, 0, len(subjects))
	for _, subject := range subjects {
		if subject.Kind == kind {
			filtered = append(filtered, subject)
		}
	}
	return filtered
}

// subjectIndex strips prefix from each subject's CanonicalID to recover the
// raw ClickHouse row key devhealthsource itself would have produced (e.g.
// "work_item:WIDGET-101" -> "WIDGET-101"), and returns both the list of raw
// ids (for the query's IN clause -- so the query only ever asks ClickHouse
// about subjects the caller actually requested, never the whole org) and a
// lookup back to the exact SubjectRef the caller supplied. Reusing that
// SubjectRef verbatim (rather than reconstructing one from the scanned row)
// guarantees the fact's Subject is byte-for-byte the same value the
// registry already validated into its allowed set, Label included.
//
// A subject whose CanonicalID doesn't carry prefix is skipped from ids/
// bySubject, not errored: callers only ever receive subjects
// contextfabric.buildFactQuery already filtered to this provider's
// SupportedSubjectKinds, so this only guards against a malformed id.
//
// CHAOS-5026: skipping it is NOT silent, though. Before this ticket, a
// caller passing "CHAOS" where this provider needed "team:CHAOS" (a wrongly
// shaped id, never actually a subject with no data) produced exactly the
// same ids=nil, bySubject=empty result a genuinely-empty request would --
// so the eventual FactProviderResult read state=no_data, indistinguishable
// from a team that really has none. rejected is every subject this call
// skipped for that reason; callers MUST fold it into their result via
// applySubjectShapeRejection (or an equivalent positive disclosure) rather
// than let it vanish into an ordinary zero-row read. Returning it as an
// explicit third value -- rather than a bool or a discarded count -- means
// every existing two-value call site fails to COMPILE until it decides what
// to do with the count (the same "make it a value the compiler enumerates"
// discipline this package's identity-widening already uses elsewhere).
func subjectIndex(subjects []contextfabric.SubjectRef, prefix string) (ids []string, bySubject map[string]contextfabric.SubjectRef, rejected int) {
	bySubject = make(map[string]contextfabric.SubjectRef, len(subjects))
	for _, subject := range subjects {
		raw := strings.TrimPrefix(subject.CanonicalID, prefix)
		if raw == "" || raw == subject.CanonicalID {
			rejected++
			continue
		}
		if !bindingSafeKey(raw) {
			rejected++
			continue
		}
		bySubject[raw] = subject
		ids = append(ids, raw)
	}
	return ids, bySubject, rejected
}

// repoIDInSQL is `column IN {param}` on a UUID repo_id column, written so the
// (org_id, repo_id, ...) key is usable: toString(column) IN ids reads the
// whole organization. The WHERE keeps exactly the ids that are a UUID's own
// canonical text, the set toString(column) IN ids matches, so a non-UUID or an
// upper-case id never reaches the zero UUID or another repository.
func repoIDInSQL(column, param string) string {
	return column + " IN (SELECT toUUIDOrZero(id) FROM (SELECT arrayJoin({" + param + ":Array(String)}) AS id) WHERE toString(toUUIDOrZero(id)) = id)"
}

// bindingSafeKey reports whether key can travel inside the Array(String) "ids"
// binding. The ClickHouse client refuses a backslash for the WHOLE batch
// (ErrUnsafeBindingValue), which read as a store outage for every sibling id.
// subjectIndex and v2Index, the only builders of that binding, drop such an id
// alone and count it as rejected, so it is disclosed through
// applySubjectShapeRejection while its siblings are still read.
func bindingSafeKey(key string) bool {
	return !strings.ContainsRune(key, '\\')
}

// v2Index recovers this package's ClickHouse lookup key for a CHAOS-3898
// changed kind (identity.KindWorkItem, identity.KindCIPipelineRun,
// identity.KindDeployment, identity.KindPullRequestReview -- identity.
// KindProject is unused here; this package has no project reader) out of a
// "<kind>.v2:<repo_id>:...:<raw_id>" canonical id, via identity.Segments
// (the exact decode inverse of the identity.Derive call that minted it).
//
// Before CHAOS-3898, subjectIndex's plain TrimPrefix recovered the bare
// source-row id (e.g. "work_item:WIDGET-101" -> "WIDGET-101") because that
// bare id WAS the whole natural key these providers' ClickHouse queries
// filtered on. Once repo_id becomes a real segment of the id, the bare row
// id alone is no longer collision-safe across repos in the same org -- the
// exact defect design brief D-1..D-5 close at the graph-projection
// producers (internal/contextfabric/devhealthsource). v2Index closes the
// same class here: it returns every segment -- repo_id, then (for a review)
// the pull request number, then the raw id -- JOINED with ':' (a
// plain, unescaped composite -- these are Go-side map keys this package's
// own SQL also builds with concat(toString(repo_id), ':', ...), never a
// value that leaves this process, so no codec is needed on the join
// itself, only on recovering each segment FROM the canonical id). Callers
// scope their WHERE clause on the same composite so a row only matches the
// subject that actually named it.
//
// A subject whose CanonicalID doesn't parse as kind's "<kind>.v2:" form is
// skipped, not errored, matching subjectIndex's "omit rather than guess"
// contract for a malformed id -- and, per CHAOS-5026, rejected counts it the
// same way subjectIndex does, for the same reason: without it, a caller
// passing a pre-migration or malformed id reads identically to a subject
// with genuinely no data.
func v2Index(subjects []contextfabric.SubjectRef, kind string) (ids []string, bySubject map[string]contextfabric.SubjectRef, rejected int) {
	bySubject = make(map[string]contextfabric.SubjectRef, len(subjects))
	for _, subject := range subjects {
		segments, ok := identity.Segments(kind, subject.CanonicalID)
		if !ok || len(segments) < 2 {
			rejected++
			continue
		}
		repoID := segments[0]
		rawID := segments[len(segments)-1]
		if repoID == "" || rawID == "" {
			rejected++
			continue
		}
		// Every segment of the key, in order: a review's pull request
		// number is part of its key, and dropping it named every pull
		// request's review with the same id.
		key := strings.Join(segments, ":")
		if !bindingSafeKey(key) {
			rejected++
			continue
		}
		bySubject[key] = subject
		ids = append(ids, key)
	}
	return ids, bySubject, rejected
}

// pullRequestKey builds the same "repoID:number" composite row key
// devhealthsource/tables.go's queryPullRequests uses as its rowSortKey, so a
// git_pull_requests row (which has no single-column primary key) can be
// matched back to the subject that asked for it.
func pullRequestKey(repoID string, number int64) string {
	return fmt.Sprintf("%s:%d", repoID, number)
}

// evidenceRefID mirrors devhealthsource/clickhouse.go's inline
// "acr:v1:<entity-type>:<id>" evidence ref convention (e.g.
// queryWorkItems' `EvidenceRefIDs: []string{"acr:v1:work-item:" + workItemID}`)
// so evidence refs minted here resolve through the same source_evidence
// path as the ones devhealthsource already produces.
//
// entityType is CHAOS-4698's closed ContextFabricEvidenceEntityType
// vocabulary, registry-asserted against contextFabricEvidenceEntityLabels
// (internal/contracts/v1) -- a new segment cannot compile here without
// joining that registry in the same change.
func evidenceRefID(entityType contractsv1.ContextFabricEvidenceEntityType, id string) string {
	return contractsv1.EvidenceRefID(entityType, id)
}

// projectOwnershipJoinSQL returns the SQL join fragment resolving every
// requested project subject (matched by "<provider>:<id>", the same key
// v2Index(subjects, identity.KindProject) and metrics.go's readProjectMetrics
// both use) to its owning teams via projects -> team_project_ownership.
//
// This mirrors metrics.go's readProjectMetrics CTE structure exactly
// (CHAOS-4108 id-space fix, see that function's own doc comment): the join
// is on project_key, never team_project_ownership.project_id, and a
// project_key that is empty or resolves to more than one project in the org
// is OMITTED, never guessed. CHAOS-4363's investment/workload/readiness/
// health project rollups all reuse this fragment rather than re-deriving
// it, so the id-space fix cannot drift between producers the way two
// independently hand-authored copies could.
//
// Selects p.provider, p.id (so a caller can rebuild the "<provider>:<id>"
// project subject key) and p.team_id (one row per currently- or
// as-of-owning team; a team owning the project through more than one
// `source` row still yields one row per source and must be deduped by the
// caller the same way readProjectMetrics dedupes by team_id).
// projectOwnershipJoinSQL DELEGATES to dev-health-go's
// readers.ProjectOwnershipJoinSQL rather than restating it (CHAOS-4521b).
//
// It used to be a hand-maintained copy of the same join, and that copy is
// exactly the drift this repo's own AGENTS.md warns about: the two versions
// had to be changed together to move the join off project_key and onto the
// project identity, and nothing would have failed if only one of them had
// been. Now there is one definition and acr reads it.
//
// The signature is unchanged, so every caller here (health, landscape, and
// flow's own inline copy) keeps passing acr's factTimeBound-derived
// predicate string.
func projectOwnershipJoinSQL(ownershipPredicate string) string {
	return readers.ProjectOwnershipJoinSQL(ownershipPredicate)
}

// projectIdentityJoinSQL and projectIdentityMatchSQL are the same
// delegation for the project-subject resolution the WORK-SCOPE-keyed reads
// use -- a project's own rows, with no ownership hop (CHAOS-4521b). See
// readers.ProjectIdentityJoinSQL for why one resolution serves both.
func projectIdentityJoinSQL() string {
	return readers.ProjectIdentityJoinSQL()
}

func projectIdentityMatchSQL(alias, column string) string {
	return readers.ProjectIdentityMatchSQL(alias, column)
}

// ownershipValidityPredicate is the one ownership rule of a bounded read.
// Ownership is synced state, and valid_from is the sync stamp, not the start
// of ownership: it is never a window filter. A row counts for a window when it
// has not ended before the window start (a point-in-time bound uses its
// instant). An unbounded read keeps the currently-owned rule.
func ownershipValidityPredicate(timeBound factTimeBound) string {
	timeBound = timeBound.ownership()
	if timeBound.active {
		param := boundEndParam
		if timeBound.hasStart {
			param = boundStartParam
		}
		return fmt.Sprintf(" AND (valid_to IS NULL OR valid_to > {%s:DateTime64(6,'UTC')})", param)
	}
	return " AND valid_from <= now64(3) AND valid_to IS NULL"
}

// dedupeTeamRow reports whether teamID has already been seen in seenTeams,
// recording it if not. team_project_ownership's own ORDER BY key includes
// `source`, so the SAME team can legitimately appear more than once for one
// project (e.g. a native AND a manual ownership edge both current at once);
// every project-rollup provider in this package must dedupe by team_id
// before aggregating, or a team owning a project through two sources would
// be double-counted -- mirrors metrics.go's readProjectMetrics inline
// seenTeams map.
func dedupeTeamRow(seenTeams map[string]bool, teamID string) bool {
	if seenTeams[teamID] {
		return true
	}
	seenTeams[teamID] = true
	return false
}

// newCapability builds a FactCapability declaring dimension (CHAOS-4468 --
// see factKindDimensions for the FactKind -> HealthDimension table every
// call site in this package draws from) and defaulting SubjectRoles to
// {FactRoleSubject}: every provider in this package answers strictly for
// the subject it was asked about, never for a cohort member or group in
// its own right (that layer sits above devhealthfacts, in
// fact_planner.go/cohort_ranking.go). A caller that also emits a declared
// CHAOS-4633 table sets .Tables on the returned value before returning it.
func newCapability(kind contextfabric.FactKind, name string, subjectKinds []contextfabric.SubjectKind) contextfabric.FactCapability {
	return contextfabric.FactCapability{
		Kind:                  kind,
		Name:                  name,
		Version:               QueryVersion,
		SupportedSubjectKinds: subjectKinds,
		RequiresEvidence:      true,
		Timeout:               defaultTimeout,
		Dimension:             factKindDimension(kind),
		Obligations:           factKindObligations(kind),
		ObservationKey:        factKindObservationKey(kind),
		SubjectRoles:          []contextfabric.FactRole{contextfabric.FactRoleSubject},
		Fields:                factKindFields(kind),
	}
}

// factKindDimension is the dimension↔FactKind half of CHAOS-4468's mapping
// (design doc §5.3): every FactKind this package registers a provider for
// maps to exactly one of the nine canonical HealthDimension values, chosen
// off what that provider's own doc comment says it measures. Asserted, not
// hand-trusted: TestFactKindDimensionMappingCoversEveryRegisteredProvider
// (chaos4633_dimension_mapping_test.go) fails CI if a registered FactKind
// is missing here or maps to an invalid dimension, which is what makes the
// GENERATED dimension -> FactKind -> ranking-family table CHAOS-4468 asks
// for possible: it is derived from this map plus the ranking-family
// registry, never hand-maintained beside them.
//
// FactEvidence has no entry: it is registered nowhere (no provider exists
// for it -- see acr/docs' own producer table), so it never reaches
// newCapability and asserting a dimension for it here would be asserting a
// property of code that does not exist.
func factKindDimension(kind contextfabric.FactKind) contextfabric.HealthDimension {
	switch kind {
	// data_trust: identity/membership resolution and ingestion health are
	// what make every OTHER dimension's facts trustworthy in the first
	// place -- they answer "can this org's data be believed", not a
	// delivery signal of their own.
	case contextfabric.FactIdentity, contextfabric.FactMembership, contextfabric.FactSourceHealth:
		return contextfabric.HealthDimensionDataTrust
	// execution_completion: work-item state, actual-completion evidence,
	// raw work counts, and estimate coverage (readiness.go: "how much of
	// this team's backlog is estimated") are all about whether committed
	// work is actually landing.
	case contextfabric.FactStatus, contextfabric.FactActualCompletion, contextfabric.FactWork, contextfabric.FactReadiness, contextfabric.FactCommitment:
		return contextfabric.HealthDimensionExecutionCompletion
	// dependencies_and_blockers: named for exactly this dimension.
	case contextfabric.FactBlockers, contextfabric.FactRequiredChildren:
		return contextfabric.HealthDimensionDependenciesBlocked
	// review_and_ci_pressure: PR/review load and the CI signal itself.
	case contextfabric.FactPullRequests, contextfabric.FactReviews, contextfabric.FactContinuousIntegration:
		return contextfabric.HealthDimensionReviewCIPressure
	// reliability_and_release: deployments and incidents are the release
	// and operational-reliability signals.
	case contextfabric.FactDeployments, contextfabric.FactIncidents:
		return contextfabric.HealthDimensionReliabilityRelease
	// delivery_flow: metrics.go's daily commit/PR/cycle series and
	// flow.go's own item-flow/WIP series are this platform's two direct
	// delivery-flow producers.
	case contextfabric.FactMetrics, contextfabric.FactFlow:
		return contextfabric.HealthDimensionDeliveryFlow
	// code_ownership_risk: health.go's compounding_risk formula is
	// literally w_churn/w_complexity/w_ownership/w_review-weighted risk --
	// its own doc comment names ownership as one of the weighted inputs.
	case contextfabric.FactHealth, contextfabric.FactSecurityAlerts, contextfabric.FactFileHotspots:
		return contextfabric.HealthDimensionCodeOwnershipRisk
	// cognitive_workload_pressure: capacity forecasts (workload.go),
	// IC-level churn/cycle/WIP throughput scatter (landscape.go), and
	// fired operational-deficiency rules (deficiencies.go, whose own doc
	// comment cites a CHAOS/saturation rule) are all workload/pressure
	// signals, not delivery or risk signals in themselves.
	case contextfabric.FactWorkload, contextfabric.FactLandscape, contextfabric.FactOperationalDeficiencies:
		return contextfabric.HealthDimensionCognitiveWorkload
	// investment_balance: named for exactly this dimension.
	case contextfabric.FactInvestment:
		return contextfabric.HealthDimensionInvestmentBalance
	default:
		return ""
	}
}

// teamRollupObligationKinds are the kinds whose team subject is served as a
// rollup over the team's owned repositories (team_rollup.go).
var teamRollupObligationKinds = map[contextfabric.FactKind]bool{
	contextfabric.FactBlockers:     true,
	contextfabric.FactPullRequests: true,
	contextfabric.FactIncidents:    true,
	contextfabric.FactDeployments:  true,
}

// teamRollupExcludedObligations are the subject-level obligations a rollup of
// counts cannot establish: `state` and `readiness` describe the one thing
// itself (a pull request, an incident, a repository's release signal), and a
// count over owned repositories is neither. The rollup keeps the rest.
var teamRollupExcludedObligations = map[contextfabric.AnswerObligation]bool{
	contextfabric.ObligationState:     true,
	contextfabric.ObligationReadiness: true,
}

// factKindObligations is the declared obligation table. A team rollup kind
// owes what the same kind owes at the subject level, so its SubjectTeam entry
// is derived from the other subject kinds' entries, never hand-copied.
func factKindObligations(kind contextfabric.FactKind) map[contextfabric.SubjectKind][]contextfabric.AnswerObligation {
	declared := factKindSubjectObligations(kind)
	if !teamRollupObligationKinds[kind] || len(declared[contextfabric.SubjectTeam]) > 0 {
		return declared
	}
	derived := deriveTeamRollupObligations(declared)
	if len(derived) == 0 {
		return declared
	}
	out := make(map[contextfabric.SubjectKind][]contextfabric.AnswerObligation, len(declared)+1)
	for subjectKind, obligations := range declared {
		out[subjectKind] = obligations
	}
	out[contextfabric.SubjectTeam] = derived
	return out
}

// deriveTeamRollupObligations is the union of the obligations the other subject
// kinds declare for the same fact kind, minus the ones a rollup cannot
// establish, in subject-kind then declaration order.
func deriveTeamRollupObligations(declared map[contextfabric.SubjectKind][]contextfabric.AnswerObligation) []contextfabric.AnswerObligation {
	var derived []contextfabric.AnswerObligation
	seen := map[contextfabric.AnswerObligation]bool{}
	for _, subjectKind := range sortedSubjectKinds(declared) {
		for _, obligation := range declared[subjectKind] {
			if teamRollupExcludedObligations[obligation] || seen[obligation] {
				continue
			}
			seen[obligation] = true
			derived = append(derived, obligation)
		}
	}
	return derived
}

func sortedSubjectKinds(m map[contextfabric.SubjectKind][]contextfabric.AnswerObligation) []contextfabric.SubjectKind {
	keys := make([]contextfabric.SubjectKind, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
	return keys
}

// factKindSubjectObligations is the obligation half of the same declaration:
// which AnswerObligations each registered producer's facts can SERVE, per
// subject kind.
//
// It sits beside factKindDimension deliberately and is maintained the same
// way -- one auditable table in the package that owns the producers, with
// a registry test that fails CI when a registered kind has no entry. A
// provider cannot reach the registry without someone deciding what its
// facts establish.
//
// WHY THIS EXISTS AT ALL, stated once. The frozen design carried the
// inverse: a hand-written obligation -> FactKind seed picked from
// obligation NAMES. Executed against this registry it derived 22 empty
// requirement cells across the four acceptance questions and the composed
// cases -- most of them because `state` was seeded to `status`, which this
// package serves for work_item and nothing else. The mapping is declared
// HERE, by the package that knows what each query returns, and the seed is
// GENERATED by inverting it.
//
// WHY IT IS KEYED BY SUBJECT KIND. Measured, not chosen: a flat per-kind
// list diverged from the CHAOS-4347 composition in three cells --
// metrics claiming state for team and project, flow claiming it for
// repository. metrics.go emits a daily series for a REPOSITORY and no
// table at all for a team; flow.go is the reverse. What a producer's facts
// establish is a joint property of the producer and the subject kind, so
// the declaration is keyed the way Tables already is. The full measurement
// is in FactCapability.Obligations' own doc comment.
//
// ONLY READ OBLIGATIONS APPEAR. `ranking` and `count` are COMPUTED (a
// named server step over already-read facts or over the resolved set) and
// `evidence`/`coverage` are answer-contract obligations that read nothing;
// FactCapability.Validate rejects a producer declaring any of them. That
// rejection is round 4's N3 finding made structural: the frozen rule
// modelled `ranking` and `count` as reads needing a table shape no
// producer declares, which is why BAR Q2's ranking derived the empty set.
//
// A NIL RETURN IS A DECISION, NOT A GAP. FactMembership and
// FactSourceHealth are substrate: they make other producers' facts
// believable rather than answering an obligation themselves.
// FactSourceHealth matters most because it serves SubjectOrganization --
// declaring `state` on it would build an org-wide "how are we doing" answer
// out of ingestion health, which is the mis-answer the design's own B5 row
// DEFERS rather than ships. It stays empty on purpose, so an organization
// state requirement derives an explicit `unavailable` instead of a confident
// wrong answer. FactInvestment serves the organization too (CHAOS-8978), and
// declares allocation_breakdown for it (CHAOS-12601): its organization fact is
// the theme breakdown over every repository.
func factKindSubjectObligations(kind contextfabric.FactKind) map[contextfabric.SubjectKind][]contextfabric.AnswerObligation {
	// The composition family: these producers answer "how is this subject
	// doing" directly (state), explain it (principal_drivers) and can be
	// compared across periods (period_delta). trend_series is declared by
	// capability; the SEED GENERATOR decides for which subject kinds by
	// reading Tables, so declaring it here is a statement about the
	// producer, not about every subject kind it supports.
	compositionMember := func(extra ...contextfabric.AnswerObligation) []contextfabric.AnswerObligation {
		return append([]contextfabric.AnswerObligation{
			contextfabric.ObligationState,
			contextfabric.ObligationPrincipalDrivers,
			contextfabric.ObligationTrendSeries,
			contextfabric.ObligationPeriodDelta,
		}, extra...)
	}

	switch kind {
	// work_item state: StatusProvider reads work_items.status directly,
	// the one subject kind that HAS a discrete status column. CHAOS-4347
	// deliberately leaves work_item out of its composition because this
	// 1:1 mapping already answers it correctly.
	case contextfabric.FactStatus:
		return map[contextfabric.SubjectKind][]contextfabric.AnswerObligation{
			contextfabric.SubjectWorkItem: {contextfabric.ObligationState},
		}
	// A project's completion is the ROLL-UP of its own work items'
	// completion -- a computed, factual aggregate, never a stand-in for
	// deployment completion. It is not a composition-family member (no
	// state/principal_drivers/trend/period_delta claim): the producer
	// answers exactly one obligation for a project, the same as it does
	// for a work item, so it is declared directly rather than through
	// compositionMember.
	case contextfabric.FactActualCompletion:
		return map[contextfabric.SubjectKind][]contextfabric.AnswerObligation{
			contextfabric.SubjectWorkItem: {contextfabric.ObligationCompletion},
			contextfabric.SubjectProject:  {contextfabric.ObligationCompletion},
		}
	// WorkProvider emits a TITLE and nothing else (workitems.go: Fields is
	// {"title": ...} off readers.ReadWorkItemTitle). A title cannot
	// establish how much work landed or how much is left, so this producer
	// declares nothing.
	//
	// The obligations it used to claim are served, correctly, by its
	// siblings: ActualCompletionProvider emits {"completed"} for
	// `completion`, and Blockers/RequiredChildren carry `remaining_work`.
	// Round 2 found this: the comment that stood here said "raw work counts
	// answer both", and there are no raw work counts in this provider.
	case contextfabric.FactWork:
		return nil
	// Blockers and unmet required children ARE the remaining work in the
	// dependencies_and_blockers sense (design table 3's own row).
	case contextfabric.FactBlockers, contextfabric.FactRequiredChildren:
		return map[contextfabric.SubjectKind][]contextfabric.AnswerObligation{
			contextfabric.SubjectWorkItem: {contextfabric.ObligationRemainingWork},
		}
	case contextfabric.FactCommitment:
		return map[contextfabric.SubjectKind][]contextfabric.AnswerObligation{
			contextfabric.SubjectProject: {contextfabric.ObligationRemainingWork},
		}
	// Identity is the CHAOS-4347 REPOSITORY composition's third member:
	// for a repository, "who owns and identifies this" is part of the
	// closest thing to a current state. It is NOT a driver -- it explains
	// nothing about how the subject is doing -- and it is NOT work_item
	// state, which FactStatus already answers exactly.
	case contextfabric.FactIdentity:
		return map[contextfabric.SubjectKind][]contextfabric.AnswerObligation{
			contextfabric.SubjectRepository: {contextfabric.ObligationState},
		}
	// Substrate -- see the doc comment above.
	case contextfabric.FactMembership, contextfabric.FactSourceHealth:
		return nil
	// Pull-request state is the canonical state of the pull request itself.
	// Review and CI pressure also explain delivery, without declaring health.
	case contextfabric.FactPullRequests:
		return map[contextfabric.SubjectKind][]contextfabric.AnswerObligation{
			contextfabric.SubjectPullRequest: {contextfabric.ObligationState, contextfabric.ObligationPrincipalDrivers},
		}
	case contextfabric.FactReviews:
		return map[contextfabric.SubjectKind][]contextfabric.AnswerObligation{
			contractsv1.ContextFabricSubjectPullRequestReview: {contextfabric.ObligationPrincipalDrivers},
		}
	case contextfabric.FactContinuousIntegration:
		return map[contextfabric.SubjectKind][]contextfabric.AnswerObligation{
			contractsv1.ContextFabricSubjectCIRun: {contextfabric.ObligationPrincipalDrivers},
			contextfabric.SubjectRepository:       {contextfabric.ObligationPrincipalDrivers},
		}
	// Deployment history is a REPOSITORY's release-readiness signal.
	//
	// It is deliberately NOT declared as readiness for a `deployment`
	// subject, and the distinction is the point of keying by subject kind:
	// "is this ready to release" is a question about the thing being
	// released, not about a release that already happened. A deployment
	// subject's own facts explain what happened (a driver); they do not
	// establish its readiness, and declaring that they do would put a
	// category error into the plan where it would read as coverage.
	case contextfabric.FactDeployments:
		return map[contextfabric.SubjectKind][]contextfabric.AnswerObligation{
			contextfabric.SubjectDeployment: {contextfabric.ObligationPrincipalDrivers},
			contextfabric.SubjectRepository: {contextfabric.ObligationReadiness, contextfabric.ObligationPrincipalDrivers},
		}
	// Same reasoning, and here it leaves the producer with nothing to
	// serve `readiness` for at all: IncidentsProvider supports only the
	// `incident` subject kind, and an incident's readiness is not a
	// question. Its canonical status answers state; incidents also explain
	// reliability as drivers. The
	// `readiness` obligation on a team or project is served by the
	// readiness producer, not by this one.
	case contextfabric.FactIncidents:
		return map[contextfabric.SubjectKind][]contextfabric.AnswerObligation{
			contextfabric.SubjectIncident: {contextfabric.ObligationState, contextfabric.ObligationPrincipalDrivers},
		}
	// Stored security alert counts explain a repository's risk: a driver,
	// never a state or a score.
	case contextfabric.FactSecurityAlerts:
		return map[contextfabric.SubjectKind][]contextfabric.AnswerObligation{
			contextfabric.SubjectRepository: {contextfabric.ObligationPrincipalDrivers},
		}
	// Stored file hotspot rows explain where churn and complexity sit in a
	// repository: a driver, never a state or a score.
	case contextfabric.FactFileHotspots:
		return map[contextfabric.SubjectKind][]contextfabric.AnswerObligation{
			contextfabric.SubjectRepository: {contextfabric.ObligationPrincipalDrivers},
		}
	// Fired operational-deficiency rules explain pressure: a driver, never
	// a state.
	case contextfabric.FactOperationalDeficiencies:
		return map[contextfabric.SubjectKind][]contextfabric.AnswerObligation{
			contextfabric.SubjectTeam: {contextfabric.ObligationPrincipalDrivers},
		}
	// health.go serves all three of CHAOS-4347's rows -- it is the only
	// producer in both the repository set and the team/project set -- and
	// it is the named producer for the `health` obligation itself.
	case contextfabric.FactHealth:
		return map[contextfabric.SubjectKind][]contextfabric.AnswerObligation{
			contextfabric.SubjectRepository: compositionMember(contextfabric.ObligationHealth),
			contextfabric.SubjectTeam:       compositionMember(contextfabric.ObligationHealth),
			contextfabric.SubjectProject:    compositionMember(contextfabric.ObligationHealth),
		}
	case contextfabric.FactWorkload:
		return map[contextfabric.SubjectKind][]contextfabric.AnswerObligation{
			contextfabric.SubjectTeam:    compositionMember(),
			contextfabric.SubjectProject: compositionMember(),
		}
	// flow.go DOES read repositories: readRepositoryFlow reads
	// repo_metrics_daily's PR pickup/review-timing columns. What it does
	// not emit for a repository is a TABLE.
	//
	// Round 2 found the error in the reasoning that stood here. "No
	// repository table" is a reason to withhold the obligations that
	// REQUIRE a table -- obligationRequiredTableShape names exactly two,
	// trend_series and allocation_breakdown -- and no reason at all to
	// withhold principal_drivers or period_delta, which require none. It is
	// also a filter the SEED GENERATOR already applies from Tables, so
	// withholding here duplicated it and over-withheld.
	//
	// CHAOS-4347's repository row governs `state`, which is why `state` is
	// still not declared for a repository: that row is metrics/health/
	// identity. Drivers and period-over-period deltas are not that row.
	case contextfabric.FactFlow:
		return map[contextfabric.SubjectKind][]contextfabric.AnswerObligation{
			contextfabric.SubjectTeam:    compositionMember(),
			contextfabric.SubjectProject: compositionMember(),
			contextfabric.SubjectRepository: {
				contextfabric.ObligationPrincipalDrivers,
				contextfabric.ObligationPeriodDelta,
			},
		}
	// readiness.go measures estimate coverage -- "how much of this team's
	// backlog is estimated" -- so it serves the readiness obligation by
	// name as well as being a composition member.
	case contextfabric.FactReadiness:
		return map[contextfabric.SubjectKind][]contextfabric.AnswerObligation{
			contextfabric.SubjectTeam:    compositionMember(contextfabric.ObligationReadiness),
			contextfabric.SubjectProject: compositionMember(contextfabric.ObligationReadiness),
		}
	// investment.go emits Rows, not just a scalar, so it is the producer
	// for allocation_breakdown -- for whichever subject kinds it actually
	// declares a breakdown table, which the generator reads from Tables.
	// Declaring it for team as well as project is deliberate and is the
	// open producer question: the declaration says what investment MEANS
	// for a team, and Tables says whether it can currently emit it.
	case contextfabric.FactInvestment:
		return map[contextfabric.SubjectKind][]contextfabric.AnswerObligation{
			contextfabric.SubjectTeam:    compositionMember(contextfabric.ObligationAllocationBreakdown),
			contextfabric.SubjectProject: compositionMember(contextfabric.ObligationAllocationBreakdown),
			// CHAOS-6560: repository is the primitive of investment
			// attribution (readRepositoryThemeMix).
			contextfabric.SubjectRepository: {contextfabric.ObligationAllocationBreakdown},
			// CHAOS-12601: the organization fact carries the theme breakdown
			// over every repository once (readOrganizationThemeMix), and Tables
			// declares it. Without this row an organization allocation answer
			// read "no declaring producer, not applicable", so it was complete
			// whether its breakdown was served, withheld or empty.
			contextfabric.SubjectOrganization: {contextfabric.ObligationAllocationBreakdown},
		}
	// landscape.go's IC-level throughput scatter is a team/project state
	// reading and a driver. It is deliberately NOT the producer for
	// `count`: the frozen seed mapped count -> landscape, but a count is a
	// CARDINALITY over the resolved or discovered set -- a server step,
	// not a fact read -- which is why that seed derived nothing at a
	// repository anchor or over the organization. It emits no time series,
	// so it declares no trend.
	case contextfabric.FactLandscape:
		return map[contextfabric.SubjectKind][]contextfabric.AnswerObligation{
			contextfabric.SubjectTeam:    {contextfabric.ObligationState, contextfabric.ObligationPrincipalDrivers, contextfabric.ObligationPeriodDelta},
			contextfabric.SubjectProject: {contextfabric.ObligationState, contextfabric.ObligationPrincipalDrivers, contextfabric.ObligationPeriodDelta},
		}
	// metrics.go is the mirror image of flow.go: its daily commit/PR/cycle
	// series IS a repository state reading (CHAOS-4347's repository row
	// names it), while for a team it emits no table and the composition
	// excludes it. It stays a delivery-flow DRIVER for team and project,
	// which is a different claim from being their state.
	case contextfabric.FactMetrics:
		return map[contextfabric.SubjectKind][]contextfabric.AnswerObligation{
			contextfabric.SubjectRepository: compositionMember(),
			contextfabric.SubjectTeam: {
				contextfabric.ObligationPrincipalDrivers,
				contextfabric.ObligationTrendSeries,
				contextfabric.ObligationPeriodDelta,
			},
			contextfabric.SubjectProject: {
				contextfabric.ObligationPrincipalDrivers,
				contextfabric.ObligationTrendSeries,
				contextfabric.ObligationPeriodDelta,
			},
		}
	default:
		return nil
	}
}

// The four observation-key VALUES the five declared pairings
// (factKindObservationKey) share. Each is a hand-authored mnemonic, not the
// ops-side table's own name -- devhealthschema owns the one declared list
// of physical table names in this repository (see its own closure tests),
// and a second file naming several of those same names as literals reads
// as a rival declaration of the physical schema, which this is not: an
// ObservationKey carries no column, no DDL, and no row shape, only an
// equality-comparable label. The literal ops-side table each mnemonic
// stands for is named in ITS OWN doc comment below and in
// factKindObservationKey's, in prose, for the reviewer -- never as a
// second machine-readable copy of the name.
//
// Typed constants rather than inline string literals so the SAME
// identifier is used on both sides of every pairing -- a typo in one arm
// of a pair would otherwise silently produce an orphan key nothing else
// matches, rather than a compile error.
const (
	// observationKeyRepositoryMetricsRollup backs health@repository and
	// metrics@repository: health.go's repository-scope backing table is
	// built from the same table metrics.go's repository read is itself
	// sourced from (ops internal/jobs/metrics/daily/compoundingrisk/
	// clickhouse.go:114's repoMetricsQuery, reading FROM that table inside
	// LoadRepoMetrics).
	observationKeyRepositoryMetricsRollup contextfabric.ObservationKey = "repository_metrics_rollup"
	// observationKeyTeamRiskRollup backs health@team and
	// operational_deficiencies@team: ops
	// internal/jobs/metrics/remaining/recommendations_loader.go:531's
	// loadCompoundingRiskPersisted reads FROM health.go's own team-scope
	// backing table.
	observationKeyTeamRiskRollup contextfabric.ObservationKey = "team_risk_rollup"
	// TWO KEYS, NOT ONE, over work_item_metrics_daily -- and the reason is a
	// defect the single key it replaces actually had.
	//
	// Two DIFFERENT derived tables are built from work_item_metrics_daily, by
	// two different writers: capacity_forecasts (workload) and
	// recommendations_daily (operational_deficiencies). flow is sourced from
	// work_item_metrics_daily itself, so flow pairs with EACH of them at one
	// hop -- but workload and operational_deficiencies do NOT pair with each
	// other. Neither table is built from the other's; they share an ANCESTOR.
	// That is the shared-ancestry case the ruling's rule excludes by name, and
	// it is why landscape + operational_deficiencies is deliberately absent
	// from this table.
	//
	// One key naming all three cells made the exclusion unenforceable: a
	// single key is an equivalence class, so declaring flow~workload and
	// flow~deficiencies through the SAME key necessarily declared
	// workload~deficiencies too. Measured, before the split:
	// workload + operational_deficiencies @ team covered to 1 where the
	// truth is 2 -- a sixth pairing nobody declared, produced by transitivity
	// through a shared key name. Exactly the partition problem the
	// list-valued shape exists to avoid, reintroduced one level down in the
	// KEY VOCABULARY rather than in the field's type.
	//
	// So each one-hop relation gets its OWN key, and flow declares both.
	// A key names a RELATION, never a source table.

	// observationKeyTeamProjectCapacityFromThroughput backs flow and workload
	// at team and project: ops
	// internal/jobs/metrics/remaining/capacity_native_clickhouse.go:72's
	// loadThroughput reads FROM work_item_metrics_daily to build
	// capacity_forecasts, which is workload's own backing table.
	observationKeyTeamProjectCapacityFromThroughput contextfabric.ObservationKey = "team_project_capacity_from_throughput"
	// observationKeyTeamRecommendationsFromThroughput backs flow and
	// operational_deficiencies at team: ops
	// internal/jobs/metrics/remaining/recommendations_loader.go:142's
	// loadWIPThroughput reads FROM work_item_metrics_daily to build
	// recommendations_daily, which is operational_deficiencies' own backing
	// table. A DIFFERENT derived table from the same ancestor, so a
	// DIFFERENT observation.
	observationKeyTeamRecommendationsFromThroughput contextfabric.ObservationKey = "team_recommendations_from_throughput"
	// observationKeyTeamSustainabilityRollup backs metrics@team and
	// operational_deficiencies@team: ops
	// recommendations_loader.go:356's loadSustainabilitySignals reads FROM
	// metrics.go's own team-scope backing table (readTeamMetrics).
	observationKeyTeamSustainabilityRollup contextfabric.ObservationKey = "team_sustainability_rollup"
)

// factKindObservationKey is the third per-kind declaration table, resolved
// by newCapability the same way factKindDimension and factKindObligations
// already are. It implements the ruling's declarable definition exactly:
// two fact kinds are one observation when one provider's backing table is
// BUILT FROM the other's, at one hop -- so this table exists ONLY where
// that one-hop relation was found and verified against the ops repository
// (re-verified at ops HEAD 2035be2b, packet §A), never from "shares an
// input", which is not usable (design doc's own known-limit section: it is
// not transitive).
//
// EXACTLY FIVE PAIRINGS ARE DECLARED, deliberately:
//   - health + metrics @ repository (repo_metrics_daily)
//   - health + operational_deficiencies @ team (compounding_risk_daily)
//   - flow + workload @ team, project (work_item_metrics_daily)
//   - flow + operational_deficiencies @ team (work_item_metrics_daily)
//   - metrics + operational_deficiencies @ team (team_metrics_daily)
//
// THREE OF THE FIVE WERE STATED FLAT (no subject kind named): health+
// operational_deficiencies, flow+operational_deficiencies, and metrics+
// operational_deficiencies. Every declaration here is still keyed per
// subject kind, because the field is. The cell each flat pairing occupies
// is derived, not guessed: operational_deficiencies.go declares
// SupportedSubjectKinds = {team} ONLY (the sole subject kind its provider
// answers for at all), so the observation-key relation -- which can only
// hold where BOTH kinds in a pairing actually read a subject at that kind
// -- can only ever apply at team for any pairing involving it. flow (team,
// project, repository) and health/metrics (repository, team, project) both
// include team, so team is the intersection for all three flat pairings and
// there is no other candidate cell to choose between.
//
// operational_deficiencies@team CARRIES THREE KEYS AT ONCE, not one. Its
// backing table, recommendations_daily, is independently one-hop built from
// THREE unrelated tables -- compounding_risk_daily (health),
// work_item_metrics_daily (flow), and team_metrics_daily (metrics) -- and
// none of those three is itself built from either of the others. A single
// scalar key could express agreement with only one of the three without
// falsely implying the other two are the same observation as each other,
// which they measurably are not. See ObservationKey's own doc comment for
// why the field's value type is a list for exactly this reason.
//
// DELIBERATELY NOT A PAIR: landscape + operational_deficiencies. Both
// providers read user_metrics_daily, but recommendations_daily is not
// built from ic_landscape_rolling_30d, nor is ic_landscape_rolling_30d
// built from recommendations_daily (icfinalize/executor.go's
// computeForDay writes user_metrics_daily, then loader.go:57-63 reads FROM
// user_metrics_daily to compute the landscape rolling table -- a path that
// never touches recommendations_daily at all). That is shared ancestry
// through a common upstream table, which §1's directed one-hop rule
// excludes on purpose -- see the design doc's known-limit section for why
// "shares an input" cannot be declared safely. Root entity tables
// (work_items, git_commits, git_pull_requests) never make a pair for the
// identical reason: every daily rollup ultimately reads one of them, and
// treating that as "one observation" would collapse nearly the whole
// registry.
func factKindObservationKey(kind contextfabric.FactKind) map[contextfabric.SubjectKind][]contextfabric.ObservationKey {
	switch kind {
	case contextfabric.FactHealth:
		return map[contextfabric.SubjectKind][]contextfabric.ObservationKey{
			contextfabric.SubjectRepository: {observationKeyRepositoryMetricsRollup},
			contextfabric.SubjectTeam:       {observationKeyTeamRiskRollup},
		}
	case contextfabric.FactMetrics:
		return map[contextfabric.SubjectKind][]contextfabric.ObservationKey{
			contextfabric.SubjectRepository: {observationKeyRepositoryMetricsRollup},
			contextfabric.SubjectTeam:       {observationKeyTeamSustainabilityRollup},
		}
	case contextfabric.FactFlow:
		// flow is sourced from work_item_metrics_daily itself, so it pairs
		// with BOTH tables built from it -- capacity_forecasts (workload) and
		// recommendations_daily (operational_deficiencies). At project only
		// the capacity relation exists, because operational_deficiencies
		// serves team alone.
		return map[contextfabric.SubjectKind][]contextfabric.ObservationKey{
			contextfabric.SubjectTeam: {
				observationKeyTeamProjectCapacityFromThroughput,
				observationKeyTeamRecommendationsFromThroughput,
			},
			contextfabric.SubjectProject: {observationKeyTeamProjectCapacityFromThroughput},
		}
	case contextfabric.FactWorkload:
		// capacity_forecasts only. Workload does NOT pair with
		// operational_deficiencies: both descend from
		// work_item_metrics_daily, neither is built from the other.
		return map[contextfabric.SubjectKind][]contextfabric.ObservationKey{
			contextfabric.SubjectTeam:    {observationKeyTeamProjectCapacityFromThroughput},
			contextfabric.SubjectProject: {observationKeyTeamProjectCapacityFromThroughput},
		}
	case contextfabric.FactOperationalDeficiencies:
		return map[contextfabric.SubjectKind][]contextfabric.ObservationKey{
			contextfabric.SubjectTeam: {
				observationKeyTeamRiskRollup,
				observationKeyTeamRecommendationsFromThroughput,
				observationKeyTeamSustainabilityRollup,
			},
		}
	// Every other registered kind declares no observation-key pairing
	// today: none of the five verified pairings names it. Falling through
	// here (rather than an explicit nil arm per kind) is deliberate --
	// unlike Obligations, where a nil return is ambiguous between "no
	// provider decided" and "substrate, decided on purpose", a missing
	// observation-key pairing has exactly one meaning: nobody has found a
	// one-hop built-from relation to another registered kind's table. There
	// is no second meaning for the totality test to distinguish.
	default:
		return nil
	}
}

// capFactValueRows truncates rows to contextfabric.MaxFactValueRows and
// reports how many were dropped (CHAOS-4364). contextfabric.FactValue.Validate
// rejects a Rows table over that bound OUTRIGHT -- it does not truncate --
// so a provider building a rollup whose row count depends on live data
// (e.g. team_count * map_count) must cap it here, before constructing the
// CanonicalFact, or a large-fanout subject fails its whole fact read
// instead of returning a bounded, disclosed result. Truncation keeps the
// FIRST rows in the caller's own deterministic order (never re-sorted),
// consistent with this package's "never re-derive order from a map" rule.
//
// CHAOS-4363 independently added an identically-named helper backed by its
// own unexported maxProjectRollupBreakdownRows=64 constant, for the same
// reason (its four project-rollup providers' team_breakdown/risk_breakdown
// Rows tables). Hand-merged on rebase onto this one, the earlier-exported
// version: investment.go/workload.go/readiness.go/health.go now call this
// (capped, omitted int) form rather than duplicate the constant.
func capFactValueRows(rows []contextfabric.FactValueRow) (capped []contextfabric.FactValueRow, omitted int) {
	if len(rows) <= contextfabric.MaxFactValueRows {
		return rows, 0
	}
	return rows[:contextfabric.MaxFactValueRows], len(rows) - contextfabric.MaxFactValueRows
}

// factValueRowContentBytes converts row to the wire row type and delegates
// to contracts/v1's ClaimedFactRowContentBytes -- the ONE json.Marshal-based
// measurement in the repository, per chris's ruling (via team-lead) on
// codex terra xhigh round 2's finding: an earlier version of this function
// carried its OWN copy of the measurement (first a raw-string-length sum,
// round-1-fixed only in contracts/v1's sibling; then briefly a second
// json.Marshal call here), and "two copies is the defect class, not the
// bug" -- a second implementation can drift out of sync with the first
// again regardless of how correct it is today. This function converts
// (never re-measures) so there is structurally only one place the
// arithmetic can be wrong.
func factValueRowContentBytes(row contextfabric.FactValueRow) int {
	return contractsv1.ClaimedFactRowContentBytes(claimedFactRowFromFactValueRow(row))
}

// claimedFactRowFromFactValueRow converts devhealthfacts' domain row type to
// the wire row type contracts/v1 measures -- a value-only conversion, never
// a re-implementation of any bound/measurement logic. contextfabric.
// FactValue and ContextFabricScalarValue share the identical leaf-variant
// shape (String/Integer/Number/Boolean/Null); Rows/Table are deliberately
// NOT copied here because a row's own Fields entries are always leaves
// (contextfabric.FactValueRow's own doc comment: "A row field must never
// itself carry Rows").
func claimedFactRowFromFactValueRow(row contextfabric.FactValueRow) contractsv1.ContextFabricClaimedFactRow {
	fields := make(map[string]contractsv1.ContextFabricScalarValue, len(row.Fields))
	for key, value := range row.Fields {
		fields[key] = contractsv1.ContextFabricScalarValue{
			String: value.String, Integer: value.Integer, Number: value.Number,
			Boolean: value.Boolean, Null: value.Null,
		}
	}
	return contractsv1.ContextFabricClaimedFactRow{Fields: fields}
}

// combinedRowsExceedBytesBound reports whether legacyRows (a producer's
// existing breakdown/ranking table, already destined for a fact's Fields
// map) COMBINED with timeSeriesRows (the CHAOS-4645/4682 additive time
// series about to be attached to the SAME fact) would violate CHAOS-4785's
// joint Rows+TimeSeriesRows bound -- the identical arithmetic
// internal/contracts/v1's validateClaimedFactRowsCombined enforces at the
// write path (contractsv1.ContextFabricClaimedFactCombinedCellsMax /
// ContextFabricClaimedFactCombinedContentBytesMax), checked here BEFORE
// construction so a producer can degrade (drop the additive time series,
// disclose why via recordFactBytesBoundExceeded) instead of ever handing
// the validator a fact it must reject outright.
//
// No producer has come close in measured real data (kiac/dh_0830 org
// 70d529e0, 2026-09-02: largest observed combined fact 16,246 bytes,
// against a 262,144-byte bound) -- this is deliberate defense in depth,
// not a response to an observed failure.
func combinedRowsExceedBytesBound(legacyRows, timeSeriesRows []contextfabric.FactValueRow) bool {
	if len(legacyRows) == 0 || len(timeSeriesRows) == 0 {
		// Mirrors internal/contracts/v1's validateClaimedFactRowsCombined
		// gate: the bound applies to the COMBINATION only. A single table
		// alone -- however large -- stays governed by capFactValueRows'
		// own pre-existing per-table cap, unchanged.
		return false
	}
	cells, contentBytes := 0, 0
	for _, row := range legacyRows {
		cells += len(row.Fields)
		contentBytes += factValueRowContentBytes(row)
	}
	for _, row := range timeSeriesRows {
		cells += len(row.Fields)
		contentBytes += factValueRowContentBytes(row)
	}
	return cells > contractsv1.ContextFabricClaimedFactCombinedCellsMax ||
		contentBytes > contractsv1.ContextFabricClaimedFactCombinedContentBytesMax
}

// recordFactBytesBoundExceeded emits the CHAOS-4785 decision-basis
// telemetry line for a producer that dropped an additive time series
// rather than hand the write-path validator an over-bound dual-table fact.
// producer and kind are both closed, low-cardinality vocabulary (this
// package's own domain name -- "flow", "health", "readiness", "workload",
// "metrics" -- and the fact's contextfabric.FactKind), matching this
// repository's telemetry convention (AGENTS.md: "Structured logging uses
// log/slog"); never a subject label or row content; the request id is the one
// conditional attribute.
func recordFactBytesBoundExceeded(ctx context.Context, producer string, kind contextfabric.FactKind) {
	slog.WarnContext(ctx, "context_fabric_fact_bytes_bound_exceeded", append([]any{
		"producer", contextfabric.SanitizeLogAttr(producer),
		"kind", contextfabric.SanitizeLogAttr(string(kind)),
		"combined_cells_max", contractsv1.ContextFabricClaimedFactCombinedCellsMax,
		"combined_bytes_max", contractsv1.ContextFabricClaimedFactCombinedContentBytesMax,
	}, requestIDLogAttrs(ctx)...)...)
}

// factBytesBoundExceededReason is the CLOSED-vocabulary token a caller
// discloses on a fact whose additive time series was dropped for
// CHAOS-4785 -- the SAME token recordFactBytesBoundExceeded's telemetry
// event uses, so a log line and a served answer name the identical cause.
const factBytesBoundExceededReason = "fact_bytes_bound_exceeded"

// disclosedDualTableDrop is CHAOS-4785's disclosure contract: a producer
// dropping timeSeriesRows because it combined with legacyRows past the
// joint bound must NEVER do so silently (chris's ruling: fail-closed means
// the fact is reported as unavailable-class coverage, never silently
// dropped -- a log line alone is not disclosure). drop=true means the
// caller must (1) fold droppedRows into ITS OWN omitted-rows accounting,
// which flows to FactProviderResult.Truncated/OmittedCount -- the SAME
// existing mechanism capFactValueRows' row-cap truncation already degrades
// coverage through -- and (2) set a closed-vocabulary reason field on the
// fact using reason, so a reader can tell THIS cause apart from an
// ordinary row-cap truncation. drop=false (the bound is not exceeded, or
// either table is empty -- see combinedRowsExceedBytesBound) means the
// caller proceeds exactly as before this ticket.
//
// preCapOmitted is the count of rows a caller's OWN earlier cap (e.g.
// capFactValueRows, inside flowDailyTable/healthDailyTable/etc.) already
// removed from timeSeriesRows BEFORE it was even passed in here -- those
// rows never appear in len(timeSeriesRows), so droppedRows must add them
// back in, not just count what survived the earlier cap (codex terra
// xhigh round 1, P2, EXECUTED: an earlier version of this function took
// no preCapOmitted parameter, and both flow.go call sites forgot to add
// their own dailyOmitted in separately -- a 70-row series capped to 64
// then fully dropped here reported OmittedCount contribution 64, not the
// true 70). Folding it into THIS function's own return value, rather than
// leaving it to every call site to remember, is deliberate: a caller
// cannot construct the reason string without also supplying the count it
// belongs with.
func disclosedDualTableDrop(ctx context.Context, producer string, kind contextfabric.FactKind, legacyRows, timeSeriesRows []contextfabric.FactValueRow, preCapOmitted int) (drop bool, droppedRows int, reason string) {
	if !combinedRowsExceedBytesBound(legacyRows, timeSeriesRows) {
		return false, 0, ""
	}
	recordFactBytesBoundExceeded(ctx, producer, kind)
	return true, len(timeSeriesRows) + preCapOmitted, factBytesBoundExceededReason
}

// subjectIDShapeRejectedReason is CHAOS-5026's closed-vocabulary reason a
// provider discloses when subjectIndex/v2Index could not match one or more
// requested subjects to this provider's own row-key shape (e.g. "CHAOS"
// passed where "team:CHAOS" was required) -- the SAME token
// recordSubjectIDShapeRejected's telemetry event uses, so a log line and a
// served answer name the identical cause. A fixed literal, never
// interpolating the subject id or the count -- OmittedCount already carries
// the count, and a bare subject id must never reach a public reason string.
const subjectIDShapeRejectedReason = "subject_id_shape_rejected"

// recordSubjectIDShapeRejected emits the CHAOS-5026 decision-basis
// telemetry line for a provider that could not match one or more requested
// subjects to its row-key shape -- the same disclosure discipline this
// package's other decision branches use (see recordFactBytesBoundExceeded).
// producer and kind are both closed, low-cardinality vocabulary; rejected is
// a count, never a subject id or CanonicalID.
func recordSubjectIDShapeRejected(ctx context.Context, producer string, kind contextfabric.FactKind, rejected int) {
	slog.WarnContext(ctx, "context_fabric_subject_id_shape_rejected", append([]any{
		"producer", contextfabric.SanitizeLogAttr(producer),
		"kind", contextfabric.SanitizeLogAttr(string(kind)),
		"rejected", rejected,
	}, requestIDLogAttrs(ctx)...)...)
}

// applySubjectShapeRejection folds rejected (the count subjectIndex/v2Index
// returned for subjects whose CanonicalID did not carry this provider's
// row-key shape) into result, CHAOS-5026's fix for subjectIndex's own
// "skipped, not errored" contract: a skip must never be OBSERVATIONALLY
// silent, even though it is deliberately not an error.
//
// Routed through the exact SAME OmittedCount/Reason mechanism CHAOS-4785's
// disclosedDualTableDrop already uses for a dropped table (shared.go's
// FactProviderResult.OmittedCount doc comment: "rows the provider DROPPED
// rather than reported") -- a shape-rejected subject is precisely that: a
// row this provider will never surface for that subject, dropped before the
// query even ran. mergeFactProviderResult (fact_registry.go) turns a
// nonzero OmittedCount into contextfabric.SourceTruncated, a state already
// distinct from contextfabric.SourceNoData in the existing, published
// vocabulary -- so this needs no new wire enum value: "rejected" and
// "no_data" are ALREADY different values the instant this function is
// called, and every existing switch over SourceState (validFactSourceState,
// stateRejectsFacts, coverage rendering, sourceStatePriority) already
// handles both.
//
// Called ONCE per ReadFacts, after every subjectIndex/v2Index call within it
// has been aggregated into one rejected count, and AFTER the state/reason
// for the MATCHED subjects has already been decided: rejection is disclosed
// ADDITIVELY, never replacing an available/stale result for the subjects
// that WERE found -- the same "partial coverage is fine" contract a
// zero-row query result already gets.
//
// State is promoted to contextfabric.SourceTruncated and Truncated is set
// HERE, at the provider, rather than left for fact_registry.go's
// mergeFactProviderResult to infer solely from OmittedCount: every sibling
// provider in this package that already produces an OmittedCount (flow.go,
// health.go, landscape.go, readiness.go, ci.go, deployments.go,
// source_health.go) sets its own Truncated flag alongside it rather than
// relying on the registry alone, and a state a caller can observe by
// calling FactProvider.ReadFacts directly -- never only after it survives
// an unrelated merge step -- is what makes "rejected" and "no_data"
// verifiably different values at THIS seam, not just downstream of it.
// SourceTruncated is legal here: stateRejectsFacts (fact_registry.go) does
// not include it, so it may carry zero OR more facts, matching a provider
// that found real data for its well-shaped subjects and lost only the
// rejected ones.
func applySubjectShapeRejection(ctx context.Context, result *contextfabric.FactProviderResult, producer string, kind contextfabric.FactKind, rejected int) {
	if rejected <= 0 {
		return
	}
	recordSubjectIDShapeRejected(ctx, producer, kind, rejected)
	result.OmittedCount += rejected
	result.Truncated = true
	result.State = contextfabric.SourceTruncated
	mergeFactReadReason(result, subjectIDShapeRejectedReason)
}

// mergeFactReadReason folds an additional closed-vocabulary reason token
// into result.Reason without discarding whatever reason a prior decision
// already recorded, and without repeating a token that is already present.
// Extracted from applySubjectShapeRejection so every OmittedCount-style
// disclosure this package adds shares the ONE merge rule -- two independently
// hand-written copies is exactly how the subject-shape and (CHAOS-5893)
// project-completion disclosures could silently drift on what "already
// recorded" means.
func mergeFactReadReason(result *contextfabric.FactProviderResult, reason string) {
	switch {
	case strings.TrimSpace(result.Reason) == "":
		result.Reason = reason
	case !strings.Contains(result.Reason, reason):
		result.Reason = reason + "; " + result.Reason
	}
}

// projectCompletionHistoricalUnsupportedReason is the closed-vocabulary
// token readProjectActualCompletion's caller discloses when a project
// subject is requested on a historical/as-of axis. The roll-up's
// cancelled/unknown exclusion is a CURRENT w.status read (the same
// no-recorded-history column noHistoryUnsupportedReason already refuses
// for the Tier C providers in timebound.go) layered on an as-of
// completed_at predicate; serving that combination under a historical
// label would report today's cancellation/unknown state as though it were
// true at the requested instant. Rather than invent a second sentence for
// the same limitation, the project branch is refused wholesale on any
// non-current axis and folded into this SAME OmittedCount/Reason
// disclosure applySubjectShapeRejection uses, so a caller sees exactly one
// partial-coverage shape regardless of which reason produced it.
const projectCompletionHistoricalUnsupportedReason = "project_completion_current_status_only"

// applyProjectCompletionHistoricalRejection discloses that count project
// subjects were not read because the requested axis was not current -- see
// projectCompletionHistoricalUnsupportedReason.
func applyProjectCompletionHistoricalRejection(result *contextfabric.FactProviderResult, count int) {
	if count <= 0 {
		return
	}
	result.OmittedCount += count
	result.Truncated = true
	result.State = contextfabric.SourceTruncated
	mergeFactReadReason(result, projectCompletionHistoricalUnsupportedReason)
}

// projectCompletionPartitionInvalidReason is the closed-vocabulary token
// readProjectActualCompletion's caller discloses when a served row would
// violate its own population partition (counted_work_items +
// cancelled_count == work_item_count; completed_count and
// unknown_status_count both <= counted_work_items). Defensive: the shipped
// statement cannot produce such a row (each count is a plain countIf over
// the same GROUP BY), so this exists to fail a future edit CLOSED -- no
// fact served under a contradiction the served fields' own arithmetic
// disproves -- rather than serve a ratio outside [0, 1].
const projectCompletionPartitionInvalidReason = "project_completion_partition_invalid"

// applyProjectCompletionIntegrityRejection discloses that count rows the
// project completion query returned were withheld because they failed
// their own partition invariant -- see projectCompletionPartitionInvalidReason.
func applyProjectCompletionIntegrityRejection(result *contextfabric.FactProviderResult, count int) {
	if count <= 0 {
		return
	}
	result.OmittedCount += count
	result.Truncated = true
	result.State = contextfabric.SourceTruncated
	mergeFactReadReason(result, projectCompletionPartitionInvalidReason)
}

func stringOrNull(value string) contextfabric.FactValue {
	if value == "" {
		return contextfabric.NullFactValue()
	}
	return contextfabric.StringFactValue(value)
}

// teamScopedProjectReason explains a zero-row project read on a source that
// has no project dimension of its own (CHAOS-4521b).
//
// compounding_risk_daily (scope='repo'/'team') and ic_landscape_rolling_30d (repo_id/identity_id/
// team_id) carry no project column, so a project reaches them ONLY through
// team ownership. When that ownership resolves nothing the read is empty --
// and PR-A's generic "the source was reached and held no rows" is true but
// unhelpful, because it reads as "this project has no health", when what
// happened is that the question could not be routed to the project at all.
//
// It deliberately stops at the ROUTING and claims nothing about the
// outcome (codex P2). An earlier wording ended "...which resolved no owning
// team", which the read cannot know: SourceNoData is equally consistent
// with ownership resolving teams whose metric rows were simply absent.
// Asserting the stronger of two indistinguishable causes is the same
// failure class as CHAOS-4521 itself -- a coverage field claiming more than
// the read observed.
//
// A fixed literal, never interpolating a subject or a count.
const teamScopedProjectReason = "devhealthfacts: this source is team-scoped and carries no project dimension; a project reaches it only through team ownership"

// explainTeamScopedProjectAbsence narrows an empty read's reason when every
// requested subject was a project and the capability could only have
// answered through the ownership hop.
//
// Deliberately conditioned on ALL subjects being projects: a mixed read
// whose repository half legitimately held no rows must not be relabelled
// with an ownership explanation that does not apply to it.
func explainTeamScopedProjectAbsence(bound factTimeBound, state contextfabric.SourceState, reason string, subjects []contextfabric.SubjectRef) string {
	if state != contextfabric.SourceNoData || len(subjects) == 0 {
		return reason
	}
	// A HISTORICAL empty read already has a more specific reason than this
	// one: outOfRetentionReason says the window may predate the retained
	// corpus, which is a statement about TIME, not routing (codex P2).
	// Overwriting it would erase the distinction §19.8.3 exists to draw and
	// replace a true reason with a less true one. A current-axis window is not
	// a historical read, but a stated window's empty read is a statement about
	// time too.
	if bound.active && (!bound.currentAxis || bound.statedWindow) {
		return reason
	}
	for _, subject := range subjects {
		if subject.Kind != contextfabric.SubjectProject {
			return reason
		}
	}
	return teamScopedProjectReason
}

// teamIDOrNull renders a project rollup row's team id, or NULL when the
// source row carried no team at all (CHAOS-4521b).
//
// The distinction matters downstream: a null team_id reads as "this
// measurement is not attributed to a team", while "" reads as a team whose
// id is the empty string -- a team that does not exist. The same row is
// also excluded from team_count and mints no team evidence ref, so the
// three surfaces agree.
func teamIDOrNull(hasTeam uint8, teamID string) contextfabric.FactValue {
	if hasTeam == 0 {
		return contextfabric.NullFactValue()
	}
	return contextfabric.StringFactValue(teamID)
}

// factBudget owns BOTH the shared output bound and the truncation verdict for
// a provider that reads from more than one branch (CHAOS-5438 round r2, P1).
//
// WHY ONE OWNER. IdentityProvider and MembershipProvider each append into ONE
// facts slice across a repository branch and a work-item branch. Before this,
// the output guard was written against that shared slice while truncation was
// computed PER BRANCH from each branch's own 201-row probe. The two disagreed
// exactly where it mattered: 150 repository rows + 150 work-item rows meant
// neither branch reached its own probe limit, so both honestly reported "not
// truncated" while the shared cap silently dropped 100 facts -- a served
// answer claiming a completeness it did not have.
//
// That is the SAME shared-observable defect as this ticket's earlier one, a
// level down: that was a shared truncation FLAG, this was a shared output
// BUDGET. A fix that merely re-split the cap would leave the two computations
// separate and invite a third instance, so the budget and the verdict now have
// a single owner and cannot drift apart.
//
// THE VERDICT (team-lead ruling): Truncated means "at least one authorized
// candidate fact was not served", regardless of which branch it came from --
// which is what the fact-scope ruling's own bundle-level accounting already
// says. So it is true when EITHER a branch probe overflowed its limit+1 read
// OR the shared guard refused at least one fact. The cap stays 200 SHARED;
// single-branch capacity is unchanged.
type factBudget struct {
	limit    int
	admitted int
	dropped  int
	overflow bool
}

// newFactBudget returns a budget bounded at maxFactRowsPerQuery.
func newFactBudget() *factBudget {
	return &factBudget{limit: maxFactRowsPerQuery}
}

// admit reports whether one more fact fits, and COUNTS the refusal when it
// does not. Counting is the whole point: a silently refused fact is exactly
// the shortfall the truncation flag exists to disclose.
func (b *factBudget) admit() bool {
	if b.admitted >= b.limit {
		b.dropped++
		return false
	}
	b.admitted++
	return true
}

// observe records one branch's probe outcome. rowsRead is what the statement
// actually returned under its limit+1 probe, so strictly more than
// maxFactRowsPerQuery means the overflow row was present and rows were left
// behind in the DATABASE -- a different shortfall from one this budget caused,
// and both are truncation.
func (b *factBudget) observe(rowsRead int) {
	if rowsRead > maxFactRowsPerQuery {
		b.overflow = true
	}
}

// truncated is the ONE verdict, over both causes.
func (b *factBudget) truncated() bool {
	return b.overflow || b.dropped > 0
}
