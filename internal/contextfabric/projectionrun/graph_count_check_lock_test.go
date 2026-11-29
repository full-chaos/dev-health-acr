package projectionrun_test

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/projectionrun"
	contractsv1 "github.com/full-chaos/dev-health-acr/internal/contracts/v1"
)

// growingSource has `pages` batches; a test raises pages to land new source rows.
type growingSource struct {
	name  string
	pages atomic.Int32
}

func (s *growingSource) NextProjectionBatch(_ context.Context, checkpoint contextfabric.ProjectionCheckpoint) (contextfabric.ProjectionBatch, bool, error) {
	if int32(len(checkpoint.Cursor)) >= s.pages.Load() {
		return contextfabric.ProjectionBatch{}, false, nil
	}
	return validBatch(checkpoint.OrgID, s.name, checkpoint.Cursor, checkpoint.Cursor+"n"), true, nil
}

func (s *growingSource) ProjectionSourceCounts(context.Context, string) (map[contextfabric.SubjectKind]int64, error) {
	return map[contextfabric.SubjectKind]int64{contractsv1.ContextFabricSubjectPullRequest: 1}, nil
}

// blockingCountBackend holds every graph count read until release closes or the
// read's context ends, and records how many reads of one org overlap.
type blockingCountBackend struct {
	*fakeBackend
	entered  chan struct{}
	release  chan struct{}
	once     sync.Once
	inFlight atomic.Int32
	maxSeen  atomic.Int32
	reads    atomic.Int32
}

func newBlockingCountBackend() *blockingCountBackend {
	return &blockingCountBackend{fakeBackend: newFakeBackend(), entered: make(chan struct{}), release: make(chan struct{})}
}

func (b *blockingCountBackend) OwnedCountsKnown(context.Context, string, string) (bool, error) {
	return true, nil
}

func (b *blockingCountBackend) CountKind(ctx context.Context, _ string, _ contextfabric.SubjectKind) (int64, error) {
	b.reads.Add(1)
	now := b.inFlight.Add(1)
	defer b.inFlight.Add(-1)
	for {
		seen := b.maxSeen.Load()
		if now <= seen || b.maxSeen.CompareAndSwap(seen, now) {
			break
		}
	}
	b.once.Do(func() { close(b.entered) })
	select {
	case <-b.release:
		return 1, nil
	case <-ctx.Done():
		return 0, ctx.Err()
	}
}

// lockedBuffer is a log sink a running count check and the test can share.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func newLockCheckCoordinator(t *testing.T, source *growingSource, backend *blockingCountBackend, observer *belowObserver, interval time.Duration, now func() time.Time, logger *slog.Logger) *projectionrun.Coordinator {
	t.Helper()
	coordinator, err := projectionrun.NewCoordinator(projectionrun.Config{
		OrgIDs:                  []string{"org-a"},
		Sources:                 []projectionrun.SourcePair{{Name: source.name, Source: source}},
		Backend:                 backend,
		Checkpoints:             newFakeCheckpointStore(),
		RebuildMarkers:          newFakeRebuildMarker(),
		Observer:                observer,
		Logger:                  logger,
		PollInterval:            5 * time.Millisecond,
		GraphCountCheckInterval: interval,
		Now:                     now,
	})
	if err != nil {
		t.Fatalf("new coordinator: %v", err)
	}
	return coordinator
}

func waitFor(t *testing.T, what string, done func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !done() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

// An organization's writes go on while its graph count check runs: the check
// only reads, so it holds neither the organization lock nor the next poll.
func TestGraphCountCheckDoesNotHoldTheOrgLockOrThePoll(t *testing.T) {
	t.Parallel()
	source := &growingSource{name: "source-a"}
	source.pages.Store(1)
	backend := newBlockingCountBackend()
	observer := &belowObserver{}
	coordinator := newLockCheckCoordinator(t, source, backend, observer, time.Hour, time.Now, discardLogger())

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stopped := make(chan error, 1)
	go func() { stopped <- coordinator.Run(ctx) }()

	select {
	case <-backend.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the graph count check never started")
	}
	before := backend.appliedCount()
	source.pages.Store(2)
	deadline := time.Now().Add(5 * time.Second)
	for backend.appliedCount() <= before {
		if time.Now().After(deadline) {
			close(backend.release)
			t.Fatalf("a new source row was not written while the count check ran: applied %d before, %d after (the check holds the org lock or the poll)", before, backend.appliedCount())
		}
		time.Sleep(time.Millisecond)
	}

	cancel()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		close(backend.release)
		t.Fatal("Run did not return after cancel")
	}
	observer.mu.Lock()
	checks := append([]projectionrun.GraphCountCheck(nil), observer.checks...)
	observer.mu.Unlock()
	if len(checks) != 1 || checks[0].Outcome != projectionrun.GraphCountCheckCancelled {
		t.Fatalf("Run must wait for its running count check on shutdown: want 1 cancelled check reported before Run returned, got %+v", checks)
	}
	if got := backend.maxSeen.Load(); got != 1 {
		t.Fatalf("count reads of one org overlapped: max %d in flight", got)
	}
}

// Two count checks of one organization never run at once, even when the next
// tick drains and the interval has passed while the first is still reading.
func TestGraphCountCheckRunsOncePerOrgAtATime(t *testing.T) {
	t.Parallel()
	source := &growingSource{name: "source-a"}
	source.pages.Store(1)
	backend := newBlockingCountBackend()
	observer := &belowObserver{}
	var clock atomic.Int64
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	now := func() time.Time { return start.Add(time.Duration(clock.Add(int64(time.Hour)))) }
	logs := &lockedBuffer{}
	coordinator := newLockCheckCoordinator(t, source, backend, observer, time.Minute, now, slog.New(slog.NewJSONHandler(logs, nil)))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stopped := make(chan error, 1)
	go func() { stopped <- coordinator.Run(ctx) }()

	select {
	case <-backend.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the graph count check never started")
	}
	for page := int32(2); page <= 4; page++ {
		before := backend.appliedCount()
		source.pages.Store(page)
		waitFor(t, "the next drain", func() bool { return backend.appliedCount() > before })
	}
	// A batch applies inside a tick, so seeing one does not prove its tick ended; only an
	// ended tick starts a check that can be skipped.
	waitFor(t, "a check skipped for the one in flight", func() bool {
		return strings.Contains(logs.String(), `"reason":"check_in_flight"`)
	})
	if got := backend.reads.Load(); got != 1 {
		t.Fatalf("a second count check of the org started while the first ran: %d graph count reads", got)
	}
	close(backend.release)
	cancel()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after cancel")
	}
	if got := backend.maxSeen.Load(); got != 1 {
		t.Fatalf("count reads of one org overlapped: max %d in flight", got)
	}
}
