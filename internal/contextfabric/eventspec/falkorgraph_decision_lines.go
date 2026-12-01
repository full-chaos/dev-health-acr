package eventspec

import (
	"strings"

	"github.com/full-chaos/dev-health-acr/internal/auth"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
)

// The falkorgraph graph read decision lines below were written before they
// were declared. eventspec cannot import falkorgraph or graphrank (both import
// eventspec), so each closed value list here is checked against the
// producer's own vocabulary by a drift test in falkorgraph.

// QueryEmbedFallbackCauseVocabulary is the closed set of causes a failed query
// embed reports: falkorgraph.QueryEmbedFallbackCauseVocabulary.
func QueryEmbedFallbackCauseVocabulary() []string { return []string{"timeout", "error"} }

// CohortExactNameCensusBasisVocabulary is the closed set of exact-name census
// gate bases: falkorgraph.CohortExactNameCensusBasisVocabulary.
func CohortExactNameCensusBasisVocabulary() []string {
	return []string{
		"discovered_kind_expression", "frame_absent", "cohort_expression_anchor_unset", "cohort_expression_anchor_set",
		"already_committed", "organization_scope_member_kind", "organization_scope_count_goal_absent",
	}
}

// CohortKindBasisLogVocabulary is the closed set of cohort kind bases:
// graphrank.CohortKindBasisVocabulary.
func CohortKindBasisLogVocabulary() []string {
	return []string{"frame_member_kind", "frame_absent", "not_a_cohort_variant", "no_member_kind", "member_kind_unservable", "anchor_fact_only"}
}

// CohortPoolTruncationBasisLogVocabulary is the closed set of pool truncation
// decisions: falkorgraph.CohortPoolTruncationBasisVocabulary.
func CohortPoolTruncationBasisLogVocabulary() []string {
	return []string{"none", "truncated", "covered_by_census"}
}

// CohortPoolTruncationArmLogVocabulary is every token the pool truncation arm
// list may carry: falkorgraph.CohortPoolTruncationArmVocabulary, in its order,
// and the marker an undeclared arm renders as.
func CohortPoolTruncationArmLogVocabulary() []string {
	return []string{"fulltext", "hop_walk", "exact_name_census", "kind_census", "endpoint_lookup_failed", "team_narrowing_undecided", "unknown_arm"}
}

// CohortKindCensusDecisionLogVocabulary is the closed set of kind census
// decisions the Info line carries: falkorgraph.CohortKindCensusDecisionVocabulary
// without read_failed, which the Warn line carries alone.
func CohortKindCensusDecisionLogVocabulary() []string {
	return []string{"ran", "census_not_admitted", "no_servable_member_kind", "kind_in_exact_name_census"}
}

// CohortKindCensusReadFailedDecision is the one decision the Warn line carries.
const CohortKindCensusReadFailedDecision = "read_failed"

// cohortPoolTruncationArmsPattern matches the comma-joined arm list: empty, or
// arm tokens joined by commas.
func cohortPoolTruncationArmsPattern() string {
	arm := "(?:" + strings.Join(CohortPoolTruncationArmLogVocabulary(), "|") + ")"
	return "^(?:" + arm + "(?:," + arm + ")*)?$"
}

// optionalSubjectKindTokens is a subject kind token or the empty string a
// refusing basis or an unrouted call writes.
var optionalSubjectKindTokens = append([]string{""}, contextFabricSubjectKindTokens...)

const (
	discoverContextAggregation = "at most one line per DiscoverContext call."
	graphSearchUnboundedReason = "one line per resolution search the graph runs for a request, so the count follows the search terms and passes a resolution makes, which the request does not fix."
)

// QueryEmbedFallback is the Warn line of a query embed that failed, so a
// vector search fell back to lexical retrieval.
var QueryEmbedFallback = Event{
	ID:                 "falkorgraph.query_embed_fallback",
	Msg:                "context_fabric: query embed failed, vector retrieval fell back to lexical for a request",
	Level:              LevelWarn,
	Multiplicity:       MultiplicityZeroOrManyPerRequest,
	Attribution:        []string{"org_id"},
	UnboundedReason:    graphSearchUnboundedReason,
	BoundedAggregation: "one line per failed query embed of a vector search.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "cause", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: QueryEmbedFallbackCauseVocabulary()},
	},
}

