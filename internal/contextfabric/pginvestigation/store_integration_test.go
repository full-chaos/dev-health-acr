package pginvestigation_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/identity"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/pginvestigation"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/pginvestigation/paritytest"
	contractsv1 "github.com/full-chaos/dev-health-acr/internal/contracts/v1"
	runtimepostgres "github.com/full-chaos/dev-health-acr/internal/runtime/postgres"
	"github.com/full-chaos/dev-health-acr/internal/storage"
	"github.com/stretchr/testify/require"

	migrations "github.com/full-chaos/dev-health-acr/migrations/postgres"
)

// validResult builds a minimal but FULLY VALID InvestigationResult (see
// paritytest.result -- this file needs its own copy since these tests
// exercise context/error-propagation behavior, not save/get parity, and
// live outside the shared table). Save now validates on write (CHAOS-3755
// finding M2), so every fixture in this file must satisfy
// InvestigationResult.Validate() or these tests would fail at the
// validation step before ever reaching the context/timeout behavior they
// actually test.
func validResult(resultID string) contextfabric.InvestigationResult {
	project := contextfabric.SubjectRef{Kind: contextfabric.SubjectProject, CanonicalID: "project-" + resultID, Label: "Project " + resultID}
	built := contextfabric.InvestigationResult{
		SchemaVersion: contextfabric.InvestigationResultSchemaV1,
		ResultID:      resultID,
		RequestID:     "request-" + resultID,
		GeneratedAt:   time.Now().UTC(),
		Status:        contextfabric.InvestigationComplete,
		Question:      "question for " + resultID,
		Interpretation: contextfabric.InterpretedQuestion{
			Shape: contextfabric.ShapeSingleSubject, RequestedJudgment: "status",
			TimeContext:      contextfabric.TimeContext{Axis: contextfabric.TemporalCurrent},
			FactRequirements: []contextfabric.FactRequirement{{Kind: contextfabric.FactStatus}},
		},
		SubjectResolution:   contextfabric.SubjectResolution{Candidates: []contextfabric.SubjectCandidate{}, Committed: []contextfabric.SubjectRef{project}},
		DirectJudgment:      "judgment for " + resultID,
		DeterministicAnswer: "deterministic answer for " + resultID,
		StrongestPressures:  []string{},
		Drivers:             []contextfabric.DriverJudgment{},
		RemainingWork:       []contextfabric.Finding{},
		ReadinessGaps:       []contextfabric.Finding{},
		Paths:               []contextfabric.RelationshipPath{},
		Conflicts:           []contextfabric.Finding{},
		Limitations:         []string{},
		EvidenceRefIDs:      []string{},
		ClaimedFacts:        []contextfabric.ClaimedFact{},
		Coverage:            contextfabric.Coverage{Sources: []contextfabric.SourceObservation{}},
		Versions: contextfabric.VersionSet{
			ServiceVersion: "test", ContractVersion: contextfabric.InvestigationResultSchemaV1, Backend: "test",
			ProjectionVersion: "v1", QueryVersion: "v1", InterpretationVersion: "v1", SynthesisVersion: "v1", CanonicalServiceVersion: "v1", ModelIdentity: "test/model-v1",
		},
		Warnings: []string{},
	}
	// From the PRODUCER, not by hand. The block's `state` is a closed
	// vocabulary whose Go zero value is not a member, so an omitted state
	// is an invalid fixture that reads as a complete one -- and this file's
	// own header already requires every fixture here to satisfy
	// InvestigationResult.Validate().
	built.Completeness = contextfabric.ComputeAnswerCompleteness(built)
	return built
}

func newInvestigationTestDatabase(t *testing.T, ctx context.Context) *sql.DB {
	t.Helper()
	server := sharedPostgresFixture(t)
	db, err := runtimepostgres.Open(ctx, runtimepostgres.Config{DSN: server.dsnFor(server.createDatabase(t, ctx))})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	return db
}

// TestStore_parity runs the shared contextfabric.InvestigationResultStore
// behavior table (save/get roundtrip, org scoping, immutability) against
// Postgres. memoryinvestigation's store_test.go runs the exact same table
// against the in-memory store, so the two implementations cannot silently
// drift apart. All cases share one container/database: every case uses a
// distinct result_id, so a fresh *pginvestigation.Store wrapping the same
// *sql.DB is an independent scope per case without needing per-case
// containers or truncation.
func TestStore_parity(t *testing.T) {
	ctx := context.Background()
	db := newInvestigationTestDatabase(t, ctx)

	paritytest.RunSuite(t,
		func(t *testing.T) contextfabric.InvestigationResultStore {
			store, err := pginvestigation.NewStore(db)
			require.NoError(t, err)
			return store
		},
		func(err error) bool { return errors.Is(err, pginvestigation.ErrNotFound) },
	)
}

// TestStore_citedEvidenceLookup runs the shared citing-result lookup table
// against Postgres, so the JSON path query executes for real.
func TestStore_citedEvidenceLookup(t *testing.T) {
	ctx := context.Background()
	db := newInvestigationTestDatabase(t, ctx)
	paritytest.RunCitedEvidenceSuite(t, func(t *testing.T) contextfabric.InvestigationResultStore {
		store, err := pginvestigation.NewStore(db)
		require.NoError(t, err)
		return store
	})
}

func TestStore_saveAndGetReturnContextCanceledWithoutWrappingAsUnavailable(t *testing.T) {
	ctx := context.Background()
	db := newInvestigationTestDatabase(t, ctx)
	store, err := pginvestigation.NewStore(db)
	require.NoError(t, err)

	cancelled, cancel := context.WithCancel(ctx)
	cancel()

	saveErr := store.Save(cancelled, storage.Principal{OrgID: "org-1"}, validResult("result-cancelled-save"), nil, nil, contextfabric.TimeAxisKeyFor(contextfabric.TimeContext{Axis: contextfabric.TemporalCurrent}), contextfabric.ReuseRetrievalIdentity{}, contextfabric.ReusePromptVersions{}, contextfabric.ReuseVersionAuthorities{}, 0, "", contextfabric.SemanticStateAbsent(contextfabric.SemanticStateAbsenceTurnEndedBeforeInterpretation))
	require.Error(t, saveErr)
	require.True(t, errors.Is(saveErr, context.Canceled), "save error should be context.Canceled, got %v", saveErr)
	require.False(t, errors.Is(saveErr, contextfabric.ErrUnavailable), "a canceled context is not a bounded dependency failure")

	// Seed a row (with a live context) so Get has something to reach for.
	require.NoError(t, store.Save(ctx, storage.Principal{OrgID: "org-1"}, validResult("result-cancelled-get"), nil, nil, contextfabric.TimeAxisKeyFor(contextfabric.TimeContext{Axis: contextfabric.TemporalCurrent}), contextfabric.ReuseRetrievalIdentity{}, contextfabric.ReusePromptVersions{}, contextfabric.ReuseVersionAuthorities{}, 0, "", contextfabric.SemanticStateAbsent(contextfabric.SemanticStateAbsenceTurnEndedBeforeInterpretation)))

	_, getErr := store.Get(cancelled, storage.Principal{OrgID: "org-1"}, "result-cancelled-get")
	require.Error(t, getErr)
	require.True(t, errors.Is(getErr, context.Canceled), "get error should be context.Canceled, got %v", getErr)
	require.False(t, errors.Is(getErr, contextfabric.ErrUnavailable))
}

func TestStore_saveAndGetReturnUnavailableOnDeadlineExceeded(t *testing.T) {
	ctx := context.Background()
	db := newInvestigationTestDatabase(t, ctx)
	store, err := pginvestigation.NewStore(db)
	require.NoError(t, err)
	require.NoError(t, store.Save(ctx, storage.Principal{OrgID: "org-1"}, validResult("result-deadline-seed"), nil, nil, contextfabric.TimeAxisKeyFor(contextfabric.TimeContext{Axis: contextfabric.TemporalCurrent}), contextfabric.ReuseRetrievalIdentity{}, contextfabric.ReusePromptVersions{}, contextfabric.ReuseVersionAuthorities{}, 0, "", contextfabric.SemanticStateAbsent(contextfabric.SemanticStateAbsenceTurnEndedBeforeInterpretation)))

	expired, cancel := context.WithTimeout(ctx, time.Nanosecond)
	defer cancel()
	time.Sleep(time.Millisecond)

	saveErr := store.Save(expired, storage.Principal{OrgID: "org-1"}, validResult("result-deadline-save"), nil, nil, contextfabric.TimeAxisKeyFor(contextfabric.TimeContext{Axis: contextfabric.TemporalCurrent}), contextfabric.ReuseRetrievalIdentity{}, contextfabric.ReusePromptVersions{}, contextfabric.ReuseVersionAuthorities{}, 0, "", contextfabric.SemanticStateAbsent(contextfabric.SemanticStateAbsenceTurnEndedBeforeInterpretation))
	require.Error(t, saveErr)
	require.True(t, errors.Is(saveErr, context.DeadlineExceeded), "save error should be context.DeadlineExceeded, got %v", saveErr)

	_, getErr := store.Get(expired, storage.Principal{OrgID: "org-1"}, "result-deadline-seed")
	require.Error(t, getErr)
	require.True(t, errors.Is(getErr, context.DeadlineExceeded), "get error should be context.DeadlineExceeded, got %v", getErr)
}

