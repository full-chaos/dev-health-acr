package sourcerow_test

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/directread"
	"github.com/full-chaos/dev-health-acr/internal/contextpacket"
	contractsv1 "github.com/full-chaos/dev-health-acr/internal/contracts/v1"
	"github.com/full-chaos/dev-health-acr/internal/storage"
)

// saturatedCase is one discovery a ref's decision takes, with the list it
// returns placed by place. absent: a ref whose discovery finds nothing ends
// in the same refusal as one out of the caller's grant.
type saturatedCase struct {
	name   string
	kind   string
	id     string
	place  func(w *world, found []contractsv1.ResolvedScope)
	absent bool
}

func saturatedCases(t *testing.T) []saturatedCase {
	t.Helper()
	incident := string(contextpacket.SourceRowDiscoveryIncident)
	_, dependencyID := mustMint(t, contractsv1.ContextFabricEvidenceEntityWorkItemDependencyV2, "linear:SRC-1", "linear:TGT-1", "blocks:fwd")
	_, hierarchyID := mustMint(t, contractsv1.ContextFabricEvidenceEntityWorkItemHierarchyV2, grantedID, "jira:CHILD-1", "native:PARENT-1")
	teamValues := []string{zeroRepoID, "linear:ITEM-2", "ari:cloud:identity::team/1", "native_team"}
	_, teamID := mustMint(t, contractsv1.ContextFabricEvidenceEntityWorkItemTeamV2, teamValues...)
	_, deploymentIncidentID := mustMint(t, contractsv1.ContextFabricEvidenceEntityDeploymentIncidentV2, grantedID, "dep:1", "INC-1", "native")
	return []saturatedCase{
		{
			name: "work item team, work item", kind: string(contractsv1.ContextFabricEvidenceEntityWorkItemTeamV2), id: teamID, absent: true,
			place: func(w *world, found []contractsv1.ResolvedScope) {
				w.gate = &fakeGate{world: w, outcomes: map[string]directread.SubjectOutcome{contextfabric.TeamCanonicalID(teamValues[2]): directread.SubjectAdmitted}}
				w.discovered[workItemDiscovery+"|linear:ITEM-2"] = found
			},
		},
		{
			name: "work item dependency, source", kind: string(contractsv1.ContextFabricEvidenceEntityWorkItemDependencyV2), id: dependencyID, absent: true,
			place: func(w *world, found []contractsv1.ResolvedScope) {
				w.discovered[workItemDiscovery+"|linear:SRC-1"] = found
			},
		},
		{
			name: "work item dependency, target", kind: string(contractsv1.ContextFabricEvidenceEntityWorkItemDependencyV2), id: dependencyID,
			place: func(w *world, found []contractsv1.ResolvedScope) {
				w.discovered[workItemDiscovery+"|linear:SRC-1"] = []contractsv1.ResolvedScope{scope(grantedID, grantedRep)}
				w.discovered[workItemDiscovery+"|linear:TGT-1"] = found
			},
		},
		{
			name: "work item hierarchy, parent", kind: string(contractsv1.ContextFabricEvidenceEntityWorkItemHierarchyV2), id: hierarchyID,
			place: func(w *world, found []contractsv1.ResolvedScope) {
				w.repos[grantedID] = grantedRep
				w.discovered[workItemDiscovery+"|native:PARENT-1"] = found
			},
		},
		{
			name: "deployment incident, incident", kind: string(contractsv1.ContextFabricEvidenceEntityDeploymentIncidentV2), id: deploymentIncidentID,
			place: func(w *world, found []contractsv1.ResolvedScope) {
				w.repos[grantedID] = grantedRep
				w.discovered[incident+"|INC-1"] = found
			},
		},
		{
			name: "incident", kind: string(contractsv1.ContextFabricEvidenceEntityIncident), id: "INC-9", absent: true,
			place: func(w *world, found []contractsv1.ResolvedScope) {
				w.discovered[incident+"|INC-9"] = found
			},
		},
	}
}

