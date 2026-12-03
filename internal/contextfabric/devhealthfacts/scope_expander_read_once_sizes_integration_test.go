package devhealthfacts_test

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	clickhousedriver "github.com/ClickHouse/clickhouse-go/v2/lib/driver"

	"github.com/full-chaos/dev-health-acr/internal/config"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/devhealthfacts"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/devhealthschema"
	"github.com/full-chaos/dev-health-acr/internal/contextpacket"
	"github.com/full-chaos/dev-health-acr/internal/testsupport/statementthreads"
	runtimeclickhouse "github.com/full-chaos/dev-health-go/clickhouse"
)

type readOnceStats struct{ memory, readRows, readBytes, scalarMiss, durationMs uint64 }

// readOnceStatements names the two scoped historical statements by a fragment
// only each carries and a table each reads (query_log's tables).
var readOnceStatements = []struct{ label, table, fragment string }{
	{"touch", "project_membership_transitions", "AS malformed_touches"},
	{"drop", "work_graph_issue_pr", "AS ever_matched"},
}

// readOnceHarness sends the scoped historical statements of one dataset on a
// dedicated server and reads their costs from query_log.
type readOnceHarness struct {
	ctx         context.Context
	rawQuery    contextpacket.ClickHouseQueryClient
	query       contextpacket.ClickHouseQueryClient
	direct      clickhousedriver.Conn
	recorder    *recordingQueryClient
	expander    *devhealthfacts.ScopeExpander
	fixture     everyRootFixture
	plain, once string
}

func newReadOnceHarness(t *testing.T, orgID string) *readOnceHarness {
	t.Helper()
	ctx := context.Background()
	rawQuery, direct := newDedicatedClickHouseIntegrationClientWithOptions(t, ctx, func(options *runtimeclickhouse.Options) {
		maxBytesToRead := config.DefaultClickHouseMaxBytesToRead
		options.MaxBytesToRead = &maxBytesToRead
	})
	query := statementthreads.API(rawQuery)
	for _, statement := range devhealthschema.DDL() {
		if err := direct.Exec(ctx, statement); err != nil {
			t.Fatalf("schema: %v\n%s", err, statement)
		}
	}
	recorder := &recordingQueryClient{inner: query}
	plain, once := devhealthfacts.HistoricalCandidateSetsForTest()
	return &readOnceHarness{
		ctx: ctx, rawQuery: rawQuery, query: query, direct: direct, recorder: recorder,
		expander: devhealthfacts.NewScopeExpander(recorder), fixture: seedEveryRootFixture(t, ctx, direct, orgID),
		plain: plain, once: once,
	}
}

