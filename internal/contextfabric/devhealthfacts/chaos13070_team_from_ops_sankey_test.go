package devhealthfacts_test

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/devhealthfacts"
	contractsv1 "github.com/full-chaos/dev-health-acr/internal/contracts/v1"
	"github.com/full-chaos/dev-health-acr/internal/storage"
)

// CHAOS-13070: a team mix read from ops carries the repository_theme_breakdown
// table only when the sankey switch is on, read by a narrow SQL reader; off, no
// work-unit statement runs. On, the table is the one the SQL path serves.

type opsTeamMixCaller struct{ calls int }

func (c *opsTeamMixCaller) CallOperation(_ context.Context, _ storage.Principal, _ string, variables json.RawMessage) (devhealthfacts.OperationOutcome, error) {
	c.calls++
	items, dimension := `[{"key":"feature_delivery","value":7.5,"__typename":"BreakdownItem"},{"key":"quality","value":2,"__typename":"BreakdownItem"},{"key":"operational","value":0.5,"__typename":"BreakdownItem"}]`, "theme"
	if strings.Contains(string(variables), `"dimension":"SUBCATEGORY"`) {
		items = `[{"key":"feature_delivery.roadmap","value":7.5,"__typename":"BreakdownItem"},{"key":"quality.bugfix","value":2,"__typename":"BreakdownItem"},{"key":"operational.support","value":0.5,"__typename":"BreakdownItem"}]`
		dimension = "subcategory"
	}
	body := `{"analytics":{"breakdowns":[{"dimension":"` + dimension + `","measure":"issue_size","items":` + items + `,"__typename":"BreakdownResult"}],"evidenceQualityDistribution":null,"evidenceQualityStats":{"total":4,"uncategorizedCount":0,"sizedUnitCount":4,"__typename":"EvidenceQualityStats"},"__typename":"AnalyticsResult"}}`
	return devhealthfacts.OperationOutcome{Served: true, Complete: true, Data: json.RawMessage(body)}, nil
}

func readTeamWithOptions(t *testing.T, client *fakeClient, options devhealthfacts.ProviderOptions, teams ...string) contextfabric.FactProviderResult {
	t.Helper()
	subjects := make([]contextfabric.SubjectRef, len(teams))
	for i, team := range teams {
		subjects[i] = teamSubject(team)
	}
	provider := findProvider(t, devhealthfacts.NewProvidersWithOptions(client, options), contextfabric.FactInvestment)
	result, err := provider.ReadFacts(context.Background(), storage.Principal{OrgID: "org-1"}, contextfabric.FactQuery{
		Time: contextfabric.TimeContext{Axis: contextfabric.TemporalCurrent, EvidenceWindow: committedTrailing30d()},
		Kind: contextfabric.FactInvestment, Subjects: subjects,
	})
	if err != nil {
		t.Fatalf("ReadFacts: %v", err)
	}
	return result
}

func fromOpsOptions(caller devhealthfacts.OperationCaller, sankey bool) devhealthfacts.ProviderOptions {
	return devhealthfacts.ProviderOptions{
		Operations: sourceHealthHolder(caller), InvestmentTeamFromOps: true, InvestmentSankeyEnabled: sankey,
	}
}

func sankeyWorkUnitStatements(client *fakeClient) int {
	n := 0
	for _, q := range client.queries {
		if strings.Contains(q.statement, "work_unit_investments") {
			n++
		}
	}
	return n
}

func TestTeamFromOpsSankeyOffRunsNoSankeySQL(t *testing.T) {
	t.Parallel()
	client := &fakeClient{tables: twoRepositoryTeamTables()}
	caller := &opsTeamMixCaller{}
	result := readTeamWithOptions(t, client, fromOpsOptions(caller, false), "T")
	if len(result.Facts) != 1 {
		t.Fatalf("facts = %d, want the ops team fact", len(result.Facts))
	}
	if caller.calls == 0 {
		t.Fatal("control: the ops caller was not called")
	}
	if _, ok := result.Facts[0].Fields[contractsv1.ContextFabricRenderRepositoryFlowTableField]; ok {
		t.Fatal("the sankey table is served with the sankey switch off")
	}
	if len(client.queries) != 0 {
		t.Fatalf("sankey off ran %d SQL statements (%d on work_unit_investments), want 0", len(client.queries), sankeyWorkUnitStatements(client))
	}
}

func TestTeamFromOpsKeepsTheRepositoryThemeBreakdown(t *testing.T) {
	t.Parallel()
	sqlClient := &fakeClient{tables: twoRepositoryTeamTables()}
	sqlResult := readTeamWithOptions(t, sqlClient, devhealthfacts.ProviderOptions{}, "T")
	want, ok := sqlResult.Facts[0].Fields[contractsv1.ContextFabricRenderRepositoryFlowTableField]
	if !ok || want.Table == nil || len(want.Rows) == 0 {
		t.Fatalf("control: the SQL path serves no table: %v", sqlResult.Facts[0].Fields)
	}

	client := &fakeClient{tables: twoRepositoryTeamTables()}
	result := readTeamWithOptions(t, client, fromOpsOptions(&opsTeamMixCaller{}, true), "T")
	if len(result.Facts) != 1 {
		t.Fatalf("facts = %d, want 1", len(result.Facts))
	}
	got, ok := result.Facts[0].Fields[contractsv1.ContextFabricRenderRepositoryFlowTableField]
	if !ok || got.Table == nil {
		t.Fatalf("the ops team fact carries no %s table: %v", contractsv1.ContextFabricRenderRepositoryFlowTableField, result.Facts[0].Fields)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("table differs from the SQL path\nops path: %+v\nsql path: %+v", got, want)
	}
	if mix := result.Facts[0].Fields["mix_source"].String; mix == nil || *mix != "ops.investmentBreakdownTeam" {
		t.Fatalf("mix_source = %v, want the ops answer beside the table", mix)
	}
	if got := sankeyWorkUnitStatements(client); got == 0 {
		t.Fatal("control: the sankey reader read no work units")
	}
}

func TestTeamFromOpsSankeyServesNoTableOnAManyTeamRead(t *testing.T) {
	t.Parallel()
	client := &fakeClient{tables: twoRepositoryTeamTables()}
	result := readTeamWithOptions(t, client, fromOpsOptions(&opsTeamMixCaller{}, true), "T", "U")
	for _, fact := range result.Facts {
		if _, ok := fact.Fields[contractsv1.ContextFabricRenderRepositoryFlowTableField]; ok {
			t.Fatalf("a many-team read carries the table: %s", fact.Subject.CanonicalID)
		}
	}
	if len(client.queries) != 0 {
		t.Fatalf("a many-team read ran %d SQL statements, want 0", len(client.queries))
	}
}
