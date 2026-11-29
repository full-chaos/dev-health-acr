package devhealthsource

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"sort"
	"testing"
	"time"

	"github.com/full-chaos/dev-health-acr/internal/contextpacket"
	contractsv1 "github.com/full-chaos/dev-health-acr/internal/contracts/v1"
)

// boundCutRow is one keyset row of a reconcile or dimension read.
type boundCutRow struct {
	key        string
	candidates func() []candidate
}

// boundCutIncidentRows are the incidents as rows keyed by incident id, with
// an edge row first when edgeTo >= 0 whose relationship has the subject of
// incident edgeTo as its From endpoint.
func boundCutIncidentRows(incidents []boundCutIncident, edgeTo int) []boundCutRow {
	var rows []boundCutRow
	if edgeTo >= 0 {
		rows = append(rows, boundCutRow{key: "0-edge", candidates: func() []candidate {
			from := boundCutIncidentCandidates(edgeTo, incidents[edgeTo])[0].entity.Subject
			evidence := contractsv1.EvidenceRefID(contractsv1.ContextFabricEvidenceEntityIncident, "0-edge")
			return []candidate{belongsToRepository(from, "acme/edge", "5b1e7c20-3d8f-4a12-8c47-000000000001", boundCutStamp, evidence, "0-edge", nil, nil)}
		}})
	}
	for n, incident := range incidents {
		rows = append(rows, boundCutRow{key: boundCutIncidentID(n), candidates: func() []candidate { return boundCutIncidentCandidates(n, incident) }})
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].key < rows[j].key })
	return rows
}

func boundCutRowCandidates(row boundCutRow) []candidate {
	out := row.candidates()
	for i := range out {
		out[i].cursorAt, out[i].sortKey = boundCutStamp, row.key
	}
	return out
}

func boundCutEdgeID(rows []boundCutRow) string {
	return rows[0].candidates()[0].relationship.RelationshipID
}

// boundCutReconcilePlan is a reconcile pass over rows, in key order.
func boundCutReconcilePlan(rows []boundCutRow) reconcilePlan {
	return reconcilePlan{
		name: "bound_cut", period: time.Hour, table: "bound_cut_reconcile", logMsg: "bound cut reconcile",
		query: func(_ context.Context, _ contextpacket.ClickHouseQueryClient, _ string, after string, limit int) ([]candidate, bool, error) {
			var out []candidate
			read := 0
			for _, row := range rows {
				if row.key <= after {
					continue
				}
				if read == limit {
					return out, true, nil
				}
				out = append(out, boundCutRowCandidates(row)...)
				read++
			}
			return out, false, nil
		},
	}
}

// reconcileWalk runs one reconcile pass to its end, each call from the cursor
// the last batch moved to, its ack settled as the worker settles it.
func (w *boundCutWalk) reconcileWalk(t *testing.T, plan sourcePlan) {
	t.Helper()
	now := boundCutStamp.Add(48 * time.Hour)
	plan.now = func() time.Time { return now }
	plan.window, plan.windowScope = newWindowMemo(), "org"
	cursor, err := encodeCursorIn(plan.cursorSpace(), cursorState{Since: boundCutStamp.Add(time.Hour), After: "frontier"})
	if err != nil {
		t.Fatal(err)
	}
	for call := 1; ; call++ {
		if call > 20 {
			t.Fatalf("the pass did not end in 20 calls; batches %v", w.batches)
		}
		batch, published, err := plan.reconcileBatch(context.Background(), "org", cursor)
		if err != nil {
			t.Fatalf("call %d stalls the pass: %v", call, err)
		}
		if published {
			w.take(t, batch)
			cursor = batch.NextCursor
			state, err := decodeCursor(cursor)
			if err != nil {
				t.Fatal(err)
			}
			plan.window.settleReconcile(plan.windowScope, state.Ack, now)
			continue
		}
		if rs := plan.window.reconcileState(plan.windowScope, "bound_cut"); rs.after == "" && rs.lastDone.Equal(now) {
			return
		}
	}
}

