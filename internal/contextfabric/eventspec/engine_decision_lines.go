package eventspec

import (
	"fmt"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	contractsv1 "github.com/full-chaos/dev-health-acr/internal/contracts/v1"
)

// The engine decision lines below were written before they were declared.
// Their closed values read the producer's own vocabularies in contextfabric.
// Lines written to the default logger carry no request id; their certify
// scope is the organization when they name one, else the log they are read
// from.

const engineUnboundedReason = "one line per pass, retry, composition or evaluated requirement that reaches the producer, so the count follows the passes and retries a turn runs, which the request does not fix."

// WithheldScoreLoggedFieldsMax is the most withheld score fields one line
// names, as field_<n> and drivers_table_<n>.
const WithheldScoreLoggedFieldsMax = 8

func withheldScoreFields() []Field {
	var fields []Field
	for index := range WithheldScoreLoggedFieldsMax {
		applicability := fmt.Sprintf("written when the line withholds more than %d score fields", index)
		fields = append(fields,
			Field{Key: fmt.Sprintf("field_%d", index), Type: FieldString, Presence: PresenceConditional, Applicability: applicability},
			Field{Key: fmt.Sprintf("drivers_table_%d", index), Type: FieldString, Presence: PresenceConditional, Applicability: applicability})
	}
	return fields
}

func ungroundedDroppedFields() []Field {
	var fields []Field
	for _, reason := range contextfabric.SynthesisRejectionReasonLogVocabulary() {
		fields = append(fields, Field{Key: "dropped_" + reason, Type: FieldInt, Presence: PresenceConditional, Applicability: "written when the answer dropped an item for this reason"})
	}
	return fields
}

func optionalTokens(values []string) []string { return append([]string{""}, values...) }

// NarrowingRetryLostDeadline is the Info line of a narrowing retry that lost
// the deadline race while the request still had its tail.
var NarrowingRetryLostDeadline = Event{
	ID:                 "contextfabric.narrowing_retry_lost_deadline",
	Msg:                "context fabric narrowing retry lost the deadline",
	Level:              LevelInfo,
	Multiplicity:       MultiplicityZeroOrOnePerRequest,
	Attribution:        []string{"org_id"},
	BoundedAggregation: "at most one line per investigation: the narrowing retry runs at most once.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "overrun", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.BudgetOverrunOrNoneLogVocabulary()},
		{Key: "members_before", Type: FieldInt, Presence: PresenceRequired},
		{Key: "members_after", Type: FieldInt, Presence: PresenceRequired},
		{Key: "facts_only_served", Type: FieldBool, Presence: PresenceRequired},
		{Key: "facts_only_declined", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.FactsOnlyDeclinedLogVocabulary()},
	},
}

func readOriginStateEvent(id string, level Level, aggregation string, fields ...Field) Event {
	return Event{
		ID:                 id,
		Msg:                "",
		Level:              level,
		Multiplicity:       MultiplicityZeroOrManyPerRequest,
		Attribution:        []string{},
		UnboundedReason:    "one line per fact kind or observation the origin state fold drops, so the count follows the kinds and sources the two reads observed, which the request does not fix.",
		BoundedAggregation: aggregation,
		Fields:             fields,
	}
}

func withMsg(event Event, msg string) Event {
	event.Msg = msg
	return event
}

// ReadOriginStateSkippedNotAFactRead is the Debug line of a read observation
// that is not a fact read, dropped before the origin state fold.
var ReadOriginStateSkippedNotAFactRead = withMsg(readOriginStateEvent("contextfabric.read_origin_state_skipped_not_a_fact_read", LevelDebug,
	"one line per non-fact observation of either read, at Debug.",
	Field{Key: "side", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"member", "group"}},
	Field{Key: "origin_kind", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.SubjectKindLogVocabulary()},
	Field{Key: "source", Type: FieldString, Presence: PresenceRequired},
	Field{Key: "reason", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"not_a_fact_read"}},
), "context fabric read origin state skipped an observation")

