package contextfabric

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	contractsv1 "github.com/full-chaos/dev-health-acr/internal/contracts/v1"
	"github.com/full-chaos/dev-health-acr/internal/storage"
)

var (
	ErrModelUnavailable = errors.New("context fabric model runtime unavailable")
	ErrModelOutput      = errors.New("context fabric model output invalid")
	// ErrModelRateLimited signals the configured provider/model rejected the
	// call because a rate or quota limit was exceeded. It is a distinct
	// classification from ErrModelUnavailable so callers can apply different
	// backoff or alerting policy to throttling versus outages.
	ErrModelRateLimited = errors.New("context fabric model runtime rate limited")
	// ErrModelCancelled classifies a generation ATTEMPT that never reached
	// the provider at all because the caller's own context was already
	// canceled or past its deadline before this attempt began (CHAOS-5577,
	// ADR 0008 "cancelled"). It is a distinct classification from
	// ErrModelUnavailable, which continues to cover a call that WAS in
	// flight -- already sent to the provider -- when its context was
	// canceled or timed out; that in-call case keeps its existing
	// "unavailable" receipt outcome unchanged. genkitruntime.withRetry is
	// the one place that can tell the two apart (its own ctx.Err() check
	// runs strictly before the per-attempt call is placed), so it is the
	// only site that wraps an error with this sentinel.
	ErrModelCancelled = errors.New("context fabric model runtime call not attempted: context already done")
	// ErrInterpretationRejected classifies an InterpretQuestion failure
	// caused by ACR's OWN model-facing bound validation
	// (InterpretedQuestion.Validate, contracts/v1) rejecting the model's
	// structured interpretation -- as opposed to a provider/transport/
	// schema-level failure (genkitruntime.classifyModelError), which stays
	// a bare ErrModelOutput. It always wraps ErrModelOutput too (see
	// RuntimeQuestionInterpreter.Interpret), so every existing
	// errors.Is(err, ErrModelOutput) caller (e.g. receiptOutcomeForError)
	// is unaffected; this is a strictly more specific classification a
	// caller can check FIRST to tell the two apart (CHAOS-3784: the
	// investigations route previously reported the identical opaque
	// response for both).
	ErrInterpretationRejected = errors.New("context fabric interpretation rejected")
	// ErrSynthesisRejected is ErrInterpretationRejected's synthesis-side
	// counterpart: SynthesisDraft.ValidateAgainst rejected the model's
	// synthesis draft, whether for a length/count bound or a claim-
	// binding/grounding rule.
	ErrSynthesisRejected = errors.New("context fabric synthesis rejected")
	// ErrModelInputTooLarge identifies a model call that was not placed
	// because its encoded input is larger than the runtime's input bound.
	// It always arrives inside a *ModelInputOverflow, which carries the two
	// byte counts.
	ErrModelInputTooLarge = errors.New("context fabric model input exceeds the input bound")
	// ErrModelReceiptUnrecorded identifies a model call whose execution
	// receipt was refused by its own validation or by the receipt sink.
	ErrModelReceiptUnrecorded = errors.New("context fabric model receipt not recorded")
	// ErrModelReceiptSinkUnavailable narrows ErrModelReceiptUnrecorded to a
	// receipt that passed validation and whose sink write failed. The write
	// can fail transiently, so a retry may succeed; a receipt that fails its
	// own validation is a deterministic ACR defect and never carries it.
	ErrModelReceiptSinkUnavailable = errors.New("context fabric model receipt sink unavailable")
	// ErrModelRetriesExhausted marks a call failure the runtime ended because
	// its own attempt budget was used on a retryable class. It is the
	// runtime's own terminal fact: a transient failure without it ended before
	// the budget was used, and its error stands.
	ErrModelRetriesExhausted = errors.New("context fabric model runtime retries exhausted")
	// ErrModelTimeout marks a model attempt that ended on its own per-attempt
	// deadline (ACR_CONTEXT_FABRIC_MODEL_TIMEOUT) while the caller's context was
	// still live. It always wraps the original deadline error, so
	// errors.Is(err, context.DeadlineExceeded) still holds.
	ErrModelTimeout = errors.New("context fabric model attempt exceeded its own timeout")
)

// ModelInputOverflow is the error a model runtime returns in place of a call
// whose encoded input exceeds its bound. Bytes is the encoded input size and
// MaxBytes the bound; both are counts, never content.
type ModelInputOverflow struct {
	Bytes    int
	MaxBytes int
}

func (o *ModelInputOverflow) Error() string {
	return fmt.Sprintf("%s: %d bytes, bound %d bytes", ErrModelInputTooLarge.Error(), o.Bytes, o.MaxBytes)
}

func (o *ModelInputOverflow) Unwrap() error { return ErrModelInputTooLarge }

// ModelBoundViolation carries the specific contracts/v1
// ContextFabricModelFacingBounds entry a rejected interpretation or
// synthesis draft violated, when the rejection is attributable to one
// (contractsv1.DiagnoseContextFabric*Bound). It is never constructed for a
// business-rule rejection (an invalid enum, a missing claim binding) --
// those carry ErrInterpretationRejected/ErrSynthesisRejected alone, with no
// ModelBoundViolation in the chain, since there is no single bound name to
// report. Bound is always one of the fixed, ACR-owned registry names; it
// never contains model output.
type ModelBoundViolation struct {
	Bound string
	// ClaimIndex is the zero-based index into SynthesisDraft.ClaimedFacts
	// the violated Bound is attributable to, or -1 when Bound is not
	// claim-scoped (an interpretation bound, or a driver/finding bound).
	// Set only by ClassifySynthesisRejection (via claimIndexForBound in
	// bound_diagnosis.go), CHAOS-4355 follow-up, so a server-side log line
	// can name WHICH claim tripped a rejection without exposing any
	// model-authored content.
	ClaimIndex int
	err        error
}

func (e *ModelBoundViolation) Error() string { return e.err.Error() }
func (e *ModelBoundViolation) Unwrap() error { return e.err }

// NewModelBoundViolation constructs a *ModelBoundViolation wrapping err with
// the given registry bound name. Exported so a caller that already knows
// the violated bound -- or a test simulating one -- can attach it without
// reaching into an unexported field. ClaimIndex defaults to -1 (not
// claim-scoped); ClassifySynthesisRejection overwrites it after
// construction when the diagnosed bound came from the claims loop.
func NewModelBoundViolation(bound string, err error) *ModelBoundViolation {
	return &ModelBoundViolation{Bound: bound, ClaimIndex: -1, err: err}
}

// withBoundViolation wraps err in a *ModelBoundViolation carrying bound when
// diagnosed is true, or returns err unchanged otherwise.
func withBoundViolation(err error, bound string, diagnosed bool) error {
	if !diagnosed {
		return err
	}
	return NewModelBoundViolation(bound, err)
}

type ModelOperation string

const (
	ModelOperationInterpret  ModelOperation = "interpret"
	ModelOperationSynthesize ModelOperation = "synthesize"
	// ModelOperationPhraseOffers (CHAOS-4171 PR2) is the SECOND bounded
	// model call's own receipt operation -- always a call distinct from,
	// and running strictly after, ModelOperationInterpret produced the
	// interpretation composeStructureNeeds built its offers from. See
	// chaos4171_offer_phrasing.go.
	ModelOperationPhraseOffers ModelOperation = "phrase_offers"
	// ModelOperationPlanReads (CHAOS-13002) is the read planner's call: the
	// model picks fact kinds for a question no fixed family serves.
	ModelOperationPlanReads ModelOperation = "plan_reads"
)

type ModelUsage struct {
	InputTokens  int `json:"input_tokens,omitempty"`
	OutputTokens int `json:"output_tokens,omitempty"`
	TotalTokens  int `json:"total_tokens,omitempty"`
}

type ModelExecutionReceipt struct {
	Operation        ModelOperation `json:"operation"`
	Provider         string         `json:"provider"`
	Model            string         `json:"model"`
	ModelVersion     string         `json:"model_version"`
	PromptVersion    string         `json:"prompt_version"`
	SchemaVersion    string         `json:"schema_version"`
	EvaluatorVersion string         `json:"evaluator_version"`
	StartedAt        time.Time      `json:"started_at"`
	CompletedAt      time.Time      `json:"completed_at"`
	Attempts         int            `json:"attempts"`
	InputDigest      string         `json:"input_digest"`
	OutputDigest     string         `json:"output_digest,omitempty"`
	Usage            ModelUsage     `json:"usage,omitempty"`
	FallbackUsed     bool           `json:"fallback_used"`
	Outcome          string         `json:"outcome"`
	// RequestID correlates this receipt back to the originating
	// InvestigationRequest (CHAOS-3889, audit MED item "ModelExecutionReceipt
	// has no request_id column"). Optional and best-effort: a genkitruntime
	// caller stamps it from InvestigationRequest.RequestID /
	// SynthesisInput.Request.RequestID when building the receipt, but a
	// receipt built before this field existed, or by a ModelRuntime that
	// never received one, is still a valid receipt with RequestID empty --
	// Validate() below only bounds it when present, never requires it.
	RequestID string `json:"request_id,omitempty"`
	// SynthesisInputBytes and SynthesisInputMaxBytes are the encoded size of a
	// synthesize call's input and the bound it was measured against. They feed
	// the headroom line only and are never persisted.
	SynthesisInputBytes    int `json:"-"`
	SynthesisInputMaxBytes int `json:"-"`
	// WindowClass/WindowConfidence/WindowClassUnrecognized (CHAOS-3900 W0,
	// SHADOW ONLY -- see chaos3900_window_vocab.go's package doc comment):
	// the sanitized closed-vocabulary window classification an Interpret
	// call produced, captured here rather than on InterpretedQuestion so
	// this stays off the published wire contract for a slice that ships no
	// consumer of it. Omitempty: every receipt built before this field
	// existed, and every Operation=synthesize receipt (this classification
	// exists only for interpretation), has it absent, not a present zero
	// value -- the same asymmetry-avoidance ModelIdentity's own doc comment
	// on this struct already explains.
	WindowClass             WindowClass      `json:"window_class,omitempty"`
	WindowConfidence        WindowConfidence `json:"window_confidence,omitempty"`
	WindowClassUnrecognized bool             `json:"window_class_unrecognized,omitempty"`
	// QuestionFamily/GroupKind/ScopeAnchorTerm and their sanitize-outcome
	// flags (CHAOS-4632, SHADOW ONLY -- see
	// chaos4632_question_family_vocab.go's package-level note) are the
	// model's own family pick and the two NEW structure signals the §4.2
	// precedence table keys on, captured HERE and deliberately NOT on
	// InterpretedQuestion.
	//
	// WHY HERE AND NOT ON THE INTERPRETATION. InterpretedQuestion is a
	// type ALIAS to contractsv1.ContextFabricInterpretedQuestion
	// (model.go:299), so adding a field to it IS a wire-contract widening
	// -- and ask-dev validates with additionalProperties:false under
	// strictSchema:true and fails closed to acr_contract_violation, which
	// makes an "additive" v1 field a BREAKING change for the deployed
	// consumer (CHAOS-4623; lane-rig-refresh proved it by breaking the
	// shared rig with #336's render_shape field). The design's §9-S2 gate
	// cell therefore requires the cheaper falsification FIRST: capture
	// receipt-only, measure labelled semantic correctness including
	// NEGATIVE cases, and only then move a contract. This is the exact
	// sequence CHAOS-3900 W0 -> W1 followed for WindowClass above.
	//
	// GroupKind is closed against the ContextFabricSubjectKind registry.
	// ScopeAnchorTerm is a FREE STRING and is NOT closed against anything
	// -- it is a retrieval pointer, never a value; nothing branches on its
	// text. It is bounded and truncation is reported rather than silent.
	// It is never logged (see chaos4632_question_family_telemetry.go).
	//
	// omitempty throughout, for the identical asymmetry-avoidance reason
	// WindowClass's own comment above gives: every receipt written before
	// these fields existed, and every non-interpret receipt, has them
	// absent rather than present-and-empty.
	QuestionFamily             QuestionFamily `json:"question_family,omitempty"`
	QuestionFamilyUnrecognized bool           `json:"question_family_unrecognized,omitempty"`
	GroupKind                  SubjectKind    `json:"group_kind,omitempty"`
	GroupKindUnrecognized      bool           `json:"group_kind_unrecognized,omitempty"`
	// GroupKindSource names where GroupKind came from: the model's own flat
	// group_kind hint, or the group kind of the frame the same call
	// proposed (adoptGroupHintFromFrame). Empty when GroupKind is empty.
	GroupKindSource          GroupHintSource `json:"group_kind_source,omitempty"`
	ScopeAnchorTerm          string          `json:"scope_anchor_term,omitempty"`
	ScopeAnchorTermTruncated bool            `json:"scope_anchor_term_truncated,omitempty"`
	// ScopeAnchorKind and RequestedSubjectKind are the two halves of
	// §4.2 row 2's ASYMMETRY test ("ScopeAnchorTerm set AND the question
	// asks about a different kind than the anchor's"). Both are closed
	// against the ContextFabricSubjectKind registry.
	//
	// They are on the receipt, and not merely passed through in memory,
	// because the labelled semantic-correctness measurement this slice
	// exists to make has to SCORE them: "was the emitted anchor kind the
	// right kind" and "was the emitted requested kind the right kind" are
	// two of the labels, and a signal that is never durably captured
	// cannot be scored after the fact -- it would have to be re-derived
	// by re-running, which is exactly the artifact-diagnosability rule
	// AGENTS.md forbids relying on.
	ScopeAnchorKind      SubjectKind `json:"scope_anchor_kind,omitempty"`
	RequestedSubjectKind SubjectKind `json:"requested_subject_kind,omitempty"`
	// statedKind is the one kind the caller stated on this request (CHAOS-12548).
	// It is the request's and not the model's, so it is never persisted.
	statedKind SubjectKind
	// The matching unrecognized flags. Every out-of-vocabulary emission
	// must be COUNTABLE, because the gating measurement scores false
	// emission: without these, a model inventing kind names is recorded
	// identically to one correctly emitting nothing.
	ScopeAnchorKindUnrecognized      bool `json:"scope_anchor_kind_unrecognized,omitempty"`
	RequestedSubjectKindUnrecognized bool `json:"requested_subject_kind_unrecognized,omitempty"`
	// QuestionFrame and its validation outcome (CHAOS-4452 stage 2,
	// SHADOW ONLY -- see frame_vocab.go's package-level note)
	// are the compositional frame the model proposed and the server
	// validated, captured HERE for exactly the reasons the two blocks
	// above give and one more that is specific to this slice.
	//
	// THE SAME RECEIPT-FIRST SEQUENCE, one layer up. §13.4.3 states phase
	// 1 in as many words: "the frame is derived, validated, persisted on
	// the RECEIPT ONLY and telemetered; the shipped §4.2 precedence table
	// still decides the family... No wire field, so no two-step deploy in
	// phase 1." The promotion to a schema-OPTIONAL wire field behind an
	// ask-dev pin bump is phase 2 and is gated on this shadow's data.
	//
	// THE SLICE-SPECIFIC REASON: the S7b-i gate is LABELLED SEMANTIC
	// CORRECTNESS OF THE WHOLE EXPRESSION with negative cases -- "is the
	// emitted Kind right, and are its variant's fields right" -- plus
	// invariant-failure and repair-success rates. None of that is
	// scoreable from an outcome alone; it needs the object that was
	// scored, durably, or the measurement would have to be re-derived by
	// re-running, which is precisely the artifact-diagnosability rule
	// AGENTS.md forbids relying on. Emission RATE is the wrong metric
	// here twice over, and §4.2 already says why: a model reliably
	// emitting a spurious structured field scores 100% on emission and
	// builds the wrong answer.
	//
	// TERMS AND ANCHOR TERMS ARE ON THE RECEIPT AND NEVER IN TELEMETRY.
	// They are free-form model output, bounded by SanitizeSubjectTerms,
	// and the same rule ScopeAnchorTerm above is held to applies: durable
	// capture for scoring, closed enums only in any log line (see
	// frame_telemetry.go, which carries no term field at all).
	//
	// omitempty throughout, on the identical asymmetry-avoidance ground:
	// every receipt written before these fields existed, and every
	// non-interpret receipt, has them absent rather than
	// present-and-empty.
	QuestionFrame *QuestionFrame `json:"question_frame,omitempty"`
	// FrameOutcome is the closed §13.6 outcome vocabulary value. Present
	// on every interpret receipt whose frame reached validation,
	// INCLUDING valid ones -- the denominator has to be countable, and a
	// field that appears only on failures makes "never rejected" and
	// "never ran" the same observation.
	FrameOutcome FrameValidationOutcome `json:"frame_outcome,omitempty"`
	// FrameFailedInvariant is the FIRST failed invariant in table order,
	// i1...i19, empty on a valid frame.
	FrameFailedInvariant FrameInvariant `json:"frame_failed_invariant,omitempty"`
	// TermlessNamedSubject: the proposal was a named_subject with no terms
	// and I3 (no_terms) was its only failure. Decided in resolveFrame by
	// termlessNamedSubjectOnly; no other code sets it.
	TermlessNamedSubject bool `json:"termless_named_subject,omitempty"`
	// TermlessScopeMemberKind: the proposal was a children_of_scope with no
	// anchor terms and I5 (no_anchor_terms) was its only failure; the value
	// is the member kind the model stated. Decided in resolveFrame by
	// termlessScopeMemberKindOnly; no other code sets it.
	TermlessScopeMemberKind SubjectKind `json:"termless_scope_member_kind,omitempty"`
	// FrameGateOutcome is the ORDERING verdict DecideFrameGate reached for
	// this receipt's frame -- validity and the refuse basis, decided here
	// at interpretation because that is where §13.5.2's order puts them,
	// and carried rather than re-derived downstream.
	//
	// Present on EVERY interpret receipt, including the ones that proposed
	// no frame (`not_proposed`), for the same countable-denominator reason
	// FrameOutcome above is: a verdict that appears only when it refuses
	// makes "never refused" and "never decided" one observation.
	FrameGateOutcome FrameGateOutcome `json:"frame_gate_outcome,omitempty"`
	// FrameGateRefuseBasis names the cohort discoverability reason when
	// FrameGateOutcome is refused_basis, empty otherwise.
	FrameGateRefuseBasis CohortDiscoverability `json:"frame_gate_refuse_basis,omitempty"`
	// FrameGateDeclaredMemberKind is the member kind the refused frame
	// named, empty unless FrameGateOutcome is refused_basis. It rides the
	// receipt for the same reason the basis does: outcome.Gate is REBUILT
	// from these fields, and a value the rebuild dropped would have to be
	// re-derived downstream from a frame that is nil by then.
	FrameGateDeclaredMemberKind SubjectKind `json:"frame_gate_declared_member_kind,omitempty"`
	FrameGoalsDropped           int         `json:"frame_goals_dropped,omitempty"`
	FrameTermsTruncated         int         `json:"frame_terms_truncated,omitempty"`
	FrameKindUnrecognized       bool        `json:"frame_kind_unrecognized,omitempty"`
	// FrameTemporalUnrecognized / FrameEmphasisDropped / FrameDimensionsDropped /
	// FrameMemberKindUnrecognized / FrameGroupKindUnrecognized close the
	// same countability gap the three fields above already closed for
	// Goals/Terms/Kind -- found by this PR's own merge-gate round 3:
	// sanitizeFrameOutput discarded the unrecognized/dropped signal for
	// every OTHER sanitized axis (Temporal, Emphasis, Dimensions, and
	// every MemberKind/GroupKind site across every subject-expression
	// variant, INCLUDING operands), so a model emitting an
	// out-of-vocabulary value on any of those axes was silently
	// indistinguishable from a model emitting nothing -- exactly the
	// violation FrameKindUnrecognized exists to prevent for the
	// discriminator, just missed for its siblings. MemberKind/GroupKind
	// are single flags rather than per-site counts because
	// SanitizeSubjectKind's signal is a bool, not a count, and (like
	// TermsTruncated above) the several call sites that can each supply a
	// member_kind -- the variant's own field, and every ExplicitSet
	// operand's -- OR into ONE flag per axis name rather than one field
	// per call site.
	// RequirementCellsDerived / RequirementCellsUnserved /
	// RequirementDerivationVersion are the obligation -> requirement
	// layer's per-call measurement, durably captured for the same reason
	// the frame itself is: a persisted receipt must be replayable against
	// the table that produced it, and the derivation table is versioned.
	//
	// COUNTS AND A VERSION, never the rows. The rows carry subject KINDS,
	// which are closed vocabulary, but writing them here would put a
	// growing per-call structure on every interpret receipt to answer a
	// question the counts plus the version already answer -- and the
	// per-cell detail belongs to the regenerated trace artifact, which is
	// a review surface rather than a runtime record.
	//
	// All three are classified in reuse_key_completeness_test.go as
	// EXCLUDED from ReuseKey, on the same ground QuestionFrame itself is:
	// nothing downstream reads the requirement rows in the shadow phase,
	// so they cannot make a reused answer wrong. The exclusion is owed a
	// revisit at promotion, when the rows start driving assembly.
	RequirementCellsDerived      int    `json:"requirement_cells_derived,omitempty"`
	RequirementCellsUnserved     int    `json:"requirement_cells_unserved,omitempty"`
	RequirementDerivationVersion string `json:"requirement_derivation_version,omitempty"`

	FrameTemporalUnrecognized   bool `json:"frame_temporal_unrecognized,omitempty"`
	FrameEmphasisDropped        int  `json:"frame_emphasis_dropped,omitempty"`
	FrameDimensionsDropped      int  `json:"frame_dimensions_dropped,omitempty"`
	FrameMemberKindUnrecognized bool `json:"frame_member_kind_unrecognized,omitempty"`
	FrameGroupKindUnrecognized  bool `json:"frame_group_kind_unrecognized,omitempty"`
	// FrameMemberQualifierUnrecognized records that the model supplied a
	// non-empty qualifier outside the recognized vocabulary. The frame keeps
	// an explicit carrier marker so this signal cannot be mistaken for an
	// omitted, unqualified member set.
	FrameMemberQualifierUnrecognized bool `json:"frame_member_qualifier_unrecognized,omitempty"`
	// RequestedJudgmentRepair carries a bounded repair's
	// FrameRepairCarry.RequestedJudgment out of resolveFrame's scope --
	// interpretOneSample reads it, after resolveFrame returns, to overwrite
	// the SAME interpretation's InterpretedQuestion.RequestedJudgment: that
	// field is a separate return value resolveFrame cannot reach, and a
	// repair that changes Goals leaves it stating the pre-repair goal (e.g.
	// "compare") to every reader downstream that receives the
	// interpretation, not the receipt -- synthesis's own input among them.
	// Empty whenever no repair populated FrameRepairCarry.RequestedJudgment,
	// which interpretOneSample treats as "leave the model's own text alone".
	RequestedJudgmentRepair string `json:"requested_judgment_repair,omitempty"`
	// InterpretationRejectionReason names WHICH rule in
	// InterpretedQuestion.Validate() rejected this interpretation -- the
	// interpret-side counterpart of the synthesis decision line's own
	// rejection_reason, which has named the synthesis rule since
	// CHAOS-4522. Before this field, an interpretation rejection was
	// recorded ONLY as Outcome="invalid_output", which is the same value a
	// malformed model response produces; the durable receipt could not
	// distinguish "the model returned something unparseable" from "the
	// model returned a well-formed interpretation that violated a specific
	// named rule".
	//
	// It is on the RECEIPT and not only on the log line because the
	// receipt is the durable artifact: a rejection rate broken down by
	// rule, over a real question corpus, is answerable by querying stored
	// receipts and is not answerable from logs that have rotated. That is
	// the same reasoning ScopeAnchorKind's own comment above gives for
	// capturing a signal rather than re-deriving it.
	//
	// Set on the interpret path ONLY, and only on a rejection -- never on
	// success, and never on a synthesize or phrase_offers receipt. Note it
	// IS set when the primary's own generation failed and a configured
	// fallback then produced an interpretation that was itself rejected:
	// the fallback's error is what the caller receives, so the fallback's
	// rule is the one to name.
	// omitempty for the identical asymmetry-avoidance reason WindowClass
	// and QuestionFamily both give: absent, not present-and-empty, on
	// every receipt that has no rejection to describe.
	//
	// SHADOW ONLY, like every field above it: no wire surface, no schema,
	// no OpenAPI, no MCP, no migration.
	InterpretationRejectionReason InterpretationRejectionReason `json:"interpretation_rejection_reason,omitempty"`
}

func (r ModelExecutionReceipt) Validate() error {
	if r.Operation != ModelOperationInterpret && r.Operation != ModelOperationSynthesize && r.Operation != ModelOperationPhraseOffers && r.Operation != ModelOperationPlanReads {
		return fmt.Errorf("model receipt operation is invalid")
	}
	for name, value := range map[string]string{
		"provider": r.Provider, "model": r.Model, "model_version": r.ModelVersion,
		"prompt_version": r.PromptVersion, "schema_version": r.SchemaVersion,
		"evaluator_version": r.EvaluatorVersion, "input_digest": r.InputDigest,
		"outcome": r.Outcome,
	} {
		if strings.TrimSpace(value) == "" || len(value) > 256 {
			return fmt.Errorf("model receipt %s is invalid", name)
		}
	}
	if r.StartedAt.IsZero() || r.CompletedAt.IsZero() || r.CompletedAt.Before(r.StartedAt) || r.Attempts < 1 || r.Attempts > 8 {
		return fmt.Errorf("model receipt timing or attempts are invalid")
	}
	if len(r.InputDigest) != 64 || (r.OutputDigest != "" && len(r.OutputDigest) != 64) {
		return fmt.Errorf("model receipt digest is invalid")
	}
	if r.Usage.InputTokens < 0 || r.Usage.OutputTokens < 0 || r.Usage.TotalTokens < 0 {
		return fmt.Errorf("model receipt usage is invalid")
	}
	if len(r.RequestID) > 256 {
		return fmt.Errorf("model receipt request_id is invalid")
	}
	if r.GroupKindSource != "" && r.GroupKindSource != GroupHintSourceModel && r.GroupKindSource != GroupHintSourceFrame {
		return fmt.Errorf("model receipt group_kind_source is invalid")
	}
	// CHAOS-3900 W0: the closed-vocabulary guarantee on WindowClass/
	// WindowConfidence must live HERE, at the receipt's own persistence
	// boundary (pgmodelreceipts.Store.RecordModelExecution calls Validate()
	// before json.Marshal, store.go) -- not only inside
	// genkitruntime.sanitizeWindowOutput, which is a property of today's
	// ONE ModelRuntime implementation, not of ModelExecutionReceipt itself.
	// Without this, a future ModelRuntime that assigns
	// WindowClass(rawModelString) directly, skipping sanitization, could
	// land question-derived free text in a durable artifact -- exactly
	// the class of bound this repo's other closed-vocab receipt/contract
	// fields are enforced against at their own persistence boundary, not
	// merely by convention in the one caller that happens to sanitize
	// today. Empty stays legal (genuinely "unset").
	if r.WindowClass != "" && !ValidWindowClass(r.WindowClass) {
		return fmt.Errorf("model receipt window_class is invalid")
	}
	if r.WindowConfidence != "" && !ValidWindowConfidence(r.WindowConfidence) {
		return fmt.Errorf("model receipt window_confidence is invalid")
	}
	// The SAME rule as WindowClass immediately above, and it belongs here
	// for the identical reason: the closed-vocabulary guarantee on
	// InterpretationRejectionReason must live at the receipt's own
	// PERSISTENCE boundary, not only inside the one path that happens to
	// set it correctly today.
	//
	// This was a real hole, not a hypothetical one: the field is exported
	// on an exported struct, ModelExecutionReceipt.Validate() did not check
	// it, and recordModelReceipt forwards the receipt to the sink
	// unchanged -- so a caller assigning
	// InterpretationRejectionReason(rawModelString) landed corpus text,
	// newlines included, verbatim in a durable artifact. Canonicalizing in
	// NewInterpretationRejection and InterpretationRejectionReasonOf
	// protects the error path only; it is a property of those functions,
	// never of this struct. Empty stays legal (genuinely "no rejection").
	if r.InterpretationRejectionReason != "" && !contractsv1.ValidContextFabricInterpretationRejectionReason(r.InterpretationRejectionReason) {
		return fmt.Errorf("model receipt interpretation_rejection_reason is invalid")
	}
	return nil
}

