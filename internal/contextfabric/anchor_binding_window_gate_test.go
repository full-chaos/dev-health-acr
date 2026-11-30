package contextfabric

import (
	"context"
	"fmt"
	"testing"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric/hintsource"
	"github.com/full-chaos/dev-health-acr/internal/storage"
)

// hintCommittingGraph is the probe graph with resolution's exact-commit
// channel for the engine's carried anchor: a request that carries one
// commits that identity on a proven basis; any other request gets the
// scripted response. Calls are recorded by the wrapped graph.
type hintCommittingGraph struct {
	*needTurnGraph
}

func (g hintCommittingGraph) ResolveSubjects(ctx context.Context, principal storage.Principal, request InvestigationRequest, interpretation InterpretedQuestion, binding ResolvedGraphBinding, kind *ConfirmedExpectedKind, anchor *ConfirmedAnchorSelection, frame *QuestionFrame, scopeKind SubjectKind) (SubjectResolution, StructureOfferMaterial, CommitBasisSet, CommitDecisionDigestSet, error) {
	resolution, material, bases, digests, err := g.needTurnGraph.ResolveSubjects(ctx, principal, request, interpretation, binding, kind, anchor, frame, scopeKind)
	for _, hint := range request.RequestedScope.SubjectHints {
		if hint.Source != string(hintsource.EngineCommittedAnchorCarry) {
			continue
		}
		subject := SubjectRef{Kind: hint.Kind, CanonicalID: hint.ID, Label: hint.ID}
		if hint.ID == probeAlpha.CanonicalID {
			subject = probeAlpha
		}
		return SubjectResolution{Candidates: []SubjectCandidate{}, Committed: []SubjectRef{subject}}, StructureOfferMaterial{}, provenCommitBases(subject), nil, nil
	}
	return resolution, material, bases, digests, err
}

// TestAWindowGatedProofCarriesNothingIntoTheConfirmingTurn: the window
// gate's offers-only pass proves alpha, and the gate ends the turn. The
// proof is discarded: the gated turn holds no binding and its ledger line
// reads window_confirmation_gated_discard. With the carry on, the confirming
// turn, whose own resolution names nothing, carries nothing and commits
// nothing.
func TestAWindowGatedProofCarriesNothingIntoTheConfirmingTurn(t *testing.T) {
	rig := newAnchorProbeRig(t, false)
	rig.engine.graph = hintCommittingGraph{rig.graph}
	rig.engine.anchorBindingCarryEnabled = true
	rig.interpreter.read(SubjectRepository, true)
	one := rig.turn(t, needTurnRequest("request_gated_one", false), gatedBeyondWindow(identityProvenResponse(probeAlpha)))
	if one.result.Status != InvestigationClarificationRequired {
		t.Fatalf("premise: status %q, want the window gate's clarification", one.result.Status)
	}
	if held := bindingMember(one.saved); held == nil || held.active() {
		t.Fatalf("gated binding = %+v, want one that holds nothing", held)
	}
	if line := one.transitions[0]; line.Evaluation != AnchorBindingEvaluationWindowGated || line.To.State != AnchorBindingUnbound || line.DisagreementField != AnchorBindingFieldNone {
		t.Fatalf("gated line = %+v, want window_gated, unbound, no disagreement", line)
	}
	rig.verify()
	rig.interpreter.read(SubjectRepository, false)
	two := rig.turn(t, continuingNeedTurn(needTurnRequest("request_gated_two", true), one.result.ResultID), emptyProbeResponse())
	if ledgers := rig.telemetry.confirmedNeedLedgers; len(ledgers) < 2 || ledgers[0].CaptureSkipReason != CaptureSkipReasonWindowConfirmationGatedDiscard {
		t.Fatalf("gated turn ledger = %+v, want window_confirmation_gated_discard", ledgers)
	}
	if line := two.transitions[0]; line.BoundAnchorCarry != BoundAnchorCarryNone {
		t.Fatalf("confirming turn carry = %s, want none", line.BoundAnchorCarry)
	}
	if hints := carriedHintsOf(rig); len(hints) != 0 {
		t.Fatalf("carried hints = %+v, want none", hints)
	}
	if committed := two.result.SubjectResolution.Committed; len(committed) != 0 {
		t.Fatalf("confirming turn committed = %+v, want none", committed)
	}
}

