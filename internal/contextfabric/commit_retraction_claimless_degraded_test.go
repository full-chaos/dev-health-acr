package contextfabric

import "testing"

// A degraded answer that claims nothing never stood behind a subject, so the
// "declined to name a subject" disclosure adds nothing. The retraction itself
// still happens.
func TestAClaimlessDegradedAnswerRetractsTheCommitWithoutTheLimitation(t *testing.T) {
	result := affirmationResult()
	result.Status = InvestigationDegraded

	outcomes := applyCommitAffirmation(&result, statisticalInputs(affirmationGraphWithPath(), emptyAffirmationFacts(), result))

	if len(result.SubjectResolution.Committed) != 0 || len(outcomes) != 1 {
		t.Fatalf("committed = %v outcomes = %d, want the commit retracted once", result.SubjectResolution.Committed, len(outcomes))
	}
	if !result.Coverage.Partial {
		t.Fatal("a retraction still marks the coverage partial")
	}
	if hasLimitation(result.Limitations, commitRetractionLimitation) {
		t.Fatalf("a claimless degraded answer must not carry the retraction limitation, got %#v", result.Limitations)
	}
}

// A degraded answer that does claim facts keeps the disclosure.
func TestAClaimingDegradedAnswerKeepsTheRetractionLimitation(t *testing.T) {
	result := affirmationResult()
	result.Status = InvestigationDegraded
	result.ClaimedFacts = []ClaimedFact{{
		ClaimID: "claim-neighbour", Kind: FactWorkload, Subject: affirmationOther,
		Field: "backlog_size", Value: ScalarValue{},
	}}
	result.EvidenceRefIDs = []string{affirmationOtherRef}

	applyCommitAffirmation(&result, statisticalInputs(affirmationGraphWithPath(), emptyAffirmationFacts(), result))

	if !hasLimitation(result.Limitations, commitRetractionLimitation) {
		t.Fatalf("the retraction must be disclosed, got %#v", result.Limitations)
	}
}
