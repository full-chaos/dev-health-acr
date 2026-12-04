package graphrank

// Every reader of the confirmed anchor selection inside graphrank (CHAOS-9320):
// the pool kind fallback decision, the handle-shadow guard in resolveSubjects'
// caller-hint short circuit, and the shadow evidence round's anchor input. The
// selection is non-nil when a caller redeemed an ancr_ receipt or the engine
// handed the remembered ledger anchor, so each reader is pinned with the
// selection present and absent.

import (
	"context"
	"testing"
	"time"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	contractsv1 "github.com/full-chaos/dev-health-acr/internal/contracts/v1"
	"github.com/full-chaos/dev-health-acr/internal/storage"
)

func TestThePoolKindFallbackDecidesOnTheConfirmedAnchorOnlyWithoutAReceiptKind(t *testing.T) {
	t.Parallel()
	frame := scopedProjectsFrame("chaos")
	anchor := func(kind contextfabric.SubjectKind) *contextfabric.ConfirmedAnchorSelection {
		return &contextfabric.ConfirmedAnchorSelection{Kind: kind, CanonicalID: "anchor-1"}
	}
	for _, tc := range []struct {
		name        string
		receiptKind contextfabric.SubjectKind
		anchor      *contextfabric.ConfirmedAnchorSelection
		kind        *contextfabric.ConfirmedExpectedKind
		want        anchorPoolKindScope
	}{
		{"receipt kind wins over a confirmed anchor", contextfabric.SubjectTeam, anchor(contextfabric.SubjectRepository), confirmedProject(),
			anchorPoolKindScope{Kind: contextfabric.SubjectTeam, Source: anchorPoolKindScopeReceipt}},
		{"receipt kind needs no confirmed anchor", contextfabric.SubjectTeam, nil, nil,
			anchorPoolKindScope{Kind: contextfabric.SubjectTeam, Source: anchorPoolKindScopeReceipt}},
		{"confirmed anchor fills an empty receipt kind", "", anchor(contextfabric.SubjectTeam), confirmedProject(),
			anchorPoolKindScope{Kind: contextfabric.SubjectTeam, Source: anchorPoolKindScopeConfirmedAnchor}},
		{"no confirmed member kind leaves the pool alone", "", anchor(contextfabric.SubjectTeam), nil,
			anchorPoolKindScope{Source: anchorPoolKindScopeNone, NoneReason: anchorPoolKindScopeNoneReasonConfirmedAnchorNoConfirmedKind}},
		{"an anchor of the member kind is refused", "", anchor(contextfabric.SubjectProject), confirmedProject(),
			anchorPoolKindScope{Source: anchorPoolKindScopeNone, NoneReason: anchorPoolKindScopeNoneReasonConfirmedAnchorKindRejected}},
		{"no receipt kind and no anchor", "", nil, confirmedProject(),
			anchorPoolKindScope{Source: anchorPoolKindScopeNone, NoneReason: anchorPoolKindScopeNoneReasonNoReceiptNoConfirmedAnchor}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := decideAnchorPoolKindScope(frame, tc.receiptKind, tc.anchor, tc.kind); got != tc.want {
				t.Fatalf("decideAnchorPoolKindScope() = %+v, want %+v", got, tc.want)
			}
		})
	}
	if got := decideAnchorPoolKindScope(nil, "", anchor(contextfabric.SubjectTeam), confirmedProject()); got.Source != anchorPoolKindScopeNone {
		t.Fatalf("a frame-less call must not admit the confirmed anchor kind, got %+v", got)
	}
}

// shadowRound is one caller-hint short-circuit resolution and its one
// evidence_round trace event.
func shadowRound(t *testing.T, request contextfabric.InvestigationRequest, backend *fakeGraphBackend, census map[CensusKind]CensusOutcome, anchor *contextfabric.ConfirmedAnchorSelection) (contextfabric.SubjectResolution, ResolutionTraceEvent) {
	t.Helper()
	tracer := &recordingTracer{}
	deps := backend.deps()
	deps.ResolutionTracer = tracer
	deps.HandleGrammarChecker = func(kind contextfabric.SubjectKind, patternID, value string) (string, bool) {
		if !ValidateHandleGrammar(kind, patternID, value) {
			return "", false
		}
		return HandleSourceColumn(kind, patternID)
	}
	deps.CensusFunc = multiKindCensus(census).fn
	resolution, _, err := ResolveSubjects(context.Background(), storage.Principal{OrgID: "org_1"}, request, testInterpreted(), deps, nil, anchor)
	if err != nil {
		t.Fatalf("ResolveSubjects() error = %v", err)
	}
	events := tracer.evidenceRoundEvents()
	if len(events) != 1 {
		t.Fatalf("evidence_round events = %d, want exactly 1", len(events))
	}
	return resolution, events[0]
}

