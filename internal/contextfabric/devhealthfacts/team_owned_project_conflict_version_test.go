package devhealthfacts_test

import (
	"strconv"
	"strings"
	"testing"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric/devhealthfacts"
)

// A team's project reach and every project rollup through the ownership join
// drop an ownership row whose project_id and project_key name different
// projects. An answer saved under v294 or earlier may hold the ownership that
// row made up and must not be reused.
func TestQueryVersionMovedPastTheOwnershipConflictDrop(t *testing.T) {
	t.Parallel()
	number, err := strconv.Atoi(strings.TrimPrefix(devhealthfacts.QueryVersion, "devhealthfacts.clickhouse.v"))
	if err != nil {
		t.Fatalf("QueryVersion = %q: %v", devhealthfacts.QueryVersion, err)
	}
	if number < 295 {
		t.Fatalf("QueryVersion = %q, want v295 or later -- an answer saved under it may hold an ownership a conflicting row made up", devhealthfacts.QueryVersion)
	}
}