// ReadOriginStateContractRefused is the Warn line of an origin state row the
// contract refused. Its side key carries the origin kind, as written.
var ReadOriginStateContractRefused = withMsg(readOriginStateEvent("contextfabric.read_origin_state_contract_refused", LevelWarn,
	"one line per origin state row the contract refused.",
	Field{Key: "side", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.SubjectKindLogVocabulary()},
	Field{Key: "origin_kind", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.SubjectKindLogVocabulary()},
	Field{Key: "source", Type: FieldString, Presence: PresenceRequired},
	Field{Key: "fact_kind", Type: FieldString, Presence: PresenceRequired},
	Field{Key: "source_state", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: optionalTokens(contextfabric.SourceStateLogVocabulary())},
	Field{Key: "reason", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"contract_refused"}},
	Field{Key: "error", Type: FieldString, Presence: PresenceRequired},
), "context fabric read origin state skipped an observation")

// ReadOriginStateNoServedSource is the Warn line of a differing fact kind the
// served document publishes no source for.
var ReadOriginStateNoServedSource = withMsg(readOriginStateEvent("contextfabric.read_origin_state_no_served_source", LevelWarn,
	"one line per differing fact kind with no served source.",
	Field{Key: "fact_kind", Type: FieldString, Presence: PresenceRequired},
	Field{Key: "reason", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"no_served_source"}},
), "context fabric read origin state has no served source to differ from")

// ReadOriginStateUnrootedRead is the Warn line of a differing read that has
// no root kind to name it by.
var ReadOriginStateUnrootedRead = withMsg(readOriginStateEvent("contextfabric.read_origin_state_unrooted_read", LevelWarn,
	"one line per differing fact kind whose read has no root kind.",
	Field{Key: "fact_kind", Type: FieldString, Presence: PresenceRequired},
	Field{Key: "source_state", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: optionalTokens(contextfabric.SourceStateLogVocabulary())},
	Field{Key: "reason", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"unrooted_read"}},
), "context fabric read origin state could not name the read that differs")

func engineEvent(id, msg string, level Level, attribution []string, aggregation string, fields ...Field) Event {
	return Event{
		ID:                 id,
		Msg:                msg,
		Level:              level,
		Multiplicity:       MultiplicityZeroOrManyPerRequest,
		Attribution:        attribution,
		UnboundedReason:    engineUnboundedReason,
		BoundedAggregation: aggregation,
		Fields:             fields,
	}
}

// requestEvent is an engine line written through the engine telemetry: its
// request id rides on the line when the context carries one.
func requestEvent(event Event) Event {
	event.Attribution = []string{"request_id"}
	event.RequiredOnlyConstruction = true
	event.Fields = withRequestID(event.Fields...)
	return event
}

var orgIDField = Field{Key: "org_id", Type: FieldString, Presence: PresenceRequired}

// CoverageEntriesOverBound is the Warn line of a coverage cap that left the
// last degrading entries out.
var CoverageEntriesOverBound = engineEvent("contextfabric.coverage_entries_over_bound",
	"context_fabric: coverage entries over the bound, degrading entries left out", LevelWarn, []string{},
	"one line per coverage cap that dropped a degrading entry.",
	Field{Key: "degrading_dropped", Type: FieldInt, Presence: PresenceRequired},
	Field{Key: "degrading_kept", Type: FieldInt, Presence: PresenceRequired},
	Field{Key: "protected", Type: FieldInt, Presence: PresenceRequired},
)

// ClientSynthesisInputBoundPass is the Debug line of one reduction pass of a
// synthesis input over its byte bound.
var ClientSynthesisInputBoundPass = engineEvent("contextfabric.client_synthesis_input_bound_pass",
	"context_fabric: client synthesis input bound pass", LevelDebug, []string{},
	"one line per reduction pass, at Debug.",
	Field{Key: "pass", Type: FieldInt, Presence: PresenceRequired},
	Field{Key: "facts_before", Type: FieldInt, Presence: PresenceRequired},
	Field{Key: "facts_after", Type: FieldInt, Presence: PresenceRequired},
	Field{Key: "overflow_bytes", Type: FieldInt, Presence: PresenceRequired},
	Field{Key: "max_bytes", Type: FieldInt, Presence: PresenceRequired},
	Field{Key: "reduced", Type: FieldBool, Presence: PresenceRequired},
)

