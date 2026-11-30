package projectionrun

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	"github.com/stretchr/testify/require"
)

const refusedCapReachedMessage = "context_fabric: refused build cap reached"

type abortingLifecycleStore struct {
	fakeRefusalLifecycleStore
	mu          sync.Mutex
	activeEpoch int64
}

func (s *abortingLifecycleStore) AbortBuild(context.Context, string, int64, time.Time) (contextfabric.OrgGraphLifecycle, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return contextfabric.OrgGraphLifecycle{ActiveEpoch: s.activeEpoch, Status: contextfabric.LifecycleStatusServing}, nil
}

func (s *abortingLifecycleStore) setActiveEpoch(epoch int64) {
	s.mu.Lock()
	s.activeEpoch = epoch
	s.mu.Unlock()
}

// countingLifecycleStore also keeps the refused build count durably, as the
// Postgres lifecycle store does.
type countingLifecycleStore struct {
	abortingLifecycleStore
	countMu  sync.Mutex
	versions string
	count    int
}

func (s *countingLifecycleStore) NoteRefusedBuild(_ context.Context, _ string, versions string) (int, bool, error) {
	s.countMu.Lock()
	defer s.countMu.Unlock()
	changed := s.count > 0 && s.versions != versions
	if s.versions != versions {
		s.versions, s.count = versions, 0
	}
	s.count++
	return s.count, changed, nil
}

func (s *countingLifecycleStore) RefusedBuilds(context.Context, string) (string, int, error) {
	s.countMu.Lock()
	defer s.countMu.Unlock()
	return s.versions, s.count, nil
}

func (s *countingLifecycleStore) ReleaseRefusedBuilds(_ context.Context, _ string, versions string) error {
	s.countMu.Lock()
	defer s.countMu.Unlock()
	if s.versions == versions {
		s.versions, s.count = "", 0
	}
	return nil
}

var _ contextfabric.RefusedBuildCounter = (*countingLifecycleStore)(nil)

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) count(message string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return strings.Count(b.buf.String(), `"msg":"`+message)
}

type mutableVersionSource struct {
	mu      sync.Mutex
	version string
}

func (*mutableVersionSource) NextProjectionBatch(context.Context, contextfabric.ProjectionCheckpoint) (contextfabric.ProjectionBatch, bool, error) {
	return contextfabric.ProjectionBatch{}, false, nil
}

func (s *mutableVersionSource) CurrentProjectionSourceVersion() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.version
}

func (s *mutableVersionSource) set(version string) {
	s.mu.Lock()
	s.version = version
	s.mu.Unlock()
}

type capWarnRig struct {
	coordinator *Coordinator
	logs        *syncBuffer
	source      *mutableVersionSource
}

func newCapWarnRig(lifecycle contextfabric.GraphLifecycleStore, maxRefused int) *capWarnRig {
	logs := &syncBuffer{}
	source := &mutableVersionSource{version: "source.v1"}
	return &capWarnRig{
		coordinator: &Coordinator{
			lifecycle:        lifecycle,
			sourceNames:      []string{"source-a"},
			sources:          map[string]contextfabric.ProjectionSource{"source-a": source},
			maxRefusedBuilds: maxRefused,
			refusedBuilds:    make(map[string]*refusedBuildState),
			backoff:          make(map[string]*pairBackoff),
			now:              time.Now,
			logger:           slog.New(slog.NewJSONHandler(logs, nil)),
		},
		logs:   logs,
		source: source,
	}
}

func (r *capWarnRig) refuse(orgID string, n int) {
	for i := 0; i < n; i++ {
		scope := (&tickFreshnessStats{}).beginOrg(context.Background())
		r.coordinator.abortRefusedBuild(scope, orgID, int64(i+1), nil)
	}
}

func TestRefusedBuildCapWarnOncePerVersionSet(t *testing.T) {
	stores := map[string]func() (contextfabric.GraphLifecycleStore, func(int64)){
		"process_count": func() (contextfabric.GraphLifecycleStore, func(int64)) {
			store := &abortingLifecycleStore{}
			return store, store.setActiveEpoch
		},
		"durable_count": func() (contextfabric.GraphLifecycleStore, func(int64)) {
			store := &countingLifecycleStore{}
			return store, store.setActiveEpoch
		},
	}
	for name, newStore := range stores {
		t.Run(name, func(t *testing.T) {
			t.Run("repeated_refusals_past_the_cap_warn_once", func(t *testing.T) {
				store, _ := newStore()
				rig := newCapWarnRig(store, 2)
				rig.refuse("org-a", 7)
				require.Equal(t, 7, rig.logs.count("context_fabric: refused build count for organization"), "the per-build count line stays")
				require.Equal(t, 1, rig.logs.count(refusedCapReachedMessage), "the cap line names the cap once, not once per refused build")
			})

			t.Run("each_organization_warns_once", func(t *testing.T) {
				store, _ := newStore()
				rig := newCapWarnRig(store, 1)
				rig.refuse("org-a", 3)
				rig.refuse("org-b", 3)
				require.Equal(t, 2, rig.logs.count(refusedCapReachedMessage))
			})

			t.Run("a_changed_version_set_warns_again", func(t *testing.T) {
				store, _ := newStore()
				rig := newCapWarnRig(store, 2)
				rig.refuse("org-a", 4)
				rig.source.set("source.v2")
				rig.refuse("org-a", 4)
				require.Equal(t, 2, rig.logs.count(refusedCapReachedMessage))
			})

			t.Run("a_reset_count_warns_again_when_the_cap_is_reached_again", func(t *testing.T) {
				store, _ := newStore()
				rig := newCapWarnRig(store, 2)
				rig.refuse("org-a", 4)
				rig.coordinator.clearRefusedBuilds("org-a")
				if releaser, ok := store.(contextfabric.RefusedBuildCounter); ok {
					versions, _, err := releaser.RefusedBuilds(context.Background(), "org-a")
					require.NoError(t, err)
					require.NoError(t, releaser.ReleaseRefusedBuilds(context.Background(), "org-a", versions))
				}
				rig.refuse("org-a", 4)
				require.Equal(t, 2, rig.logs.count(refusedCapReachedMessage))
			})

			t.Run("a_new_active_epoch_at_a_cap_of_one_warns_again", func(t *testing.T) {
				store, setActive := newStore()
				rig := newCapWarnRig(store, 1)
				rig.refuse("org-a", 3)
				setActive(5)
				rig.refuse("org-a", 3)
				require.Equal(t, 2, rig.logs.count(refusedCapReachedMessage))
			})

			t.Run("concurrent_refusals_warn_once", func(t *testing.T) {
				store, _ := newStore()
				rig := newCapWarnRig(store, 1)
				var wg sync.WaitGroup
				for i := 0; i < 16; i++ {
					wg.Add(1)
					go func() {
						defer wg.Done()
						rig.refuse("org-a", 4)
					}()
				}
				wg.Wait()
				require.Equal(t, 1, rig.logs.count(refusedCapReachedMessage))
			})
		})
	}
}
