package pglifecycle_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/pglifecycle"
	"github.com/stretchr/testify/require"
)

func abortOnce(t *testing.T, ctx context.Context, store *pglifecycle.Store, orgID string) {
	t.Helper()
	built, err := store.BeginBuild(ctx, orgID, []string{"a"}, time.Now())
	require.NoError(t, err)
	_, err = store.AbortBuild(ctx, orgID, *built.TargetEpoch, time.Now())
	require.NoError(t, err)
}

func requireRefused(t *testing.T, ctx context.Context, store *pglifecycle.Store, orgID, wantVersions string, wantCount int) {
	t.Helper()
	versions, count, err := store.RefusedBuilds(ctx, orgID)
	require.NoError(t, err)
	require.Equal(t, wantVersions, versions)
	require.Equal(t, wantCount, count)
}

func TestRefusedBuilds(t *testing.T) {
	ctx := context.Background()
	db := newLifecycleTestDatabase(t, ctx)
	store, err := pglifecycle.NewStore(db)
	require.NoError(t, err)

	t.Run("counts_up_across_aborts_and_a_new_store_reads_the_count", func(t *testing.T) {
		const org = "org-refused-counts"
		requireRefused(t, ctx, store, org, "", 0)
		for want := 1; want <= 3; want++ {
			abortOnce(t, ctx, store, org)
			count, changed, err := store.NoteRefusedBuild(ctx, org, "v1")
			require.NoError(t, err)
			require.Equal(t, want, count)
			require.False(t, changed)
		}
		restarted, err := pglifecycle.NewStore(db)
		require.NoError(t, err)
		requireRefused(t, ctx, restarted, org, "v1", 3)
	})

	t.Run("other_versions_restart_the_count_and_say_so", func(t *testing.T) {
		const org = "org-refused-versions"
		abortOnce(t, ctx, store, org)
		_, _, err := store.NoteRefusedBuild(ctx, org, "v1")
		require.NoError(t, err)
		count, changed, err := store.NoteRefusedBuild(ctx, org, "v2")
		require.NoError(t, err)
		require.Equal(t, 1, count)
		require.True(t, changed)
		requireRefused(t, ctx, store, org, "v2", 1)
	})

	t.Run("a_flip_voids_the_count_without_a_write", func(t *testing.T) {
		const org = "org-refused-flip"
		abortOnce(t, ctx, store, org)
		_, _, err := store.NoteRefusedBuild(ctx, org, "v1")
		require.NoError(t, err)
		flipReady(t, ctx, store, org, []string{"a"}, time.Hour)
		requireRefused(t, ctx, store, org, "", 0)
		count, changed, err := store.NoteRefusedBuild(ctx, org, "v1")
		require.NoError(t, err)
		require.Equal(t, 1, count, "a count from another active epoch does not carry on")
		require.False(t, changed)
	})

	t.Run("a_rollback_after_a_flip_does_not_revive_the_old_count", func(t *testing.T) {
		const org = "org-refused-rollback"
		served := flipReady(t, ctx, store, org, []string{"a"}, time.Hour)
		_, _, err := store.BeginRetire(ctx, org, served.ActiveEpoch, time.Now(), true)
		require.NoError(t, err)
		abortOnce(t, ctx, store, org)
		_, _, err = store.NoteRefusedBuild(ctx, org, "v1")
		require.NoError(t, err)
		requireRefused(t, ctx, store, org, "v1", 1)
		flipped := flipReady(t, ctx, store, org, []string{"a"}, time.Hour)
		_, err = store.Rollback(ctx, org, flipped.ActiveEpoch, time.Now())
		require.NoError(t, err)
		require.Equal(t, served.ActiveEpoch, lifecycleRow(t, ctx, store, org).ActiveEpoch, "precondition: the counted epoch is active again")
		requireRefused(t, ctx, store, org, "", 0)
	})

	t.Run("release_clears_only_the_named_versions", func(t *testing.T) {
		const org = "org-refused-release"
		abortOnce(t, ctx, store, org)
		_, _, err := store.NoteRefusedBuild(ctx, org, "v1")
		require.NoError(t, err)
		require.NoError(t, store.ReleaseRefusedBuilds(ctx, org, "v0"))
		requireRefused(t, ctx, store, org, "v1", 1)
		require.NoError(t, store.ReleaseRefusedBuilds(ctx, org, "v1"))
		requireRefused(t, ctx, store, org, "", 0)
	})

	t.Run("no_lifecycle_row_is_a_conflict", func(t *testing.T) {
		_, _, err := store.NoteRefusedBuild(ctx, "org-refused-absent", "v1")
		require.ErrorIs(t, err, contextfabric.ErrLifecycleConflict)
	})

	t.Run("concurrent_notes_lose_no_count", func(t *testing.T) {
		const org = "org-refused-concurrent"
		abortOnce(t, ctx, store, org)
		const writers = 8
		var wg sync.WaitGroup
		errs := make(chan error, writers)
		for i := 0; i < writers; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, _, err := store.NoteRefusedBuild(ctx, org, "v1")
				errs <- err
			}()
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			require.NoError(t, err)
		}
		requireRefused(t, ctx, store, org, "v1", writers)
	})
}
