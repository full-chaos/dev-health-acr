package devhealthschema_test

import (
	"os"
	"strings"
	"testing"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric/devhealthschema"
)

// Ops migration 100 adds work_items.ingested_at with DEFAULT now64(3). The
// declaration must carry the same type and default, else a fixture that omits
// the column gets a different value than production stamps.
func TestWorkItemsIngestedAtDefaultMatchesOpsMigration100(t *testing.T) {
	raw, err := os.ReadFile("testdata/migration_100_work_items_ingested_at.sql")
	if err != nil {
		t.Fatal(err)
	}
	const prefix = "ALTER TABLE work_items ADD COLUMN IF NOT EXISTS ingested_at "
	statement := strings.TrimSuffix(strings.TrimSpace(string(raw)), ";")
	if !strings.HasPrefix(statement, prefix) {
		t.Fatalf("testdata is not the work_items ingested_at ALTER: %s", statement)
	}
	want := strings.TrimPrefix(statement, prefix)
	for _, column := range devhealthschema.ProductionColumns["work_items"] {
		if column.Name != "ingested_at" {
			continue
		}
		if column.Type != want {
			t.Fatalf("work_items.ingested_at declared %q, ops migration 100 has %q", column.Type, want)
		}
		return
	}
	t.Fatal("work_items.ingested_at is not declared")
}
