package devhealthfacts_test

// CHAOS-13758: the roll-up parity oracle (OracleProjectRollupStatement) runs
// at the statement thread count and under a bounded memory setting, like every
// statement acr sends. Sent with no max_threads it runs at the server default,
// which follows the host's cores, and its peak follows the host, not the
// fixture.

import (
	"context"
	"strconv"
	"testing"
	"time"

	clickhouse "github.com/ClickHouse/clickhouse-go/v2"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric/devhealthfacts"
	"github.com/full-chaos/dev-health-acr/internal/contextpacket"
	"github.com/full-chaos/dev-health-acr/internal/testsupport/statementthreads"
	"github.com/full-chaos/dev-health-go/readers"
)

// rollupOracleMaxMemoryUsage is the memory cap of every roll-up statement the
// parity cells run through runRollupStatement.
const rollupOracleMaxMemoryUsage uint64 = 512 << 20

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

	// Diagnostic (red leg only): the same statement at set thread counts and
	// join algorithms, each tagged by log_comment.
	arms := []struct {
		tag      string
		settings clickhouse.Settings
	}{
		{"t64", clickhouse.Settings{"max_threads": 64}},
		{"t64-hash", clickhouse.Settings{"max_threads": 64, "join_algorithm": "hash"}},
		{"t64-nostats", clickhouse.Settings{"max_threads": 64, "collect_hash_table_stats_during_joins": 0, "collect_hash_table_stats_during_aggregation": 0}},
		{"t16", clickhouse.Settings{"max_threads": 16}},
		{"t4", clickhouse.Settings{"max_threads": 4}},
		{"t4-hash", clickhouse.Settings{"max_threads": 4, "join_algorithm": "hash"}},
		{"t1", clickhouse.Settings{"max_threads": 1}},
	}
	for _, arm := range arms {
		settings := clickhouse.Settings{"max_memory_usage": uint64(4 << 30), "log_comment": "chaos13758-" + arm.tag}
		for k, v := range arm.settings {
			settings[k] = v
		}
		armCtx := clickhouse.Context(ctx, clickhouse.WithSettings(settings))
		err := readers.QueryOrgScopedNamed(armCtx, query, "OracleProjectRollup", devhealthfacts.OracleProjectRollupStatement(windows[0]), orgID, ids, func(contextpacket.ClickHouseRowScanner) error { return nil })
		if err != nil {
			t.Logf("diag arm %s: %v", arm.tag, err)
		}
	}

	if err := direct.Exec(ctx, `SYSTEM FLUSH LOGS query_log`); err != nil {
		t.Fatalf("flush logs (query_log unavailable, measurement did not happen): %v", err)
	}
	rows, err := direct.Query(ctx, `SELECT log_comment, toInt32(exception_code), memory_usage, Settings['max_threads'], Settings['max_memory_usage'], Settings['join_algorithm'], `+statementthreads.UnboundThreads+`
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
		var comment, threads, capSetting, join string
		var code int32
		var peak, threadless uint64
		if err := rows.Scan(&comment, &code, &peak, &threads, &capSetting, &join, &threadless); err != nil {
			t.Fatalf("scan query_log: %v", err)
		}
		if comment != "" {
			t.Logf("diag %s: code %d, memory_usage %d bytes (%.1f MiB), max_threads %q, join_algorithm %q", comment, code, peak, float64(peak)/(1<<20), threads, join)
			continue
		}
		measured++
		unbound += threadless
		t.Logf("oracle as the parity cells run it: code %d, memory_usage %d bytes (%.1f MiB), max_threads %q, max_memory_usage %q", code, peak, float64(peak)/(1<<20), threads, capSetting)
		if threads != strconv.FormatUint(contextpacket.StatementMaxThreads, 10) {
			t.Errorf("the oracle ran with max_threads %q, want %d sent with the statement: at the server default its peak follows the host's cores", threads, contextpacket.StatementMaxThreads)
		}
		if capSetting != strconv.FormatUint(rollupOracleMaxMemoryUsage, 10) {
			t.Errorf("the oracle ran with max_memory_usage %q, want %d: no bounded memory setting", capSetting, rollupOracleMaxMemoryUsage)
		}
		if peak >= rollupOracleMaxMemoryUsage {
			t.Errorf("the oracle peaked at %d bytes, want under %d", peak, rollupOracleMaxMemoryUsage)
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