func TestStore_getUnknownResultIDIsIndistinguishableFromWrongOrg(t *testing.T) {
	ctx := context.Background()
	db := newInvestigationTestDatabase(t, ctx)
	store, err := pginvestigation.NewStore(db)
	require.NoError(t, err)
	require.NoError(t, store.Save(ctx, storage.Principal{OrgID: "org-1"}, validResult("result-non-enumerating"), nil, nil, contextfabric.TimeAxisKeyFor(contextfabric.TimeContext{Axis: contextfabric.TemporalCurrent}), contextfabric.ReuseRetrievalIdentity{}, contextfabric.ReusePromptVersions{}, contextfabric.ReuseVersionAuthorities{}, 0, "", contextfabric.SemanticStateAbsent(contextfabric.SemanticStateAbsenceTurnEndedBeforeInterpretation)))

	_, wrongOrgErr := store.Get(ctx, storage.Principal{OrgID: "org-2"}, "result-non-enumerating")
	_, unknownIDErr := store.Get(ctx, storage.Principal{OrgID: "org-2"}, "result-does-not-exist")

	require.ErrorIs(t, wrongOrgErr, pginvestigation.ErrNotFound)
	require.ErrorIs(t, unknownIDErr, pginvestigation.ErrNotFound)
	require.Equal(t, unknownIDErr.Error(), wrongOrgErr.Error(), "wrong-org and truly-missing must produce the identical error")
}

