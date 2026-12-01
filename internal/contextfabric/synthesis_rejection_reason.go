package contextfabric

import (
	"errors"
	"fmt"
	"slices"

	contractsv1 "github.com/full-chaos/dev-health-acr/internal/contracts/v1"
)

// SynthesisRejectionReason is the CLOSED vocabulary naming which rule in
// SynthesisDraft.ValidateAgainst rejected a draft (CHAOS-4522).
//
// Before this existed, every ValidateAgainst rejection collapsed into the
// single receipt outcome "invalid_output": the model decision line said
// `outcome=invalid_output` and the route line said
// `failure_classification=synthesis_rejected`, and nothing anywhere named
// the rule. ModelBoundViolation only ever covers the small subset of
// rejections attributable to a contracts/v1 model-facing BOUND -- every
// business-rule and grounding rejection (the majority, and the entire
// CHAOS-4522 class) returned no name at all, so diagnosing a 422 required
// re-running the server with instrumentation added after the fact. That is
// exactly the failure mode AGENTS.md's diagnosis-in-artifacts rule bans.
//
// Every value is a fixed identifier chosen at the rejecting statement. NO
// value is derived from model output, question text, subject labels, field
// names, or any other corpus content -- see
// TestSynthesisRejectionReasonVocabularyIsClosed and
// TestDecisionEventNeverCarriesCorpusText.
type SynthesisRejectionReason string

