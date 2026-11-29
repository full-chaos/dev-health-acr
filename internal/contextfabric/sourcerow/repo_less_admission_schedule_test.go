package sourcerow_test

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/directread"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/sourcerow"
	contractsv1 "github.com/full-chaos/dev-health-acr/internal/contracts/v1"
	"github.com/full-chaos/dev-health-acr/internal/storage"
)

// recordingAdmitter is the repo-less work item decision: it admits the ids in
// admitted (an existing row the caller's grant reaches) and records each call
// in the world's read log, with all its arguments.
type recordingAdmitter struct {
	world    *world
	admitted map[string]bool
}

func (a *recordingAdmitter) AdmitsRepoLessWorkItem(_ context.Context, principal storage.Principal, workItemID string) (contextfabric.SourceRowAdmissionBasis, error) {
	a.world.calls = append(a.world.calls, fmt.Sprintf("admit(%s,%s)", principal.OrgID, workItemID))
	if a.admitted[workItemID] {
		return contextfabric.SourceRowBasisProjectOwnership, nil
	}
	return "", nil
}

// scheduleCase is one kind whose decision takes the repo-less admission. Each
// world gets the same id: in scope (the row exists and the grant reaches its
// work items), out of scope (the row exists, the grant does not reach it,
// with its work items repo-less or in a repository the grant does not name),
// and absent (the id names nothing).
type scheduleCase struct {
	name    string
	kind    string
	values  []string
	id      string
	query   string
	locator string
	// entityType and entityID are the catalog row's source columns.
	entityType string
	entityID   string
	readIn     contractsv1.ResolvedScope
	// workItems are the work item ids the decision admits through the
	// repo-less admitter.
	workItems []string
	// anchor seeds what exists for every caller and every world: a
	// repository a UUID segment names.
	anchor func(w *world)
	// team: the row names this team; the gate admits it.
	team string
}

func scheduleCases(t *testing.T) []scheduleCase {
	t.Helper()
	zero := scope(zeroRepoID, "")
	dependency, dependencyID := mustMint(t, contractsv1.ContextFabricEvidenceEntityWorkItemDependencyV2, "linear:SRC-1", "linear:TGT-1", "blocks:fwd")
	hierarchy, hierarchyID := mustMint(t, contractsv1.ContextFabricEvidenceEntityWorkItemHierarchyV2, grantedID, "jira:CHILD-1", "linear:PARENT-1")
	teamValues := []string{zeroRepoID, "linear:ITEM-2", "ari:cloud:identity::team/1", "native_team"}
	team, teamID := mustMint(t, contractsv1.ContextFabricEvidenceEntityWorkItemTeamV2, teamValues...)
	return []scheduleCase{
		{
			name: "work item", kind: string(contractsv1.ContextFabricEvidenceEntityWorkItem), id: zeroRepoID + ":linear:ITEM-1",
			query: "work_items.v1", locator: "acr:v1:work-item:linear:ITEM-1", entityType: "work_item", entityID: "linear:ITEM-1", readIn: zero, workItems: []string{"linear:ITEM-1"},
		},
		{
			name: "work item dependency", kind: string(contractsv1.ContextFabricEvidenceEntityWorkItemDependencyV2), id: dependencyID,
			query: "work_item_dependencies.v2", locator: dependency, entityType: "work_item_dependency", entityID: dependencyID, readIn: zero, workItems: []string{"linear:SRC-1", "linear:TGT-1"},
		},
		{
			name: "work item hierarchy", kind: string(contractsv1.ContextFabricEvidenceEntityWorkItemHierarchyV2), id: hierarchyID,
			query: "work_item_hierarchy.v2", locator: hierarchy, entityType: "work_item_hierarchy", entityID: hierarchyID, readIn: scope(grantedID, grantedRep), workItems: []string{"linear:PARENT-1"},
			anchor: func(w *world) { w.repos[grantedID] = grantedRep },
		},
		{
			name: "work item team", kind: string(contractsv1.ContextFabricEvidenceEntityWorkItemTeamV2), id: teamID,
			query: "work_item_teams.v2", locator: team, entityType: "work_item_team", entityID: teamID, readIn: zero, workItems: []string{"linear:ITEM-2"},
			team: contextfabric.TeamCanonicalID(teamValues[2]),
		},
	}
}

