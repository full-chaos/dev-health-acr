package devhealthfacts

import (
	"strings"
	"testing"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
)

// Units weigh 1 each, so a team with units and no mix has no theme weights;
// the reason must not claim zero persisted effort.
func TestTeamNoThemeWeightReasonDoesNotClaimZeroEffort(t *testing.T) {
	own := investmentTeamEffortNotMeasurableOwnReason(3)
	agg := investmentMixUnavailableReason(1, 0, []teamZeroEffort{{subject: contextfabric.SubjectRef{CanonicalID: "team:t"}, units: 3}}, nil, 1, "", nil)
	for name, got := range map[string]string{"own": own, "aggregate": agg} {
		if !strings.Contains(got, investmentTeamEffortNotMeasurable) {
			t.Errorf("%s reason lost token %s: %q", name, investmentTeamEffortNotMeasurable, got)
		}
		if strings.Contains(got, "zero persisted effort") {
			t.Errorf("%s reason still says zero persisted effort: %q", name, got)
		}
		if !strings.Contains(got, "no theme weights") {
			t.Errorf("%s reason does not name the cause (no theme weights): %q", name, got)
		}
	}
}