const (
	// RejectionReasonUnclassified is the explicit "a rejection happened and
	// this vocabulary has no entry for it" value. It is never a silent
	// empty string: an unnamed rejection must still be visible as one.
	RejectionReasonUnclassified SynthesisRejectionReason = "unclassified"

	// Top-level draft shape.
	RejectionReasonStatusInvalid   SynthesisRejectionReason = "status_invalid"
	RejectionReasonEvidenceUnknown SynthesisRejectionReason = "evidence_unknown"
	// RejectionReasonOutputSchemaMismatch: a draft, one a caller wrote or the
	// model's own, is not the declared synthesis output schema (a wrong type,
	// a missing required field, an unknown field, or not one JSON object).
	RejectionReasonOutputSchemaMismatch SynthesisRejectionReason = "output_schema_mismatch"

	// Claimed facts.
	RejectionReasonClaimInvalid           SynthesisRejectionReason = "claim_invalid"
	RejectionReasonClaimRowsModelAuthored SynthesisRejectionReason = "claim_rows_model_authored"
	// RejectionReasonClaimTimeSeriesRowsModelAuthored (CHAOS-4682, §5.1 P2)
	// is claim_rows_model_authored's own rule applied to the additive
	// TimeSeriesRows pair: a distinct reason, not a reuse, so a reader
	// diagnosing a rejection can tell which of the two model-authorable
	// row fields the model actually set.
	RejectionReasonClaimTimeSeriesRowsModelAuthored SynthesisRejectionReason = "claim_time_series_rows_model_authored"
	RejectionReasonClaimIDDuplicate                 SynthesisRejectionReason = "claim_id_duplicate"
	// RejectionReasonClaimIDReservedNamespace: a model-authored claim used an
	// id in the namespace the server mints its own claims under.
	//
	// A distinct reason, not a reuse of claim_id_duplicate, because the two
	// call for different readings. A duplicate id is the model repeating
	// itself within one draft; a reserved-namespace id is the model reaching
	// for an identity that belongs to the server. Collapsing them would leave
	// an operator reading the decision line unable to tell a sloppy draft from
	// one that collided with a server-computed claim -- and only the second
	// would have taken the assembled answer down if it had got through.
	RejectionReasonClaimIDReservedNamespace  SynthesisRejectionReason = "claim_id_reserved_namespace"
	RejectionReasonClaimSubjectOutOfScope    SynthesisRejectionReason = "claim_subject_out_of_scope"
	RejectionReasonClaimSubjectLabelMismatch SynthesisRejectionReason = "claim_subject_label_mismatch"
	RejectionReasonClaimNoCanonicalFact      SynthesisRejectionReason = "claim_no_canonical_fact"
	RejectionReasonClaimFieldUnobserved      SynthesisRejectionReason = "claim_field_unobserved"
	RejectionReasonClaimValueContradicts     SynthesisRejectionReason = "claim_value_contradicts_canonical"
	// A derived claim (derived_from + operation) that names an input that is
	// not a supplied numeric fact of its subject, or whose value the stated
	// operation does not reproduce from its inputs.
	RejectionReasonClaimDerivationInputUnknown  SynthesisRejectionReason = "claim_derivation_input_unknown"
	RejectionReasonClaimDerivationValueMismatch SynthesisRejectionReason = "claim_derivation_value_mismatch"

	// Drivers.
	RejectionReasonDriverInvalid              SynthesisRejectionReason = "driver_invalid"
	RejectionReasonDriverSubjectOutOfScope    SynthesisRejectionReason = "driver_subject_out_of_scope"
	RejectionReasonDriverSubjectLabelMismatch SynthesisRejectionReason = "driver_subject_label_mismatch"
	RejectionReasonDriverPathUnknown          SynthesisRejectionReason = "driver_path_unknown"
	RejectionReasonDriverEvidenceUnknown      SynthesisRejectionReason = "driver_evidence_unknown"
	RejectionReasonDriverClaimUngrounded      SynthesisRejectionReason = "driver_claim_ungrounded"
	// RejectionReasonDriverGroupMemberForeign: a driver named a cohort GROUP
	// and also named a subject that is not one of that group's members.
	//
	// Every part of such a draft passes the older rules -- the subjects are
	// in scope, the claim is grounded in a real canonical fact, and the
	// claim's subject IS one of the driver's own affected subjects -- and the
	// combination still asserts something false: that another group's member
	// is this group's business. The older rules are all per-subject, and the
	// allow-sets are global, so none of them can see a MEMBERSHIP violation.
	// The cohort's own Groups[].MemberCanonicalIDs is the only place that
	// truth lives, and until this reason existed nothing consulted it.
	RejectionReasonDriverGroupMemberForeign SynthesisRejectionReason = "driver_group_member_foreign"

	// Findings (remaining_work / readiness_gaps / conflicts share one set:
	// WHICH section is already carried by the wrapped error's own prefix,
	// and splitting the vocabulary three ways would triple it without
	// making any diagnosis sharper).
	RejectionReasonFindingInvalid              SynthesisRejectionReason = "finding_invalid"
	RejectionReasonFindingSubjectOutOfScope    SynthesisRejectionReason = "finding_subject_out_of_scope"
	RejectionReasonFindingSubjectLabelMismatch SynthesisRejectionReason = "finding_subject_label_mismatch"
	RejectionReasonFindingEvidenceUnknown      SynthesisRejectionReason = "finding_evidence_unknown"
	RejectionReasonFindingClaimUngrounded      SynthesisRejectionReason = "finding_claim_ungrounded"

	// RejectionReasonFreeTextInstantUngrounded: free text states a calendar
	// day the investigation input does not hold.
	RejectionReasonFreeTextInstantUngrounded SynthesisRejectionReason = "free_text_instant_ungrounded"
)

