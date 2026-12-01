package contextfabric_test

import (
	"bytes"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/eventspec"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/eventspec/certify"
)

// certifyEngineLines certifies every line of the event in the log, each
// singled out by its own payload, and returns them. A line at another level is
// a sibling event's and is left to it.
func certifyEngineLines(t *testing.T, raw []byte, event eventspec.Event) []certify.Line {
	t.Helper()
	log, err := certify.Parse(raw)
	if err != nil {
		t.Fatalf("certify.Parse() error = %v", err)
	}
	var lines []certify.Line
	for _, line := range log.LinesWithMsg(event.Msg) {
		if level, _ := line["level"].(string); strings.EqualFold(level, string(event.Level)) {
			lines = append(lines, line)
		}
	}
	if len(lines) == 0 {
		t.Errorf("%s: the producer wrote no line; the scenario must reach it", event.ID)
		return nil
	}
	for _, line := range lines {
		want := map[string]any{}
		for key, value := range line {
			if key != "time" && key != "level" && key != "msg" {
				want[key] = value
			}
		}
		assertion := certify.Assertion{Event: event, Want: want}
		if _, ok := line["request_id"]; !ok && slices.Contains(event.Attribution, "request_id") {
			assertion.NoAttribution = []string{"request_id"}
		}
		if _, err := certify.Certify(log, assertion); err != nil {
			t.Errorf("certify %s: %v", event.ID, err)
		}
	}
	return lines
}

func engineLineWith(lines []certify.Line, key string, value any) bool {
	for _, line := range lines {
		if fmt.Sprint(line[key]) == fmt.Sprint(value) {
			return true
		}
	}
	return false
}

// TestTheEngineDecisionLinesCertifyFromTheirProducers drives every engine
// decision line producer on each of its branches and certifies every line it
// writes against the declaration. Not parallel: the producers write to the
// default logger.
func TestTheEngineDecisionLinesCertifyFromTheirProducers(t *testing.T) {
	raw := contextfabric.EngineDecisionLinesForTest(t)
	events := []eventspec.Event{
		eventspec.ReadOriginStateSkippedNotAFactRead, eventspec.ReadOriginStateContractRefused, eventspec.ReadOriginStateNoServedSource,
		eventspec.ReadOriginStateUnrootedRead, eventspec.CoverageEntriesOverBound, eventspec.ClientSynthesisInputBoundPass,
		eventspec.DerivedNumberPhrasing, eventspec.FactsOnlyNotServed, eventspec.DegradedWithoutLimitation, eventspec.ModelFailureDetailNotFiled,
		eventspec.CoverageDisclosureGuardDiscarded, eventspec.CoverageDetailsNotReconciled, eventspec.SynthesisCoverageDetailsNotFiled,
		eventspec.ReadPlannerReceiptSinkFailed, eventspec.ReadPlannerDecision, eventspec.ReadRequirementUnrecognisedQuantifier,
		eventspec.ReadRequirementNoPopulationOwner, eventspec.ReadRequirementNoPopulationEvidence, eventspec.ReadRequirementUndeclaredCoverageCode,
		eventspec.DegradedAnswerWithheldScores, eventspec.ScoreDependentItemsDropped, eventspec.AnswerItemLeftWithoutClaim,
		eventspec.SynthesisWithheldScores, eventspec.UngroundedItemsDropped, eventspec.OfferPhrasingOutcome, eventspec.SynthesisInputBounded,
		eventspec.SynthesisInputExhausted, eventspec.SynthesisInputHeadroom, eventspec.SynthesisModelFailureServed,
	}
	lines := map[string][]certify.Line{}
	for _, event := range events {
		lines[event.ID] = certifyEngineLines(t, raw, event)
	}
	if got := lines[eventspec.ModelFailureDetailNotFiled.ID]; len(got) != 2 {
		t.Errorf("model failure detail lines = %d, want one from the composition and one from the work item degrade", len(got))
	}
	if got := lines[eventspec.SynthesisWithheldScores.ID]; !engineLineWith(got, "stage", "input") || !engineLineWith(got, "stage", "claim") {
		t.Errorf("withheld score lines = %v, want the input and the claim stages", got)
	}
	if got := lines[eventspec.AnswerItemLeftWithoutClaim.ID]; !engineLineWith(got, "item", "driver") || !engineLineWith(got, "item", "finding") {
		t.Errorf("left out item lines = %v, want a driver and a finding", got)
	}
	if got := lines[eventspec.UngroundedItemsDropped.ID]; !engineLineWith(got, "dropped_unclassified", 2) {
		t.Errorf("ungrounded lines = %v, want an undeclared reason counted as unclassified", got)
	}
	if got := lines[eventspec.ReadPlannerDecision.ID]; !engineLineWith(got, "rejection", contextfabric.ReadPlanRejectionKindNotOffered) {
		t.Errorf("planner decision lines = %v, want the refused plan", got)
	}
	if got := lines[eventspec.SynthesisModelFailureServed.ID]; !engineLineWith(got, "composition_reserve_fired", true) {
		t.Errorf("model failure lines = %v, want one whose reserve fired", got)
	}
	for _, text := range []string{"cov-never-shown", "A disclosure of a detail", "receipt store refused", "not_a_reason"} {
		if bytes.Contains(raw, []byte(text)) {
			t.Errorf("a decision line carries %q", text)
		}
	}
}

// TestTheNarrowingRetryDeadlineLineCertifiesFromTheEngine runs a turn whose
// narrowing retry loses the deadline and certifies the line. Not parallel: the
// engine writes it to the default logger.
func TestTheNarrowingRetryDeadlineLineCertifiesFromTheEngine(t *testing.T) {
	lines := certifyEngineLines(t, contextfabric.NarrowingRetryLostDeadlineForTest(t), eventspec.NarrowingRetryLostDeadline)
	if len(lines) != 1 || lines[0]["facts_only_served"] != false {
		t.Errorf("deadline lines = %v, want one with the facts not served", lines)
	}
}