func TestStore_saveUnderAnotherOrganizationNeverReadsTheOwnersRow(t *testing.T) {
	ctx := context.Background()
	db := newInvestigationTestDatabase(t, ctx)
	store, err := pginvestigation.NewStore(db)
	require.NoError(t, err)
	owned := validResult("result-owned-by-org-1")
	save := func(org string) error {
		return store.Save(ctx, storage.Principal{OrgID: org}, owned, nil, nil, contextfabric.TimeAxisKeyFor(contextfabric.TimeContext{Axis: contextfabric.TemporalCurrent}), contextfabric.ReuseRetrievalIdentity{}, contextfabric.ReusePromptVersions{}, contextfabric.ReuseVersionAuthorities{}, 0, "", contextfabric.SemanticStateAbsent(contextfabric.SemanticStateAbsenceTurnEndedBeforeInterpretation))
	}
	require.NoError(t, save("org-1"))

	otherErr := save("org-2")

	require.Error(t, otherErr)
	require.NotContains(t, otherErr.Error(), "organization")
	var rows int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM acr.context_fabric_investigation_results WHERE result_id = $1 AND org_id = $2`, "result-owned-by-org-1", "org-2").Scan(&rows))
	require.Zero(t, rows)
	require.NoError(t, save("org-1"), "the owner's byte-identical replay still succeeds")
}

// TestStore_getRejectsStoredResultThatFailsValidation is the M2 Get-guard
// probe (Codex adversarial + delta review, CHAOS-3755) for the production
// store specifically -- memoryinvestigation has its own white-box version
// (store_internal_test.go), but nothing exercised this store's copy of the
// same guard. Save validates on write, so the only way to reach Get's own
// validation is to write a row directly, bypassing Save -- exactly the
// state the guard exists for (a row that reached storage some other way).
func TestStore_getRejectsStoredResultThatFailsValidation(t *testing.T) {
	ctx := context.Background()
	db := newInvestigationTestDatabase(t, ctx)
	store, err := pginvestigation.NewStore(db)
	require.NoError(t, err)

	// Syntactically valid JSON, semantically invalid InvestigationResult:
	// missing schema_version, status, interpretation, coverage, and every
	// required collection. json.Unmarshal cannot catch this -- only
	// InvestigationResult.Validate() can.
	_, err = db.ExecContext(ctx, `
INSERT INTO acr.context_fabric_investigation_results (result_id, org_id, payload, generated_at)
VALUES ($1, $2, $3, $4)`, "result-corrupt-pg", "org-1", []byte(`{"result_id":"result-corrupt-pg","question":"what happened?"}`), time.Now().UTC())
	require.NoError(t, err)

	_, getErr := store.Get(ctx, storage.Principal{OrgID: "org-1"}, "result-corrupt-pg")
	require.Error(t, getErr)
	require.Contains(t, getErr.Error(), "stored investigation result is invalid")
}

// TestStore_getRejectsStoredResultWithExplicitNullDegradedReasons is the P2
// fix (Codex delta review, CHAOS-3755): coverage.degraded_reasons is
// omitempty in Go and optional (not `null`) in the JSON Schema -- an
// explicit `null` collapses to the same Go nil slice an omitted field
// would decode to, so it must be caught on the raw stored bytes, not after
// json.Unmarshal has already erased the distinction. The row is planted
// with a direct INSERT (bypassing Save, which never produces explicit
// null through its own marshal path) to reach the state this guards
// against: a row written by some other path.
func TestStore_getRejectsStoredResultWithExplicitNullDegradedReasons(t *testing.T) {
	ctx := context.Background()
	db := newInvestigationTestDatabase(t, ctx)
	store, err := pginvestigation.NewStore(db)
	require.NoError(t, err)

	valid := validResult("result-explicit-null")
	encoded, err := json.Marshal(valid)
	require.NoError(t, err)
	tainted := bytes.Replace(encoded, []byte(`"sources":[]`), []byte(`"sources":[],"degraded_reasons":null`), 1)
	require.NotEqual(t, string(encoded), string(tainted), "test setup: expected substring not found in fixture JSON")

	_, err = db.ExecContext(ctx, `
INSERT INTO acr.context_fabric_investigation_results (result_id, org_id, payload, generated_at)
VALUES ($1, $2, $3, $4)`, valid.ResultID, "org-1", tainted, valid.GeneratedAt)
	require.NoError(t, err)

	_, getErr := store.Get(ctx, storage.Principal{OrgID: "org-1"}, valid.ResultID)
	require.Error(t, getErr)
	require.Contains(t, getErr.Error(), "degraded_reasons")
	require.Contains(t, getErr.Error(), "null")
}

// TestStore_explicitNullDegradedReasonsParity runs the SHARED explicit-null
// table against Postgres. pginvestigation and memoryinvestigation each
// carry their own copy of the raw-bytes check; this table is what stops
// the two from drifting apart.
func TestStore_explicitNullDegradedReasonsParity(t *testing.T) {
	ctx := context.Background()
	db := newInvestigationTestDatabase(t, ctx)

	paritytest.RunExplicitNullDegradedReasonsSuite(t, func(t *testing.T) (contextfabric.InvestigationResultStore, paritytest.RawSeed) {
		store, err := pginvestigation.NewStore(db)
		require.NoError(t, err)
		return store, func(t *testing.T, orgID, resultID string, payload []byte) {
			t.Helper()
			_, execErr := db.ExecContext(ctx, `
INSERT INTO acr.context_fabric_investigation_results (result_id, org_id, payload, generated_at)
VALUES ($1, $2, $3, $4)`, resultID, orgID, payload, time.Date(2026, 1, 15, 9, 30, 0, 0, time.UTC))
			require.NoError(t, execErr)
		}
	})
}

// TestStore_semanticStateCap runs the shared byte-cap cells against REAL
// Postgres: 65,535 and 65,536 bytes round-trip whole through jsonb, 65,537 is
// refused before any SQL runs and leaves no row.
func TestStore_semanticStateExtensionReplay(t *testing.T) {
	ctx := context.Background()
	db := newInvestigationTestDatabase(t, ctx)
	paritytest.RunSemanticStateExtensionReplaySuite(t,
		func(t *testing.T) contextfabric.InvestigationResultStore {
			store, err := pginvestigation.NewStore(db)
			require.NoError(t, err)
			return store
		},
		func(err error) bool { return errors.Is(err, pginvestigation.ErrNotFound) },
	)
}

func TestStore_semanticStateCap(t *testing.T) {
	ctx := context.Background()
	db := newInvestigationTestDatabase(t, ctx)
	paritytest.RunSemanticStateCapSuite(t,
		func(t *testing.T) contextfabric.InvestigationResultStore {
			store, err := pginvestigation.NewStore(db)
			require.NoError(t, err)
			return store
		},
		func(err error) bool { return errors.Is(err, pginvestigation.ErrNotFound) },
	)
}

// TestStore_semanticStateReadParity runs the SHARED semantic-snapshot read
// table against REAL Postgres, seeding the jsonb column directly.
func TestStore_semanticStateReadParity(t *testing.T) {
	ctx := context.Background()
	db := newInvestigationTestDatabase(t, ctx)
	paritytest.RunSemanticStateReadSuite(t, func(t *testing.T) (contextfabric.InvestigationResultStore, paritytest.SemanticSeed) {
		store, err := pginvestigation.NewStore(db)
		require.NoError(t, err)
		return store, func(t *testing.T, orgID, resultID string, payload, semanticState []byte) {
			t.Helper()
			_, execErr := db.ExecContext(ctx, `
INSERT INTO acr.context_fabric_investigation_results (result_id, org_id, payload, generated_at, semantic_state)
VALUES ($1, $2, $3, $4, $5::jsonb)`, resultID, orgID, payload, time.Date(2026, 1, 15, 9, 30, 0, 0, time.UTC), string(semanticState))
			require.NoError(t, execErr)
		}
	})
}

// TestStore_questionWindowRedemption runs the threaded and the unthreaded
// window redemption through the real engine against REAL Postgres: both are
// served under the confirmed window, alike.
func TestStore_questionWindowRedemption(t *testing.T) {
	ctx := context.Background()
	db := newInvestigationTestDatabase(t, ctx)
	runs := paritytest.RunQuestionWindowRedemptionSuite(t, func(t *testing.T) contextfabric.InvestigationResultStore {
		store, err := pginvestigation.NewStore(db)
		require.NoError(t, err)
		return store
	})
	paritytest.AssertQuestionWindowRedemptionParity(t, runs, true)
}

// TestStore_substitutionParentRead runs the SHARED parent-read domain for the
// subject-substitution guard through the real engine against REAL Postgres,
// seeding the parent row and its jsonb snapshot directly (NULL for absent).
func TestStore_substitutionParentRead(t *testing.T) {
	ctx := context.Background()
	db := newInvestigationTestDatabase(t, ctx)
	paritytest.RunSubstitutionParentReadSuite(t, func(t *testing.T) (contextfabric.InvestigationResultStore, paritytest.SemanticSeed) {
		store, err := pginvestigation.NewStore(db)
		require.NoError(t, err)
		return store, func(t *testing.T, orgID, resultID string, payload, semanticState []byte) {
			t.Helper()
			column := sql.NullString{String: string(semanticState), Valid: len(semanticState) > 0}
			_, execErr := db.ExecContext(ctx, `
INSERT INTO acr.context_fabric_investigation_results (result_id, org_id, payload, generated_at, semantic_state)
VALUES ($1, $2, $3, $4, $5::jsonb)`, resultID, orgID, payload, time.Date(2026, 1, 15, 9, 30, 0, 0, time.UTC), column)
			require.NoError(t, execErr)
		}
	})
}

// TestStore_carriedParentChain runs the SHARED carried-parent chain domain
// against REAL Postgres: every chain is built by the real engine over this
// store, and every receipt state is re-seeded as a raw row (the snapshot
// column NULL for an absent one).
func TestStore_carriedParentChain(t *testing.T) {
	ctx := context.Background()
	db := newInvestigationTestDatabase(t, ctx)
	paritytest.RunCarriedParentChainSuite(t, func(t *testing.T) (contextfabric.InvestigationResultStore, paritytest.SemanticSeed) {
		store, err := pginvestigation.NewStore(db)
		require.NoError(t, err)
		return store, func(t *testing.T, orgID, resultID string, payload, semanticState []byte) {
			t.Helper()
			column := sql.NullString{String: string(semanticState), Valid: len(semanticState) > 0}
			_, execErr := db.ExecContext(ctx, `DELETE FROM acr.context_fabric_investigation_results WHERE result_id = $1 AND org_id = $2`, resultID, orgID)
			require.NoError(t, execErr)
			_, execErr = db.ExecContext(ctx, `
INSERT INTO acr.context_fabric_investigation_results (result_id, org_id, payload, generated_at, semantic_state)
VALUES ($1, $2, $3, $4, $5::jsonb)`, resultID, orgID, payload, time.Date(2026, 1, 15, 9, 30, 0, 0, time.UTC), column)
			require.NoError(t, execErr)
		}
	})
}

// TestStore_FindReusableReturnsSemanticTupleCensusRoundTrip proves the reuse
// lookup carries the same decoded semantic snapshot as Get through REAL
// Postgres. The tuple branch must receive the census beside the payload; it
// cannot reconstruct one from public result fields.
func TestStore_FindReusableReturnsSemanticTupleCensusRoundTrip(t *testing.T) {
	ctx := context.Background()
	db := newInvestigationTestDatabase(t, ctx)
	principal := storage.Principal{OrgID: "org-reuse-semantic-tuple", RepositoryScopes: []string{"acme/api"}}
	setCheckpointWatermark(t, ctx, db, principal.OrgID, "linear", "wm-1")
	store := mustReuseStore(t, db, time.Hour)
	result := reusableResult("result-reuse-semantic-tuple", principal.OrgID, "What work items remain in Project Alpha?")
	state := persistedWorkItemTupleSemanticState(t, principal, []string{"acme/api"})

	snapshot, err := store.SnapshotSourceWatermarks(ctx, principal.OrgID)
	require.NoError(t, err)
	epoch, err := store.SnapshotRebuildEpoch(ctx, principal.OrgID)
	require.NoError(t, err)
	require.NoError(t, store.Save(ctx, principal, result, snapshot, &epoch,
		contextfabric.TimeAxisKeyFor(result.Interpretation.TimeContext), testReuseRetrievalIdentity,
		testReusePromptVersions, testReuseVersionAuthorities, 0, "", contextfabric.SemanticStateOf(state)))

	// jsonb reorders object keys. An identical semantic census must still be
	// an idempotent replay after that real storage round trip.
	require.NoError(t, store.Save(ctx, principal, result, snapshot, &epoch,
		contextfabric.TimeAxisKeyFor(result.Interpretation.TimeContext), testReuseRetrievalIdentity,
		testReusePromptVersions, testReuseVersionAuthorities, 0, "", contextfabric.SemanticStateOf(state)))

	found, ok, reason, err := store.FindReusable(ctx, principal, reuseKeyFor(result))
	require.NoError(t, err)
	require.True(t, ok)
	require.Empty(t, reason)
	require.Equal(t, result.ResultID, found.Result.ResultID)
	require.Equal(t, contextfabric.SemanticStateReadAvailable, found.SemanticStateRead)
	require.NotNil(t, found.SemanticState)
	require.Equal(t, contextfabric.WorkItemTupleCensusReadAvailable, contextfabric.ValidateWorkItemTupleCensus(found.SemanticState.WorkItemCensus))
	require.Equal(t, state.WorkItemCensus.Version, found.SemanticState.WorkItemCensus.Version)
	require.Equal(t, state.WorkItemCensus.State, found.SemanticState.WorkItemCensus.State)
	require.Equal(t, state.WorkItemCensus.Value, found.SemanticState.WorkItemCensus.Value)
	require.Equal(t, state.WorkItemCensus.Retained, found.SemanticState.WorkItemCensus.Retained)
	require.Equal(t, state.WorkItemCensus.RequestedRepositoryScope, found.SemanticState.WorkItemCensus.RequestedRepositoryScope)
	require.Equal(t, state.WorkItemCensus.AuthorizationDigest, found.SemanticState.WorkItemCensus.AuthorizationDigest)
}

// TestStore_EngineReuseGateServesPersistedWorkItemTuple proves the complete
// tuple reuse slice against real Postgres: Engine.Investigate obtains the
// semantic census from Store.FindReusable, rechecks the live anchor and the
// bounded S1 membership result, then serves the stored payload without a new
// interpretation, graph discovery, fact read, or synthesis.
func TestStore_EngineReuseGateServesPersistedWorkItemTuple(t *testing.T) {
	ctx := context.Background()
	db := newInvestigationTestDatabase(t, ctx)
	principal := storage.Principal{OrgID: "org-engine-tuple-reuse", RepositoryScopes: []string{"acme/api"}}
	setCheckpointWatermark(t, ctx, db, principal.OrgID, "linear", "wm-1")
	store := mustReuseStore(t, db, time.Hour)

	result, memberID := reusableWorkItemTupleResult(t, "result-engine-tuple-reuse", "What work items remain in Project Alpha?")
	require.Len(t, result.ClaimedFacts, 2)
	require.Equal(t, contextfabric.FactStatus, result.ClaimedFacts[0].Kind)
	require.Equal(t, "status", result.ClaimedFacts[0].Field)
	require.Equal(t, memberID, result.ClaimedFacts[0].Subject.CanonicalID)
	require.NotNil(t, result.ClaimedFacts[0].Value.String)
	require.Equal(t, "open", *result.ClaimedFacts[0].Value.String)
	require.Equal(t, contextfabric.FactWork, result.ClaimedFacts[1].Kind)
	require.Equal(t, "title", result.ClaimedFacts[1].Field)
	require.Equal(t, memberID, result.ClaimedFacts[1].Subject.CanonicalID)
	require.NotNil(t, result.ClaimedFacts[1].Value.String)
	require.Equal(t, "Implement the thing", *result.ClaimedFacts[1].Value.String)
	state := persistedWorkItemTupleSemanticState(t, principal, []string{"acme/api"})
	snapshot, err := store.SnapshotSourceWatermarks(ctx, principal.OrgID)
	require.NoError(t, err)
	epoch, err := store.SnapshotRebuildEpoch(ctx, principal.OrgID)
	require.NoError(t, err)
	const graphEpoch int64 = 7
	// The principal is repository-restricted, so the engine saves its rows
	// under the grant-scoped axis key (CHAOS-7127); the row stands in for
	// one this principal's own earlier turn saved.
	require.NoError(t, store.Save(ctx, principal, result, snapshot, &epoch,
		contextfabric.GrantScopedTimeAxisKey(principal, contextfabric.TimeAxisKeyFor(result.Interpretation.TimeContext)), testReuseRetrievalIdentity,
		testReusePromptVersions, testReuseVersionAuthorities, graphEpoch, "", contextfabric.SemanticStateOf(state)))

	var interpretCalls, factCalls, synthesizeCalls, anchorCalls, membershipCalls int
	graph := &engineTupleReuseGraph{binding: contextfabric.ResolvedGraphBinding{GraphKey: "tuple-reuse", Epoch: graphEpoch}}
	gate, err := contextfabric.NewWorkItemMembershipGate(1, 0)
	require.NoError(t, err)
	membership := engineTupleMembership(func(callCtx context.Context, gotPrincipal storage.Principal, input contextfabric.WorkItemMembershipRequest) (*contextfabric.WorkItemMembershipLease, contextfabric.WorkItemMembershipResult, error) {
		membershipCalls++
		require.Equal(t, principal, gotPrincipal)
		require.Equal(t, []string{"acme/api"}, input.RequestedRepositoryScope)
		require.Equal(t, "project-1", input.Anchor.Subject.CanonicalID)
		lease, acquireErr := gate.Acquire(callCtx)
		return lease, contextfabric.WorkItemMembershipResult{
			Members: []contextfabric.WorkItemMembershipMember{{CanonicalID: memberID}},
			Census: contextfabric.WorkItemMembershipCensus{
				State: contextfabric.WorkItemMembershipCensusExact, PopulationMeasured: true,
				AuthorizedPopulation: 1, ServedMembers: 1,
			},
		}, acquireErr
	})
	engine, err := contextfabric.NewEngine(contextfabric.EngineDependencies{
		Interpreter: engineTupleReuseInterpreter{calls: &interpretCalls},
		Graph:       graph,
		Facts:       engineTupleReuseFacts{calls: &factCalls},
		Synthesizer: engineTupleReuseSynthesizer{calls: &synthesizeCalls},
		Results:     store,
		ReuseGate:   store,
		CandidateVerifier: func(_ context.Context, gotPrincipal storage.Principal, scope contextfabric.RequestedScope, binding contextfabric.ResolvedGraphBinding, kind contextfabric.SubjectKind, canonicalID string) (bool, contextfabric.CandidateVerificationReason) {
			anchorCalls++
			require.Equal(t, principal, gotPrincipal)
			require.Equal(t, []string{"acme/api"}, scope.RepositorySlugs)
			require.Equal(t, graphEpoch, binding.Epoch)
			require.Equal(t, contextfabric.SubjectProject, kind)
			require.Equal(t, "project-1", canonicalID)
			return true, contextfabric.CandidateVerificationValid
		},
		WorkItemMembership: membership,
	}, contextfabric.EngineOptions{
		ServiceVersion:          "tuple-reuse-test",
		Now:                     time.Now,
		NewResultID:             func() string { return "result-unused-tuple-reuse" },
		ReuseProjectionVersion:  result.Versions.ProjectionVersion,
		ReuseModelIdentities:    []string{result.Versions.ModelIdentity},
		ReuseRetrievalIdentity:  testReuseRetrievalIdentity,
		ReusePromptVersions:     testReusePromptVersions,
		ReuseVersionAuthorities: testReuseVersionAuthorities,
	})
	require.NoError(t, err)

	request := contextfabric.InvestigationRequest{
		SchemaVersion: contextfabric.InvestigationRequestSchemaV1,
		RequestID:     "request-engine-tuple-reuse",
		Question:      result.Question,
		RequestedScope: contextfabric.RequestedScope{
			RepositorySlugs: []string{"acme/api"},
			ProjectIDs:      []string{"project-1"},
			TeamIDs:         []string{"team-a"},
		},
		TimeContext: contextfabric.TimeContext{Axis: contextfabric.TemporalCurrent},
		Options: contextfabric.InvestigationOptions{
			MaxSubjectCandidates: 10, MaxCohortMembers: 50, MaxRelationshipPaths: 50,
			MaxDrivers: 10, MaxEvidenceRefs: 100, MaxSerializedBytes: 1 << 20, AllowClarification: true,
		},
		Consumer: contextfabric.ConsumerInfo{Name: "context-fabric-workbench", Version: "0.1.0", Surface: "workbench"},
	}

	served, err := engine.Investigate(ctx, principal, request)
	require.NoError(t, err)
	require.True(t, served.Reused)
	require.Equal(t, result.ResultID, served.ResultID)
	require.Equal(t, result.ClaimedFacts, served.ClaimedFacts, "a tuple reuse hit must preserve each retained member's stored status and title claims")
	require.Equal(t, 1, anchorCalls)
	require.Equal(t, 1, membershipCalls)
	require.Equal(t, 0, interpretCalls)
	require.Equal(t, 0, graph.resolveSubjectsCalls)
	require.Equal(t, 0, graph.discoverContextCalls)
	require.Equal(t, 0, factCalls)
	require.Equal(t, 0, synthesizeCalls)
	require.Equal(t, 0, gate.Stats().InFlight, "Engine must release the S1 lease when direct Investigate returns")
}

func reusableWorkItemTupleResult(t testing.TB, resultID, question string) (contextfabric.InvestigationResult, string) {
	t.Helper()
	result := reusableResult(resultID, "", question)
	anchor := contextfabric.SubjectRef{Kind: contextfabric.SubjectProject, CanonicalID: "project-1", Label: "Project Alpha"}
	memberID, omitted, err := identity.Derive(identity.KindWorkItem, []string{"repo-1", "work-1"}, nil)
	if err != nil {
		t.Fatalf("derive work-item identity: %v", err)
	}
	if omitted {
		t.Fatal("derive work-item identity unexpectedly omitted fixture")
	}
	member := contextfabric.SubjectRef{Kind: contextfabric.SubjectWorkItem, CanonicalID: memberID, Label: "Work item"}
	evidence := contractsv1.EvidenceRefID(contractsv1.ContextFabricEvidenceEntityWorkItem, "repo-1:work-1")
	status, title := "open", "Implement the thing"
	result.SubjectResolution = contextfabric.SubjectResolution{
		Candidates: []contextfabric.SubjectCandidate{{ReceiptID: "receipt-1", Subject: anchor, State: contextfabric.ResolutionCommitted, MatchReasons: []string{"exact"}}},
		Committed:  []contextfabric.SubjectRef{anchor},
	}
	result.Cohort = &contextfabric.Cohort{
		Kind:      contextfabric.SubjectWorkItem,
		Rationale: "Project Alpha work-item members",
		Complete:  true,
		Members: []contextfabric.CohortMember{{
			Subject: member, Rank: 1, InclusionReasons: []string{"project_membership"}, EvidenceRefIDs: []string{evidence},
		}},
	}
	result.EvidenceRefIDs = []string{evidence}
	result.EvidenceRefLabels = map[string]string{evidence: "work item"}
	result.ClaimedFacts = []contextfabric.ClaimedFact{
		{ClaimID: "claim-status", Kind: contextfabric.FactStatus, Subject: member, Field: "status", Value: contextfabric.ScalarValue{String: &status}},
		{ClaimID: "claim-title", Kind: contextfabric.FactWork, Subject: member, Field: "title", Value: contextfabric.ScalarValue{String: &title}},
	}
	result.Completeness = contextfabric.ComputeAnswerCompleteness(result)
	require.NoError(t, contextfabric.ValidateResult(result))
	require.NoError(t, contextfabric.ValidateWorkItemTuplePayload(result, storage.Principal{OrgID: "org-engine-tuple-reuse"}))
	return result, memberID
}

type engineTupleMembership func(context.Context, storage.Principal, contextfabric.WorkItemMembershipRequest) (*contextfabric.WorkItemMembershipLease, contextfabric.WorkItemMembershipResult, error)

func (f engineTupleMembership) BeginWorkItemMembership(ctx context.Context, principal storage.Principal, request contextfabric.WorkItemMembershipRequest) (*contextfabric.WorkItemMembershipLease, contextfabric.WorkItemMembershipResult, error) {
	return f(ctx, principal, request)
}

type engineTupleReuseInterpreter struct{ calls *int }

func (i engineTupleReuseInterpreter) Interpret(context.Context, storage.Principal, contextfabric.InvestigationRequest) (contextfabric.InterpretedQuestion, contextfabric.QuestionFamilyOutcome, error) {
	*i.calls++
	return contextfabric.InterpretedQuestion{}, contextfabric.QuestionFamilyOutcome{}, errors.New("unexpected interpreter call")
}

type engineTupleReuseGraph struct {
	binding              contextfabric.ResolvedGraphBinding
	resolveSubjectsCalls int
	discoverContextCalls int
}

// AuthorizeStoredSubjects: this fixture's graph holds every stored subject
// under the test principal's grant.
func (g *engineTupleReuseGraph) AuthorizeStoredSubjects(_ context.Context, _ storage.Principal, _ contextfabric.ResolvedGraphBinding, subjects []contextfabric.SubjectRef) ([]contextfabric.StoredSubjectOutcome, error) {
	out := make([]contextfabric.StoredSubjectOutcome, len(subjects))
	for index := range out {
		out[index] = contextfabric.StoredSubjectAdmitted
	}
	return out, nil
}

func (g *engineTupleReuseGraph) ResolveInvestigationBinding(context.Context, storage.Principal) (contextfabric.ResolvedGraphBinding, error) {
	return g.binding, nil
}

func (g *engineTupleReuseGraph) ResolveSubjects(context.Context, storage.Principal, contextfabric.InvestigationRequest, contextfabric.InterpretedQuestion, contextfabric.ResolvedGraphBinding, *contextfabric.ConfirmedExpectedKind, *contextfabric.ConfirmedAnchorSelection, *contextfabric.QuestionFrame, contextfabric.SubjectKind) (contextfabric.SubjectResolution, contextfabric.StructureOfferMaterial, contextfabric.CommitBasisSet, contextfabric.CommitDecisionDigestSet, error) {
	g.resolveSubjectsCalls++
	return contextfabric.SubjectResolution{}, contextfabric.StructureOfferMaterial{}, nil, nil, errors.New("unexpected resolve subjects call")
}

func (g *engineTupleReuseGraph) DiscoverContext(context.Context, storage.Principal, contextfabric.GraphDiscoveryRequest) (contextfabric.GraphContext, error) {
	g.discoverContextCalls++
	return contextfabric.GraphContext{}, errors.New("unexpected discover context call")
}

type engineTupleReuseFacts struct{ calls *int }

func (f engineTupleReuseFacts) ReadFacts(context.Context, storage.Principal, contextfabric.CanonicalFactRequest) (contextfabric.CanonicalFactBundle, error) {
	*f.calls++
	return contextfabric.CanonicalFactBundle{}, errors.New("unexpected fact read")
}

type engineTupleReuseSynthesizer struct{ calls *int }

func (s engineTupleReuseSynthesizer) Synthesize(context.Context, storage.Principal, contextfabric.SynthesisInput) (contextfabric.InvestigationResult, error) {
	*s.calls++
	return contextfabric.InvestigationResult{}, errors.New("unexpected synthesis")
}

func persistedWorkItemTupleSemanticState(t testing.TB, principal storage.Principal, requestedScope []string) *contextfabric.PersistedSemanticState {
	t.Helper()
	validation := contextfabric.ValidateFrame(contextfabric.QuestionFrame{
		Goals: []contextfabric.InvestigationGoal{contextfabric.GoalAssessState},
		SubjectExpression: contextfabric.SubjectExpression{
			Kind: contextfabric.SubjectExpressionChildrenOfScope,
			Scoped: &contextfabric.ScopedSetExpression{
				AnchorTerms: []string{"Project Alpha"},
				MemberKind:  contextfabric.SubjectWorkItem,
			},
		},
		Temporal: contextfabric.TemporalIntentCurrent,
	}, []contextfabric.AnswerObligation{contextfabric.ObligationState}, contextfabric.ShapeDiscoveredCohort)
	if validation.Outcome != contextfabric.FrameValidationOutcomeValid {
		t.Fatalf("tuple semantic-state fixture frame invalid: %v", validation.Failure)
	}
	frame := validation.Frame
	digest, err := contextfabric.WorkItemAuthorizationDigest(principal, requestedScope)
	if err != nil {
		t.Fatalf("WorkItemAuthorizationDigest() error = %v", err)
	}
	state := contextfabric.BuildSemanticState(contextfabric.SemanticStateInput{
		Outcome: contextfabric.QuestionFamilyOutcome{
			Family:             contextfabric.QuestionFamilyScopedCohortStatus,
			Source:             contextfabric.QuestionFamilySourceModel,
			Frame:              &frame,
			Gate:               contextfabric.DecideFrameGate(validation, true),
			WinningSampleIndex: 0,
			WinningSample: contextfabric.FamilySample{
				ModelFamily:     contextfabric.QuestionFamilyScopedCohortStatus,
				ScopeAnchorKind: contextfabric.SubjectProject,
				ScopeAnchorTerm: "Project Alpha",
			},
		},
		EmittedShape:  contextfabric.ShapeDiscoveredCohort,
		FamilyVersion: contextfabric.QuestionFamilyTableVersion,
	})
	state.WorkItemCensus = &contextfabric.WorkItemTupleCensus{
		Version:                  contextfabric.WorkItemTupleCensusVersion,
		State:                    contextfabric.WorkItemMembershipCensusExact,
		Value:                    1,
		Retained:                 1,
		RequestedRepositoryScope: append([]string{}, requestedScope...),
		AuthorizationDigest:      digest,
	}
	if _, err := contextfabric.EncodeSemanticState(state); err != nil {
		t.Fatalf("tuple semantic-state fixture invalid: %v", err)
	}
	return state
}

// TestStore_semanticStateIsInsertedWithThePayloadOrNotAtAll pins atomicity on
// REAL Postgres. A claim-bearing result that LOSES its supersession claim
// rolls back its insert, snapshot included; the winner's row keeps its own
// snapshot; and no path attaches a snapshot to an existing row afterwards --
// a later Save of the same id with a snapshot is refused as a conflict and the
// stored column is still exactly what the first insert wrote.
func TestStore_semanticStateIsInsertedWithThePayloadOrNotAtAll(t *testing.T) {
	ctx := context.Background()
	db := newInvestigationTestDatabase(t, ctx)
	store, err := pginvestigation.NewStore(db)
	require.NoError(t, err)
	principal := storage.Principal{OrgID: "org-semantic-atomic"}
	winnerState := paritytest.SemanticStateFixture(contextfabric.SubjectTeam, contextfabric.SubjectRepository)
	loserState := paritytest.SemanticStateFixture(contextfabric.SubjectProject, contextfabric.SubjectRepository)

	winner := resultWithConfirmedStructure("result-semantic-atomic-winner", "expected_kind", "result-prior-semantic-atomic", "kindr_atomicwinner01")
	require.NoError(t, store.Save(ctx, principal, winner, nil, nil, "unkeyed", contextfabric.ReuseRetrievalIdentity{}, contextfabric.ReusePromptVersions{}, contextfabric.ReuseVersionAuthorities{}, 0, "", contextfabric.SemanticStateOf(winnerState)))
	loser := resultWithConfirmedStructure("result-semantic-atomic-loser1", "expected_kind", "result-prior-semantic-atomic", "kindr_atomicloser001")
	loseErr := store.Save(ctx, principal, loser, nil, nil, "unkeyed", contextfabric.ReuseRetrievalIdentity{}, contextfabric.ReusePromptVersions{}, contextfabric.ReuseVersionAuthorities{}, 0, "", contextfabric.SemanticStateOf(loserState))
	var superseded *contextfabric.ErrStructureOfferSuperseded
	require.ErrorAs(t, loseErr, &superseded)

	var rows int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM acr.context_fabric_investigation_results WHERE result_id = $1`, loser.ResultID).Scan(&rows))
	require.Zero(t, rows, "the losing insert, snapshot and all, must have rolled back")

	stored, err := store.Get(ctx, principal, winner.ResultID)
	require.NoError(t, err)
	require.Equal(t, contextfabric.SemanticStateReadAvailable, stored.SemanticStateRead)
	require.True(t, contextfabric.SemanticStatesEqual(stored.SemanticState, winnerState), "the winner keeps exactly its own snapshot")

	// No attach-later path: an ABSENT row cannot gain a snapshot by a later
	// Save of the same payload.
	plain := validResult("result-semantic-atomic-plain1")
	require.NoError(t, store.Save(ctx, principal, plain, nil, nil, "unkeyed", contextfabric.ReuseRetrievalIdentity{}, contextfabric.ReusePromptVersions{}, contextfabric.ReuseVersionAuthorities{}, 0, "", contextfabric.SemanticStateAbsent(contextfabric.SemanticStateAbsenceTurnEndedBeforeInterpretation)))
	attachErr := store.Save(ctx, principal, plain, nil, nil, "unkeyed", contextfabric.ReuseRetrievalIdentity{}, contextfabric.ReusePromptVersions{}, contextfabric.ReuseVersionAuthorities{}, 0, "", contextfabric.SemanticStateOf(winnerState))
	require.ErrorIs(t, attachErr, contextfabric.ErrSemanticStateReplayConflict)
	var column sql.NullString
	require.NoError(t, db.QueryRowContext(ctx, `SELECT semantic_state::text FROM acr.context_fabric_investigation_results WHERE result_id = $1`, plain.ResultID).Scan(&column))
	require.False(t, column.Valid, "the column is still NULL: nothing attached a snapshot after the insert")
	t.Logf("loser_rows=%d winner_read=%s attach_err=%v column_null=%v", rows, stored.SemanticStateRead, attachErr, !column.Valid)
}