// A discovery list longer than the bound may hold only part of a row's
// repositories, so it is never read. For a restricted caller the grant still
// decides alone: a list the grant reaches none of runs the same reads, and
// ends in the same decision, as a one-repository list out of the grant (and,
// where a missing row is refused, as a ref that names nothing). A list the
// grant reaches stays refused as ambiguous, after the same reads.
func TestSaturatedDiscoveryReadsAndDecidesLikeOutOfScope(t *testing.T) {
	bound := contextpacket.MaxSourceRowRepositories()
	saturated := func(first contractsv1.ResolvedScope) []contractsv1.ResolvedScope {
		found := []contractsv1.ResolvedScope{first}
		for i := 1; i <= bound; i++ {
			found = append(found, scope(fmt.Sprintf("40000000-0000-4000-8000-%012d", i), fmt.Sprintf("other-org/r%03d", i)))
		}
		return found
	}
	secret := scope(secretID, secretRep)
	for _, tc := range saturatedCases(t) {
		t.Run(tc.name, func(t *testing.T) {
			run := func(principal storage.Principal, found []contractsv1.ResolvedScope) (*world, contractsv1.ExpandedEvidence, contextfabric.SourceRowDecision) {
				w := newWorld()
				tc.place(w, found)
				admitter := &recordingAdmitter{world: w, admitted: map[string]bool{}}
				expanded, decision := resolver(t, w).WithRepoLessAdmitter(admitter).ResolveSourceRow(context.Background(), principal, tc.kind, tc.id)
				return w, expanded, decision
			}
			counted := func(decision contextfabric.SourceRowDecision) contextfabric.SourceRowDecision {
				decision.Repositories, decision.Admitted = 0, 0
				return decision
			}
			outWorld, outExpansion, out := run(restricted, saturated(secret))
			oneWorld, oneExpansion, one := run(restricted, []contractsv1.ResolvedScope{secret})
			if out.Reason != contextfabric.SourceRowNoRow {
				t.Fatalf("saturated list out of the grant: %+v, calls %v", out, outWorld.calls)
			}
			if !reflect.DeepEqual(outWorld.calls, oneWorld.calls) {
				t.Fatalf("reads differ:\n saturated %v\n one       %v", outWorld.calls, oneWorld.calls)
			}
			if !reflect.DeepEqual(counted(out), counted(one)) || !reflect.DeepEqual(outExpansion, oneExpansion) {
				t.Fatalf("decisions differ: saturated %+v, one %+v", out, one)
			}
			if out.Repositories != one.Repositories+bound || out.Admitted != one.Admitted {
				t.Fatalf("saturated list not counted: %+v", out)
			}
			if tc.absent {
				absentWorld, absentExpansion, absent := run(restricted, nil)
				if !reflect.DeepEqual(outWorld.calls, absentWorld.calls) {
					t.Fatalf("reads differ:\n saturated %v\n absent    %v", outWorld.calls, absentWorld.calls)
				}
				if !reflect.DeepEqual(counted(out), counted(absent)) || !reflect.DeepEqual(outExpansion, absentExpansion) {
					t.Fatalf("decisions differ: saturated %+v, absent %+v", out, absent)
				}
			}
			for _, covered := range []struct {
				name      string
				principal storage.Principal
				found     []contractsv1.ResolvedScope
			}{
				{"restricted, list holds a granted repository", restricted, saturated(scope(grantedID, grantedRep))},
				{"unrestricted", unrestricted, saturated(secret)},
			} {
				w, _, decision := run(covered.principal, covered.found)
				if decision.Reason != contextfabric.SourceRowAmbiguous {
					t.Fatalf("%s: %+v, calls %v", covered.name, decision, w.calls)
				}
				for _, call := range w.calls {
					if strings.HasPrefix(call, "row(") {
						t.Fatalf("%s: a saturated list was read: %v", covered.name, w.calls)
					}
				}
				if !reflect.DeepEqual(w.calls, outWorld.calls) {
					t.Fatalf("%s: reads differ:\n covered %v\n refused %v", covered.name, w.calls, outWorld.calls)
				}
			}
		})
	}
}
