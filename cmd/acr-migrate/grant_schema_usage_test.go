package main

import (
	"bytes"
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestGrantRuntimeACL_grantsSchemaUsageItself: the harness gives the runtime and
// purge roles no schema USAGE, so the verb must grant it; a second run is a no-op.
func TestGrantRuntimeACL_grantsSchemaUsageItself(t *testing.T) {
	ctx := context.Background()
	database := newRuntimeRoleDatabase(t, ctx, runtimeRoleOptions{Role: "acr_usage_runtime_test", PurgeRole: "acr_usage_purge_test"})
	for _, role := range []string{"acr_usage_runtime_test", "acr_usage_purge_test"} {
		var has bool
		require.NoError(t, database.Owner.QueryRowContext(ctx, `SELECT has_schema_privilege($1, 'acr', 'USAGE')`, role).Scan(&has))
		require.True(t, has, "USAGE on schema acr for %s", role)
	}
	var output bytes.Buffer
	env := environment(map[string]string{
		migrationDSNEnvironment: database.DSN,
		runtimeDSNEnvironment:   "postgres://acr_usage_runtime_test:unused@runtime-dsn-is-never-dialed.invalid:5432/acr",
		purgeDSNEnvironment:     "postgres://acr_usage_purge_test:unused@purge-dsn-is-never-dialed.invalid:5432/acr",
	})
	require.NoError(t, run(ctx, []string{"grant-runtime-acl"}, env, &output), "a second run")
	require.NoError(t, database.Runtime.PingContext(ctx))
	var count int
	require.NoError(t, database.Runtime.QueryRowContext(ctx, `SELECT count(*) FROM acr.schema_migrations`).Scan(&count))
}