// ModelReceiptSink durably records every model execution receipt
// (success, fallback, invalid_output, rate_limited, unavailable, or
// cancelled). It is
// also the defined evaluator seam for CHAOS-3756: an evaluator consumes
// EvaluatorVersion-keyed receipts from this sink asynchronously, outside the
// synchronous investigation path, rather than calling back into the model
// in-band. See ADR 0008's "Evaluator seam" section.
type ModelReceiptSink interface {
	RecordModelExecution(context.Context, storage.Principal, ModelExecutionReceipt) error
}

type SynthesisDraft struct {
	Status              InvestigationStatus `json:"status"`
	DirectJudgment      string              `json:"direct_judgment"`
	CurrentState        string              `json:"current_state"`
	StrongestPressures  []string            `json:"strongest_pressures"`
	Drivers             []DriverJudgment    `json:"drivers"`
	RemainingWork       []Finding           `json:"remaining_work"`
	ReadinessGaps       []Finding           `json:"readiness_gaps"`
	Conflicts           []Finding           `json:"conflicts"`
	Limitations         []string            `json:"limitations"`
	EvidenceRefIDs      []string            `json:"evidence_ref_ids"`
	ClaimedFacts        []ClaimedFact       `json:"claimed_facts"`
	DeterministicAnswer string              `json:"deterministic_answer"`
	Warnings            []string            `json:"warnings"`
	// scoresWithheld are the claims of a declared score the draft carried without its drivers table; vetSynthesisDraft
	// removes them (decision K7). Bookkeeping for the disclosure.
	scoresWithheld []withheldScore
	// ungroundedDropped counts the claims, drivers and findings DropUngroundedSynthesisItems left out; composeSynthesisResult
	// discloses it.
	ungroundedDropped int
	ungroundedReasons map[SynthesisRejectionReason]int
	// CoverageDisclosures (CHAOS-4690 Commit F, design §4.1) is the
	// LENIENTLY-decoded model-authored coverage_disclosures subdocument --
	// the ONE new model-authorable surface this commit adds. It is nil
	// whenever the model omitted the field (or sent JSON null) AND
	// whenever CoverageDisclosuresUndecodable is true (see that field's
	// own doc comment) -- so nil alone never distinguishes "nothing
	// offered" from "offered something we could not parse"; that is
	// exactly what CoverageDisclosuresUndecodable is for. Nothing here is
	// guard-verified yet -- applyCoverageDisclosures (below) is the only
	// consumer, and it checks ref closure, uniqueness, bounds, and the
	// digit ban against the SAME merged result.Coverage.Details the
	// caller is about to serve before applying a single entry.
	CoverageDisclosures []CoverageDisclosure `json:"-"`
	// CoverageDisclosuresUndecodable is true when the model's raw
	// coverage_disclosures value was present (non-empty, non-null) but
	// failed to unmarshal into []CoverageDisclosure -- e.g.
	// `"coverage_disclosures":[{"detail_id":"cov-01","text":17}]` (design
	// §4.1's r2 F1 scenario: schema validation cannot catch this because
	// the field is deliberately unconstrained, genkitruntime.synthesisOutput's
	// own doc comment explains why). This is a LENIENT decode failure,
	// never an error: the whole synthesis answer must still be served,
	// Label-only, with telemetry outcome discarded_undecodable
	// distinguishing it from the ordinary "nothing offered" absent
	// outcome (CoverageDisclosures nil, this false).
	CoverageDisclosuresUndecodable bool `json:"-"`
}

// CoverageDisclosure is one model-authored, UNGUARDED phrasing for one
// coverage detail -- the raw entry shape of the synthesis model's
// coverage_disclosures subdocument (CHAOS-4690 Commit F, design §4.1).
// Membership (DetailID must name a real detail on the result's own merged
// Coverage.Details), uniqueness, bounds, and the digit ban are all
// enforced by applyCoverageDisclosures, never here -- this type carries
// exactly what the model said, nothing more.
type CoverageDisclosure struct {
	// DetailID/Text carry explicit json tags (snake_case) because this
	// type is unmarshalled directly off the model's raw JSON
	// (genkitruntime.parseCoverageDisclosures) -- Go's default,
	// tag-less field matching would never match "detail_id"/"text"
	// against DetailID/Text.
	DetailID string `json:"detail_id"`
	Text     string `json:"text"`
}

// synthesisAllowedPathsAndEvidence is the path and evidence-ref closure a
// synthesis draft may cite, shared by ValidateAgainst and the ungrounded-item
// drop so the two cannot disagree on what is citable.
func synthesisAllowedPathsAndEvidence(input SynthesisInput) (allowedPaths, allowedEvidence map[string]struct{}) {
	allowedPaths = make(map[string]struct{}, len(input.Graph.Paths))
	allowedEvidence = make(map[string]struct{})
	for _, path := range input.Graph.Paths {
		allowedPaths[path.PathID] = struct{}{}
		for _, evidenceRefID := range path.EvidenceRefIDs {
			allowedEvidence[evidenceRefID] = struct{}{}
		}
		for _, edge := range path.Edges {
			for _, evidenceRefID := range edge.EvidenceRefIDs {
				allowedEvidence[evidenceRefID] = struct{}{}
			}
		}
	}
	for _, evidenceRefID := range input.Graph.EvidenceRefIDs {
		allowedEvidence[evidenceRefID] = struct{}{}
	}
	// CHAOS-4522: the cohort's OWN per-member evidence. synthesisSubjects
	// has admitted input.Graph.Cohort.Members[].Subject since CHAOS-4398,
	// and synthesisInputFromDomain SHOWS the model the whole Cohort --
	// including each member's EvidenceRefIDs -- but this closure was never
	// widened to match, so a member's evidence ref was displayed to the
	// model and then rejected as "unknown evidence" when the model cited
	// it. On the live three-team discovered_cohort answer that is not
	// hypothetical: the cohort ranks team:gh:ops-team, whose only evidence
	// ref is acr:v1:team:gh:ops-team, and no canonical fact exists for that
	// member, so nothing else in this closure could ever supply it. Every
	// attempt at that answer died here. These refs are engine-minted from
	// the cohort ACR itself built, exactly like the path/fact/candidate
	// refs above -- admitting them widens nothing the model could forge.
	if input.Graph.Cohort != nil {
		for _, member := range input.Graph.Cohort.Members {
			for _, evidenceRefID := range member.EvidenceRefIDs {
				allowedEvidence[evidenceRefID] = struct{}{}
			}
		}
	}
	for _, fact := range input.Facts.Facts {
		for _, evidenceRefID := range fact.EvidenceRefIDs {
			allowedEvidence[evidenceRefID] = struct{}{}
		}
	}
	for _, candidate := range input.Graph.Resolution.Candidates {
		for _, evidenceRefID := range candidate.EvidenceRefIDs {
			allowedEvidence[evidenceRefID] = struct{}{}
		}
	}
	// CHAOS-4962, the same display/validate asymmetry on the evidence axis:
	// the payload hands the model the engine's own driver candidates, each
	// carrying its EvidenceRefIDs, and answer_reuse_degrade serves those
	// candidates verbatim as the answer's Drivers -- so their evidence was
	// simultaneously good enough for ACR to publish and "unknown" when the
	// model cited it. Engine-minted, exactly like the path/fact/cohort refs
	// above; admitting them widens nothing the model could forge.
	for _, candidate := range input.Graph.DriverCandidates {
		for _, evidenceRefID := range candidate.EvidenceRefIDs {
			allowedEvidence[evidenceRefID] = struct{}{}
		}
	}
	return allowedPaths, allowedEvidence
}

func (d SynthesisDraft) ValidateAgainst(input SynthesisInput) error {
	switch d.Status {
	case InvestigationComplete, InvestigationPartial, InvestigationDegraded, InvestigationClarificationRequired, InvestigationNoMatch:
	default:
		return rejectSynthesis(RejectionReasonStatusInvalid, "synthesis draft status is invalid")
	}
	allowedSubjects := synthesisSubjects(input)
	// allowedSubjects is what the model may cite; payloadSubjects is
	// everything it was SHOWN; uncitableShown is the part of the latter that
	// is deliberately not the former. The three subject-scope rejections
	// below classify the rejecting subject against all three -- telemetry
	// only, no effect on the decision. See SynthesisSubjectScopeBasis.
	// Computed LAZILY: the census marshals the payload, and an answer that
	// validates cleanly must not pay for diagnosis it never needs. Only a
	// subject-scope rejection reaches scopeBasis, and rejections are the
	// minority path.
	var payloadSubjects map[string]struct{}
	var uncitableShown map[string]struct{}
	censusOK, censusDone := false, false
	scopeBasis := func(subject SubjectRef) SynthesisSubjectScopeBasis {
		if !censusDone {
			payloadSubjects, censusOK = synthesisPayloadSubjects(input)
			uncitableShown = synthesisUncitableShownSubjects(input)
			censusDone = true
		}
		if !censusOK {
			// No census, no claim -- but SAY so. An empty set would classify
			// every rejected subject as "absent", blaming the model on the
			// strength of a measurement that did not happen; an omitted field
			// would hide the broken instrument behind a shape that also means
			// "not a subject-scope rejection".
			return synthesisSubjectScopeBasisUnavailable()
		}
		return synthesisSubjectScopeBasis(subject, payloadSubjects, uncitableShown)
	}
	// canonicalLabels binds every subject the model can legally reference
	// to the ONE label the investigation input actually carries for that
	// canonical ID (graph resolution, cohort, paths, and canonical facts
	// are the sources of truth). A model-supplied SubjectRef whose
	// CanonicalID is in-bounds but whose Label diverges from that is a
	// forged/rewritten label -- e.g. presenting a project under a
	// different name than the one the graph actually resolved -- and must
	// be rejected the same as an out-of-bounds subject (CHAOS-3755
	// adversarial review finding H3).
	canonicalLabels := canonicalSubjectLabels(input)
	allowedPaths, allowedEvidence := synthesisAllowedPathsAndEvidence(input)
	for _, evidenceRefID := range d.EvidenceRefIDs {
		if _, ok := allowedEvidence[evidenceRefID]; !ok {
			return rejectSynthesis(RejectionReasonEvidenceUnknown, "synthesis references unknown evidence %q", evidenceRefID)
		}
	}
	// Value-level evidence closure (CHAOS-3755 must-do): structural
	// grounding above only proves a citation exists, not that its claimed
	// value agrees with the canonical fact it's supposedly grounded in --
	// a synthesis draft claiming "release-ready" against a canonical
	// release_ready=false fact would pass every check above unchanged.
	// ClaimedFacts closes that gap deterministically: every claim must
	// resolve to an actually-observed canonical fact field, by exact
	// struct equality, not wording.
	claimedByID := make(map[string]ClaimedFact, len(d.ClaimedFacts))
	for _, claim := range d.ClaimedFacts {
		if err := claim.Validate(); err != nil {
			clause, _, _ := contractsv1.DiagnoseContextFabricClaimedFactClause(claim)
			return rejectSynthesisClause(RejectionReasonClaimInvalid, clause, "claimed_facts: %w", err)
		}
		// CHAOS-4347 codex round-3, still true under CHAOS-4355: Rows
		// (ContextFabricClaimedFact.Rows) is a producer-facing
		// renderable-table capability, and the value-level closure two
		// lines below only compares the scalar Value against the
		// canonical fact -- so a model attaching a Rows array to an
		// otherwise-valid, closure-passing scalar claim would sail
		// through completely unchecked, fabricated table content riding
		// on a real citation. CHAOS-4355 routes Rows into a claim, but
		// ONLY by the engine copying them verbatim from the canonical
		// fact the claim cites, in attachCanonicalRows, AFTER this
		// validation passes -- so a model-authored claim setting Rows
		// itself still fails closed here, unconditionally, the same
		// "retract rather than trust an unverified assertion" posture
		// CHAOS-4085's commit-affirmation gate already applies to
		// everything else in this function.
		if len(claim.Rows) > 0 {
			return rejectSynthesis(RejectionReasonClaimRowsModelAuthored, "claimed fact %q sets rows directly -- rows are attached from the cited canonical fact, never model-authored", claim.ClaimID)
		}
		// CHAOS-4682 (§5.1 P2): TimeSeriesRows is the SAME producer-facing
		// renderable-table capability as Rows above, applied to the
		// additive second table -- the identical reasoning, the identical
		// unconditional fail-closed rejection, a distinct reason so a
		// reader can tell the two apart.
		if len(claim.TimeSeriesRows) > 0 {
			return rejectSynthesis(RejectionReasonClaimTimeSeriesRowsModelAuthored, "claimed fact %q sets time_series_rows directly -- time_series_rows are attached from the cited canonical fact, never model-authored", claim.ClaimID)
		}
		// THE SERVER'S OWN CLAIM NAMESPACE IS RESERVED, refused here rather
		// than caught at final validation.
		//
		// The cardinality claim the server mints carries a fixed id per kind.
		// A model emitting that same string produces two claims with one id,
		// and whole-result validation then rejects the assembled answer --
		// taking the server's own claim, and the answer, down with it. Refused
		// at the boundary where model output is admitted, the collision cannot
		// form: the draft is rejected and re-drafted, which is what every other
		// model-authored-field rule on this loop already does.
		//
		// BY PREFIX, not by the individual ids. A kind added later inherits the
		// reservation without anyone remembering to extend a list.
		if strings.HasPrefix(claim.ClaimID, cardinalityClaimIDPrefix) {
			return rejectSynthesis(RejectionReasonClaimIDReservedNamespace, "claimed fact %q uses the reserved server claim namespace %q -- these ids are minted by the server, never model-authored", claim.ClaimID, cardinalityClaimIDPrefix)
		}
		if _, exists := claimedByID[claim.ClaimID]; exists {
			return rejectSynthesis(RejectionReasonClaimIDDuplicate, "claimed fact IDs must be unique")
		}
		claimedByID[claim.ClaimID] = claim
		if _, ok := allowedSubjects[subjectKeyForModel(claim.Subject)]; !ok {
			return rejectSynthesisSubject(RejectionReasonClaimSubjectOutOfScope, scopeBasis(claim.Subject), "claimed fact references subject outside the investigation")
		}
		if err := requireBoundLabel("claimed fact", claim.Subject, canonicalLabels); err != nil {
			return rejectSynthesis(RejectionReasonClaimSubjectLabelMismatch, "%w", err)
		}
		switch _, outcome := groundClaim(input.Facts.Facts, claim); outcome {
		case claimGrounded:
		case claimNoCanonicalFact:
			return rejectSynthesisClaim(RejectionReasonClaimNoCanonicalFact, 0, "claimed fact %s/%s has no canonical observation to ground it", claim.Kind, claim.Field)
		case claimFactIDUnknown:
			return rejectSynthesisClaim(RejectionReasonClaimNoCanonicalFact, canonicalFactGroupSize(input.Facts.Facts, claim), "claimed fact %s/%s cites fact_id %q, which names no supplied canonical fact of that kind and subject", claim.Kind, claim.Field, claim.FactID)
		case claimDerivationInputUnknown:
			return rejectSynthesisClaim(RejectionReasonClaimDerivationInputUnknown, 0, "derived claim %q names an input that is not a supplied numeric fact of its subject", claim.ClaimID)
		case claimDerivationValueMismatch:
			return rejectSynthesisClaim(RejectionReasonClaimDerivationValueMismatch, 0, "derived claim %q value is not reproducible from its named inputs", claim.ClaimID)
		case claimFieldUnobserved:
			return rejectSynthesisClaim(RejectionReasonClaimFieldUnobserved, canonicalFactGroupSize(input.Facts.Facts, claim), "claimed fact field %q was not canonically observed", claim.Field)
		default:
			return rejectSynthesisClaim(RejectionReasonClaimValueContradicts, canonicalFactGroupSize(input.Facts.Facts, claim), "claimed fact %q contradicts the canonical value observed for %s.%s", claim.ClaimID, claim.Kind, claim.Field)
		}
	}
	for _, driver := range d.Drivers {
		if err := driver.Validate(); err != nil {
			clause, _, _ := contractsv1.DiagnoseContextFabricDriverJudgmentClause(driver)
			return rejectSynthesisClause(RejectionReasonDriverInvalid, clause, "driver: %w", err)
		}
		for _, subject := range driver.AffectedSubjects {
			if _, ok := allowedSubjects[subjectKeyForModel(subject)]; !ok {
				return rejectSynthesisSubject(RejectionReasonDriverSubjectOutOfScope, scopeBasis(subject), "driver references subject outside the investigation")
			}
			if err := requireBoundLabel("driver", subject, canonicalLabels); err != nil {
				return rejectSynthesis(RejectionReasonDriverSubjectLabelMismatch, "%w", err)
			}
		}
		for _, pathID := range driver.PathIDs {
			if _, ok := allowedPaths[pathID]; !ok {
				return rejectSynthesis(RejectionReasonDriverPathUnknown, "driver references unknown path %q", pathID)
			}
		}
		for _, evidenceRefID := range driver.EvidenceRefIDs {
			if _, ok := allowedEvidence[evidenceRefID]; !ok {
				return rejectSynthesis(RejectionReasonDriverEvidenceUnknown, "driver references unknown evidence %q", evidenceRefID)
			}
		}
		if err := requireGroundedClaims("driver", driver.Category, driver.AffectedSubjects, allowedSubjects, driver.ClaimedFactIDs, claimedByID); err != nil {
			return rejectSynthesis(RejectionReasonDriverClaimUngrounded, "%w", err)
		}
		// The RELATIONAL rule. Everything above is per-subject, and the
		// allow-sets are global, so a driver naming Team A and also naming a
		// project owned by Team B passes every one of them while asserting
		// that the second is the first's business. Membership is the only
		// thing that can refute it, and the cohort's own groups are the only
		// place membership is recorded.
		if err := requireGroupMembershipClosure(driver.AffectedSubjects, input.Graph.Cohort); err != nil {
			return rejectSynthesis(RejectionReasonDriverGroupMemberForeign, "driver: %w", err)
		}
	}
	// Fixed slice, NOT a map: a map's iteration order is randomized per
	// run, so returning the first-rejected section's error from a map
	// range would make WHICH violation surfaces (when more than one
	// section has one) nondeterministic across runs -- and
	// diagnoseSynthesisDraftBound (bound_diagnosis.go) diagnoses in a
	// fixed order, so a random validation order could report a
	// violated_bound naming a section ValidateAgainst did NOT actually
	// reject (CHAOS-3784 round-3 R3-2). This order (remaining_work,
	// readiness_gaps, conflicts) matches diagnoseSynthesisDraftBound's
	// exactly, so the two can never disagree.
	for _, section := range []struct {
		name     string
		findings []Finding
	}{
		{"remaining_work", d.RemainingWork},
		{"readiness_gaps", d.ReadinessGaps},
		{"conflicts", d.Conflicts},
	} {
		name, findings := section.name, section.findings
		for _, finding := range findings {
			if err := finding.Validate(); err != nil {
				clause, _, _ := contractsv1.DiagnoseContextFabricFindingClause(finding)
				return rejectSynthesisClause(RejectionReasonFindingInvalid, clause, "%s: %w", name, err)
			}
			for _, subject := range finding.Subjects {
				if _, ok := allowedSubjects[subjectKeyForModel(subject)]; !ok {
					return rejectSynthesisSubject(RejectionReasonFindingSubjectOutOfScope, scopeBasis(subject), "%s references subject outside the investigation", name)
				}
				if err := requireBoundLabel(name, subject, canonicalLabels); err != nil {
					return rejectSynthesis(RejectionReasonFindingSubjectLabelMismatch, "%w", err)
				}
			}
			for _, evidenceRefID := range finding.EvidenceRefIDs {
				if _, ok := allowedEvidence[evidenceRefID]; !ok {
					return rejectSynthesis(RejectionReasonFindingEvidenceUnknown, "%s references unknown evidence %q", name, evidenceRefID)
				}
			}
			if err := requireGroundedClaims(name, finding.Kind, finding.Subjects, allowedSubjects, finding.ClaimedFactIDs, claimedByID); err != nil {
				return rejectSynthesis(RejectionReasonFindingClaimUngrounded, "%w", err)
			}
		}
	}
	return d.requireGroundedInstants(input)
}

// requireGroundedClaims checks that every ID in claimedFactIDs resolves
// inside claimed, that its claim is about a subject the citing driver/
// finding actually named (scopeSubjects -- or, when a finding declares no
// subjects of its own, any subject already established elsewhere in the
// investigation, via fallbackAllowed), and -- when category names a
// canonical-fact-shaped judgment per
// ContextFabricDriverCategoryRequiresClaimedFact -- that at least one
// referenced claim's Kind matches.
//
// The subject-scoping check (CHAOS-3755 adversarial review finding H1)
// matters independently of the value-equality check ValidateAgainst
// already does on each ClaimedFact: a driver whose AffectedSubjects is
// [project B] citing a perfectly true, canonically-grounded claim about
// project A is still a false public assertion -- it presents A's data as
// if it were about B. Binding every reference to the citing driver/
// finding's own subjects closes that.
//
// Catching all of this here (at model-output validation time, classified
// ErrModelOutput -> 502) rather than only later at
// InvestigationResult.Validate() (classified ErrInvalidResult -> 500)
// lets the route correctly attribute a closure-violating draft to the
// model, not to ACR.
// requireGroupMembershipClosure rejects a driver that names a cohort GROUP
// alongside a subject that group does not contain.
//
// The rule, stated once: if a driver names a group, every OTHER subject it
// names must be that group's own member, or the group itself. A driver naming
// no group is untouched, so single-subject answers and flat cohorts behave
// exactly as they did.
//
// Naming SEVERAL groups is allowed and means the union of their members --
// "these two teams both have the same problem" is a legitimate driver, and the
// contract already permits a member to belong to more than one group
// (ownership is a relation, not a partition). What is refused is naming a
// group and a subject belonging to NO named group.
//
// Subjects that are not cohort members at all -- a path node, a committed
// resolution subject -- are not group-scoped and are not judged here; this
// rule is about member attribution, and treating an unrelated subject as a
// membership violation would reject legitimate context.
func requireGroupMembershipClosure(subjects []SubjectRef, cohort *Cohort) error {
	if cohort == nil || len(cohort.Groups) == 0 {
		return nil
	}
	named := make(map[string]struct{}, len(subjects))
	for _, subject := range subjects {
		named[subjectKeyForModel(subject)] = struct{}{}
	}
	// Which groups this driver actually names, and the union of their members.
	permitted := make(map[string]struct{})
	namesAGroup := false
	for _, group := range cohort.Groups {
		if _, ok := named[subjectKeyForModel(group.Subject)]; !ok {
			continue
		}
		namesAGroup = true
		permitted[subjectKeyForModel(group.Subject)] = struct{}{}
		for _, memberID := range group.MemberCanonicalIDs {
			for _, member := range cohort.Members {
				if member.Subject.CanonicalID == memberID {
					permitted[subjectKeyForModel(member.Subject)] = struct{}{}
				}
			}
		}
	}
	if !namesAGroup {
		return nil
	}
	// Every cohort MEMBER this driver names must be inside that union. A
	// non-member subject is out of this rule's scope entirely.
	members := make(map[string]struct{}, len(cohort.Members))
	for _, member := range cohort.Members {
		members[subjectKeyForModel(member.Subject)] = struct{}{}
	}
	for _, subject := range subjects {
		key := subjectKeyForModel(subject)
		if _, isMember := members[key]; !isMember {
			continue
		}
		if _, ok := permitted[key]; !ok {
			return fmt.Errorf("names a group and also cohort member %q, which belongs to no group it named", subject.CanonicalID)
		}
	}
	return nil
}

func requireGroundedClaims(name, category string, scopeSubjects []SubjectRef, fallbackAllowed map[string]struct{}, claimedFactIDs []string, claimed map[string]ClaimedFact) error {
	scoped := fallbackAllowed
	if len(scopeSubjects) > 0 {
		scoped = make(map[string]struct{}, len(scopeSubjects))
		for _, subject := range scopeSubjects {
			scoped[subjectKeyForModel(subject)] = struct{}{}
		}
	}
	requiredKind, required := contractsv1.ContextFabricDriverCategoryRequiresClaimedFact(contractsv1.ContextFabricDriverCategory(category))
	matchedKind := false
	for _, claimID := range claimedFactIDs {
		claim, ok := claimed[claimID]
		if !ok {
			return fmt.Errorf("%s references unknown claimed fact %q", name, claimID)
		}
		if _, ok := scoped[subjectKeyForModel(claim.Subject)]; !ok {
			return fmt.Errorf("%s claimed fact %q is about a subject outside its own affected subjects", name, claimID)
		}
		if required && claim.Kind == requiredKind {
			matchedKind = true
		}
	}
	if required && !matchedKind {
		return fmt.Errorf("%s category %q requires a claimed fact of kind %q", name, category, requiredKind)
	}
	return nil
}

