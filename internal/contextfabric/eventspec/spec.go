// Package eventspec is the ONE canonical declaration authority for every
// production decision-event line this repository emits. CHAOS-5515 (thread
// C of the CHAOS-5513 observability contract) establishes it with the first
// two piloted events; later tickets in the same chain (CHAOS-5516..5520)
// register the rest of the emission population here as each seam migrates.
// Nothing outside this file may declare a second, competing list of a line's
// keys, types, or vocabulary -- a producer's own doc comment MAY explain WHY
// a field exists, but the shape it emits is owned here.
//
// This package declares; internal/contextfabric/eventspec/certify asserts
// against production output; the zz_generated.go / schema.json artefacts in
// this directory are DERIVED from the declarations below by Generate() and
// are never hand-edited (regen_test.go pins that byte-for-byte).
package eventspec

import (
	"github.com/full-chaos/dev-health-acr/internal/auth"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/directread/gatevocab"
	contractsv1 "github.com/full-chaos/dev-health-acr/internal/contracts/v1"
	"strings"
)

// tokenStrings converts one of this repository's many closed-vocabulary
// arrays (a fixed-size array of a ~string type, exactly what every
// contextfabric/contracts-v1 "XVocabulary() [N]X" accessor returns) into
// this package's own ClosedVocabulary shape, in the array's own declared
// order. It never retypes a vocabulary member -- every value still comes
// from the ONE array the producer package declares -- so a member added
// there reaches a field's ClosedVocabulary without a second, independently
// typed list here. Mirrors contextfabric's own unexported tokenStrings,
// which the producer side already uses for the same purpose.
func tokenStrings[T ~string](values []T) []string {
	out := make([]string, len(values))
	for i, v := range values {
		out[i] = string(v)
	}
	return out
}

//go:generate go run ./gen

// Level is the production slog level a variant is required to emit at.
type Level string

const (
	LevelInfo  Level = "info"
	LevelWarn  Level = "warn"
	LevelError Level = "error"
	LevelDebug Level = "debug"
)

// Multiplicity states how many lines of a variant a single scoped pass may
// produce. It is part of the declaration, not a convention left to the
// producer, because "how many lines" is exactly what a collection-proof leg
// (A5) has to check an unexplained deficit against.
type Multiplicity string

const (
	// MultiplicityExactlyOnePerPass: every pass that reaches this variant's
	// trigger produces exactly one line. A pass that reaches the trigger and
	// produces zero, or more than one, is a defect in the producer, not a
	// legitimate zero.
	MultiplicityExactlyOnePerPass Multiplicity = "exactly_one_per_pass"
	// MultiplicityZeroOrOnePerPass: a pass produces at most one line, and its
	// absence is a measured "did not apply" only when the sibling summary
	// line the variant is bounded against explicitly says so (see each
	// event's BoundedAggregation).
	MultiplicityZeroOrOnePerPass Multiplicity = "zero_or_one_per_pass"
	// MultiplicityExactlyOnePerRequest (r3 fix): exactly one line per
	// resolveSubjects CALL, never per internal pass -- the event has NO
	// "pass" field at all, because the concept does not apply to it (it
	// folds every pass the call ran into one line, emitted once after the
	// call returns). Round r2's own finding: DecisionSummary was declared
	// MultiplicityExactlyOnePerPass while actually being per-REQUEST with
	// no pass field, and an executable consistency check (certify's own
	// TestEveryEventsMultiplicityAgreesWithWhetherItDeclaresAPassField)
	// failed against that mismatch. This is the pass-less member the two
	// pass-bearing ones were missing: MultiplicityExactlyOnePerPass and
	// MultiplicityZeroOrOnePerPass now REQUIRE a declared "pass" field
	// (enforced by the same consistency check), and this one requires the
	// opposite.
	//
	// THE SCOPE IS THE EVENT'S OWN Attribution, NOT THE WORD "REQUEST".
	// certify.Certify gathers the lines of one ATTEMPT -- every declared
	// Attribution field -- and refuses more than one line in that attempt.
	// An event attributed by "request_id" alone therefore does mean one line
	// per call; an event whose Attribution is compound means one line per
	// compound scope, and a call that runs that scope twice legitimately
	// carries two lines. AnswerDisplay ("request_id", "surface") and
	// AnchorBindingTransition ("org_id", "result_id", "site") are the
	// compound cases: each of their extra Attribution fields is the
	// discriminator a reader joins on, and each is a required field with a
	// closed vocabulary where one is enumerable.
	MultiplicityExactlyOnePerRequest Multiplicity = "exactly_one_per_request"
	// MultiplicityZeroOrOnePerRequest (CHAOS-5517): the request-scoped
	// sibling of MultiplicityZeroOrOnePerPass -- a line produced at most
	// once per resolveSubjects CALL, gated behind its own trigger
	// condition, with NO "pass" field (the mechanism it discloses runs at
	// most once per call, never once per internal re-decision pass, so a
	// pass identity would be meaningless on it -- the same "no pass
	// concept applies" reasoning MultiplicityExactlyOnePerRequest already
	// carries, just for the zero-or-one shape). CertifyAbsent accepts this
	// multiplicity the same way it accepts ZeroOrOnePerPass, scoped by
	// Attribution alone (never "pass", which this multiplicity forbids).
	MultiplicityZeroOrOnePerRequest Multiplicity = "zero_or_one_per_request"
	// MultiplicityZeroOrManyPerRequest: a request writes the line once per
	// occurrence of a read that can run more than once (no "pass" and no
	// "index" or "total" on the line), bounded by Event.MaxLinesPerScope.
	// Certify validates every line in scope, refuses a scope over the
	// bound, and requires Want to single out exactly one line.
	MultiplicityZeroOrManyPerRequest Multiplicity = "zero_or_many_per_request"
	// MultiplicityBoundedManyPerPass (CHAOS-5517): a scope (request, or
	// request+pass for an event that also declares "pass") may carry ANY
	// number of lines, 0..N, where N is a cardinality some other part of
	// the system bounds (a term list's length, a retrieval pool's size, a
	// fixed enumerated list) -- clause 1's own "bounded aggregation" is
	// what makes this a specification concern rather than an unbounded
	// free-for-all. The bound is carried ON THE LINES, never only in
	// BoundedAggregation's prose (chris's engineering ruling, 2026-09-11):
	// every event of this multiplicity declares two required int fields,
	// "index" (1-based position within its own scope) and "total" (the
	// scope's own declared cardinality, the SAME value on every line in
	// that scope) -- certify.Certify asserts every line in scope agrees on
	// "total", that "index" covers exactly 1..total with no gap or
	// duplicate, and that the observed line count equals "total". A scope
	// with zero lines needs no such check (there is nothing to disagree)
	// and CERTIFIES trivially -- this multiplicity's whole point is that
	// 0..N are all legitimate shapes, so Certify never refuses an empty
	// scope the way it refuses ExactlyOnePerPass/ExactlyOnePerRequest's
	// own emptiness. Certify.Assertion.Want must additionally carry
	// "index" (which of the scope's own lines is being value-asserted),
	// the same role "pass" plays for a pass-keyed at-most-one event.
	// Whether a BoundedManyPerPass event ALSO declares "pass" is decided
	// PER EVENT (unlike every other Multiplicity value, whose pass-field
	// requirement is fixed): an event emitted once per internal
	// re-decision pass (corroboration/offer_pool/decision/
	// reserved_kind_admitted's own per-candidate lines) declares "pass"
	// and is grouped by (request_id, pass); an event emitted once per
	// resolveSubjects CALL regardless of internal passes (search's own
	// per-term lines, and the rest) declares no "pass" and is grouped by
	// request_id alone.
	MultiplicityBoundedManyPerPass Multiplicity = "bounded_many_per_pass"
)

// FieldPresence states whether a field is written on every line of its
// variant (explicit zero, never omitted) or only under a declared, testable
// applicability condition. There is no third state: absence must never
// substitute for a measured zero (clause 3).
type FieldPresence string

const (
	// PresenceRequired: present on every line, every pass, with an explicit
	// zero/empty value when nothing applies. A field marked required that a
	// producer omits is a defect, not a legitimate absence.
	PresenceRequired FieldPresence = "required"
	// PresenceConditional: present only when Field.Applicability holds; the
	// condition is stated in prose on the field and is checked by the
	// producer's own tests, not inferred from absence.
	PresenceConditional FieldPresence = "conditional"
)

// FieldType is the JSON shape a field's value takes on the emitted line.
type FieldType string

const (
	FieldString      FieldType = "string"
	FieldInt         FieldType = "int"
	FieldStringSlice FieldType = "string_slice"
	FieldObjectSlice FieldType = "object_slice"
	// FieldBool (CHAOS-5516): PR1's two piloted events had no native
	// boolean field, so this type did not exist until decision_summary's
	// own migration needed one (offered_under_window_gate,
	// offer_pool_emptied_by_exclusion).
	FieldBool FieldType = "bool"
	// FieldFloat (CHAOS-5517): every event before Corroboration carried
	// only integer/enum/bool/string measurements -- a candidate's
	// confidence score is this specification's first genuinely fractional
	// production value, so FieldInt's own "reject any non-whole number"
	// rule (round r3's own fractional-value fix) cannot apply to it. A
	// FieldFloat value is still refused for null/wrong-scalar-type/absent
	// exactly like FieldInt; the ONLY difference is that a fractional JSON
	// number is the EXPECTED shape here, not a defect.
	FieldFloat FieldType = "float"
	// FieldObject (CHAOS-5465 M2): a slog.Group renders as ONE nested JSON
	// object under its own key, and until this type existed the
	// specification could not describe one -- a group key certified as
	// "undeclared" however carefully its contents were built. It is
	// deliberately NOT an opaque blob: an object field declares its MEMBER
	// fields in Field.Fields, exactly one level deep and never recursive, and
	// the certifier walks them with the same validateFields pass a top-level
	// field set gets. Every member therefore keeps its own declared type,
	// presence and closed vocabulary, and an undeclared member key inside the
	// group fails certification like an undeclared top-level key.
	FieldObject FieldType = "object"
	// FieldCountMap (CHAOS-5520): a JSON object whose every value is a whole
	// number count and whose KEYS are data (a signal family, an outcome, an
	// attribution source), rendered from a Go map[string]int. FieldObject
	// cannot describe it: an object field declares each member, and a
	// count-by-key map has no fixed member list. ClosedVocabulary, when set,
	// lists the only keys the map may carry (an empty map carries none);
	// when nil the key set is open and is owned by the producer's own tests.
	// Nullable says the producer leaves the Go map nil when nothing was
	// counted, which slog renders as JSON null; a Nullable field accepts null
	// and a field that is not Nullable refuses it.
	FieldCountMap FieldType = "count_map"
	// FieldIntSlice: a JSON array of whole numbers (a Go []int or []int64),
	// such as the slot positions a comparison bound. MaxItems bounds it as it
	// bounds the other slices.
	FieldIntSlice FieldType = "int_slice"
)

// Field is one key on one event variant's emitted line.
type Field struct {
	// Key is the JSON key exactly as slog writes it (the log line's own
	// vocabulary -- this package does not rename what production emits).
	Key      string
	Type     FieldType
	Presence FieldPresence
	// ClosedVocabulary lists every value this field may take, when the field
	// is a closed vocabulary. Nil means the field's value space is open
	// (e.g. a subject-kind token drawn from contextfabric.SubjectKind, or a
	// free identifier) and is NOT asserted exhaustively by this package.
	ClosedVocabulary []string
	// Applicability documents, in one sentence, the testable condition under
	// which a PresenceConditional field is written. Empty for a required
	// field.
	Applicability string
	// Fields describes an object_slice field's own per-element shape, or an
	// object field's own MEMBER shape (one level, never recursive). Empty for
	// every other Type.
	Fields []Field
	// MaxItems, when positive, bounds a slice field: the certifier refuses a
	// line whose string_slice or object_slice carries more elements.
	MaxItems int
	// MaxInt, when set, bounds an int field from above: the certifier refuses
	// a line whose value exceeds it.
	MaxInt *int
	// JoinedMembers (FieldString only), when non-empty, declares the string a
	// sorted, unique, comma-joined list of members of this set; the empty
	// string is the empty list.
	JoinedMembers []string
	// Pattern (FieldString only), when set, is an anchored regular expression
	// the value must match; PatternExample is a value that matches it.
	Pattern        string
	PatternExample string
	// Nullable (FieldCountMap and FieldStringSlice only) says the field may
	// carry JSON null: the producer leaves the map or slice nil when nothing
	// was counted or listed.
	Nullable bool
	// RequiredWhen (CHAOS-12519), when set, makes a PresenceConditional field
	// required on every line where the sibling field named by Key carries one
	// of Values: the certifier then refuses such a line that omits this field.
	// Nil leaves the field's usual conditional rule, which the certifier does
	// not check for absence.
	RequiredWhen *RequiredWhen
}

// RequiredWhen names the sibling value that makes a conditional field
// mandatory. Key is a sibling field of the same line (or element).
type RequiredWhen struct {
	Key    string
	Values []string
}

// semanticStateGroupFields is the MEMBER shape of a persisted-reading group.
// carried_state and fresh_state render through the same producer
// (contextfabric.semanticStateLogGroup), so they declare the SAME members --
// one list, referenced twice, never two lists that can drift.
//
// Only `present` is required: an absent snapshot renders present=false and
// nothing else, which is a different fact from a snapshot whose every member
// is zero.
var semanticStateGroupFields = []Field{
	{Key: "present", Type: FieldBool, Presence: PresenceRequired},
	{Key: "format_version", Type: FieldString, Presence: PresenceConditional, Applicability: "written when present=true"},
	{Key: "family", Type: FieldString, Presence: PresenceConditional, Applicability: "written when present=true"},
	{Key: "family_source", Type: FieldString, Presence: PresenceConditional, Applicability: "written when present=true"},
	{Key: "family_table_version", Type: FieldString, Presence: PresenceConditional, Applicability: "written when present=true"},
	{Key: "group_kind", Type: FieldString, Presence: PresenceConditional, Applicability: "written when present=true"},
	{Key: "narrowing_basis", Type: FieldString, Presence: PresenceConditional, Applicability: "written when present=true"},
	{Key: "scope_anchor_kind", Type: FieldString, Presence: PresenceConditional, Applicability: "written when present=true"},
	{Key: "scope_anchor_kind_source", Type: FieldString, Presence: PresenceConditional, Applicability: "written when present=true; none unless the kind was derived from the one committed subject"},
	{Key: "scope_anchor_term_present", Type: FieldBool, Presence: PresenceConditional, Applicability: "written when present=true; the term itself is corpus text and is never published"},
	{Key: "frame_present", Type: FieldBool, Presence: PresenceConditional, Applicability: "written when present=true"},
	{Key: "frame_version", Type: FieldString, Presence: PresenceConditional, Applicability: "written when present=true"},
	{Key: "subject_expression_kind", Type: FieldString, Presence: PresenceConditional, Applicability: "written when present=true"},
	{Key: "subject_member_kind", Type: FieldString, Presence: PresenceConditional, Applicability: "written when present=true"},
	{Key: "subject_member_qualifier", Type: FieldString, Presence: PresenceConditional, Applicability: "written when present=true"},
	{Key: "subject_group_kind", Type: FieldString, Presence: PresenceConditional, Applicability: "written when present=true"},
	{Key: "subject_expected_kind", Type: FieldString, Presence: PresenceConditional, Applicability: "written when present=true"},
	{Key: "operands", Type: FieldStringSlice, Presence: PresenceConditional, Applicability: "written when present=true"},
	{Key: "retrieval_term_count", Type: FieldInt, Presence: PresenceConditional, Applicability: "written when present=true; the terms themselves are corpus text and are never published"},
	{Key: "goals", Type: FieldStringSlice, Presence: PresenceConditional, Applicability: "written when present=true"},
	{Key: "temporal", Type: FieldString, Presence: PresenceConditional, Applicability: "written when present=true"},
	{Key: "emphasis", Type: FieldStringSlice, Presence: PresenceConditional, Applicability: "written when present=true"},
	{Key: "dimensions", Type: FieldStringSlice, Presence: PresenceConditional, Applicability: "written when present=true"},
	{Key: "obligations", Type: FieldStringSlice, Presence: PresenceConditional, Applicability: "written when present=true"},
	{Key: "widened_obligations", Type: FieldStringSlice, Presence: PresenceConditional, Applicability: "written when present=true"},
	{Key: "emitted_shape", Type: FieldString, Presence: PresenceConditional, Applicability: "written when present=true"},
	{Key: "gate", Type: FieldString, Presence: PresenceConditional, Applicability: "written when present=true"},
	{Key: "roles", Type: FieldStringSlice, Presence: PresenceConditional, Applicability: "written when present=true"},
	{Key: "requirements_declared", Type: FieldBool, Presence: PresenceConditional, Applicability: "written when present=true"},
	{Key: "requirement_count", Type: FieldInt, Presence: PresenceConditional, Applicability: "written when present=true"},
	{Key: "requirements", Type: FieldStringSlice, Presence: PresenceConditional, Applicability: "written when present=true"},
	{Key: "requirement_derivation_version", Type: FieldString, Presence: PresenceConditional, Applicability: "written when present=true"},
	{Key: "request_identity_version", Type: FieldString, Presence: PresenceConditional, Applicability: "written when present=true; the recipe that produced the digest, empty on a snapshot written before one existed"},
	{Key: "request_identity_digest", Type: FieldString, Presence: PresenceConditional, Applicability: "written when present=true; a hash, never the inputs it was taken over"},
	{Key: "extension_members", Type: FieldStringSlice, Presence: PresenceConditional, Applicability: "written when present=true; the names of the snapshot's extension members, sorted, empty when none; never their values"},
}

// Event is one canonical, named production log line: its identity, every
// variant's field set, its production level, how many lines one scoped pass
// may produce, which fields jointly attribute a line to its owning scope and
// attempt, and how its own volume stays bounded.
type Event struct {
	// ID is this event's stable identity in the specification, independent
	// of the msg string a future PR may need to change.
	ID string
	// Msg is the exact slog msg this variant is emitted under today -- the
	// line's identity on the wire, and what the certification runner (A2)
	// locates a line by.
	Msg          string
	Level        Level
	Multiplicity Multiplicity
	// Attribution lists the field keys that jointly make one emitted line
	// uniquely attributable to the scope and attempt that produced it.
	Attribution []string
	Fields      []Field
	// MaxLinesPerScope bounds the lines one scope may carry for
	// MultiplicityZeroOrManyPerRequest; zero for every other multiplicity.
	MaxLinesPerScope int
	// UnboundedReason states why a MultiplicityZeroOrManyPerRequest event has
	// no MaxLinesPerScope: the certifier cannot count it per scope because the
	// number of lines follows a quantity the request does not fix (the reads a
	// provider makes, the teams a read covers). Exactly one of the two is
	// declared, and the events that declare this one are pinned by name in
	// unbounded_events_test.go, so an unbounded event is a reviewed exemption,
	// never a default.
	UnboundedReason string
	// BoundedAggregation documents, in one sentence, what keeps this
	// variant's own line volume bounded per pass (a fixed cap, "at most one
	// per pass", etc.) -- the aggregation clause 1 requires this
	// specification to own.
	BoundedAggregation string
	// RequiredOnlyConstruction makes the generated New<Name>Fields and SlogArgs
	// cover this event's required fields only; the producer appends each
	// conditional field itself, when its Applicability holds. Left false, the
	// constructor takes every declared field.
	RequiredOnlyConstruction bool
}

// DeclaredKindRescue* are the FIVE values chaos5388_declared_kind_rescue.go's
// "state" field ships (unchanged by this ticket -- "no schema field names or
// additional outcome tokens are minted by this amendment"). These are the
// ONE declaration of that vocabulary's string values; graphrank's own
// declaredKindRescue* constants reference these rather than retyping the
// literals a second time (round r2's P1: "ran_matched_survived" was
// omitted from a hand-typed second copy of this list -- the real resolver
// path emits it, so it certified successfully against an incomplete
// vocabulary once nested validation was added; a second, independently
// typed list is exactly how the two drifted. Centralizing removes the
// class of bug, not just this one instance of it).
const (
	DeclaredKindRescueNotRun             = "not_run"
	DeclaredKindRescueMatchedZero        = "ran_matched_zero"
	DeclaredKindRescueMatchedThenDropped = "ran_matched_then_dropped"
	DeclaredKindRescueMatchedThenCut     = "ran_matched_then_cut"
	DeclaredKindRescueMatchedSurvived    = "ran_matched_survived"
)

// declaredKindRescueState is the CLOSED vocabulary for the five constants
// above, in the same order chaos5388_declared_kind_rescue.go declares them.
var declaredKindRescueState = []string{
	DeclaredKindRescueNotRun,
	DeclaredKindRescueMatchedZero,
	DeclaredKindRescueMatchedThenDropped,
	DeclaredKindRescueMatchedThenCut,
	DeclaredKindRescueMatchedSurvived,
}

// ConfirmedKindScope* are the FIVE values chaos4154_confirmed_kind_scope.go's
// "state" field (also reused, unchanged, by low_population_kind_scope's own
// "state" field -- see LowPopulationKindScope's own doc comment) ships.
// CHAOS-5636: centralized here, the same DeclaredKindRescue* migration this
// package already made -- a second, independently typed copy of a closed
// vocabulary is exactly how two copies drift apart, and this one is
// ALREADY shared by two producers (confirmed_kind_scope,
// low_population_kind_scope) rather than one, making the drift risk this
// migration removes a live one, not a hypothetical. graphrank's own
// confirmedKindScope* constants (chaos4154_confirmed_kind_scope.go) now
// alias these rather than retyping the five literals a second time.
const (
	ConfirmedKindScopeNotAttempted   = "not_attempted"
	ConfirmedKindScopeComplete       = "complete"
	ConfirmedKindScopeTruncated      = "truncated"
	ConfirmedKindScopeFailed         = "failed"
	ConfirmedKindScopePlanIncomplete = "plan_incomplete"
)

var confirmedKindScopeState = []string{
	ConfirmedKindScopeNotAttempted, ConfirmedKindScopeComplete, ConfirmedKindScopeTruncated,
	ConfirmedKindScopeFailed, ConfirmedKindScopePlanIncomplete,
}

// ConfirmedKindVectorScope* are the SIX values
// chaos4155_confirmed_kind_vector_scope.go's own vector-census outcome
// carries, ridden by confirmed_kind_scope's own "vector_census_state"
// field. Centralized here for the same reason as ConfirmedKindScope*
// immediately above -- graphrank's own ConfirmedKindVectorScope* constants
// (chaos4155_confirmed_kind_vector_scope.go) now alias these.
const (
	ConfirmedKindVectorScopeNotAttempted = "not_attempted"
	ConfirmedKindVectorScopeComplete     = "complete"
	ConfirmedKindVectorScopeOverBudget   = "over_budget"
	ConfirmedKindVectorScopeMalformed    = "malformed"
	ConfirmedKindVectorScopeDrift        = "incomplete_snapshot_drift"
	ConfirmedKindVectorScopeFailed       = "failed"
)

var confirmedKindVectorScopeState = []string{
	ConfirmedKindVectorScopeNotAttempted, ConfirmedKindVectorScopeComplete, ConfirmedKindVectorScopeOverBudget,
	ConfirmedKindVectorScopeMalformed, ConfirmedKindVectorScopeDrift, ConfirmedKindVectorScopeFailed,
}

// RankedCutSummary is the once-per-pass Info line
// (graphrank/tracer.go, case "ranked_cut" with event.RankedCutSummary==true)
// that reports phase 4's ranked-cut decision for a resolution pass, including
// the CHAOS-5434 anchor-slot decision and the CHAOS-5388 declared-kind-rescue
// disclosure. Multiplicity is per PASS, not per request: a multi-pass
// resolution's LAST summary reaching the tracer is the one describing the
// pass whose resolution was actually returned (tracer.go's own doc comment).
var RankedCutSummary = Event{
	ID:                 "graphrank.ranked_cut_summary",
	Msg:                "context fabric resolution trace: ranked cut summary",
	Level:              LevelInfo,
	Multiplicity:       MultiplicityExactlyOnePerPass,
	Attribution:        []string{"request_id"},
	BoundedAggregation: "exactly one line per ranked-cut pass -- the per-candidate detail this summary aggregates stays at Debug (case \"ranked_cut\", RankedCutSummary==false).",
	Fields: []Field{
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
		// pass (CHAOS-5516): which finalization of the owning resolution
		// this line's own pass is, 1-based, in the order they ran -- the
		// same field, same meaning, thread D's cover events (#496) carry.
		// certify's exactly_one_per_pass guard keys duplicate detection on
		// (request_id, pass) rather than byte-identical-except-time (PR1
		// RISK-NOTES' documented limit): a second line for the SAME pass is
		// always a defect; a second line for a DIFFERENT pass is always a
		// legitimate re-decision, regardless of whether every other field
		// happens to coincide.
		{Key: "pass", Type: FieldInt, Presence: PresenceRequired},
		{Key: "stage", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"ranked_cut"}},
		{Key: "candidate_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "survived_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "survived_ids", Type: FieldStringSlice, Presence: PresenceRequired},
		{Key: "max", Type: FieldInt, Presence: PresenceRequired},
		{
			Key: "anchor_slot_reserved", Type: FieldString, Presence: PresenceRequired,
			// Open vocabulary: a contextfabric.SubjectKind token, or the
			// explicit "none" token (anchorSlotNone) when nothing was
			// reserved on this pass. Every pass writes one of the two --
			// never omitted.
		},
		{Key: "anchor_slot_source", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"receipt", "confirmed_anchor", "none"}},
		{Key: "anchor_slot_displaced", Type: FieldInt, Presence: PresenceRequired},
		{Key: "pool_truncated_n", Type: FieldInt, Presence: PresenceRequired},
		{
			Key: "declared_kind_rescue", Type: FieldObjectSlice, Presence: PresenceRequired,
			// Always present, empty list when this pass's frame/receipt
			// declared no kind requiring the rescue arm.
			Fields: []Field{
				{Key: "kind", Type: FieldString, Presence: PresenceRequired},
				{Key: "state", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: declaredKindRescueState},
				{Key: "terms_queried", Type: FieldInt, Presence: PresenceRequired},
				{Key: "matched", Type: FieldInt, Presence: PresenceRequired},
				{Key: "survived", Type: FieldInt, Presence: PresenceRequired},
				{Key: "reached", Type: FieldInt, Presence: PresenceRequired},
			},
		},
	},
}

// AnchorSlotDisplaced is the Info line (graphrank/tracer.go, case
// "anchor_slot_displaced") naming the specific candidate the CHAOS-5434
// reserved slot evicted. It is a SECOND event on the same pass as
// RankedCutSummary, not a replacement for it: RankedCutSummary's own
// anchor_slot_displaced count is the bounded-aggregation field this line's
// presence is checked against (its absence on a pass whose summary reports
// anchor_slot_displaced==0 is the pass's measured zero, not a missing
// measurement).
var AnchorSlotDisplaced = Event{
	ID:                 "graphrank.anchor_slot_displaced",
	Msg:                "context fabric resolution trace: anchor slot displaced",
	Level:              LevelInfo,
	Multiplicity:       MultiplicityZeroOrOnePerPass,
	Attribution:        []string{"request_id"},
	BoundedAggregation: "present iff this pass's RankedCutSummary line reports anchor_slot_displaced > 0 -- the two lines' counts must agree; today at most one candidate can be displaced per pass (kindReserveSlotsPerKind), so at most one line.",
	Fields: []Field{
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
		// pass (CHAOS-5516): the same pass this line's own RankedCutSummary
		// carries -- see that event's own doc comment on this field.
		{Key: "pass", Type: FieldInt, Presence: PresenceRequired},
		{Key: "stage", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"anchor_slot_displaced"}},
		{Key: "subject_kind", Type: FieldString, Presence: PresenceRequired},
		{Key: "subject_canonical_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "anchor_slot_reserved", Type: FieldString, Presence: PresenceRequired},
		{Key: "anchor_slot_source", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"receipt", "confirmed_anchor", "none"}},
		{Key: "anchor_slot_displaced", Type: FieldInt, Presence: PresenceRequired},
		{Key: "pool_truncated_n", Type: FieldInt, Presence: PresenceRequired},
	},
}

// DecisionSummary is the once-per-REQUEST Info line (graphrank/tracer.go,
// case "decision_summary") that decisionSummaryBuffer.flush() emits after
// resolveSubjects returns -- the ONE line that says what the resolver
// DECIDED, folding every decision-stage event and the offer_pool/anchor_pool
// summaries of the whole call, always (even when it counted nothing:
// dictation 378's explicit-zero rule). Unlike RankedCutSummary/
// AnchorSlotDisplaced, its own multiplicity is per REQUEST, not per internal
// pass -- decisionSummaryBuffer accumulates across every pass
// resolveSubjects runs and flushes exactly once, so it carries no `pass`
// field of its own.
//
// CHAOS-5516 (clauses 2+4): this is the pilot's typed-construction scope.
// eventspec/gen generates a DecisionSummaryFields struct + SlogArgs() method
// from these Fields (zz_generated.go) -- decisionSummaryBuffer.flush()
// constructs one instead of a hand-typed ResolutionTraceEvent composite
// literal for this event's own fields, and tracer.go's "decision_summary"
// case emits via the generated SlogArgs() instead of a second, independently
// hand-typed key list. Three lists (spec.go's Fields, the buffer's struct
// literal, tracer.go's key strings) become one generated source with two
// consumers.
//
// r3 FIX: declared MultiplicityExactlyOnePerRequest, not
// MultiplicityExactlyOnePerPass -- round r2 found the label lying about the
// shape (an executable consistency check failed: this event has no `pass`
// field, and MultiplicityExactlyOnePerPass now means "per PASS", which
// requires one). ExactlyOnePerRequest is the pass-less member: certify's
// own scoping (Attribution: request_id) already IS the whole scope for
// this event, so it needs no per-pass grouping at all -- more than one line
// in the request's own scope is unconditionally a defect, exactly the
// behavior this event always had; only the DECLARED label changes.
var DecisionSummary = Event{
	ID:                 "graphrank.decision_summary",
	Msg:                "context fabric resolution trace: decision summary",
	Level:              LevelInfo,
	Multiplicity:       MultiplicityExactlyOnePerRequest,
	Attribution:        []string{"request_id"},
	BoundedAggregation: "exactly one line per resolveSubjects call, emitted from decisionSummaryBuffer.flush() unconditionally (including a zero count) -- the per-candidate decision events this line folds stay at Debug (case \"decision\").",
	Fields: []Field{
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "stage", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"decision_summary"}},
		{Key: "decision_event_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "committed_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "ambiguous_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "no_commit_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "committed_ids", Type: FieldStringSlice, Presence: PresenceRequired},
		{Key: "commit_gates", Type: FieldStringSlice, Presence: PresenceRequired},
		{Key: "commit_bases", Type: FieldStringSlice, Presence: PresenceRequired},
		{
			Key: "offered_under_window_gate", Type: FieldBool, Presence: PresenceRequired,
			// OR across the call: true if AT LEAST ONE decision-stage event
			// this line folds was offers-only (offersOnlyDecisionTracer).
		},
		{
			Key: "frame_gate", Type: FieldString, Presence: PresenceRequired,
			// Open vocabulary: stamped at construction from the ordering
			// verdict the call carried in (CommitGatePolicy), decided
			// BEFORE this call, never re-derived here.
		},
		{
			Key: "refuse_basis", Type: FieldString, Presence: PresenceRequired,
			// Open vocabulary: the frame's own refusal-reason token, an
			// input to the call like frame_gate above.
		},
		{Key: "offer_pool_vector_only_excluded", Type: FieldInt, Presence: PresenceRequired},
		{Key: "offer_pool_vector_only_demoted", Type: FieldInt, Presence: PresenceRequired},
		{Key: "offer_pool_emptied_by_exclusion", Type: FieldBool, Presence: PresenceRequired},
		{Key: "offer_pool_anchor_kind_withheld", Type: FieldInt, Presence: PresenceRequired},
		{
			Key: "offer_pool_anchor_kind_withheld_scope", Type: FieldString, Presence: PresenceRequired,
			// Open vocabulary: a contextfabric.SubjectKind token, or "none".
		},
		{
			Key: "offer_pool_anchor_kind_withheld_reason", Type: FieldString, Presence: PresenceRequired,
			// Open vocabulary: a reason token, or "none".
		},
		{Key: "offer_pool_anchor_kind_withheld_ids", Type: FieldStringSlice, Presence: PresenceRequired},
		{Key: "offer_pool_anchor_kind_exempted", Type: FieldInt, Presence: PresenceRequired},
		{
			Key: "anchor_pool_kind_scope", Type: FieldString, Presence: PresenceRequired,
			// Open vocabulary: a contextfabric.SubjectKind token, or "none".
		},
		{
			Key: "anchor_pool_kind_scope_source", Type: FieldString, Presence: PresenceRequired,
			// Open vocabulary: how the scope was decided (receipt,
			// confirmed_anchor, none, or another producer-defined token).
		},
		{
			Key: "member_kind_confirmed", Type: FieldString, Presence: PresenceRequired,
			// Open vocabulary: a contextfabric.SubjectKind token, or "none".
		},
		{Key: "reserved_kinds", Type: FieldStringSlice, Presence: PresenceRequired},
		{Key: "filter_kinds", Type: FieldStringSlice, Presence: PresenceRequired},
	},
}

// Search is the Info line (graphrank/tracer.go, case "search") emitted once
// per term searched in a resolveSubjects call -- CHAOS-5517's first
// MultiplicityBoundedManyPerPass event: a resolution can search anywhere
// from zero to several terms, bounded by the number of terms THAT REQUEST
// searches.
//
// The bound is REQUEST-WIDE, not per-pass, and this event declares no "pass"
// field to make it otherwise: certify groups its lines by request_id alone.
// A single-subject resolution searches its own flat terms list once, so the
// bound is that list's length. A two-operand comparison searches each
// operand's terms in its own pass, so the bound is the sum over the operand
// slots and each pass numbers itself from where the previous one stopped --
// a pass restarting at index 1 would collide with the pass before it.
var Search = Event{
	ID:                 "graphrank.search",
	Msg:                "context fabric resolution trace: search",
	Level:              LevelInfo,
	Multiplicity:       MultiplicityBoundedManyPerPass,
	Attribution:        []string{"request_id"},
	BoundedAggregation: "bounded by the number of terms this REQUEST searches -- its own flat terms list for a single-subject resolution, the sum over the operand slots for a comparison. Total on every line is that number, Index is this line's 1-based position among every search line the request emits.",
	Fields: []Field{
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "stage", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"search"}},
		{Key: "index", Type: FieldInt, Presence: PresenceRequired},
		{Key: "total", Type: FieldInt, Presence: PresenceRequired},
		{
			Key: "term_hash", Type: FieldString, Presence: PresenceRequired,
			// Open vocabulary: a SHA-256 hex digest of the search term,
			// never the term itself.
		},
		{Key: "result_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "truncated", Type: FieldBool, Presence: PresenceRequired},
	},
}

// KindOfferWithheld is the Info line (graphrank/tracer.go, case
// "kind_offer_withheld", CHAOS-5218) emitted ONLY when the unconditional
// kind_offer event's own offer withheld at least one frame-declared kind
// because the full merged pool held no candidate of that kind -- a genuine
// zero-multiplicity event (most resolutions never reach this trigger at
// all), single-shot per resolveSubjects call (never re-derived per internal
// pass), hence CHAOS-5517's first MultiplicityZeroOrOnePerRequest event.
var KindOfferWithheld = Event{
	ID:                 "graphrank.kind_offer_withheld",
	Msg:                "context fabric resolution trace: kind offer withheld",
	Level:              LevelInfo,
	Multiplicity:       MultiplicityZeroOrOnePerRequest,
	Attribution:        []string{"request_id"},
	BoundedAggregation: "at most one line per resolveSubjects call -- emitted only when the offer withheld at least one frame-declared kind; CertifyAbsent asserts the (far more common) case where it never fires.",
	Fields: []Field{
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "stage", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"kind_offer_withheld"}},
		{Key: "withheld_count", Type: FieldInt, Presence: PresenceRequired},
		{
			Key: "withheld_kinds", Type: FieldStringSlice, Presence: PresenceRequired,
			// Closed-vocabulary subject-kind VALUES only (never a canonical
			// id, never candidate identity) -- the same ruled exception
			// boundary_kinds/missing_kinds_list already carry. Left as an
			// open string_slice here (the closed vocabulary itself lives on
			// contextfabric.SubjectKind, outside this package's own import
			// graph) -- same convention kind_offer's own boundary_kinds
			// field will use once declared.
		},
		{Key: "declared_hint_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "distinct_kind_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "suppressed_by_cardinality", Type: FieldBool, Presence: PresenceRequired},
		{Key: "suppressed_by_unservable_declared_kind", Type: FieldBool, Presence: PresenceRequired},
	},
}

// PageHintLookup is the Info line (graphrank/tracer.go, case
// "page_hint_lookup", CHAOS-12230) reporting how the Ask Dev page-context
// subject hints of one resolveSubjects call resolved: hints whose source is
// hintsource.AskDevPageContext, which web builds in acr's canonical form from
// natural keys. Each such hint takes exactly one outcome: exact_hit (the exact
// canonical-id lookup found the node), label_fallback (it did not, the hint
// carried a label, and the call's term search completed, so the label was
// searched) or unresolved (it did not, and either the term search did not
// complete -- it never ran, or it failed before or at a term -- or the hint had
// no label). A rise in label_fallback or unresolved is how a drift between web's
// id builder and acr's shows up.
//
// COUNTS ONLY: no canonical id, label, question or term -- the ids are exactly
// what this line must not carry. Subject kinds are closed-vocabulary values.
// MultiplicityZeroOrOnePerRequest: ONE PER REQUEST, from the first resolution
// the request runs with its hints. Under the class-default window gate that is
// the offers-only resolution: the engine returns after it, or (CHAOS-4451, the
// window is the only question) goes on to the decisive one, which it marks
// with contextfabric.WithPageHintLookupReported so it writes no second line.
// Any other request runs the decisive one only. Both modes count the same
// hints the same way; the engine's
// other resolutions (cohort group read, answer-reuse recheck) carry only
// engine-minted hint sources (contextfabric/
// page_hint_lookup_resolution_calls_test.go pins this). A request with no page
// hint, or a call that returns before the hint loop (the comparison dispatch,
// an organization or context error), emits none.
var PageHintLookup = Event{
	ID:                 "graphrank.page_hint_lookup",
	Msg:                "context fabric resolution trace: page hint lookup",
	Level:              LevelInfo,
	Multiplicity:       MultiplicityZeroOrOnePerRequest,
	Attribution:        []string{"request_id"},
	BoundedAggregation: "at most one line per request: emitted from one deferred statement once resolveSubjects reached its subject-hint loop, only when the request carries at least one ask_dev_page_context hint, by the first resolution that request runs with those hints (the gated offers-only resolution, or else the decisive one; a decisive resolution after the offers-only one carries contextfabric.WithPageHintLookupReported and writes none); CertifyAbsent asserts the request with none.",
	Fields: []Field{
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "stage", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"page_hint_lookup"}},
		{Key: "page_hints", Type: FieldInt, Presence: PresenceRequired},
		{Key: "exact_hit", Type: FieldInt, Presence: PresenceRequired},
		{Key: "label_fallback", Type: FieldInt, Presence: PresenceRequired},
		{Key: "unresolved", Type: FieldInt, Presence: PresenceRequired},
		// Hints dropped before the lookup because the question asks for
		// another kind (CHAOS-12555). Counted in page_hints, so the four
		// outcomes still add up to it.
		{Key: "other_kind", Type: FieldInt, Presence: PresenceRequired},
		// Whether the call's term search completed (every term, each hint
		// label among them, searched without error): the fact that separates
		// a label_fallback from an unresolved hint that carried a label. A
		// search that fails at a term is false.
		{Key: "search_fallback", Type: FieldBool, Presence: PresenceRequired},
		{Key: "exact_hit_by_kind", Type: FieldCountMap, Presence: PresenceRequired, ClosedVocabulary: arrayTokens(storedResultSubjectKindArr[:])},
		{Key: "label_fallback_by_kind", Type: FieldCountMap, Presence: PresenceRequired, ClosedVocabulary: arrayTokens(storedResultSubjectKindArr[:])},
		{Key: "unresolved_by_kind", Type: FieldCountMap, Presence: PresenceRequired, ClosedVocabulary: arrayTokens(storedResultSubjectKindArr[:])},
		{Key: "other_kind_by_kind", Type: FieldCountMap, Presence: PresenceRequired, ClosedVocabulary: arrayTokens(storedResultSubjectKindArr[:])},
	},
}

// WorkItemKeyPrefixUnread is the Warn line (graphrank/tracer.go, case
// "work_item_key_gate", CHAOS-12463) for a question holding a ticket-key shape
// whose prefix read could not run: no read wired, a failed read, a grant the read
// could not apply, or more prefixes than one turn reads. Such a token stays
// unbound, so the turn answers as if the question named no ticket; this line is
// how that shows. COUNTS ONLY: no token, prefix or question.
var WorkItemKeyPrefixUnread = Event{
	ID:                 "graphrank.work_item_key_prefix_unread",
	Msg:                "context fabric resolution trace: work item key prefix unread",
	Level:              LevelWarn,
	Multiplicity:       MultiplicityZeroOrOnePerRequest,
	Attribution:        []string{"request_id"},
	BoundedAggregation: "at most one line per resolveSubjects call: emitted once from bindQuestionHandles, only when a prefix read did not run",
	Fields: []Field{
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "stage", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"work_item_key_gate"}},
		{Key: "key_shapes", Type: FieldInt, Presence: PresenceRequired},
		{Key: "held", Type: FieldInt, Presence: PresenceRequired},
		{Key: "unread", Type: FieldInt, Presence: PresenceRequired},
	},
}

// RepositoryReferenceRow is the Info line (graphrank/tracer.go, case
// "repository_reference_row", CHAOS-12642) for a question holding a repository
// reference with "#" (owner/repo#N). On GitHub one number space holds issues and
// pull requests, so the stored rows decide what the reference names, in this
// order: a pull request row, else a work item row, else nothing. The line counts
// which rule decided each reference; a read that could not run, or did not close,
// is unread, and that reference keeps its work item reading. COUNTS ONLY: no
// reference, repository or question.
var RepositoryReferenceRow = Event{
	ID:                 "graphrank.repository_reference_row",
	Msg:                "context fabric resolution trace: repository reference row",
	Level:              LevelInfo,
	Multiplicity:       MultiplicityZeroOrOnePerRequest,
	Attribution:        []string{"request_id"},
	BoundedAggregation: "at most one line per request: emitted from bindQuestionHandles only by the call that ran a reference read; the turn's memo keeps each read, so a later resolveSubjects call of the same turn reads none and writes no line",
	Fields: []Field{
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "stage", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"repository_reference_row"}},
		{Key: "references", Type: FieldInt, Presence: PresenceRequired},
		{Key: "pull_request_row", Type: FieldInt, Presence: PresenceRequired},
		{Key: "work_item_row", Type: FieldInt, Presence: PresenceRequired},
		{Key: "not_found", Type: FieldInt, Presence: PresenceRequired},
		{Key: "unread", Type: FieldInt, Presence: PresenceRequired},
	},
}

// Corroboration is the Debug per-candidate line (graphrank/tracer.go, case
// "corroboration", event.CorroborationSummary==false) emitted once per
// candidate every corroboration pass processes, unconditionally (retrieval-
// pool-sized -- 96 events measured on a 90-candidate crowd -- past the
// per-pass Info ceiling, so it stays Debug; CorroborationSummary below is
// the once-per-pass Info line an operator actually gets). CHAOS-5517's
// second MultiplicityBoundedManyPerPass event, and the first one that also
// declares "pass" (emitted from inside resolveFromMergedCandidatesWithAnchorSlot,
// so a multi-pass resolution legitimately produces this shape more than
// once per request, once per pass).
var Corroboration = Event{
	ID:                 "graphrank.corroboration",
	Msg:                "context fabric resolution trace: corroboration",
	Level:              LevelDebug,
	Multiplicity:       MultiplicityBoundedManyPerPass,
	Attribution:        []string{"request_id"},
	BoundedAggregation: "bounded by this pass's own candidate-set size -- Total on every line is that size, matching CorroborationSummary's own candidate_count for the SAME pass (same underlying slice, no intervening append/removal).",
	Fields: []Field{
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "pass", Type: FieldInt, Presence: PresenceRequired},
		{Key: "stage", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"corroboration"}},
		{Key: "index", Type: FieldInt, Presence: PresenceRequired},
		{Key: "total", Type: FieldInt, Presence: PresenceRequired},
		{Key: "subject_kind", Type: FieldString, Presence: PresenceRequired},
		{Key: "subject_canonical_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "base_confidence", Type: FieldFloat, Presence: PresenceRequired},
		{Key: "final_confidence", Type: FieldFloat, Presence: PresenceRequired},
		{Key: "distinct_mechanisms", Type: FieldInt, Presence: PresenceRequired},
	},
}

// CorroborationSummary is the once-per-pass Info line (graphrank/tracer.go,
// case "corroboration", event.CorroborationSummary==true) folding every
// candidate Corroboration's own pass into one bounded aggregate. Now
// pass-keyed (CHAOS-5517) the same way ranked_cut/anchor_slot_displaced/
// decision_summary already are.
var CorroborationSummary = Event{
	ID:                 "graphrank.corroboration_summary",
	Msg:                "context fabric resolution trace: corroboration summary",
	Level:              LevelInfo,
	Multiplicity:       MultiplicityExactlyOnePerPass,
	Attribution:        []string{"request_id"},
	BoundedAggregation: "exactly one line per corroboration pass -- the per-candidate detail this summary aggregates stays at Debug (Corroboration above).",
	Fields: []Field{
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "pass", Type: FieldInt, Presence: PresenceRequired},
		{Key: "stage", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"corroboration"}},
		{Key: "candidate_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "top_ids", Type: FieldStringSlice, Presence: PresenceRequired},
		{Key: "min_confidence", Type: FieldFloat, Presence: PresenceRequired},
		{Key: "max_confidence", Type: FieldFloat, Presence: PresenceRequired},
	},
}

// ReservedKindAdmitted is the Info line (graphrank/tracer.go, case
// "reserved_kind_admitted") emitted once per candidate the CHAOS-4038 kind
// reserve keeps past the flat cut -- CHAOS-5517's third
// MultiplicityBoundedManyPerPass, pass-keyed event: bounded by however many
// admissions this pass's own reserve produced (0 in the common case -- the
// reserve is inert on most resolutions), never a fixed count, and no
// sibling summary line exists for it (its own presence, or absence, IS the
// operator-visible signal), so its bound is self-carried index/total only.
var ReservedKindAdmitted = Event{
	ID:                 "graphrank.reserved_kind_admitted",
	Msg:                "context fabric resolution trace: reserved kind admitted",
	Level:              LevelInfo,
	Multiplicity:       MultiplicityBoundedManyPerPass,
	Attribution:        []string{"request_id"},
	BoundedAggregation: "bounded by this pass's own reserve-admission count (self-carried index/total) -- 0 on the common path where the reserve never fires; no sibling summary event exists for this stage.",
	Fields: []Field{
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "pass", Type: FieldInt, Presence: PresenceRequired},
		{Key: "stage", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"reserved_kind_admitted"}},
		{Key: "index", Type: FieldInt, Presence: PresenceRequired},
		{Key: "total", Type: FieldInt, Presence: PresenceRequired},
		{Key: "subject_kind", Type: FieldString, Presence: PresenceRequired},
		{Key: "subject_canonical_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "rank", Type: FieldInt, Presence: PresenceRequired},
		{Key: "survived", Type: FieldBool, Presence: PresenceRequired},
	},
}

// OfferPool is the Debug per-candidate line (graphrank/tracer.go, case
// "offer_pool", event.OfferPoolSummary==false) emitted for every vector-only
// candidate the phase-4 offer-pool seam acts on -- EITHER demoted (still
// competes for the commit decision, never offered) or excluded (withheld
// from the offer entirely) -- distinguished by the "disposition" field, the
// SAME wire Msg either way. CHAOS-5517's fourth MultiplicityBoundedManyPerPass
// event: bounded by the combined demoted+excluded count for this pass, the
// SAME two counts OfferPoolSummary reports below (its own resolution.go
// producer computes the combined Total BEFORE emitting the first line, so
// it is never a second, independently-derived number).
var OfferPool = Event{
	ID:                 "graphrank.offer_pool",
	Msg:                "context fabric resolution trace: offer pool",
	Level:              LevelDebug,
	Multiplicity:       MultiplicityBoundedManyPerPass,
	Attribution:        []string{"request_id"},
	BoundedAggregation: "bounded by this pass's own combined vector_only_demoted + vector_only_excluded count -- Total on every line is that sum, matching OfferPoolSummary's own two fields for the SAME pass.",
	Fields: []Field{
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "pass", Type: FieldInt, Presence: PresenceRequired},
		{Key: "stage", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"offer_pool"}},
		{Key: "index", Type: FieldInt, Presence: PresenceRequired},
		{Key: "total", Type: FieldInt, Presence: PresenceRequired},
		{Key: "subject_kind", Type: FieldString, Presence: PresenceRequired},
		{Key: "subject_canonical_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "disposition", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"vector_only_demoted", "vector_only_excluded", "below_floor_excluded"}},
	},
}

// OfferPoolSummary is the once-per-pass Info line (graphrank/tracer.go, case
// "offer_pool", event.OfferPoolSummary==true) folding the phase-4 offer-pool
// seam's own pass into one bounded aggregate -- emitted unconditionally,
// including on the early-return "the graph held nothing" path (explicit
// zeros, distinguishable from a build where this seam never ran). Now
// pass-keyed (CHAOS-5517) the same way CorroborationSummary already is.
var OfferPoolSummary = Event{
	ID:                 "graphrank.offer_pool_summary",
	Msg:                "context fabric resolution trace: offer pool summary",
	Level:              LevelInfo,
	Multiplicity:       MultiplicityExactlyOnePerPass,
	Attribution:        []string{"request_id"},
	BoundedAggregation: "exactly one line per pass, emitted unconditionally (including explicit zeros on the early-return empty-graph path) -- the per-candidate detail this summary aggregates stays at Debug (OfferPool above).",
	Fields: []Field{
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "pass", Type: FieldInt, Presence: PresenceRequired},
		{Key: "stage", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"offer_pool"}},
		{Key: "vector_only_excluded", Type: FieldInt, Presence: PresenceRequired},
		{Key: "vector_only_demoted", Type: FieldInt, Presence: PresenceRequired},
		{Key: "below_floor_excluded", Type: FieldInt, Presence: PresenceRequired},
		{Key: "similarity_floor", Type: FieldFloat, Presence: PresenceRequired},
		{Key: "emptied_by_exclusion", Type: FieldBool, Presence: PresenceRequired},
		{Key: "offered_by_kind", Type: FieldCountMap, Presence: PresenceRequired, ClosedVocabulary: arrayTokens(storedResultSubjectKindArr[:])},
	},
}

// AnchorKindWithheld is the Debug per-candidate line (graphrank/tracer.go,
// case "anchor_kind_withheld") emitted for every subject resolve.go's
// contest-admission boundary (CHAOS-5422, chaos5422_contest_set.go) refused
// on the grouping/scope axis -- resolve.go's own admission.withheldSubjects().
//
// r1 class finding (CHAOS-5517): this used to be emitted under Stage
// "offer_pool", the SAME wire Msg as the pass-scoped vector-only detail
// lines (OfferPool above) -- an executed AST enumeration of every
// ResolutionTraceEvent{...} construction site (not the original hand
// sweep, which missed it) found it carrying disposition
// "anchor_kind_withheld", outside OfferPool's own declared closed
// vocabulary, with no pass/index/total at all. Genuinely REQUEST-scoped,
// not pass-scoped: it fires once per resolveSubjects call, after every
// internal pass has finished, describing the union of everything refused
// across however many passes ran -- tagging it with a fabricated pass
// number would misrepresent it as belonging to one pass it does not
// describe. Given its own Stage/Msg so it can never again collide with
// OfferPool's; self-carries index/total (no "pass" field declared) the
// same way Search/KindHintSearch/ExactNameSearch already do -- a per-event
// choice MultiplicityBoundedManyPerPass's own doc comment allows.
var AnchorKindWithheld = Event{
	ID:                 "graphrank.anchor_kind_withheld",
	Msg:                "context fabric resolution trace: anchor kind withheld",
	Level:              LevelDebug,
	Multiplicity:       MultiplicityBoundedManyPerPass,
	Attribution:        []string{"request_id"},
	BoundedAggregation: "bounded per request_id call by len(admission.withheldSubjects()) -- self-carried index/total, cross-checked against AnchorKindWithheldSummary's own anchor_kind_withheld count.",
	Fields: []Field{
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "stage", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"anchor_kind_withheld"}},
		{Key: "index", Type: FieldInt, Presence: PresenceRequired},
		{Key: "total", Type: FieldInt, Presence: PresenceRequired},
		{Key: "subject_kind", Type: FieldString, Presence: PresenceRequired},
		{Key: "subject_canonical_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "disposition", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"anchor_kind_withheld"}},
	},
}

// AnchorKindWithheldSummary is the Info line (graphrank/tracer.go, case
// "anchor_kind_withheld_summary") folding resolve.go's contest-admission
// disclosure into one unconditional per-call line -- explicit zeros
// included, so a question that refused nothing and a build where the
// refusal stopped happening can never read alike.
//
// r1 class finding (CHAOS-5517): pre-fix this reused Stage "offer_pool"
// with the SAME OfferPoolSummary==true flag OfferPoolSummary's own
// pass-scoped vector-only summary uses, but populated an entirely
// DIFFERENT field set (the anchor-kind-withheld aggregate) that
// tracer.go's "offer_pool" case never read -- the line reached production
// as a decoy, all vector-only fields at their zero default and pass=0,
// with its real content silently absent from that wire shape (visible
// only via DecisionSummary's own fold of the same producer call). Given
// its own Stage/Msg, ExactlyOnePerRequest like AnchorPool/
// KindCoverageFloor/AnchorOffer (no "pass" field: this fires once per
// call, not once per internal pass).
var AnchorKindWithheldSummary = Event{
	ID:           "graphrank.anchor_kind_withheld_summary",
	Msg:          "context fabric resolution trace: anchor kind withheld summary",
	Level:        LevelInfo,
	Multiplicity: MultiplicityExactlyOnePerRequest,
	Attribution:  []string{"request_id"},
	Fields: []Field{
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "stage", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"anchor_kind_withheld_summary"}},
		{Key: "anchor_kind_withheld", Type: FieldInt, Presence: PresenceRequired},
		{
			Key: "anchor_kind_withheld_scope", Type: FieldString, Presence: PresenceRequired,
			// Open vocabulary: a SubjectKind token, or "none".
		},
		{
			Key: "anchor_kind_withheld_reason", Type: FieldString, Presence: PresenceRequired,
			// Open vocabulary: a reason token, or "none" -- matches
			// DecisionSummary's own offer_pool_anchor_kind_withheld_reason
			// field for the same underlying producer value.
		},
		{Key: "anchor_kind_withheld_ids", Type: FieldStringSlice, Presence: PresenceRequired},
		{Key: "anchor_kind_exempted", Type: FieldInt, Presence: PresenceRequired},
	},
}

// Decision is the Debug line (graphrank/tracer.go, case "decision") reporting
// phase-3's own commit decision for a pass -- CHAOS-5517's fifth
// MultiplicityBoundedManyPerPass event, and the only one whose own bound is
// NEVER zero: every pass reaches exactly one of three mutually exclusive
// branches (resolution.go's own switch), each unconditional -- "committed"
// (one line per committed subject, Total=len(resolution.Committed)) or
// "ambiguous"/"no_commit" (exactly one line, Total=1). When the
// census-attested commit pushes a candidate out at the candidate cap
// (CHAOS-8408) that pass carries one extra "displaced" line, so the pass is
// index 1/2 "displaced" then index 2/2 "committed"; DecisionSummary does not
// count the displaced line. DecisionSummary is
// the folded per-REQUEST Info line an operator actually reads; this is its
// own per-pass, per-outcome detail.
var Decision = Event{
	ID:                 "graphrank.decision",
	Msg:                "context fabric resolution trace: decision",
	Level:              LevelDebug,
	Multiplicity:       MultiplicityBoundedManyPerPass,
	Attribution:        []string{"request_id"},
	BoundedAggregation: "bounded by the pass's own outcome: one line per committed subject for a \"committed\" pass (self-carried index/total), otherwise exactly one line (index=1/total=1) -- never zero. A \"displaced\" line (CHAOS-8408) names the candidate the census-attested commit pushed out at the candidate cap: that pass is then index 1/total 2 \"displaced\" followed by index 2/total 2 \"committed\".",
	Fields: []Field{
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "pass", Type: FieldInt, Presence: PresenceRequired},
		{Key: "stage", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"decision"}},
		{Key: "index", Type: FieldInt, Presence: PresenceRequired},
		{Key: "total", Type: FieldInt, Presence: PresenceRequired},
		{Key: "subject_kind", Type: FieldString, Presence: PresenceRequired},
		{Key: "subject_canonical_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "outcome", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"committed", "ambiguous", "no_commit", "displaced"}},
		{
			Key: "winning_mechanism", Type: FieldString, Presence: PresenceRequired,
			// Open vocabulary: a contextfabric.MatchMechanism token, or "".
		},
		{
			Key: "commit_gate", Type: FieldString, Presence: PresenceRequired,
			// Open vocabulary: a commit-gate reason token, or "".
		},
		{Key: "alias_identity_complete", Type: FieldBool, Presence: PresenceRequired},
		{Key: "identity_trust_gate_blocked", Type: FieldBool, Presence: PresenceRequired},
		{Key: "search_truncated", Type: FieldBool, Presence: PresenceRequired},
		{
			Key: "commit_basis", Type: FieldString, Presence: PresenceRequired,
			// Open vocabulary: a contextfabric.CommitBasis token, or "".
		},
		{Key: "tied_statistical_top", Type: FieldBool, Presence: PresenceRequired},
		{Key: "search_candidate_limit", Type: FieldInt, Presence: PresenceRequired},
		{
			Key: "population_basis", Type: FieldString, Presence: PresenceRequired,
			// Open vocabulary: a population-basis token, or "none".
		},
		{Key: "offered_under_window_gate", Type: FieldBool, Presence: PresenceRequired},
	},
}

// SearchQuestion is the Info line (graphrank/tracer.go, case
// "search_question", CHAOS-4120) emitted for the question-level
// SearchQuestion pass -- gated on `deps.SearchQuestion != nil` (a backend
// that does not implement it never runs this pass at all, the pre-CHAOS-4120
// shape), so this is CHAOS-5517's second MultiplicityZeroOrOnePerRequest
// event, not an unconditional one. Unlike Search (one line per TERM), this
// pass has no per-term identity even when it does run.
var SearchQuestion = Event{
	ID:                 "graphrank.search_question",
	Msg:                "context fabric resolution trace: search question",
	Level:              LevelInfo,
	Multiplicity:       MultiplicityZeroOrOnePerRequest,
	Attribution:        []string{"request_id"},
	BoundedAggregation: "at most one line per resolveSubjects call -- gated on deps.SearchQuestion != nil and a non-empty question; CertifyAbsent asserts the (far more common) case where the backend does not implement it.",
	Fields: []Field{
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "stage", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"search_question"}},
		{Key: "result_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "truncated", Type: FieldBool, Presence: PresenceRequired},
	},
}

// AliasLookup is the Info line (graphrank/tracer.go, case "alias_lookup")
// emitted from the single alias-lookup emission site in resolve.go -- gated
// on `deps.AliasLookup != nil`. CORRECTED after tracing the real production
// wiring (initial declaration wrongly claimed no composition root sets it,
// from a grep that only matched a struct-literal `AliasLookup:` and missed
// the real site's plain assignment): falkorgraph/reader.go wires
// deps.AliasLookup whenever `a.config.IdentityUniverse != nil`, and
// hosted/open.go's real buildContextFabricInvestigator ALWAYS passes
// wireIdentityUniverse=true -- so AliasLookup IS wired in real production,
// gated instead on `!temporal.active` (a historical-axis question skips it
// entirely, HIGH-6's own "temporal authority stays with the graph" rule)
// and on the identity-universe read itself finding a match. Still
// MultiplicityZeroOrOnePerRequest: genuinely conditional, just not on
// today's absent wiring -- CertifyAbsent covers the historical-axis /
// no-match path, Certify covers the firing one.
var AliasLookup = Event{
	ID:                 "graphrank.alias_lookup",
	Msg:                "context fabric resolution trace: alias lookup",
	Level:              LevelInfo,
	Multiplicity:       MultiplicityZeroOrOnePerRequest,
	Attribution:        []string{"request_id"},
	BoundedAggregation: "at most one line per resolveSubjects call -- gated on deps.AliasLookup != nil, which no production composition root sets today.",
	Fields: []Field{
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "stage", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"alias_lookup"}},
		{Key: "complete", Type: FieldBool, Presence: PresenceRequired},
		{Key: "identity_lookup", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"complete", "incomplete", "graph_lag", "not_run_time_axis"}},
		{Key: "matched_claimants", Type: FieldInt, Presence: PresenceRequired},
		{Key: "term_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "matched_kinds", Type: FieldStringSlice, Presence: PresenceRequired, ClosedVocabulary: arrayTokens(storedResultSubjectKindArr[:])},
	},
}

// AnchorPool is the Info line (graphrank/tracer.go, case "anchor_pool")
// naming the scope anchor decision phase 4 hands to retrieval and the
// filter -- once per resolution, no per-candidate counterpart.
var AnchorPool = Event{
	ID:                 "graphrank.anchor_pool",
	Msg:                "context fabric resolution trace: anchor pool kind scope",
	Level:              LevelInfo,
	Multiplicity:       MultiplicityExactlyOnePerRequest,
	Attribution:        []string{"request_id"},
	BoundedAggregation: "exactly one line per resolveSubjects call -- emitted from the same statement that hands the scope to the confirmed-kind filter.",
	Fields: []Field{
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "stage", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"anchor_pool"}},
		{
			Key: "anchor_pool_kind_scope", Type: FieldString, Presence: PresenceRequired,
			// Open vocabulary: a contextfabric.SubjectKind token, or "none".
		},
		{Key: "anchor_pool_kind_scope_source", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"receipt", "confirmed_anchor", "none"}},
		{
			// CHAOS-5825: WHY anchor_pool_kind_scope is "none" -- distinct
			// upstream defects (no receipt kind and nothing carried, vs. a
			// carried anchor the confirmed-kind gate withheld, vs. a carried
			// anchor ScopeAnchorRetrievalKind itself refused, vs. the
			// decision never running on this exit at all) render
			// identically on scope/source alone. "not_applicable" when a
			// scope WAS admitted; "not_evaluated" for an exit before the
			// decision ran, never a claim its inputs were proven empty.
			Key: "anchor_pool_kind_scope_none_reason", Type: FieldString, Presence: PresenceRequired,
			ClosedVocabulary: []string{"not_applicable", "no_receipt_kind_no_confirmed_anchor", "confirmed_anchor_no_confirmed_kind", "confirmed_anchor_kind_rejected", "not_evaluated"},
		},
		{
			Key: "member_kind_confirmed", Type: FieldString, Presence: PresenceRequired,
			// Open vocabulary: a contextfabric.SubjectKind token, or "none".
		},
		{Key: "reserved_kinds", Type: FieldStringSlice, Presence: PresenceRequired},
		{Key: "filter_kinds", Type: FieldStringSlice, Presence: PresenceRequired},
	},
}

// KindCoverageFloor is the Info line (graphrank/tracer.go, case
// "kind_coverage_floor", CHAOS-4086/CHAOS-4038) reporting the coverage
// floor's own operator-visible half -- once per resolution.
var KindCoverageFloor = Event{
	ID:                 "graphrank.kind_coverage_floor",
	Msg:                "context fabric resolution trace: kind coverage floor",
	Level:              LevelInfo,
	Multiplicity:       MultiplicityExactlyOnePerRequest,
	Attribution:        []string{"request_id"},
	BoundedAggregation: "exactly one line per resolveSubjects call.",
	Fields: []Field{
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "stage", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"kind_coverage_floor"}},
		{Key: "fired", Type: FieldBool, Presence: PresenceRequired},
		{Key: "missing_kinds", Type: FieldInt, Presence: PresenceRequired},
		{Key: "truncated", Type: FieldBool, Presence: PresenceRequired},
		{
			Key: "missing_kinds_list", Type: FieldStringSlice, Presence: PresenceRequired,
			// Closed-vocabulary subject-kind VALUES only (never a canonical
			// id, never candidate identity) -- open string_slice here, same
			// convention as KindOfferWithheld's own withheld_kinds.
		},
	},
}

// KindScopedSemantic is the Info line (graphrank/tracer.go, case
// "kind_scoped_semantic", CHAOS-10941) for the offer-only kind-scoped semantic
// arm. Its presence means the arm ran (a hinted repository/project/team kind
// and a configured hook); result_count=0 is a measured miss, truncated says the
// hook cut its own result at the limit, authz_dropped counts finds the
// principal's repository scope removed. None of the three feeds a decision.
var KindScopedSemantic = Event{
	ID:                 "graphrank.kind_scoped_semantic",
	Msg:                "context fabric resolution trace: kind scoped semantic",
	Level:              LevelInfo,
	Multiplicity:       MultiplicityZeroOrOnePerRequest,
	Attribution:        []string{"request_id"},
	BoundedAggregation: "at most one line per resolveSubjects call -- gated on an uncommitted resolution with a hinted repository/project/team kind (on a confirmed turn: only the confirmed kind, and only when the confirmed-kind-filtered pool is empty) and a non-nil KindScopedSemantic hook; CertifyAbsent asserts the case where the arm never ran.",
	Fields: []Field{
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "stage", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"kind_scoped_semantic"}},
		{Key: "result_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "truncated", Type: FieldBool, Presence: PresenceRequired},
		{Key: "authz_dropped", Type: FieldInt, Presence: PresenceRequired},
	},
}

// ConfirmedKindRescue is the Info line (graphrank/tracer.go, case
// "confirmed_kind_rescue", CHAOS-4132) reporting the confirmed-kind
// rescue's own operator-visible half -- once per resolution; its own
// presence already means the rescue was attempted.
var ConfirmedKindRescue = Event{
	ID:                 "graphrank.confirmed_kind_rescue",
	Msg:                "context fabric resolution trace: confirmed kind rescue",
	Level:              LevelInfo,
	Multiplicity:       MultiplicityZeroOrOnePerRequest,
	Attribution:        []string{"request_id"},
	BoundedAggregation: "at most one line per resolveSubjects call -- gated on confirmedKindRescueAttempted (this event's own PRESENCE already means the rescue was attempted); CertifyAbsent asserts the case where it never ran.",
	Fields: []Field{
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "stage", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"confirmed_kind_rescue"}},
		{Key: "attempted", Type: FieldBool, Presence: PresenceRequired},
		{Key: "fired", Type: FieldBool, Presence: PresenceRequired},
		{Key: "result_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "truncated", Type: FieldBool, Presence: PresenceRequired},
	},
}

// IdentityUniverse is the Info line (falkorgraph/reader.go, case
// "identity_universe", chris ruling 2026-08-17) -- CHAOS-5517's named
// cross-package producer: constructed in falkorgraph, not graphrank,
// inside the SAME deps.AliasLookup closure AliasLookup's own event fires
// from (falkorgraph wires AliasLookup only when a.config.IdentityUniverse
// is configured, which hosted/open.go's real production composition root
// always does), gated further on `!temporal.active` (a historical-axis
// question skips this mechanism entirely). Genuinely conditional in
// production, hence MultiplicityZeroOrOnePerRequest, not unconditional.
var IdentityUniverse = Event{
	ID:                 "graphrank.identity_universe",
	Msg:                "context fabric resolution trace: identity universe read",
	Level:              LevelInfo,
	Multiplicity:       MultiplicityZeroOrOnePerRequest,
	Attribution:        []string{"request_id"},
	BoundedAggregation: "at most one line per resolveSubjects call -- gated on the SAME AliasLookup wiring/temporal-axis condition AliasLookup's own event fires under, plus the identity-universe read itself running.",
	Fields: []Field{
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "stage", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"identity_universe"}},
		{Key: "complete", Type: FieldBool, Presence: PresenceRequired},
	},
}

// KindHintSearch is the Debug per-node line (graphrank/tracer.go, case
// "kind_hint_search", CHAOS-4348) emitted once per matched node from
// traceKindHintSearch (chaos4348_reachability.go) -- CALLED MORE THAN ONCE
// PER REQUEST (once per kind x term the coverage-floor hint loop tries),
// each call with its own independent node set, so unlike every other
// BoundedManyPerPass event declared so far, its Attribution includes
// "term_hash": the bound is scoped per (request_id, term_hash) CALL, never
// accumulated across calls that share no buffer.
//
// Attribution ALSO includes "queried_kind" (r1 finding, CHAOS-5517): the
// hint loop calls traceKindHintSearch once per (kind, term) pair, so two
// different hinted kinds queried for the SAME term each independently
// produce their own index=1..N/total=N sequence. Without queried_kind in
// scope, two such calls collapse into one (request_id, term_hash) group
// and their otherwise-identical indices read as duplicates. queried_kind
// is the loop's OWN kind for this call, distinct from subject_kind (the
// matched node's own kind, read off the result).
var KindHintSearch = Event{
	ID:                 "graphrank.kind_hint_search",
	Msg:                "context fabric resolution trace: kind hint search",
	Level:              LevelDebug,
	Multiplicity:       MultiplicityBoundedManyPerPass,
	Attribution:        []string{"request_id", "term_hash", "queried_kind"},
	BoundedAggregation: "bounded per (request_id, term_hash, queried_kind) call -- self-carried index/total, never accumulated across the multiple calls one resolution can make.",
	Fields: []Field{
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "stage", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"kind_hint_search"}},
		{Key: "index", Type: FieldInt, Presence: PresenceRequired},
		{Key: "total", Type: FieldInt, Presence: PresenceRequired},
		{
			Key: "term_hash", Type: FieldString, Presence: PresenceRequired,
			// Open vocabulary: a SHA-256 hex digest of the search term.
		},
		{Key: "queried_kind", Type: FieldString, Presence: PresenceRequired},
		{Key: "subject_kind", Type: FieldString, Presence: PresenceRequired},
		{Key: "subject_canonical_id", Type: FieldString, Presence: PresenceRequired},
	},
}

// ExactNameSearch is the Debug per-node line (graphrank/tracer.go, case
// "exact_name_search", CHAOS-4348) -- the same per-(request_id, term_hash)
// call-scoped shape as KindHintSearch above, from traceExactNameSearch.
var ExactNameSearch = Event{
	ID:                 "graphrank.exact_name_search",
	Msg:                "context fabric resolution trace: exact name search",
	Level:              LevelDebug,
	Multiplicity:       MultiplicityBoundedManyPerPass,
	Attribution:        []string{"request_id", "term_hash"},
	BoundedAggregation: "bounded per (request_id, term_hash) call -- self-carried index/total, never accumulated across the multiple calls one resolution can make.",
	Fields: []Field{
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "stage", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"exact_name_search"}},
		{Key: "index", Type: FieldInt, Presence: PresenceRequired},
		{Key: "total", Type: FieldInt, Presence: PresenceRequired},
		{
			Key: "term_hash", Type: FieldString, Presence: PresenceRequired,
			// Open vocabulary: a SHA-256 hex digest of the search term.
		},
		{Key: "subject_kind", Type: FieldString, Presence: PresenceRequired},
		{Key: "subject_canonical_id", Type: FieldString, Presence: PresenceRequired},
	},
}

// AnchorOffer is the Info line (graphrank/tracer.go, case "anchor_offer",
// CHAOS-4210) reporting the anchor-axis label-normalization count -- fires
// unconditionally, once per resolveSubjects call (anchorOfferMaterial is
// called and traced independently of kind/candidate/handle's shared site).
var AnchorOffer = Event{
	ID:                 "graphrank.anchor_offer",
	Msg:                "context fabric resolution trace: anchor offer",
	Level:              LevelInfo,
	Multiplicity:       MultiplicityExactlyOnePerRequest,
	Attribution:        []string{"request_id"},
	BoundedAggregation: "exactly one line per resolveSubjects call -- anchorOfferMaterial's own single call site.",
	Fields: []Field{
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "stage", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"anchor_offer"}},
		{Key: "labels_normalized_count", Type: FieldInt, Presence: PresenceRequired},
	},
}

// WindowContinuationDecision is the once-per-REQUEST Info line
// (telemetry.go, SlogEngineTelemetry.RecordWindowContinuationDecision) that
// reports the CHAOS-5465 window-continuation decision for every request
// carrying a window receipt, emitted from Investigate's single deferred site.
//
// CHAOS-5582 registers it here with the axis decision it now carries: the
// receipt count and explicit-window presence the receipt conflicts veto on,
// the fresh, carried and executed axes, and interpreted_axis_outcome. Every
// closed vocabulary below is read from PRODUCTION
// (contextfabric.ContinuationDecisionLineVocabulary), never retyped here: the
// emitter's own membership guards and this declaration read one list.
var WindowContinuationDecision = Event{
	ID:                 "contextfabric.window_continuation_decision",
	Msg:                "context fabric window continuation decision",
	Level:              LevelInfo,
	Multiplicity:       MultiplicityExactlyOnePerRequest,
	Attribution:        []string{"request_id"},
	BoundedAggregation: "exactly one line per Investigate call whose request carries a window receipt, from the one deferred emit site; a request with no window receipt emits none (the line's denominator is receipt-bearing requests).",
	Fields: []Field{
		// Open: the authenticated org id and the caller-named prior result id.
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "source_result_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "seed_source", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.ContinuationDecisionLineVocabulary("seed_source")},
		{Key: "family_carried", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.ContinuationDecisionLineVocabulary("family_carried")},
		{Key: "family_fresh", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.ContinuationDecisionLineVocabulary("family_fresh")},
		{Key: "family_accepted", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.ContinuationDecisionLineVocabulary("family_accepted")},
		{Key: "family_source", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.ContinuationDecisionLineVocabulary("family_source")},
		{Key: "continuation_disposition", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.ContinuationDecisionLineVocabulary("continuation_disposition")},
		{Key: "decision_reason", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.ContinuationDecisionLineVocabulary("decision_reason")},
		{Key: "comparison_evaluated", Type: FieldBool, Presence: PresenceRequired},
		{Key: "agreement", Type: FieldBool, Presence: PresenceRequired},
		{Key: "conflict_reason", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.ContinuationDecisionLineVocabulary("conflict_reason")},
		{Key: "conflict_count", Type: FieldInt, Presence: PresenceRequired},
		// Open at this layer: a comma-joined list whose MEMBERS the emitter
		// checks one by one; the joined string itself has no finite
		// vocabulary.
		{Key: "conflict_fields", Type: FieldString, Presence: PresenceRequired},
		// Open: relative id | frozen start | frozen end | provenance, or empty.
		{Key: "applied_window", Type: FieldString, Presence: PresenceRequired},
		{Key: "carried_context_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "fresh_context_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "accepted_context_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "composition_outcome", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.ContinuationDecisionLineVocabulary("composition_outcome")},
		{Key: "composition_failed_invariant", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.ContinuationDecisionLineVocabulary("composition_failed_invariant")},
		{Key: "refusal_basis", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.ContinuationDecisionLineVocabulary("refusal_basis")},
		// Open: the prior result id the window-only request names, or empty.
		{Key: "referenced_result_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "carrier_read", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.ContinuationDecisionLineVocabulary("carrier_read")},
		// The carrier's SNAPSHOT read, beside the carrier read itself: a
		// carrier can read back perfectly and still carry no usable reading.
		{Key: "carried_state_read", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.ContinuationDecisionLineVocabulary("carried_state_read")},
		{Key: "request_identity_match", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.ContinuationDecisionLineVocabulary("request_identity_match")},
		// THE TWO READINGS, IN FULL. The carried one is what admission read;
		// the fresh one is this turn's diagnostic proposal. Same member shape
		// on both sides, so they are read against each other key by key.
		{Key: "carried_state", Type: FieldObject, Presence: PresenceRequired, Fields: semanticStateGroupFields},
		{Key: "fresh_state", Type: FieldObject, Presence: PresenceRequired, Fields: semanticStateGroupFields},
		{Key: "window_receipt_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "explicit_window_present", Type: FieldBool, Presence: PresenceRequired},
		{Key: "interpreted_axis", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.ContinuationDecisionLineVocabulary("interpreted_axis")},
		{Key: "carried_axis", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.ContinuationDecisionLineVocabulary("carried_axis")},
		{Key: "executed_axis", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.ContinuationDecisionLineVocabulary("executed_axis")},
		{Key: "interpreted_axis_outcome", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.ContinuationDecisionLineVocabulary("interpreted_axis_outcome")},
		// The axis decision's authority: the parent's relation to the window
		// receipt, and whether the window was confirmed for this identical
		// question (read apart from the window-only shape).
		{Key: "parent_reference", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.ContinuationDecisionLineVocabulary("parent_reference")},
		{Key: "question_window_confirmed", Type: FieldBool, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
	},
}

// RememberedWindowAxis is the once-per-request Info line
// (telemetry.go, SlogEngineTelemetry.RecordRememberedWindowAxis) reporting the
// axis decision for a turn whose window the confirmed-need ledger remembered
// from its parent. Closed vocabularies are read from production
// (contextfabric.RememberedWindowAxisLineVocabulary).
var RememberedWindowAxis = Event{
	ID:                 "contextfabric.remembered_window_axis",
	Msg:                "context fabric remembered window axis",
	Level:              LevelInfo,
	Multiplicity:       MultiplicityZeroOrOnePerRequest,
	Attribution:        []string{"request_id"},
	BoundedAggregation: "at most one line per Investigate call, emitted only when the confirmed-need ledger applied a remembered window and interpretation produced an answerable-or-not fresh time.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		// Open: the parent result the remembered window came from.
		{Key: "source_result_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "carrier_read", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.RememberedWindowAxisLineVocabulary("carrier_read")},
		{Key: "interpreted_axis", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.RememberedWindowAxisLineVocabulary("interpreted_axis")},
		{Key: "carried_axis", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.RememberedWindowAxisLineVocabulary("carried_axis")},
		{Key: "decided_axis", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.RememberedWindowAxisLineVocabulary("decided_axis")},
		{Key: "outcome", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.RememberedWindowAxisLineVocabulary("outcome")},
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
	},
}

func factsOnlyDeclinedTokens() []string {
	vocab := contextfabric.FactsOnlyDeclinedVocabulary()
	tokens := make([]string, 0, len(vocab))
	for _, token := range vocab {
		tokens = append(tokens, string(token))
	}
	return tokens
}

func planCarryFamilyTokens() []string {
	vocab := contextfabric.QuestionFamilyVocabulary()
	tokens := make([]string, 0, len(vocab))
	for _, family := range vocab {
		tokens = append(tokens, string(family))
	}
	return tokens
}

func planCarryFamilySourceTokens() []string {
	vocab := contractsv1.ContextFabricQuestionFamilySourceVocabulary()
	tokens := make([]string, 0, len(vocab))
	for _, member := range vocab {
		tokens = append(tokens, string(member))
	}
	return tokens
}

func planCarryRouteSourceTokens() []string {
	vocab := contextfabric.FamilyRouteSourceVocabulary()
	tokens := make([]string, 0, len(vocab))
	for _, member := range vocab {
		tokens = append(tokens, string(member))
	}
	return tokens
}

func planCarryRouteClassTokens() []string {
	vocab := contextfabric.FamilyAgreementClassVocabulary()
	tokens := make([]string, 0, len(vocab))
	for _, member := range vocab {
		tokens = append(tokens, string(member))
	}
	return tokens
}

func planCarryRouteDispositionTokens() []string {
	vocab := contextfabric.FamilyRouteDispositionVocabulary()
	tokens := make([]string, 0, len(vocab))
	for _, member := range vocab {
		tokens = append(tokens, string(member))
	}
	return tokens
}

// PlanCarry is the Info line (telemetry.go,
// SlogEngineTelemetry.RecordPlanCarry, CHAOS-4736 seam 7) reporting one
// APPLIED plan carry. It fires only on a hit; PlanCarryOutcome below is the
// separate ATTEMPT line, and the two are never folded (folding would make the
// applied counter and the attempt counter the same number).
var PlanCarry = Event{
	ID:                 "contextfabric.plan_carry",
	Msg:                "context fabric plan carry",
	Level:              LevelInfo,
	Multiplicity:       MultiplicityZeroOrOnePerRequest,
	Attribution:        []string{"request_id"},
	BoundedAggregation: "at most one line per Investigate call, emitted only when resolveCarriedPlan applied a prior turn's question family; every attempt, hit or miss, is counted on plan_carry_outcome.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "family_replaced", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: append([]string{""}, planCarryFamilyTokens()...)},
		{Key: "source_replaced", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: planCarryFamilySourceTokens()},
		{Key: "family_carried", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: planCarryFamilyTokens()},
		{Key: "source_result_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "family_source", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: planCarryRouteSourceTokens()},
		{Key: "route_class", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: planCarryRouteClassTokens()},
		{Key: "route_disposition", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: planCarryRouteDispositionTokens()},
		{Key: "route_switched", Type: FieldBool, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
	},
}

// PlanCarryOutcome is the Info line (telemetry.go,
// SlogEngineTelemetry.RecordPlanCarryOutcome, CHAOS-5003) reporting the
// ATTEMPT of a plan carry, hit or miss. source_result_id is empty on every
// miss and is the origin on a hit.
var PlanCarryOutcome = Event{
	ID:                 "contextfabric.plan_carry_outcome",
	Msg:                "context fabric plan carry outcome",
	Level:              LevelInfo,
	Multiplicity:       MultiplicityZeroOrOnePerRequest,
	Attribution:        []string{"request_id"},
	BoundedAggregation: "at most one line per Investigate call, emitted whenever this turn resolved no family of its own and a carry was attempted (the not-attempted zero value emits none).",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "outcome", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{
			string(contextfabric.PlanCarryHit),
			string(contextfabric.PlanCarryMissNoReference),
			string(contextfabric.PlanCarryMissUnloadable),
			string(contextfabric.PlanCarryMissStaleGraphEpoch),
			string(contextfabric.PlanCarryMissNoPlan),
			string(contextfabric.PlanCarryMissStaleFamilyTable),
			string(contextfabric.PlanCarryMissConflictingPlans),
			string(contextfabric.PlanCarryMissQuestionDrift),
			string(contextfabric.PlanCarryMissQuestionIndeterminate),
			string(contextfabric.PlanCarryMissContinuationWithheld),
		}},
		{Key: "source_result_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "seed_source", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{
			string(contextfabric.CarrySeedNone),
			string(contextfabric.CarrySeedReceipt),
			string(contextfabric.CarrySeedParentField),
			string(contextfabric.CarrySeedBoth),
		}},
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
	},
}

// The three model decision variants (genkitruntime Runtime.logInterpretDecision,
// logSynthesizeDecision, logPhraseDecision) share ONE msg and are told apart by
// their `operation` field, which is why `operation` is part of Attribution: a
// certificate scoped to one variant never counts or validates another's line.
//
// ANSWER IDENTITY AND ATTEMPT IDENTITY ARE SEPARATE FIELDS: model_id,
// model_version and the receipt provider are the identity of whichever leg
// produced the served answer (the fallback's, after a fallback success), and
// primary_provider, primary_model_id and primary_model_version are the primary
// leg's own identity, which attempt_outcomes and attempt_elapsed_ms describe.

const modelDecisionMsg = "context fabric model decision"

// The empty token of each vocabulary below is the declared not-reached
// sentinel: the call returned before a receipt (outcome), before the primary
// leg failed (failure classification) or before the model output was read
// (axis source).
func modelReceiptOutcomeTokens() []string {
	vocab := contextfabric.ModelReceiptOutcomeVocabulary()
	tokens := []string{""}
	for _, member := range vocab {
		tokens = append(tokens, string(member))
	}
	return tokens
}

func modelPrimaryFailureTokens() []string {
	vocab := contextfabric.ModelPrimaryFailureVocabulary()
	tokens := []string{""}
	for _, member := range vocab {
		tokens = append(tokens, string(member))
	}
	return tokens
}

func interpretAxisSourceTokens() []string {
	vocab := contextfabric.InterpretAxisSourceVocabulary()
	tokens := []string{""}
	for _, member := range vocab {
		tokens = append(tokens, string(member))
	}
	return tokens
}

// modelDecisionIdentityFields: operation is empty on a call that returned
// before a receipt was built (an unauthenticated principal, an invalid request
// or an oversized payload). That empty operation, together with an empty
// attempt list, is the ruled NOT-REACHED sentinel (dictation 378 and the C3
// ruling, pinned by chaos5380_attempt_sequence_pins_test.go): the line still
// fires, because an observable that only fires on the paths that got far
// enough cannot tell "not reached" from "reached and fine". It is declared
// here because it is a ruled value of the line, not a defect.
func modelDecisionIdentityFields(operation string) []Field {
	return []Field{
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "org_id_hash", Type: FieldString, Presence: PresenceRequired},
		{Key: "operation", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{operation, ""}},
		{Key: "outcome", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: modelReceiptOutcomeTokens()},
		{Key: "attempts", Type: FieldInt, Presence: PresenceRequired},
	}
}

func modelDecisionAttemptFields() []Field {
	return []Field{
		{Key: "attempts_total", Type: FieldInt, Presence: PresenceRequired},
		{Key: "attempts_retried", Type: FieldInt, Presence: PresenceRequired},
		{Key: "attempt_outcomes", Type: FieldString, Presence: PresenceRequired},
		{Key: "attempt_elapsed_ms", Type: FieldString, Presence: PresenceRequired},
	}
}

func modelDecisionPrimaryFields() []Field {
	return []Field{
		{Key: "fallback_attempts_total", Type: FieldInt, Presence: PresenceRequired},
		{Key: "primary_provider", Type: FieldString, Presence: PresenceRequired},
		{Key: "primary_model_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "primary_model_version", Type: FieldString, Presence: PresenceRequired},
	}
}

func concatFields(groups ...[]Field) []Field {
	var out []Field
	for _, group := range groups {
		out = append(out, group...)
	}
	return out
}

// ModelInterpretDecision is the Info line Runtime.logInterpretDecision writes
// once per InterpretQuestion call, whatever its outcome.
var ModelInterpretDecision = Event{
	RequiredOnlyConstruction: true,
	ID:                       "genkitruntime.model_interpret_decision",
	Msg:                      modelDecisionMsg,
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityExactlyOnePerRequest,
	Attribution:              []string{"request_id", "operation"},
	BoundedAggregation:       "exactly one line per InterpretQuestion call, written from the call's deferred exit so a failure at any step still reports.",
	Fields: concatFields(
		modelDecisionIdentityFields("interpret"),
		[]Field{
			{Key: "fallback_used", Type: FieldBool, Presence: PresenceRequired},
			{Key: "primary_failure_classification", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: modelPrimaryFailureTokens()},
			{Key: "axis_source", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: interpretAxisSourceTokens()},
			{Key: "decoding_seed", Type: FieldInt, Presence: PresenceRequired},
			{Key: "sample", Type: FieldInt, Presence: PresenceRequired},
			{Key: "initial_sample", Type: FieldInt, Presence: PresenceRequired},
			{Key: "redraws", Type: FieldInt, Presence: PresenceRequired},
			{Key: "model_id", Type: FieldString, Presence: PresenceRequired},
			{Key: "model_version", Type: FieldString, Presence: PresenceRequired},
			{Key: "prompt_version", Type: FieldString, Presence: PresenceRequired},
			{Key: "interpretation_source", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"server"}},
		},
		modelDecisionAttemptFields(),
		modelDecisionPrimaryFields(),
		[]Field{
			{Key: "resynthesis_deadline_remaining_ms", Type: FieldInt, Presence: PresenceConditional, Applicability: "written when an interpretation redraw decision consulted the caller's remaining request deadline"},
			{Key: "resynthesis_deadline_reserved_ms", Type: FieldInt, Presence: PresenceConditional, Applicability: "written with resynthesis_deadline_remaining_ms"},
			{Key: "resynthesis_stopped_for_deadline", Type: FieldBool, Presence: PresenceConditional, Applicability: "written with resynthesis_deadline_remaining_ms"},
			{Key: "rejection_reason", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the call ended in a rejection of the model's interpretation"},
			{Key: "rejected_fact_kind", Type: FieldString, Presence: PresenceConditional, Applicability: "written alongside rejection_reason when the rejecting rule was fact_requirement_kind_invalid; the one model-authored value on the line, sanitised and bounded"},
		},
	),
}

// ModelSynthesizeDecision is the Info line Runtime.logSynthesizeDecision
// writes once per SynthesizeAnswer call.
var ModelSynthesizeDecision = Event{
	RequiredOnlyConstruction: true,
	ID:                       "genkitruntime.model_synthesize_decision",
	Msg:                      modelDecisionMsg,
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityExactlyOnePerRequest,
	Attribution:              []string{"request_id", "operation"},
	BoundedAggregation:       "exactly one line per SynthesizeAnswer call, written from the call's deferred exit so a failure at any step still reports.",
	Fields: concatFields(
		modelDecisionIdentityFields("synthesize"),
		[]Field{
			{Key: "fallback_used", Type: FieldBool, Presence: PresenceRequired},
			{Key: "primary_failure_classification", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: modelPrimaryFailureTokens()},
			{Key: "drivers", Type: FieldInt, Presence: PresenceRequired},
			{Key: "findings", Type: FieldInt, Presence: PresenceRequired},
			{Key: "claims", Type: FieldInt, Presence: PresenceRequired},
			{Key: "evidence_refs", Type: FieldInt, Presence: PresenceRequired},
			{Key: "model_id", Type: FieldString, Presence: PresenceRequired},
			{Key: "model_version", Type: FieldString, Presence: PresenceRequired},
			{Key: "prompt_version", Type: FieldString, Presence: PresenceRequired},
		},
		modelDecisionAttemptFields(),
		modelDecisionPrimaryFields(),
		[]Field{
			{Key: "draws_total", Type: FieldInt, Presence: PresenceConditional, Applicability: "written when the draw loop judged at least one draft; a pure transport failure carries no draw fields"},
			{Key: "draws_retried", Type: FieldInt, Presence: PresenceConditional, Applicability: "written with draws_total"},
			{Key: "draw_outcomes", Type: FieldString, Presence: PresenceConditional, Applicability: "written with draws_total"},
			{Key: "draw_output_digests", Type: FieldString, Presence: PresenceConditional, Applicability: "written with draws_total"},
			{Key: "draw_rejected_clauses", Type: FieldString, Presence: PresenceConditional, Applicability: "written with draws_total"},
			{Key: "draw_rejected_reasons", Type: FieldString, Presence: PresenceConditional, Applicability: "written with draws_total"},
			{Key: "resynthesis_deadline_remaining_ms", Type: FieldInt, Presence: PresenceConditional, Applicability: "written when the loop consulted the caller's remaining request deadline"},
			{Key: "resynthesis_deadline_reserved_ms", Type: FieldInt, Presence: PresenceConditional, Applicability: "written with resynthesis_deadline_remaining_ms"},
			{Key: "resynthesis_stopped_for_deadline", Type: FieldBool, Presence: PresenceConditional, Applicability: "written with resynthesis_deadline_remaining_ms"},
			{Key: "rejection_reason", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the call ended in a rejection of the model's draft"},
			{Key: "fact_group_size", Type: FieldInt, Presence: PresenceConditional, Applicability: "written when the accepted or rejected draft carried a fact group"},
			{Key: "grounded_beyond_first", Type: FieldInt, Presence: PresenceConditional, Applicability: "written with fact_group_size, including a measured zero"},
		},
	),
}

// ModelPhraseDecision is the Info line Runtime.logPhraseDecision writes once
// per PhraseOffers call. Its operation is empty when the call returned before a
// receipt was built, which is why the empty value is declared.
var ModelPhraseDecision = Event{
	ID:                 "genkitruntime.model_phrase_decision",
	Msg:                modelDecisionMsg,
	Level:              LevelInfo,
	Multiplicity:       MultiplicityExactlyOnePerRequest,
	Attribution:        []string{"request_id", "operation"},
	BoundedAggregation: "exactly one line per PhraseOffers call, including a call that returned before the model was reached.",
	Fields: concatFields(
		[]Field{
			{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
			{Key: "org_id_hash", Type: FieldString, Presence: PresenceRequired},
			{Key: "operation", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"phrase_offers", ""}},
			{Key: "outcome", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: modelReceiptOutcomeTokens()},
			{Key: "attempts", Type: FieldInt, Presence: PresenceRequired},
			{Key: "model_id", Type: FieldString, Presence: PresenceRequired},
			{Key: "model_version", Type: FieldString, Presence: PresenceRequired},
			{Key: "prompt_version", Type: FieldString, Presence: PresenceRequired},
		},
		modelDecisionAttemptFields(),
	),
}

// ModelPlanReadsDecision is the Info line Runtime.logPlanReadsDecision writes
// once per PlanReads call (CHAOS-13002). Its operation is empty when the call
// returned before a receipt was built.
var ModelPlanReadsDecision = Event{
	ID:                 "genkitruntime.model_plan_reads_decision",
	Msg:                modelDecisionMsg,
	Level:              LevelInfo,
	Multiplicity:       MultiplicityZeroOrOnePerRequest,
	Attribution:        []string{"request_id", "operation"},
	BoundedAggregation: "at most one line per investigation: one per PlanReads call, including a call that returned before the model was reached, and the engine calls the planner at most once per turn.",
	Fields: concatFields(
		[]Field{
			{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
			{Key: "org_id_hash", Type: FieldString, Presence: PresenceRequired},
			{Key: "operation", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"plan_reads", ""}},
			{Key: "outcome", Type: FieldString, Presence: PresenceRequired},
			{Key: "attempts", Type: FieldInt, Presence: PresenceRequired},
			{Key: "model_id", Type: FieldString, Presence: PresenceRequired},
			{Key: "model_version", Type: FieldString, Presence: PresenceRequired},
			{Key: "prompt_version", Type: FieldString, Presence: PresenceRequired},
		},
		modelDecisionAttemptFields(),
	),
}

// factScopeExpansionDegradedOutcomes and factScopeExpansionServedOutcomes
// split the outcome vocabulary exactly as factScopeGapDegrades does: a degraded
// outcome writes the Warn line, every other writes the Info line.
var factScopeExpansionDegradedOutcomes = []string{
	string(contextfabric.FactScopePolicyUnavailable), string(contextfabric.FactScopeExpandedPartial),
	string(contextfabric.FactScopeFailed), string(contextfabric.FactScopeTargetKindMismatch),
	string(contextfabric.FactScopeMatchedUnauthorized),
}

var factScopeExpansionServedOutcomes = []string{
	string(contextfabric.FactScopeNotNeeded), string(contextfabric.FactScopeExpanded), string(contextfabric.FactScopeAttemptedEmpty),
}

// FactScopeExpansionGap is the Warn line SlogEngineTelemetry.RecordFactScopeExpansion
// writes when a fact family could not be fully reached from the resolved subjects
// (the answer has a hole), once per (requirement, origin kind, policy).
var FactScopeExpansionGap = Event{
	ID:                       "contextfabric.fact_scope_expansion_gap",
	RequiredOnlyConstruction: true,
	Msg:                      "context fabric fact scope expansion left a gap",
	Level:                    LevelWarn,
	Multiplicity:             MultiplicityZeroOrOnePerRequest,
	Attribution:              []string{"request_id", "requirement_kind", "origin_kind", "policy"},
	BoundedAggregation:       "at most one line per (requirement kind, origin kind, policy) decision the resolver reaches in a request.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "requirement_kind", Type: FieldString, Presence: PresenceRequired},
		{Key: "origin_kind", Type: FieldString, Presence: PresenceRequired},
		{Key: "target_kind", Type: FieldString, Presence: PresenceRequired},
		{Key: "policy", Type: FieldString, Presence: PresenceRequired},
		{Key: "basis", Type: FieldString, Presence: PresenceRequired},
		{Key: "axis", Type: FieldString, Presence: PresenceRequired},
		{Key: "outcome", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: factScopeExpansionDegradedOutcomes},
		{Key: "origin_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "candidate_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "admitted_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "authorization_dropped_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "temporal_dropped_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "unbounded_validity_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "malformed_touch_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "duplicate_add_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "missing_next_hop_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "target_kind_mismatch_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "truncated", Type: FieldBool, Presence: PresenceRequired},
		{Key: "failure_class", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.FactScopeFailureClassLineVocabulary()},
		// Open keys: the expander owns the source vocabulary (team attribution sources, link tiers, team_repo_ownership); nil when nothing was counted, which slog writes as null.
		{Key: "attribution_source_counts", Type: FieldCountMap, Presence: PresenceRequired, Nullable: true},
		{Key: "target_limit", Type: FieldInt, Presence: PresenceRequired},
		{Key: "census_complete", Type: FieldBool, Presence: PresenceRequired},
		{Key: "authorized_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "repo_less_candidate_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "repo_less_admitted_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "repo_less_authorization_dropped_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "organization_grant_authorized_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "direct_repo_authorized_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "project_ownership_authorized_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "pr_link_authorized_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "project_ownership_admitted_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "pr_link_admitted_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "excluded_explicit_text_link_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "excluded_heuristic_link_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "authorization_grant_measured", Type: FieldBool, Presence: PresenceRequired},
		{Key: "authorization_grant_organization_wide", Type: FieldBool, Presence: PresenceRequired},
		{Key: "authorization_grant_exact_selectors", Type: FieldInt, Presence: PresenceRequired},
		{Key: "authorization_grant_owner_selectors", Type: FieldInt, Presence: PresenceRequired},
		{Key: "orphaned_repository_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "ambiguous_origin_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "unknown_attribution_source_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "scope_query_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "scope_rows_returned", Type: FieldInt, Presence: PresenceRequired},
		{Key: "roots_complete", Type: FieldBool, Presence: PresenceRequired},
		{Key: "shared_target_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "decision_reason", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.FactScopeDecisionReasonLineVocabulary()},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the request context carries a request ID"},
	},
}

// FactScopeExpansionDecision is the Info line for the same decision when the
// answer was not degraded (the system working).
var FactScopeExpansionDecision = Event{
	ID:                       "contextfabric.fact_scope_expansion_decision",
	RequiredOnlyConstruction: true,
	Msg:                      "context fabric fact scope expansion outcome",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrOnePerRequest,
	Attribution:              []string{"request_id", "requirement_kind", "origin_kind", "policy"},
	BoundedAggregation:       "at most one line per (requirement kind, origin kind, policy) decision the resolver reaches in a request.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "requirement_kind", Type: FieldString, Presence: PresenceRequired},
		{Key: "origin_kind", Type: FieldString, Presence: PresenceRequired},
		{Key: "target_kind", Type: FieldString, Presence: PresenceRequired},
		{Key: "policy", Type: FieldString, Presence: PresenceRequired},
		{Key: "basis", Type: FieldString, Presence: PresenceRequired},
		{Key: "axis", Type: FieldString, Presence: PresenceRequired},
		{Key: "outcome", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: factScopeExpansionServedOutcomes},
		{Key: "origin_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "candidate_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "admitted_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "authorization_dropped_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "temporal_dropped_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "unbounded_validity_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "malformed_touch_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "duplicate_add_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "missing_next_hop_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "target_kind_mismatch_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "truncated", Type: FieldBool, Presence: PresenceRequired},
		{Key: "failure_class", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.FactScopeFailureClassLineVocabulary()},
		// Open keys: the expander owns the source vocabulary (team attribution sources, link tiers, team_repo_ownership); nil when nothing was counted, which slog writes as null.
		{Key: "attribution_source_counts", Type: FieldCountMap, Presence: PresenceRequired, Nullable: true},
		{Key: "target_limit", Type: FieldInt, Presence: PresenceRequired},
		{Key: "census_complete", Type: FieldBool, Presence: PresenceRequired},
		{Key: "authorized_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "repo_less_candidate_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "repo_less_admitted_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "repo_less_authorization_dropped_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "organization_grant_authorized_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "direct_repo_authorized_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "project_ownership_authorized_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "pr_link_authorized_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "project_ownership_admitted_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "pr_link_admitted_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "excluded_explicit_text_link_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "excluded_heuristic_link_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "authorization_grant_measured", Type: FieldBool, Presence: PresenceRequired},
		{Key: "authorization_grant_organization_wide", Type: FieldBool, Presence: PresenceRequired},
		{Key: "authorization_grant_exact_selectors", Type: FieldInt, Presence: PresenceRequired},
		{Key: "authorization_grant_owner_selectors", Type: FieldInt, Presence: PresenceRequired},
		{Key: "orphaned_repository_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "ambiguous_origin_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "unknown_attribution_source_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "scope_query_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "scope_rows_returned", Type: FieldInt, Presence: PresenceRequired},
		{Key: "roots_complete", Type: FieldBool, Presence: PresenceRequired},
		{Key: "shared_target_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "decision_reason", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.FactScopeDecisionReasonLineVocabulary()},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the request context carries a request ID"},
	},
}

// CohortRanked is the Info line SlogEngineTelemetry.RecordCohortRanked writes
// once per ranking of a served cohort (CHAOS-4398): counts and closed
// vocabularies only, never a team name or a score. Its three count maps are
// closed: the key sets are the producer's own constants.
var CohortRanked = Event{
	ID:                       "contextfabric.cohort_ranked",
	RequiredOnlyConstruction: true,
	Msg:                      "context fabric cohort ranked",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrOnePerRequest,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "at most one line per Investigate call that ranks a cohort.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "cohort_kind", Type: FieldString, Presence: PresenceRequired},
		{Key: "member_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "formula_version", Type: FieldString, Presence: PresenceRequired},
		{Key: "score_meaning", Type: FieldString, Presence: PresenceRequired},
		{Key: "judgment_mismatch", Type: FieldBool, Presence: PresenceRequired},
		{Key: "requested_judgment_kind", Type: FieldString, Presence: PresenceRequired},
		{Key: "degraded_member_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "signals_available", Type: FieldCountMap, Presence: PresenceRequired, ClosedVocabulary: contextfabric.CohortRankedLineVocabulary("signals_available")},
		{Key: "outcome_counts", Type: FieldCountMap, Presence: PresenceRequired, ClosedVocabulary: contextfabric.CohortRankedLineVocabulary("outcome_counts")},
		{Key: "investment_mix_source_counts", Type: FieldCountMap, Presence: PresenceRequired, ClosedVocabulary: contextfabric.CohortRankedLineVocabulary("investment_mix_source_counts")},
		{Key: "read_attribution_carried", Type: FieldBool, Presence: PresenceRequired},
		{Key: "deficiency_zero_withheld", Type: FieldInt, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the request context carries a request ID"},
	},
}

// CohortDriverNarration is the Info line
// SlogEngineTelemetry.RecordCohortDriverNarration writes once per narration
// pass, whatever its outcome (CHAOS-4398 PR3b). drivers_skipped is closed and
// nullable: the early outcomes (no drivers, budget exhausted) leave the map nil.
var CohortDriverNarration = Event{
	ID:                       "contextfabric.cohort_driver_narration",
	RequiredOnlyConstruction: true,
	Msg:                      "context fabric cohort driver narration",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrOnePerRequest,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "at most one line per Investigate call that narrates cohort drivers.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "outcome", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.CohortDriverNarrationLineVocabulary("outcome")},
		{Key: "judgments_emitted", Type: FieldInt, Presence: PresenceRequired},
		{Key: "facts_minted", Type: FieldInt, Presence: PresenceRequired},
		{Key: "members_narrated", Type: FieldInt, Presence: PresenceRequired},
		{Key: "members_skipped_no_evidence", Type: FieldInt, Presence: PresenceRequired},
		{Key: "drivers_skipped", Type: FieldCountMap, Presence: PresenceRequired, Nullable: true, ClosedVocabulary: contextfabric.CohortDriverNarrationLineVocabulary("drivers_skipped")},
		{Key: "answer_narrative_recomposed", Type: FieldBool, Presence: PresenceRequired},
		{Key: "narration_allocator", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.CohortDriverNarrationLineVocabulary("narration_allocator")},
		{Key: "narration_allocated_items", Type: FieldInt, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the request context carries a request ID"},
	},
}

// investigationShapeLineTokens, investigationStatusLineTokens and
// serverStatusBasisLineTokens read the closed vocabularies of the engine lines
// from the producers' own definitions, never from a copy.
func investigationShapeLineTokens() []string {
	vocab := contractsv1.ContextFabricInvestigationShapeVocabulary()
	out := make([]string, 0, len(vocab))
	for _, member := range vocab {
		out = append(out, string(member))
	}
	return out
}

func renderKindLineTokens() []string {
	vocab := contractsv1.ContextFabricRenderKindVocabulary()
	out := make([]string, 0, len(vocab))
	for _, member := range vocab {
		out = append(out, string(member))
	}
	return out
}

func renderPresentationLineTokens() []string {
	vocab := contractsv1.ContextFabricRenderPresentationVocabulary()
	out := make([]string, 0, len(vocab)+1)
	for _, member := range vocab {
		out = append(out, string(member))
	}
	return append(out, contextfabric.RenderShapePresentationNoneLineToken)
}

func investigationStatusLineTokens() []string {
	return []string{
		string(contractsv1.ContextFabricInvestigationComplete), string(contractsv1.ContextFabricInvestigationPartial),
		string(contractsv1.ContextFabricInvestigationDegraded), string(contractsv1.ContextFabricInvestigationClarificationRequired),
		string(contractsv1.ContextFabricInvestigationNoMatch),
	}
}

func serverStatusBasisLineTokens() []string {
	vocab := contextfabric.ServerStatusBasisVocabulary()
	out := make([]string, 0, len(vocab))
	for _, member := range vocab {
		out = append(out, string(member))
	}
	return out
}

// RenderShapeSelectionSummary is the Info summary line of the render shape selector (CHAOS-4415): counts and an accounting verdict. The shapes the selector chose ride on this one record as a bounded list.
var RenderShapeSelectionSummary = Event{
	ID:                       "contextfabric.render_shape_selection_summary",
	RequiredOnlyConstruction: true,
	Msg:                      "context fabric render shape selection",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityExactlyOnePerRequest,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "exactly one line per render shape selection pass, written even when nothing was selected so a zero is a statement and not an absent line.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "question_shape", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: investigationShapeLineTokens()},
		{Key: "render_shapes_selected", Type: FieldInt, Presence: PresenceRequired},
		{Key: "render_shape_rules_skipped", Type: FieldInt, Presence: PresenceRequired},
		{Key: "render_shape_members_truncated", Type: FieldInt, Presence: PresenceRequired},
		{Key: "render_shape_trends_omitted", Type: FieldInt, Presence: PresenceRequired},
		{Key: "render_shape_comparison_measures_left_out", Type: FieldInt, Presence: PresenceRequired},
		{Key: "render_shape_landscape_sides_left_out", Type: FieldInt, Presence: PresenceRequired},
		{Key: "render_shape_tables_cadence_withheld", Type: FieldInt, Presence: PresenceRequired},
		{Key: "render_shape_accounting", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"ok", "violated"}},
		{Key: "selected_shapes", Type: FieldObjectSlice, Presence: PresenceRequired, MaxItems: contractsv1.ContextFabricRenderShapesMaxCount, Fields: []Field{
			{Key: "render_shape_kind", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: renderKindLineTokens()},
			{Key: "render_shape_presentation", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: renderPresentationLineTokens()},
			{Key: "render_shape_rule", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.RenderShapeRuleLineVocabulary()},
			{Key: "render_shape_series", Type: FieldInt, Presence: PresenceRequired},
			{Key: "render_shape_points", Type: FieldInt, Presence: PresenceRequired},
		}},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the request context carries a request ID"},
	},
}

// RenderShapeRuleSkipped is the Info line for a render shape rule that chose nothing, with the closed reason it chose nothing.
var RenderShapeRuleSkipped = Event{
	ID:                       "contextfabric.render_shape_rule_skipped",
	RequiredOnlyConstruction: true,
	Msg:                      "context fabric render shape rule skipped",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrOnePerRequest,
	Attribution:              []string{"request_id", "render_shape_rule"},
	BoundedAggregation:       "at most one line per render shape rule per selection pass: the selector accounts every rule exactly once, selected or skipped.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "question_shape", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: investigationShapeLineTokens()},
		{Key: "render_shape_rule", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.RenderShapeRuleLineVocabulary()},
		{Key: "render_shape_skip_reason", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.RenderShapeSkipReasonLineVocabulary()},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the request context carries a request ID"},
	},
}

// InterpretationEnsembleGap is the Warn line for an interpretation ensemble that did not reach quorum (CHAOS-5638): the turn was configured to measure agreement and did not.
var InterpretationEnsembleGap = Event{
	ID:                       "contextfabric.interpretation_ensemble_gap",
	RequiredOnlyConstruction: true,
	Msg:                      "context fabric interpretation ensemble did not reach quorum",
	Level:                    LevelWarn,
	Multiplicity:             MultiplicityZeroOrOnePerRequest,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "at most one line per interpretation ensemble, written at Warn when quorum was not met.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "requested", Type: FieldInt, Presence: PresenceRequired},
		{Key: "primary_succeeded", Type: FieldInt, Presence: PresenceRequired},
		{Key: "fallback_served", Type: FieldInt, Presence: PresenceRequired},
		{Key: "failed", Type: FieldInt, Presence: PresenceRequired},
		{Key: "quorum_met", Type: FieldBool, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the request context carries a request ID"},
	},
}

// InterpretationEnsembleResolved is the Info line for an interpretation ensemble that reached quorum.
var InterpretationEnsembleResolved = Event{
	ID:                       "contextfabric.interpretation_ensemble_resolved",
	RequiredOnlyConstruction: true,
	Msg:                      "context fabric interpretation ensemble resolved",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrOnePerRequest,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "at most one line per interpretation ensemble, written at Info when quorum was met.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "requested", Type: FieldInt, Presence: PresenceRequired},
		{Key: "primary_succeeded", Type: FieldInt, Presence: PresenceRequired},
		{Key: "fallback_served", Type: FieldInt, Presence: PresenceRequired},
		{Key: "failed", Type: FieldInt, Presence: PresenceRequired},
		{Key: "quorum_met", Type: FieldBool, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the request context carries a request ID"},
	},
}

// ServerStatusShadowLine is the Info line comparing the model-reported status with the server-derived one (CHAOS-4452 stage 2).
var ServerStatusShadowLine = Event{
	ID:                       "contextfabric.server_status_shadow",
	RequiredOnlyConstruction: true,
	Msg:                      "context fabric server status shadow",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrOnePerRequest,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "at most one line per investigation that reaches assembly with a plan.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "model_status", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: investigationStatusLineTokens()},
		// Empty when the derivation declined to give a verdict (no plan, no frame, unobservable): DECLINED, not a status.
		{Key: "server_status", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: append([]string{""}, investigationStatusLineTokens()...)},
		{Key: "basis", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: serverStatusBasisLineTokens()},
		{Key: "derived", Type: FieldBool, Presence: PresenceRequired},
		{Key: "disagreed", Type: FieldBool, Presence: PresenceRequired},
		{Key: "version", Type: FieldString, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the request context carries a request ID"},
	},
}

// FactRootRefused is the Warn line of a fact-root re-check refusal: resolution committed a subject the caller may not see. Counts and kinds only, never ids or labels.
var FactRootRefused = Event{
	ID:                       "contextfabric.fact_root_refused",
	RequiredOnlyConstruction: true,
	Msg:                      "context fabric fact root refused",
	Level:                    LevelWarn,
	Multiplicity:             MultiplicityZeroOrOnePerRequest,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "at most one line per request: the fact-root re-check runs once after resolution commits its roots.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "reason", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: arrayTokens(factRootRefusedReasonArr[:])},
		{Key: "refused_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "denied_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "absent_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "refused_kinds", Type: FieldStringSlice, Presence: PresenceRequired, ClosedVocabulary: arrayTokens(storedResultSubjectKindArr[:])},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the request context carries a request ID"},
	},
}

func intPtr(n int) *int { return &n }

var (
	answerabilityRoleAlt        = "(" + strings.Join(contextfabric.AnswerabilityRoleVocabulary(), "|") + ")"
	answerabilityStateAlt       = "(" + strings.Join(contextfabric.AnswerabilityRoleStateVocabulary(), "|") + ")"
	answerabilityKindAlt        = "(undeclared|" + strings.Join(arrayTokens(storedResultSubjectKindArr[:]), "|") + ")"
	answerabilitySlot           = answerabilityRoleAlt + ":" + answerabilityKindAlt + ":" + answerabilityStateAlt
	answerabilityRolePattern    = "^(none|" + answerabilitySlot + "(," + answerabilitySlot + ")*)$"
	answerabilityAdvancePattern = "^(none|" + answerabilityRoleAlt + ":(" + strings.Join(arrayTokens(storedResultSubjectKindArr[:]), "|") + "))$"
)

var (
	factKindArr     = contractsv1.ContextFabricFactKindVocabulary()
	kindListPattern = noneOrJoinedPattern(arrayTokens(storedResultSubjectKindArr[:]))
	refusalBasisArr = contractsv1.ContextFabricRefusalBasisVocabulary()
)

func noneOrJoinedPattern(members []string) string {
	one := "(" + strings.Join(members, "|") + ")"
	return "^(none|" + one + "(," + one + ")*)$"
}

// The per-request line bounds below are derived from the engine's call sites,
// and bound_pins_test.go (package contextfabric_test) recomputes each one from
// the package source, so a new call site or a larger loop fails there until
// the bound is reviewed. passesPerRequest is the number of attempts a request
// makes at the recording: the first pass and the synthesis retry, or the answer
// reuse attempt and its work item sub-attempt.
const (
	passesPerRequest = 2
	// window canonicalization: 5 RecordWindowCanonicalization call sites.
	windowCanonicalizationMaxLines = 5 * passesPerRequest
	// prior subject receipts skipped: 1 call site.
	priorSubjectReceiptsSkippedMaxLines = 1 * passesPerRequest
	// prior subject receipt skip reason: one call site per reason, and the scope is the reason.
	priorSubjectReceiptSkipReasonMaxLines = 1 * passesPerRequest
	// commit affirmation retraction and commit kept: one call in a loop over the committed subjects, published once.
	commitAffirmationRetractionMaxLines = contractsv1.ContextFabricProjectedSubjectsMaxCount
	commitKeptByNoMemberFoundMaxLines   = contractsv1.ContextFabricProjectedSubjectsMaxCount
	// answer reuse outcome: 16 call sites of recordReuseOutcome and recordRecheckedOutcome, each at most once per attempt.
	answerReuseOutcomeMaxLines = 16 * passesPerRequest
	// answer reuse containment: 3 recordReuseContainment call sites.
	answerReuseContainmentMaxLines = 3 * passesPerRequest
	// stored answerability: 2 call sites of the reuse surface, and the scope is the surface.
	storedAnswerabilityMaxLines = 2 * passesPerRequest
	// answer reuse served request id: 2 call sites.
	answerReuseServedRequestIDMaxLines = 2 * passesPerRequest

	// read requirement population: one call site emitting once per served result, one line per outcome row.
	readRequirementPopulationMaxLines = contractsv1.ContextFabricPlanRequirementOutcomeMaxCount
	// coverPassesPerRequest is the number of answer passes that publish cover rows: the first synthesis, the second attempt (the budget retry or the candidate narrowing re-finalize), and the candidate narrowing re-finalize after a retry. The decisive fit publishes none; bound_pins_test.go reads this count from the answerPass constants.
	coverPassesPerRequest = 3
	// observation cover: one call site, one line per row of each pass.
	observationCoverMaxLines = contractsv1.ContextFabricPlanRequirementOutcomeMaxCount * coverPassesPerRequest
	// membership cardinality: 2 call sites (fresh and reused result).
	membershipCardinalityMaxLines = 2 * passesPerRequest
	// budget assertion: 11 finalizeServed call sites (one per exit).
	budgetAssertionMaxLines = 11 * passesPerRequest
	// item accounting disagreement: 3 call sites.
	itemAccountingMaxLines = 3 * passesPerRequest
)

const requestIDApplicability = "written when the request context carries a request ID"

// WindowBinderOutcome is the Info line of the temporal binder's proposal for a question: the closed reason, the routed window and grammar, and how many spans were bound.
var WindowBinderOutcome = Event{
	ID:                       "contextfabric.window_binder_outcome",
	Msg:                      "context fabric window binder outcome",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrOnePerRequest,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "at most one line per investigation, written when the binder proposes.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "surface", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.ConsumerSurfaceLogClassVocabulary()},
		{Key: "reason", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.WindowBindReasonVocabulary()},
		{Key: "relative_id", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.RelativeWindowIDLogVocabulary()},
		{Key: "grammar", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.WindowBindGrammarVocabulary()},
		{Key: "spans_bound", Type: FieldInt, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: requestIDApplicability},
	},
}

// StatedWindowAxisDecision is the Info line of the axis decision for a window the caller stated: where it came from, the axis the interpreter proposed, the axis executed, and the closed outcome.
var StatedWindowAxisDecision = Event{
	ID:                       "contextfabric.stated_window_axis_decision",
	Msg:                      "context fabric stated window axis decision",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrManyPerRequest,
	MaxLinesPerScope:         2,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "at most two lines per investigation: the calendar commit withdrawal (a series or comparison frame, or an as-of reading) and then one of the mutually exclusive stated window branches that follow.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "surface", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.ConsumerSurfaceLogClassVocabulary()},
		{Key: "origin", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.StatedWindowOriginVocabulary()},
		{Key: "interpreted_axis", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.TemporalAxisLogVocabulary()},
		{Key: "executed_axis", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.TemporalAxisLogVocabulary()},
		{Key: "outcome", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.StatedWindowAxisOutcomeVocabulary()},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: requestIDApplicability},
	},
}

// WindowGatedForConfirmation is the Info line of a window the investigation gated for the caller's confirmation: the origin, and the relative id, provenance and class of the window offered.
var WindowGatedForConfirmation = Event{
	ID:                       "contextfabric.window_gated_for_confirmation",
	Msg:                      "context fabric window gated for confirmation",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrOnePerRequest,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "at most one line per investigation: the gate ends the pass.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "surface", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.ConsumerSurfaceLogClassVocabulary()},
		{Key: "origin", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.WindowGatedOriginVocabulary()},
		{Key: "relative_id", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.RelativeWindowIDLogVocabulary()},
		{Key: "provenance", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.WindowProvenanceLogVocabulary()},
		{Key: "window_class", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.WindowClassLogVocabulary()},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: requestIDApplicability},
	},
}

// WindowCanonicalizationOutcome is the Info line of how an investigation's window was settled, or vetoed.
var WindowCanonicalizationOutcome = Event{
	ID:                       "contextfabric.window_canonicalization_outcome",
	Msg:                      "context fabric window canonicalization outcome",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrManyPerRequest,
	MaxLinesPerScope:         windowCanonicalizationMaxLines,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "one line per canonicalization recording.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "outcome", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.WindowCanonicalizationOutcomeVocabulary()},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: requestIDApplicability},
	},
}

// PlanOperandReads is the Info line of what a comparison turn's operand read rows added to the plan (CHAOS-12596).
var PlanOperandReads = Event{
	ID:                       "contextfabric.plan_operand_reads",
	Msg:                      "context fabric plan operand reads",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrOnePerRequest,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "at most one line per investigation: recorded once, when the plan is built and the turn has an operand read row.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "operand_rows", Type: FieldInt, Presence: PresenceRequired},
		{Key: "kinds_named", Type: FieldInt, Presence: PresenceRequired},
		{Key: "kinds_added", Type: FieldInt, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: requestIDApplicability},
	},
}

// PlanSubjectObligationReads is the Info line of what a committed subject's own required read obligations added to the fact read (CHAOS-12710).
var PlanSubjectObligationReads = Event{
	ID:                       "contextfabric.plan_subject_obligation_reads",
	Msg:                      "context fabric plan subject obligation reads",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrOnePerRequest,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "at most one line per investigation: recorded once, when the plan is built and the committed subject has a read row that requires its kinds.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "subject_rows", Type: FieldInt, Presence: PresenceRequired},
		{Key: "kinds_named", Type: FieldInt, Presence: PresenceRequired},
		{Key: "kinds_added", Type: FieldInt, Presence: PresenceRequired},
		{Key: "added_kinds", Type: FieldStringSlice, Presence: PresenceRequired, ClosedVocabulary: arrayTokens(factKindArr[:]), Applicability: "the kinds the fact read gained only because the committed subject's read obligations require them, in fact-kind vocabulary order; empty when an earlier group already asked for every required kind. Its length is kinds_added"},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: requestIDApplicability},
	},
}

// ReadFallbackDecision is the Info line of a turn's read fallback decision
// (CHAOS-13002): why the family could not serve the question, what became of
// the fallback, and how many kinds the read planner added. Closed labels and
// a count only.
var ReadFallbackDecision = Event{
	ID:                       "contextfabric.read_fallback_decision",
	Msg:                      "context fabric read fallback decision",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrOnePerRequest,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "at most one line per investigation: recorded once, at the plan seam, by every turn that reaches it.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "reason", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: append([]string{"none"}, arrayTokens(contractsv1.ContextFabricReadFallbackReasonVocabulary())...)},
		{Key: "trigger", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: append([]string{"none"}, arrayTokens(contextfabric.ReadFallbackTriggerVocabulary())...)},
		{Key: "outcome", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: arrayTokens(contextfabric.ReadFallbackOutcomeVocabulary())},
		{Key: "planned_kinds", Type: FieldInt, Presence: PresenceRequired},
		{Key: "error_class", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: append([]string{""}, contextfabric.ReadPlannerErrorClassVocabulary()...)},
		{Key: "rejection", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: append([]string{""}, arrayTokens(contextfabric.ReadPlanRejectionVocabulary())...)},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: requestIDApplicability},
	},
}

// WindowClassification is the Info line of the window-class decision a current-axis turn with no request window draws its default from (CHAOS-12595).
var WindowClassification = Event{
	ID:                       "contextfabric.window_classification",
	Msg:                      "context fabric window classification",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrOnePerRequest,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "at most one line per investigation: recorded once, before the window gate.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "model_class", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.WindowClassLogVocabulary()},
		{Key: "window_class", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.WindowClassLogVocabulary()},
		{Key: "source", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.WindowClassSourceVocabulary()},
		{Key: "confidence", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.WindowConfidenceLogVocabulary()},
		{Key: "basis", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.WindowClassBasisVocabulary()},
		{Key: "downgraded", Type: FieldBool, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: requestIDApplicability},
	},
}

// InferredWindowGate is the Info line of what the class-default window gate decided for a turn on an inferred window, and why (CHAOS-4451).
var InferredWindowGate = Event{
	ID:                       "contextfabric.inferred_window_gate",
	Msg:                      "context fabric inferred window gate",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrOnePerRequest,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "at most one line per investigation: written once, when the class-default gate decides a turn whose window was inferred and clarification is allowed.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "decision", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.InferredWindowGateDecisionVocabulary()},
		{Key: "basis", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.InferredWindowGateBasisVocabulary()},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: requestIDApplicability},
	},
}

// InterpretationTerms is the Info line of what one interpretation kept of the question: the subject-term count, the stated kind, whether the question text binds a handle, and whether a term has a repository slug's shape (CHAOS-12632). No question text.
var InterpretationTerms = Event{
	ID:                       "contextfabric.interpretation_terms",
	Msg:                      "context fabric interpretation terms",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrOnePerRequest,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "at most one line per investigation: written once, after the question is interpreted.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "subject_term_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "stated_kind", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.SubjectKindLogVocabulary()},
		{Key: "handle_bound", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.InterpretationHandleBoundVocabulary()},
		{Key: "repository_slug_term", Type: FieldBool, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: requestIDApplicability},
	},
}

// WindowCarry is the Info line of one window carry attempt: the outcome, the depth of the chain, the seed it started from, whether stored ancestry supplied it, and how many prior results the walk visited, how many of those were saved under another graph epoch or none, and how many milliseconds it took.
var WindowCarry = Event{
	ID:                       "contextfabric.window_carry",
	Msg:                      "context fabric window carry",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrOnePerRequest,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "at most one line per investigation, written when a carry was attempted.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "outcome", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.WindowCarryOutcomeVocabulary()},
		{Key: "chain_depth", Type: FieldInt, Presence: PresenceRequired},
		{Key: "seed_source", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.CarrySeedSourceVocabulary()},
		{Key: "via_stored_ancestry", Type: FieldBool, Presence: PresenceRequired},
		{Key: "visited", Type: FieldInt, Presence: PresenceRequired},
		{Key: "other_epoch_visited", Type: FieldInt, Presence: PresenceRequired},
		{Key: "walk_ms", Type: FieldInt, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: requestIDApplicability},
	},
}

// KindCarry is the Info line of one kind carry attempt: the outcome, the chain depth, the kind carried and the kind redeemed, the seed, whether stored ancestry supplied it, and how many prior results the walk visited, how many of those were saved under another graph epoch or none, and how many milliseconds it took.
var KindCarry = Event{
	ID:                       "contextfabric.kind_carry",
	Msg:                      "context fabric kind carry",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrOnePerRequest,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "at most one line per investigation, written when a carry was attempted.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "outcome", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.KindCarryOutcomeVocabulary()},
		{Key: "chain_depth", Type: FieldInt, Presence: PresenceRequired},
		{Key: "carried_kind", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: append([]string{""}, arrayTokens(storedResultSubjectKindArr[:])...)},
		{Key: "redeemed_kind", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: append([]string{""}, arrayTokens(storedResultSubjectKindArr[:])...)},
		{Key: "seed_source", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.CarrySeedSourceVocabulary()},
		{Key: "via_stored_ancestry", Type: FieldBool, Presence: PresenceRequired},
		{Key: "visited", Type: FieldInt, Presence: PresenceRequired},
		{Key: "other_epoch_visited", Type: FieldInt, Presence: PresenceRequired},
		{Key: "walk_ms", Type: FieldInt, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: requestIDApplicability},
	},
}

// ConfirmedNeedLedgerWindow is the Info line of the window consumer's decision on a confirmed need ledger that held a window entry: the decision, the parent result the ledger came from and the window applied, a relative id or the word absolute, never bounds.
var ConfirmedNeedLedgerWindow = Event{
	ID:                       "contextfabric.confirmed_need_ledger_window",
	Msg:                      "context fabric confirmed need ledger window",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrOnePerRequest,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "at most one line per investigation, written when the admitted ledger held a window entry.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "decision", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.ConfirmedNeedLedgerWindowDecisionVocabulary()},
		{Key: "source_result_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "applied_window", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: append([]string{""}, contextfabric.ConfirmedNeedLedgerAppliedWindowVocabulary()...)},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: requestIDApplicability},
	},
}

// StructureNeedsDisclosed is the Info line of one structure member a clarification names as missing: one line per member of the disclosed needs.
var StructureNeedsDisclosed = Event{
	ID:                       "contextfabric.structure_needs_disclosed",
	Msg:                      "context fabric structure needs disclosed",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrManyPerRequest,
	MaxLinesPerScope:         5,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "one line per missing member of one disclosed needs block, at most one block per investigation (the subjectless terminal and the window gated terminal end the pass), so at most one line per structure member.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "member", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.StructureNeedKindLogVocabulary()},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: requestIDApplicability},
	},
}

// GatedOfferResolution is the Info line of the offers-only resolution under a window gate: whether it composed offers beside the window offer, and if not why.
var GatedOfferResolution = Event{
	ID:                       "contextfabric.gated_offer_resolution",
	Msg:                      "context fabric gated offer resolution",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrOnePerRequest,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "at most one line per investigation: the window gate ends the pass.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "outcome", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.GatedOfferResolutionOutcomeVocabulary()},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: requestIDApplicability},
	},
}

// GatedOfferResolutionFailure is the Warn line beside a "failed" gated offer
// resolution (CHAOS-12681): why the offers-only pass failed, by a closed class
// and never by the error's text. The turn then gates on the window alone.
var GatedOfferResolutionFailure = Event{
	ID:                       "contextfabric.gated_offer_resolution_failure",
	Msg:                      "context fabric gated offer resolution failed",
	Level:                    LevelWarn,
	Multiplicity:             MultiplicityZeroOrOnePerRequest,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "at most one line per investigation: written only beside a failed gated offer resolution, and the window gate ends the pass.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "error_class", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.GatedOfferErrorClassVocabulary()},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: requestIDApplicability},
	},
}

// CohortStructureGate is the Info line of the class conditional structure gate: which side of the family decision one offer material landed on, and the shape the interpreter reported.
var CohortStructureGate = Event{
	ID:                       "contextfabric.cohort_structure_gate",
	Msg:                      "context fabric cohort structure gate",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrManyPerRequest,
	MaxLinesPerScope:         2,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "one line per gate call; the gate has two call sites, the window gated terminal and the subjectless terminal, and each ends the pass.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "outcome", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.CohortStructureGateOutcomeVocabulary()},
		{Key: "shape", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.InvestigationShapeLogVocabulary()},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: requestIDApplicability},
	},
}

// WindowGateOfferDisclosure is the Info line of a window gated terminal: whether its needs carried a window expand offer.
var WindowGateOfferDisclosure = Event{
	ID:                       "contextfabric.window_gate_offer_disclosure",
	Msg:                      "context fabric window gate offer disclosure",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrOnePerRequest,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "at most one line per investigation: the window gate ends the pass.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "offered", Type: FieldBool, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: requestIDApplicability},
	},
}

// WindowExpandOfferRedeemed is the Info line of a redeemed window receipt that the stored result had also offered as its window expand recommendation.
var WindowExpandOfferRedeemed = Event{
	ID:                       "contextfabric.window_expand_offer_redeemed",
	Msg:                      "context fabric window expand offer redeemed",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrOnePerRequest,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "at most one line per investigation: the receipt loop stops at the first receipt the offer names.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: requestIDApplicability},
	},
}

// InterpretedTimeBound is the Info line of the verdict on the time bound the interpreter produced: the axis, the closed outcome, whether a clamp applied and the width of a range.
var InterpretedTimeBound = Event{
	ID:                       "contextfabric.interpreted_time_bound",
	Msg:                      "context fabric interpreted time bound",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrOnePerRequest,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "at most one line per investigation, written on every arm that reaches the verdict.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "axis", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.InterpretedTimeBoundAxisLogVocabulary()},
		{Key: "outcome", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.InterpretedTimeBoundOutcomeLogVocabulary()},
		{Key: "clamp_applied", Type: FieldBool, Presence: PresenceRequired},
		{Key: "range_days", Type: FieldInt, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: requestIDApplicability},
	},
}

// StructureOfferCount is the Info line of how many offers one structure member carried from one source: written for each member and source with a nonzero count.
var StructureOfferCount = Event{
	ID:                       "contextfabric.structure_offer_count",
	Msg:                      "context fabric structure offer count",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrManyPerRequest,
	MaxLinesPerScope:         10,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "one line per member and source with a nonzero count of one disclosed needs block, at most one block per investigation, so at most one line per member and source pair.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "member", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.StructureNeedKindLogVocabulary()},
		{Key: "source", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.StructureOfferSourceLogVocabulary()},
		{Key: "count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: requestIDApplicability},
	},
}

// StructureReceipt is the Info line of the outcome of one structure member that carried a receipt.
var StructureReceipt = Event{
	ID:                       "contextfabric.structure_receipt",
	Msg:                      "context fabric structure receipt",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrManyPerRequest,
	MaxLinesPerScope:         4,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "one line per receipt bearing member (kind, anchor, handle, candidate), written once per investigation: at a pre-flight veto or after the confirming save.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "member", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.StructureNeedKindLogVocabulary()},
		{Key: "outcome", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.StructureReceiptOutcomeVocabulary()},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: requestIDApplicability},
	},
}

// StructureReceiptVeto is the Warn line of which exit of the receipt loop vetoed a follow up.
var StructureReceiptVeto = Event{
	ID:                       "contextfabric.structure_receipt_veto",
	Msg:                      "context fabric structure receipt veto",
	Level:                    LevelWarn,
	Multiplicity:             MultiplicityZeroOrOnePerRequest,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "at most one line per investigation: a veto ends the pass.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "detail", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.StructureVetoDetailVocabulary()},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: requestIDApplicability},
	},
}

// StructureExplicit is the Info line of the outcome of one explicit structure field, an expected kind or a subject handle.
var StructureExplicit = Event{
	ID:                       "contextfabric.structure_explicit",
	Msg:                      "context fabric structure explicit",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrManyPerRequest,
	MaxLinesPerScope:         2,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "one line per explicit member (expected kind, subject handle), written once per investigation: at a pre-flight veto, after the confirming save, or at a save time supersession.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "member", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.StructureNeedKindLogVocabulary()},
		{Key: "outcome", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.StructureExplicitOutcomeVocabulary()},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: requestIDApplicability},
	},
}

// PriorConsulted is the Info line of the outcome of consulting the organization's active prior version for one structure member.
var PriorConsulted = Event{
	ID:                       "contextfabric.prior_consulted",
	Msg:                      "context fabric prior consulted",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrManyPerRequest,
	MaxLinesPerScope:         5,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "one line per structure member with a candidate prior entry, written at most once per member per investigation.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "member", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.StructureNeedKindLogVocabulary()},
		{Key: "outcome", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.PriorConsultedOutcomeVocabulary()},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: requestIDApplicability},
	},
}

// PriorDegradationPointerDangling is the Warn line of a prior consultation whose active version pointer names a missing snapshot.
var PriorDegradationPointerDangling = Event{
	ID:                       "contextfabric.prior_degradation_pointer_dangling",
	Msg:                      "context fabric prior consultation degraded: active version pointer names a missing snapshot",
	Level:                    LevelWarn,
	Multiplicity:             MultiplicityZeroOrOnePerRequest,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "at most one line per investigation: the prior read is shared between both consult sites.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "state", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.PriorDegradationPointerDanglingVocabulary()},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: requestIDApplicability},
	},
}

// PriorDegradation is the Info line of a prior consultation that degraded to engine derived offers only, for any state but a dangling pointer.
var PriorDegradation = Event{
	ID:                       "contextfabric.prior_degradation",
	Msg:                      "context fabric prior consultation degraded",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrOnePerRequest,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "at most one line per investigation: the prior read is shared between both consult sites.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "state", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.PriorDegradationInfoVocabulary()},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: requestIDApplicability},
	},
}

// ProjectNarrowingResolution is the Info line of how a requested project narrowing resolved to canonical project identities (CHAOS-12229).
var ProjectNarrowingResolution = Event{
	ID:                       "contextfabric.project_narrowing_resolution",
	Msg:                      "context fabric project narrowing resolution",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrOnePerRequest,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "at most one line per investigation, and only when the request names a project narrowing: the narrowing is resolved once, before the first graph read.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "outcome", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.ProjectNarrowingOutcomeVocabulary()},
		{Key: "requested_ids", Type: FieldInt, Presence: PresenceRequired},
		{Key: "resolved_identities", Type: FieldInt, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: requestIDApplicability},
	},
}

// ProjectedRowsCount is the Info line of how many canonical rows a synthesis attached to its claims, and whether the attachment was truncated.
var ProjectedRowsCount = Event{
	ID:                       "contextfabric.projected_rows_count",
	Msg:                      "context fabric projected rows count",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrManyPerRequest,
	MaxLinesPerScope:         2,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "one line per synthesis call that reaches claim assembly; a request makes at most two synthesis calls (the first and one retry).",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "rows_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "truncated", Type: FieldBool, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: requestIDApplicability},
	},
}

// ProjectedRowsByFactKind is the Info line of the rows a synthesis attached for one fact kind, written for a claimed kind even when its count is zero.
var ProjectedRowsByFactKind = Event{
	ID:                       "contextfabric.projected_rows_by_fact_kind",
	Msg:                      "context fabric projected rows count by fact kind",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrManyPerRequest,
	MaxLinesPerScope:         54,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "one line per distinct fact kind claimed by one synthesis call, kinds outside the contract summed into one class line, so at most the requestable kinds, the cardinality kind and the class per call, and two calls per request.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "fact_kind", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.ProjectedRowsFactKindLogVocabulary()},
		{Key: "rows_projected_by_fact_kind", Type: FieldInt, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: requestIDApplicability},
	},
}

// DetailTablesAttached is the Info line of the declared detail tables a synthesis attached to its claims, by name (CHAOS-12587). It is written only when a claim carries one.
var DetailTablesAttached = Event{
	ID:                       "contextfabric.detail_tables_attached",
	Msg:                      "context fabric detail tables attached",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrManyPerRequest,
	MaxLinesPerScope:         2,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "at most one line per synthesis call that attached a detail table; a request makes at most two synthesis calls (the first and one retry).",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "detail_table_claims", Type: FieldInt, Presence: PresenceRequired},
		{Key: "detail_tables", Type: FieldStringSlice, Presence: PresenceRequired, MaxItems: contextfabric.MaxLoggedDetailTables},
		{Key: "detail_tables_omitted", Type: FieldInt, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: requestIDApplicability},
	},
}

// SynthesisDetailTableRows is the Debug line of the detail tables a synthesis input lists and the row count the model is given for each (CHAOS-12887). Names and counts only, never a row. acr stores only digests of the synthesis input, so without this line nobody can say afterwards whether the count reached the model.
var SynthesisDetailTableRows = Event{
	ID:                       "contextfabric.synthesis_detail_table_rows",
	Msg:                      "context fabric synthesis detail table rows",
	Level:                    LevelDebug,
	Multiplicity:             MultiplicityZeroOrManyPerRequest,
	MaxLinesPerScope:         2,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "at most one line per synthesis call whose input lists a detail table; a request makes at most two synthesis calls (the first and one retry).",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "detail_table_rows", Type: FieldStringSlice, Presence: PresenceRequired, MaxItems: contextfabric.MaxLoggedDetailTables},
		{Key: "detail_tables_omitted", Type: FieldInt, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: requestIDApplicability},
	},
}

// DualTableFacts is the Info line of how many claims carried a second time series table and the extra bytes it cost.
var DualTableFacts = Event{
	ID:                       "contextfabric.dual_table_facts",
	Msg:                      "context fabric dual table facts",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrManyPerRequest,
	MaxLinesPerScope:         2,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "one line per synthesis call that reaches this step; a request makes at most two synthesis calls (the first and one retry).",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "dual_table_claims", Type: FieldInt, Presence: PresenceRequired},
		{Key: "secondary_rows_bytes", Type: FieldInt, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: requestIDApplicability},
	},
}

// ModelRowsStripped is the Info line of how many model authored claimed fact table contents were stripped before validation; written only when the count is above zero.
var ModelRowsStripped = Event{
	ID:                       "contextfabric.model_rows_stripped",
	Msg:                      "context fabric model-authored claimed fact rows stripped before validation",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrManyPerRequest,
	MaxLinesPerScope:         8,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "one line per model draw that authored table content, plus the synthesizer's defensive re-check: at most three draws (the resynthesis ceiling) and one re-check per synthesis call, and a request makes at most two synthesis calls (the first and one retry).",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "cf_model_rows_stripped", Type: FieldInt, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: requestIDApplicability},
	},
}

// ServiceLimitationLookalikesDropped is the Info line of how many draft limitations matched a service-authored disclosure and were removed before composing; written only when the count is above zero.
var ServiceLimitationLookalikesDropped = Event{
	ID:                       "contextfabric.service_limitation_lookalikes_dropped",
	Msg:                      "context fabric draft limitations matching service disclosures dropped",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrManyPerRequest,
	MaxLinesPerScope:         2,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "one line per synthesis call that reaches this step; a request makes at most two synthesis calls (the first and one retry).",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "cf_limitation_lookalikes_dropped", Type: FieldInt, Presence: PresenceRequired},
		{Key: "cf_limitation_lookalike_recognisers", Type: FieldStringSlice, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: requestIDApplicability},
	},
}

// LimitationDisclosureSkipped is the Warn line of a service disclosure that could not be added to a full limitation list because every entry looked service-authored; written once per skipped sentence, never carries the sentence.
var LimitationDisclosureSkipped = Event{
	ID:                       "contextfabric.limitation_disclosure_skipped",
	Msg:                      "context fabric limitation disclosure skipped",
	Level:                    LevelWarn,
	Multiplicity:             MultiplicityZeroOrManyPerRequest,
	MaxLinesPerScope:         64,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"cf_limitation_skipped_recogniser"},
	BoundedAggregation:       "one line per skipped disclosure; a request composes limitations at a fixed set of lever and disclosure sites, each of which adds at most a few sentences, so a request writes well under 64 of these.",
	Fields: []Field{
		{Key: "cf_limitation_skipped_recogniser", Type: FieldString, Presence: PresenceRequired},
		{Key: "cf_limitations_len", Type: FieldInt, Presence: PresenceRequired},
	},
}

// DriverSourceStateCorrected is the Info line of how many drivers had a supplied source state corrected from the facts their claims ground to; written only when the count is above zero.
var DriverSourceStateCorrected = Event{
	ID:                       "contextfabric.driver_source_state_corrected",
	Msg:                      "context fabric driver source state corrected from grounded facts",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrManyPerRequest,
	MaxLinesPerScope:         2,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "one line per synthesis call that reaches this step; a request makes at most two synthesis calls (the first and one retry).",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "cf_driver_source_state_corrected", Type: FieldInt, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: requestIDApplicability},
	},
}

// DriverIdentityCollisions is the Info line of the driver identity collisions resolved before validation: the total and its restated and reidentified parts, written on every call, zeros included.
var DriverIdentityCollisions = Event{
	ID:                       "contextfabric.driver_identity_collisions",
	Msg:                      "context fabric driver identity collisions resolved before validation",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrManyPerRequest,
	MaxLinesPerScope:         2,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "one line per synthesis call that reaches this step; a request makes at most two synthesis calls (the first and one retry).",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "cf_driver_identity_collisions", Type: FieldInt, Presence: PresenceRequired},
		{Key: "cf_driver_identity_restated", Type: FieldInt, Presence: PresenceRequired},
		{Key: "cf_driver_identity_reidentified", Type: FieldInt, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: requestIDApplicability},
	},
}

// EvidenceLabelFallback is the Info line of how many evidence refs of a served result fell back to the generic label; written only when the count is above zero.
var EvidenceLabelFallback = Event{
	ID:                       "contextfabric.evidence_label_fallback",
	Msg:                      "context fabric evidence ref label fell back to the generic label",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrOnePerRequest,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "at most one line per investigation: the label stamp runs once on the result the request serves.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "cf_evidence_label_fallback", Type: FieldInt, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: requestIDApplicability},
	},
}

// CoverageEntriesCapped is the Info line of a served result whose coverage entries were cut to the write bound: how many were served, how many omitted and the bound; written only when entries were omitted.
var CoverageEntriesCapped = Event{
	ID:                       "contextfabric.coverage_entries_capped",
	Msg:                      "context fabric coverage entries capped",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrManyPerRequest,
	MaxLinesPerScope:         2,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "at most two lines per investigation: the cap runs on the served result, and once more after the model failure degrade files its detail.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "coverage_entries_served", Type: FieldInt, Presence: PresenceRequired},
		{Key: "coverage_entries_omitted", Type: FieldInt, Presence: PresenceRequired},
		{Key: "coverage_entries_bound", Type: FieldInt, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: requestIDApplicability},
	},
}

// CoverageDisclosurePhrasing is the Info line of the coverage disclosure guard's outcome for one synthesis: the closed outcome, the violation that discarded the set, and how many details were phrased of the total.
var CoverageDisclosurePhrasing = Event{
	ID:                       "contextfabric.coverage_disclosure_phrasing",
	Msg:                      "context fabric coverage disclosure phrasing",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrManyPerRequest,
	MaxLinesPerScope:         2,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "one line per synthesis call that composes a result; a request makes at most two synthesis calls (the first and one retry).",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "outcome", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.CoverageDisclosureOutcomeVocabulary()},
		{Key: "violation", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.CoverageDisclosureViolationVocabulary()},
		{Key: "phrased", Type: FieldInt, Presence: PresenceRequired},
		{Key: "total", Type: FieldInt, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: requestIDApplicability},
	},
}

// CategoryFactComposition is the Info line of a status category requirement expanded into its composed fact kinds for one subject kind.
var CategoryFactComposition = Event{
	ID:                       "contextfabric.category_fact_composition",
	Msg:                      "context fabric status category fact composition",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrManyPerRequest,
	MaxLinesPerScope:         3,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "one line per composed subject kind of one investigation, written once before the facts are read; the composition table has three subject kinds.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "requirement_kind", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.StatusCategoryRequirementKindVocabulary()},
		{Key: "subject_kind", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.StatusCategoryComposedSubjectKindVocabulary()},
		{Key: "composed_kinds", Type: FieldStringSlice, Presence: PresenceRequired, ClosedVocabulary: contextfabric.StatusCategoryComposedFactKindVocabulary()},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: requestIDApplicability},
	},
}

// PeriodDeltaComposition is the Info line of a period delta comparison decision for one subject kind: the grain, the fact kinds the prior read asked for, whether a prior read ran, why none did, the subjects no served fact could carry, and the count of every transition.
var PeriodDeltaComposition = Event{
	ID:                       "contextfabric.period_delta_composition",
	Msg:                      "context fabric period delta composition",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrManyPerRequest,
	MaxLinesPerScope:         2,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "one line per eligible subject kind (team and project) the comparison touched, written once per investigation.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "requirement_kind", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.StatusCategoryRequirementKindVocabulary()},
		{Key: "subject_kind", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.PeriodDeltaSubjectKindVocabulary()},
		{Key: "grain", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.PeriodDeltaSubjectKindVocabulary()},
		{Key: "composed_kinds", Type: FieldStringSlice, Presence: PresenceRequired, ClosedVocabulary: contextfabric.StatusCategoryComposedFactKindVocabulary()},
		{Key: "prior_read_issued", Type: FieldBool, Presence: PresenceRequired},
		{Key: "failure_reason", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.PeriodDeltaFailureReasonVocabulary()},
		{Key: "unserved_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "transition_counts", Type: FieldCountMap, Presence: PresenceRequired, ClosedVocabulary: contextfabric.PeriodDeltaTransitionLogVocabulary()},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: requestIDApplicability},
	},
}

// planNarrowingMaxLinesPerRequest is 20 plan narrowing call sites times two synthesis passes.
const planNarrowingMaxLinesPerRequest = 40

// planNarrowingFields are the keys the plan narrowing line and the synthesis retry selection line share: both are written by one formatter.
func planNarrowingFields() []Field {
	return []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "family", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.QuestionFamilyLogVocabulary()},
		{Key: "family_version", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.QuestionFamilyTableVersionVocabulary()},
		{Key: "stage", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.PlanNarrowingStageVocabulary()},
		{Key: "basis", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.NarrowingBasisLogVocabulary()},
		{Key: "basis_observed", Type: FieldBool, Presence: PresenceRequired},
		{Key: "before", Type: FieldInt, Presence: PresenceRequired},
		{Key: "after", Type: FieldInt, Presence: PresenceRequired},
		{Key: "groups", Type: FieldBool, Presence: PresenceRequired},
		{Key: "overrun", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.BudgetOverrunLogVocabulary()},
		{Key: "measured_items", Type: FieldInt, Presence: PresenceRequired},
		{Key: "predicted_items", Type: FieldInt, Presence: PresenceRequired},
		{Key: "attribution_global", Type: FieldInt, Presence: PresenceRequired},
		{Key: "attribution_member", Type: FieldInt, Presence: PresenceRequired},
		{Key: "attribution_group", Type: FieldInt, Presence: PresenceRequired},
		{Key: "attribution_multi_group", Type: FieldInt, Presence: PresenceRequired},
		{Key: "measured_bytes", Type: FieldInt, Presence: PresenceRequired},
		{Key: "max_items", Type: FieldInt, Presence: PresenceRequired},
		{Key: "max_serialized_bytes", Type: FieldInt, Presence: PresenceRequired},
		{Key: "retry_attempted", Type: FieldBool, Presence: PresenceRequired},
		{Key: "retry_fit", Type: FieldBool, Presence: PresenceRequired},
		{Key: "retry_failed", Type: FieldBool, Presence: PresenceRequired},
		{Key: "refusal_planned", Type: FieldBool, Presence: PresenceRequired},
		{Key: "facts_only_attempted", Type: FieldBool, Presence: PresenceRequired},
		{Key: "facts_only_served", Type: FieldBool, Presence: PresenceRequired},
		{Key: "facts_only_declined", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.FactsOnlyDeclinedLogVocabulary()},
		{Key: "deadline_reserved", Type: FieldBool, Presence: PresenceRequired},
		{Key: "retry_declined", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.RetryDeclinedReasonVocabulary()},
		{Key: "narrower_continuation_axis", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.NarrowingContinuationAxisLogVocabulary()},
		{Key: "outcome_reduction_applied", Type: FieldBool, Presence: PresenceRequired},
		{Key: "outcome_reduction_inner_fit", Type: FieldBool, Presence: PresenceRequired},
		{Key: "outcome_items_served", Type: FieldInt, Presence: PresenceRequired},
		{Key: "outcome_items_declared", Type: FieldInt, Presence: PresenceRequired},
		{Key: "outcome_completeness_state", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.AnswerCompletenessStateLogVocabulary()},
		{Key: "outcome_rows_evicted", Type: FieldInt, Presence: PresenceRequired},
		{Key: "outcome_reduction_declined", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.OutcomeReductionDeclinedLogVocabulary()},
		{Key: "ledger_status", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.LedgerStatusLogVocabulary()},
		{Key: "quota_availability", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.ItemQuotaAvailabilityLogVocabulary()},
		{Key: "quota_group_allowance", Type: FieldInt, Presence: PresenceRequired},
		{Key: "quota_groups_granted", Type: FieldInt, Presence: PresenceRequired},
		{Key: "quota_groups_measured", Type: FieldInt, Presence: PresenceRequired},
		{Key: "quota_groups_over_allowance", Type: FieldInt, Presence: PresenceRequired},
		{Key: "evidence_pinned_members", Type: FieldInt, Presence: PresenceRequired},
		{Key: "ceiling_fit", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.CeilingFitStepVocabulary()},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: requestIDApplicability},
	}
}

// PlanNarrowing is the Info line of one plan narrowing decision: the stage, the basis, the numbers either side, the budget overrun and what the retry, the facts only answer, the outcome reduction and the item quota decided.
var PlanNarrowing = Event{
	ID:                       "contextfabric.plan_narrowing",
	Msg:                      "context fabric plan narrowing",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrManyPerRequest,
	MaxLinesPerScope:         planNarrowingMaxLinesPerRequest,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "one line per narrowing decision: the engine records a plan narrowing decision from 20 call sites, each at most once per synthesis pass, and a request makes at most two synthesis passes (the first and one retry); the number of call sites is pinned by a test, so a new site forces this bound to be reviewed.",
	Fields:                   planNarrowingFields(),
}

// CohortNarrowingDisclosure is the Info line of the cohort narrowing disclosure decision: the family, the member kind, the closed outcome and the declared, served and step counts.
var CohortNarrowingDisclosure = Event{
	ID:                       "contextfabric.cohort_narrowing_disclosure",
	Msg:                      "context fabric cohort narrowing disclosure",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrOnePerRequest,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "at most one line per investigation: the decision is published once from the exit of the investigation.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "family", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.QuestionFamilyLogVocabulary()},
		{Key: "member_kind", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.SubjectKindLogVocabulary()},
		{Key: "outcome", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.CohortNarrowingDisclosureOutcomeVocabulary()},
		{Key: "declared", Type: FieldInt, Presence: PresenceRequired},
		{Key: "served", Type: FieldInt, Presence: PresenceRequired},
		{Key: "steps", Type: FieldInt, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: requestIDApplicability},
	},
}

// GroupedCohortCompleteness is the Info line of the grouped cohort completeness fold: the pre grouping state, the group counts and the final cohort flags, with the grouping refusal keys on a refusal.
var GroupedCohortCompleteness = Event{
	ID:                       "contextfabric.grouped_cohort_completeness",
	Msg:                      "context fabric grouped cohort completeness",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrOnePerRequest,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "at most one line per investigation: the grouped answer and the grouping refusal are exclusive branches of one grouping pass.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "family", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.QuestionFamilyLogVocabulary()},
		{Key: "pre_grouping_complete", Type: FieldBool, Presence: PresenceRequired},
		{Key: "pre_grouping_truncated", Type: FieldBool, Presence: PresenceRequired},
		{Key: "group_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "groups_marked_incomplete", Type: FieldInt, Presence: PresenceRequired},
		{Key: "complete", Type: FieldBool, Presence: PresenceRequired},
		{Key: "truncated", Type: FieldBool, Presence: PresenceRequired},
		{Key: "grouping_refusal", Type: FieldString, Presence: PresenceConditional, ClosedVocabulary: contextfabric.CohortGroupingRefusalLogVocabulary(), Applicability: "written on a grouping refusal"},
		{Key: "planned_group_kind", Type: FieldString, Presence: PresenceConditional, ClosedVocabulary: contextfabric.SubjectKindLogVocabulary(), Applicability: "written on a grouping refusal"},
		{Key: "ungrouped_members", Type: FieldInt, Presence: PresenceConditional, Applicability: "written on a grouping refusal"},
		{Key: "source_group_kind", Type: FieldString, Presence: PresenceConditional, ClosedVocabulary: contextfabric.SubjectKindLogVocabulary(), Applicability: "written on a grouping refusal whose facts named a group axis"},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: requestIDApplicability},
	},
}

// ReadRequirementPopulation is the Info line of one distributive read row of the served answer: the requirement, its scope, outcome and impact, the served and declared counts with their units, the population census and the narrowing that cut it.
var ReadRequirementPopulation = Event{
	ID:                       "contextfabric.read_requirement_population",
	Msg:                      "context fabric read requirement population",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrManyPerRequest,
	MaxLinesPerScope:         readRequirementPopulationMaxLines,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "one line per distributive read row of the served answer, emitted once per served result from one call site; the answer carries at most the plan requirement outcome limit of rows.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "family", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.QuestionFamilyLogVocabulary()},
		{Key: "requirement", Type: FieldString, Presence: PresenceRequired, Pattern: contextfabric.RequirementCoordinatePattern(), PatternExample: contextfabric.RequirementCoordinateExample()},
		{Key: "scope", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.DistributiveCompletionScopeVocabulary()},
		{Key: "outcome", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.PlanRequirementOutcomeLogVocabulary()},
		{Key: "impact", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.AnswerImpactKindLogVocabulary()},
		{Key: "cause_coverage", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.CoverageDetailCodeLogVocabulary()},
		{Key: "cause_observed", Type: FieldBool, Presence: PresenceRequired},
		{Key: "row_served", Type: FieldInt, Presence: PresenceRequired},
		{Key: "row_declared", Type: FieldInt, Presence: PresenceRequired},
		{Key: "count_units", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.CountUnitsLogVocabulary()},
		{Key: "population_census", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.PopulationCensusLogVocabulary()},
		{Key: "cohort_complete", Type: FieldBool, Presence: PresenceRequired},
		{Key: "cohort_truncated", Type: FieldBool, Presence: PresenceRequired},
		{Key: "cause_narrowing", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.NarrowingBasisLogVocabulary()},
		{Key: "cause_overrun", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.BudgetOverrunOrNoneLogVocabulary()},
		{Key: "refinements", Type: FieldInt, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: requestIDApplicability},
	},
}

// ObservationCover is the Info line of the observation cover decision for one read row: the kinds and the cover observed and served, the collapsed and tainted observations, the threshold, and whether the row met it.
var ObservationCover = Event{
	ID:                       "contextfabric.observation_cover",
	Msg:                      "context fabric observation cover",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrManyPerRequest,
	MaxLinesPerScope:         observationCoverMaxLines,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "one line per read row of each pass, from one call site: the plan requirement outcome limit of rows, over the passes of a request.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "requirement", Type: FieldString, Presence: PresenceRequired, Pattern: contextfabric.RequirementCoordinatePattern(), PatternExample: contextfabric.RequirementCoordinateExample()},
		{Key: "obligation", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.AnswerObligationLogVocabulary()},
		{Key: "subject_kind", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.SubjectKindLogVocabulary()},
		{Key: "threshold", Type: FieldInt, Presence: PresenceRequired},
		{Key: "observed_kinds", Type: FieldInt, Presence: PresenceRequired},
		{Key: "served_kinds", Type: FieldInt, Presence: PresenceRequired},
		{Key: "observed_cover", Type: FieldInt, Presence: PresenceRequired},
		{Key: "served_cover", Type: FieldInt, Presence: PresenceRequired},
		{Key: "collapsed_observations", Type: FieldInt, Presence: PresenceRequired},
		{Key: "tainted_observations", Type: FieldInt, Presence: PresenceRequired},
		{Key: "declared", Type: FieldInt, Presence: PresenceRequired},
		{Key: "declared_raised_to_standard", Type: FieldBool, Presence: PresenceRequired},
		{Key: "meets_threshold", Type: FieldBool, Presence: PresenceRequired},
		{Key: "outcome", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.PlanRequirementOutcomeLogVocabulary()},
		{Key: "truncated", Type: FieldInt, Presence: PresenceRequired},
		{Key: "failed", Type: FieldInt, Presence: PresenceRequired},
		{Key: "narrowed", Type: FieldInt, Presence: PresenceRequired},
		{Key: "pass", Type: FieldInt, Presence: PresenceRequired},
		{Key: "evaluated_pass", Type: FieldInt, Presence: PresenceRequired},
		{Key: "row_withheld", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.RowWithheldReasonLogVocabulary()},
		{Key: "reused", Type: FieldBool, Presence: PresenceRequired},
		{Key: "answer_withheld", Type: FieldBool, Presence: PresenceRequired},
		{Key: "served", Type: FieldBool, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: requestIDApplicability},
	},
}

// MembershipCardinality is the Info line of the membership cardinality step's result for the served count: the outcome, the served and declared member counts, the cohort flags, and the narrowing that cut it.
var MembershipCardinality = Event{
	ID:                       "contextfabric.membership_cardinality",
	Msg:                      "context fabric membership cardinality",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrManyPerRequest,
	MaxLinesPerScope:         membershipCardinalityMaxLines,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "one line per served document that states a count, from the fresh result and the reused result call sites.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "family", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.QuestionFamilyLogVocabulary()},
		{Key: "requirement", Type: FieldString, Presence: PresenceRequired, Pattern: contextfabric.RequirementCoordinatePattern(), PatternExample: contextfabric.RequirementCoordinateExample()},
		{Key: "outcome", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.PlanRequirementOutcomeLogVocabulary()},
		{Key: "served", Type: FieldInt, Presence: PresenceRequired},
		{Key: "declared", Type: FieldInt, Presence: PresenceRequired},
		{Key: "cohort_complete", Type: FieldBool, Presence: PresenceRequired},
		{Key: "cohort_truncated", Type: FieldBool, Presence: PresenceRequired},
		{Key: "basis", Type: FieldString, Presence: PresenceConditional, ClosedVocabulary: contextfabric.NarrowingBasisLogVocabulary(), Applicability: "written when a narrowing ran"},
		{Key: "overrun", Type: FieldString, Presence: PresenceConditional, ClosedVocabulary: contextfabric.BudgetOverrunLogVocabulary(), Applicability: "written when a budget cut ran"},
		{Key: "cause_coverage", Type: FieldString, Presence: PresenceConditional, ClosedVocabulary: contextfabric.CoverageDetailCodeLogVocabulary(), Applicability: "written when a cut has a coverage cause"},
		{Key: "claimed", Type: FieldBool, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: requestIDApplicability},
	},
}

// BudgetAssertion is the Info line of the final budget assertion on a served document: the stage, whether it fits, the overrun, the measured and permitted items and bytes, the item ledger status and the capacity verdict.
var BudgetAssertion = Event{
	ID:                       "contextfabric.budget_assertion",
	Msg:                      "context fabric budget assertion",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrManyPerRequest,
	MaxLinesPerScope:         budgetAssertionMaxLines,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "one line per exit through the served document finalizer, over the passes of a request.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "assert_stage", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.BudgetAssertStageLogVocabulary()},
		{Key: "fits", Type: FieldBool, Presence: PresenceRequired},
		{Key: "overrun", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.BudgetOverrunLogVocabulary()},
		{Key: "measured_items", Type: FieldInt, Presence: PresenceRequired},
		{Key: "measured_bytes_post_label", Type: FieldInt, Presence: PresenceRequired},
		{Key: "max_items", Type: FieldInt, Presence: PresenceRequired},
		{Key: "max_serialized_bytes", Type: FieldInt, Presence: PresenceRequired},
		{Key: "ledger_status", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.LedgerStatusLogVocabulary()},
		{Key: "ledger_debits", Type: FieldInt, Presence: PresenceRequired},
		{Key: "capacity", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.CapacityVerdictLogVocabulary()},
		{Key: "certified_fit", Type: FieldBool, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: requestIDApplicability},
	},
}

// ItemAccountingDisagreement is the Error line of an item ledger or allocation that does not reconcile: the stage, the ledger status, the collection or bucket that disagreed, the debits against the budgeted items and the allocation verdict.
var ItemAccountingDisagreement = Event{
	ID:                       "contextfabric.item_accounting_disagreement",
	Msg:                      "context fabric item accounting disagreement",
	Level:                    LevelError,
	Multiplicity:             MultiplicityZeroOrManyPerRequest,
	MaxLinesPerScope:         itemAccountingMaxLines,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "one line per accounting failure, from the three call sites that raise it; a failure ends the pass.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "accounting_stage", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.ItemAccountingStageLogVocabulary()},
		{Key: "ledger_status", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.LedgerStatusLogVocabulary()},
		{Key: "ledger_disagreement", Type: FieldString, Presence: PresenceRequired, Pattern: contextfabric.LedgerDisagreementPattern(), PatternExample: "candidates"},
		{Key: "ledger_debits", Type: FieldInt, Presence: PresenceRequired},
		{Key: "budgeted_items", Type: FieldInt, Presence: PresenceRequired},
		{Key: "max_items", Type: FieldInt, Presence: PresenceRequired},
		{Key: "allocation_disagreement", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.AllocationDisagreementLogVocabulary()},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: requestIDApplicability},
	},
}

// PriorSubjectReceiptsSkipped is the Warn line of the prior-subject receipts a turn skipped: how many, never which.
var PriorSubjectReceiptsSkipped = Event{
	ID:                       "contextfabric.prior_subject_receipts_skipped",
	Msg:                      "context fabric prior-subject receipts skipped",
	Level:                    LevelWarn,
	Multiplicity:             MultiplicityZeroOrManyPerRequest,
	MaxLinesPerScope:         priorSubjectReceiptsSkippedMaxLines,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "one line per receipt-skip recording, and none when no receipt was skipped.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "skipped_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: requestIDApplicability},
	},
}

// PriorSubjectReceiptSkipReason is the Info line of one skip reason of the prior-subject receipts a turn skipped: the reason, how many, and for a stale graph epoch the epoch distance.
var PriorSubjectReceiptSkipReason = Event{
	ID:                       "contextfabric.prior_subject_receipt_skip_reason",
	Msg:                      "context fabric prior-subject receipt skip reason",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrManyPerRequest,
	MaxLinesPerScope:         priorSubjectReceiptSkipReasonMaxLines,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id", "reason"},
	BoundedAggregation:       "one line per skip reason with a non-zero count.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "reason", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.PriorSubjectReceiptSkipReasonVocabulary()},
		{Key: "count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "epoch_delta", Type: FieldInt, Presence: PresenceConditional, Applicability: "written on the stale_graph_epoch reason only"},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: requestIDApplicability},
	},
}

// CommitAffirmationRetraction is the Warn line of a subject the commit gate removed from an answer: the commit basis, the subject kind, the strongest match mechanism and whether the commit held before and after. Closed names only, never an id or a label.
var CommitAffirmationRetraction = Event{
	ID:                       "contextfabric.commit_affirmation_retraction",
	Msg:                      "context fabric commit affirmation retraction",
	Level:                    LevelWarn,
	Multiplicity:             MultiplicityZeroOrManyPerRequest,
	MaxLinesPerScope:         commitAffirmationRetractionMaxLines,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "one line per subject the commit gate retracts.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "commit_basis", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.CommitBasisLogVocabulary()},
		{Key: "subject_kind", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: arrayTokens(storedResultSubjectKindArr[:])},
		{Key: "winning_mechanism", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.CommitWinningMechanismVocabulary()},
		{Key: "provisional_committed", Type: FieldInt, Presence: PresenceRequired},
		{Key: "final_committed", Type: FieldInt, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: requestIDApplicability},
	},
}

// CommitKeptByNoMemberFound is the Info line of a team anchor the commit gate kept because the service filed the none-found row under it. A closed subject kind only.
var CommitKeptByNoMemberFound = Event{
	ID:                       "contextfabric.commit_kept_by_no_member_found",
	Msg:                      "context fabric commit kept by no member found",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrManyPerRequest,
	MaxLinesPerScope:         commitKeptByNoMemberFoundMaxLines,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "one line per subject the commit gate keeps by the none-found row.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "subject_kind", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: arrayTokens(storedResultSubjectKindArr[:])},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: requestIDApplicability},
	},
}

// SynthesisStatusOverride is the Warn line of an investigation served with a different status than the synthesis step returned: both statuses, the reason, and the count of committed subjects. The unasked fact kinds list the kinds of read rows the model skipped. Closed names only.
var SynthesisStatusOverride = Event{
	ID:                       "contextfabric.synthesis_status_override",
	Msg:                      "context fabric synthesis status override",
	Level:                    LevelWarn,
	Multiplicity:             MultiplicityZeroOrOnePerRequest,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "at most one line per investigation, written when the served status differs from the synthesis status.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "from_status", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.InvestigationStatusLogVocabulary()},
		{Key: "to_status", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.InvestigationStatusLogVocabulary()},
		{Key: "reason", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.SynthesisStatusOverrideReasonVocabulary()},
		{Key: "committed_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "unasked_fact_kinds", Type: FieldString, Presence: PresenceRequired, JoinedMembers: arrayTokens(factKindArr[:]), Applicability: "the kinds of the committed subject's read rows that no requirement asked for, sorted and comma-joined; empty when every read row was asked for. Any reason can carry it, including the ones that matched an asked row"},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: requestIDApplicability},
	},
}

// AnswerReuseOutcome is the Info line of one answer reuse attempt: the closed outcome, the ownership routing version the lookup matched and, on a miss_authorization outcome, the closed reason of the refusal. An attempt whose recheck reached the graph also states how long it took and how many subjects it covered.
var AnswerReuseOutcome = Event{
	ID:                       "contextfabric.answer_reuse_outcome",
	Msg:                      "context fabric answer reuse outcome",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrManyPerRequest,
	MaxLinesPerScope:         answerReuseOutcomeMaxLines,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "one line per answer reuse attempt.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "outcome", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.AnswerReuseOutcomeVocabulary()},
		{Key: "ownership_routing_version", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{contextfabric.OwnershipRoutingVersion}},
		{Key: "reason", Type: FieldString, Presence: PresenceConditional, ClosedVocabulary: contextfabric.AnswerReuseRefusalReasonVocabulary(), Applicability: "written when the outcome is miss_authorization, and names which refusal produced it", RequiredWhen: &RequiredWhen{Key: "outcome", Values: []string{string(contextfabric.AnswerReuseMissAuthorization)}}},
		{Key: "subject_count", Type: FieldInt, Presence: PresenceConditional, Applicability: "written when the reason is subject_cap_exceeded: how many distinct subjects the stored answer names", RequiredWhen: &RequiredWhen{Key: "reason", Values: []string{string(contextfabric.AnswerReuseRefusalSubjectCapExceeded)}}},
		{Key: "recheck_ms", Type: FieldInt, Presence: PresenceConditional, Applicability: "written on any outcome when the recheck reached its first graph read: milliseconds from that read to the recheck's return"},
		{Key: "recheck_subjects", Type: FieldInt, Presence: PresenceConditional, Applicability: "written on any outcome when the recheck reached its first graph read: how many distinct subjects the stored answer names"},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: requestIDApplicability},
	},
}

// AnswerReuseBypass is the Info line of a question that skipped answer reuse, with the closed reason.
var AnswerReuseBypass = Event{
	ID:                       "contextfabric.answer_reuse_bypass",
	Msg:                      "context fabric answer reuse bypass",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrOnePerRequest,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "at most one line per investigation, written when reuse is skipped.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "reason", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.AnswerReuseBypassReasonVocabulary()},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: requestIDApplicability},
	},
}

// AnswerReuseContainment is the Info line of one reuse attempt's containment measurement: counts of the references the stored answer demanded, the caller can see and the degrade stripped, and the form the disclosure took.
var AnswerReuseContainment = Event{
	ID:                       "contextfabric.answer_reuse_containment",
	Msg:                      "context fabric answer reuse containment",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrManyPerRequest,
	MaxLinesPerScope:         answerReuseContainmentMaxLines,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "one line per containment measurement.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "demanded_refs", Type: FieldInt, Presence: PresenceRequired},
		{Key: "visible_refs", Type: FieldInt, Presence: PresenceRequired},
		{Key: "missing_refs", Type: FieldInt, Presence: PresenceRequired},
		{Key: "missing_citation", Type: FieldBool, Presence: PresenceRequired},
		{Key: "stripped_refs", Type: FieldInt, Presence: PresenceRequired},
		{Key: "stripped_labels", Type: FieldInt, Presence: PresenceRequired},
		{Key: "dropped_candidates", Type: FieldInt, Presence: PresenceRequired},
		{Key: "dropped_members", Type: FieldInt, Presence: PresenceRequired},
		{Key: "dropped_drivers", Type: FieldInt, Presence: PresenceRequired},
		{Key: "dropped_findings", Type: FieldInt, Presence: PresenceRequired},
		{Key: "dropped_paths", Type: FieldInt, Presence: PresenceRequired},
		{Key: "disclosure", Type: FieldString, Presence: PresenceConditional, ClosedVocabulary: contextfabric.AnswerReuseContainmentDisclosureVocabulary(), Applicability: "written when the degrade stripped something and a disclosure form was taken"},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: requestIDApplicability},
	},
}

// SubjectlessTerminal is the Info line of the classification of a turn that ended without a subject: the reason, the refusal basis, the kinds the frame declared and the turn offered, and the role half of the answerability decision. Closed tokens, with the word none for an empty value.
var SubjectlessTerminal = Event{
	ID:                       "contextfabric.subjectless_terminal",
	Msg:                      "context fabric subjectless terminal",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrOnePerRequest,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "at most one line per investigation, written when the turn reaches the subjectless terminal path.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "reason", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.SubjectlessTerminalReasonVocabulary()},
		{Key: "refusal_basis", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: append([]string{"none"}, arrayTokens(refusalBasisArr[:])...)},
		{Key: "declared_kinds", Type: FieldString, Presence: PresenceRequired, Pattern: kindListPattern, PatternExample: "project,team"},
		{Key: "offered_kinds", Type: FieldString, Presence: PresenceRequired, Pattern: kindListPattern, PatternExample: "project,team"},
		{Key: "evaluated_roles", Type: FieldString, Presence: PresenceRequired, Pattern: answerabilityRolePattern, PatternExample: "subject:project:open,anchor:undeclared:resolved"},
		{Key: "advanced_role", Type: FieldString, Presence: PresenceRequired, Pattern: answerabilityAdvancePattern, PatternExample: "subject:project"},
		{Key: "advancing_channel", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: append([]string{"none"}, contextfabric.AnswerabilityChannelVocabulary()...)},
		{Key: "offers_evaluated", Type: FieldInt, Presence: PresenceRequired},
		{Key: "offers_advancing", Type: FieldInt, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: requestIDApplicability},
	},
}

// StoredAnswerability is the Info line of the determination a read surface took on a stored clarification, and on what reading. The reuse surface writes org_id and the result by id route does not.
var StoredAnswerability = Event{
	ID:                       "contextfabric.stored_answerability",
	Msg:                      contextfabric.StoredAnswerabilityLogMessage,
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrManyPerRequest,
	MaxLinesPerScope:         storedAnswerabilityMaxLines,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id", "surface"},
	BoundedAggregation:       "one line per stored clarification determination.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceConditional, Applicability: "written by the reuse surface; the result by id route does not write it"},
		{Key: "surface", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.StoredAnswerabilitySurfaceVocabulary()},
		{Key: "determination", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.StoredAnswerabilityDeterminationVocabulary()},
		{Key: "decided_by", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.StoredAnswerabilityStepVocabulary()},
		{Key: "semantic_state", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.StoredAnswerabilityReadingVocabulary()},
		{Key: "repaired", Type: FieldBool, Presence: PresenceRequired},
		{Key: "stored_status", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.InvestigationStatusLogVocabulary()},
		{Key: "served_status", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: append([]string{"none"}, contextfabric.InvestigationStatusLogVocabulary()...)},
		{Key: "evaluated_roles", Type: FieldString, Presence: PresenceRequired, Pattern: answerabilityRolePattern, PatternExample: "subject:project:open"},
		{Key: "advanced_role", Type: FieldString, Presence: PresenceRequired, Pattern: answerabilityAdvancePattern, PatternExample: "none"},
		{Key: "advancing_channel", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: append([]string{"none"}, contextfabric.AnswerabilityChannelVocabulary()...)},
		{Key: "offers_evaluated", Type: FieldInt, Presence: PresenceRequired},
		{Key: "offers_advancing", Type: FieldInt, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: requestIDApplicability},
	},
}

// AnswerReuseServedRequestID is the Info line of a reuse hit that served a stored result under the request id of the call that stored it, and whether that id differs from the live one.
var AnswerReuseServedRequestID = Event{
	ID:                       "contextfabric.answer_reuse_served_request_id",
	Msg:                      "context fabric answer reuse served a stored result's own request id",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrManyPerRequest,
	MaxLinesPerScope:         answerReuseServedRequestIDMaxLines,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "one line per reuse hit.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "served_request_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "request_id_mismatch", Type: FieldBool, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: requestIDApplicability},
	},
}

// BindingEpochMoved is the Info line of an investigation whose graph epoch moved between binding resolution and save, with the distance.
var BindingEpochMoved = Event{
	ID:                       "contextfabric.binding_epoch_moved",
	Msg:                      "context fabric investigation's graph epoch moved between binding resolution and save",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrOnePerRequest,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "at most one line per investigation save, written when the epoch moved.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "flip_during_investigation", Type: FieldBool, Presence: PresenceRequired},
		{Key: "binding_epoch_delta", Type: FieldInt, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: requestIDApplicability},
	},
}

// BindingEpochUnchanged is the Debug line of an investigation whose graph epoch did not move between binding resolution and save.
var BindingEpochUnchanged = Event{
	ID:                       "contextfabric.binding_epoch_unchanged",
	Msg:                      "context fabric investigation's graph epoch unchanged between binding resolution and save",
	Level:                    LevelDebug,
	Multiplicity:             MultiplicityZeroOrOnePerRequest,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "at most one line per investigation save, written when the epoch did not move.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "flip_during_investigation", Type: FieldBool, Presence: PresenceRequired},
		{Key: "binding_epoch_delta", Type: FieldInt, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: requestIDApplicability},
	},
}

// engineFactGateReadsPerRequest counts the gated reads one request can make.
const engineFactGateReadsPerRequest = contextfabric.EngineFactGateReadsPerRequest

func engineFactGateFields(decisions, reasons []string, undeclaredMax *int) []Field {
	return []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "surface", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"engine_fact_read"}},
		{Key: "decision", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: decisions},
		{Key: "reason", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: reasons},
		{Key: "repository_scope_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "facts_checked", Type: FieldInt, Presence: PresenceRequired},
		{Key: "facts_undeclared", Type: FieldInt, Presence: PresenceRequired},
		{Key: "facts_withheld_from", Type: FieldInt, Presence: PresenceRequired},
		{Key: "references_checked", Type: FieldInt, Presence: PresenceRequired},
		{Key: "references_refused", Type: FieldInt, Presence: PresenceRequired},
		{Key: "rows_withheld", Type: FieldInt, Presence: PresenceRequired},
		{Key: "fields_withheld", Type: FieldInt, Presence: PresenceRequired},
		{Key: "evidence_withheld", Type: FieldInt, Presence: PresenceRequired},
		{Key: "fields_undeclared", Type: FieldInt, Presence: PresenceRequired, MaxInt: undeclaredMax},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the request context carries a request ID"},
	}
}

// EngineFactGateWarn is the Warn line of the embedded-subject gate on a restricted caller's engine fact read that failed closed or removed a field its capability does not declare. Counts and closed values only, never the id or label of a withheld subject.
var EngineFactGateWarn = Event{
	ID:                       "contextfabric.engine_fact_gate_warn",
	RequiredOnlyConstruction: true,
	Msg:                      "context fabric engine fact gate",
	Level:                    LevelWarn,
	Multiplicity:             MultiplicityZeroOrManyPerRequest,
	MaxLinesPerScope:         engineFactGateReadsPerRequest,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "one line per gated engine fact read of a restricted caller: the main read, the group read and the period delta read, so at most engineFactGateReadsPerRequest lines per request.",
	Fields: engineFactGateFields(
		[]string{contextfabric.EngineFactGateFiltered, contextfabric.EngineFactGateUnavailable},
		[]string{
			contextfabric.EngineFactGateReasonUnseenSubjectsWithheld, contextfabric.EngineFactGateReasonUndeclaredFieldsRemoved,
			contextfabric.EngineFactGateReasonAuthorizationFailed, contextfabric.EngineFactGateReasonCanceled,
		}, nil),
}

// EngineFactGateInfo is the Info line of the same gate for a clean read or one that only withheld subjects the caller may not see.
var EngineFactGateInfo = Event{
	ID:                       "contextfabric.engine_fact_gate_info",
	RequiredOnlyConstruction: true,
	Msg:                      "context fabric engine fact gate",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrManyPerRequest,
	MaxLinesPerScope:         engineFactGateReadsPerRequest,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "one line per gated engine fact read of a restricted caller: the main read, the group read and the period delta read, so at most engineFactGateReadsPerRequest lines per request.",
	Fields: engineFactGateFields(
		[]string{contextfabric.EngineFactGateClean, contextfabric.EngineFactGateFiltered},
		[]string{"", contextfabric.EngineFactGateReasonUnseenSubjectsWithheld}, intPtr(0)),
}

// OrganizationSubjectRead is the Info line of a turn that resolved no subject and was answered from the caller's organization subject.
var OrganizationSubjectRead = Event{
	ID:                       "contextfabric.organization_subject_read",
	RequiredOnlyConstruction: true,
	Msg:                      "context fabric organization subject read",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrOnePerRequest,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "at most one line per investigation that resolved no subject and read the organization subject.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "reason", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.OrganizationSubjectReadReasonVocabulary()},
		{Key: "survey_member_kind", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.RepairMemberKindTokenVocabulary()},
		{Key: "organization_facts_read", Type: FieldInt, Presence: PresenceRequired},
		{Key: "organization_fact_kinds", Type: FieldStringSlice, Presence: PresenceRequired, ClosedVocabulary: arrayTokens(organizationFactKindArr[:])},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the request context carries a request ID"},
	},
}

var organizationFactKindArr = contractsv1.ContextFabricFactKindVocabulary()

// FactRead is the Info line of one planned capability's read (the diagnosis-in-artifacts ledger): the branch that minted its coverage entry, the state, the subject kinds asked about and the fact count. Counts and closed values only.
var FactRead = Event{
	ID:                       "contextfabric.fact_read",
	RequiredOnlyConstruction: true,
	Msg:                      "context fabric fact read",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrManyPerRequest,
	MaxLinesPerScope:         contextfabric.EngineFactGateReadsPerRequest,
	Attribution:              []string{"request_id", "kind"},
	BoundedAggregation:       "one line per planned capability per fact read, so at most one per kind for each of the main, group and period delta reads of a request.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "kind", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: arrayTokens(organizationFactKindArr[:])},
		{Key: "outcome", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.FactReadOutcomeVocabulary()},
		{Key: "state", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.FactReadStateVocabulary()},
		{Key: "subjects", Type: FieldInt, Presence: PresenceRequired},
		{Key: "subject_kinds", Type: FieldString, Presence: PresenceRequired, JoinedMembers: arrayTokens(storedResultSubjectKindArr[:])},
		{Key: "facts", Type: FieldInt, Presence: PresenceRequired},
		{Key: "truncated", Type: FieldBool, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the request context carries a request ID"},
	},
}

// FactEvaluationCoverage is the Info line of the evidence behind a measured zero: how many subjects a producer's evaluation covered, was stale for or never reached. Written only when the producer reports coverage.
var FactEvaluationCoverage = Event{
	ID:                       "contextfabric.fact_evaluation_coverage",
	RequiredOnlyConstruction: true,
	Msg:                      "context fabric evaluation coverage",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrManyPerRequest,
	MaxLinesPerScope:         contextfabric.EngineFactGateReadsPerRequest,
	Attribution:              []string{"request_id", "kind"},
	BoundedAggregation:       "at most one line per capability per fact read that reports evaluation coverage.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "kind", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: arrayTokens(organizationFactKindArr[:])},
		{Key: "evaluated_covered", Type: FieldInt, Presence: PresenceRequired},
		{Key: "evaluated_fired", Type: FieldInt, Presence: PresenceRequired},
		{Key: "evaluated_stale", Type: FieldInt, Presence: PresenceRequired},
		{Key: "evaluated_before_range", Type: FieldInt, Presence: PresenceRequired},
		{Key: "never_evaluated", Type: FieldInt, Presence: PresenceRequired},
		{Key: "measured_zero_credited", Type: FieldInt, Presence: PresenceRequired},
		{Key: "rules_evaluated", Type: FieldInt, Presence: PresenceRequired},
		// A date or date and time, empty when none was seen, or "invalid" for any other provider value.
		{Key: "latest_window_end", Type: FieldString, Presence: PresenceRequired, Pattern: contextfabric.FactLatestWindowEndPattern, PatternExample: "2026-10-15"},
		{Key: "freshness_window_days", Type: FieldInt, Presence: PresenceRequired},
		{Key: "withheld_capped_read", Type: FieldBool, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the request context carries a request ID"},
	},
}

// FactTableDeclaration is the Info line of one table-shaped value a read returned: its shape, key arity and measure count.
var FactTableDeclaration = Event{
	ID:                       "contextfabric.fact_table_declaration",
	RequiredOnlyConstruction: true,
	Msg:                      "context fabric fact table declaration",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrManyPerRequest,
	MaxLinesPerScope:         contextfabric.FactTableDeclarationsPerReadCap * contextfabric.EngineFactGateReadsPerRequest,
	Attribution:              []string{"request_id", "kind"},
	BoundedAggregation:       "one line per declared table of the facts a read returns, at most FactTableDeclarationsPerReadCap per read (the bundle fact cap), for each of the main, group and period delta reads.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "kind", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: arrayTokens(organizationFactKindArr[:])},
		{Key: "shape", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.FactTableShapeVocabulary()},
		{Key: "key_arity", Type: FieldInt, Presence: PresenceRequired},
		{Key: "measure_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the request context carries a request ID"},
	},
}

// FactTableDeclarationsCapped is the Info summary line written when a read carries more table declarations than the cap: how many lines were not written.
var FactTableDeclarationsCapped = Event{
	ID:                       "contextfabric.fact_table_declarations_capped",
	RequiredOnlyConstruction: true,
	Msg:                      contextfabric.FactTableDeclarationsCappedLogMessage,
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrManyPerRequest,
	MaxLinesPerScope:         contextfabric.EngineFactGateReadsPerRequest,
	Attribution:              []string{"request_id", "kind"},
	BoundedAggregation:       "at most one line per capability per fact read, written only when the read's table declarations exceed the cap.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "kind", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: arrayTokens(organizationFactKindArr[:])},
		{Key: "table_lines_dropped", Type: FieldInt, Presence: PresenceRequired},
		{Key: "cap", Type: FieldInt, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the request context carries a request ID"},
	},
}

// FactTableDeclarationRejected is the Warn line written when a read carries tables whose shape is outside the vocabulary: a closed reason and a count, no table content.
var FactTableDeclarationRejected = Event{
	ID:                       "contextfabric.fact_table_declaration_rejected",
	RequiredOnlyConstruction: true,
	Msg:                      contextfabric.FactTableDeclarationRejectedLogMessage,
	Level:                    LevelWarn,
	Multiplicity:             MultiplicityZeroOrManyPerRequest,
	MaxLinesPerScope:         contextfabric.EngineFactGateReadsPerRequest,
	Attribution:              []string{"request_id", "kind"},
	BoundedAggregation:       "at most one line per capability per fact read, written only when a table has a shape outside the vocabulary.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "kind", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: arrayTokens(organizationFactKindArr[:])},
		{Key: "reason", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{contextfabric.FactTableRejectedInvalidShape}},
		{Key: "tables", Type: FieldInt, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the request context carries a request ID"},
	},
}

// FactResultRejected is the Warn line of a provider result the merge refused, naming the closed check that refused it.
var FactResultRejected = Event{
	ID:                       "contextfabric.fact_result_rejected",
	RequiredOnlyConstruction: true,
	Msg:                      "context fabric fact result rejected",
	Level:                    LevelWarn,
	Multiplicity:             MultiplicityZeroOrManyPerRequest,
	MaxLinesPerScope:         contextfabric.EngineFactGateReadsPerRequest,
	Attribution:              []string{"request_id", "kind"},
	BoundedAggregation:       "at most one line per capability per fact read.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "kind", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: arrayTokens(organizationFactKindArr[:])},
		{Key: "rejection_cause", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.FactResultRejectionCauseVocabulary()},
		{Key: "subjects", Type: FieldInt, Presence: PresenceRequired},
		{Key: "subject_kinds", Type: FieldString, Presence: PresenceRequired, JoinedMembers: arrayTokens(storedResultSubjectKindArr[:])},
		{Key: "facts", Type: FieldInt, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the request context carries a request ID"},
	},
}

// FactReadFailed is the Warn line of a failed or refused fact read. It carries no org_id, and the failure class in place of the provider's wording.
var FactReadFailed = Event{
	ID:                       "contextfabric.fact_read_failed",
	RequiredOnlyConstruction: true,
	Msg:                      "context fabric fact read failed",
	Level:                    LevelWarn,
	Multiplicity:             MultiplicityZeroOrManyPerRequest,
	MaxLinesPerScope:         contextfabric.EngineFactGateReadsPerRequest,
	Attribution:              []string{"request_id", "kind"},
	BoundedAggregation:       "at most one line per capability per fact read.",
	Fields: []Field{
		{Key: "kind", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: arrayTokens(organizationFactKindArr[:])},
		// The Go type name of the error (%T), never its text.
		{Key: "error_type", Type: FieldString, Presence: PresenceRequired},
		{Key: "provider_reason", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.FactReadFailureClassVocabulary()},
		// The numeric ClickHouse exception code (241 = the per-statement memory cap), never the exception text.
		{Key: "clickhouse_code", Type: FieldInt, Presence: PresenceConditional, Applicability: "written when the failed read carries a ClickHouse exception code"},
		// True only: the statement reads the whole organization (or the caller's whole grant), so no advice to narrow the window or the subject is served.
		{Key: "fixed_scope", Type: FieldBool, Presence: PresenceConditional, Applicability: "written, true, when the failed read is marked fixed-scope"},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the request context carries a request ID"},
	},
}

// TeamLinkedMixNativeFirst is the Info line of the fallback-only rule of the team linked mix: how many link rows were read, how many came from fallback links, how many of those a native link covers and was dropped. Counts and a closed outcome only.
var TeamLinkedMixNativeFirst = Event{
	ID:                       "devhealthfacts.team_linked_mix_native_first",
	Msg:                      "devhealthfacts.team_linked_mix_native_first",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrManyPerRequest,
	UnboundedReason:          "one line per chunk of 100 teams of one mix read, so the count follows the number of teams the request covers.",
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "one line per team chunk of a team linked mix read.",
	Fields: []Field{
		{Key: "outcome", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"no_fallback_rows", "no_fallback_row_covered", "covered_fallback_rows_dropped"}},
		{Key: "link_rows", Type: FieldInt, Presence: PresenceRequired},
		{Key: "fallback_rows", Type: FieldInt, Presence: PresenceRequired},
		{Key: "dropped_rows", Type: FieldInt, Presence: PresenceRequired},
		{Key: "native_cover_issues", Type: FieldInt, Presence: PresenceRequired},
		{Key: "native_cover_pull_requests", Type: FieldInt, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the request context carries a request ID"},
	},
}

// TeamLinkedMixSet is the Info line of the linked pull request set a team linked mix chunk sends: how many teams and linked pull requests, and the membership scope mode the read resolved (an ids scope is sent to the query as a table, the line reports the resolved mode).
var TeamLinkedMixSet = Event{
	ID:                       "devhealthfacts.team_linked_mix_set",
	Msg:                      "devhealthfacts.team_linked_mix_set",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrManyPerRequest,
	UnboundedReason:          "one line per chunk of 100 teams of one mix read, so the count follows the number of teams the request covers.",
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "one line per team chunk of a team linked mix read.",
	Fields: []Field{
		{Key: "outcome", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"sent", "empty_set_mix_skipped"}},
		{Key: "teams", Type: FieldInt, Presence: PresenceRequired, MaxInt: intPtr(100)},
		{Key: "linked_pull_requests", Type: FieldInt, Presence: PresenceRequired},
		{Key: "scope_mode", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"none", "ids", "ids_table", "subquery"}},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the request context carries a request ID"},
	},
}

// RepositoryThemeBreakdownWithheld is the Info line of a team investment read that withheld the team's repository_theme_breakdown (CHAOS-12580): a repository with no name (its word would be an id), two repositories sharing one handle, a linked read cut at its bound, or more links than the table's row bound. The answer keeps theme_breakdown.
var RepositoryThemeBreakdownWithheld = Event{
	ID:                       "devhealthfacts.repository_theme_breakdown_withheld",
	Msg:                      "devhealthfacts.repository_theme_breakdown_withheld",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrOnePerRequest,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	Fields: []Field{
		{Key: "reason", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"repository_without_name", "repository_name_shared", "linked_repositories_over_bound", "rows_over_bound"}},
		{Key: "team", Type: FieldString, Presence: PresenceRequired},
		{Key: "repository", Type: FieldString, Presence: PresenceConditional, Applicability: "written when reason=repository_without_name or reason=repository_name_shared"},
		{Key: "bound", Type: FieldInt, Presence: PresenceConditional, Applicability: "written when reason=linked_repositories_over_bound or reason=rows_over_bound"},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the request context carries a request ID"},
	},
}

// TeamPRLinkStateNativeFirst is the Info line of the fallback-only rule of the team pull request link state: how many pull requests and linked ones the repositories read hold, and how many a fallback link suppressed.
var TeamPRLinkStateNativeFirst = Event{
	ID:                       "devhealthfacts.team_pr_link_state_native_first",
	Msg:                      "devhealthfacts.team_pr_link_state_native_first",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrManyPerRequest,
	UnboundedReason:          "one line per link state read: a read batches the repositories of every team in chunks of 500 and writes one line after the loop, so the count follows the number of link state reads a request makes.",
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "one line per team pull request link state read.",
	Fields: []Field{
		{Key: "outcome", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"no_fallback_link_suppressed", "covered_fallback_links_suppressed"}},
		{Key: "repositories", Type: FieldInt, Presence: PresenceRequired},
		{Key: "pull_requests", Type: FieldInt, Presence: PresenceRequired},
		{Key: "linked", Type: FieldInt, Presence: PresenceRequired},
		{Key: "suppressed_pull_requests", Type: FieldInt, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the request context carries a request ID"},
	},
}

// ProjectOwningTeamRollup is the Info line of a project theme mix read that served the owning teams' roll-up to one or more projects (CHAOS-12160): how many projects, and how many work units of their own and evidence-gated own units they hold in the window (CHAOS-12181). Counts only.
var ProjectOwningTeamRollup = Event{
	ID:                       "devhealthfacts.project_owning_team_rollup",
	Msg:                      "devhealthfacts.project_owning_team_rollup",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrManyPerRequest,
	UnboundedReason:          "one line per project theme mix read that served a roll-up, so the count follows the project investment reads a request makes; the line carries the request id when the context has one.",
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "one line per project theme mix read that served a roll-up.",
	Fields: []Field{
		{Key: "rollup_projects", Type: FieldInt, Presence: PresenceRequired},
		{Key: "project_own_work_unit_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "project_own_uncategorized_unit_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the request context carries a request ID"},
	},
}

// PullRequestProjectNativeFirst is the Info line of the fallback-only rule of the pull request project links: how many project rows and fallback links were read, how many links and rows a native link covers and were dropped, and how many of the dropped rows a native link of their pull request covers. Counts and a closed outcome only.
var PullRequestProjectNativeFirst = Event{
	ID:                       "devhealthfacts.pull_request_project_native_first",
	Msg:                      "devhealthfacts.pull_request_project_native_first",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrManyPerRequest,
	UnboundedReason:          "one line per pull request project links read, so the count follows the project reads a request makes; the line carries the request id when the context has one.",
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "one line per pull request project links read.",
	Fields: []Field{
		{Key: "outcome", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"no_fallback_rows", "no_fallback_link_covered", "covered_fallback_links_dropped"}},
		{Key: "project_rows", Type: FieldInt, Presence: PresenceRequired},
		{Key: "fallback_links", Type: FieldInt, Presence: PresenceRequired},
		{Key: "dropped_links", Type: FieldInt, Presence: PresenceRequired},
		{Key: "dropped_rows", Type: FieldInt, Presence: PresenceRequired},
		{Key: "pull_request_covered_rows", Type: FieldInt, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the request context carries a request ID"},
	},
}

// InvestmentSubcategoryBreakdownWithheld is the Warn line of a team or repository investment read, with the investment sunburst switch on, whose fact carries no subcategory_breakdown table (CHAOS-12554): the closed reason (ops did not serve or complete a call, the answer could not be read, a key is not canonical, a theme failed the cross-check against the sum of its subcategories, no data, or a window that is not whole days), and for the cross-check the theme and its relative gap. It is the count an alert keys on; the same reason is served as coverage, and a missing table is never served as zeros. Closed values and numbers only, never a subject id or an ops key.
var InvestmentSubcategoryBreakdownWithheld = Event{
	ID:                       "devhealthfacts.investment_subcategory_breakdown_withheld",
	Msg:                      "devhealthfacts.investment_subcategory_breakdown_withheld",
	Level:                    LevelWarn,
	Multiplicity:             MultiplicityZeroOrManyPerRequest,
	UnboundedReason:          "one line per investment read whose one team or repository fact got no subcategory table, so the count follows the investment reads a request makes; the line carries the request id when the context has one.",
	RequiredOnlyConstruction: true,
	Attribution:              []string{"org_id", "request_id"},
	BoundedAggregation:       "at most one line per investment read.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "subject_kind", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"repository", "team"}},
		{Key: "reason", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"caller_unset", "call_failed", "not_served", "incomplete", "unreadable", "unknown_key", "theme_cross_check", "no_data", "window_not_whole_days"}},
		// The canonical theme whose cross-check failed; empty for every other reason.
		{Key: "theme", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"", "feature_delivery", "maintenance", "operational", "quality", "risk"}},
		// |THEME value - sum of its subcategory values| over the larger, for the cross-check; 0 otherwise.
		{Key: "relative_gap", Type: FieldFloat, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the request context carries a request ID"},
	},
}

// InvestmentSubcategoryBreakdownNoncanonicalKey is the Warn line of a team or repository investment read, with the investment sunburst switch on, whose ops THEME or SUBCATEGORY answer holds a key outside the canonical theme or subcategory list (CHAOS-12554, lead ruling on Codex r1 of #2002). The canonical-themes contract says ops never serves one, so any such key is a drift signal, even at 0. A key at 0 places nothing and the table is still served; a key above 0 also withholds the table (the withheld line with reason unknown_key). Counts only, never a subject id or an ops key.
var InvestmentSubcategoryBreakdownNoncanonicalKey = Event{
	ID:                       "devhealthfacts.investment_subcategory_breakdown_noncanonical_key",
	Msg:                      "devhealthfacts.investment_subcategory_breakdown_noncanonical_key",
	Level:                    LevelWarn,
	Multiplicity:             MultiplicityZeroOrManyPerRequest,
	UnboundedReason:          "one line per investment read whose ops answer holds a non-canonical key, so the count follows the investment reads a request makes; the line carries the request id when the context has one.",
	RequiredOnlyConstruction: true,
	Attribution:              []string{"org_id", "request_id"},
	BoundedAggregation:       "at most one line per investment read.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "subject_kind", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"repository", "team"}},
		// Keys of the THEME answer outside the canonical themes.
		{Key: "theme_keys", Type: FieldInt, Presence: PresenceRequired},
		// Keys of the SUBCATEGORY answer outside the canonical subcategories.
		{Key: "subcategory_keys", Type: FieldInt, Presence: PresenceRequired},
		// Of those, the keys with a value above 0: any one withholds the table.
		{Key: "above_zero_keys", Type: FieldInt, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the request context carries a request ID"},
	},
}

// ProjectStatusDrivers is the Info line of one project status driver decision: how many drivers were emitted or skipped, how many fact rows the status claims carry, how many carry none because another claim already carries the rows of the same fact, and how many had their rows cut at the claimed fact row bound, and which fact kinds were missing or partial and in which state. Counts and closed names only, never a value or a subject.
var ProjectStatusDrivers = Event{
	ID:                       "contextfabric.project_status_drivers",
	RequiredOnlyConstruction: true,
	Msg:                      "context fabric project status drivers",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrOnePerRequest,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "at most one line per investigation that builds project status drivers.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "emitted", Type: FieldInt, Presence: PresenceRequired},
		{Key: "skipped_budget", Type: FieldInt, Presence: PresenceRequired},
		{Key: "skipped_id_clash", Type: FieldInt, Presence: PresenceRequired},
		{Key: "rows_attached", Type: FieldInt, Presence: PresenceRequired},
		{Key: "rows_shared", Type: FieldInt, Presence: PresenceRequired},
		{Key: "rows_cut", Type: FieldInt, Presence: PresenceRequired},
		{Key: "missing_kinds", Type: FieldStringSlice, Presence: PresenceRequired, ClosedVocabulary: contextfabric.ProjectStatusDriverKindVocabulary()},
		{Key: "missing_states", Type: FieldStringSlice, Presence: PresenceRequired, ClosedVocabulary: contextfabric.ProjectStatusDriverMissingStateVocabulary()},
		{Key: "partial_kinds", Type: FieldStringSlice, Presence: PresenceRequired, ClosedVocabulary: contextfabric.ProjectStatusDriverKindVocabulary()},
		{Key: "partial_states", Type: FieldStringSlice, Presence: PresenceRequired, ClosedVocabulary: contextfabric.ProjectStatusDriverPartialStateVocabulary()},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the request context carries a request ID"},
	},
}

// TeamBlockersDrivers is the Info line of one team blockers driver decision: closed counts only, never a team, a count value or an id.
var TeamBlockersDrivers = Event{
	ID:                       "contextfabric.team_blockers_drivers",
	RequiredOnlyConstruction: true,
	Msg:                      "context fabric team blockers drivers",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrOnePerRequest,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "at most one line per investigation that builds team blockers drivers.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "emitted", Type: FieldInt, Presence: PresenceRequired},
		{Key: "truncated_served", Type: FieldInt, Presence: PresenceRequired},
		{Key: "skipped_missing", Type: FieldInt, Presence: PresenceRequired},
		{Key: "skipped_zero", Type: FieldInt, Presence: PresenceRequired},
		{Key: "skipped_budget", Type: FieldInt, Presence: PresenceRequired},
		{Key: "skipped_id_clash", Type: FieldInt, Presence: PresenceRequired},
		{Key: "skipped_stale", Type: FieldInt, Presence: PresenceRequired},
		{Key: "skipped_duplicate", Type: FieldInt, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the request context carries a request ID"},
	},
}

var (
	familyAgreementClassArr   = contextfabric.FamilyAgreementClassVocabulary()
	familyRouteSourceArr      = contextfabric.FamilyRouteSourceVocabulary()
	familyRouteDispositionArr = contextfabric.FamilyRouteDispositionVocabulary()
	familyProjectionRowArr    = contextfabric.FamilyProjectionRowVocabulary()
)

func withEmptyToken(tokens []string) []string {
	return append([]string{""}, tokens...)
}

func questionFamilyLineTokens() []string {
	vocab := contextfabric.QuestionFamilyVocabulary()
	out := make([]string, 0, len(vocab))
	for _, member := range vocab {
		out = append(out, string(member))
	}
	return out
}

func questionFamilySourceLineTokens() []string {
	vocab := contractsv1.ContextFabricQuestionFamilySourceVocabulary()
	out := make([]string, 0, len(vocab))
	for _, member := range vocab {
		out = append(out, string(member))
	}
	return out
}

// QuestionFamilyResolution is the Info line of the question family resolution (CHAOS-4579): the family served, where it came from, how the ensemble samples voted, the frame projection comparison and the routing decision. The per-sample rows ride as one bounded list; a sample past the ensemble bound is counted in samples_omitted. Closed values and counts only: no subject term, anchor or question text.
var QuestionFamilyResolution = Event{
	ID:                       "contextfabric.question_family_resolution",
	RequiredOnlyConstruction: true,
	Msg:                      "context fabric question family resolution",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrOnePerRequest,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "at most one line per interpretation; the sample list is bounded by the ensemble size (at most 7).",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "family", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: withEmptyToken(questionFamilyLineTokens())},
		{Key: "source", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: questionFamilySourceLineTokens()},
		{Key: "ensemble_size", Type: FieldInt, Presence: PresenceRequired},
		{Key: "downgraded_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "consensus_field_divergence", Type: FieldInt, Presence: PresenceRequired},
		{Key: "family_version", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"", contextfabric.QuestionFamilyTableVersion}},
		{Key: "sample_families", Type: FieldCountMap, Presence: PresenceRequired, ClosedVocabulary: questionFamilyLineTokens()},
		{Key: "samples", Type: FieldObjectSlice, Presence: PresenceRequired, MaxItems: contextfabric.QuestionFamilyEnsembleMax, Fields: []Field{
			{Key: "shape", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: withEmptyToken(investigationShapeLineTokens())},
			{Key: "attempted_family", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: withEmptyToken(questionFamilyLineTokens())},
			{Key: "resolved_family", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: withEmptyToken(questionFamilyLineTokens())},
			{Key: "row", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.FamilyPrecedenceRowVocabulary()},
			{Key: "incompatibility_reason", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.FamilyIncompatibilityReasonVocabulary()},
			{Key: "group_kind_set", Type: FieldBool, Presence: PresenceRequired},
			{Key: "scope_anchor_set", Type: FieldBool, Presence: PresenceRequired},
		}},
		{Key: "samples_omitted", Type: FieldInt, Presence: PresenceRequired},
		{Key: "shadow_frame_observed", Type: FieldBool, Presence: PresenceRequired},
		{Key: "shadow_frame_outcome", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: withEmptyToken(frameValidationOutcomeTokens)},
		{Key: "shadow_projection_version", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"", contextfabric.QuestionFrameVersion}},
		{Key: "shadow_projected_family", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: withEmptyToken(questionFamilyLineTokens())},
		{Key: "shadow_projected_row", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: withEmptyToken(arrayTokens(familyProjectionRowArr[:]))},
		{Key: "shadow_precedence_family", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: withEmptyToken(questionFamilyLineTokens())},
		{Key: "shadow_precedence_row", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.FamilyPrecedenceRowVocabulary()},
		{Key: "shadow_agreement_class", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: withEmptyToken(arrayTokens(familyAgreementClassArr[:]))},
		{Key: "shadow_agreed", Type: FieldBool, Presence: PresenceRequired},
		{Key: "family_source", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: withEmptyToken(arrayTokens(familyRouteSourceArr[:]))},
		{Key: "route_class", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: withEmptyToken(arrayTokens(familyAgreementClassArr[:]))},
		{Key: "route_disposition", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: withEmptyToken(arrayTokens(familyRouteDispositionArr[:]))},
		{Key: "route_switched", Type: FieldBool, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the request context carries a request ID"},
	},
}

// HealthDailyHealthCapCut is the Debug line of a health read whose daily_health display cap cut rows from one or more subjects' tables. The cut is also disclosed on the served fact (daily_health_omitted_count) and the read is marked truncated; this line carries counts and the closed subject-local flag only.
var HealthDailyHealthCapCut = Event{
	ID:                 "devhealthfacts.health_daily_health_cap_cut",
	Msg:                "health daily_health display cap cut rows",
	Level:              LevelDebug,
	Multiplicity:       MultiplicityZeroOrManyPerRequest,
	UnboundedReason:    "one line per health read that cut a daily_health table, so the count follows the health reads a request makes; the line carries no request id.",
	Attribution:        []string{"org_id"},
	BoundedAggregation: "one line per health read with a cut daily_health table.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "subjects_cut", Type: FieldInt, Presence: PresenceRequired},
		{Key: "subjects", Type: FieldInt, Presence: PresenceRequired},
		{Key: "subject_local", Type: FieldBool, Presence: PresenceRequired},
	},
}

// DeficiencyRuleBasisDayAbsent is the Info line of an operational_deficiencies read whose compounding-risk rule row parsed as a rule basis but names no score day, so the fact is served without rule_basis_as_of_day. The omission is also visible on the served fact (the field is absent); this line carries the org and the closed rule id only.
var DeficiencyRuleBasisDayAbsent = Event{
	ID:                 "devhealthfacts.rule_basis_day_absent",
	Msg:                "devhealthfacts.rule_basis_day_absent",
	Level:              LevelInfo,
	Multiplicity:       MultiplicityZeroOrManyPerRequest,
	UnboundedReason:    "one line per fired compounding-risk rule row of a deficiency read whose rationale names no day, so the count follows the teams the read covers; the line carries no request id.",
	Attribution:        []string{"org_id"},
	BoundedAggregation: "one line per fired compounding-risk rule row without a day.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "rule_id", Type: FieldString, Presence: PresenceRequired},
	},
}

// DeficiencyRuleBasisDayInvalid is the Warn line of an operational_deficiencies read whose compounding-risk rule row names a score day that is not a calendar date, so the fact is served without rule_basis_as_of_day. The invalid text is sanitized before it is written.
var DeficiencyRuleBasisDayInvalid = Event{
	ID:                 "devhealthfacts.rule_basis_day_invalid",
	Msg:                "devhealthfacts.rule_basis_day_invalid",
	Level:              LevelWarn,
	Multiplicity:       MultiplicityZeroOrManyPerRequest,
	UnboundedReason:    "one line per fired compounding-risk rule row of a deficiency read whose rationale names an impossible day, so the count follows the teams the read covers; the line carries no request id.",
	Attribution:        []string{"org_id"},
	BoundedAggregation: "one line per fired compounding-risk rule row with an invalid day.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "rule_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "day", Type: FieldString, Presence: PresenceRequired},
	},
}

// FactBytesBoundExceeded is the Warn line of a producer that dropped an additive time series because it, with the legacy rows, passed the joint cell or byte bound of a dual-table fact. The drop is also disclosed on the served fact; producer and kind are closed values, never row content.
var FactBytesBoundExceeded = Event{
	RequiredOnlyConstruction: true,
	ID:                       "devhealthfacts.fact_bytes_bound_exceeded",
	Msg:                      "context_fabric_fact_bytes_bound_exceeded",
	Level:                    LevelWarn,
	Multiplicity:             MultiplicityZeroOrManyPerRequest,
	UnboundedReason:          "one line per dual-table fact a producer drops a time series from, so the count follows the facts a read returns; the line carries the request ID when the request context has one.",
	Attribution:              []string{"producer", "kind"},
	BoundedAggregation:       "one line per dropped time series of a dual-table fact.",
	Fields: []Field{
		{Key: "producer", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"flow"}},
		{Key: "kind", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: arrayTokens(organizationFactKindArr[:])},
		{Key: "combined_cells_max", Type: FieldInt, Presence: PresenceRequired},
		{Key: "combined_bytes_max", Type: FieldInt, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the request context carries a request ID"},
	},
}

// SubjectIDShapeRejected is the Warn line of a provider that could not match requested subjects to its row-key shape; the rejected subjects are disclosed on the served result as an omitted count and a truncated state. A count only, never a subject id.
var SubjectIDShapeRejected = Event{
	RequiredOnlyConstruction: true,
	ID:                       "devhealthfacts.subject_id_shape_rejected",
	Msg:                      "context_fabric_subject_id_shape_rejected",
	Level:                    LevelWarn,
	Multiplicity:             MultiplicityZeroOrManyPerRequest,
	UnboundedReason:          "one line per provider read that rejects subjects, so the count follows the reads a request makes; the line carries the request ID when the request context has one.",
	Attribution:              []string{"producer", "kind"},
	BoundedAggregation:       "one line per provider read with a positive rejected count.",
	Fields: []Field{
		{Key: "producer", Type: FieldString, Presence: PresenceRequired, Pattern: `^devhealthfacts\.[a-z_]+$`, PatternExample: "devhealthfacts.flow"},
		{Key: "kind", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: arrayTokens(organizationFactKindArr[:])},
		{Key: "rejected", Type: FieldInt, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the request context carries a request ID"},
	},
}

// OwningTeamsTruncated is the Warn line of an identity read that had more owning teams for a repository than its table carries; the omitted count is also on the served fact and result.
var OwningTeamsTruncated = Event{
	RequiredOnlyConstruction: true,
	ID:                       "devhealthfacts.owning_teams_truncated",
	Msg:                      "context_fabric_owning_teams_truncated",
	Level:                    LevelWarn,
	Multiplicity:             MultiplicityZeroOrManyPerRequest,
	UnboundedReason:          "one line per identity read that truncates owning teams, so the count follows the reads a request makes; the line carries the request ID when the request context has one.",
	Attribution:              []string{"producer"},
	BoundedAggregation:       "one line per identity read with truncated owning teams.",
	Fields: []Field{
		{Key: "producer", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"devhealthfacts.identity"}},
		{Key: "omitted", Type: FieldInt, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the request context carries a request ID"},
	},
}

// KindOffer is the Info line (graphrank/tracer.go, case "kind_offer",
// CHAOS-4012) reporting kindOfferMaterial/candidateOfferMaterial/
// handleOfferMaterial's own combined per-resolution offer bookkeeping --
// UNCONDITIONAL: these three run on every resolution, never gated behind a
// "still missing" precondition, so this stage fires every time a tracer is
// wired. CHAOS-5636: folded (kindOfferFold, resolve.go) the same way
// anchor_offer/kind_coverage_floor already are -- the mechanism's own
// business trigger is unconditional, but the call site sits deep inside
// resolveSubjects, downstream of several early returns that would
// otherwise skip it silently.
var KindOffer = Event{
	ID:                 "graphrank.kind_offer",
	Msg:                "context fabric resolution trace: kind offer",
	Level:              LevelInfo,
	Multiplicity:       MultiplicityExactlyOnePerRequest,
	Attribution:        []string{"request_id"},
	BoundedAggregation: "exactly one line per resolveSubjects call -- kindOfferMaterial/candidateOfferMaterial/handleOfferMaterial's own unconditional call site, folded (CHAOS-5636) so an early return upstream cannot skip it.",
	Fields: []Field{
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "stage", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"kind_offer"}},
		{Key: "explicit_hint_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "declared_hint_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "declared_withheld_not_in_pool_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "distinct_kind_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "suppressed_by_cardinality", Type: FieldBool, Presence: PresenceRequired},
		{Key: "suppressed_by_unservable_declared_kind", Type: FieldBool, Presence: PresenceRequired},
		{Key: "candidate_offer_count", Type: FieldInt, Presence: PresenceRequired},
		{
			Key: "offer_kind", Type: FieldString, Presence: PresenceRequired,
			// Open vocabulary in THIS package's own sense (the field is
			// actually a small fixed set -- "kind"/"candidate"/"both"/"" --
			// but graphrank's own resolve.go computes it inline rather than
			// through a named, exported constant list this package could
			// read without retyping it, so it is left undeclared here
			// rather than risking a third, drifted copy).
		},
		{Key: "candidate_offer_labels_normalized_count", Type: FieldInt, Presence: PresenceRequired},
		{
			Key: "boundary_kinds", Type: FieldStringSlice, Presence: PresenceRequired,
			// Closed-vocabulary subject-kind VALUES only (never a canonical
			// id, never candidate identity) -- open string_slice here, the
			// same convention KindOfferWithheld's own withheld_kinds and
			// KindCoverageFloor's own missing_kinds_list already use.
		},
		{Key: "boundary_kinds_before_repair", Type: FieldStringSlice, Presence: PresenceRequired},
		{Key: "distinct_kind_count_before_repair", Type: FieldInt, Presence: PresenceRequired},
		{Key: "suppressed_by_cardinality_before_repair", Type: FieldBool, Presence: PresenceRequired},
		{Key: "handle_offer_count_before_graph_source", Type: FieldInt, Presence: PresenceRequired},
		{Key: "handle_offer_graph_derived_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "handle_offer_graph_derived_rejected_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "offered_under_window_gate", Type: FieldBool, Presence: PresenceRequired},
		{Key: "offer_floor", Type: FieldFloat, Presence: PresenceRequired},
		{Key: "offer_floor_pool_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "offer_floor_refused_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "offer_floor_candidates", Type: FieldStringSlice, Presence: PresenceRequired},
		{Key: "offer_floor_decision", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"offered", "no_offer"}},
		{Key: "offer_floor_reason", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"admitted_candidates_offered", "empty_pool", "every_candidate_below_floor", "no_offer_material", "not_evaluated"}},
		{Key: "offer_floor_offers", Type: FieldStringSlice, Presence: PresenceRequired},
	},
}

// ConfirmedKindScope is the Info line (graphrank/tracer.go, case
// "confirmed_kind_scope", CHAOS-4154/CHAOS-4155) reporting the
// confirmed-kind truncation-scoping mechanism's own operator-visible half,
// including the CHAOS-4155 Phase 1 shadow vector census riding the same
// line. Genuinely MultiplicityZeroOrOnePerRequest, NOT ExactlyOnePerRequest
// despite looking like the same "fold it unconditional" class as
// KindOffer/AnchorOffer/KindCoverageFloor at a glance:
// TestResolveSubjects_ConfirmedKindScope_NilConfirmedKindNeverTriggers
// (chaos4154_confirmed_kind_scope_test.go) pins a CHAOS-4039
// non-interference requirement that this mechanism stay STRUCTURALLY
// UNREACHABLE for a confirmedKind==nil resolution -- a synthetic "never
// attempted" fallback line on every such resolution would violate that
// guarantee by making the stage fire where the ticket that owns it
// requires silence. CertifyAbsent asserts the (far more common) case where
// it never fires.
var ConfirmedKindScope = Event{
	ID:                 "graphrank.confirmed_kind_scope",
	Msg:                "context fabric resolution trace: confirmed kind scope",
	Level:              LevelInfo,
	Multiplicity:       MultiplicityZeroOrOnePerRequest,
	Attribution:        []string{"request_id"},
	BoundedAggregation: "at most one line per resolveSubjects call -- gated on confirmedKind != nil && resolution-wide searchTruncated && nothing committed yet (CHAOS-4039 requires it stay structurally unreachable otherwise); CertifyAbsent asserts the case where it never fires.",
	Fields: []Field{
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "stage", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"confirmed_kind_scope"}},
		{Key: "state", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: confirmedKindScopeState},
		{Key: "candidate_count", Type: FieldInt, Presence: PresenceRequired},
		{
			Key: "vector_census_state", Type: FieldString, Presence: PresenceRequired,
			// Not always populated: zero-value "" on every state other than
			// confirmedKindScopePlanIncomplete, the only case that invokes
			// the CHAOS-4155 shadow arm at all. Declared PresenceRequired
			// (always WRITTEN, explicit zero/empty when not applicable) --
			// see clause 3's own "absence must never substitute for a
			// measured zero" -- so "" is a legitimate, closed-vocabulary
			// member here, not an omission.
			ClosedVocabulary: append(append([]string{}, confirmedKindVectorScopeState...), ""),
		},
		{Key: "vector_census_population_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "vector_census_enumerated_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "vector_census_malformed_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "vector_census_query_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "vector_census_queries_scored", Type: FieldInt, Presence: PresenceRequired},
		{Key: "vector_census_comparison_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "vector_census_rival_count_above_tau", Type: FieldInt, Presence: PresenceRequired},
		{Key: "vector_census_snapshot_stable", Type: FieldBool, Presence: PresenceRequired},
		{Key: "vector_census_duration_ms", Type: FieldInt, Presence: PresenceRequired},
	},
}

// lowPopulationKindScopeOutcome is the closed vocabulary
// LowPopulationKindScope's own summary line reports on
// LowPopulationKindScopeOutcome -- the four values
// chaos4417_low_population_kind_scope.go's own lowPopulationKindScopeOutcome*
// constants carry.
var lowPopulationKindScopeOutcome = []string{"vector_configured", "offer_only", "no_low_pop_candidates", "error"}

// LowPopulationKindScope is the Debug per-kind line (graphrank/tracer.go,
// case "low_population_kind_scope", CHAOS-4417) emitted once per
// chaos4417LowPopulationScopedKinds member attempted this resolution --
// this specification's sixth MultiplicityBoundedManyPerPass event, bounded
// by that fixed-length constant, self-carrying Index/Total (CHAOS-5636)
// the same way Search/KindHintSearch/ExactNameSearch already do.
var LowPopulationKindScope = Event{
	ID:                 "graphrank.low_population_kind_scope",
	Msg:                "context fabric resolution trace: low population kind scope",
	Level:              LevelDebug,
	Multiplicity:       MultiplicityBoundedManyPerPass,
	Attribution:        []string{"request_id"},
	BoundedAggregation: "bounded per resolveSubjects call by len(chaos4417LowPopulationScopedKinds), a fixed constant known before the loop starts -- self-carried index/total, cross-checked against no sibling summary count (the summary shares no field with the detail line; see LowPopulationKindScopeSummary's own doc comment for why the two were split onto distinct Msg strings).",
	Fields: []Field{
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "stage", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"low_population_kind_scope"}},
		{
			Key: "kind", Type: FieldString, Presence: PresenceRequired,
			// Open vocabulary: a contextfabric.SubjectKind token, always
			// one of chaos4417LowPopulationScopedKinds' own three members
			// on this variant (never empty -- empty is the summary's own
			// discriminator, which is why the two now carry distinct Msg
			// strings rather than sharing this one).
		},
		{Key: "state", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: confirmedKindScopeState},
		{Key: "candidate_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "index", Type: FieldInt, Presence: PresenceRequired},
		{Key: "total", Type: FieldInt, Presence: PresenceRequired},
	},
}

// LowPopulationKindScopeSummary is the Debug once-per-request line
// (graphrank/tracer.go, case "low_population_kind_scope", empty
// LowPopulationKindScopeKind) folding applyLowPopulationKindOffers' own
// call into one outcome token -- fired exactly once per call via a plain
// deferred statement (chaos4417_low_population_kind_scope.go), regardless
// of outcome, INCLUDING the vector-configured early return, so this is
// MultiplicityExactlyOnePerRequest, not conditional the way the sibling
// per-kind detail line is.
//
// CHAOS-5636 class fix: this used to share ITS OWN Msg with the per-kind
// detail line above (discriminated only by an empty "kind" field value,
// not by Stage/Msg the way every other detail/summary pair in this
// package already is) -- certify's own line lookup matches by Msg alone,
// so declaring these as two Events sharing one Msg would have
// certifyBoundedMany silently mix this line into the detail scope's own
// Index/Total agreement check. Given its own Msg here, the same fix
// AnchorKindWithheld already needed for a different Msg collision (its
// own doc comment).
var LowPopulationKindScopeSummary = Event{
	ID:                 "graphrank.low_population_kind_scope_summary",
	Msg:                "context fabric resolution trace: low population kind scope summary",
	Level:              LevelDebug,
	Multiplicity:       MultiplicityExactlyOnePerRequest,
	Attribution:        []string{"request_id"},
	BoundedAggregation: "exactly one line per resolveSubjects call, emitted via a plain deferred statement inside applyLowPopulationKindOffers -- including the vector-configured early return.",
	Fields: []Field{
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "stage", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"low_population_kind_scope"}},
		{Key: "outcome", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: lowPopulationKindScopeOutcome},
	},
}

// IdentityGate is the Debug per-candidate line (graphrank/tracer.go, case
// "identity_gate", CHAOS-3884) emitted from NodeCandidate (candidate.go)
// for every isAliasLookupScopedKind candidate -- this specification's
// seventh MultiplicityBoundedManyPerPass event, and the one whose own
// Index/Total (CHAOS-5636) cannot be stamped at the Trace call itself:
// NodeCandidate fires from TWO separate call sites in resolve.go, each its
// own loop with no shared upfront bound. identityGateSummaryBuffer
// (resolve.go) now buffers every detail line (not only counts) and stamps
// Index/Total at flush, once the call's own total gate-checked population
// is finally known -- see that buffer's own doc comment for the full
// mechanism and why it is the one deliberate exception to this package's
// "forward first, bookkeep second" fold shape.
var IdentityGate = Event{
	ID:                 "graphrank.identity_gate",
	Msg:                "context fabric resolution trace: identity gate",
	Level:              LevelDebug,
	Multiplicity:       MultiplicityBoundedManyPerPass,
	Attribution:        []string{"request_id"},
	BoundedAggregation: "bounded per resolveSubjects call by however many isAliasLookupScopedKind candidates NodeCandidate builds across BOTH its own call sites -- self-carried index/total, stamped at identityGateSummaryBuffer.flush() once that total is known, matching IdentityGateSummary's own candidate_count for the same call.",
	Fields: []Field{
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "stage", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"identity_gate"}},
		{Key: "subject_kind", Type: FieldString, Presence: PresenceRequired},
		{Key: "subject_canonical_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "from_keyed_identity_lookup", Type: FieldBool, Presence: PresenceRequired},
		{Key: "eligible_kind", Type: FieldBool, Presence: PresenceRequired},
		{Key: "alias_matched", Type: FieldBool, Presence: PresenceRequired},
		{Key: "provider_matched", Type: FieldBool, Presence: PresenceRequired},
		{Key: "gate_fired", Type: FieldBool, Presence: PresenceRequired},
		{Key: "final_confidence", Type: FieldFloat, Presence: PresenceRequired},
		{Key: "index", Type: FieldInt, Presence: PresenceRequired},
		{Key: "total", Type: FieldInt, Presence: PresenceRequired},
	},
}

// IdentityGateSummary is the Info once-per-call line (graphrank/tracer.go,
// case "identity_gate", IdentityGateSummary==true) folding IdentityGate's
// own call into one aggregate -- emitted by identityGateSummaryBuffer.flush()
// ONLY when at least one candidate reached the gate (candidateCount==0
// withholds the summary entirely: "silence means never reached", the same
// convention SurvivorVerdictSummary's own doc comment uses), hence
// MultiplicityZeroOrOnePerRequest rather than Exactly.
var IdentityGateSummary = Event{
	ID:                 "graphrank.identity_gate_summary",
	Msg:                "context fabric resolution trace: identity gate summary",
	Level:              LevelInfo,
	Multiplicity:       MultiplicityZeroOrOnePerRequest,
	Attribution:        []string{"request_id"},
	BoundedAggregation: "at most one line per resolveSubjects call -- withheld entirely when no alias-lookup-scoped candidate reached the gate; CertifyAbsent asserts that case.",
	Fields: []Field{
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "stage", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"identity_gate"}},
		{Key: "candidate_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "fired_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "fired_ids", Type: FieldStringSlice, Presence: PresenceRequired},
	},
}

// shadowOutcome is the closed vocabulary ShadowOutcome (chaos3899_evidence_round.go's
// own ShadowOutcome type) carries.
var shadowOutcome = []string{"would_commit", "would_no_match", "would_clarify"}

// kindInsensitivityOutcome is the closed vocabulary
// chaos3900_structure_offers.go's own kindInsensitivityOutcome type carries
// (four fixed values), reused by BOTH ShadowKindInsensitivityOutcome and
// ShadowHandleInsensitivityOutcome -- plus the empty string, the zero value
// written whenever the respective *InsensitivityEvaluated bool is false
// (the probe never ran).
var kindInsensitivityOutcome = []string{"", "commit_sound", "no_match_sound", "kind_sensitive_outcome", "probe_error"}

// explicitKindNarrowingMode is the closed vocabulary
// chaos3900_structure_offers.go's own explicitKindNarrowingMode type
// carries (including its own zero value ""), ridden by
// ShadowKindInsensitivityMode.
var explicitKindNarrowingMode = []string{"", "narrowed", "observed_no_overlap", "observed_subsumed"}

// EvidenceRound is the Info line (graphrank/tracer.go, case
// "evidence_round", CHAOS-3899 design brief v5 Slice A) reporting the
// shadow evidence round's own per-resolution outcome, SUPPRESSED from any
// commit-path decision -- measurement only. Fires on every call that
// reaches past the axis/scope gates INCLUDING a refused one (design brief
// §6/§7's own non-vacuity bar: "the round ran but found nothing" and "the
// round never ran" must be structurally distinguishable), gated on
// deps.CensusFunc != nil and the stalled-resolution precondition
// (resolve.go's own call site), hence MultiplicityZeroOrOnePerRequest.
var EvidenceRound = Event{
	ID:                 "graphrank.evidence_round",
	Msg:                "context fabric resolution trace: evidence round (shadow)",
	Level:              LevelInfo,
	Multiplicity:       MultiplicityZeroOrOnePerRequest,
	Attribution:        []string{"request_id"},
	BoundedAggregation: "at most one line per resolveSubjects call -- gated on deps.CensusFunc != nil and the stalled-resolution precondition (nothing committed, resolution-wide searchTruncated); CertifyAbsent asserts the (far more common) case where it never runs.",
	Fields: []Field{
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "stage", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"evidence_round"}},
		{Key: "shadow_outcome", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: shadowOutcome},
		{
			Key: "shadow_reason", Type: FieldString, Presence: PresenceRequired,
			// Open vocabulary: a DegradationReason token (chaos3899_handle_grammar.go),
			// a large cross-cutting enum this package leaves open rather
			// than retype, the same convention DecisionSummary's own
			// commit_gate/refuse_basis fields already use for their own
			// cross-package reason tokens.
		},
		{
			Key: "shadow_d_identity_hash", Type: FieldString, Presence: PresenceRequired,
			// Open vocabulary: a SHA-256 hex digest, or "".
		},
		{Key: "shadow_precondition_unproven", Type: FieldBool, Presence: PresenceRequired},
		{Key: "shadow_unscoped_visibility", Type: FieldBool, Presence: PresenceRequired},
		{Key: "shadow_grant_scoped", Type: FieldBool, Presence: PresenceRequired},
		{Key: "shadow_non_censused_survivor", Type: FieldBool, Presence: PresenceRequired},
		{Key: "shadow_handle_grammar_bound", Type: FieldBool, Presence: PresenceRequired},
		{Key: "shadow_anchor_unique_claimant", Type: FieldBool, Presence: PresenceRequired},
		{Key: "shadow_anchor_receipt_confirmed", Type: FieldBool, Presence: PresenceRequired},
		{Key: "shadow_kinds_censused", Type: FieldInt, Presence: PresenceRequired},
		{Key: "shadow_kind_insensitivity_evaluated", Type: FieldBool, Presence: PresenceRequired},
		{Key: "shadow_kind_insensitivity_outcome", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: kindInsensitivityOutcome},
		{Key: "shadow_kind_insensitivity_mode", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: explicitKindNarrowingMode},
		{Key: "shadow_handle_insensitivity_evaluated", Type: FieldBool, Presence: PresenceRequired},
		{Key: "shadow_handle_insensitivity_outcome", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: kindInsensitivityOutcome},
		{Key: "shadow_caller_hint_short_circuit", Type: FieldBool, Presence: PresenceRequired},
		{Key: "shadow_survivor_excluded_reason", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"", "scope_anchor"}},
		{Key: "shadow_trigger", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"caller_hint", "committed_scope_anchor", "stalled"}},
		{Key: "shadow_caller_narrowing", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"", "narrowed_to_one", "narrowed_to_none", "narrowed_to_many", "census_truncated", "satisfier_read_failed"}},
		{Key: "shadow_narrowed_from", Type: FieldInt, Presence: PresenceRequired},
		{Key: "shadow_narrowed_to", Type: FieldInt, Presence: PresenceRequired},
	},
}

// EvidenceProbe is the Info per-kind line (graphrank/tracer.go, case
// "evidence_probe", CHAOS-3899 design brief §1.3(3)) -- ONE per-kind census
// receipt, never aggregated across kinds. This specification's eighth
// MultiplicityBoundedManyPerPass event: bounded per call by len(a.Kinds),
// known before its own loop starts (the SAME slice EvidenceRound's own
// shadow_kinds_censused already counts), self-carrying Index/Total
// (CHAOS-5636).
var EvidenceProbe = Event{
	ID:                 "graphrank.evidence_probe",
	Msg:                "context fabric resolution trace: evidence probe (shadow census)",
	Level:              LevelInfo,
	Multiplicity:       MultiplicityBoundedManyPerPass,
	Attribution:        []string{"request_id"},
	BoundedAggregation: "bounded per resolveSubjects call by len(a.Kinds), the SAME count EvidenceRound's own shadow_kinds_censused reports for the same call -- self-carried index/total.",
	Fields: []Field{
		{
			Key: "census_kind", Type: FieldString, Presence: PresenceRequired,
			// Open vocabulary: a contextfabric.SubjectKind token.
		},
		{Key: "census_complete", Type: FieldBool, Presence: PresenceRequired},
		{Key: "census_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "census_read_at_unix", Type: FieldInt, Presence: PresenceRequired},
		{
			Key: "census_protocol", Type: FieldString, Presence: PresenceRequired,
			// Open vocabulary: caller-supplied via deps.CensusFunc
			// (CensusOutcome.Protocol), not a closed set this package
			// itself owns.
		},
		{Key: "census_closure_mismatch", Type: FieldBool, Presence: PresenceRequired},
		{Key: "census_statement_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "census_rows_read", Type: FieldInt, Presence: PresenceRequired},
		{Key: "census_handle_applied", Type: FieldBool, Presence: PresenceRequired},
		{Key: "census_anchor_applied", Type: FieldBool, Presence: PresenceRequired},
		{Key: "census_repository_filter_applied", Type: FieldBool, Presence: PresenceRequired},
		{Key: "shadow_caller_hint_short_circuit", Type: FieldBool, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "stage", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"evidence_probe"}},
		{Key: "index", Type: FieldInt, Presence: PresenceRequired},
		{Key: "total", Type: FieldInt, Presence: PresenceRequired},
	},
}

// evidenceCensusCommitOutcome is the closed vocabulary
// emitEvidenceCensusCommit's own "outcome" argument (resolve.go, CHAOS-5636
// fold) carries: "refused" (graph-missing-satisfier or unauthorized/invalid
// node), the contest-admission disposition token graphrank's own
// contestSetDisposition constant carries ("anchor_kind_withheld" --
// AnchorKindWithheld's own doc comment), or "merged".
var evidenceCensusCommitOutcome = []string{"refused", "anchor_kind_withheld", "merged"}

// evidenceCensusCommitReason is the closed vocabulary
// EvidenceCensusCommit's own "census_commit_reason" field carries: empty
// (every outcome but the graph-missing-satisfier refusal never sets it),
// the ReasonGraphMissingSatisfier token (chaos3899_handle_grammar.go), or
// resolve.go's own censusCommitErrorReason constant.
var evidenceCensusCommitReason = []string{"", "graph_missing_satisfier", "census_commit_error"}

// EvidenceCensusCommit is the Info line (graphrank/tracer.go, case
// "evidence_census_commit", CHAOS-3896 Slice C) reporting
// mergeCensusAttestedSatisfier's own commit-gate outcome for the shadow
// evidence round's own attested satisfier. CHAOS-5636: this function's
// four internal Trace call sites now route through ONE shared emission
// point (emitEvidenceCensusCommit, resolve.go) rather than four
// independent ResolutionTraceEvent{...} literals -- see that helper's own
// doc comment for why. MultiplicityZeroOrOnePerRequest: mergeCensusAttestedSatisfier
// has exactly one, unlooped call site, itself gated on the evidence round
// having named an attested satisfier -- folding the site count from four
// to one does not change that a genuine backend fault/absence legitimately
// produces zero lines.
var EvidenceCensusCommit = Event{
	ID:                 "graphrank.evidence_census_commit",
	Msg:                "context fabric resolution trace: evidence census commit",
	Level:              LevelInfo,
	Multiplicity:       MultiplicityZeroOrOnePerRequest,
	Attribution:        []string{"request_id"},
	BoundedAggregation: "at most one line per resolveSubjects call -- mergeCensusAttestedSatisfier's own single, unlooped call site, gated on the evidence round naming an attested satisfier; CertifyAbsent asserts the (far more common) case where it never runs.",
	Fields: []Field{
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "stage", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"evidence_census_commit"}},
		{Key: "subject_kind", Type: FieldString, Presence: PresenceRequired},
		{Key: "subject_canonical_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "outcome", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: evidenceCensusCommitOutcome},
		{Key: "graph_existence_ok", Type: FieldBool, Presence: PresenceRequired},
		{Key: "census_commit_reason", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: evidenceCensusCommitReason},
		{Key: "census_commit_handle_explicit", Type: FieldBool, Presence: PresenceRequired},
	},
}

// EvidenceCensusListing (CHAOS-12467) is the Info line of one census listing: the
// count it spoke for, what it listed, the keyed reads it made and their time. The
// live run reads the listing's cost here. Counts and closed values only: the
// satisfier ids are not traced (slice B doc §4).
var EvidenceCensusListing = Event{
	ID:                 "graphrank.evidence_census_listing",
	Msg:                "context fabric resolution trace: evidence census listing",
	Level:              LevelInfo,
	Multiplicity:       MultiplicityZeroOrOnePerRequest,
	Attribution:        []string{"request_id"},
	BoundedAggregation: "at most one line per resolveSubjects call: listCensusSatisfiers has one unlooped call site, reached only when a stalled round counted a satisfier of the question's one handle.",
	Fields: []Field{
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "stage", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"evidence_census_listing"}},
		{Key: "census_kind", Type: FieldString, Presence: PresenceRequired},
		{Key: "census_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "census_listed", Type: FieldInt, Presence: PresenceRequired},
		{Key: "census_listing_reads", Type: FieldInt, Presence: PresenceRequired},
		{Key: "census_listing_refused", Type: FieldInt, Presence: PresenceRequired},
		{Key: "elapsed_ms", Type: FieldInt, Presence: PresenceRequired},
		{Key: "outcome", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"listed", "partly_listed", "unlisted"}},
		{Key: "census_listing_reason", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"", "over_budget", "closure_mismatch", "narrowing_undecided", "budget_below_two", "refused"}},
	},
}

// EvidenceSourceNative is the Info line (graphrank/tracer.go, case
// "evidence_source_native", CHAOS-3918/CHAOS-3899 widening measurement)
// reporting traceSourceNativeBinds' own aggregate bind count -- fires
// unconditionally once the shadow round reaches past its own axis/scope
// gates (mirrors EvidenceRound's own non-vacuity proof), so it is
// MultiplicityZeroOrOnePerRequest with the SAME gating as EvidenceRound,
// never a second independent condition.
var EvidenceSourceNative = Event{
	ID:                 "graphrank.evidence_source_native",
	Msg:                "context fabric resolution trace: evidence source native (shadow widening)",
	Level:              LevelInfo,
	Multiplicity:       MultiplicityZeroOrOnePerRequest,
	Attribution:        []string{"request_id"},
	BoundedAggregation: "at most one line per resolveSubjects call -- the SAME gating EvidenceRound's own call site carries (traceSourceNativeBinds is called from inside RunShadowEvidenceRound, past the same axis/scope gates); CertifyAbsent asserts the case where the round never reaches that point.",
	Fields: []Field{
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "stage", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"evidence_source_native"}},
		{Key: "source_native_match_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "source_native_any_resolved", Type: FieldBool, Presence: PresenceRequired},
	},
}

// sourceNativeGrammar is the closed vocabulary ShadowSourceNativeGrammar
// carries -- the five FIXED grammar names
// chaos3899_source_native_grammar.go's own sourceNativeGrammarRegistry
// declares (Grammar is always `entry.name`, never a matched literal).
var sourceNativeGrammar = []string{
	"provider_qualified_name", "repo_slug", "branch_name_keyword", "branch_name_prefix", "commit_sha",
}

// EvidenceSourceNativeProbe is the Debug per-match line (graphrank/tracer.go,
// case "evidence_source_native_probe", CHAOS-3918) -- ONE per-match
// receipt, mirroring EvidenceProbe's own "per-kind, never aggregated"
// cardinality one level down to "per grammar match". This specification's
// ninth MultiplicityBoundedManyPerPass event: bounded per call by
// len(binds), the SAME slice EvidenceSourceNative's own
// source_native_match_count already counts, self-carrying Index/Total
// (CHAOS-5636).
var EvidenceSourceNativeProbe = Event{
	ID:                 "graphrank.evidence_source_native_probe",
	Msg:                "context fabric resolution trace: evidence source native probe (shadow widening)",
	Level:              LevelDebug,
	Multiplicity:       MultiplicityBoundedManyPerPass,
	Attribution:        []string{"request_id"},
	BoundedAggregation: "bounded per resolveSubjects call by len(binds), the SAME count EvidenceSourceNative's own source_native_match_count reports for the same call -- self-carried index/total.",
	Fields: []Field{
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "stage", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"evidence_source_native_probe"}},
		{Key: "source_native_grammar", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: sourceNativeGrammar},
		{Key: "source_native_resolved", Type: FieldBool, Presence: PresenceRequired},
		{
			Key: "source_native_kind", Type: FieldString, Presence: PresenceRequired,
			// Open vocabulary: a contextfabric.SubjectKind token, or "" when
			// source_native_resolved is false.
		},
		{Key: "index", Type: FieldInt, Presence: PresenceRequired},
		{Key: "total", Type: FieldInt, Presence: PresenceRequired},
	},
}

// survivorVerdict is the closed vocabulary SurvivorVerdict carries --
// chaos3896_slice_b_presentation.go's own two verdict names.
var survivorVerdict = []string{"neutral", "eliminated"}

// SliceBSurvivorVerdict is the Debug per-candidate line
// (graphrank/tracer.go, case "slice_b_survivor_verdict", CHAOS-4088)
// reporting SurvivorsFirstOrder's own candidateSurvivorVerdict for each
// candidate in the FINAL list -- this specification's tenth
// MultiplicityBoundedManyPerPass event, bounded by len(ordered) (known
// before its own loop starts, the SAME count the sibling summary's own
// candidate_count reports), self-carrying Index/Total (CHAOS-5636).
var SliceBSurvivorVerdict = Event{
	ID:                 "graphrank.slice_b_survivor_verdict",
	Msg:                "context fabric resolution trace: slice b survivor verdict",
	Level:              LevelDebug,
	Multiplicity:       MultiplicityBoundedManyPerPass,
	Attribution:        []string{"request_id"},
	BoundedAggregation: "bounded per resolveSubjects call by len(ordered), the SAME count SliceBSurvivorVerdictSummary's own candidate_count reports for the same call -- self-carried index/total; zero lines whenever attestation.Reason == ReasonBudgetExhausted (the function's own early return before either loop runs).",
	Fields: []Field{
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "stage", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"slice_b_survivor_verdict"}},
		{Key: "subject_kind", Type: FieldString, Presence: PresenceRequired},
		{Key: "subject_canonical_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "survivor_verdict", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: survivorVerdict},
		{Key: "index", Type: FieldInt, Presence: PresenceRequired},
		{Key: "total", Type: FieldInt, Presence: PresenceRequired},
	},
}

// SliceBSurvivorVerdictSummary is the Info once-per-call line
// (graphrank/tracer.go, case "slice_b_survivor_verdict",
// SurvivorVerdictSummary==true) folding SurvivorsFirstOrder's own call
// into one aggregate -- emitted only when len(ordered) > 0 ("silence means
// never reached", the same convention IdentityGateSummary's own doc
// comment uses), hence MultiplicityZeroOrOnePerRequest.
var SliceBSurvivorVerdictSummary = Event{
	ID:                 "graphrank.slice_b_survivor_verdict_summary",
	Msg:                "context fabric resolution trace: slice b survivor verdict summary",
	Level:              LevelInfo,
	Multiplicity:       MultiplicityZeroOrOnePerRequest,
	Attribution:        []string{"request_id"},
	BoundedAggregation: "at most one line per resolveSubjects call -- withheld entirely when SurvivorsFirstOrder's own candidate list is empty; CertifyAbsent asserts that case.",
	Fields: []Field{
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "stage", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"slice_b_survivor_verdict"}},
		{Key: "candidate_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "neutral_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "eliminated_count", Type: FieldInt, Presence: PresenceRequired},
		{
			Key: "eliminated_ids", Type: FieldStringSlice, Presence: PresenceRequired,
			// Open vocabulary: canonical ids, capped at traceSummaryIDCap.
		},
	},
}

// All is every event this specification declares. Generate() and the
// certification runner both range over exactly this slice -- neither
// maintains a second list.
// SemanticStatePersistence is the Save-site decision about one result's
// persisted reading: whether a snapshot was written, and when it was not, the
// closed reason and the bound it breached.
//
// Declared HERE and not only emitted, because the certifier is what makes a
// line's shape a promise rather than a habit: the 30-member `state` group
// carries the whole reading, and it is declared against the SAME member list
// the continuation decision's two readings use, so the three groups cannot
// drift apart.
var SemanticStatePersistence = Event{
	ID:                 "contextfabric.semantic_state_persistence",
	Msg:                "context fabric semantic state persistence",
	Level:              LevelInfo,
	Multiplicity:       MultiplicityExactlyOnePerRequest,
	Attribution:        []string{"request_id"},
	BoundedAggregation: "exactly one line per Save, from the engine's single save site; a request that never reaches Save emits none.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "result_id", Type: FieldString, Presence: PresenceRequired},
		// Open: the ancestry parent, or empty on a first turn.
		{Key: "parent_result_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "site", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.SemanticStatePersistenceLineVocabulary("site")},
		{Key: "decision", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.SemanticStatePersistenceLineVocabulary("decision")},
		{Key: "absence", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.SemanticStatePersistenceLineVocabulary("absence")},
		{Key: "oversized_bound", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.SemanticStatePersistenceLineVocabulary("oversized_bound")},
		{Key: "reject_reason", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.SemanticStatePersistenceLineVocabulary("reject_reason")},
		{Key: "encoded_bytes", Type: FieldInt, Presence: PresenceRequired},
		{Key: "encoded_cap", Type: FieldInt, Presence: PresenceRequired},
		{Key: "state", Type: FieldObject, Presence: PresenceRequired, Fields: semanticStateGroupFields},
		// What this Save did about a clarification prompt's carried chain
		// member, the state it wrote, the answered result it names (open,
		// empty unless one is named) and the chain depth (0 unless written).
		{Key: "carried_parent", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: carriedParentAttachmentTokens},
		{Key: "carried_parent_state", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: carriedParentStateTokens},
		{Key: "carried_parent_result_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "carried_parent_depth", Type: FieldInt, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
	},
}

// RequirementOutcomeTransition (CHAOS-5737) is the Info line for ONE published
// requirement whose assembled outcome differs from the derivation's prediction.
//
// EVERY SURFACE THAT SERVES A DOCUMENT EMITS IT, through one construction
// (contextfabric.RequirementOutcomeTransitionLogArgs): the engine's own serving
// exits via RecordRequirementOutcomeTransition, and the stored-read route,
// which never reaches the engine and whose response the MCP
// investigation_result tool forwards. What decides the line is the document
// served, never the path it took to a reader.
//
// A request emits one line per such requirement and none when every assembled
// account matches its prediction, so the multiplicity is bounded-many with no
// pass: the line describes the served document, which exists once per request.
var RequirementOutcomeTransition = Event{
	ID:                 "contextfabric.requirement_outcome_transition",
	Msg:                "context fabric requirement outcome transition",
	Level:              LevelInfo,
	Multiplicity:       MultiplicityBoundedManyPerPass,
	Attribution:        []string{"request_id"},
	BoundedAggregation: "bounded by the number of requirements the served answer plan publishes; total on every line is the request's transition count and index is this line's 1-based position among them, in plan order.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		// Open: the requirement coordinate and its three parts, each drawn from
		// a vocabulary the contracts package owns (obligation, subject role,
		// subject kind).
		{Key: "requirement", Type: FieldString, Presence: PresenceRequired, Pattern: contextfabric.RequirementCoordinatePattern(), PatternExample: contextfabric.RequirementCoordinateExample()},
		{Key: "obligation", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.AnswerObligationLogVocabulary()},
		{Key: "role", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.SubjectRoleLogVocabulary()},
		{Key: "subject_kind", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.SubjectKindLogVocabulary()},
		{Key: "predicted", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.RequirementOutcomeTransitionLineVocabulary("predicted")},
		{Key: "predicted_reason", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.RequirementOutcomeTransitionLineVocabulary("predicted_reason")},
		{Key: "assembled_outcome", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.RequirementOutcomeTransitionLineVocabulary("assembled_outcome")},
		{Key: "cause", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.RequirementOutcomeTransitionLineVocabulary("cause")},
		// Open: the assembled row's own wire causes, each from the contracts
		// vocabulary that owns it and validated there, or `none`.
		{Key: "cause_coverage", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.RequirementOutcomeTransitionCauseLogVocabulary("cause_coverage")},
		{Key: "cause_overrun", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.RequirementOutcomeTransitionCauseLogVocabulary("cause_overrun")},
		{Key: "cause_narrowing", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.RequirementOutcomeTransitionCauseLogVocabulary("cause_narrowing")},
		{Key: "served", Type: FieldInt, Presence: PresenceRequired},
		{Key: "declared", Type: FieldInt, Presence: PresenceRequired},
		{Key: "served_fact_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "member_set_resolved", Type: FieldBool, Presence: PresenceRequired},
		{Key: "index", Type: FieldInt, Presence: PresenceRequired},
		{Key: "total", Type: FieldInt, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
	},
}

// CompletenessAuthority (CHAOS-5743) is the Info line the outcome-derivation
// completeness authority emits for every investigation that reaches
// assembly with a plan.
//
// EVERY SURFACE THAT SERVES A DOCUMENT EMITS IT, through one construction
// (contextfabric.CompletenessAuthorityLogArgs): the engine's own serving
// exit (SlogEngineTelemetry.RecordCompletenessAuthority, called from
// finalizeServed, the one point every serving path -- fresh, reused, or a
// veto/refusal/clarification exit -- is downstream of) and the stored-read
// route, which never reaches the engine and whose response the MCP
// investigation_result tool forwards.
//
// `model_status`/`disposition` are on every line regardless of disposition;
// `server_state`/`derived` carry a real value only for the `answer`
// disposition, empty/false otherwise, so a reader can tell "not an answer"
// apart from "an answer with no semantic state". `disagreed`/`would_flip`
// and `direction` are populated unconditionally by the measurement,
// independent of either gated flip's setting -- see
// contextfabric.CompletenessAuthorityObservation's own doc comment.
//
// The `deciding_*` fields and `outcome_rows_total`/`outcome_rows_<token>`
// (CHAOS-5744) close the completeness-authority line's own observability
// gap: which requirement/stage/outcome/cause decided ServerState, and how
// many rows of each outcome the derivation read to decide it -- both empty/
// zero on a line with no outcome-derived basis or a decision the
// read-evaluation pass alone made (contextfabric.decidingRequirementOutcomeRow's
// own doc comment). `claimed_facts_<kind>` is the served half of
// reader-level completeness: how many claimed facts of each closed FactKind
// reached the document, joinable against the existing "context fabric fact
// read" line's per-kind read counts by request_id and kind.
var CompletenessAuthority = Event{
	ID:                 "contextfabric.completeness_authority",
	Msg:                "context fabric completeness authority",
	Level:              LevelInfo,
	Multiplicity:       MultiplicityExactlyOnePerRequest,
	Attribution:        []string{"request_id"},
	BoundedAggregation: "exactly one line per investigation that reaches finalizeServed or the stored-read route, from the shared measurement site; a request that reaches neither emits none.",
	Fields: append([]Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "model_status", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.CompletenessAuthorityLineVocabulary("model_status")},
		{Key: "disposition", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.CompletenessAuthorityLineVocabulary("disposition")},
		{Key: "basis", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.CompletenessAuthorityLineVocabulary("basis")},
		{Key: "server_state", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.CompletenessAuthorityLineVocabulary("server_state")},
		{Key: "derived", Type: FieldBool, Presence: PresenceRequired},
		{Key: "disagreed", Type: FieldBool, Presence: PresenceRequired},
		{Key: "would_flip", Type: FieldBool, Presence: PresenceRequired},
		{Key: "direction", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.CompletenessAuthorityLineVocabulary("direction")},
		// Open: the derivation series identifier, expected to gain new
		// values as the series is amended.
		{Key: "version", Type: FieldString, Presence: PresenceRequired},
		{Key: "deciding_requirement", Type: FieldString, Presence: PresenceRequired},
		{Key: "deciding_stage", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.CompletenessAuthorityLineVocabulary("deciding_stage")},
		{Key: "deciding_outcome", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.CompletenessAuthorityLineVocabulary("deciding_outcome")},
		{Key: "deciding_cause_overrun", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.CompletenessAuthorityLineVocabulary("deciding_cause_overrun")},
		{Key: "deciding_cause_coverage", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.CompletenessAuthorityLineVocabulary("deciding_cause_coverage")},
		{Key: "deciding_cause_narrowing", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.CompletenessAuthorityLineVocabulary("deciding_cause_narrowing")},
		{Key: "deciding_read_evaluation_gap", Type: FieldBool, Presence: PresenceRequired},
		{Key: "status_correction_disclosed", Type: FieldBool, Presence: PresenceRequired},
		// CHAOS-12286: the served document kept a stored head's legacy status
		// sentence because nothing could state the head in its place.
		{Key: "lead_prose_served_as_stored", Type: FieldBool, Presence: PresenceRequired},
		// CHAOS-12289: the served document still carries the legacy
		// truncated-read words after the restatement.
		{Key: "legacy_source_state_words_served", Type: FieldBool, Presence: PresenceRequired},
		{Key: "outcome_rows_total", Type: FieldInt, Presence: PresenceRequired},
	},
		append(completenessAuthorityOutcomeRowFields(),
			append(completenessAuthorityClaimedFactFields(),
				Field{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
			)...,
		)...,
	),
}

// completenessAuthorityOutcomeRowFields declares one int field per member of
// contextfabric.CompletenessAuthorityOutcomeTokens(), in that function's own
// order, matching contextfabric.CompletenessAuthorityLogArgs's own loop --
// the same derive-from-the-vocabulary discipline this package already
// applies elsewhere so a new outcome token cannot reach the line without a
// spec field to declare it.
func completenessAuthorityOutcomeRowFields() []Field {
	tokens := contextfabric.CompletenessAuthorityOutcomeTokens()
	fields := make([]Field, 0, len(tokens))
	for _, token := range tokens {
		fields = append(fields, Field{Key: "outcome_rows_" + token, Type: FieldInt, Presence: PresenceRequired})
	}
	return fields
}

// completenessAuthorityClaimedFactFields declares one int field per member
// of contextfabric.CompletenessAuthorityClaimedFactKinds(), matching
// CompletenessAuthorityLogArgs's own loop.
func completenessAuthorityClaimedFactFields() []Field {
	kinds := contextfabric.CompletenessAuthorityClaimedFactKinds()
	fields := make([]Field, 0, len(kinds))
	for _, kind := range kinds {
		fields = append(fields, Field{Key: "claimed_facts_" + kind, Type: FieldInt, Presence: PresenceRequired})
	}
	return fields
}

// SynthesisRetrySelection is the Info line emitted when the first synthesis
// measurement selects a bounded cohort for one retry. It is emitted before
// the retry executes, so the three retry outcome fields are explicit false
// values on this line; the later plan-narrowing line reports whether that
// retry ran, fitted, or failed. The rest of the fields intentionally reuse
// PlanNarrowingEvent's measurement vocabulary so the selected cohort can be
// compared with the measured result without a second, drifting field set.
var SynthesisRetrySelection = Event{
	ID:                       "contextfabric.synthesis_retry_selection",
	Msg:                      "context fabric synthesis retry selected",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrOnePerRequest,
	RequiredOnlyConstruction: true,
	Attribution:              []string{"request_id"},
	BoundedAggregation:       "at most one line per request, emitted when the first synthesis measurement selects a bounded retry cohort and before the retry executes; requests that fit or decline a retry emit none.",
	Fields:                   planNarrowingFields(),
}

// SynthesisZeroClaimRedraw* are the closed values of synthesis_input's
// zero_claim_redraw field: what the rule "a validated draft that claims no fact
// although the input's facts carry evidence references is drawn once more"
// decided for one synthesize call.
const (
	// SynthesisZeroClaimRedrawNotEvaluated: no draw validated, so the rule had
	// no draft to judge.
	SynthesisZeroClaimRedrawNotEvaluated = "not_evaluated"
	// SynthesisZeroClaimRedrawNotNeeded: the first validated draft claimed a
	// fact, or the input carried no fact evidence references to claim from.
	SynthesisZeroClaimRedrawNotNeeded = "not_needed"
	// SynthesisZeroClaimRedrawRecovered: the extra draw validated and claimed
	// a fact.
	SynthesisZeroClaimRedrawRecovered = "redrawn_recovered"
	// SynthesisZeroClaimRedrawStillZero: the extra draw validated and still
	// claimed no fact; that draft is the one served.
	SynthesisZeroClaimRedrawStillZero = "redrawn_still_zero"
	// SynthesisZeroClaimRedrawFailed: the extra draw was rejected or failed in
	// transport; the first valid zero-claim draft is the one served.
	SynthesisZeroClaimRedrawFailed = "redraw_failed"
	// SynthesisZeroClaimRedrawDeclinedDeadline: the caller's remaining
	// deadline could not cover the extra draw.
	SynthesisZeroClaimRedrawDeclinedDeadline = "declined_deadline"
	// SynthesisZeroClaimRedrawDeclinedCeiling: the call had already used every
	// draw the re-synthesis ceiling allows.
	SynthesisZeroClaimRedrawDeclinedCeiling = "declined_ceiling"
	// SynthesisZeroClaimRedrawDeclinedSingleDraw: the runtime is configured to
	// draw once per call (the fallback leg), so no extra draw is taken.
	SynthesisZeroClaimRedrawDeclinedSingleDraw = "declined_single_draw"
)

var synthesisZeroClaimRedrawVocabulary = []string{
	SynthesisZeroClaimRedrawNotEvaluated, SynthesisZeroClaimRedrawNotNeeded,
	SynthesisZeroClaimRedrawRecovered, SynthesisZeroClaimRedrawStillZero,
	SynthesisZeroClaimRedrawFailed, SynthesisZeroClaimRedrawDeclinedDeadline,
	SynthesisZeroClaimRedrawDeclinedCeiling, SynthesisZeroClaimRedrawDeclinedSingleDraw,
}

// SynthesisInput is the Info line one synthesize model call emits once its
// prompt input is encoded: the shape of what the synthesizer was handed
// (a digest of the encoded input plus counts of what it carries) beside the
// shape of what it returned per draw, so a zero-claim answer can be
// attributed to its input, or cleared of it, from the trace alone. Counts and
// digests only -- no question text, no fact values. The scope is one line per
// (request, encoded input, model): the fallback leg encodes the same input
// under its own model id, so the two never share a scope.
var SynthesisInput = Event{
	RequiredOnlyConstruction: true,
	ID:                       "contextfabric.synthesis_input",
	Msg:                      "context fabric synthesis input",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrOnePerRequest,
	Attribution:              []string{"request_id", "input_digest", "model_id"},
	BoundedAggregation:       "at most one line per synthesize call, emitted when the call has encoded its model input; a call rejected before encoding emits none. Per-draw lists are bounded by the re-synthesis ceiling.",
	Fields: []Field{
		{Key: "org_id_hash", Type: FieldString, Presence: PresenceRequired},
		{Key: "model_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "model_version", Type: FieldString, Presence: PresenceRequired},
		{Key: "prompt_version", Type: FieldString, Presence: PresenceRequired},
		{Key: "input_digest", Type: FieldString, Presence: PresenceRequired},
		{Key: "input_bytes", Type: FieldInt, Presence: PresenceRequired},
		{Key: "facts", Type: FieldInt, Presence: PresenceRequired},
		{Key: "fact_evidence_refs", Type: FieldInt, Presence: PresenceRequired},
		{Key: "fact_evidence_refs_distinct", Type: FieldInt, Presence: PresenceRequired},
		{Key: "paths", Type: FieldInt, Presence: PresenceRequired},
		{Key: "driver_candidates", Type: FieldInt, Presence: PresenceRequired},
		{Key: "cohort_members", Type: FieldInt, Presence: PresenceRequired},
		{Key: "label_canonicalization", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"unchanged", "collapsed", "residual", "unmeasured"}},
		{Key: "label_keys_collapsed", Type: FieldInt, Presence: PresenceRequired},
		{Key: "label_keys_residual", Type: FieldInt, Presence: PresenceRequired},
		{Key: "outcome", Type: FieldString, Presence: PresenceRequired},
		{Key: "draws_total", Type: FieldInt, Presence: PresenceRequired},
		{Key: "draw_outcomes", Type: FieldString, Presence: PresenceRequired},
		{Key: "draw_claims", Type: FieldString, Presence: PresenceRequired},
		{Key: "draw_output_digests", Type: FieldString, Presence: PresenceRequired},
		{Key: "draw_rejected_reasons", Type: FieldString, Presence: PresenceRequired},
		{Key: "claims", Type: FieldInt, Presence: PresenceRequired},
		{Key: "drivers", Type: FieldInt, Presence: PresenceRequired},
		{Key: "evidence_refs", Type: FieldInt, Presence: PresenceRequired},
		{Key: "zero_claim_redraw", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: synthesisZeroClaimRedrawVocabulary},
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "input_token_estimate", Type: FieldInt, Presence: PresenceConditional, Applicability: "written when the synthesis input token cap is on"},
		{Key: "input_token_cap", Type: FieldInt, Presence: PresenceConditional, Applicability: "written when the synthesis input token cap is on"},
	},
}

// WorkItemMembershipS1 is the Info line emitted after the dormant PR2 reader
// completes its one-statement S1 census. Counts are explicit even when zero;
// an unmeasured result is identified by state/reason and never represented by
// a fabricated zero population. The request id is conditional because the
// existing request-id middleware is the producer's source for that field.
var WorkItemMembershipS1 = Event{
	ID:                       "contextfabric.work_item_membership_s1",
	RequiredOnlyConstruction: true,
	Msg:                      "context fabric work item membership s1",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityExactlyOnePerRequest,
	Attribution:              []string{"org_id"},
	BoundedAggregation:       "exactly one Info line per BeginWorkItemMembership S1 call; the call emits one line after the atomic statement completes or fails, with fixed census and response caps carried on the line.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "state", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"exact", "floor", "unmeasured"}},
		{Key: "reason", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"", "s1_error", "read_limit_exceeded", "cancelled", "excluded_provider", "zero_authorized_overflow", "identity_omitted"}},
		{Key: "population_measured", Type: FieldBool, Presence: PresenceRequired},
		{Key: "population_complete", Type: FieldBool, Presence: PresenceRequired},
		{Key: "capped_population", Type: FieldInt, Presence: PresenceRequired},
		{Key: "authorized_population", Type: FieldInt, Presence: PresenceRequired},
		{Key: "denied_population", Type: FieldInt, Presence: PresenceRequired},
		{Key: "grant_organization_wide", Type: FieldBool, Presence: PresenceRequired},
		{Key: "grant_exact_selectors", Type: FieldInt, Presence: PresenceRequired},
		{Key: "grant_owner_selectors", Type: FieldInt, Presence: PresenceRequired},
		{Key: "grant_requested_selectors", Type: FieldBool, Presence: PresenceRequired},
		{Key: "organization_grant_population", Type: FieldInt, Presence: PresenceRequired},
		{Key: "direct_repo_population", Type: FieldInt, Presence: PresenceRequired},
		{Key: "project_ownership_population", Type: FieldInt, Presence: PresenceRequired},
		{Key: "pr_link_population", Type: FieldInt, Presence: PresenceRequired},
		{Key: "repo_less_population", Type: FieldInt, Presence: PresenceRequired},
		{Key: "repo_less_denied_population", Type: FieldInt, Presence: PresenceRequired},
		{Key: "denied_project_less_population", Type: FieldInt, Presence: PresenceRequired},
		{Key: "excluded_explicit_text_link_population", Type: FieldInt, Presence: PresenceRequired},
		{Key: "excluded_heuristic_link_population", Type: FieldInt, Presence: PresenceRequired},
		{Key: "served_members", Type: FieldInt, Presence: PresenceRequired},
		{Key: "census_limit", Type: FieldInt, Presence: PresenceRequired},
		{Key: "future_boundary_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "transition_assertion_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "max_execution_time_seconds", Type: FieldInt, Presence: PresenceRequired},
		{Key: "max_rows_to_read", Type: FieldInt, Presence: PresenceRequired},
		{Key: "max_memory_usage", Type: FieldInt, Presence: PresenceRequired},
		{Key: "max_result_rows", Type: FieldInt, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the request context carries a request ID"},
	},
}

// WorkItemMembershipGate is the Info line emitted when the bounded per-process
// gate refuses or cancels admission. A successful admission has no line; the
// absence is not a zero measurement because gate occupancy is present on every
// refusal/cancellation line.
var WorkItemMembershipGate = Event{
	ID:                       "contextfabric.work_item_membership_gate",
	RequiredOnlyConstruction: true,
	Msg:                      "context fabric work item membership gate",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrOnePerRequest,
	Attribution:              []string{"org_id"},
	BoundedAggregation:       "at most one Info line per BeginWorkItemMembership admission attempt; the line exists only for refusal or cancellation and carries the bounded in-flight and queue occupancy.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "outcome", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"refused", "context_canceled", "deadline_too_short", "owner_closed", "owner_lease_conflict"}},
		{Key: "in_flight", Type: FieldInt, Presence: PresenceRequired},
		{Key: "queued", Type: FieldInt, Presence: PresenceRequired},
		{Key: "max_in_flight", Type: FieldInt, Presence: PresenceRequired},
		{Key: "queue_capacity", Type: FieldInt, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the request context carries a request ID"},
	},
}

// TerminalSaveSkipped records a terminal answer served without a stored copy
// because the strict work-item tuple validator refused its reading.
var TerminalSaveSkipped = Event{
	ID:                       "contextfabric.terminal_save_skipped",
	RequiredOnlyConstruction: true,
	Msg:                      "context fabric terminal save skipped",
	Level:                    LevelError,
	Multiplicity:             MultiplicityZeroOrOnePerRequest,
	Attribution:              []string{"org_id"},
	BoundedAggregation:       "at most one line per terminal exit, from the engine's terminal save helper; closed tokens and the result id only",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "result_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "site", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.TerminalSaveSiteVocabulary()},
		{Key: "outcome", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.TerminalSaveOutcomeVocabulary()},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the request context carries a request ID"},
	},
}

// WorkItemReuse is the one tuple decision after stored clarification handling.
var WorkItemReuse = Event{
	ID:                       "contextfabric.work_item_reuse",
	RequiredOnlyConstruction: true,
	Msg:                      "context fabric work item reuse",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrOnePerRequest,
	Attribution:              []string{"org_id"},
	BoundedAggregation:       "at most one tuple candidate per request; one decision records the first declined guard or the hit, and the current requested team scope",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "decision", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"reading_unavailable", "member_filter_not_reusable", "payload_rejected", "census_unavailable", "digest_changed", "anchor_unavailable", "membership_unavailable", "membership_changed", "project_narrowing_unverified", "coverage_invalid", "hit"}},
		{Key: "reject_reason", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.SemanticStatePersistenceLineVocabulary("reject_reason")},
		{Key: "semantic_read", Type: FieldString, Presence: PresenceRequired},
		{Key: "census_read", Type: FieldString, Presence: PresenceRequired},
		{Key: "requested_team_ids", Type: FieldStringSlice, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the request context carries a request ID"},
	},
}

// The stored-result authorization vocabularies, each derived from the one
// array its producer declares.
var (
	storedResultSurfaceArr        = contextfabric.StoredResultSurfaceVocabulary()
	storedResultDecisionArr       = contextfabric.StoredResultDecisionVocabulary()
	storedResultReasonArr         = contextfabric.StoredResultAuthorizationReasonVocabulary()
	factRootRefusedReasonArr      = contextfabric.FactRootRefusedReasonVocabulary()
	storedResultPrincipalScopeArr = contextfabric.StoredResultPrincipalScopeVocabulary()
	storedResultSubjectKindArr    = contractsv1.ContextFabricSubjectKindVocabulary()
	// grantClassArr (CHAOS-12300) is the grant class every authorization
	// decision line carries beside its decision class: project_only is a
	// restricted subtype in the decision vocabularies (principal_class,
	// principal_scope), so only this field tells it apart.
	grantClassArr       = auth.GrantClassVocabulary()
	grantDigestClassArr = contextfabric.GrantDigestClassVocabulary()
)

// StoredResultAuthorization records the live authorization decision taken on
// every read of a stored result: what the caller's grant is, what the result
// names, and what each class of subject came out as. One line per decision, on
// the result-by-id route and on every engine read of a prior result.
var StoredResultAuthorization = Event{
	ID: "contextfabric.stored_result_authorization", Msg: "context fabric stored result authorization", Level: LevelInfo,
	RequiredOnlyConstruction: true,
	Multiplicity:             MultiplicityZeroOrOnePerRequest, Attribution: []string{"org_id", "surface"},
	BoundedAggregation: "one decision per stored result read (engine reads are memoised per request per result); counts and kinds only, never ids or labels",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "surface", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: arrayTokens(storedResultSurfaceArr[:])},
		{Key: "principal_scope", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: arrayTokens(storedResultPrincipalScopeArr[:])},
		{Key: "repository_scope_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "grant_class", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: arrayTokens(grantClassArr[:])},
		{Key: "project_scope_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "grant_digest_class", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: arrayTokens(grantDigestClassArr[:])},
		{Key: "decision", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: arrayTokens(storedResultDecisionArr[:])},
		{Key: "reason", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: arrayTokens(storedResultReasonArr[:])},
		{Key: "subject_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "graph_subject_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "unkinded_subject_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "admitted_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "denied_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "absent_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "organization_subject_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "organization_mismatch_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "group_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "group_unproven_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "refused_kinds", Type: FieldStringSlice, Presence: PresenceRequired, ClosedVocabulary: arrayTokens(storedResultSubjectKindArr[:])},
		{Key: "stored_grant_digest_class", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the decision read a stored result's grant digest (every read of a stored result; not the fact-root recheck)", ClosedVocabulary: arrayTokens(grantDigestClassArr[:])},
		{Key: "grant_digest_equal", Type: FieldBool, Presence: PresenceConditional, Applicability: "written with stored_grant_digest_class: whether the reader's grant digest equals the stored result's"},
		{Key: "error_class", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the decision is unavailable because a graph read failed", ClosedVocabulary: []string{"deadline_exceeded", "canceled", "dependency_unavailable", "graph_error"}},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the request context carries a request ID"},
	},
}

// The direct-read subject gate vocabularies (CHAOS-7071), each derived from
// the one array its producer declares.
var (
	directReadPrincipalClassArr = gatevocab.PrincipalClassVocabulary()
	directReadDecisionArr       = gatevocab.DecisionVocabulary()
	directReadReasonArr         = gatevocab.ReasonVocabulary()
	directReadErrorClassArr     = gatevocab.ErrorClassVocabulary()
)

// DirectReadAuthorization records the live subject-gate decision every
// direct data tool takes before it reads (CHAOS-7036 E.2): the caller's
// grant class, how many subjects it named, and what each class of refusal
// came to. denied and absent are one public answer; this line keeps them
// apart so a refusal is diagnosable from the run's own trace.
var DirectReadAuthorization = Event{
	ID: "contextfabric.direct_read_authorization", Msg: gatevocab.AuthorizationLogMessage, Level: LevelInfo,
	RequiredOnlyConstruction: true,
	Multiplicity:             MultiplicityZeroOrOnePerRequest, Attribution: []string{"org_id"},
	BoundedAggregation: "one decision per direct read request; counts and kinds only, never ids, labels or repository names",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "principal_class", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: arrayTokens(directReadPrincipalClassArr[:])},
		{Key: "repository_scope_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "grant_class", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: arrayTokens(grantClassArr[:])},
		{Key: "project_scope_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "decision", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: arrayTokens(directReadDecisionArr[:])},
		{Key: "reason", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: arrayTokens(directReadReasonArr[:])},
		{Key: "subject_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "admitted_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "denied_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "absent_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "ownership_unproven_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "organization_mismatch_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "invalid_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "inactive_team_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "inactive_lookup_failures", Type: FieldInt, Presence: PresenceRequired},
		{Key: "removed_team_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "removed_lookup_failures", Type: FieldInt, Presence: PresenceRequired},
		{Key: "refused_kinds", Type: FieldStringSlice, Presence: PresenceRequired, ClosedVocabulary: arrayTokens(storedResultSubjectKindArr[:])},
		{Key: "error_class", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the decision is unavailable because a graph read failed", ClosedVocabulary: directReadErrorClassArr[:]},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the request context carries a request ID"},
	},
}

// The run_operation vocabularies (CHAOS-7072). directread imports graphrank,
// which imports this package, so the values are literal here;
// directread's TestOperationReadEventVocabulariesMatchProducer holds each
// list equal to the producer's own vocabulary function.
var (
	operationReadCallerClasses = []string{"unrestricted", "restricted"}
	operationReadScopeClasses  = []string{"org_wide", "client_scope", "forced_grant", "not_reached"}
	operationReadDecisions     = []string{"served", "refused", "operation_unavailable", "upstream_error", "upstream_timeout", "authorization_unavailable"}
	operationReadCompleteness  = []string{"declared_complete", "declared_partial", "unknown"}
	operationReadResults       = []string{"data", "empty_unverified", "empty_declared"}
	operationReadRefusalCodes  = []string{
		"unknown_operation", "variable_not_allowed", "variable_out_of_range", "person_scope_not_served",
		"basis_dependent_shape", "no_granted_scope", "operation_not_served_for_caller", "response_budget",
		"invalid_request", "scope_required", "row_outside_grant", "policy_stale", "denied_or_not_found", "team_inactive",
	}
	operationReadErrorClasses = []string{"graphql_errors", "decode", "http_status", "transport", "canceled", "timeout", "not_found", "concurrency_wait", "carrier_refused"}
	operationReadGraphQLCodes = []string{"graphql_validation_failed", "graphql_parse_failed", "mcp_refused", "mcp_read_budget_exceeded", "other"}
)

// OperationRead records one run_operation call (CHAOS-7036 design J.3): the
// operation, the caller and scope class, the terminal decision, and the
// edge counts that must stay zero (rows_foreign, paths_removed). The
// operation is a catalogue name or "unknown"; a client-supplied name is
// never written. No subject id, row value, variable value or credential.
var OperationRead = Event{
	ID: "contextfabric.operation_read", Msg: "context fabric operation read", Level: LevelInfo,
	RequiredOnlyConstruction: true,
	Multiplicity:             MultiplicityZeroOrOnePerRequest, Attribution: []string{"org_id"},
	BoundedAggregation: "one line per run_operation request; closed vocabularies, counts and digests only",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "operation", Type: FieldString, Presence: PresenceRequired},
		{Key: "caller_class", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: operationReadCallerClasses},
		{Key: "scope_class", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: operationReadScopeClasses},
		{Key: "decision", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: operationReadDecisions},
		{Key: "forced_by_grant", Type: FieldBool, Presence: PresenceRequired},
		{Key: "variables_rejected", Type: FieldInt, Presence: PresenceRequired},
		{Key: "rows_checked", Type: FieldInt, Presence: PresenceRequired},
		{Key: "rows_foreign", Type: FieldInt, Presence: PresenceRequired},
		{Key: "paths_removed", Type: FieldInt, Presence: PresenceRequired},
		{Key: "completeness", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: operationReadCompleteness},
		{Key: "bytes", Type: FieldInt, Presence: PresenceRequired},
		{Key: "latency_ms", Type: FieldInt, Presence: PresenceRequired},
		{Key: "schema_digest", Type: FieldString, Presence: PresenceRequired},
		{Key: "document_digest", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the operation is a served catalogue operation"},
		{Key: "query_path", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the query client reports its configured ops query path (ACR_DATA_QUERY_PATH): the path only, never the URL"},
		{Key: "result", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the call is served", ClosedVocabulary: operationReadResults},
		{Key: "refusal_code", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the call is refused", ClosedVocabulary: operationReadRefusalCodes},
		{Key: "error_class", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the call ends upstream_error, upstream_timeout or operation_unavailable, or is refused invalid_request because the query service rejected the variables or document (error_class http_status)", ClosedVocabulary: operationReadErrorClasses},
		{Key: "upstream_status", Type: FieldInt, Presence: PresenceConditional, Applicability: "written when error_class is http_status: the upstream HTTP status, 100 to 599"},
		{Key: "graphql_code", Type: FieldString, Presence: PresenceConditional, Applicability: "written when error_class is http_status and the upstream body is a GraphQL error envelope with a code; the code is a closed token, never upstream message text", ClosedVocabulary: operationReadGraphQLCodes},
		{Key: "variable", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the upstream rejected a named GraphQL variable (errors[0].path variable, a GraphQL name of at most 64 characters)"},
		{Key: "error_message", Type: FieldString, Presence: PresenceConditional, Applicability: "written when error_class is graphql_errors: the first upstream GraphQL error message and path, bounded to 512 characters; untrusted upstream text"},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the request context carries a request ID"},
	},
}

// The graphql_query vocabularies (CHAOS-7075). Literal for the same import
// reason as run_operation's; directread's
// TestGraphQLQueryEventVocabulariesMatchProducer holds each list equal to
// the producer's own vocabulary function.
var (
	graphqlQueryRefusalCodes = []string{
		"variable_not_allowed", "variable_out_of_range", "person_scope_not_served",
		"basis_dependent_shape", "no_granted_scope", "operation_not_served_for_caller", "response_budget",
		"invalid_request", "scope_required", "row_outside_grant", "policy_stale", "denied_or_not_found", "team_inactive",
		"query_invalid", "operation_type_not_allowed", "root_field_not_allowed", "field_not_allowed",
		"fragment_not_allowed", "directive_not_allowed", "query_limit_exceeded", "read_budget_exceeded",
	}
	graphqlQueryErrorClasses = []string{"graphql_errors", "decode", "http_status", "transport", "canceled", "acr_deadline", "carrier_refused", "listener_refused", "not_found", "concurrency_wait"}
	graphqlQueryReadBudgets  = []string{"bytes_ceiling", "rows_ceiling", "time_ceiling", "unknown"}
	graphqlQueryOperations   = []string{
		"acrRepositoryScopes", "capacityCompletionDistribution", "capacityForecast", "capacityForecasts", "catalogValues", "cognitiveLoad",
		"complexityTimeseries", "compoundingRisk", "hotspots", "investmentBreakdown", "investmentBreakdownRepository", "investmentBreakdownTeam", "investmentFull",
		"securityOverview", "teamWorkItemBreakdown", "throughputForecast", "workGraphArtifacts", "workGraphEdges",
		"workGraphFlow",
	}
)

// GraphQLQuery records one graphql_query call (CHAOS-7036 design D.8, J.3;
// CHAOS-7075): the caller and scope class, the terminal decision, the root
// fields (ops SDL Query field names, else "unknown"), the served operation
// policies they mapped to, the query shape (root, alias, depth, field and
// complexity counts), and the edge counts that must stay zero. Never the
// query text, a variable value, a subject id, a row value or a credential;
// query_digest is the sha256 of the text acr rebuilt and sent.
var GraphQLQuery = Event{
	ID: "contextfabric.graphql_query", Msg: "context fabric graphql query", Level: LevelInfo,
	RequiredOnlyConstruction: true,
	Multiplicity:             MultiplicityZeroOrOnePerRequest, Attribution: []string{"org_id"},
	BoundedAggregation: "one line per graphql_query request; closed vocabularies, SDL field names, counts, digests, the upstream HTTP status and, on an upstream rejection, one GraphQL variable name (a GraphQL name of at most 64 characters, from the request document)",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "caller_class", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: operationReadCallerClasses},
		{Key: "scope_class", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: operationReadScopeClasses},
		{Key: "decision", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: operationReadDecisions},
		{Key: "root_fields", Type: FieldStringSlice, Presence: PresenceRequired},
		{Key: "operations", Type: FieldStringSlice, Presence: PresenceRequired, ClosedVocabulary: graphqlQueryOperations},
		{Key: "root_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "alias_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "depth", Type: FieldInt, Presence: PresenceRequired},
		{Key: "field_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "complexity", Type: FieldInt, Presence: PresenceRequired},
		{Key: "forced_by_grant", Type: FieldBool, Presence: PresenceRequired},
		{Key: "rows_checked", Type: FieldInt, Presence: PresenceRequired},
		{Key: "rows_foreign", Type: FieldInt, Presence: PresenceRequired},
		{Key: "paths_removed", Type: FieldInt, Presence: PresenceRequired},
		{Key: "completeness", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: operationReadCompleteness},
		{Key: "bytes", Type: FieldInt, Presence: PresenceRequired},
		{Key: "latency_ms", Type: FieldInt, Presence: PresenceRequired},
		{Key: "schema_digest", Type: FieldString, Presence: PresenceRequired},
		{Key: "query_digest", Type: FieldString, Presence: PresenceConditional, Applicability: "written when acr rebuilt a query (every root passed the policy)"},
		{Key: "result", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the call is served", ClosedVocabulary: operationReadResults},
		{Key: "refusal_code", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the call is refused", ClosedVocabulary: graphqlQueryRefusalCodes},
		{Key: "error_class", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the call ends upstream_error, upstream_timeout or operation_unavailable, or is refused invalid_request because the listener rejected the variables or document (error_class http_status); acr_deadline = acr's own deadline cut the call before the listener answered", ClosedVocabulary: graphqlQueryErrorClasses},
		{Key: "upstream_status", Type: FieldInt, Presence: PresenceConditional, Applicability: "written when error_class is http_status: the upstream HTTP status, 100 to 599"},
		{Key: "graphql_code", Type: FieldString, Presence: PresenceConditional, Applicability: "written when error_class is http_status and the upstream body is a GraphQL error envelope with a code; the code is a closed token, never upstream message text", ClosedVocabulary: operationReadGraphQLCodes},
		{Key: "variable", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the upstream rejected a named GraphQL variable (errors[0].path variable, a GraphQL name of at most 64 characters)"},
		{Key: "error_message", Type: FieldString, Presence: PresenceConditional, Applicability: "written when error_class is graphql_errors: the first upstream GraphQL error message and path, bounded to 512 characters; untrusted upstream text"},
		{Key: "read_budget", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the listener refused the query on its read budget (refusal_code read_budget_exceeded)", ClosedVocabulary: graphqlQueryReadBudgets},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the request context carries a request ID"},
	},
}

// The find_subjects vocabularies of the direct read line (CHAOS-7072).
// directread imports graphrank, which imports this package, so the values
// are literal here; directread's TestDirectReadEventVocabulariesMatchProducer
// holds each list equal to the producer's own vocabulary.
var (
	directReadTools       = []string{"find_subjects"}
	directReadModes       = []string{"list", "name", "owned_by", "handle"}
	directReadStatuses    = []string{"complete", "partial", "empty", "ambiguous", "invalid_request", "unavailable"}
	directReadErrorClass  = []string{"invalid_request", "scope_required", "deadline_exceeded", "canceled", "dependency_unavailable", "graph_error"}
	directReadSubjectKind = contractsv1.ContextFabricSubjectKindVocabulary()
)

// DirectRead records one direct read call (CHAOS-7036 design J.3). In slice
// S1a the only producer is find_subjects: the mode, the requested kinds, the
// kinds of the admitted subjects returned, how many were returned, the
// terminal status and the latency. Never an id, a label or the query text.
var DirectRead = Event{
	ID: "contextfabric.direct_read", Msg: "context fabric direct read", Level: LevelInfo,
	RequiredOnlyConstruction: true,
	Multiplicity:             MultiplicityZeroOrOnePerRequest, Attribution: []string{"org_id"},
	BoundedAggregation: "one line per direct read request; closed vocabularies and counts only, never ids, labels or query text",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "tool", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: directReadTools},
		{Key: "mode", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: directReadModes},
		{Key: "kinds", Type: FieldStringSlice, Presence: PresenceRequired, ClosedVocabulary: arrayTokens(directReadSubjectKind[:])},
		{Key: "subject_kinds", Type: FieldStringSlice, Presence: PresenceRequired, ClosedVocabulary: arrayTokens(directReadSubjectKind[:])},
		{Key: "count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "status", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: directReadStatuses},
		{Key: "latency_ms", Type: FieldInt, Presence: PresenceRequired},
		{Key: "error_class", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the call ends invalid_request or unavailable", ClosedVocabulary: directReadErrorClass},
		{Key: "anchor", Type: FieldString, Presence: PresenceConditional, Applicability: "written when a handle-mode anchor was given and a gate decision is available (absent when the gate is unavailable) (CHAOS-7158): the true gate decision, server side only", ClosedVocabulary: []string{"admitted", "refused"}},
		{Key: "reference_row", Type: FieldString, Presence: PresenceConditional, Applicability: "written when a handle-mode handle is a GitHub owner/repo#N reference, unanchored, of a caller who is not repository-restricted (CHAOS-12642): what the stored rows decided; unread keeps the work item reading", ClosedVocabulary: []string{"pull_request_row", "work_item_reading", "unread"}},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the request context carries a request ID"},
	},
}

// The read_relationships vocabularies (CHAOS-7074), from gatevocab.
var (
	directRelationshipsStatusArr   = gatevocab.RelationshipsStatusVocabulary()
	directRelationshipsWithheldArr = gatevocab.EdgeWithheldReasonVocabulary()
	directRelationshipsCursorArr   = gatevocab.CursorOutcomeVocabulary()
	directRelationshipsFailureArr  = gatevocab.RelationshipsFailureClassVocabulary()
)

// DirectRelationshipsRead records one read_relationships page (CHAOS-7036
// C.6, E.4, J.3): what the walk examined, what it served, and how many edges
// each clause of the edge gate withheld. It also carries what the page did
// with its cursor (design J.3's cursor outcomes), so a request writes one
// line. Counts and closed vocabularies only: never a subject id, label or
// relationship id.
var DirectRelationshipsRead = Event{
	ID: "contextfabric.direct_relationships_read", Msg: gatevocab.RelationshipsReadLogMessage, Level: LevelInfo,
	RequiredOnlyConstruction: true,
	Multiplicity:             MultiplicityExactlyOnePerRequest, Attribution: []string{"org_id"},
	BoundedAggregation: "one line per read_relationships request; counts and closed vocabularies only, never ids, labels or relationship ids",
	Fields: []Field{
		{Key: "tool", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"read_relationships"}},
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "principal_class", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: arrayTokens(directReadPrincipalClassArr[:])},
		{Key: "grant_class", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: arrayTokens(grantClassArr[:])},
		{Key: "project_scope_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "status", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: arrayTokens(directRelationshipsStatusArr[:])},
		{Key: "subject_kind", Type: FieldString, Presence: PresenceRequired, Applicability: "empty when the request was refused before its subject was read"},
		{Key: "depth", Type: FieldInt, Presence: PresenceRequired},
		{Key: "hop", Type: FieldInt, Presence: PresenceRequired},
		{Key: "type_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "direction", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"", "out", "in", "both"}},
		{Key: "window_mode", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"", "current", "as_of"}},
		{Key: "edges_examined", Type: FieldInt, Presence: PresenceRequired},
		{Key: "edges_returned", Type: FieldInt, Presence: PresenceRequired},
		{Key: "edges_not_visible", Type: FieldInt, Presence: PresenceRequired},
		{Key: "edges_withheld_reasons", Type: FieldStringSlice, Presence: PresenceRequired, ClosedVocabulary: arrayTokens(directRelationshipsWithheldArr[:])},
		{Key: "edges_withheld_attributes", Type: FieldInt, Presence: PresenceRequired},
		{Key: "edges_withheld_source", Type: FieldInt, Presence: PresenceRequired},
		{Key: "edges_withheld_target", Type: FieldInt, Presence: PresenceRequired},
		{Key: "edges_withheld_attribution_relation", Type: FieldInt, Presence: PresenceRequired},
		{Key: "edges_withheld_project_list", Type: FieldInt, Presence: PresenceRequired},
		{Key: "evidence_refs_withheld", Type: FieldInt, Presence: PresenceRequired},
		{Key: "end_nodes_gated", Type: FieldInt, Presence: PresenceRequired},
		{Key: "end_nodes_refused", Type: FieldInt, Presence: PresenceRequired},
		{Key: "link_tier_unserved", Type: FieldInt, Presence: PresenceRequired},
		{Key: "edges_dropped_inactive", Type: FieldInt, Presence: PresenceRequired},
		{Key: "latency_ms", Type: FieldInt, Presence: PresenceRequired},
		{Key: "truncated_by", Type: FieldString, Presence: PresenceConditional, Applicability: "written when a bound cut a depth-2 walk", ClosedVocabulary: []string{"frontier_cap", "frontier_scan_cap"}},
		{Key: "cursor_in", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the request carried a cursor", ClosedVocabulary: arrayTokens(directRelationshipsCursorArr[:])},
		{Key: "cursor_out", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the page returned a next cursor", ClosedVocabulary: []string{"issued"}},
		{Key: "failure_class", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the read was unavailable, its gate proof was refused or a served value fell outside its pinned set", ClosedVocabulary: arrayTokens(directRelationshipsFailureArr[:])},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the request context carries a request ID"},
	},
}

// The evidence-expansion vocabularies, each derived from the one array its
// producer declares.
var (
	evidenceExpansionReasonArr     = contextfabric.EvidenceExpansionReasonVocabulary()
	evidenceExpansionEntityTypeArr = contractsv1.ContextFabricEvidenceEntityTypeVocabulary()
	sourceRowReasonArr             = contextfabric.SourceRowReasonVocabulary()
	sourceRowGrammarArr            = contextfabric.SourceRowGrammarVocabulary()
	sourceRowAdmissionBasisArr     = contextfabric.SourceRowAdmissionBasisVocabulary()
)

// EvidenceExpansion records every expansion of a Context Fabric evidence ref
// on the hosted evidence route: the ref's entity type, how many stored
// results the citing-result search returned, how many of them cite the ref,
// how the live stored-result authorization came out on them, how many the
// result-by-id serving rules withheld, and the one
// reason that decided the outcome. A ref that cannot be served is never a
// silent not-found: its reason names why.
//
// CHAOS-6180: the source-row resolution runs first and is recorded on the
// same line: its closed reason, the statement it planned, the id grammar, how
// many repositories the lookups returned and how many of them the caller's
// grant admits, and how many rows the reads returned. The counts tell an
// out-of-grant row (repositories > admitted) from an absent one in the trace,
// never on the wire.
// source_admission_basis names why the first repository or subject was
// admitted (repository_grant, project_ownership, pr_link, subject_gate).
var EvidenceExpansion = Event{
	ID: "contextfabric.evidence_expansion", Msg: contextfabric.EvidenceExpansionLogMessage, Level: LevelInfo,
	RequiredOnlyConstruction: true,
	Multiplicity:             MultiplicityExactlyOnePerRequest, Attribution: []string{"org_id"},
	BoundedAggregation: "one line per evidence request whose ref is in the Context Fabric namespace; counts and kinds only, never ids or labels",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "reason", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: arrayTokens(evidenceExpansionReasonArr[:])},
		{Key: "entity_type", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: append(arrayTokens(evidenceExpansionEntityTypeArr[:]), contextfabric.EvidenceExpansionUnregisteredType)},
		{Key: "candidate_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "citing_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "unreadable_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "admitted_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "denied_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "unavailable_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "withheld_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "authorization_reason", Type: FieldString, Presence: PresenceConditional, Applicability: "written when a citing result reached the stored-result authorization", ClosedVocabulary: arrayTokens(storedResultReasonArr[:])},
		{Key: "source_reason", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: arrayTokens(sourceRowReasonArr[:])},
		{Key: "source_query", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the ref's kind has a source-row statement", ClosedVocabulary: contextfabric.SourceRowQueryVocabulary()},
		{Key: "source_grammar", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the source-row resolver read the source and chose an id grammar", ClosedVocabulary: sourceRowGrammarArr[:]},
		{Key: "source_repositories", Type: FieldInt, Presence: PresenceConditional, Applicability: "written when the source-row resolver read the source"},
		{Key: "source_admitted", Type: FieldInt, Presence: PresenceConditional, Applicability: "written when the source-row resolver read the source"},
		{Key: "source_rows", Type: FieldInt, Presence: PresenceConditional, Applicability: "written when the source-row resolver read the source"},
		{Key: "source_admission_basis", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the source-row resolver admitted a repository or subject; names why the first one was admitted", ClosedVocabulary: arrayTokens(sourceRowAdmissionBasisArr[:])},
		{Key: "source_parent_key_not_unique", Type: FieldBool, Presence: PresenceConditional, Applicability: "written (true) when the source-row resolver refused a work item hierarchy ref whose qualified parent key two or more work items of the organization hold"},
		{Key: "error_class", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the search, a read, the authorization, a source-row read or the built expansion failed", ClosedVocabulary: []string{"deadline_exceeded", "canceled", "dependency_unavailable", "internal"}},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the request context carries a request ID"},
	},
}

// WorkItemStoredServing records tuple authorization and mandatory coverage
// capacity on every stored serving surface, before any success is emitted.
var WorkItemStoredServing = Event{
	ID: "contextfabric.work_item_stored_serving", Msg: "context fabric work item stored serving", Level: LevelInfo,
	RequiredOnlyConstruction: true,
	Multiplicity:             MultiplicityZeroOrOnePerRequest, Attribution: []string{"org_id"},
	BoundedAggregation: "one classified stored tuple per request (evidence expansion: the served citing tuple, else the first withheld one, else the first unservable one); coverage counts contain no stored text",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "surface", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"reuse", "result_by_id", "evidence_expansion"}},
		{Key: "basis", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"digest_matched", "digest_changed", "authorization_unverifiable", "universal_grant", "coverage_invalid", "limitations_flooded"}},
		{Key: "result_id_hash", Type: FieldString, Presence: PresenceRequired},
		{Key: "semantic_read", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"available", "absent", "malformed", "unsupported_version", "oversized"}},
		{Key: "census_read", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"available", "absent", "malformed", "unsupported_version"}},
		{Key: "coverage_details_before", Type: FieldInt, Presence: PresenceRequired},
		{Key: "coverage_reasons_before", Type: FieldInt, Presence: PresenceRequired},
		{Key: "coverage_details_after", Type: FieldInt, Presence: PresenceRequired},
		{Key: "coverage_reasons_after", Type: FieldInt, Presence: PresenceRequired},
		{Key: "coverage_bound", Type: FieldInt, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: "written when request context carries request ID"},
	},
}

// AnswerDisplay records one executed bounded projection at its caller.
var AnswerDisplay = Event{
	ID: "contextfabric.answer_display", Msg: "context fabric answer display", Level: LevelInfo,
	Multiplicity: MultiplicityZeroOrOnePerRequest, Attribution: []string{"request_id", "surface"},
	BoundedAggregation: "one line after bounded projection validation succeeds and before response delivery; canonical-only retrieval and requests rejected before a validated projection emit none; markdown_rendered distinguishes API projection from MCP rendering",
	Fields: []Field{
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "surface", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"result_by_id", "investigate_question", "investigate_with_interpretation"}},
		{Key: "canonical_members", Type: FieldInt, Presence: PresenceRequired},
		{Key: "projected_members", Type: FieldInt, Presence: PresenceRequired},
		{Key: "canonical_eligible_facts", Type: FieldInt, Presence: PresenceRequired},
		{Key: "projected_facts", Type: FieldInt, Presence: PresenceRequired},
		{Key: "facts_omitted", Type: FieldInt, Presence: PresenceRequired},
		{Key: "members_omitted", Type: FieldInt, Presence: PresenceRequired},
		{Key: "evidence_omitted", Type: FieldInt, Presence: PresenceRequired},
		{Key: "max_facts", Type: FieldInt, Presence: PresenceRequired},
		{Key: "max_members", Type: FieldInt, Presence: PresenceRequired},
		{Key: "max_evidence", Type: FieldInt, Presence: PresenceRequired},
		{Key: "floor_counts", Type: FieldInt, Presence: PresenceRequired},
		{Key: "recorded_counts", Type: FieldInt, Presence: PresenceRequired},
		{Key: "max_serialized_bytes", Type: FieldInt, Presence: PresenceRequired},
		{Key: "narrative_byte_allowance", Type: FieldInt, Presence: PresenceRequired},
		{Key: "limitations_omitted", Type: FieldInt, Presence: PresenceRequired},
		{Key: "warnings_omitted", Type: FieldInt, Presence: PresenceRequired},
		{Key: "limitations_byte_cut", Type: FieldInt, Presence: PresenceRequired},
		{Key: "warnings_byte_cut", Type: FieldInt, Presence: PresenceRequired},
		{Key: "count_basis", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"absent", "floor", "recorded", "mixed"}},
		{Key: "projection_truncated", Type: FieldBool, Presence: PresenceRequired},
		{Key: "markdown_rendered", Type: FieldBool, Presence: PresenceRequired},
		{Key: "markdown_truncated", Type: FieldBool, Presence: PresenceRequired},
	},
}

// RetainedRankingAccounting reports a serving decision made from recorded
// member qualification. Counts describe the retained set, never the lost
// original population, and RowAdded never means a new ranking executed.
var RetainedRankingAccounting = Event{
	ID:                 "contextfabric.retained_ranking_accounting",
	Msg:                contextfabric.RetainedRankingAccountingLogMessage,
	Level:              LevelInfo,
	Multiplicity:       MultiplicityBoundedManyPerPass,
	Attribution:        []string{"request_id"},
	BoundedAggregation: "one per served computed ranking requirement in the stored plan; index and total delimit the bounded request set",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "requirement", Type: FieldString, Presence: PresenceRequired},
		{Key: "subject_kind", Type: FieldString, Presence: PresenceRequired},
		{Key: "existing_row", Type: FieldBool, Presence: PresenceRequired},
		{Key: "qualification_recorded", Type: FieldBool, Presence: PresenceRequired},
		{Key: "row_added", Type: FieldBool, Presence: PresenceRequired},
		{Key: "assembled_outcome", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: append([]string{"none"}, contextfabric.RequirementOutcomeTransitionLineVocabulary("assembled_outcome")...)},
		{Key: "retained_members", Type: FieldInt, Presence: PresenceRequired},
		{Key: "qualified", Type: FieldInt, Presence: PresenceRequired},
		{Key: "provisional", Type: FieldInt, Presence: PresenceRequired},
		{Key: "insufficient_evidence", Type: FieldInt, Presence: PresenceRequired},
		{Key: "not_applicable", Type: FieldInt, Presence: PresenceRequired},
		{Key: "unrecorded_members", Type: FieldInt, Presence: PresenceRequired},
		{Key: "index", Type: FieldInt, Presence: PresenceRequired},
		{Key: "total", Type: FieldInt, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
	},
}

// WorkItemTupleAdmission is the SETTLED (enforced) work-item tuple
// admission decision, emitted at the one point the obligation strip
// itself runs -- engine.go, immediately after the last of several
// possible family-reading tighten calls decides the admission's final
// value. It is the enforced counterpart to the interpretation-time frame-
// validation line's predicted_stripped_obligations field, which is
// stamped before that later reading is known and can therefore disagree
// with this line on a turn whose family reading changes between the two.
//
// Fires only for a frame this arm is structurally concerned with
// (children_of_scope over work_item), whichever way admission settled: a
// refusal -- including one an earlier, heuristic reading of the SAME turn
// had provisionally promoted -- logs admitted=false and an empty
// stripped_obligations, never a missing line, so the mutation's absence
// is as observable as its presence.
var WorkItemTupleAdmission = Event{
	ID:                       "contextfabric.work_item_tuple_admission",
	RequiredOnlyConstruction: true,
	Msg:                      "context fabric work item tuple admission settled",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrOnePerRequest,
	Attribution:              []string{"org_id"},
	BoundedAggregation:       "at most one line per request, emitted only when the frame is children_of_scope over work_item; every other frame emits none.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "admitted", Type: FieldBool, Presence: PresenceRequired},
		{Key: "stripped_obligations", Type: FieldStringSlice, Presence: PresenceRequired, ClosedVocabulary: contextfabric.WorkItemTupleAdmissionStrippedObligationsVocabulary()},
		{Key: "member_filter", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.WorkItemMemberFilterVocabulary()},
		{Key: "member_time_role", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.WorkItemMemberTimeRoleVocabulary()},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the request context carries a request ID"},
	},
}

// WorkItemAuthorizationGap is the settled decision to disclose work-item
// members the principal may not read. It carries the census the decision was
// made from and the shape served, so a measured-but-denied project is never
// read as an empty one.
var WorkItemAuthorizationGap = Event{
	ID:                       "contextfabric.work_item_authorization_gap",
	RequiredOnlyConstruction: true,
	Msg:                      "context fabric work item authorization gap",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrOnePerRequest,
	Attribution:              []string{"org_id"},
	BoundedAggregation:       "at most one line per fresh work-item tuple request, emitted only when the measured census has denied members; counts and closed states only.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "reason", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"none_authorized", "partially_authorized"}},
		{Key: "census_state", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"exact", "floor"}},
		{Key: "observed_population", Type: FieldInt, Presence: PresenceRequired},
		{Key: "authorized_population", Type: FieldInt, Presence: PresenceRequired},
		{Key: "denied_population", Type: FieldInt, Presence: PresenceRequired},
		{Key: "served_status", Type: FieldString, Presence: PresenceRequired},
		{Key: "served_members", Type: FieldInt, Presence: PresenceRequired},
		{Key: "limitation_disclosed", Type: FieldBool, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the request context carries a request ID"},
	},
}

// arrayTokens is tokenStrings' own counterpart for a "XVocabulary() [N]X"
// accessor: those return an array BY VALUE, which Go will not let a caller
// slice directly off the call result (unaddressable), so this copies it
// into an addressable local first. Still the ONE canonical array in every
// case -- copying is not retyping.
func arrayTokens[T ~string](values []T) []string { return tokenStrings(values) }

// The reusable vocabulary slices FrameValidation's own fields below share --
// each one derived from the ONE canonical array its producer package
// already declares, never retyped by hand here.
var (
	frameValidationOutcomeArr      = contextfabric.FrameValidationOutcomeVocabulary()
	frameValidationOutcomeTokens   = arrayTokens(frameValidationOutcomeArr[:])
	frameValidationPhaseArr        = contextfabric.FrameValidationPhaseVocabulary()
	frameValidationPhaseTokens     = arrayTokens(frameValidationPhaseArr[:])
	frameFailureDetailArr          = contextfabric.FrameFailureDetailVocabulary()
	frameFailureDetailTokens       = arrayTokens(frameFailureDetailArr[:])
	subjectExpressionKindArr       = contextfabric.SubjectExpressionKindVocabulary()
	subjectExpressionKindTokens    = arrayTokens(subjectExpressionKindArr[:])
	investigationGoalArr           = contextfabric.InvestigationGoalVocabulary()
	investigationGoalTokens        = arrayTokens(investigationGoalArr[:])
	cohortDiscoverabilityArr       = contextfabric.CohortDiscoverabilityVocabulary()
	cohortDiscoverabilityTokens    = arrayTokens(cohortDiscoverabilityArr[:])
	investigationShapeArr          = contractsv1.ContextFabricInvestigationShapeVocabulary()
	investigationShapeTokens       = arrayTokens(investigationShapeArr[:])
	groupAxisDecisionArr           = contextfabric.GroupAxisDecisionVocabulary()
	groupAxisDecisionTokens        = arrayTokens(groupAxisDecisionArr[:])
	frameRepairDecisionArr         = contextfabric.FrameRepairDecisionVocabulary()
	frameRepairDecisionTokens      = arrayTokens(frameRepairDecisionArr[:])
	frameRepairNameArr             = contextfabric.FrameRepairNameVocabulary()
	frameRepairNameTokens          = arrayTokens(frameRepairNameArr[:])
	frameRepairTermsMatchArr       = contextfabric.FrameRepairTermsMatchVocabulary()
	frameRepairTermsMatchTokens    = arrayTokens(frameRepairTermsMatchArr[:])
	contextFabricSubjectKindArr    = contractsv1.ContextFabricSubjectKindVocabulary()
	contextFabricSubjectKindTokens = arrayTokens(contextFabricSubjectKindArr[:])
	// The interpretation-boundary hint/slot kind fields (chaos5390_interpretation_boundary.go)
	// render a subject-kind token through closedKindToken PLUS the boundary's
	// own explicit absence tokens -- a hint slot (requested_*) can read
	// "absent" (no hint stated) or "unrecognized" (sanitizer dropped it); a
	// frame slot (proposed_*) can read "not_applicable" (the variant has no
	// such slot) or "unset" (the slot exists and is empty), beside the same
	// "unrecognized". Both add "unclassified" for a kind outside the
	// published registry (closedKindToken's own fallback).
	frameValidationRequestedHintKindTokens = append([]string{"absent", "unrecognized", "unclassified"}, contextFabricSubjectKindTokens...)
	frameValidationProposedSlotKindTokens  = append([]string{"not_applicable", "unset", "unrecognized", "unclassified"}, contextFabricSubjectKindTokens...)
)

// frameInvariantTokens is the closed vocabulary of invariant identifiers,
// in the SAME evaluation order contextfabric.FrameInvariantSpecs declares
// (the order RecordFrameValidation's own "first failure in table order"
// rule depends on) -- projected from that one registry rather than
// retyped, so a twentieth invariant reaches this declaration without an
// edit here.
func frameInvariantTokens() []string {
	specs := contextfabric.FrameInvariantSpecs()
	out := make([]string, len(specs))
	for i, spec := range specs {
		out[i] = string(spec.ID)
	}
	return out
}

// FrameValidation (design §13.6) is the operator's only trace of how a
// proposed frame was validated, repaired or refused: the outcome,
// the failed invariant (first failure in table order), the bounded
// repair's decision, the interpretation boundary (what the model's hints
// requested versus what the frame proposed), and the requirement
// derivation the validated frame produced. See
// contextfabric.SlogEngineTelemetry.RecordFrameValidation's own doc
// comment for why every field below -- including the ones a valid frame
// leaves at its zero value -- reaches this line unconditionally.
var FrameValidation = Event{
	ID:                       "contextfabric.frame_validation",
	RequiredOnlyConstruction: true,
	Msg:                      "context fabric frame validation",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrOnePerRequest,
	Attribution:              []string{"org_id"},
	BoundedAggregation:       "at most one line per request: RecordFrameValidation fires once per frame that reaches validation (including a valid one), from validateProposedFrame, the one call site the model's interpretation attempt runs through; a request whose answer never reaches a fresh interpretation (a reuse hit, a request that never investigates) emits none.",
	Fields: append([]Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "outcome", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: frameValidationOutcomeTokens},
		// failed_invariant/failed_phase/failure_detail: empty on a valid or
		// repaired-and-passing frame -- FrameValidationResult's own zero
		// value, never omitted (clause 3's missing-vs-zero rule).
		{Key: "failed_invariant", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: append([]string{""}, frameInvariantTokens()...)},
		{Key: "failed_phase", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: append([]string{""}, frameValidationPhaseTokens...)},
		{Key: "failure_detail", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: append([]string{""}, frameFailureDetailTokens...)},
		// proposed_kind: the MODEL'S OWN proposal, before normalization --
		// empty when the model emitted no recognised variant (kind_unset,
		// or a kind outside the published registry).
		{Key: "proposed_kind", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: append([]string{""}, subjectExpressionKindTokens...)},
		{Key: "proposed_goals", Type: FieldStringSlice, Presence: PresenceRequired, ClosedVocabulary: investigationGoalTokens},
		// accepted_goals: the goal set the turn actually acts on -- an empty
		// array on a refused frame, never a missing key.
		{Key: "accepted_goals", Type: FieldStringSlice, Presence: PresenceRequired, ClosedVocabulary: investigationGoalTokens},
		// accepted_judgment: OPEN. Composed from a small closed phrase table
		// keyed on the accepted Goals (requestedJudgmentForGoals), joined
		// with " and " when more than one goal contributes a phrase -- never
		// model text, but not a single closed token either, the same reason
		// `frame_gate` below is open rather than enumerated. "none" when no
		// repair populated it (noneWhenEmpty).
		{Key: "accepted_judgment", Type: FieldString, Presence: PresenceRequired},
		{Key: "ordering_present", Type: FieldBool, Presence: PresenceRequired},
		{Key: "predicted_stripped_obligations", Type: FieldStringSlice, Presence: PresenceRequired, ClosedVocabulary: contextfabric.WorkItemTupleAdmissionStrippedObligationsVocabulary()},
		{Key: "derived_obligation_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "widened_obligation_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "shape_diverged", Type: FieldBool, Presence: PresenceRequired},
		{Key: "emitted_shape", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: append([]string{""}, investigationShapeTokens...)},
		{Key: "derived_shape", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: append([]string{""}, investigationShapeTokens...)},
		// frame_version: Open, the same "expected to gain new values" reason
		// CompletenessAuthority's own `version` field documents.
		{Key: "frame_version", Type: FieldString, Presence: PresenceRequired},
		{Key: "cohort_discoverability", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: append([]string{""}, cohortDiscoverabilityTokens...)},
		// frame_gate: OPEN. FrameGate.Observable() renders a composite token
		// -- "passed" / "not_proposed" / "not_evaluated" on their own, or
		// "rejected:<failed_invariant>" / "refused:<refuse_basis>" carrying
		// one of THOSE closed vocabularies embedded after the colon. The
		// prefix is the declared, non-open half; enumerating every
		// combination here would be the invariant/discoverability
		// vocabularies restated a second time under a different key.
		{Key: "frame_gate", Type: FieldString, Presence: PresenceRequired},
		{Key: "refuse_basis", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: append([]string{"none"}, cohortDiscoverabilityTokens...)},
		{Key: "requested_group_hint", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: frameValidationRequestedHintKindTokens},
		{Key: "group_hint_source", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"none", "model", "frame", "unclassified"}},
		{Key: "requested_member_hint", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: frameValidationRequestedHintKindTokens},
		{Key: "proposed_group_kind", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: frameValidationProposedSlotKindTokens},
		{Key: "proposed_member_kind", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: frameValidationProposedSlotKindTokens},
		{Key: "group_axis", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: append([]string{"unset", "unclassified"}, groupAxisDecisionTokens...)},
		{Key: "repair_decision", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: append([]string{"not_evaluated"}, frameRepairDecisionTokens...)},
		{Key: "repair", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: append([]string{"none"}, frameRepairNameTokens...)},
		{Key: "repair_invariant", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: append([]string{"none"}, frameInvariantTokens()...)},
		{Key: "repair_kind_before", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: append([]string{"none"}, subjectExpressionKindTokens...)},
		{Key: "repair_kind_after", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: append([]string{"none"}, subjectExpressionKindTokens...)},
		{Key: "repair_member_kind", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: append([]string{"none", "unclassified"}, contextFabricSubjectKindTokens...)},
		{Key: "repair_terms_match", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: append([]string{"not_evaluated"}, frameRepairTermsMatchTokens...)},
		{Key: "repair_attempts", Type: FieldInt, Presence: PresenceRequired},
		// repair_carry_scope_anchor_kind: the anchor kind a repaired
		// proposal states for the downstream consumer a direct proposal of
		// the same shape would have stated it for -- "none" when the
		// repair did not run or carried nothing.
		{Key: "repair_carry_scope_anchor_kind", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: append([]string{"none", "unclassified"}, contextFabricSubjectKindTokens...)},
	},
		append(frameValidationRequirementDerivationFields(),
			Field{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the request context carries a request ID"},
		)...,
	),
}

// frameValidationRequirementDerivationFields declares requirementDerivationLogAttrs'
// own tail, in its exact emission order: the static requirement-summary
// fields, then one int field per member of each closed vocabulary the
// derivation counts over -- matching that function's own per-vocabulary
// loops so a member added to any of the six underlying vocabularies
// reaches this declaration without an edit here.
func frameValidationRequirementDerivationFields() []Field {
	fields := []Field{
		// requirement_derivation_version: Open, the derivation series
		// identifier, matching CompletenessAuthority's own `version` field.
		{Key: "requirement_derivation_version", Type: FieldString, Presence: PresenceRequired},
		{Key: "requirement_cells_derived", Type: FieldInt, Presence: PresenceRequired},
		{Key: "requirement_cells_served", Type: FieldInt, Presence: PresenceRequired},
		{Key: "requirement_cells_unserved", Type: FieldInt, Presence: PresenceRequired},
		{Key: "requirement_accounting", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"ok", "violated"}},
	}
	for _, reason := range contextfabric.RequirementUnavailableReasonVocabulary() {
		fields = append(fields, Field{Key: "requirement_unavailable_" + string(reason), Type: FieldInt, Presence: PresenceRequired})
	}
	fields = append(fields,
		Field{Key: "requirement_computed_population_absent_not_a_population", Type: FieldInt, Presence: PresenceRequired},
		Field{Key: "requirement_computed_population_absent_unresolvable_member_set", Type: FieldInt, Presence: PresenceRequired},
		Field{Key: "requirement_computed_population_absent_non_computed_row", Type: FieldInt, Presence: PresenceRequired},
	)
	for _, kind := range contractsv1.ContextFabricFactKindVocabulary() {
		fields = append(fields, Field{Key: "requirement_computed_input_kind_unplanned_" + string(kind), Type: FieldInt, Presence: PresenceRequired})
	}
	for _, quantifier := range contextfabric.CompletionQuantifierVocabulary() {
		fields = append(fields, Field{Key: "requirement_quantifier_" + string(quantifier), Type: FieldInt, Presence: PresenceRequired})
	}
	for _, role := range contextfabric.SubjectRoleVocabulary() {
		fields = append(fields, Field{Key: "requirement_role_" + string(role), Type: FieldInt, Presence: PresenceRequired})
	}
	fields = append(fields, Field{Key: "requirement_computed_rows_with_inputs", Type: FieldInt, Presence: PresenceRequired})
	for _, class := range contextfabric.ComputedStepInputClassVocabulary() {
		fields = append(fields, Field{Key: "requirement_computed_input_class_" + string(class), Type: FieldInt, Presence: PresenceRequired})
	}
	for _, kind := range contractsv1.ContextFabricFactKindVocabulary() {
		fields = append(fields, Field{Key: "requirement_computed_input_kind_" + string(kind), Type: FieldInt, Presence: PresenceRequired})
	}
	for _, execution := range contextfabric.ComputedStepExecutionVocabulary() {
		fields = append(fields, Field{Key: "requirement_computed_step_" + string(execution), Type: FieldInt, Presence: PresenceRequired})
	}
	return fields
}

// cohortKindFulltextDecision is the closed vocabulary for CohortKindFulltext's
// own "decision" field -- see falkorgraph.CohortKindFulltextDecisionVocabulary,
// the real producer's own array this list must never drift from (grep-checked
// by TestCohortKindFulltextDecisionClosedVocabularyMatchesEventspec, the same
// cross-package parity discipline CohortKindCensusDecision already proves for
// its own sibling arm).
var cohortKindFulltextDecision = []string{"ran", "read_failed", "team_anchor_reach"}

// CohortKindFulltext is the Info line for falkorgraph's kind-scoped lexical
// arm on one DiscoverContext call: whether a cohort's own declared member
// kind was given its own full-text budget, how many candidates it returned
// and how many of them the merge actually added versus had already seen,
// and whether THAT budget (not the shared, mixed-kind one "cohort kind
// basis" also reports) was itself exhausted -- or, on decision=read_failed,
// that the arm's own read failed and why, with no members/truncated/merge
// count implied (a failed read measured nothing).
//
// WHY THIS IS ITS OWN LINE, not more fields on the pre-existing "cohort kind
// basis"/"cohort kind census" lines (falkorgraph/config.go's
// RecordCohortKindBasis/RecordCohortKindCensus): those two predate this
// package's declaration authority and are grandfathered legacy lines; a
// newly-emitted value is declared here from its first emission, the same
// choice CHAOS-5654's own kind-scoped census made with its dedicated
// "cohort kind census" line rather than folding into "cohort kind basis".
//
// Emitted once per DiscoverContext call that declares a servable cohort
// member kind AND the exact-name/kind-scoped census is not already admitted
// for that kind (falkorgraph/reader.go, right after the kind-scoped
// fulltextSearchNodesForKind call) -- never for a call with no declared
// kind, and never when the census already covers it: whichever census runs
// there (chaos4348ExactNameCandidates for a kind in exactNameKinds, or
// cohortKindCensusCandidates otherwise) already fetches that kind
// exhaustively, so this arm would only duplicate it. Never for the deployment
// members of a named anchor either: the anchor's reach is the member set, so
// the arm has no member to add.
//
// AN AUXILIARY ARM'S OWN FAILURE MUST DEGRADE, NEVER ABORT. decision
// distinguishes a completed read (decision=ran, carrying members/truncated/
// added_by_kind_arm/duplicates_with_general) from a failed one
// (decision=read_failed, carrying only error) -- DiscoverContext never
// returns an error for THIS arm's own failure; it forces the pool-
// truncation input honest instead and keeps serving whatever the other
// arms can. members is the candidate count that query returned
// (post-truncation, matching CohortKindCensus's own convention); truncated
// is exactly the value cohortPoolTruncation's fulltext-arm input
// derives from (a true value here is what makes
// pool_truncation="truncated"/arms="fulltext" honest for this cohort's own
// kind, rather than inherited from the unrelated, mixed-kind general arm).
// added_by_kind_arm/duplicates_with_general are the merge's own delta: how
// many of this arm's own candidates were genuinely new to the cohort versus
// already seen (by the general arm, hop-walk, or an ownership census that
// ran earlier in the same call) -- without them, a regression that changes
// WHICH candidates this arm contributes, or their order, while leaving
// members/truncated unchanged, would be invisible at Info.
var CohortKindFulltext = Event{
	ID:                       "contextfabric.cohort_kind_fulltext",
	RequiredOnlyConstruction: true,
	Msg:                      "context_fabric: cohort kind fulltext",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrOnePerRequest,
	Attribution:              []string{"org_id"},
	BoundedAggregation:       "at most one line per DiscoverContext call, emitted only when the frame declares a servable cohort member kind, the census is not already admitted for it, and no named anchor holds the member set (a deployment anchor reports no line; a committed team asked for its projects or repositories reports decision=team_anchor_reach)",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "decision", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: cohortKindFulltextDecision},
		// CLOSED against contractsv1.ContextFabricSubjectKindVocabulary()
		// (contextFabricSubjectKindTokens, reused rather than a second,
		// independently typed list -- see tokenStrings' own doc comment).
		// The real producer only ever calls this with
		// declaredCohortKindForRouting, itself restricted to the seam's
		// current servable-cohort-kind allow-list (team/project today) --
		// but the DECLARATION is closed against the full SubjectKind
		// vocabulary, not that narrower, still-growing allow-list, so a
		// value outside SubjectKind entirely is what this field's closed
		// vocabulary exists to catch; a value outside the narrower servable-
		// cohort-kind allow-list but still inside SubjectKind is
		// CohortMemberKindForFrame's own concern, not this field's.
		{Key: "member_kind", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextFabricSubjectKindTokens},
		{Key: "members", Type: FieldInt, Presence: PresenceConditional, Applicability: "written when decision=ran"},
		{Key: "truncated", Type: FieldBool, Presence: PresenceConditional, Applicability: "written when decision=ran"},
		{Key: "added_by_kind_arm", Type: FieldInt, Presence: PresenceConditional, Applicability: "written when decision=ran"},
		{Key: "duplicates_with_general", Type: FieldInt, Presence: PresenceConditional, Applicability: "written when decision=ran"},
		{Key: "error", Type: FieldString, Presence: PresenceConditional, Applicability: "written when decision=read_failed"},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the request context carries a request ID"},
	},
}

// TeamNarrowingGeneralRead (CHAOS-12327) is the Info line of one
// DiscoverContext call under a requested team narrowing (scope.team_ids): how
// many requested team ids narrowed, how many served subjects the reach rule
// decided by ownership (falkorgraph/team_narrowing_discover.go), how many of
// those it put out of scope (scope, never a denial), and whether the read was
// floored because an ownership read it needed was absent, not current, or cut
// (floor=team_narrowing_undecided; the cohort's pool_truncation_arms then name
// team_narrowing_undecided too). Log-only: no wire value changes. Counts and a
// closed value only, never an id.
var TeamNarrowingGeneralRead = Event{
	ID:                       "contextfabric.team_narrowing_general_read",
	RequiredOnlyConstruction: true,
	Msg:                      "context_fabric: team narrowing general read",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrOnePerRequest,
	Attribution:              []string{"org_id"},
	BoundedAggregation:       "at most one line per DiscoverContext call, and only when the request names a team narrowing.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "requested_teams", Type: FieldInt, Presence: PresenceRequired},
		{Key: "decided", Type: FieldInt, Presence: PresenceRequired},
		{Key: "excluded", Type: FieldInt, Presence: PresenceRequired},
		{Key: "floor", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.TeamNarrowingReadFloorVocabulary()},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: requestIDApplicability},
	},
}

// workItemLinkReachOutcome is the closed vocabulary of WorkItemLinkReach's
// "outcome" field -- see falkorgraph.WorkItemLinkReachOutcomeVocabulary, the
// producer's own list this one must never drift from.
var workItemLinkReachOutcome = []string{"read", "failed"}

// WorkItemLinkReach (CHAOS-12456) is the Info line of the keyed native-link reads
// of one adapter call of a restricted caller: the reads it issued (one for each
// wrapped read), the ids and rows they carried, how many failed, and their total
// time. A failed read serves a different sentence, and this is the line that says
// why, so a call with a failed read also writes a Warn line beside it. Counts and
// a closed value only, never an id or a slug.
var WorkItemLinkReach = Event{
	ID:                       "contextfabric.work_item_link_reach",
	RequiredOnlyConstruction: true,
	Msg:                      "context_fabric: work item link reach",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrManyPerRequest,
	Attribution:              []string{"org_id"},
	UnboundedReason:          "one line per adapter call of a restricted caller that reads the graph, so the count follows the graph calls a turn makes.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "outcome", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: workItemLinkReachOutcome},
		{Key: "reads", Type: FieldInt, Presence: PresenceRequired},
		{Key: "ids", Type: FieldInt, Presence: PresenceRequired},
		{Key: "rows", Type: FieldInt, Presence: PresenceRequired},
		{Key: "failed", Type: FieldInt, Presence: PresenceRequired},
		{Key: "elapsed_ms", Type: FieldInt, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: requestIDApplicability},
	},
}

// projectDeploymentWalkOutcome is the closed vocabulary of
// ProjectDeploymentWalk's "outcome" field -- see
// falkorgraph.ProjectDeploymentWalkOutcomeVocabulary, the producer's own list
// this one must never drift from.
var projectDeploymentWalkOutcome = []string{"not_routed", "members", "unlinked", "denied", "truncated", "no_deployments", "read_failed"}

// scopedAnchorBasis is the closed vocabulary of the "anchor_basis" field of
// ProjectDeploymentWalk and OwnershipRouting -- see
// falkorgraph.AnchorBasisVocabulary.
var scopedAnchorBasis = []string{"none", "bound", "sole_commit"}

// ownershipRoutingOutcome is the closed vocabulary of OwnershipRouting's
// "outcome" field -- see falkorgraph.OwnershipRoutingOutcomeVocabulary.
var ownershipRoutingOutcome = []string{"not_routed", "owners", "no_owner", "read_failed"}

// teamAnchorWalkOutcome is the closed vocabulary of TeamAnchorWalk's "outcome"
// field -- see falkorgraph.TeamAnchorWalkOutcomeVocabulary.
var teamAnchorWalkOutcome = []string{"members", "no_members", "denied", "read_failed"}

// TeamAnchorWalk is the Info line of one DiscoverContext call whose question
// asks for the members of a committed team, project or repository (anchor_kind): the team's own
// ownership edges were read as the member set (never the generic two-hop
// walk), and what that read found.
//
// outcome=members is a read that served at least one member; no_members a
// finished read with no member and nothing hidden from the caller; denied a
// finished read with no member served, where members or the team itself were
// hidden by the caller's authorization. outcome=read_failed carries the error
// and no count. Every other outcome carries members (served), denied (hidden
// by authorization) and truncated (the read was cut at the member budget),
// summed over the committed teams the question anchors on.
//
// The line carries counts and closed values only, never a subject name or id.
var TeamAnchorWalk = Event{
	ID:                       "contextfabric.team_anchor_walk",
	RequiredOnlyConstruction: true,
	Msg:                      "context_fabric: team anchor walk",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrOnePerRequest,
	Attribution:              []string{"org_id"},
	BoundedAggregation:       "at most one line per DiscoverContext call, emitted only when the question asks for the members of a committed team, project or repository",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "outcome", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: teamAnchorWalkOutcome},
		{Key: "anchor_kind", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"team", "project", "repository"}},
		{Key: "member_kind", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"repository", "project", "team", "pull_request"}},
		{Key: "committed", Type: FieldInt, Presence: PresenceRequired},
		{Key: "members", Type: FieldInt, Presence: PresenceConditional, Applicability: "written when the read finished (every outcome but read_failed)"},
		{Key: "denied", Type: FieldInt, Presence: PresenceConditional, Applicability: "written when the read finished (every outcome but read_failed)"},
		// CHAOS-12361: members a requested project narrowing left out of
		// scope; never counted in denied.
		{Key: "project_excluded", Type: FieldInt, Presence: PresenceConditional, Applicability: "written when the read finished (every outcome but read_failed)"},
		// CHAOS-12308: pull requests the walk crossed on a lower link tier: a
		// different number from the answer's graph_answer_pull_requests_on_*.
		{Key: "walk_crossed_pull_requests_explicit_text", Type: FieldInt, Presence: PresenceConditional, Applicability: "written when the read finished (every outcome but read_failed)"},
		{Key: "walk_crossed_pull_requests_heuristic", Type: FieldInt, Presence: PresenceConditional, Applicability: "written when the read finished (every outcome but read_failed)"},
		{Key: "truncated", Type: FieldBool, Presence: PresenceConditional, Applicability: "written when the read finished (every outcome but read_failed)"},
		{Key: "error", Type: FieldString, Presence: PresenceConditional, Applicability: "written when outcome=read_failed"},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the request context carries a request ID"},
	},
}

// pullRequestStatusFilterOutcome is the closed vocabulary of
// PullRequestStatusFilter's "outcome" field -- see
// falkorgraph.PullRequestStatusFilterOutcomeVocabulary.
var pullRequestStatusFilterOutcome = []string{"applied", "read_failed"}

// pullRequestStatusFilterSite is the closed vocabulary of
// PullRequestStatusFilter's "site" field -- see
// falkorgraph.PullRequestStatusFilterSiteVocabulary.
var pullRequestStatusFilterSite = []string{"walk", "pool"}

// PullRequestStatusFilter is the Info line of one DiscoverContext call whose
// frame filters pull request, project or incident members by a status of the
// closed set of member_kind (contextfabric.MemberStatusVocabulary): candidates
// is how many members of the kind the member pool held (site=pool) or the
// status-narrowed member read returned (site=walk), and kept how many hold the
// status now; outside_set counts the project or incident candidates whose
// stored status is outside the set.
// outcome=read_failed carries the error and no count.
//
// The line carries counts and closed values only, never a subject name or id.
var PullRequestStatusFilter = Event{
	ID:                       "contextfabric.pull_request_status_filter",
	RequiredOnlyConstruction: true,
	Msg:                      "context_fabric: pull request status filter",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrOnePerRequest,
	Attribution:              []string{"org_id"},
	BoundedAggregation:       "at most one line per DiscoverContext call, emitted only when the frame filters pull request, project or incident members by a status (member_kind says which; the message text keeps its certified pull request wording)",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "outcome", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: pullRequestStatusFilterOutcome},
		{Key: "member_kind", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"pull_request", "project", "incident"}},
		{Key: "status", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"open", "merged", "closed", "awaiting_review", "changes_requested", "approved", "backlog", "planned", "started", "paused", "completed", "canceled", "active", "acknowledged", "resolved", "suppressed"}},
		{Key: "site", Type: FieldString, Presence: PresenceConditional, Applicability: "written when outcome=applied: walk when the anchor's member read carried the status (before any member cap), pool when the status was applied to the pool after its arms", ClosedVocabulary: pullRequestStatusFilterSite},
		{Key: "candidates", Type: FieldInt, Presence: PresenceConditional, Applicability: "written when outcome=applied"},
		{Key: "kept", Type: FieldInt, Presence: PresenceConditional, Applicability: "written when outcome=applied"},
		{Key: "pool_cut", Type: FieldBool, Presence: PresenceConditional, Applicability: "written when outcome=applied: the status was decided within a cut read, so members past the cut were not checked"},
		{Key: "outside_set", Type: FieldInt, Presence: PresenceConditional, Applicability: "written when outcome=applied and member_kind is project or incident: the candidates whose stored status is outside the kind's closed set"},
		{Key: "pool", Type: FieldInt, Presence: PresenceConditional, Applicability: "written when site=walk, pool_cut, and the bounded count finished: the count of members of the kind the caller may read that the anchor's walk reaches under the state clause; absent when that count was itself cut (unknown)"},
		{Key: "error", Type: FieldString, Presence: PresenceConditional, Applicability: "written when outcome=read_failed"},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the request context carries a request ID"},
	},
}

// OwnershipRouting is the Info line of one DiscoverContext call that asks for
// the team members of a named anchor: whether the ownership read (the teams
// whose ownership records name the repository) ran, and what it found.
//
// outcome=not_routed is a call whose anchor is not a committed repository
// (anchor_kind says which kind the one committed subject has, or "none"); the
// read did not run and no read count is written. outcome=read_failed carries
// the error and no count. Every other outcome finished the read: census is how many teams it returned, owners how many of them own the
// repository before the caller's authorization, truncated whether it was cut.
// anchor_basis says how the anchor was chosen: bound (the frame's proven
// anchor) or sole_commit (the one committed repository).
//
// The line carries counts and closed values only, never a subject name or id.
var OwnershipRouting = Event{
	ID:                       "contextfabric.ownership_routing",
	RequiredOnlyConstruction: true,
	Msg:                      "context_fabric: ownership routing",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrOnePerRequest,
	Attribution:              []string{"org_id"},
	BoundedAggregation:       "at most one line per DiscoverContext call, emitted only when the frame asks for the team members of a named anchor",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "outcome", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: ownershipRoutingOutcome},
		{Key: "anchor_kind", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: append([]string{"none"}, contextFabricSubjectKindTokens...)},
		{Key: "anchor_basis", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: scopedAnchorBasis},
		{Key: "committed", Type: FieldInt, Presence: PresenceRequired},
		{Key: "census", Type: FieldInt, Presence: PresenceConditional, Applicability: "written when the ownership read finished (every outcome but not_routed and read_failed)"},
		{Key: "owners", Type: FieldInt, Presence: PresenceConditional, Applicability: "written when the ownership read finished (every outcome but not_routed and read_failed)"},
		{Key: "truncated", Type: FieldBool, Presence: PresenceConditional, Applicability: "written when the ownership read finished (every outcome but not_routed and read_failed)"},
		{Key: "error", Type: FieldString, Presence: PresenceConditional, Applicability: "written when outcome=read_failed"},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the request context carries a request ID"},
	},
}

// ProjectDeploymentWalk is the Info line of one DiscoverContext call that asks
// for the deployment members of a named anchor: whether the project walk
// (project -> issues -> linked pull requests -> repositories -> deployments)
// ran, and what it found.
//
// The walk is the read directed at the anchor's deployments: for a project
// through its issues' linked pull requests, for a team through the
// repositories it owns, for a repository directly. outcome=not_routed is a
// call with no anchor (anchor_kind "none"); the walk did not run and no walk
// count is written. issues and linked_pull_requests ride only on a project
// anchor. outcome=read_failed carries the error and no count: the
// walk did not finish. Every other outcome carries the walk's counts: the
// project's issues, the distinct pull requests its issues link (both before
// authorization), deployments reached, hops the caller's authorization hid,
// and whether the read was cut (more linked pull requests, repositories or
// deployments than the budget). anchor_basis
// says how the anchor was chosen from the committed subjects: bound (the
// frame's proven anchor) or sole_commit (the one committed subject).
//
// The line carries counts and closed values only, never a subject name or id.
// The served reason for a repository-restricted caller stays the neutral one;
// the counts here are the operator's.
var ProjectDeploymentWalk = Event{
	ID:                       "contextfabric.project_deployment_walk",
	RequiredOnlyConstruction: true,
	Msg:                      "context_fabric: project deployment walk",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrOnePerRequest,
	Attribution:              []string{"org_id"},
	BoundedAggregation:       "at most one line per DiscoverContext call, emitted only when the frame asks for the deployment members of a named anchor",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "outcome", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: projectDeploymentWalkOutcome},
		{Key: "anchor_kind", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: append([]string{"none"}, contextFabricSubjectKindTokens...)},
		{Key: "anchor_basis", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: scopedAnchorBasis},
		{Key: "committed", Type: FieldInt, Presence: PresenceRequired},
		{Key: "issues", Type: FieldInt, Presence: PresenceConditional, Applicability: "written when the walk finished (every outcome but not_routed and read_failed) and the anchor is a project"},
		{Key: "linked_pull_requests", Type: FieldInt, Presence: PresenceConditional, Applicability: "written when the walk finished (every outcome but not_routed and read_failed) and the anchor is a project"},
		{Key: "members", Type: FieldInt, Presence: PresenceConditional, Applicability: "written when the walk finished (every outcome but not_routed and read_failed)"},
		{Key: "denied", Type: FieldInt, Presence: PresenceConditional, Applicability: "written when the walk finished (every outcome but not_routed and read_failed)"},
		{Key: "truncated", Type: FieldBool, Presence: PresenceConditional, Applicability: "written when the walk finished (every outcome but not_routed and read_failed)"},
		// CHAOS-12361: the requested project narrowing alone refused the
		// anchor, so no deployment was read.
		{Key: "anchor_out_of_scope", Type: FieldBool, Presence: PresenceConditional, Applicability: "written when the walk finished (every outcome but not_routed and read_failed)"},
		{Key: "error", Type: FieldString, Presence: PresenceConditional, Applicability: "written when outcome=read_failed"},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the request context carries a request ID"},
	},
}

// RepositoryWorkItemWalk is one read of a repository's work items: the
// issues linked to the repository's pull requests, walked in the graph store.
// outcome says which path the read took: members served, a repository with no
// pull request, pull requests that link no issue, linked issues the member
// filter or the caller's authorization left out (no_match), a
// repository-restricted caller with no member (denied; the served reason stays
// neutral), or a read that failed or measured nothing (read_failed, with the
// closed reason).
//
// pull_requests and linked_issues are the repository's, before any member
// filter or authorization; truncated says the walk or the filter did not read
// every member; denied is withheld on a filtered read. Counts and closed
// values only, never a subject name or id.
var RepositoryWorkItemWalk = Event{
	ID:                       "contextfabric.repository_work_item_walk",
	RequiredOnlyConstruction: true,
	Msg:                      "context_fabric: repository work item walk",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrOnePerRequest,
	Attribution:              []string{"org_id"},
	BoundedAggregation:       "at most one line per request, emitted only when the work-item members of a committed repository are read",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "outcome", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.RepositoryWorkItemWalkOutcomeVocabulary()},
		{Key: "anchor_kind", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"repository"}},
		{Key: "filtered", Type: FieldBool, Presence: PresenceRequired},
		{Key: "restricted", Type: FieldBool, Presence: PresenceRequired},
		{Key: "pull_requests", Type: FieldInt, Presence: PresenceConditional, Applicability: "written when the read measured the population (every outcome but read_failed)"},
		{Key: "linked_issues", Type: FieldInt, Presence: PresenceConditional, Applicability: "written when the read measured the population (every outcome but read_failed)"},
		{Key: "members", Type: FieldInt, Presence: PresenceConditional, Applicability: "written when the read measured the population (every outcome but read_failed)"},
		{Key: "truncated", Type: FieldBool, Presence: PresenceConditional, Applicability: "written when the read measured the population (every outcome but read_failed)"},
		{Key: "denied", Type: FieldInt, Presence: PresenceConditional, Applicability: "written when the read measured the population and applied no member filter"},
		// CHAOS-12229: the walk admitted a member under a requested project
		// narrowing only on its "*" project list; the answer discloses it.
		{Key: "project_narrowing_unverified", Type: FieldBool, Presence: PresenceConditional, Applicability: "written when the read measured the population (every outcome but read_failed)"},
		// CHAOS-12319: a requested team narrowing's decision basis -- the
		// rule that decided, the issues it left out of scope, and why it
		// floored the walk. Counts and closed values only.
		// CHAOS-12329: linked issues a requested project narrowing left out
		// of scope; never counted in denied.
		{Key: "project_excluded", Type: FieldInt, Presence: PresenceConditional, Applicability: "written when the read measured the population (every outcome but read_failed)"},
		// CHAOS-12308: pull requests the walk crossed on a lower link tier: a
		// different number from the answer's graph_answer_pull_requests_on_*.
		{Key: "walk_crossed_pull_requests_explicit_text", Type: FieldInt, Presence: PresenceConditional, Applicability: "written when the read measured the population (every outcome but read_failed)"},
		{Key: "walk_crossed_pull_requests_heuristic", Type: FieldInt, Presence: PresenceConditional, Applicability: "written when the read measured the population (every outcome but read_failed)"},
		{Key: "team_narrowing", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the read measured the population and the request narrows by team", ClosedVocabulary: contextfabric.TeamNarrowingBasisVocabulary()},
		{Key: "team_excluded", Type: FieldInt, Presence: PresenceConditional, Applicability: "written when the read measured the population and the request narrows by team"},
		{Key: "team_floor_reason", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the read measured the population and the request narrows by team", ClosedVocabulary: contextfabric.TeamNarrowingFloorVocabulary()},
		{Key: "reason", Type: FieldString, Presence: PresenceConditional, Applicability: "written when outcome=read_failed", ClosedVocabulary: []string{"", "s1_error", "read_limit_exceeded", "cancelled", "excluded_provider", "zero_authorized_overflow", "identity_omitted"}},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the request context carries a request ID"},
	},
}

var All = []Event{
	AnswerDisplay,
	RetainedRankingAccounting,
	WorkItemTupleAdmission,
	WorkItemAuthorizationGap,
	RankedCutSummary, AnchorSlotDisplaced, DecisionSummary, Search, KindOfferWithheld, PageHintLookup, WorkItemKeyPrefixUnread, RepositoryReferenceRow,
	Corroboration, CorroborationSummary, ReservedKindAdmitted, OfferPool, OfferPoolSummary,
	Decision, SearchQuestion, AliasLookup, AnchorPool, KindCoverageFloor, ConfirmedKindRescue, KindScopedSemantic,
	IdentityUniverse, KindHintSearch, ExactNameSearch, AnchorOffer,
	AnchorKindWithheld, AnchorKindWithheldSummary, WindowContinuationDecision, RememberedWindowAxis,
	// CHAOS-5636: KindOffer/ConfirmedKindScope
	// close out the two remaining "(only)" events; LowPopulationKindScope/
	// IdentityGate/SliceBSurvivorVerdict each contribute a detail+summary
	// pair; the evidence_census family (EvidenceRound/EvidenceProbe/
	// EvidenceCensusCommit/EvidenceSourceNative/EvidenceSourceNativeProbe)
	// closes CHAOS-3899/CHAOS-3896's own remaining trace surface.
	KindOffer, ConfirmedKindScope,
	LowPopulationKindScope, LowPopulationKindScopeSummary,
	IdentityGate, IdentityGateSummary,
	EvidenceRound, EvidenceProbe, EvidenceCensusCommit, EvidenceCensusListing, EvidenceSourceNative, EvidenceSourceNativeProbe,
	SliceBSurvivorVerdict, SliceBSurvivorVerdictSummary,
	SemanticStatePersistence,
	RequirementOutcomeTransition,
	CompletenessAuthority,
	SynthesisRetrySelection,
	SynthesisInput,
	WorkItemMembershipS1,
	WorkItemMembershipGate,
	WorkItemReuse,
	TerminalSaveSkipped,
	WorkItemStoredServing,
	StoredResultAuthorization,
	DirectReadAuthorization,
	DirectRelationshipsRead,
	OperationRead,
	GraphQLQuery,
	DirectRead,
	EvidenceExpansion,
	CountPopulationScope,
	FrameValidation,
	PlanCarry,
	PlanCarryOutcome,
	ModelInterpretDecision,
	ModelSynthesizeDecision,
	ModelPhraseDecision,
	ModelPlanReadsDecision,
	FactScopeExpansionGap,
	FactScopeExpansionDecision,
	CohortRanked,
	CohortDriverNarration,
	RenderShapeSelectionSummary,
	RenderShapeRuleSkipped,
	InterpretationEnsembleGap,
	InterpretationEnsembleResolved,
	ServerStatusShadowLine,
	FactRootRefused,
	EngineFactGateWarn,
	EngineFactGateInfo,
	OrganizationSubjectRead,
	FactRead,
	FactEvaluationCoverage,
	FactTableDeclaration,
	FactTableDeclarationsCapped,
	FactTableDeclarationRejected,
	FactResultRejected,
	FactReadFailed,
	TeamLinkedMixNativeFirst,
	TeamLinkedMixSet,
	RepositoryThemeBreakdownWithheld,
	TeamPRLinkStateNativeFirst,
	ProjectOwningTeamRollup,
	PullRequestProjectNativeFirst,
	InvestmentSubcategoryBreakdownWithheld,
	InvestmentSubcategoryBreakdownNoncanonicalKey,
	ProjectStatusDrivers,
	TeamBlockersDrivers,
	PriorSubjectReceiptsSkipped,
	PriorSubjectReceiptSkipReason,
	CommitAffirmationRetraction,
	CommitKeptByNoMemberFound,
	SynthesisStatusOverride,
	AnswerReuseOutcome,
	AnswerReuseBypass,
	AnswerReuseContainment,
	SubjectlessTerminal,
	StoredAnswerability,
	AnswerReuseServedRequestID,
	BindingEpochMoved,
	BindingEpochUnchanged,
	WindowBinderOutcome,
	StatedWindowAxisDecision,
	WindowGatedForConfirmation,
	WindowCanonicalizationOutcome,
	PlanOperandReads,
	PlanSubjectObligationReads,
	ReadFallbackDecision,
	WindowClassification,
	InferredWindowGate,
	InterpretationTerms,
	WindowCarry,
	KindCarry,
	ConfirmedNeedLedgerWindow,
	StructureNeedsDisclosed,
	GatedOfferResolution,
	GatedOfferResolutionFailure,
	CohortStructureGate,
	WindowGateOfferDisclosure,
	WindowExpandOfferRedeemed,
	InterpretedTimeBound,
	StructureOfferCount,
	StructureReceipt,
	StructureReceiptVeto,
	StructureExplicit,
	PriorConsulted,
	PriorDegradationPointerDangling,
	PriorDegradation,
	ProjectNarrowingResolution,
	ProjectedRowsCount,
	ProjectedRowsByFactKind,
	DualTableFacts,
	DetailTablesAttached,
	SynthesisDetailTableRows,
	ModelRowsStripped,
	DriverSourceStateCorrected,
	ServiceLimitationLookalikesDropped,
	LimitationDisclosureSkipped,
	DriverIdentityCollisions,
	EvidenceLabelFallback,
	CoverageEntriesCapped,
	CoverageDisclosurePhrasing,
	CategoryFactComposition,
	PeriodDeltaComposition,
	ReadRequirementPopulation,
	ObservationCover,
	MembershipCardinality,
	BudgetAssertion,
	ItemAccountingDisagreement,
	PlanNarrowing,
	CohortNarrowingDisclosure,
	GroupedCohortCompleteness,
	QuestionFamilyResolution,
	HealthDailyHealthCapCut,
	DeficiencyRuleBasisDayAbsent,
	DeficiencyRuleBasisDayInvalid,
	FactBytesBoundExceeded,
	SubjectIDShapeRejected,
	OwningTeamsTruncated,
	ConfirmedNeedLedger,
	CohortKindFulltext,
	TeamNarrowingGeneralRead,
	WorkItemLinkReach,
	ProjectDeploymentWalk,
	RepositoryWorkItemWalk,
	OwnershipRouting,
	TeamAnchorWalk,
	PullRequestStatusFilter,
	AnchorBindingTransition,
	MCPHostedContextScope,
	MCPTaskOutcome,
	MCPSkillRequest,
	MCPElicitationOutcome,
	MCPHTTPRequest,
	MCPHTTPServing,
	MCPHTTPReadiness,
	OAuthStep,
	CredentialRevokeOnBehalf,
	OTelExport,
	GraphCountCheckFinished,
	SuppliedInterpretationDecision,
	ClientSynthesisDecision,
	SuppliedSynthesisDecision,
	DevhealthsourceTableReadPage,
	DevhealthsourceTableReadDrained,
	DevhealthsourceTableReadNotNew,
	ComparisonPolicy,
	OperandSlot,
	ComparisonReceiptBinding,
	ComparisonDecision,
	CensusLinkScopeUnread,
	CensusFilteredRefused,
	TeamHandleRepositoriesUnread,
	TeamHandleRepositoriesCut,
	TeamNarrowingCandidatesUndecided,
	TeamNarrowingPoolNarrowed,
	TeamNarrowingOffersUndecided,
	DecisionSummaryRefused,
	RankedCutCandidate,
	UnknownTraceStage,
	RawRetrievalSignal,
	OfferPhrasingWithheldNoRuntime,
	ReadPlannerWithheldNoRuntime,
	DeploymentModelWithheld,
	ModelRuntimeNotSampled,
	InterpretDrawRejected,
	CohortGroupRead,
	PlanGroupAxisCollapsed,
	GroupReadCoverageState,
	CohortMemberAllowance,
	FactRowTruncation,
	ClaimDepthNarrowing,
	PathDrop,
	MemberCut,
	FactRetention,
	OfferPhrasingGuardDecision,
	OfferPhrasingReceiptSinkFailed,
	QueryEmbedFallback,
	VectorRetrievalSuppressed,
	LexiconExpansionNotFired,
	LexiconExpansionFired,
	LexiconExpansionTruncated,
	SubjectCandidatesAuthzDropped,
	CohortMembersAuthzDropped,
	EdgesFilteredByReason,
	CohortDeniedByAuthorization,
	CohortExactNameCensusGate,
	CohortKindBasisLine,
	CohortKindCensus,
	CohortKindCensusReadFailed,
	OwnershipDisclosureBounded,
	UnknownRelationshipTypesDropped,
	SharedEdgeBudget,
	RemovedTeamLookup,
	ModelReplySchemaFailed,
	ModelReplyToolInputLifted,
	ModelReplyUndeclaredDropped,
	ModelAnswerFormatPathDebug,
	ModelAnswerFormatPath,
	ModelCallFailed,
	ModelCallSeedDropped,
	ModelReplyOutputCap,
	ModelRefused,
	LLMCall,
	ModelAttemptStarted,
	ModelCallRetryDecision,
	UnknownWindowPickDropped,
	NarrowingRetryLostDeadline,
	ReadOriginStateSkippedNotAFactRead,
	ReadOriginStateContractRefused,
	ReadOriginStateNoServedSource,
	ReadOriginStateUnrootedRead,
	CoverageEntriesOverBound,
	ClientSynthesisInputBoundPass,
	DerivedNumberPhrasing,
	FactsOnlyNotServed,
	DegradedWithoutLimitation,
	ModelFailureDetailNotFiled,
	CoverageDisclosureGuardDiscarded,
	CoverageDetailsNotReconciled,
	SynthesisCoverageDetailsNotFiled,
	ReadPlannerReceiptSinkFailed,
	ReadPlannerDecision,
	ReadRequirementUnrecognisedQuantifier,
	ReadRequirementNoPopulationOwner,
	ReadRequirementNoPopulationEvidence,
	ReadRequirementUndeclaredCoverageCode,
	DegradedAnswerWithheldScores,
	ScoreDependentItemsDropped,
	AnswerItemLeftWithoutClaim,
	SynthesisWithheldScores,
	UngroundedItemsDropped,
	OfferPhrasingOutcome,
	SynthesisInputBounded,
	SynthesisInputExhausted,
	SynthesisInputHeadroom,
	SynthesisModelFailureServed,
}

// CountPopulationScope (CHAOS-5775) is the Info line for whether a served
// answer's counted member set is the population its frame asks about: the
// requested population (expression, member kind, requirement), what resolution
// and retrieval measured, the decision, and what the served document then
// states. Built by contextfabric.CountPopulationScopeLogArgs, emitted once per
// served document that owes a count, on the fresh decisive exit and on reuse.
var CountPopulationScope = Event{
	ID:                       "contextfabric.count_population_scope",
	RequiredOnlyConstruction: true,
	Msg:                      contextfabric.CountPopulationScopeLogMessage,
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityZeroOrOnePerRequest,
	Attribution:              []string{"org_id"},
	BoundedAggregation:       "at most one per request: one served document, and a document owes at most one count requirement",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		// Open: the frame's subject expression kind and member kind, empty when
		// no frame records the requested population.
		{Key: "expression_kind", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.SubjectExpressionKindLogVocabulary()},
		{Key: "member_kind", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.SubjectKindLogVocabulary()},
		{Key: "requirement", Type: FieldString, Presence: PresenceRequired, Pattern: contextfabric.RequirementCoordinatePattern(), PatternExample: contextfabric.RequirementCoordinateExample()},
		{Key: "committed", Type: FieldInt, Presence: PresenceRequired},
		{Key: "committed_anchors", Type: FieldInt, Presence: PresenceRequired},
		{Key: "committed_unbound", Type: FieldInt, Presence: PresenceRequired},
		// Open: the reading's anchor kind and the bound anchor's canonical id,
		// empty when there is none.
		{Key: "anchor_kind", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.SubjectKindLogVocabulary()},
		{Key: "anchor_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "candidates", Type: FieldInt, Presence: PresenceRequired},
		{Key: "anchor_candidates", Type: FieldInt, Presence: PresenceRequired},
		{Key: "anchor_term_matches", Type: FieldInt, Presence: PresenceRequired},
		{Key: "anchor_identity_matches", Type: FieldInt, Presence: PresenceRequired},
		// member_source (CHAOS-5783): which graph discovery arm served the
		// resolved member set -- ownership (the anchor's own declared
		// ownership signal) or hop_walk (bounded graph-proximity traversal),
		// not_applicable when no anchor-scoped arm ran (an organization-scope
		// count, an anchor that never resolved, or a reuse backfill).
		{Key: "member_source", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.CohortMemberSourceVocabulary()},
		{Key: "member_set_resolved", Type: FieldBool, Presence: PresenceRequired},
		{Key: "members", Type: FieldInt, Presence: PresenceRequired},
		{Key: "decision", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.CountPopulationScopeDecisionVocabulary()},
		{Key: "assembled_outcome", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: append([]string{"none"}, contextfabric.RequirementOutcomeTransitionLineVocabulary("assembled_outcome")...)},
		{Key: "counted", Type: FieldBool, Presence: PresenceRequired},
		{Key: "served", Type: FieldInt, Presence: PresenceRequired},
		{Key: "reused", Type: FieldBool, Presence: PresenceRequired},
		// The minted cardinality claim's own subject, read off the served
		// document -- empty when it carries none. Open: a subject-kind token
		// drawn from contextfabric.SubjectKind, or a free canonical id.
		{Key: "subject_kind", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: contextfabric.SubjectKindLogVocabulary()},
		{Key: "subject_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the request context carries a request ID"},
	},
}

// The reusable vocabulary slices ConfirmedNeedLedger's own fields below
// share -- each one derived from the ONE canonical array its producer
// package already declares, never retyped by hand here.
var (
	confirmedNeedLedgerOutcomeTokens      = arrayTokens(contextfabric.ConfirmedNeedLedgerOutcomeVocabulary())
	confirmedNeedBasisArr                 = contextfabric.ConfirmedNeedBasisVocabulary()
	confirmedNeedBasisTokens              = arrayTokens(confirmedNeedBasisArr[:])
	confirmedAnchorAgreementArr           = contextfabric.ConfirmedAnchorAgreementVocabulary()
	confirmedAnchorAgreementTokens        = arrayTokens(confirmedAnchorAgreementArr[:])
	contextFabricStructureDispositionArr  = contractsv1.ContextFabricStructureDispositionVocabulary()
	contextFabricStructureDispositionToks = arrayTokens(contextFabricStructureDispositionArr[:])
	captureSkipReasonTokens               = arrayTokens(contextfabric.CaptureSkipReasonVocabulary())
	subjectSubstitutionOutcomeArr         = contextfabric.SubjectSubstitutionOutcomeVocabulary()
	subjectSubstitutionOutcomeTokens      = arrayTokens(subjectSubstitutionOutcomeArr[:])
	subjectSubstitutionOriginArr          = contextfabric.SubjectSubstitutionOriginVocabulary()
	subjectSubstitutionOriginTokens       = arrayTokens(subjectSubstitutionOriginArr[:])
	subjectSubstitutionRememberedArr      = contextfabric.SubjectSubstitutionRememberedCheckVocabulary()
	subjectSubstitutionRememberedTokens   = arrayTokens(subjectSubstitutionRememberedArr[:])
	substitutionParentResultKindArr       = contextfabric.SubjectSubstitutionParentResultKindVocabulary()
	substitutionParentResultKindTokens    = arrayTokens(substitutionParentResultKindArr[:])
	substitutionParentChainArr            = contextfabric.SubjectSubstitutionParentChainVocabulary()
	substitutionParentChainTokens         = arrayTokens(substitutionParentChainArr[:])
	substitutionChainErrorArr             = contextfabric.SubjectSubstitutionChainErrorVocabulary()
	substitutionChainErrorTokens          = arrayTokens(substitutionChainErrorArr[:])
	carriedParentAttachmentArr            = contextfabric.CarriedParentAttachmentVocabulary()
	carriedParentAttachmentTokens         = arrayTokens(carriedParentAttachmentArr[:])
	carriedParentStateArr                 = contextfabric.CarriedParentIdentityStateVocabulary()
	carriedParentStateTokens              = append([]string{"none"}, arrayTokens(carriedParentStateArr[:])...)
)

// ConfirmedNeedLedger is the per-need confirmation ledger's own trace: the
// admission outcome against the named parent, each member that applied
// with its closed kind and hashed value, each member dropped at reverify
// and why, the subject_anchor axis's own basis/agreement/disposition
// triple, and the capture-gate decision for a later turn to inherit, plus
// why that decision is empty on an exit that never reaches the check. See
// contextfabric.SlogEngineTelemetry.RecordConfirmedNeedLedger's own doc
// comment for what every field discloses and why it is emitted
// unconditionally, on every exit, including the ones that never reach
// resolution at all.
var ConfirmedNeedLedger = Event{
	ID:                       "contextfabric.confirmed_need_ledger",
	RequiredOnlyConstruction: true,
	Msg:                      "context fabric confirmed need ledger",
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityExactlyOnePerRequest,
	Attribution:              []string{"org_id"},
	BoundedAggregation:       "exactly one line per Investigate call: recordConfirmedNeedLedger is deferred above the ledger's own resolution, so every request -- on every exit, including one that ends before subject resolution or the capture check ever runs -- produces exactly one line.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "outcome", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: confirmedNeedLedgerOutcomeTokens},
		// Open: the caller-named parent result id, or empty on miss_no_reference.
		{Key: "source_result_id", Type: FieldString, Presence: PresenceRequired},
		// Open at this layer: a comma-joined list of ContextFabricStructureNeedKind
		// members (or "none") the emitter checks one by one against that
		// closed vocabulary -- the joined string itself has no finite
		// vocabulary, the same reasoning WindowContinuationDecision's own
		// conflict_fields field documents.
		{Key: "applied_members", Type: FieldString, Presence: PresenceRequired},
		{Key: "applied_expected_kind", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: append([]string{""}, contextFabricSubjectKindTokens...)},
		{Key: "applied_anchor_kind", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: append([]string{""}, contextFabricSubjectKindTokens...)},
		// Open: confirmedNeedValueHash's own SHA-256/6-byte hex digest, empty
		// when the member did not apply.
		{Key: "applied_anchor_value_hash", Type: FieldString, Presence: PresenceRequired},
		{Key: "applied_anchor_basis", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: confirmedNeedBasisTokens},
		{Key: "applied_candidate_kind", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: append([]string{""}, contextFabricSubjectKindTokens...)},
		{Key: "applied_candidate_value_hash", Type: FieldString, Presence: PresenceRequired},
		{Key: "applied_handle_kind", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: append([]string{""}, contextFabricSubjectKindTokens...)},
		{Key: "applied_handle_value_hash", Type: FieldString, Presence: PresenceRequired},
		// Open at this layer: member:reason pairs (member a ContextFabricStructureNeedKind,
		// reason a ConfirmedNeedMemberDropReason), comma-joined, or "none" --
		// each side is closed and checked by observableConfirmedNeedDrops's
		// own caller, the joined string is not enumerated here, same
		// reasoning as applied_members above.
		{Key: "dropped_members", Type: FieldString, Presence: PresenceRequired},
		{Key: "anchor_agreement", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: confirmedAnchorAgreementTokens},
		{Key: "anchor_disposition", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: append([]string{""}, contextFabricStructureDispositionToks...)},
		{Key: "capture_decision", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: append([]string{""}, contextfabric.CountPopulationScopeDecisionVocabulary()...)},
		{Key: "capture_skip_reason", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: captureSkipReasonTokens},
		// The subject-substitution guard's own four-part disclosure: what it
		// decided, what produced this turn's subject, and both identities as
		// kind plus canonical id -- the identity reference the anchor-binding
		// transition line uses, so the two lines join. The four together are
		// what let the decision be rebuilt from this line alone -- the
		// parent's identity, this turn's identity, the evidence class, and the
		// verdict. Identities only; a question's terms never reach this line.
		{Key: "substitution_guard", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: subjectSubstitutionOutcomeTokens},
		// The producer domain, exactly: which channel carried this turn's
		// committed subject into resolution -- a hint redeemed from a
		// prior-subject receipt, a hint the caller's own request carried, or
		// neither, which leaves resolution's own reach over the question.
		// "not_applicable" is the turn that committed no subject at all.
		{Key: "substitution_origin", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: subjectSubstitutionOriginTokens},
		{Key: "substitution_parent_kind", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: append([]string{""}, contextFabricSubjectKindTokens...)},
		// Open: a free canonical id, empty when that side holds no identity.
		{Key: "substitution_parent_id", Type: FieldString, Presence: PresenceRequired},
		// Open: every subject this turn committed, "<kind>:<canonical id>" in
		// commit order, empty when it committed none.
		{Key: "substitution_committed_ids", Type: FieldStringSlice, Presence: PresenceRequired},
		// Open: the result that issued, and the id of, the redeemed receipt
		// that carried the origin's subject; both empty unless
		// substitution_origin is prior_receipt.
		{Key: "substitution_origin_result_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "substitution_origin_receipt_id", Type: FieldString, Presence: PresenceRequired},
		// Open: the result whose subject the parent identity is -- the named
		// parent, or the result a clarification the guard issued speaks for
		// -- and the result the origin receipt's issuer was issued for when
		// the guard issued it. Empty when that side has none.
		{Key: "substitution_parent_result_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "substitution_origin_issued_for", Type: FieldString, Presence: PresenceRequired},
		// The remembered subject's re-read: what it found (closed), the
		// verifier's own reason and the context error (open, empty when
		// there is none). Every way the offer is withheld is named here.
		{Key: "substitution_remembered_check", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: subjectSubstitutionRememberedTokens},
		{Key: "substitution_remembered_reason", Type: FieldString, Presence: PresenceRequired},
		{Key: "substitution_remembered_context_error", Type: FieldString, Presence: PresenceRequired},
		// The named parent before the guard decides, published on every exit:
		// what it was (read from its payload), how a prompt's carried chain
		// was verified or why it was not, how many prompts lie between the
		// answered result and this turn (0 when the parent is not a prompt),
		// and the class of the read that failed.
		{Key: "substitution_parent_result_kind", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: substitutionParentResultKindTokens},
		{Key: "substitution_parent_chain", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: substitutionParentChainTokens},
		{Key: "substitution_parent_chain_depth", Type: FieldInt, Presence: PresenceRequired},
		{Key: "substitution_parent_chain_error", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: substitutionChainErrorTokens},
		{Key: "candidate_hint_evicted", Type: FieldBool, Presence: PresenceRequired},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the request context carries a request ID"},
	},
}

// AnchorBindingTransition is the Info line for one shadow anchor binding
// decision: the binding the turn started from, what the binder read, the
// binding it decided with its reason, and how that compares with the anchor
// the served state carries. Built by contextfabric.AnchorBindingTransitionLogArgs,
// emitted once per Save from the engine's single save site and once per reuse
// serve.
var AnchorBindingTransition = Event{
	ID:                       "contextfabric.anchor_binding_transition",
	RequiredOnlyConstruction: true,
	Msg:                      contextfabric.AnchorBindingTransitionLogMessage,
	Level:                    LevelInfo,
	Multiplicity:             MultiplicityExactlyOnePerRequest,
	Attribution:              []string{"org_id", "result_id", "site"},
	BoundedAggregation:       "exactly one line per attempt, and this event's attempt is its whole Attribution -- (org_id, result_id, site) -- because each Save and each reuse serve decides its own binding and emits its own line while the shadow runs. site is the discriminator a reader joins on: decisive is the one the request's answer is served from, and a request whose decisive Save loses a structure claim saves a second result at the structure_veto site, so one request carries as many lines as it saved results, never two for one result at one site.",
	Fields: []Field{
		{Key: "org_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "result_id", Type: FieldString, Presence: PresenceRequired},
		// Open: the parent the request names, empty when it names none.
		{Key: "parent_result_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "site", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: anchorBindingVocabulary("site")},
		{Key: "evaluation", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: anchorBindingVocabulary("evaluation")},
		{Key: "parent_binding", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: anchorBindingVocabulary("parent_binding")},
		// Whether the parent's held binding is what the binder started from:
		// admitted only when the proving turn asked this question, the proof is
		// within its maximum age, ownership did not move, and a live re-read
		// proves the held identity readable; any refusal starts the binder
		// unbound. not_evaluated on an exit above the admission point, which
		// keeps the parent's binding as it was. The re-read's class and the
		// verifier's own reason, and the proof's age in seconds (-1 when none
		// was measured), follow.
		{Key: "binding_admission", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: anchorBindingVocabulary("binding_admission")},
		{Key: "admission_remembered_check", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: anchorBindingVocabulary("admission_remembered_check")},
		{Key: "admission_remembered_reason", Type: FieldString, Presence: PresenceRequired},
		// The turn's context error when the re-read was cancelled before or
		// during the verifier, empty otherwise.
		{Key: "admission_remembered_context_error", Type: FieldString, Presence: PresenceRequired},
		{Key: "admission_age_seconds", Type: FieldInt, Presence: PresenceRequired},
		{Key: "from_state", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: anchorBindingVocabulary("from_state")},
		// Open: subject-kind tokens drawn from contextfabric.SubjectKind and
		// free canonical ids, empty when absent.
		{Key: "from_kind", Type: FieldString, Presence: PresenceRequired},
		{Key: "from_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "from_proof", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: anchorBindingVocabulary("from_proof")},
		{Key: "from_reason", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: anchorBindingVocabulary("from_reason")},
		{Key: "from_origin_result_id", Type: FieldString, Presence: PresenceRequired},
		// The parent binding's own graph epoch, 0 when unbound.
		{Key: "from_graph_epoch", Type: FieldInt, Presence: PresenceRequired},
		{Key: "from_contender_kind", Type: FieldString, Presence: PresenceRequired},
		{Key: "from_contender_id", Type: FieldString, Presence: PresenceRequired},
		// The parent binding's proven freshness: the serving epoch, -1 when it
		// carries none, and the first 16 hex digits of the SHA-256 of the
		// ownership watermark, empty when none. The watermark itself is a
		// checkpoint cursor and is never written.
		{Key: "from_proven_freshness_epoch", Type: FieldInt, Presence: PresenceRequired},
		{Key: "from_proven_freshness_digest", Type: FieldString, Presence: PresenceRequired},
		// The parent binding's proof provenance: the policy it was decided
		// under, the proving turn's clock (RFC 3339, empty when none) and the
		// "<kind>:<canonical id>" identities that turn proved.
		{Key: "from_policy_version", Type: FieldString, Presence: PresenceRequired},
		{Key: "from_proven_at", Type: FieldString, Presence: PresenceRequired},
		{Key: "from_witness", Type: FieldStringSlice, Presence: PresenceRequired},
		// The graph epoch of the binding the parent row carries, -1 when no
		// stored binding was read; the stale-parent check compares it with
		// graph_epoch.
		{Key: "parent_graph_epoch", Type: FieldInt, Presence: PresenceRequired},
		// This turn's graph epoch: the epoch an identity it proves stands on.
		{Key: "graph_epoch", Type: FieldInt, Presence: PresenceRequired},
		// Open: a SubjectExpressionKind token, empty with no frame. Only a
		// children_of_scope frame can bind an anchor.
		{Key: "frame_expression_kind", Type: FieldString, Presence: PresenceRequired},
		// Open: the SubjectKind the reading counts, empty when the frame names
		// none. A committed subject of that kind is the population being
		// counted and is never admitted as the anchor, so it decides
		// admission and two turns that differ only here differ here.
		{Key: "frame_member_kind", Type: FieldString, Presence: PresenceRequired},
		// How many anchor terms the frame names; the terms are corpus text and
		// are never published.
		{Key: "anchor_term_count", Type: FieldInt, Presence: PresenceRequired},
		// Open: "<kind>:<canonical id>" for every committed subject one of
		// whose own candidates matched a stated anchor term, empty when none.
		// The match, not the term, is what admits an identity-proven commit.
		{Key: "anchor_term_matched_ids", Type: FieldStringSlice, Presence: PresenceRequired},
		// Open: "<kind>:<canonical id>=<commit basis>" for every committed
		// subject the binder weighed, empty when none.
		{Key: "committed_subjects", Type: FieldStringSlice, Presence: PresenceRequired},
		{Key: "model_anchor_kind", Type: FieldString, Presence: PresenceRequired},
		{Key: "named_expected_kind", Type: FieldString, Presence: PresenceRequired},
		{Key: "receipt_anchor_kind", Type: FieldString, Presence: PresenceRequired},
		{Key: "receipt_anchor_id", Type: FieldString, Presence: PresenceRequired},
		// Open: "<kind>:<canonical id>" tokens, empty lists when none.
		{Key: "caller_hint_ids", Type: FieldStringSlice, Presence: PresenceRequired},
		{Key: "proven_anchor_ids", Type: FieldStringSlice, Presence: PresenceRequired},
		{Key: "effective_kind", Type: FieldString, Presence: PresenceRequired},
		// This turn's read of the ownership source's checkpoint at the serving
		// epoch, taken before the first graph read that can prove an anchor and
		// whether or not answer reuse is enabled. not_attempted on an exit above
		// that point and on a reuse serve. What it acquired follows, in the same
		// form as the parent's.
		{Key: "freshness_acquisition", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: anchorBindingVocabulary("freshness_acquisition")},
		// Whether the binding's anchor kind (a redeemed anchor receipt, else an
		// admitted carried binding) replaced the model's on the reading every
		// stage read this turn; switch_off while the count switch is off.
		{Key: "bound_anchor_kind", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: anchorBindingVocabulary("bound_anchor_kind")},
		// What the binding carried into this turn's resolution: with the carry
		// switch on only an admitted binding injects its identity, and a
		// refused or absent one injects nothing; switch_off while the switch is
		// off (the ledger carries as before).
		{Key: "bound_anchor_carry", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: anchorBindingVocabulary("bound_anchor_carry")},
		{Key: "freshness_serving_epoch", Type: FieldInt, Presence: PresenceRequired},
		{Key: "freshness_ownership_digest", Type: FieldString, Presence: PresenceRequired},
		{Key: "to_state", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: anchorBindingVocabulary("to_state")},
		{Key: "to_kind", Type: FieldString, Presence: PresenceRequired},
		{Key: "to_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "proof", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: anchorBindingVocabulary("proof")},
		{Key: "reason", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: anchorBindingVocabulary("reason")},
		{Key: "origin_result_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "to_graph_epoch", Type: FieldInt, Presence: PresenceRequired},
		{Key: "contender_kind", Type: FieldString, Presence: PresenceRequired},
		{Key: "contender_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "to_proven_freshness_epoch", Type: FieldInt, Presence: PresenceRequired},
		{Key: "to_proven_freshness_digest", Type: FieldString, Presence: PresenceRequired},
		{Key: "policy_version", Type: FieldString, Presence: PresenceRequired},
		{Key: "to_proven_at", Type: FieldString, Presence: PresenceRequired},
		{Key: "witness", Type: FieldStringSlice, Presence: PresenceRequired},
		// The held binding's proven freshness against this turn's. unmoved means
		// ownership did not move between the two reads, never that the data is
		// fresh.
		{Key: "ownership_movement", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: anchorBindingVocabulary("ownership_movement")},
		{Key: "persisted", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: anchorBindingVocabulary("persisted")},
		{Key: "shadow_agreement", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: anchorBindingVocabulary("shadow_agreement")},
		{Key: "disagreement_field", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: anchorBindingVocabulary("disagreement_field")},
		{Key: "served_anchor_kind", Type: FieldString, Presence: PresenceRequired},
		{Key: "served_anchor_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "served_count_decision", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: anchorBindingVocabulary("served_count_decision")},
		{Key: "served_count_kind", Type: FieldString, Presence: PresenceRequired},
		{Key: "served_count_id", Type: FieldString, Presence: PresenceRequired},
		// The subject-substitution guard's decision for the turn: a contender
		// on a line whose guard fired is one the guard WITHHELD, never one the
		// turn failed to prove. not_evaluated on an exit above the guard.
		{Key: "substitution_guard", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: anchorBindingVocabulary("substitution_guard")},
		{Key: "request_id", Type: FieldString, Presence: PresenceConditional, Applicability: "written when the request context carries a request ID"},
	},
}

// anchorBindingVocabulary is the producer's closed vocabulary for key plus
// the emitter's fail-closed token for a value outside it.
func anchorBindingVocabulary(key string) []string {
	return append(contextfabric.AnchorBindingTransitionLineVocabulary(key), contextfabric.AnchorBindingUndeclaredToken)
}

// MCPHostedContextScope records the scope decision the hosted acr-mcp
// context_for_task tool takes for one call: a hosted process resolves the
// repository from the request alone and never from a workspace, so the only
// outcomes are an explicit repository, a refusal because none was given, and
// a refusal because the request asked for workspace-derived changed files.
// Counts and presence only, never a slug, path or file name.
var MCPHostedContextScope = Event{
	ID: "mcp.hosted_context_scope", Msg: "mcp hosted context scope", Level: LevelInfo,
	Multiplicity: MultiplicityZeroOrOnePerRequest, Attribution: []string{"tool", "scope_source"},
	BoundedAggregation: "one line per hosted context_for_task call that reaches scope resolution; a call whose arguments fail the request schema never reaches scope resolution and emits none",
	Fields: []Field{
		{Key: "tool", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"context_for_task"}},
		{Key: "scope_source", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"explicit_repository", "repository_missing", "changed_files_unsupported"}},
		{Key: "has_branch", Type: FieldBool, Presence: PresenceRequired},
		{Key: "has_commit", Type: FieldBool, Presence: PresenceRequired},
		{Key: "file_count", Type: FieldInt, Presence: PresenceRequired},
	},
}

// MCPElicitationOutcome records what find_subjects did with an ambiguous
// answer, what investigate_question did with a window phrase that reads as
// the previous calendar month and could mean the trailing 30 days (the tool
// value investigate_question_window), or what investigate_question did with a
// clarification_required answer (the tool value investigate_question_subject:
// asked to pick one subject candidate; on accept a second hosted call carries
// the pick). asked is true only when the client
// replied to the elicitation request (accept, decline or cancel); a session or
// transport error is no reply. For find_subjects: the user was asked and
// accepted or declined, the ask could not be made (no form capability, a hosted
// or newer-revision session, a client error, a timeout, a value outside the
// offered ids), or the answer was not eligible to be asked about (the page is
// not the whole set, or the match count is outside 2 to 25). For
// investigate_question_window, not_eligible means the ask rule was not met (the
// phrase does not follow for, over, during or within, or does not end its
// sentence, or the request carries a window, a receipt, a parent result or
// allow_clarification false). For investigate_question_subject, not_eligible
// means the hosted API did not prove the candidates are the whole set, the
// count is outside 2 to 25, or the request carries a parent result or a
// receipt. Counts only, never a subject id, label or name.
var MCPElicitationOutcome = Event{
	ID: "mcp.elicitation_outcome", Msg: "mcp elicitation outcome", Level: LevelInfo,
	Multiplicity: MultiplicityZeroOrOnePerRequest, Attribution: []string{"tool", "outcome"},
	BoundedAggregation: "one line per find_subjects call whose answer status is ambiguous, one line per investigate_question call whose question states one bare last month that the engine reads as the previous calendar month (outcome not_eligible when the ask rule is not met), and one line per investigate_question call whose first answer is clarification_required; any other call emits none",
	Fields: []Field{
		{Key: "tool", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"find_subjects", "investigate_question_window", "investigate_question_subject"}},
		{Key: "outcome", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"not_eligible", "unavailable", "declined", "accepted"}},
		{Key: "asked", Type: FieldBool, Presence: PresenceRequired},
		{Key: "offered", Type: FieldInt, Presence: PresenceRequired},
	},
}

// MCPTaskOutcome records what the hosted acr-mcp did with an
// investigate_question call whose request declares the MCP tasks extension
// (ACR_MCP_TASKS_ENABLED on): answered with a task, fell back to the
// synchronous answer because acr-api runs no accept-first investigations
// (stream_unavailable), ran synchronously because the call is not
// task-eligible (synthesis client, a refused or write-back argument set, the
// tool not given to the caller), answered the tool error acr-api returned
// for the create, or failed to build its task id (-32603, nothing created).
// budget_fields counts the budget fields the call supplied (0 to 4; 0 when
// the arguments were not decoded). Never an argument value, task id or
// subject.
var MCPTaskOutcome = Event{
	ID: "mcp.task_outcome", Msg: "mcp task outcome", Level: LevelInfo,
	Multiplicity: MultiplicityZeroOrOnePerRequest, Attribution: []string{"tool", "outcome"},
	BoundedAggregation: "one line per investigate_question tools/call that declares the tasks extension while tasks are on; any other call emits none",
	Fields: []Field{
		{Key: "tool", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"investigate_question"}},
		{Key: "outcome", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"task", "fallback_stream_unavailable", "sync_ineligible", "create_refused", "task_id_failed"}},
		{Key: "budget_fields", Type: FieldInt, Presence: PresenceRequired},
	},
}

// MCPSkillRequest records one MCP Skills extension request on either
// transport: a skills/list or skills/get call, or a resources/read of a skill
// file. outcome is served, or unknown for a skills/get of a URI no skill is
// served at and a skills/list with a cursor this server never issued. files
// counts the files the answer described (skills/list, skills/get) or returned
// (resources/read, always 1); 0 when unknown. Never a URI, skill name or file
// content. A process that serves no skill emits none.
var MCPSkillRequest = Event{
	ID: "mcp.skill_request", Msg: "mcp skill request", Level: LevelInfo,
	Multiplicity: MultiplicityZeroOrOnePerRequest, Attribution: []string{"method", "outcome"},
	BoundedAggregation: "one line per skills/list, skills/get or skill file resources/read; a process that serves no skill emits none",
	Fields: []Field{
		{Key: "transport", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: MCPTransportVocabulary()},
		{Key: "method", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"skills/list", "skills/get", "resources/read"}},
		{Key: "outcome", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"served", "unknown"}},
		{Key: "files", Type: FieldInt, Presence: PresenceRequired},
	},
}

// GraphCountCheckFinished is the Info line for one finished graph count
// check of one organization: its outcome (completed, cancelled by the check timeout or shutdown, failed with at least one count read error or one measurement it could not make, or unknown when a source's owned node counts cannot be compared yet), how many sources and kinds it compared, how many sources it could not compare, how many
// confirmed graph_below_source gaps it found, how many edge populations it compared, how many confirmed graph_edges_below_source gaps it found, how many relation types are not measured yet, and how many count reads failed.
// The Warn lines the check emits for a gap or a failed read stay as they are;
// this line is what makes a check that ran and found nothing observable.
var GraphCountCheckFinished = Event{
	ID:                 "projectionrun.graph_count_check_finished",
	Msg:                "context_fabric: projection graph count check finished",
	Level:              LevelInfo,
	Multiplicity:       MultiplicityZeroOrOnePerPass,
	Attribution:        []string{"org_id_hash", "instance"},
	BoundedAggregation: "at most one line per organization per projector instance per check interval (default 10 minutes), only when the check actually ran; an organization not due, a negative interval or a backend without counts emits none.",
	Fields: []Field{
		{Key: "org_id_hash", Type: FieldString, Presence: PresenceRequired},
		// instance is a random identifier of the projector process: replicas
		// each count their own passes, so a pass is unique per (org, instance).
		{Key: "instance", Type: FieldString, Presence: PresenceRequired},
		// pass is the organization's own 1-based check sequence in this process:
		// each interval's check is a distinct pass, so recurring checks of one
		// organization are told apart and a duplicate sequence is a defect.
		{Key: "pass", Type: FieldInt, Presence: PresenceRequired},
		// outcome "unknown" (CHAOS-12649): every read succeeded, and at least one
		// source's owned node counts could not be compared, because no walk from
		// zero has marked its owned nodes yet; sources_unknown counts them.
		{Key: "outcome", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"completed", "cancelled", "failed", "unknown"}},
		{Key: "sources_checked", Type: FieldInt, Presence: PresenceRequired},
		{Key: "sources_unknown", Type: FieldInt, Presence: PresenceRequired},
		{Key: "kinds_compared", Type: FieldInt, Presence: PresenceRequired},
		{Key: "gap_count", Type: FieldInt, Presence: PresenceRequired},
		// days_compared (CHAOS-12649) is the number of (kind, UTC day of the rows'
		// sync stamp) buckets whose source and graph counts were both read;
		// day_gap_count the confirmed graph_below_source_on_day gaps among them.
		{Key: "days_compared", Type: FieldInt, Presence: PresenceRequired},
		{Key: "day_gap_count", Type: FieldInt, Presence: PresenceRequired},
		// relations_compared is the number of edge populations (relation type
		// and arm) whose source and graph edge counts were both read;
		// edge_gap_count the confirmed graph_edges_below_source gaps among
		// them; relations_deferred the distinct relation types the sources
		// produce and do not measure yet, so a clean line says how much of the
		// edge set it covers.
		{Key: "relations_compared", Type: FieldInt, Presence: PresenceRequired},
		{Key: "edge_gap_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "relations_deferred", Type: FieldInt, Presence: PresenceRequired},
		{Key: "error_count", Type: FieldInt, Presence: PresenceRequired},
		{Key: "duration_ms", Type: FieldInt, Presence: PresenceRequired},
	},
}