// TestTheConfirmedAnchorSelectionGatesTheHandleShadowClaimant: a committed
// scope anchor beside a question handle runs the shadow round with the hinted
// anchor as its sole claimant, unless a confirmed anchor selection is present,
// which the round reads as a redeemed receipt instead.
func TestTheConfirmedAnchorSelectionGatesTheHandleShadowClaimant(t *testing.T) {
	t.Parallel()
	readAt := time.Date(2026, 8, 26, 12, 0, 0, 0, time.UTC)
	repo := contextfabric.SubjectRef{Kind: contextfabric.SubjectRepository, CanonicalID: "repository:acme/widgets", Label: "acme/widgets"}
	pr := contextfabric.SubjectRef{Kind: contextfabric.SubjectPullRequest, CanonicalID: "pull_request:acme/widgets:532", Label: "PR 532"}
	run := func(anchor *contextfabric.ConfirmedAnchorSelection) (contextfabric.SubjectResolution, ResolutionTraceEvent) {
		backend := &fakeGraphBackend{exactHints: map[string]CandidateNode{
			SubjectKey(repo): candidateNode(repo.Kind, repo.CanonicalID, repo.Label, 0.2, "*"),
			SubjectKey(pr):   candidateNode(pr.Kind, pr.CanonicalID, pr.Label, 0.2, "*"),
		}}
		request := callerHintRequest(repo, "workbench")
		request.Question = "What is the state of pull request 532?"
		return shadowRound(t, request, backend, map[CensusKind]CensusOutcome{
			contextfabric.SubjectPullRequest: {Count: 1, CensusReadAt: readAt, SatisfierCanonicalID: pr.CanonicalID},
		}, anchor)
	}
	absent, absentEvent := run(nil)
	present, presentEvent := run(&contextfabric.ConfirmedAnchorSelection{Kind: repo.Kind, CanonicalID: repo.CanonicalID})
	for name, got := range map[string]contextfabric.SubjectResolution{"absent": absent, "present": present} {
		if len(got.Committed) != 2 || got.Committed[0] != repo || got.Committed[1] != pr {
			t.Fatalf("%s: committed = %+v, want the repository and its pull request", name, got.Committed)
		}
	}
	if !absentEvent.ShadowAnchorUniqueClaimant || absentEvent.ShadowAnchorReceiptConfirmed {
		t.Fatalf("no confirmed anchor: unique claimant=%v receipt confirmed=%v, want true/false", absentEvent.ShadowAnchorUniqueClaimant, absentEvent.ShadowAnchorReceiptConfirmed)
	}
	if presentEvent.ShadowAnchorUniqueClaimant || !presentEvent.ShadowAnchorReceiptConfirmed {
		t.Fatalf("confirmed anchor: unique claimant=%v receipt confirmed=%v, want false/true", presentEvent.ShadowAnchorUniqueClaimant, presentEvent.ShadowAnchorReceiptConfirmed)
	}
}

// TestTheConfirmedAnchorSelectionReachesTheShadowRoundAsItsAnchor: the
// caller-hint short circuit's round censuses the hinted kind through the
// confirmed anchor; without one it has no discriminator.
func TestTheConfirmedAnchorSelectionReachesTheShadowRoundAsItsAnchor(t *testing.T) {
	t.Parallel()
	readAt := time.Date(2026, 8, 26, 12, 0, 0, 0, time.UTC)
	subject := contextfabric.SubjectRef{Kind: contextfabric.SubjectPullRequest, CanonicalID: "pull_request:acme/widgets:532", Label: "PR 532"}
	run := func(anchor *contextfabric.ConfirmedAnchorSelection) ResolutionTraceEvent {
		backend := &fakeGraphBackend{exactHints: map[string]CandidateNode{
			SubjectKey(subject): candidateNode(subject.Kind, subject.CanonicalID, subject.Label, 0.2, "*"),
		}}
		request := callerHintRequest(subject, "workbench")
		request.SubjectHandles = []contractsv1.ContextFabricRequestedHandle{
			{Kind: contractsv1.ContextFabricSubjectWorkItem, PatternID: "work_item_ticket_key", Value: "CHAOS-1"},
		}
		_, event := shadowRound(t, request, backend, map[CensusKind]CensusOutcome{
			contextfabric.SubjectPullRequest:         {Count: 1, CensusReadAt: readAt, SatisfierCanonicalID: subject.CanonicalID},
			contractsv1.ContextFabricSubjectWorkItem: {Count: 1, CensusReadAt: readAt, SatisfierCanonicalID: "work_item:linear:CHAOS-1"},
		}, anchor)
		return event
	}
	absent := run(nil)
	if absent.ShadowHandleInsensitivityEvaluated || absent.ShadowReason != "no_discriminators" {
		t.Fatalf("no confirmed anchor: evaluated=%v reason=%q, want false/no_discriminators", absent.ShadowHandleInsensitivityEvaluated, absent.ShadowReason)
	}
	present := run(&contextfabric.ConfirmedAnchorSelection{Kind: contextfabric.SubjectRepository, CanonicalID: "repository:acme/widgets"})
	if !present.ShadowHandleInsensitivityEvaluated || present.ShadowHandleInsensitivityOutcome != string(kindInsensitivityCommitSound) {
		t.Fatalf("confirmed anchor: evaluated=%v outcome=%q, want true/%s", present.ShadowHandleInsensitivityEvaluated, present.ShadowHandleInsensitivityOutcome, kindInsensitivityCommitSound)
	}
}