// boundCutDimensionTable reads rows as one dimension table through the real
// fetch, all rows on one position.
func boundCutDimensionTable(rows []boundCutRow) entityTable {
	keys := make(keysetRows, 0, len(rows))
	index := map[string]boundCutRow{}
	for _, row := range rows {
		keys = append(keys, keysetRow{at: boundCutStamp, key: row.key})
		index[row.key] = row
	}
	return entityTable{name: "bound_cut_dimension", dimension: true, query: func(ctx context.Context, _ contextpacket.ClickHouseQueryClient, orgID string, cursor cursorState, limit int) ([]candidate, bool, error) {
		return fetch(ctx, keys, "", rowLimitBindings(orgID, cursor, limit), limit, func(r contextpacket.ClickHouseRowScanner) ([]candidate, error) {
			var at time.Time
			var key string
			if err := r.Scan(&at, &key); err != nil {
				return nil, err
			}
			return boundCutRowCandidates(index[key]), nil
		})
	}}
}

// dimensionWalk runs the dimension phase over the plan's one table, each call
// from the cursor the last batch (or the consumed memo) moved to, until every
// row of the table was read.
func (w *boundCutWalk) dimensionWalk(t *testing.T, plan sourcePlan) {
	t.Helper()
	plan.window, plan.windowScope = newWindowMemo(), "org"
	at := dimensionPosition{Tables: []string{plan.tables[0].name}}
	cursor, _, err := at.encode(plan.cursorSpace())
	if err != nil {
		t.Fatal(err)
	}
	for call := 1; ; call++ {
		if call > 20 {
			t.Fatalf("the phase did not end in 20 calls; batches %v", w.batches)
		}
		state, err := decodeCursor(cursor)
		if err != nil {
			t.Fatal(err)
		}
		if state.Dim == nil {
			t.Fatalf("call %d: the cursor left the dimension phase early: %+v", call, state)
		}
		if at = dimensionPositionOf(state); at.At >= len(at.Tables) {
			return
		}
		w.consumed = ""
		batch, published, err := plan.dimensionBatch(context.Background(), "org", cursor, at)
		if err != nil {
			t.Fatalf("call %d stalls the phase: %v", call, err)
		}
		next := w.consumed
		if published {
			w.take(t, batch)
			next = batch.NextCursor
		}
		if next == "" || next == cursor {
			t.Fatalf("call %d did not move the phase", call)
		}
		cursor = next
	}
}

type boundCutPath struct {
	name string
	walk func(w *boundCutWalk, t *testing.T, rows []boundCutRow, logs *bytes.Buffer)
}

var boundCutPaths = []boundCutPath{
	{"reconcile", func(w *boundCutWalk, t *testing.T, rows []boundCutRow, logs *bytes.Buffer) {
		plan := w.plan()
		plan.reconciles = []reconcilePlan{boundCutReconcilePlan(rows)}
		if logs != nil {
			plan.logger = slog.New(slog.NewJSONHandler(logs, nil))
		}
		w.reconcileWalk(t, plan)
	}},
	{"dimension", func(w *boundCutWalk, t *testing.T, rows []boundCutRow, logs *bytes.Buffer) {
		plan := w.plan(boundCutDimensionTable(rows))
		if logs != nil {
			plan.logger = slog.New(slog.NewJSONHandler(logs, nil))
		}
		w.dimensionWalk(t, plan)
	}},
}

