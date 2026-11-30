package v1

import (
	"fmt"
	"strings"
	"unicode"
)

// This file is CHAOS-4690's structured-coverage wire surface: one
// ContextFabricCoverageDetail per coverage observation that composes a
// reason string today, carried BESIDE the legacy composed strings during
// the expand phase (CHAOS-4656 optional-first). The composed
// degraded_reasons[] entries are a DERIVATION of the degrading details
// (internal/contextfabric's coverage normalizer), so the two cannot drift
// while both ship.
//
// Design of record: .remember/context-fabric/drafts/chaos-4690-design-2026-08-31.md
// (settled, sol-xhigh r4 NO STRUCTURAL OBJECTIONS; the residual model-
// phrasing latitude on Phrasing was RULED by chris 2026-08-31 14:59 PDT,
// option A).

// ContextFabricCoverageDetailCode is the closed cause vocabulary for one
// coverage detail. ONE detail per coverage observation, always — matching
// the ONE legacy reason string the observation carries. For a multi-cause
// observation the code names the MOST SPECIFIC cause, in fixed precedence
//
//	fact_scope_unexpanded > fact_read_failed > fact_provider_reported > fact_narrowed
//
// and the remaining causes ride as fields on the same detail (Narrowed +
// SkippedKinds are allowed on all four fact read codes and REQUIRED on
// fact_narrowed, which is used only when narrowing is the SOLE cause).
type ContextFabricCoverageDetailCode string

