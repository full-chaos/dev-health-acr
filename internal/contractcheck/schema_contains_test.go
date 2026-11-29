package contractcheck

import (
	"strings"
	"testing"
)

func containsRegistry(t *testing.T, body string) *schemaRegistry {
	t.Helper()
	registry := newSchemaRegistry()
	schema, ok := decodeJSONNumber(t, `{"$schema":"`+draft202012+`","$id":"urn:test:contains","type":"array",`+body+`}`).(map[string]any)
	if !ok {
		t.Fatal("schema is not an object")
	}
	if err := registry.add("contains.json", schema); err != nil {
		t.Fatalf("add: %v", err)
	}
	return registry
}

func TestSchemaContainsDefaultsToAtLeastOneMatch(t *testing.T) {
	registry := containsRegistry(t, `"contains":{"const":"a"}`)
	if err := registry.validate("contains.json", decodeJSONNumber(t, `["b","a"]`)); err != nil {
		t.Fatalf("one match must pass: %v", err)
	}
	if err := registry.validate("contains.json", decodeJSONNumber(t, `["b","c"]`)); err == nil {
		t.Fatal("no match must fail")
	}
	if err := registry.validate("contains.json", decodeJSONNumber(t, `[]`)); err == nil {
		t.Fatal("empty array must fail")
	}
}

func TestSchemaMinMaxContainsBoundMatchCount(t *testing.T) {
	registry := containsRegistry(t, `"contains":{"const":"a"},"minContains":2,"maxContains":3`)
	cases := map[string]bool{
		`["a"]`:             false,
		`["a","a"]`:         true,
		`["a","b","a","a"]`: true,
		`["a","a","a","a"]`: false,
		`["b","b"]`:         false,
	}
	for literal, wantOK := range cases {
		err := registry.validate("contains.json", decodeJSONNumber(t, literal))
		if (err == nil) != wantOK {
			t.Errorf("%s: err=%v wantOK=%v", literal, err, wantOK)
		}
	}
}

func TestSchemaMinContainsZeroAllowsNoMatch(t *testing.T) {
	registry := containsRegistry(t, `"contains":{"const":"a"},"minContains":0,"maxContains":1`)
	if err := registry.validate("contains.json", decodeJSONNumber(t, `["b"]`)); err != nil {
		t.Fatalf("minContains 0 must allow no match: %v", err)
	}
	if err := registry.validate("contains.json", decodeJSONNumber(t, `["a","a"]`)); err == nil {
		t.Fatal("maxContains 1 must reject two matches")
	}
}

func TestSchemaContainsIgnoresNonArrays(t *testing.T) {
	registry := newSchemaRegistry()
	schema := decodeJSONNumber(t, `{"$schema":"`+draft202012+`","$id":"urn:test:contains-any","contains":{"const":"a"}}`).(map[string]any)
	if err := registry.add("any.json", schema); err != nil {
		t.Fatal(err)
	}
	if err := registry.validate("any.json", decodeJSONNumber(t, `"x"`)); err != nil {
		t.Fatalf("contains must not apply to a string: %v", err)
	}
}

func TestSchemaContainsKeywordShapeIsChecked(t *testing.T) {
	bad := map[string]string{
		`"contains":true`:                               "contains",
		`"contains":{},"minContains":-1`:                "minContains",
		`"contains":{},"maxContains":"2"`:               "maxContains",
		`"contains":{"type":"nope"}`:                    "type",
		`"contains":{},"minContains":3,"maxContains":2`: "minContains",
	}
	for body, want := range bad {
		registry := newSchemaRegistry()
		schema := decodeJSONNumber(t, `{"$schema":"`+draft202012+`","$id":"urn:test:bad","type":"array",`+body+`}`).(map[string]any)
		err := registry.add("bad.json", schema)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err=%v want mention of %q", body, err, want)
		}
	}
}