// canonicalSubjectLabels binds every canonical ID the investigation input
// actually named to the ONE label that ID carries in the input, first-write-
// wins (an investigation's own inputs are expected to already agree; this is
// not a conflict-resolution policy). See requireBoundLabel.
//
// Its sources are resolution CANDIDATES plus, in published order, every
// source forEachCitableSynthesisSubject visits. It does not enumerate those
// itself: an admitted subject with no binding is citable under a forged
// label, so admission and binding share one walk rather than two lists that
// have already drifted apart three times.
func canonicalSubjectLabels(input SynthesisInput) map[string]string {
	labels := make(map[string]string)
	set := func(subject SubjectRef) {
		key := subjectKeyForModel(subject)
		if _, exists := labels[key]; !exists {
			labels[key] = subject.Label
		}
	}
	// Resolution.Candidates are bound here and ONLY here: they are shown to
	// the model and deliberately not citable (see
	// synthesisUncitableShownSubjects), so they need a bound label -- a
	// rejection should say "shown, uncitable on purpose", not be preceded by
	// a forged-label acceptance -- while staying out of the admission set.
	// Binding is therefore a SUPERSET of admission, which is the only
	// direction that is safe: a bound-but-unadmitted subject is rejected by
	// the caller's membership check, whereas an admitted-but-unbound one is
	// citable under any label the model invents.
	for _, candidate := range input.Graph.Resolution.Candidates {
		set(candidate.Subject)
	}
	// Everything citable comes from the ONE walk synthesisSubjects uses, so
	// an admission cannot be added without its binding. See
	// forEachCitableSynthesisSubject for why this is structural rather than
	// two lists kept in step by hand.
	forEachCitableSynthesisSubject(input, set)
	return labels
}

// requireBoundLabel rejects a model-supplied subject whose Label diverges
// from the one canonicalSubjectLabels recorded for its CanonicalID+Kind --
// a forged/rewritten label presenting a real, in-bounds subject under a
// different name (CHAOS-3755 adversarial review finding H3). A subject
// with no entry in labels is not this check's concern: that's an
// out-of-bounds reference, already rejected by the caller's own
// allowedSubjects membership check before this runs.
func requireBoundLabel(name string, subject SubjectRef, labels map[string]string) error {
	if want, ok := labels[subjectKeyForModel(subject)]; ok && want != subject.Label {
		return fmt.Errorf("%s references subject %q with a label that does not match the investigation input", name, subject.CanonicalID)
	}
	return nil
}

// namesDetailTable reports a claim that asks for a declared detail table by
// naming its field with value null (CHAOS-12554, lead ruling B). It is the only
// way a claim on a table field grounds; every other claim grounds by restating
// a scalar (factValueEqualsScalar).
func namesDetailTable(observed FactValue, value ScalarValue) bool {
	return detailTableValue(observed) && value.Null &&
		value.String == nil && value.Integer == nil && value.Number == nil && value.Boolean == nil
}

// detailTableValue reports a field value that is a declared detail table with
// rows.
func detailTableValue(value FactValue) bool {
	return len(value.Rows) > 0 && value.Table != nil && value.Table.Detail
}

func factValueEqualsScalar(fv FactValue, sv ScalarValue) bool {
	switch {
	case fv.String != nil:
		return sv.String != nil && *sv.String == *fv.String
	case fv.Integer != nil:
		return sv.Integer != nil && *sv.Integer == *fv.Integer
	case fv.Number != nil:
		return sv.Number != nil && *sv.Number == *fv.Number
	case fv.Boolean != nil:
		return sv.Boolean != nil && *sv.Boolean == *fv.Boolean
	case fv.Null:
		return sv.Null
	default:
		return false
	}
}

// StripModelAuthoredClaimedFactTableContent returns a copy of claims with
// any model-authored table content -- Rows AND the CHAOS-4637 Table
// declaration -- cleared, plus the count of claims that carried some.
//
// SynthesisDraft.ValidateAgainst unconditionally rejects a claim with
// non-empty Rows. Both Rows and Table are attached server-side, from the
// SAME canonical fact the claim cites, only after validation
// (attachCanonicalRows below), so model-authored table content is a benign
// hallucination to discard, never a reason to reject an otherwise-valid,
// closure-passing answer (CHAOS-4355 follow-up). Exported so both this
// package's RuntimeAnswerSynthesizer.Synthesize and genkitruntime.Runtime's
// own production ValidateAgainst call site (the actual live rejection
// source) can apply the identical strip before validating.
//
// TABLE WAS ADDED HERE BY CHAOS-4637, and the reason is a class worth
// naming (codex round 2, P2, EXECUTED): the model-output DTO is DERIVED
// FROM THIS STRUCT by schema inference, so adding a field to ClaimedFact
// silently widens what a model is allowed to return. A model could then
// author a syntactically valid Table beside a correct scalar claim and NO
// rows, and the wire validator would refuse the whole document --
// "declared table describes rows the fact does not carry" -- turning a good
// answer into a failed one. Observed verbatim on the tip before this fix:
//
//	stripped=0 table_nil=false
//	validate=table: declared table describes rows the fact does not carry
//
// The rule this makes explicit for the next field: ANY field added to a
// model-output DTO becomes model-authorable, and must be either grounded
// or stripped. There is no third option, and "the model would not do that"
// is not one of them.
func StripModelAuthoredClaimedFactTableContent(claims []ClaimedFact) (cleaned []ClaimedFact, strippedCount int) {
	cleaned = make([]ClaimedFact, len(claims))
	for i, claim := range claims {
		// Counted ONCE per claim, not once per field: the telemetry
		// dimension counts CLAIMS that carried hallucinated table content,
		// and a claim carrying both is one such claim.
		//
		// CHAOS-4682 (§5.1 P2): TimeSeriesRows/TimeSeriesTable are exactly
		// this doc comment's own rule applied to the field this ticket
		// added -- also derived into the model-output DTO, also
		// attached server-side only (attachCanonicalRowsWithDualTableTelemetry
		// below), also stripped here rather than trusted. Without this, a
		// model-authored time_series_rows on a fact whose canonical
		// counterpart carries no genuine second table would survive
		// un-clobbered: attachCanonicalRows only OVERWRITES the pair when
		// a real secondary field exists, never clears it when none does.
		//
		// CHAOS-12160 (codex r1, P2, executed on #1800): InvestmentMix is the
		// same rule again. It is server content, set from the claim's
		// grounding fact by discloseInvestmentMix once every claim is minted,
		// and the contract refuses a value it cannot carry (an unknown source,
		// or the field on a non-investment claim), so a model-authored value
		// would reject the whole draft. Stripped here and counted as server
		// content the model authored.
		if len(claim.Rows) > 0 || claim.Table != nil || len(claim.TimeSeriesRows) > 0 || claim.TimeSeriesTable != nil || claim.InvestmentMix != nil || claim.CompletionForecast != nil {
			claim.Rows = nil
			claim.Table = nil
			claim.TimeSeriesRows = nil
			claim.TimeSeriesTable = nil
			claim.InvestmentMix = nil
			claim.CompletionForecast = nil
			strippedCount++
		}
		cleaned[i] = claim
	}
	return cleaned, strippedCount
}

// claimGroundingOutcome names how far groundClaim got before it stopped --
// the three distinct failure modes CHAOS-3755's value-level closure has
// always had, now separated so each carries its OWN closed-vocabulary
// rejection reason (CHAOS-4522) instead of three anonymous fmt.Errorf
// returns.
type claimGroundingOutcome int

const (
	// claimNoCanonicalFact: no canonical fact of this claim's Kind was
	// observed for this claim's Subject at all.
	claimNoCanonicalFact claimGroundingOutcome = iota
	// claimFieldUnobserved: facts of that Kind/Subject exist, but NONE of
	// them carries the claimed Field.
	claimFieldUnobserved
	// claimValueContradicts: some fact carries the Field, but no fact
	// carries it with the claimed Value.
	claimValueContradicts
	// claimFactIDUnknown: the claim cites a fact_id that names no supplied
	// canonical fact of the claim's Kind and Subject.
	claimFactIDUnknown
	// claimDerivationInputUnknown: a derived claim names an input that is
	// not a supplied numeric fact of the claim's Subject.
	claimDerivationInputUnknown
	// claimDerivationValueMismatch: every input resolved, but the claimed
	// value is not what the stated operation yields from them (or the
	// operation is undefined, e.g. a ratio over zero).
	claimDerivationValueMismatch
	// claimGrounded: a canonical fact of this Kind/Subject observed this
	// Field with exactly this Value.
	claimGrounded
)

// groundClaim is the value-level evidence closure CHAOS-3755 introduced,
// widened by CHAOS-4522 to close over EVERY canonical fact sharing the
// claim's (Kind, Subject) rather than only the FIRST one.
//
// The first-match-wins lookup this replaces silently assumed at most one
// fact per (Kind, Subject). That assumption is FALSE, and the ranking layer
// already says so in code: cohort_ranking.go's findFact documents that
// "readiness/workload/deficiency aggregate across every fact of their kind
// ... because those producers can legitimately emit several". A live
// discovered_cohort answer for three teams carries 40 team-subject facts,
// of which 17 are readiness|team:CHAOS -- one row per work scope/day. The
// FIRST of those 17 happens not to carry estimate_coverage_ratio, so every
// claim about the readiness coverage gap -- one of the four signals the v2
// cohort ranking is built on -- was rejected as "not canonically observed"
// while the value sat in fact #2 of the same group. That is the whole of
// CHAOS-4522's deterministic 422.
//
// The grounding guarantee is UNCHANGED in strength: a claim is admitted iff
// some canonical fact the model was actually shown observed that field with
// exactly that value, by the same factValueEqualsScalar struct equality.
// What is removed is the arbitrary tiebreak -- slice order was never a
// semantic rule, and "the first fact of this kind" is not something a claim
// can address, because ClaimedFact carries no fact identity to address it
// with.
//
// The matched fact is returned so attachCanonicalRows can attach Rows from
// the SAME fact that grounded the claim (never a different member of the
// group), keeping a claim's scalar and its table describing one observation.
func groundClaim(facts []CanonicalFact, claim ClaimedFact) (CanonicalFact, claimGroundingOutcome) {
	fact, outcome, _ := groundClaimAt(facts, claim)
	return fact, outcome
}

// groundClaimAt is groundClaim plus the ZERO-BASED position, within the
// claim's own (Kind, Subject) group, of the fact that grounded it -- or -1
// when nothing did (codex R3 finding 2).
//
// That position, not the group's size, is what says whether the CHAOS-4522
// closure actually decided the outcome. A claim sitting on a 17-fact group
// whose FIRST member already carried the matching value would have been
// admitted by the old first-match-wins lookup too; reporting "multi-fact
// grounding rescued this answer" for it would be a false claim about which
// branch decided, which is exactly what this telemetry exists to prevent.
// Only a match at position > 0 was impossible before.
func groundClaimAt(facts []CanonicalFact, claim ClaimedFact) (CanonicalFact, claimGroundingOutcome, int) {
	key := subjectKeyForModel(claim.Subject)
	if len(claim.DerivedFrom) > 0 {
		outcome := groundDerivedClaim(facts, claim, key)
		return CanonicalFact{}, outcome, -1
	}
	if claim.FactID != "" {
		return groundClaimByFactID(facts, claim, key)
	}
	outcome := claimNoCanonicalFact
	var fieldMatch CanonicalFact
	position := 0
	for _, fact := range facts {
		if fact.Kind != claim.Kind || subjectKeyForModel(fact.Subject) != key {
			continue
		}
		if outcome == claimNoCanonicalFact {
			outcome = claimFieldUnobserved
		}
		observed, present := fact.Fields[claim.Field]
		if present {
			if outcome == claimFieldUnobserved {
				outcome = claimValueContradicts
				fieldMatch = fact
			}
			if factValueEqualsScalar(observed, claim.Value) || namesDetailTable(observed, claim.Value) {
				return fact, claimGrounded, position
			}
		}
		position++
	}
	return fieldMatch, outcome, -1
}

// groundClaimByFactID grounds a claim against the ONE fact it names. An id
// that names no fact of the claim's Kind and Subject is claimFactIDUnknown:
// the claim is ungrounded, never silently widened to the group.
func groundClaimByFactID(facts []CanonicalFact, claim ClaimedFact, key string) (CanonicalFact, claimGroundingOutcome, int) {
	position := 0
	for _, fact := range facts {
		if fact.Kind != claim.Kind || subjectKeyForModel(fact.Subject) != key {
			continue
		}
		if fact.ID != claim.FactID {
			position++
			continue
		}
		observed, present := fact.Fields[claim.Field]
		switch {
		case !present:
			return fact, claimFieldUnobserved, -1
		case !factValueEqualsScalar(observed, claim.Value) && !namesDetailTable(observed, claim.Value):
			return fact, claimValueContradicts, -1
		}
		return fact, claimGrounded, position
	}
	return CanonicalFact{}, claimFactIDUnknown, -1
}

// claimSourceFact returns the canonical fact a claim's Rows must come from
// (CHAOS-4522): the fact groundClaim actually admitted the claim against
// when there is one, so a claim's scalar Value and its attached table
// always describe the SAME observation rather than two different rows of
// the same (Kind, Subject) group.
//
// The fallback -- the first fact of the group when no fact grounds the
// claim's value -- is exactly the pre-CHAOS-4522 behavior, kept for two
// reasons. In production it is unreachable: attachCanonicalRows only ever
// runs on claims ValidateAgainst has already admitted, so groundClaim
// returns claimGrounded for every one of them. And a helper whose row
// attachment silently depends on a validation the caller may not have run
// is exactly the hidden coupling this repo's "a measurement that did not
// happen must FAIL, loudly" rule warns about -- so the ungrounded path
// keeps its old, explicit behavior instead of quietly attaching nothing.
func claimSourceFact(facts []CanonicalFact, claim ClaimedFact) (CanonicalFact, bool) {
	if len(claim.DerivedFrom) > 0 {
		return CanonicalFact{}, false
	}
	if fact, outcome := groundClaim(facts, claim); outcome == claimGrounded {
		return fact, true
	}
	key := subjectKeyForModel(claim.Subject)
	for _, fact := range facts {
		if fact.Kind == claim.Kind && subjectKeyForModel(fact.Subject) == key {
			return fact, true
		}
	}
	return CanonicalFact{}, false
}

// canonicalFactGroupSize counts how many canonical facts share a claim's
// (Kind, Subject) -- the ambiguity groundClaim closes over.
//
// Two callers, deliberately different in scope (codex R2 findings 1 and 4).
// On a REJECTION it is called for the one rejecting claim only, because
// ValidateAgainst short-circuits and a maximum would describe a claim that
// was never evaluated. On SUCCESS every claim was evaluated by definition,
// so MaxClaimFactGroupSize below takes the maximum across all of them --
// there is no short-circuit to misrepresent, and without it the
// outcome-changing "this claim grounded against a LATER fact of its group"
// path would leave no trace in a successful run's own artifacts.
// MaxClaimFactGroupSize is the largest (Kind, Subject) group any admitted
// claim was grounded against -- pure CARDINALITY, context only.
//
// It deliberately does NOT mean "the CHAOS-4522 closure decided this
// answer" (codex R3 finding 2). A claim on a 17-fact group whose FIRST
// member already carried the matching value would have been admitted by the
// old first-match-wins lookup too. ClaimsGroundedBeyondFirstGroupMember
// below is the signal that actually names the deciding branch; this one
// only says how much ambiguity was in play.
//
// Taking a maximum is sound on the SUCCESS path and not on the rejection
// path: a draft that passed validation had every one of its claims
// evaluated, so no claim here was skipped by a short-circuit.
func MaxClaimFactGroupSize(facts []CanonicalFact, claims []ClaimedFact) int {
	maximum := 0
	for _, claim := range claims {
		if size := canonicalFactGroupSize(facts, claim); size > maximum {
			maximum = size
		}
	}
	return maximum
}

// ClaimsGroundedBeyondFirstGroupMember counts the admitted claims that were
// grounded against a fact OTHER than the first of their (Kind, Subject)
// group (codex R3 finding 2). It is the honest "the widened closure decided
// this outcome" signal: every one of these claims would have been REJECTED
// by the pre-CHAOS-4522 first-match-wins lookup, and a count of 0 means the
// closure changed nothing about this answer however large its fact groups
// were.
func ClaimsGroundedBeyondFirstGroupMember(facts []CanonicalFact, claims []ClaimedFact) int {
	count := 0
	for _, claim := range claims {
		// A claim that names its fact by id was not decided by the group
		// closure at all, whatever position that fact holds.
		if claim.FactID != "" || len(claim.DerivedFrom) > 0 {
			continue
		}
		if _, outcome, position := groundClaimAt(facts, claim); outcome == claimGrounded && position > 0 {
			count++
		}
	}
	return count
}

func canonicalFactGroupSize(facts []CanonicalFact, claim ClaimedFact) int {
	key := subjectKeyForModel(claim.Subject)
	size := 0
	for _, fact := range facts {
		if fact.Kind == claim.Kind && subjectKeyForModel(fact.Subject) == key {
			size++
		}
	}
	return size
}

// attachCanonicalRows is the ONLY place a ClaimedFact.Rows is ever set
// (CHAOS-4355). It runs on claims that have already passed
// SynthesisDraft.ValidateAgainst, which rejects any draft claim carrying a
// non-empty Rows of its own -- so every claim entering here starts with
// Rows nil. For each claim, it looks up the SAME canonical fact
// ValidateAgainst grounded Value against (identical Kind+Subject lookup)
// and, if that fact carries a renderable table on any of its OWN fields
// (e.g. the metrics project rollup's team_breakdown; generic, not investment: a project's investment fact carries no team_breakdown, CHAOS-9195), copies it onto the claim
// verbatim -- never derived, reworded, or recomputed by either the model or
// this function. A claim whose canonical fact carries no Rows-shaped field
// is left with Rows nil, byte-identical to pre-CHAOS-4355 behavior.
//
// rowsCount is the total number of rows attached across every claim
// (CHAOS-4355's projected_rows_count telemetry dimension); truncated
// reports whether any single claim lost table content relative to what
// its canonical fact actually carried -- either an unambiguous table
// capped to fit ContextFabricClaimedFactMaxRows, or (canonicalFieldRows)
// no table attached at all because the fact carried more than one
// Rows-shaped field and which one a claim means is ambiguous. This is the
// fact-plan-adjacent "dropped by cap/pruning" signal the
// ticket asks for. Both are reported once per successful Synthesize call
// by the caller (see RuntimeAnswerSynthesizer.Telemetry's own doc
// comment for when that is), zero/false included, so a quiet run is as
// visible as a busy one.
//
// byKind (CHAOS-4418) is the SAME rowsCount total, broken down per
// FactKind the model actually claimed something about this call --
// EVERY such kind gets an entry, including a kind that claimed but
// attached zero rows (initialized before the loop below, never added
// lazily only on a nonzero hit), mirroring RecordFactScopeExpansion's own
// "every field is logged, including the zero-valued counts" rule
// (telemetry.go): a kind's absence from this map must mean "the model
// never claimed this kind at all" and never "it claimed it but happened
// to attach zero rows that run" -- those are different facts, and a
// reader diagnosing why a repository-subject's metrics/health Rows count
// is/was 0 needs to tell them apart.
func attachCanonicalRows(claims []ClaimedFact, facts []CanonicalFact) (result []ClaimedFact, rowsCount int, byKind map[FactKind]int, truncated bool) {
	dualTableClaims, secondaryRowsBytes := 0, 0
	return attachCanonicalRowsWithDualTableTelemetry(claims, facts, &dualTableClaims, &secondaryRowsBytes)
}

// attachCanonicalRowsWithDualTableTelemetry is attachCanonicalRows' full
// implementation, additionally reporting CHAOS-4682's (§5.1 P2) dual-table
// telemetry by pointer so every existing call site -- nine of them across
// this package's tests alone -- keeps compiling against attachCanonicalRows'
// original four-value return unchanged; only Synthesize (the one caller that
// actually emits telemetry) calls this directly.
func attachCanonicalRowsWithDualTableTelemetry(claims []ClaimedFact, facts []CanonicalFact, dualTableClaims, secondaryRowsBytes *int) (result []ClaimedFact, rowsCount int, byKind map[FactKind]int, truncated bool) {
	byKind = make(map[FactKind]int, len(claims))
	for i := range claims {
		if _, seen := byKind[claims[i].Kind]; !seen {
			byKind[claims[i].Kind] = 0
		}
		// CHAOS-4522: the SAME fact groundClaim admitted the claim
		// against, never merely the first of its (Kind, Subject) group --
		// a claim's scalar and its table must describe one observation.
		canonical, ok := claimSourceFact(facts, claims[i])
		if !ok {
			continue
		}
		// CHAOS-12554: a claim whose own field names a detail table of its
		// fact carries that table, and only it.
		if attached, detailTruncated, named := attachDetailTable(claims[i], canonical, claims[i].Field); named {
			claims[i] = attached
			truncated = truncated || detailTruncated
			rowsCount += len(attached.Rows)
			byKind[claims[i].Kind] += len(attached.Rows)
			continue
		}
		rows, wasTruncated := canonicalFieldRows(canonical)
		// Union BEFORE the empty-rows early exit (codex CHAOS-4355 R3 P2
		// finding): canonicalFieldRows returns (nil, true) for its
		// fail-closed ambiguous-fields case, and that drop must still
		// reach the caller even though there is no table to attach --
		// dropping it here would silently contradict this function's own
		// "reported unconditionally" promise for the exact case the
		// promise exists to cover.
		truncated = truncated || wasTruncated
		if len(rows) == 0 {
			continue
		}
		claims[i].Rows = rows
		// CHAOS-4637: the DECLARATION travels with the rows, off the
		// SAME field selection (canonicalRowsField), so the claim can
		// never end up declaring one field's shape over another field's
		// rows. Nil when the chosen field carries no declared Table --
		// every pre-CHAOS-4633 producer -- which is the wire saying
		// "undeclared", and undeclared is never charted.
		claims[i].Table = canonicalFieldTable(canonical)
		rowsCount += len(rows)
		byKind[claims[i].Kind] += len(rows)
		// CHAOS-4682 (§5.1 P2): the SECOND, additive table -- see
		// canonicalTimeSeriesField's own doc comment for exactly when this
		// is non-nil. Table/Rows above are computed identically to
		// pre-CHAOS-4682 behavior; this never changes what they contain.
		if seriesRows, seriesTruncated := canonicalTimeSeriesFieldRows(canonical); len(seriesRows) > 0 {
			truncated = truncated || seriesTruncated
			claims[i].TimeSeriesRows = seriesRows
			claims[i].TimeSeriesTable = canonicalTimeSeriesFieldTable(canonical)
			*dualTableClaims++
			if encoded, marshalErr := json.Marshal(seriesRows); marshalErr == nil {
				*secondaryRowsBytes += len(encoded)
			}
		}
	}
	return claims, rowsCount, byKind, truncated
}

// canonicalFieldRows returns the canonical fact's ONE Rows-shaped field,
// converted verbatim -- and NOTHING when the fact carries more than one
// (CHAOS-4355 codex R2 P1 finding, sharpening R1's first attempt: picking
// an arbitrary field by sort order is deterministic, but a claim carries no
// row-field identity to say WHICH table it means, so presenting one
// lexically-chosen table risks presenting the WRONG canonical table as if
// it were authoritative -- worse than a claim's Rows simply staying nil).
// A fact could in principle carry more than one renderable table (e.g. a
// future producer alongside MetricsProvider's project rollup, which emits
// exactly one, team_breakdown; investment's project fact carries none since CHAOS-9195); until a claim can name which field it
// means, this fails closed rather than guesses, the identical "retract
// rather than trust an unverified assertion" posture the rest of this file
// already applies elsewhere -- and reports the drop via the second return
// value so it is counted, not silent. The same return value also covers a
// cap: a single unambiguous table is truncated to fit
// ContextFabricClaimedFactMaxRows -- the exact bound
// ContextFabricClaimedFact.Validate() already enforces, so a canonical
// fact's own table can never make an otherwise-valid claim fail contract
// validation -- and a cap that actually binds is reported rather than
// silently dropping the tail.
func canonicalFieldRows(fact CanonicalFact) (rows []contractsv1.ContextFabricClaimedFactRow, truncated bool) {
	rowsField, ambiguous, ok := canonicalRowsField(fact)
	if !ok {
		return nil, ambiguous
	}
	rows, truncated = fieldClaimRows(fact, rowsField)
	return rows, truncated
}

// fieldClaimRows converts one Rows-shaped field of a fact to the rows a claim
// carries: verbatim, without the columns its declaration keeps out of an
// answer, and cut to ContextFabricClaimedFactMaxRows, which it reports.
func fieldClaimRows(fact CanonicalFact, field string) (rows []contractsv1.ContextFabricClaimedFactRow, truncated bool) {
	source := fact.Fields[field].Rows
	rows = make([]contractsv1.ContextFabricClaimedFactRow, 0, len(source))
	for _, row := range source {
		converted := convertFactValueRow(row)
		for _, column := range directOnlyColumns(fact.Fields[field]) {
			delete(converted.Fields, column)
		}
		rows = append(rows, converted)
	}
	// The cap is the table's row bound class (contractsv1's one keyed bound
	// table, CHAOS-12607): 64 for every table not in a class. A
	// distribution is never cut -- a shorter completion distribution is a
	// different forecast -- so one past its cap is not attached at all
	// (reported, and with no rows the claim carries no declaration either,
	// Codex #1940 r1). Every other table is cut to its cap.
	limit := contractsv1.ContextFabricClaimedFactMaxRows
	table := fact.Fields[field].Table
	if table != nil {
		limit = maxFactTableRows(*table)
	}
	if len(rows) > limit {
		if table != nil && table.Shape == FactTableDistribution {
			return nil, true
		}
		return rows[:limit], true
	}
	return rows, false
}

// attachableRows reports a Rows-shaped field the single-table pick may choose.
// A table declared DirectOnly or Detail is not one: it is out of the choice by
// its declaration, never by its name, so it cannot make a fact ambiguous.
func attachableRows(value FactValue) bool {
	return len(value.Rows) > 0 && (value.Table == nil || (!value.Table.DirectOnly && !value.Table.Detail))
}

// detailTableField reports that field of fact is a declared detail table with
// rows (CHAOS-12554).
func detailTableField(fact CanonicalFact, field string) bool {
	value, ok := fact.Fields[field]
	return ok && detailTableValue(value)
}

// MaxLoggedDetailTables bounds the table names one detail-tables line carries.
const MaxLoggedDetailTables = 8

// DetailTablesAttachedEvent is what one synthesis call attached as detail
// tables (CHAOS-12587): how many claims carry one, the names of the tables
// they carry (sorted, unique, at most MaxLoggedDetailTables) and how many
// names the cap left out. A name is a declared field name, never a value.
type DetailTablesAttachedEvent struct {
	Claims  int
	Tables  []string
	Omitted int
}

