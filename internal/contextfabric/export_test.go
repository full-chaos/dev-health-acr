package contextfabric

import (
	"context"
	"testing"
	"time"

	contractsv1 "github.com/full-chaos/dev-health-acr/internal/contracts/v1"
	"github.com/full-chaos/dev-health-acr/internal/storage"
)

// Test-only exports, the standard Go pattern: this file is compiled into
// the package for the test binary and nothing else, so the external
// contextfabric_test package can reach package internals WITHOUT widening
// the production surface.
//
// It exists because the N2 parity property has to compare a GENERATED seed
// against the CHAOS-4347 status composition, and that composition is
// unexported package state. Exporting it for real would invite a
// production reader, and the whole point of the parity property is that
// the composition is the thing being RETIRED -- it is a reference for the
// proof, not an API.

// StatusCategoryCompositionForTest returns a copy of the CHAOS-4347
// status-category composition: the ruled subject-kind -> fact-kind set
// that a bare `status` requirement expands into today.
//
// A COPY, not the map: a test that sorted or appended in place would
// corrupt the composition for the engine's own tests in the same binary,
// and the resulting failure would point anywhere but here.
func StatusCategoryCompositionForTest() map[SubjectKind][]FactKind {
	out := make(map[SubjectKind][]FactKind, len(statusCategoryFactKindComposition))
	for subject, kinds := range statusCategoryFactKindComposition {
		out[subject] = append([]FactKind(nil), kinds...)
	}
	return out
}

// ---------------------------------------------------------------------------
// The SIX PLANNING AUTHORITIES (design 13.8a), reached for the parity proof.
//
// Every shim below CALLS the production authority. None of them
// re-implements one, and that is the whole discipline: an expectation
// computed by a transcription of the thing it is checking is decided by
// the transcription, and this package's own review history carries three
// instances of exactly that defect.
//
// They live here rather than on the production surface for the reason the
// file header already gives for the status composition: these functions
// are REFERENCES FOR A RETIREMENT PROOF, not an API. A production reader
// of any of them would be a seventh planning authority.
// ---------------------------------------------------------------------------

// ComposeStatusCategoryRequirementsForTest runs AUTHORITY 1 --
// composeStatusCategoryRequirements (chaos4347_status_category_composition.go)
// -- against a requirement list and a subject set.
//
// The engine value carries no telemetry sink, which the production method
// nil-guards (recordCategoryFactComposition), so the composition runs and
// records nothing. The composition itself reads no engine state at all.
func ComposeStatusCategoryRequirementsForTest(requirements []FactRequirement, subjects []SubjectRef) []FactRequirement {
	engine := &Engine{}
	return engine.composeStatusCategoryRequirements(context.Background(), storage.Principal{OrgID: "org_parity"}, requirements, subjects)
}

// PlanFactKindsForTest runs AUTHORITY 3 -- planFactKinds
// (chaos4636_answer_plan.go) -- for a family definition and an
// interpretation.
//
// Passing a ZERO InterpretedQuestion isolates authority 3 from authority 2:
// planFactKinds unions the model's requirement kinds with the family's own
// contribution, so an empty model side leaves exactly what the FAMILY
// contributes. That separation is the only way the two can carry different
// verdicts, and they do.
//
// NIL REQUIREMENTS, FOR THE SAME REASON AND IT MATTERS MORE. planFactKinds
// now also unions the declared inputs of the turn's computed requirement
// rows, and that third source is the DERIVATION's, not this authority's.
// Handing the rows in here would make authority 3's measured contribution
// include the very kinds the derived rows supply, so the parity cell would
// compare the derivation against itself and report `subsumed` no matter what
// the authority actually contributes -- the proof clearing its own blocking
// cell by construction. The authority is what remains when the model side and
// the row side are both empty.
func PlanFactKindsForTest(definition QuestionFamilyDefinition, interpretation InterpretedQuestion) []FactKind {
	return planFactKinds(definition, interpretation, nil)
}

// CohortRankingFormulaKindsForTest returns a copy of AUTHORITY 4 --
// cohortRankingFormulaKinds (chaos4636_answer_plan.go), the five-kind set
// the engine appends FIRST and unconditionally whenever the resolved
// graph context carries a cohort (engine.go, inside `if
// graphContext.Cohort != nil`).
//
// A COPY, for the reason StatusCategoryCompositionForTest gives: the
// variable is package state shared with the engine's own tests in this
// binary.
func CohortRankingFormulaKindsForTest() []FactKind {
	return append([]FactKind(nil), cohortRankingFormulaKinds...)
}

// IsCohortSubjectAxisForTest exposes the predicate authority 3 uses to
// decide whether the ranking kinds are part of the plan, so the harness
// asks the PRODUCTION rule rather than re-listing the cohort axes.
func IsCohortSubjectAxisForTest(axis SubjectAxisKind) bool {
	return isCohortSubjectAxis(axis)
}

// ApplyCarriedPlanForTest runs AUTHORITY 6 -- applyCarriedPlan
// (chaos4636_plan_carry.go) -- and reports whether the carry applied.
//
// It is reached through a shim because the carry contributes no fact kinds
// at all: what it overlays is the FAMILY and the group axis, which is a
// planning authority precisely because the family is authority 3's input.
// The harness needs to demonstrate that, not assert it.
func ApplyCarriedPlanForTest(outcome QuestionFamilyOutcome, family QuestionFamily, groupKind SubjectKind) (QuestionFamilyOutcome, bool) {
	return applyCarriedPlan(outcome, planCarryResult{Outcome: PlanCarryHit, Family: family, GroupKind: groupKind})
}

