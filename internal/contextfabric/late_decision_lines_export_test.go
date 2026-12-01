package contextfabric

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"testing"
	"time"

	contractsv1 "github.com/full-chaos/dev-health-acr/internal/contracts/v1"
	"github.com/full-chaos/dev-health-acr/internal/observability"
	"github.com/full-chaos/dev-health-acr/internal/storage"
)

// engineLineBuffer is one JSON log both the default logger and the engine's
// telemetry write into.
type engineLineBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *engineLineBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *engineLineBuffer) bytes() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	return bytes.Clone(b.buf.Bytes())
}

// captureEngineLines routes the default logger to a JSON buffer at Debug for
// one test, and returns the buffer and the production engine sink over it.
// A caller does not run in parallel.
func captureEngineLines(t *testing.T) (*engineLineBuffer, SlogEngineTelemetry) {
	t.Helper()
	buf := &engineLineBuffer{}
	logger := slog.New(slog.NewJSONHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	previous := slog.Default()
	slog.SetDefault(logger)
	t.Cleanup(func() { slog.SetDefault(previous) })
	return buf, NewSlogEngineTelemetry(logger)
}

type failingReceiptSinkForTest struct{}

func (failingReceiptSinkForTest) RecordModelExecution(context.Context, storage.Principal, ModelExecutionReceipt) error {
	return errors.New("receipt store refused")
}

// EngineLineRequestIDForTest is the request id the engine line producers run
// under.
const EngineLineRequestIDForTest = "req_00000000000000000000000000000c14"

// EngineDecisionLinesForTest drives every engine decision line producer on
// each of its branches through the default logger and the production engine
// sink, and returns the JSON log they wrote.
func EngineDecisionLinesForTest(t *testing.T) []byte {
	t.Helper()
	buf, sink := captureEngineLines(t)
	ctx := observability.WithRequestID(context.Background(), EngineLineRequestIDForTest)
	principal := storage.Principal{OrgID: "org_1"}

	// The read origin state fold: a non-fact observation, a row the contract
	// refuses, a kind with no served source, and an unrooted read.
	member := Coverage{Sources: []SourceObservation{{Source: "canonical_fact:health", State: SourceAvailable}, {Source: "context-fabric:graph-validity-windows", State: SourceAvailable}}}
	group := Coverage{Sources: []SourceObservation{{Source: "canonical_fact:health", State: SourceNoData}, {Source: "context-fabric:graph-validity-windows", State: SourceNoData}}}
	readOriginStateCoverage(group, member, group, SubjectProject, SubjectTeam)
	refused := Coverage{Sources: []SourceObservation{{Source: "canonical_fact:health", State: ""}}}
	differing := Coverage{Sources: []SourceObservation{{Source: "canonical_fact:health", State: SourceNoData}}}
	readOriginStateCoverage(differing, refused, differing, SubjectProject, SubjectTeam)
	available := Coverage{Sources: []SourceObservation{{Source: "canonical_fact:health", State: SourceAvailable}}}
	readOriginStateCoverage(Coverage{}, available, differing, SubjectProject, SubjectTeam)
	readOriginStateCoverage(differing, available, differing, "", SubjectTeam)

	// The coverage cap over its bound.
	var details []CoverageDetail
	var reasons []string
	for i := 0; i < contractsv1.ContextFabricCoverageEntriesMaxCount; i++ {
		detail := syntheticDegradingDetail(i)
		details = append(details, detail)
		reasons = append(reasons, detail.Raw)
	}
	failureDetail, err := newSynthesisModelFailureDetail(SynthesisFailureRejected)
	if err != nil {
		t.Fatal(err)
	}
	capCoverageEntriesToWriteBound(&InvestigationResult{Status: InvestigationDegraded, Coverage: Coverage{Details: append(details, failureDetail), DegradedReasons: reasons}})

	// A synthesis input reduced pass by pass to fit its bound.
	facts := make([]CanonicalFact, 4)
	for index := range facts {
		facts[index] = CanonicalFact{Kind: FactStatus, Subject: SubjectRef{Kind: SubjectWorkItem, CanonicalID: fmt.Sprintf("work_item_%03d", index)}}
	}
	input := SynthesisInput{}
	input.Facts.Facts = facts
	encode := func(_ string, given SynthesisInput, max int) ([]byte, error) {
		if len(given.Facts.Facts) <= 1 {
			return []byte(`{}`), nil
		}
		return nil, &ModelInputOverflow{Bytes: max + 1, MaxBytes: max}
	}
	if _, _, _, err := (RuntimeAnswerSynthesizer{}).encodeWithinInputBound(ctx, principal, input, encode, 1000, 1<<20); err != nil {
		t.Fatalf("encodeWithinInputBound() error = %v", err)
	}

	// One stored answer's derived number measure.
	stored := InvestigationResult{ResultID: "result_derived_1"}
	stored.Versions.SynthesisSource = SynthesisSourceServer
	sink.RecordDerivedNumberPhrasing(ctx, principal, stored, DerivedNumberPhrasing{DerivedValues: 2, Sentences: 1, Asserted: 1})

	// A facts-only answer tried and not served.
	(&Engine{}).logFactsOnlyFault(ctx, principal, FactsOnlyComposeFailed, context.DeadlineExceeded)

	// A degraded answer with no limitation of its own.
	withDegradedLimitationFallback(InvestigationResult{Status: InvestigationDegraded})

	// A failed composition over coverage that does not pair: neither the
	// failure detail nor the server details are filed.
	degradedInput := largeSynthesisInputFixture(3)
	degradedInput.Facts.Coverage.DegradedReasons = []string{"a read failed"}
	if _, err := (RuntimeAnswerSynthesizer{}).ComposeDegraded(ctx, principal, degradedInput, &SynthesisFailure{Class: SynthesisFailureRejected, cause: errors.New("x")}); err != nil {
		t.Fatalf("ComposeDegraded() error = %v", err)
	}

	// A work item breach degrade over coverage that does not pair.
	engine, _, breach, basis := validationStageFixture(t)
	breach.Coverage.Details = nil
	breach.Coverage.DegradedReasons = []string{"a read failed"}
	if _, failure := engine.degradeWorkItemModelBreach(ctx, principal, breach, basis); failure == nil {
		t.Fatal("the work item breach did not degrade")
	}

	// A disclosure set naming a detail the model was never shown.
	k7, team := k7Input(true)
	draft := k7Draft(k7, team, "compounding_risk")
	draft.CoverageDisclosures = []CoverageDisclosure{{DetailID: "cov-never-shown", Text: "A disclosure of a detail the model never saw."}}
	if _, err := (RuntimeAnswerSynthesizer{}).composeSynthesisResult(ctx, principal, k7, draft, validModelReceiptFixture(ModelOperationSynthesize), nil, nil); err != nil {
		t.Fatalf("composeSynthesisResult() error = %v", err)
	}

	// Coverage details whose degrading rows do not reconcile.
	mergeCoverageDetails([]CoverageDetail{syntheticDegradingDetail(0)}, nil, principal.OrgID)

	// The read planner: a valid plan beside a failing receipt sink, and a
	// plan refused for a kind it was not offered.
	planning := ReadPlanningInput{
		Question: "q", Reason: ReadFallbackReasonJudgmentUnservable, MemberKind: SubjectTeam,
		OfferedKinds: ReadPlanOfferedKinds(readFallbackTestCapabilities(), SubjectTeam),
		Capabilities: readFallbackTestCapabilities(), RequestID: "req_planner_sink",
	}
	RuntimeReadPlanner{Runtime: &scriptedReadPlanningRuntime{plan: ReadPlan{Steps: []ReadPlanStep{readsStep(FactMetrics)}}, receipt: planReadsReceipt("success")},
		Sink: failingReceiptSinkForTest{}}.PlanReads(ctx, principal, planning)
	planning.RequestID = "req_planner_refused"
	RuntimeReadPlanner{Runtime: &scriptedReadPlanningRuntime{plan: ReadPlan{Steps: []ReadPlanStep{readsStep(FactMetrics), readsStep(FactFileHotspots)}}, receipt: planReadsReceipt("success")},
		Sink: &recordingReceipts{}}.PlanReads(ctx, principal, planning)

	// The read requirement evaluator: an unrecognised quantifier, an
	// undeclared cause code, and a distributive requirement with no
	// population evidence and with no owner.
	health, flow := contractsv1.ContextFabricFactHealth, contractsv1.ContextFabricFactFlow
	unknown := readRequirement(CompletionQuantifierAtLeastOne)
	unknown.Quantifier = "quantifier_from_a_later_vocabulary"
	appendReadRequirementEvaluationsWithCover(nil, []contractsv1.ContextFabricPlanRequirement{unknown}, factCoverage(health, SourceAvailable), readPopulationEvidence{})
	const undeclared = contractsv1.ContextFabricCoverageDetailCode("fact_invented_by_a_future_producer")
	appendReadRequirementEvaluationsWithCover(nil, []contractsv1.ContextFabricPlanRequirement{readRequirement(CompletionQuantifierAtLeastOne)},
		codedCoverage(undeclared, health, health, SourceUnavailable), readPopulationEvidence{})
	operand := operandRequirement(SubjectTeam, CompletionQuantifierCorroborated, flow, health)
	operandCoverage := factCoverage(flow, SourceAvailable, health, SourceAvailable)
	appendReadRequirementEvaluationsWithCover(nil, []contractsv1.ContextFabricPlanRequirement{operand}, operandCoverage, readPopulationEvidence{})
	appendReadRequirementEvaluationsWithCover(nil, []contractsv1.ContextFabricPlanRequirement{operand}, operandCoverage, readPopulationEvidence{Present: true})

	// Scores withheld at the input and at the claims, the items left with no
	// claim, and a degraded composition's withheld scores.
	scored, scoredTeam := k7Input(false)
	synthesizer := RuntimeAnswerSynthesizer{FactCapabilities: k7Capabilities(), Telemetry: sink}
	synthesizer.withholdBareScores(ctx, principal, scored)
	claims := k7Draft(scored, scoredTeam, "compounding_risk")
	claims.Drivers[0].Category = "health"
	claims.Drivers[0].ClaimedFactIDs = []string{"claim_risk_1"}
	claims.ReadinessGaps = []Finding{{FindingID: "finding_only_01", Kind: "health", Summary: "s", Subjects: []SubjectRef{scoredTeam},
		EvidenceRefIDs: []string{"evidence_release_1234"}, ClaimedFactIDs: []string{"claim_risk_1"}}}
	synthesizer.withholdBareScoreClaims(ctx, principal, scored, claims)
	synthesizer.recordWithheldScores(ctx, principal, SynthesisFailureRejected, []withheldScore{{Kind: FactHealth, SubjectKind: SubjectTeam, Field: "compounding_risk", DriversTable: "health_drivers"}})

	// The engine sink's own lines.
	sink.RecordUngroundedItemsDropped(ctx, principal, map[SynthesisRejectionReason]int{RejectionReasonFindingClaimUngrounded: 1, "not_a_reason": 2})
	sink.RecordOfferPhrasing(ctx, principal, OfferPhrasingGenerated)
	for _, outcome := range []SynthesisInputBoundOutcome{SynthesisInputBoundFitted, SynthesisInputBoundShareExceeded, SynthesisInputBoundExhausted, SynthesisInputBoundWithin} {
		sink.RecordSynthesisInputBound(ctx, principal, SynthesisInputBoundEvent{Outcome: outcome, Passes: 1, InputBytes: 900, MaxInputBytes: 1000, FactsRead: 4, FactsGiven: 2,
			KindsRead: 1, KindsGiven: 1, KindsBounded: 1, Selection: SynthesisInputSelectionRelevance})
	}
	sink.RecordSynthesisModelFailure(ctx, principal, SynthesisModelFailureEvent{Class: contractsv1.ContextFabricSynthesisFailureDeadline, Attempts: 1, ElapsedMS: 1200})
	sink.RecordSynthesisModelFailure(context.Background(), principal, SynthesisModelFailureEvent{Class: SynthesisFailureRejected, Attempts: 2, ElapsedMS: 900,
		Rule: "tuple_rule", Stage: "validation", ReserveFired: true, CallDeadline: time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)})
	return buf.bytes()
}

// NarrowingRetryLostDeadlineForTest runs a turn whose narrowing retry loses
// the deadline race while the facts-only answer does not fit, and returns the
// JSON log the default logger wrote.
func NarrowingRetryLostDeadlineForTest(t *testing.T) []byte {
	t.Helper()
	buf, _ := captureEngineLines(t)
	calls := 0
	options := budgetStageOptions(12, 2*time.Second)
	options.MaxSerializedBytes = 3000
	engine := budgetStageEngine(t, budgetStageCohort(6), 2, options, &calls)
	engine.synthesizer = &blockingRetrySynthesizer{AnswerSynthesizer: engine.synthesizer}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if _, err := engine.Investigate(ctx, storage.Principal{OrgID: "org_1"}, validInvestigationRequestWithConfirmedWindow()); err == nil {
		t.Fatal("Investigate() error = nil, want the retry's deadline error")
	}
	return buf.bytes()
}
