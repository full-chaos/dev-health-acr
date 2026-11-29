package contextfabric

import "testing"

// The completeness authority is applied once, in finalizeServed. The stage-3
// retry that still overruns serves a trimmed answer (the trim lowers the model's
// complete to partial); the authority line must still report the disagreement
// the correction then resolves, as the fresh path does in
// TestWorkItemCensusFreshDispatchTelemetryReportsTheOriginalDisagreement.
func TestStage3RetryTelemetryReportsTheOriginalDisagreement(t *testing.T) {
	shape := budgetTrimProdShape
	shape.deadline = 0
	shape.symmetric = true
	shape.scoped = true
	shape.telemetry = &recordingTelemetry{}
	result, syntheses := budgetTrimServed(t, shape)
	if syntheses != 2 {
		t.Fatalf("syntheses=%d, want 2: the fixture must take the stage-3 retry", syntheses)
	}
	if result.Status != InvestigationDegraded {
		t.Fatalf("served Status = %q, want degraded: the symmetric flag must still correct the retry's answer", result.Status)
	}
	observations := shape.telemetry.completenessAuthorities
	if len(observations) != 1 {
		t.Fatalf("completenessAuthorities recorded = %d, want 1", len(observations))
	}
	observation := observations[0]
	if observation.ModelStatus != InvestigationPartial || observation.Direction != CompletenessAuthorityDirectionPartialToDegraded {
		t.Fatalf("telemetry ModelStatus=%q Direction=%q, want partial and partial_to_degraded: the line must name the status before the authority, never the corrected served status", observation.ModelStatus, observation.Direction)
	}
	if !observation.Disagreed || !observation.WouldFlip {
		t.Fatalf("telemetry Disagreed=%v WouldFlip=%v, want both true: the retry path must not go blind to a disagreement its own correction resolved", observation.Disagreed, observation.WouldFlip)
	}
}