// The repo-less admission runs the same reads, with the same arguments, in
// the same order, for a ref in the caller's scope, one out of it and one that
// names nothing: the grant decides only what is served, never which reads run
// before the decision. The in-scope ref then reads its row; the two refusals
// end in the same decision and body.
func TestRepoLessAdmissionReadsAreTheSameInAndOutOfScope(t *testing.T) {
	for _, tc := range scheduleCases(t) {
		t.Run(tc.name, func(t *testing.T) {
			build := func(placed *contractsv1.ResolvedScope, admitted bool) (*world, *sourcerow.Resolver) {
				w := newWorld()
				if tc.anchor != nil {
					tc.anchor(w)
				}
				if tc.team != "" {
					w.gate = &fakeGate{world: w, outcomes: map[string]directread.SubjectOutcome{tc.team: directread.SubjectAdmitted}}
				}
				admitter := &recordingAdmitter{world: w, admitted: map[string]bool{}}
				if placed != nil {
					for _, item := range tc.workItems {
						w.discovered[workItemDiscovery+"|"+item] = []contractsv1.ResolvedScope{*placed}
						admitter.admitted[item] = admitted
					}
					w.addRow(tc.readIn.RepoID, tc.query, tc.locator, catalogRow(tc.query, tc.locator, tc.entityType, tc.entityID, tc.readIn.RepoSlug))
				}
				return w, resolver(t, w).WithRepoLessAdmitter(admitter)
			}
			zero := scope(zeroRepoID, "")
			secret := scope(secretID, secretRep)
			inWorld, in := build(&zero, true)
			outWorld, out := build(&zero, false)
			elsewhereWorld, elsewhere := build(&secret, false)
			absentWorld, absent := build(nil, false)

			_, served := in.ResolveSourceRow(context.Background(), restricted, tc.kind, tc.id)
			if served.Reason != contextfabric.SourceRowServed {
				t.Fatalf("in-scope ref not served: %+v, calls %v", served, inWorld.calls)
			}
			if tc.name == "work item" && served.AdmissionBasis != contextfabric.SourceRowBasisProjectOwnership {
				t.Fatalf("admission basis = %q, want the repo-less admitter's %q", served.AdmissionBasis, contextfabric.SourceRowBasisProjectOwnership)
			}
			last := len(inWorld.calls) - 1
			if last < 0 || !strings.HasPrefix(inWorld.calls[last], "row(") {
				t.Fatalf("in-scope ref did not end on its row read: %v", inWorld.calls)
			}
			admission := inWorld.calls[:last]
			missingExpansion, missing := absent.ResolveSourceRow(context.Background(), restricted, tc.kind, tc.id)
			for _, refusal := range []struct {
				name     string
				w        *world
				resolver *sourcerow.Resolver
			}{{"out of scope, repo-less", outWorld, out}, {"out of scope, other repository", elsewhereWorld, elsewhere}} {
				refusedExpansion, refused := refusal.resolver.ResolveSourceRow(context.Background(), restricted, tc.kind, tc.id)
				if !reflect.DeepEqual(refusal.w.calls, admission) || !reflect.DeepEqual(absentWorld.calls, admission) {
					t.Fatalf("%s: reads differ:\n in scope %v\n refused  %v\n absent   %v", refusal.name, admission, refusal.w.calls, absentWorld.calls)
				}
				for _, decision := range []contextfabric.SourceRowDecision{refused, missing} {
					if (decision.Admitted == 0) != (decision.AdmissionBasis == "") {
						t.Fatalf("%s: admitted = %d with admission basis %q, want a basis exactly when something was admitted", refusal.name, decision.Admitted, decision.AdmissionBasis)
					}
				}
				if refused.Reason != contextfabric.SourceRowNoRow || missing.Reason != contextfabric.SourceRowNoRow {
					t.Fatalf("%s: reasons: refused %+v, absent %+v", refusal.name, refused, missing)
				}
				refused.Repositories, refused.Admitted = 0, 0
				want := missing
				want.Repositories, want.Admitted = 0, 0
				if !reflect.DeepEqual(refused, want) || !reflect.DeepEqual(refusedExpansion, missingExpansion) {
					t.Fatalf("%s: decisions differ: refused %+v, absent %+v", refusal.name, refused, want)
				}
			}
			admits := 0
			for _, call := range absentWorld.calls {
				if strings.HasPrefix(call, "admit(") {
					admits++
				}
			}
			if admits != len(tc.workItems) {
				t.Fatalf("absent ref ran %d repo-less admissions, want %d: %v", admits, len(tc.workItems), absentWorld.calls)
			}
		})
	}
}
