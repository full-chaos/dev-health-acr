package directread

import (
	"testing"

	"github.com/full-chaos/dev-health-acr/internal/storage"
)

// TestTheEdgeGateWithholdsAnEmptyDependencyListFromAProjectOnlyCaller pins
// CHAOS-15232 at the MCP edge gate: a dependency edge with an explicit empty
// repository list is withheld from a project-only caller even when both ends
// are admitted.
func TestTheEdgeGateWithholdsAnEmptyDependencyListFromAProjectOnlyCaller(t *testing.T) {
	principal := storage.Principal{OrgID: "org-1", ProjectScopes: []string{"project.v2:linear:P-1"}}
	attributes := map[string]interface{}{
		"authorization_repositories": []string{},
		"authorization_projects":     "*",
		"authorization_teams":        "*",
	}
	for _, relation := range []string{"BLOCKS", "RELATES_TO", "DUPLICATES", "RELATED_TO"} {
		if got := EdgeGate(principal, relation, attributes, true, true); got == EdgeVisible {
			t.Errorf("%s: an empty repository list is visible to a project-only caller", relation)
		}
	}
}