// seedRequestedWorkItems adds count work items of project P with 70-character
// ids, numbered from from: each with a link to a pull request in "shared" and
// a membership transition into P. since is bound at the columns' own
// millisecond precision: a time.Time through the driver's positional `?` is
// rendered in whole seconds.
func (h *readOnceHarness) seedRequestedWorkItems(t *testing.T, since time.Time, from, count uint64) {
	t.Helper()
	sinceMilli := since.UnixMilli()
	for _, seed := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO work_items (work_item_id, repo_id, org_id, provider, title, status, url, parent_id, project_id, updated_at)
SELECT concat('req-', repeat('x', 64), '-', toString(number)), ?, ?, 'linear', 'requested', 'open', '', '', 'P', fromUnixTimestamp64Milli(?, 'UTC') FROM numbers(?, ?)`, []any{h.fixture.shared, h.fixture.orgID, sinceMilli, from, count}},
		{`INSERT INTO work_graph_issue_pr (repo_id, work_item_id, pr_number, confidence, provenance, evidence, last_synced, org_id)
SELECT ?, concat('req-', repeat('x', 64), '-', toString(number)), toUInt32(number % 1000 + 10), 1, 'native', '', fromUnixTimestamp64Milli(?, 'UTC'), ? FROM numbers(?, ?)`, []any{h.fixture.shared, sinceMilli, h.fixture.orgID, from, count}},
		{`INSERT INTO project_membership_transitions (org_id, source_id, repo_id, subject_kind, subject_id, provider, from_project_id, to_project_id, from_project_key, to_project_key, actor, occurred_at, last_synced, event_id, ingested_at)
SELECT ?, NULL, ?, 'work_item', concat('req-', repeat('x', 64), '-', toString(number)), 'linear', '', 'P', '', '', '', fromUnixTimestamp64Milli(?, 'UTC'), fromUnixTimestamp64Milli(?, 'UTC'), concat('req-event-', toString(number)), fromUnixTimestamp64Milli(?, 'UTC') FROM numbers(?, ?)`, []any{h.fixture.orgID, h.fixture.shared, sinceMilli, sinceMilli, sinceMilli, from, count}},
	} {
		if err := h.direct.Exec(h.ctx, seed.sql, seed.args...); err != nil {
			t.Fatalf("seed: %v\n%s", err, seed.sql)
		}
	}
}

func (h *readOnceHarness) statsOf(t *testing.T, table, fragment string, mark int64) readOnceStats {
	t.Helper()
	if err := h.direct.Exec(h.ctx, `SYSTEM FLUSH LOGS`); err != nil {
		t.Fatalf("flush logs (query_log unavailable, measurement did not happen): %v", err)
	}
	var s readOnceStats
	var threadless uint64
	if err := h.direct.QueryRow(h.ctx, `SELECT max(memory_usage), max(read_rows), max(read_bytes), max(ProfileEvents['ScalarSubqueriesCacheMiss']), max(query_duration_ms), `+statementthreads.UnboundThreadsCount+` FROM system.query_log
WHERE `+queryLogSinceMark+` AND type IN ('QueryFinish', 'ExceptionBeforeStart', 'ExceptionWhileProcessing') AND query_kind = 'Select'
  AND has(tables, concat(currentDatabase(), '.', ?)) AND position(query, ?) > 0`, mark, table, fragment).Scan(&s.memory, &s.readRows, &s.readBytes, &s.scalarMiss, &s.durationMs, &threadless); err != nil {
		t.Fatalf("read query_log: %v", err)
	}
	statementthreads.RequireThreadBound(t, h.ctx, h.direct, fragment, threadless)
	return s
}

// sample sends a statement once unmeasured and three warm times, and returns
// the lowest and highest read of each measure.
func (h *readOnceHarness) sample(t *testing.T, table, fragment, statement string, bindings []contextpacket.ClickHouseBinding) (low, high readOnceStats) {
	t.Helper()
	send := func() readOnceStats {
		mark := serverNowMicros(t, h.ctx, h.direct)
		rows, err := h.query.Query(h.ctx, statement, bindings)
		if err != nil {
			t.Fatalf("send %q: %v: %s", fragment, err, readFailureCause(err))
		}
		for rows.Next() {
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("read %q: %v", fragment, err)
		}
		_ = rows.Close()
		return h.statsOf(t, table, fragment, mark)
	}
	send()
	reads := []readOnceStats{send(), send(), send()}
	low, high = reads[0], reads[0]
	for _, s := range reads[1:] {
		low = readOnceStats{min(low.memory, s.memory), min(low.readRows, s.readRows), min(low.readBytes, s.readBytes), min(low.scalarMiss, s.scalarMiss), min(low.durationMs, s.durationMs)}
		high = readOnceStats{max(high.memory, s.memory), max(high.readRows, s.readRows), max(high.readBytes, s.readBytes), max(high.scalarMiss, s.scalarMiss), max(high.durationMs, s.durationMs)}
	}
	return low, high
}

// served runs the as-of project repositories expansion and returns the two
// historical statements it sent, each carrying the candidate set only in its
// read-once form.
func (h *readOnceHarness) served(t *testing.T) map[string]capturedStatement {
	t.Helper()
	h.recorder.reset()
	for _, tc := range h.fixture.cases() {
		if tc.name != "project repositories as of" {
			continue
		}
		if _, err := h.expander.ExpandFactScope(h.ctx, tc.request); err != nil {
			t.Fatalf("ExpandFactScope: %v: %s", err, readFailureCause(err))
		}
	}
	out := map[string]capturedStatement{}
	for _, statement := range readOnceStatements {
		captured, ok := h.recorder.find(statement.fragment)
		if !ok {
			t.Fatalf("the %s statement was not sent", statement.label)
		}
		if !strings.Contains(captured.statement, h.once) || strings.Contains(strings.ReplaceAll(captured.statement, h.once, ""), h.plain) {
			t.Fatalf("the %s statement does not carry the candidate set only in its read-once form", statement.label)
		}
		out[statement.label] = captured
	}
	return out
}

// historicalCountsAreNonzero fails unless the one row of a scoped historical
// statement carries nonzero counts: for drop, repositories the history
// reaches outside the window (ever_matched - window_matched); for touch,
// malformed and duplicate-add touches. An equality oracle over all-zero rows
// cannot tell two forms of the statement apart.
func historicalCountsAreNonzero(label string, rows []string) error {
	if len(rows) != 1 {
		return fmt.Errorf("%d rows %q, want one", len(rows), rows)
	}
	fields := strings.Split(rows[0], "\t")
	if len(fields) != 2 {
		return fmt.Errorf("row %q has %d columns, want two", rows[0], len(fields))
	}
	var values [2]uint64
	for i, field := range fields {
		value, err := strconv.ParseUint(field, 10, 64)
		if err != nil {
			return fmt.Errorf("row %q: %w", rows[0], err)
		}
		values[i] = value
	}
	switch label {
	case "drop":
		if values[0] <= values[1] {
			return fmt.Errorf("ever_matched %d, window_matched %d: no repository is dropped by the window", values[0], values[1])
		}
	case "touch":
		if values[0] == 0 || values[1] == 0 {
			return fmt.Errorf("malformed_touches %d, duplicate_add_touches %d: want both above zero", values[0], values[1])
		}
	default:
		return fmt.Errorf("unknown statement %q", label)
	}
	return nil
}

func TestHistoricalCountCheckRefusesAZeroResult(t *testing.T) {
	for _, tc := range []struct {
		label string
		rows  []string
		ok    bool
	}{
		{"drop", nil, false},
		{"drop", []string{"0\t0"}, false},
		{"drop", []string{"1\t1"}, false},
		{"drop", []string{"2\t1", "2\t1"}, false},
		{"drop", []string{"2\t1"}, true},
		{"touch", nil, false},
		{"touch", []string{"0\t0"}, false},
		{"touch", []string{"1\t0"}, false},
		{"touch", []string{"0\t1"}, false},
		{"touch", []string{"1\t1"}, true},
		{"other", []string{"1\t1"}, false},
	} {
		err := historicalCountsAreNonzero(tc.label, tc.rows)
		if (err == nil) != tc.ok {
			t.Errorf("%s %q: error %v, want ok=%v", tc.label, tc.rows, err, tc.ok)
		}
	}
}

// readOnceWideRequested is the requested work item count of the wide row, four
// times the 5,000 of TestScopedHistoricalStatementsReadTheCandidatesOnceOnRealClickHouse.
// At 50,000 the expansion breaks the runtime's max_bytes_to_read (measured on
// hosted CI: 257.89 MiB read of 256 MiB, code 307), so that size is not
// measured here.
const readOnceWideRequested = uint64(20_000)

// readOnceWideMemoryCeiling is the most peak memory either statement may use on
// its highest warm read at readOnceWideRequested, over merged parts (the layout
// that read highest at 5,000). Measured on hosted CI: the highest read was
// 137.78 MB (drop; touch 104.40 MB), plus the 6.0 MB warm-read spread the
// 5,000 row allows, 143.8 MB, rounded up to 144 MiB.
const readOnceWideMemoryCeiling = uint64(144 << 20)

// readOnceWideRowsCeiling is the most rows either statement may read at
// readOnceWideRequested. Measured on hosted CI: 695,140 (drop) and 600,375
// (touch); 800k is above the drop read with more than the slope guard's 10%
// margin.
const readOnceWideRowsCeiling = uint64(800_000)

// TestScopedHistoricalStatementsHoldTensOfThousandsOfRequestedWorkItemsOnRealClickHouse
// measures the read-once candidate set at readOnceWideRequested requested work
// items with 70-character ids, over the larger organization of the 5,000 row:
// the server holds every unique id in one array. Each statement must stay
// under the wide memory and rows ceilings and under the runtime's
// max_bytes_to_read, and evaluate its scalar subquery once.
func TestScopedHistoricalStatementsHoldTensOfThousandsOfRequestedWorkItemsOnRealClickHouse(t *testing.T) {
	h := newReadOnceHarness(t, "3c79a246-4f27-4e98-b611-bf22ab7f31d0")
	since := time.Now().UTC().Add(-7 * 24 * time.Hour)
	fillScopeOrganization(t, h.ctx, h.direct, h.fixture, "large", 200_000)
	h.seedRequestedWorkItems(t, since, 0, readOnceWideRequested)
	mergeScopeTables(t, h.ctx, h.direct)
	statements := h.served(t)
	for _, statement := range readOnceStatements {
		captured := statements[statement.label]
		low, high := h.sample(t, statement.table, statement.fragment, captured.statement, captured.bindings)
		t.Logf("READONCE %d requested, merged parts, %s sent: memory lowest=%d highest=%d (ceiling %d), read_rows lowest=%d highest=%d (ceiling %d), read_bytes highest=%d (max_bytes_to_read %d), duration_ms lowest=%d highest=%d, scalar cache misses lowest=%d highest=%d (want 1)",
			readOnceWideRequested, statement.label, low.memory, high.memory, readOnceWideMemoryCeiling, low.readRows, high.readRows, readOnceWideRowsCeiling, high.readBytes, config.DefaultClickHouseMaxBytesToRead, low.durationMs, high.durationMs, low.scalarMiss, high.scalarMiss)
		if high.memory == 0 || high.readRows == 0 {
			t.Fatalf("%s: measurement did not happen (%+v)", statement.label, high)
		}
		if high.memory > readOnceWideMemoryCeiling {
			t.Errorf("%s peaked at %d bytes on its highest warm read, want at most %d", statement.label, high.memory, readOnceWideMemoryCeiling)
		}
		if high.readRows > readOnceWideRowsCeiling {
			t.Errorf("%s read %d rows on its highest warm read, want at most %d", statement.label, high.readRows, readOnceWideRowsCeiling)
		}
		if low.scalarMiss != 1 || high.scalarMiss != 1 {
			t.Errorf("%s evaluated its scalar subquery %d to %d times, want once", statement.label, low.scalarMiss, high.scalarMiss)
		}
	}
}
