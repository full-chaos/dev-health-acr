// Package pginvestigation is the production Postgres implementation of
// contextfabric.InvestigationResultStore. It persists immutable
// InvestigationResult snapshots for prior-turn binding, replay, Workbench
// inspection, and future consumer projections.
package pginvestigation

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	contractsv1 "github.com/full-chaos/dev-health-acr/internal/contracts/v1"
	"github.com/full-chaos/dev-health-acr/internal/storage"
	"github.com/full-chaos/dev-health-acr/internal/storage/orgfence"
)

// ErrNotFound identifies a Get that found no row for the requested
// (org_id, result_id). It fires identically whether the result_id is
// genuinely unknown or belongs to a different organization -- the caller
// must not be able to distinguish "wrong org" from "truly missing" (see
// internal/storage/AGENTS.md's non-enumerating-404 convention, and
// contextfabric.InvestigationResultStore's Get doc comment). This is
// deliberately not contextfabric.ErrUnavailable: a missing/foreign result
// is a 404, not a transient 503.
//
// It wraps contextfabric.ErrInvestigationResultNotFound (CHAOS-3746) so a
// caller holding only the InvestigationResultStore interface -- the
// result-retrieval route does -- classifies not-found through the port
// rather than through this package. errors.Is against either sentinel
// still matches.
var ErrNotFound = fmt.Errorf("pginvestigation: investigation result not found: %w", contextfabric.ErrInvestigationResultNotFound)

// Store is the production contextfabric.InvestigationResultStore. The
// caller owns database construction; this package never parses or logs
// DSNs (repository convention, internal/storage/AGENTS.md).
//
// Store also implements contextfabric.AnswerReuseGate and
// contextfabric.ReuseInvalidator (CHAOS-3782): the reuse-key columns
// migration 0011 added live on this same table, alongside the immutable
// payload, so the write and read sides of answer reuse belong with the
// store that already owns Save/Get's first-insert-wins and org-scoping
// invariants rather than in a separate package.
type Store struct {
	db *sql.DB

	// reuseEnabled and reuseMaxAge are set together by WithAnswerReuse, or
	// both left zero. reuseEnabled==false is Store's signal that answer
	// reuse was never turned on: Save then leaves every reuse column
	// NULL, and FindReusable always reports an ordinary, safe miss
	// (ok=false, no error) rather than reusing anything -- the same
	// "optional dependency, absent means degrade, never fail" shape
	// every other Context Fabric optional dependency (ModelRuntime,
	// EngineTelemetry, ...) already uses.
	//
	// Deliberately NOT a separate ProjectionCheckpointStore dependency:
	// Save/FindReusable read acr.context_fabric_projection_checkpoints
	// directly, with plain SQL, over the SAME *sql.DB this Store already
	// owns -- both tables live in the identical Postgres schema (see
	// migrations/postgres/0006 and 0011). This also means Store discovers
	// whichever sources currently have a checkpoint row for an
	// organization at query time, rather than needing a statically
	// injected source-name list that composition would otherwise have to
	// keep in sync with acr-projector's own configured source set.
	reuseEnabled bool
	reuseMaxAge  time.Duration
	// now is the clock the closed-thread rule (CHAOS-11948) compares a
	// thread's expiry with on Get and FindReusable, whose interface takes no
	// clock. The submission and thread methods take the caller's.
	now func() time.Time

	// afterThreadSummaryRead runs in GetThread between the thread row read
	// and the turns read. Tests set it (export_test.go) to commit an
	// admission there; nil in production.
	afterThreadSummaryRead func()
	// retentionStepHook runs after each statement of a retention unit's
	// transaction (CHAOS-11952); test builds only (SetRetentionStepHook).
	retentionStepHook func(step string)
	// unthreadedRetention is CHAOS-11952's read rule for a record with no
	// thread (WithUnthreadedRecordRetention): it closes, and the result it
	// names is hidden, 24 hours after its admission. Off (the default), such
	// a record stays live, as before.
	unthreadedRetention bool
}

// StoreOption configures optional Store behavior. See WithAnswerReuse.
type StoreOption func(*Store)

// WithClock sets the clock Get and FindReusable decide the closed-thread
// rule with (default time.Now).
func WithClock(now func() time.Time) StoreOption {
	return func(s *Store) {
		if now != nil {
			s.now = now
		}
	}
}

// WithUnthreadedRecordRetention turns on CHAOS-11952's read rule for a
// submission record with no thread (lead ruling Q2): a one-turn thread with
// retention 0, closed from contextfabric.UnthreadedRecordExpiresAt. The
// runtime sets it from config.Config.AskDevRetentionEnabled, the same switch
// as the retention job, so a release never changes what users can read
// without the job.
func WithUnthreadedRecordRetention(enabled bool) StoreOption {
	return func(s *Store) { s.unthreadedRetention = enabled }
}

// UnthreadedRecordRetention reports whether the store's read rule for a
// record with no thread is on (WithUnthreadedRecordRetention).
func (s *Store) UnthreadedRecordRetention() bool { return s.unthreadedRetention }

func (s *Store) clock() time.Time {
	if s.now == nil {
		return time.Now().UTC()
	}
	return s.now().UTC()
}

// WithAnswerReuse enables CHAOS-3782 answer reuse on Store: Save
// additionally snapshots, at insert time, the CURRENT backend_watermark of
// EVERY source that currently has a checkpoint row for the organization --
// not only the sources a given question happened to touch (see
// migrations/postgres/0011_context_fabric_answer_reuse.sql's header
// comment for why binding to the full configured set is the conservative,
// fail-closed reading of TRD §19.7.3 condition 3). maxAge is the
// staleness window condition 4 enforces; it must be configured
// conservatively per drift item D15 (TRD §19.2/§19.7.3, and see
// config.Config.AnswerReuseMaxAge's doc comment) -- the watermark alone
// cannot prove freshness against a backfilled or corrected source row, so
// this window is the second, independent bound.
func WithAnswerReuse(maxAge time.Duration) StoreOption {
	return func(s *Store) {
		s.reuseEnabled = true
		s.reuseMaxAge = maxAge
	}
}

// NewStore builds a Store around a caller-owned *sql.DB. Answer reuse
// (CHAOS-3782) is disabled unless WithAnswerReuse is passed.
func NewStore(db *sql.DB, opts ...StoreOption) (*Store, error) {
	if db == nil {
		return nil, errors.New("pginvestigation: store requires a database")
	}
	s := &Store{db: db}
	for _, opt := range opts {
		opt(s)
	}
	return s, nil
}