const (
	// ContextFabricCoverageDetailFactUnconfigured: no provider is
	// registered for a planned fact kind (fact_registry.go's
	// "canonical fact capability is not configured" branch) -- a RUNTIME
	// registry gap, discovered while reading. It does NOT name a
	// requirement the plan already knew it could never serve; those two
	// planning-time reasons have their own codes immediately below.
	ContextFabricCoverageDetailFactUnconfigured ContextFabricCoverageDetailCode = "fact_unconfigured"
	// ContextFabricCoverageDetailFactNoDeclaringProducer: at PLANNING time,
	// capabilities reach the requirement's subject kind, but none declares
	// the obligation for it -- a DECLARATION change could serve the cell
	// (mirrors the domain's RequirementReasonNoDeclaringProducer).
	ContextFabricCoverageDetailFactNoDeclaringProducer ContextFabricCoverageDetailCode = "fact_no_declaring_producer"
	// ContextFabricCoverageDetailFactTableShapeUndeclared: at PLANNING
	// time, a capability declares the obligation for the subject kind, but
	// not the table shape the obligation demands -- a QUERY change could
	// serve the cell (mirrors the domain's RequirementReasonTableShapeUndeclared).
	// A reader who sees this code apart from FactNoDeclaringProducer knows
	// which of the two remedies applies; folding them into one code was
	// the gap this pair closes.
	ContextFabricCoverageDetailFactTableShapeUndeclared ContextFabricCoverageDetailCode = "fact_table_shape_undeclared"
	// ContextFabricCoverageDetailFactScopeUnexpanded: a CHAOS-4099 scope
	// gap — the requirement's facts were not directly reachable and scope
	// expansion did not reach them (fact_planner.go's unexpandedReason).
	ContextFabricCoverageDetailFactScopeUnexpanded ContextFabricCoverageDetailCode = "fact_scope_unexpanded"
	// ContextFabricCoverageDetailFactReadFailed: the provider read errored
	// and was classified (fact_registry.go's classifyFactReadError branch).
	ContextFabricCoverageDetailFactReadFailed ContextFabricCoverageDetailCode = "fact_read_failed"
	// ContextFabricCoverageDetailFactProviderReported: the provider itself
	// reported a non-available state with its own reason (stale, truncated,
	// no_data, not_applicable, ...). Degrading exactly when the string path
	// degrades (factStateDegrades) — a SourceNoData reason is a real detail
	// and is NON-degrading.
	ContextFabricCoverageDetailFactProviderReported ContextFabricCoverageDetailCode = "fact_provider_reported"
	// ContextFabricCoverageDetailFactPruned: the planner proved no resolved
	// subject kind fits this capability and never ran it (prunedReason).
	// Never degrading.
	ContextFabricCoverageDetailFactPruned ContextFabricCoverageDetailCode = "fact_pruned"
	// ContextFabricCoverageDetailFactNarrowed: the planner skipped
	// unsupported-kind subjects and the read itself then had nothing
	// further to say (the standalone narrowedReason shape). Sole-cause code
	// by the precedence rule above.
	ContextFabricCoverageDetailFactNarrowed ContextFabricCoverageDetailCode = "fact_narrowed"

	// The four graph-reader degradations (falkorgraph/reader.go) plus its
	// one non-degrading disclosure.
	ContextFabricCoverageDetailGraphEndpointLookupFailed         ContextFabricCoverageDetailCode = "graph_endpoint_lookup_failed"
	ContextFabricCoverageDetailGraphExactNameCandidatesTruncated ContextFabricCoverageDetailCode = "graph_exact_name_candidates_truncated"
	ContextFabricCoverageDetailGraphCohortDeniedByAuthorization  ContextFabricCoverageDetailCode = "graph_cohort_denied_by_authorization"
	ContextFabricCoverageDetailGraphUnknownRelationshipType      ContextFabricCoverageDetailCode = "graph_unknown_relationship_type"
	// ContextFabricCoverageDetailGraphValidityUnbounded: elements admitted
	// at a requested historical time carrying no validity window (the
	// context-fabric:graph-validity-windows source row). Never degrading.
	ContextFabricCoverageDetailGraphValidityUnbounded ContextFabricCoverageDetailCode = "graph_validity_unbounded"
	// ContextFabricCoverageDetailGraphAnswerPullRequestsOnExplicitTextLinks and
	// ContextFabricCoverageDetailGraphAnswerPullRequestsOnHeuristicLinks
	// (CHAOS-12308) name the tier a lower-tier project membership stands on,
	// one code per tier: a consumer names the tier and never presents a lower
	// tier as native. Count is the distinct pull requests IN THE ANSWER: the
	// cohort members and edge endpoints of the general graph read that a
	// requested project narrowing admitted on that tier. It is not the walk
	// line's walk_crossed_pull_requests_*, which counts the pull requests a
	// walk crossed on its way to issues, whether or not they reach the answer.
	// Never degrading: read_population_unverified degrades such an answer, and
	// keeps its own rule (no count) and its reuse comparison.
	ContextFabricCoverageDetailGraphAnswerPullRequestsOnExplicitTextLinks ContextFabricCoverageDetailCode = "graph_answer_pull_requests_on_explicit_text_links"
	ContextFabricCoverageDetailGraphAnswerPullRequestsOnHeuristicLinks    ContextFabricCoverageDetailCode = "graph_answer_pull_requests_on_heuristic_links"

	// ContextFabricCoverageDetailReuseAuxiliaryRefsStripped: this answer
	// was served from the stored-result reuse path, and the authorization
	// recheck could not prove every evidence reference the stored payload
	// carried is still visible to this caller. The unprovable ones were
	// REMOVED before the answer was served, together with any item they
	// left without evidence; Count is the total number of removals.
	//
	// Always degrading. It is not a fact-read or graph-read limitation --
	// it is this answer being narrower than the one originally stored, and
	// a caller who is not told that would reasonably read the reused answer
	// as the whole of what was found. The alternative to disclosing it is
	// refusing the reuse outright, which is what a missing TOP-LEVEL
	// citation still does: a narrowed answer is useful, an answer whose own
	// cited evidence vanished is a different answer.
	ContextFabricCoverageDetailReuseAuxiliaryRefsStripped ContextFabricCoverageDetailCode = "reuse_auxiliary_refs_stripped"
	// ContextFabricCoverageDetailAnswerTerminatedBeforeAttempt: the turn
	// ENDED before this requirement was attempted at all.
	//
	// Every other code in this vocabulary describes something that happened
	// TO a read -- a fact was unconfigured, a read failed, a set was pruned
	// or narrowed. This one exists because no read happened: a terminal veto
	// stopped the turn while the plan already described the requirement, so
	// the requirement is neither served nor unservable. It was simply never
	// reached.
	//
	// Without it that state had NO truthful expression. The outcome token for
	// it, `not_attempted`, is not lossless, so a row carrying it must name a
	// cause -- and the nearest existing code, `fact_pruned`, would assert
	// that a fact was pruned when nothing was read. Borrowing it would have
	// replaced a false `satisfied` with a false `fact_pruned`, which is not a
	// repair.
	ContextFabricCoverageDetailAnswerTerminatedBeforeAttempt ContextFabricCoverageDetailCode = "answer_terminated_before_attempt"
	// ContextFabricCoverageDetailPopulationTruncated: a value was computed
	// over a member set that is NOT the whole population. The set the answer
	// resolved is a subset of the set the question named, and the answer
	// knows it because the cohort said so -- `complete` / `truncated`.
	//
	// It names the POPULATION a computation was taken over, where every
	// other code in this vocabulary names something that happened to a READ
	// or to the served document. That is why it exists rather than
	// borrowing a neighbour. `fact_provider_reported` with a truncated
	// source state is about a fact read, and no fact was read here;
	// `graph_exact_name_candidates_truncated` is about the candidate list a
	// resolver saw, not the members a cohort holds. Either borrowing would
	// replace a false `satisfied` with a true-sounding statement about a
	// mechanism that did not run, which is not a repair.
	//
	// It is also the only code that makes `narrowed` legal with
	// `served == declared`, and the reason is arithmetic rather than
	// convenience: the count over the resolved set is EXACT, so those two
	// numbers are equal and truthful, and what is unknown is how much
	// larger the population is -- a quantity nothing measured. Inventing a
	// bigger `declared` to make the row look like a reduction would publish
	// a fabricated population size, which is a worse answer than the one
	// this code replaces. See coverageDetailCodeQualifiesPopulation, which
	// is what the row validator consults.
	ContextFabricCoverageDetailPopulationTruncated ContextFabricCoverageDetailCode = "population_truncated"
	// ContextFabricCoverageDetailReadPopulationUnverified: a READ
	// requirement whose completion scope is distributive -- `each_operand`,
	// `each_member`, `each_group` -- over a population NOTHING CAN ENUMERATE.
	//
	// It names an ABSENCE OF KNOWLEDGE ABOUT THE POPULATION, which no other
	// member of this vocabulary can say. Every neighbour describes what
	// happened to a READ; this describes not knowing who the read was owed
	// to. The near misses, each of which would have been a plausible lie:
	//
	//   * `population_truncated` says a population WAS enumerated and is
	//     known to be a floor. Here nothing enumerated it, so there is no
	//     floor to report -- and it must never license equal counts, which
	//     is exactly what that code's own qualification does.
	//   * `requirement_read_not_planned` says the turn planned no fact that
	//     could serve the cell. Kinds may well have been planned and read;
	//     what is unknown is FOR WHOM.
	//   * `fact_pruned` asserts a DIFFERENT FACT: that the planner proved a
	//     source could not contribute. Nothing here was proved about a
	//     source -- the gap is that the POPULATION could not be identified,
	//     which is upstream of any source question. That mismatch of
	//     assertion is the real objection; its non-degrading declaration
	//     (this arm IS degrading) is a second, weaker one.
	//   * `fact_provider_reported` says a provider ran and reported a
	//     state. The providers may have run perfectly; the gap is upstream
	//     of them.
	//
	// REACHED BY: a scoped operand (its members are many subjects nothing
	// enumerates), a cohort that never resolved, a grouped answer with no
	// groups, and a binding so ambiguous that more subjects committed than
	// the frame named. NOT reached by an empty named-slot operand set, which
	// is enumerated at zero and takes the ordinary partially-read row -- the
	// frame said who the operands are, and "none of them resolved" is a
	// count, not an absence of knowledge.
	//
	// It deliberately does NOT join coverageDetailCodeQualifiesPopulation:
	// nothing was measured over any population, so it must never license the
	// equal-counts census exception.
	ContextFabricCoverageDetailReadPopulationUnverified ContextFabricCoverageDetailCode = "read_population_unverified"
	// ContextFabricCoverageDetailRequirementReadNotPlanned: a READ
	// requirement the plan published was never read at all -- not read and
	// failed, not read and empty, but NEVER ATTEMPTED, because the turn
	// planned no fact of any kind that could serve it.
	//
	// It names the ABSENCE OF AN ATTEMPT, and every other member of this
	// vocabulary names something that happened to an attempt. That is why it
	// exists rather than borrowing a neighbour, and the near misses are worth
	// naming because each would have been a plausible lie:
	//
	//   * `fact_provider_reported` says a provider ran and reported a state.
	//     No provider ran.
	//   * `fact_unconfigured` says the deployment declares no producer. One
	//     may well be declared; it simply was not planned for this question.
	//   * `fact_pruned` says the planner proved a source could not
	//     contribute. Nothing was proved; the requirement was not considered.
	//   * `answer_terminated_before_attempt` is the closest and still wrong:
	//     it says the TURN ENDED before the read could happen, which has a
	//     different remedy. Here the turn ran to completion and simply never
	//     planned this cell.
	//
	// Borrowing any of them would have replaced a false `satisfied` with a
	// true-sounding statement about a mechanism that never ran, which is not
	// a repair -- the same reasoning `population_truncated` above records for
	// its own case.
	ContextFabricCoverageDetailRequirementReadNotPlanned ContextFabricCoverageDetailCode = "requirement_read_not_planned"
	// ContextFabricCoverageDetailFactReadOriginState: ONE read's own state for
	// one fact kind, named by the population that read was rooted on.
	//
	// A grouped answer reads each fact kind twice -- once for the cohort's
	// members and once for its groups -- and both reads report under the same
	// `canonical_fact:<kind>` source. The coverage fold keeps the WORSE of the
	// two states per source, so a served document could say a kind was
	// `unavailable` without saying whether the members' evidence or the
	// groups' was the gap, and a reader who needs to know which population
	// the answer is weak on had nothing to read it from.
	//
	// It is a DISCLOSURE, never a degradation: the folded source state and
	// its own detail already carry the degradation, and a second degrading
	// row for the same gap would count it twice. OriginKind is the root kind
	// of the read (the member kind or the group kind), never a scope-expansion
	// origin, which is why it rides alone rather than with the scope quartet.
	ContextFabricCoverageDetailFactReadOriginState ContextFabricCoverageDetailCode = "fact_read_origin_state"

	// ContextFabricCoverageDetailKindCensusTruncated: a term-free CENSUS of
	// one subject kind's whole population -- the exhaustive kind-scoped
	// fetch a discovered cohort's declared member kind runs when no name
	// narrowed the search (falkorgraph's kind-scoped census, CHAOS-5654) --
	// was cut at its own row bound before it finished enumerating that
	// kind. Any count this turn derives from the kind is therefore a FLOOR,
	// not a total.
	//
	// It differs from `population_truncated` in WHAT was cut. That code
	// names a MEMBER SET already assembled and known to be a subset of a
	// larger, unmeasured population -- the cohort itself says so via
	// Cohort.Complete/Truncated, and it is minted on a REQUIREMENT outcome
	// row (RequirementOutcomeRow.CauseCoverage), never on Coverage.Details,
	// silent about which kind or how many were declared versus served. This
	// code names the CENSUS QUERY itself: the fetch that would have
	// enumerated the kind ran, hit its own row limit, and stopped. It
	// carries the kind and the two numbers that name which floor and how
	// much of it made the served answer -- Kind, Declared (the census
	// figure as observed) and Served (the members of that kind the answer
	// actually carries) -- fields no other code in this vocabulary uses.
	//
	// Present BESIDE Cohort.Truncated, never instead of it: Cohort.Truncated
	// stays the coarse boolean every discovered cohort already carries;
	// this is the additive detail that names which kind's census was the
	// cause, and by how much. It is emitted on every terminal the census
	// reaches, including a clarification turn that offers this kind as an
	// option -- the census can be cut before a cohort is ever assembled (an
	// empty or denied cohort still ran the census that would have populated
	// it), so gating the disclosure on a served Cohort would drop it on
	// exactly the turns a caller most needs to see the floor.
	ContextFabricCoverageDetailKindCensusTruncated ContextFabricCoverageDetailCode = "kind_census_truncated"

	// ContextFabricCoverageDetailGraphProjectDeploymentsUnlinked: a question
	// asked for the deployments of a named PROJECT and none of the project's
	// issues links a pull request in the graph, so no repository -- and no
	// deployment -- is reachable from it. Count is the number of the
	// project's issues the read examined (zero when the project has none).
	//
	// It names a gap in the LINK, not an empty result: the project's
	// deployments are unknown, which is not the same as none. The graph
	// cannot say WHY the link is absent -- the project may simply have no
	// linked pull request, or its provider may write no native link from a
	// pull request or merge request to an issue (a GitLab merge request
	// today) -- so the code carries no cause qualifier it could only guess.
	// `graph_cohort_denied_by_authorization` is the nearest neighbour and
	// would be a lie here: nothing was denied, nothing was found.
	ContextFabricCoverageDetailGraphProjectDeploymentsUnlinked ContextFabricCoverageDetailCode = "graph_project_deployments_unlinked"

	// ContextFabricCoverageDetailWorkItemRepositoryUnlinked: a question asked
	// for the work items of a named REPOSITORY, the repository has pull
	// requests, and none of them links an issue, so no work item is
	// reachable from it. Count is the number of the repository's pull
	// requests the read examined.
	//
	// It names a gap in the LINK, not an empty result: the repository's
	// work items are unknown, which is not the same as none (the link source
	// may write no link from this repository's pull requests to an issue).
	// `graph_cohort_denied_by_authorization` would be a lie here: nothing
	// was denied, nothing was found.
	ContextFabricCoverageDetailWorkItemRepositoryUnlinked ContextFabricCoverageDetailCode = "work_item_repository_unlinked"

	// ContextFabricCoverageDetailGraphWalkCutBeforeMember: the walk that
	// reads a named anchor's members of one subject kind (Kind) was cut by
	// the server's read limits before it reached a single member, so the
	// answer lists none and members may exist past the cut. Nothing was
	// counted: the code carries Kind alone, never Declared or Served.
	//
	// It is not `kind_census_truncated`, which says a census listed at least
	// Declared members and Served of them made the answer. A walk that listed
	// nothing has no such count, and "at least 0 found" reads as a finished
	// census with an empty result. It is not an empty result either: the
	// members are unknown, not none.
	ContextFabricCoverageDetailGraphWalkCutBeforeMember ContextFabricCoverageDetailCode = "graph_walk_cut_before_member"

	// ContextFabricCoverageDetailComputedPopulationAbsent: a COMPUTED
	// requirement (a ranking or a count the server runs over a member set)
	// could not run because no member set was produced for it, so the answer
	// carries no ordering or count for that requirement.
	//
	// It names the missing INPUT of a server-side step. No source was
	// proved unable to contribute, so it is not `fact_pruned`, which says
	// the planner proved no resolved subject kind fits a capability and
	// never ran it. It is not `read_population_unverified`, which belongs to
	// a READ requirement owed to a distributive scope; a computed step reads
	// nothing of its own. Nothing was counted, so it carries no numbers.
	ContextFabricCoverageDetailComputedPopulationAbsent ContextFabricCoverageDetailCode = "computed_population_absent"
	// ContextFabricCoverageDetailRequirementNotEvaluable: the evaluator
	// declined to evaluate a READ requirement because its own input fell
	// outside a closed vocabulary -- a completion quantifier it does not
	// recognise, or a coverage code nobody declared. The requirement was
	// planned and, in either case, its source may have been read; what is missing is an
	// account of it that can be stated without inventing a standard or a
	// cause.
	//
	// It is not `requirement_read_not_planned` (the turn DID plan it), not
	// `fact_provider_reported` (the provider's reason is exactly the thing
	// that cannot be repeated on the wire) and not `fact_pruned` (nothing was
	// proved about a source). A row naming this code says only that the
	// requirement was considered and not evaluated.
	ContextFabricCoverageDetailRequirementNotEvaluable ContextFabricCoverageDetailCode = "requirement_not_evaluable"

	// ContextFabricCoverageDetailGraphNoMemberFound: the question asked for the
	// members of one subject kind (Kind) under a named anchor, the anchor
	// resolved, and the search found no member of that kind. Nothing was
	// counted: the code carries Kind alone.
	//
	// It is not `graph_walk_cut_before_member`, which says the read was cut
	// before it could look. It is not a healthy answer either: the search
	// found none, which is not a proof that none exist, so the row degrades
	// and the answer says so rather than reading as complete.
	ContextFabricCoverageDetailGraphNoMemberFound ContextFabricCoverageDetailCode = "graph_no_member_found"

	// ContextFabricCoverageDetailGraphHopWalkTruncated: the neighbourhood the
	// answer's relationship paths serve is part of what the read reached. One
	// of two causes. A read that is not a cohort read walked out from a
	// committed subject and spent its edge budget with candidates left. Or a
	// read of one node's edges stopped at its limit, on a read of either kind,
	// in a hop walk or in the text arm. Nothing was counted: the candidates
	// past the budget or the limit were not read.
	//
	// A cohort read carries it only for that second cause, and only when its
	// population floor does not show the cut: beside a team anchor, whose tree
	// walk is the member set, or under a census that covers the pool. Its
	// population can then be whole with path edges missing (CHAOS-12451, lead
	// ruling). Every other loss of a cohort read is its cohort's Truncated and
	// its population floor. It is not `graph_walk_cut_before_member`, which
	// says a member read found nothing before its cut; here the read served
	// what it reached.
	ContextFabricCoverageDetailGraphHopWalkTruncated ContextFabricCoverageDetailCode = "graph_hop_walk_truncated"

	// ContextFabricCoverageDetailGraphTeamNarrowingUndecidedPaths: under a
	// requested team narrowing, on a read that is not a cohort read, a path
	// edge was dropped because the ownership that decides an endpoint was
	// absent, not current, or cut. Count is the distinct endpoints whose
	// missing ownership removed an edge.
	//
	// A drop of an endpoint decided out of the narrowing is correct scope and
	// files nothing, and an edge with one such end counts no end: that end
	// alone removes it. An absent ownership row is missing data, not "not
	// owned". A cohort read never carries it: its loss is its population
	// floor.
	ContextFabricCoverageDetailGraphTeamNarrowingUndecidedPaths ContextFabricCoverageDetailCode = "graph_team_narrowing_undecided_paths"

	// ContextFabricCoverageDetailSynthesisInputBounded: the facts read of one
	// fact kind were reduced to fit the model input bound, so answer
	// synthesis was given Served of the Declared facts read of that kind.
	// One detail per fact kind read; a kind that lost nothing carries
	// Served == Declared. It is a DISCLOSURE, never a degradation: the answer
	// is already partial and carries the bounded-input limitation, and a
	// second degrading row would count the one cut twice.
	ContextFabricCoverageDetailSynthesisInputBounded ContextFabricCoverageDetailCode = "synthesis_input_bounded"

	// ContextFabricCoverageDetailSynthesisModelFailed: the model call that
	// writes the answer failed after the facts were read, and the answer is
	// served without model prose. FailureClass names the failure and
	// RetryHint says whether asking again may succeed. A disclosure, never a
	// second degradation: the answer's status already says degraded.
	ContextFabricCoverageDetailSynthesisModelFailed ContextFabricCoverageDetailCode = "synthesis_model_failed"

	// ContextFabricCoverageDetailSynthesisNotRun: no model call failed. The
	// first written answer was over the response budget and a second
	// synthesis could not run (the time budget was spent, or the cohort could
	// not be narrowed), so the facts are served without model prose.
	// FailureClass names which, RetryHint says whether asking again may
	// succeed. A disclosure, never a second degradation.
	ContextFabricCoverageDetailSynthesisNotRun ContextFabricCoverageDetailCode = "synthesis_not_run"
	// ContextFabricCoverageDetailFactScoreWithheld: a fact kind read for the
	// answer has declared score fields, and the answer did not serve them
	// because it serves no drivers table beside them (decision K7: never a
	// bare score). One detail per fact kind. A disclosure, never a degradation.
	ContextFabricCoverageDetailFactScoreWithheld ContextFabricCoverageDetailCode = "fact_score_withheld"
	// ContextFabricCoverageDetailProjectScopeWithheld: a project-only caller
	// (CHAOS-12330) was refused this: nothing was read and nothing is
	// implied about what exists. It always degrades and its state is always
	// unauthorized, so a refusal never reads as an empty read, as zero or as
	// a complete answer. Exactly one of FactKind and Kind says what was
	// refused, and that pair fixes the reason: the Label is composed from it
	// (ContextFabricProjectScopeWithheldFactLabel) and no token or model text
	// carries it. A Kind detail states the grant class, never that a subject
	// of that kind exists.
	ContextFabricCoverageDetailProjectScopeWithheld ContextFabricCoverageDetailCode = "project_scope_withheld"
)

