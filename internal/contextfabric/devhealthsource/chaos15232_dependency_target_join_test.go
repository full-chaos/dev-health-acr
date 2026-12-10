package devhealthsource

import (
	"strings"
	"testing"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric/devhealthschema"
)

// dependencyTargetRepositoryJoin is the one join that reads a dependency
// target's repository (CHAOS-15232).
const dependencyTargetRepositoryJoin = "LEFT JOIN repos AS tr FINAL ON tr.id = t.repo_id AND tr.org_id = t.org_id"

// TestDependencyTargetRepositoryJoinIsKeyedOnTheTablesWholeSortKey pins that the
// target repository join adds no row to the dependency row source, which the
// producer and the dependency edge counts both read: it is joined FINAL on
// (id, org_id), the whole sorting key of repos, so at most one repos row
// matches a target. A join on fewer key columns, or without FINAL, could match
// several rows and repeat a dependency row.
func TestDependencyTargetRepositoryJoinIsKeyedOnTheTablesWholeSortKey(t *testing.T) {
	t.Parallel()
	from := dependencyFromSQL()
	if got := strings.Count(from, dependencyTargetRepositoryJoin); got != 1 {
		t.Fatalf("dependency row source carries the target repository join %d times, want 1:\n%s", got, from)
	}
	if got := strings.Count(from, "AS tr "); got != 1 {
		t.Fatalf("dependency row source joins tr %d times, want 1:\n%s", got, from)
	}
	if !strings.Contains(devhealthschema.EngineFull["repos"], "ORDER BY (org_id, id) ") {
		t.Fatalf("repos sort key changed (%q): the target join must stay on the whole sort key", devhealthschema.EngineFull["repos"])
	}
	if !strings.Contains(dependencyEdgeCountSQL(), from) {
		t.Fatal("the dependency edge counts no longer read the producer's own row source")
	}
}