// Save persists an immutable InvestigationResult snapshot. It never issues
// an UPDATE: a first save for a result_id inserts the row; a replay with an
// identical payload is treated as success (idempotent retry); a replay
// under the same result_id with a DIFFERENT payload is rejected, since that
// would silently overwrite an immutable record.
func (s *Store) Save(ctx context.Context, principal storage.Principal, result contextfabric.InvestigationResult, reuseSnapshot contextfabric.SourceWatermarkSnapshot, reuseEpoch contextfabric.RebuildEpoch, timeAxisKey string, retrieval contextfabric.ReuseRetrievalIdentity, promptVersions contextfabric.ReusePromptVersions, versionAuthorities contextfabric.ReuseVersionAuthorities, graphEpoch int64, parentResultID string, semantic contextfabric.SemanticStateWrite) error {
	if s == nil || s.db == nil {
		return errors.New("pginvestigation: store is not configured")
	}
	orgID := strings.TrimSpace(principal.OrgID)
	resultID := strings.TrimSpace(result.ResultID)
	if orgID == "" || resultID == "" {
		return errors.New("pginvestigation: organization and result id are required")
	}
	// M2 (Codex adversarial review, CHAOS-3755): reject a semantically
	// invalid result before it is ever persisted -- an immutable row that
	// fails the same contract the public API enforces on every returned
	// result can never be corrected later.
	// The same rule the migration's CHECK constraints enforce, applied in Go
	// too. The database is still the authority -- this is not a substitute for
	// it -- but a Go-side check turns a constraint violation into a named,
	// testable error instead of a driver error surfaced from the insert, and
	// it is what keeps this adapter's behaviour identical to the in-memory
	// one's (which had no equivalent at all until now).
	if err := contextfabric.ValidateStoredParentResultID(resultID, parentResultID); err != nil {
		return fmt.Errorf("pginvestigation: %w", err)
	}
	if err := contextfabric.ValidateResult(result); err != nil {
		return fmt.Errorf("pginvestigation: invalid investigation result: %w", err)
	}
	payload, err := json.Marshal(result)
	if err != nil {
		return fmt.Errorf("pginvestigation: marshal investigation result: %w", err)
	}
	// THE SEMANTIC SNAPSHOT IS VALIDATED, BOUNDED AND ENCODED BEFORE ANY SQL
	// RUNS, through the same codec the in-memory store uses, so the two
	// adapters refuse exactly the same writes. nil means an absence, stored as
	// SQL NULL -- never an empty object.
	semanticColumn, err := semantic.EncodedColumn()
	if err != nil {
		return fmt.Errorf("pginvestigation: %w", err)
	}
	var semanticStateColumn any
	if semanticColumn != nil {
		semanticStateColumn = semanticColumn
	}
	questionHash, contractVersion, projectionVersion, modelIdentity, sourceWatermarks, invalidationEpoch := s.reuseColumnsFor(result, reuseSnapshot, reuseEpoch)
	// CHAOS-3833: the two retrieval discriminators are persisted if and
	// only if this row participates in reuse at all (question_hash
	// resolved non-NULL) AND composition supplied both values -- an empty
	// value maps to SQL NULL, the same "this row never becomes reusable"
	// sentinel the model-identity column already uses, because
	// FindReusable's conjunctive equality predicates can never match NULL.
	var embedRetrievalIdentity, retrievalPolicyVersion sql.NullString
	if questionHash.Valid {
		if retrieval.EmbedRetrievalIdentity != "" {
			embedRetrievalIdentity = sql.NullString{String: retrieval.EmbedRetrievalIdentity, Valid: true}
		}
		if retrieval.RetrievalPolicyVersion != "" {
			retrievalPolicyVersion = sql.NullString{String: retrieval.RetrievalPolicyVersion, Valid: true}
		}
	}
	// CHAOS-3862: same "question_hash resolved non-NULL AND composition
	// supplied the value" gate as the retrieval pair immediately above --
	// an empty prompt version maps to SQL NULL, so FindReusable's
	// conjunctive equality predicate can never match it.
	var interpretationPromptVersion, synthesisPromptVersion sql.NullString
	if questionHash.Valid {
		if promptVersions.InterpretationPromptVersion != "" {
			interpretationPromptVersion = sql.NullString{String: promptVersions.InterpretationPromptVersion, Valid: true}
		}
		if promptVersions.SynthesisPromptVersion != "" {
			synthesisPromptVersion = sql.NullString{String: promptVersions.SynthesisPromptVersion, Valid: true}
		}
	}
	// CHAOS-3862 round 2: same gate, three MORE version authorities.
	var queryVersion, canonicalServiceVersion, modelOutputSchemaVersion sql.NullString
	if questionHash.Valid {
		if versionAuthorities.QueryVersion != "" {
			queryVersion = sql.NullString{String: versionAuthorities.QueryVersion, Valid: true}
		}
		if versionAuthorities.CanonicalServiceVersion != "" {
			canonicalServiceVersion = sql.NullString{String: versionAuthorities.CanonicalServiceVersion, Valid: true}
		}
		if versionAuthorities.ModelOutputSchemaVersion != "" {
			modelOutputSchemaVersion = sql.NullString{String: versionAuthorities.ModelOutputSchemaVersion, Valid: true}
		}
	}
	// CHAOS-3884: same gate, one more version authority.
	var identityNormalizationVersion sql.NullString
	if questionHash.Valid && versionAuthorities.IdentityNormalizationVersion != "" {
		identityNormalizationVersion = sql.NullString{String: versionAuthorities.IdentityNormalizationVersion, Valid: true}
	}
	// CHAOS-3900 W1: same gate, one more version authority (contextfabric's
	// own window class/default-table/binder rules).
	var windowInferenceVersion sql.NullString
	if questionHash.Valid && versionAuthorities.WindowInferenceVersion != "" {
		windowInferenceVersion = sql.NullString{String: versionAuthorities.WindowInferenceVersion, Valid: true}
	}
	// CHAOS-4085: same gate, one more version authority (contextfabric's
	// own commit-gate rules -- which subjects an answer may commit to).
	//
	// CHAOS-4090: unlike its siblings this one is NOT gated on question_hash.
	// The gate ran on this answer whether or not the row can be reused, and
	// the read serves the column so a reader can tell a post-gate row from a
	// pre-gate one. FindReusable still requires question_hash = $2, which a
	// hashless row's NULL never matches.
	var commitGateVersion sql.NullString
	if versionAuthorities.CommitGateVersion != "" {
		commitGateVersion = sql.NullString{String: versionAuthorities.CommitGateVersion, Valid: true}
	}
	// CHAOS-4398 PR3 (R4 ruling): same gate, one more version authority
	// (contextfabric's own cohort ranking formula -- weights, thresholds,
	// signal set).
	var rankingFormulaVersion sql.NullString
	if questionHash.Valid && versionAuthorities.RankingFormulaVersion != "" {
		rankingFormulaVersion = sql.NullString{String: versionAuthorities.RankingFormulaVersion, Valid: true}
	}
	// CHAOS-4634 (S4): same gate, one more version authority
	// (contextfabric's own family definition table -- ApplicableAxes,
	// AskOrder, RequireDrivers, RequireRanking, RenderKinds, Budget, and
	// the precedence table that resolves a family).
	var questionFamilyVersion sql.NullString
	if questionHash.Valid && versionAuthorities.QuestionFamilyVersion != "" {
		questionFamilyVersion = sql.NullString{String: versionAuthorities.QuestionFamilyVersion, Valid: true}
	}
	// Same gate, one more version authority (falkorgraph's own
	// ownership-routing gate -- which arm serves a repository-anchored
	// team count's member set).
	var ownershipRoutingVersion sql.NullString
	if questionHash.Valid && versionAuthorities.OwnershipRoutingVersion != "" {
		ownershipRoutingVersion = sql.NullString{String: versionAuthorities.OwnershipRoutingVersion, Valid: true}
	}
	// Same gate, one more version authority (the graph walk's edge-budget
	// rules).
	var graphWalkVersion sql.NullString
	if questionHash.Valid && versionAuthorities.GraphWalkVersion != "" {
		graphWalkVersion = sql.NullString{String: versionAuthorities.GraphWalkVersion, Valid: true}
	}
	// CHAOS-3781: the axis key is supplied by Engine from the CLAMPED
	// EFFECTIVE request context, matching exactly what FindReusable will
	// key with. It is NOT re-derived from result.Interpretation here -- an
	// interpreter that reads a current-axis request as historical would
	// then save under a key no identical request could ever look up, and
	// that whole class of question would silently never reuse.
	//
	// Interpretation identity is not lost by this: condition 6 re-resolves
	// every subject against the candidate's own stored Interpretation
	// before serving it, so a reused answer is still proved to match the
	// question that was actually asked.
	if strings.TrimSpace(timeAxisKey) == "" {
		// Engine could not canonicalize the requested time (a malformed
		// historical context). Store the row -- it is still a real result
		// -- but under a key no lookup can ever produce, so it can never
		// be reused. TimeAxisKeyFor never returns this value.
		timeAxisKey = "unkeyed"
	}
	// CHAOS-3898 §2.1: graphEpoch is Engine's own ResolvedGraphBinding.Epoch,
	// captured before the graph reads that produced result -- unlike every
	// reuse-only column above, this is ALWAYS a real value (Engine cannot
	// reach Save at all without first resolving a binding; see
	// GraphReader.ResolveInvestigationBinding's doc comment), so it is
	// persisted unconditionally, independent of s.reuseEnabled/questionHash
	// gating: it is graph-identity provenance about this specific result,
	// not itself a reuse-participation signal, and BOTH FindReusable's
	// §2.3 predicate and Get's §2.4 carrier need it regardless of whether
	// answer reuse happens to be enabled on this Store.
	graphEpochColumn := sql.NullInt64{Int64: graphEpoch, Valid: true}

	// "" means "no recorded parent" and is stored as NULL, never as an empty
	// string: the column's CHECK requires 8..256 characters when present, and
	// NULL is the value every sibling nullable column already uses for
	// "absent". A stored empty string would violate the constraint AND blur
	// "first turn" into "parent recorded as nothing".
	var parentResultIDColumn any
	if trimmed := strings.TrimSpace(parentResultID); trimmed != "" {
		parentResultIDColumn = trimmed
	}

	insertArgs := []any{
		resultID, orgID, payload, result.GeneratedAt,
		questionHash, contractVersion, projectionVersion, modelIdentity, sourceWatermarks, invalidationEpoch, timeAxisKey,
		embedRetrievalIdentity, retrievalPolicyVersion, interpretationPromptVersion, synthesisPromptVersion,
		queryVersion, canonicalServiceVersion, modelOutputSchemaVersion, identityNormalizationVersion, graphEpochColumn,
		windowInferenceVersion, commitGateVersion, rankingFormulaVersion, questionFamilyVersion, ownershipRoutingVersion,
		parentResultIDColumn, semanticStateColumn, contextfabric.StoredResultGrantDigest(principal), graphWalkVersion,
	}
	// CHAOS-11912: the saving principal's owner identity. A principal with
	// no subject has none, so it completes no submission ('' matches no
	// record: the columns are NOT NULL and never empty).
	owner := submissionOwnerArgsOf(principal)
	insertArgs = append(insertArgs, owner.method, owner.subject, owner.user, owner.surface)
	// CHAOS-11952 (design §6 T2): a reserved save ($34) inserts only when its
	// record still holds the reservation; the statement says whether it did.
	reservedSave := contextfabric.IsReservedSave(ctx, resultID)
	insertArgs = append(insertArgs, reservedSave)
	// CHAOS-11912 (plan §2.7.5, atomic completion): ONE statement saves the
	// result and completes the submission that reserved its id -- the
	// running record whose reserved_result_id is this result's id and whose
	// owner is the saving principal -- and records that owner on the row.
	// Data-modifying CTEs commit with their statement (and, on the claim
	// path, with the transaction), so there is no instant at which the
	// result is stored and its record still running. The completion is
	// conditional on THIS insert having written the row (EXISTS inserted):
	// when the id already exists, nothing is completed here, and the
	// replay path completes the record only after verifyIdempotentReplay
	// proved the existing row is this result, in this organization
	// (completeReplayedSubmission). The statement returns how many rows the
	// insert wrote (0 or 1).
	//
	// The OWNER is bound whatever the record's state: a run that saves after
	// its record was abandoned (it ran past budget + grace) still saves a
	// result that belongs to that submission, never an unbound one any
	// organization bearer could read. Such a late save also completes the
	// abandoned record: nothing executes again, and the record now names
	// the result that exists.
	//
	// CHAOS-11952: the reservation row is locked (FOR NO KEY UPDATE), so a
	// save cannot read a record the retention job is removing and then
	// insert after it is gone: it waits for the job's transaction, then
	// finds no reservation, and a reserved save ($34) inserts nothing and is
	// refused (refuseReservationGone).
	const insertResultSQL = `
WITH reservation AS (
    SELECT owner_auth_method, owner_subject, owner_user_id, owner_surface FROM acr.context_fabric_investigation_submissions
     WHERE org_id = $2 AND reserved_result_id = $1
       AND ` + submissionOwnerMatch + `
       FOR NO KEY UPDATE
), inserted AS (
INSERT INTO acr.context_fabric_investigation_results
    (result_id, org_id, payload, generated_at, question_hash, contract_version, projection_version, model_identity, source_watermarks, invalidation_epoch, time_axis_key, embed_retrieval_identity, retrieval_policy_version, interpretation_prompt_version, synthesis_prompt_version, query_version, canonical_service_version, model_output_schema_version, identity_normalization_version, graph_epoch, window_inference_version, commit_gate_version, ranking_formula_version, question_family_version, ownership_routing_version, parent_result_id, semantic_state, grant_digest, graph_walk_version, submission_owner_auth_method, submission_owner_subject, submission_owner_user_id, submission_owner_surface)
SELECT $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, $24, $25, $26, $27, $28, $29,
        (SELECT owner_auth_method FROM reservation), (SELECT owner_subject FROM reservation),
        (SELECT owner_user_id FROM reservation), (SELECT owner_surface FROM reservation)
 WHERE NOT $34::boolean OR EXISTS (SELECT 1 FROM reservation)
ON CONFLICT (result_id) DO NOTHING
RETURNING 1
), completed AS (
    UPDATE acr.context_fabric_investigation_submissions
       SET state = 'done', result_id = $1, updated_at = clock_timestamp()
     WHERE org_id = $2 AND reserved_result_id = $1
       AND ` + submissionOwnerMatch + `
       AND state IN ('running', 'abandoned')
       AND EXISTS (SELECT 1 FROM inserted)
    RETURNING 1
)
SELECT (SELECT count(*) FROM inserted), (NOT $34::boolean OR EXISTS (SELECT 1 FROM reservation))`

	// CHAOS-3927 P4 (design brief §2.1): claims is empty for the
	// overwhelming majority of Saves (no ConfirmedStructure entry redeemed
	// a receipt) -- that path stays byte-identical to this method's own
	// pre-P4 behavior, no transaction opened. A non-empty claims list means
	// this result must win an atomic (org, prior_result_id, member) claim
	// for EVERY one, in the SAME transaction as the result row itself
	// (ErrStructureOfferSuperseded's own doc comment): either both the
	// result and every claim persist, or neither does.
	claims := structureSupersessionClaims(result)
	if len(claims) == 0 {
		var rows int64
		var held bool
		if err := s.db.QueryRowContext(ctx, insertResultSQL, insertArgs...).Scan(&rows, &held); err != nil {
			return fmt.Errorf("save investigation result: %w", sanitizeError(err))
		}
		if rows == 1 {
			return nil
		}
		if err := s.refuseReservationGone(ctx, orgID, resultID, held); err != nil {
			return err
		}
		if err := s.verifyIdempotentReplay(ctx, orgID, resultID, payload, semantic.State); err != nil {
			return err
		}
		return s.completeReplayedSubmission(ctx, orgID, resultID, owner)
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("pginvestigation: begin structure supersession transaction: %w", sanitizeError(err))
	}
	defer func() { _ = tx.Rollback() }() // no-op once Commit succeeds below

	var rows int64
	var held bool
	if err := tx.QueryRowContext(ctx, insertResultSQL, insertArgs...).Scan(&rows, &held); err != nil {
		return fmt.Errorf("save investigation result: %w", sanitizeError(err))
	}
	if rows != 1 && !held {
		if rollbackErr := tx.Rollback(); rollbackErr != nil {
			return fmt.Errorf("pginvestigation: rollback refused reserved save: %w", sanitizeError(rollbackErr))
		}
		if err := s.refuseReservationGone(ctx, orgID, resultID, held); err != nil {
			return err
		}
		if err := s.verifyIdempotentReplay(ctx, orgID, resultID, payload, semantic.State); err != nil {
			return err
		}
		return s.completeReplayedSubmission(ctx, orgID, resultID, owner)
	}
	if rows != 1 {
		// A row already existed for this result_id -- an idempotent
		// replay. If it is genuinely the SAME result being re-saved, its
		// claims were already committed by the ORIGINAL Save's own
		// transaction (a losing Save never reaches this branch: its whole
		// transaction, claims included, rolled back below), so there is
		// nothing left to claim here. Roll back this now-pointless
		// transaction and fall back to the SAME org/content verification
		// the claim-free path uses.
		if rollbackErr := tx.Rollback(); rollbackErr != nil {
			return fmt.Errorf("pginvestigation: rollback idempotent-replay transaction: %w", sanitizeError(rollbackErr))
		}
		if err := s.verifyIdempotentReplay(ctx, orgID, resultID, payload, semantic.State); err != nil {
			return err
		}
		return s.completeReplayedSubmission(ctx, orgID, resultID, owner)
	}

	var conflicted []contractsv1.ContextFabricStructureNeedKind
	for _, claim := range claims {
		claimResult, err := tx.ExecContext(ctx, `
INSERT INTO acr.context_fabric_structure_supersession_claims (org_id, prior_result_id, member, claimed_by_result_id)
VALUES ($1, $2, $3, $4)
ON CONFLICT (org_id, prior_result_id, member) DO NOTHING`,
			orgID, claim.priorResultID, string(claim.member), resultID)
		if err != nil {
			return fmt.Errorf("pginvestigation: claim structure supersession: %w", sanitizeError(err))
		}
		claimRows, err := claimResult.RowsAffected()
		if err != nil {
			return fmt.Errorf("pginvestigation: claim structure supersession rows affected: %w", sanitizeError(err))
		}
		if claimRows == 0 {
			conflicted = append(conflicted, claim.member)
		}
	}
	if len(conflicted) > 0 {
		// A concurrent Save already won at least one of these (org,
		// prior_result_id, member) claims first. Roll back BOTH the
		// claims this transaction itself won and the result insert
		// TOGETHER -- design brief §2.5: "A FAILED Save transaction writes
		// no claim" -- and report the typed conflict so Engine can
		// terminate the round stale_superseded_offer instead of
		// persisting or returning the result it had already computed.
		if rollbackErr := tx.Rollback(); rollbackErr != nil {
			return fmt.Errorf("pginvestigation: rollback superseded structure claim: %w", sanitizeError(rollbackErr))
		}
		return &contextfabric.ErrStructureOfferSuperseded{Members: conflicted}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("pginvestigation: commit investigation result with structure claims: %w", sanitizeError(err))
	}
	return nil
}