// A reconcile or dimension read whose rows together pass a batch item bound
// is cut at whole rows inside the bound, as the paged read cuts a page, so it
// publishes valid batches and projects every edge and retraction once.
func TestReconcileAndDimensionReadsCutABatchOverTheItemBounds(t *testing.T) {
	for _, path := range boundCutPaths {
		for _, tc := range []struct {
			name      string
			incidents []boundCutIncident
			batches   string
		}{
			{"two incidents past the relationship bound together", boundCutIncidents(2, 2600, 0), "[e1/r2600/t0 e1/r2600/t0]"},
			{"two incidents past the tombstone bound together", boundCutIncidents(2, 1, 2600), "[e1/r1/t2600 e1/r1/t2600]"},
			{"two incidents exactly at the relationship bound", boundCutIncidents(2, 2500, 0), "[e2/r5000/t0]"},
		} {
			t.Run(path.name+"/"+tc.name, func(t *testing.T) {
				w := newBoundCutWalk()
				path.walk(w, t, boundCutIncidentRows(tc.incidents, -1), nil)
				relationships, tombstones := boundCutWant(tc.incidents)
				boundCutRequireOnce(t, "relationship", w.relationships, relationships)
				boundCutRequireOnce(t, "tombstone", w.tombstones, tombstones)
				if got := fmt.Sprint(w.batches); got != tc.batches {
					t.Fatalf("batches %s, want %s", got, tc.batches)
				}
				if len(w.quarantined) != 0 {
					t.Fatalf("quarantined %v, want nothing", w.quarantined)
				}
			})
		}
	}
}

// One row whose own items pass a bound is quarantined whole as a contract
// bound violation, and the read moves past it.
func TestReconcileAndDimensionReadsQuarantineARowOverABoundAlone(t *testing.T) {
	for _, path := range boundCutPaths {
		t.Run(path.name, func(t *testing.T) {
			incidents := []boundCutIncident{{active: 1, ended: 5003}, {active: 2}}
			w := newBoundCutWalk()
			path.walk(w, t, boundCutIncidentRows(incidents, -1), nil)
			if got, want := fmt.Sprint(w.batches), "[e1/r2/t0]"; got != want {
				t.Fatalf("batches %s, want %s", got, want)
			}
			want := map[string]int{
				"entity/" + quarantineContractBoundViolation:       1,
				"relationship/" + quarantineContractBoundViolation: 1,
				"tombstone/" + quarantineContractBoundViolation:    5003,
			}
			if fmt.Sprint(w.quarantined) != fmt.Sprint(want) {
				t.Fatalf("quarantined %v, want %v", w.quarantined, want)
			}
			if len(w.tombstones) != 0 {
				t.Fatalf("published %d retractions of the quarantined row", len(w.tombstones))
			}
		})
	}
}

// A cut keeps the judgement of the whole read: an edge on a row before the
// cut whose endpoint entity is quarantined on a row after it, and so on the
// next page, is dropped, never published to an endpoint the graph would
// invent. Each drop is counted once.
func TestReconcileAndDimensionCutsKeepTheJudgementOfTheWholeRead(t *testing.T) {
	for _, path := range boundCutPaths {
		t.Run(path.name, func(t *testing.T) {
			incidents := []boundCutIncident{{active: 2600}, {active: 2600}, {active: contractsv1.ContextFabricEntityAuthorizationRepositoryMax + 1}}
			rows := boundCutIncidentRows(incidents, 2)
			w := newBoundCutWalk()
			var logs bytes.Buffer
			path.walk(w, t, rows, &logs)
			cutPath := path.name
			if cutPath == "reconcile" {
				cutPath = "reconcile:bound_cut"
			}
			boundCutRequireCutLines(t, &logs, cutPath, 4, 2)
			if got, want := fmt.Sprint(w.batches), "[e1/r2600/t0 e1/r2600/t0]"; got != want {
				t.Fatalf("batches %s, want %s", got, want)
			}
			if w.relationships[boundCutEdgeID(rows)] != 0 {
				t.Fatalf("published the edge whose endpoint %s is quarantined past the cut", "incident:"+boundCutIncidentID(2))
			}
			want := map[string]int{
				"entity/" + quarantineAuthorizationRepositoriesExceeded: 1,
				"relationship/" + quarantineEndpointEntityQuarantined:   contractsv1.ContextFabricEntityAuthorizationRepositoryMax + 2,
			}
			if fmt.Sprint(w.quarantined) != fmt.Sprint(want) {
				t.Fatalf("quarantined %v, want %v", w.quarantined, want)
			}
		})
	}
}
