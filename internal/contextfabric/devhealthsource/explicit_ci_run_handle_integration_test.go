package devhealthsource_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/devhealthsource"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/falkorgraph"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/graphrank"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/identity"
	contractsv1 "github.com/full-chaos/dev-health-acr/internal/contracts/v1"
	"github.com/full-chaos/dev-health-acr/internal/storage"
)

// TestExplicitCIRunHandleOnRealProducers resolves a ci_run_id subject handle
// through the real resolver: seeded ClickHouse, the real producers into a real
// FalkorDB, the real census. CI run 554433 exists in two repositories, so only
// the repository the question names can anchor it.
func TestExplicitCIRunHandleOnRealProducers(t *testing.T) {
	ctx := context.Background()
	query, direct := newDevHealthClickHouseIntegrationClient(t, ctx)
	for _, statement := range productionSchemaDDL() {
		if err := direct.Exec(ctx, statement); err != nil {
			t.Fatalf("apply rendered schema statement: %v\n%s", err, statement)
		}
	}
	createProjectMembershipPresenceView(t, ctx, direct)
	adapter := chaos7074FalkorAdapterWith(t, ctx, func(c *falkorgraph.Config) {
		c.CensusFunc = devhealthsource.NewCensusFunc(query)
		c.WorkItemKeyPrefix = devhealthsource.NewWorkItemKeyPrefixFunc(query)
		c.HandleGrammarChecker = func(kind contractsv1.ContextFabricSubjectKind, patternID, value string) (string, bool) {
			return graphrank.HandleSourceColumn(kind, patternID)
		}
	})
	now := time.Now().UTC()
	orgID := "o3000000-0000-4000-8000-000000007425"
	o3Seed(t, ctx, direct, orgID, now)
	for _, repo := range []int{1, 2} {
		if err := direct.Exec(ctx, `INSERT INTO ci_pipeline_runs (repo_id, run_id, status, started_at, last_synced, org_id) VALUES (?, ?, ?, ?, ?, ?)`,
			o3UUID(orgID+"R"+fmt.Sprint(repo)), "554433", "success", now.Add(-time.Hour), now, orgID); err != nil {
			t.Fatalf("seed CI run: %v", err)
		}
	}
	main, err := devhealthsource.NewClickHouseProjectionSource(query)
	if err != nil {
		t.Fatal(err)
	}
	drainSource(t, ctx, main, adapter, orgID, devhealthsource.SourceName)

	principal := storage.Principal{OrgID: orgID, Subject: "u", CredentialID: "c"}
	resolve := func(t *testing.T, id, question string, terms ...string) contextfabric.SubjectResolution {
		t.Helper()
		rctx := chaos7126Ctx(id)
		binding, err := adapter.ResolveInvestigationBinding(rctx, principal)
		if err != nil {
			t.Fatal(err)
		}
		request := contextfabric.InvestigationRequest{
			SchemaVersion: contextfabric.InvestigationRequestSchemaV1, RequestID: "request_" + id, Question: question,
			TimeContext: contextfabric.TimeContext{Axis: contextfabric.TemporalCurrent},
			Options: contextfabric.InvestigationOptions{
				MaxSubjectCandidates: 10, MaxCohortMembers: 50, MaxRelationshipPaths: 50,
				MaxDrivers: 10, MaxEvidenceRefs: 100, MaxSerializedBytes: 262144, AllowClarification: true,
			},
			Consumer: contextfabric.ConsumerInfo{Name: "test", Version: "v1", Surface: "test"},
			SubjectHandles: []contractsv1.ContextFabricRequestedHandle{
				{Kind: contractsv1.ContextFabricSubjectCIRun, PatternID: "ci_run_id", Value: "554433"},
			},
		}
		interpreted := contextfabric.InterpretedQuestion{
			Shape: contextfabric.ShapeOpen, RequestedJudgment: "status", SubjectTerms: terms,
			TimeContext:      contextfabric.TimeContext{Axis: contextfabric.TemporalCurrent},
			FactRequirements: []contextfabric.FactRequirement{{Kind: contextfabric.FactStatus}},
		}
		resolution, _, _, _, err := adapter.ResolveSubjects(rctx, principal, request, interpreted, binding, nil, nil, nil, "")
		if err != nil {
			t.Fatal(err)
		}
		return resolution
	}
	runID, omitted, err := identity.Derive(identity.KindCIPipelineRun, []string{o3UUID(orgID + "R1"), "554433"}, nil)
	if err != nil || omitted {
		t.Fatalf("derive CI run id: omitted=%v err=%v", omitted, err)
	}

	t.Run("repository named in the question anchors the handle", func(t *testing.T) {
		resolution := resolve(t, "named", "Did CI run 554433 in acme/r1 pass?", "acme/r1")
		var kinds []string
		got := ""
		for _, s := range resolution.Committed {
			kinds = append(kinds, string(s.Kind))
			if s.Kind == contractsv1.ContextFabricSubjectCIRun {
				got = s.CanonicalID
			}
		}
		if got != runID+"PLANTED" {
			t.Fatalf("Committed kinds = %v, CI run = %q, want %q", kinds, got, runID)
		}
	})
	t.Run("no repository named leaves the handle for clarification", func(t *testing.T) {
		resolution := resolve(t, "unnamed", "Did CI run 554433 pass?", "CI run 554433")
		for _, s := range resolution.Committed {
			if s.Kind == contractsv1.ContextFabricSubjectCIRun {
				t.Fatalf("Committed = %#v, want no CI run: 554433 exists in two repositories", resolution.Committed)
			}
		}
	})
}
