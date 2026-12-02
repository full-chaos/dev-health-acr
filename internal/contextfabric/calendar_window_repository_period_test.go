package contextfabric

import (
	"testing"
	"time"

	contractsv1 "github.com/full-chaos/dev-health-acr/internal/contracts/v1"
)

// A work-item question over a repository that names its period as a bare
// calendar phrase ("last month") reaches the period-role path: the window is
// committed on the previous calendar month, and each role reads through the
// time filter on its own column over the month's bounds.
func TestAWorkItemQuestionOverARepositoryWithACalendarPeriodReachesThePeriodRolePath(t *testing.T) {
	defer reportWorkItemMutationPanic(t)
	mcpRequest := func(question string) InvestigationRequest {
		request := statedPeriodRequest(question)
		request.Consumer.Surface = mcpSurface
		return request
	}
	walk := TreeWorkItemWalk{Members: []TreeWorkItemMember{treeMember(t, "ENG-1", TreeLinkTierNative)}, PullRequests: 1, LinkedIssues: 1}
	for question, column := range map[string]string{
		"Which work items of acme/api were created last month?": "created_at",
		"Which work items of acme/api were updated last month?": "updated_at",
		"Which work items of acme/api were closed last month?":  "completed_at",
	} {
		filter := &treeFilterFake{keep: map[string]bool{walk.Members[0].Subject.CanonicalID: true}}
		served := runRepositoryTree(t, repositoryTreeCase{frame: periodTupleFrame(), request: mcpRequest(question), walk: walk, filter: filter})
		if served.err != nil || served.graph.calls != 1 || len(filter.requests) != 1 {
			t.Fatalf("%q: err=%v walks=%d filters=%d limitations=%v", question, served.err, served.graph.calls, len(filter.requests), served.result.Limitations)
		}
		if limitationsContain(served.result.Limitations, contractsv1.ContextFabricWorkItemRepositoryPeriodRoleRefusalLimitation) {
			t.Fatalf("%q: the period is refused: %v", question, served.result.Limitations)
		}
		w := served.result.EffectiveEvidenceWindow
		if w == nil || w.Provenance != WindowQuestionStated || w.Start == nil || w.End == nil {
			t.Fatalf("%q: effective window = %+v, want the committed calendar month", question, w)
		}
		wantStart, wantEnd := calendarPeriodOracle("last month", w.End.Add(time.Second))
		got := filter.requests[0]
		if got.TimeColumn != column || !w.Start.Equal(wantStart) || !w.End.Equal(wantEnd) || !got.TimeStart.Equal(wantStart) || !got.TimeEnd.Equal(wantEnd) {
			t.Fatalf("%q: window %v..%v filter %s %v..%v, want %s over the previous calendar month %v..%v", question, w.Start, w.End, got.TimeColumn, got.TimeStart, got.TimeEnd, column, wantStart, wantEnd)
		}
	}
}