// DerivedNumberPhrasing is the Info line of one stored answer's derived
// number measure: the result id and three counts, never a sentence.
var DerivedNumberPhrasing = requestEvent(Event{
	ID:                 "contextfabric.derived_number_phrasing",
	Msg:                "context fabric derived number phrasing",
	Level:              LevelInfo,
	Multiplicity:       MultiplicityZeroOrOnePerRequest,
	BoundedAggregation: "at most one line per investigation: one per stored answer.",
	Fields: []Field{
		orgIDField,
		{Key: "result_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "synthesis_source", Type: FieldString, Presence: PresenceRequired,
			ClosedVocabulary: []string{"", string(contractsv1.ContextFabricSynthesisSourceServer), string(contractsv1.ContextFabricSynthesisSourceClient)}},
		{Key: "cf_derived_values", Type: FieldInt, Presence: PresenceRequired},
		{Key: "cf_derived_number_sentences", Type: FieldInt, Presence: PresenceRequired},
		{Key: "cf_derived_number_asserted", Type: FieldInt, Presence: PresenceRequired},
	},
})

// FactsOnlyNotServed is the Warn line of a facts-only answer that was tried
// and not served: the declined reason and the fault's class, never its text.
var FactsOnlyNotServed = engineEvent("contextfabric.facts_only_not_served",
	"context fabric facts-only answer not served", LevelWarn, []string{"org_id"},
	"one line per facts-only answer tried and not served.",
	orgIDField,
	Field{Key: "facts_only_declined", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.FactsOnlyDeclinedLogVocabulary()},
	Field{Key: "error_class", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.FactsOnlyErrorClassVocabulary()},
)

// DegradedWithoutLimitation is the Warn line of a partial or degraded answer
// that reached assembly with no limitation of its own.
var DegradedWithoutLimitation = engineEvent("contextfabric.degraded_without_limitation",
	"context_fabric: a degraded answer reached assembly without a limitation of its own", LevelWarn, []string{},
	"one line per assembly of a degraded answer with no limitation.",
	Field{Key: "status", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.InvestigationStatusLogVocabulary()},
	Field{Key: "reason", Type: FieldString, Presence: PresenceRequired},
)

// ModelFailureDetailNotFiled is the Error line of a model failure whose
// coverage detail could not be filed: the answer is recognised by its warning.
var ModelFailureDetailNotFiled = engineEvent("contextfabric.model_failure_detail_not_filed",
	"context_fabric: model failure coverage detail not filed, the answer is recognised by its warning", LevelError, []string{"org_id"},
	"one line per failed composition or work item degrade whose failure detail does not pair with the coverage it joins.",
	orgIDField,
	Field{Key: "failure_class", Type: FieldString, Presence: PresenceRequired},
)

// CoverageDisclosureGuardDiscarded is the Warn line of a disclosure set the
// guard discarded whole: the closed violation class only.
var CoverageDisclosureGuardDiscarded = engineEvent("contextfabric.coverage_disclosure_guard_discarded",
	"context_fabric: coverage disclosure guard discarded the model's whole disclosure set", LevelWarn, []string{"org_id"},
	"one line per composition whose disclosure set the guard refused.",
	orgIDField,
	Field{Key: "violation", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.CoverageDisclosureViolationVocabulary()},
)

// CoverageDetailsNotReconciled is the Warn line of coverage details whose
// degrading rows do not pair with degraded_reasons, so the structured details
// are dropped.
var CoverageDetailsNotReconciled = engineEvent("contextfabric.coverage_details_not_reconciled",
	"context_fabric: coverage detail derivation did not reconcile with degraded_reasons, dropping structured details", LevelWarn, []string{"org_id"},
	"one line per coverage merge that does not reconcile.",
	orgIDField,
	Field{Key: "degrading_details", Type: FieldInt, Presence: PresenceRequired},
	Field{Key: "degraded_reasons", Type: FieldInt, Presence: PresenceRequired},
)

// SynthesisCoverageDetailsNotFiled is the Warn line of server coverage details
// not filed over coverage that does not pair with degraded_reasons.
var SynthesisCoverageDetailsNotFiled = engineEvent("contextfabric.synthesis_coverage_details_not_filed",
	"context_fabric: synthesis coverage details not filed, coverage details do not pair with degraded_reasons", LevelWarn, []string{"org_id"},
	"one line per filing over unpaired coverage.",
	orgIDField,
	Field{Key: "degrading_details", Type: FieldInt, Presence: PresenceRequired},
	Field{Key: "degraded_reasons", Type: FieldInt, Presence: PresenceRequired},
)

