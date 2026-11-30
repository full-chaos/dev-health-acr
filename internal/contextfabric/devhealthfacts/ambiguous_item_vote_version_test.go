package devhealthfacts_test

import (
	"strconv"
	"strings"
	"testing"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric/devhealthfacts"
)

// The owning-team evidence vote gives no vote for an id two teams hold under
// two repositories, so a project's work units without a repo link move. An
// answer saved under v295 or earlier may hold the old tie-break.
func TestQueryVersionMovedPastTheAmbiguousItemVote(t *testing.T) {
	t.Parallel()
	number, err := strconv.Atoi(strings.TrimPrefix(devhealthfacts.QueryVersion, "devhealthfacts.clickhouse.v"))
	if err != nil {
		t.Fatalf("QueryVersion = %q: %v", devhealthfacts.QueryVersion, err)
	}
	if number < 296 {
		t.Fatalf("QueryVersion = %q, want v296 or later -- an answer saved under it may hold an ambiguous id's tie-break vote", devhealthfacts.QueryVersion)
	}
}