// attachedDetailTables reads the detail tables the claims actually carry: a
// claim whose table is a declared detail table of the fact it restates. It
// reads the attached table, not the claim's request, so a claim that got the
// wrong table is logged under the table it got.
func attachedDetailTables(claims []ClaimedFact, facts []CanonicalFact) DetailTablesAttachedEvent {
	var event DetailTablesAttachedEvent
	seen := map[string]struct{}{}
	for _, claim := range claims {
		if claim.Table == nil {
			continue
		}
		fact, ok := claimSourceFact(facts, claim)
		if !ok || !detailTableField(fact, claim.Table.Field) {
			continue
		}
		event.Claims++
		seen[claim.Table.Field] = struct{}{}
	}
	names := slices.Sorted(maps.Keys(seen))
	if len(names) > MaxLoggedDetailTables {
		event.Omitted = len(names) - MaxLoggedDetailTables
		names = names[:MaxLoggedDetailTables]
	}
	if len(names) > 0 {
		event.Tables = names
	}
	return event
}

// attachDetailTable gives a claim the detail table named field of fact: its
// rows and its declaration, in place of the table the single-table pick would
// give, and no time_series table beside it. A claim holds one table, so a
// claim that carries a detail table carries no other. It reports false, and
// leaves the claim as it was, when field is no detail table of fact. The
// truncated return reports a cut to ContextFabricClaimedFactMaxRows.
//
// It is the one way a detail table reaches a claim, whatever asked for it.
func attachDetailTable(claim ClaimedFact, fact CanonicalFact, field string) (attached ClaimedFact, truncated bool, ok bool) {
	if !detailTableField(fact, field) {
		return claim, false, false
	}
	rows, truncated := fieldClaimRows(fact, field)
	claim.Rows = rows
	claim.Table = fieldClaimTable(fact, field)
	claim.TimeSeriesRows = nil
	claim.TimeSeriesTable = nil
	return claim, truncated, true
}

// answerMeasures are the measures of a table an answer shows.
func answerMeasures(table *FactTable) []string {
	return slices.DeleteFunc(append([]string(nil), table.Measures...), func(measure string) bool {
		return slices.Contains(table.DirectOnlyColumns, measure)
	})
}

// directOnlyColumns are the columns a field's declaration keeps out of an
// answer.
func directOnlyColumns(value FactValue) []string {
	if value.Table == nil {
		return nil
	}
	return value.Table.DirectOnlyColumns
}

// canonicalRowsField is the ONE place a fact's Rows-shaped field is chosen.
// canonicalFieldRows and canonicalFieldTable both go through it so the rows
// a claim serves and the declaration describing them can never come from
// two different fields -- a divergence that would be invisible on the wire
// and would make the declaration a lie rather than a guard.
//
// ok=false with ambiguous=true is the CHAOS-4355 fail-closed case the
// caller must still report; ok=false with ambiguous=false simply means the
// fact carries no table at all.
func canonicalRowsField(fact CanonicalFact) (field string, ambiguous bool, ok bool) {
	var rowsField string
	rowsFieldCount := 0
	for key, value := range fact.Fields {
		if attachableRows(value) {
			rowsFieldCount++
			rowsField = key
		}
	}
	switch rowsFieldCount {
	case 0:
		return "", false, false
	case 1:
		return rowsField, false, true
	default:
		// CHAOS-4645 ruling: the ambiguity CHAOS-4355 fails closed on is no
		// longer unresolvable now that CHAOS-4633 gives every table an
		// explicit, registry-asserted Shape. Multiple Rows-shaped fields
		// resolve DETERMINISTICALLY, never by heuristic or field-name
		// convention, when the declared shapes pick out exactly one
		// non-time_series field: that field is the pre-CHAOS-4645 legacy
		// table (a breakdown, a ranking, or -- for a fact this ticket never
		// touched -- a field with no Table declaration at all, which is
		// unambiguously "not a new time_series" too). Serving it keeps the
		// wire byte-for-byte what it was before CHAOS-4645 added a SECOND,
		// additive table nothing downstream reads yet (that migration is
		// P2, by design -- see FactTable's own doc comment on the
		// migration phases). Two non-time_series tables, or two
		// time_series tables, give no way to prefer one over the other and
		// still fail closed exactly as CHAOS-4355 established.
		if field, unique := uniqueNonTimeSeriesRowsField(fact); unique {
			return field, false, true
		}
		return "", true, false
	}
}

// canonicalFieldTable is CHAOS-4637's declaration hop: the wire declaration
// of the SAME field canonicalRowsField chose, or nil when that field
// carries none.
//
// Nil is not a degraded state that wants a fallback -- it is the statement
// "this table is undeclared", and CHAOS-4627 rules that an undeclared table
// is never charted. Inferring a shape here from the rows would reinstate
// exactly the geometry inference this slice deletes.
func canonicalFieldTable(fact CanonicalFact) *contractsv1.ContextFabricClaimedFactTable {
	field, _, ok := canonicalRowsField(fact)
	if !ok {
		return nil
	}
	return fieldClaimTable(fact, field)
}

// fieldClaimTable is the wire declaration of one field of a fact, or nil when
// the field carries none.
func fieldClaimTable(fact CanonicalFact, field string) *contractsv1.ContextFabricClaimedFactTable {
	declared := fact.Fields[field].Table
	if declared == nil {
		return nil
	}
	return &contractsv1.ContextFabricClaimedFactTable{
		Field:        field,
		Shape:        contractsv1.ContextFabricFactTableShape(declared.Shape),
		Key:          append([]string(nil), declared.Key...),
		Measures:     answerMeasures(declared),
		Observations: append([]string(nil), declared.Observations...),
		OrderBy:      declared.OrderBy,
	}
}

// uniqueNonTimeSeriesRowsField is canonicalFieldRows' CHAOS-4645
// disambiguation: among a fact's Rows-shaped fields, the ones that are NOT
// declared time_series (a nil Table -- every field this repository minted
// before CHAOS-4633 -- or a declared Table whose Shape is breakdown/
// ranking). Reports ok=true only when EXACTLY ONE such field exists; two or
// zero is exactly as ambiguous as canonicalFieldRows' own multi-field case,
// and it is the caller's job to fail closed on that, not this function's.
func uniqueNonTimeSeriesRowsField(fact CanonicalFact) (field string, ok bool) {
	found := ""
	count := 0
	for key, value := range fact.Fields {
		if !attachableRows(value) {
			continue
		}
		if value.Table != nil && value.Table.Shape == FactTableTimeSeries {
			continue
		}
		count++
		found = key
	}
	return found, count == 1
}

// canonicalTimeSeriesField is CHAOS-4682's (§5.1 P2, orchestrator ruling
// 2026-09-01) ADDITIVE second-field selector: the CHAOS-4645 time_series
// field riding ALONGSIDE the legacy field canonicalRowsField already serves
// through ClaimedFact.Table/Rows. Table/Rows keep their CURRENT meaning and
// preference unconditionally -- this function only ever identifies a SECOND,
// optional field; it never changes which field canonicalRowsField picks.
//
// Present (ok=true) only when canonicalRowsField unambiguously resolved a
// legacy field (legacyOK && !ambiguous) AND, among the fact's OTHER
// Rows-shaped fields (excluding that legacy field), EXACTLY ONE is declared
// time_series. Two cases return nil deliberately, both mirroring
// canonicalRowsField's own no-fallback posture:
//
//   - A single-table fact (whether time_series or breakdown/ranking/
//     undeclared) has nothing left to add: canonicalRowsField already
//     consumed its one Rows-shaped field, so no "other" field remains.
//   - A fact whose ambiguity already defeats canonicalRowsField (two
//     time_series fields, or two non-time_series fields) has no unique
//     time_series field to prefer either -- guessing which of two would be
//     exactly the CHAOS-4355 failure mode this file exists to avoid.
func canonicalTimeSeriesField(fact CanonicalFact) (field string, ok bool) {
	legacyField, ambiguous, legacyOK := canonicalRowsField(fact)
	if !legacyOK || ambiguous {
		return "", false
	}
	found := ""
	count := 0
	for key, value := range fact.Fields {
		if key == legacyField || !attachableRows(value) {
			continue
		}
		if value.Table == nil || value.Table.Shape != FactTableTimeSeries {
			continue
		}
		count++
		found = key
	}
	return found, count == 1
}

// canonicalTimeSeriesFieldRows mirrors canonicalFieldRows, off
// canonicalTimeSeriesField instead of canonicalRowsField -- see that
// function's doc comment for when it returns a field at all. Unlike
// canonicalFieldRows, there is no separate "ambiguous, report it" case to
// return: canonicalTimeSeriesField's own no-fallback cases are symmetric
// with canonicalRowsField's, which already reports them via
// canonicalFieldRows' truncated return for the SAME fact.
func canonicalTimeSeriesFieldRows(fact CanonicalFact) (rows []contractsv1.ContextFabricClaimedFactRow, truncated bool) {
	field, ok := canonicalTimeSeriesField(fact)
	if !ok {
		return nil, false
	}
	source := fact.Fields[field].Rows
	rows = make([]contractsv1.ContextFabricClaimedFactRow, 0, len(source))
	for _, row := range source {
		converted := convertFactValueRow(row)
		for _, column := range directOnlyColumns(fact.Fields[field]) {
			delete(converted.Fields, column)
		}
		rows = append(rows, converted)
	}
	if len(rows) > contractsv1.ContextFabricClaimedFactMaxRows {
		return rows[:contractsv1.ContextFabricClaimedFactMaxRows], true
	}
	return rows, false
}

// canonicalTimeSeriesFieldTable mirrors canonicalFieldTable, off
// canonicalTimeSeriesField. Never nil-Shape-mismatched: canonicalTimeSeriesField
// only ever names a field whose Table.Shape is already FactTableTimeSeries.
func canonicalTimeSeriesFieldTable(fact CanonicalFact) *contractsv1.ContextFabricClaimedFactTable {
	field, ok := canonicalTimeSeriesField(fact)
	if !ok {
		return nil
	}
	declared := fact.Fields[field].Table
	if declared == nil {
		return nil
	}
	return &contractsv1.ContextFabricClaimedFactTable{
		Field:        field,
		Shape:        contractsv1.ContextFabricFactTableShape(declared.Shape),
		Key:          append([]string(nil), declared.Key...),
		Measures:     answerMeasures(declared),
		Observations: append([]string(nil), declared.Observations...),
		OrderBy:      declared.OrderBy,
	}
}

func convertFactValueRow(row FactValueRow) contractsv1.ContextFabricClaimedFactRow {
	fields := make(map[string]contractsv1.ContextFabricScalarValue, len(row.Fields))
	for key, value := range row.Fields {
		fields[key] = convertFactValueScalar(value)
	}
	return contractsv1.ContextFabricClaimedFactRow{Fields: fields}
}

// convertFactValueScalar converts one row cell. Row cells are LEAF values
// by construction (FactValue.validate rejects Rows-within-Rows), so every
// variant here has a direct ContextFabricScalarValue counterpart -- the two
// types share the identical String/Integer/Number/Boolean/Null shape.
func convertFactValueScalar(value FactValue) contractsv1.ContextFabricScalarValue {
	return contractsv1.ContextFabricScalarValue{
		String: value.String, Integer: value.Integer, Number: value.Number, Boolean: value.Boolean, Null: value.Null,
	}
}

type ModelRuntime interface {
	InterpretQuestion(context.Context, storage.Principal, InvestigationRequest) (InterpretedQuestion, ModelExecutionReceipt, error)
	SynthesizeAnswer(context.Context, storage.Principal, SynthesisInput) (SynthesisDraft, ModelExecutionReceipt, error)
}

type RuntimeQuestionInterpreter struct {
	Runtime ModelRuntime
	Sink    ModelReceiptSink
	// Supplied serves a request that carries its own interpretation. An
	// explicit, wired field for the reason FamilyTelemetry below is one;
	// left nil, such a request is refused.
	Supplied SuppliedInterpretationRuntime
	// SampledRuntime and EnsembleSize (CHAOS-5638) turn the family
	// resolution from one sample into a consensus over N. Both are
	// required together: EnsembleSize > 1 with no SampledRuntime is a
	// misconfiguration and fails loudly with ErrEnsembleRuntimeMissing,
	// never a silent degrade to N=1 -- see
	// chaos5638_interpretation_ensemble.go for why that rule exists and
	// what the corpus measured to justify turning this on.
	//
	// EXPLICIT, WIRED FIELDS, for the identical reason FamilyTelemetry
	// below is one: an optional interface discovered by type assertion on
	// Runtime is how CommitAffirmationTelemetry vanished from production
	// with every test still green.
	//
	// Left unset, this interpreter runs exactly as it did before that
	// ticket: one interpret call, the precedence table deciding alone, and
	// ResolveQuestionFamily recording source=model.
	SampledRuntime SampledModelRuntime
	EnsembleSize   int
	// FamilyTelemetry (CHAOS-4632, SHADOW ONLY) receives one
	// QuestionFamilyResolutionEvent per Interpret call that produced a
	// usable interpretation.
	//
	// AN EXPLICIT, WIRED FIELD -- never a type assertion on Runtime or on
	// some optional interface. CHAOS-4085's whole lesson (see
	// chaos4085_telemetry_sink_test.go's header) is that
	// CommitAffirmationTelemetry was optional, nothing in production
	// implemented it, every retraction failed a type assertion, and the
	// entire event disappeared while tests passed. A nil here means an
	// operator sees nothing, which is why open.go wires it and
	// TestSlogEngineTelemetryLogsQuestionFamilyResolution asserts the
	// PRODUCTION sink's own bytes rather than a struct field.
	FamilyTelemetry QuestionFamilyTelemetry
	// FrameTelemetry (CHAOS-4452 stage 2, SHADOW ONLY) receives one
	// FrameValidationEvent per Interpret call whose receipt carried a
	// frame proposal -- including the ones that validate cleanly, because
	// the denominator has to be countable.
	//
	// An explicitly-wired field for the identical reason FamilyTelemetry
	// is one: a nil here means an operator sees nothing, and the whole
	// point of this slice is the measurement.
	FrameTelemetry FrameValidationTelemetry
	// Requirements (SHADOW ONLY) derives the obligation -> requirement
	// rows for a validated frame against the live fact registry's own
	// declarations.
	//
	// Wired in hosted/open.go from the *FactCapabilityRegistry it already
	// builds, and explicitly rather than by type assertion for the reason
	// recorded on the two telemetry fields above. A nil here means the
	// requirement summary is absent from the event, which is
	// distinguishable from a derivation that ran and produced no rows --
	// see RequirementDerivationSummaryFrom.
	Requirements RequirementDeriver
}

// resolveFrame validates the frame a receipt proposed, records the outcome
// on the receipt, and emits the telemetry event.
//
// EACH INVARIANT'S BOUNDED REPAIR RUNS AT MOST ONCE. §13.6 admits a bounded
// repair attempt on an invalid frame. validateProposedFrame applies every
// repair in frameRepairTable under the bound frame_repair.go states; a frame
// no table entry addresses, or one a repair could not fix, is REFUSED, which
// is the design's own fallback. The line records the repair decision beside
// the refusal rate and the first-failed-invariant histogram.
//
// WHERE THIS SITS IN THE DESIGN'S FLOW, because the placement is the
// substantive decision and not an implementation detail. §13.1's order is
// "consensus -> winning sample WHOLE -> A1 -> normalize/derive -> A2 ->
// repair once -> FRAME IMMUTABLE". This interpreter runs at N=1, where the
// single interpret call IS the winning sample, so validating here --
// immediately after the sanitized proposal lands on the receipt and before
// anything downstream sees it -- is that order exactly. When an ensemble
// is turned on, this call moves to just after the winner is selected; it
// does not change shape, because it already takes ONE whole proposed frame
// rather than a field-wise merge.
//
// NOTHING IS GATED ON THE RESULT in phase 1. The validated frame is
// persisted on the receipt and telemetered; the shipped precedence table
// still decides the family; no answer, plan, offer, render selection or
// clarification changes because of any of it. Zero behaviour change is a
// required, provable property of this slice.
func (r RuntimeQuestionInterpreter) resolveFrame(ctx context.Context, principal storage.Principal, receipt *ModelExecutionReceipt, emittedShape InvestigationShape, subjectTerms []string, times ...TimeContext) {
	if receipt != nil && receipt.QuestionFrame == nil {
		// A turn that proposed no frame still DECIDES -- to `not_proposed`,
		// which allows. Stamped here rather than left as the zero value so
		// that `not_evaluated` keeps its one meaning ("nothing ran this
		// gate") and can never be produced by the deployed interpreter.
		receipt.FrameGateOutcome = FrameGateNotProposed
	}
	if receipt == nil || receipt.QuestionFrame == nil {
		// No proposal is NOT a validation failure and must not be
		// recorded as one: a model that emitted no frame at all and a
		// model that emitted a malformed one are different states, and
		// CHAOS-4674 measured the first happening on a field far older
		// than this one. The absence is visible as a receipt with no
		// frame; inventing a refusal for it would put a phantom failure
		// into the invariant histogram this slice exists to read.
		return
	}
	proposed := *receipt.QuestionFrame
	adoptGroupHintFromFrame(receipt, proposed)
	result := validateProposedFrame(*receipt, proposed, emittedShape, subjectTerms)

	receipt.FrameOutcome = result.Outcome
	receipt.FrameFailedInvariant = result.Failure.Invariant
	receipt.TermlessNamedSubject = termlessNamedSubjectOnly(*receipt, proposed, emittedShape, result)
	receipt.TermlessScopeMemberKind = termlessScopeMemberKindOnly(*receipt, proposed, emittedShape, result)

	// CHAOS-4975 (codex round 1, P2): the backfill below MUST run BEFORE
	// requirement derivation, not after. DeriveRequirementCoordinates
	// (subject_role.go's frameRoleSlots, SubjectExpressionNamed case)
	// already reads Named.ExpectedKind directly to emit a subject role
	// slot -- an EARLIER version of this fix ran the backfill only in the
	// switch below, after DeriveRequirements(result.Frame) had already
	// run on the PRE-backfill frame. That produced a receipt where
	// QuestionFrame.SubjectExpression.Named.ExpectedKind was populated but
	// RequirementCellsDerived/Unserved (and the FrameValidationEvent's own
	// requirement summary) were computed as if it were still nil --
	// requirement telemetry and the persisted frame describing two
	// different frames from the SAME interpretation. Backfilling first and
	// deriving from that SAME frame closes the gap.
	if result.Outcome == FrameValidationOutcomeValid {
		result.Frame = backfillNamedSubjectExpectedKind(result.Frame, receipt)
	}
	// CHAOS-5825: a repaired frame's receipt keeps whatever ScopeAnchorKind
	// the model's raw output stated for its ORIGINAL (unrepaired) shape --
	// typically absent for a named_subject proposal. The repair's own
	// Carry states what a direct proposal of the repaired shape would have
	// carried instead; backfilled here, once, before anything downstream
	// (familySampleFrom, ScopeAnchorRetrievalKind) reads receipt.ScopeAnchorKind.
	// Never overwrites a value the model itself stated (the receipt path
	// graphrank's anchor pool reads is unconditional on a non-empty value,
	// chaos5393_anchor_pool.go's own doc comment).
	if result.Outcome == FrameValidationOutcomeRepaired && receipt.ScopeAnchorKind == "" {
		receipt.ScopeAnchorKind = result.Repair.Carry.ScopeAnchorKind
	}
	// A repair that changes Goals (frame_repair.go's compare-over-a-grouped-
	// cohort repair) leaves the SAME interpretation's InterpretedQuestion --
	// a separate return value this function cannot reach -- stating its
	// pre-repair RequestedJudgment free text. Stashed here so
	// interpretOneSample, which has both values in scope after this call
	// returns, can carry it across; see RequestedJudgmentRepair's own doc
	// comment. Never runs for a repair whose carry leaves this empty (I9's
	// count-kind repair changes SubjectExpression, not Goals, so the
	// model's own RequestedJudgment already describes the accepted shape).
	if result.Outcome == FrameValidationOutcomeRepaired && result.Repair.Carry.RequestedJudgment != "" {
		receipt.RequestedJudgmentRepair = result.Repair.Carry.RequestedJudgment
	}

	// THE ORDERING DECISION, TAKEN HERE. §13.5.2 puts frame validity and
	// the refuse basis strictly before resolution; this is the last point
	// at which both are knowable and nothing has retrieved anything yet, so
	// deciding anywhere else would either be too early to see the validated
	// expression or too late to bind retrieval. Downstream CARRIES this
	// verdict; no consumer re-derives it, which is the property that keeps
	// the frame's "one object, validated once" discipline intact.
	//
	// AFTER the backfill, deliberately: the telemetry event below reads
	// CohortMemberKindFor off this SAME post-backfill frame, and a gate
	// decided before it would be a second reading of the discoverability
	// predicate taken at a different moment -- the exact two-frames-from-
	// one-interpretation drift the backfill's own comment above records
	// having already shipped once. (The backfill cannot in fact move this
	// predicate -- named_subject is not a cohort variant either way -- and
	// a test pins that, so the ordering here is belt to that test's braces.)
	gate := DecideFrameGate(result, true)
	// Captured only when the tuple call below can run at all, and read only
	// by the telemetry event further down. This is a PREDICTION
	// (workItemTupleObligationsToStrip), never a mutation: the frame is not
	// touched here at all, because this is the FIRST of several tighten
	// calls this interpretation's own family reading feeds (resolveFrame's
	// heuristic DeriveQuestionFamily projection here; the routed and later
	// carry-adjusted family in finishFamilyResolution and engine.go), and a
	// later call in that chain can still turn this promotion back to
	// refused. See workItemTupleEffectiveObligations's own doc comment for
	// where the settled omission is actually decided instead.
	var strippedObligations []AnswerObligation
	if len(times) == 1 && result.Outcome.Accepted() {
		definition, known := LookupQuestionFamily(DeriveQuestionFamily(result.Frame).Family)
		preTuple := gate
		gate = workItemTupleFrameGate(gate, &result.Frame, known && definition.allowsWorkItemTuple, times[0])
		if gate.Outcome == FrameGatePassed && preTuple.Outcome != FrameGatePassed {
			strippedObligations = workItemTupleObligationsToStrip(&result.Frame)
		}
	}
	receipt.FrameGateOutcome = gate.Outcome
	receipt.FrameGateRefuseBasis = gate.RefuseBasis
	receipt.FrameGateDeclaredMemberKind = gate.DeclaredMemberKind

	// The requirement rows are derived from the VALIDATED (and, for
	// named_subject, now backfilled) frame, so this runs before the
	// receipt switch below writes it. A refused frame derives none: its
	// obligation set was never accepted, and crossing an unaccepted set
	// with the registry would count cells for a question the server
	// declined to act on.
	var requirements []DerivedRequirement
	if r.Requirements != nil && result.Outcome.Accepted() {
		requirements = r.Requirements.DeriveRequirements(result.Frame)
		summary := RequirementDerivationSummaryFrom(requirements)
		receipt.RequirementCellsDerived = summary.Derived
		receipt.RequirementCellsUnserved = summary.Unserved
		receipt.RequirementDerivationVersion = summary.Version
	}

	switch {
	case result.Outcome.Accepted():
		// The receipt carries the VALIDATED, normalized (and backfilled)
		// frame -- the one that would be acted on, which for a repaired
		// proposal is the repaired frame -- rather than the raw proposal, so
		// a persisted receipt can be replayed against the table that
		// produced it, and so it agrees with the requirement rows just
		// derived above from this SAME frame value.
		validated := result.Frame
		receipt.QuestionFrame = &validated
	default:
		// On a refusal the receipt keeps the PROPOSAL, which is what the
		// measurement needs: "what did the model emit that we could not
		// use" is the question the invariant histogram is answering, and
		// blanking it would leave the failure uncounted and undiagnosable.
	}

	if r.FrameTelemetry != nil {
		event := FrameValidationEventFrom(proposed, result, emittedShape, requirements)
		// `gate` is the ENFORCED verdict this call already decided above
		// (DecideFrameGate, then the work-item tuple's own refinement) and
		// receipt.FrameGateOutcome already carries it. FrameValidationEventFrom
		// cannot see it -- it only has `result` -- so it re-derives the
		// pre-tuple verdict internally; overwriting it here is what keeps
		// this line and the receipt reading the SAME decision rather than
		// two, the exact drift this package's gate seam exists to close.
		event.Gate = gate
		// The other observable half of the SAME call: what this
		// interpretation's promotion would remove from the frame's
		// obligation set, nil when nothing would be (including every
		// non-work-item-tuple frame). PROSPECTIVE, not a report of an
		// applied mutation -- a later tighten call (finishFamilyResolution,
		// engine.go) can still reverse this promotion, and the actual
		// removal happens only once that is settled. See
		// workItemTupleObligationsToStrip's own doc comment.
		event.PredictedStrippedObligations = strippedObligations
		// The requested-versus-proposed half, from THIS receipt and THIS
		// proposal, judged by the gate this event already carries -- one
		// verdict, read once.
		event.Boundary = InterpretationBoundaryFrom(*receipt, proposed, event.Gate)
		r.FrameTelemetry.RecordFrameValidation(ctx, principal, event)
	}
}

// validateProposedFrame validates ONE proposed frame against its own
// interpretation: the frame's invariants (ValidateFrame), then whether the
// frame kept the group axis the same call's hint asked for.
//
// THE REQUESTED GROUP AXIS IS KEPT OR REFUSED, NEVER DROPPED.
//
// The ruling is that the interpreter keeps the axis the question asked for
// and I6 refuses it, with its basis, when it cannot be expressed legally. A
// frame that validates on its own terms but expresses NO group axis, from a
// call whose own hint asked for one, is a third thing: the axis was dropped
// at interpretation, the gate passed it, and the turn answered a flat
// question nobody asked. The only trace was a `dropped_at_interpretation`
// token (round 2, P1-1). It is refused here under I6, the group-axis
// invariant, with its own detail so the histogram tells it apart from a
// self-group.
//
// Here and not in ValidateFrame, because the hint is the receipt's and the
// invariant table reads the frame alone; this is the one place both halves of
// the same model call are in hand. The axis is never restored instead:
// rewriting the model's frame from its group hint would be a repair, and
// every bounded repair (frame_repair.go) is applied here, to the result of
// validateAgainstInterpretation. One function, called by resolveFrame and by
// the input-domain table, so the table measures what production decides.
func validateProposedFrame(receipt ModelExecutionReceipt, proposed QuestionFrame, emittedShape InvestigationShape, subjectTerms []string) FrameValidationResult {
	result := validateAgainstInterpretation(receipt, proposed, emittedShape)
	for _, repair := range frameRepairTable {
		result = repair(receipt, proposed, emittedShape, subjectTerms, result)
	}
	return result
}

