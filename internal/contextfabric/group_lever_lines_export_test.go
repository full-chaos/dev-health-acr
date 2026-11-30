package contextfabric

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/full-chaos/dev-health-acr/internal/storage"
)

// GroupLineRequestIDForTest is the request id the group and lever turns below run under.
const GroupLineRequestIDForTest = "req_0123456789abcdef0123456789abcdef"

// GroupStageTurnForTest runs one grouped turn, six members in two groups under
// a budget that clamps the allowance, through the engine with the given
// telemetry: it writes the group read, both reads' coverage states, the member
// allowance and the fact retention lines.
func GroupStageTurnForTest(t *testing.T, telemetry EngineTelemetry) {
	t.Helper()
	recorder := groupReadServing("team_security", "team_platform")
	memberFacts := make([]CanonicalFact, 0, 6)
	cohortMembers := make([]CohortMember, 0, 6)
	for index, id := range groupReadRetryMemberIDs() {
		team := "team_security"
		if index >= 3 {
			team = "team_platform"
		}
		memberFacts = append(memberFacts, teamScopedFact(id, team, team))
		cohortMembers = append(cohortMembers, CohortMember{Subject: SubjectRef{Kind: SubjectProject, CanonicalID: id, Label: id}, Rank: index + 1, InclusionReasons: []string{"matched"}})
	}
	serving := recorder.facts
	recorder.facts = func(request CanonicalFactRequest) CanonicalFactBundle {
		bundle := serving(request)
		for _, subject := range request.Subjects {
			if subject.Kind == SubjectTeam {
				return bundle
			}
		}
		bundle.Facts = memberFacts
		return bundle
	}
	options := EngineOptions{MaxItems: 6, SynthesisDeadlineReserve: time.Second}
	engine, request := groupReadEngineFixtureFull(t, telemetry, recorder, cohortMembers, nil, SubjectProject, &options, nil)
	if _, err := engine.Investigate(canonicalRequestContext(), storage.Principal{OrgID: "org_1"}, request); err != nil {
		t.Fatalf("Investigate() error = %v", err)
	}
}

// GroupReadReconcileTurnForTest runs a grouped turn whose group read composes
// when the two reads agree on the kind's version, and is refused at reconcile
// when they do not.
func GroupReadReconcileTurnForTest(t *testing.T, telemetry EngineTelemetry, agree bool) {
	t.Helper()
	version := "health-v2"
	if agree {
		version = "health-v1"
	}
	engine, request := groupReadEngineFixture(t, telemetry, metadataConflictRecorder(version))
	if _, err := engine.Investigate(canonicalRequestContext(), storage.Principal{OrgID: "org_1"}, request); err != nil {
		t.Fatalf("Investigate() error = %v", err)
	}
}

// PlanSeamCollapseTurnForTest runs a grouped turn whose group axis collapsed
// onto the member kind, so the plan seam refuses it.
func PlanSeamCollapseTurnForTest(t *testing.T, telemetry EngineTelemetry) {
	t.Helper()
	recorder := &groupReadRecorder{facts: func(CanonicalFactRequest) CanonicalFactBundle {
		bundle := emptyFactBundle()
		bundle.Coverage.Sources = []SourceObservation{{Source: "canonical_fact:metrics", State: SourceAvailable}}
		return bundle
	}}
	engine, request := groupReadEngineFixtureSelfGroup(t, telemetry, recorder)
	if _, err := engine.Investigate(canonicalRequestContext(), storage.Principal{OrgID: "org_1"}, request); err != nil {
		t.Fatalf("Investigate() error = %v", err)
	}
}

// BudgetLeverTurnsForTest runs three turns through the engine with the given
// telemetry: one the fact row lever serves, one the claim depth lever serves,
// and one the path drop lever serves.
func BudgetLeverTurnsForTest(t *testing.T, telemetry EngineTelemetry) {
	t.Helper()
	run := func(spec attributionFixtureSpec, options EngineOptions) {
		var sink bytes.Buffer
		engine, _ := attributionEngine(t, spec, &sink, options, nil)
		engine.telemetry = telemetry
		request := validInvestigationRequestWithConfirmedWindow()
		if _, err := engine.Investigate(canonicalRequestContext(), storage.Principal{OrgID: "org_1"}, request); err != nil {
			t.Fatalf("Investigate() error = %v", err)
		}
	}
	rows := attributionFixtureSpec{members: 3, globalFindings: 5, groupDrivers: 3, multiGroupDrivers: 2, memberDrivers: 1, rowClaims: 2}
	rowOptions := budgetStageOptions(30, 0)
	rowOptions.MaxSerializedBytes = attributionUnboundedBytes(t, rows) - attributionRowBytes(t, rows)/2
	run(rows, rowOptions)
	run(attributionFixtureSpec{members: 3, globalFindings: 5, groupDrivers: 3, multiGroupDrivers: 2, memberDrivers: 1, memberClaims: 2}, budgetStageOptions(18, 0))
	paths := attributionFixtureSpec{members: 3, globalFindings: 6, groupDrivers: 3, multiGroupDrivers: 2, memberDrivers: 1, rowClaims: 2, paths: 10}
	pathOptions := budgetStageOptions(30, 0)
	pathOptions.MaxSerializedBytes = attributionUnboundedBytes(t, paths) - attributionRowBytes(t, paths) - 4000
	run(paths, pathOptions)
}

// ServedMemberCutEventsForTest runs the served member cut turn (a degraded
// first answer over the item budget, cut and recomposed) and returns the member
// cut events the engine recorded.
func ServedMemberCutEventsForTest(t *testing.T) []MemberCutEvent {
	t.Helper()
	return servedCutOf(t).telemetry.memberCuts
}

// OfferPhrasingCallsForTest runs the offer phraser three times with the given
// logger: with no runtime, with a runtime whose phrasing applies, and with a
// receipt sink that fails. Each call writes the guard decision line; the last
// also writes the receipt sink failure line.
func OfferPhrasingCallsForTest(logger *slog.Logger) {
	draft := StructureOfferPhrasingDraft{Phrasings: []StructureOfferPhrasingEntry{{OptionID: "opt_pr", Phrasing: "an open pull request"}}}
	principal := storage.Principal{OrgID: "org_1"}
	RuntimeOfferPhraser{Logger: logger}.Phrase(context.Background(), principal,
		StructureOfferPhrasingInput{Options: offerOptions(), RequestID: "req-phrase-none"})
	RuntimeOfferPhraser{
		Runtime: fakeOfferPhrasingModelRuntime{draft: draft, receipt: validModelReceiptFixture(ModelOperationPhraseOffers)},
		Sink:    &fakeReceiptSink{}, Logger: logger,
	}.Phrase(context.Background(), principal, StructureOfferPhrasingInput{Options: offerOptions(), RequestID: "req-phrase-applied"})
	RuntimeOfferPhraser{
		Runtime: fakeOfferPhrasingModelRuntime{draft: draft, receipt: validModelReceiptFixture(ModelOperationPhraseOffers)},
		Sink:    &fakeReceiptSink{err: errors.New("store unavailable")}, Logger: logger,
	}.Phrase(context.Background(), principal, StructureOfferPhrasingInput{Options: offerOptions(), RequestID: "req-phrase-sink"})
}
