package devhealthsource

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	"github.com/full-chaos/dev-health-acr/internal/contextpacket"
	contractsv1 "github.com/full-chaos/dev-health-acr/internal/contracts/v1"
)

var boundCutStamp = time.Date(2025, 4, 2, 9, 0, 0, 0, time.UTC)

type boundCutIncident struct{ active, ended int }

func boundCutIncidentID(n int) string { return fmt.Sprintf("8e4b1d70-2c9a-4f63-b815-%012d", n) }
func boundCutActiveRepo(n int) string { return fmt.Sprintf("6c2f9a10-4b7e-4d21-9f3a-%012d", n) }
func boundCutEndedRepo(n int) string  { return fmt.Sprintf("7d2f9a10-4b7e-4d21-9f3a-%012d", n) }

func boundCutIncidents(count, active, ended int) []boundCutIncident {
	out := make([]boundCutIncident, count)
	for n := range out {
		out[n] = boundCutIncident{active: active, ended: ended}
	}
	return out
}

func boundCutIncidentCandidates(n int, incident boundCutIncident) []candidate {
	active := make([]string, 0, incident.active)
	for r := 0; r < incident.active; r++ {
		active = append(active, fmt.Sprintf("%s|acme/r%05d", boundCutActiveRepo(r), r))
	}
	ended := make([]string, 0, incident.ended)
	for r := 0; r < incident.ended; r++ {
		ended = append(ended, boundCutEndedRepo(r))
	}
	var stats incidentPageStats
	out := incidentRowCandidates(incidentRow{
		id: boundCutIncidentID(n), title: "incident " + boundCutIncidentID(n),
		activeRepos: parseIncidentRepos(active), endedRepos: ended, observedAt: boundCutStamp, cursorAt: boundCutStamp,
	}, &stats)
	for i := range out {
		out[i].cursorAt = boundCutStamp
	}
	return out
}

// boundCutIncidentTable reads the incidents through the real fetch and the
// real incident producer, one keyset row per incident, all on one position.
func boundCutIncidentTable(incidents []boundCutIncident) entityTable {
	rows := make(keysetRows, 0, len(incidents))
	index := map[string]int{}
	for n := range incidents {
		rows = append(rows, keysetRow{at: boundCutStamp, key: boundCutIncidentID(n)})
		index[boundCutIncidentID(n)] = n
	}
	return entityTable{name: "incidents", query: func(ctx context.Context, _ contextpacket.ClickHouseQueryClient, orgID string, cursor cursorState, limit int) ([]candidate, bool, error) {
		return fetch(ctx, rows, "", rowLimitBindings(orgID, cursor, limit), limit, func(r contextpacket.ClickHouseRowScanner) ([]candidate, error) {
			var at time.Time
			var id string
			if err := r.Scan(&at, &id); err != nil {
				return nil, err
			}
			n := index[id]
			return boundCutIncidentCandidates(n, incidents[n]), nil
		})
	}}
}

// boundCutEdgeTable holds one row, a second before the incidents, whose one
// relationship has the subject of incident `to` as its From endpoint.
func boundCutEdgeTable(to int, incident boundCutIncident) entityTable {
	at := boundCutStamp.Add(-time.Second)
	rows := keysetRows{{at: at, key: "edge-0"}}
	return entityTable{name: "incident_edges", query: func(ctx context.Context, _ contextpacket.ClickHouseQueryClient, orgID string, cursor cursorState, limit int) ([]candidate, bool, error) {
		return fetch(ctx, rows, "", rowLimitBindings(orgID, cursor, limit), limit, func(r contextpacket.ClickHouseRowScanner) ([]candidate, error) {
			var rowAt time.Time
			var key string
			if err := r.Scan(&rowAt, &key); err != nil {
				return nil, err
			}
			from := boundCutIncidentCandidates(to, incident)[0].entity.Subject
			evidence := contractsv1.EvidenceRefID(contractsv1.ContextFabricEvidenceEntityIncident, key)
			edge := belongsToRepository(from, "acme/edge", "5b1e7c20-3d8f-4a12-8c47-000000000001", rowAt, evidence, key, nil, nil)
			edge.cursorAt, edge.sortKey = rowAt, key
			return []candidate{edge}, nil
		})
	}}
}

type boundCutWalk struct {
	batches       []string
	relationships map[string]int
	tombstones    map[string]int
	quarantined   map[string]int
	consumed      string
}

func newBoundCutWalk() *boundCutWalk {
	return &boundCutWalk{relationships: map[string]int{}, tombstones: map[string]int{}, quarantined: map[string]int{}}
}

func (w *boundCutWalk) plan(tables ...entityTable) sourcePlan {
	return sourcePlan{
		client: keysetRows{}, source: "page_item_bound_cut_test", version: "v1", tables: tables,
		observeQuarantine: func(o quarantineObservation) { w.quarantined[o.Kind+"/"+o.Reason]++ },
		recordConsumed:    func(_, cursor string) { w.consumed = cursor },
	}
}