// validateAgainstInterpretation is validation without repair: the frame's
// invariants, then the requested-group-axis check. The bounded repair
// revalidates its repaired frame through this same function, so the repaired
// frame meets the same checks, unrelaxed, and is never repaired again.
func validateAgainstInterpretation(receipt ModelExecutionReceipt, proposed QuestionFrame, emittedShape InvestigationShape) FrameValidationResult {
	result := ValidateFrame(proposed, nil, emittedShape)
	if result.Outcome == FrameValidationOutcomeValid && requestedGroupAxisDropped(receipt, proposed) {
		return FrameValidationResult{
			Outcome: FrameValidationOutcomeRefusedInvalid,
			Failure: FrameValidationFailure{Invariant: FrameInvariantI6, Phase: FrameValidationPhaseA1, Detail: FrameFailureGroupAxisNotExpressed},
		}
	}
	return result
}

// requestedGroupAxisDropped reports whether the interpretation's own hint
// asked for a group axis -- a recognised kind, or one the sanitizer dropped as
// unrecognised -- while the frame it proposed expresses none.
//
// The invariant this enforces is that the requested group axis is EXPRESSED
// in the served shape, not merely that the shape is literally grouped_members.
// A discovered_kind cohort whose member kind IS the requested group kind
// still expresses it: one row per <group kind> is exactly what "grouped by
// <group kind>" asked for when the model's own declared member kind names
// no distinct entity to break that population down BY -- the two dimensions
// collapse into one because the requested member kind was never a servable
// entity kind, only the fact subject itself (repairMemberKindFactAliasCollapse,
// CHAOS-5992). That collapse is admitted ONLY by PROVENANCE the repaired
// frame itself carries (QuestionFrame.CollapsedGroupAxisMemberKind, set by
// no code path but that one repair) -- never inferred from the frame's shape
// or kind alone, so a DIRECT model proposal of the identical discovered_kind
// shape is refused exactly as it always was: nothing about this expression
// shape is legalized in general, only the one frame this package's own
// repair produced and can account for.
//
// The same predicate the interpretation boundary reads for its
// `group_axis` token (InterpretationBoundaryFrom), so the line and the gate
// cannot disagree about whether an axis was requested.
func requestedGroupAxisDropped(receipt ModelExecutionReceipt, proposed QuestionFrame) bool {
	if !receiptRequestsGroupAxis(receipt) {
		return false
	}
	if proposed.SubjectExpression.Kind == SubjectExpressionGroupedMembers {
		return false
	}
	// PROVENANCE, not inference: only a frame this package's own repair
	// produced, and only when the collapse target equals the SAME group
	// kind the receipt requested, expresses the axis by this narrower
	// route. A frame with no such provenance falls through to the refusal
	// below unchanged.
	if receipt.GroupKind != "" && proposed.CollapsedGroupAxisMemberKind != "" &&
		proposed.CollapsedGroupAxisMemberKind == receipt.GroupKind {
		return false
	}
	return true
}

// GroupHintSource names the origin of a receipt's group kind.
type GroupHintSource string

const (
	// GroupHintSourceModel: the model stated the flat group_kind hint.
	GroupHintSourceModel GroupHintSource = "model"
	// GroupHintSourceFrame: the flat hint was empty and the receipt's group
	// kind was taken from the grouped_members frame the same call proposed.
	GroupHintSourceFrame GroupHintSource = "frame"
)

// adoptGroupHintFromFrame makes the receipt's group kind agree with the
// group kind of the frame proposed by the same model call. The model states a
// group axis in two places, the flat group_kind hint and the frame's own
// grouped_members expression; the frame gate and the frame repairs read the
// frame, while the family sample and the group-axis check read the receipt.
// A call that names the axis only in its frame left the receipt empty and the
// two readers disagreed. When the flat hint is empty (and was not dropped as
// unrecognised) and the proposed frame is grouped_members with a group kind,
// that group kind becomes the receipt's. A flat hint the model did state is
// never overwritten, so a disagreement between the two stays visible to
// the repair's own group-kind check.
func adoptGroupHintFromFrame(receipt *ModelExecutionReceipt, proposed QuestionFrame) {
	if receipt.GroupKind != "" {
		receipt.GroupKindSource = GroupHintSourceModel
		return
	}
	if receipt.GroupKindUnrecognized {
		return
	}
	group, ok := proposed.SubjectExpression.GroupKind()
	if !ok {
		return
	}
	receipt.GroupKind = group
	receipt.GroupKindSource = GroupHintSourceFrame
}

// receiptRequestsGroupAxis reports whether the model's own hint asked for a
// grouping.
func receiptRequestsGroupAxis(receipt ModelExecutionReceipt) bool {
	return receipt.GroupKind != "" || receipt.GroupKindUnrecognized
}

// backfillNamedSubjectExpectedKind (CHAOS-4975) fills a named_subject
// frame's declared kind from the classification receipt's own
// RequestedSubjectKind -- named_subject has no model-writable channel of
// its own for it (prompts.go instructs the model to fill named_subject
// with terms only), while RequestedSubjectKind is the SAME call's
// sanitized declared-kind signal for exactly this case (it is what the
// question's answer is about) and is already on receipt by the time this
// runs (set by applyFamilyCapture, before Interpret calls resolveFrame).
//
// Takes and returns the VALIDATED frame by value, never the raw proposal:
// a refused frame's telemetry (FrameValidationEventFrom(proposed, ...))
// must keep showing exactly what the model emitted, undisturbed. Applied
// only when the model's own frame left ExpectedKind unset: a future model
// version populating it directly is never overridden.
//
// Returns a frame whose Named field is a COPY when it backfills, never a
// mutation through the existing pointer: NormalizeFrame never touches
// SubjectExpression, so frame.SubjectExpression.Named is still the SAME
// pointer the raw proposal holds. Writing through it would silently
// backdate the "proposal" telemetry to look like the model emitted this
// field, which is exactly the receipt/artifact disagreement this
// package's own doc comments elsewhere forbid.
//
// A named pair of an explicit_set takes the same kind (CHAOS-12518). An operand
// has no model-writable kind either, and the comparison path admits only a pair
// that states one, so without this no model turn reached it. The field holds one
// kind, and the prompt has the model omit it when the operands state different
// kinds, so it speaks for both sides.
//
// receipt.statedKind is the one kind the caller stated this turn (CHAOS-12548). On
// a named pair it comes first, because the caller is speaking now. It reaches no
// other frame: a pair is what the comparison path needs a kind for.
func backfillNamedSubjectExpectedKind(frame QuestionFrame, receipt *ModelExecutionReceipt) QuestionFrame {
	if receipt.statedKind != "" && frame.SubjectExpression.Kind == SubjectExpressionExplicitSet {
		frame.SubjectExpression.Explicit = backfillNamedPairExpectedKind(frame.SubjectExpression.Explicit, receipt.statedKind)
		return frame
	}
	if receipt.RequestedSubjectKind == "" || receipt.RequestedSubjectKindUnrecognized {
		return frame
	}
	kind := receipt.RequestedSubjectKind
	switch frame.SubjectExpression.Kind {
	case SubjectExpressionNamed:
		named := frame.SubjectExpression.Named
		if named == nil || named.ExpectedKind != nil {
			return frame
		}
		backfilled := *named
		backfilled.ExpectedKind = &kind
		frame.SubjectExpression.Named = &backfilled
	case SubjectExpressionExplicitSet:
		frame.SubjectExpression.Explicit = backfillNamedPairExpectedKind(frame.SubjectExpression.Explicit, kind)
	}
	return frame
}

// backfillNamedPairExpectedKind states kind on both sides of a named pair, or
// returns the set unchanged. It takes the pair whole: one stated side would leave
// the frame out of the cut anyway, and every other set stays as the model emitted
// it, because the comparison cut leaves the shapes outside it untouched. It copies
// the set, the operands and each Named for the reason the caller's doc comment
// gives: all three are still shared with the raw proposal.
func backfillNamedPairExpectedKind(explicit *ExplicitSetExpression, kind SubjectKind) *ExplicitSetExpression {
	if explicit == nil || len(explicit.Operands) != comparisonCutOperandCount {
		return explicit
	}
	operands := make([]SubjectOperand, 0, len(explicit.Operands))
	for _, operand := range explicit.Operands {
		if operand.Named == nil || operand.Named.ExpectedKind != nil {
			return explicit
		}
		named := *operand.Named
		stated := kind
		named.ExpectedKind = &stated
		operand.Named = &named
		operands = append(operands, operand)
	}
	backfilled := *explicit
	backfilled.Operands = operands
	return &backfilled
}

// THE ENSEMBLE SIZE IS DELIBERATELY NOT A FIELD HERE, and the absence is
// the honest statement rather than an oversight.
//
// This interpreter runs at N=1: the single interpret call Interpret
// already makes is the only sample, the §4.2 precedence table decides on
// its own, and ResolveQuestionFamily records source=model -- the design's
// own degrade path (§4.1: "the resolver falls back to N=1 plus the
// precedence table, recording source = model rather than model_consensus
// -- a visibly weaker guarantee rather than an invisible cost"). No extra
// model call is made, which is what makes "zero behaviour change" a
// PROVABLE property of the merged default rather than an assertion: no
// extra latency, no extra tokens, and nothing gated on the outcome either
// way.
//
// N>1 needs a per-sample interpret call, which now EXISTS: S1
// (CHAOS-4631, merged d00080fd) shipped
// genkitruntime.Runtime.InterpretQuestionForSample, and
// ResolveQuestionFamilyEnsemble takes a sampler over sample INDICES that
// calls it. What is still absent is a reason to turn it on. The measured
// result on the labelled set (12 cases x 2 replicates, kiac/dh_0830 real
// data) was 100% resolved-family stability AT N=1 -- the model's own
// family hint was only 83.3% stable and it did not matter, because the
// precedence table reads structure signals above Shape and treats that
// hint as a hint. So the ensemble currently buys nothing measurable, and
// its price would be paid on every turn 1, the product's most frequent
// call.
//
// This type therefore still has no ensemble-size field. A configuration
// knob wired to a mechanism that demonstrably improves nothing is a knob
// that invites spending for no gain -- the same reasoning that kept it out
// while the call site was missing, now resting on a measurement instead of
// an absence. Add it when a corpus shows N=1 failing.

func (r RuntimeQuestionInterpreter) Interpret(ctx context.Context, principal storage.Principal, request InvestigationRequest) (InterpretedQuestion, QuestionFamilyOutcome, error) {
	if request.SuppliedInterpretation != nil {
		// Checked before the ensemble and before Runtime: a supplied
		// interpretation draws no sample and needs no model.
		return r.interpretSupplied(ctx, principal, request)
	}
	if r.ensembleEnabled() {
		// CHAOS-5638. Checked BEFORE r.Runtime, because an ensemble draws
		// every sample from SampledRuntime and never touches Runtime --
		// refusing here for a missing Runtime would reject a correctly
		// configured ensemble.
		return r.interpretEnsemble(ctx, principal, request)
	}
	if r.Runtime == nil {
		return InterpretedQuestion{}, QuestionFamilyOutcome{}, ErrModelUnavailable
	}
	question, receipt, err := r.interpretOneSample(ctx, principal, request, func() (InterpretedQuestion, ModelExecutionReceipt, error) {
		return r.Runtime.InterpretQuestion(ctx, principal, request)
	})
	if err != nil {
		return InterpretedQuestion{}, QuestionFamilyOutcome{}, err
	}
	// CHAOS-4632/CHAOS-4634: resolve the question family from the signals
	// this interpretation actually produced, report it, and -- as of S4 --
	// RETURN it too, so the caller (Engine) can gate offer composition on
	// it. S2 shipped this same resolution shadow-only (telemetered,
	// discarded); S4 is the slice where the family first affects an
	// answer, so it must reach past this function's own return.
	//
	// Placed AFTER every error return, so the event fires exactly when an
	// interpretation was produced -- which makes the denominator
	// "investigations that reached interpretation", the same denominator
	// every other per-interpretation signal already has. An answer served
	// from the reuse store never reaches here, and it never reaches
	// Interpret at all, so the two agree.
	//
	// `question` itself is returned unchanged whatever the family resolves
	// to -- the family is a SEPARATE return value, never folded onto the
	// wire InterpretedQuestion.
	outcome := r.recordFamilyResolution(ctx, principal, question, receipt)
	return question, outcome, nil
}

// interpretOneSample is ONE interpret call and everything that must happen to
// it before it can be a sample: validation, rejection classification, frame
// resolution, and the durable receipt.
//
// Extracted (CHAOS-5638) so the N=1 path and each of the N ensemble samples
// run the IDENTICAL pipeline. A second copy for the ensemble is how the two
// would drift -- and the drift would be invisible, because both produce an
// InterpretedQuestion either way and only the receipt's classification would
// disagree.
//
// `call` is the one thing that differs: the single-sample path calls
// ModelRuntime.InterpretQuestion, an ensemble sample calls
// SampledModelRuntime.InterpretQuestionForSample with its own index.
func (r RuntimeQuestionInterpreter) interpretOneSample(
	ctx context.Context,
	principal storage.Principal,
	request InvestigationRequest,
	call func() (InterpretedQuestion, ModelExecutionReceipt, error),
) (InterpretedQuestion, ModelExecutionReceipt, error) {
	question, receipt, err := call()
	if err == nil {
		if validateErr := question.Validate(); validateErr != nil {
			receipt.Outcome = "invalid_output"
			// nil: this defensive re-validation path has no raw model JSON
			// in scope (question was already built by an arbitrary
			// ModelRuntime), so ClassifyInterpretationRejection reports the
			// trimmed kind rather than the byte-exact raw one -- see its own
			// doc comment.
			err = ClassifyInterpretationRejection(question, validateErr, nil)
			// The reason rides the RECEIPT here too, not only the error.
			// This adapter builds and mutates its OWN receipt and then
			// persists it below, so leaving the field empty meant a
			// rejection whose error named the rule was recorded durably
			// with nothing naming it -- the same artifact/error
			// disagreement the two genkitruntime rejection paths already
			// close, at a third site that a sweep scoped to
			// "functions that canonicalize" did not reach.
			//
			// This is the DEFENSIVE re-validation path: it fires only for
			// a ModelRuntime that returns an invalid question with a nil
			// error, which no production implementation does today. That
			// makes it unreachable in practice, not exempt -- an
			// unguarded surface is a surface, and reachability is exactly
			// the case-by-case argument the sweep exists to stop having.
			receipt.InterpretationRejectionReason = InterpretationRejectionReasonOf(err)
		} else if receipt.Outcome == "pending_validation" {
			receipt.Outcome = "success"
		} else {
			// no-op: an already-classified outcome is left alone.
			_ = receipt.Outcome
		}
		// The frame is resolved ONLY after the interpretation itself has
		// validated, which is the same control-flow rule the window and
		// family captures follow (runtime.go's own F5 note):
		// question.Validate() runs first, so a shadow capture can never be
		// the reason a sound interpretation is rejected -- and equally,
		// a frame is never validated for an interpretation that was
		// already rejected, which would put a phantom row into the
		// invariant histogram.
		if err == nil {
			receipt.statedKind = soleStatedKind(request)
			r.resolveFrame(ctx, principal, &receipt, question.Shape, question.SubjectTerms, question.TimeContext)
			// See RequestedJudgmentRepair's own doc comment: this is the one
			// place both the receipt a repair just wrote to and the SAME
			// call's separately-returned `question` are in hand, so the
			// interpretation this function returns -- which synthesis reads
			// through SynthesisInput.Interpretation, never through the
			// receipt -- carries the repaired judgment instead of the model's
			// pre-repair free text.
			if receipt.RequestedJudgmentRepair != "" {
				question.RequestedJudgment = receipt.RequestedJudgmentRepair
			}
		}
	}
	if sinkErr := recordModelReceipt(ctx, principal, r.Sink, receipt); sinkErr != nil {
		// A sink failure is never silently dropped, even when a domain
		// validation error already occurred: losing the receipt for a
		// rejected draft is itself worth surfacing, not just the
		// rejection. errors.Join preserves errors.Is(err, ErrModelOutput)
		// for callers that only check the classification.
		if err == nil {
			return InterpretedQuestion{}, ModelExecutionReceipt{}, sinkErr
		}
		err = errors.Join(err, sinkErr)
	}
	if err != nil {
		return InterpretedQuestion{}, ModelExecutionReceipt{}, err
	}
	return question, receipt, nil
}

// recordFamilyResolution builds the §4.2 sample from one interpretation's
// receipt capture, resolves the family, emits the §4.3 event, and returns
// the resolved outcome for the caller to gate on (CHAOS-4634).
//
// FIRES ON EVERY INTERPRETATION, including the ones that resolve to
// unclassified -- the denominator has to be countable, or "the resolver
// never classifies anything" and "the resolver never ran" become the same
// observation. That is the lesson lane-4579 wrote up in its §4 and codex
// confirmed by mutation in its finding 5.
//
// r.FamilyTelemetry == nil (a composition that never wired it) still
// resolves and returns the outcome -- CHAOS-4634 gating must not silently
// go dark just because telemetry was never configured; only the EVENT
// emission is telemetry-gated, exactly as every other EngineTelemetry
// call in this package is.
func (r RuntimeQuestionInterpreter) recordFamilyResolution(ctx context.Context, principal storage.Principal, interpreted InterpretedQuestion, receipt ModelExecutionReceipt) QuestionFamilyOutcome {
	samples := []FamilySample{familySampleFrom(interpreted, receipt)}
	return r.finishFamilyResolution(ctx, principal, ResolveQuestionFamily(samples), samples, receipt, interpreted.TimeContext)
}

// finishFamilyResolution stamps the frame verdict, runs the shadow
// comparison, applies the route and emits the event, for an outcome the
// caller has already resolved.
//
// SPLIT OUT OF recordFamilyResolution (CHAOS-5638) because the aggregation
// and the stamping have different inputs the moment N > 1: the outcome is
// resolved over EVERY sample, while everything below is read from the ONE
// receipt the winning sample produced. Folding them together forced the
// single-sample assumption -- `samples` and `receipt` came from the same
// call, so nothing distinguished "the sample set" from "the winner". They
// are separate parameters here, and the ensemble is the caller that makes
// the distinction load-bearing.
//
// `receipt` is therefore ALWAYS the winning sample's own. Stamping the gate
// from one sample and the family from another would publish a frame verdict
// for an interpretation the outcome did not select -- the same field-wise
// mixing selectWinningSample refuses one level up.
func (r RuntimeQuestionInterpreter) finishFamilyResolution(
	ctx context.Context,
	principal storage.Principal,
	outcome QuestionFamilyOutcome,
	samples []FamilySample,
	receipt ModelExecutionReceipt,
	times ...TimeContext,
) QuestionFamilyOutcome {
	// THE SHADOW COMPARISON, and its placement is the substantive part.
	//
	// It runs HERE because this is the one point where both readings of a
	// single interpretation exist at once: the validated frame on the
	// receipt, and the family the precedence table just resolved from that
	// same call's signals. Computing the projection anywhere else would
	// compare two calls, which measures the sampler's variance rather than
	// the difference between the two tables.
	//
	// `outcome` is returned UNCHANGED. The shadow is read after the
	// routing decision is already made and is never an input to it -- so
	// "routing is unaffected" is a property of the control flow rather
	// than a claim, and a reader can see it in one screen.
	// The validated frame's obligations ride the outcome to finalization,
	// where the B8 shadow measures against them rather than against the
	// plan's registry-copied flags. Empty when no frame validated, which
	// the shadow treats as "cannot measure" rather than "nothing required".
	// The GATE rides out on EVERY interpretation, unconditionally, and
	// deliberately outside the valid-frame branch below. Frame is nil both
	// for a frame that refused and for a frame that was never proposed;
	// carrying the verdict separately is what lets the engine tell those
	// two apart, which is the whole of this seam.
	outcome.Interpretation = interpretationStampOf(receipt)
	outcome.Gate = FrameGate{
		Outcome:            receipt.FrameGateOutcome,
		RefuseBasis:        receipt.FrameGateRefuseBasis,
		DeclaredMemberKind: receipt.FrameGateDeclaredMemberKind,
	}
	if receipt.FrameGateOutcome == FrameGateRejectedInvalid {
		outcome.Gate.FailedInvariant = receipt.FrameFailedInvariant
	}
	if receipt.QuestionFrame != nil && receipt.FrameOutcome.Accepted() {
		// The frame itself and its obligation set leave this point
		// TOGETHER, from the same receipt, in one branch. Setting them in
		// two places is how the pair would drift; a test asserts the
		// carried frame's Obligations equal FrameObligations exactly.
		carried := *receipt.QuestionFrame
		outcome.Frame = &carried
		outcome.FrameObligations = append([]AnswerObligation(nil), receipt.QuestionFrame.Obligations...)
	}
	shadow := ShadowFamilyAgreement(receipt, outcome)
	// SEAM 7 (CHAOS-4736): the shadow stops being only a measurement here.
	//
	// The comparison above still runs at the one point where both readings
	// of a single interpretation exist at once -- that placement is what
	// makes the two families comparable at all, and it is unchanged. What
	// changed is that the decision table is now CONSULTED: for the classes
	// it routes to the projection, the projected family is what reaches the
	// plan, the offer, the budget and the wire.
	//
	// The route is applied ONLY when a frame was actually observed. With no
	// validated frame there is no projection to route to, and the
	// precedence table decides exactly as it did before this slice -- the
	// same fail-safe every other seam-7 consumer takes for a missing frame.
	// Class is deliberately EMPTY here: with no validated frame there was no
	// comparison, and labelling it `agreed`/`identical` (as the first version
	// of this code did) inflates the very counters the flip decision reads.
	route := FamilyRouteDecision{
		Family: outcome.Family, Source: FamilyRoutePrecedence,
		Disposition: FamilyRouteNoFrameObserved,
	}
	// A REFUSED PLURALITY IS TERMINAL (CHAOS-5638). When the ensemble found no
	// strict majority, `unclassified` is not a gap the route may fill from the
	// winning sample's frame -- it is the resolver's verdict that the model did
	// not agree with itself, and the whole point of taking N samples is to be
	// able to say so. Letting the projection overwrite it publishes a confident
	// family for a question three samples could not agree on, and the wire then
	// carries `source=model_plurality_rejected` beside a real family, which is a
	// contradiction a consumer cannot resolve.
	//
	// The route is still COMPUTED and still recorded on the outcome, because the
	// comparison is a measurement and suppressing it would blind the flip
	// decision this shadow exists to inform. Only the overwrite is withheld.
	if shadow.FrameObserved {
		route = RouteFrameFamily(shadow.Agreement, outcome.Frame, receipt.ScopeAnchorKind)
		if outcome.Source != QuestionFamilySourcePluralityRejected {
			outcome.Family = route.Family
		}
	}
	outcome.Route = route
	if len(times) == 1 {
		definition, known := LookupQuestionFamily(outcome.Family)
		outcome.Gate = tightenWorkItemTupleFrameGate(outcome.Gate, outcome.Frame, known && definition.allowsWorkItemTuple, times[0])
	}
	if r.FamilyTelemetry != nil {
		event := QuestionFamilyResolutionEventFrom(outcome, samples)
		event.Shadow = shadow
		event.Route = route
		r.FamilyTelemetry.RecordQuestionFamilyResolution(ctx, principal, event)
	}
	return outcome
}

// familySampleFrom projects ONE interpretation into the precedence table's
// input.
//
// The Shape and terms come from the InterpretedQuestion this very call
// produced, and the four new signals from the SAME call's sanitized
// receipt capture -- never from a re-interpretation and never from two
// different calls. A sample must be exactly what ONE model call produced,
// or the consensus is aggregating over a combination no model proposed,
// which is the same field-wise fabrication selectWinningSample exists to
// prevent one level up.
func familySampleFrom(interpreted InterpretedQuestion, receipt ModelExecutionReceipt) FamilySample {
	return FamilySample{
		Shape:                   interpreted.Shape,
		SubjectTerms:            interpreted.SubjectTerms,
		ComparisonTerms:         interpreted.ComparisonTerms,
		GroupKind:               receipt.GroupKind,
		ScopeAnchorTerm:         receipt.ScopeAnchorTerm,
		ScopeAnchorKind:         receipt.ScopeAnchorKind,
		RequestedKind:           receipt.RequestedSubjectKind,
		ModelFamily:             receipt.QuestionFamily,
		ModelFamilyUnrecognized: receipt.QuestionFamilyUnrecognized,
		TermlessNamedSubject:    receipt.TermlessNamedSubject,
		TermlessScopeMemberKind: receipt.TermlessScopeMemberKind,
	}
}

// termlessNamedSubjectOnly reports whether the refusal is exactly I3
// no_terms on a named_subject with no terms and nothing else is wrong with
// the frame: the same frame with one placeholder term validates. Decided
// from the model's own emitted frame, never from the question or memory.
func termlessNamedSubjectOnly(receipt ModelExecutionReceipt, proposed QuestionFrame, emittedShape InvestigationShape, result FrameValidationResult) bool {
	expression := proposed.SubjectExpression
	if result.Outcome != FrameValidationOutcomeRefusedInvalid ||
		result.Failure.Invariant != FrameInvariantI3 || result.Failure.Detail != FrameFailureNoTerms ||
		expression.Kind != SubjectExpressionNamed || expression.Named == nil || len(expression.Named.Terms) != 0 {
		return false
	}
	named := *expression.Named
	named.Terms = []string{"placeholder"}
	probe := proposed
	probe.SubjectExpression.Named = &named
	return validateAgainstInterpretation(receipt, probe, emittedShape).Outcome.Accepted()
}

type RuntimeAnswerSynthesizerOptions struct {
	ServiceVersion string
	// Backend and BackendVersion land verbatim in the public
	// InvestigationResult.Versions -- callers must set Backend to the
	// vendor-neutral capability class (e.g. "graph"), never a specific
	// vendor or product name, and must treat BackendVersion as an opaque
	// token. See ContextFabricVersionSet's field docs.
	Backend                 string
	BackendVersion          string
	ProjectionVersion       string
	QueryVersion            string
	CanonicalServiceVersion string
}

type RuntimeAnswerSynthesizer struct {
	Runtime ModelRuntime
	Sink    ModelReceiptSink
	Options RuntimeAnswerSynthesizerOptions
	// Telemetry is OPTIONAL (nil-safe, same convention as Sink) -- CHAOS-4355's
	// RecordProjectedRowsCount is reported here, once per Synthesize call
	// that reaches claim assembly (i.e. draft.ValidateAgainst already
	// passed), count=0 included whenever no cited canonical fact carried a
	// renderable table -- so "no producer emitted rows" stays
	// distinguishable from "nobody is counting". A call that returns
	// earlier (Runtime nil, a rejected draft, a receipt-sink failure)
	// reports nothing here: there are no claims to report rows for, and
	// that failure is already the receipt sink's own Outcome to record
	// (codex CHAOS-4355 R1 P2 finding -- this is a documentation fix, not
	// a behavior change: "unconditional" previously overclaimed coverage
	// this method never actually had). A nil Telemetry (every test that
	// builds a synthesizer by hand) behaves exactly as before this field
	// existed.
	Telemetry EngineTelemetry
	// ClientSynthesis lets a turn that asks to write its own answer be served.
	// Nil refuses such a turn with ErrClientSynthesisUnavailable.
	ClientSynthesis *ClientSynthesisAssembly
	// FactCapabilities are the field declarations the degraded composition reads to keep decision K7: a declared score is
	// never claimed beside no drivers table. Empty claims every scalar.
	FactCapabilities []FactCapability
}

