-- Durable refused-build count on the organization's graph lifecycle row. The
-- count of consecutive builds the epoch activation guard refused used to live
-- only in the projector process, so a restart gave a diverged organization a
-- fresh budget of full build + abort cycles.
--
-- The count is keyed (org_id, refused_builds_epoch, refused_builds_versions):
-- it is valid only while refused_builds_epoch equals active_epoch, so any
-- move of active_epoch voids it, also one by a binary that predates these
-- columns. An abort keeps active_epoch, so the count goes up. The flip CAS
-- also clears it, so a rollback to the counted epoch does not bring it back. refused_builds_versions is an opaque digest
-- of the source version set the binary reported; another digest restarts the
-- count.
--
-- Additive: refused_builds NOT NULL DEFAULT 0 and two nullable columns leave
-- every existing row as "nothing refused" with no table rewrite. A binary that
-- predates these columns ignores them. lock_timeout: past 5s behind a long
-- holder the migration fails (SQLSTATE 55P03) and the roll can retry.
--
-- No inline BEGIN/COMMIT: migrations/postgres/runner.go's applyMigration
-- already wraps this file in its own transaction.
SET LOCAL lock_timeout = '5s';

ALTER TABLE acr.context_fabric_graph_lifecycle
    ADD COLUMN IF NOT EXISTS refused_builds INTEGER NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS refused_builds_epoch BIGINT,
    ADD COLUMN IF NOT EXISTS refused_builds_versions TEXT;
