package graphrank

import (
	"context"
	"slices"
	"testing"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	"github.com/full-chaos/dev-health-acr/internal/storage"
)

func TestExplicitPullRequestHandleCommitIsInTheDecisionTrace(t *testing.T) {
	t.Parallel()
	var calls []explicitHandleCensusCall
	deps, request := explicitHandleFixture(1, &calls)
	tracer := &captureResolutionTracer{}
	deps.ResolutionTracer = tracer
	if _, _, _, _, err := ResolveSubjectsWithCommitBasis(context.Background(), storage.Principal{OrgID: "org_1"}, request, testInterpreted("dev-health-acr"), deps, nil, nil, nil, ""); err != nil {
		t.Fatal(err)
	}
	var committed int
	for _, e := range tracer.eventsForStage("decision") {
		if e.Subject.CanonicalID == explicitHandlePRID && e.Outcome == "committed" && e.CommitGate == "evidence_census" && e.CommitBasis == string(contextfabric.CommitBasisStatistical) {
			committed++
		}
	}
	if committed != 1 {
		t.Fatalf("committed decision events for the handle's pull request = %d, want 1", committed)
	}
	summaries := tracer.eventsForStage("decision_summary")
	if len(summaries) != 1 || !slices.Contains(summaries[0].DecisionSummaryFields.CommittedIDs, explicitHandlePRID) {
		t.Fatalf("decision_summary = %#v, want committed_ids to name the pull request", summaries)
	}
}

func TestExplicitPullRequestHandleDemotionIsInTheDecisionTrace(t *testing.T) {
	t.Parallel()
	var calls []explicitHandleCensusCall
	deps, request := explicitHandleFixture(1, &calls)
	other := "pull_request:7b9583ee-4d24-2be7-4d09-34f815bebdd7:748"
	exact := deps.ExactHint
	deps.ExactHint = func(ctx context.Context, s contextfabric.SubjectRef) (CandidateNode, bool, error) {
		if s.CanonicalID == other {
			return candidateNode(s.Kind, other, "PR #748", 0.1, "*"), true, nil
		}
		return exact(ctx, s)
	}
	request.RequestedScope.SubjectHints = append(request.RequestedScope.SubjectHints, contextfabric.SubjectHint{Kind: contextfabric.SubjectPullRequest, ID: other, Label: "PR #748", Source: "caller"})
	tracer := &captureResolutionTracer{}
	deps.ResolutionTracer = tracer
	if _, _, _, _, err := ResolveSubjectsWithCommitBasis(context.Background(), storage.Principal{OrgID: "org_1"}, request, testInterpreted("x"), deps, nil, nil, nil, ""); err != nil {
		t.Fatal(err)
	}
	var displaced int
	for _, e := range tracer.eventsForStage("decision") {
		if e.Subject.CanonicalID == other && e.Outcome == "displaced" && e.CommitGate == "evidence_census" {
			displaced++
		}
	}
	if displaced != 1 {
		t.Fatalf("displaced decision events for the demoted pull request = %d, want 1", displaced)
	}
}