// refuseReservationGone is the refusal of a reserved save whose record is
// gone (CHAOS-11952, design §6 T2): the insert skipped the row because no
// record holds the reservation. When the result row already exists (a
// replay of a result the job kept because a live record names it, T3), the
// caller goes on to the idempotent replay check, as the memory store does;
// otherwise nothing is stored and the save is refused.
func (s *Store) refuseReservationGone(ctx context.Context, orgID, resultID string, held bool) error {
	if held {
		return nil
	}
	var exists bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM acr.context_fabric_investigation_results WHERE result_id = $1)`, resultID).Scan(&exists); err != nil {
		return fmt.Errorf("save investigation result: read the refused reserved id: %w", sanitizeError(err))
	}
	if !exists {
		return contextfabric.ErrReservationGone
	}
	return nil
}

// completeReplayedSubmission completes the submission a VERIFIED idempotent
// replay saved for (CHAOS-11912): the existing row is this result, in this
// organization, so the record whose reserved id it is can name it. Called
// only after verifyIdempotentReplay succeeded.
func (s *Store) completeReplayedSubmission(ctx context.Context, orgID, resultID string, owner submissionOwnerArgs) error {
	if _, err := s.db.ExecContext(ctx, `
UPDATE acr.context_fabric_investigation_submissions s
   SET state = 'done', result_id = $1, updated_at = clock_timestamp()
 WHERE s.org_id = $2 AND s.reserved_result_id = $1
   AND `+ownerMatchSQL("s.owner_auth_method", "s.owner_subject", "s.owner_user_id", "s.owner_surface", "$3", "$4", "$5", "$6")+`
   AND s.state IN ('running', 'abandoned')
   AND EXISTS (SELECT 1 FROM acr.context_fabric_investigation_results r
                WHERE r.result_id = $1 AND r.org_id = $2
                  AND r.submission_owner_auth_method = s.owner_auth_method AND r.submission_owner_subject = s.owner_subject)`,
		resultID, orgID, owner.method, owner.subject, owner.user, owner.surface); err != nil {
		return fmt.Errorf("pginvestigation: complete the replayed result's submission: %w", sanitizeError(err))
	}
	return nil
}

// verifyIdempotentReplay is Save's own "a row already existed for this
// result_id" path, shared by the claim-free fast path and the
// structure-claim-bearing transactional path above. Immutability requires
// that a re-save only succeeds if it is a byte-for-byte replay of the same
// content UNDER THE SAME ORGANIZATION (e.g. a retried request); any
// divergence in either dimension must error rather than silently keep or
// overwrite the original row.
//
// The existing-row read is scoped to the caller's organization, so a row
// another organization wrote under the same result_id is not found and a
// byte-identical replay from a different org can never pass.
func (s *Store) verifyIdempotentReplay(ctx context.Context, orgID, resultID string, payload []byte, semanticState *contextfabric.PersistedSemanticState) error {
	row := s.db.QueryRowContext(ctx, `
SELECT payload, semantic_state FROM acr.context_fabric_investigation_results WHERE result_id = $1 AND org_id = $2`, resultID, orgID)
	var existingPayload []byte
	var existingSemanticState []byte
	if err := row.Scan(&existingPayload, &existingSemanticState); err != nil {
		return fmt.Errorf("read existing investigation result: %w", sanitizeError(err))
	}
	// P2 (Codex delta review, CHAOS-3755): the EXISTING stored row may
	// have reached storage some other way (see the matching comment in
	// Get) and could carry an explicit null where the schema only ever
	// allows an omitted or real-array value. Reject that before trusting
	// it as a valid idempotent-replay target.
	if err := rejectExplicitNullDegradedReasons(existingPayload); err != nil {
		return fmt.Errorf("pginvestigation: stored investigation result %q is invalid: %w", resultID, err)
	}
	same, err := equivalentPayloads(existingPayload, payload)
	if err != nil {
		return fmt.Errorf("compare existing investigation result: %w", err)
	}
	if !same {
		return fmt.Errorf("pginvestigation: investigation result %q already exists with different content", resultID)
	}
	// AND THE SEMANTIC SNAPSHOT, including its presence. The stored column is
	// DECODED and compared through the codec's canonical form -- jsonb
	// re-renders the document, so its own bytes are never the comparison. A
	// stored snapshot this build cannot read never equals a valid incoming
	// one: an unreadable row is not a row this replay reproduces.
	storedState, status := contextfabric.DecodeSemanticState(existingSemanticState)
	switch {
	case status != contextfabric.SemanticStateReadAvailable && status != contextfabric.SemanticStateReadAbsent:
		return fmt.Errorf("pginvestigation: investigation result %q: %w: stored semantic state is %s", resultID, contextfabric.ErrSemanticStateReplayConflict, status)
	case !contextfabric.SemanticStatesEqual(storedState, semanticState):
		return fmt.Errorf("pginvestigation: investigation result %q: %w: identical payload, different semantic state (stored %s, incoming present=%v)", resultID, contextfabric.ErrSemanticStateReplayConflict, status, semanticState != nil)
	}
	return nil
}

// structureSupersessionClaim is one (prior_result_id, member) pair a
// result's own ConfirmedStructure entry requires an atomic claim for --
// see structureSupersessionClaims' own doc comment for which entries
// qualify.
type structureSupersessionClaim struct {
	priorResultID string
	member        contractsv1.ContextFabricStructureNeedKind
}

// structureSupersessionClaims extracts every claim result.Save must win
// atomically (CHAOS-3927 P4, design brief §2.1): one per ConfirmedStructure
// entry with Disposition=applied AND Source=receipt -- the only entries
// that actually redeemed a stored offer from a NAMED prior result. Entries
// with any other Disposition (vetoed_unresolved/vetoed_conflict/
// vetoed_stale) or Source (explicit/explicit_unattributed) never redeemed
// anything, so there is nothing for them to supersede. Nor does the input turn
// of a client synthesis: contextfabric.RedeemsStructureOffers (CHAOS-12558).
func structureSupersessionClaims(result contextfabric.InvestigationResult) []structureSupersessionClaim {
	if !contextfabric.RedeemsStructureOffers(result) {
		return nil
	}
	var claims []structureSupersessionClaim
	for _, entry := range result.ConfirmedStructure {
		if entry.Disposition != contractsv1.ContextFabricStructureDispositionApplied {
			continue
		}
		if entry.Source != contractsv1.ContextFabricStructureSourceReceipt {
			continue
		}
		priorResultID := strings.TrimSpace(entry.PriorResultID)
		if priorResultID == "" {
			continue
		}
		claims = append(claims, structureSupersessionClaim{priorResultID: priorResultID, member: entry.Member})
	}
	return claims
}

// IsStructureSuperseded implements contextfabric.StructureSupersessionChecker
// -- a plain, non-atomic read against the SAME claim table Save's own
// atomic insert writes to (that method's own doc comment covers why a
// plain read is sufficient here: it is an optimization, not the atomicity
// guarantee itself). Reports true the moment ANY row exists for (orgID,
// priorResultID, member), regardless of which result claimed it -- Save
// never persists a claim without also persisting its owning result (both
// commit in the SAME transaction, or neither does), so a claim row's mere
// existence is sufficient proof that a DIFFERENT result already redeemed
// this exact tuple.
func (s *Store) IsStructureSuperseded(ctx context.Context, orgID, priorResultID string, member contractsv1.ContextFabricStructureNeedKind) (bool, error) {
	if s == nil || s.db == nil {
		return false, errors.New("pginvestigation: store is not configured")
	}
	orgID = strings.TrimSpace(orgID)
	priorResultID = strings.TrimSpace(priorResultID)
	if orgID == "" || priorResultID == "" {
		return false, errors.New("pginvestigation: organization and prior result id are required")
	}
	var exists bool
	row := s.db.QueryRowContext(ctx, `
