package contextfabric

import "testing"

// The two roll-ups an unauthorized source_health observation meets. The
// coverage merge keeps unauthorized over unavailable for one source; the read
// requirement keeps its worst observation, where unavailable ranks above
// unauthorized.
func TestChaos14651SourceHealthUnauthorizedRollUp(t *testing.T) {
	t.Parallel()
	const source = "canonical_fact:source_health"
	unavailable := Coverage{Sources: []SourceObservation{{Source: source, State: SourceUnavailable, Reason: "source health root not served: upstream_timeout"}}, DegradedReasons: []string{}}
	unauthorized := Coverage{Sources: []SourceObservation{{Source: source, State: SourceUnauthorized, Reason: "source health root not served: refused:no_granted_scope"}}, DegradedReasons: []string{}}
	for name, groups := range map[string][]Coverage{
		"unavailable first":  {unavailable, unauthorized},
		"unauthorized first": {unauthorized, unavailable},
	} {
		merged := MergeCoverage("org_test", groups...)
		if len(merged.Sources) != 1 || merged.Sources[0].State != SourceUnauthorized {
			t.Errorf("%s: merged sources = %+v, want one %s observation in state unauthorized", name, merged.Sources, source)
		}
	}
	if sourceStatePriority(SourceUnauthorized) <= sourceStatePriority(SourceUnavailable) {
		t.Errorf("coverage merge: unauthorized ranks %d, unavailable %d, want unauthorized above", sourceStatePriority(SourceUnauthorized), sourceStatePriority(SourceUnavailable))
	}
	if sourceStateSeverity(SourceUnavailable) <= sourceStateSeverity(SourceUnauthorized) {
		t.Errorf("read requirement: unavailable ranks %d, unauthorized %d, want unavailable above", sourceStateSeverity(SourceUnavailable), sourceStateSeverity(SourceUnauthorized))
	}
	if sourceStateSeverity(SourceUnauthorized) <= sourceStateSeverity(SourceAvailable) || !factStateDegrades(SourceUnauthorized) || !stateRejectsFacts(SourceUnauthorized) {
		t.Errorf("unauthorized must degrade and reject facts as unavailable does")
	}
}