// contextFabricCoverageDetailCodes is the closed vocabulary in published
// order — same unexported-array discipline as contextFabricFactKinds.
var contextFabricCoverageDetailCodes = [...]ContextFabricCoverageDetailCode{
	ContextFabricCoverageDetailFactUnconfigured,
	ContextFabricCoverageDetailFactNoDeclaringProducer,
	ContextFabricCoverageDetailFactTableShapeUndeclared,
	ContextFabricCoverageDetailFactScopeUnexpanded,
	ContextFabricCoverageDetailFactReadFailed,
	ContextFabricCoverageDetailFactProviderReported,
	ContextFabricCoverageDetailFactPruned,
	ContextFabricCoverageDetailFactNarrowed,
	ContextFabricCoverageDetailGraphEndpointLookupFailed,
	ContextFabricCoverageDetailGraphExactNameCandidatesTruncated,
	ContextFabricCoverageDetailGraphCohortDeniedByAuthorization,
	ContextFabricCoverageDetailGraphUnknownRelationshipType,
	ContextFabricCoverageDetailGraphValidityUnbounded,
	ContextFabricCoverageDetailGraphAnswerPullRequestsOnExplicitTextLinks,
	ContextFabricCoverageDetailGraphAnswerPullRequestsOnHeuristicLinks,
	ContextFabricCoverageDetailReuseAuxiliaryRefsStripped,
	ContextFabricCoverageDetailAnswerTerminatedBeforeAttempt,
	ContextFabricCoverageDetailPopulationTruncated,
	ContextFabricCoverageDetailReadPopulationUnverified,
	ContextFabricCoverageDetailRequirementReadNotPlanned,
	ContextFabricCoverageDetailFactReadOriginState,
	ContextFabricCoverageDetailKindCensusTruncated,
	ContextFabricCoverageDetailGraphProjectDeploymentsUnlinked,
	ContextFabricCoverageDetailWorkItemRepositoryUnlinked,
	ContextFabricCoverageDetailGraphWalkCutBeforeMember,
	ContextFabricCoverageDetailComputedPopulationAbsent,
	ContextFabricCoverageDetailRequirementNotEvaluable,
	ContextFabricCoverageDetailGraphNoMemberFound,
	ContextFabricCoverageDetailGraphHopWalkTruncated,
	ContextFabricCoverageDetailGraphTeamNarrowingUndecidedPaths,
	ContextFabricCoverageDetailSynthesisInputBounded,
	ContextFabricCoverageDetailSynthesisModelFailed,
	ContextFabricCoverageDetailSynthesisNotRun,
	ContextFabricCoverageDetailFactScoreWithheld,
	ContextFabricCoverageDetailProjectScopeWithheld,
}

