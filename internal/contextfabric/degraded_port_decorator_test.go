package contextfabric

import (
	"context"
	"testing"
	"time"

	"github.com/full-chaos/dev-health-acr/internal/storage"
)

// observingSynthesizer is a decorator that adds nothing to the port: it wraps
// a synthesizer and promotes the port's methods.
type observingSynthesizer struct {
	AnswerSynthesizer
	calls *int
}

func (o observingSynthesizer) Synthesize(ctx context.Context, principal storage.Principal, input SynthesisInput) (InvestigationResult, error) {
	*o.calls++
	return o.AnswerSynthesizer.Synthesize(ctx, principal, input)
}

// A decorator around the synthesizer must not hide the degraded composition:
// a failed model call is still served as the degraded answer.
func TestADecoratedSynthesizerStillServesTheDegradedAnswer(t *testing.T) {
	t.Parallel()
	telemetry := &recordingTelemetry{}
	engine := modelFailureEventEngine(t, budgetStageOptions(1000, time.Second), telemetry)
	calls := 0
	engine.synthesizer = observingSynthesizer{AnswerSynthesizer: engine.synthesizer, calls: &calls}

	result, err := engine.Investigate(context.Background(), storage.Principal{OrgID: "org_1"}, validInvestigationRequestWithConfirmedWindow())

	if err != nil || result.Status != InvestigationDegraded {
		t.Fatalf("status = %q error = %v, want the degraded answer served through the decorator", result.Status, err)
	}
	if calls == 0 {
		t.Fatal("the decorator was not called")
	}
}
