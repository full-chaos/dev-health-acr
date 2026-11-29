package devhealthsource

// The overlap walk ends a pass early when no table reports truncated
// (overlapBatch), so it trusts each producer's flag to mean "the SQL page had
// a row past LIMIT". A producer that counts after it filters, or decides the
// flag any other way, ends the pass with rows still unread. This inventory
// runs every producer of every registry the sources build against a page of
// exactly LIMIT rows and a page of LIMIT+1 rows, and fails unless the flag
// follows the row count.

import (
	"context"
	"fmt"
	"reflect"
	"sort"
	"testing"
	"time"

	"github.com/full-chaos/dev-health-acr/internal/contextpacket"
)

// truncationRegistries are every producer registry a projection source
// builds: entityTables as declared and with project membership on, and the
// teams/projects registry before and after the ingest columns.
func truncationRegistries() map[string][]entityTable {
	return map[string][]entityTable{
		"dev_health_clickhouse":            entityTables,
		"dev_health_clickhouse_membership": withPullRequestProjectMembership(withWorkItemProjectMembership(entityTables)),
		"teams_projects":                   teamsProjectsTablesFor(&ambiguityLedger{}, &presenceTelemetryLedger{}, &teamAuthorizationLedger{}, &repositoryOwnershipLedger{}, false),
		"teams_projects_ingest_columns":    teamsProjectsTablesFor(&ambiguityLedger{}, &presenceTelemetryLedger{}, &teamAuthorizationLedger{}, &repositoryOwnershipLedger{}, true),
	}
}

// pageRowsClient answers a producer's page statement (the first one bound
// with row_limit) with rows generated rows, and every other statement (an
// ended-links read, a wide read) with none. Each row fills every scan
// destination from its index, so rows are distinct and in keyset order.
type pageRowsClient struct {
	rows  int
	pages int
}

func (c *pageRowsClient) Query(_ context.Context, _ string, bindings []contextpacket.ClickHouseBinding) (contextpacket.ClickHouseRowScanner, error) {
	for _, b := range bindings {
		if b.Name == "row_limit" {
			c.pages++
			if c.pages == 1 {
				return &generatedRows{total: c.rows}, nil
			}
		}
	}
	return &generatedRows{}, nil
}

type generatedRows struct {
	total, next int
}

func (r *generatedRows) Next() bool {
	if r.next >= r.total {
		return false
	}
	r.next++
	return true
}

func (r *generatedRows) Scan(dest ...any) error {
	i := r.next
	base := time.Date(2026, 1, 14, 12, 0, 0, 0, time.UTC)
	for _, d := range dest {
		v := reflect.ValueOf(d)
		if v.Kind() != reflect.Pointer || v.IsNil() {
			return fmt.Errorf("scan destination %T is not a pointer", d)
		}
		fillGenerated(v.Elem(), i, base)
	}
	return nil
}

func fillGenerated(v reflect.Value, i int, base time.Time) {
	if v.Type() == reflect.TypeOf(time.Time{}) {
		v.Set(reflect.ValueOf(base.Add(time.Duration(i) * time.Second)))
		return
	}
	switch v.Kind() {
	case reflect.String:
		v.SetString(fmt.Sprintf("row-%04d", i))
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		v.SetInt(int64(i))
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		v.SetUint(uint64(i))
	case reflect.Float32, reflect.Float64:
		v.SetFloat(float64(i))
	case reflect.Slice:
		if v.Type().Elem().Kind() == reflect.String {
			v.Set(reflect.ValueOf([]string{fmt.Sprintf("row-%04d", i)}).Convert(v.Type()))
		}
	}
}

func (r *generatedRows) Err() error   { return nil }
func (r *generatedRows) Close() error { return nil }

// truncationFlagFault runs one producer on a page of LIMIT and of LIMIT+1
// rows past the cursor and names the first wrong flag, or "".
func truncationFlagFault(table entityTable, limit int) string {
	for _, tc := range []struct {
		rows int
		want bool
	}{{limit, false}, {limit + 1, true}} {
		client := &pageRowsClient{rows: tc.rows}
		_, truncated, err := table.query(context.Background(), client, "org-1", cursorState{Space: cursorSpaceIngest}, limit)
		if err != nil {
			return fmt.Sprintf("%d rows, limit %d: producer failed: %v", tc.rows, limit, err)
		}
		if client.pages == 0 {
			return "producer sent no statement bound with row_limit"
		}
		if truncated != tc.want {
			return fmt.Sprintf("%d rows, limit %d: truncated = %v, want %v", tc.rows, limit, truncated, tc.want)
		}
	}
	return ""
}

func TestEveryProducerDerivesTruncatedFromItsPageRowCount(t *testing.T) {
	const limit = 3
	seen := map[string]bool{}
	checked := 0
	for source, tables := range truncationRegistries() {
		if len(tables) == 0 {
			t.Fatalf("%s: empty registry -- nothing would be checked", source)
		}
		for _, table := range tables {
			seen[table.name] = true
			checked++
			if fault := truncationFlagFault(table, limit); fault != "" {
				t.Errorf("%s/%s: %s; the overlap walk would end a pass early on this flag", source, table.name, fault)
			}
		}
	}
	var missing []string
	for _, table := range entityTables {
		if !seen[table.name] {
			missing = append(missing, table.name)
		}
	}
	for _, table := range teamsProjectsTables(nil, nil, nil, nil) {
		if !seen[table.name] {
			missing = append(missing, table.name)
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Errorf("producers no registry above runs: %v", missing)
	}
	t.Logf("checked %d producer runs over %d distinct tables", checked, len(seen))
}

// plantedFilterThenCount is a producer that drops a row before it counts, so
// a page with a row past LIMIT reports not truncated.
func plantedFilterThenCount(ctx context.Context, client contextpacket.ClickHouseQueryClient, orgID string, cursor cursorState, limit int) ([]candidate, bool, error) {
	rows, err := client.Query(ctx, "SELECT planted", rowLimitBindings(orgID, cursor, limit))
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	var kept []candidate
	for n := 0; rows.Next(); n++ {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, false, err
		}
		if n == 0 {
			continue
		}
		kept = append(kept, candidate{sortKey: key})
	}
	truncated := len(kept) > limit
	if truncated {
		kept = kept[:limit]
	}
	return kept, truncated, rows.Err()
}

func TestAPlantedProducerWithItsOwnTruncatedFlagIsCaught(t *testing.T) {
	planted := entityTable{name: "planted_filter_then_count", query: plantedFilterThenCount}
	if fault := truncationFlagFault(planted, 3); fault == "" {
		t.Fatalf("%s: the inventory check passed a producer that counts after it filters", planted.name)
	}
}