SELECT EXISTS (
    SELECT 1 FROM acr.context_fabric_structure_supersession_claims
    WHERE org_id = $1 AND prior_result_id = $2 AND member = $3
)`, orgID, priorResultID, string(member))
	if err := row.Scan(&exists); err != nil {
		return false, fmt.Errorf("pginvestigation: check structure supersession claim: %w", sanitizeError(err))
	}
	return exists, nil
}

// Get returns the InvestigationResult for resultID, scoped to
// principal.OrgID. This organization predicate is the non-negotiable part
// of the query: result_id is already a primary key, but Get must never
// return a row belonging to a different organization (see
// contextfabric.InvestigationResultStore's doc comment).
// ResultIDsCitingEvidence implements contextfabric.CitedEvidenceLookup: the
// ids, newest generated_at first (result_id breaks ties), of the
// organization's stored results holding evidenceRefID in any
// evidence_ref_ids array of the payload -- every site of the evidence-ref
// closure is such an array. contextfabric.ExpandCitedEvidence re-checks the
// closure on the decoded result.
func (s *Store) ResultIDsCitingEvidence(ctx context.Context, principal storage.Principal, evidenceRefID string, offset, limit int) ([]string, error) {
	if s == nil || s.db == nil {
		return nil, errors.New("pginvestigation: store is not configured")
	}
	orgID := strings.TrimSpace(principal.OrgID)
	if orgID == "" || evidenceRefID == "" || limit <= 0 || offset < 0 {
		return nil, nil
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT result_id FROM acr.context_fabric_investigation_results
WHERE org_id = $1 AND jsonb_path_exists(payload, 'lax $.**.evidence_ref_ids ? (@ == $ref)', jsonb_build_object('ref', $2::text))
ORDER BY generated_at DESC, result_id DESC
OFFSET $3 LIMIT $4`, orgID, evidenceRefID, offset, limit)
	if err != nil {
		return nil, fmt.Errorf("find investigation results citing evidence: %w", sanitizeError(err))
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("find investigation results citing evidence: %w", sanitizeError(err))
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("find investigation results citing evidence: %w", sanitizeError(err))
	}
	return ids, nil
}

func (s *Store) Get(ctx context.Context, principal storage.Principal, resultID string) (contextfabric.StoredInvestigationResult, error) {
	if s == nil || s.db == nil {
		return contextfabric.StoredInvestigationResult{}, errors.New("pginvestigation: store is not configured")
	}
	orgID := strings.TrimSpace(principal.OrgID)
	resultID = strings.TrimSpace(resultID)
	if orgID == "" || resultID == "" {
		return contextfabric.StoredInvestigationResult{}, ErrNotFound
	}

	row := s.db.QueryRowContext(ctx, `
SELECT payload, graph_epoch, created_at, parent_result_id, semantic_state, grant_digest, submission_owner_auth_method, submission_owner_subject, submission_owner_user_id, submission_owner_surface, commit_gate_version
  FROM acr.context_fabric_investigation_results r
 WHERE r.result_id = $1 AND r.org_id = $2
   -- CHAOS-11948 (design §6 T6): a result only closed threads' turns name is
   -- not served on any read; the caller sees an unknown id.
   AND NOT `+s.hiddenByClosedThreadSQL("$3"), resultID, orgID, s.clock())
	var payload []byte
	var graphEpoch sql.NullInt64
	var createdAt time.Time
	var parentResultID sql.NullString
	var semanticStateColumn []byte
	var grantDigest sql.NullString
	var ownerMethod, ownerSubject, ownerUser, ownerSurface, commitGateVersion sql.NullString
	switch err := row.Scan(&payload, &graphEpoch, &createdAt, &parentResultID, &semanticStateColumn, &grantDigest, &ownerMethod, &ownerSubject, &ownerUser, &ownerSurface, &commitGateVersion); {
	case errors.Is(err, sql.ErrNoRows):
		return contextfabric.StoredInvestigationResult{}, ErrNotFound
	case err != nil:
		return contextfabric.StoredInvestigationResult{}, fmt.Errorf("get investigation result: %w", sanitizeError(err))
	}

	// P2 (Codex delta review, CHAOS-3755): an explicit `"degraded_reasons":
	// null` collapses to the identical Go nil slice an OMITTED field would
	// decode to, so Validate()'s relaxed nil-check (correct for the
	// omitted case) cannot tell them apart after decoding into the
	// struct. The JSON Schema only allows degraded_reasons to be an array
	// WHEN PRESENT -- never null -- so this must be caught on the raw
	// bytes, before or independent of the struct decode.
	if err := rejectExplicitNullDegradedReasons(payload); err != nil {
		return contextfabric.StoredInvestigationResult{}, fmt.Errorf("pginvestigation: stored investigation result is invalid: %w", err)
	}
	var result contextfabric.InvestigationResult
	if err := json.Unmarshal(payload, &result); err != nil {
		return contextfabric.StoredInvestigationResult{}, fmt.Errorf("pginvestigation: decode investigation result: %w", err)
	}
	// M2 (Codex adversarial review, CHAOS-3755): validate on read too, not
	// just on write. Save already rejects an invalid result before it is
	// stored, but Get defends independently against any row that reached
	// storage some other way (e.g. written directly, or by a future/older
	// binary with different validation, or a row an operator hand-edited)
	// -- a caller must never receive a result this package cannot vouch
	// for.
	if err := contextfabric.ValidateStoredResult(result); err != nil {
		return contextfabric.StoredInvestigationResult{}, fmt.Errorf("pginvestigation: stored investigation result is invalid: %w", err)
	}
	// CHAOS-3898 §2.4: persistence metadata lives ON the carrier, never
	// inside Result -- a NULL graph_epoch (a pre-migration row, or one
	// saved by a composition whose GraphReader never resolved a binding)
	// becomes a nil pointer, which every consumer (starting with the §2.2
	// ingress taint gate) must treat as "cannot prove this result's graph
	// epoch" and strip by default, never a silent pass.
	var graphEpochPtr *int64
	if graphEpoch.Valid {
		graphEpochPtr = &graphEpoch.Int64
	}
	// The snapshot is decoded under its own format and validated; anything
	// but an available snapshot comes back nil with the status that names
	// why. It never fails the read: the public result is still valid, and it
	// is the continuation's decision what an unavailable reading means.
	semanticState, semanticStatus := contextfabric.DecodeSemanticState(semanticStateColumn)
	return contextfabric.StoredInvestigationResult{Result: result, GraphEpoch: graphEpochPtr, SavedAt: createdAt, ParentResultID: parentResultID.String, GrantDigest: grantDigest.String, SubmissionOwner: storedSubmissionOwner(ownerMethod, ownerSubject, ownerUser, ownerSurface), SemanticState: semanticState, SemanticStateRead: semanticStatus, CommitGateVersion: commitGateVersion.String}, nil
}

// storedSubmissionOwner decodes the submission_owner_* columns of a result
// row (CHAOS-11912; canonical user and surface CHAOS-12091). The CHECK
// constraints hold each pair together; a half pair cannot be read, so it is
// treated as owned by nobody who can match it.
func storedSubmissionOwner(method, subject, user, surface sql.NullString) *contextfabric.SubmissionOwner {
	if !method.Valid && !subject.Valid {
		return nil
	}
	owner := &contextfabric.SubmissionOwner{AuthenticationMethod: method.String, Subject: subject.String}
	if user.Valid && surface.Valid {
		owner.UserID, owner.Surface = user.String, contextfabric.SubmissionOwnerSurface(surface.String)
	}
	return owner
}

// submissionOwnerArgs is a principal's owner as SQL arguments: the legacy
// pair, and the canonical user and surface ("" when it has none). ” never
// matches: the owner columns are NOT NULL and never empty, and the canonical
// branch of ownerMatchSQL requires a non-empty user.
type submissionOwnerArgs struct {
	method, subject, user, surface string
}

func submissionOwnerArgsOf(principal storage.Principal) submissionOwnerArgs {
	owner, err := contextfabric.SubmissionOwnerOf(principal)
	if err != nil {
		return submissionOwnerArgs{}
	}
	return submissionOwnerArgs{method: owner.AuthenticationMethod, subject: owner.Subject, user: owner.UserID, surface: string(owner.Surface)}
}

// ownerMatchSQL is contextfabric.SameSubmissionOwner as SQL over a row's
// owner columns and four parameters: the same legacy pair, or the same
// non-empty canonical user on the same surface (CHAOS-12091).
func ownerMatchSQL(methodColumn, subjectColumn, userColumn, surfaceColumn, method, subject, user, surface string) string {
	return "((" + methodColumn + " = " + method + " AND " + subjectColumn + " = " + subject + ") OR (" +
		user + " <> '' AND " + userColumn + " = " + user + " AND " + surfaceColumn + " = " + surface + "))"
}

// submissionOwnerMatch is Save's owner match on the submissions row, over the
// saving principal's owner arguments $30-$33: ownerMatchSQL spelled as a
// constant, because insertResultSQL is one (a test holds the two equal).
const submissionOwnerMatch = `((owner_auth_method = $30 AND owner_subject = $31) OR ($32 <> '' AND owner_user_id = $32 AND owner_surface = $33))`