var plannerOperationField = Field{Key: "operation", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: optionalTokens(contextfabric.ModelOperationLogVocabulary())}

// ReadPlannerReceiptSinkFailed is the Warn line of a read planner receipt the
// sink did not record; the error text is never logged.
var ReadPlannerReceiptSinkFailed = Event{
	ID:                 "contextfabric.read_planner_receipt_sink_failed",
	Msg:                "context fabric read planner receipt sink failed",
	Level:              LevelWarn,
	Multiplicity:       MultiplicityZeroOrOnePerRequest,
	Attribution:        []string{"request_id"},
	BoundedAggregation: "at most one line per investigation: one per PlanReads call, and the engine calls the planner at most once per turn.",
	Fields: []Field{
		orgIDField,
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
		plannerOperationField,
		{Key: "outcome", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: modelReceiptOutcomeTokens()},
	},
}

// ReadPlannerDecision is the Info line of one read planning call: the model's
// outcome, the closed error class and rejection, and counts. The rejected tool
// and fields are named by the planner's own closed labels, never as written.
var ReadPlannerDecision = Event{
	ID:                 "contextfabric.read_planner_decision",
	Msg:                "context fabric read planner decision",
	Level:              LevelInfo,
	Multiplicity:       MultiplicityZeroOrOnePerRequest,
	Attribution:        []string{"request_id"},
	BoundedAggregation: "at most one line per investigation: one per PlanReads call, and the engine calls the planner at most once per turn.",
	Fields: []Field{
		orgIDField,
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
		plannerOperationField,
		{Key: "model_outcome", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: modelReceiptOutcomeTokens()},
		{Key: "error_class", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: optionalTokens(contextfabric.ReadPlannerErrorClassVocabulary())},
		{Key: "rejection", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: optionalTokens(arrayTokens(contextfabric.ReadPlanRejectionVocabulary()))},
		{Key: "rejected_step", Type: FieldInt, Presence: PresenceRequired},
		{Key: "rejected_tool", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"", string(contextfabric.ReadPlanToolReadFacts), string(contextfabric.ReadPlanToolFindSubjects), "other"}},
		{Key: "rejected_fields", Type: FieldString, Presence: PresenceRequired, JoinedMembers: []string{"kinds", "subject_kind"}},
		{Key: "offered_kinds", Type: FieldInt, Presence: PresenceRequired},
		{Key: "planned_kinds", Type: FieldInt, Presence: PresenceRequired},
	},
}

var (
	requirementField = Field{Key: "requirement", Type: FieldString, Presence: PresenceRequired, Pattern: contextfabric.RequirementCoordinatePattern(), PatternExample: contextfabric.RequirementCoordinateExample()}
	obligationField  = Field{Key: "obligation", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.AnswerObligationLogVocabulary()}
	scopeField       = Field{Key: "scope", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.DistributiveCompletionScopeVocabulary()}
)

// ReadRequirementUnrecognisedQuantifier is the Warn line of a read
// requirement whose completion quantifier the evaluator does not know.
var ReadRequirementUnrecognisedQuantifier = engineEvent("contextfabric.read_requirement_unrecognised_quantifier",
	"context fabric read requirement carried an unrecognised completion quantifier", LevelWarn, []string{},
	"one line per published read requirement with an unrecognised quantifier.",
	requirementField, obligationField,
	Field{Key: "quantifier", Type: FieldString, Presence: PresenceRequired},
)

// ReadRequirementNoPopulationOwner is the Warn line of a distributive read
// requirement whose population evidence has no owner for it.
var ReadRequirementNoPopulationOwner = engineEvent("contextfabric.read_requirement_no_population_owner",
	"context fabric distributive read requirement has no population owner", LevelWarn, []string{},
	"one line per distributive requirement with no population owner.",
	requirementField, obligationField, scopeField,
)

// ReadRequirementNoPopulationEvidence is the Warn line of a distributive read
// requirement that reached the evaluator with no population evidence.
var ReadRequirementNoPopulationEvidence = engineEvent("contextfabric.read_requirement_no_population_evidence",
	"context fabric distributive read requirement reached the evaluator with no population evidence", LevelWarn, []string{},
	"one line per distributive requirement evaluated with no population evidence.",
	requirementField, obligationField, scopeField,
)

