package eventspec

import (
	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
)

// The engine's group read stage, budget lever, fact retention and offer
// phrasing lines. Each per-request bound below is the number of the engine's
// call sites of the line's recording function times passesPerRequest;
// bound_pins_test.go (package contextfabric_test) recomputes each one from the
// package source.
const (
	// cohort group read: 1 recordCohortGroupRead call site.
	cohortGroupReadMaxLines = 1 * passesPerRequest
	// plan group axis collapsed: 1 recordPlanGroupAxisCollapsed call site.
	planGroupAxisCollapsedMaxLines = 1 * passesPerRequest
	// cohort member allowance: 1 recordCohortMemberAllowance call site.
	cohortMemberAllowanceMaxLines = 1 * passesPerRequest
	// fact row truncation: 3 recordFactRowTruncation call sites.
	factRowTruncationMaxLines = 3 * passesPerRequest
	// claim depth narrowing: 4 recordClaimDepthNarrowing call sites.
	claimDepthNarrowingMaxLines = 4 * passesPerRequest
	// path drop: 3 recordPathDrop and 1 recordServedPathDrop call sites.
	pathDropMaxLines = 4 * passesPerRequest
	// member cut: 1 recordMemberCut and 1 publishMemberCut call site.
	memberCutMaxLines = 2 * passesPerRequest
	// fact retention: 3 recordFactRetention call sites.
	factRetentionMaxLines = 3 * passesPerRequest
)

// leverFields are the fields every budget lever line opens with.
func leverFields() []Field {
	return []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "family", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.QuestionFamilyLogVocabulary()},
		{Key: "stage", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.PlanNarrowingStageVocabulary()},
		{Key: "pass", Type: FieldInt, Presence: PresenceRequired},
		{Key: "axis", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.BudgetOverrunOrNoneLogVocabulary()},
	}
}

func withRequestID(fields ...Field) []Field {
	return append(fields, Field{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: requestIDApplicability})
}

