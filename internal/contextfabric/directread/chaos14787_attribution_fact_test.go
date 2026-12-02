package directread

import (
	"testing"
	"time"
)

// A work item's OWNED_BY_TEAM edge is attribution, so its fact says so; a
// project's or a repository's stays ownership.
func TestChaos14787AttributionEdgeFactSaysAttributedToTeam(t *testing.T) {
	now := time.Date(2026, 10, 13, 12, 0, 0, 0, time.UTC)
	graph := &fakeEdgeGraph{fakeGraph: graphOfOrgA()}
	fact := func(from string) map[string]interface{} {
		return map[string]interface{}{"fact": from + " owned by team Platform"}
	}
	graph.edges = append(graph.edges,
		edgeBetween("rel-repo", "OWNED_BY_TEAM", repoA, teamT, fact("acme/a")),
		edgeBetween("rel-project", "OWNED_BY_TEAM", projectQ, teamT, fact("Ledger")),
		edgeBetween("rel-work", "OWNED_BY_TEAM", workA, teamT, fact("Fix login")),
	)
	reader, _ := newRelReader(graph, &now)
	response, err := reader.Read(relCtx("fact-14787"), unrestricted, RelationshipsRequest{
		Subject: RelationshipsSubject{Kind: "team", CanonicalID: teamT.CanonicalID}, Types: []string{"OWNED_BY_TEAM"}, Direction: "in",
	})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"rel-repo":    "acme/a owned by team Platform",
		"rel-project": "Ledger owned by team Platform",
		"rel-work":    "Fix login attributed to team Platform",
	}
	seen := 0
	for _, edge := range response.Edges {
		seen++
		if got := edge.Fact; got != want[edge.RelationshipID] {
			t.Errorf("%s: fact = %q, want %q", edge.RelationshipID, got, want[edge.RelationshipID])
		}
	}
	if seen != len(want) {
		t.Errorf("served %d edges, want %d", seen, len(want))
	}
}
