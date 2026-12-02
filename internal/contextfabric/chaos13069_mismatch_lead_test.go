package contextfabric

import (
	"strings"
	"testing"
)

func mismatchLeadFixture(mismatch bool) ([]DriverJudgment, *Cohort) {
	team := SubjectRef{Kind: SubjectTeam, CanonicalID: "team:ALPHA", Label: "Alpha"}
	drivers := []DriverJudgment{quickAnswerDriver("driver_alpha", "Alpha: readiness gap", team)}
	cohort := &Cohort{Kind: SubjectTeam, JudgmentMismatch: mismatch, Members: []CohortMember{
		{Subject: team, Rank: 1, RankingComputed: true, AttentionRank: 1},
	}}
	return drivers, cohort
}

func TestCHAOS13069MismatchedRankingFallbackLeadsWithStatusSentence(t *testing.T) {
	drivers, cohort := mismatchLeadFixture(true)
	const want = "Some canonical or graph coverage was unavailable."
	got := composeLeadProse(InvestigationPartial, drivers, cohort, SubjectResolution{}, "Principal driver: ")
	if got != want {
		t.Fatalf("composeLeadProse() = %q, want %q", got, want)
	}
	if strings.Contains(got, "readiness gap") {
		t.Fatalf("composeLeadProse() = %q, must not lead with the attention driver", got)
	}
	if q := quickAnswerOf(drivers, cohort); q != "" {
		t.Fatalf("quickAnswerOf() = %q, want no quick answer for a mismatched cohort", q)
	}
}

func TestCHAOS13069RecomposeMismatchedCohortLeadsWithNoDriver(t *testing.T) {
	drivers, cohort := mismatchLeadFixture(true)
	stored := composeLeadProse(InvestigationDegraded, drivers, cohort, SubjectResolution{}, "Principal driver: ")
	result := InvestigationResult{
		Status: InvestigationPartial, Drivers: drivers, Cohort: cohort,
		CurrentState:        "Nominal.",
		DirectJudgment:      stored,
		DeterministicAnswer: stored,
	}
	recomposeLeadProseForStatus(&result, InvestigationDegraded)
	const want = "Some canonical or graph coverage was unavailable."
	for _, head := range []string{result.DirectJudgment, result.DeterministicAnswer} {
		if head != want {
			t.Fatalf("recomposed head = %q, want %q", head, want)
		}
	}
}

func TestCHAOS13069NonMismatchCohortStillLeadsWithDriver(t *testing.T) {
	drivers, cohort := mismatchLeadFixture(false)
	got := composeLeadProse(InvestigationPartial, drivers, cohort, SubjectResolution{}, "Principal driver: ")
	const want = "Alpha: readiness gap. Some canonical or graph coverage was unavailable."
	if got != want {
		t.Fatalf("composeLeadProse() = %q, want %q", got, want)
	}
	if q := quickAnswerOf(drivers, cohort); q != "Alpha: readiness gap." {
		t.Fatalf("quickAnswerOf() = %q, want the driver sentence", q)
	}
}