// VectorRetrievalSuppressed is the Info line of a historical question that
// declined vector retrieval.
var VectorRetrievalSuppressed = Event{
	ID:                 "falkorgraph.vector_retrieval_suppressed",
	Msg:                "context_fabric: vector retrieval suppressed for a historical question",
	Level:              LevelInfo,
	Multiplicity:       MultiplicityZeroOrManyPerRequest,
	Attribution:        []string{"org_id"},
	UnboundedReason:    graphSearchUnboundedReason,
	BoundedAggregation: "one line per vector search a historical question declines.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
	},
}

// LexiconExpansionNotFired is the Debug line of a fulltext resolution search
// whose lexicon expansion did not fire.
var LexiconExpansionNotFired = Event{
	ID:                 "falkorgraph.lexicon_expansion_not_fired",
	Msg:                "context_fabric: lexicon expansion did not fire",
	Level:              LevelDebug,
	Multiplicity:       MultiplicityZeroOrManyPerRequest,
	Attribution:        []string{"request_id"},
	UnboundedReason:    graphSearchUnboundedReason,
	BoundedAggregation: "one line per fulltext resolution search, at Debug.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
	},
}

// LexiconExpansionFired is the Debug line of a fulltext resolution search
// whose lexicon expansion fired without cutting the call's results.
var LexiconExpansionFired = Event{
	ID:                 "falkorgraph.lexicon_expansion_fired",
	Msg:                "context_fabric: lexicon expansion fired",
	Level:              LevelDebug,
	Multiplicity:       MultiplicityZeroOrManyPerRequest,
	Attribution:        []string{"request_id"},
	UnboundedReason:    graphSearchUnboundedReason,
	BoundedAggregation: "one line per fulltext resolution search, at Debug.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "batch_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "added_candidates", Type: FieldInt, Presence: PresenceRequired},
	},
}

// LexiconExpansionTruncated is the Info line of a fulltext resolution search
// whose lexicon expansion is the reason the call's results were cut.
var LexiconExpansionTruncated = Event{
	ID:                 "falkorgraph.lexicon_expansion_truncated",
	Msg:                "context_fabric: lexicon expansion fired and truncated this call's results",
	Level:              LevelInfo,
	Multiplicity:       MultiplicityZeroOrManyPerRequest,
	Attribution:        []string{"request_id"},
	UnboundedReason:    graphSearchUnboundedReason,
	BoundedAggregation: "one line per fulltext resolution search whose expansion cut its results.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "batch_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "added_candidates", Type: FieldInt, Presence: PresenceRequired},
	},
}

// SubjectCandidatesAuthzDropped is the Info line of resolution candidates the
// caller's authorization left out.
var SubjectCandidatesAuthzDropped = Event{
	ID:                 "falkorgraph.subject_candidates_authz_dropped",
	Msg:                "context_fabric: subject candidates dropped by authorization",
	Level:              LevelInfo,
	Multiplicity:       MultiplicityZeroOrManyPerRequest,
	Attribution:        []string{"org_id"},
	UnboundedReason:    "one line per resolution read that authorization narrowed, so the count follows the reads and passes a resolution makes, which the request does not fix.",
	BoundedAggregation: "one line per resolution read with a nonzero drop count.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "count", Type: FieldInt, Presence: PresenceRequired},
	},
}

// CohortMembersAuthzDropped is the Info line of cohort candidates the caller's
// authorization left out.
var CohortMembersAuthzDropped = Event{
	ID:                 "falkorgraph.cohort_members_authz_dropped",
	Msg:                "context_fabric: cohort members dropped by authorization",
	Level:              LevelInfo,
	Multiplicity:       MultiplicityZeroOrOnePerRequest,
	Attribution:        []string{"org_id"},
	BoundedAggregation: discoverContextAggregation,
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "count", Type: FieldInt, Presence: PresenceRequired},
	},
}

// EdgesFilteredByReason is the Info line of the relationship edges a read left
// out, by reason. A project-only caller's line also carries the basis of the
// authorization count.
var EdgesFilteredByReason = Event{
	ID:                 "falkorgraph.edges_filtered_by_reason",
	Msg:                "context_fabric: relationship edges filtered",
	Level:              LevelInfo,
	Multiplicity:       MultiplicityZeroOrOnePerRequest,
	Attribution:        []string{"org_id"},
	BoundedAggregation: discoverContextAggregation,
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "authz", Type: FieldInt, Presence: PresenceRequired},
		{Key: "temporal_window", Type: FieldInt, Presence: PresenceRequired},
		{Key: "self_loop", Type: FieldInt, Presence: PresenceRequired},
		{Key: "grant_class", Type: FieldString, Presence: PresenceConditional, Applicability: projectOnlyApplicability, ClosedVocabulary: []string{string(auth.GrantProjectOnly)}},
		{Key: "authz_endpoint", Type: FieldInt, Presence: PresenceConditional, Applicability: projectOnlyApplicability},
		{Key: "authz_attribution_relation", Type: FieldInt, Presence: PresenceConditional, Applicability: projectOnlyApplicability},
		{Key: "authz_project_list", Type: FieldInt, Presence: PresenceConditional, Applicability: projectOnlyApplicability},
		{Key: "authz_project_narrowing", Type: FieldInt, Presence: PresenceConditional, Applicability: projectOnlyApplicability},
		{Key: "authz_unclassified", Type: FieldInt, Presence: PresenceConditional, Applicability: projectOnlyApplicability},
	},
}

