package devhealthfacts

import (
	"context"
	"slices"
	"strings"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	contractsv1 "github.com/full-chaos/dev-health-acr/internal/contracts/v1"
)

// attachTeamRepositoryFlow puts repository_theme_breakdown on the team fact a
// read from ops served (CHAOS-13070). ops serves shares per theme, not a team
// by repository split, so the table's absolute effort still comes from the
// work-unit SQL, run by readTeamRepositoryFlow for one team only (the rule of
// teamRollupTablesIncluded) and only with the sankey switch on.
func (p *InvestmentProvider) attachTeamRepositoryFlow(ctx context.Context, orgID string, subjects []contextfabric.SubjectRef, facts []contextfabric.CanonicalFact, bound factTimeBound) error {
	ids, _, _ := subjectIndex(subjects, teamPrefix)
	if !teamRollupTablesIncluded(len(ids)) {
		return nil
	}
	for index := range facts {
		fact := &facts[index]
		if fact.Kind != contextfabric.FactInvestment || fact.Subject.Kind != contextfabric.SubjectTeam {
			continue
		}
		table, ok, err := p.readTeamRepositoryFlow(ctx, orgID, strings.TrimPrefix(fact.Subject.CanonicalID, teamPrefix), bound)
		if err != nil {
			return err
		}
		if ok {
			fact.Fields[contractsv1.ContextFabricRenderRepositoryFlowTableField] = table
		}
	}
	return nil
}

// readTeamRepositoryFlow is the table of one team over the window: the owned
// repositories' whole mix and the linked mix of its projects, as the SQL path
// reads them. ok is false when the team has no effort or the table is withheld.
func (p *InvestmentProvider) readTeamRepositoryFlow(ctx context.Context, orgID, teamID string, bound factTimeBound) (contextfabric.FactValue, bool, error) {
	ctx = withLinkedSetMemo(ctx)
	current, _, owned, _, _, projectTeams, ownedRepoMix, err := p.teamOwnedRepoMix(ctx, orgID, []string{teamID}, bound, nil)
	if err != nil {
		return contextfabric.FactValue{}, false, err
	}
	mix, ok := current[teamID]
	if !ok || mix.total() <= 0 {
		return contextfabric.FactValue{}, false, nil
	}
	return p.teamRepositoryThemeBreakdown(ctx, orgID, teamID, owned[teamID], ownedRepoMix, slices.Contains(projectTeams, teamID), mix.theme, bound)
}
