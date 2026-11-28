package falkorgraph

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
)

// A graph walked before the owned marker existed holds owned nodes without
// projection_owned. A resumed batch on such a graph marks those nodes (they carry
// aliases, which only the owned writer has ever written) and only then marks the
// source's watermark, so the count check compares the source's kinds without a
// rebuild.

type ownedResumeFake struct {
	mu         sync.Mutex
	markerRows int64
	markerErr  error
	backfill   []int64
	backErr    error
	statements []string
	watermark  map[string]interface{}
}

func (f *ownedResumeFake) conn() *fakeConn {
	return &fakeConn{
		constraintsFunc: func(context.Context, string) ([]constraintStatus, error) {
			return []constraintStatus{
				{Type: "UNIQUE", Label: labelSubject, EntityType: "NODE", Status: "OPERATIONAL"},
				{Type: "UNIQUE", Label: labelRelation, EntityType: "RELATIONSHIP", Status: "OPERATIONAL"},
			}, nil
		},
		queryFunc: func(_ context.Context, _, cypher string, params map[string]interface{}, _ bool) ([]row, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			switch {
			case strings.Contains(cypher, "MATCH (w:"+labelWatermark) && strings.Contains(cypher, "w."+watermarkOwnedMarkedWalk+" = true"):
				f.statements = append(f.statements, "marker_read")
				if f.markerErr != nil {
					return nil, f.markerErr
				}
				return []row{{"total": f.markerRows}}, nil
			case strings.Contains(cypher, "SET n."+propProjectionOwned+" = true"):
				f.statements = append(f.statements, "backfill:"+cypher)
				if f.backErr != nil {
					return nil, f.backErr
				}
				var marked int64
				if len(f.backfill) > 0 {
					marked, f.backfill = f.backfill[0], f.backfill[1:]
				}
				return []row{{"marked": marked}}, nil
			case strings.HasPrefix(cypher, "MERGE (w:"+labelWatermark):
				f.statements = append(f.statements, "watermark")
				f.watermark, _ = params["attrs"].(map[string]interface{})
			}
			return nil, nil
		},
	}
}

func (f *ownedResumeFake) count(prefix string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, s := range f.statements {
		if strings.HasPrefix(s, prefix) {
			n++
		}
	}
	return n
}

func resumeBatch(cursor, next string) contextfabric.ProjectionBatch {
	batch := builderFixtureBatch("org-1", time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	batch.Cursor, batch.NextCursor = cursor, next
	return batch
}

func TestAResumedBatchMarksLegacyOwnedNodesThenTheWatermark(t *testing.T) {
	fake := &ownedResumeFake{backfill: []int64{ownedBackfillChunk, 3}}
	adapter := newFakeAdapter(t, fake.conn())
	if _, err := adapter.ApplyProjectionBatch(context.Background(), resumeBatch("cursor-7", "cursor-8")); err != nil {
		t.Fatal(err)
	}
	if got := fake.count("backfill:"); got != 2 {
		t.Fatalf("backfill statements = %d, want 2 (a full chunk, then a short one): %v", got, fake.statements)
	}
	for _, s := range fake.statements {
		if !strings.HasPrefix(s, "backfill:") {
			continue
		}
		for _, want := range []string{"MATCH (n:" + labelSubject + " {" + propOrgID + ":$org})", "n." + propProjectionOwned + " IS NULL", "n." + propAliases + " IS NOT NULL", fmt.Sprintf("LIMIT %d", ownedBackfillChunk)} {
			if !strings.Contains(s, want) {
				t.Fatalf("backfill statement lacks %q: %s", want, s)
			}
		}
		if strings.Contains(s, propSearchText) {
			t.Fatalf("backfill must not key on %s: content-owned document nodes carry it too: %s", propSearchText, s)
		}
	}
	if last := fake.statements[len(fake.statements)-1]; last != "watermark" {
		t.Fatalf("the watermark must be written after the backfill: %v", fake.statements)
	}
	if marked, _ := fake.watermark[watermarkOwnedMarkedWalk].(bool); !marked {
		t.Fatalf("a resumed batch after the backfill did not mark the watermark: %v", fake.watermark)
	}
}

func TestAResumedBatchOnAMarkedWatermarkWritesNoNodes(t *testing.T) {
	fake := &ownedResumeFake{markerRows: 1}
	adapter := newFakeAdapter(t, fake.conn())
	for _, b := range []contextfabric.ProjectionBatch{resumeBatch("cursor-7", "cursor-8"), resumeBatch("cursor-8", "cursor-9")} {
		if _, err := adapter.ApplyProjectionBatch(context.Background(), b); err != nil {
			t.Fatal(err)
		}
		if marked, _ := fake.watermark[watermarkOwnedMarkedWalk].(bool); !marked {
			t.Fatalf("a marked source's batch dropped the marker: %v", fake.watermark)
		}
	}
	if got := fake.count("backfill:"); got != 0 {
		t.Fatalf("a marked source ran %d backfill statements", got)
	}
	if got := fake.count("marker_read"); got != 1 {
		t.Fatalf("marker reads = %d, want 1: a source found marked is not read again", got)
	}
}

func TestAWalkFromZeroMarksWithoutABackfill(t *testing.T) {
	fake := &ownedResumeFake{}
	adapter := newFakeAdapter(t, fake.conn())
	if _, err := adapter.ApplyProjectionBatch(context.Background(), resumeBatch("", "cursor-1")); err != nil {
		t.Fatal(err)
	}
	if fake.count("backfill:") != 0 || fake.count("marker_read") != 0 {
		t.Fatalf("a walk from zero read the marker or backfilled: %v", fake.statements)
	}
	if marked, _ := fake.watermark[watermarkOwnedMarkedWalk].(bool); !marked {
		t.Fatalf("a walk from zero did not mark the watermark: %v", fake.watermark)
	}
}

func TestAFailedOwnedBackfillLeavesTheWatermarkUnmarkedAndTheBatchApplied(t *testing.T) {
	for name, fake := range map[string]*ownedResumeFake{
		"marker read fails": {markerErr: errors.New("synthetic marker read failure")},
		"backfill fails":    {backErr: errors.New("synthetic backfill failure")},
	} {
		t.Run(name, func(t *testing.T) {
			adapter := newFakeAdapter(t, fake.conn())
			if _, err := adapter.ApplyProjectionBatch(context.Background(), resumeBatch("cursor-7", "cursor-8")); err != nil {
				t.Fatalf("a failed owned backfill must not fail the batch: %v", err)
			}
			if fake.count("watermark") != 1 {
				t.Fatalf("the watermark was not written: %v", fake.statements)
			}
			if _, present := fake.watermark[watermarkOwnedMarkedWalk]; present {
				t.Fatalf("the watermark was marked although the backfill did not finish: %v", fake.watermark)
			}
		})
	}
}
