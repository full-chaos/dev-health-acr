package devhealthfacts_test

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// readOnceRowsCeiling is the most rows either historical statement may read at
// the larger size. Measured on hosted CI (5,000 requested work items with
// 70-character ids, merged and unmerged parts): the statements as sent read
// 733,757 (drop) and 656,632 (touch) rows at most; the same statements with the
// candidate set referenced as a plain subquery read 4,413,844 and 2,956,686.
// 1.0M is above the sent form with room for the 10% margin of the slope guard
// (807k) and far below the plain form, so a reference that scans the
// organization again fails here by value.
const readOnceRowsCeiling = uint64(1_000_000)

// readOnceMemoryCeiling is the most peak memory either statement may use, taken
// from the highest of the warm reads. Measured on hosted CI: the highest read of
// the sent form was 45.47 MB (drop, larger size, merged parts) and the spread of
// one statement's warm reads up to 6.0 MB, so 45.47 + 6.0 = 51.5 MB, rounded up
// to 52 MiB. The plain form peaked at 42.8 MB: the ceiling is a cap on the sent
// form, not a claim that it uses less.
const readOnceMemoryCeiling = uint64(52 << 20)

// TestScopedHistoricalStatementsReadTheCandidatesOnceOnRealClickHouse guards
// the candidate set of the scoped historical statements being built once per
// statement, at the width and size production has: 5,000 requested work items
// with 70-character ids, two organization sizes, unmerged and merged parts.
// Each statement sent must (1) return the rows the plain-subquery form returns,
// with nonzero counts (historicalCountsAreNonzero), (2) read at most
// readOnceRowsCeiling rows and use at most readOnceMemoryCeiling bytes on its
// highest warm read, and (3) evaluate the scalar subquery once. At the larger size the plain form must break the rows
// ceiling on its lowest read, so the row can fail on this data.
func TestScopedHistoricalStatementsReadTheCandidatesOnceOnRealClickHouse(t *testing.T) {
	h := newReadOnceHarness(t, "9e4b6c13-8a27-4f50-b1d9-3c7a5e0f2b64")
	ctx, direct, fixture := h.ctx, h.direct, h.fixture
	since := time.Now().UTC().Add(-7 * 24 * time.Hour)
	// devhealthschema:not-a-production-replica: test seed over tables the shared DDL creates; it declares no column, type or engine.
	if err := direct.Exec(ctx, `INSERT INTO project_membership_transitions (org_id, source_id, repo_id, subject_kind, subject_id, provider, from_project_id, to_project_id, from_project_key, to_project_key, actor, occurred_at, last_synced, event_id, ingested_at) VALUES (?, NULL, ?, 'work_item', 'issue-Q', 'linear', '', 'Q', '', '', '', ?, ?, 'linear:issue-Q-add', ?)`, fixture.orgID, fixture.shared, since, since, since); err != nil {
		t.Fatalf("seed: %v", err)
	}
	h.seedRequestedWorkItems(t, since, 0, 5000)
	seedReadOnceHistoricalCounts(t, h, since)

	measure := func(t *testing.T, state string, larger bool) {
		t.Helper()
		statements := h.served(t)
		for _, statement := range readOnceStatements {
			captured := statements[statement.label]
			low, high := h.sample(t, statement.table, statement.fragment, captured.statement, captured.bindings)
			t.Logf("READONCE %s %s sent: memory lowest=%d highest=%d (ceiling %d), read_rows lowest=%d highest=%d (ceiling %d), scalar cache misses lowest=%d highest=%d (want 1)", state, statement.label, low.memory, high.memory, readOnceMemoryCeiling, low.readRows, high.readRows, readOnceRowsCeiling, low.scalarMiss, high.scalarMiss)
			if high.memory == 0 || high.readRows == 0 {
				t.Fatalf("%s %s: measurement did not happen (%+v)", state, statement.label, high)
			}
			if high.memory > readOnceMemoryCeiling {
				t.Errorf("%s %s peaked at %d bytes on its highest warm read, want at most %d", state, statement.label, high.memory, readOnceMemoryCeiling)
			}
			if high.readRows > readOnceRowsCeiling {
				t.Errorf("%s %s read %d rows on its highest warm read, want at most %d: the candidate set is scanned again", state, statement.label, high.readRows, readOnceRowsCeiling)
			}
			if low.scalarMiss != 1 || high.scalarMiss != 1 {
				t.Errorf("%s %s evaluated its scalar subquery %d to %d times, want once", state, statement.label, low.scalarMiss, high.scalarMiss)
			}
			// The same statement with the candidate set referenced as a plain
			// subquery returns the same rows, and the rows carry nonzero
			// counts, so the comparison can tell the forms apart.
			body := captured.statement
			if at := strings.LastIndex(body, "\nSETTINGS "); at >= 0 {
				body = body[:at]
			}
			plainStatement := capturedStatement{statement: strings.ReplaceAll(body, h.once, h.plain), bindings: captured.bindings}
			sentRows, plainRows := scopeRows(t, ctx, h.rawQuery, capturedStatement{statement: body, bindings: captured.bindings}), scopeRows(t, ctx, h.rawQuery, plainStatement)
			if len(sentRows) == 0 || !slices.Equal(sentRows, plainRows) {
				t.Errorf("%s %s: rows differ from the plain-subquery form (or none were returned): sent %q, plain %q", state, statement.label, sentRows, plainRows)
			}
			if err := historicalCountsAreNonzero(statement.label, sentRows); err != nil {
				t.Errorf("%s %s: the sent rows cannot tell the forms apart: %v", state, statement.label, err)
			}
			// The control: the plain form breaks the rows ceiling on its
			// lowest read at the larger size.
			if larger {
				plainLow, _ := h.sample(t, statement.table, statement.fragment, plainStatement.statement, plainStatement.bindings)
				t.Logf("READONCE %s %s plain form: read_rows lowest=%d (ceiling %d)", state, statement.label, plainLow.readRows, readOnceRowsCeiling)
				if plainLow.readRows <= readOnceRowsCeiling {
					t.Errorf("%s %s: the plain form read %d rows on its lowest read, not above %d: the row cannot fail on this data", state, statement.label, plainLow.readRows, readOnceRowsCeiling)
				}
			}
		}
	}

	fillScopeOrganization(t, ctx, direct, fixture, "small", 100_000)
	measure(t, "smaller size, unmerged parts", false)
	mergeScopeTables(t, ctx, direct)
	measure(t, "smaller size, merged parts", false)
	fillScopeOrganization(t, ctx, direct, fixture, "large", 200_000)
	measure(t, "larger size, unmerged parts", true)
	mergeScopeTables(t, ctx, direct)
	measure(t, "larger size, merged parts", true)
}

