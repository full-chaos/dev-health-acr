package contextfabric

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	contractsv1 "github.com/full-chaos/dev-health-acr/internal/contracts/v1"
	"github.com/full-chaos/dev-health-acr/internal/storage"
)

// CanonicalFactRegistryVersion is the canonical-service version every
// CanonicalFactBundle this registry produces carries. Exported (CHAOS-3810
// codex round-1 P1) so hosted composition can stamp the SAME value on a
// terminal result, which reads no bundle and therefore has none to copy --
// see RuntimeAnswerSynthesizerOptions.CanonicalServiceVersion.
//
// BUMPED to v2 for CHAOS-4099 stage 2 (design doc §9's own activation
// precondition): activating the 3 ratified project-origin policies changes
// what this registry can answer for a project subject that previously
// pruned every capability. This value feeds VersionSet.CanonicalServiceVersion,
// which reuse_key_completeness_test.go's versionSetAuthorities table already
// classifies as a genuine ReuseKey.CanonicalServiceVersion member (not an
// excluded field) -- TestReuseKeyClassifiesEveryVersionSetField verifies
// that binding exists. Since ReuseKey participates in FindReusable's
// equality-scoped lookup, changing this value changes the key a
// pre-activation cached false_no_match result was stored under, so it can
// never be served for a post-activation request. No new test needed: the
// bump itself is what that already-generic reuse-key property exists to
// enforce.
const CanonicalFactRegistryVersion = "context-fabric-facts.v2"

// maxCanonicalFactsPerBundle bounds how many CanonicalFacts one
// CanonicalFactBundle may carry, across ALL providers that contributed to
// it (CHAOS-3755 adversarial review finding H7). The bundle becomes model
// input, so an unbounded one is both a cost and a prompt-size hazard.
//
// A request may name up to 64 fact requirements, so a purely per-provider
// limit still multiplies out; this is the ceiling on the total. It sits
// deliberately above any single provider's per-query limit so an ordinary
// multi-kind investigation is never truncated by it -- this is a backstop
// against pathological fanout, not a routine budget.
const maxCanonicalFactsPerBundle = 2000

// FactTableDeclarationsCappedLogMessage is the Info summary line written when a read's table declarations exceed the cap.
const FactTableDeclarationsCappedLogMessage = "context fabric fact table declarations capped"

// FactTableDeclarationRejectedLogMessage is the Warn line written when a read carries tables with a shape outside the vocabulary.
const FactTableDeclarationRejectedLogMessage = "context fabric fact table declaration rejected"

// FactTableRejectedInvalidShape is the one reason class of that line; it names no table content.
const FactTableRejectedInvalidShape = "invalid_shape"

// FactTableDeclarationsPerReadCap is the most table declaration lines one fact read writes: one per fact the merge could keep, the same cap the bundle applies. Tables over the cap are counted on one summary line, and tables with a shape outside the vocabulary on one Warn line.
const FactTableDeclarationsPerReadCap = maxCanonicalFactsPerBundle

// FactRole is declared in chaos4632_question_family_registry.go (S2,
// §3.1's family table) -- reused here verbatim rather than redeclared, per
// this design's own "declared once, consumed later" convention:
// FactCapability.SubjectRoles below is the CHAOS-4633 consumer S2 already
// anticipated.

// ObservationKey identifies the observation a fact kind's read is a PROXY
// for, at one subject kind -- the ruling's own vocabulary ("two fact kinds
// backed by one observation are one source; the registry declares the
// observation key so the evaluator can tell"). It is a plain hand-authored
// string, not a closed vocabulary Validate checks membership against the
// way AnswerObligation or FactTableShape are: the only property a
// comparison needs from it is equality, so its value is a MNEMONIC chosen
// for review legibility, deliberately NOT the ops-side table's own name --
// devhealthfacts already owns one declared list of physical table names
// (devhealthschema.ProductionColumns), and a second file naming several of
// those same names as literals would read as a rival declaration of the
// physical schema. The table each mnemonic actually stands for is named in
// prose, at the declaration site (devhealthfacts' factKindObservationKey),
// never repeated here as a second machine-readable copy.
type ObservationKey string

type FactCapability struct {
	Kind                  FactKind
	Name                  string
	Version               string
	SupportedSubjectKinds []SubjectKind
	AllowedParameters     []string
	RequiresEvidence      bool
	Timeout               time.Duration
	// Dimension is CHAOS-4468's deliverable 2, verbatim: every registered
	// FactKind declares which of the nine canonical HealthDimension values
	// (chaos4632_question_family_registry.go) it speaks to. A new FactKind
	// registered without one fails Validate, and therefore CI -- see
	// TestFactCapabilityWithoutDimensionFailsRegistration.
	Dimension HealthDimension
	// SubjectRoles declares whether this capability answers for a subject,
	// a cohort member, or a group (see FactRole's doc comment). Every
	// devhealthfacts provider today declares exactly {FactRoleSubject}.
	SubjectRoles []FactRole
	// Tables declares which CHAOS-4633 FactTableShape(s) this capability
	// can emit, PER SUBJECT KIND -- never one global list. MetricsProvider
	// is the canonical reason: it declares repository+team+project
	// (metrics.go:149-153) but emits a time_series (daily_metrics) only on
	// the repository path, a plain breakdown for a project rollup, and no
	// table at all for a team scalar read. A global list would either
	// falsely admit a team metrics trend or falsely refuse a repository
	// one. A subject kind with no entry -- or an entry with a nil/empty
	// shape list -- means "this capability answers for that subject kind
	// but never emits a declared table for it" (e.g. FactStatus, which
	// only ever emits scalars).
	Tables map[SubjectKind][]FactTableShape
	// Obligations declares which AnswerObligations this capability's facts
	// can SERVE, PER SUBJECT KIND. It sits beside Dimension and Tables
	// because it is the same kind of statement: a property of the
	// producer, declared by the producer, never inferred from outside.
	//
	// WHY A DECLARATION RATHER THAN A HAND-WRITTEN SEED. The frozen design
	// carried an obligation -> FactKind seed (state -> status,
	// count -> landscape, ...) chosen from obligation NAMES. Executed
	// against this registry it derived 22 empty requirement cells over the
	// four acceptance questions and the composed cases -- `state` empty on
	// all thirteen frames, because `status` is served for work_item only
	// (workitems.go). The seed was written by reasoning about what an
	// obligation SOUNDS like; only the producer knows what its facts
	// actually establish. So the direction is inverted here: producers
	// declare, and the seed is GENERATED by inverting the declarations
	// (GenerateObligationSeed). A hand-written seed cannot be kept true as
	// producers change; a generated one is wrong only where a declaration
	// is wrong, and a declaration is reviewed next to the query backing it.
	//
	// WHY PER SUBJECT KIND, AND THIS WAS MEASURED RATHER THAN CHOSEN. The
	// first implementation of this field was a flat []AnswerObligation,
	// which is what the design's own sketch named. Run against the
	// CHAOS-4347 parity property it diverged in exactly three cells, in
	// one direction (always an extra kind, never a missing one):
	//
	//	state@team        extra: metrics
	//	state@project     extra: metrics
	//	state@repository  extra: flow
	//
	// Both producers legitimately serve `state` for SOME of their subject
	// kinds and not others -- metrics.go's daily series is a repository
	// state reading but a team rollup it never emits a table for, and
	// flow.go is the reverse. A flat list cannot express that, and no
	// global shape rule recovers it either: requiring a declared table for
	// `state` would still admit metrics@project, which the composition
	// excludes. The obligation a producer serves is a joint property of
	// the producer AND the subject kind, so the declaration is keyed the
	// same way Tables already is.
	//
	// A subject kind with no entry -- or an empty list -- means this
	// capability answers for that subject kind without serving any answer
	// obligation directly. That is true of the substrate producers, whose
	// facts make other producers' facts believable rather than answering
	// an obligation of their own. It is a declaration, not an omission:
	// devhealthfacts' own registry test requires every registered kind to
	// carry an entry, so a new provider cannot reach the registry without
	// someone deciding this.
	Obligations map[SubjectKind][]AnswerObligation
	// ObservationKey declares which observation(s) this capability's facts
	// are a PROXY for, PER SUBJECT KIND -- never flat. It sits beside
	// Dimension, Tables and Obligations for the same reason: a property of
	// the producer, declared by the producer, never inferred from outside.
	// The ruling it implements: "two fact kinds backed by one observation
	// are one source; the registry declares the observation key so the
	// evaluator can tell." Declaring this is commit 1's whole job -- USING
	// it to deduplicate a fact-kind count is the evaluator's, and nothing
	// outside this registry reads the field yet.
	//
	// WHY PER SUBJECT KIND, AND THIS WAS MEASURED RATHER THAN CHOSEN, THE
	// SAME WAY Obligations' OWN KEYING WAS. `health` and `metrics` share one
	// backing table (repo_metrics_daily) at subject kind repository --
	// health's compounding_risk_daily is built from it there -- but at team
	// and project they are genuinely independent: health's team/project
	// reading comes from compounding_risk_daily itself, metrics' from
	// team_metrics_daily, and neither is built from the other at those
	// subject kinds. A flat per-kind key would collapse health and metrics
	// at team and project exactly as falsely as Obligations' own flattening
	// collapsed `state` onto subject kinds a producer never emits a table
	// for (see that field's doc comment).
	//
	// WHY THE VALUE IS A LIST, NOT A SINGLE KEY, AND THIS TOO WAS MEASURED.
	// `operational_deficiencies` (team only) is one-hop built from THREE
	// separate, mutually-independent tables at once: health's
	// compounding_risk_daily, flow's work_item_metrics_daily, and metrics'
	// team_metrics_daily. A scalar key could tie operational_deficiencies to
	// only one of those three without falsely implying the other two are
	// also the same observation as EACH OTHER (they are not -- none of
	// health, flow or metrics is built from another). A list lets
	// operational_deficiencies@team carry all three keys as three
	// independent partnerships; "same observation at a subject kind" is
	// then "the two capabilities' key lists intersect there", which does
	// NOT imply transitivity across the whole set -- the exact shape the
	// design doc's own known-limit section requires (a scalar equivalence
	// class cannot represent partial overlap; a shared list can, because
	// intersecting is not transitive the way equality is).
	//
	// A subject kind with no entry -- or an empty/nil list -- means this
	// capability's read at that subject kind shares no declared observation
	// with any other registered capability. That is the overwhelmingly
	// common, correct answer: only five pairings are declared today (see
	// factKindObservationKey), against every other (kind, subject kind)
	// cell any registered provider serves.
	ObservationKey map[SubjectKind][]ObservationKey
	// EstimatedItems is a plan-time budget input (design doc §6.3): a
	// rough per-subject row/item count this capability's read is expected
	// to return, so a plan can size a read BEFORE running it. Zero means
	// "no estimate declared" (most single-row-per-subject scalar
	// capabilities); a tabular capability declares its typical row count.
	EstimatedItems int
	// Fields declares every scalar field and table column a fact of this
	// kind may carry, with its type and whether it names another subject
	// (CHAOS-7073; fact_declarations.go). Empty = the kind is not served by
	// the direct read tools.
	Fields []FactFieldDeclaration
}

func (c FactCapability) Validate() error {
	if !validFactCapabilityKind(c.Kind) || strings.TrimSpace(c.Name) == "" || strings.TrimSpace(c.Name) != c.Name || strings.TrimSpace(c.Version) == "" || strings.TrimSpace(c.Version) != c.Version {
		return fmt.Errorf("fact capability identity is invalid")
	}
	if len(c.SupportedSubjectKinds) == 0 || len(c.SupportedSubjectKinds) > 32 || !uniqueSubjectKinds(c.SupportedSubjectKinds) {
		return fmt.Errorf("fact capability subject kinds are invalid")
	}
	if len(c.AllowedParameters) > 32 || !uniqueBoundedParameters(c.AllowedParameters) {
		return fmt.Errorf("fact capability parameters are invalid")
	}
	if err := validateFieldDeclarations(c); err != nil {
		return err
	}
	if c.Timeout < 0 {
		return fmt.Errorf("fact capability timeout must not be negative")
	}
	if !ValidHealthDimension(c.Dimension) {
		return fmt.Errorf("fact capability %q must declare a valid dimension (CHAOS-4468)", c.Kind)
	}
	if len(c.SubjectRoles) == 0 || len(c.SubjectRoles) > 3 {
		return fmt.Errorf("fact capability %q must declare between 1 and 3 subject roles", c.Kind)
	}
	seenRoles := make(map[FactRole]bool, len(c.SubjectRoles))
	for _, role := range c.SubjectRoles {
		if !validFactRole(role) {
			return fmt.Errorf("fact capability %q declares an invalid subject role", c.Kind)
		}
		if seenRoles[role] {
			return fmt.Errorf("fact capability %q declares subject role %q more than once", c.Kind, role)
		}
		seenRoles[role] = true
	}
	if len(c.Tables) > 32 {
		return fmt.Errorf("fact capability %q declares too many table entries", c.Kind)
	}
	supported := make(map[SubjectKind]bool, len(c.SupportedSubjectKinds))
	for _, kind := range c.SupportedSubjectKinds {
		supported[kind] = true
	}
	for subjectKind, shapes := range c.Tables {
		if !supported[subjectKind] {
			return fmt.Errorf("fact capability %q declares a table for unsupported subject kind %q", c.Kind, subjectKind)
		}
		if len(shapes) > 8 {
			return fmt.Errorf("fact capability %q declares too many table shapes for subject kind %q", c.Kind, subjectKind)
		}
		seenShapes := make(map[FactTableShape]bool, len(shapes))
		for _, shape := range shapes {
			if !validFactTableShape(shape) {
				return fmt.Errorf("fact capability %q declares an invalid table shape for subject kind %q", c.Kind, subjectKind)
			}
			if seenShapes[shape] {
				return fmt.Errorf("fact capability %q declares table shape %q more than once for subject kind %q", c.Kind, shape, subjectKind)
			}
			seenShapes[shape] = true
		}
	}
	if len(c.Obligations) > 32 {
		return fmt.Errorf("fact capability %q declares too many obligation entries", c.Kind)
	}
	for subjectKind, obligations := range c.Obligations {
		// Same rule Tables already enforces: a capability may not declare
		// anything for a subject kind it does not serve. Without it a
		// declaration can silently describe a subject kind the producer
		// was never asked about, and the generated seed would carry a cell
		// no read can ever fill.
		if !supported[subjectKind] {
			return fmt.Errorf("fact capability %q declares obligations for unsupported subject kind %q", c.Kind, subjectKind)
		}
		if len(obligations) > AnswerObligationCount {
			return fmt.Errorf("fact capability %q declares more obligations for subject kind %q than the vocabulary has members", c.Kind, subjectKind)
		}
		seenObligations := make(map[AnswerObligation]bool, len(obligations))
		for _, obligation := range obligations {
			if !ValidAnswerObligation(obligation) {
				return fmt.Errorf("fact capability %q declares an obligation outside the closed vocabulary for subject kind %q", c.Kind, subjectKind)
			}
			if seenObligations[obligation] {
				return fmt.Errorf("fact capability %q declares obligation %q more than once for subject kind %q", c.Kind, obligation, subjectKind)
			}
			seenObligations[obligation] = true
			// A producer may only declare obligations it can serve BY
			// BEING READ. `ranking` and `count` are COMPUTED (§13.2.3): a
			// named server step over already-read facts or over the
			// resolved set, with no FactKinds of their own. Letting a
			// provider declare one would recreate the exact mis-typing
			// that made BAR Q2's `ranking` derive the empty set -- the
			// frozen rule modelled both as reads needing a table shape no
			// producer declares. `evidence` and `coverage` are
			// answer-contract obligations and read nothing.
			kind, known := KindOfObligation(obligation)
			if !known || kind != ObligationKindRead {
				return fmt.Errorf("fact capability %q declares obligation %q for subject kind %q, which is %q rather than a read obligation: only read obligations are served by a producer", c.Kind, obligation, subjectKind, kind)
			}
		}
	}
	for subjectKind := range c.ObservationKey {
		// Same rule Tables and Obligations already enforce: a capability may
		// not declare an observation key for a subject kind it does not
		// serve. Without it, a declaration could describe a subject-kind
		// pairing no read can ever produce, and the evaluator (commit 2)
		// would have no way to tell that apart from a real one.
		if !supported[subjectKind] {
			return fmt.Errorf("fact capability %q declares an observation key for unsupported subject kind %q", c.Kind, subjectKind)
		}
		// AN EMPTY KEY IS NOT A KEY, and it must be refused HERE rather than
		// absorbed downstream. dedupeObservationKeys drops the empty string, so
		// a cell declaring one behaves exactly as an UNKEYED cell while reading,
		// to whoever edits this registry, like a declared pairing -- the worst
		// combination: it looks like coverage and provides none. The
		// enumerated-surface test in devhealthfacts already fails CI on it, but
		// a guard that only CI enforces is not a guard on the registry; this
		// makes the two authorities agree.
		for _, key := range c.ObservationKey[subjectKind] {
			if strings.TrimSpace(string(key)) == "" {
				return fmt.Errorf("fact capability %q declares an empty observation key for subject kind %q", c.Kind, subjectKind)
			}
		}
	}
	if c.EstimatedItems < 0 {
		return fmt.Errorf("fact capability %q estimated items must not be negative", c.Kind)
	}
	return nil
}