const projectOnlyApplicability = "written when the caller's grant class is project_only"

// CohortDeniedByAuthorization is the Warn line of a cohort the caller's
// authorization emptied or cut.
var CohortDeniedByAuthorization = Event{
	ID:                 "falkorgraph.cohort_denied_by_authorization",
	Msg:                "context_fabric: cohort members denied by authorization",
	Level:              LevelWarn,
	Multiplicity:       MultiplicityZeroOrOnePerRequest,
	Attribution:        []string{"org_id"},
	BoundedAggregation: discoverContextAggregation,
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "count", Type: FieldInt, Presence: PresenceRequired},
	},
}

// CohortExactNameCensusGate is the Info line of the exact-name census
// admission decision.
var CohortExactNameCensusGate = Event{
	ID:                       "falkorgraph.cohort_exact_name_census_gate",
	Msg:                      "context_fabric: cohort exact-name census gate",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrOnePerRequest,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"org_id"},
	BoundedAggregation:       discoverContextAggregation,
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "admitted", Type: FieldBool, Presence: PresenceRequired},
		{Key: "basis", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: CohortExactNameCensusBasisVocabulary()},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: requestIDApplicability},
	},
}

// CohortKindBasisLine is the Info line of what decided the cohort kind, or
// what kept a cohort from being discovered, with the pool's truncation.
var CohortKindBasisLine = Event{
	ID:                       "falkorgraph.cohort_kind_basis",
	Msg:                      "context_fabric: cohort kind basis",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrOnePerRequest,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"org_id"},
	BoundedAggregation:       discoverContextAggregation,
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "member_kind", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: optionalSubjectKindTokens},
		{Key: "basis", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: CohortKindBasisLogVocabulary()},
		{Key: "discovered", Type: FieldBool, Presence: PresenceRequired},
		{Key: "pool_truncation", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: CohortPoolTruncationBasisLogVocabulary()},
		{Key: "pool_truncation_arms", Type: FieldString, Presence: PresenceRequired, Pattern: cohortPoolTruncationArmsPattern(), PatternExample: "fulltext,hop_walk"},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: requestIDApplicability},
	},
}

const kindCensusRanApplicability = "written when decision=ran"

// CohortKindCensus is the Info line of the kind-scoped census decision. The
// fetch fields ride only on a census that ran.
var CohortKindCensus = Event{
	ID:                       "falkorgraph.cohort_kind_census",
	Msg:                      "context_fabric: cohort kind census",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrOnePerRequest,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"org_id"},
	BoundedAggregation:       "at most one line per DiscoverContext call, and none when the census read failed (the Warn line stands in for it).",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "decision", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: CohortKindCensusDecisionLogVocabulary()},
		{Key: "member_kind", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: optionalSubjectKindTokens},
		{Key: "kinds", Type: FieldString, Presence: PresenceConditional, Applicability: kindCensusRanApplicability, ClosedVocabulary: contextFabricSubjectKindTokens},
		{Key: "pool_size", Type: FieldInt, Presence: PresenceConditional, Applicability: kindCensusRanApplicability},
		{Key: "pool_bound", Type: FieldInt, Presence: PresenceConditional, Applicability: kindCensusRanApplicability},
		{Key: "truncated", Type: FieldBool, Presence: PresenceConditional, Applicability: kindCensusRanApplicability},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: requestIDApplicability},
	},
}

// CohortKindCensusReadFailed is the Warn line of a kind-scoped census whose
// store read failed; DiscoverContext then returns the error.
var CohortKindCensusReadFailed = Event{
	ID:                       "falkorgraph.cohort_kind_census_read_failed",
	Msg:                      "context_fabric: cohort kind census",
	Level:                    LevelWarn,
	Multiplicity:             MultiplicityZeroOrOnePerRequest,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"org_id"},
	BoundedAggregation:       "at most one line per DiscoverContext call: the failed read ends the call.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "decision", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{CohortKindCensusReadFailedDecision}},
		{Key: "member_kind", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextFabricSubjectKindTokens},
		{Key: "kinds", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextFabricSubjectKindTokens},
		{Key: "pool_bound", Type: FieldInt, Presence: PresenceRequired},
		{Key: "error", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the read returned an error; the error's type name, never its message"},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: requestIDApplicability},
	},
}