// ContextFabricCoverageDetailCodeCount is the vocabulary size as a
// compile-time constant.
const ContextFabricCoverageDetailCodeCount = len(contextFabricCoverageDetailCodes)

// ContextFabricCoverageDetailCodeVocabulary returns the closed code
// vocabulary in published order (array return = caller gets a copy).
func ContextFabricCoverageDetailCodeVocabulary() [ContextFabricCoverageDetailCodeCount]ContextFabricCoverageDetailCode {
	return contextFabricCoverageDetailCodes
}

func validCoverageDetailCode(code ContextFabricCoverageDetailCode) bool {
	for _, candidate := range contextFabricCoverageDetailCodes {
		if candidate == code {
			return true
		}
	}
	return false
}

// The three fact-scope vocabularies, mirrored onto the wire from
// internal/contextfabric's own closed declarations (FactScopeExpansionOutcome
// / FactScopePolicy / FactScopeBasis). internal/contextfabric carries a
// parity test asserting the two sets are EQUAL in both directions, so a new
// domain member cannot ship without its wire mirror (and its display label,
// context_fabric_display_labels.go).
var contextFabricFactScopeOutcomes = [...]string{
	"not_needed", "policy_unavailable", "attempted_empty",
	"target_kind_mismatch", "expanded", "expanded_partial", "failed",
	"matched_unauthorized",
}

var contextFabricFactScopePolicies = [...]string{
	"none",
	"project_work_item_repository_v1",
	"project_work_item_pull_request_v1",
	"project_work_item_pull_request_review_v1",
	"team_primary_attribution_repository_v1",
	"team_primary_attribution_pull_request_v1",
	"team_primary_attribution_pull_request_review_v1",
	// CHAOS-5405: the fourteen work-item-target policies. A policy the
	// domain can emit but this vocabulary rejects fails
	// ContextFabricCoverageDetail.Validate at SERVE time, turning a fixed
	// hollow answer into a 500 -- so the mirror lands with the domain
	// declarations, never after them.
	"project_work_item_status_v1",
	"project_work_item_work_v1",
	"project_work_item_actual_completion_v1",
	"project_work_item_blockers_v1",
	"project_work_item_required_children_v1",
	"project_work_item_identity_v1",
	"project_work_item_membership_v1",
	"team_primary_attribution_work_item_status_v1",
	"team_primary_attribution_work_item_work_v1",
	"team_primary_attribution_work_item_actual_completion_v1",
	"team_primary_attribution_work_item_blockers_v1",
	"team_primary_attribution_work_item_required_children_v1",
	"team_primary_attribution_work_item_identity_v1",
	"team_primary_attribution_work_item_membership_v1",
	// The five entity-tree policies: a team reaches repositories through
	// ownership rows, a project through its issues' linked pull request rows,
	// and a project reaches teams through ownership rows.
	"team_repository_ownership_continuous_integration_v1",
	"project_issue_pull_request_continuous_integration_v1",
	"project_issue_pull_request_deployments_v1",
	"project_issue_pull_request_incidents_v1",
	"project_team_ownership_operational_deficiencies_v1",
	// Disclosure-only: a team reaches commitment through its owned projects.
	"team_project_ownership_commitment_v1",
}

// ContextFabricFactScopeCensusMaxCount bounds
// ContextFabricInvestigationResult.FactScopeCensus (CHAOS-5405, D-d).
//
// DERIVED from the policy vocabulary rather than chosen, because the two are
// the same quantity: the resolver emits at most one census record per
// requirement/origin decision, and each named policy identifies exactly one
// requirement/origin cell -- an invariant internal/contextfabric pins
// directly (its per-origin activation guard asserts each ruled policy appears
// once for one origin). So "one row per policy" is the ceiling, and adding a
// policy moves this bound with it instead of leaving a literal behind.
//
// A number chosen independently would be the shape this file keeps removing:
// a relation between two literals is not checkable, a relation between a
// constant and its vocabulary is.
//
// team_project_ownership_commitment_v1 adds one cell (team x commitment), so
// the bound moves from 26 to 27 with it.
const ContextFabricFactScopeCensusMaxCount = len(contextFabricFactScopePolicies)

// ContextFabricFactScopeCensusTokenMaxLength bounds every string field on a
// census record. The values are closed tokens the domain mints -- the longest
// real one today is 55 runes -- so this is a CEILING that keeps the wire from
// declaring an unbounded string on a persisted document, not a shape check.
// The vocabulary membership itself is enforced where the tokens are minted;
// duplicating it here would be a second authority to keep in sync.
const ContextFabricFactScopeCensusTokenMaxLength = 128

var contextFabricFactScopeBases = [...]string{
	"direct", "activity_proxy", "attributed_primary_team",
}

// ContextFabricFactScopeOutcomeVocabulary, -PolicyVocabulary and
// -BasisVocabulary return copies of the mirrored fact-scope vocabularies,
// for the domain-side parity tests.
func ContextFabricFactScopeOutcomeVocabulary() [len(contextFabricFactScopeOutcomes)]string {
	return contextFabricFactScopeOutcomes
}

func ContextFabricFactScopePolicyVocabulary() [len(contextFabricFactScopePolicies)]string {
	return contextFabricFactScopePolicies
}

func ContextFabricFactScopeBasisVocabulary() [len(contextFabricFactScopeBases)]string {
	return contextFabricFactScopeBases
}

func stringInVocabulary(value string, vocabulary []string) bool {
	for _, candidate := range vocabulary {
		if candidate == value {
			return true
		}
	}
	return false
}

// Bounds for the three detail strings. DetailID is engine-minted and
// ordinal; Label is the deterministic fail-closed floor and the ONLY place
// a quantity is put into words; Phrasing is the optional synthesis-authored
// sentence (guarded in internal/contextfabric — ref closure, digit ban,
// whole-set discard); Raw restates the legacy composed string and shares
// its bound.
const (
	ContextFabricCoverageDetailIDMaxLength    = 64
	ContextFabricCoverageDetailLabelMaxLength = 160
	// ContextFabricVocabularyLabelKeyMaxLength bounds a vocabulary_labels key,
	// "<vocabulary>:<value>" (CHAOS-12415).
	ContextFabricVocabularyLabelKeyMaxLength = 128
	// ContextFabricVocabularyLabelsMaxEntries bounds the map as
	// evidence_ref_labels is bounded. It is not the working limit: the map
	// holds only values in one result, so the whole registry is its ceiling
	// (138 entries, 6,698 bytes, 10.2% of the 65,536-byte answer budget,
	// measured by TestTheWholeRegistryFitsInASmallShareOfTheAnswerBudget; the
	// fact field table stands apart, because an answer holds only its own
	// fields: TestCHAOS12418OneKindsWordsAreASmallShareOfTheAnswerBudget).
	ContextFabricVocabularyLabelsMaxEntries      = 8192
	ContextFabricCoverageDetailPhrasingMaxLength = 400
	ContextFabricCoverageDetailRawMaxLength      = ContextFabricCoverageDegradedReasonMaxLength
	// contextFabricCoverageDetailKindsMaxCount bounds the two subject-kind
	// arrays (supported_kinds/skipped_kinds) — comfortably above the closed
	// SubjectKind vocabulary size, so a legal detail can never hit it.
	contextFabricCoverageDetailKindsMaxCount = 32
)

