package eventspec

import (
	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
)

// The graphrank lines below were written before they were declared: the
// comparison resolution lines, the census refusals, the team narrowing and
// handle census lines, the refused decision summary, and three Debug traces.
// Their closed values live here and graphrank's constants name them, so the
// producer and the declaration read one list.

// Comparison kind basis: why an admitted comparison resolves its operands under
// the kinds it does.
const (
	ComparisonKindBasisNone       = "none"
	ComparisonKindBasisStated     = "stated"
	ComparisonKindBasisExactLabel = "exact_label"
)

// Exact-label kind refusal: why the exact-label kind was not resolved for a
// bare-name pair; empty when it was resolved or not tried.
const (
	ExactLabelKindRefusalNoCensus     = "no_exact_name_census"
	ExactLabelKindRefusalCensusFailed = "census_failed"
	ExactLabelKindRefusalTruncated    = "census_truncated"
	ExactLabelKindRefusalSideNoMatch  = "side_no_exact_label"
	ExactLabelKindRefusalSideSeveral  = "side_several_exact_labels"
	ExactLabelKindRefusalMixedKinds   = "mixed_kinds"
)

// Operand slot outcome: what happened to one comparison operand.
const (
	OperandSlotResolved      = "resolved"
	OperandSlotNoCandidate   = "no_candidate"
	OperandSlotAmbiguous     = "ambiguous"
	OperandSlotWrongKind     = "wrong_kind"
	OperandSlotOverCommitted = "over_committed"
	OperandSlotScoped        = "scoped"
)

// Comparison decision at publication.
const (
	ComparisonDecisionPublished = "published"
	ComparisonDecisionHeld      = "held"
)

// Census link scope reason: why a work item census was not scoped by the keyed
// link read of the requested repositories.
const (
	CensusLinkScopeReadUnavailable    = "link_read_unavailable"
	CensusLinkScopeReadCut            = "link_read_cut"
	CensusLinkScopeSatisfiersUnlisted = "satisfiers_unlisted"
	CensusLinkScopeReadFailed         = "link_read_failed"
)

// Filtered census refusal: why a repository-filtered census result was refused
// by the caller's narrowing cross-check.
const (
	CensusFilteredRefusalNoIdentity       = "no_identity"
	CensusFilteredRefusalKeyedReadFailed  = "keyed_read_failed"
	CensusFilteredRefusalOutsideNarrowing = "outside_narrowing"
)

// ComparisonKindBasisVocabulary is the closed set of kind_basis values.
func ComparisonKindBasisVocabulary() []string {
	return []string{ComparisonKindBasisNone, ComparisonKindBasisStated, ComparisonKindBasisExactLabel}
}

// ExactLabelKindRefusalVocabulary is the closed set of kind_refusal values;
// the empty string is a pair whose kind was resolved or not tried.
func ExactLabelKindRefusalVocabulary() []string {
	return []string{"", ExactLabelKindRefusalNoCensus, ExactLabelKindRefusalCensusFailed, ExactLabelKindRefusalTruncated,
		ExactLabelKindRefusalSideNoMatch, ExactLabelKindRefusalSideSeveral, ExactLabelKindRefusalMixedKinds}
}

// OperandSlotOutcomeVocabulary is the closed set of operand slot outcomes.
func OperandSlotOutcomeVocabulary() []string {
	return []string{OperandSlotResolved, OperandSlotNoCandidate, OperandSlotAmbiguous, OperandSlotWrongKind, OperandSlotOverCommitted, OperandSlotScoped}
}

// ComparisonDecisionVocabulary is the closed set of comparison decisions.
func ComparisonDecisionVocabulary() []string {
	return []string{ComparisonDecisionPublished, ComparisonDecisionHeld}
}

// CensusLinkScopeReasonVocabulary is the closed set of link scope reasons.
func CensusLinkScopeReasonVocabulary() []string {
	return []string{CensusLinkScopeReadUnavailable, CensusLinkScopeReadCut, CensusLinkScopeSatisfiersUnlisted, CensusLinkScopeReadFailed}
}

// CensusFilteredRefusalVocabulary is the closed set of filtered census
// refusals.
func CensusFilteredRefusalVocabulary() []string {
	return []string{CensusFilteredRefusalNoIdentity, CensusFilteredRefusalKeyedReadFailed, CensusFilteredRefusalOutsideNarrowing}
}

