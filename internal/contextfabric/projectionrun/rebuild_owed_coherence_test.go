package projectionrun_test

import (
	"bytes"
	"context"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/pgprojection"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/projectionrun"
	"github.com/stretchr/testify/require"
)

// interleavingSource runs before once, between the worker's checkpoint load
// and the refusal it then returns: another replica acts inside that window.
type interleavingSource struct {
	*fakeSource
	before func()
	once   sync.Once
}

func (s *interleavingSource) NextProjectionBatch(ctx context.Context, checkpoint contextfabric.ProjectionCheckpoint) (contextfabric.ProjectionBatch, bool, error) {
	s.once.Do(s.before)
	return s.fakeSource.NextProjectionBatch(ctx, checkpoint)
}

func TestRebuildOwedMarkedByAnotherReplicaIsSeenByAReplicaThatCachedFalse(t *testing.T) {
	ctx := context.Background()
	db := newProjectionRunTestDatabase(t, ctx)
	clock := newFakeClock(time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC))
	seedMatchingCheckpoint(t, db, "src")
	backend := newFakeBackend()

	replicaA, bufferA := restartedCoordinatorOn(t, db, clock, backend, &fakeSource{name: "src", dormant: true})
	requireBuckets(t, tickSummary(t, replicaA, bufferA), 0, 0, 0, 0)

	replicaB, bufferB := restartedCoordinatorOn(t, db, clock, backend, versionRefusedSource("src"))
	requireBuckets(t, tickSummary(t, replicaB, bufferB), 1, 0, 0, 1)

	clock.Advance(time.Hour)
	requireBuckets(t, tickSummary(t, replicaA, bufferA), 1, 0, 0, 1)
}

func TestRebuildOwedMarkIsGuardedByTheCheckpointTheRefusalRead(t *testing.T) {
	ctx := context.Background()
	db := newProjectionRunTestDatabase(t, ctx)
	clock := newFakeClock(time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC))
	seedMatchingCheckpoint(t, db, "src")
	backend := newFakeBackend()

	replicaB, _ := restartedCoordinatorOn(t, db, clock, backend, &fakeSource{name: "src", pages: 1})
	refusing := &interleavingSource{fakeSource: versionRefusedSource("src"), before: func() { replicaB.Tick(context.Background()) }}
	store, err := pgprojection.NewCheckpointStore(db)
	require.NoError(t, err)
	replicaA, bufferA := coordinatorOverSources(t, store, clock, backend, projectionrun.SourcePair{Name: "src", Source: refusing})
	tickSummary(t, replicaA, bufferA)

	checkpoint, err := store.LoadProjectionCheckpoint(ctx, rebuildOwedOrg, "src")
	require.NoError(t, err)
	require.Equal(t, "cn", checkpoint.Cursor, "precondition: the other replica applied a batch inside the refusal's window")
	require.False(t, checkpoint.RebuildOwed, "a refusal read against an older checkpoint must not mark the row the other replica advanced")

	fresh, buffer := restartedCoordinatorOn(t, db, clock, backend, &fakeSource{name: "src", dormant: true})
	requireBuckets(t, tickSummary(t, fresh, buffer), 0, 0, 0, 0)
}

func coordinatorOverSources(t *testing.T, store contextfabric.ProjectionCheckpointStore, clock *fakeClock, backend *fakeBackend, pairs ...projectionrun.SourcePair) (*projectionrun.Coordinator, *bytes.Buffer) {
	t.Helper()
	buffer := &bytes.Buffer{}
	coordinator, err := projectionrun.NewCoordinator(projectionrun.Config{
		OrgIDs:         []string{rebuildOwedOrg},
		Sources:        pairs,
		Backend:        backend,
		Checkpoints:    store,
		RebuildMarkers: newFakeRebuildMarker(),
		Logger:         slog.New(slog.NewJSONHandler(buffer, &slog.HandlerOptions{Level: slog.LevelInfo})),
		Now:            clock.Now,
	})
	require.NoError(t, err)
	return coordinator, buffer
}