type FactQuery struct {
	Kind                     FactKind
	Subjects                 []SubjectRef
	Cohort                   *Cohort
	Time                     TimeContext
	TimeEndExclusive         bool
	RequestedRepositoryScope []string
	Parameters               map[string]string
}

type FactProviderResult struct {
	// RequestNote is a sentence true of the request as a whole (a count of
	// requested subjects in some state). It joins the kind's coverage reason
	// and is never copied onto a subject's own coverage row.
	RequestNote string
	// SubjectReasons are reasons true of one subject, keyed by FactSubjectKey.
	SubjectReasons map[string]string
	// NotApplicableSubjects are subjects the kind does not apply to for a
	// reason that holds of that subject alone, keyed by FactSubjectKey.
	NotApplicableSubjects map[string]struct{}
	Facts                 []CanonicalFact
	State                 SourceState
	ObservedAt            *time.Time
	Watermark             string
	Reason                string
	Version               string
	Truncated             bool
	// TruncationSubjectLocal says every truncation reason of this result is a
	// cut already disclosed on the facts that lost rows, which carry their own
	// source state. The kind still reads truncated; a reader that answers per
	// subject can read the rest as complete. The registry drops the flag when
	// it adds a truncation of its own.
	TruncationSubjectLocal bool
	// Grain is the temporal precision THIS provider answered at
	// (CHAOS-3781 round-1 F1). It exists because the providers are not
	// uniform: a daily rollup can only speak for a day, while a provider
	// deriving state from an immutable event timestamp answers at the
	// exact requested instant.
	//
	// Composing one answer-level grain from a single assumption was
	// observably wrong -- a pull request merged at 14:00Z, serialized
	// under a day grain, reads as though the answer only knew about
	// midnight. Each provider now reports its own, and the engine takes
	// the COARSEST among those that actually contributed.
	//
	// Empty means the provider did not answer on a temporal axis (the
	// current axis, or a degradation), and contributes nothing to the
	// composed grain.
	Grain TemporalGrain
	// OmittedCount is how many rows the provider DROPPED rather than
	// reported -- today, rows whose source value could not be represented
	// (CHAOS-3781 round-4 R4-2).
	//
	// It exists because omitting a row while reporting complete coverage
	// is a measurement that fails toward "fine": the answer looks whole,
	// the caller has no way to know something was withheld, and the
	// omission is invisible precisely when it matters. A count above zero
	// makes the result Truncated, which the existing vocabulary already
	// defines as "fewer rows than exist" and which degrades coverage to
	// partial while KEEPING the rows that were fine.
	OmittedCount int
	// EvaluatedSubjects lists the subjects the producer can show its
	// evaluation covered in the read window even though it returned no
	// fact for them: a measured "nothing found", as distinct from a
	// subject the producer never evaluated. Only honoured on an available
	// result; every entry must belong to the queried subjects.
	EvaluatedSubjects []SubjectRef
	// Evaluation is the coverage evidence behind EvaluatedSubjects, carried
	// to the fact-read trace.
	Evaluation *FactEvaluationCoverage
}

// FactEvaluationCoverage summarises how many queried subjects a producer's
// evaluation covered, was stale for, or never reached. RulesEvaluated and
// LatestWindowEnd describe the freshest covering evaluation seen.
type FactEvaluationCoverage struct {
	Covered             int
	Fired               int
	Stale               int
	BeforeRange         int
	NeverEvaluated      int
	RulesEvaluated      int
	LatestWindowEnd     string
	FreshnessWindowDays int
	// Withheld is set when the fact read was capped, so no subject could be
	// shown to have zero findings.
	Withheld bool
	// Members is the state of every requested subject, decided per subject.
	Members []FactEvaluationMember
}

// FactEvaluationMember is one requested subject's evaluation state.
type FactEvaluationMember struct {
	Subject SubjectRef
	State   string
}

type FactProvider interface {
	Capability() FactCapability
	ReadFacts(context.Context, storage.Principal, FactQuery) (FactProviderResult, error)
}

// FactPrerequisiteLoader is implemented by a provider whose read depends on a
// cached prerequisite that is loaded cold once and is bounded on its own. The
// registry runs it BEFORE the capability's clock starts, so a cold load never
// spends the capability budget. The returned context carries what the load
// resolved, and the provider's read runs on it, so the read uses the loaded
// prerequisite and never loads it again inside the clock. Its error is not
// served: the loader logs it once, and the provider's own read keeps its
// failure paths. A decorator over a provider must forward this method (the
// registry reaches it only through the registered value).
type FactPrerequisiteLoader interface {
	LoadPrerequisites(context.Context, storage.Principal, FactQuery) (context.Context, error)
}

// FactReadMemoryLimitReason is the Reason of a read the server stopped at a
// memory limit (ClickHouse code 241): the kind's read is served as stopped at
// its memory limit, not as a generic failure (CHAOS-13003).
const FactReadMemoryLimitReason = "canonical fact read stopped at the memory limit"

// clickHouseTimeoutExceededCode (TIMEOUT_EXCEEDED) and clickHouseBytesToReadCode
// (TOO_MANY_BYTES) are the server codes a failed read is served by.
const (
	clickHouseTimeoutExceededCode int32 = 159
	clickHouseBytesToReadCode     int32 = 307
)

// factReadTimedOutReason is the registry's own wording of a provider read that
// ran past its deadline; classifyFactReadError turns it into the served sentence.
const factReadTimedOutReason = "canonical fact capability timed out"

// FactReadFailureClass is the closed class of a failed fact read. It is what
// the read-failed log line carries in place of the reason text, so a provider's
// own wording never reaches a log line.
type FactReadFailureClass string

const (
	FactReadFailureTimedOut             FactReadFailureClass = "timed_out"
	FactReadFailureResultRejected       FactReadFailureClass = "result_rejected"
	FactReadFailureBudgetExceeded       FactReadFailureClass = "budget_exceeded"
	FactReadFailureContended            FactReadFailureClass = "contended"
	FactReadFailureReadFailed           FactReadFailureClass = "read_failed"
	FactReadFailureOrganizationRequired FactReadFailureClass = "organization_required"
	// FactReadFailureUnclassified is a FactReadFailure whose provider set no class.
	FactReadFailureUnclassified FactReadFailureClass = "unclassified"
	// FactReadFailureNotTyped is a failed read whose error is not a FactReadFailure.
	FactReadFailureNotTyped FactReadFailureClass = "none"
)

// FactReadFailureClassVocabulary is the closed set of classes the read-failed line carries.
func FactReadFailureClassVocabulary() []string {
	return []string{
		string(FactReadFailureTimedOut), string(FactReadFailureResultRejected), string(FactReadFailureBudgetExceeded),
		string(FactReadFailureContended), string(FactReadFailureReadFailed), string(FactReadFailureOrganizationRequired),
		string(FactReadFailureUnclassified), string(FactReadFailureNotTyped),
	}
}

func knownFactReadFailureClass(class FactReadFailureClass) bool {
	for _, member := range FactReadFailureClassVocabulary() {
		if member == string(class) && class != FactReadFailureNotTyped {
			return true
		}
	}
	return false
}

type FactReadFailure struct {
	State  SourceState
	Reason string
	// Class is the closed class of the failure; the log line carries it, never Reason.
	Class FactReadFailureClass
	// Cause is the error the read failed with. It is for logs and tests only:
	// Error() returns Reason alone, so a served answer never carries it.
	Cause error
	// FixedScope marks a failure of a statement that reads the whole
	// organization (or the caller's whole grant): the request's window and
	// subject do not bound it, so no advice to narrow them is true.
	FixedScope bool
	// SourceCode is the numeric ClickHouse exception code of Cause, 0 when it
	// carries none. The read-failed log line carries it as clickhouse_code.
	SourceCode int32
	// RequestNote is a sentence true of the request whether or not this read
	// succeeded (ownership of the requested teams); the ledger keeps it.
	RequestNote string
}

// Unwrap exposes Cause to errors.Is / errors.As.
func (e *FactReadFailure) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

func (e *FactReadFailure) Error() string {
	if e == nil || strings.TrimSpace(e.Reason) == "" {
		return "canonical fact read failed"
	}
	return e.Reason
}

type FactRegistryOptions struct {
	DefaultTimeout time.Duration
	Now            func() time.Time
	// ScopeExpander (CHAOS-4099) performs the typed graph traversal that
	// derives read subjects a root subject does not directly own. nil --
	// the stage-1 default and every existing caller -- means every
	// expansion policy resolves to policy_unavailable and is DISCLOSED,
	// which is a strict improvement on the silent false prune it replaces
	// but reads no new facts. See FactScopeExpander.
	ScopeExpander FactScopeExpander
	// ScopePolicies overrides the scope resolver's requirement/origin ->
	// rule table. nil (every production caller) means the resolver uses the
	// package's production table (factScopePolicies in fact_scope.go). A
	// test that needs a narrow or altered table passes it here rather than
	// reassigning the package global, which a t.Parallel reader elsewhere in
	// the package could observe mid-mutation (the CHAOS-5405 race).
	ScopePolicies map[FactKind]map[SubjectKind]factScopePolicyRule
	// Logger (CHAOS-4521) receives one closed-vocabulary decision-basis
	// record per PLANNED capability -- see FactCapabilityRegistry.recordFactRead.
	//
	// nil falls back to slog.Default(), which is correct for a test but
	// WRONG in production: slog.Default() ignores ACR_LOG_LEVEL and the
	// configured handler, so the hosted runtime passes its own
	// request.options.Logger, the same reasoning open.go already records
	// for falkorgraph.SlogTelemetry.
	Logger *slog.Logger
	// ReadFanout bounds how many provider reads of one ReadFacts call run at
	// the same time. 0 means FactReadFanout; a larger value is clamped to
	// FactReadFanout; 1 reads one provider at a time.
	ReadFanout int
}

// FactReadFanout is the most provider reads one ReadFacts call runs at once.
// Every read keeps its own statement memory cap, so a turn holds at most this
// many caps on the server.
const FactReadFanout = 4

type registeredFactProvider struct {
	capability FactCapability
	provider   FactProvider
}

type FactCapabilityRegistry struct {
	providers      map[FactKind]registeredFactProvider
	defaultTimeout time.Duration
	now            func() time.Time
	scopeResolver  *FactReadScopeResolver
	logger         *slog.Logger
	readFanout     int
}

// ValidateObservationCoverBound refuses a registry whose declared observation
// keys would push the exact cover solve past its bound at any subject kind.
//
// THE BOUND IS ON KEYED KINDS PER SUBJECT KIND, not on the registry's size: the
// solve is a bitmask DP over the keyed kinds that share a subject kind, so that
// is the number that must stay inside observationCoverKindGuard.
//
// It refuses at CONSTRUCTION because the alternative is worse than a hard
// failure. Past the bound the counter must fall back, every approximation to
// minimum set cover is an upper bound, and an over-count reports more distinct
// sources than exist -- silently, in the direction this whole mechanism was
// built to remove. A registry that grows past the bound is a design decision
// someone must take deliberately, not a runtime condition to degrade through.
//
// It counts DISTINCT kinds, not capability entries, because the solve does: the
// counter dedupes served kinds before it takes the cover, so a kind listed twice
// is one bit in the DP. Counting entries would refuse a declaration the solve
// handles exactly. The registry constructor refuses a duplicate kind before it
// gets here, but this function is exported and must hold its own contract.
func ValidateObservationCoverBound(capabilities []FactCapability) error {
	keyedPerSubject := map[SubjectKind]map[FactKind]struct{}{}
	for _, capability := range capabilities {
		for subjectKind, keys := range capability.ObservationKey {
			if len(dedupeObservationKeys(keys)) == 0 {
				continue
			}
			if keyedPerSubject[subjectKind] == nil {
				keyedPerSubject[subjectKind] = map[FactKind]struct{}{}
			}
			keyedPerSubject[subjectKind][capability.Kind] = struct{}{}
		}
	}
	for subjectKind, kinds := range keyedPerSubject {
		keyed := len(kinds)
		if keyed > observationCoverKindGuard {
			return fmt.Errorf(
				"fact registry declares %d observation-keyed fact kinds at subject kind %q, above the exact cover solve's bound of %d: raise the bound deliberately or split the subject kind, never let the counter fall back to an over-count",
				keyed, subjectKind, observationCoverKindGuard)
		}
	}
	return nil
}

