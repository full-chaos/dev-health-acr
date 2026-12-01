package main

import (
	"encoding/json"
	"os"
	"slices"
	"testing"

	"github.com/vektah/gqlparser/v2"
	"github.com/vektah/gqlparser/v2/ast"
)

// The current aiReviewLoad document selects day under daily (the ops AIReviewLoad document that serves
// day on the daily rows). The text without day stays as the legacy row, and the operation stays not served.

func aiReviewLoadPaths(t *testing.T) (current, legacy []string) {
	t.Helper()
	raw, err := os.ReadFile("../../contracts/mcp/ops-catalogue/registry.v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var reg registryFile
	if err := json.Unmarshal(raw, &reg); err != nil {
		t.Fatal(err)
	}
	sdl, err := os.ReadFile("../../contracts/mcp/ops-catalogue/schema.graphql")
	if err != nil {
		t.Fatal(err)
	}
	schema, gqlErr := gqlparser.LoadSchema(&ast.Source{Name: "ops", Input: string(sdl)})
	if gqlErr != nil {
		t.Fatal(gqlErr)
	}
	for _, row := range reg.Rows {
		if row.Operation != "aiReviewLoad" {
			continue
		}
		doc, errs := gqlparser.LoadQuery(schema, row.Document)
		if errs != nil {
			t.Fatalf("aiReviewLoad (legacy %v) does not validate against the SDL: %v", row.Legacy, errs)
		}
		var paths []string
		var walk func(prefix string, set ast.SelectionSet)
		walk = func(prefix string, set ast.SelectionSet) {
			for _, sel := range set {
				if f, ok := sel.(*ast.Field); ok {
					paths = append(paths, prefix+f.Name)
					walk(prefix+f.Name+".", f.SelectionSet)
				}
			}
		}
		walk("", doc.Operations[0].SelectionSet)
		if row.Legacy {
			if legacy != nil {
				t.Fatal("aiReviewLoad has more than one legacy row")
			}
			legacy = paths
		} else {
			if current != nil {
				t.Fatal("aiReviewLoad has more than one current row")
			}
			current = paths
		}
	}
	return current, legacy
}

func TestAIReviewLoadDocumentSelectsDayUnderDaily(t *testing.T) {
	current, legacy := aiReviewLoadPaths(t)
	if !slices.Contains(current, "aiReviewLoad.daily.day") {
		t.Fatalf("the current aiReviewLoad document does not select day under daily")
	}
	if legacy == nil {
		t.Fatal("the aiReviewLoad text without day is not kept as a legacy row")
	}
	var added, removed []string
	for _, p := range current {
		if !slices.Contains(legacy, p) {
			added = append(added, p)
		}
	}
	for _, p := range legacy {
		if !slices.Contains(current, p) {
			removed = append(removed, p)
		}
	}
	if !slices.Equal(added, []string{"aiReviewLoad.daily.day"}) || len(removed) != 0 {
		t.Errorf("current vs legacy: added %v removed %v, want added [aiReviewLoad.daily.day] only", added, removed)
	}

	raw, err := os.ReadFile("../../contracts/mcp/operations.v1.json")
	if err != nil {
		t.Fatal(err)
	}
	type notServedRow struct {
		Name string `json:"name"`
		Code string `json:"code"`
	}
	var artifact struct {
		NotServed []notServedRow `json:"not_served"`
	}
	if err := json.Unmarshal(raw, &artifact); err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(artifact.NotServed, func(r notServedRow) bool { return r.Name == "aiReviewLoad" })
	if i < 0 || artifact.NotServed[i].Code != "unknown_operation" {
		t.Errorf("aiReviewLoad must stay not served (unknown_operation)")
	}
}