// canonicalSynthesisRejectionReasons maps each vocabulary member to
// ITSELF, and is the single enumeration behind both
// ValidSynthesisRejectionReason and SynthesisRejectionReasonOf. A value
// added to the constants above without being added here fails the
// closed-vocabulary test rather than silently escaping the guarantee.
//
// Mapping a member to itself looks redundant and is not. Every VALUE in
// this table is a package constant, so a lookup RETURNS a compile-time
// constant rather than the caller's own input -- which is what makes
// "nothing derived from model output ever reaches a log field" a property
// the compiler and CodeQL can both see, instead of one that merely holds
// because a membership check happens to run first (CodeQL go/log-injection,
// severity error, raised on the decision line's rejection_reason field).
// Validating a tainted value and then logging the tainted value is a real
// distinction from validating it and logging the matched constant: the
// former is correct only as long as the check and the use stay in sync,
// and this codebase has already been bitten by exactly that shape of
// coupling.
var canonicalSynthesisRejectionReasons = map[SynthesisRejectionReason]SynthesisRejectionReason{
	RejectionReasonUnclassified:                     RejectionReasonUnclassified,
	RejectionReasonStatusInvalid:                    RejectionReasonStatusInvalid,
	RejectionReasonEvidenceUnknown:                  RejectionReasonEvidenceUnknown,
	RejectionReasonOutputSchemaMismatch:             RejectionReasonOutputSchemaMismatch,
	RejectionReasonClaimInvalid:                     RejectionReasonClaimInvalid,
	RejectionReasonClaimRowsModelAuthored:           RejectionReasonClaimRowsModelAuthored,
	RejectionReasonClaimTimeSeriesRowsModelAuthored: RejectionReasonClaimTimeSeriesRowsModelAuthored,
	RejectionReasonClaimIDDuplicate:                 RejectionReasonClaimIDDuplicate,
	RejectionReasonClaimIDReservedNamespace:         RejectionReasonClaimIDReservedNamespace,
	RejectionReasonClaimSubjectOutOfScope:           RejectionReasonClaimSubjectOutOfScope,
	RejectionReasonClaimSubjectLabelMismatch:        RejectionReasonClaimSubjectLabelMismatch,
	RejectionReasonClaimNoCanonicalFact:             RejectionReasonClaimNoCanonicalFact,
	RejectionReasonClaimFieldUnobserved:             RejectionReasonClaimFieldUnobserved,
	RejectionReasonClaimValueContradicts:            RejectionReasonClaimValueContradicts,
	RejectionReasonClaimDerivationInputUnknown:      RejectionReasonClaimDerivationInputUnknown,
	RejectionReasonClaimDerivationValueMismatch:     RejectionReasonClaimDerivationValueMismatch,
	RejectionReasonDriverInvalid:                    RejectionReasonDriverInvalid,
	RejectionReasonDriverSubjectOutOfScope:          RejectionReasonDriverSubjectOutOfScope,
	RejectionReasonDriverSubjectLabelMismatch:       RejectionReasonDriverSubjectLabelMismatch,
	RejectionReasonDriverPathUnknown:                RejectionReasonDriverPathUnknown,
	RejectionReasonDriverEvidenceUnknown:            RejectionReasonDriverEvidenceUnknown,
	RejectionReasonDriverClaimUngrounded:            RejectionReasonDriverClaimUngrounded,
	RejectionReasonDriverGroupMemberForeign:         RejectionReasonDriverGroupMemberForeign,
	RejectionReasonFindingInvalid:                   RejectionReasonFindingInvalid,
	RejectionReasonFindingSubjectOutOfScope:         RejectionReasonFindingSubjectOutOfScope,
	RejectionReasonFindingSubjectLabelMismatch:      RejectionReasonFindingSubjectLabelMismatch,
	RejectionReasonFindingEvidenceUnknown:           RejectionReasonFindingEvidenceUnknown,
	RejectionReasonFindingClaimUngrounded:           RejectionReasonFindingClaimUngrounded,
	RejectionReasonFreeTextInstantUngrounded:        RejectionReasonFreeTextInstantUngrounded,
}

// SynthesisRejectionReasonLogVocabulary is every member of the closed
// vocabulary, sorted: the reasons a dropped-item count is keyed by.
func SynthesisRejectionReasonLogVocabulary() []string {
	out := make([]string, 0, len(canonicalSynthesisRejectionReasons))
	for reason := range canonicalSynthesisRejectionReasons {
		out = append(out, string(reason))
	}
	slices.Sort(out)
	return out
}