func NewFactCapabilityRegistry(providers []FactProvider, options FactRegistryOptions) (*FactCapabilityRegistry, error) {
	if options.DefaultTimeout <= 0 {
		options.DefaultTimeout = 5 * time.Second
	}
	if options.Now == nil {
		options.Now = time.Now
	}
	if options.Logger == nil {
		options.Logger = slog.Default()
	}
	registry := &FactCapabilityRegistry{
		logger:         options.Logger,
		providers:      make(map[FactKind]registeredFactProvider, len(providers)),
		defaultTimeout: options.DefaultTimeout,
		readFanout:     clampFactReadFanout(options.ReadFanout),
		now:            options.Now,
		// ALWAYS constructed, never left nil. A nil resolver would make
		// "was scope resolved?" a second thing every call site has to check,
		// and the check that gets forgotten is the one that reintroduces the
		// silent prune. A resolver with no expander is a complete, correct
		// resolver -- it answers policy_unavailable.
		scopeResolver: NewFactReadScopeResolverWithPolicies(options.ScopeExpander, options.ScopePolicies),
	}
	registry.scopeResolver.fanout = registry.readFanout
	for _, provider := range providers {
		if provider == nil {
			return nil, errors.New("fact provider must not be nil")
		}
		capability := provider.Capability()
		if err := capability.Validate(); err != nil {
			return nil, fmt.Errorf("fact capability: %w", err)
		}
		if _, exists := registry.providers[capability.Kind]; exists {
			return nil, fmt.Errorf("duplicate fact capability %q", capability.Kind)
		}
		// Copied, not aliased: capabilityIndex reads registry.providers
		// directly and feeds ReadFacts's parameter allowlist and
		// subject-kind checks, so a provider mutating any of its own
		// slices/maps after registration would change a live decision.
		capability.SupportedSubjectKinds = copyProviderSlice(capability.SupportedSubjectKinds)
		capability.AllowedParameters = copyProviderSlice(capability.AllowedParameters)
		capability.SubjectRoles = copyProviderSlice(capability.SubjectRoles)
		capability.Tables = copyTableDeclarations(capability.Tables)
		capability.Obligations = copyObligationDeclarations(capability.Obligations)
		// The observation-key declaration is the same shape of map and has a
		// live consumer of its own: ObservationKeyAssignment feeds every
		// threshold comparison, and the construction bound below is checked
		// once, here. Aliased, a provider mutating its own map after
		// registration would change the counted observations -- and could
		// push a subject kind past the bound that was already checked.
		capability.ObservationKey = copyObservationKeyDeclarations(capability.ObservationKey)
		capability.Fields = copyFieldDeclarations(capability.Fields)
		registry.providers[capability.Kind] = registeredFactProvider{capability: capability, provider: provider}
	}
	// The exact-cover bound is a property of the WHOLE declaration set, so it
	// is checked once here rather than per capability: no single capability can
	// know how many others key the same subject kind.
	accepted := make([]FactCapability, 0, len(registry.providers))
	for _, registered := range registry.providers {
		accepted = append(accepted, registered.capability)
	}
	if err := ValidateObservationCoverBound(accepted); err != nil {
		return nil, err
	}
	return registry, nil
}

// copyProviderSlice returns an independent copy of values, preserving nil
// (a nil field a provider never set stays nil after the copy, matching the
// nil-preserving contract copyTableDeclarations/copyObligationDeclarations
// already keep below -- unlike cloneSlice in model_runtime.go, which always
// returns non-nil for a different validator's requirements and would
// change FactCapability's nil-vs-empty semantics here).
func copyProviderSlice[T any](values []T) []T {
	if values == nil {
		return nil
	}
	return append([]T(nil), values...)
}

// copyTableDeclarations and copyObligationDeclarations deep-copy the two
// map-valued declaration fields: the map AND each value slice, since
// copying only the map would still let a caller's append or sort reach the
// registry's own slice.
func copyTableDeclarations(tables map[SubjectKind][]FactTableShape) map[SubjectKind][]FactTableShape {
	if tables == nil {
		return nil
	}
	out := make(map[SubjectKind][]FactTableShape, len(tables))
	for subject, shapes := range tables {
		out[subject] = append([]FactTableShape(nil), shapes...)
	}
	return out
}

func copyObligationDeclarations(obligations map[SubjectKind][]AnswerObligation) map[SubjectKind][]AnswerObligation {
	if obligations == nil {
		return nil
	}
	out := make(map[SubjectKind][]AnswerObligation, len(obligations))
	for subject, declared := range obligations {
		out[subject] = append([]AnswerObligation(nil), declared...)
	}
	return out
}

// copyObservationKeyDeclarations is copyObligationDeclarations' twin for the
// third map-valued declaration field, kept for the identical reason: a
// struct copy shares the backing map, so a caller writing through
// capability.ObservationKey would otherwise mutate the registry's own
// declaration for every later caller.
func copyObservationKeyDeclarations(keys map[SubjectKind][]ObservationKey) map[SubjectKind][]ObservationKey {
	if keys == nil {
		return nil
	}
	out := make(map[SubjectKind][]ObservationKey, len(keys))
	for subject, declared := range keys {
		out[subject] = append([]ObservationKey(nil), declared...)
	}
	return out
}

func (r *FactCapabilityRegistry) Capabilities() []FactCapability {
	if r == nil {
		return nil
	}
	capabilities := make([]FactCapability, 0, len(r.providers))
	for _, registered := range r.providers {
		capability := registered.capability
		capability.SupportedSubjectKinds = copyProviderSlice(capability.SupportedSubjectKinds)
		capability.AllowedParameters = copyProviderSlice(capability.AllowedParameters)
		// SubjectRoles gets the same defence (round-3 class-sweep): the
		// registry's own field is now an independent copy as of
		// registration above, but Capabilities() had never copied it
		// either, on the way IN or the way OUT -- callers of Capabilities()
		// could reach the registry's storage the same way a mutating
		// provider used to.
		capability.SubjectRoles = copyProviderSlice(capability.SubjectRoles)
		// The MAP fields need the same defence the slice fields above
		// already get, and for a sharper reason: a struct copy duplicates
		// the header but shares the backing map, so a caller writing
		// through capability.Tables or capability.Obligations mutates the
		// REGISTRY's own declaration for every later caller -- and the
		// resulting failure surfaces wherever that declaration is next
		// read, never here.
		//
		// Tables carried this hazard before this change and had no
		// reachable caller exploiting it. Obligations would have doubled
		// it, so both are copied rather than only the new one: leaving the
		// sibling map aliased next to a defended one is an invitation to
		// read the asymmetry as intent.
		capability.Tables = copyTableDeclarations(capability.Tables)
		capability.Obligations = copyObligationDeclarations(capability.Obligations)
		capability.ObservationKey = copyObservationKeyDeclarations(capability.ObservationKey)
		capability.Fields = copyFieldDeclarations(capability.Fields)
		capabilities = append(capabilities, capability)
	}
	sort.Slice(capabilities, func(i, j int) bool { return factKindOrder(capabilities[i].Kind) < factKindOrder(capabilities[j].Kind) })
	return capabilities
}

// ObservationKeyDeclarer exposes a SNAPSHOT of the registry's per-capability
// ObservationKey declarations, captured once per evaluation -- see
// observationKeyAssignment's own doc comment (observation_cover.go) for why a
// snapshot rather than a live handle.
//
// AN EXPLICITLY-WIRED FIELD, never a type assertion -- the same discipline
// RequirementDeriver documents (requirement_telemetry.go): an optional
// dependency reached by type assertion failed every assertion once already
// and the whole signal disappeared with tests passing throughout.
// *FactCapabilityRegistry implements it, and hosted/open.go wires the SAME
// registry instance it already wires as Requirements and Facts.
type ObservationKeyDeclarer interface {
	// ObservationKeyAssignment returns the current declarations, keyed by
	// fact kind then subject kind. The caller holds the returned value for
	// one whole evaluation or holds nothing -- reading it again mid-evaluation
	// would let an operand judged against one registry state be compared
	// against another, which is exactly what a snapshot exists to forbid.
	ObservationKeyAssignment() observationKeyAssignment
}

// ObservationKeyAssignment implements ObservationKeyDeclarer against the
// registry's own declarations.
//
// Built from Capabilities(), never from r.providers directly, because
// Capabilities() already deep-copies every map-valued field (including
// ObservationKey itself, via copyObservationKeyDeclarations) -- so the
// returned assignment shares no backing map with the registry's own state
// and a caller mutating it can never corrupt a later read.
func (r *FactCapabilityRegistry) ObservationKeyAssignment() observationKeyAssignment {
	if r == nil {
		return nil
	}
	capabilities := r.Capabilities()
	assignment := make(observationKeyAssignment, len(capabilities))
	for _, capability := range capabilities {
		if len(capability.ObservationKey) == 0 {
			continue
		}
		assignment[capability.Kind] = capability.ObservationKey
	}
	return assignment
}

// capabilityIndex exposes the registered capabilities to the fact planner
// keyed by kind. It returns the declared FactCapability values directly
// rather than the registeredFactProvider wrappers, so the planner can only
// read what a provider DECLARES about itself and can never reach the
// provider to call it -- planning stays pure by construction.
func (r *FactCapabilityRegistry) capabilityIndex() map[FactKind]FactCapability {
	index := make(map[FactKind]FactCapability, len(r.providers))
	for kind, registered := range r.providers {
		index[kind] = registered.capability
	}
	return index
}

