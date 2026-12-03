package pginvestigation_test

import (
	"context"
	"testing"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	"github.com/full-chaos/dev-health-acr/internal/storage"
	"github.com/stretchr/testify/require"
)

// A row saved after the commit gate names its gate version on the read, with
// or without a reuse snapshot; a row whose column is NULL names none. A row
// saved without a question hash never matches a reuse lookup.
func TestGetSurfacesTheCommitGateVersionOfAStoredRow(t *testing.T) {
	ctx := context.Background()
	db := newInvestigationTestDatabase(t, ctx)
	store := mustReuseStore(t, db, 0)
	principal := storage.Principal{OrgID: "org-commit-gate-read"}
	timeAxis := contextfabric.TimeAxisKeyFor(contextfabric.TimeContext{Axis: contextfabric.TemporalCurrent})
	absent := contextfabric.SemanticStateAbsent(contextfabric.SemanticStateAbsenceTurnEndedBeforeInterpretation)

	setCheckpointWatermark(t, ctx, db, principal.OrgID, "linear", "wm-1")
	saveWithReuseSnapshot(t, ctx, store, principal, reusableResult("result_gate_with_key", principal.OrgID, "gate with key"))
	require.NoError(t, store.Save(ctx, principal, reusableResult("result_gate_no_key", principal.OrgID, "gate no key"), nil, nil, timeAxis,
		testReuseRetrievalIdentity, testReusePromptVersions, testReuseVersionAuthorities, 0, "", absent))
	preGate := testReuseVersionAuthorities
	preGate.CommitGateVersion = ""
	require.NoError(t, store.Save(ctx, principal, reusableResult("result_pre_gate", principal.OrgID, "pre gate"), nil, nil, timeAxis,
		testReuseRetrievalIdentity, testReusePromptVersions, preGate, 0, "", absent))

	for id, want := range map[string]string{
		"result_gate_with_key": testReuseVersionAuthorities.CommitGateVersion,
		"result_gate_no_key":   testReuseVersionAuthorities.CommitGateVersion,
		"result_pre_gate":      "",
	} {
		stored, err := store.Get(ctx, principal, id)
		require.NoError(t, err, id)
		require.NotEmpty(t, testReuseVersionAuthorities.CommitGateVersion)
		require.Equal(t, want, stored.CommitGateVersion, id)
	}

	key := reuseKeyFor(reusableResult("result_gate_no_key", principal.OrgID, "gate no key"))
	_, found, _, err := store.FindReusable(ctx, principal, key)
	require.NoError(t, err)
	require.False(t, found, "a row saved without a question hash is never reusable, whatever its gate version")
}
