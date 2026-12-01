package main

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/full-chaos/dev-health-acr/internal/dbacl"
)

var purgeCheckedTablePrivileges = []string{"SELECT", "INSERT", "UPDATE", "DELETE", "TRUNCATE", "REFERENCES", "TRIGGER"}

// checkPurgePrivileges prints what the purge role holds beyond internal/dbacl
// PurgeGrants, and what it lacks. It only reads, never refuses, and succeeds
// whatever it finds: a role with extra privileges is for the operator to judge.
// Privileges held through role membership or PUBLIC count, as the role has them.
func checkPurgePrivileges(ctx context.Context, db *sql.DB, purgeDSN string, output io.Writer) error {
	roles, err := dsnRoles(purgeDSN)
	if err != nil {
		return fmt.Errorf("purge DSN: %w", err)
	}
	declared := map[string]bool{}
	for _, grant := range dbacl.PurgeGrants {
		for _, privilege := range grant.Privileges {
			declared[grant.Table+"/"+privilege] = true
		}
	}
	for _, role := range roles {
		held, err := heldPurgePrivileges(ctx, db, role)
		if err != nil {
			return err
		}
		extra, missing := diffPurgePrivileges(held, declared)
		for _, line := range extra {
			if _, err := fmt.Fprintf(output, "extra %s for %s\n", line, role); err != nil {
				return err
			}
		}
		for _, line := range missing {
			if _, err := fmt.Fprintf(output, "missing %s for %s\n", line, role); err != nil {
				return err
			}
		}
		if _, err := fmt.Fprintf(output, "purge role %s: %d extra, %d missing\n", role, len(extra), len(missing)); err != nil {
			return err
		}
	}
	return nil
}

// heldPurgePrivileges returns "table/PRIVILEGE" for each table privilege of
// schema acr the role holds, plus "schema/CREATE" and "sequence:<name>/<priv>".
func heldPurgePrivileges(ctx context.Context, db *sql.DB, role string) (map[string]bool, error) {
	held := map[string]bool{}
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`SELECT c.relname || '/' || p.priv FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		 CROSS JOIN unnest($2::text[]) AS p(priv)
		 WHERE n.nspname = 'acr' AND c.relkind IN ('r', 'p', 'v', 'm', 'f') AND has_table_privilege($1, c.oid, p.priv)`,
			[]any{role, "{" + strings.Join(purgeCheckedTablePrivileges, ",") + "}"}},
		{`SELECT 'sequence:' || c.relname || '/' || p.priv FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		 CROSS JOIN unnest(ARRAY['USAGE', 'SELECT', 'UPDATE']) AS p(priv)
		 WHERE n.nspname = 'acr' AND c.relkind = 'S' AND has_sequence_privilege($1, c.oid, p.priv)`,
			[]any{role}},
		{`SELECT 'schema/CREATE' WHERE has_schema_privilege($1, 'acr', 'CREATE')`, []any{role}},
	} {
		rows, err := db.QueryContext(ctx, q.sql, q.args...)
		if err != nil {
			return nil, fmt.Errorf("read the privileges of %s: %w", role, err)
		}
		for rows.Next() {
			var key string
			if err := rows.Scan(&key); err != nil {
				rows.Close()
				return nil, err
			}
			held[key] = true
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	return held, nil
}

// diffPurgePrivileges splits held and declared keys into sorted extra (held, not
// declared) and missing (declared, not held), each as "table PRIVILEGE" text.
func diffPurgePrivileges(held, declared map[string]bool) (extra, missing []string) {
	for key := range held {
		if !declared[key] {
			extra = append(extra, privilegeText(key))
		}
	}
	for key := range declared {
		if !held[key] {
			missing = append(missing, privilegeText(key))
		}
	}
	sort.Strings(extra)
	sort.Strings(missing)
	return extra, missing
}

func privilegeText(key string) string {
	for i := len(key) - 1; i >= 0; i-- {
		if key[i] == '/' {
			return key[i+1:] + " on acr." + key[:i]
		}
	}
	return key
}