func (r *FactCapabilityRegistry) ReadFacts(ctx context.Context, principal storage.Principal, request CanonicalFactRequest) (CanonicalFactBundle, error) {
	if r == nil {
		return CanonicalFactBundle{}, errors.New("fact capability registry is required")
	}
	if strings.TrimSpace(principal.OrgID) == "" {
		return CanonicalFactBundle{}, errors.New("authenticated organization is required")
	}
	// CHAOS-4257: a pre-resolution ctx.Err() short-circuit used to live here
	// (this repository's original Reset-0 shape, predating CHAOS-4099's
	// scope resolver entirely). It returned a bare CanonicalFactBundle{} --
	// Scope always nil -- for a context already cancelled before this
	// function's first line ran, which directly contradicted the invariant
	// the resolver seam below states explicitly: "THE RESOLVER ALWAYS RUNS,
	// AND ALWAYS WINS." Every OTHER error return in this function (the
	// parameter-rejection, buildFactQuery, provider-cancellation and
	// mergeFactProviderResult paths below) rides the resolved scope out
	// alongside its error for exactly this reason -- a cancelled read still
	// discloses what it could determine about its own scope. The
	// pre-resolution check was the one path that discarded it, and did so
	// more often than any other under host contention: the earlier a
	// caller's `cancel()` lands relative to this function being scheduled,
	// the more likely it fires before Resolve ever runs (chris, CHAOS-4257:
	// reproduced 9/10 failures under load, up from an initial 1/5).
	// Removed here; the equivalent check now runs immediately AFTER
	// scope resolution, once bundle.Scope is populated, so a cancelled read
	// is reported exactly like every other cancellation this function
	// already handles.
	//
	// CHAOS-4099, codex round 3 (High). The incoming scope is dropped HERE,
	// before validation, not merely overwritten later at the resolver.
	//
	// "Scope is output, never input" was enforced at the wrong point.
	// validateCanonicalFactRequest computes its allowed set with
	// investigationScopeSubjectSet, which trusts every Derivations entry --
	// so a forged incoming Scope naming an unauthorized subject made that
	// subject pass the requirement-override scope check (the round-5 R5-1
	// gate) before the resolver ever ran.
	//
	// The round-1 fix stopped the forged subject at buildFactQuery, which
	// holds only while the forged subject is one a capability DIRECTLY
	// supports. Forge an out-of-investigation PROJECT instead and the
	// registry never reaches buildFactQuery for it: the project becomes an
	// expansion ORIGIN (Resolve takes its roots from requirement.Subjects),
	// and an enabled policy derives a repository from it. That repository is
	// then legitimately in the resolved scope and IS read -- an authorized
	// target hanging off an unauthorized origin, which is precisely the ID
	// smuggling invariants 3 and 4 forbid. Dark policies hide it today;
	// stage-2 activation is what makes it live.
	//
	// Dropping it before validation is the honest boundary: at validation
	// time no derivation legitimately exists yet, so an override may name
	// only an investigation ROOT. Every legitimate derived subject enters
	// after Resolve, through the resolver, with provenance.
	request.Scope = nil
	if err := validateCanonicalFactRequest(request); err != nil {
		return CanonicalFactBundle{}, err
	}

	bundle := CanonicalFactBundle{
		Facts:             []CanonicalFact{},
		Coverage:          Coverage{Sources: []SourceObservation{}, DegradedReasons: []string{}},
		Version:           CanonicalFactRegistryVersion,
		Versions:          map[FactKind]string{},
		Watermarks:        map[FactKind]string{},
		ReadSubjects:      FactReadSubjects{},
		EvaluatedSubjects: FactReadSubjects{},
		Outcomes:          FactOutcomeLedger{},
	}
	allowedSubjects := investigationScopeSubjectSet(request)
	// CHAOS-3783: decide the whole fan-out up front, before any provider is
	// touched, so a capability that provably cannot contribute is never
	// queried and never silently missing. See planFactReads for the rule and
	// for why an empty subject-kind intersection is a proof rather than a
	// guess.
	// Requirements are unique by kind (validateCanonicalFactRequest), so
	// this index is a lossless way to get back from a plan entry -- which
	// deliberately carries only a kind, never the request's prose -- to the
	// requirement's provider Parameters.
	// Self-found, same class as codex round-8 F1: the parameter allowlist
	// was the LAST buildFactQuery check reachable only when a capability is
	// not pruned. A requirement carrying a disallowed parameter key whose
	// capability then prunes never reached buildFactQuery, so an invalid
	// request returned success with pruned coverage.
	//
	// It runs as a pre-pass here, before the plan loop, rather than inside
	// it: validity must be decided before ANY short-circuit, and a check
	// placed ahead of the loop cannot be skipped by a future branch added
	// inside it. It lives in ReadFacts rather than
	// validateCanonicalFactRequest because AllowedParameters is declared by
	// the capability, which only the registry knows.
	//
	// An unregistered kind is deliberately not validated here: there is no
	// capability to declare an allowlist against, and that kind already
	// degrades to SourceUnconfigured without ever building a query. This
	// check governs exactly the requests buildFactQuery would have judged.
	capabilities := r.capabilityIndex()
	// CHAOS-4099: resolve the READ SCOPE before anything is planned.
	//
	// This is the seam the ratified architecture names -- after resolution
	// (the request's subjects are final and were decided by DP9, which
	// cannot see this), before planFactReads (which still applies its single
	// subject-kind rule, now to a subject list that may include authorized
	// derived targets). Providers' declared SupportedSubjectKinds are not
	// touched by any of it.
	//
	// THE RESOLVER ALWAYS RUNS, AND ALWAYS WINS. An incoming request.Scope
	// is overwritten, never honored.
	//
	// It used to be honored, as a test injection point. Codex review named
	// that for what it was: investigationScopeSubjectSet trusts every
	// Derivations entry, so an in-process caller could hand over a forged
	// derivation for an unauthorized repository, name that repository in a
	// requirement override, and have buildFactQuery's own scope check wave
	// it through -- ID smuggling past authorization, which is exactly what
	// ruling invariant 3 forbids, and a path to new fact reads while every
	// policy is still disabled. A convenience that widens an authorization
	// boundary is not a convenience.
	//
	// Tests reach the same outcomes through a FactScopeExpander, which is
	// the real port and therefore the honest way to exercise them.
	//
	// CHAOS-12330: a project-only caller's resolver has no expander. It decides
	// the same gaps and reads nothing, because no expansion read may run for a
	// caller every kind is refused to.
	withheld := projectScopeWithheld(principal)
	scopeResolver := r.scopeResolver
	if withheld {
		scopeResolver = r.withoutScopeExpansionResolver()
	}
	resolved := scopeResolver.Resolve(ctx, principal, newFactScopeResolveInput(request), capabilities)
	request.Scope = &resolved
	bundle.Scope = &resolved
	// CHAOS-4257: the ctx.Err() check this function used to run before ANY
	// of the above -- see that removed block's own comment -- moves to here,
	// the earliest point after the resolver has actually run. bundle, not a
	// zero value: a read cancelled at this exact instant still discloses the
	// scope it just resolved, the same discipline every other error path
	// below already follows.
	if err := ctx.Err(); err != nil {
		return bundle, err
	}
	// allowedSubjects is recomputed AFTER scope resolution: derived targets
	// enter the investigation scope set through request.Scope, and the value
	// computed above (before the resolver ran) would not contain them --
	// buildFactQuery and mergeFactProviderResult would then reject every
	// derived read as out of scope.
	allowedSubjects = investigationScopeSubjectSet(request)
	for _, requirement := range request.Requirements {
		capability, registered := capabilities[requirement.Kind]
		if !registered {
			continue
		}
		for key := range requirement.Parameters {
			if !containsString(capability.AllowedParameters, key) {
				// CHAOS-3854: this is a business-rule rejection of the
				// model's OWN interpretation output -- the same shape as an
				// invalid fact_requirements[].kind, which
				// InterpretedQuestion.Validate already rejects with
				// ErrInterpretationRejected -- just discovered one layer
				// later, here, because the allowed-parameter vocabulary is
				// declared by the capability (provider wiring), not by a
				// contracts/v1 static bound InterpretedQuestion.Validate
				// can check. Wrapping the SAME sentinel here (rather than a
				// new one) reuses the entire existing taxonomy end to end
				// with no other code change: internal/api/
				// context_fabric_routes.go's errors.Is(err,
				// ErrInterpretationRejected) branch already classifies this
				// as 422 "interpretation_rejected" (retryable -- a fresh
				// interpretation call, especially the CHAOS-3856 prompt fix
				// that tells the model no capability accepts any
				// parameter, is likely to succeed), and
				// internal/sidecar/api_errors.go's reverse code->sentinel
				// table already maps that same wire code back to
				// sidecar.ErrInterpretationRejected for MCP callers -- both
				// for free. Previously this reached neither: the plain
				// fmt.Errorf carried no sentinel, so it fell through every
				// errors.Is check in routes.go to the unclassified 500
				// fallthrough.
				//
				// No *ModelBoundViolation is attached: per ModelBoundViolation's
				// own doc comment, that type exists ONLY for a violation
				// attributable to a single named contracts/v1
				// ContextFabricModelFacingBounds registry entry (a length/
				// count cap); "parameter is not allowed" is exactly the
				// "invalid enum"-shaped business-rule case that comment
				// says carries ErrInterpretationRejected alone.
				// The BUNDLE, not a zero value: scope was resolved above and
				// carries this read's expansion decisions (codex round-2
				// finding -- this path and the cancellation below were the
				// two that still discarded them). The engine emits from
				// facts.Scope before it checks err, so a rejected request
				// still reports why its fact families were or were not
				// reachable.
				// The closed-vocabulary reason rides along for the same
				// reason the sentinel does: this rejection reaches the
				// SAME 422 and the same decision-event field as one the
				// contracts/v1 validator produced, so it must be able to
				// name its own rule there. Without it, the one rejection
				// class that is invisible to InterpretedQuestion.Validate()
				// would also be the one class the telemetry could only
				// report as "unclassified" -- precisely inverted, since
				// this is the rejection whose cause (provider wiring, not
				// a static bound) is hardest to reconstruct after the fact.
				// Wrapping preserves the sentinel: errors.Is(err,
				// ErrInterpretationRejected) still answers true.
				return bundle, NewInterpretationRejection(
					contractsv1.ContextFabricInterpretationRejectionFactCapabilityParameterNotAllowed,
					fmt.Errorf("%w: fact capability %s: parameter %q is not allowed", ErrInterpretationRejected, requirement.Kind, key),
				)
			}
		}
	}
	requirementsByKind := make(map[FactKind]FactRequirement, len(request.Requirements))
	for _, requirement := range request.Requirements {
		requirementsByKind[requirement.Kind] = requirement
	}
	plannedReads := planFactReads(newFactPlanInput(request), capabilities)
	if withheld {
		withholdProjectScopeReads(plannedReads, request.Scope)
	}
	prepared := r.prepareFactReads(request, requirementsByKind, plannedReads, allowedSubjects)
	reads := r.runFactReads(ctx, principal, prepared)
	for readIndex, planned := range plannedReads {
		registered, ok := r.providers[planned.Kind]
		if !ok {
			appendFactCoverage(&bundle, planned.Kind, SourceUnconfigured, nil, "", "canonical fact capability is not configured",
				coverageDetailSpec{Code: contractsv1.ContextFabricCoverageDetailFactUnconfigured})
			bundle.recordOutcome(planned.Kind, factReadUnconfigured, planned.Subjects, nil, nil)
			r.recordFactRead(ctx, principal, planned.Kind, factReadUnconfigured, SourceUnconfigured, planned.Subjects, 0, false)
			continue
		}
		if planned.Withheld {
			appendProjectScopeWithheld(&bundle, planned.Kind)
			bundle.recordOutcome(planned.Kind, factReadWithheld, planned.Subjects, nil, nil)
			r.recordFactRead(ctx, principal, planned.Kind, factReadWithheld, SourceUnauthorized, planned.Subjects, 0, false)
			continue
		}
		// len(Subjects)==0 distinguishes the two shapes a gap can take. With
		// no subjects the gap IS the whole story for this requirement and
		// short-circuits the read. With subjects, some targets survived and
		// must still be read -- the gap then degrades that read's own
		// observation further down, rather than replacing it (codex round 3).
		if planned.ScopeGap != nil && len(planned.Subjects) == 0 {
			// CHAOS-4099. The gap's own source state is NEVER SourcePruned
			// (factScopeGapSourceState has no path to it), so this
			// observation cannot claim the proof of absence the prune below
			// claims. For every degrading outcome appendFactCoverage also
			// sets Coverage.Partial and files a DegradedReason, which is
			// what carries the gap into the answer's own coverage -- the
			// answer-facing sentence is composed from the same decision by
			// the engine (applyFactScopeDisclosure).
			gapState := factScopeGapSourceState(planned.ScopeGap.Outcome)
			appendFactCoverage(&bundle, planned.Kind, gapState, nil, "", planned.Reason, coverageDetailSpec{
				Code:           contractsv1.ContextFabricCoverageDetailFactScopeUnexpanded,
				ScopeGap:       planned.ScopeGap,
				SupportedKinds: registered.capability.SupportedSubjectKinds,
			})
			bundle.recordOutcome(planned.Kind, factReadScopeGap, planned.Subjects, nil, nil)
			{
				outcome := bundle.Outcomes[planned.Kind]
				outcome.Scope = scopeNoteOf(*planned.ScopeGap)
				bundle.Outcomes[planned.Kind] = outcome
			}
			if planned.ScopeGap.ScopeExpansionUnavailable() {
				outcome := bundle.Outcomes[planned.Kind]
				outcome.ScopeExpansionUnavailable = true
				bundle.Outcomes[planned.Kind] = outcome
			}
			if planned.ScopeGap.WindowUnsupported() {
				outcome := bundle.Outcomes[planned.Kind]
				outcome.WindowUnsupported = true
				bundle.Outcomes[planned.Kind] = outcome
			}
			r.recordFactRead(ctx, principal, planned.Kind, factReadScopeGap, gapState, planned.Subjects, 0, false)
			continue
		}
		if planned.Pruned {
			// The whole point of the issue's "record every pruning decision"
			// constraint: a pruned capability is visible in Coverage with a
			// reason, exactly like one that ran and failed. It contributes
			// no facts and -- unlike every degrading state -- does not mark
			// the bundle partial, because nothing is actually missing from
			// the answer. factStateDegrades(SourcePruned) is false for that
			// reason.
			appendFactCoverage(&bundle, planned.Kind, SourcePruned, nil, "", planned.Reason, coverageDetailSpec{
				Code:           contractsv1.ContextFabricCoverageDetailFactPruned,
				SupportedKinds: registered.capability.SupportedSubjectKinds,
			})
			bundle.recordOutcome(planned.Kind, factReadPruned, planned.Subjects, nil, nil)
			r.recordFactRead(ctx, principal, planned.Kind, factReadPruned, SourcePruned, planned.Subjects, 0, false)
			continue
		}
		query, err := prepared[readIndex].query, prepared[readIndex].buildErr
		if err != nil {
			// The BUNDLE is returned alongside the error, not a zero value
			// (codex review finding). Scope is already resolved and carries
			// every expansion decision this read made; returning nothing
			// would drop that telemetry on exactly the runs an operator most
			// needs it for. The engine emits from facts.Scope BEFORE it
			// checks err, and discards the rest of the bundle -- see
			// Investigate. Nothing consumes a bundle returned with an error
			// for its facts.
			r.recordFactRead(ctx, principal, planned.Kind, factReadRejected, "", planned.Subjects, 0, false)
			return bundle, fmt.Errorf("fact capability %s: %w", planned.Kind, err)
		}
		if reads[readIndex].panicked {
			panic(reads[readIndex].panicValue)
		}
		result, err := reads[readIndex].result, reads[readIndex].err
		if err != nil {
			if errors.Is(err, context.Canceled) && errors.Is(ctx.Err(), context.Canceled) {
				// Same reasoning as the parameter rejection above: the
				// resolved scope rides out with the error rather than being
				// discarded.
				r.recordFactRead(ctx, principal, planned.Kind, factReadCancelled, "", query.Subjects, 0, false)
				return bundle, context.Canceled
			}
			state, reason := classifyFactReadError(planned.Kind, err)
			r.logFactReadFailure(ctx, planned.Kind, err)
			// Codex round-1 F2: a narrowed capability that then FAILS still
			// had its subject list cut, and the observation has to say both
			// things. Recording only the failure would silently drop the
			// record that subjects were dropped -- the unexplained absence
			// the empty-states rule forbids.
			appendFactCoverage(&bundle, planned.Kind, state, nil, "", withNarrowingNote(plannedForFailedRead(planned, registered.capability), reason),
				factDetailSpecForRead(planned, registered.capability, true, reason))
			bundle.recordOutcome(planned.Kind, factReadFailed, planned.Subjects, query.Subjects, failedReadResult(err))
			bundle.noteUnreachedRoot(planned.Kind, planned, registered.capability)
			r.recordFactRead(ctx, principal, planned.Kind, factReadFailed, state, query.Subjects, 0, false)
			continue
		}
		// Coverage source names must be unique
		// (ContextFabricCoverage.Validate), so the subjects this capability
		// could not be asked about cannot get an observation of their own --
		// the narrowing rides on the capability's own observation instead.
		// Prefixed, never replacing: whatever the provider said about its
		// own read still has to survive.
		//
		// CHAOS-4690: the provider's ORIGINAL reason is captured first — the
		// structured detail's code depends on whether the provider itself
		// said anything, which the prefixed composite can no longer answer.
		providerReason := result.Reason
		result.Reason = withNarrowingNote(planned, result.Reason)
		// CHAOS-4099, codex round 3. A read that succeeded over a subject set
		// the resolver KNOWS is incomplete is a truncated read, and says so.
		//
		// It routes through Truncated rather than taking the gap's own
		// SourceState because that state is SourceUnavailable, and
		// stateRejectsFacts would then reject the very facts that did come
		// back. SourceTruncated is the state that already means "some of what
		// you asked for, honestly labelled": it degrades, it sets
		// Coverage.Partial, and it permits facts. Same discipline as the
		// registry fan-out cap and the R4-2 omission path, which reach this
		// state for the same reason.
		gapOnlyTruncation := planned.ScopeGap != nil && !result.Truncated && result.OmittedCount == 0 && result.State != SourceTruncated
		if planned.ScopeGap != nil {
			result.Truncated = true
		}
		// Captured BEFORE the merge: mergeFactProviderResult trims
		// result.Facts against the bundle-wide cap, so reading the length
		// afterwards would report the retained count as the returned count
		// and hide exactly the truncation the same line reports.
		factsReturned := len(result.Facts)
		if rejection := mergeFactProviderResult(&bundle, registered.capability, query, result, allowedSubjects,
			factDetailSpecForRead(planned, registered.capability, false, providerReason)); rejection != nil {
			// A result the merge refuses costs the answer this ONE kind, not
			// the investigation: the kind is disclosed as unavailable, every
			// other kind is still read, and the refused result contributes
			// nothing (the merge commits no part of a result it refuses).
			//
			// The outcome is narrowed for a non-numeric measure by errors.Is
			// against the domain sentinel; the cause is the closed
			// factResultRejectionCause. Neither is Validate()'s free text.
			outcome := factReadRejected
			if errors.Is(rejection, ErrFactTableMeasureNotNumeric) {
				outcome = factReadRejectedNonNumericMeasure
			}
			state, reason := classifyFactReadError(planned.Kind, rejection)
			r.logFactReadFailure(ctx, planned.Kind, rejection)
			appendFactCoverage(&bundle, planned.Kind, state, nil, "", withNarrowingNote(plannedForFailedRead(planned, registered.capability), reason),
				factDetailSpecForRead(planned, registered.capability, true, reason))
			bundle.recordOutcome(planned.Kind, factReadRejected, planned.Subjects, query.Subjects, nil)
			bundle.noteUnreachedRoot(planned.Kind, planned, registered.capability)
			r.recordFactRead(ctx, principal, planned.Kind, outcome, state, query.Subjects, factsReturned, false)
			r.recordFactResultRejection(ctx, principal, planned.Kind, rejection.cause, query.Subjects, factsReturned)
			continue
		}
		// BOTH the state and the truncation flag are read back off the
		// bundle's own coverage entry, never off result (codex round-1 P2).
		//
		// mergeFactProviderResult takes result BY VALUE and can rewrite it
		// -- the bundle-wide cap and a nonzero OmittedCount both set
		// Truncated and then SourceTruncated -- so those mutations land on
		// its copy and are invisible here. Reporting result.Truncated
		// logged `state=truncated truncated=false`, a ledger contradicting
		// itself on exactly the merge-induced truncation an operator would
		// be reading it to find.
		//
		// Truncation is derived from the merged STATE rather than tracked
		// separately because merge makes the two equivalent by
		// construction: it sets SourceTruncated if and only if Truncated
		// is set. One source, so the pair cannot drift.
		mergedState := lastCoverageState(&bundle)
		bundle.ReadSubjects.add(planned.Kind, query.Subjects)
		r.recordEvaluationCoverage(ctx, principal, planned.Kind, result.Evaluation, len(result.EvaluatedSubjects))
		bundle.recordOutcome(planned.Kind, factReadCompleted, planned.Subjects, query.Subjects, &result)
		if result.TruncationSubjectLocal && planned.ScopeGap == nil && result.OmittedCount == 0 && mergedState == SourceTruncated && factCountOfKind(bundle.Facts, planned.Kind) == factsReturned {
			ledgered := bundle.Outcomes[planned.Kind]
			ledgered.TruncatedOnlyBySubjectCuts = true
			bundle.Outcomes[planned.Kind] = ledgered
		}
		if gapOnlyTruncation && mergedState == SourceTruncated && factCountOfKind(bundle.Facts, planned.Kind) == factsReturned {
			ledgered := bundle.Outcomes[planned.Kind]
			ledgered.TruncatedOnlyByScopeGap = true
			bundle.Outcomes[planned.Kind] = ledgered
		}
		bundle.noteUnreachedRoot(planned.Kind, planned, registered.capability)
		r.recordFactRead(ctx, principal, planned.Kind, factReadCompleted, mergedState, query.Subjects, factsReturned, mergedState == SourceTruncated)
	}
	sortCanonicalFacts(bundle.Facts)
	AssignFactIDs(bundle.Facts)
	return bundle, nil
}

