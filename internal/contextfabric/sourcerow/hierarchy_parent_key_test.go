package sourcerow_test

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/devhealthschema"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/sourcerow"
	"github.com/full-chaos/dev-health-acr/internal/contextpacket"
	contractsv1 "github.com/full-chaos/dev-health-acr/internal/contracts/v1"
	"github.com/full-chaos/dev-health-acr/internal/storage"
)

// A hierarchy ref is served only for a parent the graph producer would name:
// a qualified parent key (devhealthschema.QualifiedParentKey) held by two or
// more work items of the organization is no parent, so its ref is refused
// like a parent that does not exist, for every caller.

const hierarchyQuery = "work_item_hierarchy.v2"

func qualifiedParentKeys(t *testing.T) []string {
	t.Helper()
	samples := map[string]string{"linear:": "linear:KEY-9", "jira:": "jira:KEY-9", "gitlab:": "gitlab:grp/sub:epic:9"}
	keys := make([]string, 0, len(samples))
	for _, prefix := range devhealthschema.QualifiedParentPrefixes() {
		key, ok := samples[prefix]
		if !ok {
			t.Fatalf("prefix %q has no sample parent key", prefix)
		}
		if !devhealthschema.QualifiedParentKey(key) {
			t.Fatalf("%q is not a qualified parent key", key)
		}
		keys = append(keys, key)
	}
	return keys
}

// hierarchyWorld is a child in acme/api naming parent, the parent held in
// holders, and the child row present in the child's repository.
func hierarchyWorld(t *testing.T, parent string, holders ...contractsv1.ResolvedScope) (*world, string) {
	t.Helper()
	kind := contractsv1.ContextFabricEvidenceEntityWorkItemHierarchyV2
	ref, id := mustMint(t, kind, grantedID, "c-1", parent)
	w := newWorld()
	w.repos[grantedID] = grantedRep
	if len(holders) > 0 {
		w.discovered[workItemDiscovery+"|"+parent] = holders
	}
	w.addRow(grantedID, hierarchyQuery, ref, catalogRow(hierarchyQuery, ref, entityTypes[kind], id, grantedRep))
	return w, id
}

func TestHierarchyAmbiguousQualifiedParentKeyIsRefusedLikeAbsent(t *testing.T) {
	kind := string(contractsv1.ContextFabricEvidenceEntityWorkItemHierarchyV2)
	for _, parent := range qualifiedParentKeys(t) {
		for _, principal := range []storage.Principal{unrestricted, universal, restricted} {
			t.Run(parent+"/"+strings.Join(principal.RepositoryScopes, ","), func(t *testing.T) {
				present, id := hierarchyWorld(t, parent, scope(grantedID, grantedRep), scope(secretID, secretRep))
				absent, _ := hierarchyWorld(t, parent)
				expanded, got := resolver(t, present).ResolveSourceRow(context.Background(), principal, kind, id)
				_, want := resolver(t, absent).ResolveSourceRow(context.Background(), principal, kind, id)
				if got.Reason != contextfabric.SourceRowNoRow || want.Reason != contextfabric.SourceRowNoRow {
					t.Fatalf("ambiguous key: %+v (calls %v), absent parent: %+v", got, present.calls, want)
				}
				if !reflect.DeepEqual(expanded, contractsv1.ExpandedEvidence{}) {
					t.Fatalf("ambiguous key expanded %+v", expanded)
				}
				if !reflect.DeepEqual(present.calls, absent.calls) {
					t.Fatalf("calls differ: ambiguous %v, absent %v", present.calls, absent.calls)
				}
				if !got.ParentKeyNotUnique || want.ParentKeyNotUnique {
					t.Fatalf("parent_key_not_unique: ambiguous %v, absent %v", got.ParentKeyNotUnique, want.ParentKeyNotUnique)
				}
			})
		}
	}
}

