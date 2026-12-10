package devhealthsource_test

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/devhealthsource"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/graphrank"
	contractsv1 "github.com/full-chaos/dev-health-acr/internal/contracts/v1"
	"github.com/full-chaos/dev-health-acr/internal/storage"
)

// CHAOS-15232 review round 1: the scope of a converged dependency edge for
// pass-through types, mixed repository-absence ends, and the page counts.

const (
	r1OrphanRepo = "99999999-9999-9999-9999-999999999999"
	r1ZeroRepo   = "00000000-0000-0000-0000-000000000000"
)

// TestAConvergedDependencyEdgeOfAPassThroughTypeIsReadWithEveryRepository pins
// that a dependency row whose type passes through the alias table (part_of is
// a v1 type) and joins two repositories is read only with both: the edge rule
// knows a dependency edge by its relationship family, not only by its type.
func TestAConvergedDependencyEdgeOfAPassThroughTypeIsReadWithEveryRepository(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 6, 30, 10, 47, 54, 0, time.UTC)
	created := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	rows := [][]any{convergedDependencyRow("WI-A", "WI-B", "part_of", "repo-1", convergedRepoOne, "repo-2", convergedRepoTwo, at, created)}
	batch, available, err, _ := projectWithQuarantineLog(t, dependencyTablesOnly(t, at, rows), testCursor(t, at.Add(-time.Hour), ""))
	if err != nil || !available {
		t.Fatalf("err=%v available=%v", err, available)
	}
	if len(batch.Relationships) != 1 {
		t.Fatalf("relationships = %d, want 1", len(batch.Relationships))
	}
	rel := batch.Relationships[0]
	attributes := map[string]interface{}{
		"relationship_id":            rel.RelationshipID,
		"authorization_repositories": graphrank.UniqueSorted(rel.Authorization.RepositorySlugs),
		"authorization_projects":     "*",
		"authorization_teams":        "*",
	}
	for _, caller := range []struct {
		repos []string
		want  bool
	}{
		{[]string{convergedRepoOne}, false},
		{[]string{convergedRepoTwo}, false},
		{[]string{convergedRepoOne, convergedRepoTwo}, true},
	} {
		principal := storage.Principal{OrgID: "org-1", RepositoryScopes: caller.repos}
		if got := graphrank.AuthorizedEdge(principal, contextfabric.RequestedScope{}, string(rel.Type), attributes); got != caller.want {
			t.Errorf("%s edge, caller %v: admitted = %v, want %v (scope %v)", rel.Type, caller.repos, got, caller.want, rel.Authorization.RepositorySlugs)
		}
	}
}

// twinStoredScopes projects two twin rows on one page and across a page
// boundary, in both orders, and returns the scope the graph keeps for their
// edge in each case (the last write per id).
func twinStoredScopes(t *testing.T, forward, inverse func(time.Time) []any) map[string][]string {
	t.Helper()
	at := time.Date(2026, 6, 30, 10, 47, 54, 0, time.UTC)
	created := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	const filler = 199
	first, second := at.Add(filler*time.Second), at.Add((filler+1)*time.Second)
	orders := map[string][2][]any{
		"forward then inverse": {forward(first), inverse(second)},
		"inverse then forward": {inverse(first), forward(second)},
	}
	stored := map[string][]string{}
	for _, name := range slices.Sorted(maps.Keys(orders)) {
		pair := orders[name]
		onePage, available, err, _ := projectWithQuarantineLog(t, dependencyTablesOnly(t, at, [][]any{pair[0], pair[1]}), testCursor(t, at.Add(-time.Hour), ""))
		if err != nil || !available {
			t.Fatalf("%s, one page: err=%v available=%v", name, err, available)
		}
		if len(onePage.Relationships) != 1 {
			t.Fatalf("%s, one page: relationships = %d, want the 1 converged edge", name, len(onePage.Relationships))
		}
		id := onePage.Relationships[0].RelationshipID
		stored[name+", one page"] = onePage.Relationships[0].Authorization.RepositorySlugs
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
		for _, page := range [][]contractsv1.ContextFabricRelationshipProjection{pageOne.Relationships, pageTwo.Relationships} {
			for _, rel := range page {
				if rel.RelationshipID == id {
					writes++
					stored[name+", two pages"] = rel.Authorization.RepositorySlugs
				}
			}
		}
		if writes != 2 {
			t.Fatalf("%s: the edge was written %d times across two pages, want 2", name, writes)
		}
	}
	return stored
}