// factReadOutcome is the closed vocabulary of what a PLANNED capability did
// on one investigation. It is deliberately a separate axis from SourceState:
// the state says what the coverage entry claims, the outcome says which
// branch of ReadFacts' plan loop minted it, so a defect is attributable to a
// branch without re-reading source.
func clampFactReadFanout(requested int) int {
	if requested <= 0 || requested > FactReadFanout {
		return FactReadFanout
	}
	return requested
}

type preparedFactRead struct {
	registered registeredFactProvider
	query      FactQuery
	buildErr   error
	read       bool
}

type factReadSlot struct {
	result     FactProviderResult
	err        error
	panicked   bool
	panicValue any
}

// prepareFactReads decides, in plan order and before any provider is touched,
// which planned reads go to a provider: the ones the merge loop would reach
// and send. It stops at the first plan entry whose query cannot be built,
// because the merge loop returns there and later entries are never read.
func (r *FactCapabilityRegistry) prepareFactReads(request CanonicalFactRequest, requirementsByKind map[FactKind]FactRequirement, plans []factPlanEntry, allowed map[string]SubjectRef) []preparedFactRead {
	prepared := make([]preparedFactRead, len(plans))
	for i, planned := range plans {
		registered, ok := r.providers[planned.Kind]
		if !ok || planned.Withheld || (planned.ScopeGap != nil && len(planned.Subjects) == 0) || planned.Pruned {
			continue
		}
		query, err := buildFactQuery(request, requirementsByKind[planned.Kind], registered.capability, allowed, planned.Subjects)
		prepared[i] = preparedFactRead{registered: registered, query: query, buildErr: err, read: err == nil}
		if err != nil {
			break
		}
	}
	return prepared
}

// runFactReads sends the prepared reads, at most r.readFanout at a time, and
// returns when every one has finished. A provider panic is held and raised in
// the caller's goroutine at that read's place in plan order; it also cancels
// the reads still running.
func (r *FactCapabilityRegistry) runFactReads(ctx context.Context, principal storage.Principal, prepared []preparedFactRead) []factReadSlot {
	slots := make([]factReadSlot, len(prepared))
	readCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	slotsFree := make(chan struct{}, r.readFanout)
	var running sync.WaitGroup
	for i := range prepared {
		if !prepared[i].read {
			continue
		}
		slotsFree <- struct{}{}
		running.Add(1)
		go func(i int) {
			defer running.Done()
			defer func() { <-slotsFree }()
			defer func() {
				if recovered := recover(); recovered != nil {
					slots[i] = factReadSlot{panicked: true, panicValue: recovered}
					cancel()
				}
			}()
			result, err := r.readProvider(readCtx, principal, prepared[i].registered, prepared[i].query)
			slots[i] = factReadSlot{result: result, err: err}
		}(i)
	}
	running.Wait()
	return slots
}

type factReadOutcome string

const (
	// factReadUnconfigured: the plan named a kind no provider is registered for.
	factReadUnconfigured factReadOutcome = "unconfigured"
	// factReadScopeGap: CHAOS-4099 -- every target was unreachable, so no
	// provider ran.
	factReadScopeGap factReadOutcome = "scope_gap"
	// factReadPruned: CHAOS-3783 -- no resolved subject kind fits the
	// capability, so it could not have produced an admissible fact.
	factReadPruned factReadOutcome = "pruned"
	// factReadWithheld: CHAOS-12330 -- a project-only caller is refused the
	// kind, so no provider ran.
	factReadWithheld factReadOutcome = "withheld"
	// factReadFailed: the provider ran and returned an error.
	factReadFailed factReadOutcome = "failed"
	// factReadCompleted: the provider ran and returned a result. Whether
	// that result carried any facts is the "facts" field, NOT this one.
	factReadCompleted factReadOutcome = "completed"
	// factReadRejected: the REQUEST or the RESULT was invalid. An
	// unbuildable query aborts the investigation and mints no coverage
	// entry. A provider result the merge refused (invalid state or version,
	// a fact outside the investigation set, a fact whose subject or source
	// state is invalid) costs only its own kind: the kind is recorded as
	// unavailable and the read continues.
	factReadRejected factReadOutcome = "rejected"
	// factReadRejectedNonNumericMeasure (CHAOS-4680) narrows factReadRejected
	// for the ONE cause codex found undiagnosable without it: a provider
	// declared a Measures column whose cell is not numeric
	// (FactTable.ErrFactTableMeasureNotNumeric). Detected by errors.Is
	// against that sentinel, never by parsing Validate()'s free-text
	// message -- this file's own "no provider reason string" discipline
	// (recordFactRead's doc comment) forbids that.
	factReadRejectedNonNumericMeasure factReadOutcome = "rejected_non_numeric_measure"
	// factReadCancelled: the caller's context was cancelled mid-read.
	// Distinct from failed, which is the provider returning an error of
	// its own: nothing was wrong with the capability.
	factReadCancelled factReadOutcome = "cancelled"
)

// FactLatestWindowEndPattern is the shape of the latest_window_end value a log line carries: empty, a date, a date and time, or "invalid" for any other provider value.
const FactLatestWindowEndPattern = `^(\d{4}-\d{2}-\d{2}( \d{2}:\d{2}:\d{2})?|invalid)?$`