// seedReadOnceHistoricalCounts gives each scoped historical statement nonzero
// counts: issue-H joined P and left it before the window and links a pull
// request in a repository only its history reaches (a dropped repository),
// issue-D's only touch of P is a REMOVE (malformed), and issue-A joined P twice
// with no REMOVE between (a duplicate ADD).
func seedReadOnceHistoricalCounts(t *testing.T, h *readOnceHarness, since time.Time) {
	t.Helper()
	f := h.fixture
	historyRepo := repoUUID(f.orgID + "-history-only")
	left := since.Add(time.Hour)
	// devhealthschema:not-a-production-replica: test seed over tables the shared DDL creates; it declares no column, type or engine.
	for _, seed := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO repos (id, org_id, repo, provider, last_synced) VALUES (?,?,?,?,?)`, []any{historyRepo, f.orgID, "acme/history-only", "github", since}},
		{`INSERT INTO work_items (work_item_id, repo_id, org_id, provider, title, status, url, parent_id, project_id, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, []any{"issue-H", f.shared, f.orgID, "linear", "issue H", "open", "", "", "", left}},
		{`INSERT INTO git_pull_requests (repo_id, org_id, number, title, state, last_synced, created_at, merged_at, closed_at, head_branch, body) VALUES (?,?,?,?,?,?,?,NULL,NULL,?,?)`, []any{historyRepo, f.orgID, uint32(1), "pr", "open", since, since, "feature", ""}},
		{`INSERT INTO work_graph_issue_pr (repo_id, work_item_id, pr_number, confidence, provenance, evidence, last_synced, org_id) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, []any{historyRepo, "issue-H", uint32(1), float32(1), "native", "", since, f.orgID}},
		{`INSERT INTO project_membership_transitions (org_id, source_id, repo_id, subject_kind, subject_id, provider, from_project_id, to_project_id, from_project_key, to_project_key, actor, occurred_at, last_synced, event_id, ingested_at) VALUES
  (?, NULL, ?, 'work_item', 'issue-H', 'linear', '', 'P', '', '', '', ?, ?, 'linear:issue-H-add', ?),
  (?, NULL, ?, 'work_item', 'issue-H', 'linear', 'P', '', '', '', '', ?, ?, 'linear:issue-H-remove', ?),
  (?, NULL, ?, 'work_item', 'issue-D', 'linear', 'P', '', '', '', '', ?, ?, 'linear:issue-D-remove', ?),
  (?, NULL, ?, 'work_item', 'issue-A', 'linear', '', 'P', '', '', '', ?, ?, 'linear:issue-A-add', ?),
  (?, NULL, ?, 'work_item', 'issue-A', 'linear', '', 'P', '', '', '', ?, ?, 'linear:issue-A-add-again', ?)`, []any{
			f.orgID, f.shared, since, since, since,
			f.orgID, f.shared, left, left, left,
			f.orgID, f.shared, since, since, since,
			f.orgID, f.shared, since, since, since,
			f.orgID, f.shared, left, left, left,
		}},
	} {
		if err := h.direct.Exec(h.ctx, seed.sql, seed.args...); err != nil {
			t.Fatalf("seed: %v\n%s", err, seed.sql)
		}
	}
}