// resultWithConfirmedStructure builds a FULLY VALID InvestigationResult
// (validResult's own contract) additionally carrying one applied,
// receipt-sourced ConfirmedStructure entry for member -- CHAOS-3927 P4's
// own claim-bearing fixture. priorResultID/receiptID must each satisfy
// ContextFabricConfirmedStructureEntry.Validate()'s 8..256 char bound.
func resultWithConfirmedStructure(resultID string, member contextfabric.StructureNeedKind, priorResultID, receiptID string) contextfabric.InvestigationResult {
	result := validResult(resultID)
	result.ConfirmedStructure = []contextfabric.ConfirmedStructureEntry{
		{
			Member: member, AppliedValue: "pull_request", Source: "receipt",
			PriorResultID: priorResultID, ReceiptID: receiptID,
			Provenance: "clarification_confirmed", Disposition: "applied",
		},
	}
	return result
}

// TestStore_structureSupersessionClaims is CHAOS-3927 P4's own acceptance
// pin for the atomicity guarantee ErrStructureOfferSuperseded's doc
// comment describes: two Saves redeeming the SAME (org, prior_result_id,
// member) tuple under DIFFERENT result_ids -- the second must lose,
// atomically, with neither its result nor its claim persisted, while the
// first result and its claim remain completely intact.
// CHAOS-4003: table-ified over member -- expected_kind (the pre-existing
// pin) AND window (the member that ticket closed the staleness hole for),
// sharing ONE store/database instance across both t.Run subtests so the
// SAME assertions also prove the two members' claims are independent of
// each other in the REAL Postgres CHECK-constrained table (0023's own
// member vocabulary CHECK already listed 'window' -- this is the proof the
// Go write path actually exercises that value, not just that the
// constraint would permit it).
// CHAOS-4333: table-ified again over subject_candidate -- CHAOS-4012 added
// it as a 5th StructureNeedKind, but nothing widened this table's CHECK
// (migration 0023) to match until migration 0033. This subtest is the
// same class of pin CHAOS-4003 added for 'window': it fails the same way
// (a raw ck_acr_cf_structure_supersession_member_vocabulary violation,
// sanitized into contextfabric.ErrUnavailable by Store.Save) without 0033
// applied, confirmed live 2026-08-26 on the kiac acr-pilot cluster.
func TestStore_structureSupersessionClaims(t *testing.T) {
	ctx := context.Background()
	db := newInvestigationTestDatabase(t, ctx)
	store, err := pginvestigation.NewStore(db)
	require.NoError(t, err)

	principal := storage.Principal{OrgID: "org-supersession"}

	for _, member := range []contextfabric.StructureNeedKind{"expected_kind", "window", "subject_candidate"} {
		t.Run(string(member), func(t *testing.T) {
			priorResultID := "result-prior-structure-offer-" + string(member)

			// Before any Save, nothing is claimed.
			superseded, err := store.IsStructureSuperseded(ctx, principal.OrgID, priorResultID, member)
			require.NoError(t, err)
			require.False(t, superseded, "IsStructureSuperseded before any Save must be false")

			winner := resultWithConfirmedStructure("result-supersession-winner-"+string(member), member, priorResultID, "kindr_winner00000001")
			require.NoError(t, store.Save(ctx, principal, winner, nil, nil, "unkeyed", contextfabric.ReuseRetrievalIdentity{}, contextfabric.ReusePromptVersions{}, contextfabric.ReuseVersionAuthorities{}, 0, "", contextfabric.SemanticStateAbsent(contextfabric.SemanticStateAbsenceTurnEndedBeforeInterpretation)))

			superseded, err = store.IsStructureSuperseded(ctx, principal.OrgID, priorResultID, member)
			require.NoError(t, err)
			require.True(t, superseded, "IsStructureSuperseded after the winning Save must be true")

			loser := resultWithConfirmedStructure("result-supersession-loser-"+string(member), member, priorResultID, "kindr_loser000000001")
			saveErr := store.Save(ctx, principal, loser, nil, nil, "unkeyed", contextfabric.ReuseRetrievalIdentity{}, contextfabric.ReusePromptVersions{}, contextfabric.ReuseVersionAuthorities{}, 0, "", contextfabric.SemanticStateAbsent(contextfabric.SemanticStateAbsenceTurnEndedBeforeInterpretation))
			require.Error(t, saveErr, "a second Save redeeming the SAME (org, prior_result_id, member) must fail")
			var conflict *contextfabric.ErrStructureOfferSuperseded
			require.ErrorAs(t, saveErr, &conflict)
			require.Equal(t, []contextfabric.StructureNeedKind{member}, conflict.Members)

			// The loser's result must NOT have been persisted -- the whole
			// transaction (claim attempt AND result insert) rolled back together.
			_, getErr := store.Get(ctx, principal, loser.ResultID)
			require.ErrorIs(t, getErr, pginvestigation.ErrNotFound)

			// The winner is completely unaffected by the loser's failed attempt.
			stored, err := store.Get(ctx, principal, winner.ResultID)
			require.NoError(t, err)
			require.Equal(t, winner.ConfirmedStructure, stored.Result.ConfirmedStructure)

			// A THIRD Save that is a byte-for-byte replay of the winner (an
			// idempotent retry) must still succeed -- the claim it would attempt
			// is already held by the SAME result_id, matching the design brief's
			// own "receipts are NOT consumed by a failed round" symmetry the other
			// direction: a successful round replaying itself is not a conflict.
			require.NoError(t, store.Save(ctx, principal, winner, nil, nil, "unkeyed", contextfabric.ReuseRetrievalIdentity{}, contextfabric.ReusePromptVersions{}, contextfabric.ReuseVersionAuthorities{}, 0, "", contextfabric.SemanticStateAbsent(contextfabric.SemanticStateAbsenceTurnEndedBeforeInterpretation)))
		})
	}
}