// OwnershipDisclosureBounded is the Info line of owners left out of an
// ownership disclosure, by reason, and a cut read.
var OwnershipDisclosureBounded = Event{
	ID:                 "falkorgraph.ownership_disclosure_bounded",
	Msg:                "context_fabric: ownership disclosure bounded",
	Level:              LevelInfo,
	Multiplicity:       MultiplicityZeroOrOnePerRequest,
	Attribution:        []string{"org_id"},
	BoundedAggregation: "at most one line per DiscoverContext call that reads an anchor's owners, and only when an owner was left out or the read was cut.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "not_started", Type: FieldInt, Presence: PresenceRequired},
		{Key: "over_cap", Type: FieldInt, Presence: PresenceRequired},
		{Key: "unreadable", Type: FieldInt, Presence: PresenceRequired},
		{Key: "read_cut", Type: FieldBool, Presence: PresenceRequired},
	},
}

// UnknownRelationshipTypesDropped is the Warn line of candidate edges a read
// left out because their type is outside the closed relationship vocabulary.
// It carries no org or request id; the scope is the log it is read from.
var UnknownRelationshipTypesDropped = Event{
	ID:                 "falkorgraph.unknown_relationship_types_dropped",
	Msg:                "context_fabric: dropped relationship edge(s) with a type outside the closed vocabulary",
	Level:              LevelWarn,
	Multiplicity:       MultiplicityZeroOrOnePerRequest,
	Attribution:        []string{},
	BoundedAggregation: discoverContextAggregation,
	Fields: []Field{
		{Key: "count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "types", Type: FieldStringSlice, Presence: PresenceRequired},
	},
}

// SharedEdgeBudget is the Info line of how the shared edge budgets split
// across the subjects the edges were read for; counts only.
var SharedEdgeBudget = Event{
	ID:                 "falkorgraph.shared_edge_budget",
	Msg:                "context_fabric: shared edge budget",
	Level:              LevelInfo,
	Multiplicity:       MultiplicityZeroOrOnePerRequest,
	Attribution:        []string{"org_id"},
	BoundedAggregation: "at most one line per DiscoverContext call, and only when edges were read for two or more subjects or the question named an edge.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "graph_walk_version", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{contextfabric.GraphWalkVersion}},
		{Key: "origins", Type: FieldInt, Presence: PresenceRequired},
		{Key: "origins_with_admitted_paths", Type: FieldInt, Presence: PresenceRequired},
		{Key: "paths_admitted", Type: FieldInt, Presence: PresenceRequired},
		{Key: "edges_ranked", Type: FieldInt, Presence: PresenceRequired},
		{Key: "text_arm_candidates", Type: FieldInt, Presence: PresenceRequired},
		{Key: "text_arm_kept", Type: FieldInt, Presence: PresenceRequired},
		{Key: "question_named_edges", Type: FieldInt, Presence: PresenceRequired},
	},
}

// RemovedTeamLookupLoggedIDsMax is the most removed team ids one lookup line
// names: falkorgraph's maxLoggedRemovedTeams.
const RemovedTeamLookupLoggedIDsMax = 10

// RemovedTeamLookup is the Info line of the keyed read of which committed
// teams are removed at their source. It carries no org or request id; the
// scope is the log it is read from.
var RemovedTeamLookup = Event{
	ID:                 "falkorgraph.removed_team_lookup",
	Msg:                "context_fabric: removed team lookup",
	Level:              LevelInfo,
	Multiplicity:       MultiplicityZeroOrManyPerRequest,
	Attribution:        []string{},
	UnboundedReason:    "one line per graph read of committed teams, a DiscoverContext call or an answer reuse recheck, so the count follows the graph calls a turn makes.",
	BoundedAggregation: "one line per read of one or more committed teams; the ids it names are bounded.",
	Fields: []Field{
		{Key: "teams", Type: FieldInt, Presence: PresenceRequired},
		{Key: "removed", Type: FieldInt, Presence: PresenceRequired},
		{Key: "removed_ids", Type: FieldStringSlice, Presence: PresenceRequired, MaxItems: RemovedTeamLookupLoggedIDsMax},
	},
}