// TestTwinsWithAnOrphanedAndARepositoryLessEndStoreOneScope pins that the two
// rows of an edge between a work item whose repo_id has no repos row and a
// work item with no repository store one scope, whatever the row order and
// page boundary.
func TestTwinsWithAnOrphanedAndARepositoryLessEndStoreOneScope(t *testing.T) {
	t.Parallel()
	created := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	forward := func(observed time.Time) []any {
		return convergedDependencyRow("WI-A", "WI-B", "BLOCKED_BY", r1OrphanRepo, "", r1ZeroRepo, "", observed, created)
	}
	inverse := func(observed time.Time) []any {
		return convergedDependencyRow("WI-B", "WI-A", "BLOCKS", r1ZeroRepo, "", r1OrphanRepo, "", observed, created)
	}
	stored := twinStoredScopes(t, forward, inverse)
	var want []string
	for _, name := range slices.Sorted(maps.Keys(stored)) {
		if want == nil {
			want = stored[name]
			continue
		}
		if !slices.Equal(stored[name], want) {
			t.Errorf("stored scope depends on row order or page boundary: %v", stored)
			break
		}
	}
}

// r1LogLines returns the JSON log lines of one buffer that contain marker.
func r1LogLines(logs *bytes.Buffer, marker string) []string {
	var lines []string
	for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		if strings.Contains(line, marker) {
			lines = append(lines, line)
		}
	}
	return lines
}

// TestTheUnresolvedTargetCountCoversOnlyTheRowsAPageConsumes pins that a row
// read past the page cut is not counted on that page: the only resolved
// target whose repository did not resolve sits on row 201, so page one
// reports nothing and page two reports one row.
func TestTheUnresolvedTargetCountCoversOnlyTheRowsAPageConsumes(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 6, 30, 10, 47, 54, 0, time.UTC)
	created := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	const filler = 200
	rows := make([][]any, 0, filler+1)
	for i := 0; i < filler; i++ {
		rows = append(rows, dependencyRow(fmt.Sprintf("WI-F%03d", i), fmt.Sprintf("WI-G%03d", i), "RELATES_TO", at.Add(time.Duration(i)*time.Second), created))
	}
	rows = append(rows, convergedDependencyRow("WI-U", "WI-V", "BLOCKS", "repo-1", convergedRepoOne, "repo-9", "", at.Add(filler*time.Second), created))
	tables := dependencyTablesOnly(t, at, rows)
	const marker = "dependency_target_repository_unresolved"

	var pageOneLogs bytes.Buffer
	source := quarantineSourceFor(t, tables).WithLogger(slog.New(slog.NewJSONHandler(&pageOneLogs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	pageOne, available, err := source.NextProjectionBatch(context.Background(), contextfabric.ProjectionCheckpoint{OrgID: "org-1", Source: devhealthsource.SourceName, Cursor: testCursor(t, at.Add(-time.Hour), "")})
	if err != nil || !available {
		t.Fatalf("page 1: err=%v available=%v", err, available)
	}
	if lines := r1LogLines(&pageOneLogs, marker); len(lines) != 0 {
		t.Errorf("page 1 counts a row it does not consume: %v", lines)
	}

	var pageTwoLogs bytes.Buffer
	source = source.WithLogger(slog.New(slog.NewJSONHandler(&pageTwoLogs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	pageTwo, available, err := source.NextProjectionBatch(context.Background(), contextfabric.ProjectionCheckpoint{OrgID: "org-1", Source: devhealthsource.SourceName, Cursor: pageOne.NextCursor})
	if err != nil || !available {
		t.Fatalf("page 2: err=%v available=%v", err, available)
	}
	found := false
	for _, rel := range pageTwo.Relationships {
		if strings.Contains(rel.From.CanonicalID, "WI-U") {
			found = true
		}
	}
	if !found {
		t.Fatal("page 2 does not carry row 201: the fixture no longer puts it past the page cut")
	}
	lines := r1LogLines(&pageTwoLogs, marker)
	if len(lines) != 1 || !strings.Contains(lines[0], `"rows":1`) {
		t.Errorf("page 2 unresolved-target lines = %v, want one line with rows 1", lines)
	}
}

// TestADependencyOnlyOrphanedSourceIsCounted pins the orphan census for a page
// whose only trace of an orphaned work item (a repo_id with no repos row) is
// a dependency row it is the source of, while the edge carries the target's
// repository.
func TestADependencyOnlyOrphanedSourceIsCounted(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 6, 30, 10, 47, 54, 0, time.UTC)
	created := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	rows := [][]any{convergedDependencyRow("WI-O", "WI-B", "BLOCKS", r1OrphanRepo, "", "repo-2", convergedRepoTwo, at, created)}
	var logs bytes.Buffer
	source := quarantineSourceFor(t, dependencyTablesOnly(t, at, rows)).WithLogger(slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	if _, available, err := source.NextProjectionBatch(context.Background(), contextfabric.ProjectionCheckpoint{OrgID: "org-1", Source: devhealthsource.SourceName, Cursor: testCursor(t, at.Add(-time.Hour), "")}); err != nil || !available {
		t.Fatalf("err=%v available=%v", err, available)
	}
	if !strings.Contains(logs.String(), `"orphaned_work_items":1`) {
		t.Errorf("the page does not report its orphaned work item: %s", logs.String())
	}
}