// ComparisonOperandSlotsMax is the most operand slot lines one comparison
// writes: the comparison cut is a pair, and only an admitted or held pair
// writes slot lines.
const ComparisonOperandSlotsMax = 2

// CensusRegisteredKindsMax is the most census kinds one evidence round reads:
// the size of graphrank's census kind registry.
const CensusRegisteredKindsMax = 4

// ComparisonPolicy is the Info line written once when a comparison is
// dispatched, or when a bare-name pair's exact-label kind is refused.
var ComparisonPolicy = Event{
	ID:                 "graphrank.comparison_policy",
	Msg:                "context fabric comparison resolution policy",
	Level:              LevelInfo,
	Multiplicity:       MultiplicityZeroOrOnePerRequest,
	Attribution:        []string{"request_id"},
	BoundedAggregation: "at most one line per resolveSubjects call: at dispatch of an admitted or held pair, or on the exact-label refusal that keeps a pair out of the cut.",
	Fields: []Field{
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "admission", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.ComparisonAdmissionVocabulary()},
		{Key: "slot_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "question_search_suppressed", Type: FieldBool, Presence: PresenceRequired},
		{Key: "evidence_census_suppressed", Type: FieldBool, Presence: PresenceRequired},
		{Key: "candidate_budget", Type: FieldInt, Presence: PresenceRequired},
		{Key: "kind_basis", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: ComparisonKindBasisVocabulary()},
		{Key: "kind_refusal", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: ExactLabelKindRefusalVocabulary()},
	},
}

// OperandSlot is the Info line written once per operand of a dispatched pair.
var OperandSlot = Event{
	ID:                 "graphrank.operand_slot",
	Msg:                "context fabric operand slot resolution",
	Level:              LevelInfo,
	Multiplicity:       MultiplicityZeroOrManyPerRequest,
	Attribution:        []string{"request_id"},
	MaxLinesPerScope:   ComparisonOperandSlotsMax,
	BoundedAggregation: "one line per operand of an admitted or held pair, so at most two per resolveSubjects call.",
	Fields: []Field{
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "slot_position", Type: FieldInt, Presence: PresenceRequired},
		{Key: "slot_kind", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.SubjectKindLogVocabulary()},
		{Key: "term_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "candidate_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "committed_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "outcome", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: OperandSlotOutcomeVocabulary()},
		{Key: "receipt_bound", Type: FieldBool, Presence: PresenceRequired},
		{Key: "retrieval_degraded", Type: FieldBool, Presence: PresenceRequired},
		{Key: "search_limit", Type: FieldInt, Presence: PresenceRequired},
	},
}

// ComparisonReceiptBinding is the Info line of how a dispatched pair bound the
// selections the caller carried; a held pair writes it as a measured zero.
var ComparisonReceiptBinding = Event{
	ID:                 "graphrank.comparison_receipt_binding",
	Msg:                "context fabric comparison receipt binding",
	Level:              LevelInfo,
	Multiplicity:       MultiplicityZeroOrOnePerRequest,
	Attribution:        []string{"request_id"},
	BoundedAggregation: "at most one line per resolveSubjects call: once per dispatched pair.",
	Fields: []Field{
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "receipts_considered", Type: FieldInt, Presence: PresenceRequired},
		{Key: "bound_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "unbound_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "bound_slot_positions", Type: FieldIntSlice, Presence: PresenceRequired, MaxItems: ComparisonOperandSlotsMax},
	},
}

// ComparisonDecision is the Info line written once at publication of a
// dispatched pair.
var ComparisonDecision = Event{
	ID:                 "graphrank.comparison_decision",
	Msg:                "context fabric comparison decision",
	Level:              LevelInfo,
	Multiplicity:       MultiplicityZeroOrOnePerRequest,
	Attribution:        []string{"request_id"},
	BoundedAggregation: "at most one line per resolveSubjects call: once per dispatched pair, at publication.",
	Fields: []Field{
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "decision", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: ComparisonDecisionVocabulary()},
		{Key: "published_committed", Type: FieldInt, Presence: PresenceRequired},
		{Key: "unbound_receipts", Type: FieldInt, Presence: PresenceRequired},
		{Key: "retrieval_degraded", Type: FieldBool, Presence: PresenceRequired},
	},
}

