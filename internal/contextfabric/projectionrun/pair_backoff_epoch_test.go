package projectionrun_test

import (
	"bytes"
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/projectionrun"
	"github.com/stretchr/testify/require"
)

// refusingSource refuses every read for a source version change while refuse
// is set, and is a one-page lifecycleFakeSource after that.
type refusingSource struct {
	*lifecycleFakeSource
	refuse atomic.Bool
	asked  atomic.Int64
}

func (s *refusingSource) NextProjectionBatch(ctx context.Context, checkpoint contextfabric.ProjectionCheckpoint) (contextfabric.ProjectionBatch, bool, error) {
	s.asked.Add(1)
	if s.refuse.Load() {
		return contextfabric.ProjectionBatch{}, false, fmt.Errorf("refusingSource: %w", contextfabric.ErrProjectionSourceVersionChanged)
	}
	return s.lifecycleFakeSource.NextProjectionBatch(ctx, checkpoint)
}

type epochPairRig struct {
	store  *fakeFaultyLifecycleStore
	source *refusingSource
	buffer *bytes.Buffer
	next   *projectionrun.Coordinator
}

func newEpochPairRig(t *testing.T) *epochPairRig {
	t.Helper()
	var mu sync.Mutex
	views := map[int64]*fakeCheckpointStore{}
	epochView := func(epoch int64) contextfabric.ProjectionCheckpointStore {
		mu.Lock()
		defer mu.Unlock()
		if views[epoch] == nil {
			views[epoch] = newFakeCheckpointStore()
		}
		return views[epoch]
	}
	rig := &epochPairRig{store: &fakeFaultyLifecycleStore{}, buffer: &bytes.Buffer{}}
	rig.source = &refusingSource{lifecycleFakeSource: &lifecycleFakeSource{name: "source-a", pages: 1}}
	rig.source.refuse.Store(true)
	frozen := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
	coordinator, err := projectionrun.NewCoordinator(projectionrun.Config{
		OrgIDs: []string{"org-1"}, Sources: []projectionrun.SourcePair{{Name: "source-a", Source: rig.source}},
		Backend: newFakeBackend(), Checkpoints: epochView(0), RebuildMarkers: newFakeRebuildMarker(),
		Lifecycle: rig.store, EpochCheckpoints: epochView,
		GraceWindow: time.Hour, MaxBackoff: time.Hour, DrainBatchBudget: -1, Logger: jsonLogger(rig.buffer),
		Now: func() time.Time { return frozen },
	})
	require.NoError(t, err)
	rig.next = coordinator
	return rig
}

func (r *epochPairRig) tick(t *testing.T) map[string]any {
	t.Helper()
	r.buffer.Reset()
	r.next.Tick(context.Background())
	return freshnessSummary(t, r.buffer)
}

// setRow replaces the organization's lifecycle row, as another transition
// (an abort, a flip) leaves it.
func (r *epochPairRig) setRow(row contextfabric.OrgGraphLifecycle) {
	r.store.mu.Lock()
	defer r.store.mu.Unlock()
	r.store.row, r.store.found = row, true
}

// The in-process pair state (failure backoff, rebuild owed) belongs to the
// epoch whose checkpoint rows it was decided on, as the durable rows do. A new
// epoch starts with none: the clock is frozen, so any backoff the earlier epoch
// set is still in force when the new epoch's first tick runs.
func TestPairBackoffIsKeyedByEpoch(t *testing.T) {
	t.Parallel()

	t.Run("an_aborted_build_does_not_hand_its_backoff_to_the_next_build", func(t *testing.T) {
		t.Parallel()
		rig := newEpochPairRig(t)
		_, err := rig.store.BeginBuild(context.Background(), "org-1", []string{"source-a"}, time.Now())
		require.NoError(t, err)

		rig.tick(t)
		require.Equal(t, int64(1), rig.source.asked.Load(), "precondition: build epoch 1 asked the source once and was refused")
		require.Equal(t, float64(1), summaryNumber(t, rig.tick(t), "orgs_rebuild_required"), "precondition: epoch 1's refusal backs the pair off and owes a rebuild")
		require.Equal(t, int64(1), rig.source.asked.Load(), "precondition: the backoff withheld epoch 1's pair")

		rig.setRow(contextfabric.OrgGraphLifecycle{Status: contextfabric.LifecycleStatusServing})
		next, err := rig.store.BeginBuild(context.Background(), "org-1", []string{"source-a"}, time.Now())
		require.NoError(t, err)
		require.Equal(t, int64(2), *next.TargetEpoch, "precondition: the next build has its own epoch")
		rig.source.refuse.Store(false)

		summary := rig.tick(t)
		require.Equal(t, int64(2), rig.source.asked.Load(), "build epoch 2 must ask the source on its first tick; it was withheld by epoch 1's backoff")
		require.Equal(t, float64(0), summaryNumber(t, summary, "orgs_rebuild_required"), "build epoch 2 owes no rebuild; epoch 1's refusal was inherited")
	})

	t.Run("a_new_active_epoch_does_not_inherit_the_old_active_epochs_backoff", func(t *testing.T) {
		t.Parallel()
		rig := newEpochPairRig(t)
		rig.setRow(contextfabric.OrgGraphLifecycle{Status: contextfabric.LifecycleStatusServing, ActiveEpoch: 1})

		rig.tick(t)
		require.Equal(t, int64(1), rig.source.asked.Load(), "precondition: active epoch 1 asked the source once and was refused")
		require.Equal(t, float64(1), summaryNumber(t, rig.tick(t), "orgs_rebuild_required"), "precondition: epoch 1's refusal backs the pair off and owes a rebuild")
		require.Equal(t, int64(1), rig.source.asked.Load(), "precondition: the backoff withheld epoch 1's pair")

		rig.setRow(contextfabric.OrgGraphLifecycle{Status: contextfabric.LifecycleStatusServing, ActiveEpoch: 2})
		rig.source.refuse.Store(false)

		summary := rig.tick(t)
		require.GreaterOrEqual(t, rig.source.asked.Load(), int64(2), "active epoch 2 must ask the source on its first tick; it was withheld by epoch 1's backoff")
		require.Equal(t, float64(0), summaryNumber(t, summary, "orgs_rebuild_required"), "active epoch 2 owes no rebuild; epoch 1's refusal was inherited")
	})
}
