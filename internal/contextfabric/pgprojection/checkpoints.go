package pgprojection

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	"github.com/full-chaos/dev-health-acr/internal/storage/orgfence"
)

// CheckpointStore is the production contextfabric.ProjectionCheckpointStore.
// The caller owns database construction; this package never parses or logs
// DSNs (repository convention, internal/storage/AGENTS.md).
type CheckpointStore struct {
	db *sql.DB
}

func NewCheckpointStore(db *sql.DB) (*CheckpointStore, error) {
	if db == nil {
		return nil, errors.New("pgprojection: checkpoint store requires a database")
	}
	return &CheckpointStore{db: db}, nil
}

func (s *CheckpointStore) LoadProjectionCheckpoint(ctx context.Context, orgID, source string) (contextfabric.ProjectionCheckpoint, error) {
	if s == nil || s.db == nil {
		return contextfabric.ProjectionCheckpoint{}, errors.New("pgprojection: checkpoint store is not configured")
	}
	orgID, source = strings.TrimSpace(orgID), strings.TrimSpace(source)
	if orgID == "" || source == "" {
		return contextfabric.ProjectionCheckpoint{}, errors.New("pgprojection: organization and source are required")
	}
	row := s.db.QueryRowContext(ctx, `
SELECT cursor, source_version, backend_watermark, updated_at, rows_applied, rebuild_owed
FROM acr.context_fabric_projection_checkpoints
WHERE org_id = $1 AND source = $2 AND epoch = 0`, orgID, source)
	checkpoint := contextfabric.ProjectionCheckpoint{OrgID: orgID, Source: source}
	err := row.Scan(&checkpoint.Cursor, &checkpoint.SourceVersion, &checkpoint.BackendWatermark, &checkpoint.UpdatedAt, &checkpoint.RowsApplied, &checkpoint.RebuildOwed)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		// Zero-value cursor: never projected. This is the sentinel
		// devhealthsource treats as "start a full snapshot".
		return checkpoint, nil
	case err != nil:
		return contextfabric.ProjectionCheckpoint{}, fmt.Errorf("load projection checkpoint: %w", sanitizeError(err))
	default:
		checkpoint.UpdatedAt = checkpoint.UpdatedAt.UTC()
		return checkpoint, nil
	}
}

// CompareAndSwapProjectionCheckpoint advances the durable checkpoint only
// when the row it reads back still matches the cursor the caller last
// observed (expected.Cursor).
//
// It does NOT dispatch on "expected.Cursor == \"\" means no row exists yet":
// that was wrong (CHAOS-3753 codex finding C1) -- a rebuild resets an
// EXISTING row's cursor back to "", so a later replay's expected.Cursor is
// also "" while a real row is present, and INSERT ... ON CONFLICT DO
// NOTHING against that already-existing row silently affects zero rows
// forever, permanently misreporting ErrProjectionConflict. Instead it
// always attempts the UPDATE (which matches an existing row regardless of
// what its cursor value is, including ""); only when that affects zero
// rows does it attempt the INSERT, which can only succeed if no row
// existed at all. Both affecting zero rows is a genuine conflict.
func (s *CheckpointStore) CompareAndSwapProjectionCheckpoint(ctx context.Context, expected, updated contextfabric.ProjectionCheckpoint) error {
	if s == nil || s.db == nil {
		return errors.New("pgprojection: checkpoint store is not configured")
	}
	if expected.OrgID != updated.OrgID || expected.Source != updated.Source || strings.TrimSpace(updated.OrgID) == "" || strings.TrimSpace(updated.Source) == "" {
		return errors.New("pgprojection: checkpoint compare-and-swap organization/source mismatch")
	}
	if updated.UpdatedAt.IsZero() {
		updated.UpdatedAt = time.Now().UTC()
	}
	updateResult, err := s.db.ExecContext(ctx, `
UPDATE acr.context_fabric_projection_checkpoints
SET cursor = $3, source_version = $4, backend_watermark = $5, updated_at = $6, rows_applied = $8, rebuild_owed = $9
WHERE org_id = $1 AND source = $2 AND epoch = 0 AND cursor = $7`,
		updated.OrgID, updated.Source, updated.Cursor, updated.SourceVersion, updated.BackendWatermark, updated.UpdatedAt, expected.Cursor, updated.RowsApplied, updated.RebuildOwed)
	if err != nil {
		return fmt.Errorf("advance projection checkpoint: %w", sanitizeError(err))
	}
	if rows, err := updateResult.RowsAffected(); err != nil {
		return fmt.Errorf("advance projection checkpoint rows affected: %w", sanitizeError(err))
	} else if rows == 1 {
		return nil
	}
	// No existing row matched (org_id, source, epoch=0, cursor=expected).
	// Either no row exists yet at all (first-ever checkpoint) or a row
	// exists with a different cursor (a genuine conflict). Try the insert;
	// ON CONFLICT DO NOTHING makes a racing first-ever insert -- or a row
	// that turned out to already exist -- lose cleanly rather than corrupt
	// the row.
	insertResult, err := s.db.ExecContext(ctx, `
INSERT INTO acr.context_fabric_projection_checkpoints (org_id, source, epoch, cursor, source_version, backend_watermark, updated_at, rows_applied, rebuild_owed)
VALUES ($1, $2, 0, $3, $4, $5, $6, $7, $8)
ON CONFLICT (org_id, epoch, source) DO NOTHING`,
		updated.OrgID, updated.Source, updated.Cursor, updated.SourceVersion, updated.BackendWatermark, updated.UpdatedAt, updated.RowsApplied, updated.RebuildOwed)
	if err != nil {
		return fmt.Errorf("advance projection checkpoint: %w", sanitizeError(err))
	}
	rows, err := insertResult.RowsAffected()
	if err != nil {
		return fmt.Errorf("advance projection checkpoint rows affected: %w", sanitizeError(err))
	}
	if rows != 1 {
		return contextfabric.ErrProjectionConflict
	}
	return nil
}

