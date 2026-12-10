package graphrank

import (
	"testing"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	"github.com/full-chaos/dev-health-acr/internal/storage"
)

// CHAOS-15232: a work-item dependency edge whose stored scope names two
// repositories (the scope of a converged edge) is admitted only to a caller
// granted every listed repository. Node lists keep their any-of meaning.
func TestDependencyEdgeWithTwoRepositoriesNeedsEveryRepository(t *testing.T) {
	edge := map[string]interface{}{
		authorizationRepositoriesAttr: []string{"example-org/repo-one", "example-org/repo-two"},
		authorizationProjectsAttr:     "*",
		authorizationTeamsAttr:        "*",
	}
	cases := []struct {
		name  string
		repos []string
		want  bool
	}{
		{"repo one only", []string{"example-org/repo-one"}, false},
		{"repo two only", []string{"example-org/repo-two"}, false},
		{"both repositories", []string{"example-org/repo-one", "example-org/repo-two"}, true},
		{"universal", []string{"*"}, true},
	}
	for _, relation := range []string{"BLOCKS", "RELATES_TO", "DUPLICATES"} {
		for _, tc := range cases {
			principal := storage.Principal{OrgID: "org-1", RepositoryScopes: tc.repos}
			if got := AuthorizedEdge(principal, contextfabric.RequestedScope{}, relation, edge); got != tc.want {
				t.Errorf("%s, %s: admitted = %v, want %v", relation, tc.name, got, tc.want)
			}
		}
	}
	// A node with the same list keeps any-of: a team or incident that names
	// two repositories is visible to a caller of either.
	node := map[string]interface{}{
		authorizationRepositoriesAttr: []string{"example-org/repo-one", "example-org/repo-two"},
		authorizationProjectsAttr:     "*",
		authorizationTeamsAttr:        "*",
	}
	if !AuthorizedAttributes(storage.Principal{OrgID: "org-1", RepositoryScopes: []string{"example-org/repo-one"}}, contextfabric.RequestedScope{}, node) {
		t.Errorf("node any-of changed: a caller of one listed repository must still see the node")
	}
}

// TestDependencyEdgeWithAnEmptyRepositoryListIsNeverAdmitted pins that an
// empty repository list on a dependency edge passes the "every listed
// repository" rule for no caller (CHAOS-15232): there is no repository to
// require, so nothing is granted.
func TestDependencyEdgeWithAnEmptyRepositoryListIsNeverAdmitted(t *testing.T) {
	edge := map[string]interface{}{
		authorizationRepositoriesAttr: []string{},
		authorizationProjectsAttr:     "*",
		authorizationTeamsAttr:        "*",
	}
	for _, principal := range []storage.Principal{
		{OrgID: "org-1", RepositoryScopes: []string{"example-org/repo-one"}},
		{OrgID: "org-1", RepositoryScopes: []string{"example-org/*"}},
		{OrgID: "org-1", RepositoryScopes: []string{"*"}},
		{OrgID: "org-1"},
	} {
		for _, relation := range []string{"BLOCKS", "RELATES_TO", "DUPLICATES", "RELATED_TO"} {
			if AuthorizedEdge(principal, contextfabric.RequestedScope{}, relation, edge) {
				t.Errorf("%s, scopes %v: an empty repository list was admitted", relation, principal.RepositoryScopes)
			}
		}
	}
}

// TestAProjectOnlyCallerIsRefusedAnEmptyDependencyRepositoryList pins that an
// explicit empty repository list on a dependency edge is refused before the
// grant class decides: a project-only caller is refused it too.
func TestAProjectOnlyCallerIsRefusedAnEmptyDependencyRepositoryList(t *testing.T) {
	projectOnly := storage.Principal{OrgID: "org-1", ProjectScopes: []string{"project.v2:linear:P-1"}}
	edge := map[string]interface{}{
		authorizationRepositoriesAttr: []string{},
		authorizationProjectsAttr:     "*",
		authorizationTeamsAttr:        "*",
	}
	for _, relation := range []string{"BLOCKS", "RELATES_TO", "DUPLICATES", "RELATED_TO"} {
		if AuthorizedEdge(projectOnly, contextfabric.RequestedScope{}, relation, edge) {
			t.Errorf("%s: a project-only caller was admitted to an empty repository list", relation)
		}
	}
}

// TestADependencyEdgeIsKnownByItsRelationshipFamily pins that the every-listed
// rule follows the work_item_dependency family in the relationship id, for a
// type outside the four (PART_OF passes through the dependency alias table),
// while a PART_OF edge of the hierarchy family keeps the any-one rule.
func TestADependencyEdgeIsKnownByItsRelationshipFamily(t *testing.T) {
	scope := []string{"example-org/repo-one", "example-org/repo-two"}
	edge := func(id string) map[string]interface{} {
		return map[string]interface{}{
			"relationship_id":             id,
			authorizationRepositoriesAttr: scope,
			authorizationProjectsAttr:     "*",
			authorizationTeamsAttr:        "*",
		}
	}
	one := storage.Principal{OrgID: "org-1", RepositoryScopes: []string{"example-org/repo-one"}}
	if AuthorizedEdge(one, contextfabric.RequestedScope{}, "PART_OF", edge("relationship.v2:work_item_dependency:0123456789abcdef0123456789abcdef")) {
		t.Error("a work_item_dependency PART_OF edge listing two repositories was admitted with one")
	}
	if !AuthorizedEdge(one, contextfabric.RequestedScope{}, "PART_OF", edge("relationship.v2:work_item_hierarchy:0123456789abcdef0123456789abcdef")) {
		t.Error("a work_item_hierarchy PART_OF edge lost the any-one rule")
	}
}