// StaticResultVersions implements ResultVersionProvider (CHAOS-3810), so a
// terminal result Engine composes without a model call still reports the
// backend, projection, and query versions this synthesizer would have
// stamped. The receipt-derived fields (interpretation/synthesis versions,
// model identity) are deliberately left empty: no model ran, and Engine
// fills them with its own "unwired" placeholder rather than borrowing a
// value from a call that never happened.
func (r RuntimeAnswerSynthesizer) StaticResultVersions() VersionSet {
	return VersionSet{
		ServiceVersion:          strings.TrimSpace(r.Options.ServiceVersion),
		ContractVersion:         InvestigationResultSchemaV1,
		Backend:                 strings.TrimSpace(r.Options.Backend),
		BackendVersion:          strings.TrimSpace(r.Options.BackendVersion),
		ProjectionVersion:       strings.TrimSpace(r.Options.ProjectionVersion),
		QueryVersion:            strings.TrimSpace(r.Options.QueryVersion),
		CanonicalServiceVersion: strings.TrimSpace(r.Options.CanonicalServiceVersion),
	}
}

func (r RuntimeAnswerSynthesizer) Synthesize(ctx context.Context, principal storage.Principal, input SynthesisInput) (InvestigationResult, error) {
	if r.Runtime == nil {
		return InvestigationResult{}, ErrModelUnavailable
	}
	started := time.Now()
	callCtx, releaseCall, reserveApplied := boundSynthesisCallContext(ctx)
	input = r.withholdBareScores(ctx, principal, input)
	input, draft, receipt, bound, err := r.synthesizeWithinInputBound(callCtx, principal, input)
	reserveFired := reserveApplied && err != nil && callCtx.Err() != nil && ctx.Err() == nil
	releaseCall()
	if err == nil {
		var validateErr error
		draft, validateErr = r.vetSynthesisDraft(ctx, principal, input, draft)
		if validateErr != nil {
			receipt.Outcome = "invalid_output"
			err = validateErr
		} else if receipt.Outcome == "pending_validation" {
			receipt.Outcome = "success"
		}
	}
	callErr := err
	sinkErr := recordModelReceipt(ctx, principal, r.Sink, receipt)
	if sinkErr != nil {
		// See the matching comment in RuntimeQuestionInterpreter.Interpret:
		// a sink failure is never silently dropped, even when a domain
		// validation error already occurred.
		if err == nil {
			err = sinkErr
		} else {
			err = errors.Join(err, sinkErr)
		}
	}
	if err != nil {
		if class, degrade := synthesisFailureDegradeClass(ctx, callErr, sinkErr, reserveFired); degrade {
			return InvestigationResult{}, &SynthesisFailure{Class: class, Attempts: receipt.Attempts, Elapsed: time.Since(started), Receipt: receipt, Bound: bound, ReserveFired: reserveFired, CallDeadline: callDeadlineOf(callCtx, reserveFired), cause: err}
		}
		return InvestigationResult{}, err
	}
	return r.composeSynthesisResult(ctx, principal, input, draft, receipt, bound, nil)
}

// vetSynthesisDraft is the one sequence both the service's own model draft
// and a draft a caller wrote go through before a result is composed from it.
func (r RuntimeAnswerSynthesizer) vetSynthesisDraft(ctx context.Context, principal storage.Principal, input SynthesisInput, draft SynthesisDraft) (SynthesisDraft, error) {
	// CHAOS-4355 follow-up (tolerance): a model that still authors
	// ClaimedFact.Rows despite CHAOS-4364's model-facing facts no
	// longer showing it any Rows-shaped field (a bare hallucination,
	// not a value it could have copied) must not have its WHOLE
	// otherwise-valid answer rejected for it -- Rows are attached
	// server-side from the SAME canonical fact the claim cites, in
	// attachCanonicalRows below, so a model-authored Rows array is
	// pure noise to discard, never signal to trust or reject on. This
	// is defense-in-depth alongside the identical strip
	// genkitruntime.Runtime.SynthesizeAnswer already applies before
	// its OWN ValidateAgainst call (the actual production rejection
	// site) -- a draft reaching here has normally already been
	// stripped, so stripped is normally 0; this still runs for any
	// ModelRuntime implementation that does not strip on its own.
	var stripped int
	draft.ClaimedFacts, stripped = StripModelAuthoredClaimedFactTableContent(draft.ClaimedFacts)
	if stripped > 0 && r.Telemetry != nil {
		r.Telemetry.RecordModelRowsStripped(ctx, principal, stripped)
	}
	// CHAOS-5364: driver identity is resolved HERE, and at exactly ONE
	// site, unlike the Rows strip above it.
	//
	// The strip needs two sites because the INNER ValidateAgainst (in
	// genkitruntime.Runtime.SynthesizeAnswer) rejects on Rows, so a draft
	// that reached it unstripped was already lost. Nothing rejects on
	// driver identity at that inner call -- ValidateAgainst has no
	// uniqueness rule and deliberately still does not gain one, since
	// this function resolves the collision rather than refusing the
	// answer for it. A second resolve there would therefore be
	// unreachable by construction and unpinnable, and two authorities
	// over one identity is the shape that produced this defect in the
	// first place (narration deconflicted; nothing deconflicted the
	// model's own drivers).
	//
	// This is the right single site because it is the ONE producer of
	// result.Drivers: the line below copies these drivers into the
	// result verbatim (`Drivers: cloneSlice(draft.Drivers)`), and
	// validateDrivers judges exactly that array. Every fallback return
	// inside SynthesizeAnswer also lands here, so no draft reaches
	// result.Drivers around it.
	var driverCollisions DriverIdentityCollisions
	draft.Drivers, driverCollisions = ResolveDriverIdentityCollisions(draft.Drivers)
	// UNCONDITIONAL, zeros included -- see RecordDriverIdentityCollisions'
	// own doc comment on EngineTelemetry.
	if r.Telemetry != nil {
		r.Telemetry.RecordDriverIdentityCollisions(ctx, principal, driverCollisions)
	}
	var lookalikes int
	var lookalikeRecognisers []string
	draft.Limitations, lookalikes, lookalikeRecognisers = stripServiceAuthoredLookalikes(draft.Limitations)
	if recorder, ok := r.Telemetry.(serviceLimitationLookalikeRecorder); ok && lookalikes > 0 {
		recorder.RecordServiceLimitationLookalikesDropped(ctx, principal, lookalikes, lookalikeRecognisers)
	}
	draft = r.withholdBareScoreClaims(ctx, principal, input, draft)
	draft = DropUngroundedSynthesisItems(input, draft)
	if validateErr := draft.ValidateAgainst(input); validateErr != nil {
		return draft, ClassifySynthesisRejection(draft, input, validateErr)
	}
	var sourceStatesCorrected int
	draft.Drivers, sourceStatesCorrected = groundedDriverSourceStates(draft.Drivers, draft.ClaimedFacts, input.Facts.Facts)
	if recorder, ok := r.Telemetry.(driverSourceStateCorrectionRecorder); ok && sourceStatesCorrected > 0 {
		recorder.RecordDriverSourceStateCorrected(ctx, principal, sourceStatesCorrected)
	}
	return draft, nil
}

// composeSynthesisResult composes the served result from a validated draft,
// or, with modelFailed, from the draft a failed call is served with.
func (r RuntimeAnswerSynthesizer) composeSynthesisResult(ctx context.Context, principal storage.Principal, input SynthesisInput, draft SynthesisDraft, receipt ModelExecutionReceipt, bound *synthesisInputBound, failure *SynthesisFailure) (InvestigationResult, error) {
	// The prose below is composed from the draft's status, so the status is lowered first for an answer that left items out.
	if draft.ungroundedDropped > 0 && draft.Status == InvestigationComplete {
		draft.Status = InvestigationPartial
	}
	// CHAOS-4355: attachCanonicalRows is the ONLY place a ClaimedFact.Rows
	// is ever set. ValidateAgainst has just rejected any draft claim that
	// carried a non-empty Rows of its own, so every claim reaching this
	// point starts with Rows nil -- what follows copies rows verbatim from
	// the canonical fact each claim cites, never from the model, closing
	// the routing gap the CHAOS-4347 rejection above left open.
	if recorder, ok := r.Telemetry.(synthesisDetailTableRowsRecorder); ok {
		if event := synthesisDetailTableRows(input.Facts.Facts); len(event.Tables) > 0 {
			recorder.RecordSynthesisDetailTableRows(ctx, principal, event)
		}
	}
	var dualTableClaims, secondaryRowsBytes int
	claimedFacts, rowsCount, rowsByKind, rowsTruncated := attachCanonicalRowsWithDualTableTelemetry(cloneSlice(draft.ClaimedFacts), input.Facts.Facts, &dualTableClaims, &secondaryRowsBytes)
	if r.Telemetry != nil {
		r.Telemetry.RecordProjectedRowsCount(ctx, principal, rowsCount, rowsTruncated)
		// CHAOS-4418: the SAME total, broken down per FactKind -- see
		// attachCanonicalRows' own doc comment for why a claimed-but-zero
		// kind must still appear (never omitted alongside a kind never
		// claimed at all).
		r.Telemetry.RecordProjectedRowsByFactKind(ctx, principal, rowsByKind)
		// CHAOS-4682 (§5.1 P2, standing order): the dual-table count and the
		// ADDITIONAL bytes the second table costs, so the CHAOS-4636 stage-3
		// response budget's 256KB ceiling is watched at scale rather than
		// assumed safe from this session's own one-off measurement.
		r.Telemetry.RecordDualTableFacts(ctx, principal, dualTableClaims, secondaryRowsBytes)
		// CHAOS-12587: which detail tables the claims carry, by name.
		if event := attachedDetailTables(claimedFacts, input.Facts.Facts); event.Claims > 0 {
			r.Telemetry.RecordDetailTablesAttached(ctx, principal, event)
		}
	}
	result := InvestigationResult{
		Status: draft.Status,
		// DirectJudgment and CurrentState are server-composed too, for the
		// same reason DeterministicAnswer is (see its comment below):
		// draft.DirectJudgment/draft.CurrentState (whatever prose the
		// model produced) are deliberately discarded. The contract has no
		// separate field labeled for raw model inference, so that prose
		// is dropped entirely rather than smuggled into a field a
		// consumer would reasonably read as validated (CHAOS-3755
		// adversarial review finding H2 -- prose could otherwise assert
		// the opposite of an already-validated claim, e.g. "on track"
		// prose next to a principal driver whose claimed fact says
		// release_ready=false).
		DirectJudgment:     composeDirectJudgment(draft, input.Graph),
		CurrentState:       composeCurrentState(SynthesisDraft{ClaimedFacts: claimedFacts, Drivers: draft.Drivers}),
		StrongestPressures: cloneSlice(draft.StrongestPressures),
		Drivers:            cloneSlice(draft.Drivers),
		RemainingWork:      cloneSlice(draft.RemainingWork),
		ReadinessGaps:      cloneSlice(draft.ReadinessGaps),
		Paths:              cloneSlice(input.Graph.Paths),
		Conflicts:          cloneSlice(draft.Conflicts),
		Limitations:        slices.DeleteFunc(cloneSlice(draft.Limitations), contractsv1.IsContextFabricOutcomeEvictionLimitation),
		EvidenceRefIDs:     cloneSlice(draft.EvidenceRefIDs),
		ClaimedFacts:       claimedFacts,
		Coverage:           MergeCoverage(principal.OrgID, input.Graph.Coverage, input.Facts.Coverage),
		// DeterministicAnswer is server-composed, not model-authored: it is
		// a pure function of the already-validated Status, Drivers, and
		// ClaimedFacts, computed after ValidateAgainst has passed. That is
		// the only reading of "deterministic" that can't itself introduce
		// a fresh, unchecked claim -- draft.DeterministicAnswer (whatever
		// prose the model produced) is deliberately discarded here.
		DeterministicAnswer: composeDeterministicAnswer(draft, input.Graph),
		Warnings:            cloneSlice(draft.Warnings),
		Versions: VersionSet{
			ServiceVersion:          nonEmptyVersion(r.Options.ServiceVersion, "unwired"),
			ContractVersion:         InvestigationResultSchemaV1,
			Backend:                 nonEmptyVersion(r.Options.Backend, "unwired"),
			BackendVersion:          strings.TrimSpace(r.Options.BackendVersion),
			ProjectionVersion:       nonEmptyVersion(r.Options.ProjectionVersion, "unwired"),
			QueryVersion:            nonEmptyVersion(r.Options.QueryVersion, "unwired"),
			InterpretationVersion:   nonEmptyVersion(receipt.SchemaVersion, "unwired"),
			SynthesisVersion:        synthesisVersionOf(receipt),
			SynthesisSource:         SynthesisSourceServer,
			CanonicalServiceVersion: nonEmptyVersion(r.Options.CanonicalServiceVersion, input.Facts.Version),
			// ModelIdentity (CHAOS-3782) names the provider and model that
			// produced THIS synthesis -- receipt.Provider/receipt.Model,
			// not receipt.ModelVersion (already captured above inside
			// SynthesisVersion). Answer reuse binds on this so a model
			// swap (even one that coincidentally shares a model_version
			// string) never reuses a result the new model never produced.
			ModelIdentity: nonEmptyVersion(modelIdentity(receipt.Provider, receipt.Model), "unwired"),
		},
	}
	// CHAOS-4690 Commit F (design §4.2): the coverage-disclosure guard
	// runs AFTER result is fully composed -- result.Coverage carries the
	// SAME merged, ordinal-DetailID-minted details the caller is about to
	// serve.
	//
	// CHAOS-4734: the guard's universe is explicitly the MODEL-FACING
	// detail_id set, never implicitly "whatever result.Coverage.Details
	// happens to be". Today the two are the SAME set -- nothing narrows
	// what synthesis is shown before this result is composed, and
	// modelFacingCoverageDetailIDs below is deliberately built from this
	// same result.Coverage.Details to keep that equivalence a byte-
	// identical no-op (see chaos4734_coverage_disclosure_guard_test.go's
	// no-op-today assertion). The day a narrower model-facing disclosure
	// projection ships, this is the one line that changes: pass THAT
	// projection's ids instead, and the guard starts catching a
	// canonical-but-unshown detail_id it cannot distinguish today.
	if bound != nil {
		var displaced int
		result.Limitations, displaced = appendBoundedLimitations(result.Limitations, []string{contractsv1.ContextFabricSynthesisInputBoundedLimitation})
		result.LimitationsDisplaced += displaced
		result.Coverage.Partial = true
		// Only a complete status is lowered: the answer was written from part
		// of the facts. A status already weaker than partial says more.
		if result.Status == InvestigationComplete {
			result.Status = InvestigationPartial
		}
	}
	if draft.ungroundedDropped > 0 {
		var displaced int
		result.Limitations, displaced = appendBoundedLimitations(result.Limitations, []string{contractsv1.ContextFabricUngroundedItemsDroppedLimitation})
		result.LimitationsDisplaced += displaced
		result.Coverage.Partial = true
		if recorder, ok := r.Telemetry.(ungroundedItemDropRecorder); ok {
			recorder.RecordUngroundedItemsDropped(ctx, principal, draft.ungroundedReasons)
		}
	}
	if failure != nil {
		result.Coverage.Partial = true
		result.CurrentState = composeFailureCurrentState(claimedFacts, failure.Class)
	}
	modelFacingCoverageDetailIDs := coverageDetailIDSet(result.Coverage.Details)
	outcome, violation := classifyCoverageDisclosures(draft, &result, modelFacingCoverageDetailIDs)
	if violation != "" {
		// Content-safe by construction, same discipline as
		// mergeCoverageDetails' own fail-open WARN above: org id and the
		// closed violation class only, never the model's own detail_id or
		// text (r2 F5's "content-safe by construction" rule applied to
		// this guard too).
		slog.Default().Warn("context_fabric: coverage disclosure guard discarded the model's whole disclosure set",
			"org_id", SanitizeLogAttr(principal.OrgID), "violation", SanitizeLogAttr(string(violation)))
	}
	if r.Telemetry != nil {
		phrased, total := coverageDisclosurePhrasedCount(result.Coverage.Details)
		r.Telemetry.RecordCoverageDisclosurePhrasing(ctx, principal, outcome, violation, phrased, total)
	}
	var serverDetails []CoverageDetail
	if bound != nil {
		serverDetails = append(serverDetails, bound.Details...)
	}
	if failure != nil {
		detail, err := newSynthesisModelFailureDetail(failure.Class)
		if err != nil {
			return InvestigationResult{}, err
		}
		if failure.Class == SynthesisFailureRejected {
			if class, ok := SynthesisRejectionClassOf(failure.cause); ok {
				detail.RejectionClass = class
			}
		}
		serverDetails = append(serverDetails, detail)
		for _, kind := range failure.withheldScoreKinds {
			serverDetails = append(serverDetails, newFactScoreWithheldDetail(kind))
		}
	}
	var alreadyDisclosed []FactKind
	if failure != nil {
		alreadyDisclosed = failure.withheldScoreKinds
	}
	for _, kind := range withheldKinds(append(slices.Clone(input.withheldScores), draft.scoresWithheld...)) {
		if !slices.Contains(alreadyDisclosed, kind) {
			serverDetails = append(serverDetails, newFactScoreWithheldDetail(kind))
		}
	}
	if !appendServerCoverageDetails(&result, serverDetails, principal.OrgID) && failure != nil {
		slog.Default().Error("context_fabric: model failure coverage detail not filed, the answer is recognised by its warning",
			"org_id", SanitizeLogAttr(principal.OrgID), "failure_class", SanitizeLogAttr(string(failure.Class)))
	}
	return result, nil
}

// CoverageDisclosureOutcome is the closed vocabulary
// EngineTelemetry.RecordCoverageDisclosurePhrasing reports (CHAOS-4690
// Commit F, design §4.2).
type CoverageDisclosureOutcome string

const (
	// CoverageDisclosurePhrased: every one of result.Coverage.Details
	// received a guard-verified Phrasing from this call's disclosure set.
	CoverageDisclosurePhrased CoverageDisclosureOutcome = "phrased"
	// CoverageDisclosurePartialAbsent: the guard applied a non-empty,
	// fully-valid disclosure set, but it named FEWER detail_ids than
	// result.Coverage.Details carries -- the model exercised its ruled
	// latitude to phrase SOME entries and leave others Label-only, which
	// is legitimate (design §4.1: "the model MAY write one plain-language
	// sentence" per entry, never must), not a guard failure.
	CoverageDisclosurePartialAbsent CoverageDisclosureOutcome = "partial_absent"
	// CoverageDisclosureRejectedByGuard: the model returned a
	// well-formed, decodable disclosure set, but at least one entry
	// violated ref closure, uniqueness, the text bound, or the digit ban
	// -- the WHOLE set was discarded, every detail ships Label-only.
	CoverageDisclosureRejectedByGuard CoverageDisclosureOutcome = "rejected_by_guard"
	// CoverageDisclosureDiscardedUndecodable: the model's raw
	// coverage_disclosures value was present but could not be unmarshalled
	// into []CoverageDisclosure (SynthesisDraft.CoverageDisclosuresUndecodable) --
	// distinct from CoverageDisclosureAbsent so an operator can tell
	// "the model tried and we could not read it" from "the model offered
	// nothing this call".
	CoverageDisclosureDiscardedUndecodable CoverageDisclosureOutcome = "discarded_undecodable"
	// CoverageDisclosureAbsent: the model omitted coverage_disclosures (or
	// sent an empty/null value) -- the ordinary, expected shape on a call
	// with nothing degrading to phrase, or a model that chose not to
	// phrase anything this turn.
	CoverageDisclosureAbsent CoverageDisclosureOutcome = "absent"
)

// CoverageDisclosureViolation is the closed vocabulary the guard-rejection
// WARN log line's "violation" attribute carries (CHAOS-4690 Commit F,
// design §4.2) -- content-safe by construction, same discipline as every
// other closed-enum-only log line in this file.
type CoverageDisclosureViolation string

const (
	// CoverageDisclosureViolationUnknownDetailID: a disclosure's detail_id
	// names no entry on result.Coverage.Details at all -- unknown to the
	// CANONICAL set, not merely to what the model was shown. The
	// ref-closure clause ("a disclosure must be traceable to the
	// structured reason it phrases", design §4.2).
	CoverageDisclosureViolationUnknownDetailID CoverageDisclosureViolation = "unknown_detail_id"
	// CoverageDisclosureViolationUnknownToModelFacingSet (CHAOS-4734): a
	// disclosure's detail_id names a REAL, canonical entry on
	// result.Coverage.Details, but one outside the model-facing id set
	// this call actually showed synthesis. Distinct from
	// UnknownDetailID because it is the more dangerous case: a model that
	// pattern-guesses a canonical-but-unshown id (ids are minted as
	// sequential cov-NN) cannot be told apart from one that genuinely read
	// it, unless the guard checks the model-facing set specifically. Both
	// violations land on the SAME whole-set-discard outcome
	// (rejected_by_guard) -- this is a diagnosis label, not a different
	// disposition.
	CoverageDisclosureViolationUnknownToModelFacingSet CoverageDisclosureViolation = "unknown_to_model_facing_set"
	// CoverageDisclosureViolationDuplicateDetailID: the same detail_id
	// appears more than once in one disclosure set.
	CoverageDisclosureViolationDuplicateDetailID CoverageDisclosureViolation = "duplicate_detail_id"
	// CoverageDisclosureViolationTextBound: a disclosure's Text is empty
	// after trimming, carries leading/trailing whitespace, or exceeds
	// contractsv1.ContextFabricCoverageDetailPhrasingMaxLength runes.
	CoverageDisclosureViolationTextBound CoverageDisclosureViolation = "text_bound"
	// CoverageDisclosureViolationDigitsForbidden: a disclosure's Text
	// carries a Unicode digit rune anywhere -- quantities are the
	// deterministic Label's job alone (design §4.1/r1 F5).
	CoverageDisclosureViolationDigitsForbidden CoverageDisclosureViolation = "digits_forbidden"
	// CoverageDisclosureViolationParseFailed: the raw subdocument itself
	// could not be unmarshalled (SynthesisDraft.CoverageDisclosuresUndecodable) --
	// reported through the SAME closed vocabulary as the guard's own
	// clauses so one log line shape covers both discard reasons.
	CoverageDisclosureViolationParseFailed CoverageDisclosureViolation = "parse_failed"
)

// classifyCoverageDisclosures is Synthesize's own dispatcher: it picks the
// discarded_undecodable outcome directly off SynthesisDraft's decode-layer
// flag (never re-derived here -- the parse either succeeded or it did not,
// and only genkitruntime's lenient parser can know which), and otherwise
// defers to applyCoverageDisclosures for the guard-clause classification
// against the ALREADY-composed result.
//
// modelFacingDetailIDs (CHAOS-4734) is passed straight through -- see
// applyCoverageDisclosures' own doc comment for what it must be.
func classifyCoverageDisclosures(draft SynthesisDraft, result *InvestigationResult, modelFacingDetailIDs map[string]struct{}) (CoverageDisclosureOutcome, CoverageDisclosureViolation) {
	if draft.CoverageDisclosuresUndecodable {
		return CoverageDisclosureDiscardedUndecodable, CoverageDisclosureViolationParseFailed
	}
	return applyCoverageDisclosures(result, draft.CoverageDisclosures, modelFacingDetailIDs)
}

// coverageDetailIDSet builds the id-membership set applyCoverageDisclosures
// checks a disclosure's DetailID against -- a plain helper so every caller
// derives it the same way rather than inlining a map literal per call site.
func coverageDetailIDSet(details []CoverageDetail) map[string]struct{} {
	ids := make(map[string]struct{}, len(details))
	for _, detail := range details {
		ids[detail.DetailID] = struct{}{}
	}
	return ids
}

// applyCoverageDisclosures is the CHAOS-4690 Commit F guard (design §4.2).
// It enforces, in order:
//
//  1. every disclosure's DetailID is in modelFacingDetailIDs -- CHAOS-4734's
//     ref-closure clause, corrected: "a disclosure must be traceable to a
//     structured reason the MODEL WAS ACTUALLY SHOWN", not merely to one
//     that exists somewhere in the canonical result. A detail_id absent
//     from modelFacingDetailIDs is REJECTED regardless of whether it also
//     names a real entry on result.Coverage.Details -- that split (canonical
//     but unshown vs. unknown everywhere) is diagnosed via violation, but
//     both are the same whole-set-discard disposition, because a model
//     cannot legitimately reference a detail it was never given, canonical
//     or not;
//  2. no DetailID repeats within the set;
//  3. Text is non-empty after trimming, trims to itself (no
//     leading/trailing whitespace), and is at most
//     contractsv1.ContextFabricCoverageDetailPhrasingMaxLength runes
//     (mirrors ContextFabricCoverageDetail.Validate's own Phrasing bound,
//     validate_context_fabric_result.go / context_fabric_coverage_detail.go);
//  4. Text carries no Unicode digit rune anywhere -- quantities are the
//     deterministic Label's job, never the model's.
//
// modelFacingDetailIDs MUST be a subset of result.Coverage.Details' own
// DetailIDs -- it is derived FROM that set (today, coverageDetailIDSet of
// the whole thing; after a narrower model-facing projection ships, of
// whatever subset synthesis was actually shown). indexByDetailID below
// still resolves against result.Coverage.Details, because accepting a
// disclosure only proves WHICH detail to write Phrasing onto -- it does not
// relax where that write is allowed to land.
//
// ANY violation on ANY entry discards the WHOLE set -- the same
// OfferPhraser discipline classifyOfferPhrasingDraft applies
// (chaos4171_offer_phrasing.go): a partially-trusted disclosure set is
// treated exactly like an untrusted one, never applied piecemeal. On a
// discard (or an empty/absent set), result is left completely unmodified;
// on success, survivors are written into their matching detail's Phrasing
// field, in place. Pure and side-effect-free beyond that in-place write --
// no logging, no telemetry -- so each clause is testable in isolation.
func applyCoverageDisclosures(result *InvestigationResult, disclosures []CoverageDisclosure, modelFacingDetailIDs map[string]struct{}) (CoverageDisclosureOutcome, CoverageDisclosureViolation) {
	if len(disclosures) == 0 {
		return CoverageDisclosureAbsent, ""
	}
	indexByDetailID := make(map[string]int, len(result.Coverage.Details))
	for i, detail := range result.Coverage.Details {
		indexByDetailID[detail.DetailID] = i
	}
	seen := make(map[string]struct{}, len(disclosures))
	targets := make([]int, 0, len(disclosures))
	for _, disclosure := range disclosures {
		idx, canonical := indexByDetailID[disclosure.DetailID]
		if !canonical {
			// Unknown everywhere -- not even a real canonical detail.
			return CoverageDisclosureRejectedByGuard, CoverageDisclosureViolationUnknownDetailID
		}
		if _, shown := modelFacingDetailIDs[disclosure.DetailID]; !shown {
			// CHAOS-4734: real, canonical, but the model was never shown
			// it -- the hallucinated-but-real reference this fix exists
			// to catch, distinct from "unknown everywhere" above.
			return CoverageDisclosureRejectedByGuard, CoverageDisclosureViolationUnknownToModelFacingSet
		}
		if _, duplicate := seen[disclosure.DetailID]; duplicate {
			return CoverageDisclosureRejectedByGuard, CoverageDisclosureViolationDuplicateDetailID
		}
		seen[disclosure.DetailID] = struct{}{}
		trimmed := strings.TrimSpace(disclosure.Text)
		if trimmed == "" || trimmed != disclosure.Text || utf8.RuneCountInString(disclosure.Text) > contractsv1.ContextFabricCoverageDetailPhrasingMaxLength {
			return CoverageDisclosureRejectedByGuard, CoverageDisclosureViolationTextBound
		}
		for _, r := range disclosure.Text {
			if unicode.IsDigit(r) {
				return CoverageDisclosureRejectedByGuard, CoverageDisclosureViolationDigitsForbidden
			}
		}
		targets = append(targets, idx)
	}
	for i, disclosure := range disclosures {
		result.Coverage.Details[targets[i]].Phrasing = disclosure.Text
	}
	if len(disclosures) < len(result.Coverage.Details) {
		return CoverageDisclosurePartialAbsent, ""
	}
	return CoverageDisclosurePhrased, ""
}