// reuseColumnsFor computes the CHAOS-3782 reuse-key column values Save
// should write alongside result's immutable payload, or four zero
// sql.NullString values, a nil watermark blob, and an invalid
// sql.NullInt64 when answer reuse is not enabled on this Store
// (s.reuseEnabled == false) -- Save's INSERT then writes SQL NULL into
// every reuse column, exactly as if this were the pre-CHAOS-3782 schema.
//
// Codex round-1 F1 (and team-lead's veto of threading this through
// context.Context): reuseSnapshot is Save's own explicit parameter,
// captured by Engine itself, before the graph read that produced result
// -- never queried live here. Querying "current" watermarks at Save time
// (now, after synthesis has finished) would describe data possibly
// fresher than what actually went into this result, letting a later
// identical question reuse a stale answer under a watermark that only
// looks unchanged. reuseSnapshot == nil (reuse disabled for this Engine,
// or the Engine-side snapshot read failed) means this row simply never
// participates in reuse -- exactly like Save's other own-query failures,
// this fails OPEN on the write (the investigation result itself is never
// lost) and CLOSED on reuse participation (nothing here falls back to a
// live query, which would silently reopen the same race).
//
// reuseEpoch (Codex round-2 finding #7) is the same explicit-parameter,
// same-moment-as-the-graph-read discipline applied to a SECOND piece of
// snapshot-time state -- see RebuildEpoch's doc comment for the race it
// closes that reuseSnapshot/created_at alone could not. It is checked and
// nulled out independently of reuseSnapshot: a row can have watermarks
// but no epoch (or vice versa) if one of the two Engine-side reads failed
// while the other succeeded, and FindReusable's invalidation_epoch IS NOT
// NULL guard is what turns a nil reuseEpoch into "never reusable" here.
func (s *Store) reuseColumnsFor(result contextfabric.InvestigationResult, reuseSnapshot contextfabric.SourceWatermarkSnapshot, reuseEpoch contextfabric.RebuildEpoch) (questionHash, contractVersion, projectionVersion, modelIdentity sql.NullString, sourceWatermarks []byte, invalidationEpoch sql.NullInt64) {
	if !s.reuseEnabled || reuseSnapshot == nil {
		return sql.NullString{}, sql.NullString{}, sql.NullString{}, sql.NullString{}, nil, sql.NullInt64{}
	}
	// CHAOS-3977 P5 (codex adversarial review, medium/high finding,
	// repro-confirmed): the design brief's own extended source-
	// ineligibility rule (§2.1/v3/B2 -- "NO structure-bearing result is
	// ever a reuse source -- not just structure-confirmed answers but
	// EVERY result carrying StructureNeeds, ConfirmedStructure, or a veto
	// terminal") was implemented on the CONSUMING side only (engine.go's
	// DP11 bypass, which skips the reuse LOOKUP whenever
	// structureCanon.Confirmed is non-empty) -- this WRITE-side half was
	// never added, so a FRESH investigation (nothing confirmed on THIS
	// request) that reaches a subjectless terminal with a disclosed
	// StructureNeeds block was still saved as a valid reuse SOURCE. That
	// was merely a missed optimization before this ticket (an engine-
	// derived offer served from a stale cached row is always regenerable
	// and not wrong); it became a real correctness gap the moment a
	// StructureNeeds block could carry PRIOR-sourced offers (this
	// ticket): a revoked or superseded prior offer, or one flipped away
	// by DP8(a), could be re-served verbatim from an old cached row,
	// silently defeating revocation. Refusing reuse-column population for
	// ANY structure-bearing result (never-empty StructureNeeds or
	// ConfirmedStructure) closes both the pre-existing gap and this
	// ticket's own exposure of it -- strictly more conservative than
	// today's behavior, so it can only remove reuse hits that were never
	// supposed to happen, never break a legitimate one.
	if contextfabric.IsSynthesisModelFailureAnswer(result) {
		return sql.NullString{}, sql.NullString{}, sql.NullString{}, sql.NullString{}, nil, sql.NullInt64{}
	}
	if result.StructureNeeds != nil || len(result.ConfirmedStructure) > 0 {
		return sql.NullString{}, sql.NullString{}, sql.NullString{}, sql.NullString{}, nil, sql.NullInt64{}
	}
	// CHAOS-3478 (codex round-2 finding, High): same rule, same reason,
	// extended to the peer disclosure this ticket adds. A result carrying
	// non-empty PriorSubjectReceiptDispositions is REQUEST-SCOPED --
	// "applied"/"skipped_*" describes what THIS request's own receipts
	// did, not a property of the answer a completely different request
	// (different or no receipts) could legitimately inherit. Serving it
	// as a reuse source would leak one caller's receipt-resolution
	// disclosure into an unrelated caller's response verbatim.
	if len(result.SubjectResolution.PriorSubjectReceiptDispositions) > 0 || len(result.SubjectResolution.InactiveHints) > 0 {
		return sql.NullString{}, sql.NullString{}, sql.NullString{}, sql.NullString{}, nil, sql.NullInt64{}
	}
	// Codex round-2 finding #4: a punctuation-only (or otherwise
	// entirely-stripped) question canonicalizes to the empty string, so
	// every such question would share ONE hash. Never let this row
	// become a reuse candidate at all -- see tryReuse's matching guard on
	// the lookup side.
	if contextfabric.CanonicalizeQuestion(result.Question) == "" {
		return sql.NullString{}, sql.NullString{}, sql.NullString{}, sql.NullString{}, nil, sql.NullInt64{}
	}
	encoded, err := json.Marshal(reuseSnapshot)
	if err != nil {
		return sql.NullString{}, sql.NullString{}, sql.NullString{}, sql.NullString{}, nil, sql.NullInt64{}
	}
	// Codex round-2 finding #7: reuseEpoch nil means the epoch snapshot
	// was never captured (reuse-epoch snapshotting not wired, or the read
	// itself failed) -- FindReusable's own invalidation_epoch IS NOT NULL
	// guard is what actually keeps such a row out of reuse; leaving it
	// NULL here, independent of whatever reuseSnapshot/watermarks
	// resolved to, is what makes that guard meaningful.
	if reuseEpoch != nil {
		invalidationEpoch = sql.NullInt64{Int64: *reuseEpoch, Valid: true}
	}
	questionHash = sql.NullString{String: contextfabric.QuestionHash(result.Question), Valid: true}
	contractVersion = sql.NullString{String: result.Versions.ContractVersion, Valid: true}
	projectionVersion = sql.NullString{String: result.Versions.ProjectionVersion, Valid: true}
	// Codex round-3 finding 4: ModelIdentity is optional at the contract
	// layer (validate_context_fabric_result.go accepts "" -- a
	// legacy-shaped, contract-valid result), but migration 0011's CHECK
	// on the model_identity column rejects an empty string outright (only
	// NULL or 1-513 chars is allowed). Writing '' as Valid:true here would
	// fail Save with a CHECK violation instead of persisting the row as
	// an ordinary, never-reusable one -- so an empty identity maps to SQL
	// NULL, the same "this row never becomes reusable" sentinel already
	// used above for a missing snapshot/epoch/punctuation-only question.
	if result.Versions.ModelIdentity != "" {
		modelIdentity = sql.NullString{String: result.Versions.ModelIdentity, Valid: true}
	}
	return questionHash, contractVersion, projectionVersion, modelIdentity, encoded, invalidationEpoch
}

// SnapshotSourceWatermarks implements contextfabric.SourceWatermarkSnapshotter.
// Engine calls this directly (not through Save) immediately before
// reading the graph for a fresh investigation -- see that interface's doc
// comment and reuseColumnsFor's F1 note for why the timing matters.
func (s *Store) SnapshotSourceWatermarks(ctx context.Context, orgID string) (contextfabric.SourceWatermarkSnapshot, error) {
	snapshot, err := s.currentSourceWatermarks(ctx, orgID)
	if err != nil {
		return nil, err
	}
	return contextfabric.SourceWatermarkSnapshot(snapshot), nil
}

// SnapshotRebuildEpoch implements contextfabric.RebuildEpochSnapshotter
// (Codex round-2 finding #7). Engine calls this directly (not through
// Save), at the same point it calls SnapshotSourceWatermarks, immediately
// before reading the graph for a fresh investigation -- see RebuildEpoch's
// doc comment for why the timing matters. An organization with no row in
// acr.context_fabric_reuse_invalidations (never invalidated) reads as
// epoch 0, the same baseline InvalidateOrganizationReuse's first-ever
// UPSERT for an organization bumps FROM.
func (s *Store) SnapshotRebuildEpoch(ctx context.Context, orgID string) (int64, error) {
	orgID = strings.TrimSpace(orgID)
	if orgID == "" {
		return 0, errors.New("pginvestigation: organization is required")
	}
	var epoch int64
	err := s.db.QueryRowContext(ctx, `
SELECT epoch FROM acr.context_fabric_reuse_invalidations WHERE org_id = $1`, orgID).Scan(&epoch)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return 0, nil
	case err != nil:
		return 0, fmt.Errorf("read rebuild epoch: %w", sanitizeError(err))
	}
	return epoch, nil
}