// ReadRequirementUndeclaredCoverageCode is the Warn line of a read requirement
// whose coverage cause carries a code the contract does not declare.
var ReadRequirementUndeclaredCoverageCode = engineEvent("contextfabric.read_requirement_undeclared_coverage_code",
	"context fabric read requirement carried an undeclared coverage code", LevelWarn, []string{},
	"one line per evaluated requirement whose cause code is undeclared.",
	requirementField, obligationField,
	Field{Key: "undeclared_code", Type: FieldString, Presence: PresenceRequired},
	Field{Key: "observed_kinds", Type: FieldInt, Presence: PresenceRequired},
)

// DegradedAnswerWithheldScores is the Info line of the score fields a
// degraded answer did not claim and the drivers table each one needed.
var DegradedAnswerWithheldScores = engineEvent("contextfabric.degraded_answer_withheld_scores",
	"context fabric degraded answer withheld scores without their drivers", LevelInfo, []string{"org_id"},
	"one line per degraded composition that withheld a score.",
	append([]Field{
		orgIDField,
		{Key: "class", Type: FieldString, Presence: PresenceRequired},
		{Key: "withheld", Type: FieldInt, Presence: PresenceRequired},
		{Key: "reason", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"drivers_not_served"}},
	}, withheldScoreFields()...)...,
)

// ScoreDependentItemsDropped is the Info line of the drivers and findings an
// answer left out because their only claim was a withheld score.
var ScoreDependentItemsDropped = requestEvent(engineEvent("contextfabric.score_dependent_items_dropped",
	"context fabric answer left out items resting only on a withheld score", LevelInfo, nil,
	"one line per vetted draft that dropped such an item.",
	orgIDField,
	Field{Key: "cf_score_dependent_drivers_dropped", Type: FieldInt, Presence: PresenceRequired},
	Field{Key: "cf_score_dependent_findings_dropped", Type: FieldInt, Presence: PresenceRequired},
))

// AnswerItemLeftWithoutClaim is the Debug line of one driver or finding left
// out because its only claim was a withheld score. Its category is one that
// requires a claimed fact.
var AnswerItemLeftWithoutClaim = engineEvent("contextfabric.answer_item_left_without_claim",
	"context fabric answer item left out: its only claim was a withheld score", LevelDebug, []string{},
	"one line per item dropped, at Debug.",
	Field{Key: "item", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"driver", "finding"}},
	Field{Key: "category", Type: FieldString, Presence: PresenceRequired},
	Field{Key: "reason", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"drivers_not_served"}},
)

// SynthesisWithheldScores is the Info line of the score fields an answer was
// kept from at its input or its claims, and the drivers table each needed.
var SynthesisWithheldScores = engineEvent("contextfabric.synthesis_withheld_scores",
	"context fabric synthesis withheld scores without their drivers", LevelInfo, []string{"org_id"},
	"one line per input or claim stage that withheld a score.",
	append([]Field{
		orgIDField,
		{Key: "stage", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"input", "claim"}},
		{Key: "withheld", Type: FieldInt, Presence: PresenceRequired},
		{Key: "reason", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"drivers_not_served"}},
	}, withheldScoreFields()...)...,
)

// UngroundedItemsDropped is the Info line of the answer items the stored facts
// do not support: one count per closed rejection reason.
var UngroundedItemsDropped = requestEvent(engineEvent("contextfabric.ungrounded_items_dropped",
	"context fabric served answer left out items the stored facts do not support", LevelInfo, nil,
	"one line per served answer that dropped an ungrounded item.",
	append([]Field{orgIDField}, ungroundedDroppedFields()...)...,
))

// OfferPhrasingOutcome is the Info line of the offer phrasing outcome.
var OfferPhrasingOutcome = requestEvent(Event{
	ID:                 "contextfabric.offer_phrasing_outcome",
	Msg:                "context fabric offer phrasing outcome",
	Level:              LevelInfo,
	Multiplicity:       MultiplicityZeroOrOnePerRequest,
	BoundedAggregation: "at most one line per investigation: the engine phrases offers at most once per turn.",
	Fields: []Field{
		orgIDField,
		{Key: "outcome", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.OfferPhrasingOutcomeVocabulary()},
	},
})

