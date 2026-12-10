package devhealthsource_test

import (
	"testing"
	"time"

	contractsv1 "github.com/full-chaos/dev-health-acr/internal/contracts/v1"
)

// TestTwinEdgeIsEmittedAtTheFirstTwinsSlot pins CHAOS-4891's emission order:
// the kept twin's edge is emitted where the FIRST twin's row sits, so a
// relationship read between the twins cannot be the first write to reach a
// shared endpoint.
func TestTwinEdgeIsEmittedAtTheFirstTwinsSlot(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 6, 30, 10, 47, 54, 0, time.UTC)
	created := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	row := func(sourceID, targetID, relationshipType, repoID, slug, targetRepoID, targetSlug string, observed time.Time) []any {
		return []any{sourceID, targetID, relationshipType, repoID, slug, observed,
			created, uint8(0), zeroTime, uint8(1), created, uint8(0), zeroTime, targetRepoID, targetSlug, uint8(0), zeroTime, observed}
	}
	rows := [][]any{
		row("WI-A", "WI-B", "BLOCKED_BY", "repo-1", "example-org/repo-one", "repo-1", "example-org/repo-one", at),
		row("WI-C", "WI-A", "BLOCKS", "repo-2", "example-org/repo-two", "repo-1", "example-org/repo-one", at.Add(time.Second)),
		row("WI-B", "WI-A", "BLOCKS", "repo-1", "example-org/repo-one", "repo-1", "example-org/repo-one", at.Add(2*time.Second)),
	}
	batch, available, err, _ := projectWithQuarantineLog(t, dependencyTablesOnly(t, at, rows), testCursor(t, at.Add(-time.Hour), ""))
	if err != nil || !available {
		t.Fatalf("err=%v available=%v", err, available)
	}
	twin, other := -1, -1
	for i, r := range batch.Relationships {
		if r.Type != contractsv1.ContextFabricRelationshipBlocks {
			continue
		}
		switch r.From.CanonicalID {
		case "work_item.v2:repo-1:WI-B":
			twin = i
		case "work_item.v2:repo-2:WI-C":
			other = i
		}
	}
	if twin < 0 || other < 0 || len(batch.Relationships) != 2 {
		t.Fatalf("want the twin edge and the other edge once each, got %+v", batch.Relationships)
	}
	if twin > other {
		t.Fatalf("the twin edge is emitted at index %d, after the edge read between the twins (%d): it must sit at the first twin's slot", twin, other)
	}
	if got := batch.Relationships[twin].ObservedAt; !got.Equal(at.Add(2 * time.Second)) {
		t.Fatalf("the twin edge carries observed_at %v, want the last twin's %v", got, at.Add(2*time.Second))
	}
}