// LoadProjectionCheckpointForEpoch is LoadProjectionCheckpoint's CHAOS-3898
// S2a epoch-scoped counterpart (design brief §3.4): it reads the checkpoint
// set for a SPECIFIC epoch, not only the legacy epoch 0 the interface
// method above is pinned to. This is an ADDITIONAL exported method, not a
// change to contextfabric.ProjectionCheckpointStore's signature -- widening
// that interface would ripple through every existing implementation and
// test fake for a capability nothing in production calls yet (S2a ships
// the lifecycle CAS machinery and its own acceptance tests; wiring the
// projector to actually drive ticks against a build-target epoch's
// checkpoint set is S2/conversion work). Mirrors the optional-capability
// shape pginvestigation.Store already uses for AnswerReuseGate/
// ReuseInvalidator: one concrete type, several typed capabilities, each
// consumed only by the caller that needs it.
func (s *CheckpointStore) LoadProjectionCheckpointForEpoch(ctx context.Context, orgID string, epoch int64, source string) (contextfabric.ProjectionCheckpoint, error) {
	if s == nil || s.db == nil {
		return contextfabric.ProjectionCheckpoint{}, errors.New("pgprojection: checkpoint store is not configured")
	}
	orgID, source = strings.TrimSpace(orgID), strings.TrimSpace(source)
	if orgID == "" || source == "" || epoch < 0 {
		return contextfabric.ProjectionCheckpoint{}, errors.New("pgprojection: organization, non-negative epoch, and source are required")
	}
	row := s.db.QueryRowContext(ctx, `
SELECT cursor, source_version, backend_watermark, updated_at, rows_applied, rebuild_owed
FROM acr.context_fabric_projection_checkpoints
WHERE org_id = $1 AND source = $2 AND epoch = $3`, orgID, source, epoch)
	checkpoint := contextfabric.ProjectionCheckpoint{OrgID: orgID, Source: source, Epoch: epoch}
	err := row.Scan(&checkpoint.Cursor, &checkpoint.SourceVersion, &checkpoint.BackendWatermark, &checkpoint.UpdatedAt, &checkpoint.RowsApplied, &checkpoint.RebuildOwed)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		// Zero-value cursor for an epoch with no row yet: exactly the state
		// design brief §3.1 step 2 calls "open the target epoch's OWN
		// checkpoint set" -- there is nothing to reset because nothing was
		// ever written under this epoch, the same sentinel
		// LoadProjectionCheckpoint already uses for "never projected".
		return checkpoint, nil
	case err != nil:
		return contextfabric.ProjectionCheckpoint{}, fmt.Errorf("load projection checkpoint for epoch: %w", sanitizeError(err))
	default:
		checkpoint.UpdatedAt = checkpoint.UpdatedAt.UTC()
		return checkpoint, nil
	}
}

