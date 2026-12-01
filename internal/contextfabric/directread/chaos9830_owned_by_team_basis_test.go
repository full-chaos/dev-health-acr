package directread

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// A work item's OWNED_BY_TEAM edge comes from its team attribution, not from
// ownership; a project's or a repository's is ownership. The served edge says
// which, from its from end kind, so no graph rebuild is needed.
func TestChaos9830ReadRelationshipsNamesTheOwnedByTeamBasis(t *testing.T) {
	now := time.Date(2026, 10, 13, 12, 0, 0, 0, time.UTC)
	graph := &fakeEdgeGraph{fakeGraph: graphOfOrgA()}
	graph.edges = append(graph.edges,
		edgeBetween("rel-repo", "OWNED_BY_TEAM", repoA, teamT, nil),
		edgeBetween("rel-project", "OWNED_BY_TEAM", projectQ, teamT, nil),
		edgeBetween("rel-work", "OWNED_BY_TEAM", workA, teamT, nil),
		edgeBetween("rel-other", "BELONGS_TO_REPOSITORY", workA, repoA, nil),
	)
	reader, _ := newRelReader(graph, &now)
	response, err := reader.Read(relCtx("basis"), unrestricted, RelationshipsRequest{
		Subject: RelationshipsSubject{Kind: "team", CanonicalID: teamT.CanonicalID}, Types: []string{"OWNED_BY_TEAM"}, Direction: "in",
	})
	if err != nil {
		t.Fatal(err)
	}
	other, err := reader.Read(relCtx("basis-other"), unrestricted, RelationshipsRequest{
		Subject: RelationshipsSubject{Kind: "work_item", CanonicalID: workA.CanonicalID}, Types: []string{"BELONGS_TO_REPOSITORY"},
	})
	if err != nil {
		t.Fatal(err)
	}
	response.Edges = append(response.Edges, other.Edges...)
	encoded, err := json.Marshal(response)
	if err != nil {
		t.Fatal(err)
	}
	var wire struct {
		Edges []map[string]interface{} `json:"edges"`
	}
	if err := json.Unmarshal(encoded, &wire); err != nil {
		t.Fatal(err)
	}
	want := map[string]interface{}{"rel-repo": "ownership", "rel-project": "ownership", "rel-work": "attribution", "rel-other": nil}
	seen := map[string]bool{}
	for _, edge := range wire.Edges {
		id, _ := edge["relationship_id"].(string)
		seen[id] = true
		if got := edge["basis"]; got != want[id] {
			t.Errorf("%s: basis = %v, want %v", id, got, want[id])
		}
	}
	for id := range want {
		if !seen[id] {
			t.Errorf("%s: edge not served", id)
		}
	}
}

func TestChaos9830ReadRelationshipsLeavesBasisOffAnUnknownOwnedByTeamEnd(t *testing.T) {
	now := time.Date(2026, 10, 13, 12, 0, 0, 0, time.UTC)
	graph := &fakeEdgeGraph{fakeGraph: graphOfOrgA()}
	graph.edges = append(graph.edges, edgeBetween("rel-team", "OWNED_BY_TEAM", teamU, teamT, nil))
	reader, _ := newRelReader(graph, &now)
	response, err := reader.Read(relCtx("basis-unknown"), unrestricted, RelationshipsRequest{
		Subject: RelationshipsSubject{Kind: "team", CanonicalID: teamT.CanonicalID}, Types: []string{"OWNED_BY_TEAM"}, Direction: "in",
	})
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(response)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), `"basis"`) {
		t.Errorf("an OWNED_BY_TEAM edge from a kind that neither owns nor is attributed was served a basis: %s", encoded)
	}
}

func TestChaos9830DataCatalogSaysTheWorkItemTeamEdgeIsAttribution(t *testing.T) {
	cat, err := DefaultCatalogue()
	if err != nil {
		t.Fatal(err)
	}
	sections, _ := ParseCatalogSections("relationships")
	policy, err := DefaultGraphQLPolicy()
	if err != nil {
		t.Fatal(err)
	}
	caller := CatalogCaller{
		PrincipalClass: ClassUnrestricted, Scopes: []string{"context:read", "evidence:read"},
		GateComposed: true, RelationshipsServable: true, GraphQL: policy,
	}
	encoded, err := json.Marshal(BuildDataCatalog(cat, caller, sections))
	if err != nil {
		t.Fatal(err)
	}
	var wire struct {
		Relationships struct {
			Types []map[string]interface{} `json:"types"`
		} `json:"relationships"`
	}
	if err := json.Unmarshal(encoded, &wire); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, rt := range wire.Relationships.Types {
		description, has := rt["description"].(string)
		if rt["type"] != "OWNED_BY_TEAM" {
			if has {
				t.Errorf("%v: unexpected description %q", rt["type"], description)
			}
			continue
		}
		found = true
		for _, phrase := range []string{"work item", "attribution (not ownership)", "project or a repository", "ownership", "basis"} {
			if !strings.Contains(description, phrase) {
				t.Errorf("OWNED_BY_TEAM description lacks %q: %q", phrase, description)
			}
		}
	}
	if !found {
		t.Fatal("OWNED_BY_TEAM not listed")
	}
}

func TestChaos9830ServedVocabularyRefusesAnOffSetBasis(t *testing.T) {
	build := func(basis string) RelationshipsResponse {
		return RelationshipsResponse{Effective: EffectiveRelationshipsRead{Axis: RelationshipsAxisCurrent}, Edges: []ServedEdge{{Basis: basis}}}
	}
	for _, basis := range append(OwnedByTeamBasisVocabulary(), "") {
		if err := validateServedRelationshipsVocabulary(build(basis)); err != nil {
			t.Errorf("basis %q refused: %v", basis, err)
		}
	}
	if err := validateServedRelationshipsVocabulary(build(strings.ToUpper(OwnedByTeamBasisOwnership))); err == nil {
		t.Error("an off-set basis was served")
	}
}