func synthesisInputBoundFields(outcomes ...contextfabric.SynthesisInputBoundOutcome) []Field {
	return []Field{
		orgIDField,
		{Key: "outcome", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: arrayTokens(outcomes)},
		{Key: "passes", Type: FieldInt, Presence: PresenceRequired},
		{Key: "input_bytes", Type: FieldInt, Presence: PresenceRequired},
		{Key: "max_input_bytes", Type: FieldInt, Presence: PresenceRequired},
		{Key: "input_ratio_permille", Type: FieldInt, Presence: PresenceRequired},
		{Key: "facts_read", Type: FieldInt, Presence: PresenceRequired},
		{Key: "facts_given", Type: FieldInt, Presence: PresenceRequired},
		{Key: "kinds_read", Type: FieldInt, Presence: PresenceRequired},
		{Key: "kinds_given", Type: FieldInt, Presence: PresenceRequired},
		{Key: "kinds_bounded", Type: FieldInt, Presence: PresenceRequired},
		{Key: "selection", Type: FieldString, Presence: PresenceRequired,
			ClosedVocabulary: []string{"", string(contextfabric.SynthesisInputSelectionRelevance), string(contextfabric.SynthesisInputSelectionPosition)}},
	}
}

const synthesisInputBoundAggregation = "one line per synthesis input encoded, so one per synthesis call."

// SynthesisInputBounded is the Warn line of a synthesis input reduced to fit
// its bound, or served whole above its share of the caller's budget.
var SynthesisInputBounded = requestEvent(engineEvent("contextfabric.synthesis_input_bounded",
	"context fabric synthesis input bounded", LevelWarn, nil, synthesisInputBoundAggregation,
	synthesisInputBoundFields(contextfabric.SynthesisInputBoundFitted, contextfabric.SynthesisInputBoundShareExceeded)...))

// SynthesisInputExhausted is the Error line of a synthesis input that could
// not be reduced to fit; the investigation ends.
var SynthesisInputExhausted = requestEvent(engineEvent("contextfabric.synthesis_input_exhausted",
	"context fabric synthesis input bounded", LevelError, nil, synthesisInputBoundAggregation,
	synthesisInputBoundFields(contextfabric.SynthesisInputBoundExhausted)...))

// SynthesisInputHeadroom is the Info line of a synthesis input that fit whole.
var SynthesisInputHeadroom = requestEvent(engineEvent("contextfabric.synthesis_input_headroom",
	"context fabric synthesis input headroom", LevelInfo, nil, synthesisInputBoundAggregation,
	synthesisInputBoundFields(contextfabric.SynthesisInputBoundWithin)...))

const workItemBreachApplicability = "written when the failure is a work item tuple rule breach"

const reserveFiredApplicability = "written when the composition reserve ended the call"

// SynthesisModelFailureServed is the Warn line of a synthesis model call that
// failed while a degraded answer was served: a class and counts only.
var SynthesisModelFailureServed = requestEvent(engineEvent("contextfabric.synthesis_model_failure_served",
	"context fabric synthesis model call failed, degraded answer served", LevelWarn, nil,
	"one line per degraded answer served for a failed synthesis call.",
	orgIDField,
	Field{Key: "class", Type: FieldString, Presence: PresenceRequired},
	Field{Key: "attempts", Type: FieldInt, Presence: PresenceRequired},
	Field{Key: "elapsed_ms", Type: FieldInt, Presence: PresenceRequired},
	Field{Key: "work_item_rule", Type: FieldString, Presence: PresenceConditional, Applicability: workItemBreachApplicability},
	Field{Key: "stage", Type: FieldString, Presence: PresenceConditional, Applicability: workItemBreachApplicability},
	Field{Key: "composition_reserve_s", Type: FieldInt, Presence: PresenceConditional, Applicability: reserveFiredApplicability},
	Field{Key: "composition_reserve_fired", Type: FieldBool, Presence: PresenceConditional, Applicability: reserveFiredApplicability},
	Field{Key: "call_deadline", Type: FieldString, Presence: PresenceConditional, Applicability: reserveFiredApplicability},
))