// ContextFabricCoverageDetail is one structured coverage reason — the
// CHAOS-4690 replacement for parsing coverage.degraded_reasons[] /
// coverage.sources[].reason strings in a consumer. Additive and optional:
// absent on every result written before this field existed.
type ContextFabricCoverageDetail struct {
	// DetailID is the engine-minted ordinal id ("cov-01", ...) assigned
	// after the deterministic coverage merge; the ref key synthesis
	// phrasing closes over.
	DetailID string `json:"detail_id"`
	// Source matches the sibling SourceObservation.Source string, so a
	// consumer associates detail and source chip without parsing either.
	Source string                          `json:"source"`
	Code   ContextFabricCoverageDetailCode `json:"code"`
	// Degrading mirrors the PRODUCER's own branch (for canonical-fact rows,
	// exactly contextfabric.factStateDegrades) — never a second
	// code→degrading table that could disagree with the string path. The
	// degrading details' Raw strings, in order, ARE degraded_reasons[].
	Degrading bool `json:"degrading"`

	// Closed-vocabulary parameters, present per producer branch. Which
	// fields a code requires/allows is enforced by the write path
	// (validateCoverageDetail's per-code table).
	FactKind       ContextFabricFactKind      `json:"fact_kind,omitempty"`
	SourceState    ContextFabricSourceState   `json:"source_state,omitempty"`
	ScopeOutcome   string                     `json:"scope_outcome,omitempty"`
	OriginKind     ContextFabricSubjectKind   `json:"origin_kind,omitempty"`
	SupportedKinds []ContextFabricSubjectKind `json:"supported_kinds,omitempty"`
	SkippedKinds   []ContextFabricSubjectKind `json:"skipped_kinds,omitempty"`
	Policy         string                     `json:"policy,omitempty"`
	Basis          string                     `json:"basis,omitempty"`
	Count          *int                       `json:"count,omitempty"`
	Narrowed       bool                       `json:"narrowed,omitempty"`

	// Kind, Declared and Served are additive fields for
	// ContextFabricCoverageDetailKindCensusTruncated ONLY -- absent on
	// every other code, and required together, never singly, when that
	// code is present (validateCoverageDetail's field rule). Kind is the
	// subject kind the truncated census was for (a member of the closed
	// SubjectKind vocabulary, matching OriginKind's own type); Declared is
	// the census figure as observed -- the floor the truncated fetch
	// returned; Served is how many members of that kind the answer
	// actually carries. Pointers, like Count, so an absent value cannot be
	// confused with an observed zero.
	Kind     ContextFabricSubjectKind `json:"kind,omitempty"`
	Declared *int                     `json:"declared,omitempty"`
	Served   *int                     `json:"served,omitempty"`

	// FailureClass and RetryHint are additive fields for
	// ContextFabricCoverageDetailSynthesisModelFailed ONLY, required together
	// when that code is present and absent on every other code.
	FailureClass ContextFabricSynthesisFailureClass `json:"failure_class,omitempty"`
	RetryHint    ContextFabricRetryHint             `json:"retry_hint,omitempty"`

	// RejectionClass and Retryable are additive and optional on
	// ContextFabricCoverageDetailSynthesisModelFailed with failure_class
	// synthesis_rejected: the coarse class of the rule that rejected the last
	// draft, and whether a fresh model draw may pass. Both or neither.
	RejectionClass ContextFabricRejectionClass `json:"rejection_class,omitempty"`
	Retryable      *bool                       `json:"retryable,omitempty"`

	// Label is REQUIRED: the server-composed terse plain-language phrase
	// (ComposeCoverageDetailLabel) — what renders when no Phrasing exists.
	Label string `json:"label"`
	// Phrasing is OPTIONAL: the synthesis-authored user-language sentence
	// for THIS detail, guard-verified upstream. Rendered beside/under the
	// Label, never replacing it.
	Phrasing string `json:"phrasing,omitempty"`
	// Raw is the exact legacy composed string this detail structurally
	// restates. Collapsed-Details rendering only; also the derivation
	// anchor for degraded_reasons[].
	Raw string `json:"raw,omitempty"`
}

// coverageDetailFieldRule is one row of the code-conditioned field table:
// which parameter fields a code REQUIRES and which it additionally ALLOWS.
// A field neither required nor allowed must be absent (zero) — a detail
// whose fields do not fit its code is unrepresentable on a fresh write.
type coverageDetailFieldRule struct {
	requireFactKind  bool
	allowFactKind    bool
	requireScope     bool // ScopeOutcome + OriginKind + Policy + Basis
	requireSkipped   bool // Narrowed + SkippedKinds
	allowNarrowed    bool // Narrowed + SkippedKinds may ride along
	allowSourceState bool
	allowSupported   bool
	requireCount     bool
	allowCount       bool
	// requireOriginKind: OriginKind is required ON ITS OWN, outside the scope
	// quartet. Only a code that names a read's root population sets it; for
	// every other code OriginKind stays part of requireScope's all-or-nothing.
	requireOriginKind  bool
	requireSourceState bool
	// requireKind: Kind is required ON ITS OWN -- only
	// ContextFabricCoverageDetailKindCensusTruncated sets it, and it never
	// rides with the scope quartet's OriginKind.
	requireKind bool
	// requireDeclaredServed: Declared and Served are required TOGETHER,
	// never singly -- only ContextFabricCoverageDetailKindCensusTruncated
	// uses either field.
	requireDeclaredServed bool
	// requireFailure: FailureClass and RetryHint are required TOGETHER; only
	// ContextFabricCoverageDetailSynthesisModelFailed uses either.
	requireFailure bool
	// requireWithheld: exactly one of FactKind and Kind, state unauthorized,
	// degrading. Only ContextFabricCoverageDetailProjectScopeWithheld sets it.
	requireWithheld bool
}

var coverageDetailFieldRules = map[ContextFabricCoverageDetailCode]coverageDetailFieldRule{
	ContextFabricCoverageDetailFactUnconfigured: {
		requireFactKind: true, allowFactKind: true, allowSourceState: true,
	},
	// Both planning-time codes carry exactly what FactUnconfigured does:
	// which fact kind, and (when a source spoke) its state. Neither is a
	// scope, narrowing or count fact -- the plan decided this before any
	// read ran.
	ContextFabricCoverageDetailFactNoDeclaringProducer: {
		requireFactKind: true, allowFactKind: true, allowSourceState: true,
	},
	ContextFabricCoverageDetailFactTableShapeUndeclared: {
		requireFactKind: true, allowFactKind: true, allowSourceState: true,
	},
	ContextFabricCoverageDetailFactScopeUnexpanded: {
		requireFactKind: true, allowFactKind: true, requireScope: true,
		allowNarrowed: true, allowSourceState: true, allowSupported: true, allowCount: true,
	},
	ContextFabricCoverageDetailFactReadFailed: {
		requireFactKind: true, allowFactKind: true, allowNarrowed: true,
		allowSourceState: true, allowSupported: true,
	},
	ContextFabricCoverageDetailFactProviderReported: {
		requireFactKind: true, allowFactKind: true, allowNarrowed: true,
		allowSourceState: true, allowSupported: true,
	},
	ContextFabricCoverageDetailFactPruned: {
		requireFactKind: true, allowFactKind: true, allowSourceState: true, allowSupported: true,
	},
	ContextFabricCoverageDetailFactNarrowed: {
		requireFactKind: true, allowFactKind: true, requireSkipped: true,
		allowNarrowed: true, allowSourceState: true, allowSupported: true, allowCount: true,
	},
	ContextFabricCoverageDetailGraphEndpointLookupFailed:         {requireCount: true, allowCount: true},
	ContextFabricCoverageDetailGraphExactNameCandidatesTruncated: {},
	// No fact kind and no count: this code is about the TURN ending, not
	// about any one fact or any countable set. Every other allowance stays
	// off, so a row cannot decorate it with a fact it never read.
	ContextFabricCoverageDetailAnswerTerminatedBeforeAttempt:    {},
	ContextFabricCoverageDetailGraphCohortDeniedByAuthorization: {requireCount: true, allowCount: true},
	ContextFabricCoverageDetailGraphUnknownRelationshipType:     {requireCount: true, allowCount: true},
	ContextFabricCoverageDetailGraphProjectDeploymentsUnlinked:  {requireCount: true, allowCount: true},
	ContextFabricCoverageDetailWorkItemRepositoryUnlinked:       {requireCount: true, allowCount: true},
	// Kind alone: no count (nothing was counted), no Declared/Served.
	ContextFabricCoverageDetailGraphWalkCutBeforeMember:                   {requireKind: true},
	ContextFabricCoverageDetailGraphValidityUnbounded:                     {requireCount: true, allowCount: true},
	ContextFabricCoverageDetailReuseAuxiliaryRefsStripped:                 {requireCount: true, allowCount: true},
	ContextFabricCoverageDetailGraphAnswerPullRequestsOnExplicitTextLinks: {requireCount: true, allowCount: true},
	ContextFabricCoverageDetailGraphAnswerPullRequestsOnHeuristicLinks:    {requireCount: true, allowCount: true},
	// No fact kind and NO COUNT. The count is the tempting one and it is
	// refused deliberately: the only number available here is the size of
	// the set that WAS resolved, which the outcome row already carries as
	// `served`, and putting it on the detail as well would give a reader two
	// places to learn one fact. The number this code is about -- how large
	// the population actually is -- is precisely the one nothing measured,
	// so there is nothing honest to put in the field.
	ContextFabricCoverageDetailPopulationTruncated: {},
	// No fact kind and no count: this code is about the POPULATION being
	// unknowable, not about any one fact or any countable set.
	ContextFabricCoverageDetailReadPopulationUnverified: {},
	// No fact kind, no count: nothing was read and nothing was counted.
	ContextFabricCoverageDetailComputedPopulationAbsent: {},
	// No fact kind, no count, no source state -- every allowance off.
	//
	// The FACT KIND is the tempting one here and it is refused for the same
	// reason the count is refused above: this code says NO FACT WAS PLANNED
	// for the requirement, so naming one would describe a read that was never
	// attempted. A requirement's declared kinds are already published on the
	// plan's own row for a reader who wants them, and they are what the turn
	// COULD have read, not what it did.
	//
	// A source state is refused for the same reason: no source produced one.
	ContextFabricCoverageDetailRequirementReadNotPlanned: {},
	// No fact kind, no count, no source state: the code says the evaluator
	// could not state an account, so it carries nothing about any one read.
	ContextFabricCoverageDetailRequirementNotEvaluable: {},
	// Kind alone: no count (nothing was counted), no Declared/Served.
	ContextFabricCoverageDetailGraphNoMemberFound: {requireKind: true},
	// No count and no kind: the candidates past the budget were not read, so
	// there is nothing to count.
	ContextFabricCoverageDetailGraphHopWalkTruncated: {},
	// Count required: the distinct endpoints whose missing ownership removed
	// an edge.
	ContextFabricCoverageDetailGraphTeamNarrowingUndecidedPaths: {requireCount: true, allowCount: true},
	// Fact kind, Declared and Served, all three REQUIRED, and nothing else:
	// "this fact kind: Declared were read, Served were given to synthesis".
	ContextFabricCoverageDetailSynthesisInputBounded: {
		requireFactKind: true, allowFactKind: true, requireDeclaredServed: true,
	},
	// Failure class and retry hint, both REQUIRED, and nothing else: the model
	// call failed in this way, and asking again may or may not help.
	ContextFabricCoverageDetailSynthesisModelFailed: {requireFailure: true},
	// The same pair for a facts-only answer served because no second synthesis
	// could run.
	ContextFabricCoverageDetailSynthesisNotRun: {requireFailure: true},
	// The fact kind alone: its scores were withheld.
	ContextFabricCoverageDetailFactScoreWithheld: {requireFactKind: true, allowFactKind: true},
	// What was refused, the state and nothing else: no count (nothing was
	// counted, and a number would say something exists).
	ContextFabricCoverageDetailProjectScopeWithheld: {
		allowFactKind: true, allowSourceState: true, requireWithheld: true,
	},
	// Kind, state and origin, all three REQUIRED, and nothing else: the row
	// says "this kind, read for this population, came back in this state".
	// No count (the row is per read, not per subject), no scope fields (the
	// origin is the read's root, not an expansion), no narrowing or supported
	// kinds (those belong to the folded source's own detail).
	ContextFabricCoverageDetailFactReadOriginState: {
		requireFactKind: true, allowFactKind: true,
		requireSourceState: true, allowSourceState: true,
		requireOriginKind: true,
	},
	// Kind, Declared and Served, all three REQUIRED, and nothing else: the
	// row says "this kind's census stopped at Declared; Served of them made
	// the answer". No fact kind (nothing was read), no scope quartet
	// (nothing was expanded), no narrowing (a census bound is not a
	// narrowing step), no legacy Count -- Declared/Served already carry the
	// two numbers a Count would duplicate under a different name.
	ContextFabricCoverageDetailKindCensusTruncated: {
		requireKind: true, requireDeclaredServed: true,
	},
}