func (w *boundCutWalk) take(t *testing.T, batch contextfabric.ProjectionBatch) {
	t.Helper()
	if err := batch.Validate(); err != nil {
		t.Fatalf("an invalid batch: %v", err)
	}
	w.batches = append(w.batches, fmt.Sprintf("e%d/r%d/t%d", len(batch.Entities), len(batch.Relationships), len(batch.Tombstones)))
	for _, r := range batch.Relationships {
		w.relationships[r.RelationshipID]++
	}
	for _, tomb := range batch.Tombstones {
		w.tombstones[tomb.CanonicalID]++
	}
}

// pagedWalk runs the paged read from cursor zero, each call from the cursor
// the last batch moved to, until a call publishes nothing.
func (w *boundCutWalk) pagedWalk(t *testing.T, plan sourcePlan) {
	t.Helper()
	cursor, state := "", cursorState{}
	for call := 1; ; call++ {
		if call > 20 {
			t.Fatalf("the read did not catch up in 20 calls; batches %v", w.batches)
		}
		batch, published, err := plan.pagedBatch(context.Background(), "org", cursor, state, false)
		if err != nil {
			t.Fatalf("call %d at cursor %q stalls the read: %v", call, cursor, err)
		}
		if !published {
			return
		}
		w.take(t, batch)
		if batch.NextCursor == cursor {
			t.Fatalf("call %d did not move the cursor", call)
		}
		cursor = batch.NextCursor
		if state, err = decodeCursor(cursor); err != nil {
			t.Fatal(err)
		}
		state.Ack = ""
	}
}

func boundCutWant(incidents []boundCutIncident) (relationships, tombstones []string) {
	for n, incident := range incidents {
		canonical := "incident:" + boundCutIncidentID(n)
		for r := 0; r < incident.active; r++ {
			relationships = append(relationships, incidentRepositoryRelationshipID(canonical, boundCutActiveRepo(r)))
		}
		for r := 0; r < incident.ended; r++ {
			tombstones = append(tombstones, incidentRepositoryRelationshipID(canonical, boundCutEndedRepo(r)))
		}
	}
	return relationships, tombstones
}

func boundCutRequireOnce(t *testing.T, what string, got map[string]int, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: projected %d distinct, want %d", what, len(got), len(want))
	}
	for _, id := range want {
		if got[id] != 1 {
			t.Fatalf("%s %s projected %d times, want once", what, id, got[id])
		}
	}
}

