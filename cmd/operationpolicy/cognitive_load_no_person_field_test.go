package main

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric/directread"
	"github.com/vektah/gqlparser/v2/ast"
	"github.com/vektah/gqlparser/v2/parser"
)

// acr serves cognitiveLoad and serves no per-person data, so the pinned document selects no
// person-named field. The ops document that adds developerState is not pinned.

func personNamedSelections(set ast.SelectionSet) []string {
	var hits []string
	for _, sel := range set {
		if f, ok := sel.(*ast.Field); ok {
			if directread.IsPersonNamed(f.Name) {
				hits = append(hits, f.Name)
			}
			hits = append(hits, personNamedSelections(f.SelectionSet)...)
		}
	}
	return hits
}

func cognitiveLoadPersonHits(t *testing.T, text string) []string {
	t.Helper()
	doc, err := parser.ParseQuery(&ast.Source{Name: "cognitiveLoad", Input: text})
	if err != nil {
		t.Fatal(err)
	}
	return personNamedSelections(doc.Operations[0].SelectionSet)
}

func TestCognitiveLoadPinnedDocumentSelectsNoPersonField(t *testing.T) {
	raw, err := os.ReadFile("../../contracts/mcp/ops-catalogue/registry.v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var reg registryFile
	if err := json.Unmarshal(raw, &reg); err != nil {
		t.Fatal(err)
	}
	var current int
	for _, row := range reg.Rows {
		if row.Operation != "cognitiveLoad" || row.Legacy {
			continue
		}
		current++
		if hits := cognitiveLoadPersonHits(t, row.Document); len(hits) != 0 {
			t.Errorf("the current cognitiveLoad document selects person-named fields %v", hits)
		}
	}
	if current != 1 {
		t.Fatalf("want exactly one current cognitiveLoad row, got %d", current)
	}

	ops, err := os.ReadFile("../../contracts/mcp/operations.v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var cat struct {
		Operations []struct {
			Name         string `json:"name"`
			DocumentText string `json:"document_text"`
		} `json:"operations"`
	}
	if err := json.Unmarshal(ops, &cat); err != nil {
		t.Fatal(err)
	}
	var served int
	for _, op := range cat.Operations {
		if op.Name != "cognitiveLoad" {
			continue
		}
		served++
		if hits := cognitiveLoadPersonHits(t, op.DocumentText); len(hits) != 0 {
			t.Errorf("the served cognitiveLoad document selects person-named fields %v", hits)
		}
	}
	if served != 1 {
		t.Fatalf("want exactly one served cognitiveLoad operation, got %d", served)
	}
}

func TestCognitiveLoadPersonGuardFindsPlantedDeveloperState(t *testing.T) {
	planted := "query CognitiveLoad($input: CognitiveLoadInput!) {\n  cognitiveLoad(input: $input) {\n    signals {\n      day\n      developerState\n    }\n  }\n}"
	if hits := cognitiveLoadPersonHits(t, planted); len(hits) != 1 || hits[0] != "developerState" {
		t.Fatalf("the guard missed a planted developerState: %v", hits)
	}
}
