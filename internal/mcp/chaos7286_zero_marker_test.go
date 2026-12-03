package mcp

import (
	"encoding/json"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
)

// CHAOS-7286: which integer fields forward a 0 as "not set" is a structured
// marker on the published schema, never a reading of description prose.

const zeroMarkerKeyword = "x-zero-means-default"

func requestSchemaDocs(t *testing.T) map[string]map[string]any {
	t.Helper()
	files, err := schemaFiles.ReadDir("schemas")
	if err != nil {
		t.Fatal(err)
	}
	docs := map[string]map[string]any{}
	for _, f := range files {
		if !strings.Contains(f.Name(), "_request.") {
			continue
		}
		raw, err := schemaFiles.ReadFile("schemas/" + f.Name())
		if err != nil {
			t.Fatal(err)
		}
		var doc map[string]any
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatal(err)
		}
		docs[f.Name()] = doc
	}
	if len(docs) < 8 {
		t.Fatalf("read %d request schemas", len(docs))
	}
	return docs
}

func zeroDefaultPaths(doc map[string]any) []string {
	var out []string
	for _, f := range collectIntegerFields(doc, doc, nil, map[string]bool{}) {
		if f.zeroDefault {
			out = append(out, strings.Join(f.path, "."))
		}
	}
	sort.Strings(out)
	return out
}

// rewriteDescriptions replaces every description string in the tree.
func rewriteDescriptions(v any, text string) {
	switch node := v.(type) {
	case map[string]any:
		for k, child := range node {
			if _, isString := child.(string); isString && k == "description" {
				node[k] = text
				continue
			}
			rewriteDescriptions(child, text)
		}
	case []any:
		for _, child := range node {
			rewriteDescriptions(child, text)
		}
	}
}

func TestZeroDefaultSetIgnoresDescriptionProse(t *testing.T) {
	for name, doc := range requestSchemaDocs(t) {
		before := zeroDefaultPaths(doc)
		edited := cloneJSON(doc).(map[string]any)
		rewriteDescriptions(edited, "edited description")
		after := zeroDefaultPaths(edited)
		if strings.Join(before, ",") != strings.Join(after, ",") {
			t.Errorf("%s: a description edit changed the zero-default set: %v -> %v", name, before, after)
		}
	}
}

func TestZeroDefaultSetFollowsTheMarker(t *testing.T) {
	doc := requestSchemaDocs(t)["mcp_run_operation_request.v1.schema.json"]
	if got := zeroDefaultPaths(doc); len(got) != 1 || got[0] != "max_bytes" {
		t.Fatalf("run_operation zero-default set = %v, want [max_bytes]", got)
	}
	edited := cloneJSON(doc).(map[string]any)
	field := edited["properties"].(map[string]any)["max_bytes"].(map[string]any)
	if field[zeroMarkerKeyword] != true {
		t.Fatalf("max_bytes carries no %s marker", zeroMarkerKeyword)
	}
	delete(field, zeroMarkerKeyword)
	if got := zeroDefaultPaths(edited); len(got) != 0 {
		t.Fatalf("without the marker the zero-default set = %v, want none", got)
	}
}

// The prose sentence and the marker say the same thing on every published
// integer field; the two named exceptions are the CHAOS-7286 decisions.
func TestEveryZeroMeansDefaultSentenceHasTheMarker(t *testing.T) {
	var walk func(name, at string, v any)
	walk = func(name, at string, v any) {
		node, ok := v.(map[string]any)
		if !ok {
			return
		}
		if node["type"] == "integer" {
			text, _ := node["description"].(string)
			prose := strings.Contains(text, "0 means not set") || strings.Contains(text, "0 or absent means the default")
			marked := node[zeroMarkerKeyword] == true
			exempt := name == "mcp_read_facts_request.v1.schema.json" && at == "properties.window.properties.days"
			if prose != marked && !exempt {
				t.Errorf("%s %s: prose says zero-default=%v, marker=%v", name, at, prose, marked)
			}
		}
		for k, child := range node {
			walk(name, at+"."+k, child)
		}
	}
	for name, doc := range requestSchemaDocs(t) {
		walk(name, "", doc)
	}
}

func TestReadFactsTrailingWindowWithZeroDaysIsRefusedClientSide(t *testing.T) {
	for _, window := range []string{`{"mode":"trailing","days":0}`, `{"mode":"trailing","days":0.0}`, `{"mode":"trailing"}`} {
		hosted := &readFactsHosted{respond: readFactsExample(t)}
		args := `{"kinds":["health"],"subjects":[{"kind":"team","canonical_id":"team-payments"}],"window":` + window + `}`
		result := callReadFacts(t, newReadFactsBootstrap(t, hosted, true), args)
		if !result.IsError {
			t.Errorf("window %s was not refused", window)
		}
		if hosted.calls != 0 {
			t.Errorf("window %s reached the hosted route", window)
		}
	}
	err := readFactsInput{
		Kinds:    []string{"health"},
		Subjects: []readFactsSubjectInput{{Kind: "team", CanonicalID: "t"}},
		Window:   &readFactsWindowInput{Mode: "trailing"},
	}.validate()
	if err == nil || !strings.Contains(err.Error(), "window.days") {
		t.Fatalf("validate() = %v, want a refusal naming window.days", err)
	}
}

func TestReadFactsWindowSchemaRefusesTrailingZeroDays(t *testing.T) {
	raw, err := schemaFiles.ReadFile(filepath.Join("schemas", "mcp_read_facts_request.v1.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	var schema jsonschema.Schema
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatal(err)
	}
	resolved, err := schema.Resolve(nil)
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		window string
		valid  bool
	}{
		{`{"mode":"trailing","days":0}`, false},
		{`{"mode":"trailing"}`, false},
		{`{"mode":"trailing","days":1}`, true},
		{`{"mode":"current","days":0}`, true},
		{`{"mode":"current"}`, true},
	}
	for _, tc := range cases {
		var value any
		doc := `{"kinds":["health"],"subjects":[{"kind":"team","canonical_id":"t"}],"window":` + tc.window + `}`
		if err := json.Unmarshal([]byte(doc), &value); err != nil {
			t.Fatal(err)
		}
		if got := resolved.Validate(value) == nil; got != tc.valid {
			t.Errorf("window %s: schema valid = %v, want %v", tc.window, got, tc.valid)
		}
	}
}