// TestStructureSupersessionClaimsMemberVocabularyParity is CHAOS-4333's own
// closing pin: ck_acr_cf_structure_supersession_member_vocabulary (migration
// 0023, widened by 0033) must allow EXACTLY the same set of values as
// contractsv1.ContextFabricStructureNeedKindVocabulary(), the single
// authoritative enum structureSupersessionClaims's callers draw `member`
// from. CHAOS-4333 happened because these silently drifted apart -- CHAOS-
// 4012 added subject_candidate to the Go enum without anyone widening this
// CHECK, and nothing caught it until a live 503. This test fails the same
// way the NEXT such addition would: read the constraint the migrations
// actually left in a real Postgres database (not the migration file's own
// source text, which would only prove the file says what it says, not
// what got applied), and diff it against the enum.
//
// Compares the FULL normalized predicate string pg_get_constraintdef
// returns, not just the quoted literals inside it (codex review, CHAOS-
// 4333: extracting only the literals would let a constraint like
// `CHECK (member IN (...) OR member = chr(120))` pass while an extra
// disjunct actually widens what's allowed beyond the enum). Postgres
// normalizes a `member IN (...)` CHECK into this exact
// `member = ANY (ARRAY[...])` shape -- confirmed empirically against the
// same postgres:18-alpine image this suite already runs everywhere else,
// with elements in the enum's own declared order (contractsv1's own
// array, which migration 0033 appends to rather than reorders).
//
// The lookup is scoped to this table's own conrelid, not conname alone
// (codex review, CHAOS-4333: constraint names are relation-scoped, so an
// unqualified name lookup could resolve a same-named constraint on a
// different table).
func TestStructureSupersessionClaimsMemberVocabularyParity(t *testing.T) {
	ctx := context.Background()
	db := newInvestigationTestDatabase(t, ctx)

	var constraintDef string
	err := db.QueryRowContext(ctx,
		`SELECT pg_get_constraintdef(oid) FROM pg_constraint
		 WHERE conname = 'ck_acr_cf_structure_supersession_member_vocabulary'
		   AND conrelid = 'acr.context_fabric_structure_supersession_claims'::regclass`,
	).Scan(&constraintDef)
	require.NoError(t, err, "ck_acr_cf_structure_supersession_member_vocabulary must exist on acr.context_fabric_structure_supersession_claims after migrations apply")

	vocabulary := contractsv1.ContextFabricStructureNeedKindVocabulary()
	quoted := make([]string, 0, len(vocabulary))
	for _, kind := range vocabulary {
		quoted = append(quoted, fmt.Sprintf("'%s'::text", kind))
	}
	expectedDef := fmt.Sprintf("CHECK ((member = ANY (ARRAY[%s])))", strings.Join(quoted, ", "))
	require.Equal(t, expectedDef, constraintDef,
		"ck_acr_cf_structure_supersession_member_vocabulary must allow EXACTLY contractsv1.ContextFabricStructureNeedKindVocabulary(), in its declared order -- no fewer, no more, no other predicate shape")
}