// currentSourceWatermarks reads the CURRENT backend_watermark of every
// source that has a checkpoint row for orgID at the SERVING epoch
// (lifecycle active_epoch; an organization with no lifecycle row serves
// epoch 0), keyed by source name. A building or grace epoch's checkpoints
// are never read: the table is keyed (org_id, epoch, source), so an
// unfiltered read would collapse epochs into one map and let a non-serving
// row stand in for the serving one. Reads
// straight from acr.context_fabric_projection_checkpoints over the same
// *sql.DB this Store already owns -- see the Store.reuseEnabled field
// comment for why this is deliberately not routed through
// contextfabric.ProjectionCheckpointStore. Used both by
// SnapshotSourceWatermarks (Engine's pre-graph-read call) and by
// watermarksStillMatch (FindReusable's condition-3 check, which
// legitimately wants the watermark AT LOOKUP TIME, not any earlier
// snapshot).
func (s *Store) currentSourceWatermarks(ctx context.Context, orgID string) (map[string]string, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT source, backend_watermark FROM acr.context_fabric_projection_checkpoints
WHERE org_id = $1
  AND epoch = COALESCE((SELECT active_epoch FROM acr.context_fabric_graph_lifecycle WHERE org_id = $1), 0)`, orgID)
	if err != nil {
		return nil, fmt.Errorf("query projection checkpoints: %w", sanitizeError(err))
	}
	defer rows.Close()
	snapshot := make(map[string]string)
	for rows.Next() {
		var source, watermark string
		if err := rows.Scan(&source, &watermark); err != nil {
			return nil, fmt.Errorf("scan projection checkpoint: %w", err)
		}
		snapshot[source] = watermark
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate projection checkpoints: %w", err)
	}
	return snapshot, nil
}

// ReadAnchorFreshness implements contextfabric.AnchorFreshnessReader: the
// organization's serving epoch (the lifecycle's active epoch, 0 with no
// lifecycle row, the same rule currentSourceWatermarks reads) and the
// ownership source's checkpoint watermark at that epoch, in one statement.
// It reads whether or not answer reuse is enabled.
func (s *Store) ReadAnchorFreshness(ctx context.Context, orgID string) (contextfabric.AnchorFreshnessRead, error) {
	orgID = strings.TrimSpace(orgID)
	if orgID == "" {
		return contextfabric.AnchorFreshnessRead{}, errors.New("pginvestigation: organization is required")
	}
	var read contextfabric.AnchorFreshnessRead
	var watermark sql.NullString
	err := s.db.QueryRowContext(ctx, `
WITH serving AS (
  SELECT COALESCE((SELECT active_epoch FROM acr.context_fabric_graph_lifecycle WHERE org_id = $1), 0) AS epoch
)
SELECT serving.epoch, checkpoint.backend_watermark
FROM serving
LEFT JOIN acr.context_fabric_projection_checkpoints AS checkpoint
  ON checkpoint.org_id = $1 AND checkpoint.epoch = serving.epoch AND checkpoint.source = $2`, orgID, contextfabric.AnchorOwnershipSource).Scan(&read.ServingEpoch, &watermark)
	if err != nil {
		return contextfabric.AnchorFreshnessRead{}, fmt.Errorf("read anchor freshness: %w", sanitizeError(err))
	}
	read.OwnershipWatermark, read.Recorded = watermark.String, watermark.Valid
	return read, nil
}

// FindReusable implements contextfabric.AnswerReuseGate. It proves TRD
// §19.7.3 conditions 1, 2, 5, and 7 with the SQL predicate below (an exact
// match on org/question-hash/contract/projection, and -- CHAOS-3786 --
// model-identity CHAIN MEMBERSHIP via `model_identity = ANY($5)` rather
// than equality, since key.ModelIdentities is the org's current effective
// chain (primary + fallback) and a stored row's single model_identity
// need only be ONE element of it; see ReuseKey.ModelIdentities' doc
// comment for why. Results are ordered to prefer the most recently
// generated candidate. Condition 4 is proved by the same query's
// staleness-window and rebuild-invalidation predicates, and condition 3
// (per-source watermark equality) afterward in Go via
// watermarksStillMatch. It never checks condition 6 (current
// authorization) -- see the interface doc comment on why that stays
// Engine's job.
//
// Only the single most recent matching row is ever considered. That is
// sufficient, not merely convenient: condition 4's staleness window only
// gets harder to satisfy for an older row, and condition 3 checks CURRENT
// watermarks independent of which candidate row is being asked about --
// so if the newest matching row fails, no older one can pass either.
func (s *Store) FindReusable(ctx context.Context, principal storage.Principal, key contextfabric.ReuseKey) (contextfabric.StoredInvestigationResult, bool, contextfabric.ReuseMissReason, error) {
	if s == nil || s.db == nil {
		return contextfabric.StoredInvestigationResult{}, false, contextfabric.ReuseMissNoCandidate, errors.New("pginvestigation: store is not configured")
	}
	if !s.reuseEnabled {
		// Answer reuse was never enabled on this Store (WithAnswerReuse not
		// passed to NewStore). An ordinary, safe miss -- not an error.
		return contextfabric.StoredInvestigationResult{}, false, contextfabric.ReuseMissNoCandidate, nil
	}
	orgID := strings.TrimSpace(principal.OrgID)
	questionHash := strings.TrimSpace(key.QuestionHash)
	// CHAOS-11912: the reader's owner identity; '' (no subject) matches only
	// rows that completed no submission.
	reader := submissionOwnerArgsOf(principal)
	// CHAOS-3781: an empty TimeAxisKey means the caller could not
	// canonicalize the requested time (a malformed historical context).
	// Treat it exactly like an empty question hash or an empty identity
	// chain -- an ordinary miss, never a lookup that ignores the axis.
	if orgID == "" || questionHash == "" || len(key.ModelIdentities) == 0 || strings.TrimSpace(key.TimeAxisKey) == "" {
		return contextfabric.StoredInvestigationResult{}, false, contextfabric.ReuseMissNoCandidate, nil
	}
	// CHAOS-3833: a composition that never supplied the retrieval
	// discriminators must miss, not run a lookup that ignores them --
	// the same fail-closed convention as an empty question hash or an
	// empty identity chain above.
	if strings.TrimSpace(key.EmbedRetrievalIdentity) == "" || strings.TrimSpace(key.RetrievalPolicyVersion) == "" {
		return contextfabric.StoredInvestigationResult{}, false, contextfabric.ReuseMissNoCandidate, nil
	}
	// CHAOS-3862: same fail-closed convention, one dimension over -- a
	// composition that never supplied the current prompt versions must
	// miss, not run a lookup that ignores them.
	if strings.TrimSpace(key.InterpretationPromptVersion) == "" || strings.TrimSpace(key.SynthesisPromptVersion) == "" {
		return contextfabric.StoredInvestigationResult{}, false, contextfabric.ReuseMissNoCandidate, nil
	}
	// CHAOS-3862 round 2: same fail-closed convention, three MORE
	// dimensions.
	if strings.TrimSpace(key.QueryVersion) == "" || strings.TrimSpace(key.CanonicalServiceVersion) == "" || strings.TrimSpace(key.ModelOutputSchemaVersion) == "" {
		return contextfabric.StoredInvestigationResult{}, false, contextfabric.ReuseMissNoCandidate, nil
	}
	// CHAOS-4085: same fail-closed convention, one MORE dimension -- and
	// the one where failing closed matters most. A composition that never
	// wired CommitGateVersion must MISS rather than run a lookup that
	// ignores the dimension: ignoring it would serve pre-gate rows, which
	// is precisely the bypass this fence exists to close.
	if strings.TrimSpace(key.CommitGateVersion) == "" {
		return contextfabric.StoredInvestigationResult{}, false, contextfabric.ReuseMissNoCandidate, nil
	}
	// CHAOS-4398 PR3 (R4 ruling): same fail-closed convention, one MORE
	// dimension. A composition that never wired RankingFormulaVersion must
	// MISS rather than run a lookup that ignores it: ignoring it would
	// serve a pre-formula-bump cohort row under the new formula's
	// semantics, which is precisely the bypass this fence exists to close.
	if strings.TrimSpace(key.RankingFormulaVersion) == "" {
		return contextfabric.StoredInvestigationResult{}, false, contextfabric.ReuseMissNoCandidate, nil
	}
	// CHAOS-4634 (S4): same fail-closed convention, one MORE dimension. A
	// composition that never wired QuestionFamilyVersion must MISS rather
	// than run a lookup that ignores it: ignoring it would serve a
	// pre-family-table-edit disclosure under the new table's
	// ApplicableAxes, which is precisely the bypass this fence exists to
	// close.
	if strings.TrimSpace(key.QuestionFamilyVersion) == "" {
		return contextfabric.StoredInvestigationResult{}, false, contextfabric.ReuseMissNoCandidate, nil
	}
	// Same fail-closed convention, one MORE dimension. A composition that
	// never wired OwnershipRoutingVersion must MISS rather than run a
	// lookup that ignores it: ignoring it would serve a repository-anchored
	// team count computed under a different routing arm's rules, which is
	// precisely the bypass this fence exists to close.
	if strings.TrimSpace(key.OwnershipRoutingVersion) == "" {
		return contextfabric.StoredInvestigationResult{}, false, contextfabric.ReuseMissNoCandidate, nil
	}
	// Same fail-closed convention for the graph walk's edge-budget rules.
	if strings.TrimSpace(key.GraphWalkVersion) == "" {
		return contextfabric.StoredInvestigationResult{}, false, contextfabric.ReuseMissNoCandidate, nil
	}
	// sol round-2 F4 (noted, not solved -- no telemetry vocabulary change):
	// every "ordinary miss" this guard block produces -- a genuinely
	// unconfigured dimension due to a composition bug, same as a normal
	// cache miss -- is indistinguishable once it reaches Engine.tryReuse:
	// FindReusable returns (false, nil) either way, and Engine folds
	// every such case into the single AnswerReuseMissNoCandidate outcome
	// (answer_reuse.go). AnswerReuseOutcome (engine.go) has no finer
	// vocabulary for "a required reuse dimension was silently never
	// wired" versus "no matching row exists" today. Giving this its own
	// distinguishable reason would need a new outcome value (and every
	// EngineTelemetry implementation to handle it) -- real plumbing this
	// package cannot add unilaterally, so it is flagged here rather than
	// invented.

	// Codex round-1 F6: the staleness window uses created_at (DB
	// clock_timestamp(), migration 0009) against DB now() -- NEVER
	// generated_at, which is app-clock metadata a caller's own process
	// supplies and this store must not trust as an authority for a
	// security/correctness-bearing comparison. generated_at stays purely
	// a display field on the returned result (AC-3782-2's "generation
	// time of the reused result"); it plays no role in deciding reuse
	// eligibility here.
	//
	// F2: source_watermarks IS NOT NULL excludes any row where the
	// Engine-side watermark snapshot was never captured (reuse disabled
	// at save time, or the snapshot read failed) -- such a row must never
	// be treated as reusable no matter what watermarksStillMatch would
	// otherwise conclude from a NULL/empty value.
	//
	// Codex round-2 finding #7: the rebuild-invalidation check is
	// invalidation_epoch = <the organization's CURRENT epoch>, not a
	// created_at-vs-invalidated_at timestamp comparison (which this
	// replaces -- see RebuildEpoch's doc comment for the race a
	// timestamp comparison cannot close). invalidation_epoch IS NOT NULL
	// excludes any row where the Engine-side epoch snapshot was never
	// captured, exactly mirroring the source_watermarks guard just above
	// it. The COALESCE(..., 0) matches SnapshotRebuildEpoch's own
	// baseline for an organization with no invalidations row at all.
	//
	// CHAOS-3786: model_identity = ANY($5) -- $5 is the org's current
	// effective CHAIN (key.ModelIdentities), passed as a native []string
	// parameter (pgx v5 encodes it as text[]). A stored row's single
	// model_identity value matches if it is ANY element of the chain, not
	// only if it equals a single primary identity -- see
	// ReuseKey.ModelIdentities' doc comment.
	// CHAOS-3833: embed_retrieval_identity and retrieval_policy_version
	// are CONJUNCTIVE equality predicates alongside the other exact
	// dimensions -- deliberately NOT inside the ANY() chain, whose members
	// are alternatives. Every pre-migration row holds NULL in both
	// columns, and NULL = <anything> is never true, so a replica running
	// this query can never reuse a pre-change answer (per-replica
	// fail-closed; the fleet-wide guarantee additionally needs the
	// two-phase rollout gate documented in docs/operations.md).
	//
	// CHAOS-3862: interpretation_prompt_version and synthesis_prompt_version
	// are two MORE conjunctive equality predicates, migration 0015, same
	// NULL-never-matches fail-closed shape as the pair immediately above --
	// a pre-0015 row holds NULL in both and can never satisfy either
	// predicate, so a prompt bump is a clean cutover for reuse the moment
	// this binary deploys, without waiting for the staleness window to
	// expire.
	//
	// CHAOS-3862 round 2: query_version, canonical_service_version, and
	// model_output_schema_version are three MORE conjunctive predicates,
	// same migration (extended, not a new one), same NULL-never-matches
	// shape.
	//
	// CHAOS-3884: identity_normalization_version is a FOURTH conjunctive
	// predicate, migration 0017, same shape. Unlike the ones above it is
	// compared as a plain parameter (not sql.NullString) on the lookup
	// side, matching every other bare key.* field in this same query --
	// an unset key.IdentityNormalizationVersion ("") can never equal a
	// stored value (Save always persists either a real string or SQL
	// NULL, never ''), so the fail-closed guarantee holds without needing
	// an explicit Valid=false wrapper here.
	//
	// CHAOS-3898 §2.3: graph_epoch = $16 is a FIFTH conjunctive predicate,
	// migration 0021, same NULL-never-matches shape -- a pre-migration row
	// (or one saved by a composition whose GraphReader never resolved a
	// binding) holds NULL and can never satisfy it.
	//
	// CHAOS-3900 W1: window_inference_version = $17 is a SIXTH conjunctive
	// predicate, migration 0022, same NULL-never-matches shape -- see
	// ReuseKey.WindowInferenceVersion's own field doc comment for what it
	// binds. Like IdentityNormalizationVersion, compared as a plain
	// parameter (not sql.NullString): an unset key.WindowInferenceVersion
	// ("") can never equal a stored value (Save always persists either a
	// real string or SQL NULL, never '').
	//
	// CHAOS-4085: commit_gate_version = $18 is a SEVENTH conjunctive
	// predicate, migration 0031, same NULL-never-matches shape. This one is
	// the REUSE FENCE for the commit gate: the lookup this query implements
	// runs before Interpret and before synthesis, so a row saved under the
	// old gate would otherwise be served with its old Committed list having
	// never passed through the new gate at all. Every pre-migration row
	// holds NULL here and is permanently excluded -- no backfill, no purge.
	// See ReuseKey.CommitGateVersion's own field doc comment.
	//
	// CHAOS-4398 PR3 (R4 ruling): ranking_formula_version = $19 is an
	// EIGHTH conjunctive predicate, migration 0035, same NULL-never-matches
	// shape. RankCohort runs AFTER this lookup (engine.go), so a hit would
	// otherwise serve a stored cohort ranking table/Score/Outcome computed
	// under an OLD formula version as if it were computed under the
	// current one. Every pre-migration row holds NULL here and is
	// permanently excluded. See ReuseKey.RankingFormulaVersion's own field
	// doc comment.
	//
	// CHAOS-4634 (S4): question_family_version = $20 is a NINTH conjunctive
	// predicate, migration 0036, same NULL-never-matches shape.
	// GateOffersByFamily runs BEFORE this lookup ever executes in the live
	// request path (tryReuse precedes Interpret, engine.go), so a hit
	// would otherwise serve a stored structure_needs disclosure computed
	// under an OLD family table definition as if it were computed under
	// the current one. Every pre-migration row holds NULL here and is
	// permanently excluded. See ReuseKey.QuestionFamilyVersion's own field
	// doc comment.
	//
	// ownership_routing_version = $21 is a TENTH conjunctive predicate,
	// migration 0039, same NULL-never-matches shape: falkorgraph's own
	// routing gate decides which arm serves a repository-anchored team
	// count's member set, and a hit here would otherwise serve a stored
	// member set computed under OLD routing rules as if it were computed
	// under the current ones. Every
	// pre-migration row holds NULL here and is permanently excluded. See
	// ReuseKey.OwnershipRoutingVersion's own field doc comment.
	row := s.db.QueryRowContext(ctx, `
SELECT payload, source_watermarks, graph_epoch, created_at, parent_result_id, semantic_state, grant_digest, submission_owner_auth_method, submission_owner_subject, submission_owner_user_id, submission_owner_surface
FROM acr.context_fabric_investigation_results r
WHERE org_id = $1
  AND question_hash = $2
  -- CHAOS-11948 (design §6 T6): a result only closed threads' turns name is
  -- never reused.
  AND NOT `+s.hiddenByClosedThreadSQL("$28")+`
  -- CHAOS-11912: reuse never crosses principals. A row that completed a
  -- submission is a candidate for its owner only; the stored-result gate
  -- re-decides the same rule on the candidate this returns. A submission's
  -- own turn ($25, ReuseKey.OwnedOnly) is offered its principal's bound
  -- rows only, never an unbound one, so its record cannot name a result it
  -- does not own (round-2 F1).
  AND (((NOT $25) AND submission_owner_subject IS NULL) OR `+ownerMatchSQL("submission_owner_auth_method", "submission_owner_subject", "submission_owner_user_id", "submission_owner_surface", "$23", "$24", "$26", "$27")+`)
  AND contract_version = $3
  AND projection_version = $4
  AND model_identity = ANY($5)
  AND time_axis_key = $7
  AND embed_retrieval_identity = $8
  AND retrieval_policy_version = $9
  AND interpretation_prompt_version = $10
  AND synthesis_prompt_version = $11
  AND query_version = $12
  AND canonical_service_version = $13
  AND model_output_schema_version = $14
  AND identity_normalization_version = $15
  AND graph_epoch = $16
  AND window_inference_version = $17
  AND commit_gate_version = $18
  AND ranking_formula_version = $19
  AND question_family_version = $20
  AND ownership_routing_version = $21
  AND graph_walk_version = $22
  AND source_watermarks IS NOT NULL
  AND invalidation_epoch IS NOT NULL
  AND created_at > now() - ($6 * INTERVAL '1 second')
  AND invalidation_epoch = COALESCE(
        (SELECT epoch FROM acr.context_fabric_reuse_invalidations WHERE org_id = $1),
        0)
-- Codex round-2 finding #5: created_at alone is clock_timestamp(), which
-- is NOT guaranteed unique -- two Saves landing in the same instant tie,
-- and "ORDER BY created_at DESC" alone leaves Postgres free to return
-- either one nondeterministically. result_id DESC is a stable, always-
-- unique secondary key (primary key column) purely to make candidate
-- SELECTION deterministic; it carries no freshness meaning of its own.
ORDER BY created_at DESC, result_id DESC
LIMIT 1`,
		orgID, questionHash, key.ContractVersion, key.ProjectionVersion, key.ModelIdentities, s.reuseMaxAge.Seconds(), key.TimeAxisKey,
		key.EmbedRetrievalIdentity, key.RetrievalPolicyVersion, key.InterpretationPromptVersion, key.SynthesisPromptVersion,
		key.QueryVersion, key.CanonicalServiceVersion, key.ModelOutputSchemaVersion, key.IdentityNormalizationVersion, key.GraphEpoch,
		key.WindowInferenceVersion, key.CommitGateVersion, key.RankingFormulaVersion, key.QuestionFamilyVersion, key.OwnershipRoutingVersion,
		key.GraphWalkVersion, reader.method, reader.subject, key.OwnedOnly, reader.user, reader.surface, s.clock())
	var payload, sourceWatermarks, semanticStateColumn []byte
	var graphEpoch sql.NullInt64
	var createdAt time.Time
	var parentResultID sql.NullString
	var grantDigest sql.NullString
	var ownerMethod, ownerSubject, ownerUser, ownerSurface sql.NullString
	switch err := row.Scan(&payload, &sourceWatermarks, &graphEpoch, &createdAt, &parentResultID, &semanticStateColumn, &grantDigest, &ownerMethod, &ownerSubject, &ownerUser, &ownerSurface); {
	case errors.Is(err, sql.ErrNoRows):
		// CHAOS-3898 v4.1 F5: this ONE payload-bearing SELECT cannot by
		// itself distinguish "no row matches at all" from "a row matches
		// every OTHER dimension but was generated under a different
		// graph_epoch" -- classify with a SEPARATE, metadata-only query
		// (no payload column in its select list, per design brief §5's
		// SQL-predicate pin) before reporting the miss.
		staleEpoch, classifyErr := s.matchesExceptGraphEpoch(ctx, orgID, questionHash, key, reader)
		if classifyErr != nil {
			return contextfabric.StoredInvestigationResult{}, false, contextfabric.ReuseMissNoCandidate, fmt.Errorf("classify reuse miss: %w", classifyErr)
		}
		if staleEpoch {
			return contextfabric.StoredInvestigationResult{}, false, contextfabric.ReuseMissStaleGraphEpoch, nil
		}
		return contextfabric.StoredInvestigationResult{}, false, contextfabric.ReuseMissNoCandidate, nil
	case err != nil:
		return contextfabric.StoredInvestigationResult{}, false, contextfabric.ReuseMissNoCandidate, fmt.Errorf("find reusable investigation result: %w", sanitizeError(err))
	}

	// Condition 3. Fail closed on any error or mismatch: a candidate this
	// check cannot fully confirm fresh is never served.
	fresh, err := s.watermarksStillMatch(ctx, orgID, sourceWatermarks)
	if err != nil || !fresh {
		return contextfabric.StoredInvestigationResult{}, false, contextfabric.ReuseMissNoCandidate, nil
	}

	// Same defense in depth Get applies (CHAOS-3755 P2/M2 findings): never
	// trust a stored row blind, even one this package itself wrote.
	if err := rejectExplicitNullDegradedReasons(payload); err != nil {
		return contextfabric.StoredInvestigationResult{}, false, contextfabric.ReuseMissNoCandidate, fmt.Errorf("pginvestigation: stored investigation result is invalid: %w", err)
	}
	var result contextfabric.InvestigationResult
	if err := json.Unmarshal(payload, &result); err != nil {
		return contextfabric.StoredInvestigationResult{}, false, contextfabric.ReuseMissNoCandidate, fmt.Errorf("pginvestigation: decode investigation result: %w", err)
	}
	// Lenient: this is a READ of a persisted row, exactly like Get. A row
	// written by an older, looser binary must stay reusable rather than
	// turning into a hard failure nobody can migrate away from.
	if err := contextfabric.ValidateStoredResult(result); err != nil {
		return contextfabric.StoredInvestigationResult{}, false, contextfabric.ReuseMissNoCandidate, fmt.Errorf("pginvestigation: stored investigation result is invalid: %w", err)
	}
	// CHAOS-3813 codex round-1 finding (Medium): reuseKeyColumns' own
	// write-side guard (above, this file) stops FUTURE saves from
	// populating reuse columns for a disposition-bearing result, but a
	// reuse column is a property of the ROW, not of this payload check --
	// it cannot retroactively protect an existing row saved before that
	// guard existed, or one written by any path that skips it. Same
	// "never trust a stored row blind, even one this package itself
	// wrote" defense in depth as rejectExplicitNullDegradedReasons above:
	// reject on the READ side too, so a PriorSubjectReceiptDispositions
	// disclosure computed for one caller's own receipts can never be
	// served verbatim as a reuse hit to an unrelated caller.
	if len(result.SubjectResolution.PriorSubjectReceiptDispositions) > 0 || len(result.SubjectResolution.InactiveHints) > 0 {
		return contextfabric.StoredInvestigationResult{}, false, contextfabric.ReuseMissNoCandidate, nil
	}
	var graphEpochPtr *int64
	if graphEpoch.Valid {
		graphEpochPtr = &graphEpoch.Int64
	}
	semanticState, semanticStatus := contextfabric.DecodeSemanticState(semanticStateColumn)
	return contextfabric.StoredInvestigationResult{
		Result:            result,
		GraphEpoch:        graphEpochPtr,
		SavedAt:           createdAt,
		ParentResultID:    parentResultID.String,
		GrantDigest:       grantDigest.String,
		SubmissionOwner:   storedSubmissionOwner(ownerMethod, ownerSubject, ownerUser, ownerSurface),
		SemanticState:     semanticState,
		SemanticStateRead: semanticStatus,
	}, true, "", nil
}

// matchesExceptGraphEpoch is the CHAOS-3898 v4.1 F5 metadata-only miss
// classifier: it re-runs FindReusable's own conjunctive predicate set MINUS
// the graph_epoch equality check, selecting NO payload column whatsoever
// (design brief §5's SQL-predicate pin: the classification path is
// FORBIDDEN from selecting or returning payload bytes or any stored
// label/id field). A true result means "a row exists that would have
// matched FindReusable's primary query if only its graph_epoch had been
// this lookup's" -- proof the miss is ReuseMissStaleGraphEpoch, not
// ReuseMissNoCandidate. Mirrors watermarksStillMatch's own no-payload
// pattern.
func (s *Store) matchesExceptGraphEpoch(ctx context.Context, orgID, questionHash string, key contextfabric.ReuseKey, reader submissionOwnerArgs) (bool, error) {
	var exists bool
	err := s.db.QueryRowContext(ctx, `
SELECT EXISTS (
    SELECT 1
    FROM acr.context_fabric_investigation_results
    WHERE org_id = $1
      AND question_hash = $2
      AND contract_version = $3
      AND projection_version = $4
      AND model_identity = ANY($5)
      AND time_axis_key = $7
      AND embed_retrieval_identity = $8
      AND retrieval_policy_version = $9
      AND interpretation_prompt_version = $10
      AND synthesis_prompt_version = $11
      AND query_version = $12
      AND canonical_service_version = $13
      AND model_output_schema_version = $14
      AND identity_normalization_version = $15
      AND window_inference_version = $16
      AND commit_gate_version = $17
      AND ranking_formula_version = $18
      AND question_family_version = $19
      AND ownership_routing_version = $20
      AND graph_walk_version = $21
      AND (((NOT $24) AND submission_owner_subject IS NULL) OR `+ownerMatchSQL("submission_owner_auth_method", "submission_owner_subject", "submission_owner_user_id", "submission_owner_surface", "$22", "$23", "$25", "$26")+`)
      AND source_watermarks IS NOT NULL
      AND invalidation_epoch IS NOT NULL
      AND created_at > now() - ($6 * INTERVAL '1 second')
      AND invalidation_epoch = COALESCE(
            (SELECT epoch FROM acr.context_fabric_reuse_invalidations WHERE org_id = $1),
            0)
)`,
		orgID, questionHash, key.ContractVersion, key.ProjectionVersion, key.ModelIdentities, s.reuseMaxAge.Seconds(), key.TimeAxisKey,
		key.EmbedRetrievalIdentity, key.RetrievalPolicyVersion, key.InterpretationPromptVersion, key.SynthesisPromptVersion,
		key.QueryVersion, key.CanonicalServiceVersion, key.ModelOutputSchemaVersion, key.IdentityNormalizationVersion,
		key.WindowInferenceVersion, key.CommitGateVersion, key.RankingFormulaVersion, key.QuestionFamilyVersion, key.OwnershipRoutingVersion,
		key.GraphWalkVersion, reader.method, reader.subject, key.OwnedOnly, reader.user, reader.surface,
	).Scan(&exists)
	if err != nil {
		return false, fmt.Errorf("classify reuse miss: %w", sanitizeError(err))
	}
	return exists, nil
}

// watermarksStillMatch reports whether the CURRENT set of (source,
// backend_watermark) pairs for orgID is byte-for-byte identical to
// snapshotJSON, the set Save recorded when the candidate was generated.
// Identical means the same set of source names AND the same watermark for
// each -- a source added or removed since generation, exactly like a
// changed watermark on an existing source, counts as a mismatch, not a
// pass. TRD §19.7.3 fails closed: an ambiguous "did anything change"
// answer is treated as "yes".
func (s *Store) watermarksStillMatch(ctx context.Context, orgID string, snapshotJSON []byte) (bool, error) {
	// Codex round-1 F2: an empty/missing stored snapshot is NEVER a
	// match, regardless of what the organization's current checkpoint
	// set looks like. The FindReusable SQL already excludes
	// source_watermarks IS NULL, so a nil snapshotJSON should not reach
	// here in production, but this stays a direct, explicit guard rather
	// than relying solely on the caller's WHERE clause: without it, a
	// genuinely empty snapshot (e.g. json.Marshal(nil) -> "null") decodes
	// to a nil/empty map that VACUOUSLY equals an organization with zero
	// current checkpoints -- silently treating "we never recorded
	// anything" as "nothing changed."
	if len(snapshotJSON) == 0 || string(snapshotJSON) == "null" {
		return false, nil
	}
	var snapshot map[string]string
	if err := json.Unmarshal(snapshotJSON, &snapshot); err != nil {
		return false, fmt.Errorf("decode source watermark snapshot: %w", err)
	}
	if len(snapshot) == 0 {
		return false, nil
	}
	current, err := s.currentSourceWatermarks(ctx, orgID)
	if err != nil {
		return false, fmt.Errorf("read current source watermarks: %w", err)
	}
	if len(snapshot) != len(current) {
		return false, nil
	}
	// Codex round-1 F3: explicit key PRESENCE, not just value equality --
	// current[source] returns the empty string for a source missing from
	// current, which would incorrectly equal a stored empty-string
	// watermark (a real, valid value: migration 0006's
	// backend_watermark column defaults to '') and let a REPLACED source
	// (one name removed, a different one added, net length unchanged)
	// slip past the length check above.
	for source, watermark := range snapshot {
		currentWatermark, ok := current[source]
		if !ok || currentWatermark != watermark {
			return false, nil
		}
	}
	return true, nil
}

// InvalidateOrganizationReuse implements contextfabric.ReuseInvalidator.
// It records the invalidation as a row in the separate, mutable
// acr.context_fabric_reuse_invalidations table -- never by rewriting
// anything in the immutable investigation-results table -- and is safe to
// call whether or not answer reuse is enabled on this Store.
//
// epoch is a COUNTER of invalidation events, not a derivative of the
// invalidated_at clock (Codex round-3 finding 3): every call here
// represents a real rebuild and must bump the epoch UNCONDITIONALLY, on
// every ON CONFLICT, with no timestamp predicate gating it. An earlier
// version guarded the bump on `invalidated_at < EXCLUDED.invalidated_at`
// to stop a rare out-of-order call from moving invalidated_at backward --
// but that same guard just as easily suppressed the bump for two calls
// landing at (or the second at/before) an equal clock_timestamp(), which
// silently left a stale result reusable through a rebuild the epoch never
// recorded. invalidated_at stays informational only now (still set to
// clock_timestamp() on every call, for operator visibility); it no longer
// gates whether epoch advances. The first-ever invalidation for an
// organization sets epoch to 1, one past SnapshotRebuildEpoch's 0
// baseline for a never-invalidated organization, so a snapshot captured
// before this call and one captured after it can never compare equal.
func (s *Store) InvalidateOrganizationReuse(ctx context.Context, orgID string) error {
	if s == nil || s.db == nil {
		return errors.New("pginvestigation: store is not configured")
	}
	orgID = strings.TrimSpace(orgID)
	if orgID == "" {
		return errors.New("pginvestigation: organization is required")
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO acr.context_fabric_reuse_invalidations (org_id, invalidated_at, epoch)
VALUES ($1, clock_timestamp(), 1)
ON CONFLICT (org_id) DO UPDATE
    SET invalidated_at = EXCLUDED.invalidated_at,
        epoch = acr.context_fabric_reuse_invalidations.epoch + 1`, orgID)
	if err != nil {
		return fmt.Errorf("invalidate organization reuse: %w", sanitizeError(err))
	}
	return nil
}

