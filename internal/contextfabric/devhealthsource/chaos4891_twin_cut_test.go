package devhealthsource

import (
	"fmt"
	"testing"
	"time"

	contractsv1 "github.com/full-chaos/dev-health-acr/internal/contracts/v1"
)

// TestTwinWinnerIsChosenAmongTheRowsACutBatchConsumes pins CHAOS-4891 under
// the item bound cut: two same-scope rows derive one relationship id, and the
// page is cut between them. The cut batch consumes only the first twin's row,
// so it must publish that row's edge and report no duplicate.
func TestTwinWinnerIsChosenAmongTheRowsACutBatchConsumes(t *testing.T) {
	subject := func(n int) contractsv1.ContextFabricSubjectRef {
		for _, c := range boundCutIncidentCandidates(n, boundCutIncident{active: 1}) {
			if c.entity != nil {
				return c.entity.Subject
			}
		}
		t.Fatalf("incident %d has no entity candidate", n)
		return contractsv1.ContextFabricSubjectRef{}
	}
	const repoID = "5b1e7c20-3d8f-4a12-8c47-000000000001"
	edge := func(from int, at time.Time, key, evidence string) candidate {
		c := belongsToRepository(subject(from), "acme/edge", repoID, at, contractsv1.EvidenceRefID(contractsv1.ContextFabricEvidenceEntityIncident, evidence), key, nil, nil)
		c.cursorAt = at
		return c
	}
	filler := func(first int, at time.Time, key string) []candidate {
		out := make([]candidate, 0, 2500)
		for i := 0; i < 2500; i++ {
			out = append(out, edge(first+i, at, key, fmt.Sprintf("%s-%d", key, i)))
		}
		return out
	}
	page := []candidate{edge(0, boundCutStamp, "row-a", "row-a")}
	page = append(page, filler(1, boundCutStamp.Add(time.Second), "row-b")...)
	page = append(page, filler(2501, boundCutStamp.Add(2*time.Second), "row-c")...)
	page = append(page, edge(0, boundCutStamp.Add(3*time.Second), "row-d", "row-d"))
	twinID := page[0].relationship.RelationshipID

	duplicates := 0
	kept, items := judgePage(page, nil, nil, func(o quarantineObservation) {
		if o.Reason == quarantineDuplicateWithinBatch {
			duplicates++
		}
	})
	if len(kept) == len(page) {
		t.Fatalf("the page was not cut; the fixture no longer splits the twins")
	}
	if kept[len(kept)-1].sortKey == "row-d" {
		t.Fatalf("the cut batch consumes the second twin; the fixture no longer splits the twins")
	}
	var twins []candidate
	for _, c := range items {
		if c.relationship != nil && c.relationship.RelationshipID == twinID {
			twins = append(twins, c)
		}
	}
	if len(twins) != 1 {
		t.Fatalf("the cut batch consumes the first twin's row but publishes %d edges for its id, want 1", len(twins))
	}
	if !twins[0].relationship.ObservedAt.Equal(boundCutStamp) {
		t.Fatalf("the published twin is observed at %v, want the consumed row's %v", twins[0].relationship.ObservedAt, boundCutStamp)
	}
	if duplicates != 0 {
		t.Fatalf("the cut batch reports %d duplicate_within_batch for a twin whose other row it does not consume, want 0", duplicates)
	}
}