// CensusLinkScopeUnread is the Warn line of a work item census the keyed link
// read could not scope to the requested repositories.
var CensusLinkScopeUnread = Event{
	ID:                 "graphrank.census_link_scope_unread",
	Msg:                "context fabric census: the work item census was not scoped by the keyed link read of the requested repository scope",
	Level:              LevelWarn,
	Multiplicity:       MultiplicityZeroOrOnePerRequest,
	Attribution:        []string{"request_id"},
	BoundedAggregation: "at most one line per resolveSubjects call: the evidence round runs at most once and reads the work item kind at most once.",
	Fields: []Field{
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "reason", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: CensusLinkScopeReasonVocabulary()},
	},
}

// CensusFilteredRefused is the Error line of a repository-filtered census
// result the caller's narrowing cross-check refused.
var CensusFilteredRefused = Event{
	ID:                 "graphrank.census_filtered_refused",
	Msg:                "context fabric census: filtered census refused by the caller repository narrowing cross-check",
	Level:              LevelError,
	Multiplicity:       MultiplicityZeroOrManyPerRequest,
	Attribution:        []string{"request_id"},
	MaxLinesPerScope:   CensusRegisteredKindsMax,
	BoundedAggregation: "at most one line per census kind the evidence round reads, and it reads each registered kind at most once.",
	Fields: []Field{
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "kind", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.SubjectKindLogVocabulary()},
		{Key: "refusal", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: CensusFilteredRefusalVocabulary()},
	},
}

// TeamHandleRepositoriesUnread is the Warn line of a handle named beside a team
// whose owned repositories could not be read.
var TeamHandleRepositoriesUnread = Event{
	ID:                 "graphrank.team_handle_repositories_unread",
	Msg:                "context fabric census: the repositories of the team named beside a handle could not be read",
	Level:              LevelWarn,
	Multiplicity:       MultiplicityZeroOrOnePerRequest,
	Attribution:        []string{"request_id"},
	BoundedAggregation: "at most one line per resolveSubjects call: one handle beside one committed team is read once.",
	Fields: []Field{
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "kind", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.SubjectKindLogVocabulary()},
	},
}

// TeamHandleRepositoriesCut is the Info line of a handle named beside a team
// that owns more repositories than one read takes.
var TeamHandleRepositoriesCut = Event{
	ID:                 "graphrank.team_handle_repositories_cut",
	Msg:                "context fabric census: the team named beside a handle owns more repositories than one read takes, so the handle was not read",
	Level:              LevelInfo,
	Multiplicity:       MultiplicityZeroOrOnePerRequest,
	Attribution:        []string{"request_id"},
	BoundedAggregation: "at most one line per resolveSubjects call: one handle beside one committed team is read once.",
	Fields: []Field{
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "kind", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.SubjectKindLogVocabulary()},
		{Key: "repositories_read", Type: FieldInt, Presence: PresenceRequired},
		{Key: "limit", Type: FieldInt, Presence: PresenceRequired},
	},
}

// TeamNarrowingCandidatesUndecided is the Warn line of a team narrowing whose
// ownership read failed for the candidates; the offers stay as they were.
var TeamNarrowingCandidatesUndecided = Event{
	ID:                 "graphrank.team_narrowing_candidates_undecided",
	Msg:                "context fabric resolution: the team narrowing could not decide the candidates; offers are not narrowed",
	Level:              LevelWarn,
	Multiplicity:       MultiplicityZeroOrOnePerRequest,
	Attribution:        []string{"request_id"},
	BoundedAggregation: "at most one line per resolveSubjects call: the pool is narrowed once.",
	Fields: []Field{
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
	},
}

// TeamNarrowingPoolNarrowed is the Debug line of the candidates outside the
// requested teams that left the pool.
var TeamNarrowingPoolNarrowed = Event{
	ID:                 "graphrank.team_narrowing_pool_narrowed",
	Msg:                "context fabric resolution: candidates outside the requested teams left the pool as scope",
	Level:              LevelDebug,
	Multiplicity:       MultiplicityZeroOrOnePerRequest,
	Attribution:        []string{"request_id"},
	BoundedAggregation: "at most one line per resolveSubjects call: the pool is narrowed once.",
	Fields: []Field{
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "dropped", Type: FieldInt, Presence: PresenceRequired},
		{Key: "kept", Type: FieldInt, Presence: PresenceRequired},
	},
}

