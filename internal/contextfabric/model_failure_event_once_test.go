package contextfabric

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/full-chaos/dev-health-acr/internal/storage"
)

// failingModelSynth fails the model call with a served class and composes the
// degraded answer with the production composer, which reports to telemetry.
type failingModelSynth struct {
	telemetry EngineTelemetry
}

func (s failingModelSynth) Synthesize(context.Context, storage.Principal, SynthesisInput) (InvestigationResult, error) {
	return InvestigationResult{}, &SynthesisFailure{Class: SynthesisFailureModelOutputInvalid, Attempts: 1, cause: ErrModelOutput}
}

func (s failingModelSynth) ComposeDegraded(ctx context.Context, principal storage.Principal, input SynthesisInput, failure *SynthesisFailure) (InvestigationResult, error) {
	return RuntimeAnswerSynthesizer{FactCapabilities: k7Capabilities(), Telemetry: s.telemetry}.ComposeDegraded(ctx, principal, input, failure)
}

func modelFailureEventEngine(t *testing.T, options EngineOptions, telemetry *recordingTelemetry) *Engine {
	t.Helper()
	var modelCalls, degraded int
	engine := factsOnlyEngine(t, budgetStageCohort(6), options, &modelCalls, &degraded, 2, telemetry)
	engine.synthesizer = failingModelSynth{telemetry: telemetry}
	return engine
}

// A degraded answer the caller receives is reported once, after the answer is
// final.
func TestAServedDegradedAnswerReportsTheModelFailureOnce(t *testing.T) {
	t.Parallel()
	telemetry := &recordingTelemetry{}
	engine := modelFailureEventEngine(t, budgetStageOptions(1000, time.Second), telemetry)

	result, err := engine.Investigate(context.Background(), storage.Principal{OrgID: "org_1"}, validInvestigationRequestWithConfirmedWindow())

	if err != nil || result.Status != InvestigationDegraded {
		t.Fatalf("status = %q error = %v, want the degraded answer served", result.Status, err)
	}
	if len(telemetry.synthesisModelFailures) != 1 || telemetry.synthesisModelFailures[0].Class != SynthesisFailureModelOutputInvalid {
		t.Fatalf("model failure events = %+v, want exactly one of class %s", telemetry.synthesisModelFailures, SynthesisFailureModelOutputInvalid)
	}
}

// A degraded answer the final budget assertion refuses was never served, so no
// line says a degraded answer was.
func TestARefusedDegradedAnswerReportsNoServedModelFailure(t *testing.T) {
	t.Parallel()
	telemetry := &recordingTelemetry{}
	options := budgetStageOptions(1000, time.Second)
	options.MaxSerializedBytes = 3000
	engine := modelFailureEventEngine(t, options, telemetry)

	_, err := engine.Investigate(context.Background(), storage.Principal{OrgID: "org_1"}, validInvestigationRequestWithConfirmedWindow())

	if !errors.Is(err, ErrAnswerExceedsBudget) {
		t.Fatalf("error = %v, want the budget refusal", err)
	}
	if len(telemetry.synthesisModelFailures) != 0 {
		t.Fatalf("model failure events = %+v, want none for a refused answer", telemetry.synthesisModelFailures)
	}
}