// TestAWindowOnlyTurnThatAnswersIsNotRecordedAsGated (CHAOS-4451): a windowed
// turn whose offers-only pass finds nothing beyond the window answers. Its
// ledger line does not read as a gated discard, and its binding is decided
// by the answering resolution.
func TestAWindowOnlyTurnThatAnswersIsNotRecordedAsGated(t *testing.T) {
	rig := newAnchorProbeRig(t, false)
	rig.engine.anchorBindingCarryEnabled = true
	rig.interpreter.read(SubjectRepository, true)
	one := rig.turn(t, needTurnRequest("request_window_only_answer", false), identityProvenResponse(probeAlpha))
	if one.result.Status == InvestigationClarificationRequired {
		t.Fatalf("premise: status %q; the window is the only question, so the turn answers", one.result.Status)
	}
	ledgers := rig.telemetry.confirmedNeedLedgers
	if len(ledgers) != 1 {
		t.Fatalf("ledger lines = %d, want 1", len(ledgers))
	}
	if reason := ledgers[0].CaptureSkipReason; reason == CaptureSkipReasonWindowConfirmationGatedDiscard {
		t.Fatalf("capture skip reason = %q on an answered turn, want no gated reason", reason)
	}
	if len(one.transitions) != 1 || one.transitions[0].Evaluation == AnchorBindingEvaluationWindowGated {
		t.Fatalf("transitions = %+v, want one line not evaluated as window_gated", one.transitions)
	}
	if held := bindingMember(one.saved); held == nil || held.State != AnchorBindingBound {
		t.Fatalf("binding = %+v, want alpha bound by the answering resolution", held)
	}
}

// decisiveCallNotProjected answers the offers-only resolution from the inner
// graph and reports the decisive one as not projected.
type decisiveCallNotProjected struct{ *needTurnGraph }

func (g decisiveCallNotProjected) ResolveSubjects(ctx context.Context, principal storage.Principal, request InvestigationRequest, interpreted InterpretedQuestion, binding ResolvedGraphBinding, kind *ConfirmedExpectedKind, anchor *ConfirmedAnchorSelection, frame *QuestionFrame, anchorKind SubjectKind) (SubjectResolution, StructureOfferMaterial, CommitBasisSet, CommitDecisionDigestSet, error) {
	if !OffersOnlyResolution(ctx) {
		return SubjectResolution{}, StructureOfferMaterial{}, nil, nil, fmt.Errorf("query context graph: %w", ErrGraphNotProjected)
	}
	return g.needTurnGraph.ResolveSubjects(ctx, principal, request, interpreted, binding, kind, anchor, frame, anchorKind)
}

// TestAnAnsweringTurnThatEndsBeforeItsResolutionHoldsNoGatedProof
// (CHAOS-4451): the offers-only pass proved alpha, the turn went on to answer,
// and the decisive resolution then ended the turn. The proof belonged to a
// gate that did not fire, so the binding line reads not_resolved, never
// window_gated, and nothing is held.
func TestAnAnsweringTurnThatEndsBeforeItsResolutionHoldsNoGatedProof(t *testing.T) {
	rig := newAnchorProbeRig(t, false)
	rig.engine.anchorBindingCarryEnabled = true
	rig.engine.graph = decisiveCallNotProjected{rig.graph}
	rig.interpreter.read(SubjectRepository, true)
	one := rig.turn(t, needTurnRequest("request_window_only_not_projected", false), identityProvenResponse(probeAlpha))
	if len(rig.graph.calls) != 1 {
		t.Fatalf("premise: inner graph calls = %d, want the offers-only pass only", len(rig.graph.calls))
	}
	if len(one.transitions) != 1 || one.transitions[0].Evaluation != AnchorBindingEvaluationNotResolved {
		t.Fatalf("transitions = %+v, want one line evaluated not_resolved", one.transitions)
	}
	if held := bindingMember(one.saved); held != nil && held.active() {
		t.Fatalf("binding = %+v, want nothing held: no gate fired", held)
	}
}