// coverageDisclosurePhrasedCount reports, from the result's own final
// Coverage.Details -- never from the model's disclosure count -- how many
// details actually carry a Phrasing and how many details exist in total.
// Reading it back off the result (rather than threading a count through
// applyCoverageDisclosures' return) means the reported number is always
// what the served answer actually contains, on every outcome including the
// three that apply nothing (rejected_by_guard, discarded_undecodable,
// absent), where phrased is always 0.
func coverageDisclosurePhrasedCount(details []CoverageDetail) (phrased, total int) {
	total = len(details)
	for _, detail := range details {
		if detail.Phrasing != "" {
			phrased++
		}
	}
	return phrased, total
}

// composeDirectJudgment/composeCurrentState/composeDeterministicAnswer's
// max lengths mirror ContextFabricInvestigationResult.Validate()'s Go-level
// bounds exactly (validate_context_fabric_result.go). A composer must never
// let a large number of drivers/claims grow a rendered field past its
// contract bound: that would turn a perfectly valid investigation into an
// ErrInvalidResult/500 at the very last step, for a reason entirely of
// ACR's own making (CHAOS-3755 adversarial review finding M4) -- so every
// composer truncates itself, at a sentence boundary with an explicit
// elision marker, rather than ever producing an oversized field.
// Derived from the contract registry, never copied. These composers used to
// hold their own 8000/16000 while writes accepted 4000/12000, so a valid
// synthesis could compose a field the validator then rejected (codex
// round-7 F2). One source of truth removes the possibility.
const (
	directJudgmentMaxLength      = contractsv1.ContextFabricDirectJudgmentMaxLength
	currentStateMaxLength        = contractsv1.ContextFabricCurrentStateMaxLength
	deterministicAnswerMaxLength = contractsv1.ContextFabricDeterministicAnswerMaxLength
)

// truncateAtSentenceBoundary shortens text to at most maxRunes runes,
// preferring to cut at the last '.' or ';' within budget so the elision
// marker doesn't land mid-sentence, and always appends an explicit marker
// so truncation is visible to a reader/consumer rather than silent.
func truncateAtSentenceBoundary(text string, maxRunes int) string {
	runes := []rune(text)
	if len(runes) <= maxRunes {
		return text
	}
	const marker = " […truncated]"
	markerRunes := []rune(marker)
	budget := maxRunes - len(markerRunes)
	if budget < 0 {
		budget = 0
	}
	truncated := runes[:budget]
	for i := len(truncated) - 1; i >= 0; i-- {
		if truncated[i] == '.' || truncated[i] == ';' {
			truncated = truncated[:i+1]
			break
		}
	}
	return strings.TrimSpace(string(truncated)) + marker
}

// composeDirectJudgment renders DirectJudgment server-side, for the same
// reason composeDeterministicAnswer exists: draft.DirectJudgment (model
// prose) is never read. Distinct from composeDeterministicAnswer in
// content, not just name -- this is the short judgment sentence alone,
// without the trailing claimed-fact restatement DeterministicAnswer adds.
func composeDirectJudgment(draft SynthesisDraft, graph GraphContext) string {
	return composeDirectJudgmentFrom(draft.Status, draft.Drivers, graph.Cohort, graph.Resolution)
}

// composeDirectJudgmentFrom is composeDirectJudgment's body, taking the
// three values it actually reads instead of the draft that carries them.
//
// Split out for CHAOS-4098, which must RE-render this field after the
// engine overrides a synthesized status (see applySynthesisStatusOverride):
// the engine holds an already-composed InvestigationResult, never the
// SynthesisDraft, and the result's Drivers are the draft's Drivers copied
// verbatim (Synthesize above), so the same rendering is reachable from
// both sides. A wrapper rather than a copy: one definition of what this
// field says means an override cannot render it differently from the
// original composition, which is the whole point of recomposing rather
// than patching the leading sentence.
func composeDirectJudgmentFrom(status InvestigationStatus, drivers []DriverJudgment, cohort *Cohort, resolution SubjectResolution) string {
	return truncateAtSentenceBoundary(composeLeadProse(status, drivers, cohort, resolution, "Principal driver: "), directJudgmentMaxLength)
}

// composeCurrentState renders CurrentState server-side from validated
// ClaimedFacts only -- the "current" observed values a claim restates. See
// composeDeterministicAnswer's doc comment for why model prose
// (draft.CurrentState) is never read here.
//
// CHAOS-11600: a derived value (a judged score, a model-categorized theme share,
// a computed claim) is not an observation, so it is listed apart, in a clause
// that says so, never under "Current observed values".
func composeCurrentState(draft SynthesisDraft) string {
	observed, derived := splitDerivedClaims(draft.ClaimedFacts)
	claims, derivedSentences := claimedFactSentences(observed), claimedFactSentences(derived)
	if len(claims) == 0 && len(derivedSentences) == 0 {
		return "No canonical facts were observed to describe the current state."
	}
	var parts []string
	if len(claims) > 0 {
		parts = append(parts, "Current observed values: "+strings.Join(claims, "; ")+".")
	}
	if len(derivedSentences) > 0 {
		parts = append(parts, derivedValuesClause(derivedSentences))
	}
	text := strings.Join(parts, " ")
	if qualified := qualifiedDriverCategories(draft.Drivers); len(qualified) > 0 {
		// CHAOS-12286: plain words, not a completeness word. The legacy
		// prefix is restated on stored answers (legacyLimitedReadPrefix).
		text += limitedReadPrefix + strings.Join(qualified, "; ") + "."
	}
	return truncateAtSentenceBoundary(text, currentStateMaxLength)
}

// composeDeterministicAnswer renders DeterministicAnswer server-side from
// already-validated structured fields only (Status, principal Drivers) --
// see the call site's comment for why. It never reads
// draft.DirectJudgment/CurrentState/DeterministicAnswer (unvalidated
// model prose).
//
// CHAOS-4699: this used to also append a "Canonical facts: k=v; k=v." raw
// sentence list built from ClaimedFacts. Removed under the standing
// language principle (chris 2026-08-31 13:35, CHAOS-4690): deterministic
// lead prose composes the status floor only; the facts already live in
// their own structured fields (ClaimedFacts) and in composeCurrentState's
// one canonical statement -- restating them here was pure duplication in
// internal-ish k=v vocabulary, not new information. The cohort path's
// equivalent duplication (CHAOS-4580/CHAOS-4636) was removed the same way.
// ClaimedFacts is still validated against canonical facts by
// ValidateAgainst before this ever runs, so nothing here can diverge from
// a canonical value -- there's just no longer a reason to restate it in
// this field too.
func composeDeterministicAnswer(draft SynthesisDraft, graph GraphContext) string {
	return composeDeterministicAnswerFrom(draft.Status, draft.Drivers, draft.ClaimedFacts, graph.Cohort, graph.Resolution)
}

// composeDeterministicAnswerFrom is composeDeterministicAnswer's body.
// Same split, same reason, as composeDirectJudgmentFrom above -- see that
// function's doc comment.
//
// claims is accepted but deliberately unread (see composeDeterministicAnswer's
// doc comment) -- kept as a parameter rather than dropped so every existing
// call site (the CHAOS-4098 status-override recompose, tests deriving an
// expected value from this same renderer) keeps calling the shared
// renderer with the same arguments composeDeterministicAnswer itself
// passes, instead of each caller needing to know which fields this
// renderer currently reads.
func composeDeterministicAnswerFrom(status InvestigationStatus, drivers []DriverJudgment, _ []ClaimedFact, cohort *Cohort, resolution SubjectResolution) string {
	return truncateAtSentenceBoundary(composeLeadProse(status, drivers, cohort, resolution, "Principal driver(s): "), deterministicAnswerMaxLength)
}

// composeLeadProse composes a lead prose field quick answer first (chris
// 2026-10-30: "always lean towards whatever the quick answer is with details
// afterwards"). For an answer (complete, partial, degraded) with a principal
// driver, the field opens with the quick answer -- the first principal driver
// in answer order (principalDriversInAnswerOrder) -- then states the status
// sentence, then, when detailsLabel is set, the other principal drivers. Every
// other status keeps the status sentence first: there is no answer to lead with.
//
// It adds no display language of its own (CHAOS-4690): the quick answer is a
// served driver title, and the status sentence and the details label are the
// ones these fields already carried. A complete answer has no status sentence
// (CHAOS-12286), so with no principal driver it composes nothing.
func composeLeadProse(status InvestigationStatus, drivers []DriverJudgment, cohort *Cohort, resolution SubjectResolution, detailsLabel string) string {
	ordered := leadDriversFor(drivers, cohort)
	parts := make([]string, 0, 3)
	if len(ordered) > 0 && statusAnswers(status) {
		parts = append(parts, leadDriverSentence(ordered[0]))
		ordered = ordered[1:]
	}
	if sentence := statusSentence(status, resolution); sentence != "" {
		parts = append(parts, sentence)
	}
	if detailsLabel != "" && len(ordered) > 0 {
		parts = append(parts, detailsLabel+strings.Join(principalDriverTitles(ordered), "; ")+".")
	}
	return strings.TrimSpace(strings.Join(parts, " "))
}

// recomposeLeadProseForStatus recomposes both lead prose fields after the
// served status changed from `from` to result.Status, keeping what the server
// composed around them: the count and period sentences that lead the head
// (leadWithCountSentence), and the narrated-cohort form that states no driver
// list. Recomposing from the drivers alone dropped the count of a counting
// answer and gave a narrated cohort its driver list back.
func recomposeLeadProseForStatus(result *InvestigationResult, from InvestigationStatus) {
	// A stored head is read in the current words first, so it matches what
	// `from` composes now (CHAOS-12289).
	*result = restateLegacySourceStateLabels(*result)
	fallback := leadProseFallback(result.CurrentState)
	result.DirectJudgment = recomposeLeadField(result.DirectJudgment, fallback, from, result.Status, result.Drivers, result.Cohort, result.SubjectResolution, "Principal driver: ", directJudgmentMaxLength)
	result.DeterministicAnswer = recomposeLeadField(result.DeterministicAnswer, fallback, from, result.Status, result.Drivers, result.Cohort, result.SubjectResolution, "Principal driver(s): ", deterministicAnswerMaxLength)
	// A recomposed complete head with nothing else in it is filled from
	// current_state by restateServedStatusHead, which every floored answer
	// reaches before it is validated: the assembly's settle (fresh) or the
	// completeness authority's apply step (every serving point).
}

// recomposeLeadField finds which composition head is (with the details label,
// or the narrated-cohort form without it), keeps the sentences the server put
// before it, and composes the same form for the new status. A head that is
// neither form is composed afresh with the label, as before.
//
// CHAOS-12286: the head is first read as `from` composes it now. A stored
// head's legacy status sentence is restated to `from`'s current one (none,
// for complete), and a head that is only current_state's fallback sentence is
// read as empty. A complete head with no principal driver composes nothing
// (old is ""), so what the server put there -- the count -- is all kept, and
// the new status's sentence is stated after it: the composer's own order.
func recomposeLeadField(head, fallback string, from, to InvestigationStatus, drivers []DriverJudgment, cohort *Cohort, resolution SubjectResolution, label string, maxRunes int) string {
	if recomposed, ok := recomposeComposedLead(head, fallback, from, to, drivers, cohort, resolution, label, maxRunes); ok {
		return recomposed
	}
	return truncateAtSentenceBoundary(composeLeadProse(to, drivers, cohort, resolution, label), maxRunes)
}

// recomposeComposedLead is recomposeLeadField for a head that is one of the
// composition forms of `from`; ok is false for any other head, which it leaves
// to its caller.
//
// A complete answer with no principal driver composes nothing (old is ""), so
// no suffix marks its head as composed. It is a composition only when what is
// left is the server's own lead sentences (count and period sentences,
// serverLeadSentencesOnly) or nothing; any other head -- prose the server did
// not write -- is not, and its caller composes afresh or leaves it alone, as
// for any unrecognized head.
func recomposeComposedLead(head, fallback string, from, to InvestigationStatus, drivers []DriverJudgment, cohort *Cohort, resolution SubjectResolution, label string, maxRunes int) (string, bool) {
	head = restateHeadSentence(head, statusSentence(from, resolution), quickAnswerOf(drivers, cohort), maxRunes)
	head = withoutLeadProseFallback(head, fallback)
	for _, form := range []string{label, ""} {
		old := truncateAtSentenceBoundary(composeLeadProse(from, drivers, cohort, resolution, form), maxRunes)
		if old == "" && !serverLeadSentencesOnly(head) {
			continue
		}
		if old != "" && head != old && !strings.HasSuffix(head, " "+old) {
			continue
		}
		lead := strings.TrimSpace(strings.TrimSuffix(head, old))
		return leadWithCountSentence(truncateAtSentenceBoundary(composeLeadProse(to, drivers, cohort, resolution, form), maxRunes), lead, maxRunes), true
	}
	return head, false
}

// statusAnswers reports whether a status serves an answer a quick answer can
// lead.
func statusAnswers(status InvestigationStatus) bool {
	return status == InvestigationComplete || status == InvestigationPartial || status == InvestigationDegraded
}

// leadDriverSentence states one driver's title as the opening sentence: its
// source state qualifier inside the sentence, one closing period.
func leadDriverSentence(driver DriverJudgment) string {
	title := strings.TrimSpace(driver.Title)
	qualifier := driverSourceStateQualifier(driver.SourceState)
	if qualifier != "" {
		title = strings.TrimRight(title, ".")
	}
	sentence := title + qualifier
	if !strings.HasSuffix(sentence, ".") && !strings.HasSuffix(sentence, "?") && !strings.HasSuffix(sentence, "!") {
		sentence += "."
	}
	return sentence
}

// leadDriversFor is the drivers a lead states. A cohort ranked by a measure
// other than the one asked (JudgmentMismatch, CHAOS-13069) states none: its
// top driver answers the ranking's measure, so the lead is the status
// sentence (CHAOS-4690: no new display language).
func leadDriversFor(drivers []DriverJudgment, cohort *Cohort) []DriverJudgment {
	if cohort != nil && cohort.JudgmentMismatch {
		return nil
	}
	return principalDriversInAnswerOrder(drivers, cohort)
}

// principalDriversInAnswerOrder is the order lead prose states principal
// drivers in: the quick answer first, the details after. Never by driver id.
//
//  1. Drivers the engine ranked (Rank > 0), by rank. The engine states a rank
//     only where it built the answer itself: the project status drivers (the
//     open items first) and the team blocker drivers.
//  2. For a cohort whose ranking ran, the drivers about its top member
//     (attention rank 1), in served order: the quick answer to a ranking or an
//     ownership question is about the member that ranks first.
//  3. Every other principal driver, in served order: the order the synthesis
//     stated them in.
//
// A driver with an empty title states nothing and is left out.
func principalDriversInAnswerOrder(drivers []DriverJudgment, cohort *Cohort) []DriverJudgment {
	ordered := make([]DriverJudgment, 0, len(drivers))
	for _, driver := range drivers {
		if driver.Standing == DriverPrincipal && strings.TrimSpace(driver.Title) != "" {
			ordered = append(ordered, driver)
		}
	}
	top := topRankedCohortMembers(cohort)
	class := func(driver DriverJudgment) int {
		switch {
		case driver.Rank > 0:
			return 0
		case driverAffectsAny(driver, top):
			return 1
		}
		return 2
	}
	sort.SliceStable(ordered, func(i, j int) bool {
		left, right := class(ordered[i]), class(ordered[j])
		if left != right {
			return left < right
		}
		return left == 0 && ordered[i].Rank < ordered[j].Rank
	})
	return ordered
}

// topRankedCohortMembers are the members of attention rank 1 of a cohort whose
// ranking ran; none for a cohort that was not ranked.
func topRankedCohortMembers(cohort *Cohort) []SubjectRef {
	if cohort == nil {
		return nil
	}
	var top []SubjectRef
	for _, member := range cohort.Members {
		if member.RankingComputed && member.AttentionRank == 1 {
			top = append(top, member.Subject)
		}
	}
	return top
}

func driverAffectsAny(driver DriverJudgment, subjects []SubjectRef) bool {
	for _, affected := range driver.AffectedSubjects {
		for _, subject := range subjects {
			if affected.Kind == subject.Kind && affected.CanonicalID == subject.CanonicalID {
				return true
			}
		}
	}
	return false
}

// statusSentence renders the one-sentence status prose every composed
// answer field opens with.
//
// It takes the RESOLUTION, not a derived flag, because no_match is not one
// state (CHAOS-3810 codex rounds 1-2). Three separate defects came from
// rendering one fixed sentence for it:
//
//   - round-1 P2: "no subject could be resolved" was rendered while
//     candidates sat in the same payload;
//   - round-2 F1: the replacement said "more than one authorized subject
//     matched", which is false for a single uncommitted candidate -- one
//     weak candidate that misses the 0.72 gate reaches exactly this path;
//   - round-2 F2: with a COMMITTED subject the absence sentence is false
//     twice over. no_match with committed subjects is contract-legal and
//     shipped: the acceptance corpus's own no-data case
//     (TestAcceptanceNoDataProducesNoMatchNotAnError) commits a subject,
//     reads facts that return no rows, and takes no_match with the
//     limitation "No canonical data was observed for this subject." No
//     validator couples the status to subject_resolution (the enum check in
//     validate_context_fabric_helpers.go and ValidateAgainst are the only
//     constraints), and the JSON Schema's enum carries no coupling either.
//     So no_match means "nothing to answer with", NOT "no subject was
//     found", and the prose has to say which one happened.
//
// Passing the resolution rather than a bool is deliberate: every derived
// flag so far has been the thing that went stale when a new case appeared.
//
// It states no CAUSE in any branch. The engine's terminal path knows the
// cause (the caller disallowed clarification) and says so in its own
// limitation; a model-authored no_match may have any number of reasons, and
// asserting one here would be a guess.
//
// CHAOS-12286: the answer branches never restate the status in its machine
// word (chris 2026-10-31: a person is never shown ACR's own status or
// completeness word; web shows this sentence verbatim above its status pill).
// partial and degraded say what was limited; complete states nothing, and
// composeLeadProse then leads with the next sentence (an empty head falls back
// to current_state's first sentence, servedLeadField). The texts these branches
// wrote before are in legacyModelPathStatusSentences, for stored answers.
func statusSentence(status InvestigationStatus, resolution SubjectResolution) string {
	switch status {
	case InvestigationComplete:
		return ""
	case InvestigationPartial:
		return "Some canonical or graph coverage was unavailable."
	case InvestigationDegraded:
		return "Coverage was limited."
	case InvestigationClarificationRequired:
		return "Clarification is required before this question can be answered."
	case InvestigationNoMatch:
		switch {
		case len(resolution.Committed) > 0:
			// Count-NEUTRAL, deliberately. Committing more than one subject
			// is routine rather than exotic: FinalizeExactResolution commits
			// EVERY resolved caller hint, so two subject hints produce two
			// committed subjects, and the phase-3 fast path does the same for
			// multiple receipt-derived hints. A singular "the subject" would
			// have been the round-2 F1 plurality defect reintroduced on the
			// branch that fixed F2 -- and a fourth pair of singular/plural
			// constants would only grow a constant census that is already
			// long enough to be its own hazard.
			return "This question's subjects were resolved, but no canonical data was found to answer it."
		case len(resolution.InactiveHints) > 0:
			return "The team named in this question is inactive, so no canonical data was read for it."
		case len(resolution.Candidates) > 0 && contractsv1.IsContextFabricCensusAbsenceLimitation(resolution.CensusLimitation),
			len(resolution.Candidates) == 1 && resolution.CensusLimitation != "":
			// CHAOS-12467: the limitation says how many match. "One" would not agree.
			// CHAOS-12498: a complete zero. No candidate here holds the handle.
			return "No single subject could be confirmed for this question; what could be listed is in this result."
		case len(resolution.Candidates) == 1:
			return "One authorized subject matched this question but could not be confirmed as its subject; that candidate is listed in this result."
		case len(resolution.Candidates) > 1:
			return "No single subject could be confirmed for this question: more than one authorized subject matched, and the matching candidates are listed in this result."
		default:
			return "No investigation subject could be resolved for this question."
		}
	default:
		return "This investigation could not produce a complete answer."
	}
}

// principalDriverTitles states each driver's title with its source state
// qualifier, in the order given.
func principalDriverTitles(drivers []DriverJudgment) []string {
	titles := make([]string, 0, len(drivers))
	for _, driver := range drivers {
		if title := strings.TrimSpace(driver.Title); title != "" {
			titles = append(titles, title+driverSourceStateQualifier(driver.SourceState))
		}
	}
	return titles
}

func claimedFactSentences(claims []ClaimedFact) []string {
	sorted := append([]ClaimedFact(nil), claims...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].ClaimID < sorted[j].ClaimID })
	// CHAOS-6564: one sentence per distinct kind.field=value, naming every
	// subject that carries it, in first-seen (ClaimID) order.
	sentences := make([]string, 0, len(sorted))
	index := make(map[string]int, len(sorted))
	subjects := make([][]string, 0, len(sorted))
	heads := make([]string, 0, len(sorted))
	type shownClaim struct {
		claim ClaimedFact
		head  string
	}
	shownClaims := make([]shownClaim, 0, len(sorted))
	kindsByHead := map[string]map[FactKind]struct{}{}
	for _, claim := range sorted {
		display, shown := scalarDisplayString(claim.Field, claim.Value)
		if claim.Value.Null && len(claim.Rows) > 0 {
			// CHAOS-12951: a table claim's null scalar is not an observation; its rows are.
			display, shown = tableRowsDisplay(len(claim.Rows)), true
		}
		if !shown {
			continue
		}
		head := fmt.Sprintf("%s: %s", contractsv1.ContextFabricFactFieldNoun(claim.Field), display)
		if kindsByHead[head] == nil {
			kindsByHead[head] = map[FactKind]struct{}{}
		}
		kindsByHead[head][claim.Kind] = struct{}{}
		shownClaims = append(shownClaims, shownClaim{claim: claim, head: head})
	}
	for _, shown := range shownClaims {
		claim, head := shown.claim, shown.head
		if len(kindsByHead[head]) > 1 {
			head = strings.ReplaceAll(string(claim.Kind), "_", " ") + " " + head
		}
		key := string(claim.Kind) + "|" + head
		i, ok := index[key]
		if !ok {
			i = len(heads)
			index[key] = i
			heads = append(heads, head)
			subjects = append(subjects, nil)
		}
		subjects[i] = append(subjects[i], claim.Subject.Label)
	}
	for i, head := range heads {
		sentences = append(sentences, head+" ("+strings.Join(subjects[i], ", ")+")")
	}
	return sentences
}

func tableRowsDisplay(n int) string {
	if n == 1 {
		return "1 row"
	}
	return strconv.Itoa(n) + " rows"
}

func scalarDisplayString(field string, v ScalarValue) (string, bool) {
	switch {
	case v.String != nil:
		return contractsv1.ContextFabricDisplayString(field, *v.String)
	case v.Integer != nil:
		return strconv.FormatInt(*v.Integer, 10), true
	case v.Number != nil:
		return contractsv1.ContextFabricDisplayNumber(*v.Number), true
	case v.Boolean != nil:
		return strconv.FormatBool(*v.Boolean), true
	case v.Null:
		return "null", true
	default:
		return "", true
	}
}

// receiptRecordTimeout bounds the detached receipt write; a var so tests can shorten it.
var receiptRecordTimeout = 5 * time.Second

func recordModelReceipt(ctx context.Context, principal storage.Principal, sink ModelReceiptSink, receipt ModelExecutionReceipt) error {
	if receipt.Operation == "" {
		return nil
	}
	// The tokens were spent whether or not the receipt is valid or stored.
	meterModelUsage(ctx, receipt)
	if err := receipt.Validate(); err != nil {
		return fmt.Errorf("%w: model receipt: %w", ErrModelReceiptUnrecorded, err)
	}
	// Canonicalize the closed-vocabulary field at the SINK, not merely
	// validate it. Validate() above proves membership; it cannot replace
	// the value, because it takes a value receiver and its job is to
	// accept or reject. Without this line a caller could assemble a string
	// with the same TEXT as a vocabulary member out of model output,
	// assign it to the exported field, pass the membership check, and have
	// its own string persisted verbatim -- validating a tainted value and
	// then using the tainted value, which is precisely the shape the
	// canonical table's own doc comment says is a real distinction rather
	// than a cosmetic one. Assigning the table's constant makes "the
	// durable artifact holds a compile-time constant" a property the
	// compiler and CodeQL can both see, instead of one that holds only as
	// long as the check and the use stay in sync.
	//
	// Sink-side and unconditional, the same defence-in-depth posture
	// safeLogRequestID takes on the decision line: the production path
	// already assigns from the canonicalizing accessor, so this changes
	// nothing today and costs nothing, and it protects any future caller
	// that reaches this sink without going through that path. Empty stays
	// empty -- CanonicalContextFabric... maps a non-member to
	// "unclassified", so the guard is applied only when a value is present.
	if receipt.InterpretationRejectionReason != "" {
		receipt.InterpretationRejectionReason = contractsv1.CanonicalContextFabricInterpretationRejectionReason(receipt.InterpretationRejectionReason)
	}
	if sink == nil {
		return nil
	}
	// The receipt is the audit record of a call the caller may already have
	// abandoned, so the write must not die with the caller's context. It runs
	// detached from the caller's cancellation, bounded so a stuck sink cannot
	// hold the caller's return.
	sinkCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), receiptRecordTimeout)
	defer cancel()
	if err := sink.RecordModelExecution(sinkCtx, principal, receipt); err != nil {
		return fmt.Errorf("%w: %w: record model receipt: %w", ErrModelReceiptUnrecorded, ErrModelReceiptSinkUnavailable, err)
	}
	return nil
}

