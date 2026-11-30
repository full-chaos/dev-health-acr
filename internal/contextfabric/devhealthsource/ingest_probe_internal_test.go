package devhealthsource

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/proto"
	"github.com/full-chaos/dev-health-acr/internal/contextpacket"
)

type ingestProbeRows struct {
	count uint64
	read  bool
}

func (r *ingestProbeRows) Next() bool          { first := !r.read; r.read = true; return first }
func (r *ingestProbeRows) Scan(d ...any) error { *(d[0].(*uint64)) = r.count; return nil }
func (r *ingestProbeRows) Err() error          { return nil }
func (r *ingestProbeRows) Close() error        { return nil }

// ingestProbeClient answers the probe with count, or fails when fail is set.
type ingestProbeClient struct {
	mu    sync.Mutex
	count uint64
	fail  bool
	calls int
}

func (c *ingestProbeClient) Query(context.Context, string, []contextpacket.ClickHouseBinding) (contextpacket.ClickHouseRowScanner, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls++
	if c.fail {
		return nil, errors.New("down")
	}
	return &ingestProbeRows{count: c.count}, nil
}

func (c *ingestProbeClient) set(count uint64, fail bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.count, c.fail = count, fail
}

func (c *ingestProbeClient) probes() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls
}

func unknownColumnReadError() error {
	return &tableReadError{table: "team_project_ownership", cause: fmt.Errorf("query: %w", &proto.Exception{Code: 47, Name: "UNKNOWN_IDENTIFIER"})}
}

// An in-place rollback of the ingest-column migrations: the v2 reads fail on
// an unknown column, and the next call must ask ClickHouse again instead of
// paging on columns that are gone.
func TestIngestProbeReprobesAfterAnUnknownColumnRead(t *testing.T) {
	ctx := context.Background()
	now := time.Unix(1_800_000_000, 0)
	c := &ingestProbeClient{count: ingestColumnsWanted}
	var p ingestProbe
	if ok, _ := p.availableAt(ctx, c, nil, now); !ok {
		t.Fatal("all ingest columns present must answer yes")
	}
	c.set(ingestColumnsWanted-1, false)
	p.forgetOn(errors.New("down"))
	p.forgetOn(&tableReadError{table: "teams", cause: &proto.Exception{Code: 241, Name: "MEMORY_LIMIT_EXCEEDED"}})
	if ok, _ := p.availableAt(ctx, c, nil, now.Add(time.Hour)); !ok || c.probes() != 1 {
		t.Fatalf("a read failure that is not an unknown column re-asked the probe (calls %d)", c.probes())
	}
	p.forgetOn(unknownColumnReadError())
	if ok, _ := p.availableAt(ctx, c, nil, now.Add(time.Hour)); ok || c.probes() != 2 {
		t.Fatalf("after an unknown-column read the probe still answers yes (calls %d): the v2 reads keep failing until a restart", c.probes())
	}
	c.set(ingestColumnsWanted, false)
	if ok, _ := p.availableAt(ctx, c, nil, now.Add(2*time.Hour)); !ok || c.probes() != 3 {
		t.Fatalf("a re-applied migration was not picked up after the recheck window (calls %d)", c.probes())
	}
}

// A failed re-probe keeps the last answer (no flip of the cursor space on a
// flaky probe) and asks again on the next call.
func TestIngestProbeFailedReprobeKeepsTheAnswerAndRetries(t *testing.T) {
	ctx := context.Background()
	now := time.Unix(1_800_000_000, 0)
	c := &ingestProbeClient{count: ingestColumnsWanted}
	var p ingestProbe
	if ok, _ := p.availableAt(ctx, c, nil, now); !ok {
		t.Fatal("all ingest columns present must answer yes")
	}
	p.forgetOn(unknownColumnReadError())
	c.set(0, true)
	if ok, _ := p.availableAt(ctx, c, nil, now); !ok || c.probes() != 2 {
		t.Fatalf("a failed re-probe must keep the last answer (calls %d)", c.probes())
	}
	c.set(ingestColumnsWanted-1, false)
	if ok, _ := p.availableAt(ctx, c, nil, now); ok || c.probes() != 3 {
		t.Fatalf("a failed re-probe must be retried on the next call (calls %d)", c.probes())
	}
	if ok, _ := p.availableAt(ctx, c, nil, now); ok || c.probes() != 3 {
		t.Fatalf("an answered re-probe must be cached again (calls %d)", c.probes())
	}
}

// forgetOn and availableAt run from concurrent organization ticks.
func TestIngestProbeForgetIsRaceSafe(t *testing.T) {
	ctx := context.Background()
	now := time.Unix(1_800_000_000, 0)
	c := &ingestProbeClient{count: ingestColumnsWanted}
	var p ingestProbe
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(2)
		go func() { defer wg.Done(); p.forgetOn(unknownColumnReadError()) }()
		go func() { defer wg.Done(); _, _ = p.availableAt(ctx, c, nil, now) }()
	}
	wg.Wait()
	p.forgetOn(unknownColumnReadError())
	c.set(ingestColumnsWanted-1, false)
	if ok, _ := p.availableAt(ctx, c, nil, now); ok {
		t.Fatal("the last unknown-column read was lost")
	}
}
