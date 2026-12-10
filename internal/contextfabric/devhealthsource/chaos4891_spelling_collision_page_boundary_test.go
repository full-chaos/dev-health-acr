package devhealthsource_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	contractsv1 "github.com/full-chaos/dev-health-acr/internal/contracts/v1"
)

// TestCollidingSpellingsStoreTheSameEdgeOnOnePageAndAcrossPages pins
// CHAOS-4891. "A BLOCKED_BY B" and "B BLOCKS A" in one repository converge on
// ONE relationship id but carry different evidence refs and observed_at. The
// graph write is MERGE ... SET r += $edgeAttrs with the full attribute set on
// every write, so across pages the LATER row's attributes are what is stored.
// Within one page the batch dedup must keep the same row, or stored provenance
// depends on where a page boundary falls.
//
// Across pages is modelled with the real page cap: 199 filler rows put the
// first spelling as the 200th row of page one and the second spelling as the
// first row of page two. The stored edge is the last write per id.
func TestCollidingSpellingsStoreTheSameEdgeOnOnePageAndAcrossPages(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 6, 30, 10, 47, 54, 0, time.UTC)
	created := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	const filler = 199

	orders := map[string][2][]any{
		"blocked_by then blocks": {
			dependencyRow("WI-A", "WI-B", "BLOCKED_BY", at.Add(filler*time.Second), created),
			dependencyRow("WI-B", "WI-A", "BLOCKS", at.Add((filler+1)*time.Second), created),
		},
		"blocks then blocked_by": {
			dependencyRow("WI-B", "WI-A", "BLOCKS", at.Add(filler*time.Second), created),
			dependencyRow("WI-A", "WI-B", "BLOCKED_BY", at.Add((filler+1)*time.Second), created),
		},
	}
	for name, pair := range orders {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			// One page: both spellings in one batch.
			onePage, available, err, _ := projectWithQuarantineLog(t, dependencyTablesOnly(t, at, [][]any{pair[0], pair[1]}), testCursor(t, at.Add(-time.Hour), ""))
			if err != nil || !available {
				t.Fatalf("one page: err=%v available=%v", err, available)
			}
			if len(onePage.Relationships) != 1 {
				t.Fatalf("one page: relationships = %d, want the 1 converged edge", len(onePage.Relationships))
			}
			single := onePage.Relationships[0]

			// Two pages: the same two rows, split by the page cap.
			rows := make([][]any, 0, filler+2)
			for i := 0; i < filler; i++ {
				rows = append(rows, dependencyRow(fmt.Sprintf("WI-F%03d", i), fmt.Sprintf("WI-G%03d", i), "RELATES_TO", at.Add(time.Duration(i)*time.Second), created))
			}
			rows = append(rows, pair[0], pair[1])
			tables := dependencyTablesOnly(t, at, rows)
			first, available, err, _ := projectWithQuarantineLog(t, tables, testCursor(t, at.Add(-time.Hour), ""))
			if err != nil || !available {
				t.Fatalf("page 1: err=%v available=%v", err, available)
			}
			second, available, err, _ := projectWithQuarantineLog(t, tables, first.NextCursor)
			if err != nil || !available {
				t.Fatalf("page 2: err=%v available=%v", err, available)
			}
			stored := map[string][]byte{}
			writes := 0
			for _, page := range [][]contractsv1.ContextFabricRelationshipProjection{first.Relationships, second.Relationships} {
				for _, rel := range page {
					if rel.RelationshipID != single.RelationshipID {
						continue
					}
					writes++
					encoded, err := json.Marshal(rel)
					if err != nil {
						t.Fatalf("encode: %v", err)
					}
					stored[rel.RelationshipID] = encoded
				}
			}
			if writes != 2 {
				t.Fatalf("the edge was written %d times across the two pages, want 2: the fixture no longer splits the spellings across a page boundary", writes)
			}
			want, err := json.Marshal(single)
			if err != nil {
				t.Fatalf("encode: %v", err)
			}
			if !bytes.Equal(stored[single.RelationshipID], want) {
				t.Fatalf("stored edge depends on the page boundary:\n one page:  %s\n two pages: %s", want, stored[single.RelationshipID])
			}
		})
	}
}

// TestCollidingSpellingsWithDifferentAuthorizationKeepTheFirstRow pins the
// spellings of one edge read from rows of two repositories. Since CHAOS-15232
// each row carries the repositories of both ends, so the converged edge names
// both, whichever row the batch keeps.
func TestCollidingSpellingsWithDifferentAuthorizationKeepTheFirstRow(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 6, 30, 10, 47, 54, 0, time.UTC)
	created := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	row := func(sourceID, targetID, relationshipType, repoID, slug, targetRepoID, targetSlug string, observed time.Time) []any {
		return []any{sourceID, targetID, relationshipType, repoID, slug, observed,
			created, uint8(0), zeroTime, uint8(1), created, uint8(0), zeroTime, targetRepoID, targetSlug, uint8(0), zeroTime, observed}
	}
	rows := [][]any{
		row("WI-A", "WI-B", "BLOCKED_BY", "repo-1", "example-org/repo-one", "repo-2", "example-org/repo-two", at),
		row("WI-B", "WI-A", "BLOCKS", "repo-2", "example-org/repo-two", "repo-1", "example-org/repo-one", at.Add(time.Second)),
	}
	batch, available, err, _ := projectWithQuarantineLog(t, dependencyTablesOnly(t, at, rows), testCursor(t, at.Add(-time.Hour), ""))
	if err != nil || !available {
		t.Fatalf("err=%v available=%v", err, available)
	}
	if len(batch.Relationships) != 1 {
		t.Fatalf("relationships = %d, want 1", len(batch.Relationships))
	}
	if got := batch.Relationships[0].Authorization.RepositorySlugs; !slices.Equal(got, []string{"example-org/repo-one", "example-org/repo-two"}) {
		t.Fatalf("authorization = %v, want both repositories (CHAOS-15232)", got)
	}
}