// TestMigration0025_BackfillsClaimsForPreMigrationConfirmedStructure is
// CHAOS-3927 P4's own codex-adversarial-review acceptance pin (HIGH
// finding): migration 0023 created the claim table EMPTY, so any
// InvestigationResult already carrying an applied, receipt-sourced
// ConfirmedStructure entry from BEFORE 0023 existed had no claim
// protecting its redeemed offer. Migration 0025 backfills exactly that.
//
// This test simulates the pre-migration state directly: it INSERTs a raw
// investigation_results row (bypassing Store.Save entirely -- Save today
// would always mint the claim itself; this row represents one that was
// written by an OLDER binary, before the claim table's write path
// existed) carrying a confirmed_structure payload, with deliberately NO
// matching claim row. It then re-executes 0025's own migration SQL
// directly (the migration already ran once, against an empty table, when
// newInvestigationTestDatabase set up the database -- re-running its
// idempotent INSERT ... ON CONFLICT DO NOTHING against THIS row is exactly
// what a real backfill deploy does against real pre-existing data) and
// asserts the claim now exists.
//
// It also plants three sibling rows whose confirmed_structure is NOT a
// JSON array (null, a scalar, an object -- codex round-2 adversarial
// review, MEDIUM finding) alongside the valid legacy row, proving the
// backfill tolerates every malformed shape without aborting for the whole
// table.
func TestMigration0025_BackfillsClaimsForPreMigrationConfirmedStructure(t *testing.T) {
	ctx := context.Background()
	db := newInvestigationTestDatabase(t, ctx)
	store, err := pginvestigation.NewStore(db)
	require.NoError(t, err)

	principal := storage.Principal{OrgID: "org-backfill"}
	priorResultID := "result-prior-legacy-structure-001"
	const member = contextfabric.StructureNeedKind("subject_anchor")

	// A confirmed-structure result, persisted WITHOUT going through the
	// claim-aware Save path -- a raw INSERT is the only way to reproduce
	// "this row predates the claim table" against a database that already
	// has migration 0023's write-side behavior live in Store.Save.
	legacy := resultWithConfirmedStructure("result-legacy-confirmed-001", member, priorResultID, "ancr_legacy00000001")
	payload, err := json.Marshal(legacy)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `
INSERT INTO acr.context_fabric_investigation_results (result_id, org_id, payload, generated_at)
VALUES ($1, $2, $3, $4)`, legacy.ResultID, principal.OrgID, payload, legacy.GeneratedAt)
	require.NoError(t, err)

	// Confirm the premise: no claim exists yet for this legacy row.
	superseded, err := store.IsStructureSuperseded(ctx, principal.OrgID, priorResultID, member)
	require.NoError(t, err)
	require.False(t, superseded, "premise: a raw-inserted legacy row must carry no claim before the backfill runs")

	// codex round-2 adversarial review, MEDIUM finding: siblings whose
	// confirmed_structure is NOT a JSON array -- explicit null, a scalar,
	// and an object -- must never abort the backfill for every OTHER row.
	// These raw payloads deliberately violate Go's own contract (they
	// could never be produced by contextfabric.InvestigationResult's own
	// json.Marshal) -- exactly the "reached storage some other way"
	// posture Get's own defensive checks already assume elsewhere in this
	// package.
	for _, malformed := range []struct {
		resultID string
		payload  string
	}{
		{"result-malformed-null-0001", `{"confirmed_structure": null}`},
		{"result-malformed-scalar001", `{"confirmed_structure": "not-an-array"}`},
		{"result-malformed-object001", `{"confirmed_structure": {"member": "expected_kind"}}`},
	} {
		_, err = db.ExecContext(ctx, `
INSERT INTO acr.context_fabric_investigation_results (result_id, org_id, payload, generated_at)
VALUES ($1, $2, $3, $4)`, malformed.resultID, principal.OrgID, []byte(malformed.payload), legacy.GeneratedAt)
		require.NoError(t, err)
	}

	// Re-run 0025's own migration SQL directly against this now-populated
	// table -- the embedded copy is the SAME file the runner already
	// applied once; re-executing its idempotent INSERT is what a real
	// deploy's backfill does against real pre-existing rows.
	backfillSQL, err := migrations.Files.ReadFile("0025_context_fabric_structure_supersession_backfill.sql")
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, string(backfillSQL))
	require.NoError(t, err)

	superseded, err = store.IsStructureSuperseded(ctx, principal.OrgID, priorResultID, member)
	require.NoError(t, err)
	require.True(t, superseded, "the backfill must claim (org, prior_result_id, member) for the pre-existing confirmed-structure row")

	// A NEW result attempting to redeem the SAME tuple must now be
	// rejected -- exactly the double-redemption the finding described,
	// now closed.
	racer := resultWithConfirmedStructure("result-racer-post-backfill-01", member, priorResultID, "ancr_racer000000001")
	racerErr := store.Save(ctx, principal, racer, nil, nil, "unkeyed", contextfabric.ReuseRetrievalIdentity{}, contextfabric.ReusePromptVersions{}, contextfabric.ReuseVersionAuthorities{}, 0, "", contextfabric.SemanticStateAbsent(contextfabric.SemanticStateAbsenceTurnEndedBeforeInterpretation))
	var conflict *contextfabric.ErrStructureOfferSuperseded
	require.ErrorAs(t, racerErr, &conflict)
	require.Equal(t, []contextfabric.StructureNeedKind{member}, conflict.Members)
}

