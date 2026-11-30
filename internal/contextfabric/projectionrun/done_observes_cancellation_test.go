package projectionrun_test

import (
	"bytes"
	"context"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/projectionrun"
)

// cancelOnMessageHandler cancels the tick when one named record is logged.
// A log line is the one thing a per-org path does with the tick's context
// outside scope.run, so it lands a cancellation exactly between two loop
// guards with no run() call in the way.
type cancelOnMessageHandler struct {
	slog.Handler
	message string
	cancel  context.CancelFunc
	hits    *atomic.Int32
}

func (h cancelOnMessageHandler) Handle(ctx context.Context, record slog.Record) error {
	if record.Message == h.message {
		h.hits.Add(1)
		h.cancel()
	}
	return h.Handler.Handle(ctx, record)
}

func (h cancelOnMessageHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	h.Handler = h.Handler.WithAttrs(attrs)
	return h
}

func (h cancelOnMessageHandler) WithGroup(name string) slog.Handler {
	h.Handler = h.Handler.WithGroup(name)
	return h
}

type unconfiguredFirstBuildStore struct {
	buildFailingLifecycleStore
}

func (b *unconfiguredFirstBuildStore) Get(context.Context, string) (contextfabric.OrgGraphLifecycle, bool, error) {
	target := b.epoch
	return contextfabric.OrgGraphLifecycle{
		Status: contextfabric.LifecycleStatusBuilding, ActiveEpoch: 0, TargetEpoch: &target,
		RequiredSources: []string{"source-removed", "source-a"},
	}, true, nil
}

// TestACancellationSeenOnlyByTheLoopGuardTruncatesTheOrganization lands the
// cancellation between two build loop guards: the first required source is
// no longer configured, its warning cancels the tick, and the next guard is
// the only reader that sees it. No run() call observes it, so the guard must.
// Without that the build left with nothing evaluated and no truncation, which
// the ladder reads as backoff and the summary as a complete tick.
func TestACancellationSeenOnlyByTheLoopGuardTruncatesTheOrganization(t *testing.T) {
	t.Parallel()
	var buffer bytes.Buffer
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var hits atomic.Int32
	logger := slog.New(cancelOnMessageHandler{
		Handler: slog.NewJSONHandler(&buffer, &slog.HandlerOptions{Level: slog.LevelInfo}),
		message: "required build source is no longer configured; flip will remain blocked until it is restored",
		cancel:  cancel,
		hits:    &hits,
	})

	source := &fakeSource{name: "source-a", pages: 1}
	checkpoints := newFakeCheckpointStore()
	coordinator, err := projectionrun.NewCoordinator(projectionrun.Config{
		OrgIDs:           []string{"org-a"},
		Sources:          []projectionrun.SourcePair{{Name: "source-a", Source: source}},
		Backend:          newFakeBackend(),
		Checkpoints:      checkpoints,
		RebuildMarkers:   newFakeRebuildMarker(),
		Lifecycle:        &unconfiguredFirstBuildStore{buildFailingLifecycleStore{epoch: 1}},
		EpochCheckpoints: func(int64) contextfabric.ProjectionCheckpointStore { return checkpoints },
		GraceWindow:      time.Hour,
		Logger:           logger,
	})
	if err != nil {
		t.Fatalf("new coordinator: %v", err)
	}
	coordinator.Tick(ctx)

	if hits.Load() != 1 {
		t.Fatalf("cancelling warning logged %d times, want 1 -- the cancellation never landed between the loop guards", hits.Load())
	}
	if source.calls.Load() != 0 {
		t.Fatalf("source-a ran %d times after the cancellation -- the loop guard did not stop the build", source.calls.Load())
	}
	summary := freshnessSummary(t, &buffer)
	requireBucketIdentity(t, summary)
	if summaryBool(t, summary, "tick_complete") {
		t.Error("tick_complete = true, want false -- the build stopped before its remaining required sources")
	}
	if got := summaryNumber(t, summary, "orgs_truncated"); got != 1 {
		t.Errorf("orgs_truncated = %v, want 1", got)
	}
	if got := summaryNumber(t, summary, "orgs_unevaluated"); got != 1 {
		t.Errorf("orgs_unevaluated = %v, want 1", got)
	}
	if got := summaryNumber(t, summary, "orgs_backoff"); got != 0 {
		t.Errorf("orgs_backoff = %v, want 0 -- a cut build is not \"building, nothing wrong\"", got)
	}
}