func TestHierarchyUnambiguousParentKeyIsUnchanged(t *testing.T) {
	kind := string(contractsv1.ContextFabricEvidenceEntityWorkItemHierarchyV2)
	granted, secret := scope(grantedID, grantedRep), scope(secretID, secretRep)
	cases := []struct {
		name                                 string
		parent                               string
		holders                              []contractsv1.ResolvedScope
		restrictedServed, unrestrictedServed bool
	}{
		{"qualified key held once, readable", "jira:KEY-9", []contractsv1.ResolvedScope{granted}, true, true},
		{"qualified key held once, in another repository", "jira:KEY-9", []contractsv1.ResolvedScope{secret}, false, true},
		{"bare number held in two repositories", "7", []contractsv1.ResolvedScope{granted, secret}, true, true},
		{"unmapped prefix held in two repositories", "gh:acme/svc#1", []contractsv1.ResolvedScope{granted, secret}, true, true},
		{"qualified prefix with no key held in two repositories", "jira:", []contractsv1.ResolvedScope{granted, secret}, true, true},
	}
	for _, tc := range cases {
		for _, principal := range []storage.Principal{unrestricted, universal, restricted} {
			t.Run(tc.name+"/"+strings.Join(principal.RepositoryScopes, ","), func(t *testing.T) {
				w, id := hierarchyWorld(t, tc.parent, tc.holders...)
				_, decision := resolver(t, w).ResolveSourceRow(context.Background(), principal, kind, id)
				want := tc.unrestrictedServed
				if principal.RepositoryScopes != nil && principal.RepositoryScopes[0] != "*" {
					want = tc.restrictedServed
				}
				if got := decision.Reason == contextfabric.SourceRowServed; got != want {
					t.Fatalf("served %v, want %v (%+v, calls %v)", got, want, decision, w.calls)
				}
				if decision.ParentKeyNotUnique {
					t.Fatalf("parent_key_not_unique set: %+v", decision)
				}
			})
		}
	}
}

// orgWorlds is one fake ClickHouse per organization: every lookup reads the
// world of the organization it is bound to, so a row of another organization
// is never seen.
type orgWorlds map[string]*world

func (o orgWorlds) of(org string) *world {
	if w, ok := o[org]; ok {
		return w
	}
	w := newWorld()
	o[org] = w
	return w
}

func (o orgWorlds) RepositoryByID(ctx context.Context, org, repoID string) ([]contractsv1.ResolvedScope, error) {
	return o.of(org).RepositoryByID(ctx, org, repoID)
}

func (o orgWorlds) SourceRowRepositories(ctx context.Context, org string, discovery contextpacket.SourceRowDiscovery, entityID string) ([]contractsv1.ResolvedScope, error) {
	return o.of(org).SourceRowRepositories(ctx, org, discovery, entityID)
}

func (o orgWorlds) ResolveOrganizationRow(ctx context.Context, org string, read contextpacket.SourceRowRead) ([]contextpacket.OrganizationRowReference, error) {
	return o.of(org).ResolveOrganizationRow(ctx, org, read)
}

func (o orgWorlds) ResolveSourceRow(ctx context.Context, org string, target contractsv1.ResolvedScope, read contextpacket.SourceRowRead) ([]contextpacket.EvidenceReference, error) {
	return o.of(org).ResolveSourceRow(ctx, org, target, read)
}

// The uniqueness count is the caller's organization's: a holder of the same
// key in another organization neither makes the key ambiguous nor lets a
// caller of that organization read the row.
func TestHierarchyParentKeyUniquenessIsTheCallersOrganization(t *testing.T) {
	const otherOrg = "org_2"
	const otherID = "40000000-0000-4000-8000-000000000004"
	kind := string(contractsv1.ContextFabricEvidenceEntityWorkItemHierarchyV2)
	for _, parent := range qualifiedParentKeys(t) {
		t.Run(parent, func(t *testing.T) {
			own, id := hierarchyWorld(t, parent, scope(grantedID, grantedRep))
			other := newWorld()
			other.repos[otherID] = "acme/other"
			other.discovered[workItemDiscovery+"|"+parent] = []contractsv1.ResolvedScope{scope(otherID, "acme/other")}
			worlds := orgWorlds{orgID: own, otherOrg: other}
			r, err := sourcerow.New(worlds, contextpacket.NewEvidenceResolver(contextpacket.EvidenceResolverOptions{Now: func() time.Time { return observedAt.Add(time.Hour) }}), nil)
			if err != nil {
				t.Fatal(err)
			}
			for _, principal := range []storage.Principal{unrestricted, restricted} {
				if _, decision := r.ResolveSourceRow(context.Background(), principal, kind, id); decision.Reason != contextfabric.SourceRowServed || decision.ParentKeyNotUnique {
					t.Fatalf("%v: a holder in another organization changed the decision: %+v", principal.RepositoryScopes, decision)
				}
			}
			for _, call := range own.calls {
				if !strings.Contains(call, "("+orgID+",") {
					t.Fatalf("lookup not bound to the caller's organization: %v", own.calls)
				}
			}
			for _, principal := range []storage.Principal{{OrgID: otherOrg}, {OrgID: otherOrg, RepositoryScopes: []string{"*"}}} {
				expanded, decision := r.ResolveSourceRow(context.Background(), principal, kind, id)
				if decision.Reason != contextfabric.SourceRowNoRow || !reflect.DeepEqual(expanded, contractsv1.ExpandedEvidence{}) {
					t.Fatalf("%s caller read another organization's row: %+v", principal.OrgID, decision)
				}
			}
			for _, call := range other.calls {
				if strings.HasPrefix(call, "row(") {
					t.Fatalf("another organization's caller ran a row read: %v", other.calls)
				}
			}
		})
	}
}