// CompareAndSwapProjectionCheckpointForEpoch is
// CompareAndSwapProjectionCheckpoint's epoch-scoped counterpart. expected
// and updated must carry the SAME (OrgID, Source, Epoch) -- see
// CompareAndSwapProjectionCheckpoint's own doc comment for why the UPDATE
// is always attempted first regardless of expected.Cursor, and why a
// zero-rows UPDATE falls through to an ON-CONFLICT-safe INSERT rather than
// dispatching on whether expected.Cursor is empty.
func (s *CheckpointStore) CompareAndSwapProjectionCheckpointForEpoch(ctx context.Context, expected, updated contextfabric.ProjectionCheckpoint) error {
	if s == nil || s.db == nil {
		return errors.New("pgprojection: checkpoint store is not configured")
	}
	if expected.OrgID != updated.OrgID || expected.Source != updated.Source || expected.Epoch != updated.Epoch ||
		strings.TrimSpace(updated.OrgID) == "" || strings.TrimSpace(updated.Source) == "" || updated.Epoch < 0 {
		return errors.New("pgprojection: checkpoint compare-and-swap organization/epoch/source mismatch")
	}
	if updated.UpdatedAt.IsZero() {
		updated.UpdatedAt = time.Now().UTC()
	}
	updateResult, err := s.db.ExecContext(ctx, `
UPDATE acr.context_fabric_projection_checkpoints
SET cursor = $4, source_version = $5, backend_watermark = $6, updated_at = $7, rows_applied = $9, rebuild_owed = $10
WHERE org_id = $1 AND source = $2 AND epoch = $3 AND cursor = $8`,
		updated.OrgID, updated.Source, updated.Epoch, updated.Cursor, updated.SourceVersion, updated.BackendWatermark, updated.UpdatedAt, expected.Cursor, updated.RowsApplied, updated.RebuildOwed)
	if err != nil {
		return fmt.Errorf("advance projection checkpoint for epoch: %w", sanitizeError(err))
	}
	if rows, err := updateResult.RowsAffected(); err != nil {
		return fmt.Errorf("advance projection checkpoint for epoch rows affected: %w", sanitizeError(err))
	} else if rows == 1 {
		return nil
	}
	insertResult, err := s.db.ExecContext(ctx, `
INSERT INTO acr.context_fabric_projection_checkpoints (org_id, source, epoch, cursor, source_version, backend_watermark, updated_at, rows_applied, rebuild_owed)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
ON CONFLICT (org_id, epoch, source) DO NOTHING`,
		updated.OrgID, updated.Source, updated.Epoch, updated.Cursor, updated.SourceVersion, updated.BackendWatermark, updated.UpdatedAt, updated.RowsApplied, updated.RebuildOwed)
	if err != nil {
		return fmt.Errorf("advance projection checkpoint for epoch: %w", sanitizeError(err))
	}
	rows, err := insertResult.RowsAffected()
	if err != nil {
		return fmt.Errorf("advance projection checkpoint for epoch rows affected: %w", sanitizeError(err))
	}
	if rows != 1 {
		return contextfabric.ErrProjectionConflict
	}
	return nil
}