// ValidSynthesisRejectionReason reports whether reason is a member of the
// closed vocabulary. Used by the telemetry seam so a value that somehow
// escapes the constants above is reported as "unclassified" rather than
// emitted verbatim -- the same fail-closed posture every other
// closed-vocabulary field in this package applies at its own boundary.
func ValidSynthesisRejectionReason(reason SynthesisRejectionReason) bool {
	_, ok := canonicalSynthesisRejectionReasons[reason]
	return ok
}

// SynthesisSubjectScopeBasis is the CLOSED vocabulary classifying a subject
// that one of the three subject-scope rules just rejected. It is telemetry
// only and never changes a decision.
//
// This replaced a BOOLEAN (subject_in_payload) that could not carry the
// distinction it was documented to carry. That field called every "the model
// was shown this subject" case an ACR defect, but one such case is
// legitimate and expected: a resolution candidate, or a cohort exclusion, is
// shown on purpose and is uncitable on purpose. An alert written against the
// boolean's documented meaning would have raised false ACR-defect incidents
// on ordinary model misuse -- found in adversarial review before it shipped.
//
// Only SubjectScopeShownShouldBeCitable is an alarm. It means the payload
// carried a subject that is on neither the citable list nor the
// deliberately-uncitable list, which is ACR showing the model something and
// then refusing it for citing it -- the defect this whole change exists to
// fix, and the shape a NEW display/validate asymmetry would take.
type SynthesisSubjectScopeBasis string

const (
	// SubjectScopeAbsentFromPayload: nothing in the model's input mentioned
	// this subject. Ordinary model error, and the expected steady state.
	SubjectScopeAbsentFromPayload SynthesisSubjectScopeBasis = "absent"
	// SubjectScopeShownUncitableByPolicy: shown deliberately, uncitable
	// deliberately -- see synthesisUncitableShownSubjects for the two
	// sources and why each is excluded. Model error, not ACR's.
	SubjectScopeShownUncitableByPolicy SynthesisSubjectScopeBasis = "shown_uncitable_by_policy"
	// SubjectScopeBasisUnavailable: the census itself could not be taken, so
	// NOTHING is claimed about this subject. Emitted rather than omitted:
	// omitting the field makes a broken measurement indistinguishable from a
	// rejection this field does not describe, which blinds the alarm exactly
	// when its own instrument failed.
	SubjectScopeBasisUnavailable SynthesisSubjectScopeBasis = "basis_unavailable"
	// SubjectScopeShownShouldBeCitable: THE ALARM. Shown, and on no
	// exclusion list. ACR's defect, not the model's.
	SubjectScopeShownShouldBeCitable SynthesisSubjectScopeBasis = "shown_should_be_citable"
)

// canonicalSynthesisSubjectScopeBases maps each member to ITSELF, for the
// same reason canonicalSynthesisRejectionReasons does: a lookup returns a
// compile-time constant rather than the caller's own value, so "nothing
// derived from model output reaches a log field" stays a property the
// compiler can see.
var canonicalSynthesisSubjectScopeBases = map[SynthesisSubjectScopeBasis]SynthesisSubjectScopeBasis{
	SubjectScopeAbsentFromPayload:      SubjectScopeAbsentFromPayload,
	SubjectScopeShownUncitableByPolicy: SubjectScopeShownUncitableByPolicy,
	SubjectScopeShownShouldBeCitable:   SubjectScopeShownShouldBeCitable,
	SubjectScopeBasisUnavailable:       SubjectScopeBasisUnavailable,
}

// ValidSynthesisSubjectScopeBasis reports membership of the closed
// vocabulary, the same fail-closed posture every other closed vocabulary in
// this package applies at its own boundary.
func ValidSynthesisSubjectScopeBasis(basis SynthesisSubjectScopeBasis) bool {
	_, ok := canonicalSynthesisSubjectScopeBases[basis]
	return ok
}

