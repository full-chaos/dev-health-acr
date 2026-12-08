package devhealthfacts

import (
	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	"github.com/full-chaos/dev-health-acr/internal/contextpacket"
	"github.com/full-chaos/dev-health-acr/internal/hostedmetrics"
)

// NewProviders returns every contextfabric.FactProvider this package
// implements, ready to hand to contextfabric.NewFactCapabilityRegistry. It
// registers exactly one provider per FactKind, as the registry requires --
// see doc.go for the full list of FactKinds this package covers and the
// eight it deliberately leaves unregistered.
func NewProviders(client contextpacket.ClickHouseQueryClient) []contextfabric.FactProvider {
	return NewProvidersWithOperations(client, nil)
}

// NewProvidersWithOperations is NewProviders with the operation holder the
// source_health provider reads the ops sourceHealth root through. A nil
// holder makes that provider answer a limitation row on every read.
func NewProvidersWithOperations(client contextpacket.ClickHouseQueryClient, operations *OperationHolder) []contextfabric.FactProvider {
	return NewProvidersWithOptions(client, ProviderOptions{Operations: operations})
}

// ProviderOptions are the deployment switches the providers read.
type ProviderOptions struct {
	// Operations is the holder the source_health provider reads through; nil
	// answers a limitation row on every read.
	Operations *OperationHolder

	Metrics *hostedmetrics.Instruments

	// CompletionDistributionEnabled lets the team workload fact emit its
	// completion distribution (CHAOS-12607; config
	// ACR_CONTEXT_FABRIC_COMPLETION_DISTRIBUTION_ENABLED, default off).
	CompletionDistributionEnabled bool
	// InvestmentSunburstEnabled lets a team or repository investment fact
	// carry its subcategory_breakdown detail table, read from ops through
	// Operations (CHAOS-12554; config
	// ACR_CONTEXT_FABRIC_INVESTMENT_SUNBURST_ENABLED, default off). Off, the
	// investment read makes no call and its facts are as before.
	InvestmentSunburstEnabled bool
	// InvestmentRepositoryFromOps reads a repository's investment mix from
	// the ops investmentBreakdownRepository answers (CHAOS-12690 I1a; config
	// ACR_CONTEXT_FABRIC_INVESTMENT_REPOSITORY_FROM_OPS_ENABLED, default off).
	// Off, the mix is read as before.
	InvestmentRepositoryFromOps bool
	// InvestmentTeamFromOps reads a team's investment mix from the ops
	// investmentBreakdownTeam answers (CHAOS-12690 I2; config
	// ACR_CONTEXT_FABRIC_INVESTMENT_TEAM_FROM_OPS_ENABLED, default off).
	InvestmentTeamFromOps bool
	// InvestmentSankeyEnabled lets a team mix read from ops carry the
	// repository_theme_breakdown table, read from the work-unit SQL by a narrow
	// reader (CHAOS-13070; config ACR_CONTEXT_FABRIC_INVESTMENT_SANKEY_ENABLED,
	// default off). Off, that read makes no statement.
	InvestmentSankeyEnabled bool
}

// NewProvidersWithOptions is NewProviders with the deployment switches.
func NewProvidersWithOptions(client contextpacket.ClickHouseQueryClient, options ProviderOptions) []contextfabric.FactProvider {
	operations := options.Operations
	blockers := newBlockersProvider(client)
	blockers.metrics = options.Metrics
	workload := newWorkloadProvider(client)
	workload.completionDistribution = options.CompletionDistributionEnabled
	investment := newInvestmentProvider(client)
	investment.operations = operations
	investment.subcategoryBreakdown = options.InvestmentSunburstEnabled
	investment.repositoryFromOps = options.InvestmentRepositoryFromOps
	investment.teamFromOps = options.InvestmentTeamFromOps
	investment.sankey = options.InvestmentSankeyEnabled
	return []contextfabric.FactProvider{
		newIdentityProvider(client),
		newMembershipProvider(client),
		newStatusProvider(client),
		newActualCompletionProvider(client),
		newWorkProvider(client),
		blockers,
		newRequiredChildrenProvider(client),
		newPullRequestsProvider(client),
		newReviewsProvider(client),
		newContinuousIntegrationProvider(client),
		newDeploymentsProvider(client),
		newIncidentsProvider(client),
		newMetricsProvider(client),
		newHealthProvider(client),
		workload,
		investment,
		newReadinessProvider(client),
		newOperationalDeficienciesProvider(client),
		newSourceHealthProvider(operations),
		newFlowProvider(client),
		newLandscapeProvider(client),
		newSecurityAlertsProvider(client),
		newCommitmentProvider(client),
		newFileHotspotsProvider(client),
	}
}