// SetProjectionRebuildOwed records, on the existing (org, epoch, source)
// checkpoint row, that a version refusal left a rebuild owed. It never creates
// a row: a refusal is only possible against an existing checkpoint, and an
// invented row would carry an empty cursor that reads as "never projected".
// The checkpoint CAS writes the flag its caller carries: a batch advance carries false, a reset or claim carries the loaded value. There is deliberately no clear method.
// The write is guarded by expected's cursor and source version, the
// checkpoint the refusal read: a row another writer moved since (or no row)
// affects nothing and returns contextfabric.ErrProjectionConflict.
func (s *CheckpointStore) SetProjectionRebuildOwed(ctx context.Context, orgID string, epoch int64, source string, expected contextfabric.ProjectionCheckpoint) error {
	if s == nil || s.db == nil {
		return errors.New("pgprojection: checkpoint store is not configured")
	}
	orgID, source = strings.TrimSpace(orgID), strings.TrimSpace(source)
	if orgID == "" || source == "" || epoch < 0 {
		return errors.New("pgprojection: organization, non-negative epoch, and source are required")
	}
	result, err := s.db.ExecContext(ctx, `
UPDATE acr.context_fabric_projection_checkpoints
SET rebuild_owed = true
WHERE org_id = $1 AND source = $2 AND epoch = $3 AND cursor = $4 AND source_version = $5`, orgID, source, epoch, expected.Cursor, expected.SourceVersion)
	if err != nil {
		return fmt.Errorf("mark projection rebuild owed: %w", sanitizeError(err))
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("mark projection rebuild owed rows affected: %w", sanitizeError(err))
	}
	if rows != 1 {
		return contextfabric.ErrProjectionConflict
	}
	return nil
}

// MarkProjectionRebuildOwed is the epoch-0 form of SetProjectionRebuildOwed.
func (s *CheckpointStore) MarkProjectionRebuildOwed(ctx context.Context, orgID, source string, expected contextfabric.ProjectionCheckpoint) error {
	return s.SetProjectionRebuildOwed(ctx, orgID, 0, source, expected)
}

// DeleteEpochCheckpoints removes every checkpoint row for (orgID, epoch) --
// the WHOLE checkpoint set a retired epoch's graph key carried, deleted
// together with its GRAPH.DELETE by the retire executor (design brief
// §3.5's "delete-together promise"). The retire executor's own final-key
// guard (which epoch != the organization's CURRENT active epoch) is the
// safety check that gates this call being reached at all -- this method
// itself only refuses a negative epoch (never legitimately reachable) and
// otherwise deletes whatever epoch it is told to, INCLUDING epoch 0: an
// organization's first-ever flip (0 -> 1) legitimately retires epoch 0's
// checkpoint set exactly like any later abandoned epoch, once epoch 0 is
// no longer the active one.
func (s *CheckpointStore) DeleteEpochCheckpoints(ctx context.Context, orgID string, epoch int64) error {
	if s == nil || s.db == nil {
		return errors.New("pgprojection: checkpoint store is not configured")
	}
	orgID = strings.TrimSpace(orgID)
	if orgID == "" {
		return errors.New("pgprojection: organization is required")
	}
	if epoch < 0 {
		return errors.New("pgprojection: epoch must be non-negative")
	}
	if _, err := s.db.ExecContext(ctx, `
DELETE FROM acr.context_fabric_projection_checkpoints
WHERE org_id = $1 AND epoch = $2`, orgID, epoch); err != nil {
		return fmt.Errorf("delete epoch projection checkpoints: %w", sanitizeError(err))
	}
	return nil
}

// ForEpoch returns a contextfabric.ProjectionCheckpointStore VIEW bound to
// ONE fixed epoch, implemented by delegating to LoadProjectionCheckpointForEpoch/
// CompareAndSwapProjectionCheckpointForEpoch above (CHAOS-3898 S2a-2, design
// brief §3.4: "the projector reads/advances the set of the epoch it is
// WRITING -- active epoch in steady state; target epoch while a build is
// open").
//
// This is deliberately a VIEW, not an interface change: contextfabric.
// ProjectionWorker and contextfabric.ProjectionCheckpointStore are untouched
// (no epoch parameter added anywhere in the domain layer), so a caller that
// wants epoch-scoped ticking simply constructs a fresh
// contextfabric.ProjectionWorker bound to this view instead of to the plain
// (epoch-0-pinned) CheckpointStore -- exactly the pattern
// projectionrun.Coordinator's own workerFor uses. epoch=0 still returns a
// working view (equivalent to the plain store, since epoch 0 is the legacy
// row set both paths read/write identically), so callers never need to
// special-case it.
func (s *CheckpointStore) ForEpoch(epoch int64) contextfabric.ProjectionCheckpointStore {
	return epochCheckpointView{store: s, epoch: epoch}
}

type epochCheckpointView struct {
	store *CheckpointStore
	epoch int64
}

