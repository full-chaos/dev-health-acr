package devhealthfacts_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// A repo_id IN ids filter on a repository-keyed table compares the typed
// column, so ClickHouse can use the (org_id, repo_id, ...) key. A
// toString(repo_id) IN ids wrap reads the whole organization. Each statement
// that keeps the wrap is named here with the reason it cannot use the key.
var wrappedRepoIDFilterReasons = map[string]string{
	"investment_empty_cause.go":     "repo_id is an argMax() output of a GROUP BY work_unit_id subquery, not a key column",
	"investment_requested_split.go": "repo_id is a derived column of the unit rows, not a key column",
}

var wrappedRepoIDFilter = regexp.MustCompile(`toString\((?:[a-z]+\.)?repo_id\)\s+IN\s+\{`)

func TestRepositoryKeyedFiltersCompareTheTypedRepoIDColumn(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	scanned, allowed := 0, map[string]bool{}
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		body, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		scanned++
		if !wrappedRepoIDFilter.Match(body) {
			continue
		}
		if _, ok := wrappedRepoIDFilterReasons[file]; ok {
			allowed[file] = true
			continue
		}
		t.Errorf("%s filters toString(repo_id) IN ids: use repoIDInSQL so the repo_id key is used", file)
	}
	if scanned < 50 {
		t.Fatalf("scanned %d source files: the census does not see the package", scanned)
	}
	for file := range wrappedRepoIDFilterReasons {
		if !allowed[file] {
			t.Errorf("%s is named as keeping the wrap but no longer has it: remove its row", file)
		}
	}
}