// TestMigration0027_ClearsReuseColumnsForPreExistingStructureBearingRows is
// CHAOS-3977 P5's own cleanup-migration pin (codex adversarial review
// round 2/3, medium finding, repro-confirmed and fixed): a row written by
// a PRE-FIX binary could carry populated reuse-key columns alongside a
// non-nil structure_needs or non-empty confirmed_structure in its own
// payload -- reuseColumnsFor's own fix (this same ticket) only governs
// FUTURE Saves, so migration 0027 is the one-time retroactive cleanup.
// This test reproduces the pre-fix shape with a raw INSERT (the only way
// to construct it against a database that already has the fixed
// reuseColumnsFor live), re-runs 0027's own SQL, and asserts every reuse
// column is cleared for BOTH structure_needs-bearing and
// confirmed_structure-bearing rows -- and that an UNRELATED, ordinary
// reusable row is left completely untouched.
func TestMigration0027_ClearsReuseColumnsForPreExistingStructureBearingRows(t *testing.T) {
	ctx := context.Background()
	db := newInvestigationTestDatabase(t, ctx)
	orgID := "org-migration-0027"
	now := time.Now().UTC()

	insertLegacyRow := func(resultID string, payload string, reusable bool) {
		var questionHash, contractVersion, projectionVersion, modelIdentity any
		var sourceWatermarks any
		var invalidationEpoch any
		if reusable {
			questionHash, contractVersion, projectionVersion, modelIdentity = contextfabric.QuestionHash(resultID), "contract-v1", "projection-v1", "model-v1"
			sourceWatermarks = []byte(`{"source-a":"watermark-1"}`)
			invalidationEpoch = int64(0)
		}
		_, err := db.ExecContext(ctx, `
INSERT INTO acr.context_fabric_investigation_results
    (result_id, org_id, payload, generated_at, question_hash, contract_version, projection_version, model_identity, source_watermarks, invalidation_epoch, time_axis_key)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`,
			resultID, orgID, []byte(payload), now, questionHash, contractVersion, projectionVersion, modelIdentity, sourceWatermarks, invalidationEpoch, "current")
		require.NoError(t, err)
	}

	// A structure_needs-bearing row, pre-fix-shaped (reuse columns
	// populated as if reuseColumnsFor had never excluded it).
	insertLegacyRow("result-0027-structure-needs", `{"structure_needs":{"missing":["expected_kind"]}}`, true)
	// A confirmed_structure-bearing row, same pre-fix shape.
	insertLegacyRow("result-0027-confirmed-structure", `{"confirmed_structure":[{"member":"expected_kind","applied_value":"pull_request","source":"receipt","provenance":"clarification_confirmed","disposition":"applied"}]}`, true)
	// An ORDINARY reusable row -- must be left completely untouched.
	insertLegacyRow("result-0027-ordinary", `{}`, true)
	// A structure_needs-bearing row that was ALREADY correctly excluded
	// (reuse columns NULL) -- must stay NULL, not error.
	insertLegacyRow("result-0027-already-excluded", `{"structure_needs":{"missing":["expected_kind"]}}`, false)

	backfillSQL, err := migrations.Files.ReadFile("0029_context_fabric_structure_bearing_reuse_cleanup.sql")
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, string(backfillSQL))
	require.NoError(t, err)

	assertReuseColumnsNull := func(resultID string) {
		t.Helper()
		var questionHash, sourceWatermarks sql.NullString
		var invalidationEpoch sql.NullInt64
		err := db.QueryRowContext(ctx, `
SELECT question_hash, source_watermarks::text, invalidation_epoch FROM acr.context_fabric_investigation_results WHERE result_id = $1`, resultID).
			Scan(&questionHash, &sourceWatermarks, &invalidationEpoch)
		require.NoError(t, err)
		require.False(t, questionHash.Valid, "result %s: question_hash must be NULL after the cleanup", resultID)
		require.False(t, sourceWatermarks.Valid, "result %s: source_watermarks must be NULL after the cleanup", resultID)
		require.False(t, invalidationEpoch.Valid, "result %s: invalidation_epoch must be NULL after the cleanup", resultID)
	}
	assertReuseColumnsPopulated := func(resultID string) {
		t.Helper()
		var questionHash sql.NullString
		err := db.QueryRowContext(ctx, `
SELECT question_hash FROM acr.context_fabric_investigation_results WHERE result_id = $1`, resultID).Scan(&questionHash)
		require.NoError(t, err)
		require.True(t, questionHash.Valid, "result %s: an ordinary reusable row must be left untouched", resultID)
	}

	assertReuseColumnsNull("result-0027-structure-needs")
	assertReuseColumnsNull("result-0027-confirmed-structure")
	assertReuseColumnsNull("result-0027-already-excluded")
	assertReuseColumnsPopulated("result-0027-ordinary")
}

