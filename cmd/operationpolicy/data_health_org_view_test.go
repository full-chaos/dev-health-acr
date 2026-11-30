package main

import (
	"encoding/json"
	"os"
	"slices"
	"testing"

	"github.com/vektah/gqlparser/v2"
	"github.com/vektah/gqlparser/v2/ast"
)

// The org view of dataHealth names no team: the current document of each operation reading it declares
// no variable for the team argument and validates against the vendored SDL, where the team is optional.
// The team form stays as the legacy row of the same operation.

var dataHealthTeamOperations = []string{"connectorsDataHealth", "dataHealthIdentity", "mappingCoverageHealth"}

func dataHealthDocs(t *testing.T) (current, legacy map[string]*ast.QueryDocument) {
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
	current, legacy = map[string]*ast.QueryDocument{}, map[string]*ast.QueryDocument{}
	for _, row := range reg.Rows {
		if !slices.Contains(dataHealthTeamOperations, row.Operation) {
			continue
		}
		doc, errs := gqlparser.LoadQuery(schema, row.Document)
		if errs != nil {
			t.Fatalf("%s (legacy %v) does not validate against the SDL: %v", row.Operation, row.Legacy, errs)
		}
		if row.Legacy {
			legacy[row.Operation] = doc
		} else {
			current[row.Operation] = doc
		}
	}
	return current, legacy
}

func TestDataHealthOrgViewDocumentsNameNoTeam(t *testing.T) {
	current, legacy := dataHealthDocs(t)
	for _, op := range dataHealthTeamOperations {
		doc, ok := current[op]
		if !ok {
			t.Fatalf("%s has no current document", op)
		}
		if n := len(doc.Operations[0].VariableDefinitions); n != 0 {
			t.Errorf("%s: the org view document declares %d variables, want none", op, n)
		}
		field, _ := doc.Operations[0].SelectionSet[0].(*ast.Field)
		if field == nil || field.Name != "dataHealth" || len(field.Arguments) != 0 {
			t.Errorf("%s: the org view must select dataHealth with no team argument", op)
		}
		old, ok := legacy[op]
		if !ok {
			t.Errorf("%s: the team form is not kept as a legacy document", op)
			continue
		}
		if defs := old.Operations[0].VariableDefinitions; len(defs) != 1 || !defs[0].Type.NonNull {
			t.Errorf("%s: the legacy team form changed", op)
		}
	}
}
