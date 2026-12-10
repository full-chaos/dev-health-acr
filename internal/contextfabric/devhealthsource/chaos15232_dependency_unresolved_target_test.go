package devhealthsource_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/devhealthsource"
)

// TestUnresolvedDependencyTargetRepositoryKeepsTheSourceScopeAndIsCountedOncePerPage
// pins CHAOS-15232's unresolved-target rule: a resolved target work item whose
// repo_id has no repos row adds nothing to the edge scope, so the edge keeps
// the source row's scope, and the page reports those rows in ONE line with a
// count, naming no organization, row or repository. A repository-less target
// (the zero repo_id) is not unresolved and is not counted.
func TestUnresolvedDependencyTargetRepositoryKeepsTheSourceScopeAndIsCountedOncePerPage(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 6, 30, 10, 47, 54, 0, time.UTC)
	created := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	const zeroRepo = "00000000-0000-0000-0000-000000000000"
	rows := [][]any{
		convergedDependencyRow("WI-A1", "WI-T1", "BLOCKS", "repo-1", convergedRepoOne, "repo-9", "", at, created),
		convergedDependencyRow("WI-A2", "WI-T2", "BLOCKS", "repo-1", convergedRepoOne, "repo-9", "", at.Add(time.Second), created),
		convergedDependencyRow("WI-A3", "WI-T3", "RELATES_TO", "repo-1", convergedRepoOne, "repo-9", "", at.Add(2*time.Second), created),
		convergedDependencyRow("WI-A4", "WI-T4", "BLOCKS", "repo-1", convergedRepoOne, zeroRepo, "", at.Add(3*time.Second), created),
		convergedDependencyRow("WI-A5", "WI-T5", "BLOCKS", "repo-1", convergedRepoOne, "repo-2", convergedRepoTwo, at.Add(4*time.Second), created),
	}
	var logs bytes.Buffer
	source := quarantineSourceFor(t, dependencyTablesOnly(t, at, rows)).WithLogger(slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	batch, available, err := source.NextProjectionBatch(context.Background(), contextfabric.ProjectionCheckpoint{OrgID: "org-1", Source: devhealthsource.SourceName, Cursor: testCursor(t, at.Add(-time.Hour), "")})
	if err != nil || !available {
		t.Fatalf("err=%v available=%v", err, available)
	}
	if len(batch.Relationships) != len(rows) {
		t.Fatalf("relationships = %d, want %d: one edge per row", len(batch.Relationships), len(rows))
	}
	both := []string{convergedRepoOne, convergedRepoTwo}
	for _, rel := range batch.Relationships {
		got := rel.Authorization.RepositorySlugs
		want := []string{convergedRepoOne}
		if strings.Contains(rel.To.CanonicalID, "WI-T5") || strings.Contains(rel.From.CanonicalID, "WI-T5") {
			want = both
		}
		if !slices.Equal(got, want) {
			t.Errorf("edge %s -> %s: scope = %v, want %v", rel.From.CanonicalID, rel.To.CanonicalID, got, want)
		}
	}
	var lines []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		if !strings.Contains(line, "dependency_target_repository_unresolved") {
			continue
		}
		for _, private := range []string{"org-1", "WI-", "repo-9", "repo-1", convergedRepoOne} {
			if strings.Contains(line, private) {
				t.Errorf("the unresolved-target line names %q: %s", private, line)
			}
		}
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("decode %q: %v", line, err)
		}
		lines = append(lines, entry)
	}
	if len(lines) != 1 {
		t.Fatalf("unresolved-target lines = %d, want exactly 1 for the page: %s", len(lines), logs.String())
	}
	if rowsCounted, _ := lines[0]["rows"].(float64); rowsCounted != 3 {
		t.Fatalf("unresolved-target count = %v, want 3 (the repository-less target is not counted): %v", lines[0]["rows"], lines[0])
	}
}