// TestStore_grantDigest runs the shared grant-digest cells against REAL
// Postgres (CHAOS-7145), and proves a row saved before migration 0044 (NULL
// grant_digest) reads back as the unrecorded "" digest.
func TestStore_grantDigest(t *testing.T) {
	ctx := context.Background()
	db := newInvestigationTestDatabase(t, ctx)
	newStore := func(t *testing.T) contextfabric.InvestigationResultStore {
		store, err := pginvestigation.NewStore(db)
		require.NoError(t, err)
		return store
	}
	paritytest.RunGrantDigestSuite(t, newStore)
	// CHAOS-12298: a p: digest crosses the real column (migration 0066's
	// CHECK) and replays under identical, changed, repository, universal and
	// unrestricted grants.
	paritytest.RunProjectGrantDigestReplaySuite(t, newStore)

	t.Run("legacy NULL digest reads back unrecorded", func(t *testing.T) {
		store := newStore(t)
		principal := storage.Principal{OrgID: "org-legacy", RepositoryScopes: []string{"acme/tools"}}
		row := paritytest.ValidResult("result-legacy-null-digest", "was this saved before 0044?")
		require.NoError(t, store.Save(ctx, principal, row, nil, nil, contextfabric.TimeAxisKeyFor(contextfabric.TimeContext{Axis: contextfabric.TemporalCurrent}), contextfabric.ReuseRetrievalIdentity{}, contextfabric.ReusePromptVersions{}, contextfabric.ReuseVersionAuthorities{}, 0, "", contextfabric.SemanticStateAbsent(contextfabric.SemanticStateAbsenceTurnEndedBeforeInterpretation)))
		_, err := db.ExecContext(ctx, `UPDATE acr.context_fabric_investigation_results SET grant_digest = NULL WHERE result_id = $1`, row.ResultID)
		require.NoError(t, err)
		stored, err := store.Get(ctx, principal, row.ResultID)
		require.NoError(t, err)
		require.Equal(t, "", stored.GrantDigest)
	})

	t.Run("column shape is enforced", func(t *testing.T) {
		hex32 := strings.Repeat("0123456789abcdef", 2)
		for i, bad := range []string{
			"", "g:short", "G:" + strings.Repeat("a", 32), "restricted",
			// CHAOS-12227: the project form is exactly p: and 32 lowercase
			// hex; the work-item census's 64-hex envelope is NOT a grant
			// digest (design v3 R2-1), nor is any other prefix or case.
			"p:short", "p:" + hex32[:31], "p:" + hex32 + "0", "P:" + hex32, "p:" + strings.ToUpper(hex32),
			"p:" + hex32 + hex32, "xp:" + hex32, "p:" + hex32 + "\n", "q:" + hex32, "p" + hex32, "p:",
		} {
			_, err := db.ExecContext(ctx, `INSERT INTO acr.context_fabric_investigation_results (result_id, org_id, payload, generated_at, grant_digest) VALUES ($1, 'org-shape', '{}'::jsonb, now(), $2)`, fmt.Sprintf("result-shape-refused-%02d", i), bad)
			require.Error(t, err, "grant_digest %q must be refused", bad)
		}
	})

	// CHAOS-12227 (design v3 V2): a project-only computing principal's digest
	// is p: and 32 lowercase hex. The column accepts it beside every earlier
	// form, and the store reads it back unchanged (no reader behavior changes
	// here; CHAOS-12228 writes and gates it).
	t.Run("the project digest form is accepted beside every earlier form", func(t *testing.T) {
		hex32 := strings.Repeat("0123456789abcdef", 2)
		for i, good := range []any{nil, "open", "g:" + hex32, "p:" + hex32, "p:" + strings.Repeat("f", 32)} {
			_, err := db.ExecContext(ctx, `INSERT INTO acr.context_fabric_investigation_results (result_id, org_id, payload, generated_at, grant_digest) VALUES ($1, 'org-shape', '{}'::jsonb, now(), $2)`, fmt.Sprintf("result-shape-accepted-%02d", i), good)
			require.NoError(t, err, "grant_digest %v must be accepted", good)
		}
		store := newStore(t)
		principal := storage.Principal{OrgID: "org-project-digest"}
		row := paritytest.ValidResult("result-project-digest", "is a project-scope digest stored as written?")
		require.NoError(t, store.Save(ctx, principal, row, nil, nil, contextfabric.TimeAxisKeyFor(contextfabric.TimeContext{Axis: contextfabric.TemporalCurrent}), contextfabric.ReuseRetrievalIdentity{}, contextfabric.ReusePromptVersions{}, contextfabric.ReuseVersionAuthorities{}, 0, "", contextfabric.SemanticStateAbsent(contextfabric.SemanticStateAbsenceTurnEndedBeforeInterpretation)))
		_, err := db.ExecContext(ctx, `UPDATE acr.context_fabric_investigation_results SET grant_digest = $2 WHERE result_id = $1`, row.ResultID, "p:"+hex32)
		require.NoError(t, err, "a saved row must take the project digest")
		stored, err := store.Get(ctx, principal, row.ResultID)
		require.NoError(t, err)
		require.Equal(t, "p:"+hex32, stored.GrantDigest)
	})
}

func (engineTupleReuseSynthesizer) ComposeDegraded(context.Context, storage.Principal, contextfabric.SynthesisInput, *contextfabric.SynthesisFailure) (contextfabric.InvestigationResult, error) {
	return contextfabric.InvestigationResult{}, contextfabric.ErrNoDegradedComposition
}