var factWindowEndShape = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}( \d{2}:\d{2}:\d{2})?$`)

// latestWindowEndLogValue keeps a provider-supplied string out of the log: only a date or a date and time is written, anything else is the closed word "invalid".
func latestWindowEndLogValue(value string) string {
	if value == "" || factWindowEndShape.MatchString(value) {
		return value
	}
	return "invalid"
}

// FactReadOutcomeVocabulary is the closed set of outcomes the fact read line carries.
func FactReadOutcomeVocabulary() []string {
	return []string{
		string(factReadUnconfigured), string(factReadScopeGap), string(factReadPruned), string(factReadWithheld), string(factReadFailed),
		string(factReadCompleted), string(factReadRejected), string(factReadRejectedNonNumericMeasure), string(factReadCancelled),
	}
}

// FactReadStateVocabulary is the closed set of source states the fact read line carries, with the empty state of a read that minted no observation first.
func FactReadStateVocabulary() []string {
	return []string{
		"", string(SourceAvailable), string(SourceStale), string(SourceUnavailable), string(SourceUnconfigured),
		string(SourceUnauthorized), string(SourceNoData), string(SourceTruncated), string(SourceConflicted), string(SourceNotApplicable), string(SourcePruned),
	}
}

// FactResultRejectionCauseVocabulary is the closed set of causes the fact result rejected line carries.
func FactResultRejectionCauseVocabulary() []string {
	return []string{
		string(factResultRejectedSourceState), string(factResultRejectedObservedAt), string(factResultRejectedVersion),
		string(factResultRejectedStateCarriesFacts), string(factResultRejectedEvaluatedSubject), string(factResultRejectedFactKind),
		string(factResultRejectedFactSubjectOutsideSet), string(factResultRejectedFactSubject), string(factResultRejectedFactSourceState),
		string(factResultRejectedFactStateCarriesFacts), string(factResultRejectedFact),
	}
}

// FactTableShapeVocabulary is the closed set of declared table shapes.
func FactTableShapeVocabulary() []string {
	return []string{string(FactTableTimeSeries), string(FactTableBreakdown), string(FactTableRanking), string(FactTableDistribution)}
}

// recordFactRead emits one decision-basis record per PLANNED capability
// (CHAOS-4521, the diagnosis-in-artifacts rule in acr/AGENTS.md).
//
// Run J wall A cost a full lane because this ledger did not exist. A
// project-status question committed a real subject, six capabilities
// reported `available`, and the answer carried zero claims -- and NOTHING in
// the completed run said whether those six had returned rows the model then
// ignored, or had returned nothing at all. Answering that required a
// source-reading expedition and a hand-built rig; it is now one log line per
// capability.
//
// Corpus-safe by construction: every field is a count, a boolean, or a value
// from a closed vocabulary this package owns (FactKind, SourceState,
// SubjectKind, factReadOutcome). No subject label, no canonical ID, no
// question text, no provider reason string -- reasons can carry a provider's
// own wording and are already carried, clamped, on the answer's Coverage.
//
// org_id and request_id match SlogEngineTelemetry's existing convention so
// this line joins the rest of an investigation's stream on the same keys.
//
// `state` is EMPTY on the cancelled outcome and on a rejected REQUEST (an
// unbuildable query), and that is the honest value: those paths abort
// before any SourceObservation is minted, so there is no coverage state to
// report and inventing one would be a claim about an observation that does
// not exist. A rejected RESULT does mint one, and reports its state.
func (r *FactCapabilityRegistry) recordFactRead(ctx context.Context, principal storage.Principal, kind FactKind, outcome factReadOutcome, state SourceState, subjects []SubjectRef, facts int, truncated bool) {
	if r == nil || r.logger == nil {
		return
	}
	attrs := []any{
		"org_id", SanitizeLogAttr(principal.OrgID),
		"kind", SanitizeLogAttr(string(kind)),
		"outcome", SanitizeLogAttr(string(outcome)),
		"state", SanitizeLogAttr(string(state)),
		"subjects", len(subjects),
		"subject_kinds", SanitizeLogAttr(strings.Join(distinctSubjectKinds(subjects), ",")),
		"facts", facts,
		"truncated", truncated,
	}
	attrs = append(attrs, requestIDLogAttrs(ctx)...)
	r.logger.InfoContext(ctx, "context fabric fact read", attrs...)
}

// recordEvaluationCoverage logs the evidence behind a measured zero: how
// many subjects the producer's evaluation covered, was stale for, or never
// reached, and the window it was judged against. Nil coverage (a producer
// that reports none) logs nothing.
func (r *FactCapabilityRegistry) recordEvaluationCoverage(ctx context.Context, principal storage.Principal, kind FactKind, coverage *FactEvaluationCoverage, credited int) {
	if r == nil || r.logger == nil || coverage == nil {
		return
	}
	attrs := []any{
		"org_id", SanitizeLogAttr(principal.OrgID),
		"kind", SanitizeLogAttr(string(kind)),
		"evaluated_covered", coverage.Covered,
		"evaluated_fired", coverage.Fired,
		"evaluated_stale", coverage.Stale,
		"evaluated_before_range", coverage.BeforeRange,
		"never_evaluated", coverage.NeverEvaluated,
		"measured_zero_credited", credited,
		"rules_evaluated", coverage.RulesEvaluated,
		"latest_window_end", SanitizeLogAttr(latestWindowEndLogValue(coverage.LatestWindowEnd)),
		"freshness_window_days", coverage.FreshnessWindowDays,
		"withheld_capped_read", coverage.Withheld,
	}
	attrs = append(attrs, requestIDLogAttrs(ctx)...)
	r.logger.InfoContext(ctx, "context fabric evaluation coverage", attrs...)
}

// distinctSubjectKinds reduces a subject list to its sorted, deduplicated
// KINDS -- a closed vocabulary. The kinds are what make a zero-facts read
// diagnosable ("the project rollups returned nothing"); the ids and labels
// are corpus content and never leave this function.
func distinctSubjectKinds(subjects []SubjectRef) []string {
	if len(subjects) == 0 {
		return nil
	}
	seen := make(map[SubjectKind]struct{}, len(subjects))
	kinds := make([]string, 0, len(subjects))
	for _, subject := range subjects {
		if _, exists := seen[subject.Kind]; exists {
			continue
		}
		seen[subject.Kind] = struct{}{}
		kinds = append(kinds, string(subject.Kind))
	}
	sort.Strings(kinds)
	return kinds
}

// lastCoverageState returns the state of the coverage entry
// appendFactCoverage just appended, so recordFactRead reports the SAME state
// the answer's Coverage carries rather than a second, independently derived
// one that could drift from it.
func lastCoverageState(bundle *CanonicalFactBundle) SourceState {
	if bundle == nil || len(bundle.Coverage.Sources) == 0 {
		return ""
	}
	return bundle.Coverage.Sources[len(bundle.Coverage.Sources)-1].State
}

func (r *FactCapabilityRegistry) readProvider(ctx context.Context, principal storage.Principal, registered registeredFactProvider, query FactQuery) (FactProviderResult, error) {
	timeout := registered.capability.Timeout
	if timeout <= 0 {
		timeout = r.defaultTimeout
	}
	if loader, ok := registered.provider.(FactPrerequisiteLoader); ok {
		// The loader logs its own failure once; the read below takes the
		// provider's failure path (never "timed out").
		if loaded, _ := loader.LoadPrerequisites(ctx, principal, query); loaded != nil {
			ctx = loaded
		}
	}
	providerCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	result, err := registered.provider.ReadFacts(providerCtx, principal, query)
	if err != nil {
		if errors.Is(providerCtx.Err(), context.DeadlineExceeded) {
			return FactProviderResult{}, &FactReadFailure{State: SourceUnavailable, Reason: factReadTimedOutReason, Class: FactReadFailureTimedOut}
		}
		return FactProviderResult{}, err
	}
	r.recordFactTableDeclarations(ctx, principal, registered.capability.Kind, result.Facts)
	return result, nil
}

// recordFactTableDeclarations reports RecordFactTableDeclaration (CHAOS-4633
// design doc §4.3) once per declared FactTable a provider's result carries.
// Fired HERE, at the registry's own receipt of the provider's result, so a
// producer drifting from its own declaration is countable BEFORE a renderer
// three stages downstream ever meets it -- the same reasoning
// recordFactRead already applies to a zero-facts read.
//
// Guarded the same nil-safe way recordFactRead is: a registry built without
// a Logger (every pre-CHAOS-4633 caller, and any test that does not opt in)
// emits nothing, exactly as if the signal did not exist -- an unset
// optional dependency degrades silently rather than panicking, per this
// package's existing convention.
func (r *FactCapabilityRegistry) recordFactTableDeclarations(ctx context.Context, principal storage.Principal, kind FactKind, facts []CanonicalFact) {
	if r == nil || r.logger == nil {
		return
	}
	written, dropped, invalid := 0, 0, 0
	for _, fact := range facts {
		names := make([]string, 0, len(fact.Fields))
		for name := range fact.Fields {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			value := fact.Fields[name]
			if value.Table == nil {
				continue
			}
			if !validFactTableShape(value.Table.Shape) {
				invalid++
				continue
			}
			if written >= FactTableDeclarationsPerReadCap {
				dropped++
				continue
			}
			written++
			attrs := []any{
				"org_id", SanitizeLogAttr(principal.OrgID),
				"kind", SanitizeLogAttr(string(kind)),
				"shape", SanitizeLogAttr(string(value.Table.Shape)),
				"key_arity", len(value.Table.Key),
				"measure_count", len(value.Table.Measures),
			}
			attrs = append(attrs, requestIDLogAttrs(ctx)...)
			r.logger.InfoContext(ctx, "context fabric fact table declaration", attrs...)
		}
	}
	if dropped > 0 {
		attrs := []any{
			"org_id", SanitizeLogAttr(principal.OrgID),
			"kind", SanitizeLogAttr(string(kind)),
			"table_lines_dropped", dropped,
			"cap", FactTableDeclarationsPerReadCap,
		}
		attrs = append(attrs, requestIDLogAttrs(ctx)...)
		r.logger.InfoContext(ctx, FactTableDeclarationsCappedLogMessage, attrs...)
	}
	if invalid > 0 {
		attrs := []any{
			"org_id", SanitizeLogAttr(principal.OrgID),
			"kind", SanitizeLogAttr(string(kind)),
			"reason", FactTableRejectedInvalidShape,
			"tables", invalid,
		}
		attrs = append(attrs, requestIDLogAttrs(ctx)...)
		r.logger.WarnContext(ctx, FactTableDeclarationRejectedLogMessage, attrs...)
	}
}

// buildFactQuery turns one planned read into the query a provider receives.
//
// planned is the subject list planFactReads already narrowed to the kinds
// this capability declares it supports; it is nil only for a requirement the
// planner passed through untouched (an unregistered kind, or an
// investigation with no subjects at all). The subject-kind check below is
// therefore no longer reachable in the ordinary path -- the planner prunes
// or narrows first -- but it stays as the invariant that proves it: if a
// planning bug ever let an unsupported subject through, failing here is
// correct, because a provider must never be asked a question its capability
// says it cannot answer.
func buildFactQuery(request CanonicalFactRequest, requirement FactRequirement, capability FactCapability, allowed map[string]SubjectRef, planned []SubjectRef) (FactQuery, error) {
	subjects := planned
	if len(subjects) == 0 {
		subjects = factQuerySubjects(request, requirement)
	}
	if len(subjects) == 0 {
		return FactQuery{}, errors.New("fact capability requires at least one discovered subject")
	}
	seen := make(map[string]struct{}, len(subjects))
	for _, subject := range subjects {
		key := canonicalFactSubjectKey(subject)
		if _, ok := allowed[key]; !ok {
			return FactQuery{}, fmt.Errorf("subject %q is outside the discovered investigation set", subject.CanonicalID)
		}
		if !supportsSubjectKind(capability.SupportedSubjectKinds, subject.Kind) {
			return FactQuery{}, fmt.Errorf("subject kind %q is not supported", subject.Kind)
		}
		if _, exists := seen[key]; exists {
			return FactQuery{}, errors.New("fact query subjects must be unique")
		}
		seen[key] = struct{}{}
	}
	for key := range requirement.Parameters {
		if !containsString(capability.AllowedParameters, key) {
			// CHAOS-3854: same classification and same reasoning as
			// ReadFacts' pre-pass check above (which currently makes this
			// branch unreachable in the ordinary path, for the same reason
			// the subject-kind check above already is -- see this
			// function's doc comment); kept as the same defense-in-depth
			// invariant, wrapping the SAME sentinel so it stays correct if
			// the pre-pass is ever narrowed or bypassed.
			// The reason rides along here for the same reason the sentinel
			// does, and for the same defense-in-depth purpose this branch
			// exists at all: if the pre-pass is ever narrowed or bypassed,
			// this becomes the reachable site, and a rejection that
			// reaches telemetry unnamed here would be indistinguishable
			// from one this vocabulary genuinely cannot classify.
			return FactQuery{}, NewInterpretationRejection(
				contractsv1.ContextFabricInterpretationRejectionFactCapabilityParameterNotAllowed,
				fmt.Errorf("%w: parameter %q is not allowed", ErrInterpretationRejected, key),
			)
		}
	}
	parameters := make(map[string]string, len(requirement.Parameters))
	for key, value := range requirement.Parameters {
		parameters[key] = value
	}
	requested := copyRequestedRepositoryScope(request.RequestedRepositoryScope)
	if workItemOwnFact(requirement.Kind) && onlyLinkScopedWorkItems(request, subjects) {
		requested = nil
	}
	return FactQuery{
		Kind:                     requirement.Kind,
		Subjects:                 append([]SubjectRef(nil), subjects...),
		Cohort:                   request.Cohort,
		Time:                     request.Question.TimeContext,
		TimeEndExclusive:         request.TimeEndExclusive,
		RequestedRepositoryScope: requested,
		Parameters:               parameters,
	}, nil
}

// copyRequestedRepositoryScope returns an owned copy while preserving the raw
// request shape. ACR treats an absent and an explicitly empty
// RequestedScope.RepositorySlugs list as no requested restriction; the
// provider adapter translates that raw contract to the reader's typed
// selector semantics. Keeping the copy lossless prevents a transport helper
// from changing the request before that one policy translation point.
func copyRequestedRepositoryScope(values []string) []string {
	if values == nil {
		return nil
	}
	out := make([]string, len(values))
	copy(out, values)
	return out
}

// factResultRejectionCause is the closed vocabulary of the merge checks that
// can refuse a provider's result. It is what the rejection log line carries
// in place of the check's own message, which can name a subject.
type factResultRejectionCause string

const (
	factResultRejectedSourceState           factResultRejectionCause = "invalid_source_state"
	factResultRejectedObservedAt            factResultRejectionCause = "invalid_observed_timestamp"
	factResultRejectedVersion               factResultRejectionCause = "invalid_version"
	factResultRejectedStateCarriesFacts     factResultRejectionCause = "state_cannot_carry_facts"
	factResultRejectedEvaluatedSubject      factResultRejectionCause = "evaluated_subject_outside_set"
	factResultRejectedFactKind              factResultRejectionCause = "fact_kind_mismatch"
	factResultRejectedFactSubjectOutsideSet factResultRejectionCause = "fact_subject_outside_set"
	factResultRejectedFactSubject           factResultRejectionCause = "fact_subject_invalid"
	factResultRejectedFactSourceState       factResultRejectionCause = "fact_source_state_invalid"
	factResultRejectedFactStateCarriesFacts factResultRejectionCause = "fact_source_state_cannot_carry_facts"
	factResultRejectedFact                  factResultRejectionCause = "fact_invalid"
)

// factResultRejectedReason is the one sentence a refused result puts on the
// answer's coverage. A fixed literal: the refusing check's own message can
// carry a canonical id and never leaves the process.
const factResultRejectedReason = "canonical fact provider returned a result that was rejected"

// factResultRejection is a provider result mergeFactProviderResult refused.
// It carries a FactReadFailure (errors.As finds one), so the read loop
// classifies it exactly as it classifies a provider that returned an error
// of its own.
type factResultRejection struct {
	cause   factResultRejectionCause
	failure *FactReadFailure
	err     error
}

func rejectFactResult(cause factResultRejectionCause, err error) *factResultRejection {
	return &factResultRejection{
		cause:   cause,
		failure: &FactReadFailure{State: SourceUnavailable, Reason: factResultRejectedReason, Class: FactReadFailureResultRejected},
		err:     err,
	}
}

func (e *factResultRejection) Error() string   { return e.err.Error() }
func (e *factResultRejection) Unwrap() []error { return []error{e.failure, e.err} }

// recordFactResultRejection is the loud half of degrading a refused result:
// the investigation no longer fails on it, so this WARN is the only place
// the refusing check is named.
func (r *FactCapabilityRegistry) recordFactResultRejection(ctx context.Context, principal storage.Principal, kind FactKind, cause factResultRejectionCause, subjects []SubjectRef, facts int) {
	if r == nil || r.logger == nil {
		return
	}
	attrs := []any{
		"org_id", SanitizeLogAttr(principal.OrgID),
		"kind", SanitizeLogAttr(string(kind)),
		"rejection_cause", SanitizeLogAttr(string(cause)),
		"subjects", len(subjects),
		"subject_kinds", SanitizeLogAttr(strings.Join(distinctSubjectKinds(subjects), ",")),
		"facts", facts,
	}
	attrs = append(attrs, requestIDLogAttrs(ctx)...)
	r.logger.WarnContext(ctx, "context fabric fact result rejected", attrs...)
}

func mergeFactProviderResult(bundle *CanonicalFactBundle, capability FactCapability, query FactQuery, result FactProviderResult, allowed map[string]SubjectRef, detailSpec coverageDetailSpec) *factResultRejection {
	if !validFactSourceState(result.State) {
		return rejectFactResult(factResultRejectedSourceState, fmt.Errorf("provider returned invalid source state %q", result.State))
	}
	if result.ObservedAt != nil && result.ObservedAt.IsZero() {
		return rejectFactResult(factResultRejectedObservedAt, errors.New("provider returned an invalid observed timestamp"))
	}
	if strings.TrimSpace(result.Version) == "" {
		result.Version = capability.Version
	}
	if strings.TrimSpace(result.Version) == "" || strings.TrimSpace(result.Version) != result.Version {
		return rejectFactResult(factResultRejectedVersion, errors.New("provider returned an invalid version"))
	}
	// Registry-level fanout cap (CHAOS-3755 adversarial review finding
	// H7). Each provider bounds its OWN query, but nothing bounded the
	// SUM across providers: a request may name many fact kinds, and every
	// one of them could legitimately return up to its own per-query limit,
	// so the bundle -- which becomes model input -- could still grow
	// without any server-side ceiling. This is the second, independent
	// bound: it holds even for a provider that ignores or lacks a query
	// limit of its own (a future non-ClickHouse provider, or one whose
	// LIMIT is dropped by a refactor), because it is enforced here at the
	// merge point every provider result must pass through.
	//
	// Over-budget facts are DROPPED and the source is marked truncated
	// rather than the read failing: a partial, explicitly-truncated answer
	// is the honest outcome, and Coverage already carries truncation
	// outward so the model and the caller both see it.
	if remaining := maxCanonicalFactsPerBundle - len(bundle.Facts); remaining < len(result.Facts) {
		if remaining < 0 {
			remaining = 0
		}
		result.Facts = result.Facts[:remaining]
		result.Truncated = true
	}
	// R4-2: an omission is a truncation of the result set, in the exact
	// sense the existing state already names -- so it routes through the
	// same branch rather than minting a new state. Done here, in the
	// registry, so no provider can count omissions and forget to degrade.
	if result.OmittedCount > 0 {
		result.Truncated = true
		if strings.TrimSpace(result.Reason) == "" {
			result.Reason = "canonical fact rows were omitted"
		}
		result.Reason = fmt.Sprintf("%s (omitted %d)", result.Reason, result.OmittedCount)
	}
	if result.Truncated {
		result.State = SourceTruncated
		if strings.TrimSpace(result.Reason) == "" {
			result.Reason = "canonical fact result was truncated"
		}
	}
	if stateRejectsFacts(result.State) && len(result.Facts) > 0 {
		return rejectFactResult(factResultRejectedStateCarriesFacts, fmt.Errorf("source state %q cannot return facts", result.State))
	}
	for _, subject := range result.EvaluatedSubjects {
		if _, ok := allowed[canonicalFactSubjectKey(subject)]; !ok {
			return rejectFactResult(factResultRejectedEvaluatedSubject, fmt.Errorf("provider reported evaluation of subject %q outside the investigation set", subject.CanonicalID))
		}
	}
	accepted := make([]CanonicalFact, 0, len(result.Facts))
	for index := range result.Facts {
		fact := result.Facts[index]
		if fact.Kind != capability.Kind || fact.Kind != query.Kind {
			return rejectFactResult(factResultRejectedFactKind, fmt.Errorf("provider returned fact kind %q for capability %q", fact.Kind, capability.Kind))
		}
		if _, ok := allowed[canonicalFactSubjectKey(fact.Subject)]; !ok {
			return rejectFactResult(factResultRejectedFactSubjectOutsideSet, fmt.Errorf("provider returned subject %q outside the investigation set", fact.Subject.CanonicalID))
		}
		if err := fact.Subject.Validate(); err != nil {
			return rejectFactResult(factResultRejectedFactSubject, fmt.Errorf("provider fact subject: %w", err))
		}
		if fact.Source == "" {
			fact.Source = capability.Name
		}
		if fact.SourceVersion == "" {
			fact.SourceVersion = result.Version
		}
		if fact.SourceState == "" {
			fact.SourceState = result.State
		}
		// Codex round-1 F3: the RESULT state was validated above, but until
		// now an individual fact's own SourceState was not. That gap is not
		// cosmetic -- the evidence requirement immediately below is keyed on
		// this exact field, so a fact carrying any state other than
		// available/stale silently skips the RequiresEvidence check. A
		// provider could therefore return an evidence-free fact inside a
		// perfectly ordinary available result just by stamping the fact
		// itself with an impossible state.
		//
		// Two things are rejected. A state outside the provider-legal set
		// catches SourcePruned, which is a planner verdict a provider must
		// never mint (a provider claiming to have pruned itself has by
		// definition already run). A state that rejects facts catches the
		// rest of the bypass: no_data, unavailable, unconfigured,
		// unauthorized, conflicted, and not_applicable all mean "there is no
		// fact here", so a fact wearing one is self-contradicting.
		if !validFactSourceState(fact.SourceState) {
			return rejectFactResult(factResultRejectedFactSourceState, fmt.Errorf("provider returned fact with invalid source state %q", fact.SourceState))
		}
		if stateRejectsFacts(fact.SourceState) {
			return rejectFactResult(factResultRejectedFactStateCarriesFacts, fmt.Errorf("provider returned fact with source state %q, which cannot carry facts", fact.SourceState))
		}
		// Codex round-2 R2-1: the evidence requirement is now keyed on the
		// capability ALONE, not on the fact's state.
		//
		// The old form excluded SourceTruncated, which is legitimately
		// fact-bearing -- the registry itself mints that state when the
		// bundle cap trims a result -- so an evidence-requiring provider
		// could return an evidence-FREE truncated fact and have it accepted.
		// Truncation says "there are more facts than these", never "these
		// facts need less grounding".
		//
		// Naming states here is also redundant now: the two guards above
		// leave exactly available, stale, and truncated reachable
		// (validFactSourceState minus stateRejectsFacts), and all three are
		// fact-bearing. So the state test could only ever weaken the
		// requirement, never strengthen it.
		if err := fact.Validate(capability.RequiresEvidence); err != nil {
			return rejectFactResult(factResultRejectedFact, fmt.Errorf("provider fact: %w", err))
		}
		accepted = append(accepted, fact)
	}
	// Nothing above this line writes to the bundle: a refused result
	// contributes no fact and no evaluation.
	bundle.Facts = append(bundle.Facts, accepted...)
	if result.State == SourceAvailable {
		if bundle.EvaluatedSubjects == nil {
			bundle.EvaluatedSubjects = FactReadSubjects{}
		}
		bundle.EvaluatedSubjects.add(capability.Kind, result.EvaluatedSubjects)
	}
	bundle.Versions[capability.Kind] = result.Version
	if result.Watermark != "" {
		bundle.Watermarks[capability.Kind] = result.Watermark
	}
	// The kind's coverage source carries the request-level note; a subject's
	// own coverage row carries only the reason true of every subject of the
	// kind. The two are kept apart here, never recovered by editing the joined
	// text.
	if bundle.kindReasons == nil {
		bundle.kindReasons = map[FactKind]string{}
	}
	bundle.kindReasons[capability.Kind] = clampCoverageText(factCoverageReason(result.State, result.Reason), maxCoverageReasonLength)
	appendFactCoverage(bundle, capability.Kind, result.State, result.ObservedAt, result.Watermark, CombineRequestNote(result.Reason, result.RequestNote), detailSpec)
	// F1: only a provider that actually CONTRIBUTED counts toward the
	// composed grain. A degraded or empty provider reporting a grain
	// would let a source that answered nothing coarsen the whole answer.
	//
	// Round-2 F3: "contributing" means FACTS RETAINED, not
	// State == SourceAvailable. The narrower test silently dropped the
	// grain of a truncated or stale provider whose facts this bundle
	// KEPT -- so a mix of an instant-grain provider and a truncated
	// day-grain one composed to instant, overstating the answer's
	// precision on exactly the data it was built from.
	//
	// factsRetained is the same predicate the retention branch above
	// uses, called from one place so the two cannot drift apart again.
	if factsRetained(result.State, len(result.Facts)) {
		bundle.TemporalGrain = coarsestGrain(bundle.TemporalGrain, result.Grain)
	}
	return nil
}

// maxCoverageReasonLength READS ContextFabricSourceObservation's own bound
// on Reason rather than restating it. Every coverage reason this package
// emits funnels through appendFactCoverage, so clamping here is what keeps
// a long provider reason -- or, since CHAOS-3783, a provider reason with a
// planner narrowing note prefixed onto it -- from pushing the finished
// result past its own contract and failing validation for the whole
// investigation. Truncating an explanation is strictly better than losing
// the answer that carried it.
//
// It was a hand-copied literal whose comment claimed it "mirrors" the
// contract (CHAOS-3746). A mirror holds only until one side moves:
// narrowing the contract would have left this clamp emitting results the
// validator rejects in full, which is the whole answer lost over an
// explanation.
const maxCoverageReasonLength = contractsv1.ContextFabricSourceObservationReasonMaxLength

// maxCoverageDegradedReasonLength is ContextFabricCoverage's own bound on one
// DegradedReasons entry, read the same way. It happens to equal the Reason
// bound, but they are separate contract limits on separate strings and a
// degraded entry is a LONGER string than the reason it is built from (it
// carries a "<kind>: " prefix), so they are derived independently rather
// than sharing one constant by coincidence.
const maxCoverageDegradedReasonLength = contractsv1.ContextFabricCoverageDegradedReasonMaxLength

// coarsestGrain returns whichever of two grains speaks for the LARGER
// span, because an answer is only as precise as its least precise
// contributing source. day is coarser than instant; an empty grain (a
// provider that did not answer temporally) never coarsens anything.
func coarsestGrain(current, candidate TemporalGrain) TemporalGrain {
	if candidate == "" {
		return current
	}
	if current == GrainDay || candidate == GrainDay {
		return GrainDay
	}
	if current == "" {
		return candidate
	}
	return current
}

// coverageDetailSpec (CHAOS-4690) carries the STRUCTURED half of one
// coverage observation into appendFactCoverage — the same decision the
// composed reason string states, as fields. Code may be left empty: an
// observation that degrades or carries a reason without an explicit code
// (a provider's own state/reason, or a merge-induced truncation) defaults
// to fact_provider_reported, so a degraded reason can never be appended
// without its paired detail (the dual-write derivation depends on that).
type coverageDetailSpec struct {
	Code            contractsv1.ContextFabricCoverageDetailCode
	ScopeGap        *FactScopeGap
	SupportedKinds  []SubjectKind
	SkippedKinds    []SubjectKind
	NarrowedDropped int
	Narrowed        bool
}

// factDetailSpecForRead derives the read-path spec from the plan entry, per
// the settled design's fixed code precedence: fact_scope_unexpanded >
// fact_read_failed > fact_provider_reported > fact_narrowed. Narrowing
// rides as fields on whichever code wins.
func factDetailSpecForRead(planned factPlanEntry, capability FactCapability, failed bool, providerReason string) coverageDetailSpec {
	spec := coverageDetailSpec{
		SupportedKinds: capability.SupportedSubjectKinds,
	}
	if planned.Narrowed {
		spec.Narrowed = true
		spec.SkippedKinds = planned.UnsupportedKinds
		spec.NarrowedDropped = planned.NarrowedDropped
	}
	switch {
	case planned.ScopeGap != nil:
		spec.Code = contractsv1.ContextFabricCoverageDetailFactScopeUnexpanded
		spec.ScopeGap = planned.ScopeGap
	case failed:
		spec.Code = contractsv1.ContextFabricCoverageDetailFactReadFailed
	case strings.TrimSpace(providerReason) != "":
		spec.Code = contractsv1.ContextFabricCoverageDetailFactProviderReported
	case planned.Narrowed:
		spec.Code = contractsv1.ContextFabricCoverageDetailFactNarrowed
	}
	return spec
}

// factCoverageReason is the reason a kind's coverage observation carries: the
// provider's own, or the state sentence when a non-available result gave none.
func factCoverageReason(state SourceState, reason string) string {
	if strings.TrimSpace(reason) == "" && state != SourceAvailable {
		return "canonical fact capability returned " + string(state)
	}
	return withoutProviderPackageLabel(reason)
}

func appendFactCoverage(bundle *CanonicalFactBundle, kind FactKind, state SourceState, observedAt *time.Time, watermark, reason string, spec coverageDetailSpec) {
	reason = factCoverageReason(state, reason)
	clampedReason := clampCoverageText(reason, maxCoverageReasonLength)
	bundle.Coverage.Sources = append(bundle.Coverage.Sources, SourceObservation{
		Source: "canonical_fact:" + string(kind), State: state, ObservedAt: observedAt, Watermark: watermark,
		Reason: clampedReason,
	})
	degrades := factStateDegrades(state)
	var degradedEntry string
	if degrades {
		bundle.Coverage.Partial = true
		// Codex round-2 R2-3: clamp the COMPOSED string, not its ingredients.
		// Clamping reason first and then prefixing "<kind label>: " pushed the
		// result back over the bound by exactly the prefix length, producing
		// a DegradedReasons entry the contract validator rejects -- which
		// fails the whole investigation, the outcome this clamping exists to
		// prevent. A narrowed provider that fails with a long reason is the
		// live path: the narrowing note and the failure reason are
		// concatenated before they ever reach here.
		degradedEntry = clampCoverageText(factKindPrefix(kind)+": "+reason, maxCoverageDegradedReasonLength)
		bundle.Coverage.DegradedReasons = append(bundle.Coverage.DegradedReasons, degradedEntry)
	}
	// CHAOS-4690: the paired structured detail. Minted for every
	// observation that says anything (a degrading state, a non-available
	// state, or any reason at all); the plain available-and-silent row gets
	// none. Degrading is EXACTLY factStateDegrades — never a second table
	// (sol r1 F2) — and a degrading observation ALWAYS gets a detail whose
	// Raw is the exact DegradedReasons entry just appended, so the
	// derivation pairing (contracts validateCoverageDetails) holds by
	// construction.
	if !degrades && state == SourceAvailable && strings.TrimSpace(reason) == "" {
		return
	}
	code := spec.Code
	if code == "" {
		code = contractsv1.ContextFabricCoverageDetailFactProviderReported
	}
	// A narrowed read whose provider then reported a non-available state is
	// a provider-reported observation with narrowing riding along — the
	// sole-cause fact_narrowed code is reserved for the available-and-silent
	// narrowed read (settled design's precedence rule).
	if code == contractsv1.ContextFabricCoverageDetailFactNarrowed && state != SourceAvailable {
		code = contractsv1.ContextFabricCoverageDetailFactProviderReported
	}
	detail := CoverageDetail{
		// Provisional per-bundle ordinal id: mergeCoverage re-mints the
		// final result-wide "cov-NN" ids after normalization; this id
		// exists so a bundle's own Coverage is contract-valid standalone.
		DetailID:    fmt.Sprintf("cov-fact-%02d", len(bundle.Coverage.Details)+1),
		Source:      "canonical_fact:" + string(kind),
		Code:        code,
		Degrading:   degrades,
		FactKind:    kind,
		SourceState: state,
		Narrowed:    spec.Narrowed,
	}
	if len(spec.SupportedKinds) > 0 {
		detail.SupportedKinds = append([]SubjectKind(nil), spec.SupportedKinds...)
	}
	if spec.Narrowed {
		detail.SkippedKinds = append([]SubjectKind(nil), spec.SkippedKinds...)
		if code == contractsv1.ContextFabricCoverageDetailFactNarrowed {
			dropped := spec.NarrowedDropped
			detail.Count = &dropped
		}
	}
	if spec.ScopeGap != nil {
		detail.ScopeOutcome = string(spec.ScopeGap.Outcome)
		detail.OriginKind = spec.ScopeGap.OriginKind
		detail.Policy = string(spec.ScopeGap.Policy)
		detail.Basis = string(spec.ScopeGap.Basis)
	}
	if degrades {
		detail.Raw = degradedEntry
	} else {
		detail.Raw = clampedReason
	}
	detail.Label = contractsv1.ComposeCoverageDetailLabel(detail)
	bundle.Coverage.Details = append(bundle.Coverage.Details, detail)
}

// clampCoverageText bounds one coverage string to the contract's limit.
//
// The bound is a RUNE count (contractsv1.stringLengthBetween uses
// utf8.RuneCountInString), so this truncates by runes -- a byte slice would
// both mis-measure multi-byte text and be able to cut a rune in half.
//
// It also normalizes whitespace, because DegradedReasons entries must
// satisfy strings.TrimSpace(value) == value: truncating mid-string can
// easily land on a space, which would fail validation for a reason that has
// nothing to do with length.
//
// Leading whitespace is removed BEFORE truncating, which is what makes the
// result provably non-empty: the retained prefix then starts with a
// non-space rune, so trimming its tail can never empty it. Trimming only
// after truncating would leave a value whose first `maximum` runes are all
// spaces collapsing to "", and an empty reason on a non-available source is
// itself a contract violation.
func clampCoverageText(value string, maximum int) string {
	value = strings.TrimSpace(value)
	if maximum <= 0 || utf8.RuneCountInString(value) <= maximum {
		return value
	}
	return strings.TrimRightFunc(string([]rune(value)[:maximum]), unicode.IsSpace)
}

func validateCanonicalFactRequest(request CanonicalFactRequest) error {
	if request.workItemTuple {
		if err := validateWorkItemTupleFactRequest(request); err != nil {
			return err
		}
	}
	if len(request.Requirements) == 0 {
		return ErrNoFactRequirements
	}
	if len(request.Requirements) > 64 {
		return fmt.Errorf("canonical fact request requires bounded fact requirements: %d requirements", len(request.Requirements))
	}
	allowed := investigationScopeSubjectSet(request)
	if len(allowed) == 0 {
		// CHAOS-3810/CHAOS-3811: classified, not bare. The rejection itself
		// is correct -- a fact read with no subject is meaningless -- but as
		// an unclassified error it reached the investigation route's final
		// fallthrough and surfaced as a 500 internal_error with
		// retryable=false. See ErrNoInvestigationSubjects.
		return fmt.Errorf("%w: canonical fact request requires discovered subjects or a cohort", ErrNoInvestigationSubjects)
	}
	// Codex round-8 F1: subject UNIQUENESS is decided here too, before any
	// pruning short-circuit -- the same family as the round-5 scope fix.
	//
	// buildFactQuery has always rejected a duplicated subject, and both the
	// v1 schema (uniqueItems) and ContextFabricSubjectResolution's validator
	// reject one on the wire. But when every requirement prunes, no provider
	// is queried, so buildFactQuery never runs and its rejection never
	// fires: an invalid request returned SUCCESS with pruned coverage. An
	// invalid request is an error even when nothing would have run --
	// validity is a property of the request, not of how much work it happens
	// to imply.
	//
	// Checked in two places because those are the two lists that can carry a
	// duplicate: the investigation-wide scope (used whenever a requirement
	// names no subjects of its own) and each explicit requirement list.
	//
	// Relationship to buildFactQuery's own uniqueness check, stated
	// precisely: this is equivalent for every request buildFactQuery would
	// have judged, and STRICTER for a duplicate confined to subjects that
	// narrowing drops. buildFactQuery sees the narrowed list; this sees the
	// raw one. Duplicates share a kind, so narrowing keeps or drops both
	// together and the two agree whenever the duplicate is among supported
	// subjects. Being stricter is the contract-correct direction: the v1
	// schema's uniqueItems forbids a duplicate outright, whether or not any
	// capability would have queried it.
	if duplicate, found := firstDuplicateSubject(investigationScopeSubjects(request)); found {
		return fmt.Errorf("canonical fact request subjects must be unique: %q appears more than once", duplicate.CanonicalID)
	}
	seenKinds := make(map[FactKind]struct{}, len(request.Requirements))
	for _, requirement := range request.Requirements {
		if !validFactCapabilityKind(requirement.Kind) {
			return fmt.Errorf("unsupported fact kind %q", requirement.Kind)
		}
		if _, exists := seenKinds[requirement.Kind]; exists {
			return fmt.Errorf("duplicate fact requirement %q", requirement.Kind)
		}
		seenKinds[requirement.Kind] = struct{}{}
		// Codex round-5 R5-1: an explicit requirement.Subjects list is
		// checked for SCOPE here, before the planner runs.
		//
		// The list is a caller ASSERTION -- "read this kind for exactly
		// these subjects" -- and naming a subject outside the investigation
		// set is an error about the caller's request, not a statement about
		// what a capability can answer. buildFactQuery has always rejected
		// it; but once pruning was introduced, a wholly-unsupported explicit
		// list was pruned BEFORE that check could run, so an out-of-scope
		// request quietly became a success with zero facts and a pruned
		// coverage entry. Pruning must never swallow a scope violation.
		//
		// The ordering is the fix: validate the assertion, then plan. The
		// planner's fail-open rule already says an explicit Subjects list is
		// honored unchanged, and honoring a list includes honoring its
		// errors. buildFactQuery keeps its own identical check as the
		// defensive invariant behind this one.
		for _, subject := range requirement.Subjects {
			if _, ok := allowed[canonicalFactSubjectKey(subject)]; !ok {
				return fmt.Errorf("fact capability %s: subject %q is outside the discovered investigation set", requirement.Kind, subject.CanonicalID)
			}
		}
		if duplicate, found := firstDuplicateSubject(requirement.Subjects); found {
			return fmt.Errorf("fact capability %s: fact query subjects must be unique: %q appears more than once", requirement.Kind, duplicate.CanonicalID)
		}
	}
	return nil
}

// firstDuplicateSubject reports the first subject that appears twice in
// subjects, keyed the same way scope membership is (kind + canonical ID), so
// "duplicate" means exactly what "in scope" means and the two cannot drift.
func firstDuplicateSubject(subjects []SubjectRef) (SubjectRef, bool) {
	seen := make(map[string]struct{}, len(subjects))
	for _, subject := range subjects {
		key := canonicalFactSubjectKey(subject)
		if _, exists := seen[key]; exists {
			return subject, true
		}
		seen[key] = struct{}{}
	}
	return SubjectRef{}, false
}

func canonicalFactSubjectKey(subject SubjectRef) string {
	return string(subject.Kind) + "\x00" + subject.CanonicalID
}

// FactSubjectKey is canonicalFactSubjectKey, exported so a FactScopeExpander
// implementation in another package (devhealthfacts) can key
// FactScopeExpansionResult.TargetBasis with the EXACT same key the resolver
// looks it up by (CHAOS-4101), rather than duplicating the "Kind + NUL +
// CanonicalID" format and risking the two drifting apart.
func FactSubjectKey(subject SubjectRef) string {
	return canonicalFactSubjectKey(subject)
}

// failureIsBudgetStop reports whether the failure is a stop at the read budget:
// its class says so, or it is a read_failed (or unclassified) failure that
// carries the ClickHouse bytes-to-read code. A code on any other class (a
// contended read, a rejected result) never turns that class into budget advice.
func failureIsBudgetStop(failure *FactReadFailure) bool {
	if failure.Class == FactReadFailureBudgetExceeded {
		return true
	}
	if failure.SourceCode != clickHouseBytesToReadCode {
		return false
	}
	return failure.Class == FactReadFailureReadFailed || !knownFactReadFailureClass(failure.Class)
}

func classifyFactReadError(kind FactKind, err error) (SourceState, string) {
	label := contractsv1.ContextFabricFactKindLabel(contractsv1.ContextFabricFactKind(kind))
	var failure *FactReadFailure
	if errors.As(err, &failure) && validFactSourceState(failure.State) {
		switch failure.Reason {
		case factResultRejectedReason:
			return failure.State, failure.Error()
		case factReadTimedOutReason:
			return failure.State, "The " + label + " read timed out; the facts for it are not shown."
		case FactReadMemoryLimitReason:
			return failure.State, "The " + label + " read stopped at its memory limit; the facts for it are not shown."
		}
		// The served sentence is keyed on the closed class and ClickHouse code,
		// never on the provider's wording: the Reason, the numbers and the
		// cause stay in the log.
		switch {
		case failureIsBudgetStop(failure) && !failure.FixedScope:
			return failure.State, "The " + label + " read needed more data than one answer may read; narrow the window or the subject; the facts for it are not shown."
		case failure.Class == FactReadFailureContended:
			return failure.State, "The " + label + " read did not complete because the system was busy; try again later; the facts for it are not shown."
		case failure.SourceCode == clickHouseTimeoutExceededCode,
			failure.Class != FactReadFailureBudgetExceeded && errors.Is(err, context.DeadlineExceeded):
			return failure.State, "The " + label + " read timed out; the facts for it are not shown."
		}
		return failure.State, "The " + label + " read failed; the facts for it are not shown."
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return SourceUnavailable, "The " + label + " read timed out; the facts for it are not shown."
	}
	return SourceUnavailable, "The " + label + " read failed; the facts for it are not shown."
}

// logFactReadFailure keeps the provider's own wording of a failed read in the
// server log, where it can help an operator, and out of the served coverage.
func (r *FactCapabilityRegistry) logFactReadFailure(ctx context.Context, kind FactKind, err error) {
	if r == nil || r.logger == nil || err == nil {
		return
	}
	var failure *FactReadFailure
	class := FactReadFailureNotTyped
	var sourceCode int32
	var fixedScope bool
	if errors.As(err, &failure) {
		class = failure.Class
		if !knownFactReadFailureClass(class) {
			class = FactReadFailureUnclassified
		}
		sourceCode = failure.SourceCode
		fixedScope = failure.FixedScope
	}
	attrs := []any{
		"kind", SanitizeLogAttr(string(kind)),
		"error_type", SanitizeLogAttr(fmt.Sprintf("%T", err)),
		"provider_reason", SanitizeLogAttr(string(class)),
	}
	if sourceCode != 0 {
		attrs = append(attrs, "clickhouse_code", int(sourceCode))
	}
	if fixedScope {
		attrs = append(attrs, "fixed_scope", true)
	}
	attrs = append(attrs, requestIDLogAttrs(ctx)...)
	r.logger.WarnContext(ctx, "context fabric fact read failed", attrs...)
}

func sortCanonicalFacts(facts []CanonicalFact) {
	keys := make([]string, len(facts))
	for i := range facts {
		keys[i] = canonicalFactTieKey(facts[i])
	}
	order := make([]int, len(facts))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(a, b int) bool {
		i, j := order[a], order[b]
		if facts[i].Kind != facts[j].Kind {
			return factKindOrder(facts[i].Kind) < factKindOrder(facts[j].Kind)
		}
		if facts[i].Subject.Kind != facts[j].Subject.Kind {
			return facts[i].Subject.Kind < facts[j].Subject.Kind
		}
		if facts[i].Subject.CanonicalID != facts[j].Subject.CanonicalID {
			return facts[i].Subject.CanonicalID < facts[j].Subject.CanonicalID
		}
		if facts[i].Source != facts[j].Source {
			return facts[i].Source < facts[j].Source
		}
		return keys[i] < keys[j]
	})
	sorted := make([]CanonicalFact, len(facts))
	for position, index := range order {
		sorted[position] = facts[index]
	}
	copy(facts, sorted)
}

// canonicalFactTieKey is the last tie-break of sortCanonicalFacts: the stable
// serialisation (map keys sorted by encoding/json) of everything the fact
// carries beyond kind, subject and source, so two facts that share those three
// keep one order however the provider returned them.
func canonicalFactTieKey(fact CanonicalFact) string {
	encoded, err := json.Marshal(struct {
		Label          string               `json:"l"`
		Fields         map[string]FactValue `json:"f"`
		ObservedAt     *time.Time           `json:"o"`
		EventAt        *time.Time           `json:"e"`
		EvidenceRefIDs []string             `json:"r"`
		SourceState    SourceState          `json:"s"`
		SourceVersion  string               `json:"v"`
	}{fact.Subject.Label, fact.Fields, fact.ObservedAt, fact.EventAt, fact.EvidenceRefIDs, fact.SourceState, fact.SourceVersion})
	if err != nil {
		return ""
	}
	return string(encoded)
}

func factKindOrder(kind FactKind) int {
	order := map[FactKind]int{
		FactIdentity: 0, FactMembership: 1, FactStatus: 2, FactActualCompletion: 3,
		FactWork: 4, FactBlockers: 5, FactRequiredChildren: 6, FactPullRequests: 7,
		FactReviews: 8, FactContinuousIntegration: 9, FactDeployments: 10,
		FactIncidents: 11, FactMetrics: 12, FactHealth: 13, FactWorkload: 14,
		FactInvestment: 15, FactReadiness: 16, FactOperationalDeficiencies: 17,
		FactSourceHealth: 18, FactEvidence: 19, FactFlow: 20, FactLandscape: 21, FactSecurityAlerts: 22,
		FactCommitment: 23, FactFileHotspots: 24,
	}
	if value, ok := order[kind]; ok {
		return value
	}
	return len(order)
}

// stateRejectsFacts lists the states that cannot coexist with facts.
// SourcePruned joins them (CHAOS-3783): the provider was never called, so a
// fact attributed to a pruned capability would have no origin at all.
// factsRetained reports whether this provider's facts actually reached the
// bundle -- the single definition of "contributed", shared by the
// fact-retention check and the temporal-grain composition so a state that
// keeps facts can never be one that skips reporting its grain (round-2
// F3). A provider that returned no facts contributes nothing either way.
func factsRetained(state SourceState, factCount int) bool {
	return factCount > 0 && !stateRejectsFacts(state)
}

func stateRejectsFacts(state SourceState) bool {
	switch state {
	case SourceUnavailable, SourceUnconfigured, SourceUnauthorized, SourceNoData, SourceConflicted, SourceNotApplicable, SourcePruned:
		return true
	default:
		return false
	}
}

// factStateDegrades lists the states that make an answer partial.
//
// SourcePruned is deliberately NOT among them (CHAOS-3783). Every other
// non-available state means something the answer wanted is missing -- the
// source was unreachable, unconfigured, truncated, or in conflict. A prune
// means the planner proved the source had nothing to contribute to THIS
// question, so nothing is missing and the answer is not degraded. Marking it
// partial would train every consumer to treat a correctly-scoped
// investigation as a compromised one, and would make Coverage.Partial
// useless as a signal exactly as pruning became routine.
func factStateDegrades(state SourceState) bool {
	switch state {
	case SourceStale, SourceUnavailable, SourceUnconfigured, SourceUnauthorized, SourceTruncated, SourceConflicted:
		return true
	default:
		return false
	}
}

// validFactSourceState bounds what a PROVIDER may return. SourcePruned is
// absent on purpose: it is a planner verdict, minted only by ReadFacts, and
// a provider claiming to have pruned itself has by definition already run.
func validFactSourceState(state SourceState) bool {
	switch state {
	case SourceAvailable, SourceStale, SourceUnavailable, SourceUnconfigured, SourceUnauthorized, SourceNoData, SourceTruncated, SourceConflicted, SourceNotApplicable:
		return true
	default:
		return false
	}
}

func validFactCapabilityKind(kind FactKind) bool {
	switch kind {
	case FactIdentity, FactMembership, FactStatus, FactActualCompletion, FactWork, FactBlockers, FactRequiredChildren, FactPullRequests, FactReviews, FactContinuousIntegration, FactDeployments, FactIncidents, FactMetrics, FactHealth, FactWorkload, FactInvestment, FactReadiness, FactOperationalDeficiencies, FactSourceHealth, FactEvidence, FactFlow, FactLandscape, FactSecurityAlerts, FactCommitment, FactFileHotspots:
		return true
	default:
		return false
	}
}

func uniqueSubjectKinds(values []SubjectKind) bool {
	seen := make(map[SubjectKind]struct{}, len(values))
	for _, value := range values {
		if value == "" {
			return false
		}
		if _, exists := seen[value]; exists {
			return false
		}
		seen[value] = struct{}{}
	}
	return true
}

func uniqueBoundedParameters(values []string) bool {
	seen := make(map[string]struct{}, len(values))
	for _, value := range values {
		if strings.TrimSpace(value) != value || value == "" || len(value) > 128 {
			return false
		}
		if _, exists := seen[value]; exists {
			return false
		}
		seen[value] = struct{}{}
	}
	return true
}

func supportsSubjectKind(values []SubjectKind, target SubjectKind) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

// workItemOwnFact reports whether a fact kind reads a work item's own row:
// its status, its title, its completion. The requested repository scope
// selected the work item; it does not filter the work item's own row again.
func workItemOwnFact(kind FactKind) bool {
	return kind == FactStatus || kind == FactWork || kind == FactActualCompletion
}

// onlyLinkScopedWorkItems reports whether every subject is a work item this
// request's link predicate admitted under the requested scope
// (CanonicalFactRequest.LinkScopedSubjects). Any other subject in the query (a
// work item selected by its own repository, a subject the fact scope derived,
// another kind) keeps the requested scope on the whole query.
func onlyLinkScopedWorkItems(request CanonicalFactRequest, subjects []SubjectRef) bool {
	linked := make(map[string]bool, len(request.LinkScopedSubjects))
	for _, subject := range request.LinkScopedSubjects {
		if subject.Kind == SubjectWorkItem {
			linked[canonicalFactSubjectKey(subject)] = true
		}
	}
	for _, subject := range subjects {
		if !linked[canonicalFactSubjectKey(subject)] {
			return false
		}
	}
	return len(subjects) > 0
}

func factCountOfKind(facts []CanonicalFact, kind FactKind) int {
	count := 0
	for _, fact := range facts {
		if fact.Kind == kind {
			count++
		}
	}
	return count
}

// factKindPrefix names a fact kind in plain words for a degraded-reason entry.
func factKindPrefix(kind FactKind) string {
	label := contractsv1.ContextFabricFactKindLabel(contractsv1.ContextFabricFactKind(kind))
	first, size := utf8.DecodeRuneInString(label)
	return string(unicode.ToUpper(first)) + label[size:]
}

// withoutProviderPackageLabel drops the Go package label a provider puts in
// front of its own sentence ("devhealthfacts: ..."): it names code, not
// anything a reader can use, and a served reason is a plain sentence.
func withoutProviderPackageLabel(reason string) string {
	return strings.ReplaceAll(reason, "devhealthfacts: ", "")

}

// CombineRequestNote joins a request-level note to a kind reason, note first.
func CombineRequestNote(reason, note string) string {
	switch {
	case strings.TrimSpace(note) == "":
		return reason
	case strings.TrimSpace(reason) == "":
		return note
	case strings.Contains(reason, note):
		return reason
	}
	return note + "; " + reason
}

// failedReadResult carries what a failed read still knows to the ledger: the
// request-level note a provider attached to its failure, or nothing.
func failedReadResult(err error) *FactProviderResult {
	var failure *FactReadFailure
	if !errors.As(err, &failure) || strings.TrimSpace(failure.RequestNote) == "" {
		return nil
	}
	return &FactProviderResult{RequestNote: failure.RequestNote}
}
