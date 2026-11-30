package hosted

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/full-chaos/dev-health-acr/internal/api"
)

type chaos7118Clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *chaos7118Clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *chaos7118Clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func chaos7118Check(t *testing.T) (api.ReadinessCheck, *chaos7118Clock, *atomic.Int32, *atomic.Bool) {
	t.Helper()
	events := []string{}
	request := testBuildRequest(t, &events, "")
	clock := &chaos7118Clock{now: time.Date(2026, 7, 13, 12, 0, 0, 0, time.UTC)}
	request.options.Now = clock.Now
	probes, down := &atomic.Int32{}, &atomic.Bool{}
	openClickHouse := request.factories.openClickHouse
	request.factories.openClickHouse = func(ctx context.Context, req clickHouseOpenRequest) (clickHouseComponents, error) {
		components, err := openClickHouse(ctx, req)
		components.check = func(context.Context) error {
			probes.Add(1)
			if down.Load() {
				return errors.New("ClickHouse runtime is unavailable")
			}
			return nil
		}
		return components, err
	}
	runtime, err := open(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = runtime.Close() })
	check := runtime.Dependencies.Runtime.DataStoreChecks[0]
	clock.Advance(dataStoreCheckTTL)
	probes.Store(0)
	return check, clock, probes, down
}

func TestChaos7118ConcurrentDataStoreChecksShareOneProbe(t *testing.T) {
	check, _, probes, _ := chaos7118Check(t)
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := check.Check(context.Background()); err != nil {
				t.Errorf("Check() = %v, want nil", err)
			}
		}()
	}
	wg.Wait()
	if got := probes.Load(); got != 1 {
		t.Fatalf("probes for 16 concurrent checks = %d, want 1", got)
	}
}

func TestChaos7118DataStoreStopAndRecoveryAreSeenWithinTheTTL(t *testing.T) {
	check, clock, probes, down := chaos7118Check(t)
	if err := check.Check(context.Background()); err != nil {
		t.Fatalf("Check() = %v, want nil", err)
	}
	down.Store(true)
	clock.Advance(dataStoreCheckTTL - time.Nanosecond)
	if err := check.Check(context.Background()); err != nil {
		t.Fatalf("Check() inside the TTL = %v, want the cached nil", err)
	}
	clock.Advance(time.Nanosecond)
	if err := check.Check(context.Background()); err == nil {
		t.Fatal("Check() after the TTL = nil, want the stop")
	}
	down.Store(false)
	clock.Advance(dataStoreCheckTTL - time.Nanosecond)
	if err := check.Check(context.Background()); err == nil {
		t.Fatal("Check() inside the TTL = nil, want the cached stop")
	}
	clock.Advance(time.Nanosecond)
	if err := check.Check(context.Background()); err != nil {
		t.Fatalf("Check() after the TTL = %v, want the recovery", err)
	}
	if got := probes.Load(); got != 3 {
		t.Fatalf("probes = %d, want 3 (one per TTL window)", got)
	}
}