// TeamNarrowingOffersUndecided is the Warn line of a team narrowing whose
// ownership read failed for the offer-only finds; they stay as they were.
var TeamNarrowingOffersUndecided = Event{
	ID:                 "graphrank.team_narrowing_offers_undecided",
	Msg:                "context fabric resolution: the team narrowing could not decide the offer-only finds; they are not narrowed",
	Level:              LevelWarn,
	Multiplicity:       MultiplicityZeroOrOnePerRequest,
	Attribution:        []string{"request_id"},
	BoundedAggregation: "at most one line per resolveSubjects call: the offer inputs are narrowed once.",
	Fields: []Field{
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
	},
}

// DecisionSummaryRefused is the Error line written in place of the decision
// summary when its typed value was not built by the generated constructor, or
// carries another request id than the trace event.
var DecisionSummaryRefused = Event{
	ID:                       "graphrank.decision_summary_refused",
	Msg:                      "context fabric resolution trace: decision summary construction refused",
	Level:                    LevelError,
	Multiplicity:             MultiplicityZeroOrOnePerRequest,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "at most one line per resolveSubjects call: it stands in for the one decision summary.",
	Fields: []Field{
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "stage", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"decision_summary"}},
		{Key: "typed_request_id", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the typed summary was constructed but carries another request id than the trace event"},
	},
}

// RankedCutCandidate is the Debug line of one candidate's place at the ranked
// cut; the Info summary of the pass is RankedCutSummary.
var RankedCutCandidate = Event{
	ID:                 "graphrank.ranked_cut",
	Msg:                "context fabric resolution trace: ranked cut",
	Level:              LevelDebug,
	Multiplicity:       MultiplicityZeroOrManyPerRequest,
	Attribution:        []string{"request_id"},
	UnboundedReason:    "one line per candidate the ranked cut orders in each pass, so the count follows the retrieved pool and the passes a resolution runs, which the request does not fix.",
	BoundedAggregation: "one line per ordered candidate per pass, at Debug; the pass's Info summary carries the candidate count.",
	Fields: []Field{
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "stage", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"ranked_cut"}},
		{Key: "subject_kind", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.SubjectKindLogVocabulary()},
		{Key: "subject_canonical_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "rank", Type: FieldInt, Presence: PresenceRequired},
		{Key: "survived", Type: FieldBool, Presence: PresenceRequired},
		{Key: "coverage_bypass", Type: FieldBool, Presence: PresenceRequired},
	},
}

// UnknownTraceStage is the Debug line of a trace event whose stage the tracer
// has no case for. Every stage production traces has a case, so the line marks
// a stage added without one.
var UnknownTraceStage = Event{
	ID:                 "graphrank.unknown_trace_stage",
	Msg:                "context fabric resolution trace: unknown stage",
	Level:              LevelDebug,
	Multiplicity:       MultiplicityZeroOrManyPerRequest,
	Attribution:        []string{"request_id"},
	UnboundedReason:    "one line per trace event of a stage the tracer has no case for; the count follows the producer that traces it, not the request.",
	BoundedAggregation: "none expected: every stage production traces has a case.",
	Fields: []Field{
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "stage", Type: FieldString, Presence: PresenceRequired},
	},
}

// RawRetrievalSignal is the Debug line of one retrieved candidate's raw match
// signals, for measurement.
var RawRetrievalSignal = Event{
	ID:                       "graphrank.raw_retrieval_signal",
	Msg:                      "context fabric raw retrieval signal",
	Level:                    LevelDebug,
	Multiplicity:             MultiplicityZeroOrManyPerRequest,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	UnboundedReason:          "one line per retrieved candidate observed, so the count follows the retrieval, which the request does not fix.",
	BoundedAggregation:       "one line per observed candidate, at Debug.",
	Fields: []Field{
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "subject_key", Type: FieldString, Presence: PresenceRequired},
		{Key: "mechanism", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.CommitWinningMechanismVocabulary()},
		{Key: "vector_similarity", Type: FieldFloat, Presence: PresenceConditional, Applicability: "written when the candidate carries a vector similarity"},
		{Key: "lexical_matched_terms", Type: FieldInt, Presence: PresenceConditional, Applicability: "written when the candidate carries a lexical matched term count"},
		{Key: "lexical_term_count", Type: FieldInt, Presence: PresenceConditional, Applicability: "written when the candidate carries a lexical term count"},
	},
}