// coverageDetailCodeQualifiesPopulation names the codes that describe the
// POPULATION a value was computed over, rather than a reduction of the set
// the answer served.
//
// It is the predicate ValidateContextFabricPlanRequirementOutcomeRow consults
// to admit `narrowed` with `served == declared`, and it is an ALLOW-LIST over
// a closed vocabulary for the reason the refinement rule one file over states
// in its own words: a deny-list would admit the next code added by default,
// and admit it silently. A code that qualifies a population is a deliberate
// membership, never an omission from a list of refusals.
func coverageDetailCodeQualifiesPopulation(code ContextFabricCoverageDetailCode) bool {
	switch code {
	case ContextFabricCoverageDetailPopulationTruncated:
		return true
	case ContextFabricCoverageDetailFactReadOriginState:
		// A read's state, not a value computed over a population. Named
		// rather than left to the default for the reason given below.
		return false
	case ContextFabricCoverageDetailKindCensusTruncated:
		// This code is minted on Coverage.Details, never on a
		// RequirementOutcomeRow's CauseCoverage -- the predicate this
		// function serves. It carries its own Declared/Served pair rather
		// than leaning on the row's, so it has nothing to say about that
		// row's own equal-counts exception. Named rather than left to the
		// default for the same reason `fact_read_origin_state` is above.
		return false
	case ContextFabricCoverageDetailSynthesisInputBounded, ContextFabricCoverageDetailSynthesisModelFailed, ContextFabricCoverageDetailSynthesisNotRun, ContextFabricCoverageDetailFactScoreWithheld:
		// A disclosure about the synthesis step, never a population a value
		// was computed over.
		return false
	default:
		// `requirement_read_not_planned` deliberately does NOT qualify. It
		// says nothing was read, so there is no value computed over any
		// population at all -- and admitting it would let a row claim
		// `narrowed` with served == declared for a cell nothing measured,
		// which is the exact fabrication the population code exists to avoid.
		// Named here rather than left to the default, because an allow-list's
		// silence about a new member is what the allow-list is guarding
		// against.
		return false
	}
}

// coverageDetailCodeQualifiesSourceTruncation reports whether a coverage
// detail code is one a FACT-BEARING PARTIAL READ can carry: a fact source that
// returned part of what was asked of it and kept those facts, with no larger
// population to count the gap against. Only such a cause may sit on a depth row
// whose served and declared counts are equal (truncationQualified in the
// outcome validator): the counts over what was observed are exact and the
// source said it did not return everything.
//
// Two codes have that property. fact_provider_reported: the provider cut its
// own answer. fact_scope_unexpanded: a successful partial read was marked
// truncated and its facts retained (fact_registry.go, the expansion-gap branch).
// The other `fact_` read codes cannot sit on a fact-bearing row: fact_unconfigured
// skips the read (fact_registry.go, the unconfigured branch) and fact_read_failed
// records the failure and continues without merging any facts (the failed-read
// branch). The planning-time declaration gaps (fact_no_declaring_producer,
// fact_table_shape_undeclared) read nothing, fact_narrowed is a SUBJECT reduction
// (equal counts would contradict it), and fact_pruned / fact_read_origin_state
// are disclosures. All of those keep the "not a reduction" refusal; a code joins
// only with an executed row of a source that reaches the shape.
// TestSourceTruncationCausesAreTheFrozenSet writes the set out.
func coverageDetailCodeQualifiesSourceTruncation(code ContextFabricCoverageDetailCode) bool {
	switch code {
	case ContextFabricCoverageDetailFactProviderReported, ContextFabricCoverageDetailFactScopeUnexpanded:
		return true
	default:
		return false
	}
}

// ContextFabricCoverageDetailCodeMayDegrade declares, per the settled design,
// which codes are NEVER degrading regardless of producer state (parity with
// the string path: fact_pruned and graph_validity_unbounded never enter
// degraded_reasons; every other code's degrading bit mirrors its producer
// branch). Used to reject an impossible combination on write, and EXPORTED
// because the same partition answers a second question one layer up: a code
// that can never degrade an answer can never be the CAUSE of a loss either,
// so a reader deriving a requirement row's cause from the coverage details
// must be able to tell a disclosure from a degradation without a hand list
// that would fall behind this one (internal/contextfabric,
// readRequirementEvidence).
func ContextFabricCoverageDetailCodeMayDegrade(code ContextFabricCoverageDetailCode) bool {
	switch code {
	case ContextFabricCoverageDetailFactPruned, ContextFabricCoverageDetailGraphValidityUnbounded,
		ContextFabricCoverageDetailGraphAnswerPullRequestsOnExplicitTextLinks, ContextFabricCoverageDetailGraphAnswerPullRequestsOnHeuristicLinks,
		ContextFabricCoverageDetailFactReadOriginState, ContextFabricCoverageDetailSynthesisInputBounded,
		ContextFabricCoverageDetailSynthesisModelFailed, ContextFabricCoverageDetailSynthesisNotRun, ContextFabricCoverageDetailFactScoreWithheld:
		return false
	default:
		return true
	}
}