// equivalentPayloads reports whether two JSONB payloads decode to the same
// InvestigationResult. It cannot compare the raw bytes directly: PostgreSQL
// JSONB storage does not preserve object key order or formatting, so a
// byte-identical Save can read back different bytes than it wrote. Both
// sides are decoded then re-encoded through the same encoding/json code
// path (which sorts map keys and formats time.Time identically) so the
// comparison is over a canonical form rather than either payload's
// as-stored bytes.
func equivalentPayloads(existing, incoming []byte) (bool, error) {
	existingCanonical, err := canonicalize(existing)
	if err != nil {
		return false, fmt.Errorf("pginvestigation: decode stored investigation result: %w", err)
	}
	incomingCanonical, err := canonicalize(incoming)
	if err != nil {
		return false, fmt.Errorf("pginvestigation: decode candidate investigation result: %w", err)
	}
	return bytes.Equal(existingCanonical, incomingCanonical), nil
}

func canonicalize(payload []byte) ([]byte, error) {
	var result contextfabric.InvestigationResult
	if err := json.Unmarshal(payload, &result); err != nil {
		return nil, err
	}
	return json.Marshal(result)
}

// rejectExplicitNullDegradedReasons reports whether payload contains a
// literal `"coverage":{"degraded_reasons":null,...}` (P2, Codex delta
// review, CHAOS-3755). coverage.degraded_reasons is `omitempty` in Go and
// not in the Coverage schema's required set, so "absent" is the only
// schema-conformant way to skip it -- explicit null is not a valid array
// and violates the schema even though, once decoded into
// ContextFabricCoverage.DegradedReasons ([]string), it is indistinguishable
// from the omitted case (both become a nil slice). This check runs on the
// raw bytes specifically because that distinction stops existing the
// moment json.Unmarshal returns.
func rejectExplicitNullDegradedReasons(payload []byte) error {
	var probe struct {
		Coverage struct {
			DegradedReasons json.RawMessage `json:"degraded_reasons"`
		} `json:"coverage"`
	}
	if err := json.Unmarshal(payload, &probe); err != nil {
		return fmt.Errorf("decode for explicit-null check: %w", err)
	}
	if bytes.Equal(bytes.TrimSpace(probe.Coverage.DegradedReasons), []byte("null")) {
		return errors.New("coverage.degraded_reasons must be omitted or an array, not explicit null")
	}
	return nil
}

func sanitizeError(err error) error {
	if err == nil {
		return nil
	}
	if orgfence.Refused(err) {
		return orgfence.Classify(err)
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return fmt.Errorf("%w: %v", contextfabric.ErrUnavailable, err)
}
