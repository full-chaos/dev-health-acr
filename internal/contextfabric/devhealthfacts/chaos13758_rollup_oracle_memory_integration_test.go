package devhealthfacts_test

// CHAOS-13758: the parity cells run each roll-up statement (the oracle
// OracleProjectRollupStatement among them) at the statement thread count and
// under a bounded memory setting, like every statement acr sends.
//
// The oracle's peak follows max_threads, not the fixture: the default join
// algorithm (parallel_hash) builds one hash table per thread for each of its
// joins. Measured on the parity fixture: 1988.6 MiB at 64 threads (2.0 to
// 2.9 GB at the server default of a many-core host), 511.5 MiB at 16, 141.4 MiB
// at 4, 46.0 MiB at 1; with join_algorithm = 'hash', 24.5 MiB at 64 threads.

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric/devhealthfacts"
	"github.com/full-chaos/dev-health-acr/internal/testsupport/statementthreads"
)

// rollupStatementMaxMemoryUsage is the memory cap of every roll-up statement
// runRollupStatement sends.
const rollupStatementMaxMemoryUsage uint64 = 512 << 20

// rollupOracleFragment is text only the oracle statement carries.
const rollupOracleFragment = "project_evidence_attributed AS ("

func TestCHAOS13758RollupOracleRunsAtTheStatementThreadsUnderAMemoryCapAgainstRealClickHouse(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	query, direct := newScopedCHAOS7257Client(t, nil)
	createCHAOS7257Tables(t, ctx, direct)
	const orgID = "org-13758-oracle-memory"
	at := seedCHAOS7257Parity(t, ctx, direct, orgID)
	day := 24 * time.Hour
	ids := []string{"linear:proj-1", "linear:proj-2", "linear:proj-3", "linear:proj-4", "linear:proj-5", "linear:proj-6"}
	windows := []devhealthfacts.ProjectMixWindow{{}, {Active: true, HasStart: true, Start: at.Add(-10 * day), End: at}}

	mark := serverNowMicros(t, ctx, direct)
	for _, w := range windows {
		if rows := runRollupStatement(t, ctx, query, "OracleProjectRollup", devhealthfacts.OracleProjectRollupStatement(w), orgID, ids, w); len(rows) == 0 {
			t.Fatalf("oracle returned no rows for %+v: the fixture no longer reaches a project", w)
		}
	}

	if err := direct.Exec(ctx, `SYSTEM FLUSH LOGS query_log`); err != nil {
		t.Fatalf("flush logs (query_log unavailable, measurement did not happen): %v", err)
	}
	rows, err := direct.Query(ctx, `SELECT toInt32(exception_code), memory_usage, Settings['max_threads'], Settings['max_memory_usage'], `+statementthreads.UnboundThreads+`
FROM system.query_log
WHERE `+queryLogSinceMark+` AND type IN ('QueryFinish', 'ExceptionWhileProcessing') AND query_kind = 'Select'
  AND current_database = currentDatabase() AND position(query, ?) > 0
ORDER BY event_time_microseconds`, mark, rollupOracleFragment)
	if err != nil {
		t.Fatalf("read query_log: %v", err)
	}
	defer rows.Close()
	measured := 0
	var unbound uint64
	for rows.Next() {
		var code int32
		var peak, threadless uint64
		var threads, capSetting string
		if err := rows.Scan(&code, &peak, &threads, &capSetting, &threadless); err != nil {
			t.Fatalf("scan query_log: %v", err)
		}
		measured++
		unbound += threadless
		t.Logf("oracle: code %d, memory_usage %d bytes (%.1f MiB), max_threads %q, max_memory_usage %q", code, peak, float64(peak)/(1<<20), threads, capSetting)
		if capSetting != strconv.FormatUint(rollupStatementMaxMemoryUsage, 10) {
			t.Errorf("the oracle ran with max_memory_usage %q, want %d: no bounded memory setting", capSetting, rollupStatementMaxMemoryUsage)
		}
		if peak >= rollupStatementMaxMemoryUsage {
			t.Errorf("the oracle peaked at %d bytes, want under %d", peak, rollupStatementMaxMemoryUsage)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read query_log rows (measurement did not happen): %v", err)
	}
	if measured != len(windows) {
		t.Fatalf("query_log holds %d oracle statements, want %d (measurement did not happen)", measured, len(windows))
	}
	statementthreads.RequireThreadBound(t, ctx, direct, "roll-up oracle", unbound)
}