// Validate enforces the current contract bounds for one coverage detail
// (write path — stored rows are immutable and skip this via validateStored).
func (d ContextFabricCoverageDetail) Validate() error {
	if !stringLengthBetween(d.DetailID, 1, ContextFabricCoverageDetailIDMaxLength) || strings.TrimSpace(d.DetailID) != d.DetailID {
		return fmt.Errorf("coverage detail id violates v1 bounds")
	}
	if !stringLengthBetween(strings.TrimSpace(d.Source), 1, 128) {
		return fmt.Errorf("coverage detail source violates v1 bounds")
	}
	if !validCoverageDetailCode(d.Code) {
		return fmt.Errorf("coverage detail code %q is not in the closed vocabulary", d.Code)
	}
	if d.Degrading && !ContextFabricCoverageDetailCodeMayDegrade(d.Code) {
		return fmt.Errorf("coverage detail code %q can never degrade", d.Code)
	}
	if !stringLengthBetween(strings.TrimSpace(d.Label), 1, ContextFabricCoverageDetailLabelMaxLength) {
		return fmt.Errorf("coverage detail label violates v1 bounds")
	}
	if !stringLengthBetween(d.Phrasing, 0, ContextFabricCoverageDetailPhrasingMaxLength) || strings.TrimSpace(d.Phrasing) != d.Phrasing {
		return fmt.Errorf("coverage detail phrasing violates v1 bounds")
	}
	if !stringLengthBetween(d.Raw, 0, ContextFabricCoverageDetailRawMaxLength) {
		return fmt.Errorf("coverage detail raw violates v1 bounds")
	}
	if d.FactKind != "" && !validFactKind(d.FactKind) {
		return fmt.Errorf("coverage detail fact kind %q is invalid", d.FactKind)
	}
	if d.SourceState != "" && !validSourceState(d.SourceState) {
		return fmt.Errorf("coverage detail source state %q is invalid", d.SourceState)
	}
	if d.ScopeOutcome != "" && !stringInVocabulary(d.ScopeOutcome, contextFabricFactScopeOutcomes[:]) {
		return fmt.Errorf("coverage detail scope outcome %q is invalid", d.ScopeOutcome)
	}
	if d.Policy != "" && !stringInVocabulary(d.Policy, contextFabricFactScopePolicies[:]) {
		return fmt.Errorf("coverage detail policy %q is invalid", d.Policy)
	}
	if d.Basis != "" && !stringInVocabulary(d.Basis, contextFabricFactScopeBases[:]) {
		return fmt.Errorf("coverage detail basis %q is invalid", d.Basis)
	}
	if d.OriginKind != "" && !validContextFabricSubjectKind(d.OriginKind) {
		return fmt.Errorf("coverage detail origin kind %q is invalid", d.OriginKind)
	}
	if d.Kind != "" && !validContextFabricSubjectKind(d.Kind) {
		return fmt.Errorf("coverage detail kind %q is invalid", d.Kind)
	}
	if d.FailureClass != "" && !validSynthesisFailureClass(d.FailureClass) {
		return fmt.Errorf("coverage detail failure class %q is invalid", d.FailureClass)
	}
	if d.RetryHint != "" && !validRetryHint(d.RetryHint) {
		return fmt.Errorf("coverage detail retry hint %q is invalid", d.RetryHint)
	}
	if err := validateRejectionClassPair(d.RejectionClass, d.Retryable); err != nil {
		return fmt.Errorf("coverage detail: %w", err)
	}
	if d.Declared != nil && *d.Declared < 0 {
		return fmt.Errorf("coverage detail declared must be non-negative")
	}
	if d.Served != nil && *d.Served < 0 {
		return fmt.Errorf("coverage detail served must be non-negative")
	}
	if d.Declared != nil && d.Served != nil && *d.Served > *d.Declared {
		return fmt.Errorf("coverage detail served must not exceed declared")
	}
	if len(d.SupportedKinds) > contextFabricCoverageDetailKindsMaxCount || len(d.SkippedKinds) > contextFabricCoverageDetailKindsMaxCount {
		return fmt.Errorf("coverage detail kind arrays violate v1 bounds")
	}
	for _, kind := range d.SupportedKinds {
		if !validContextFabricSubjectKind(kind) {
			return fmt.Errorf("coverage detail supported kind %q is invalid", kind)
		}
	}
	for _, kind := range d.SkippedKinds {
		if !validContextFabricSubjectKind(kind) {
			return fmt.Errorf("coverage detail skipped kind %q is invalid", kind)
		}
	}
	if d.Count != nil && *d.Count < 0 {
		return fmt.Errorf("coverage detail count must be non-negative")
	}

	rule, ok := coverageDetailFieldRules[d.Code]
	if !ok {
		return fmt.Errorf("coverage detail code %q has no field rule", d.Code)
	}
	if rule.requireFactKind && d.FactKind == "" {
		return fmt.Errorf("coverage detail code %q requires fact_kind", d.Code)
	}
	if !rule.allowFactKind && d.FactKind != "" {
		return fmt.Errorf("coverage detail code %q forbids fact_kind", d.Code)
	}
	// OriginKind counts toward the scope quartet ONLY for a code that does not
	// require it on its own; a code with requireOriginKind still refuses the
	// other three scope fields.
	scopeSet := d.ScopeOutcome != "" || d.Policy != "" || d.Basis != "" || (d.OriginKind != "" && !rule.requireOriginKind)
	if rule.requireOriginKind && d.OriginKind == "" {
		return fmt.Errorf("coverage detail code %q requires origin_kind", d.Code)
	}
	if rule.requireSourceState && d.SourceState == "" {
		return fmt.Errorf("coverage detail code %q requires source_state", d.Code)
	}
	if rule.requireScope && (d.ScopeOutcome == "" || d.OriginKind == "" || d.Policy == "" || d.Basis == "") {
		return fmt.Errorf("coverage detail code %q requires scope_outcome/origin_kind/policy/basis together", d.Code)
	}
	if !rule.requireScope && scopeSet {
		return fmt.Errorf("coverage detail code %q forbids scope fields", d.Code)
	}
	narrowedSet := d.Narrowed || len(d.SkippedKinds) > 0
	if rule.requireSkipped && (!d.Narrowed || len(d.SkippedKinds) == 0) {
		return fmt.Errorf("coverage detail code %q requires narrowed with skipped_kinds", d.Code)
	}
	if !rule.requireSkipped && !rule.allowNarrowed && narrowedSet {
		return fmt.Errorf("coverage detail code %q forbids narrowing fields", d.Code)
	}
	if narrowedSet && (!d.Narrowed || len(d.SkippedKinds) == 0) {
		return fmt.Errorf("coverage detail narrowing requires narrowed AND skipped_kinds together")
	}
	if !rule.allowSourceState && d.SourceState != "" {
		return fmt.Errorf("coverage detail code %q forbids source_state", d.Code)
	}
	if !rule.allowSupported && len(d.SupportedKinds) > 0 {
		return fmt.Errorf("coverage detail code %q forbids supported_kinds", d.Code)
	}
	if rule.requireCount && d.Count == nil {
		return fmt.Errorf("coverage detail code %q requires count", d.Code)
	}
	if !rule.requireCount && !rule.allowCount && d.Count != nil {
		return fmt.Errorf("coverage detail code %q forbids count", d.Code)
	}
	if rule.requireKind && d.Kind == "" {
		return fmt.Errorf("coverage detail code %q requires kind", d.Code)
	}
	if !rule.requireKind && !rule.requireWithheld && d.Kind != "" {
		return fmt.Errorf("coverage detail code %q forbids kind", d.Code)
	}
	if rule.requireWithheld {
		if (d.FactKind == "") == (d.Kind == "") {
			return fmt.Errorf("coverage detail code %q requires exactly one of fact_kind and kind", d.Code)
		}
		if d.SourceState != ContextFabricSourceUnauthorized {
			return fmt.Errorf("coverage detail code %q requires source_state unauthorized", d.Code)
		}
		if !d.Degrading {
			return fmt.Errorf("coverage detail code %q must degrade", d.Code)
		}
	}
	if rule.requireDeclaredServed && (d.Declared == nil || d.Served == nil) {
		return fmt.Errorf("coverage detail code %q requires declared and served together", d.Code)
	}
	if !rule.requireDeclaredServed && (d.Declared != nil || d.Served != nil) {
		return fmt.Errorf("coverage detail code %q forbids declared/served", d.Code)
	}
	if rule.requireFailure && (d.FailureClass == "" || d.RetryHint == "") {
		return fmt.Errorf("coverage detail code %q requires failure_class and retry_hint together", d.Code)
	}
	if !rule.requireFailure && (d.FailureClass != "" || d.RetryHint != "") {
		return fmt.Errorf("coverage detail code %q forbids failure_class/retry_hint", d.Code)
	}
	if d.RejectionClass != "" && (d.Code != ContextFabricCoverageDetailSynthesisModelFailed || d.FailureClass != ContextFabricSynthesisFailureRejected) {
		return fmt.Errorf("coverage detail code %q forbids rejection_class/retryable outside failure_class %q", d.Code, ContextFabricSynthesisFailureRejected)
	}
	return nil
}

// ContextFabricSynthesisFailureClass is the closed vocabulary of model call
// failures served as a degraded answer.
type ContextFabricSynthesisFailureClass string

const (
	// ContextFabricSynthesisFailureModelOutputInvalid: the provider's output
	// could not be used and the runtime does not retry it.
	ContextFabricSynthesisFailureModelOutputInvalid ContextFabricSynthesisFailureClass = "model_output_invalid"
	// ContextFabricSynthesisFailureRejected: every draft the runtime was
	// allowed to ask for failed the service's own bounds.
	ContextFabricSynthesisFailureRejected ContextFabricSynthesisFailureClass = "synthesis_rejected"
	// ContextFabricSynthesisFailureReceiptUnrecorded: the model call ran but
	// its receipt was not recorded, so no text from it is served.
	ContextFabricSynthesisFailureReceiptUnrecorded ContextFabricSynthesisFailureClass = "model_receipt_unrecorded"
	// ContextFabricSynthesisFailureCallNotCompleted: the model call did not
	// finish after the runtime's own retries (a per-call timeout, a call
	// cancelled before it ended, a rate limit or an unavailable provider).
	ContextFabricSynthesisFailureCallNotCompleted ContextFabricSynthesisFailureClass = "model_call_not_completed"
	// ContextFabricSynthesisFailureDeadline: the model wrote a first answer
	// that did not fit the response budget and the request's time budget left
	// no room for a second synthesis, so the facts are served without model
	// prose. No model call failed.
	ContextFabricSynthesisFailureDeadline ContextFabricSynthesisFailureClass = "synthesis_deadline"
	// ContextFabricSynthesisFailureNotNarrowable: the model wrote a first
	// answer that did not fit the response budget and the cohort was already
	// at its smallest, so a second synthesis could not shrink it; the facts
	// are served without model prose. No model call failed.
	ContextFabricSynthesisFailureNotNarrowable ContextFabricSynthesisFailureClass = "synthesis_not_narrowable"
	// ContextFabricSynthesisFailureRowsOverBudget: the model wrote a first
	// answer that did not fit the response budget because of the rows it
	// carried; the cohort could still be narrowed, but a smaller cohort would
	// not have made the rows fit, so the facts are served without model prose.
	// No model call failed.
	ContextFabricSynthesisFailureRowsOverBudget ContextFabricSynthesisFailureClass = "synthesis_rows_over_budget"
	// ContextFabricSynthesisFailureRetryOverBudget: a narrower second
	// synthesis ran and its answer still did not fit the response budget, so
	// the facts of the first pass are served without model prose. No model
	// call failed.
	ContextFabricSynthesisFailureRetryOverBudget ContextFabricSynthesisFailureClass = "synthesis_retry_over_budget"
)

