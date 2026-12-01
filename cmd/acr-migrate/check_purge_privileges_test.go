package main

import (
	"bytes"
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDiffPurgePrivileges(t *testing.T) {
	held := map[string]bool{"audit_events/SELECT": true, "audit_events/TRUNCATE": true, "schema/CREATE": true}
	declared := map[string]bool{"audit_events/SELECT": true, "audit_events/INSERT": true}
	extra, missing := diffPurgePrivileges(held, declared)
	require.Equal(t, []string{"CREATE on acr.schema", "TRUNCATE on acr.audit_events"}, extra)
	require.Equal(t, []string{"INSERT on acr.audit_events"}, missing)
}

// TestCheckPurgePrivileges_printsExtrasAndSucceeds: a purge role holding more
// than the declaration is reported, never refused, and nothing is changed.
func TestCheckPurgePrivileges_printsExtrasAndSucceeds(t *testing.T) {
	ctx := context.Background()
	database := newRuntimeRoleDatabase(t, ctx, runtimeRoleOptions{Role: "acr_check_runtime_test", PurgeRole: "acr_check_purge_test"})
	env := environment(map[string]string{
		migrationDSNEnvironment: database.DSN,
		purgeDSNEnvironment:     "postgres://acr_check_purge_test:unused@purge-dsn-is-never-dialed.invalid:5432/acr",
	})

	var clean bytes.Buffer
	require.NoError(t, run(ctx, []string{"check-purge-privileges"}, env, &clean))
	require.Equal(t, "purge role acr_check_purge_test: 0 extra, 0 missing\n", clean.String())

	for _, statement := range []string{
		`GRANT TRUNCATE ON acr.audit_events TO acr_check_purge_test`,
		`GRANT DELETE ON acr.audit_events TO acr_check_purge_test`,
		`GRANT CREATE ON SCHEMA acr TO acr_check_purge_test`,
		`REVOKE INSERT ON acr.audit_events FROM acr_check_purge_test`,
	} {
		_, err := database.Owner.ExecContext(ctx, statement)
		require.NoError(t, err, statement)
	}
	var out bytes.Buffer
	require.NoError(t, run(ctx, []string{"check-purge-privileges"}, env, &out), "extra privileges do not fail the verb")
	require.Equal(t, "extra CREATE on acr.schema for acr_check_purge_test\n"+
		"extra DELETE on acr.audit_events for acr_check_purge_test\n"+
		"extra TRUNCATE on acr.audit_events for acr_check_purge_test\n"+
		"missing INSERT on acr.audit_events for acr_check_purge_test\n"+
		"purge role acr_check_purge_test: 3 extra, 1 missing\n", out.String())

	var truncate bool
	require.NoError(t, database.Owner.QueryRowContext(ctx, `SELECT has_table_privilege('acr_check_purge_test', 'acr.audit_events', 'TRUNCATE')`).Scan(&truncate))
	require.True(t, truncate, "the check does not revoke")
}