// CohortGroupRead is the Info line of the cohort group read stage: the groups
// proposed, admitted and denied, whether the group read was issued or refused
// and why, the facts it returned, dropped, capped and merged, how the groups
// were authorized, and what the served document discloses about the read.
var CohortGroupRead = Event{
	ID:                       "contextfabric.cohort_group_read",
	Msg:                      "context fabric cohort group read",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrManyPerRequest,
	MaxLinesPerScope:         cohortGroupReadMaxLines,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "one line per group read stage a pass runs: one call site, at most once per pass.",
	Fields: withRequestID(
		Field{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		Field{Key: "family", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.QuestionFamilyLogVocabulary()},
		Field{Key: "group_kind", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.SubjectKindLogVocabulary()},
		Field{Key: "groups_proposed", Type: FieldInt, Presence: PresenceRequired},
		Field{Key: "groups_admitted", Type: FieldInt, Presence: PresenceRequired},
		Field{Key: "groups_denied", Type: FieldInt, Presence: PresenceRequired},
		Field{Key: "contract_bound", Type: FieldInt, Presence: PresenceRequired},
		Field{Key: "group_read_issued", Type: FieldBool, Presence: PresenceRequired},
		Field{Key: "group_read_refused", Type: FieldBool, Presence: PresenceRequired},
		Field{Key: "group_read_refusal", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.GroupReadRefusalLogVocabulary()},
		Field{Key: "group_facts_returned", Type: FieldInt, Presence: PresenceRequired},
		Field{Key: "group_facts_unadmitted_dropped", Type: FieldInt, Presence: PresenceRequired},
		Field{Key: "group_facts_cap_omitted", Type: FieldInt, Presence: PresenceRequired},
		Field{Key: "group_facts_merged", Type: FieldInt, Presence: PresenceRequired},
		Field{Key: "fact_bundle_cap", Type: FieldInt, Presence: PresenceRequired},
		Field{Key: "authorization_batches", Type: FieldInt, Presence: PresenceRequired},
		Field{Key: "authorization_batch_size", Type: FieldInt, Presence: PresenceRequired},
		Field{Key: "group_read_disclosure", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.GroupReadDisclosureLogVocabulary()},
	),
}

// PlanGroupAxisCollapsed is the Info line of the plan seam's refusal of a group
// axis whose group and member kinds collapsed into one.
var PlanGroupAxisCollapsed = Event{
	ID:                       "contextfabric.plan_group_axis_collapsed",
	Msg:                      "context fabric plan group axis collapsed",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrManyPerRequest,
	MaxLinesPerScope:         planGroupAxisCollapsedMaxLines,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "one line per plan whose group axis collapsed: one call site, at most once per pass.",
	Fields: withRequestID(
		Field{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		Field{Key: "family", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.QuestionFamilyLogVocabulary()},
		Field{Key: "seam", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"plan"}},
		Field{Key: "group_kind", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.ClosedKindTokenVocabulary()},
		Field{Key: "member_kind", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.ClosedKindTokenVocabulary()},
		Field{Key: "failed_invariant", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: append([]string{"unclassified"}, frameInvariantTokens()...)},
		Field{Key: "failed_phase", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: append([]string{""}, frameValidationPhaseTokens...)},
		Field{Key: "failure_detail", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: append([]string{""}, frameFailureDetailTokens...)},
		// frame_gate: open for the reason FrameValidation's own frame_gate is.
		Field{Key: "frame_gate", Type: FieldString, Presence: PresenceRequired},
		Field{Key: "refusal_basis", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.RefusalBasisLogVocabulary()},
	),
}

// GroupReadCoverageState is the Info line of one read's observation of one
// coverage source, written before the two reads' coverage is folded.
var GroupReadCoverageState = Event{
	ID:                       "contextfabric.group_read_coverage_state",
	Msg:                      "context fabric group read coverage state",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrManyPerRequest,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	UnboundedReason:          "one line per coverage source each of the two reads observed, so the count follows the fact kinds the plan reads, which the request does not fix.",
	BoundedAggregation:       "one line per coverage source of the member read and of the group read, on a turn that issued the group read.",
	Fields: withRequestID(
		Field{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		Field{Key: "family", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.QuestionFamilyLogVocabulary()},
		Field{Key: "group_kind", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.SubjectKindLogVocabulary()},
		Field{Key: "read", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.GroupReadArmLogVocabulary()},
		// source: open, a coverage source name the fact reads publish.
		Field{Key: "source", Type: FieldString, Presence: PresenceRequired},
		Field{Key: "source_state", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.SourceStateLogVocabulary()},
	),
}

// CohortMemberAllowance is the Info line of the cohort member allowance the
// item budget admits, whether it was clamped, and the members before and after.
var CohortMemberAllowance = Event{
	ID:                       "contextfabric.cohort_member_allowance",
	Msg:                      "context fabric cohort member allowance",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrManyPerRequest,
	MaxLinesPerScope:         cohortMemberAllowanceMaxLines,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "one line per turn that has a cohort: one call site, at most once per pass.",
	Fields: withRequestID(
		Field{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		Field{Key: "family", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.QuestionFamilyLogVocabulary()},
		Field{Key: "group_kind", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.SubjectKindLogVocabulary()},
		Field{Key: "max_items", Type: FieldInt, Presence: PresenceRequired},
		Field{Key: "synthesis_headroom", Type: FieldInt, Presence: PresenceRequired},
		Field{Key: "member_allowance", Type: FieldInt, Presence: PresenceRequired},
		Field{Key: "allowance_clamped", Type: FieldBool, Presence: PresenceRequired},
		Field{Key: "groups", Type: FieldInt, Presence: PresenceRequired},
		Field{Key: "members_before", Type: FieldInt, Presence: PresenceRequired},
		Field{Key: "members_after", Type: FieldInt, Presence: PresenceRequired},
	),
}

// FactRowTruncation is the Info line of one application of the byte-axis fact
// row lever: the document and rows before and after, which tables were
// truncated and how, and whether the lever served or why it declined.
var FactRowTruncation = Event{
	ID:                       "contextfabric.fact_row_truncation",
	Msg:                      "context fabric fact row truncation",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrManyPerRequest,
	MaxLinesPerScope:         factRowTruncationMaxLines,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "one line per application of the lever: three call sites, each at most once per pass.",
	Fields: withRequestID(append(leverFields(),
		Field{Key: "max_serialized_bytes", Type: FieldInt, Presence: PresenceRequired},
		Field{Key: "bytes_before", Type: FieldInt, Presence: PresenceRequired},
		Field{Key: "bytes_after", Type: FieldInt, Presence: PresenceRequired},
		Field{Key: "row_bytes", Type: FieldInt, Presence: PresenceRequired},
		Field{Key: "rows_dominate", Type: FieldBool, Presence: PresenceRequired},
		Field{Key: "rows_before", Type: FieldInt, Presence: PresenceRequired},
		Field{Key: "rows_after", Type: FieldInt, Presence: PresenceRequired},
		Field{Key: "rows_dropped", Type: FieldInt, Presence: PresenceRequired},
		Field{Key: "per_table_cap", Type: FieldInt, Presence: PresenceRequired},
		Field{Key: "tables_truncated", Type: FieldInt, Presence: PresenceRequired},
		Field{Key: "tables_newest_days", Type: FieldInt, Presence: PresenceRequired},
		Field{Key: "tables_highest_rank", Type: FieldInt, Presence: PresenceRequired},
		Field{Key: "tables_source_prefix", Type: FieldInt, Presence: PresenceRequired},
		Field{Key: "tables_series_undated", Type: FieldInt, Presence: PresenceRequired},
		Field{Key: "tables_ranking_unscored", Type: FieldInt, Presence: PresenceRequired},
		Field{Key: "tables_distribution_withheld", Type: FieldInt, Presence: PresenceRequired},
		Field{Key: "tables_repository_flow_withheld", Type: FieldInt, Presence: PresenceRequired},
		Field{Key: "served", Type: FieldBool, Presence: PresenceRequired},
		Field{Key: "declined", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.FactRowTruncationDeclinedVocabulary()},
		Field{Key: "outcome_rows_evicted", Type: FieldInt, Presence: PresenceRequired},
	)...),
}

// ClaimDepthNarrowing is the Info line of one application of the item-axis
// claim depth lever.
var ClaimDepthNarrowing = Event{
	ID:                       "contextfabric.claim_depth_narrowing",
	Msg:                      "context fabric claim depth narrowing",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrManyPerRequest,
	MaxLinesPerScope:         claimDepthNarrowingMaxLines,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "one line per application of the lever: four call sites, each at most once per pass.",
	Fields: withRequestID(append(leverFields(),
		Field{Key: "max_items", Type: FieldInt, Presence: PresenceRequired},
		Field{Key: "items_before", Type: FieldInt, Presence: PresenceRequired},
		Field{Key: "items_after", Type: FieldInt, Presence: PresenceRequired},
		Field{Key: "members", Type: FieldInt, Presence: PresenceRequired},
		Field{Key: "claims_before", Type: FieldInt, Presence: PresenceRequired},
		Field{Key: "claims_after", Type: FieldInt, Presence: PresenceRequired},
		Field{Key: "claims_dropped", Type: FieldInt, Presence: PresenceRequired},
		Field{Key: "claims_cited", Type: FieldInt, Presence: PresenceRequired},
		Field{Key: "per_member_cap", Type: FieldInt, Presence: PresenceRequired},
		Field{Key: "served", Type: FieldBool, Presence: PresenceRequired},
		Field{Key: "declined", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.ClaimDepthDeclinedVocabulary()},
		Field{Key: "outcome_rows_evicted", Type: FieldInt, Presence: PresenceRequired},
	)...),
}

// PathDrop is the Info line of one application of the path drop lever.
var PathDrop = Event{
	ID:                       "contextfabric.path_drop",
	Msg:                      "context fabric path drop",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrManyPerRequest,
	MaxLinesPerScope:         pathDropMaxLines,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "one line per application of the lever: four call sites, each at most once per pass.",
	Fields: withRequestID(append(leverFields(),
		Field{Key: "max_serialized_bytes", Type: FieldInt, Presence: PresenceRequired},
		Field{Key: "bytes_before", Type: FieldInt, Presence: PresenceRequired},
		Field{Key: "bytes_after", Type: FieldInt, Presence: PresenceRequired},
		Field{Key: "minimum_bytes", Type: FieldInt, Presence: PresenceRequired},
		Field{Key: "paths_before", Type: FieldInt, Presence: PresenceRequired},
		Field{Key: "paths_after", Type: FieldInt, Presence: PresenceRequired},
		Field{Key: "paths_dropped", Type: FieldInt, Presence: PresenceRequired},
		Field{Key: "cited_paths_dropped", Type: FieldInt, Presence: PresenceRequired},
		Field{Key: "per_table_cap", Type: FieldInt, Presence: PresenceRequired},
		// dropped_path_ids: open, the ids of the relationship paths the lever dropped.
		Field{Key: "dropped_path_ids", Type: FieldStringSlice, Presence: PresenceRequired},
		Field{Key: "served", Type: FieldBool, Presence: PresenceRequired},
		Field{Key: "declined", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.PathDropDeclinedVocabulary()},
		Field{Key: "outcome_rows_evicted", Type: FieldInt, Presence: PresenceRequired},
	)...),
}

// MemberCut is the Info line of one member cut decision.
var MemberCut = Event{
	ID:                       "contextfabric.member_cut",
	Msg:                      "context fabric member cut",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrManyPerRequest,
	MaxLinesPerScope:         memberCutMaxLines,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "one line per member cut decision: the attempt and its publication, each at most once per pass.",
	Fields: withRequestID(append(leverFields(),
		Field{Key: "item_budget", Type: FieldInt, Presence: PresenceRequired},
		Field{Key: "items_before", Type: FieldInt, Presence: PresenceRequired},
		Field{Key: "listed", Type: FieldInt, Presence: PresenceRequired},
		Field{Key: "uncited", Type: FieldInt, Presence: PresenceRequired},
		Field{Key: "kept", Type: FieldInt, Presence: PresenceRequired},
		Field{Key: "need", Type: FieldInt, Presence: PresenceRequired},
		Field{Key: "keep_by", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.MemberCutKeepBasisLogVocabulary()},
		Field{Key: "basis", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.NarrowingBasisLogVocabulary()},
		Field{Key: "recomposed", Type: FieldBool, Presence: PresenceRequired},
		Field{Key: "served", Type: FieldBool, Presence: PresenceRequired},
		Field{Key: "declined", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.MemberCutDeclinedVocabulary()},
	)...),
}

// FactRetention is the Info line of one fact retention decision: the facts
// before and after, the members, groups and anchors whose facts were dropped
// or kept, and the anchors by id.
var FactRetention = Event{
	ID:                       "contextfabric.fact_retention",
	Msg:                      "context fabric fact retention",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrManyPerRequest,
	MaxLinesPerScope:         factRetentionMaxLines,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "one line per retention decision: three call sites, each at most once per pass.",
	Fields: withRequestID(
		Field{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		Field{Key: "family", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.QuestionFamilyLogVocabulary()},
		Field{Key: "group_kind", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.SubjectKindLogVocabulary()},
		Field{Key: "stage", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.PlanNarrowingStageVocabulary()},
		Field{Key: "facts_before", Type: FieldInt, Presence: PresenceRequired},
		Field{Key: "facts_after", Type: FieldInt, Presence: PresenceRequired},
		Field{Key: "dropped_members", Type: FieldInt, Presence: PresenceRequired},
		Field{Key: "dropped_groups", Type: FieldInt, Presence: PresenceRequired},
		Field{Key: "retained_groups", Type: FieldInt, Presence: PresenceRequired},
		Field{Key: "group_rule_applied", Type: FieldBool, Presence: PresenceRequired},
		Field{Key: "anchors", Type: FieldInt, Presence: PresenceRequired},
		// anchor_ids, dropped_anchor_ids: open, "<kind>/<canonical id>" of the committed subjects.
		Field{Key: "anchor_ids", Type: FieldStringSlice, Presence: PresenceRequired},
		Field{Key: "anchor_facts_retained", Type: FieldInt, Presence: PresenceRequired},
		Field{Key: "anchor_facts_dropped", Type: FieldInt, Presence: PresenceRequired},
		Field{Key: "dropped_anchor_ids", Type: FieldStringSlice, Presence: PresenceRequired},
	),
}

// OfferPhrasingGuardDecision is the Info line of the offer phrasing guard's
// verdict, written once per phrasing call on every path, the call that found
// no runtime included.
var OfferPhrasingGuardDecision = Event{
	ID:                 "contextfabric.offer_phrasing_guard_decision",
	Msg:                "context fabric offer phrasing guard decision",
	Level:              LevelInfo,
	Multiplicity:       MultiplicityZeroOrOnePerRequest,
	Attribution:        []string{"request_id"},
	BoundedAggregation: "at most one line per investigation: one per Phrase call, and the engine phrases offers at most once per turn.",
	Fields: []Field{
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "operation", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.ModelOperationLogVocabulary()},
		{Key: "model_outcome", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: modelReceiptOutcomeTokens()},
		{Key: "guard_outcome", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.OfferPhrasingOutcomeVocabulary()},
		{Key: "phrasings_applied", Type: FieldInt, Presence: PresenceRequired},
		{Key: "offers_in", Type: FieldInt, Presence: PresenceRequired},
	},
}

// OfferPhrasingReceiptSinkFailed is the Warn line of a phrasing call whose
// model receipt the receipt sink did not record.
var OfferPhrasingReceiptSinkFailed = Event{
	ID:                 "contextfabric.offer_phrasing_receipt_sink_failed",
	Msg:                "context fabric offer phrasing receipt sink failed",
	Level:              LevelWarn,
	Multiplicity:       MultiplicityZeroOrOnePerRequest,
	Attribution:        []string{"request_id"},
	BoundedAggregation: "at most one line per investigation: one per Phrase call whose receipt the sink refused.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "operation", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.ModelOperationLogVocabulary()},
	},
}