func (v epochCheckpointView) LoadProjectionCheckpoint(ctx context.Context, orgID, source string) (contextfabric.ProjectionCheckpoint, error) {
	return v.store.LoadProjectionCheckpointForEpoch(ctx, orgID, v.epoch, source)
}

func (v epochCheckpointView) CompareAndSwapProjectionCheckpoint(ctx context.Context, expected, updated contextfabric.ProjectionCheckpoint) error {
	expected.Epoch, updated.Epoch = v.epoch, v.epoch
	return v.store.CompareAndSwapProjectionCheckpointForEpoch(ctx, expected, updated)
}

func (v epochCheckpointView) MarkProjectionRebuildOwed(ctx context.Context, orgID, source string, expected contextfabric.ProjectionCheckpoint) error {
	return v.store.SetProjectionRebuildOwed(ctx, orgID, v.epoch, source, expected)
}

func (v epochCheckpointView) ListProjectionCheckpoints(ctx context.Context, orgID string) ([]contextfabric.ProjectionCheckpoint, error) {
	return v.store.ListProjectionCheckpointsForEpoch(ctx, orgID, v.epoch)
}

var _ contextfabric.ProjectionCheckpointStore = epochCheckpointView{}

// ListProjectionCheckpoints lists every epoch-0 checkpoint row for orgID --
// see ListProjectionCheckpointsForEpoch.
func (s *CheckpointStore) ListProjectionCheckpoints(ctx context.Context, orgID string) ([]contextfabric.ProjectionCheckpoint, error) {
	return s.ListProjectionCheckpointsForEpoch(ctx, orgID, 0)
}

// ListProjectionCheckpointsForEpoch lists, sorted by source, every checkpoint
// row for (orgID, epoch), each exactly as stored: the source name and the
// source version are returned untouched (no trimming), because the epoch
// activation guard (projectionrun.Coordinator) judges what the epoch
// recorded, and a normalized name or version could hide a row or make two
// different producer identities compare equal.
func (s *CheckpointStore) ListProjectionCheckpointsForEpoch(ctx context.Context, orgID string, epoch int64) ([]contextfabric.ProjectionCheckpoint, error) {
	if s == nil || s.db == nil {
		return nil, errors.New("pgprojection: checkpoint store is not configured")
	}
	orgID = strings.TrimSpace(orgID)
	if orgID == "" || epoch < 0 {
		return nil, errors.New("pgprojection: organization and a non-negative epoch are required")
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT source, cursor, source_version, backend_watermark, updated_at, rows_applied, rebuild_owed
FROM acr.context_fabric_projection_checkpoints
WHERE org_id = $1 AND epoch = $2
ORDER BY source ASC`, orgID, epoch)
	if err != nil {
		return nil, fmt.Errorf("list projection checkpoints: %w", sanitizeError(err))
	}
	defer rows.Close()
	var out []contextfabric.ProjectionCheckpoint
	for rows.Next() {
		checkpoint := contextfabric.ProjectionCheckpoint{OrgID: orgID, Epoch: epoch}
		if err := rows.Scan(&checkpoint.Source, &checkpoint.Cursor, &checkpoint.SourceVersion, &checkpoint.BackendWatermark, &checkpoint.UpdatedAt, &checkpoint.RowsApplied, &checkpoint.RebuildOwed); err != nil {
			return nil, fmt.Errorf("list projection checkpoints: %w", sanitizeError(err))
		}
		checkpoint.UpdatedAt = checkpoint.UpdatedAt.UTC()
		out = append(out, checkpoint)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list projection checkpoints: %w", sanitizeError(err))
	}
	return out, nil
}

var (
	_ contextfabric.ProjectionRebuildOwedMarker = epochCheckpointView{}
	_ contextfabric.ProjectionRebuildOwedMarker = (*CheckpointStore)(nil)
	_ contextfabric.ProjectionCheckpointLister  = (*CheckpointStore)(nil)
	_ contextfabric.ProjectionCheckpointLister  = epochCheckpointView{}
)

func sanitizeError(err error) error {
	if orgfence.Refused(err) {
		return orgfence.Classify(err)
	}
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return fmt.Errorf("%w: %v", contextfabric.ErrUnavailable, err)
}
