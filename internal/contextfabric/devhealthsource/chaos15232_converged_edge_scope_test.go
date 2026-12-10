package devhealthsource_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/graphrank"
	contractsv1 "github.com/full-chaos/dev-health-acr/internal/contracts/v1"
	"github.com/full-chaos/dev-health-acr/internal/storage"
)

// CHAOS-15232: scope of a converged edge. "WI-A (repo one) BLOCKED_BY WI-B
// (repo two)" and "WI-B (repo two) BLOCKS WI-A (repo one)" converge on ONE
// relationship id. The stored edge scope must not depend on row order or on
// where a page boundary falls, and the edge rule must admit the edge only to a
// caller granted both repositories.

const (
	convergedRepoOne = "example-org/repo-one"
	convergedRepoTwo = "example-org/repo-two"
)

// convergedDependencyRow is one work_item_dependencies fixture row with its own
// source repository and the target's repository id and slug.
func convergedDependencyRow(sourceID, targetID, relationshipType, repoID, slug, targetRepoID, targetSlug string, observed, created time.Time) []any {
	return []any{sourceID, targetID, relationshipType, repoID, slug, observed,
		created, uint8(0), zeroTime, uint8(1), created, uint8(0), zeroTime, targetRepoID, targetSlug, uint8(0), zeroTime, observed}
}

// convergedEdgeStoredScopes projects the two twin rows on one page and across
// a page boundary, in both orders, and returns the repository scope the graph
// holds for the converged edge in each case (the last write per id, as the
// graph write MERGE ... SET r += leaves it).
func convergedEdgeStoredScopes(t *testing.T) map[string][]string {
	t.Helper()
	at := time.Date(2026, 6, 30, 10, 47, 54, 0, time.UTC)
	created := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	const filler = 199
	blockedBy := func(observed time.Time) []any {
		return convergedDependencyRow("WI-A", "WI-B", "BLOCKED_BY", "repo-1", convergedRepoOne, "repo-2", convergedRepoTwo, observed, created)
	}
	blocks := func(observed time.Time) []any {
		return convergedDependencyRow("WI-B", "WI-A", "BLOCKS", "repo-2", convergedRepoTwo, "repo-1", convergedRepoOne, observed, created)
	}
	first, second := at.Add(filler*time.Second), at.Add((filler+1)*time.Second)
	orders := map[string][2][]any{
		"blocked_by then blocks": {blockedBy(first), blocks(second)},
		"blocks then blocked_by": {blocks(first), blockedBy(second)},
	}
	stored := map[string][]string{}
	var edgeID string
	for name, pair := range orders {
		onePage, available, err, _ := projectWithQuarantineLog(t, dependencyTablesOnly(t, at, [][]any{pair[0], pair[1]}), testCursor(t, at.Add(-time.Hour), ""))
		if err != nil || !available {
			t.Fatalf("%s, one page: err=%v available=%v", name, err, available)
		}
		if len(onePage.Relationships) != 1 {
			t.Fatalf("%s, one page: relationships = %d, want the 1 converged edge", name, len(onePage.Relationships))
		}
		if edgeID == "" {
			edgeID = onePage.Relationships[0].RelationshipID
		} else if onePage.Relationships[0].RelationshipID != edgeID {
			t.Fatalf("%s: the twins no longer converge on one relationship id", name)
		}
		stored[name+", one page"] = slices.Clone(onePage.Relationships[0].Authorization.RepositorySlugs)

		rows := make([][]any, 0, filler+2)
		for i := 0; i < filler; i++ {
			rows = append(rows, dependencyRow(fmt.Sprintf("WI-F%03d", i), fmt.Sprintf("WI-G%03d", i), "RELATES_TO", at.Add(time.Duration(i)*time.Second), created))
		}
		rows = append(rows, pair[0], pair[1])
		tables := dependencyTablesOnly(t, at, rows)
		pageOne, available, err, _ := projectWithQuarantineLog(t, tables, testCursor(t, at.Add(-time.Hour), ""))
		if err != nil || !available {
			t.Fatalf("%s, page 1: err=%v available=%v", name, err, available)
		}
		pageTwo, available, err, _ := projectWithQuarantineLog(t, tables, pageOne.NextCursor)
		if err != nil || !available {
			t.Fatalf("%s, page 2: err=%v available=%v", name, err, available)
		}
		writes := 0
		var last []string
		for _, page := range [][]contractsv1.ContextFabricRelationshipProjection{pageOne.Relationships, pageTwo.Relationships} {
			for _, rel := range page {
				if rel.RelationshipID != edgeID {
					continue
				}
				writes++
				last = slices.Clone(rel.Authorization.RepositorySlugs)
			}
		}
		if writes != 2 {
			t.Fatalf("%s: the edge was written %d times across two pages, want 2: the fixture no longer splits the twins across a page boundary", name, writes)
		}
		stored[name+", two pages"] = last
	}
	return stored
}

// TestConvergedEdgeScopeIsTheSameForEveryRowOrderAndPageBoundary pins that the
// stored scope of a converged cross-repository edge names both repositories,
// whatever the row order and page boundary.
func TestConvergedEdgeScopeIsTheSameForEveryRowOrderAndPageBoundary(t *testing.T) {
	t.Parallel()
	want := []string{convergedRepoOne, convergedRepoTwo}
	stored := convergedEdgeStoredScopes(t)
	for _, name := range slices.Sorted(maps.Keys(stored)) {
		got := slices.Sorted(slices.Values(stored[name]))
		if !slices.Equal(got, want) {
			t.Errorf("%s: stored edge scope = %v, want %v", name, got, want)
		}
	}
}