// SynthesisRejection carries a SynthesisRejectionReason alongside the
// underlying error. It wraps rather than replaces, so every existing
// errors.Is(err, ErrModelOutput) / errors.Is(err, ErrSynthesisRejected)
// caller and every message-text assertion is unaffected.
type SynthesisRejection struct {
	Reason SynthesisRejectionReason
	// FactGroupSize is how many canonical facts shared the REJECTING
	// claim's (Kind, Subject) -- the ambiguity groundClaim closed over for
	// that one claim (CHAOS-4522 codex R1 finding 1). It is set only by the
	// claim-grounding rejections, where a group exists to measure, and is 0
	// for every other rule.
	//
	// It is deliberately NOT a maximum over the whole draft. ValidateAgainst
	// short-circuits at the first failing statement, so a scan of every
	// claim can report the group size of a LATER claim that was never
	// evaluated -- which would make the documented "1 versus >1" reading of
	// this number wrong in exactly the case it exists to diagnose.
	FactGroupSize int
	// SubjectScopeBasis is set ONLY by the three subject-scope rejections
	// (claim/driver/finding "references subject outside the investigation")
	// and classifies the subject that ACTUALLY rejected -- never another
	// subject of the draft, which matters because ValidateAgainst
	// short-circuits and a later subject was never evaluated.
	//
	// Empty means the rejection was not a subject-scope one, and the
	// telemetry seam omits the field rather than printing a default on
	// rejections it does not describe.
	SubjectScopeBasis SynthesisSubjectScopeBasis
	// Clause is set ONLY by the three rejections that delegate to a
	// model-minted struct's own Validate() -- driver_invalid,
	// claim_invalid, finding_invalid -- and names WHICH clause of that
	// Validate() refused.
	//
	// Those three reasons name the STRUCT and nothing else, while the
	// validators behind them decide on twenty, twelve and ten clauses
	// respectively. A reader of the trace could see that a driver was
	// refused and not whether the model overran a title by two characters,
	// named a category outside the vocabulary, or cited no evidence at all
	// -- three defects with three different owners and three different
	// fixes. The clause is diagnosed by the contracts package's own
	// clause-order traversal, so it cannot disagree with the validator
	// about which statement rejected.
	//
	// ContextFabricClauseNone means the rejection was not one of the three
	// (the telemetry seam omits the field rather than printing a default on
	// rejections it does not describe) -- or, for one of the three, that the
	// traversal found every clause passing, which is a broken instrument
	// rather than a diagnosis and must be visible as one.
	Clause contractsv1.ContextFabricRejectedClause
	err    error
}

func (e *SynthesisRejection) Error() string { return e.err.Error() }
func (e *SynthesisRejection) Unwrap() error { return e.err }

// NewSynthesisRejection attaches a closed-vocabulary reason to an error
// produced OUTSIDE this package -- genkitruntime's own
// synthesisOutput.toDomain enforces one required-field rule before
// ValidateAgainst ever runs, and that rejection must name its rule on the
// same telemetry field as every rule inside ValidateAgainst, or the
// vocabulary would silently exclude the one check that happens first.
func NewSynthesisRejection(reason SynthesisRejectionReason, err error) error {
	return &SynthesisRejection{Reason: reason, err: err}
}

// rejectSynthesis builds the error a ValidateAgainst statement returns:
// the identical formatted message it produced before CHAOS-4522, now
// carrying the closed-vocabulary reason for that exact statement.
func rejectSynthesis(reason SynthesisRejectionReason, format string, args ...any) error {
	return &SynthesisRejection{Reason: reason, err: fmt.Errorf(format, args...)}
}

// rejectSynthesisClaim is rejectSynthesis for the claim-grounding rules,
// carrying the REJECTING claim's own (Kind, Subject) group size -- see
// SynthesisRejection.FactGroupSize for why it must be that claim's and not
// a maximum over the draft.
func rejectSynthesisClaim(reason SynthesisRejectionReason, groupSize int, format string, args ...any) error {
	return &SynthesisRejection{Reason: reason, FactGroupSize: groupSize, err: fmt.Errorf(format, args...)}
}

