package devhealthfacts

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	"github.com/full-chaos/dev-health-acr/internal/storage"
)

// CHAOS-13070: the investment_ownership_as_synced note says the team mix reads
// ownership assertions as synced. A team mix read from ops runs no ownership
// SQL, so a past-window read carries the note only on the SQL path.

func readTeamPastWindow(t *testing.T, fromOps bool) contextfabric.FactProviderResult {
	t.Helper()
	holder := NewOperationHolder()
	holder.Set(opsMixCaller(nil))
	provider := newInvestmentProvider(&statementCountingClient{})
	provider.operations = holder
	provider.teamFromOps = fromOps
	start, end := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 9, 16, 0, 0, 0, 0, time.UTC)
	result, err := provider.ReadFacts(context.Background(), storage.Principal{OrgID: "org-1"}, contextfabric.FactQuery{
		Time: contextfabric.TimeContext{Axis: contextfabric.TemporalRange, Start: &start, End: &end},
		Kind: contextfabric.FactInvestment, Subjects: []contextfabric.SubjectRef{opsTeam}, TimeEndExclusive: true,
	})
	if err != nil {
		t.Fatalf("ReadFacts: %v", err)
	}
	return result
}

func TestTeamFromOpsPastWindowCarriesNoAsSyncedNote(t *testing.T) {
	t.Parallel()
	const note = "investment_ownership_as_synced"
	sqlPath := readTeamPastWindow(t, false)
	if !strings.Contains(servedReasons(sqlPath, opsTeam), note) {
		t.Fatalf("control: the SQL path past-window read lacks the note: %q", servedReasons(sqlPath, opsTeam))
	}
	opsPath := readTeamPastWindow(t, true)
	if investmentFactOf(opsPath, opsTeam) == nil {
		t.Fatalf("the ops path served no fact: %q", servedReasons(opsPath, opsTeam))
	}
	if got := servedReasons(opsPath, opsTeam); strings.Contains(got, note) {
		t.Fatalf("the ops path carries the SQL ownership note: %q", got)
	}
}
