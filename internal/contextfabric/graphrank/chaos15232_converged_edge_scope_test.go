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