// A page whose rows together pass a batch item bound is cut at whole rows
// inside the bound, so the read publishes valid batches and projects every
// edge and retraction once. A page that reaches a bound exactly is not cut.
func TestPagedReadCutsAPageOverTheBatchItemBounds(t *testing.T) {
	for _, tc := range []struct {
		name      string
		incidents []boundCutIncident
		batches   string
	}{
		{"two incidents past the relationship bound together", boundCutIncidents(2, 2600, 0), "[e1/r2600/t0 e1/r2600/t0]"},
		{"two hundred incidents with 26 repositories each", boundCutIncidents(200, 26, 0), "[e192/r4992/t0 e8/r208/t0]"},
		{"two incidents past the tombstone bound together", boundCutIncidents(2, 1, 2600), "[e1/r1/t2600 e1/r1/t2600]"},
		{"two incidents exactly at the relationship bound", boundCutIncidents(2, 2500, 0), "[e2/r5000/t0]"},
		{"one incident exactly at the relationship bound", boundCutIncidents(1, 5000, 0), "[e1/r5000/t0]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newBoundCutWalk()
			w.pagedWalk(t, w.plan(boundCutIncidentTable(tc.incidents)))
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

// One row whose own items pass a bound cannot be cut: the whole row is
// quarantined and counted, and the read moves past it.
func TestPagedReadQuarantinesARowOverABatchItemBoundAlone(t *testing.T) {
	t.Run("with a row after it", func(t *testing.T) {
		incidents := []boundCutIncident{{active: 1, ended: 5003}, {active: 2}}
		w := newBoundCutWalk()
		w.pagedWalk(t, w.plan(boundCutIncidentTable(incidents)))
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
		relationships := []string{
			incidentRepositoryRelationshipID("incident:"+boundCutIncidentID(1), boundCutActiveRepo(0)),
			incidentRepositoryRelationshipID("incident:"+boundCutIncidentID(1), boundCutActiveRepo(1)),
		}
		boundCutRequireOnce(t, "relationship", w.relationships, relationships)
		if len(w.tombstones) != 0 {
			t.Fatalf("published %d retractions of the quarantined row", len(w.tombstones))
		}
	})
	t.Run("alone on its page", func(t *testing.T) {
		w := newBoundCutWalk()
		plan := w.plan(boundCutIncidentTable([]boundCutIncident{{active: 1, ended: 5001}}))
		_, published, err := plan.pagedBatch(context.Background(), "org", "", cursorState{}, false)
		if err != nil || published {
			t.Fatalf("published=%v err=%v, want no batch and no error", published, err)
		}
		state, err := decodeCursor(w.consumed)
		if err != nil {
			t.Fatalf("no consumed cursor past the quarantined row (%q): %v", w.consumed, err)
		}
		if state.After != boundCutIncidentID(0) || !state.Since.Equal(boundCutStamp) {
			t.Fatalf("consumed cursor %s/%s, want the quarantined row", state.Since.Format(time.RFC3339Nano), state.After)
		}
		if got := w.quarantined["tombstone/"+quarantineContractBoundViolation]; got != 5001 {
			t.Fatalf("quarantined %v, want 5001 retractions counted", w.quarantined)
		}
	})
}

// A cut keeps the quarantine judgement of the whole page it read: an edge on
// a row before the cut whose endpoint entity is quarantined on a row after it
// is dropped, not published to an endpoint the graph would invent. Each drop
// is counted once, on the batch whose rows carry it.
func TestPagedReadCutKeepsTheJudgementOfTheWholePage(t *testing.T) {
	incidents := []boundCutIncident{{active: 2600}, {active: 2600}, {active: contractsv1.ContextFabricEntityAuthorizationRepositoryMax + 1}}
	w := newBoundCutWalk()
	w.pagedWalk(t, w.plan(boundCutEdgeTable(2, incidents[2]), boundCutIncidentTable(incidents)))
	if got, want := fmt.Sprint(w.batches), "[e1/r2600/t0 e1/r2600/t0]"; got != want {
		t.Fatalf("batches %s, want %s", got, want)
	}
	quarantinedFrom := "incident:" + boundCutIncidentID(2)
	for id := range w.relationships {
		for _, r := range boundCutIncidentCandidates(2, incidents[2]) {
			if r.relationship != nil && r.relationship.RelationshipID == id {
				t.Fatalf("published relationship %s of the quarantined incident", id)
			}
		}
	}
	edge := boundCutEdgeTableRelationshipID(t, incidents[2])
	if w.relationships[edge] != 0 {
		t.Fatalf("published the edge whose endpoint %s is quarantined past the cut", quarantinedFrom)
	}
	want := map[string]int{
		"entity/" + quarantineAuthorizationRepositoriesExceeded: 1,
		"relationship/" + quarantineEndpointEntityQuarantined:   contractsv1.ContextFabricEntityAuthorizationRepositoryMax + 2,
	}
	if fmt.Sprint(w.quarantined) != fmt.Sprint(want) {
		t.Fatalf("quarantined %v, want %v", w.quarantined, want)
	}
}

func boundCutEdgeTableRelationshipID(t *testing.T, incident boundCutIncident) string {
	t.Helper()
	rows, _, err := boundCutEdgeTable(2, incident).query(context.Background(), nil, "org", cursorState{}, incrementalBatchCap)
	if err != nil || len(rows) != 1 || rows[0].relationship == nil {
		t.Fatalf("edge table: %d rows, err %v", len(rows), err)
	}
	return rows[0].relationship.RelationshipID
}

// The overlap re-read cuts a window page the same way: each window batch
// stays inside the bounds and the pass walks on from the cut.
func TestOverlapReadCutsAWindowPageOverTheBatchItemBounds(t *testing.T) {
	incidents := boundCutIncidents(2, 2600, 0)
	w := newBoundCutWalk()
	plan := w.plan(boundCutIncidentTable(incidents))
	now := boundCutStamp.Add(time.Minute)
	plan.now = func() time.Time { return now }
	plan.overlap, plan.window, plan.windowScope = 15*time.Minute, newWindowMemo(), windowScopeFor("org", 0)
	frontier := cursorState{Since: boundCutStamp, After: boundCutIncidentID(len(incidents) - 1)}
	cursor, err := encodeCursor(frontier)
	if err != nil {
		t.Fatal(err)
	}
	for call := 1; ; call++ {
		if call > 6 {
			t.Fatalf("the window pass did not end in 6 calls; batches %v", w.batches)
		}
		batch, published, err := plan.overlapBatch(context.Background(), "org", cursor, frontier)
		if err != nil {
			t.Fatalf("call %d stalls the window pass: %v", call, err)
		}
		if !published {
			break
		}
		w.take(t, batch)
		next, err := decodeCursor(batch.NextCursor)
		if err != nil {
			t.Fatal(err)
		}
		plan.window.settle(plan.windowScope, next.Ack)
		cursor = batch.NextCursor
	}
	if got, want := fmt.Sprint(w.batches), "[e1/r2600/t0 e1/r2600/t0]"; got != want {
		t.Fatalf("window batches %s, want %s", got, want)
	}
	relationships, _ := boundCutWant(incidents)
	boundCutRequireOnce(t, "relationship", w.relationships, relationships)
}