// rejectSynthesisSubject is rejectSynthesis for the three subject-scope
// rules, carrying the rejecting subject's scope basis -- see
// SynthesisRejection.SubjectScopeBasis.
func rejectSynthesisSubject(reason SynthesisRejectionReason, basis SynthesisSubjectScopeBasis, format string, args ...any) error {
	return &SynthesisRejection{Reason: reason, SubjectScopeBasis: basis, err: fmt.Errorf(format, args...)}
}

// rejectSynthesisClause is rejectSynthesis for the three rules that
// delegate to a model-minted struct's own Validate() -- see
// SynthesisRejection.Clause.
//
// The clause is diagnosed at the rejecting statement and carried BY the
// error, never re-derived later from the shape of the draft: the draft is
// a consequence of the rejecting branch, not an observation of it, and
// ValidateAgainst short-circuits, so a later re-scan can report a clause
// belonging to an entry that was never evaluated.
func rejectSynthesisClause(reason SynthesisRejectionReason, clause contractsv1.ContextFabricRejectedClause, format string, args ...any) error {
	return &SynthesisRejection{Reason: reason, Clause: clause, err: fmt.Errorf(format, args...)}
}

// SynthesisSubjectScopeBasisOf returns the rejecting subject's scope basis
// and true when err carries one, and ("", false) otherwise -- so a telemetry
// seam can tell "not a subject-scope rejection" apart from every basis
// without reaching into the error type. It returns the TABLE's constant, so
// a value that somehow escaped the vocabulary cannot reach a log field.
func SynthesisSubjectScopeBasisOf(err error) (SynthesisSubjectScopeBasis, bool) {
	var rejection *SynthesisRejection
	if errors.As(err, &rejection) {
		if canonical, ok := canonicalSynthesisSubjectScopeBases[rejection.SubjectScopeBasis]; ok {
			return canonical, true
		}
	}
	return "", false
}

// SynthesisRejectionClauseOf returns the rejected clause and true when err
// carries one, and (ContextFabricClauseNone, false) otherwise -- so a
// telemetry seam can tell "not a clause-bearing rejection" apart from
// every clause without reaching into the error type.
//
// It returns the contracts package's own TABLE constant, never
// rejection.Clause itself, so a value that somehow escaped the closed
// vocabulary cannot reach a log field (CodeQL go/log-injection -- the same
// distinction SynthesisRejectionReasonOf draws, for the same reason).
func SynthesisRejectionClauseOf(err error) (contractsv1.ContextFabricRejectedClause, bool) {
	var rejection *SynthesisRejection
	if errors.As(err, &rejection) {
		if contractsv1.ValidContextFabricRejectedClause(rejection.Clause) {
			return contractsv1.ContextFabricRejectedClauseOf(rejection.Clause), true
		}
	}
	return contractsv1.ContextFabricClauseNone, false
}

// SynthesisFactGroupSizeOf returns the rejecting claim's (Kind, Subject)
// group size when err carries one, and 0 otherwise -- so the telemetry seam
// never has to reach into the error type or re-derive the number from a
// draft the rejection may not have reached.
func SynthesisFactGroupSizeOf(err error) int {
	var rejection *SynthesisRejection
	if errors.As(err, &rejection) {
		return rejection.FactGroupSize
	}
	return 0
}

// SynthesisRejectionReasonOf extracts the closed-vocabulary reason from
// err, or RejectionReasonUnclassified when err carries none (a rejection
// path that predates this vocabulary, or a non-rejection error). It never
// returns the empty string: telemetry must always be able to say SOMETHING
// about why a draft was rejected, and "unclassified" is a diagnosable
// answer where "" is not.
func SynthesisRejectionReasonOf(err error) SynthesisRejectionReason {
	var rejection *SynthesisRejection
	if errors.As(err, &rejection) {
		// Returns the TABLE's constant, never rejection.Reason itself --
		// see canonicalSynthesisRejectionReasons for why that distinction
		// is load-bearing rather than cosmetic.
		if canonical, ok := canonicalSynthesisRejectionReasons[rejection.Reason]; ok {
			return canonical
		}
	}
	return RejectionReasonUnclassified
}
