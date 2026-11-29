package contextpacket

import (
	"strings"
	"testing"
)

// A catalog statement the derivation cannot read must stop the build of the
// table, not drop out of it: a skipped statement would let the field name its
// citation writes fit a goal word.
func TestDeriveCitationFieldNamesFailsOnAStatementItCannotRead(t *testing.T) {
	t.Parallel()
	for name, statement := range map[string]string{
		"no wrapper":         "SELECT concat('x', id) evidence_ref_id, 1.0 confidence, concat('build_id=', id) citation, now() observed_at FROM builds",
		"no citation column": "SELECT * FROM (SELECT id evidence_ref_id, 1.0 confidence, concat('build_id=', id) label, now() observed_at FROM builds )",
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				recovered := recover()
				if recovered == nil {
					t.Fatal("deriveCitationFieldNames skipped the statement, want a panic that names it")
				}
				if message, _ := recovered.(string); !strings.Contains(message, "unreadable_source.v1") {
					t.Fatalf("panic = %v, want it to name the source", recovered)
				}
			}()
			deriveCitationFieldNames([]SourceQuery{{ID: "unreadable_source.v1", Statement: statement}})
		})
	}
}

// Every statement of the catalog has the wrapper and a citation expression,
// and the pin table accounts for every source: a new statement has to be
// listed with its field names, or listed as writing none.
func TestEveryCatalogStatementHasACitationExpressionAndAPinnedFieldNameDecision(t *testing.T) {
	t.Parallel()
	writesNoFieldName := map[string]bool{
		"repository_freshness.v1": true,
		"git_commits.v1":          true,
		"git_commit_files.v1":     true,
		"pull_requests.v1":        true,
	}
	for _, query := range SourceQueryCatalogV1 {
		if _, ok := citationExpression(query.Statement); !ok {
			t.Errorf("%s: no extractable citation expression after the standard wrapper", query.ID)
		}
		_, derived := citationFieldNames[query.ID]
		if derived == writesNoFieldName[query.ID] {
			t.Errorf("%s: derived field names = %v but listed as writing none = %v; update the pin tables", query.ID, derived, writesNoFieldName[query.ID])
		}
	}
	for id := range writesNoFieldName {
		if catalogSourceQuery(id) == nil {
			t.Errorf("%s is listed as writing no field name but is not in the catalog", id)
		}
	}
}