// TestConvergedEdgeIsAdmittedOnlyToACallerGrantedBothRepositories pins the
// edge rule over the stored scope: a caller granted one of the two
// repositories is not admitted; a caller granted both is.
func TestConvergedEdgeIsAdmittedOnlyToACallerGrantedBothRepositories(t *testing.T) {
	t.Parallel()
	relation := string(contractsv1.ContextFabricRelationshipBlocks)
	callers := []struct {
		name  string
		repos []string
		want  bool
	}{
		{"repo one only", []string{convergedRepoOne}, false},
		{"repo two only", []string{convergedRepoTwo}, false},
		{"both repositories", []string{convergedRepoOne, convergedRepoTwo}, true},
	}
	stored := convergedEdgeStoredScopes(t)
	for _, name := range slices.Sorted(maps.Keys(stored)) {
		attributes := map[string]interface{}{
			"authorization_repositories": graphrank.UniqueSorted(stored[name]),
			"authorization_projects":     "*",
			"authorization_teams":        "*",
		}
		for _, caller := range callers {
			principal := storage.Principal{OrgID: "org-1", RepositoryScopes: caller.repos}
			if got := graphrank.AuthorizedEdge(principal, contextfabric.RequestedScope{}, relation, attributes); got != caller.want {
				t.Errorf("%s, caller %s: admitted = %v, want %v (stored scope %v)", name, caller.name, got, caller.want, stored[name])
			}
		}
	}
}

// TestCrossRepositoryTwinsStoreTheSameEdgeOnOnePageAndAcrossPages pins that
// the two rows of a cross-repository converged edge carry one scope list in
// one order, so the batch's twin rule treats them as same-scope twins and the
// stored edge (every attribute, provenance included) is the same on one page
// and across a page boundary, in both row orders.
func TestCrossRepositoryTwinsStoreTheSameEdgeOnOnePageAndAcrossPages(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 6, 30, 10, 47, 54, 0, time.UTC)
	created := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	const filler = 199
	blockedBy := func(observed time.Time) []any {
		return convergedDependencyRow("WI-A", "WI-B", "BLOCKED_BY", "repo-1", convergedRepoOne, "repo-2", convergedRepoTwo, observed, created)
	}
	blocks := func(observed time.Time) []any {
		return convergedDependencyRow("WI-B", "WI-A", "BLOCKS", "repo-2", convergedRepoTwo, "repo-1", convergedRepoOne, observed, created)
	}
	first, second := at.Add(filler*time.Second), at.Add((filler+1)*time.Second)
	orders := map[string][2][]any{
		"blocked_by then blocks": {blockedBy(first), blocks(second)},
		"blocks then blocked_by": {blocks(first), blockedBy(second)},
	}
	for _, name := range slices.Sorted(maps.Keys(orders)) {
		pair := orders[name]
		onePage, available, err, _ := projectWithQuarantineLog(t, dependencyTablesOnly(t, at, [][]any{pair[0], pair[1]}), testCursor(t, at.Add(-time.Hour), ""))
		if err != nil || !available {
			t.Fatalf("%s, one page: err=%v available=%v", name, err, available)
		}
		if len(onePage.Relationships) != 1 {
			t.Fatalf("%s, one page: relationships = %d, want the 1 converged edge", name, len(onePage.Relationships))
		}
		single := onePage.Relationships[0]

		rows := make([][]any, 0, filler+2)
		for i := 0; i < filler; i++ {
			rows = append(rows, dependencyRow(fmt.Sprintf("WI-F%03d", i), fmt.Sprintf("WI-G%03d", i), "RELATES_TO", at.Add(time.Duration(i)*time.Second), created))
		}
		rows = append(rows, pair[0], pair[1])
		tables := dependencyTablesOnly(t, at, rows)
		pageOne, available, err, _ := projectWithQuarantineLog(t, tables, testCursor(t, at.Add(-time.Hour), ""))
		if err != nil || !available {
			t.Fatalf("%s, page 1: err=%v available=%v", name, err, available)
		}
		pageTwo, available, err, _ := projectWithQuarantineLog(t, tables, pageOne.NextCursor)
		if err != nil || !available {
			t.Fatalf("%s, page 2: err=%v available=%v", name, err, available)
		}
		var stored []byte
		writes := 0
		for _, page := range [][]contractsv1.ContextFabricRelationshipProjection{pageOne.Relationships, pageTwo.Relationships} {
			for _, rel := range page {
				if rel.RelationshipID != single.RelationshipID {
					continue
				}
				writes++
				if stored, err = json.Marshal(rel); err != nil {
					t.Fatalf("encode: %v", err)
				}
			}
		}
		if writes != 2 {
			t.Fatalf("%s: the edge was written %d times across two pages, want 2: the fixture no longer splits the twins across a page boundary", name, writes)
		}
		want, err := json.Marshal(single)
		if err != nil {
			t.Fatalf("encode: %v", err)
		}
		if !bytes.Equal(stored, want) {
			t.Errorf("%s: stored edge depends on the page boundary:\n one page:  %s\n two pages: %s", name, want, stored)
		}
	}
}