// ContextFabricRetryHint is the closed vocabulary of what a caller may expect
// from asking the same question again after a model call failure.
type ContextFabricRetryHint string

const (
	// ContextFabricRetryMaySucceed: the failure sits in the provider or the
	// receipt store, not in the question; a later attempt may be answered.
	ContextFabricRetryMaySucceed ContextFabricRetryHint = "retry_may_succeed"
	// ContextFabricRetryUnlikelyToHelp: every draft broke the service's bounds
	// over these facts; the same question over the same facts is likely to
	// fail the same way.
	ContextFabricRetryUnlikelyToHelp ContextFabricRetryHint = "retry_unlikely_to_help"
)

var contextFabricSynthesisFailureClasses = [...]ContextFabricSynthesisFailureClass{
	ContextFabricSynthesisFailureModelOutputInvalid,
	ContextFabricSynthesisFailureRejected,
	ContextFabricSynthesisFailureReceiptUnrecorded,
	ContextFabricSynthesisFailureCallNotCompleted,
	ContextFabricSynthesisFailureDeadline,
	ContextFabricSynthesisFailureNotNarrowable,
	ContextFabricSynthesisFailureRowsOverBudget,
	ContextFabricSynthesisFailureRetryOverBudget,
}

var contextFabricRetryHints = [...]ContextFabricRetryHint{
	ContextFabricRetryMaySucceed,
	ContextFabricRetryUnlikelyToHelp,
}

// ContextFabricSynthesisFailureClasses returns the closed class vocabulary in
// published order (array return = caller gets a copy).
func ContextFabricSynthesisFailureClasses() [len(contextFabricSynthesisFailureClasses)]ContextFabricSynthesisFailureClass {
	return contextFabricSynthesisFailureClasses
}

func validSynthesisFailureClass(class ContextFabricSynthesisFailureClass) bool {
	for _, known := range contextFabricSynthesisFailureClasses {
		if known == class {
			return true
		}
	}
	return false
}

func validRetryHint(hint ContextFabricRetryHint) bool {
	for _, known := range contextFabricRetryHints {
		if known == hint {
			return true
		}
	}
	return false
}

// ContextFabricRetryHintFor is the one derivation of the retry hint from a
// failure class. A class it does not know is an error, never a default: a new
// class must say whether asking again helps.
func ContextFabricRetryHintFor(class ContextFabricSynthesisFailureClass) (ContextFabricRetryHint, error) {
	switch class {
	case ContextFabricSynthesisFailureModelOutputInvalid, ContextFabricSynthesisFailureReceiptUnrecorded, ContextFabricSynthesisFailureCallNotCompleted, ContextFabricSynthesisFailureDeadline:
		return ContextFabricRetryMaySucceed, nil
	case ContextFabricSynthesisFailureRejected, ContextFabricSynthesisFailureNotNarrowable, ContextFabricSynthesisFailureRowsOverBudget, ContextFabricSynthesisFailureRetryOverBudget:
		return ContextFabricRetryUnlikelyToHelp, nil
	}
	return "", fmt.Errorf("synthesis failure class %q has no retry hint", class)
}

// validateCoverageDetails is the write-path check over the whole Details
// array: per-detail bounds, unique ids, count bound, and the dual-write
// derivation invariant — the degrading details' Raw strings, in order, must
// equal degraded_reasons[] exactly. That invariant is what makes drift
// between the structured form and the composed strings unrepresentable
// while both ship (settled design §3.4).
func validateCoverageDetails(details []ContextFabricCoverageDetail, degradedReasons []string, maxEntries int) error {
	if len(details) > maxEntries {
		return fmt.Errorf("coverage details exceed the entry bound")
	}
	seen := make(map[string]struct{}, len(details))
	degrading := make([]string, 0, len(details))
	for _, detail := range details {
		if err := detail.Validate(); err != nil {
			return err
		}
		if _, exists := seen[detail.DetailID]; exists {
			return fmt.Errorf("coverage detail ids must be unique")
		}
		seen[detail.DetailID] = struct{}{}
		if detail.Degrading {
			if strings.TrimSpace(detail.Raw) == "" {
				return fmt.Errorf("degrading coverage detail requires raw")
			}
			degrading = append(degrading, detail.Raw)
		}
	}
	if len(degrading) != len(degradedReasons) {
		return fmt.Errorf("degrading coverage details (%d) must pair 1:1 with degraded_reasons (%d)", len(degrading), len(degradedReasons))
	}
	for i, raw := range degrading {
		if raw != degradedReasons[i] {
			return fmt.Errorf("coverage detail raw %q does not match degraded_reasons[%d]", raw, i)
		}
	}
	return nil
}

// ContextFabricEvidenceRefClosure returns every distinct evidence ref id
// reachable on the result — the SAME sites synthesis grounding admits
// (result-level refs, drivers, findings, cohort members, paths and their
// edges, candidates). It is the set ContextFabricInvestigationResult.
// EvidenceRefLabels must key exactly on a fresh write, and the set the
// engine composes that map over.
func ContextFabricEvidenceRefClosure(r ContextFabricInvestigationResult) map[string]struct{} {
	closure := make(map[string]struct{})
	add := func(refs []string) {
		for _, ref := range refs {
			closure[ref] = struct{}{}
		}
	}
	add(r.EvidenceRefIDs)
	for _, driver := range r.Drivers {
		add(driver.EvidenceRefIDs)
	}
	for _, findings := range [][]ContextFabricFinding{r.RemainingWork, r.ReadinessGaps, r.Conflicts} {
		for _, finding := range findings {
			add(finding.EvidenceRefIDs)
		}
	}
	for _, path := range r.Paths {
		add(path.EvidenceRefIDs)
		for _, edge := range path.Edges {
			add(edge.EvidenceRefIDs)
		}
	}
	if r.Cohort != nil {
		for _, member := range r.Cohort.Members {
			add(member.EvidenceRefIDs)
		}
	}
	for _, candidate := range r.SubjectResolution.Candidates {
		add(candidate.EvidenceRefIDs)
	}
	return closure
}

// validateVocabularyLabels checks the shape of a vocabulary_labels map: each
// key is "<vocabulary>:<value>" and each label is a bounded, trimmed string.
// The vocabulary is NOT checked against the names published here: a stored row
// written by a newer build must still read.
func validateVocabularyLabels(labels map[string]string) error {
	if len(labels) > ContextFabricVocabularyLabelsMaxEntries {
		return fmt.Errorf("label map has %d entries, over the bound of %d", len(labels), ContextFabricVocabularyLabelsMaxEntries)
	}
	for key, label := range labels {
		if !validVocabularyLabelKey(key) {
			return fmt.Errorf("key %q is not <vocabulary>:<value>", key)
		}
		if strings.TrimSpace(label) != label || !stringLengthBetween(label, 1, ContextFabricCoverageDetailLabelMaxLength) {
			return fmt.Errorf("label of %q violates its bounds", key)
		}
	}
	return nil
}

func validVocabularyLabelKey(key string) bool {
	if !stringLengthBetween(key, 3, ContextFabricVocabularyLabelKeyMaxLength) {
		return false
	}
	vocabulary, value, _ := strings.Cut(key, ":")
	if value == "" || strings.ContainsFunc(value, func(r rune) bool { return r == ':' || unicode.IsSpace(r) }) {
		return false
	}
	if vocabulary == "" || vocabulary[0] < 'a' || vocabulary[0] > 'z' {
		return false
	}
	return !strings.ContainsFunc(vocabulary, func(r rune) bool { return r != '_' && (r < 'a' || r > 'z') })
}

func (r ContextFabricInvestigationResult) validateVocabularyLabelsField() error {
	if err := validateVocabularyLabels(r.VocabularyLabels); err != nil {
		return fmt.Errorf("vocabulary_labels: %w", err)
	}
	return nil
}

func (p ContextFabricAnswerProjection) validateVocabularyLabelsField() error {
	if err := validateVocabularyLabels(p.VocabularyLabels); err != nil {
		return fmt.Errorf("vocabulary_labels: %w", err)
	}
	return nil
}

// validateEvidenceRefLabels enforces exact key equality between a non-nil
// EvidenceRefLabels map and the result's own evidence-ref closure, plus
// per-label bounds.
func validateEvidenceRefLabels(r ContextFabricInvestigationResult) error {
	closure := ContextFabricEvidenceRefClosure(r)
	if len(r.EvidenceRefLabels) != len(closure) {
		return fmt.Errorf("label map has %d entries, closure has %d", len(r.EvidenceRefLabels), len(closure))
	}
	for ref, label := range r.EvidenceRefLabels {
		if _, ok := closure[ref]; !ok {
			return fmt.Errorf("label for %q names no evidence ref on the result", ref)
		}
		if strings.TrimSpace(label) != label || !stringLengthBetween(label, 1, ContextFabricCoverageDetailLabelMaxLength) {
			return fmt.Errorf("label for %q violates v1 bounds", ref)
		}
	}
	return nil
}