// MergeCoverage is the SINGLE pure coverage normalizer (CHAOS-4690 §3.4),
// shared by BOTH merge call sites: this package's own Synthesize (above)
// and genkitruntime's synthesis-input composition
// (genkitruntime.synthesisInputFromDomain / BuildSynthesisPrompt) route the
// SAME two coverage groups through this one function, so their merged
// Sources/DegradedReasons/Details and minted DetailIDs can never
// independently drift between the result the caller stores and the input
// the model actually saw.
//
// orgID is used ONLY for the fail-open reconcile WARN log below -- never
// for merge semantics, which are a pure function of groups alone. Callers
// with no authenticated principal in scope (genkitruntime.BuildSynthesisPrompt's
// prompt-preview path) pass "".
func MergeCoverage(orgID string, groups ...Coverage) Coverage {
	bySource := make(map[string]SourceObservation)
	degraded := make(map[string]struct{})
	partial := false
	var allDetails []CoverageDetail
	for _, group := range groups {
		partial = partial || group.Partial
		for _, source := range group.Sources {
			if current, ok := bySource[source.Source]; !ok || sourceStatePriority(source.State) > sourceStatePriority(current.State) {
				bySource[source.Source] = source
			}
		}
		for _, reason := range group.DegradedReasons {
			degraded[reason] = struct{}{}
		}
		allDetails = append(allDetails, group.Details...)
	}
	sources := make([]SourceObservation, 0, len(bySource))
	for _, source := range bySource {
		sources = append(sources, source)
	}
	sort.Slice(sources, func(i, j int) bool { return sources[i].Source < sources[j].Source })
	// CHAOS-4690 item 4: every merged source chip carries its display
	// label, stamped from the contracts registry AFTER the priority merge
	// above -- the label describes whichever observation actually won.
	for i := range sources {
		sources[i].Label = contractsv1.ContextFabricSourceObservationLabel(sources[i].Source)
		sources[i].StateLabel = contractsv1.ContextFabricSourceStateLabel(sources[i].State)
	}
	// reasons: today's dedupe map ordered by the machine kind key then the
	// served text (degradedSortKeys), so a label edit never reorders them --
	// the golden anchor this ticket must never move. Computed independently
	// of allDetails below, so a defect on the structured half can never
	// touch the field every existing consumer already parses.
	reasons := make([]string, 0, len(degraded))
	for reason := range degraded {
		reasons = append(reasons, reason)
	}
	sortKeys := degradedSortKeys(allDetails)
	sort.Slice(reasons, func(i, j int) bool {
		ki, kj := degradedSortKey(sortKeys, reasons[i]), degradedSortKey(sortKeys, reasons[j])
		if ki != kj {
			return ki < kj
		}
		return reasons[i] < reasons[j]
	})

	return Coverage{
		Sources: sources, Partial: partial || len(reasons) > 0, DegradedReasons: reasons,
		Details: mergeCoverageDetails(allDetails, reasons, orgID),
	}
}

// mergeCoverageDetails is MergeCoverage's own Details half (design §3.4):
// concatenate, sort/dedupe each half separately, RECONCILE the degrading
// half's derived Raw sequence against the ALREADY-COMPUTED reasons
// (MergeCoverage's own golden-anchor computation above, never recomputed
// here), and mint final ordinal ids over the reconciled order.
//
// Fail-open, never fail-closed: a mismatch (a group carried a
// DegradedReasons entry with no paired detail -- a legacy test double, or a
// future producer bug) drops the WHOLE Details array rather than ship a
// structured surface the write-path validator would 500 the investigation
// over (validateCoverageDetails' own 1:1 pairing requirement). The legacy
// degraded_reasons[] computed by the caller is completely unaffected
// either way -- this function can only ever narrow Details, never widen or
// alter reasons.
func mergeCoverageDetails(all []CoverageDetail, reasons []string, orgID string) []CoverageDetail {
	var degrading, nonDegrading []CoverageDetail
	for _, d := range all {
		if d.Degrading {
			degrading = append(degrading, d)
		} else {
			nonDegrading = append(nonDegrading, d)
		}
	}
	sortKeys := degradedSortKeys(degrading)
	sort.SliceStable(degrading, func(i, j int) bool {
		ki, kj := degradedSortKey(sortKeys, degrading[i].Raw), degradedSortKey(sortKeys, degrading[j].Raw)
		if ki != kj {
			return ki < kj
		}
		return degrading[i].Raw < degrading[j].Raw
	})
	degrading = dedupeCoverageDetailsByRaw(degrading)
	sort.SliceStable(nonDegrading, func(i, j int) bool {
		if nonDegrading[i].Source != nonDegrading[j].Source {
			return nonDegrading[i].Source < nonDegrading[j].Source
		}
		if nonDegrading[i].Code != nonDegrading[j].Code {
			return nonDegrading[i].Code < nonDegrading[j].Code
		}
		if nonDegrading[i].Raw != nonDegrading[j].Raw {
			return nonDegrading[i].Raw < nonDegrading[j].Raw
		}
		// The rest of the dedupe key, so the order of rows the key now keeps
		// apart is deterministic too, not the order they arrived in.
		if nonDegrading[i].FactKind != nonDegrading[j].FactKind {
			return nonDegrading[i].FactKind < nonDegrading[j].FactKind
		}
		if nonDegrading[i].OriginKind != nonDegrading[j].OriginKind {
			return nonDegrading[i].OriginKind < nonDegrading[j].OriginKind
		}
		return nonDegrading[i].SourceState < nonDegrading[j].SourceState
	})
	nonDegrading = dedupeCoverageDetailsBySourceCodeRaw(nonDegrading)

	derived := make([]string, 0, len(degrading))
	for _, d := range degrading {
		derived = append(derived, d.Raw)
	}
	if !equalStringSlices(derived, reasons) {
		// Content-safe by construction: org id and two counts, never a
		// segment/reason string (engine.go:251's telemetry contract applies
		// equally to a diagnostic log line -- this fires from a runtime
		// package too, genkitruntime, which has no access to the engine's
		// own EngineTelemetry sink).
		slog.Default().Warn("context_fabric: coverage detail derivation did not reconcile with degraded_reasons, dropping structured details",
			"org_id", SanitizeLogAttr(orgID), "degrading_details", len(derived), "degraded_reasons", len(reasons))
		return nil
	}

	merged := make([]CoverageDetail, 0, len(degrading)+len(nonDegrading))
	merged = append(merged, degrading...)
	merged = append(merged, nonDegrading...)
	if len(merged) == 0 {
		return nil
	}
	for i := range merged {
		merged[i].DetailID = fmt.Sprintf("cov-%02d", i+1)
	}
	return merged
}

// degradedSortKeys maps a fact detail's served Raw to the order key it has
// always sorted under: the machine kind key in front of the same sentence. A
// fact entry is SERVED with the plain kind label in front, so sorting by the
// served text would reorder served output whenever a label is edited.
func degradedSortKeys(details []CoverageDetail) map[string]string {
	keys := map[string]string{}
	for _, d := range details {
		if !d.Degrading || d.FactKind == "" {
			continue
		}
		prefix := factKindPrefix(FactKind(d.FactKind)) + ": "
		if rest, ok := strings.CutPrefix(d.Raw, prefix); ok {
			keys[d.Raw] = string(d.FactKind) + ": " + rest
		}
	}
	return keys
}

func degradedSortKey(keys map[string]string, raw string) string {
	if key, ok := keys[raw]; ok {
		return key
	}
	return raw
}

func dedupeCoverageDetailsByRaw(details []CoverageDetail) []CoverageDetail {
	if len(details) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(details))
	out := make([]CoverageDetail, 0, len(details))
	for _, d := range details {
		if _, ok := seen[d.Raw]; ok {
			continue
		}
		seen[d.Raw] = struct{}{}
		out = append(out, d)
	}
	return out
}

func dedupeCoverageDetailsBySourceCodeRaw(details []CoverageDetail) []CoverageDetail {
	if len(details) == 0 {
		return nil
	}
	// The key is the detail's IDENTITY, not just its text. Source, code and
	// raw alone collapsed two rows that say different things about one
	// source -- the same kind read for two populations, or the same scope gap
	// reached from two origin kinds -- into whichever sorted first, and the
	// served document lost the other silently. Kind, state and origin kind
	// are the fields such rows differ in.
	type key struct{ source, code, raw, factKind, sourceState, originKind string }
	seen := make(map[key]struct{}, len(details))
	out := make([]CoverageDetail, 0, len(details))
	for _, d := range details {
		k := key{d.Source, string(d.Code), d.Raw, string(d.FactKind), string(d.SourceState), string(d.OriginKind)}
		if _, ok := seen[k]; ok {
			continue
		}
		seen[k] = struct{}{}
		out = append(out, d)
	}
	return out
}

func equalStringSlices(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func sourceStatePriority(state SourceState) int {
	switch state {
	case SourceUnauthorized:
		return 9
	case SourceUnavailable:
		return 8
	case SourceConflicted:
		return 7
	case SourceTruncated:
		return 6
	case SourceStale:
		return 5
	case SourceUnconfigured:
		return 4
	case SourceNoData:
		return 3
	case SourceNotApplicable:
		return 2
	case SourceAvailable:
		return 1
	default:
		return 0
	}
}

// synthesisSubjects is the allow-set ValidateAgainst checks every
// model-referenced subject against.
//
// THE RULE, stated once here because three separate widenings have now been
// argued case by case: a subject is citable iff the investigation COMMITTED
// to it as part of the answer's own scope -- committed resolution, cohort
// members, cohort GROUPS, path nodes, canonical fact subjects, and the
// engine's own driver candidates. Every one of those is engine-minted, so
// admitting them widens nothing the model could forge; that is the same
// reasoning CHAOS-4522's cohort-evidence widening records a few dozen lines
// up in ValidateAgainst.
//
// The deliberate EXCLUSION is Resolution.Candidates: an unresolved
// alternative is shown to the model for disambiguation, and a driver
// asserting something about a candidate the investigation never committed
// to would present a resolution that did not happen. Candidates stay out,
// and synthesisPayloadSubjects below is what makes that exclusion
// observable rather than silent.
//
// The GROUPS branch is the CHAOS-4962 defect. A grouped cohort's group
// entity -- the team in "project statuses for each team" -- lives only in
// Cohort.Groups[].Subject (see ContextFabricCohortGroup.Subject's own doc
// comment: "the group entity itself (the team), not one of its members").
// The whole cohort, groups included, is serialized into the synthesis
// payload, so the model was shown each team, asked a question whose subject
// IS the teams, and had every driver about one rejected here. That was 14
// of the 27 grouped synthesis rejections in the rig log and appeared on no
// other family. The DRIVER CANDIDATES branch is the same class: the engine
// hands the model its own candidate drivers, and answer_reuse_degrade
// already serves those verbatim as the answer's Drivers, so their subjects
// were servable by ACR and uncitable by the model at the same time.
func synthesisSubjects(input SynthesisInput) map[string]struct{} {
	result := make(map[string]struct{})
	forEachCitableSynthesisSubject(input, func(subject SubjectRef) {
		result[subjectKeyForModel(subject)] = struct{}{}
	})
	return result
}

// forEachCitableSynthesisSubject visits every subject the investigation
// COMMITTED to, once per occurrence, in the published order. It is the ONE
// definition of the admission set: synthesisSubjects derives the allow-set
// from it and canonicalSubjectLabels derives the label bindings from it.
//
// WHY ONE WALK RATHER THAN TWO LISTS. Admitting a subject and binding its
// label are two halves of one decision, and the branch has now split them
// three times -- each time by adding a source to one list and not the other.
// Groups were caught before merge; EDGE ENDPOINTS were not: they were
// admitted to the allow-set and left out of canonicalSubjectLabels, so
// requireBoundLabel (which only fires for an id it already has a binding
// for) never ran on them and a model could cite a real, in-bounds endpoint
// under an arbitrary FALSE label -- CHAOS-3755 H3 reopened, found by
// adversarial review rather than by the guard written for exactly this.
//
// Fixing the instance would have left the class: the NEXT source added to
// one list and not the other reopens it again. So the two lists are gone.
// A source added here is admitted and bound in the same edit, and there is
// no second site at which to forget. TestEveryAdmittedSynthesisSubjectIsLabelBound
// pins the property; TestSubjectAdmissionAndLabelBindingShareOneWalk pins
// the structure, so a future edit cannot quietly reintroduce a private
// enumeration in either consumer.
//
// Resolution.Candidates and Cohort.Exclusions are NOT here on purpose --
// they are shown-but-uncitable (see synthesisUncitableShownSubjects) and
// binding without admitting is the safe direction, handled by
// canonicalSubjectLabels itself.
func forEachCitableSynthesisSubject(input SynthesisInput, visit func(SubjectRef)) {
	forEachCitableAnchorOrMember(input.Graph.Resolution.Committed, input.Graph.Cohort, visit)
	if input.Graph.Cohort != nil {
		// CHAOS-4962: the group entity -- the team in "project statuses for
		// each team" -- lives only in Cohort.Groups[].Subject and was
		// admitted by nothing, which is the defect this branch exists to fix.
		for _, group := range input.Graph.Cohort.Groups {
			visit(group.Subject)
		}
	}
	for _, path := range input.Graph.Paths {
		for _, node := range path.Nodes {
			visit(node)
		}
		// An edge's endpoints are the same engine-minted path structure its
		// nodes are: the investigation committed to them by building the
		// edge, and the payload serializes them.
		for _, edge := range path.Edges {
			visit(edge.From)
			visit(edge.To)
		}
	}
	for _, fact := range input.Facts.Facts {
		visit(fact.Subject)
	}
	for _, candidate := range input.Graph.DriverCandidates {
		for _, subject := range candidate.AffectedSubjects {
			visit(subject)
		}
	}
}

// synthesisUncitableShownSubjects is every subject the payload SHOWS the
// model that is deliberately NOT citable. Both entries are policy, not
// oversight, and each needs its reason stated here:
//
//   - Resolution.Candidates: an unresolved alternative, offered for
//     disambiguation. A driver asserting something about a candidate the
//     investigation never committed to presents a resolution that did not
//     happen.
//   - Cohort.Exclusions: a subject the cohort explicitly REMOVED, carrying
//     the reason it was removed (ContextFabricCohortExclusion). Citing one
//     asserts a membership the engine denied.
//
// Keeping this list separate from the allow-set is what lets a rejection say
// "shown, and uncitable on purpose" rather than collapsing that into the
// same signal as "shown, and we should have admitted it" -- which is a real
// distinction, because only the second is an ACR defect.
func synthesisUncitableShownSubjects(input SynthesisInput) map[string]struct{} {
	result := make(map[string]struct{})
	for _, candidate := range input.Graph.Resolution.Candidates {
		result[subjectKeyForModel(candidate.Subject)] = struct{}{}
	}
	if input.Graph.Cohort != nil {
		for _, exclusion := range input.Graph.Cohort.Exclusions {
			result[subjectKeyForModel(exclusion.Subject)] = struct{}{}
		}
	}
	// PRECEDENCE: citable wins. The census is keyed by (kind, id) and so
	// cannot remember which ROLE an occurrence came from; a subject appearing
	// in two roles would otherwise be judged by whichever list happened to
	// contain it. A subject the investigation COMMITTED to -- a committed
	// resolution subject, a cohort member, a group, a path node, a fact
	// subject -- stays citable even if it also appears as a candidate or an
	// exclusion. Those entries say "not resolved" and "not a member of this
	// cohort"; neither says "may not be discussed", and revoking a committed
	// subject on that basis refuses a subject the answer is genuinely about.
	for key := range synthesisSubjects(input) {
		delete(result, key)
	}
	return result
}

// synthesisSubjectScopeBasisUnavailable is the basis reported when the census
// could not be taken. A function rather than a bare constant so every caller
// routes through one place if that policy ever changes.
func synthesisSubjectScopeBasisUnavailable() SynthesisSubjectScopeBasis {
	return SubjectScopeBasisUnavailable
}

// synthesisPayloadSubjects is every subject the synthesis PAYLOAD serializes
// to the model, taken from the SERIALIZED FORM by shape rather than from a
// hand-written list of paths.
//
// Two hand enumerations preceded this and both were incomplete, each caught by
// a separate adversarial round. The first derived the payload set from the
// allow-set, so it was structurally blind to anything the allow-set omitted --
// and Cohort.Exclusions was omitted by both. The second enumerated sources
// explicitly and still missed relationship-edge endpoints, which are subjects
// the payload carries and the list did not name. The lesson is not "enumerate
// harder": a census maintained by hand alongside a serializer it does not
// share a definition with will drift again, and each drift produces the exact
// false telemetry this field exists to prevent -- blaming the model for citing
// something we showed it.
//
// So this walks the marshalled JSON and collects every object carrying both
// "kind" and "canonical_id" -- the SubjectRef shape. Edge endpoints, cohort
// exclusions, commit-decision digests and anything added later are all found
// by shape, with no list to keep in sync.
//
// RESIDUAL, stated precisely because the previous two versions understated
// theirs: what stays hand-maintained is the set of TOP-LEVEL payload members
// below, which must mirror genkitruntime.synthesisInput. That is a far more
// stable and reviewable surface than a list of nested subject paths -- a new
// top-level member is a visible change to the serializer, whereas a new nested
// SubjectRef is not -- but it is not nothing, and it is the remaining way this
// can drift.
//
// It returns ok=false when the payload cannot be marshalled. Callers must then
// report NO basis at all rather than defaulting: an empty census would
// classify every rejected subject as "absent", which is the model-blaming
// answer, and asserting that on the strength of a failed measurement is
// exactly the shape this file's telemetry exists to stop.
func synthesisPayloadSubjects(input SynthesisInput) (map[string]struct{}, bool) {
	decoded, ok := synthesisPayloadDecoded(input)
	if !ok {
		return nil, false
	}
	result := make(map[string]struct{})
	collectSubjectShapedValues(decoded, result)
	return result, true
}

// collectSubjectShapedValues walks a decoded JSON tree and records every
// object that carries both a string "kind" and a string "canonical_id".
//
// It keys by the SAME composite the allow-set uses (kind + id), so a subject
// found here and a subject admitted there are comparable. Matching on shape
// rather than on field path is the whole point: it cannot miss a nesting it
// was never told about.
func collectSubjectShapedValues(node any, into map[string]struct{}) {
	switch value := node.(type) {
	case map[string]any:
		kind, kindOK := value["kind"].(string)
		canonicalID, idOK := value["canonical_id"].(string)
		if kindOK && idOK && canonicalID != "" {
			into[string(SubjectKind(kind))+"\x00"+canonicalID] = struct{}{}
		}
		for _, child := range value {
			collectSubjectShapedValues(child, into)
		}
	case []any:
		for _, child := range value {
			collectSubjectShapedValues(child, into)
		}
	}
}

// synthesisSubjectScopeBasis classifies a subject a subject-scope rule just
// rejected, for telemetry only -- it never changes the decision.
func synthesisSubjectScopeBasis(subject SubjectRef, payload, uncitable map[string]struct{}) SynthesisSubjectScopeBasis {
	key := subjectKeyForModel(subject)
	if _, shown := payload[key]; !shown {
		return SubjectScopeAbsentFromPayload
	}
	if _, policy := uncitable[key]; policy {
		return SubjectScopeShownUncitableByPolicy
	}
	return SubjectScopeShownShouldBeCitable
}

// cloneSlice returns an independent copy of values. Unlike
// append([]T(nil), values...), it always returns a non-nil slice -- even
// when values is empty or nil -- because the public InvestigationResult
// validator rejects a nil collection outright (see
// internal/contracts/v1/validate_context_fabric_result.go), and an ordinary
// draft with no conflicts, limitations, or warnings must still validate.
func cloneSlice[T any](values []T) []T {
	cloned := make([]T, len(values))
	copy(cloned, values)
	return cloned
}

func subjectKeyForModel(subject SubjectRef) string {
	return string(subject.Kind) + "\x00" + subject.CanonicalID
}

// unwiredVersion is the placeholder of a version nothing on the turn
// supplied.
const unwiredVersion = "unwired"

func nonEmptyVersion(primary, fallback string) string {
	if value := strings.TrimSpace(primary); value != "" {
		return value
	}
	if value := strings.TrimSpace(fallback); value != "" {
		return value
	}
	return unwiredVersion
}

// modelIdentity combines a receipt's provider and model into the single
// opaque token VersionSet.ModelIdentity carries (CHAOS-3782). Either half
// missing yields an empty string, which nonEmptyVersion then falls back to
// "unwired" for -- matching every other VersionSet field's convention.
func modelIdentity(provider, model string) string {
	provider = strings.TrimSpace(provider)
	model = strings.TrimSpace(model)
	if provider == "" || model == "" {
		return ""
	}
	return provider + "/" + model
}

func DigestModelValue(value []byte) string {
	sum := sha256.Sum256(value)
	return hex.EncodeToString(sum[:])
}

func callDeadlineOf(callCtx context.Context, reserveFired bool) time.Time {
	if !reserveFired {
		return time.Time{}
	}
	deadline, _ := callCtx.Deadline()
	return deadline
}

// derivationTolerance is the fixed absolute tolerance a float derivation is
// compared with. Integer sums and differences over integer inputs are exact.
const derivationTolerance = 1e-9

// groundDerivedClaim grounds a derived claim: every input must name a
// supplied fact of the claim's Subject whose named field is a number, and the
// claimed value must equal the stated operation over them, in order.
func groundDerivedClaim(facts []CanonicalFact, claim ClaimedFact, key string) claimGroundingOutcome {
	floats := make([]float64, 0, len(claim.DerivedFrom))
	ints := make([]int64, 0, len(claim.DerivedFrom))
	allInt := true
	for _, input := range claim.DerivedFrom {
		found := false
		for _, fact := range facts {
			if fact.ID == "" || fact.ID != input.FactID || subjectKeyForModel(fact.Subject) != key {
				continue
			}
			value, present := fact.Fields[input.Field]
			switch {
			case !present:
			case value.Integer != nil:
				ints = append(ints, *value.Integer)
				floats = append(floats, float64(*value.Integer))
				found = true
			case value.Number != nil && !math.IsNaN(*value.Number) && !math.IsInf(*value.Number, 0):
				allInt = false
				floats = append(floats, *value.Number)
				found = true
			}
			break
		}
		if !found {
			return claimDerivationInputUnknown
		}
	}
	if len(floats) != len(claim.DerivedFrom) {
		return claimDerivationInputUnknown
	}
	if allInt && claim.Operation != contractsv1.ContextFabricDerivationRatio {
		// Integer inputs under sum or difference have an exact integer
		// result whatever numeric type the claim states it in; a result
		// that does not fit int64 is never reproducible.
		var want int64
		switch claim.Operation {
		case contractsv1.ContextFabricDerivationSum:
			for _, v := range ints {
				next := want + v
				if (v > 0 && next < want) || (v < 0 && next > want) {
					return claimDerivationValueMismatch
				}
				want = next
			}
		case contractsv1.ContextFabricDerivationDifference:
			want = ints[0] - ints[1]
			if (ints[1] > 0 && want > ints[0]) || (ints[1] < 0 && want < ints[0]) {
				return claimDerivationValueMismatch
			}
		default:
			return claimDerivationValueMismatch
		}
		switch {
		case claim.Value.Integer != nil:
			if *claim.Value.Integer == want {
				return claimGrounded
			}
		case claim.Value.Number != nil:
			// A number states an exact integer result only when it is that
			// integer: the float of want must round-trip back to want.
			claimed := *claim.Value.Number
			if claimed == float64(want) && int64(claimed) == want {
				return claimGrounded
			}
		}
		return claimDerivationValueMismatch
	}
	var claimed float64
	switch {
	case claim.Value.Integer != nil:
		claimed = float64(*claim.Value.Integer)
	case claim.Value.Number != nil:
		claimed = *claim.Value.Number
	default:
		return claimDerivationValueMismatch
	}
	var want float64
	switch claim.Operation {
	case contractsv1.ContextFabricDerivationSum:
		for _, v := range floats {
			want += v
		}
	case contractsv1.ContextFabricDerivationDifference:
		want = floats[0] - floats[1]
	case contractsv1.ContextFabricDerivationRatio:
		if floats[1] == 0 {
			return claimDerivationValueMismatch
		}
		want = floats[0] / floats[1]
	default:
		return claimDerivationValueMismatch
	}
	if math.IsNaN(want) || math.IsInf(want, 0) || math.Abs(claimed-want) > derivationTolerance {
		return claimDerivationValueMismatch
	}
	return claimGrounded
}

// termlessScopeMemberKindOnly returns the member kind the model stated when
// the refusal is exactly I5 no_anchor_terms on a children_of_scope whose
// anchor terms are empty (not blank) and nothing else is wrong with the
// frame: the same frame with one placeholder anchor term validates. Empty
// otherwise. Decided from the model's own emitted frame only.
func termlessScopeMemberKindOnly(receipt ModelExecutionReceipt, proposed QuestionFrame, emittedShape InvestigationShape, result FrameValidationResult) SubjectKind {
	expression := proposed.SubjectExpression
	if result.Outcome != FrameValidationOutcomeRefusedInvalid ||
		result.Failure.Invariant != FrameInvariantI5 || result.Failure.Detail != FrameFailureNoAnchorTerms ||
		expression.Kind != SubjectExpressionChildrenOfScope || expression.Scoped == nil || len(expression.Scoped.AnchorTerms) != 0 {
		return ""
	}
	scoped := *expression.Scoped
	scoped.AnchorTerms = []string{"placeholder"}
	probe := proposed
	probe.SubjectExpression.Scoped = &scoped
	if !validateAgainstInterpretation(receipt, probe, emittedShape).Outcome.Accepted() {
		return ""
	}
	return scoped.MemberKind
}
