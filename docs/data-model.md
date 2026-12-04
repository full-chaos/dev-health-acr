# ACR operational data model

ACR reads Dev Health engineering evidence from ClickHouse and owns only its operational state in PostgreSQL.

## Read-only evidence boundary

The Go `EvidenceStore` resolves and queries:

- repositories and freshness;
- work graph edges and provenance;
- work items, pull requests, commits, and files;
- review outcomes and AI workflow runs;
- deployments and incidents;
- hotspot, churn, CI, and other packet signals.

No HTTP handler embeds raw ClickHouse SQL. Versioned adapters return typed evidence bundles and record a `query_version` in every packet.

## PostgreSQL schema

`migrations/postgres/0001_acr_core.sql` creates the isolated `acr` schema:

| Table | Purpose | Default retention |
| --- | --- | --- |
| `acr.client_credentials` | Hashed `fcacr_` credentials, scopes, repo allowlists, lifecycle metadata, immutable issuance provenance (client class, approving user, OAuth client; the issuance-provenance change; for the browser class also its web session and token family) | Until revoked/administratively removed |
| `acr.browser_token_families`, `acr.browser_refresh_tokens` | Browser token families and single-use refresh tokens by SHA-256 hash, with the rotation seed of a consumed token | Until the family ends; purge of ended families is a follow-up |
| `acr.context_packet_snapshots` | Immutable validated packet replay snapshots | 30 days |
| `acr.agent_episodes` | Idempotent append-only agent-run evidence and redaction tombstones | 90 days |
| `acr.audit_events` | Credential, read, denial, write, redaction, and purge audit trail | Policy-defined |
| `acr.context_fabric_projection_checkpoints` (`0006`) | Per-organization, per-source graph projection cursor | Mutable operational state, no retention |
| `acr.context_fabric_projection_rebuild_markers` (`0007`) | Crash-resumable marker for an in-progress graph rebuild | Deleted when the rebuild completes |
| `acr.context_fabric_investigation_results` (`0009`) | Immutable persisted `context_fabric_investigation_result.v1` snapshots (`internal/contextfabric/pginvestigation`), read back for `PriorSubjectReceipts` follow-up binding. The `commit_gate_version` column (`0031`) is served on the read as `versions.commit_gate_version`; NULL (a row stored before the commit gate) is served as an absent field. `0011` adds indexed, save-time-only reuse-key columns (`question_hash`, `contract_version`, `projection_version`, `model_identity`, `source_watermarks`, `invalidation_epoch`) alongside the immutable `payload` -- the answer-reuse work answer reuse; `invalidation_epoch` is the organization's rebuild-invalidation epoch (see `context_fabric_reuse_invalidations` below) as of the SAME moment `source_watermarks` was captured, closing a race a `created_at`-vs-`invalidated_at` timestamp comparison alone could not (Codex round-2 finding #7) | Immutable; no purge path yet |
| `acr.context_fabric_org_model_config` (`0010`) | Retired: no acr code reads or writes it (BYO config lives in the ops settings store). The table stays until a separate drop | Not written |
| `acr.context_fabric_model_execution_receipts` (`0010`) | Insert-only `ModelExecutionReceipt` durable sink (`internal/contextfabric/pgmodelreceipts`), one row per model call | Append-only; no purge path yet |
| `acr.context_fabric_reuse_invalidations` (`0011`) | One row per organization: the completion time of its most recent projection rebuild, plus a monotonic `epoch` counter bumped on every invalidation. Answer-reuse work answer reuse requires a stored result's own `invalidation_epoch` (captured at save time) to still equal this organization's current `epoch` -- true only if no rebuild landed between that result's snapshot capture and the reuse lookup, since a rebuild's `backend_watermark` is not guaranteed to differ from what it purged (D15) and a timestamp comparison alone cannot see a rebuild racing an in-flight investigation (Codex round-2 finding #7) . `0012` bumps every organization with an existing investigation result exactly once at deploy: a fallback-produced result saved before that migration's genkitruntime fix is labeled with the PRIMARY model's identity, not the model that actually produced it, and this one-time cutover keeps such a row from being served under a chain the true producer may no longer belong to. | Mutable operational state, no retention |

The database does not hold plaintext bearer secrets or raw transcripts; `credential_ciphertext` is AES-256-GCM sealed, never plaintext.

## Tenant and repository isolation

Every store call receives a validated `Principal`. `org_id` and repository access are derived from authentication and never trusted from request payloads. Evidence expansion rechecks both dimensions even when the caller already owns the packet that contained the reference.

## Idempotency

`agent_episodes` has unique constraints on `(org_id, idempotency_key)` and `(org_id, client_episode_id)`. An identical retry returns the existing record. Reusing a key for a conflicting body returns `409`.

## Privacy lifecycle

Normal packet and episode history is immutable. Administrative redaction replaces sensitive payload fields and marks `redaction_state=redacted`. Expiry/purge leaves a minimal `purged_tombstone` when an audit record must remain.
