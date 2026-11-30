package devhealthfacts

import (
	"strings"
	"testing"
)

// The ambiguous-id guard in the evidence vote reads no table of its own: it is
// a window over the rows wita already reads, so each vote statement still
// reads work_item_team_attributions twice (the FINAL rows and the latest
// computed_at per id), as before the guard.
func TestEvidenceVoteAmbiguityGuardAddsNoAttributionRead(t *testing.T) {
	t.Parallel()
	for name, statement := range map[string]string{
		"phased evidence arm": projectRollupEvidenceArmStatement(),
		"single statement":    projectRollupMixStatement(factTimeBound{}),
	} {
		if got := strings.Count(statement, "FROM work_item_team_attributions"); got != 2 {
			t.Errorf("%s reads work_item_team_attributions %d times, want 2", name, got)
		}
		if !strings.Contains(statement, "WHERE NOT ambiguous_item") {
			t.Errorf("%s has no ambiguous-id guard on its evidence vote", name)
		}
	}
}
