package projectionrun

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	"github.com/stretchr/testify/require"
)

type resettingLifecycleStore struct {
	countingLifecycleStore
	resets int
}

func (s *resettingLifecycleStore) ResetRefusedBuilds(context.Context, string) (int, error) {
	s.countMu.Lock()
	defer s.countMu.Unlock()
	s.resets++
	previous := s.count
	s.versions, s.count = "", 0
	return previous, nil
}

var _ contextfabric.RefusedBuildResetter = (*resettingLifecycleStore)(nil)

func auditRecords(t *testing.T, logs *syncBuffer, message string) []map[string]any {
	t.Helper()
	logs.mu.Lock()
	defer logs.mu.Unlock()
	var records []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(logs.buf.String()), "\n") {
		if line == "" {
			continue
		}
		var record map[string]any
		require.NoError(t, json.Unmarshal([]byte(line), &record))
		if record["msg"] == message {
			records = append(records, record)
		}
	}
	return records
}

func TestOperatorResetRefusedBuilds(t *testing.T) {
	const audit = "context_fabric: refused build count reset by operator"
	ctx := context.Background()

	t.Run("a_capped_organization_reopens_and_the_reset_is_audited", func(t *testing.T) {
		store := &resettingLifecycleStore{}
		rig := newCapWarnRig(store, 2)
		rig.coordinator.orgIDs = []string{"org-a"}
		rig.refuse("org-a", 3)
		scope := (&tickFreshnessStats{}).beginOrg(ctx)
		capped, _ := rig.coordinator.refusedBuildsCapped(scope, "org-a")
		require.True(t, capped, "precondition: the organization is capped")

		previous, err := rig.coordinator.ResetRefusedBuilds(ctx, "org-a", "operator-1")
		require.NoError(t, err)
		require.Equal(t, 3, previous)
		require.Equal(t, 1, store.resets)
		capped, _ = rig.coordinator.refusedBuildsCapped(scope, "org-a")
		require.False(t, capped, "the reset reopens recovery")

		records := auditRecords(t, rig.logs, audit)
		require.Len(t, records, 1)
		require.Equal(t, "INFO", records[0]["level"])
		require.Equal(t, orgIDHash("org-a"), records[0]["org_id_hash"])
		require.Equal(t, float64(3), records[0]["previous_refused_builds"])
		require.Equal(t, float64(2), records[0]["max_refused_builds"])
		require.Equal(t, "operator-1", records[0]["actor"])
		require.NotContains(t, records[0], "org_id", "the audit line carries the organization's hash, not its id")

		rig.refuse("org-a", 2)
		require.Equal(t, 2, rig.logs.count(refusedCapReachedMessage), "the cap Warn fires again once the reset count reaches the cap")
	})

	t.Run("a_reset_without_an_actor_names_it_unknown", func(t *testing.T) {
		rig := newCapWarnRig(&resettingLifecycleStore{}, 2)
		rig.coordinator.orgIDs = []string{"org-a"}
		_, err := rig.coordinator.ResetRefusedBuilds(ctx, "org-a", "  ")
		require.NoError(t, err)
		records := auditRecords(t, rig.logs, audit)
		require.Len(t, records, 1)
		require.Equal(t, "unknown", records[0]["actor"])
		require.Equal(t, float64(0), records[0]["previous_refused_builds"])
	})

	t.Run("an_organization_outside_the_effective_set_is_refused", func(t *testing.T) {
		store := &resettingLifecycleStore{}
		rig := newCapWarnRig(store, 2)
		rig.coordinator.orgIDs = []string{"org-a"}
		_, err := rig.coordinator.ResetRefusedBuilds(ctx, "org-b", "operator-1")
		require.Error(t, err)
		require.Zero(t, store.resets)
		require.Empty(t, auditRecords(t, rig.logs, audit))
	})

	t.Run("a_store_without_a_durable_count_is_refused", func(t *testing.T) {
		rig := newCapWarnRig(&abortingLifecycleStore{}, 2)
		rig.coordinator.orgIDs = []string{"org-a"}
		_, err := rig.coordinator.ResetRefusedBuilds(ctx, "org-a", "operator-1")
		require.Error(t, err)
		require.Empty(t, auditRecords(t, rig.logs, audit))
	})

	t.Run("no_lifecycle_store_is_refused", func(t *testing.T) {
		rig := newCapWarnRig(nil, 2)
		rig.coordinator.orgIDs = []string{"org-a"}
		_, err := rig.coordinator.ResetRefusedBuilds(ctx, "org-a", "operator-1")
		require.Error(t, err)
	})
}