// FactScopeEnabledOriginsForTest returns, per fact kind, the origin subject
// kinds whose scope-expansion rule is enabled (a COPY of the eligibility
// table, so a test cannot corrupt it).
func FactScopeEnabledOriginsForTest() map[FactKind][]SubjectKind {
	out := map[FactKind][]SubjectKind{}
	for _, row := range factScopeEligibility {
		if !row.Rule.Enabled {
			continue
		}
		out[row.Requirement] = append(out[row.Requirement], row.Origins...)
	}
	return out
}

// BootstrapDraftForTest is the acceptance bootstrap question's grounded draft.
func BootstrapDraftForTest() SynthesisDraft { return bootstrapDraft(acceptanceProject()) }

// InvestigateAcceptanceBootstrapForTest runs the acceptance bootstrap question
// through the real Engine, with the given runtime answering synthesis.
func InvestigateAcceptanceBootstrapForTest(t *testing.T, synthesis ModelRuntime) (InvestigationResult, error) {
	t.Helper()
	project := acceptanceProject()
	interpreter := fakeModelRuntime{interpreted: bootstrapInterpretation(), receipt: validModelReceiptFixture(ModelOperationInterpret)}
	engine, err := NewEngine(EngineDependencies{
		Interpreter: RuntimeQuestionInterpreter{Runtime: interpreter},
		Graph: &acceptanceGraphReader{
			resolution: SubjectResolution{Candidates: []SubjectCandidate{}, Committed: []SubjectRef{project}},
			context:    bootstrapGraphContext(project),
		},
		Facts: factReaderFunc(func(context.Context, storage.Principal, CanonicalFactRequest) (CanonicalFactBundle, error) {
			return bootstrapFactBundle(project), nil
		}),
		Synthesizer: RuntimeAnswerSynthesizer{Runtime: synthesis, Options: RuntimeAnswerSynthesizerOptions{ServiceVersion: "acceptance-test", Backend: "graph"}},
		Results:     newMapResultStore(),
	}, EngineOptions{
		ServiceVersion: "acceptance-test",
		Now:            func() time.Time { return time.Date(2026, 8, 12, 12, 0, 0, 0, time.UTC) },
		NewResultID:    func() string { return "result_acceptance01" },
	})
	if err != nil {
		t.Fatalf("NewEngine() error = %v", err)
	}
	request := validInvestigationRequestWithConfirmedWindow()
	request.Question = "What is the actual status of Ask Dev and what is driving it?"
	return engine.Investigate(context.Background(), acceptancePrincipal(), request)
}

// ClassifyWindowForFrameForTest is classifyWindowFor over a pull request
// status frame when handleState is true, and over no frame otherwise
// (CHAOS-12595 line certification).
func ClassifyWindowForFrameForTest(interpreted InterpretedQuestion, handleState bool) WindowClassOutcome {
	if !handleState {
		return classifyWindowFor(interpreted, nil)
	}
	return classifyWindowFor(interpreted, handleStateFrame(SubjectPullRequest, []InvestigationGoal{GoalAssessState}, TemporalIntentCurrent))
}

// DecideInferredWindowGateForTest is decideInferredWindowGate over offer
// material that asks beyond the window when beyondWindow is true, and over a
// series frame when series is true (CHAOS-4451 line certification).
func DecideInferredWindowGateForTest(beyondWindow, offersUnavailable, series bool) (InferredWindowGateDecision, InferredWindowGateBasis) {
	return DecideInferredWindowGateWithEmptyAsksForTest(beyondWindow, false, offersUnavailable, series)
}

// DecideInferredWindowGateWithEmptyAsksForTest adds CHAOS-12640's case: a
// need named with no option to pick (emptyAsks), when beyondWindow is false.
func DecideInferredWindowGateWithEmptyAsksForTest(beyondWindow, emptyAsks, offersUnavailable, series bool) (InferredWindowGateDecision, InferredWindowGateBasis) {
	var material StructureOfferMaterial
	if emptyAsks {
		material = StructureOfferMaterial{Missing: []StructureNeedKind{StructureNeedKind("subject_anchor")}}
	}
	if beyondWindow {
		material = chaos4234GatedMaterial()
	}
	var frame *QuestionFrame
	if series {
		frame = &QuestionFrame{Temporal: TemporalIntentTimeSeries}
	}
	return decideInferredWindowGate(material, offersUnavailable, frame)
}

// InterpretationTermsEventForTest is interpretationTermsEvent (CHAOS-12632
// line certification).
func InterpretationTermsEventForTest(question string, terms []string, statedKind SubjectKind, probe QuestionHandleProbe) InterpretationTermsEvent {
	var frame *QuestionFrame
	if statedKind != "" {
		frame = handleStateFrame(statedKind, []InvestigationGoal{GoalAssessState}, TemporalIntentCurrent)
	}
	return interpretationTermsEvent(question, InterpretedQuestion{SubjectTerms: terms}, frame, probe)
}

// DrawnSunburstSelectionEventForTest drives the selector to a drawn sunburst and returns its decision event.
func DrawnSunburstSelectionEventForTest() RenderShapeSelectionEvent {
	_, event := selectRenderShapes(sunburstResultFor(contractsv1.ContextFabricSubjectRepository, sunburstShares()), themeShareFrame(), sunburstOptions())
	return event
}
