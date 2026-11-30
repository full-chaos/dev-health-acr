package api

import (
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"sort"
	"strconv"
	"testing"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric/eventspec"
)

// TestTheWithheldBasisVocabularyIsTheGateBasisSet holds the bases the
// deployment model withheld line may carry equal to every serviceModelBasis
// constant, so a basis added to the gate reaches the declaration.
func TestTheWithheldBasisVocabularyIsTheGateBasisSet(t *testing.T) {
	t.Parallel()
	file, err := parser.ParseFile(token.NewFileSet(), "service_model_gate.go", nil, 0)
	if err != nil {
		t.Fatalf("parse service_model_gate.go: %v", err)
	}
	var got []string
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		for _, spec := range gen.Specs {
			value := spec.(*ast.ValueSpec)
			if ident, ok := value.Type.(*ast.Ident); !ok || ident.Name != "serviceModelBasis" {
				continue
			}
			for _, expr := range value.Values {
				literal, ok := expr.(*ast.BasicLit)
				if !ok {
					t.Fatalf("a serviceModelBasis constant is not a string literal: %#v", expr)
				}
				text, err := strconv.Unquote(literal.Value)
				if err != nil {
					t.Fatalf("unquote %s: %v", literal.Value, err)
				}
				got = append(got, text)
			}
		}
	}
	var want []string
	for _, basis := range eventspec.PlatformModelWithheldBasisVocabulary() {
		if basis != "" {
			want = append(want, basis)
		}
	}
	sort.Strings(got)
	sort.Strings(want)
	if len(got) == 0 || !slices.Equal(got, want) {
		t.Errorf("serviceModelBasis constants = %v, the declared withheld basis vocabulary is %v", got, want)
	}
}
