# ACR developer and operator guide

This guide is for ACR service owners and the developers who run its
local MCP sidecar. ACR is a separate private hosted Go API (`acr-api`) plus a
host-local STDIO MCP binary (`acr-mcp`). It is not packaged or distributed by
`dev-health-ops`; Ops remains the evidence and entitlement source, and
External Push remains a separate source-fact ingestion API.

Read this guide with [service shell](service-shell.md),
[authentication](authentication.md), [MCP sidecar](mcp-sidecar.md),
[read API](read-api.md), [observability](observability.md), and
[container images](container-images.md). Evidence URLs are references only;
neither ACR nor its sidecar fetches them.

## Ownership and supported boundaries

| Concern | Owner / boundary |
| --- | --- |
| Engineering evidence and product entitlement | Dev Health Ops; ClickHouse is read-only to ACR |
| ACR credentials, packets, audits, and migrations | Private ACR hosted deployment and ACR PostgreSQL |
| Human inspection | `dev-health-web` |
| Agent integration | A locally installed `acr-mcp` process over STDIO, or the opt-in hosted `acr-mcp` (stateless Streamable HTTP, Kubernetes only) |
| External fact ingestion | External Push; not the ACR API |

The deployment artifacts require caller-provided PostgreSQL, ClickHouse,
entitlement, Gateway, and Secrets. They do not provision those dependencies,
and `acr-mcp` runs on Kubernetes only as the opt-in hosted workload described in
`deploy/README.md`; there is no Compose service for it.

## Developer getting started

Run the offline contract and documentation gates before changing contracts,
deployment artifacts, or this guide:

```bash
bash scripts/docs/verify.sh
make contract-test
make verify
```

The stock API binary refuses to start at all without the complete hosted
runtime bundle, unless the explicit local-development opt-out is set. It is
useful for process and probe development this way, but not as a production
configuration:

```bash
# Backing stores are required by default in every environment now; probing
# the stock binary without one needs the explicit ACR_LOCAL_COMPOSITION_READY
# dev opt-out (development only) -- without it the process refuses to start.
# The listen address stays loopback-only by default regardless of this flag
# (they are independent knobs): do NOT set ACR_ADDR to a wildcard here, or
# this probe becomes reachable from every interface on the host.
ACR_LOCAL_COMPOSITION_READY=true go run ./cmd/acr-api serve
curl http://127.0.0.1:8080/healthz
curl http://127.0.0.1:8080/readyz
```

Use the Compose acceptance driver for a full local edge-TLS fixture. Its root
Compose input belongs to the caller's Dev Health checkout; the ACR overlay is
the checked-in file below. The helper creates ephemeral credentials and secret
files itself, and tears down only its isolated `acr-e2e-*` project:

```bash
bash scripts/docs/clean-room.sh --mode compose \
  --compose ../compose.yml \
  --overlay deploy/compose/acr.compose.yml
```

The Compose overlay requires an immutable `ACR_IMAGE` and the file-backed
inputs listed in `deploy/compose/acr.compose.yml`. Do not put secret values in
an environment file or command line. Compose routes the local API through its
TLS fixture; the `http://localhost` readiness probe is container-internal and
is not a production endpoint.

`make verify`'s `go test ./...` also starts real, ephemeral ClickHouse
containers via `testcontainers-go` for
`internal/contextfabric/devhealthfacts`/`devhealthsource`'s own integration
tests, with no environment gate; `cmd/acr-api`'s hosted fixture runs the
same way but only under `make hosted-integration`
(`ACR_HOSTED_INTEGRATION=1`), CI's own separate job. The image tag and the
minimum accepted `SELECT version()` floor are one constant,
`internal/chfixture` (ruled 2026-08-29 "26"): CI runs against
the same major.minor line as prod (26.7+; prod floats on `latest`,
Engine-version change) instead of an old engine two majors behind. The portability
contract that old floor used to enforce as a side effect — every
`JOIN ... ON` clause is a plain column-equality conjunction, never `OR`, a
function-predicate, or a bare literal — is enforced statically instead, by
`internal/chfixture.JoinONViolations` and
`TestChaos4549AllJoinOnClausesArePortable` in both `devhealthfacts` and
`devhealthsource`.

## Hosted deployment configuration

See [acr-api workload token](acr-api-workload-token.md) for credential choice, outbox publishing, migration, and rollback.

### TLS, origins, and web assertions

Production caller configuration must use immutable image digests. Internal
PostgreSQL, ClickHouse, and entitlement transports follow their explicit DSNs
and origins and may use ordinary private-network plaintext. When an internal
dependency explicitly selects TLS, configure its CA bundle as needed. The
hosted API's externally published origin remains configured by the caller's
TLS-terminating Gateway and is not an ACR API runtime default.

Trusted web assertions are enabled only as a complete set:

```text
ACR_WEB_ASSERTION_ISSUER
ACR_WEB_ASSERTION_AUDIENCE
ACR_WEB_ASSERTION_JWKS_FILE
```

The JWKS is local public key material. Each key may carry an optional
`retire_after` member: an RFC 3339 UTC string such as
`"2026-01-02T03:04:05Z"` (zero offset, no leap second; a `:60` second is
refused), the same value as the ops registry row's `retire_after`. A key
without it has no time bound. A key with it verifies only while now is before
`retire_after`; at that instant and after, an assertion signed with it is
refused like an unknown `kid` (bare 401) and one Warn line of class
`web_assertion_key_retired` names the `kid` and `retire_after` (never key
material). A `retire_after` more than 24 hours after now is refused the same
way: it is not a bounded overlap (the ceiling equals the ops
`AssertionOverlapCeiling`). There is no clock skew on `retire_after`. A
malformed member refuses the whole document, as a bad key does. The file is
reread on every assertion, so a change takes effect on the next one.

Rotate in this order:

1. Add the new public key (no `retire_after`) to the acr JWKS.
2. Record the row with the ops verb.
3. Move web's `kid` and key together, so web signs with the new key.
4. Set `retire_after` on the old key, at most 24 hours ahead.
5. Remove the old key after `retire_after`.

The same steps, with checks and rollback, are in the
[assertion key rotation runbook](runbooks/assertion-key-rotation.md).

Used assertion ids live in PostgreSQL
(`acr.web_assertion_replays`), so every acr-api pod refuses a replay; the
runtime role needs SELECT, INSERT and DELETE on it (`grant-runtime-acl`).

### Secrets and credentials

Use pre-existing Secret references in Helm and Kustomize and owner-only regular
files for local `_FILE` inputs. ACR rejects direct and `_FILE` values supplied
together, symlinks, and files writable by group or others. Never commit,
print, or paste bearer values, DSNs, password values, evidence signing keys, or
entitlement tokens.

`agent_context_runtime` is an organization entitlement, not a credential. ACR
credentials use the `fcacr_` format and explicitly grant repository selectors
and `context:read`, `evidence:read`, or `episode:write` scopes. Create, rotate,
and revoke them through the authenticated credential-administration boundary;
the plaintext value is returned only at issuance. Rotation supports at most a
15-minute overlap. After revocation commits, new requests reject the token;
in-flight requests are not cancelled.

When a token is lost, an operator revokes the credential without the bearer:
`acr-api credentials revoke --org-id <org> --credential-id <id> [--reason <text>] [--actor <id>]`
(runtime DSN from `ACR_POSTGRES_DSN`; find the id with `credentials list --org-id <org> --json`).
It uses the same storage path as the self-revoke route, so the token is
rejected at once. The audit event records actor type `operator` (actor id
defaults to `operator`) and the reason. An unknown id exits non-zero with
`not found`; an already-revoked id exits non-zero with `already revoked`.

The steps, the checks and the numbers measured in a drill are in the
[credential revoke runbook](runbooks/credential-revoke.md).

### Context Fabric projection worker (`acr-projector`)

`cmd/acr-projector` is a dedicated binary, independently deployed and scaled
from `acr-api`, that runs `internal/contextfabric/projectionrun.Coordinator`
against every configured organization: it reads canonical Dev Health data
(`internal/contextfabric/devhealthsource`, ClickHouse + `acr.agent_episodes`)
and applies it to the graph backend. The graph backend is FalkorDB,
self-hosted (`internal/contextfabric/falkorgraph`,
[ADR 0009](adr/0009-context-fabric-falkordb-graph-adapter.md)), and needs
no external credential to run. See
[the design note](design/context-fabric-projection-worker.md) for the
projection worker's own full shape and open follow-ups (Team/Project
projection, org auto-discovery), and
[the FalkorDB adapter design note](design/context-fabric-falkordb-adapter.md)
for the backend's own shape.

It is compiled into the same image as `acr-api` (`Dockerfile`'s `acr-api`
target also contains `/usr/local/bin/acr-projector`, exactly like
`acr-migrate`) and run with its entrypoint overridden — Compose's
`acr-projector` service and Helm's `contextFabric.projector.enabled`
Deployment both do this directly; neither introduces a helper script.

**Two independent enable/disable levers, on purpose:**

- `contextFabric.projector.enabled` (Helm) / the Compose service itself —
  whether the workload exists at all.
- `ACR_CONTEXT_FABRIC_PROJECTION_ENABLED` (`contextFabric.projector.projectionEnabled`
  in Helm) — the running process's own master switch. When false, the
  coordinator loop never starts; `/healthz`/`/readyz` still serve, reporting
  `projection_enabled: false`. This is the rollback lever: flip it off
  (or scale the Deployment to zero) without touching `acr-api` or the graph
  backend.

**Readiness during a cold organization's first projection.** `/readyz` on
`acr-projector` is backend health plus checkpoint/graph agreement: the
`postgres`, `clickhouse` and `falkordb` checks, and `projection_liveness`,
which reports not-ready only when a durable checkpoint carries a backend
watermark that the graph no longer holds. Drain progress is never a
readiness input, and a tick that runs out of time does not stop the process
(`drain_yield_reason` is a log field; the next tick resumes). A large first
projection therefore stays Ready while it drains.
`TestLivenessCheckStaysLiveWhileColdOrgFirstProjectionDrains` pins this. Probe
values of record (`deploy/helm/acr/templates/projector-deployment.yaml`):
readiness and liveness `periodSeconds: 10`, `timeoutSeconds: 3`,
`failureThreshold: 3`; startup probe on `/readyz`, `periodSeconds: 5`,
`failureThreshold: 30`. The checks run in series inside one probe request, so
a slow graph read can exhaust the 3 s timeout; if a projector log shows a
`/readyz` 503 during a first projection, report it with the log line.

Both Compose and Helm default `ACR_CONTEXT_FABRIC_PROJECTION_ENABLED` to
`false`. Reaching a healthy, running-but-disabled `acr-projector` is
therefore the expected out-of-the-box state — the same "an unset dependency
must never fail closed" posture as `falkorgraph.Configured`, because:

- the `falkordb` Compose service (ADR 0009) is profile-gated
  (`context-fabric-graph`), disabled unless an operator opts in, so local
  development and CI do not pay for a graph database by default;
- `ACR_CONTEXT_FABRIC_PROJECTOR_ORG_IDS` (`contextFabric.projector.orgIds`)
  is a static allowlist, empty by default, and organization auto-discovery
  (below) is off by default — so an out-of-the-box projector has no
  organizations to project and says so.

**Organization auto-discovery (`ACR_CONTEXT_FABRIC_PROJECTOR_ORG_DISCOVERY`,
`contextFabric.projector.orgDiscovery`, default `false`).** With it on, the
projector re-reads the eligible organization set from ClickHouse at the
start of every poll and projects the **union** of that set and the static
allowlist, so a newly onboarded tenant gets a graph without a redeploy.
With it on, an empty `ACR_CONTEXT_FABRIC_PROJECTOR_ORG_IDS` is accepted;
with it off, enabling projection without an allowlist is still refused at
startup.

Discovering an organization id is not the same as giving it a graph. An
organization is admitted only if it owns at least one `repos` row and its
newest canonical activity (`repos.last_synced`, `work_items.updated_at`,
`git_pull_requests.last_synced`) falls inside
`ACR_CONTEXT_FABRIC_PROJECTOR_ORG_ACTIVITY_WINDOW`
(`contextFabric.projector.orgActivityWindow`, default `720h`). `0s`
disables the activity condition; a negative value is refused at startup.
`ACR_CONTEXT_FABRIC_PROJECTOR_ORG_DISCOVERY_DENY_IDS`
(`contextFabric.projector.orgDiscoveryDenyIds`) excludes named
organizations outright. All three filter the DISCOVERED set only —
`ACR_CONTEXT_FABRIC_PROJECTOR_ORG_IDS` is an always-include allowlist and
is never filtered, so an organization you pin by hand is projected even if
it is dormant or denied.

What to watch once it is on:

- `context_fabric: projection organization discovery` (Info, one per tick)
  carries `org_discovery_outcome=succeeded`, `orgs_static`,
  `orgs_discovered`, `orgs_effective`, `orgs_new`, `orgs_skipped` and a
  per-reason count (`orgs_skipped_no_repo`, `orgs_skipped_inactive`,
  `orgs_skipped_denied`) present on every line, at zero when a reason did
  not fire. A tenant appearing shows up as `orgs_new` > 0 on exactly one
  tick.
- `context_fabric: projection organization skipped` (Info) names each
  excluded organization with its `org_skip_reason`. It is capped at 20 per
  tick — `skipped_truncated: true` on the summary line says the cap bit —
  but the window ROTATES, so every excluded organization is named within
  `ceil(skipped/20)` ticks (about a minute at the default poll interval).
  The per-reason counts are never capped.
- `org_discovery_outcome=failed` on a deployment with more than 10,000
  organizations means the eligibility read came back saturated and the set
  could not be known to be complete. The projector keeps its last-known
  set and adopts nothing new until that is resolved — a capacity decision,
  not a limit to raise silently.
- A tenant you expected and do not see: check `orgs_skipped_inactive`
  first. Both data conditions are reversible with no operator action — one
  new row inside the window admits the organization on the very next tick.
- `context_fabric: projection organization discovery failed` (Warn) carries
  the same fields plus `failure_class`. `org_discovery_outcome=failed`
  means the last-known set was retained and the tick went ahead normally —
  discovery never shrinks the served set on a failed read.
  `failed_no_prior_set` means discovery has never yet succeeded in this
  process, so only the static allowlist is being served.
- `acr-projector rebuild --org` / `rollback --org` refresh discovery once
  before admitting the organization, so a discovered tenant can be rebuilt
  by hand without being added to the allowlist first.

To actually run it: bring up the `falkordb` Compose service
(`docker compose --profile context-fabric-graph up`), set
`ACR_CONTEXT_FABRIC_PROJECTION_ENABLED=true`, supply
`ACR_CONTEXT_FABRIC_PROJECTOR_ORG_IDS` (or set
`ACR_CONTEXT_FABRIC_PROJECTOR_ORG_DISCOVERY=true`), and point
`ACR_CONTEXT_FABRIC_FALKOR_ADDR` at it (e.g. `falkordb:6379`) — FalkorDB is
self-hosted and needs no external credential at all (ADR 0009);
`ACR_CONTEXT_FABRIC_FALKOR_PASSWORD` stays optional and empty by default,
matching FalkorDB's own no-auth default. Both `cmd/acr-projector` and
`cmd/acr-api`'s hosted runtime composition construct a `falkorgraph.Adapter`
from this same env contract; Helm's `contextFabric.falkor.*` values wire
both the projector and `acr-api` Deployments the same way.

**Local Compose bring-up: always pass `--env-file ops/.env`
to every `docker compose` command that starts or recreates `acr-projector`
or `acr-api`.** Without it, any `${VAR:-}`-style substitution in a local
`compose.override.yml` (e.g. `ACR_CONTEXT_FABRIC_EMBED_API_KEY:
${OPENAI_API_KEY:-}`) resolves to the DEFAULT (blank) instead of the real
value `ops/.env` carries -- even though `ops/.env` itself has always had
a real value, a shell that started `acr-projector` without `--env-file`
substituted blank silently. The observed incident: a full graph rebuild
ran to completion with the embedder CONFIGURED (base URL set) but the
credential blank, and the only symptom was `embedded:0` on every
projection batch -- every organization's existing vectors cleared,
one batch at a time, with no error and no failed health check. This class
is now also guarded in code (`internal/contextfabric/embedprovider`'s
`ACR_CONTEXT_FABRIC_EMBED_ALLOW_NO_CREDENTIAL`, the blank-embed-credential guard): a configured
embedder with a blank credential now fails loudly at startup instead of
silently degrading, but a correct `--env-file` is still what makes the
credential resolve to the real value in the first place, and this class
also affects `acr-api`'s `ACR_CONTEXT_FABRIC_MODEL_API_KEY` the same way
(no code-level guard added there in this pass).

**Graph-cutover rehearsal item 3 / the embed-retry change: a TRANSIENT embed failure (a network
blip, a rate limit, one bad tick) no longer clears vectors on the first
try.** `embedProjectionBatch` bounds a short retry
(`ACR_CONTEXT_FABRIC_FALKOR_EMBED_FAILURE_MAX_RETRIES`, default `2`, with
`ACR_CONTEXT_FABRIC_FALKOR_EMBED_FAILURE_RETRY_BACKOFF` between attempts,
default `200ms`) before falling back to the existing clear-and-degrade
behavior -- unchanged for a PERSISTENT failure (an auth/4xx error, or this
package's own response-shape/dimension/model-identity checks), which is
never retried, because an identical request gets an identical answer.
Separately, a SUSTAINED run of
`ACR_CONTEXT_FABRIC_FALKOR_EMBED_FAILURE_ESCALATE_AFTER` (default `5`)
consecutive failing batches for one organization now escalates to an
ERROR-level `RecordVectorProjectionEmbedFailuresEscalated` signal, distinct
from the routine per-batch WARN a single cleared batch already emits --
so an outage like the one above is loud well before an operator would
otherwise notice only by scrolling WARN lines. All three are ACTIVE by
default in every real deployment (`ConfigFromEnv` applies the `2`/`200ms`/`5`
defaults above whenever the corresponding env var is unset) -- unset does
NOT mean disabled. Only a `Config` literal built directly, bypassing
`ConfigFromEnv` entirely (the shape most existing unit tests use), gets the
zero value and stays byte-identical to pre-embed-retry-change behavior (no retry,
no escalation); no shipped composition root does this.

If you maintain the workspace root's own `compose.override.yml` (untracked
local config, outside every repo, so it carries no durable comment of its
own): its `falkordb` service's volume must mount at the SAME path the
image's `FALKORDB_DATA_PATH` writes to -- see `deploy/compose/acr.compose.yml`'s
own `acr_falkordb_data` volume comment for the exact path and
copy it verbatim, do not shorten or guess it. Mounting at any other path
(a plausible-looking `/data`, for instance) is a **silent persistence
no-op**: the vendored image's `run.sh` entrypoint never writes there, so
`docker compose down`/recreate loses every organization's graph with no
error at any point, discovered only when a later read comes back empty or
a rebuild that "shouldn't have been necessary" turns out to be the only
way to recover. This doc is the durable record of that requirement since
the override file itself is not committed anywhere.

Reads (`internal/contextfabric.GraphReader`,
the investigation endpoint) are a completely independent enablement:
`ACR_CONTEXT_FABRIC_GRAPH_READS_ENABLED` (`config.GraphReadsEnabledEnvVar`),
wired by the fact-planning work's hosted composition
(`internal/runtime/hosted.buildContextFabricInvestigator`). Set it to `true`
alongside the same graph backend configuration above to register `POST
/api/v1/context-fabric/investigations`; leave it `false` (the default) and
the route stays registered but returns 503 (`api.handleRuntimeUnavailable`)
for every request. Answering also needs a model provider, which is a third
independent enablement — see the next section.

**Single-flight per organization** (the projection-pipeline work acceptance amendment):
the coordinator holds a PostgreSQL advisory lock
(`projectionrun.PostgresOrgLocker`, `pg_try_advisory_lock`) for an
organization's entire multi-source projection pass, so concurrent
`acr-projector` replicas — and overlapping ticks within one replica — can
never race two sources' writes for the same organization. `falkorgraph`'s
own merge is a single atomic `MERGE ... SET n += $attrs` statement under
FalkorDB's own row lock (ADR 0009), but the per-organization serialization
requirement is kept regardless: other batch-level ordering guarantees still
depend on it, not just single-node attribute-merge atomicity.

**Rebuild:**

```bash
acr-projector rebuild --org <organization-id>
```

Purges the organization's backend state (`ProjectionBackend.PurgeOrganization`)
then resets every configured source's checkpoint to the empty cursor, under
the same single-flight guard as an ordinary tick. `devhealthsource` treats an
empty cursor as "start a bounded, complete-enumeration snapshot" (see the
design note), so the next `serve` tick replays canonical state from scratch
exactly as it would for an organization that has never been projected. It
runs regardless of `ACR_CONTEXT_FABRIC_PROJECTION_ENABLED` (an operator
invoking it has already made that call) but still needs Postgres, ClickHouse,
and a configured graph backend to do anything.

**Build-aside-and-swap (the graph-lifecycle design S2a-2), opt-in:** the description above
is the LEGACY path — `PurgeOrganization` in place, then an incremental
replay over subsequent ticks with the graph briefly empty. Setting
`ACR_CONTEXT_FABRIC_GRAPH_LIFECYCLE_ENABLED=true` (on **both** `acr-api`
and `acr-projector` — the two processes must agree on whether an
organization's graph key resolves through the epoch pointer) switches
`rebuild` to build the replacement graph ASIDE, at a freshly allocated
epoch, while the CURRENT graph keeps serving unchanged and complete
throughout; the new epoch only becomes visible to readers once every
required source reports completion and a single atomic pointer flip
happens. The old epoch is retained for a grace window (rollback insurance),
then retired (`GRAPH.DELETE` + its own checkpoint set) once every reader's
cache lease and enforced request deadline have provably drained. Related
env vars (all optional; unset uses the documented default, `ConfigFromEnv`
refuses a garbage value loudly):

| Variable | Default | Meaning |
| --- | --- | --- |
| `ACR_CONTEXT_FABRIC_GRAPH_LIFECYCLE_ENABLED` | `false` | Master switch. `false` (both binaries) is byte-identical to pre-graph-lifecycle-design behavior. |
| `ACR_CONTEXT_FABRIC_GRAPH_LIFECYCLE_LEASE` | `1m` | KeyResolver's per-organization cache TTL (bounded at 10m). |
| `ACR_CONTEXT_FABRIC_GRAPH_LIFECYCLE_REQUEST_DEADLINE` | `30s` | The enforced per-investigation-request deadline the drain-bound argument depends on — keep this **>=** `ACR_REQUEST_TIMEOUT` (`acr-api`'s own actual enforced request deadline; `acr-projector` cannot read it directly, being a separate process). |
| `ACR_CONTEXT_FABRIC_GRAPH_LIFECYCLE_GRACE_WINDOW` | `24h` | How long a flipped-away epoch is retained before it becomes eligible for retirement. |

```bash
acr-projector rebuild --org <organization-id>    # begin (or resume) a build-aside epoch
acr-projector rollback --org <organization-id>    # restore the PREVIOUS epoch during its grace window
```

`rollback` is refused outside the grace window (the prior epoch has already
been retired, or none is open) — it is not a general-purpose "undo",
only the specific insurance window a flip opens.

**A build this binary can never activate is aborted.** A build-aside epoch
that holds data recorded under a source version other than the running
binary's (a deploy that bumps a source version while a build is open, or a
source the binary no longer configures) is refused at the flip. The projector
then aborts that build on the same tick: the organization goes back to
`serving` its unchanged active epoch, ordinary ticks resume there, and the
refused epoch is queued for retirement (reason `build_aborted`; its graph key
and checkpoint set are deleted after the same drain bound as any retired
epoch). Look for the Warn `context_fabric: build aborted because the epoch
activation guard refused its epoch` (organization, refused epoch, source,
recorded and current source version) and the `context_fabric: graph epoch
build aborted` signal. Nothing rebuilds on its own: run
`acr-projector rebuild --org <organization-id>` to build again under the
running binary. A guard that could not read the epoch's checkpoint rows does
not abort; that build stays open and is retried on the next tick.

**The refused build cap.** Divergence recovery stops opening builds for an
organization after `ACR_CONTEXT_FABRIC_PROJECTION_MAX_REFUSED_BUILDS`
consecutive refused builds under one source version set and active epoch
(1..100, default 3; chart value `contextFabric.projector.maxRefusedBuilds`;
the projector's startup line reports it as `max_refused_builds`). The Warn
`context_fabric: refused build cap reached` is written once per organization,
version set and active epoch. The count is durable, so a projector restart
does not clear it; a new source version or a flip does. To reopen recovery
by hand:

```bash
acr-projector reset-refused-builds --org <organization-id> --actor <name>
```

It clears the count in one transaction (safe while `serve` runs) and logs
the Info `context_fabric: refused build count reset by operator` with
`org_id_hash`, `previous_refused_builds`, `max_refused_builds` and `actor`
(`unknown` when `--actor` is not given).

**A rebuild is REQUIRED after deploying the historical-time-axis work** (`devhealthsource`
`ClickHouseSourceVersion` v3 → v4). Every producer now emits a valid-time
window (`valid_from` / `valid_to`) derived from its source row's own
interval columns, and the graph read side admits by that window when a
question asks about a past time.

An organization projected before this deploy holds nodes and edges with NO
window at all. The read side admits an unbounded element at *every*
requested time, so an un-rebuilt graph answers a historical question as
though everything in it had always been true. The version bump makes this
impossible to miss rather than silent: `ProjectionWorker.RunOnce` refuses
every tick with `ErrProjectionSourceVersionChanged` until the rebuild runs,
so the graph is structurally untouched in the meantime — a *fresh*
investigation during that window reads exactly the same pre-rebuild graph
it would have before, and no historical answer is fabricated.

Run `acr-projector rebuild --org <organization-id>` for every projected
organization after deploying. Until then, historical questions still
answer, but only from canonical fact sources; the graph half contributes
whatever unbounded elements it holds, disclosed in the answer's coverage as
`context-fabric:graph-validity-windows`.

**A rebuild is likewise REQUIRED after deploying the embed-text v2 change phase 2**
(`ClickHouseSourceVersion` v4 → v5, `TeamsProjectsSourceVersion` v1 → v2,
embed composition tag `t1` → `t2`). The producers emit the embed-text v2
fields (ticket-key aliases, PR body heads, joined PR titles, pipeline
names, tags, project keys) and the per-kind search-text templates compose
them; an already-projected graph holds text — and vectors — no current
recomposition could reproduce. Three independent fences make the window
safe until the rebuild runs: `ErrProjectionSourceVersionChanged` refuses
every projection tick, the tagged identity stamp fails every stored
vector closed to lexical retrieval, and the persisted
`embed_retrieval_identity` reuse dimension stops stored answers from
being reused across the change (see the two-phase rollout gate above —
phase 1 must be fully drained BEFORE this deploy). Run
`acr-projector rebuild --org <organization-id>` for every projected
organization; the rebuild reprojects and re-embeds in one pass.

**Work-item project membership is a roll step, not a deploy step
.** `ACR_CONTEXT_FABRIC_PROJECT_WORK_ITEM_PROJECT_MEMBERSHIP_ENABLED`
(helm `contextFabric.projector.workItemProjectMembershipEnabled`, default
`false`) makes each work item state its current project membership, read from
its own project link (`project_membership_presence`, resolved to exactly one
`projects` row), on its graph node as `authorization_project_identities`: a
list of canonical `project.v2:` identities, empty when the work item is in no
project. It also adds the `work_items_project_membership` table, which
re-emits a work item whose membership changed without the work item syncing
(a transition, the loss of its last project, a change to a project it names).
Every table of the source shares one cursor, so turning the flag on in an
organization that is already projected backfills nothing by itself: only work
items written afterwards, and membership changes after the current cursor,
carry the value. **The roll step "work-item project membership on"** (needs an
approved roll) is therefore: set the flag, then run
`acr-projector rebuild --org <organization-id>` for every projected
organization; the rebuild reads every table from zero, so every work item gets
its current set. The same flag makes each pull request state the union of the
sets of the issues linked to it by `work_graph_issue_pr` rows,
with the weakest contributing link tier in `property_project_membership_tier`,
and adds `pull_requests_project_membership`, which re-emits a pull request when
a link row of it, a linked issue or a linked issue's membership input moves.
The refresh follows the project catalog by content, not by its stamp
: a project sync that changes no `(provider, id, project_key)`
re-emits no subject, and one that does re-states every subject of the
organization once, because the digest on the cursor cannot name the project
that changed. `projects.last_synced` keeps its meaning, and the ownership cursor
keeps reading it. A cursor from before this digest reads as absent, so the
first tick after the deploy with the flag on owes one full refresh; that is
within the rebuild of the roll step. Once a day the same full refresh runs
whatever the digest says, so a row that lands behind the cursor past the 15
minutes of overlap, a retraction included, is repaired on a schedule: it is a
code constant, not a setting. Each refresh logs `context fabric: membership
refresh of every subject owed`, with its reason (`catalog_changed`,
`digest_absent` or `daily`).
The Info line `context fabric: pull request project membership stated` counts
them by tier, and a pull request that lost a link and went back to unstated is
counted by `context fabric: pull requests returned to unstated project
membership after a lost link`. The deploy itself bumps no source version and
changes no graph value while the flag is off. Until a work item is written with the flag
on it carries no `authorization_project_identities`, and an absent value admits
no project (fail closed). **Any later change of the flag goes with a rebuild in
the same roll:** while the flag is off, membership changes are not followed,
and every later work-item write removes the value, so a value written while it
was on can be stale for a work item not written since.

The membership read logs one line per arm and page. Its `other_table_rows` field counts the distinct rows of other tables the shared cursor moved past on that page before the run's first membership row, so a page that consumes no membership row explains itself. The `devhealthsource project membership read drained` line carries `other_rows_before_first_membership`, the same count over the whole run (a row seen twice counts once).

**Raw-id hiding change needs no rebuild and bumps no source version, on purpose.** Two
edges used to label a pull request's end with its canonical id, so a node they
created and an edge's `fact` could hold that id. The writers are fixed, and the
read turns what is already stored into `PR #<number>`: the word comes from the
canonical id alone, and a real title is left as it is. A bump would stop
projection in every organization until an operator rebuild, so this is not a
missed bump. The next bump for any other reason deletes
`internal/contextfabric/falkorgraph/raw_pull_request_label.go`.

**The project-only scope has a fixed roll order.** acr with the
`project_scope` decoder goes live in production first; only then does ops turn on
`ACR_ACCESS_PROJECT_SCOPE`. The reverse order fails closed: an older acr refuses
the unknown field, so every user-class call in an organization with no repository
inventory is a 503 until acr catches up. With the flag off, nothing changes. An
organization then needs the work-item project membership roll step above: without
it a project-only caller reads its projects and no work item. A `503` with reason
`project_scope_over_limit` or `repository_scope_over_limit` in `principal access
read refused` is an inventory above 100, not an outage.

**A rebuild is likewise REQUIRED after deploying the CI-run embed-skip change**
(embed composition tag `t2` → `t3`, the T5 id-only skip decision —
`isPureIdentifierSubject`, `id_only.go`). **This deploy does NOT bump
`ClickHouseSourceVersion` or `TeamsProjectsSourceVersion`** — unlike every
rebuild above, it changes no producer field; T5's decision reads fields
the graph already has (`pipeline_name`, `branch`, and the aliases/previous
names `retrievalHandles` composes), only whether a row gets EMBEDDED at
all. That means `ErrProjectionSourceVersionChanged` does **not** fire this
time: ordinary `serve` ticks keep running normally, and the ONLY fence
protecting correctness is the tagged identity stamp — a `t2`-tagged vector
fails `verifyStoredEmbedderIdentity` under a `t3`-configured adapter, so a
vector-enabled organization degrades to lexical-only retrieval on this
deploy, immediately and safely (never a stale or mismatched vector
served).

The operational consequence: that degradation is **not
self-healing**. Every rebuild above eventually resolves itself because its
`SourceVersion` fence forces a full reproject on the next tick regardless
of operator action; this one has no such backstop. `devhealthsource`'s
incremental cursor only revisits a row whose CANONICAL SOURCE changed
since the last sync — a `ci_pipeline_run` row that is already fully
synced and stays unchanged is never handed to `collectEmbedTargets` again
by an ordinary tick, so its stale `t2` vector and identity stamp are never
refreshed on their own. Left un-rebuilt, a vector-enabled organization
stays lexical-only **indefinitely**, not just until the next tick. Run
`acr-projector rebuild --org <organization-id>` for every vector-enabled
organization after this deploy; the persisted `embed_retrieval_identity`
reuse dimension stops stored answers from being reused across the tag
change in the meantime, the same mechanism as the embed-text v2 change phase 2 above.

Expect the rebuild to report **fewer embedded subjects than before**, plus
a nonzero id-only skip count (`RecordVectorProjection`'s `skippedIDOnly`
field, surfaced at Info when nonzero) for organizations with
`ci_pipeline_run` rows. This is the T5 population the skip targets — rows
whose `pipeline_name`/`branch`/aliases carry no content beyond a bare
identifier, roughly 22% of that kind's live corpus per the embed-text spec
v2 measurement — correctly excluded from embedding, not evidence of lost
data: those rows keep their ordinary lexical `search_text` and stay fully
reachable by exact and fulltext retrieval; only the (previously noisy)
vector is withheld.

**This SAME the CI-run embed-skip change rebuild is also REQUIRED for the per-identity retrieval-policy change's
calibrated `efRuntime=200` to take effect.** HNSW `efRuntime` is read
ONLY from the vector index's `CREATE OPTIONS` clause (verified live
against the pinned FalkorDB module — there is no per-query knob at all):
`ensureVectorIndex` applies a calibrated `RetrievalPolicy.EfRuntime` only
when it CREATES a brand-new index, never against one that already exists.
An organization whose index was built before the per-identity retrieval-policy change's calibrated
table entry shipped **keeps server-default ANN behavior (`efRuntime=10`)
even after `RetrievalPolicyVersion` bumps to `rp3` and every stored
answer for that identity has been invalidated** — the version bump and
the `t2`→`t3` composition change reach that organization immediately, but
the ANN search breadth does not. Per-identity retrieval-policy change and CI-run embed-skip change deploy
together and share this ONE rebuild vehicle (the embed-text v2 change's `t1`→`t2`
rebuild above carries the same efRuntime pickup too; this is not specific
to the `t2`→`t3` step) — no separate `acr-projector rebuild --org`
invocation is needed for efRuntime alone. `falkorgraph`'s bootstrap also
reports a best-effort telemetry signal (`GraphTelemetry.RecordVectorIndexEfRuntimeMismatch`,
once per organization graph, at the next bootstrap after this deploy)
when an existing OPERATIONAL index's actual `efRuntime` (read back via
FalkorDB's `db.indexes()` introspection, which already exposes it)
disagrees with the calibrated policy — a diagnostic signal through
whatever sink `Config.Telemetry` is configured with, not a substitute for
running the rebuild.

**The calibrated retrieval-policy table entry auto-applies with no
opt-in flag.** `retrievalPolicyTable`'s shipped
`openai/text-embedding-3-large#t4:r2000:b0:pnone#d3072` entry (tau=0.30,
K unchanged, efRuntime=200) applies automatically the moment a
deployment's provider, model, composition tag, and dimension match it
exactly — the exact-identity pinning IS the safety mechanism: any other
deployment shape falls back to the conservative, env-configured default
by construction (see `retrievalPolicyTable`'s doc comment), and an
explicit `ACR_CONTEXT_FABRIC_EMBED_SIMILARITY_FLOOR` still wins over the
table's tau per-knob. The entry's constants are chris-ratified for the
Per-identity retrieval-policy change T4 measurement program; the no-match/false-friend controls
its precision actually depends on (hybrid ranking + corroboration) are
the sequencing gate recorded on the per-identity retrieval-policy change, tracked operationally rather
than encoded as a second flag. **This key is `t4`-scoped** (re-keyed from `t3` by the CI-run embed exclusion, `RetrievalPolicyVersion` rp5 → rp6, same inheritance: no calibration pair was built from a CI run) — it
INHERITS the original t2-measured tau/efRuntime values by an explicit
decision recorded on the per-identity retrieval-policy change at the CI-run embed-skip change integration (T5's id-only
skip changes no embedded text for any subject still embedded; it only
removes whole subjects from the population), not a re-measurement. The
pre-inheritance t2 key was dropped entirely — see
`calibratedIdentityText3Large`'s doc comment in `retrieval_policy.go` for
the full inheritance rationale and its validation plan (the post-rebuild
oracle re-measure).

**That post-rebuild re-measure ran 2026-08-17 (lane-t4) and
CONFIRMED the inheritance**: `CalibrateFromReport` at `TargetRecall=0.90`
against a real t3-tagged post-rebuild oracle report recommended
tau=0.2821294944901428, a 0.0179 delta from the shipped 0.30 — inside the
±0.02 confirmation band — with K staying at "unchanged". No table edit, no
`RetrievalPolicyVersion` bump. See `calibratedIdentityText3Large`'s doc
comment for the full result, provenance caveat, and negative-gate note.

**CI-run embed exclusion (embed composition tag `t3` → `t4`): CI pipeline runs are no longer embedded.** `embedSkippedKinds` (`falkorgraph/vector_projection.go`) now lists `ci_pipeline_run` beside `organization`. CI-run nodes, stored fields, `search_text`, edges and exact lookup (the `run <id>` handle, by repository, PR or commit) are unchanged; only the vector is not written. Prod measurement that drove it: 167,212 CI-run vectors were 85% of all vectors (3072-d, about 3.8 GiB resident), and 0 of 88 subject resolutions in 30 days picked a CI run. The `t4` tag fails the read fence for `t3`-stamped vectors, same as the T5 step above, so a vector-enabled organization is lexical-only until `acr-projector rebuild --org`. An incremental projector run does **not** delete existing CI-run vectors (a skipped kind is never cleared); only the from-zero rebuild drops them. No `ClickHouseSourceVersion` or `TeamsProjectsSourceVersion` bump.

**A rebuild is likewise REQUIRED after deploying the graph-cutover slice**
(`ClickHouseSourceVersion` v5 → v6, `TeamsProjectsSourceVersion` v2 → v3).
Unlike the embed-text v2 change and CI-run embed-skip change above this is not a text/embedding change — it
closes the graph-lifecycle design's own gap: `queryProjects` (`teams_projects.go`) and
`queryWorkItemProjects` (`teams_projects_edges.go`, widened further by
Project-id join fix) mint `project.v2:<provider>:<id>`/`work_item.v2:...` canonical
ids via `identity.Derive` without either producer's own `SourceVersion`
ever having been bumped for it, so an already-projected organization keeps
mixed pre-`.v2` and post-`.v2` identities across ordinary incremental
ticks — exactly the "mixed-format edges, duplicate nodes" class
`ErrProjectionSourceVersionChanged` exists to fence. Both bumps are
sequenced WITH or AFTER `ACR_CONTEXT_FABRIC_GRAPH_LIFECYCLE_ENABLED`, so a
flag-on rebuild resolves via the build-aside-and-swap path above, not the
legacy in-place purge. This is a code+config change only for now: it
merges without touching prod deploy config or triggering any rebuild — the
prod cutover (which organizations, when) is a separate, chris-owned
decision. Run `acr-projector rebuild --org <organization-id>` for every
affected organization once that cutover is ruled.

**A rebuild is likewise REQUIRED after deploying the ownership-by-name change**
(`TeamsProjectsSourceVersion` v12 → v13). The repository → team
`OWNED_BY_TEAM` edge (`queryRepositoryTeams`, `teams_projects_edges.go`) now
also projects `team_repo_ownership` rows whose `repo_id` is NULL, resolved by
(provider, case-insensitive repository name) against `repos` with the same
rule the fact reads use (`internal/contextfabric/ownershipresolve`, a port of
ops teamscope `RepoCondition`, the read_facts change K11). Those rows were omitted
before, and their `updated_at` does not move on deploy, so an organization
caught up under a v12 checkpoint would never re-read them: every tick is
refused with `ErrProjectionSourceVersionChanged` (`rebuild_required`, graph
untouched) until the rebuild runs. After deploying, run for every projected
organization:

```bash
acr-projector rebuild --org <organization-id>
```

Venues: the shared dev build host's rebuild is part of the venue build (run it per
projected organization as above after the image with v13 is live); the prod
rebuild is chris's (batched with the prod roll, not per changeset). After
the rebuild the steady state is rebuild-free: a new ownership row, or a
`repos` row that arrives later with a newer `last_synced`, reaches the graph
on the ordinary incremental tick. Not changed by this deploy: a non-NULL
`repo_id` with no `repos` row still projects to the orphaned-repository
sentinel (the fact reads drop it; default pending a ruling), and the team
node's `authorization_repositories` list still carried raw
`repo_full_name` values at v13 (the team-authorization-list change changes that at v15, below).

**A rebuild is likewise REQUIRED after deploying the team-authorization-list change**
(`TeamsProjectsSourceVersion` v14 → v15). The team node's
`authorization_repositories` list is now DERIVED FROM the repository → team
edge's own rows (`repositoryTeamsGroupedSQL`: per (provider, resolved
repository, team, source) latest assertion, the `ownershipresolve` rule,
canonical `repos.repo` slug), aggregated per team and listing a repository when
any stream's latest assertion is open, so list and open edges cannot disagree.
Ghost, glob and wrong-provider names leave the list; a team left with no
resolved open ownership is denied (no-ownership sentinel). The "currently
owned" arm (`valid_from <= now`) now applies to the edge too: future-dated
assertions are no longer projected as edges. Already-projected team nodes keep
the old raw list, and old future-dated edges remain, until a full rebuild.

**A rebuild is likewise REQUIRED after the ownership edges drop their start**
(`TeamsProjectsSourceVersion` v20 → v21). Project → team and repository → team
`OWNED_BY_TEAM` edges no longer project `team_*_ownership.valid_from` as the
edge start: that column is the sync stamp of the assertion, not the start of
ownership. Edges projected before v21 carry the stamp and are excluded from a
graph read of a window that ended before it, until one
`acr-projector rebuild --org <organization-id>` per organization. The
checkpoint refuses the incremental tick with
`ErrProjectionSourceVersionChanged` until then.

**A rebuild is REQUIRED after deploying the issue <> pull request link edge**
(`ClickHouseSourceVersion` v7 → v8). `queryIssuePullRequestLinks` projects the
ops link table of record `work_graph_issue_pr` as `LINKS_PULL_REQUEST`
(work item → pull request, carrying `link_provenance` and
`link_provenance_rank`). The shared cursor has already passed those rows in
every projected organization, so incremental catch-up never reads them. Every
projected organization needs one `acr-projector rebuild --org <id>`; until it
runs, `ErrProjectionSourceVersionChanged` refuses the incremental tick. The
tree walk reads this edge (and no longer `RELATES_TO`), so a project,
repository or team walk over an organization that has not been rebuilt finds
no link.

**A rebuild is likewise REQUIRED for each later source-version step** up to the
current `ClickHouseSourceVersion` v10 and `TeamsProjectsSourceVersion` v21. Each
one refuses the incremental tick with `ErrProjectionSourceVersionChanged` until
`acr-projector rebuild --org <organization-id>` runs per projected organization,
because the affected rows carry an `updated_at` already behind the checkpoint
watermark:

- `ClickHouseSourceVersion` v8 → v9
  (`internal/contextfabric/devhealthsource/clickhouse.go`): the validity start
  of a repository is its `created_at` only while that is earlier than
  `last_synced`, or the earliest pull request or work item created for it, and
  absent otherwise (`repos.created_at` is rewritten to the sync stamp on every
  sync). Repositories projected before v9 hold a re-stamped start.
- `ClickHouseSourceVersion` v9 → v10
  (`internal/contextfabric/devhealthsource/clickhouse.go`): a pull request
  review and its `BELONGS_TO_PULL_REQUEST` edge cite `review.v2`
  (`<repository id>:<pull request number>:<review id>`) instead of the retired
  `review` ref `<repository id>:<review id>`, which named one ref for a review
  id on several pull requests of one repository. Reviews projected before v10
  carry the retired ref, which expands from a stored result's record only.
- `ClickHouseSourceVersion` v10 → v11
  (`internal/contextfabric/devhealthsource/clickhouse.go`): a `blocks` link the
  provider removed keeps its `work_item_dependencies` row, and the producer now
  retracts its edge (a relationship tombstone, at the time the link ended)
  instead of asserting it, by the same relation-current rule the blocker facts
  use (`internal/contextfabric/relationcurrent`). Edges projected before v11
  for links removed earlier stay until the rebuild.
- `ClickHouseSourceVersion` v17 → v18: a dependency relationship id derives
  from the trimmed lower-case `relationship_type`, so `blocks` and `BLOCKS` for
  one pair are one edge. An edge projected from an unmapped spelling that is
  not already trimmed lower case, and every edge of a `BLOCKED_BY` or
  `IS_BLOCKED_BY` row, carries the old id until `acr-projector rebuild --org <organization-id>` runs.
- `ClickHouseSourceVersion` v18 → v19: a removed dependency link of any type
  (`relates_to`, `duplicates` and the rest, not only `blocks`) is retracted by
  the relation-current rule. A non-blocks link ends by its stored
  `relation_writer`, else only when both items were read again after it. Rows
  of a raw kind whose writer the row does not show (`jira_dev_status`,
  `linear_attachment`, `github_closing_reference`, `gitlab_closing_reference`,
  `github_comment_linear_url`) keep their edge and are counted in the
  `removed-link retraction left out` log line. Edges of links removed before
  v19 stay until `acr-projector rebuild --org <organization-id>` runs.
- v19, no version change: a `jira_dev_status` row ends only when
  its Jira issue has a `work_item_link_reads` row (link kind
  `jira_dev_status`, which ops writes for a full dev-status read) whose newest
  `read_at` is later than the row's `last_synced`, and it ends at that
  `read_at`. An issue with no such row keeps its links; they are counted in
  the same log line. A missed retraction is sent again at the next full read
  of the issue, so no rebuild is needed. The non-blocks dependency facts read
  (acr-api) applies the same rule. The table must exist before this build
  runs, for the projector and for acr-api: roll ops first.
- v19, no version change: a resolved dependency edge (every edge of the
  `work_item_dependency` relationship family: `BLOCKS`, `RELATES_TO`,
  `DUPLICATES`, `RELATED_TO` and any other v1 type a row passes through)
  carries the repositories of BOTH work items it joins, so `A blocked by B`
  and `B blocks A` store one scope whatever their row order or page. A
  dependency edge is read only by a caller granted every repository its list
  names; an explicit empty list admits no caller of any grant class. An end
  with no repository adds nothing when the other end has one; when neither
  end has one, a repository-less end (zero `repo_id`) gives the edge the
  no-repository marker from either row. A target whose `repo_id` has no
  `repos` row adds nothing: the edge keeps the source scope, and each
  published batch with such rows logs one WARN `devhealthsource dependency
  edge target repository not resolved; the edge carries the source repository
  scope only` (`reason=dependency_target_repository_unresolved`, `rows`,
  counted over the rows the batch consumed). A dependency row whose source has
  a `repo_id` with no `repos` row counts in the orphaned work items line.
  No rebuild: an edge projected earlier keeps its source scope until its row
  is read again, and every read still requires both ends.
- v19, no version change: a work item node that a relationship, a content
  record or an episode references before the work item's own entity is
  projected (a dependency or `PART_OF` end, a content or episode attachment)
  carries no repository scope. It holds the referenced-endpoint marker, so a
  repository-scoped caller sees neither the node nor any edge that touches it
  until the work item's entity write sets its scope; an unrestricted caller
  still sees it. No version change: a stub whose work item entity was
  projected after it already carries the entity's scope. After the roll, count
  per organization the work item stubs an earlier build created (read-only):

  ```text
  MATCH (n:Subject {org_id: $org, subject_kind: 'work_item'})
  WHERE n.aliases IS NULL AND n.projection_owned IS NULL
    AND NOT (n.authorization_repositories = ['acr-context-fabric:unresolved-referenced-endpoint'])
  RETURN count(n)
  ```

  `aliases IS NULL` and `projection_owned IS NULL` (the owned marker) both
  mean the owned entity writer never wrote the node. Run
  `acr-projector rebuild --org <organization-id>` only for an organization
  whose count is above 0.
- `TeamsProjectsSourceVersion` v13 → v14: a team owning more than 200
  repositories is no longer quarantined (the entity authorization bound is
  5000), so its `team_repo_ownership` edges project.
- v15 → v16: referenced team and project endpoint stubs no longer inherit a
  relationship's one-repository authorization scope; stubs created by an earlier
  build keep the old scope until the rebuild.
- v16 → v17: work item → team and project → team edges cite `.v2` evidence refs
  (every component escaped) instead of the retired bare-`:` joins.
- v17 → v18: a duplicate project-membership ADD retracts the interval it would
  have opened; earlier builds left both intervals open.
- v18 → v19: work item → team edges include the co-owner attribution rows
  (`is_primary = 2`), one edge per team; edges projected before v19 lack the
  co-owner teams.
- v19 → v20: an inactive team (`teams.is_active = 0`) is not an edge end and not
  an identity claimant; edges projected before v20 still point at the retired
  team id.

**Projection cursor space.** The shared projection cursor
(`devhealthsource`) is positioned on each row's INGEST time (the `last_synced`
/ `computed_at` stamp ops writes when it normalizes the row), not on the row's
provider-stamped `updated_at`, so a row that lands after the cursor passed but
carries an old provider timestamp (a backfill, a newly connected project) is no
longer skipped. The exposed `ObservedAt` on entities and edges stays the
provider time. No operator action is required at deploy: a cursor saved before
this change carries no position space and is read as a reset, i.e. ONE idempotent
full re-read per organization and source (a one-time read/write spike), which
also recovers rows the old cursor skipped. A trailing overlap window
(`ACR_CONTEXT_FABRIC_PROJECTOR_OVERLAP`, default `15m`, must be `> 0`) is
walked once the source is caught up, so a row whose ingest stamp landed just
behind the cursor is still projected, without moving the cursor position. Such
a window batch's next cursor keeps the position and carries an acknowledgment
of the batch; its rows count as emitted only once the worker has persisted
that cursor, i.e. after the graph applied the batch, so a failed apply
re-emits the same batch on the retry. The walk runs
in passes of ordinary 200-row pages (the ClickHouse client's `max_result_rows`
is 1,000 and a larger read would fail the tick), at most 5 pages per call; a
pass that does not reach the window's end stops at the last fully read row and
resumes there on the next tick, so depth never drops a row, it only delays it.
When a pass ends, the next one starts no earlier than
`ACR_CONTEXT_FABRIC_PROJECTOR_WINDOW_PASS_INTERVAL` later (default `5m`; `0`
starts the next pass at once, the previous behavior and the rollback). A pass
reads every table once per page, so passes that follow each other at once keep
the window read rate at its maximum for as long as rows keep landing; with the
pause a late or re-stamped row is projected up to that interval later, and the
lateness the window absorbs (`ACR_CONTEXT_FABRIC_PROJECTOR_OVERLAP`) is
unchanged. Rows beyond the cursor are read by the ordinary paged read on every
tick and are not delayed.
Within one call the walk reads a table's next page from memory when the read
that preceded it returned every row the table had past the walk, and runs a
statement only for a table that still had rows past its limit
(`ACR_CONTEXT_FABRIC_PROJECTOR_WINDOW_CARRY`, default `true`, teams and
projects source only). A table row that lands ahead of the walk during a call
waits for the next pass. Nothing is kept between calls. `false` reads every
table on every page, as before; with `WINDOW_PASS_INTERVAL=0` that is the
previous behavior and the rollback.
Every pass ends: its upper edge is the cursor position (the frontier) at the
moment the pass started. Rows after that edge belong to the ordinary paged
read, so a writer that lands rows faster than the walk reads them cannot keep
a pass open; rows that landed behind the walk are found by the next pass. A
tick that ends with a pass open logs one INFO line, `devhealthsource overlap
window pass continues on the next tick` (`window_low`, `window_high`,
`resume_after`, `pass_age_seconds`, `pass_pages`, `pass_rows`,
`remaining_span_seconds`, `remaining_rows_estimate`, and the digests of the
two row keys, `resume_after_key_digest` and `window_high_key_digest`: on
rows that share one stamp only the key moves; the estimate is linear and is
`-1` when there is none, before the pass has moved or while the walk stands
on the edge's own stamp), and a pass that spanned several ticks
logs `devhealthsource overlap window pass ended`. Both lines carry
`pass_bounded_pages`: the pages of the pass that ended at the last row a
truncated table returned (rows of that table share one cursor position). A
pass logs the WARN line `devhealthsource page ended at the last row a
truncated table returned` for the first such page only. A pass older than one
overlap logs the same fields at WARN, `devhealthsource overlap window pass is
older than the lateness the window absorbs`: late rows then wait longer than
they were late. The tick freshness summary carries both readings:
`orgs_window_pass_open` counts organizations that ended the tick with a pass
open (the ordinary state when the window holds more rows than one tick
walks), and `orgs_window_behind` is a bucket: an organization whose open pass
is older than one overlap is counted there and NOT in `orgs_ok`. A sustained
ingest above 1,000 rows per tick per source makes each pass longer than the
one before; that is the state `orgs_window_behind` reports.
The summary also counts rebuilds owed per source: `sources_rebuild_required`
is the number of (organization, source) pairs that owe a rebuild this tick and
`rebuild_required_sources` names the distinct sources. `orgs_stale` counts the
organizations; these count the sources behind them. Both are present on every
tick, at zero and empty when nothing is owed.

A source that is NOT caught up (a rebuild from zero, or a projector that was
down) walks every table with one cursor, in stamp order, and a tick stops at
its drain budget. Such a tick is not a healthy one: the pair that ended with
work left is logged (`context_fabric: projection pair ended the tick with work
left`: `cursor_at`, `lag_seconds`, `pass_edge`, `remaining_to_edge_seconds`;
`-1` and empty mean the source could not say), its organization is counted in
the bucket `orgs_catching_up` and NOT in `orgs_ok`, `tick_complete` is false,
and the summary carries `sources_catching_up`, `catching_up_sources` and
`catch_up_lag_seconds_max`. Work is left when the drain spent its budget with
a further batch waiting, or when the source says its last read stopped with
rows beyond it (a page cut at its row limit, or a read that ended without a
batch); the second reading also holds for a graph build in progress and with
extra draining disabled (`ACR_CONTEXT_FABRIC_PROJECTION_DRAIN_BATCH_BUDGET` below
zero, one attempt per tick). A
stretch of paged work is a catch-up pass with a fixed edge (the source clock
when it started); it ends when the cursor reaches the edge or the source is
caught up, and logs `devhealthsource catch-up pass ended`. The first batch of
a from-zero walk also carries every table the from-zero read returned whole
(at most 150 rows; `devhealthsource from-zero read emits its complete tables
with the first batch` names them, and names the tables over that size that it
left to the walk): a repository, a team or a project of such a table has its
node on the first tick, although its row is rewritten by every sync and so
is the last one the walk reaches. A fact table over 150 rows gets no row early.
A dimension table over 150 rows (repositories; teams and projects) is read
whole before the fact walk: batches of keyset pages of that table alone, up to
the batch bounds (`devhealthsource from-zero read emits dimension tables before
the fact walk`, one line per batch, with `phase_complete`, `batch_rows` and
`phase_rows`). The position of that read is in the checkpoint cursor, so a
batch the backend did not apply is read again and a restart reads on after the
last applied batch; the fact position stays at zero and the pair counts as
catching up. `devhealthsource dimension phase ended: every dimension table was
read whole` is logged by the call that starts the fact walk, and
`tables_left_truncated` of the walk's first line then names no dimension
table. A position that does not fit the cursor (a row key far over the
identity bound) stops the phase with a WARN (`devhealthsource dimension phase
stopped before every dimension table was read whole`); the walk then reads
those tables as before. The walk emits those rows again when it
gets there. A table that does not fit the batch, or that makes the batch
invalid beside the page (WARN, `fallback=batch_invalid_with_tables`), is left
to the walk.
One tick walks one pass at most (plus a new pass when a pass resumed from an
earlier tick completes); a page that reaches the upper edge, or on which
every table reports its end, closes the pass, so an idle tick over a window
smaller than one page costs one extra statement per table. After a full pass the window's lower edge moves to (pass start - 2 x overlap),
so a row that lands more than about 2 x overlap after its own ingest stamp is
not re-read (a rebuild recovers it), and a quiet organization's window closes
by itself. After a projector restart the first caught-up ticks re-emit the
window once (idempotent). The `project_membership_presence` view still keys
on its old column until ops adds an ingest stamp (cursor-unsound for
late-stamped rows, the same hazard as before). Project -> team ownership edges
page the stored groups (ops migration 147): a seek on
`project_team_ownership_groups_log` by `stored_at`, checked against
`project_team_ownership_groups_current`, so they lag the source rows by at most
one refresh of the groups view (60 seconds). The `OWNED_BY_TEAM` project edge
count and the project -> team source row read `project_team_ownership_groups_current`
too, so the cited `observed_at` is the stored group's.

**Team ownership reconcile pass.** A max-watermark cannot see a hard delete: when
the newest row a derived team value was built from disappears, the watermark
falls behind the saved cursor and the row is never re-read. Once the source is
caught up, and at most once per hour per scope (`devhealthsource/reconcile.go`),
it re-derives the current team rows in key order and emits them without moving
the cursor position; the batch carries an acknowledgment that the worker
persists only after the backend applied it, so an unapplied page is read again.
Pass state lives in the process, so a restart starts one pass on the next
caught-up call. Each page logs `team ownership reconcile` at Info
(`teams_re_derived`, `pass_complete`, `period`).

**Project team ownership reconcile pass.** The same pass, with its own state,
re-emits the current stored project -> team groups
(`project_team_ownership_groups_current`) in key order at most once per hour per
scope, so an edge the backend lost is written again without a change in the
groups log. Each page logs `project team ownership reconcile` at Info
(`groups_re_derived`, `pass_complete`, `period`).

**Repository reconcile pass.** The ClickHouse source's cursor and overlap window
re-read a `repos` row only when it lands within about overlap + slack of its
`last_synced` stamp. A sync attempt stamps at its start and a retry keeps that
stamp, so a new repository can land later and is never read by the paged walk.
Once caught up, at most once per hour per scope (`repositoryReconcilePeriod` in
`devhealthsource/reconcile.go`), the source reads the current `repos` rows in id
order through the same row scan and first-seen rule as the paged read, and emits
them without moving the cursor position, with the same acknowledgment as the
team pass. A row whose repository entity is the one this process already
emitted from a paged read or saw applied from a window or reconcile page is
skipped: the graph backend writes and re-embeds every entity of a batch, so an
unchanged repository is not written again each hour. A process that starts with
a saved cursor runs the pass at once and writes every repository once. Each
emitted page and the end of the pass log `repository reconcile` at Info
(`repositories_re_derived`, `repositories_unchanged`, `pass_complete`, `period`).
The other tables of the source keep the overlap bound.

**Team change freshness bound.** The window pass of the teams and projects source (`windowTables` in `devhealthsource/teams_projects.go`, built by `teamsProjectsTablesFor`) re-reads `teams`, `projects`, `project_membership_presence`, `work_item_team_attributions`, `team_project_ownership` and `team_repo_ownership`. The cursor is shared by all tables and compares strictly after (`sincePredicate` in `devhealthsource/tables.go`), so a row of these tables stamped at or below the cursor is not read by the next incremental page. The next window pass (`overlapBatch` in `devhealthsource/overlap.go`) reads it only if its stamp is at most `defaultReprojectOverlap` (15 minutes) behind the frontier. A pass STARTS at most `DefaultWindowPassInterval` (5 minutes) after the last one ended, so the interval is no longer than the overlap. The row is visible after that start plus the time the pass takes to walk, which can span several ticks. An older stamp is not read by the window pass. For team rows and project -> team groups the hourly reconcile (`teamOwnershipReconcilePeriod` and `projectTeamOwnershipReconcilePeriod` in `devhealthsource/reconcile.go`) is the backstop. `TestTeamChangeBoundIsOneWindowPass` pins the start bound and the interval <= overlap relation only. A team-only window pass on every tick is a named option, not built.

**Column-arm project edge retraction.** A work item has at most one open
column-arm `BELONGS_TO_PROJECT` edge: the sink keeps only the edge the current
column row asserts. Two cases retract every open column-arm edge of the work
item, whatever project it names, with one tombstone of kind
`column_project_edges` (the work item's canonical id): the column row's project
resolves to nothing or to several (reason `column_project_unresolved`), and the
work item also has transition history, which supersedes the column row (reason
`superseded_by_transition_history`). Pull requests are not covered, because a
pull request can belong to several boards.

Crash-resumable: a durable marker (`acr.context_fabric_projection_rebuild_markers`)
commits before the purge and clears only after every checkpoint is
confirmed reset. If `acr-projector` crashes mid-rebuild, ordinary `serve`
ticks detect the marker on their own and resume the same purge-reset-clear
sequence automatically -- no manual `rebuild --org` re-invocation is
required, and no tick ever runs incremental projection against a
purged-but-not-reset organization in the meantime.

The active adapter's own lifecycle contract (projection, idempotent replay,
retrieval, tombstones, watermark, purge, organization isolation) is proved
two ways. `internal/contextfabric/falkorgraph` (ADR 0009, the current
backend) proves deterministic helpers directly in `pure_test.go` and the
full live lifecycle — including cross-organization isolation, a stale
out-of-order tombstone being skipped, entity metadata surviving a
relationship-only write, and a write after purge re-bootstrapping correctly
— against a real FalkorDB container started per test via
`testcontainers-go`, **with no environment gate**:

```bash
go test -count=1 -run TestLiveFalkorDBContextFabricLifecycle ./internal/contextfabric/falkorgraph -v
```

This always runs, in ordinary CI included — FalkorDB needs no external
credential, so there is no environment gate to skip.
`cmd/acr-projector/runtime_falkordb_live_test.go` additionally proves the
real runtime-composition path end to end: `openRuntime` against a real
FalkorDB and PostgreSQL, one real `Coordinator.Tick`, the checkpoint
advancing in Postgres, nodes present via a raw `GRAPH.RO_QUERY`, and a
second `falkorgraph.Adapter` (built the way `acr-api`'s hosted composition
builds one) resolving the projected subject back out. `acr-projector`'s own
checkpoint store
(`internal/contextfabric/pgprojection`), org-lock, and coordinator
single-flight/failure-isolation/backoff behavior are proved against real
PostgreSQL (`testcontainers`) and fakes standing in for the graph backend
and canonical source, following the same pattern.

### Sizing FalkorDB

Size the memory limit from the graph. A limit below what the graph needs does
not degrade: the kernel kills FalkorDB, and the reload plus the index build can
go past the limit again, so the pod crash-loops and does not recover alone. Every
graph read then answers 503 `upstream_unavailable`.

```text
limit >= idle + (THREAD_COUNT x 25 MB) + 55 MB
```

- **idle** is `memory.current` of the container once the graph has loaded and
  nothing reads it.
- **THREAD_COUNT** defaults to the CPUs the container can see. A CPU limit does
  not lower it. Read it with `GRAPH.CONFIG GET THREAD_COUNT`.
- **One node's edge read** stops at 5,000 rows, so the 55 MB does
  not grow with the node. The rows are about 11 KB each while FalkorDB holds them.
- **`RESULTSET_SIZE`** must stay above 5,000. The image sets 10,000. FalkorDB drops
  the rows past it with no error, so below 5,001 a cut read is not disclosed.
  Setting `FALKORDB_ARGS` replaces the whole image default, so keep this value in
  it.
- **`TIMEOUT`** is 1,000 ms in the image. A read past it answers `Query timed out`.
  A CPU limit makes this happen under load: with 1 CPU and two reads of the
  largest node at the same time, both finished; with eight, seven timed out.

The two rates come from one graph and one read, measured on 2026-11-01 on a
restarted pod, so they are a starting point and not constants. Other reads add to
them:

| Measure | Value |
| --- | --- |
| Graph | 280k subjects, 346k edges |
| Idle | 835 MB |
| `THREAD_COUNT` | 7 |
| Largest node | 196,413 edges |
| One read of that node | +54 MB at peak, in 450 ms; 15 MB stays |
| After 50 reads | levels off at 1.0 GB |
| Before the 5,000 row limit | +149 MB, in 667 ms; 1.34 GB after 9 reads |
| RDB dump on disk | 97 MB |

That graph gives 835 + 175 + 55 = 1.07 GB, so the chart default of 3Gi holds it
with room for the other reads. The previous default of 1Gi did not hold the read
before its limit: one read of the largest node went past it.
Raising `limits.memory` needs no rebuild, because FalkorDB reloads the graph from
its dump. Re-measure after the graph grows, or when `THREAD_COUNT` changes.

### FalkorDB durability: the append-only file

The in-release FalkorDB persists by RDB snapshots by default (`save 3600 1 300
100 60 10000`). A non-graceful restart (an OOM kill, a SIGKILL, a node loss)
reloads the last snapshot. Every write since that snapshot is lost, while the
projector's checkpoint in Postgres has moved past it. The projector then resumes
past writes the graph no longer holds. Watermark-resume change makes the projector resume
from the graph's own watermark, so a loss heals; the append-only file (AOF) makes
the loss rare. On a scratch FalkorDB of the chart's image, a SIGKILL 1.5 s after
the last write kept 1,000 of 1,050 nodes with RDB only, and 1,050 of 1,050 with
AOF `everysec`.

Turn it on with `contextFabric.falkordb.persistence.appendOnly: true`. It is off
by default, and a release with it off renders exactly as before.

- **Why the chart starts FalkorDB through a wrapper.** Redis loads the AOF instead
  of `dump.rdb` when `appendonly` is on at startup. On a data dir that holds only
  `dump.rdb` it starts **empty** and writes an empty AOF base (executed: 1,000
  nodes, then 0). A plain `REDIS_ARGS="--appendonly yes"` on an existing graph
  therefore wipes it, and the projector's divergence check then
  rebuilds the graph from zero. The wrapper (`files/falkordb-start.sh`) turns AOF
  on at startup only when an AOF manifest exists, or when there is no dump. Over
  a `dump.rdb` alone it starts with AOF off. The `postStart` hook
  (`files/falkordb-aof-on.sh`) then waits for the load, runs `CONFIG SET
  appendonly yes`, and waits until Redis has written the AOF base from memory.
  The next start loads the AOF.
- **Read it back.** The container log shows one of the lines `acr-falkordb:
  starting with AOF on`, or `acr-falkordb: dump.rdb and no AOF manifest …`
  followed by `acr-falkordb-aof: AOF base written; AOF is on`. Any failure logs
  `acr-falkordb-aof: FAILED: …`, and the kubelet reports `FailedPostStartHook`
  and restarts the container. With no manifest, the restart starts from
  `dump.rdb` again and the hook runs again. Check `redis-cli CONFIG GET
  appendonly` (yes) and `INFO persistence` (`aof_enabled:1`,
  `aof_last_bgrewrite_status:ok`).
- **Disk.** The AOF base is about the size of `dump.rdb`, and a rewrite holds a
  second base for a moment beside the incremental file and `dump.rdb`. Size the
  volume for about three dumps. A `volumeClaimTemplates` size cannot change on an
  existing StatefulSet, so resize the PersistentVolumeClaim itself where the
  storage class allows it.
- **Memory.** A snapshot or rewrite forks; the copy-on-write cost is what the
  graph writes while the fork runs (`rdb_last_cow_size`, `aof_last_cow_size` in
  `INFO persistence`). Keep it inside the memory limit's headroom above the
  sizing rule.
- **Turning it off.** Run `redis-cli SAVE` first, so `dump.rdb` holds every
  write, then roll with `appendOnly: false`. The pod starts from `dump.rdb`.
- **Turning it on again: a stale AOF is moved aside.** While AOF is off, the
  graph moves on in `dump.rdb` alone, and the old `appendonlydir` stays on the
  volume. Loading it would bring back the graph as it was when AOF went off
  (executed: 1,100 nodes written, 1,000 read back). So, before it takes an AOF,
  the wrapper compares the snapshot time Redis writes into `dump.rdb` (its
  `ctime` field, read with `redis-check-rdb`) with the newest AOF file's mtime.
  When the snapshot is more than 2 s newer, every AOF write is in the dump: the
  wrapper moves `appendonlydir` aside whole to `appendonlydir.stale-<UTC time>`
  (never deletes it), logs `acr-falkordb: STALE AOF: …`, and starts from
  `dump.rdb`; the hook then writes a new AOF. A graceful restart with AOF on does
  not trip it, because Redis rewrites the manifest at shutdown. A SIGKILL after a
  quiet period longer than a save interval can trip it; that is safe (the dump
  holds every write) and leaves one more `.stale-` directory. Delete
  `.stale-` directories by hand once the graph has been read back: the chart
  never deletes them. Every start logs their count and size (`acr-falkordb: N
  stale AOF dirs …`), and more than one logs `acr-falkordb: WARNING: N stale AOF
  dirs (appendonlydir.stale-*) hold K KiB on the data volume`. If the snapshot
  time cannot be read, the wrapper says so and takes the AOF.
- **The check needs the data volume's mtimes on the node's clock.** That holds for
  a local volume. On a network volume whose server sets mtimes with another
  clock, the comparison can be off by the skew between the two clocks.

### Vocabulary labels on an answer

`vocabulary_labels` is always served on every answer: the service's own word for
each closed value in that result, and the status correction sentence. It was
behind `ACR_CONTEXT_FABRIC_VOCABULARY_LABELS_ENABLED` once; that setting and the
helm value `contextFabric.vocabularyLabelsEnabled` are gone.

**Consumer pins.** The result root is `additionalProperties:false`, and acr and web
roll separately, so a consumer on a pin that does not carry the field fails every
answer that holds the map. Before rolling an acr that always serves the map to an
environment, confirm that the deployed pins of ask-dev, web and every MCP client
there carry `vocabulary_labels` in their vendored result schema.

The map is composed on a served copy at both doors that serve a result: the
create route, for every engine exit and the event stream, and the read by id,
for the replay of a done submission and the attach terminal. It is never stored, so
it needs no migration and no backfill.

**The investment treemap.** `ACR_CONTEXT_FABRIC_INVESTMENT_TREEMAP_ENABLED`
(chart: `contextFabric.investmentTreemapEnabled`, default `false`) turns on the
`investment_theme_share` render rule. `render_shapes.selected_by` is a closed
enum, so a consumer on a pin that does not hold the rule fails every answer that
carries the shape. Confirm web's and ask-dev's pins first, then set the flag.

**Investment breakdown measures.** `ISSUE_SIZE` is a breakdown measure of all four
investment operations through run_operation (`investmentBreakdown`,
`investmentFull`, `investmentBreakdownTeam`, `investmentBreakdownRepository`;
ISSUE_SIZE admission widened the two ORG entries, which the breakdown work had left on the shared
list). `CHURN_LOC` is on none. The contract is `contracts/mcp/operations.v1.json`,
generated by `make contract-write`.

**The work-item team breakdown.** `teamWorkItemBreakdown` is a
served run_operation entry for the unrestricted caller: the InvestmentBreakdown
document under its own ops registry name (`TeamWorkItemBreakdown`, ops
`5c321277`, the investment-breakdown fix), asked for dimension `TEAM` and measure
`CYCLE_TIME_HOURS` with `batch.useInvestment` forced `false`. ops then reads the
work-item path: completed work items joined to primary team attribution, keyed by
team id (hours; for linear:CHAOS over 2026-08-06..2026-11-04, 15.81, against the
work-unit values 439.9 and 103.2 the same breakdown gives on the investment
path). One operation name serves one basis: the four investment operations keep
forcing `useInvestment` true and refuse dimension `TEAM`. A team with no work item
completed in the window has no row, which is not a zero. The vendored registry
(`contracts/mcp/ops-catalogue/registry.v1.json`) holds the ops f67b568a rows, as
the ops registry dump command prints them there. At f67b568a the three scoped
documents (`investmentBreakdownTeam`, `investmentBreakdownRepository`,
`teamWorkItemBreakdown`) select `analytics.evidenceQualityStats.sizedUnitCount`;
the O4 capture predates it, so the recorded O4 run leaves the team and
repository investment operations out (`advancedPastCapture`), the value plan
excludes the path, and the capture is taken again on the next venue move. The O4 oracle lists the operation in
`notRecordedOperations` until the venue serves the document and the capture is
taken again. A new `devhealthfacts.QueryVersion` marks the widening.

**The investment sunburst.** `ACR_CONTEXT_FABRIC_INVESTMENT_SUNBURST_ENABLED`
(chart: `contextFabric.investmentSunburstEnabled`, default `false`) is the one
switch of the sunburst. With it on, a team or repository investment read asks
ops for the THEME and the SUBCATEGORY breakdown of its one subject
(`investmentBreakdownTeam` or `investmentBreakdownRepository`, measure
`ISSUE_SIZE`, through the run_operation policy), the fact carries the
`subcategory_breakdown` detail table, and the `investment_subcategory_share`
rule draws it. A refused, failed or incomplete call gives no table and a coverage
reason, and the Warn line `devhealthfacts.investment_subcategory_breakdown_withheld`
counts it. A read that asks for more than one team or repository makes no call
and gives the coverage reason `several_subjects`. An ops answer with a key
outside the canonical theme or subcategory list writes the Warn line
`devhealthfacts.investment_subcategory_breakdown_noncanonical_key` (counts only),
even at 0: at 0 the key places nothing and the table is served; above 0 the
table is withheld too. The switch joins the answer-reuse key. Same order: pins first, then
the flag. With the flag off, no call is made and both doors that serve a result
remove a stored sunburst.

**The repository and team mix from ops.**
`ACR_CONTEXT_FABRIC_INVESTMENT_REPOSITORY_FROM_OPS_ENABLED` and
`ACR_CONTEXT_FABRIC_INVESTMENT_TEAM_FROM_OPS_ENABLED` (chart:
`contextFabric.investmentRepositoryFromOpsEnabled` and
`investmentTeamFromOpsEnabled`, default `true`; set `false` to read the mix from ACR's SQL) make the
repository and the team investment fact the ops answer of
`investmentBreakdownRepository` and `investmentBreakdownTeam` (THEME and
SUBCATEGORY under `ISSUE_SIZE`, plus `evidenceQualityStats`): ACR writes no SQL
for the number. The facts say so in `mix_source` (`ops.investmentBreakdown...`)
and `attribution_basis` (`ops_repo_effort_lines_changed`,
`ops_team_owner_share_lines_changed`). Each switch moves the stamped version
(`QueryVersionFor` adds `+repository_from_ops` or `+team_from_ops`), so stored
answers of the other source are not reused. A deployment that must stay on the SQL
read sets them `false`. Differences from the SQL read, measured on askdev-1 (ACR
b396b7d4, ops 9559a382, org 70d529e0, trailing 30 days, switches off then on):

- A unit is split across repositories by lines changed (ops
  `work_unit_repo_effort`), not by PR-ref count, and a team's number is its
  owned repositories weighted by owner share (D5988); a project's linked pull
  requests are not added to a team (team-attribution.md:1566-1576). Shares move:
  repositories by up to 1.6 points, the team by up to 1.2 points.
- `work_unit_count` and `uncategorized_unit_count` count the units that touch the
  repository (the unit's own repository or any repository effort row, ops
  `teamscope.UnitScope`), not the units its PR refs attribute to it; the
  denominator stays share-weighted, so a unit counts whole in the count and by
  its share in the denominator. Measured: 1031 to 1993, 2629 to 3709, 453 to 1414
  units; denominators 992.998 to 1085.16, 2607.44 to 2825.12, 414.811 to 485.041.
  A team whose repositories have only a sliver of a unit's effort (team
  gl:full.chaos, 533 units, denominator 34.93) now has a mix where the SQL read
  had none.
- Not emitted: `owned_repository_count`, the project-reached fields and the SQL
  empty-cause tokens. `repository_theme_breakdown` is emitted on a one-team read
  only with the sankey switch on: a narrow SQL reader builds it (the absolute
  effort per repository is not an ops answer); with the switch off no work-unit
  statement runs. A past-window team read carries no
  `investment_ownership_as_synced` note on this path. A subject with no
  ops answer gets one closed `investment_mix_from_ops_withheld` reason
  (`window_not_whole_days`, `not_served`, `incomplete`, `unreadable`,
  `unknown_key`, `theme_cross_check`, `unit_counts_disagree`, `no_data`,
  `read_cap`, `sizing_coverage_not_served`, `prior_window_not_served`).
- Sizing coverage needs the ops pin that selects `sizedUnitCount`; without it
  `sizing_coverage` and `unsized_unit_count` are not served and the reason says
  so.
- A window is sent only as whole UTC days whose last day is over. A `range` window
  with an end at a UTC midnight is the same period as a `trailing` one (the mix
  reads `to_ts < end` either way), so it is served.
- A read asks ops for at most 10 repositories or teams (two calls each, three for
  a team with a prior window); the rest get `read_cap`.

**The investment sankey.** `ACR_CONTEXT_FABRIC_INVESTMENT_SANKEY_ENABLED`
(chart: `contextFabric.investmentSankeyEnabled`, default `false`) turns on the
`investment_repository_flow` render rule: one team's effort from its
repositories to the themes, for a question about how a team's effort split
across its repositories. It is its own switch, apart from the treemap's, and
follows the same order: confirm web's and ask-dev's pins first, then set it. The
switch joins the answer-reuse key, so an answer stored while it was off is not
reused once it is on, and both serving doors strip a stored sankey while it is
off.

**The comparison table.** `ACR_CONTEXT_FABRIC_COMPARISON_TABLE_ENABLED` (chart:
`contextFabric.comparisonTableEnabled`, default `false`) turns on the
`comparison_side_by_side` render rule, with the same order: pins first, then the
flag. With the flag off, both doors that serve a result remove a stored table.

**The landscape quadrant.** `ACR_CONTEXT_FABRIC_LANDSCAPE_QUADRANT_ENABLED`
(chart: `contextFabric.landscapeQuadrantEnabled`, default `false`) turns on the
`landscape_position` render rule, with the same order: pins first, then the
flag. With the flag off, both doors that serve a result remove a stored
quadrant and its served line.

**The read fallback.** `ACR_CONTEXT_FABRIC_READ_FALLBACK_ENABLED` (chart:
`contextFabric.readFallbackEnabled`, default `false`, the model-planned-reads change) lets the model
plan which canonical fact kinds an answer reads when the question's fixed family
cannot serve it: a ranking family asked for a judgment its attention measure
cannot give, a ranking family whose listed kinds include no kind the ranking reads (the interpreter names the judgment kind only sometimes, so this test reads the listed kinds), or a listed kind that no capability serves for the member kind. The decision line names which test fired (`trigger`: `judgment_kind`, `ranking_inputs`, `judgment_kind_and_ranking_inputs` when both hold, `kind_unserved`, or `none`). The
server validates the plan (`read_facts` steps over the kinds offered for the
member kind, at most 4 steps of 4 kinds) and reads the kinds through the normal
fact read, after every kind the family planned. The planner call is
`plan_reads`, with its own receipt; it runs on the interpret model (or on an
organization's own model) with at most 15 seconds. An applied plan sets
`answer_plan.fallback`, adds the service sentence that the model chose the reads,
and saves the answer as never reusable. A planner failure or a refused plan
leaves the family plan as it is. Every turn writes one
`context fabric read fallback decision` Info line (reason, outcome, planned kind
count). Order: web's and ask-dev's pins first, then the flag. With the flag off,
no planner call is made.

**Budget.** The map counts against the byte budget it is served under. The engine
fits an answer with no map, so a label never costs a row, and a label never refuses
an answer. The shed is tiered: the full map; then only `answer_status:*`,
`status_correction:note`, `judgment_mismatch:note` and `temporal:note`; then no map;
then no stamped source words. So a cut answer
keeps its status word and its note, and its pill says as much as its limitation
does. A consumer takes its generic path for the words that are gone. The projection
sheds by the same tiers, before any row. Each shed logs `context fabric vocabulary labels shed`, with
`surface` and `tier` (`status_only` or `none`).

### Investigation event stream

`ACR_CONTEXT_FABRIC_EVENT_STREAM_ENABLED` (default `false`) lets
`POST /api/v1/context-fabric/investigations` answer a request with
`Accept: text/event-stream` (exactly that value) as a Server-Sent Events
stream of `context_fabric_investigation_event.v1` events. With it off, such a
request gets `406 stream_unavailable` before any admission work; every other
`Accept` value gets the JSON response, unchanged, whatever the flag. The
contract and its grammar: `docs/design/context-fabric-architecture-diagrams.md`
§16.

What an operator can rely on and see:

- A heartbeat frame follows 10 s with no other event, so an nginx ingress with
  `proxy-read-timeout: 60` stays open on a long run; the response sets
  `X-Accel-Buffering: no` and `Cache-Control: no-store, no-transform`.
- Every frame write moves the connection's write deadline 30 s ahead
  (`http.ResponseController`), so `ACR_WRITE_TIMEOUT` (an absolute deadline
  for the whole response) does not cut a stream; a single write that cannot
  finish in 30 s still fails.
- The connection owns the run: a client that disconnects cancels the
  investigation, and so does a failed frame write. Exception: with the run
  lease on (below) a submission's streamed run is ACR's.
- Byte caps, in wire bytes with the framing included (the browser counts the
  same way): one frame at most `ACR_MAX_SERIALIZED_BYTES` + 64 KiB; the whole
  stream at most 8 MiB, of which the last `ACR_MAX_SERIALIZED_BYTES` + 64 KiB is
  reserved for the terminal. A frame over the frame cap is not written (ERROR
  `... event refused: the frame is over the frame cap`, `failure_class`
  `event_stream_frame_cap`); a result over it ends the stream with
  `error{budget_refusal}` (413, `details.reason` `stream_frame_cap`). A
  non-terminal frame that would cross 8 MiB minus the reserve is not written:
  the stream ends with `error{budget_refusal}` (`details.reason`
  `stream_byte_budget`) inside the reserve, and the run is cancelled (WARN
  `... event stream reached its byte budget`, `failure_class`
  `event_stream_byte_budget`; `cancel effective` cause `stream_byte_budget`).
- `accepted` carries `thread_id` when the request sent `X-ACR-Thread-ID`, and
  `submission_id` when it sent `X-ACR-Submission-ID`.
- Log lines (all carry `request_id`): `context fabric investigation event
  stream opened` (reserved id, budget), `... closed` (frames, terminal,
  `events_dropped`, `write_failed`, `bytes_written`, `budget_exhausted`),
  `context fabric investigation cancel effective` (`cause`:
  `client_disconnected`, `write_failed`, `stream_byte_budget`, `deadline` or
  `run_cancelled`; `t_eff`, RFC 3339 with nanoseconds),
  `context fabric model attempt started` (one per model attempt: `attempt`,
  `started_at`), and WARN `context fabric investigation events dropped`
  (`stage`, `count`; written after the run) with the counter
  `acr_investigation_events_dropped_total` (expected 0).
- A stream that ends without a terminal event was interrupted (a disconnect,
  pod loss); the stored result, when the save had finished, is read back by id.
- A panic after the stream started (outside the investigator) logs ERROR
  `request panic recovered` (`failure_class` `event_stream_panic`, status 200).
  On the handler, the stream ends with an `internal_error` terminal. On the
  pump goroutine (stage and heartbeat writes), the writer is not trusted again:
  the stream is marked failed, the run is cancelled (`cancel effective` cause
  `write_failed`), and the response ends without a terminal.
- `t_eff` is taken when the run context ends, before the line waits for the
  stream's lock (a frame write can hold it up to the 30 s write deadline).


### Ask Dev page context subject hints

Web sends the entities of the page an Ask Dev question is asked from as
`requested_scope.subject_hints[]` with source `ask_dev_page_context`, each id
built in acr's canonical form from its natural keys. Only an id byte-equal to
the projected node commits on that identity; any other id falls back to label
search. `contracts/examples/v1/context_fabric_canonical_id_vectors.v1.json`
(schema `context_fabric_canonical_id_vectors.v1`) holds test vectors for the
organization, repository, team, pull request, work item and project ids, each
the output of the builder the projector itself calls; a work item or project
key whose id would exceed 256 bytes is `omitted: true`, and the caller then
sends no id. CI fails when the file differs from the builders' output;
regenerate it with `ACR_WRITE_CANONICAL_ID_VECTORS=1 go test
./internal/contextfabric/devhealthsource/ -run
TestCanonicalIDVectorsMatchTheBuilders`.

Log line (INFO, at most one per request that carries an
`ask_dev_page_context` hint): `context fabric resolution trace: page hint
lookup`. A request resolves its hints once: by the offers-only resolution
when the window gate asks for a window (a question that states none), else by
the decisive resolution, and both count the same way. Each page hint takes one outcome: `exact_hit` (the exact id lookup
found the node), `label_fallback` (it did not, the hint has a label, and the
term search completed, so the label was searched) or `unresolved` (it did not,
and the term search did not complete or the hint has no label). Fields:
`request_id`, `stage` (`page_hint_lookup`), `page_hints`, `exact_hit`,
`label_fallback`, `unresolved`, `search_fallback` (whether the term search
completed: every term searched without error; a search that fails is
`false`), and
`exact_hit_by_kind`, `label_fallback_by_kind`, `unresolved_by_kind` (counts
keyed by subject kind). The line carries no canonical id, label or question
text. A rise in `label_fallback` or `unresolved` suggests web's ids no longer
match acr's, or that the subject is not in the graph yet.

### Anchor binding across turns

Two `acr-api` switches control how a conversation keeps its accepted subject
(the anchor) from one turn to the next. Both default to `true`. No helm key
sets them; set the env var on `acr-api` to change one.

| Variable | Default | Effect |
| --- | --- | --- |
| `ACR_CONTEXT_FABRIC_ANCHOR_BINDING_COUNT_ENABLED` | `true` | The anchor binding's kind (a redeemed anchor receipt, else an admitted carried binding) applies to the turn before resolution, so retrieval, the count, discovery and the capture read one kind. |
| `ACR_CONTEXT_FABRIC_ANCHOR_BINDING_CARRY_ENABLED` | `true` | The admitted anchor binding is the only source of the carried anchor on a same-question continuation. A changed question under a continuation is also admitted onto the bound anchor, so a follow-up that names no subject offers the remembered one first. |

`false` restores the earlier behaviour (both switches off): the model's kind
stands, and the confirmed-need ledger carries the anchor. A value
that is not a boolean fails startup. Startup logs both values as
`context_fabric_anchor_binding_count_enabled` and
`context_fabric_anchor_binding_carry_enabled`. The retired
`ACR_CONTEXT_FABRIC_ANCHOR_BINDING_FOLLOW_UP_ENABLED` is not read.

### Ask Dev run lease

`ACR_CONTEXT_FABRIC_RUN_LEASE_ENABLED` (helm `contextFabric.runLeaseEnabled`,
default `false`; refused at start, and by the render, without
`ACR_CONTEXT_FABRIC_EVENT_STREAM_ENABLED`) runs a streamed create request that
names `X-ACR-Submission-ID` under an ACR-owned lease. Design and diagram:
`docs/design/context-fabric-architecture-diagrams.md` §19.

Turn it on wherever Ask Dev runs. With it off, Stop has nothing to cancel: `POST
.../cancel` answers 404 `run_lease_disabled`, the run goes on, and the answer
appears after the user pressed Stop. A production enable needs the
production event stream flag first.

- A disconnect does not cancel the run. The run writes every event to
  `acr.context_fabric_investigation_run_events` first; the client attaches
  again with `GET /api/v1/context-fabric/investigations/submissions/{id}/events`
  (`Last-Event-ID`) on any replica, and cancels with `POST .../cancel`.
- Lease 15 s, renewed every 5 s; cancel polled every 1 s (same-replica cancel
  at once); bound t_eff - t_req <= 5 s. A run whose replica stops is taken over
  by any replica within one lease term plus 5 s and ends `run_lost`.
- The event log is bounded (128 non-terminal events per run plus the
  terminal) and goes with its submission record (foreign key, cascade); the
  organization purge names it.
- Holder ids are the pod's host name plus 32 random bits; clock skew between
  replicas shortens or lengthens the lease by the skew (the lease compares the
  replicas' clocks).
- Log lines (all carry `request_id`): `context fabric investigation run lease`
  (WARN `outcome` `lease_lost` with `reason` `taken_over`, `record_gone`,
  `record_final` or `renewal_unreachable`; WARN `check_failed`; INFO
  `cancel_seen` with `t_req`), `context fabric investigation run taken over`
  (WARN, one per run: `previous_holder`, `taker`, `lease_expired_at`,
  `terminal_seq`), `context fabric investigation run attach` (`outcome`
  `attached`, `terminal`, `detached`, `interrupted`, `ended`, `cursor_expired`
  with `reason`, `not_found`, `refused`, `store_unavailable`),
  `context fabric investigation run cancel` (`outcome` `requested` with
  `t_req` and `holder_local`, `already_final`, `not_leased`, `not_found`),
  `... event stream viewer detached`, ERROR `... run event log write failed`
  (`failure_class` `event_log_write`; the run is cancelled, cause
  `event_log_failed`). The cancel effective line of a leased run carries
  `leased` true and its causes `cancel_requested` (with `t_req` and
  `t_eff_minus_t_req_ms`), `lease_lost`, `event_log_failed`,
  `stream_byte_budget` or `deadline`.
- Rollback: turn the flag off. Runs already leased finish under their lease;
  new runs are connection-owned; attach and cancel answer 404.

### Context Fabric model provider (BYO LLM)

The investigation endpoint interprets the question and synthesises the
answer through `internal/contextfabric.ModelRuntime`. Hosted composition
builds it in `internal/runtime/hosted.newContextFabricModelRuntime` from
`internal/contextfabric/modelprovider`, which builds the shared dev-health-go llm clients the runtime calls.

**BYO LLM is the supported shape**, so the configuration surface names a
provider, not a vendor: a provider kind, a base URL, a model id, and a
credential. Pointing it at any OpenAI-compatible endpoint — a customer's
own OpenAI key, a corporate gateway, or a self-hosted vLLM/Ollama/llama.cpp
server — is a pure configuration change. No code change, no new plugin, no
new build.

| Variable | Default | Meaning |
| --- | --- | --- |
| `ACR_CONTEXT_FABRIC_MODEL_API_KEY` / `_FILE` | *(unset)* | Bearer credential, `KEY`/`KEY_FILE` convention (`config.SecretValue`). Required unless a base URL is set. |
| `ACR_CONTEXT_FABRIC_MODEL_BASE_URL` | `https://api.openai.com/v1/` for an OpenAI-compatible provider; the provider's own public endpoint for `anthropic`, `gemini` and `qwen` | API root. Set this for BYO. For `anthropic` it is the root without `/v1` (the client posts to `<base>/v1/messages`). |
| `ACR_CONTEXT_FABRIC_MODEL_PROVIDER` | `openai` | Provider namespace, recorded verbatim as `ModelExecutionReceipt.Provider` and in `model_identity`. It also picks the shared dev-health-go `llm` client: `anthropic` uses the native Messages API (it sends `ACR_CONTEXT_FABRIC_MODEL_MAX_OUTPUT_TOKENS` as its cap, and no interpretation seed); `gemini` uses Google's OpenAI-compatible endpoint without the seed (Gemini answers 400 to one); `qwen` uses Chat Completions (DashScope by default, or any compatible base URL such as Cloudflare Workers AI) with the seed folded into [0, 2^31). Every other name ("openai", a BYO gateway name) uses OpenAI-compatible Chat Completions with the seed. The same names apply to a per-organization config, which is read from the ops settings store. |
| `ACR_CONTEXT_FABRIC_MODEL` | `gpt-5.6-luna` | Bare model id (no provider prefix). Ids containing `/`, e.g. `meta-llama/Llama-3.1-8B-Instruct`, are supported. Default changed from `gpt-5-nano` to `gpt-5.6-luna` in the change that made gpt-5.6-luna the sole generative model — see the measurements below. |
| `ACR_CONTEXT_FABRIC_MODEL_FALLBACK` | *(unset)* | Second, stronger model on the same provider, tried when the primary call fails or returns output that does not validate. Unset by default (a fallback is a second billable call). As of the change that made gpt-5.6-luna the sole generative model, no fallback is recommended for the default `gpt-5.6-luna` primary — see the measurements below. |
| `ACR_CONTEXT_FABRIC_MODEL_PHRASING` | *(unset)* | Distinct model for the SECOND bounded offer-phrasing call (the offer-phrasing change PR2, `internal/contextfabric/chaos4171_offer_phrasing.go`), which rewrites each structure offer's presentation-facing wording under a closed-vocabulary guard. Unset shares the primary `ACR_CONTEXT_FABRIC_MODEL`; set to route phrasing to a smaller/cheaper model. |
| `ACR_CONTEXT_FABRIC_MODEL_TIMEOUT` | `45s` | Bounds one generation attempt (`Config.validate`, 1s–2m, `internal/contextfabric/modelprovider/config.go`). A TUNING variable: it applies only once a provider is identified by one of `ACR_CONTEXT_FABRIC_MODEL_PROVIDER`/`_BASE_URL`/`ACR_CONTEXT_FABRIC_MODEL`/`_FALLBACK`/`_PHRASING`/`_API_KEY`. Setting it alone, with none of those, is ignored (a startup WARN names it) rather than opting the process into provider validation -- `modelprovider.Configured` does NOT treat a tuning-only variable as an opt-in signal (superseding the model-runtime (BYO-LLM) work F5 decision for this subset; the 2026-09-03 prod crash loop this replaces set only this variable). If a deployment does set it alongside a provider identity variable, raising it changes the worst-case math in the retry-topology section below -- recompute `per_attempt`/`per_leg`/`worst_case` before also touching `ACR_REQUEST_TIMEOUT`; this change does not. |
| `ACR_CONTEXT_FABRIC_MODEL_MAX_ATTEMPTS` | `2` | Attempts `genkitruntime` makes per operation (1–3). A TUNING variable; see `ACR_CONTEXT_FABRIC_MODEL_TIMEOUT` above -- alone, with no provider identity variable set, it is ignored (logged) rather than opting in. |
| `ACR_CONTEXT_FABRIC_MODEL_MAX_TRANSPORT_RETRIES` | *(retired)* | No longer used by model calls: they go through the shared dev-health-go `llm` client, which makes exactly one transport retry of a transient failure (rate limit, 5xx, timeout, transport) inside the attempt's own `ACR_CONTEXT_FABRIC_MODEL_TIMEOUT` deadline. Still validated (0–5) when set, and the service logs one startup WARN naming it ("context fabric model variable no longer has an effect"). The chart no longer renders it; remove it from any other deployment values. |
| `ACR_CONTEXT_FABRIC_MODEL_MAX_OUTPUT_TOKENS` | `32768` | Output cap (1024–262144) a model call asks for where its client sends one: the Anthropic Messages API, which requires a cap. The OpenAI-compatible Chat Completions calls send no cap, as the Genkit transport did, so the server's own limit applies. A reply cut at a cap logs a Debug line "context fabric model reply hit the output cap". A TUNING variable. |
| `ACR_CONTEXT_FABRIC_MODEL_ALLOW_INSECURE_BASE_URL` | `false` | Permits a plaintext `http://` base URL. Only for a loopback or private-network BYO server: the credential travels as a bearer token on every request. A TUNING variable; see `ACR_CONTEXT_FABRIC_MODEL_TIMEOUT` above -- alone, with no provider identity variable set, it is ignored (logged) rather than opting in. |
| `ACR_CONTEXT_FABRIC_BYO_ALLOW_NON_PUBLIC_BASE_URL` | `false` | Lets every per-organization BYO model call dial a non-public address. Unset, `false` or malformed (a malformed value logs a warning and stays off): a BYO call dials public addresses only. The check runs at the dial, after DNS resolution, on every address the call connects to: a `base_url` that is an address, a name that resolves to a loopback, private, link-local, shared (`100.64.0.0/10`), documentation, benchmarking or otherwise reserved address (the ops base url validator's table, plus a few acr already refused), a name rebound between two lookups and a redirect to such an address are each refused before any connection. The dial refusal itself has the fixed text `destination resolves to a non-public address` and names no host, address or url; the model client reports the failed call as its own sanitized transport error (`LLM provider endpoint could not be reached`, class `transport`, the model decision line reads `outcome=unavailable`), whose printed forms name no address or url, but whose nested error chain, as for any transport failure, still holds the dialled `scheme://host` (nothing prints it). The refusal is not named in a log line: it reads as a transport failure. An organization with an empty `base_url` (the provider's own endpoint) is held to the same check, which a public endpoint passes. The platform model (`ACR_CONTEXT_FABRIC_MODEL_*`) is never held to it. Set it to `true` only for a deployment whose organizations run their own model server inside the network (it logs a warning at startup); the chart does not set it. Before a roll that adds the check, count (no url printed) the organizations whose stored `base_url` resolves to a non-public address: each one's model calls fail closed after the roll. |
| `ACR_CONTEXT_FABRIC_SYNTHESIS_MAX_INPUT_TOKENS` | `0` (off) | Caps the estimated input tokens of one synthesize prompt, for the platform model, its fallback and every per-organization BYO model alike. The estimate is the system prompt, the output schema and the encoded input, in bytes, divided by 3 and rounded up; it is an estimate, not a provider count, so a prompt denser than 3 bytes per token (non-Latin text, dense JSON) is undercounted and can exceed the cap by that ratio. An input over the cap is never sent: the facts are cut to fit (committed subjects kept), and the answer carries the bounded-input limitation and one `synthesis_input_bounded` coverage detail per fact kind (facts given of facts read). When no cut fits, the call ends as `model_input_size` with no model call. The cap bounds one prompt; one synthesize call sends the same prompt once per draw, so its estimated input is at most cap x (draws, at most 3, from `ACR_CONTEXT_FABRIC_SYNTHESIS_MAX_RESYNTHESIS_ATTEMPTS`, + 1 when a fallback model is set), plus cap for each transport retry the provider billed. The interpret call has its own cap, `ACR_CONTEXT_FABRIC_INTERPRET_MAX_INPUT_TOKENS`. With the cap on, the `context fabric synthesis input` line carries `input_token_estimate` and `input_token_cap`. Unset, blank or `0` is off (today's 512 KiB byte bound only). A positive value below `genkitruntime.MinSynthesisInputTokens` (about 11.9K tokens today: the prompt overhead plus the 8 KiB byte floor every model input keeps) is raised to that minimum with a warning, so a strict cap stays strict. A negative or non-numeric value logs a warning and stays off. |
| `ACR_CONTEXT_FABRIC_INTERPRET_MAX_INPUT_TOKENS` | `0` (off) | Caps the estimated input tokens of one interpret prompt, for the platform model, its fallback and every per-organization BYO model alike. The estimate is the system prompt, the output schema and the encoded input, in bytes, divided by 3 and rounded up; it is an estimate, not a provider count, so a prompt denser than 3 bytes per token is undercounted by that ratio. An input over the cap is never sent and nothing is retried or redrawn: the call ends as `model_input_too_large` with no model call and no fallback call. The cap bounds one prompt; an input over it returns before any send, so the draw and retry multiplier never applies to it. An input within the cap is still sent once per draw and per retry, so one interpret call's estimated input is at most cap x (draws x attempts). Unset, blank or `0` is off (today's 512 KiB byte bound only). A positive value below `genkitruntime.MinInterpretInputTokens` (the prompt overhead plus the 8 KiB byte floor) is raised to that minimum with a warning. A negative or non-numeric value logs a warning and stays off. |

### Per-organization BYO LLM

The variables above configure the **deployment-default** provider. An
organization configures its own provider/base URL/model/fallback/credential in
the Dev Health settings store (the web AI Setup > BYO LLM page); acr reads it
from ops' internal `GET /api/v1/internal/acr/orgs/{org_id}/llm-config` with the
entitlement client (`ACR_DEV_HEALTH_ENTITLEMENT_URL` and the
`ACR_AUTH_WORKLOAD_*` client; it sends acr-api's workload token), whenever a Dev Health entitlement client is configured, and
exposes no write route. acr holds no BYO store and no settings encryption key.
Without the client (local/dev) there is no per-organization source: the
platform model answers every organization and start-up logs one INFO line.
The former `ACR_CONTEXT_FABRIC_ORG_LLM_CONFIG_SOURCE` setting was removed
 and is ignored; a deployment that still sets it gets one WARN. Per-request resolution: an organization with a configuration gets its
own runtime; an organization with none falls through to the deployment
default; an organization whose credential is broken (401/403 from its
provider) gets a 503 scoped to that organization only — it never silently
falls back to the deployment credential (explicit prohibition; see the TRD).
A configuration change takes effect on the organization's next request, no
restart needed (`internal/contextfabric/modelruntimeresolver` caches a
constructed runtime keyed by the config's `generation` and rebuilds when it
changes).

### BYO model requirements and provider limits

An organization's own model runs both Context Fabric calls: interpretation
and synthesis. The organization's own configuration always wins over the
deployment model, including for an organization that also holds
`acr_service_model`; the `context fabric service model decision` log line then
reports `basis=own_model` with the deployment model withheld for the turn: if
the configuration is gone when the runtime is resolved, the turn fails as
model-unavailable and never falls back to the deployment model. The gate's
basis binds the whole turn: a turn admitted on the deployment model
(`platform_model_fallback`) is served by it on every call even if an
own configuration appears mid-turn, and an unreadable configuration at the gate
fails the turn as unavailable.

The output mode is picked from the provider before the call, never after a
refusal (a refused call is billed for its input tokens, so there is no
fallback to another mode):

| Provider | Mode | Enforcement |
| --- | --- | --- |
| Anthropic | Interpretation: `output_config` JSON schema (the closed wire form below). Synthesis: one tool call carrying the schema | In schema mode the provider enforces only the subset it accepts: the client drops numeric, string and array bounds before sending, and ACR's local check still enforces them. The tool-call mode is not strict: the model may break the schema. |
| OpenAI and OpenAI-compatible (local, Qwen) | JSON object, with the schema as text in the system message | Not enforced by the provider. |

Provider limits that decide the Anthropic mode (`dev-health-go/llm`,
`anthropic_schema_fit.go`): at most 24 optional properties and 16 union-typed
properties across one request, `additionalProperties` false on every object,
and no conditional keywords (`if`, `then`, `not`). The interpretation output
schema is sent to Anthropic in a closed wire form (`genkitruntime/strict_wire.go`):
open maps become key/value lists, scalar values become tagged records, the
time-context conditional rules move into the description (the local check still
enforces them), and every property is required (an optional string or list is
sent as "" or [], an optional object or date as null). The reply is restored to
the served shape before the local check, so the answer contract is unchanged,
and the `context fabric model answer format path` log line reports
`format_path=schema` for interpret. The synthesis schema stays on the tool-call
mode on purpose: its closed form is refused by Anthropic with HTTP 400 "The
compiled grammar is too large" (a limit the fit check cannot see), and the
mode is chosen per operation before the call, never switched after a refusal.
OpenAI-compatible kinds get no provider-enforced schema. A BYO model that
returns JSON breaking the schema is refused by the local check, never answered
by another model.
Models that refuse a forced tool choice (Opus
5.5, Sonnet 5.5, Fable 5.1, Mythos 5.1) get tool choice `auto`.

A reply that is not JSON, or that fails the output schema, is a rejected draw.
It is redrawn within the request deadline, and when the last draw is still
rejected the interpretation fails with HTTP 422 `interpretation_rejected`. That
means the model's output was rejected, not that the question is over a limit.
The rejection names its rule in the receipt and the log (`rejection_reason`):
`output_not_json`, `output_schema_violation` or `output_decode_failed` for a
draw that broke the output schema, or the validator rule that refused it. The
log line `context fabric model reply failed the output schema` lists the
failing JSON paths and rules, never a value.

### Answer reuse

| Variable | Default | Meaning |
| --- | --- | --- |
| `ACR_CONTEXT_FABRIC_ANSWER_REUSE_MAX_AGE` | *(unset — disabled)* | Staleness window (1m–24h when set). A stored investigation result older than this is never reused, regardless of whether every other reuse condition holds. Leaving this unset disables answer reuse entirely: every Investigate call runs fresh, exactly as if `pginvestigation.WithAnswerReuse` were never passed. |

**What a reuse hit is rechecked against, and when it degrades.** Before a
stored answer is served, every subject it names is re-resolved and every
evidence reference it would serve is re-proved against a fresh graph
discovery for the CURRENT caller. The rule the recheck enforces is *never
serve a reference the caller can no longer see*, and it covers the whole
payload, not only the answer's own citations -- a reused result is served
whole.

The evidence half first tries a direct read: one keyed read of
the relationships between the endpoints of the edges the answer serves, sent
through the walk's own edge and endpoint gates and its admission. When that
read and the re-resolved subjects prove every reference, the answer is served
without a discovery walk. Anything it cannot prove -- a reference with no
served edge, an edge the gates now refuse, a failed or cut read, a request
narrowed by repository, project or team -- goes to the full discovery walk,
which then decides exactly as before. The direct read never refuses by
itself. It may prove an edge that the walk's own edge budget would have cut;
that is the one difference, and it is not a weaker gate.

The outcome is one of three, and they are distinguishable in telemetry:

- **`hit`** -- everything the stored payload would serve is still visible.
  Served unchanged, zero model calls.
- **`hit_degraded`** -- some references could not be proved visible, but
  none of them was one of the answer's own citations. The unprovable
  references (and any item they left without evidence) are REMOVED before
  the answer is served, `coverage.partial` becomes true, and the narrowing
  is disclosed both as a structured coverage detail
  (`reuse_auxiliary_refs_stripped`, carrying the count) and as a
  `degraded_reasons[]` string. **Read this as a narrowed answer, not as a
  clean cache hit** -- a reuse rate that folds the two together hides how
  much a caller is losing.
- **a miss** -- reuse did not happen and the call ran fresh.
  `miss_evidence_containment` now means specifically that one of the
  answer's own CITATIONS is no longer visible;
  `miss_recheck_deadline` means the recheck spent its own time budget, so
  nothing was proven either way, and the fresh path runs on the request's
  deadline. It says nothing about authorization.
  `miss_recheck_cancelled` means the request itself ended during the recheck,
  by the caller's cancellation or the request's deadline. It says nothing about
  authorization or the graph, and it is named when the budget ended too.
  `miss_recheck_unavailable` means the fresh discovery failed, so nothing
  was proved either way; `miss_hint_not_committed` means the request carried a subject hint the stored answer did not commit; `miss_scope_identity` means the request named project or team selectors and only a row keyed without them exists (never served); `miss_degrade_invalid` means a narrowing was
  possible in principle but the stripped payload would not have satisfied
  the result contract, so it was refused rather than served malformed.

The `context fabric answer reuse containment` log line carries the
measurement behind all of this per attempt -- references demanded, proved
visible, and missing, plus what a degrade removed. A low reuse rate is
diagnosed from those counts, not from the outcome label alone: "demanded
far more than was visible" and "authorization genuinely narrowed" are
different problems that the label cannot separate.

**Retrieval discriminators.** Every reuse-participating row
additionally persists two conjunctive equality dimensions (migration `0014`):
the **embed retrieval identity** (`<provider>/<model>#<composition tag>`, or
the literal `none` when no embedder is configured) and the **retrieval policy
version** (`rp1`; bumped in code whenever tau/K/HNSW retrieval defaults
change). Both are computed from the running binary's configuration at save
and lookup time, so a deploy that changes embed-text semantics or retrieval
policy stops matching stored answers **atomically with the deploy** — no
epoch bump or operator action required for the reuse side. Pre-`0014` rows
hold NULL in both columns and never match.

**Two-phase rollout gate — REQUIRED for any embed-semantic change.** The
fail-closed property above holds **per replica**, not per fleet: the
migration framework deliberately tolerates an older binary against a newer
schema during a rolling deploy, and a pre-`0014` binary runs the
predicate-less lookup — the new columns are simply never compared — so an
undrained old replica happily reuses pre-change answers after the migration
lands. Therefore any change to embed-text composition or semantic embed
configuration (Layer B/C: templates, the composition tag, rune cap, body
gate, prefix selector) must roll out in two phases:

1. **Phase 1 — persistence and enforcement, unchanged semantics.** Deploy
   the binary that persists and compares `embed_retrieval_identity` /
   `retrieval_policy_version` (with migration `0014` applied), with NO
   semantic change active. **Drain the fleet completely** — verify no
   predicate-less replica still serves traffic before proceeding. This
   drain step is load-bearing, not ceremonial: it is the only thing that
   closes the old-replica reuse window.
2. **Phase 2 — semantic activation.** Deploy the composition/config change.
   Every replica now computes a moved discriminator, so stored pre-change
   answers stop matching fleet-wide at the moment of the deploy, and the
   node-side identity stamp independently fails vectors closed to lexical
   until the prescribed `acr-projector rebuild --org` runs per organization.

**Graph-epoch binding (the graph-lifecycle design §2.1/§2.3).** Every reuse-participating row
additionally persists the organization's active graph-lifecycle epoch
(migration `0021`, `graph_epoch`) — the epoch `contextfabric.
ResolvedGraphBinding` resolved once, before the graph reads that produced the
row, via the same per-org build-aside-and-swap pointer `acr-projector`'s
lifecycle machinery serves reads from (`OrgEpochResolver`, `docs/design/`
`context-fabric-*` lifecycle design). This is a THIRD, structurally distinct
dimension from the staleness-window/rebuild-invalidation-epoch pair above: it
does not require operator action or a two-phase rollout, because it moves
automatically and only as a real consequence of a per-org build/flip
(§3.1) — never as a deploy-time configuration change the way embed-text
semantics or retrieval policy do. A pre-`0021` row holds NULL and never
matches (same fail-closed convention as every other reuse column). Every
organization defaults to epoch 0 (the legacy, unsuffixed graph key) until
its first migration to the build-aside-and-swap pointer, so this dimension
is inert for the whole fleet until that lands.

### Ask Dev submissions and shared limits

A create-investigation request that names `X-ACR-Submission-ID` is one user submit: it is admitted once (a record in `acr.context_fabric_investigation_submissions`), runs at most once, and its result is served to its principal only. Admission enforces three SHARED limits, decided in one PostgreSQL transaction serialized per organization, so they hold across every replica:

| Variable | Default | Scope | Counts |
| --- | --- | --- | --- |
| `ACR_ASK_DEV_MAX_RUNNING_PER_PRINCIPAL` | 2 (1–16) | shared, per principal | running submission runs inside their budget |
| `ACR_ASK_DEV_MAX_RUNNING_PER_ORG` | 4 (≥ the per-principal limit, ≤ 64) | shared, per organization | the same, over the organization |
| `ACR_ASK_DEV_MONTHLY_RUN_ALLOWANCE` | 1000 (1–5000) | shared, per organization and calendar month UTC | admitted runs on the deployment's own model |

- A refusal is `429 concurrency_limited` (`details.limit` = `principal` or `org`, `Retry-After: 3`) or `429 allowance_exhausted` (`Retry-After` = the start of the next UTC month). Nothing is admitted or counted.
- Not counted: a repeat of an admitted submission id (replay, in-progress, mismatch), a status read, a request without the header on the organization's own model, a refused admission. A run on the organization's own model counts to the two concurrency limits only.
- **A create without `X-ACR-Submission-ID`** — MCP and API callers (org-bearer), ask-dev standalone — that runs on the deployment's model is admitted under a server-minted key (`acr-implicit-<hex>`) in the same transaction and against the same three shared limits, and is refused `429` the same way. The record is not repeatable and does not bind the result: the answer keeps organization-bearer reads by id. It is released (`done_unsaved`, completion `implicit_released`) when the run serves, abandoned when it fails, and swept at expiry if its pod dies. The final write is attempted up to 3 times in total. If the store still cannot record the end, the slot stays held until the record's expiry (run budget + 30 s): over-counted, never under-counted, and logged at Error. Its admission line is `outcome=admitted_implicit` with `platform_run=true`; its refusal lines carry `implicit=true`. The `acr-implicit-` prefix is an operator marker, not a reserved namespace: a client id may use it, under its own principal's key. With no submission store composed (not the hosted runtime), such a create runs uncounted and logs `outcome=store_unavailable`, `error_class=store_not_configured` at Warn.
- **Residual:** a create without the header that runs on the organization's OWN model is still admitted to no shared limit (no record). It spends the organization's own budget, not the deployment's.
- Counted and never refunded: an admitted platform run that then fails, including a `429 rate_limited` from the model or graph runtime (that 429 carries no `Retry-After`). Its record ends `abandoned` and frees its concurrency slot at once.
- The monthly aggregate `acr.context_fabric_usage_monthly` is content-free (counts only). Retention and result deletion leave it unchanged (deleting submission records or results does not refund a run). The organization purge deletes the organization's rows, so no row keyed by a purged organization stays, and the write fence refuses a later write for it.
- **Cost is not metered.** ACR records token counts per model call (`ModelExecutionReceipt.Usage`) but no price, so `cost_micro_usd` stays NULL and a USD ceiling cannot be enforced in ACR; it is reported only.
- **The request rate limit is per replica.** `ACR_REQUESTS_PER_MINUTE` (`limits.Manager`) counts in process memory: with N `acr-api` replicas the effective ceiling is N times the configured value. The three limits above are the shared ones.
- A sweeper on every replica (every 30 s) completes running records whose result was stored and abandons those past their budget plus 30 s, so a run lost with its pod frees its concurrency slot.
- **Retention (plan D-22), behind `ACR_ASK_DEV_RETENTION_ENABLED` (default off; off keeps every row and reads as before, and startup logs `context fabric retention sweep` with `outcome=disabled`).** Retention runs as the runtime role; no dedicated role (chris 2026-10-31). When on, acr-api runs it on its own pool with no credential or DSN of its own: `internal/dbacl.RuntimeGrants` holds every privilege it needs (`RetentionPrivileges`), and `grant-runtime-acl` grants them with the rest of the runtime set. It runs a grant probe, and a retention job on every replica (every 5 minutes, 500 units a pass) removes the Ask Dev backing set: an expired thread (retention `0`: last turn + 24 h; `30`: + 30 days) whole; a deleted thread's content on the next pass (its content-free closure record stays until its expiry); a submission with no thread, with its result, 24 h after its admission. It keeps the usage aggregate, model receipts (sha256 input and output digests and the client `request_id`, until the organization purge) and results no record names (MCP, Workbench), and never removes a record whose run can still save (running, or abandoned until 1 hour past its deadline). A missing grant fails startup at the probe, whether or not anything is due. Setup and the enable order: the retention design. Log: one `context fabric retention sweep` line per pass with counts only: `outcome=removed` or `outcome=empty` at Info, and `outcome=failed` at Warn with the counts of the units the pass had already committed before it failed (the error is the separate `ask dev retention tick failed` Warn line). Design: `docs/design/ask-dev-conversation-contract.md` §12.

### Vector and semantic retrieval

Vector retrieval is **opt-in and off by default**. It is enabled by setting a
base URL; with none set, ACR never constructs an embedder, never creates a
vector index, never writes an embedding, and the lexical retrieval path is
byte-for-byte what it was before.

| Variable | Default | Meaning |
| --- | --- | --- |
| `ACR_CONTEXT_FABRIC_EMBED_BASE_URL` | *(unset — disabled)* | OpenAI-compatible API root, e.g. `http://localhost:1234/v1/`. **Setting this is what enables vector retrieval.** There is no default: no vendor endpoint is ever implied. |
| `ACR_CONTEXT_FABRIC_EMBED_PROVIDER` | *(required when enabled)* | A stable name for the endpoint, recorded verbatim in the embedder identity so a rebuild can tell vectors apart. Never checked for a specific vendor. |
| `ACR_CONTEXT_FABRIC_EMBED_MODEL` | *(required when enabled)* | Bare embedding model id. |
| `ACR_CONTEXT_FABRIC_EMBED_DIMENSION` | *(required when enabled)* | Vector width. Must match what the server returns **and** what the graph's vector index was built with — see the rebuild note below. |
| `ACR_CONTEXT_FABRIC_EMBED_API_KEY` / `_FILE` | *(empty)* | Bearer credential. A loopback embedder (LM Studio/Ollama/TEI) genuinely needs none; the shape accommodates one so a hosted embedder is a configuration change only. **Blank-embed-credential guard: a blank value here now fails startup loudly** when `ACR_CONTEXT_FABRIC_EMBED_BASE_URL` is set, unless `ACR_CONTEXT_FABRIC_EMBED_ALLOW_NO_CREDENTIAL` (below) is also set — see the incident note above. |
| `ACR_CONTEXT_FABRIC_EMBED_ALLOW_NO_CREDENTIAL` | `false` | Blank-embed-credential guard: explicit opt-in declaring this endpoint genuinely needs no credential (the loopback LM Studio/Ollama/TEI shape). Without it, a configured base URL with a blank `ACR_CONTEXT_FABRIC_EMBED_API_KEY` fails startup instead of silently constructing a broken embedder — **never inferred from the base URL's shape**, matching `ACR_CONTEXT_FABRIC_EMBED_ALLOW_INSECURE_BASE_URL`'s posture. |
| `ACR_CONTEXT_FABRIC_EMBED_SIMILARITY_FLOOR` | `0.55` | Absolute cosine similarity below which a neighbour is **dropped, not scored**. See the hazard note below. |
| `ACR_CONTEXT_FABRIC_EMBED_TIMEOUT` | `250ms` | Bounds one READ-path embeddings call (a single query text). |
| `ACR_CONTEXT_FABRIC_EMBED_BATCH_TIMEOUT` | `5s` | Embed-retry change: bounds one WRITE/PROJECTION-path embeddings call (up to `ACR_CONTEXT_FABRIC_EMBED_MAX_BATCH` texts), independently of the read-side timeout above. Before this existed, the projection path reused the 250ms read-side default for a 64-text request — timing out on every call against anything but a very fast warm local model, and clearing every batch's vectors as a result (indistinguishable from a genuine embedder outage). |
| `ACR_CONTEXT_FABRIC_EMBED_MAX_BATCH` | `64` | Texts per request at projection time. |
| `ACR_CONTEXT_FABRIC_EMBED_MAX_TEXT_RUNES` | `2000` | Runes of one node's search text that are embedded. **Semantic, immutable-per-corpus**: the value is a component of the composition tag, so changing it fails every stored vector closed and requires the paired rebuild. Validation floor is 2,000 — the largest complete per-kind template — so the lexical and vector arms always index byte-identical text for templated kinds; a lower value fails startup loudly. |
| `ACR_CONTEXT_FABRIC_EMBED_MAX_TRANSPORT_RETRIES` | `0` | The SDK's own in-client retry loop. |
| `ACR_CONTEXT_FABRIC_EMBED_PROVIDER_LOCALITY` | *(unset — `remote`)* | Where embedded text ends up: `local` (same trust zone) or `remote` (the provider is a NEW reader of the text, outside the graph's authorization scope). **An explicit declaration, never inferred from URL shape** — a loopback URL can front a tunnel, a non-loopback URL can be a same-host container. Unset means `remote`, so free-text bodies stay off until an operator affirmatively declares the endpoint local. Any other value fails startup. **Semantic when it changes the effective body gate** — pair the change with a rebuild. |
| `ACR_CONTEXT_FABRIC_EMBED_INCLUDE_BODIES` | *(unset — follows locality)* | Whether free-text body heads (PR body, incident description) join the composed search text — BOTH retrieval arms, which always index identical text. Set explicitly to override the locality default; `true` with a remote locality is the recorded tenant opt-in for transmitting body text to a remote provider (pair it with the provider's data-usage/retention statement in your deployment docs). **Semantic, immutable-per-corpus**: a flip moves the composition tag and requires the paired rebuild. |
| `ACR_CONTEXT_FABRIC_EMBED_PREFIX_FAMILY` | *(unset — `none`)* | Task-prefix pair some embedding models are trained to require: closed vocabulary, `none` or `nomic`. `nomic` prepends `search_document: ` / `search_query: ` to the text **transmitted** to the model on the write and read paths respectively — the stored search text both retrieval arms share is never prefixed. **Explicit configuration, never inferred from the model id**; an unrecognized value fails startup. **Semantic, immutable-per-corpus**: the family is the `p…` component of the composition tag, so changing it fails stored vectors closed and requires the paired rebuild. |
| `ACR_CONTEXT_FABRIC_EMBED_EXPECT_RESPONSE_MODEL` | *(unset)* | The model id the **server reports**, when it legitimately differs from the id sent. This *retargets* the serving-model check; it cannot disable it. Leave unset unless a provider is known to rename its own id. |
| `ACR_CONTEXT_FABRIC_EMBED_ALLOW_INSECURE_BASE_URL` | `false` | Permits a plaintext `http://` base URL. Required for a loopback embedder. **Never set this for a base URL that leaves the trust boundary** — the credential travels as a bearer token. |

Both `acr-api` and `acr-projector` read these. **Configure them identically for
both.** A projector writing vectors the reader never queries is wasted work; a
reader querying an index the projector never fills is silently degraded
retrieval.

**Similarity floor — the honest-no-match guard.** A nearest-neighbour query
always returns *k* rows when *k* rows exist; it has no notion of "nothing is
close enough". Without an absolute floor, a question about a subject that does
not exist comes back with *k* confident-looking neighbours. Lowering this value
toward 0 progressively disables that guard and is the single most dangerous
change available in this table. The default suits a general-purpose sentence
embedder; retune it against the ambiguity corpus when changing embedder, not by
feel.

**Changing the embedder or its dimension requires a rebuild.** Vectors are
projection artifacts stamped with the embedder identity and dimension that
produced them. If the configured dimension stops matching the organization's
existing vector index, ACR **disables vector retrieval for that organization**
and answers lexically — it does not fail the request, and it does not silently
drop and recreate the index. Recovery is the existing
`acr-projector rebuild --org <org>`, which resets every source checkpoint and
bumps the rebuild epoch (which also invalidates answer reuse). Until that runs,
the organization is simply back to the pre-vector-retrieval-work lexical behaviour.

**Load exactly one embedding model on the embedder — this is a hard operational
requirement, not a recommendation.** An OpenAI-compatible server is not obliged
to honour the request's `model` field, and at least one in active use does not:
LM Studio with more than one embedding model loaded silently ignores `model` and
serves whichever it prefers, with no error. This was reproduced repeatedly,
returning 768-dimension nomic vectors for requests explicitly naming a
1024-dimension qwen3-embedding model.

ACR defends against this by verifying the `model` the response reports against
the configured model on **every** embeddings call, and failing closed on any
mismatch — including a response that does not say which model served it, which
is treated as a mismatch rather than as a pass. A failure here degrades to
lexical-only retrieval (read side) and persists no vector (write side).

Do not rely on that check as a substitute for the operational requirement. It
protects against ingesting wrong vectors; it does not make a
multiple-model-loaded embedder usable. If the check is firing, the symptom is
that vector retrieval silently stops contributing — verify with the embedder's
own `GET /v1/models` and unload the extra models.

The dimension check does **not** cover this on its own: it only catches a
substitution when the widths differ. Two same-width models (embeddinggemma at
768 and nomic at 768) would otherwise produce silent mixed-vector corruption — a
graph holding vectors from two models whose similarities are meaningless against
each other, every node stamped with the identity of the model that was *asked
for*. Nothing downstream can detect that, and no rebuild fixes it without first
fixing the server.

**Degradation is visible in the answer, not only in logs.** When vector
retrieval drops out for a request — an embed timeout, an unreachable embedder,
a wrong serving model, or a fence mismatch — that investigation's result reports
`coverage.partial` and carries a fixed limitation stating that one retrieval
mechanism was unavailable. The signal is request-scoped: it describes that
answer, not the organization's recent health.

The limitation names no mechanism, provider, model, or error text. It is
answer-facing prose, and every cause has the same consequence for a reader —
retrieval saw less than it should have. The operator-facing detail is in
telemetry (`RecordVectorRetrievalDegraded`), which is where you diagnose *which*
of the causes above fired.

**One cause is NOT a fault: a historical question.** A question
with an as-of or range time axis deliberately skips the vector mechanism,
because a k-NN index cannot honour a validity window — `db.idx.vector.queryNodes`
returns the top-k by distance and any temporal predicate is a post-filter over
that k, which would under-report and would break the truncation guarantee. The
answer carries the same limitation, because the reader's situation is the same:
fewer candidates were considered.

Telemetry separates the two, and this distinction is the one to reach for first
when the limitation appears:

| signal | level | meaning | action |
| --- | --- | --- | --- |
| `RecordVectorRetrievalDegraded` | Warn | the mechanism BROKE — embed failure or timeout, wrong serving model, fence mismatch | diagnose the embedder |
| `RecordVectorRetrievalSuppressed` | Info | the mechanism was WITHHELD from a historical question, by design | none; expected with historical traffic |

They are separate signals rather than one signal with a reason, because folding
them together would make a healthy system serving historical questions
indistinguishable from an embedder outage. A rising `Suppressed` count tracks
historical query volume; a rising `Degraded` count is the one that warrants
attention.

**What it does *not* report, deliberately: nodes that simply have no vector.**
A projection batch whose embedding step failed clears the affected nodes'
vectors, so those nodes are absent from vector search until a later batch or a
rebuild re-embeds them. A subsequent query runs the vector mechanism
successfully over the remaining corpus and reports **no** degradation — which is
correct, and worth stating because it looks like a gap.

The distinction the marker draws is *mechanism availability*, not *corpus
completeness*:

- A vector-less node is a **data gap**. It is still fully reachable
  lexically — both retrieval paths index the same `search_text` — so the subject
  has not disappeared, it is merely findable one way instead of two. This is the
  same class as a subject the projection has not caught up to yet, which the
  answer has never claimed to report.
- A degraded mechanism means the query **could not run one of its retrieval
  strategies at all**, so every subject in the organization was searched one way
  short.

Reporting data gaps through this marker would make it fire on essentially every
answer during any backlog, which would train readers to ignore it — and a
partial-coverage signal that is always on carries no information.

### Observing vector retrieval

Everything listed here is wired and emitted. Nothing else about vector
retrieval is currently observable — if a signal is not in this table, it does
not exist.

All signals go through `log/slog` (`falkorgraph.SlogTelemetry`, supplied by both
`acr-api` and `acr-projector`). They carry organization IDs, counts, and
durations only — never text, vectors, model output, or provider response bodies.

| Signal | Level | Emitted when | What it tells you |
| --- | --- | --- | --- |
| `context_fabric: vector retrieval unavailable for a request` | WARN | A query could not run the vector mechanism (embed failure/timeout, wrong serving model, fence mismatch) | The read path degraded to lexical for that request. Sustained = the embedder or the fence needs attention. |
| `context_fabric: projection batch cleared stale vectors` | WARN | A projection batch cleared vectors it had invalidated (`embedded`, `cleared` counts) | **This is the mass-clear signal.** A sustained nonzero `cleared` count means a growing fraction of the corpus is vectorless. |
| `context_fabric: projection batch embedded nodes` | DEBUG | Every healthy batch (`embedded`, `cleared` counts) | Steady-state progress; raise to DEBUG to measure re-embedding throughput. |
| `context_fabric: projection tick failed; checkpoint held for replay` | ERROR | A projection tick failed, including one that failed to keep vector state reconcilable | The checkpoint is deliberately held. Sustained = an organization is stalled. Carries a bounded `failure_class`, never the underlying error text — see below. Counted by `acr_projection_pair_failures_total{failure_class}` (see `docs/observability.md`). |
| `context_fabric: projection graph count check finished` | INFO | One graph-vs-source count check of one organization ran (default every 10 minutes per organization) | Carries `org_id_hash`, `instance` (random per projector process; replicas count independently) and `pass` (the organization's check sequence within that instance), `outcome` (`completed`, `cancelled` by timeout or shutdown, `failed` when a count read failed or a measurement could not be made, or `unknown` when a source's owned node counts cannot be compared yet), `sources_checked`, `sources_unknown` (sources not compared because no walk from zero has marked their owned nodes yet, the owned-node counting change: a graph built before the marker reads `unknown` until a resumed batch of the source marks it, see `owned marker backfilled`, or a rebuild), `kinds_compared`, `gap_count` (confirmed `graph_below_source` gaps), `days_compared` (kind and UTC day buckets of the rows' sync stamp whose source and graph counts were both read) and `day_gap_count` (confirmed `graph_below_source_on_day` gaps), `relations_compared` (edge populations whose source and graph edge counts were both read), `edge_gap_count` (confirmed `graph_edges_below_source` gaps), `relations_deferred` (relation types the sources produce and do not measure yet), `error_count` (failed count reads and unmeasured sources or backends) and `duration_ms`. No line for an interval period means the check did not run. The check only reads: it runs after the organization's locks are released and outside the tick, so the organization's writes and the next poll go on while it reads; shutdown waits for it. |
| `context_fabric: graph count check skipped` | INFO | A check of the organization was owed while the previous one still ran (`reason=check_in_flight`); one check per organization runs at a time | Carries `check=graph_count`, `reason` and `org_id_hash`. The check is owed again at the next tick that drains every source. Sustained = a check runs longer than the poll interval: read its `duration_ms`. |
| `context_fabric: graph_edges_below_source` | WARN | The graph holds fewer edges of one relation type (and arm) than its source asserts, beyond the tolerance (the larger of 3 and 2% of the source), at two checks in a row | Carries `source`, `relation_type`, `arm` (`transition` or `work_item_column` for `BELONGS_TO_PROJECT`, empty otherwise), `org_id_hash`, `source_count` (distinct edges the producer asserts), `graph_count` and `tolerance`. A graph with none of a relation the source holds is a gap with tolerance 0. A gap confirms only across two checks in a row that both measured it. |
| `context_fabric: graph_below_source_on_day` | WARN | One UTC day of a kind's rows, by their sync stamp (`last_synced`, the column the projection walk pages on), holds fewer owned nodes in the graph than source rows, beyond the tolerance (the larger of 3 and 2% of that day's source rows), at two checks in a row | Carries `source`, `kind`, `day` (`YYYY-MM-DD`, UTC), `org_id_hash`, `source_count`, `graph_count` and `tolerance`. The walk loses contiguous ranges of the sync stamp, so a lost range is a short day even when the kind's total is inside its tolerance. A day the graph holds none of is a gap with tolerance 0. Kinds stamped: repository, work item, pull request, deployment, pull request review, CI run. |
| `context_fabric: graph_count_owned_marker_absent` | INFO, then WARN from the 3rd check in a row, and WARN on a refused read | A source's owned node counts cannot be compared because no walk from zero has marked its owned nodes (`reason=owned_marker_absent`). One line per enabled source per check; a source its configuration switched off says nothing | Carries `source`, `org_id_hash`, `unknown_passes` (checks in a row), `probe` (`ran`; `skipped_interval` when the reads ran less than `ACR_CONTEXT_FABRIC_PROJECTION_UNKNOWN_PROBE_INTERVAL` ago, default 1h; `disabled` for a negative interval; `no_total_counts`; `failed`), `basis` (`total_kind_count`, the graph's node count of the kind with no owned filter, or `none`), `coverage` (`lower_bound`: stubs can hide a gap, never invent one, so a line with no gap is NOT a clean check; `none` when nothing was read), `lower_bound_kinds`, `lower_bound_gap_kinds` and `probe_failed_reads`. A refused read adds `failure_class`, and for a ClickHouse refusal `clickhouse_code` and `limit_class` (`memory` = code 241, `execution_time`, `rows_to_read`, `bytes_to_read`, `result_rows`, `other`; `execution_time` also for a probe that ran out of its own deadline). The probes run after every other measurement of the check, under their own 10 s deadline, so a slow one never cancels the check; a refused read is not retried inside the interval. The check outcome stays `unknown`. The next batch the source applies marks the graph (`owned marker backfilled`); a source with no new rows marks it at its next batch. A rebuild also writes the marker. |
| `context_fabric: owned marker backfilled` | INFO | A resumed batch found the source's watermark without `owned_marked_walk`: it marked every Subject node of the organization that carries `aliases` (only the owned writer writes it) and not `projection_owned`, then the batch marks the watermark | Carries `source` and `nodes_marked`. Once per graph and source; statements of at most 10,000 nodes each, under the batch's own deadline. From the next count check on the source's kinds are compared (`sources_unknown` drops). |
| `context_fabric: owned marker backfill skipped` | WARN | The marker read or a backfill statement failed (`reason` = `marker_read_failed` or `backfill_failed`) | Carries `source`, `failure_class` (`graph_query` or `unexpected_result`) and, for `backfill_failed`, `nodes_marked` so far. The batch still applies; the watermark stays unmarked and the next batch tries again. |
| `context_fabric: graph_below_source_lower_bound` | WARN | For a source with no owned marker: the source holds more rows of a kind than the graph holds nodes of that kind (stubs included), beyond the tolerance, at two probes in a row | Carries `source`, `kind`, `org_id_hash`, `source_count`, `graph_total_count`, `tolerance`, `basis=total_kind_count`, `coverage=lower_bound`. Cost per probe: the source's kind count statements (totals only; the per-day statements do not run on this path; 7 for the ClickHouse source, 2 for teams/projects) and one graph count scalar per distinct kind. Statements carry `log_comment=projector_count_check_source_count`; ClickHouse caps per statement: `max_memory_usage` 192 MiB, `max_threads` 4, `max_bytes_to_read` 256 MiB (`ACR_CLICKHOUSE_MAX_BYTES_TO_READ`). |
| `context_fabric: graph_count_unmeasured` | WARN | A count the check owes was not made: the backend reads no day counts while a source does (`scope=day`, `reason=backend_no_day_counts`), the backend reads no edge counts (`scope=edge`, `reason=backend_no_edge_counts`) or no node counts while a source reads them (`scope=node`, `reason=backend_no_node_counts`), a source with node counts reads no edge counts (`reason=source_no_edge_counts`), or a source did not return an edge count it declares (`reason=source_missing_edge_count`, with `relation_type` and `arm`) | Carries `scope`, `reason`, `org_id_hash` and, for a source, `source`. The check outcome is `failed`. A failed edge read is the existing `projection count check failed` line with `stage` `edge_source_count` or `edge_graph_count`. |
| `context_fabric: observation traversal degraded` | WARN | Observation-to-entity traversal failed for some candidates | Unrelated to vectors; listed because it shares the sink. |

**No log line in this subsystem carries an error's own text.** The bounded
`failure_class` is the only failure detail emitted, and that holds at every log
site — the observer, the coordinator's own lock, rebuild-marker and pair-failure
records, and the projector binary's lifecycle logs — not merely at the observer.
A sanitized log beside an unsanitized one provides no guarantee at all.

**Tick failures report a class, not an error string.** `failure_class` is one
of `canceled`, `checkpoint_conflict`, `organization_locked`,
`rebuild_required`, `dependency_unavailable`, `dependency_rate_limited`,
`query_budget_exceeded`, `invalid_result`, or `unclassified`.
`query_budget_exceeded` is a canonical-source query that
exceeded its own configured read budget (e.g. ClickHouse
`max_bytes_to_read`/`max_result_rows` -- `ACR_CLICKHOUSE_MAX_BYTES_TO_READ`).
Unlike `dependency_unavailable`, it is a PERMANENT condition for the current
query shape and data volume: identical retry against unchanged data fails
the identical way, so it is distinguished from a transient dependency
outage rather than folded into it. The underlying error's own text is never
logged, at any level: a source or checkpoint-store error is unbounded
dependency output, and a guarantee that held only at some log levels would make
leaking depend on deployment configuration. For dependency-specific detail,
read that dependency's own logs. `unclassified` is a real answer — it means a
failure arrived that this vocabulary does not yet name, which is itself the
signal that the vocabulary needs extending.

**ClickHouse read budget (acr-api).** `ACR_CLICKHOUSE_MAX_BYTES_TO_READ`
defaults to 256 MiB per statement. The bytes a statement reads come from the
table state (every version row of the organization's `work_unit_investments`,
plus `work_unit_membership` when a membership run is recorded), never from the
server's cache state, and grow with the organization's work units. The
repository and team investment mix reads the membership scope once per
(organization, run id) and remembers it for at most five minutes; the investment
table is read once per request. That cold load runs in the investment provider's
prerequisite step, before the capability's own clock starts, under its own
30-second timeout, and every statement of the request reuses the scope it
resolved. The first cold load per organization logs
`investment membership scope cold load` at Info (`duration_ms`, `units`, and
`outcome` = `empty` or `overflow` when the set could not be remembered: a run
over 100000 units or an empty set is never remembered). When the run marker
cannot be read or the load fails or times out, the read falls back to the scope
subqueries (costlier, still answers) and logs
`devhealthfacts.membership_scope_fallback` at Warn with `reason`
(`run_marker_read_failed`, `load_failed` or `load_timeout`). Every reader statement logs
`devhealthfacts.read_stats` at Info (`reader`, `read_rows`, `read_bytes`,
`elapsed_ms`, `outcome` = `ok`, `budget_exceeded` or `error`); alert on
`read_bytes` approaching the limit rather than on the refusal. A statement over
the limit is refused with `devhealthfacts: <action> exceeded the read budget
(limit N bytes; the server had read R rows and B bytes); narrow the window or
the subject` (the measured part appears when the server reported progress
before refusing; a row-limit refusal names a row limit, not the byte cap) and
logs `devhealthfacts.read_budget_exceeded` at Warn with `reason`, `reader` and
`clickhouse_code`; the numbers are on the matching `read_stats` line.

**Known limitation — no backlog ratio.** These signals report *events*, not a
*proportion*. Summing `cleared` against `embedded` over time approximates how
much of a corpus is vectorless, but nothing computes "N% of this organization's
nodes currently have no vector" or raises an alert when that fraction makes
vector retrieval effectively useless. Concretely: after a mass clear followed by
embedder recovery, queries succeed over the *remaining* vectorized nodes and
correctly report no mechanism degradation, while the missing fraction is visible
only by reading the accumulated `cleared` counts. That detector is deliberately
out of scope for the vector-retrieval work and is filed as follow-up work; until it exists,
watch the `cleared` counts and the projection tick failures.

**Degradation is expected and safe.** An embedder that is unreachable, cold, or
slow degrades the request to lexical-only rather than failing it; a cold local
model was measured at 9.3 s against 10–17 ms warm, which is exactly why the
per-call timeout is small and the failure is open. The same applies on the
write side: a projection batch whose embedding call fails still commits its
canonical projection and advances its checkpoint. A node without a vector is
invisible to vector search and fully reachable lexically — degraded retrieval,
never lost data — and the next rebuild re-embeds it.

Answer reuse is **opt-in**: an operator turns it on by setting a window.
This is deliberate, not merely conservative-by-default -- reuse changes
what a request can be served from (a prior turn's stored answer, not a
fresh graph/fact read), and that is a deployment decision, not something
composing the investigator should silently switch on. Once opted in, the
six-condition policy (TRD §19.7.3) fails closed on its own -- an
unauthorized subject, a changed watermark, a stale generation time, or a
version mismatch all fall through to an ordinary fresh investigation,
never a wrong answer.

**D15 hazard, restated (TRD §19.2/§19.7.3):** the projection cursor is
event-time based, so a backfilled or corrected source row does not
advance `backend_watermark` and is not re-observed until a full rebuild.
Watermark equality alone cannot prove a stored answer is still accurate.
This env var is the first of the two independent bounds that cover that
gap -- set it conservatively for your deployment's plausible backfill lag.
The second bound is rebuild invalidation: `acr-projector`'s
`ReuseInvalidator` hook (`projectionrun.Coordinator`, wired in
`cmd/acr-projector/runtime.go`) marks every stored result for an
organization unreusable the moment that organization's rebuild completes,
independent of whether the rebuild happened to produce a different
watermark string.

Two behaviours matter operationally, and they are opposites on purpose:

- **No provider configured is a supported state, not an error.**
  `modelprovider.Configured` returns false, the model runtime stays nil,
  and `RuntimeQuestionInterpreter`/`RuntimeAnswerSynthesizer` degrade every
  request to a clean 503 `upstream_unavailable` (`ErrModelUnavailable`).
  The route stays registered, authorized and audited, and the graph and
  canonical-fact layers stay real and live. This is the fact-planning work
  behaviour, and it is regression-tested
  (`hosted.TestNewContextFabricModelRuntime_keepsTheCleanFiveOhThreeWithoutACredential`).
- **A provider configured but mis-specified fails startup.** A bad URL, an
  out-of-band timeout, a conflicting `KEY`/`KEY_FILE` pair, or an
  unreadable secret file aborts composition with an error naming the
  variable. An operator who asked for a provider must find out at startup,
  not one 503 at a time.

Ambient `OPENAI_API_KEY` / `OPENAI_BASE_URL` are deliberately **not**
consulted, and cannot leak in: the OpenAI SDK seeds itself from them, so
`modelprovider` always passes the credential and base URL explicitly to
override that. Opting this service into a paid provider is an ACR
configuration decision, never something inherited from the process
environment.

Provider failures are classified into the `ErrModelRateLimited` /
`ErrModelOutput` / `ErrModelUnavailable` taxonomy that alerting keys off,
and the classification is proved against the real plugin and the real SDK
transport replaying recorded provider responses
(`modelprovider.TestNew_classifiesRecordedProviderFailures`): 429 and quota
exhaustion map to `ErrModelRateLimited`; 401, 403 and 5xx map to
`ErrModelUnavailable`; output that violates the response schema, or is not
JSON at all, maps to `ErrModelOutput`. The classified error carries only a
class and a fixed message — no provider response body, prompt fragment, or
endpoint ever travels into logs, receipts, or telemetry built from it.

Separately, the shared llm client records a span per attempt on the global
OpenTelemetry tracer provider. `modelprovider.New` registers its own no-op
tracer provider and a no-op meter provider before building a runtime, so
those spans and metrics are discarded and never reach the service's OTLP
export (`modelprovider.TestModelCallTelemetryNeverExported`). Both
registrations are last-writer-wins against any later
`otel.Set{Tracer,Meter}Provider` call anywhere in the process; see
`suppressModelTelemetryExport`'s doc comment in
`internal/contextfabric/modelprovider/provider.go` for what a future change
adding real OpenTelemetry export to ACR must account for.

A failed model call's error carries a class and the HTTP status only: the
shared llm client keeps provider response text out of `Error()`. The
embeddings client, which still uses the OpenAI SDK, installs
`modelprovider.SanitizeProviderErrorBody` to replace any non-2xx response body
with a fixed, status-only shape
(`modelprovider.TestSanitizedProviderErrorStillClassifiesIdenticallyThroughRetryableAndTaxonomy`).

**`ACR_REQUEST_TIMEOUT` must be raised before enabling investigations.** It
defaults to **15s**, and it bounds the whole HTTP request. A real
investigation is two sequential model calls (interpret, then synthesise) and
was measured end-to-end through the endpoint at **45–95s** against
`gpt-5-nano`. Left at the default, every investigation returns 504 before
the model answers, regardless of how well the model is doing.

**The 180s figure this section previously gave was wrong** (the model-runtime (BYO-LLM) work F6):
it counted only `ACR_CONTEXT_FABRIC_MODEL_TIMEOUT` × `ACR_CONTEXT_FABRIC_MODEL_MAX_ATTEMPTS`
× 2 operations, and ignored three factors the actual retry topology has:

- **The fallback leg runs its own full retry loop, synchronously, after the
  primary's is exhausted.** `genkitruntime.Runtime.InterpretQuestion`/
  `SynthesizeAnswer` invoke `Config.Fallback` (built with the SAME
  `ACR_CONTEXT_FABRIC_MODEL_TIMEOUT`/`_MAX_ATTEMPTS` as the primary — see
  `modelprovider.runtimeConfig`) only after every primary attempt has
  failed, and wait for it in-line before returning. With a fallback
  configured (opt-in; not the default since the change that made gpt-5.6-luna the sole generative model — see below) this
  roughly DOUBLES the worst case per operation, not zero: primary
  attempts, then fallback attempts.
- **The transport retry runs inside `ACR_CONTEXT_FABRIC_MODEL_TIMEOUT`.**
  Model calls go through the shared dev-health-go `llm` Chat Completions
  client, which retries a transient failure once and sleeps (honouring a
  provider `Retry-After` up to 60s) on the attempt's own context, so the
  retry and its backoff end when the attempt's deadline does.
  `ACR_CONTEXT_FABRIC_MODEL_MAX_TRANSPORT_RETRIES` no longer applies to
  model calls (the OpenAI SDK retry loop it tuned, whose backoff could run
  past the deadline, is no longer on this path).
- **Genuinely transient failures repeat this at every one of
  `ACR_CONTEXT_FABRIC_MODEL_MAX_ATTEMPTS` genkitruntime-level attempts**,
  each of which gets its own fresh `ACR_CONTEXT_FABRIC_MODEL_TIMEOUT`
  budget.

The honest worst case, per leg (primary or fallback) per operation:

```text
per_attempt  = ACR_CONTEXT_FABRIC_MODEL_TIMEOUT
per_leg      = ACR_CONTEXT_FABRIC_MODEL_MAX_ATTEMPTS × per_attempt
per_operation = per_leg × (2 if a fallback is configured, else 1)
worst_case    = per_operation × 2   # interpret, then synthesize, sequentially
```

With the documented defaults (`45s` timeout, `2` attempts): `per_attempt` =
45s, `per_leg` = 2×45 = 90s. As of the change that made gpt-5.6-luna the sole generative model the default deployment has no
fallback configured, so `per_operation` = 90, `worst_case` = 90×2 = **~180s**.
If an operator opts a fallback back in, `per_operation` doubles to 180 and
`worst_case` doubles to **~360s**. Size `ACR_REQUEST_TIMEOUT` above whichever applies to the
deployment's actual configuration, plus headroom. The model call itself never
runs into the last 5 s of the request (`SynthesisCompositionReserveSeconds`):
that slice composes and stores the degraded answer when a transient call end
(timeout, cancel, rate limit, unavailable) uses up the runtime's attempts or the
reserve ends the call. The service refuses to start investigations when
`ACR_REQUEST_TIMEOUT` is not above it. The timeout is
global to the API, not per-route, so raising it also loosens the bound on
every other route; a per-route timeout is the cleaner fix and is not
implemented yet.

**A caller's wait budget narrows the request.** acr-mcp sends
`ACR_MCP_INVESTIGATION_WAIT` as the `X-ACR-Wait-Budget-Seconds` header on an
investigation. `acr-api` ends that request at the smaller of the budget and
`ACR_REQUEST_TIMEOUT`; it never extends it, and ignores (and logs) a value that
is not a whole number of seconds of at least 10. The model call ends five
seconds before the budget and the degraded answer is served with its
`result_id`, so a client with a shorter tool timeout than a real investigation
still receives an answer. Log line: `investigation wait budget`
(`budget_seconds`, `request_timeout_seconds`, `narrowed`). A stage before
synthesis that passes the budget still returns 504 `deadline_exceeded`. A
second synthesis attempt needs a third of `ACR_REQUEST_TIMEOUT` left, so under
a narrow budget it is refused and the first failure is what is served.

**Two different deadlines end an investigation as `504 upstream_unavailable`.**
`ACR_REQUEST_TIMEOUT` bounds the whole request; `ACR_CONTEXT_FABRIC_MODEL_TIMEOUT`
bounds one model attempt. Tell them apart by `error.details.deadline` and by the
`failure_classification` on the failure log line:

| Deadline that passed | `details.deadline` | `failure_classification` | Setting to change |
|---|---|---|---|
| One model attempt reached its own timeout while the request deadline had not passed | `model` | `model_deadline_exceeded` | `ACR_CONTEXT_FABRIC_MODEL_TIMEOUT` (1s-2m), or the provider's latency |
| The request deadline passed | `request` | `deadline_exceeded` | `ACR_REQUEST_TIMEOUT` |
| A deadline from any other stage, with the request still live | absent | `deadline_exceeded` | read `failure_stage` |

A `model` answer with request budget left over means the model attempt, not the
request, was the limit: raising `ACR_REQUEST_TIMEOUT` alone does not help.

A model attempt that times out during synthesis, with its retries used, is not a 504: the answer is served as `status=degraded` with coverage class `model_call_not_completed`.

In the Info `context fabric model decision` line, `attempt_outcomes` reads `timeout` for an attempt that ended on `ACR_CONTEXT_FABRIC_MODEL_TIMEOUT` with the request still live, and `cancelled` when the request's own context ended it. The terminal `outcome` stays `unavailable` in both cases.

**`ACR_WRITE_TIMEOUT` must be raised alongside it.** This is
`http.Server.WriteTimeout` — the wire-level deadline for writing the
response — a completely different budget from `ACR_REQUEST_TIMEOUT`
above, which only bounds the application-level handler. Raising
`ACR_REQUEST_TIMEOUT` without also raising `ACR_WRITE_TIMEOUT` to match
lets a real, legitimately-slow investigation finish its work and start
writing the response, only to have the connection forcibly closed
mid-write once the (still-default, 20s) write deadline fires — and the
handler, which measures its own processing rather than the wire, still
logs a successful `request completed ... status 200` while every actual
client saw a dropped connection. `Validate()` now rejects `ACR_WRITE_TIMEOUT`
set less than 5s above `ACR_REQUEST_TIMEOUT`, so this can no longer reach
production silently — but size it with real headroom (the ask-dev
Workbench's own launch script uses 500s/490s, a 10s margin) rather than
the bare minimum the validator accepts.

**Change that made gpt-5.6-luna the sole generative model update: the production default is now `gpt-5.6-luna` alone, no
fallback.** The five-arm generative trial measured `gpt-5.6-luna`
alone as equal-or-better than the `gpt-5-nano` + `gpt-5.6-luna` fallback chain
described below (1/30 strict vs. 0/30 strict) at roughly 2.4x fewer tokens
per corpus run (82K vs. 193K); `gpt-5-nano` was the weakest interpreter and
the dominant source of fact-parameter rejections. The model-runtime measurements
and the "fallback is required" conclusion immediately below predate that
trial and are kept for historical context, not as the current recommendation.

**Migrating off the pre-change-that-made-gpt-5.6-luna-the-sole-generative-model recommendation.** A deployment still
carrying the old recommendation sets only
`ACR_CONTEXT_FABRIC_MODEL_FALLBACK=gpt-5.6-luna` and leaves
`ACR_CONTEXT_FABRIC_MODEL` unset. Before the change that made gpt-5.6-luna the sole generative model that resolved to
`gpt-5-nano` primary / `gpt-5.6-luna` fallback; after the change that made gpt-5.6-luna the sole generative model,
`ACR_CONTEXT_FABRIC_MODEL` defaults to `gpt-5.6-luna` too, so the same
environment now names an identical primary and fallback. `Config.validate`
fails loud on that (by design — a silent dedupe would hide a
misconfiguration), so the deployment fails to start with a `must name a
different model` error until the operator **unsets
`ACR_CONTEXT_FABRIC_MODEL_FALLBACK`** (the new default primary needs no
fallback) or points it at a genuinely different model.

**Model choice matters, and `gpt-5-nano` alone is not enough.** Measured
live against `gpt-5-nano` (the model-runtime (BYO-LLM) work acceptance probes, both skipped
unless `ACR_TEST_MODEL_API_KEY` is set —
`go test ./internal/contextfabric/modelprovider -run Live` for the runtime
and `go test ./internal/api -run LiveEndpoint` for the endpoint):
interpretation passed ACR's validator on every run, but synthesis — the
strictest validator in the pipeline — did not. `gpt-5-nano` alone answered
**2 of 33** endpoint attempts; the richer the synthesis input (graph paths
plus several canonical facts), the worse it did, so the runtime-level rate of
roughly one in three overstates it for real traffic.

Every failure was a clean, correctly classified rejection, never a wrong
answer: value-level closure rejects what it cannot bind to a canonical fact.
So the failure mode is availability, not correctness — but at 2 in 33 the
endpoint is unusable. As of the failure-class change, a synthesis-side claim-binding
rejection like this one was `422 synthesis_rejected` (no `violated_bound`,
since claim-binding is a business rule, not a length/count bound) and a
provider/schema-level failure `502 upstream_invalid_output`. Today a failed
model synthesis call, and a work-item answer whose model draft breaks a
work-item tuple rule, are served as a degraded `200` answer instead: the facts,
paths and coverage that were read, no model-written content, a fixed warning,
and a `synthesis_model_failed` coverage detail naming the failure class and a
retry hint (`context fabric synthesis model call failed, degraded answer
served` is logged). `422 synthesis_rejected` remains for a rejected
client-supplied synthesis. Earlier measurements in this section predate both changes and
describe what was then a single opaque `502 upstream_invalid_output`.

When the rejected draft was refused by a named rule, the `synthesis_model_failed`
detail of a `synthesis_rejected` failure also carries `rejection_class` (`grounding`,
`format` or `citation`), and the `422 synthesis_rejected` details
carry the same field beside `rejection_reason`. The class is the coarse
bucket of the rule; the fine rule tokens stay in the log. A rejection no rule
named carries no class.

**The fallback is required, not optional.** Invalid output is deliberately
**not** retried (`genkitruntime` fails closed on a schema-shaped failure
rather than re-rolling the same input); the fallback model is the only
mitigation, and `genkitruntime` invokes it on invalid output as well as on
transport failure. With `ACR_CONTEXT_FABRIC_MODEL_FALLBACK=gpt-5.6-luna` the
same endpoint answered **16 of 17**, at 45–95s per request. Set it in every
deployment expected to answer. Each fallback is a second billable call and is
recorded as `fallback_used` on the receipt; tracking that rate per model is
the `ModelReceiptSink` evaluator's job, and a sustained high
rate is the signal to promote the fallback to primary.

The fallback raises the answer rate; it does not make it 1.0. One of those
17 attempts still failed, so a caller must treat `422 interpretation_rejected`,
`422 synthesis_rejected`, `502 upstream_invalid_output` and a degraded answer
(no model-written text, `synthesis_model_failed` in coverage) as expected,
retryable outcomes even with the fallback configured — do not build a
client that assumes an investigation always returns a complete answer on the
first call.

#### Measured model matrix

| Configuration | Usable answers | Typical latency | Dominant failure mode |
| --- | --- | --- | --- |
| `gpt-5-nano` alone | 2 / 33 | 52–95s | Synthesis value-level closure — a driver cites no claimed fact restating a canonical value |
| `gpt-5-nano` + `gpt-5.6-luna` fallback | 16 / 17 | 45–95s | One residual synthesis rejection |
| `gpt-5-mini` alone | 4 / 12 | 17–88s | **5 of 8 failures were the omitted 256-character `requested_judgment` cap, since fixed**; the other 3 were synthesis closure, a finding bounds violation, and one provider `INTERNAL` |

Read the `gpt-5-mini` row with care: it was measured on interpretation prompt
v3, which did not state the `requested_judgment` limit the validator enforces.
Mini writes a longer judgment than nano and was rejected for it on 5 of 12
attempts before reaching synthesis at all — a prompt omission, not a model
weakness. Interpretation v4 and synthesis v6 now state every bound in
`contracts/v1.ContextFabricModelFacingBounds` — the model-facing subset of
`ContextFabricInvestigationResult.Validate()`'s bounds (excluding
`direct_judgment`/`current_state`/`deterministic_answer`, which ACR
server-composes and truncates to fit rather than ever validating the
model's own text against). `genkitruntime.TestPromptsStateEveryModelFacingBound`
proves every one of that registry's entries is both stated in the prompt
and pinned to the validator's exact limit;
`genkitruntime.TestModelFacingBoundRegistryIsFullyCovered` proves the test
itself cannot silently omit a registry entry, which is what let the
top-level `strongest_pressures`/`drivers`/`remaining_work`/`readiness_gaps`/
`conflicts`/`limitations`/`evidence_ref_ids` collection caps go untested
(and `warnings` go entirely unstated in the prompt) even after v5. So
mini's true rate on current prompts is **unmeasured and expected to be
materially better than 4 of 12**. The nano and fallback rows were also
measured on v3.

The standing recommendation above (`gpt-5-nano` with the `gpt-5.6-luna`
fallback) is superseded as of the change that made gpt-5.6-luna the sole generative model: the generative-trial work five-arm trial found
`gpt-5.6-luna` alone, with no fallback, an equal-or-better and materially
cheaper production configuration — see the callout above. `gpt-5-mini`
remains an open question worth settling against `gpt-5.6-luna` alone rather
than against the retired nano/fallback pairing. Re-run
`go test ./internal/api -run LiveEndpoint` with `ACR_TEST_MODEL=gpt-5-mini`
on the current prompts to settle it.

### Helm

Render the private chart offline before a release promotion. The values schema
is `deploy/helm/acr/values.schema.json`; retain its existing-Secret and
immutable-image requirements rather than copying plaintext values into a
values file.

```bash
TEST_IMAGE_DIGEST=ghcr.io/full-chaos/dev-health-acr/acr-api@sha256:<64-hex-digest> \
  bash scripts/deploy/test-helm.sh \
  --values deploy/helm/acr/values-development.yaml \
  --image "$TEST_IMAGE_DIGEST"
```

For a Kind fixture that the caller has already created, exercise the actual
Helm lifecycle. The driver verifies fixture ownership and does not create or
destroy the Kind cluster:

```bash
bash scripts/docs/clean-room.sh --mode helm --cluster "$ACR_KIND_CLUSTER"
```

Helm's migration Job runs before install and upgrade. It uses a separate
migration credential and fails closed: do not deploy the API when it fails.
When `config.requireBackingStores=true`, set `config.deviceVerificationUrl` to
the absolute Dev Health Web approval page (for example,
`https://health.example.com/acr/device`). The chart rejects a backed release
that omits this runtime-required value.

Development and test renders select the offline local entitlement provider when
`config.entitlement.url` and `config.entitlementCaBundle` are both omitted. This is the default in
`values-development.yaml` and the local Kind Helm driver. Supplying the URL and
`authWorkloadClient` selects the remote provider instead. Staging and
production reject local or partial entitlement configuration before rendering;
their remote startup and request-time checks remain fail closed.

### Kustomize

The checked-in overlays are private caller-owned namespace templates, not
standalone defaults. Apply only through the lifecycle helper with a selected
immutable digest:

```bash
bash deploy/kubernetes/acr/scripts/apply.sh --overlay staging \
  --image ghcr.io/full-chaos/dev-health-acr/acr-api@sha256:<64-hex-digest>
bash deploy/kubernetes/acr/scripts/wait.sh --overlay staging
```

The Kustomize apply helper runs `acr-migrate` before it applies the API
Deployment. It references existing runtime, migration, entitlement, CA, and
registry-pull Secrets. It does not create a database, Gateway, or Gateway
controller, and the plain overlays render no MCP workload; the hosted
`acr-mcp` is the opt-in `components/acr-mcp` Component described in
`deploy/README.md`.

## Migrations, upgrades, and rollback

`acr-migrate` supports only `up` and `status`; it reads
`ACR_POSTGRES_MIGRATION_DSN` or `ACR_POSTGRES_MIGRATION_DSN_FILE`.
Migration history is ordered, contiguous, checksum-validated, and advisory-lock
protected. Make migrations additive while old and new API binaries coexist.

```bash
go run ./cmd/acr-migrate status
go run ./cmd/acr-migrate up
```

There is no supported schema rollback. If an application release must be
reverted, select a previously verified immutable API digest and use the
application-only rollback helper; it never changes migration history:

```bash
bash deploy/kubernetes/acr/scripts/rollback.sh --overlay staging \
  --image ghcr.io/full-chaos/dev-health-acr/acr-api@sha256:<64-hex-digest> \
  --apply
```

Promotion, publication, and release revocation are described in
[release policy](release-policy.md). Test the promoted digest, preserve its
provenance, and rehearse an application rollback before a production upgrade.

### Upgrading an existing projector Deployment to `strategy: Recreate`

The chart renders the projector with `strategy: {type: Recreate}`. A
Deployment created before that change carries the API-defaulted
`spec.strategy.rollingUpdate` block, and Helm 4 applies server-side. The
upgrade then fails with:

```text
Deployment.apps "<release>-projector" is invalid: spec.strategy.rollingUpdate: Forbidden: may not be specified when strategy `type` is 'Recreate'
```

Server-side apply cannot clear a defaulted field: rendering
`rollingUpdate: null` was tried on Kubernetes v1.36 with the `helm` field
manager and is rejected the same way, and a server-side dry-run reports the
same error, so it does not give early warning either. Remove the block once,
before the first upgrade that carries `Recreate`:

```sh
kubectl -n <namespace> patch deployment <release>-projector --type json \
  -p '[{"op":"remove","path":"/spec/strategy/rollingUpdate"}]'
```

Check first with
`kubectl -n <namespace> get deployment <release>-projector -o jsonpath='{.spec.strategy}'`.
Patch only when the result carries a `rollingUpdate` key. On a fresh install
or a Deployment that is already `Recreate` the result is `{"type":"Recreate"}`
and the patch fails with `remove operation does not apply: doc is missing
path`; skip it there. After the patch the result must be
`{"type":"Recreate"}`.

### Projector rebuild on Kubernetes: one-off Job (method of record)

`kubectl exec deploy/dev-health-acr -- acr-projector rebuild` does NOT work
on the hosted chart: the acr-api pod has no projector configmap (config load
fails) and the image is distroless (no shell). Run the rebuild as a one-off
Job built from the projector Deployment's pod template: same image, same
`envFrom` (projector configmap) and secrets by reference, same labels and
ServiceAccount, `restartPolicy: Never`, `backoffLimit: 0`. Method of record
since the 2026-09-29 production v13 rebuild.

Steps (namespace `dev-health`):

1. Scale the projector to 0 (a rebuild needs the per-organization
   single-flight lock; a running projector gives "locked by another
   projector"): `kubectl -n dev-health scale deploy/dev-health-acr-projector --replicas=0`
2. Apply the Job (shape below).
3. Read its log: `kubectl -n dev-health logs job/acr-projector-rebuild-v13`.
   Success is exit 0 and `projection organization rebuilt` (no purged count
   is logged). Job `Complete 1/1` took 4 s in production.
4. Delete the Job: `kubectl -n dev-health delete job/acr-projector-rebuild-v13`.
5. Scale the projector to 1, then read back the projector log until
   `orgs_rebuild_required=0`, `orgs_ok` equals `orgs_configured`, and
   `tick_complete` is true. While the rebuild is still walking the history,
   `orgs_catching_up` is 1, `tick_complete` is false and
   `catch_up_lag_seconds_max` falls from tick to tick. (`orgs_window_pass_open`
   above zero is normal after a rebuild; `orgs_window_behind` above zero is
   not.)

Job shape (secrets by reference only; take the image digest and env from the
live projector Deployment, do not copy values into a ticket or a doc):

```yaml
apiVersion: batch/v1
kind: Job
metadata:
  name: acr-projector-rebuild-v13     # name by source version
  namespace: dev-health
  labels: { app.kubernetes.io/name: acr, app.kubernetes.io/instance: dev-health-acr, app.kubernetes.io/component: projector }
spec:
  backoffLimit: 0
  ttlSecondsAfterFinished: 86400
  template:
    metadata:
      labels: { app.kubernetes.io/name: acr, app.kubernetes.io/instance: dev-health-acr, app.kubernetes.io/component: projector }
    spec:
      restartPolicy: Never
      serviceAccountName: dev-health-acr
      automountServiceAccountToken: false
      imagePullSecrets: [{ name: ghcr-pull }]
      securityContext: { runAsNonRoot: true, runAsUser: 65532, runAsGroup: 65532, fsGroup: 65532, seccompProfile: { type: RuntimeDefault } }
      volumes: [{ name: tmp, emptyDir: {} }]
      containers:
        - name: acr-projector
          image: <same digest as the projector Deployment>
          command: ["/usr/local/bin/acr-projector"]
          args: ["rebuild", "--org", "<organization-id>"]
          envFrom: [{ configMapRef: { name: dev-health-acr-projector-config } }]
          # env: copy the projector Deployment's env block. Secrets stay
          # secretKeyRef (ACR_POSTGRES_DSN, ACR_CLICKHOUSE_DSN from
          # acr-runtime; ACR_CONTEXT_FABRIC_EMBED_API_KEY from
          # acr-model-provider), never literal values.
          volumeMounts: [{ name: tmp, mountPath: /tmp }]
          securityContext: { allowPrivilegeEscalation: false, privileged: false, readOnlyRootFilesystem: true, capabilities: { drop: [ALL] } }
          resources: { requests: { cpu: 100m, memory: 256Mi }, limits: { cpu: "1", memory: 1Gi } }
```

Duration: the Job itself is seconds (it purges and resets checkpoints). The
replay after scale-up is the long part: production converged in about 75 min
(rebuild 12:37Z, converged about 13:52Z); the venue rebuild with teams took
17 min 35 s. With `ACR_CONTEXT_FABRIC_GRAPH_LIFECYCLE_ENABLED=false` the
rebuild is the legacy in-place purge: graph reads are empty until replay
ends. Warn users first.

Older builds (before the per-source drain budget, acr #705, per-source drain budget since
`97162d12`): one drain budget per tick was shared by all sources, so a large
ClickHouse backlog starved `dev_health_teams_projects` to one page per tick
after a rebuild. Workaround on those builds only: set
`ACR_CONTEXT_FABRIC_PROJECTION_DRAIN_BATCH_BUDGET` to a NEGATIVE value (`-1`;
`0` means the default 500) on the projector, then REMOVE the override once
the stream is drained and verify the projector env has no such variable.

### Purging a deleted organization

`acr-projector purge --org <uuid>` removes everything ACR holds for an organization that has left Dev Health: every FalkorDB graph of the organization at any epoch (found by scanning the existing graph keys, so an orphan epoch above the recorded one is dropped too) and the org-keyed Postgres rows (the Context Fabric tables, credentials, workload bindings, device authorizations, packet snapshots and episodes). Run it as a one-off Job with the same environment as `rebuild`, plus `ACR_DEV_HEALTH_ENTITLEMENT_URL` and the `ACR_AUTH_WORKLOAD_*` client, and `ACR_POSTGRES_PURGE_DSN` (or `ACR_POSTGRES_PURGE_DSN_FILE`): the purge connects as its own database role (`acr_purge` by convention), never as the runtime role, and refuses to run without that DSN. The role's privileges are exactly the purge's statements (declared in `internal/dbacl/purge_grants.go`, checked against the SQL the purge runs). For each credential it deletes that was live (not revoked, not past its expiry) the purge also writes one `revoked` row (actor `system`, no reference, with the credential's revision 1 first when the stream has none) to `acr.credential_lifecycle_outbox` in the same transaction, so the role also holds SELECT and INSERT on that table and never updates or deletes it. A purge that fails on a credential with an empty scope list (no event can describe it) stops that organization's purge: revoke that credential (revoked_at set, so it is terminal and gets no event), then rerun the purge. The lifecycle tick skips such a credential too: it logs one warning per tick with the count (`skipped`), names no credential, and the retention delete keeps the row until it is revoked. To find them, run read-only: `SELECT credential_id, org_id FROM acr.client_credentials WHERE revoked_at IS NULL AND (expires_at IS NULL OR expires_at > now()) AND scopes = '[]'::jsonb;`. On Kubernetes, put the DSN in a Secret, name it in `credentials.purge.existingSecret`, and the grant Job gives the role its privileges; on compose, set `ACR_PURGE_DB_USER` and `ACR_PURGE_DB_PASSWORD` in the environment `docker compose` reads (the `acr-db-init` and `acr-db-acl` services pass them on; the role must differ from the runtime, migration and admin roles, and `acr-db-init` refuses it otherwise), and give the one-off `acr-projector purge` run `ACR_POSTGRES_PURGE_DSN`. The purge role must not be the runtime role or the migration role: on Kubernetes, `acr-migrate grant-runtime-acl` refuses a purge DSN that runs as either (login user or `role` parameter). `grant-runtime-acl` also grants USAGE on schema `acr` to the runtime and purge roles (a repeat is a no-op). It never revokes and never refuses a role for extra privileges; to see them, run `acr-migrate check-purge-privileges` (same environment, with the purge DSN): it only reads, prints one `extra <PRIVILEGE> on acr.<table> for <role>` line per privilege held beyond `PurgeGrants` (and `missing` lines for any not held), then a count line, and exits 0.

1. `purge --org <uuid> --dry-run` prints row counts (cascaded OAuth rows included), the number of graphs it would drop, and the `org_key`. It changes nothing.
2. `purge --org <uuid> --confirm-hash <org_key>` runs the purge in one Postgres transaction after the graphs are dropped.

The verb fails closed. It refuses when the organization is in the projector set (the static list or discovery), when discovery cannot be read, when another projector holds its lock, when the confirm hash is missing or wrong, or unless Dev Health positively says the organization is gone. Only an HTTP 404 whose body carries the code `acr_organization_unknown` counts as that answer. HTTP 200 (any body), any 5xx, a timeout, a transport error, a 401/403, and a 404 without the code (a Dev Health that does not send the code yet, a proxy, a wrong URL) all refuse. `purge` accepts any spelling of a UUID (braced, upper case) and sends the canonical lowercase form to Dev Health; an id that is not a UUID at all is refused before any request, and the client itself refuses any id that is not canonical lowercase. The old `--attest-deleted` flag no longer exists.

If a run fails after it started removing data, the report says `"status": "incomplete"`, the verb exits non-zero, and an `org_purge_incomplete` audit event is written. The graphs may already be gone and the database rows are untouched (one transaction). Run `--dry-run` to see the residue, then run the purge again; the retry finishes it.

Run it with the projector `serve` process for that organization stopped, or run `--dry-run` once more after one poll interval and expect zero rows and zero graphs. The verb takes the per-organization lock and writes a durable purge marker for the organization in the same transaction as its deletes. Every projector tick and rebuild checks that marker under the same lock and skips a purged organization (a WARN with the hashed organization id and a per-tick count names it), so a tick that selected the organization before the purge cannot recreate rows or a graph afterwards. A successful discovery that lists the organization again clears the marker, and projection resumes in that tick. A static allowlist entry never clears it. The runtime database role holds SELECT and DELETE on the marker table only. The purge runs as its own role and the runtime role is not widened for it.

Kept on purpose: `audit_events` (no retention rule exists in this repository), and episodes with `retention_class = legal_hold`. A purge that deletes any row adds one `org_purged` audit event holding counts only. A second run is a no-op.

Write fence: from the moment the purge commits until the organization returns to discovery, the database refuses every write of a row keyed by it. A trigger on each purged table (migration 0052) takes the organization's write-fence advisory lock in shared mode and then reads the purge marker; the purge takes the same lock in exclusive mode at the start of its delete transaction. A request that was already in flight when the purge ran gets `401 invalid_token`, the answer every later request of that organization gets. A fenced write (an insert, or an update that sets the organization) that was open when the purge started is waited for (30 seconds at most) and then deleted with the rest; if that wait times out, the verb fails with `timed out waiting for in-flight writers`, reports `incomplete`, deletes no database row, and is safe to run again. The 30 seconds bound only that wait: once the purge holds the fence, its deletes wait for row locks as they did before (for example an open update of a kept legal-hold episode), with no added timeout. The fence also refuses `acr-projector priors` writes for a purged organization. A write that names an organization in a fenced table, in a transaction above READ COMMITTED, is refused whatever the value. The fence recognises an organization id in exactly the spellings the purge deletes.

### Runtime database role grants

The table privileges the runtime database role holds are declared once, in `internal/dbacl/runtime_grants.go`. Each row names the privileges and cites the runtime code that needs them. `acr-migrate grant-runtime-acl` (the Kubernetes path, run by the Helm pre-install and pre-upgrade Job) applies the declaration as idempotent `GRANT` statements and never revokes; the `runtime-acl` mode of `deploy/compose/acr-db-init.sh` carries a block generated from the same declaration (a test fails when they differ; `DBACL_WRITE=1 go test ./internal/dbacl` rewrites the block). Rows for optional features apply only when the feature is on: agent episodes when `ACR_ENABLE_EPISODE_WRITEBACK` is `true`, `DELETE` on browser token families when a first-party browser client is configured (`ACR_OAUTH_BROWSER_CLIENTS` or `ACR_OAUTH_DEV_BROWSER_REDIRECT_URIS` not blank), and `DELETE` on client credentials when either workload token exchange is configured (both `ACR_WORKLOAD_TOKEN_EXCHANGE_AUDIENCE` and `ACR_WORKLOAD_TRUST_DOMAIN` set) or a browser client is (the derived `credential_purge` row: both purge loops delete credential rows). The Job reads those from the chart values: `config.oauth.browserClients` and `config.oauth.devBrowserRedirectUris` (with `config.oauth.enabled`) render the two browser client settings for acr-api and for the Job alike, so a browser client set through `deployment.extraEnv` instead reaches acr-api only, and its startup then fails on the browser family purge's DELETE proof. Compose runs acr-api without the OAuth login, so it has no browser client and `acr-db-acl` grants none of these rows; `deploy/compose/acr-db-init.sh runtime-acl` grants them only when it is run with a browser client setting. A table that a migration creates must be declared or named as having no runtime access, or `TestRuntimeGrantDeclaration_coversEveryMigrationTable` fails. A refused grant shows in the credential-lookup and OAuth dependency logs as `db_table` beside the error class.

### Graph-cutover slice production graph cutover runbook

This is the chris-owned cutover the graph-cutover slice itself deferred ("a separate,
chris-owned decision" -- see the graph-cutover slice paragraph above): enabling
`ACR_CONTEXT_FABRIC_GRAPH_LIFECYCLE_ENABLED` in production for the first
time, on an image that already carries `ClickHouseSourceVersion` v6,
`TeamsProjectsSourceVersion` v6 (the presence-view read swap's presence-view read swap
required a full rebuild under v4; the as-of project-validity change's transition-history intervals
required v5; the as-of project-validity change's duplicate-ADD-continuation fast-follow requires
this current v6 -- each one a full rebuild, not an incremental catch-up
under the prior version), and the project-id join fix join-arm fix. Every
pre-flight below was learned the hard way during the graph-cutover slice's local/trial
rehearsal (see the graph-cutover rehearsal) -- skipping one reproduces that incident at
production scale.

**Mandatory pre-flights, in order, before triggering anything:**

1. **`ACR_CONTEXT_FABRIC_EMBED_API_KEY` is present AND non-blank in
   `acr-projector`'s actual resolved environment -- the RUNNING container's
   own view, not a reference or a point-in-time Secret read.** Neither
   `kubectl get pod -o jsonpath` (shows the env var's `secretKeyRef`
   NAME/KEY, never the resolved value) nor reading the Secret object
   directly (its CURRENT content, which the running container may not
   actually have -- a rotation after the Pod last started leaves the
   container's real environment stale until it restarts) proves what the
   process actually has. The image is distroless (no `printenv`/`env`
   binary to `kubectl exec`), so use `kubectl debug -it <pod>
   --image=busybox --target=acr-projector -- sh -c "cat
   /proc/1/environ | tr '\0' '\n' | grep -E
   '^ACR_CONTEXT_FABRIC_EMBED_API_KEY=.+$'"` -- anchored and requiring at
   least one character after `=`; an unanchored `grep
   ACR_CONTEXT_FABRIC_EMBED_API_KEY` matches the line even when the value
   is blank (`ACR_CONTEXT_FABRIC_EMBED_API_KEY=` with nothing after it),
   which is exactly the failure mode this pre-flight exists to catch
   (an ephemeral debug container sharing the target's process namespace) to
   read the value the running process actually resolved at its own start
   time. This is the graph-cutover rehearsal trap: `embedprovider.Configured()` checks
   only `ACR_CONTEXT_FABRIC_EMBED_BASE_URL` -- a set base URL with a
   blank/absent key constructs a fully "configured", silently-broken
   embedder that destroys every vector it touches on its first failed
   batch. Do not infer from "the Secret exists" or "the Pod spec
   references a Secret"; confirm the key material actually resolved into
   the RUNNING container, right now.
2. **The lifecycle flag is ON in BOTH `acr-api` and `acr-projector`,
   set the same way.** `contextFabric.falkor.*` and the lifecycle env var
   must agree across both Deployments (`values.yaml`'s own comment: they
   resolve an organization's graph key through the same epoch pointer once
   either has it on). Check both rendered manifests, not just one.
3. **The lifecycle flag must be ON for EVERY reader of an organization --
   not just `acr-api`/`acr-projector` -- BEFORE that organization's first
   flip, and this is IRREVERSIBLE once the flip's grace window sweeps
   (second finding).** A flag-off reader (any harness, script,
   or tool constructing its own falkorgraph client with a nil
   `EpochResolver`) resolves the bare, unsuffixed epoch-0 key
   (`graphKeyForEpoch`'s epoch<=0 branch is byte-identical to the
   pre-graph-lifecycle-design legacy key). The FIRST flip an organization ever does
   starts that epoch-0 key's grace clock; once grace expires, the retire
   executor's periodic sweep (`tryBeginRetire`/`DrainingRetirements`)
   issues a real `GRAPH.DELETE` against it. **The sweep only runs while an
   `acr-projector serve` tick loop is alive** -- if nothing has been
   running, an already-expired retirement sits dormant, durably recorded
   (`acr.context_fabric_graph_epoch_retirements`, `state=draining`) but
   not yet executed, and fires on the NEXT process to tick, arbitrarily
   later and for reasons unrelated to whatever that process is actually
   doing. A flag-off reader querying the now-deleted key does not get a
   clean "not found": FalkorDB/RedisGraph auto-vivifies an empty,
   index-less graph on any query against a nonexistent key, so the reader
   observes "key exists, index_absent" -- indistinguishable from a
   fresh/never-bootstrapped organization, not from "this reader's target
   was permanently retired." Confirm every reader that will touch this
   organization -- including CI harnesses -- resolves epochs through the
   lifecycle-aware path before the first flip, not after.
4. **The deployed image digest actually contains ClickHouse v6/TeamsProjects
   v6 + the project-id join fix.** Confirm the digest being promoted was built from a
   commit at or after `TeamsProjectsSourceVersion =
   "devhealthsource.teams_projects.v6"` and `ClickHouseSourceVersion =
   "devhealthsource.clickhouse.v6"`
   (`internal/contextfabric/devhealthsource/{teams_projects,clickhouse}.go`)
   and after PR #216 (the project-id join fix's join-arm fix). An older digest re-creates
   exactly the mixed-format-edge hazard this ticket exists to close.
5. **No CLI lever exists to supersede a completed-but-bad epoch during its
   grace window.** `acr-projector rebuild --org` refuses
   (silently, as a benign no-op) once a prior rebuild has already flipped
   for that organization -- `rollback --org` is the only lever inside the
   grace window, and it reverts to the PRIOR epoch's data (pre-project-id-join-fix
   here). Get pre-flights 1-4 right BEFORE triggering `rebuild --org`; there
   is no clean in-window do-over if the embedder credential turns out to be
   wrong.
6. **Post-rebuild verification is BY EXERCISE, never by inference**, for
   every organization rebuilt:
   - `Subject.embedding IS NOT NULL` count is nonzero on the active epoch
     key, and any gap from total node count is accounted for by the
     documented `embedKindSkipped`/`isPureIdentifierSubject` skip
     populations -- not left unexplained.
   - Run one real `CALL db.idx.vector.queryNodes('Subject', 'embedding',
     k, <a live node's own embedding>)` KNN query and confirm a
     near-zero self-match distance plus semantically coherent neighbors.
     An operational index with zero embeddings still answers a KNN query
     with garbage; only an exercised query catches that.
   - Spot-check the census/project-anchor predicate (or an equivalent
     project-scoped read) against a known project pair to confirm the
     Project-id join fix join-arm fix produced the expected edge counts.
   - Spot-check at least one ordinary, non-project-scoped read (e.g. a
     work item lookup) for coherent, well-formed output, and check for
     duplicate `canonical_id`s org-wide -- the graph-cutover slice ticket's own
     failure mode ("mixed-format edges, duplicate nodes").

**Rollback posture:** the build-aside-and-swap design retains the prior
epoch through its grace window (default 24h, `ACR_CONTEXT_FABRIC_GRAPH_LIFECYCLE_GRACE_WINDOW`)
specifically so `acr-projector rollback --org <id>` can restore it if a
flip should not have happened. Outside the grace window, or for an
organization never before rebuilt (a first-time cutover, epoch 0 -> 1, no
prior epoch to roll back to), the only rollback is disabling the lifecycle
flag application-wide, which reverts read/write to the legacy in-place
path and leaves the just-built epoch orphaned until a future decision.

### Workload-token client change: acr-api as a client of the auth-service workload-token exchange

`authWorkloadClient.enabled=true` (default false; off renders byte-equal to before) gives acr-api a projected ServiceAccount token
(`auth-workload-subject`, audience `dev-health-workload-exchange`, 600 s, mode 0400, read-only, no `subPath`) at
`var/run/secrets/dev-health/auth-workload/token` under the container root, and the acr-api ConfigMap four variables: `ACR_AUTH_WORKLOAD_EXCHANGE_URL`
(`authWorkloadClient.exchangeURL`, auth-service's origin), `ACR_AUTH_WORKLOAD_ALLOW_PLAIN_HTTP` (`allowPlainHTTP`),
`ACR_AUTH_WORKLOAD_ISSUER` (`issuer`, auth-service's https token issuer) and `ACR_AUTH_WORKLOAD_SUBJECT_FILE`. The audience and the 600 s
are not values: auth-service's exchange reviews against the one audience. Without Kubernetes the subject is a Compose bootstrap credential
named by `ACR_AUTH_WORKLOAD_BOOTSTRAP_FILE` (exactly one of the two files). The client (`internal/authworkload`) is built at start from
these variables with an explicit transport that never uses the environment proxy. A partial or invalid configuration stops the start; no
exchange runs at start, no readiness check depends on it, and an auth-service outage does not stop acr-api. The subject file is read again
for every exchange, so a rotated projected token is used without a restart. The chart opens no egress to
auth-service in this change. Entitlement workload-token change is the first caller (next section).

### Entitlement workload-token change and service-token mode removal: the entitlement and llm-config client sends a workload token

Every call of the Dev Health entitlement client (health, entitlement, llm-config and principal access, in acr-api and in
`acr-projector purge`) carries a workload token for the audience `dev-health-api` (no scope: go-api's internal acr routes carry no action)
from the `ACR_AUTH_WORKLOAD_*` client. It is the one credential (the service-token mode removal removed the service token mode).
`ACR_DEV_HEALTH_ENTITLEMENT_CREDENTIAL` may be unset or `workload`; any other value stops the start, and the error never echoes it. The token
file setting of the removed service token credential is ignored: the start goes on and logs one Warn line that names it. The chart key is
`config.entitlement.credential` (`""` or `workload`); set it there, not in `deployment.extraEnv` (the render fails if both are set). `config.entitlement.url` needs `authWorkloadClient.enabled`.

- A remote entitlement origin needs the `ACR_AUTH_WORKLOAD_*` client. The rollback is the image rollback (`helm rollback` to the previous
  revision; rehearsed 143 -> 142 -> 143 on a private Compose project at the production image pins). Not rehearsed: `acr-projector` 143 -> 142,
  and a rollback while go-api is down.
- There is no runtime fallback. When no token can be minted (auth-service down, subject file unreadable) the call is not sent and fails closed as
  an unavailable entitlement. The auth-service client keeps a token until just before its expiry (at most 300 s), so a short outage does not
  stop calls. The start-up entitlement check needs one token: acr-api does not start without a working exchange.
- Counter `acr_entitlement_credential_total{class,outcome}` (docs/observability.md) counts the calls.
- go-api accepts the workload token only with `AUTH_ACCESS_TOKEN_ISSUER` set and one live `acr-api` workload in its workload registry (it reads
  no pinned subject).

### Credential-lifecycle publisher: the credential lifecycle outbox publisher

`ACR_AUTH_PROJECTION_URL` (auth-service's origin, the shape of `ACR_AUTH_WORKLOAD_EXCHANGE_URL`; unset is off) starts a background publisher in
every acr-api pod. It needs the auth workload client of the workload-token client change (`ACR_AUTH_WORKLOAD_*`): a URL with no client stops the start, and the error
names the variable, not its value. Starting makes no network call; an auth-service outage never stops acr-api or blocks a credential mutation,
which only inserts outbox rows. The route (`POST /internal/v1/acr/credential-events`) and the token audience (`auth-service`) are fixed in `internal/authprojection`,
not settings. The token request names the audience only: the workload token carries no scope or action claim (the action
`credentials.project` is registry data on the acr-api workload). On Kubernetes the chart sets the URL from
`authWorkloadClient.projectionURL` (empty is off; it needs `authWorkloadClient.enabled`; the chart opens no egress to auth-service).

Every 30 s the publisher sends up to 100 events, one per transaction: it claims the oldest unpublished event (`FOR UPDATE SKIP LOCKED`; the
claim skips any aggregate with an earlier unpublished revision, so a revision never goes before the one before it, across pods too), posts the
stored envelope byte for byte, and sets `published_at` only on a `204`. A crash or a failed commit after the answer re-sends that one event; the
endpoint answers a duplicate `204`. The transaction sets `statement_timeout` 10 s and `idle_in_transaction_session_timeout` 20 s, above the 5 s
request limit (the transaction is idle while the POST runs); the runtime pool sets neither.

| Answer | What the publisher does |
| --- | --- |
| `204` (applied, duplicate or stale) | marks the event published |
| `409` reason `projection_retry`, `400` (schema), any other answer | no mark; holds the aggregate (excluded from the claim; 30 s, doubling, at most 5 min; kept in memory, so a restart retries it) |
| `409` reason `projection_conflict` or `projection_refused` | final: marks the event published and counts each apart (`projection_conflict`, `projection_refused`); a retry cannot change the answer and a hold would stall later events behind a closed fact |
| `401`, `403`, no usable token | no mark; ends the tick, no hold |
| `429`, `503` | no mark; ends the tick and pauses for `Retry-After` (at most 5 min; 30 s when none) |
| no answer (transport failure, 5 s timeout) | no mark; holds the aggregate and ends the tick |

A held aggregate is never skipped past: its later revisions wait with it, and the endpoint's projection is a view that W9-7 reconciles. The log lines
carry counts only (`applied`, `projection_retry`, `projection_conflict`, `projection_refused`, `schema`, `other`, `no_answer`, `held`, `stopped_by`); they name no aggregate, credential,
token or answer. A held aggregate shows as the `held` count; find it with
`SELECT aggregate_id, min(revision) FROM acr.credential_lifecycle_outbox WHERE published_at IS NULL GROUP BY 1 ORDER BY 2 LIMIT 20;`. The runtime role
holds `UPDATE (published_at)` on the outbox (a column grant from `internal/dbacl`, no other column and no table-level UPDATE) only while the
publisher is configured: `grant-runtime-acl` and the compose bootstrap give it when `ACR_AUTH_PROJECTION_URL` is set and take it away (a column
REVOKE) when it is not. The egress to auth-service comes with the roll of the endpoint; nothing publishes before then.

The outbox reaper runs in the same pods while the publisher is configured (`ACR_AUTH_PROJECTION_URL` set). Every hour it deletes up to 100 whole
aggregates of `acr.credential_lifecycle_outbox` in one statement: every row of the aggregate is published, the newest was published more than seven
days ago, and no `acr.client_credentials` row with that credential id exists, oldest first. A terminal row therefore stays while its credential row
exists (the retention delete of an expired credential reads the `expired` row), and no row is required to be terminal: an unrevoked credential an
organization purge deleted gets no terminal event, and its aggregate is reaped on the same three conditions. An aggregate goes whole, never by row,
because the writer reads the outbox for the next revision and for its terminal rule. The runtime role holds `DELETE` on the outbox only while the
publisher is configured (a table-level grant from `internal/dbacl`, no other new privilege); `grant-runtime-acl` and the compose bootstrap give it
when `ACR_AUTH_PROJECTION_URL` is set, and the grant job revokes it (`REVOKE DELETE`) when it is not. A run makes no call at start, sets a 60 s statement
timeout, logs counts only (`aggregates`, `rows`) and one fixed line when a batch was full; a failed run (a missing grant shows as
`insufficient_privilege` on the table) is logged and retried an hour later, and never stops acr-api. The statement reads the whole outbox once per run;
if that read becomes slow, an index on the published rows is a migration and needs its own change. To see what would go:
`SELECT aggregate_id FROM acr.credential_lifecycle_outbox o GROUP BY 1 HAVING bool_and(published_at IS NOT NULL) AND max(published_at) < now() - interval '7 days' AND NOT EXISTS (SELECT 1 FROM acr.client_credentials c WHERE c.credential_id = o.aggregate_id) LIMIT 20;`.

### acr-api workload credential on Compose (overlay)

`deploy/compose/acr-auth-workload.compose.yml` is an overlay for the ops Compose stack (profile `auth`); the default render is byte-equal
without it. It sets `ACR_AUTH_WORKLOAD_BOOTSTRAP_FILE=/run/workload/acr-api.bootstrap`, `ACR_AUTH_WORKLOAD_EXCHANGE_URL=http://auth-service:8095`,
`ACR_AUTH_WORKLOAD_ALLOW_PLAIN_HTTP=true` and `ACR_AUTH_WORKLOAD_ISSUER=${AUTH_TOKEN_ISSUER_URL}` (required: a render without it refuses; the
issuer must equal auth-service's). acr-api mounts the credential volume `acr_workload_bootstrap` read-only. The credential is written into the
volume by the `acr-workload-bootstrap` one-shot, so no host copy exists (a host file under a Compose secret keeps the host owner and mode, and the
acr-api uid 65532 cannot read a host 0600 file). The overlay adds one network, `acr_auth_workload`, with auth-service and acr-api only; acr-api
never joins `auth_plane`.

Run, with the ops stack that carries the `acr-api` workload row in `auth-workload-seed`:

1. `export AUTH_TOKEN_ISSUER_URL=https://<issuer>`
2. `docker compose -f compose.yml -f acr/deploy/compose/acr.compose.yml -f acr/deploy/compose/acr-auth-workload.compose.yml --profile auth run --rm acr-workload-bootstrap`
   (runs the ops seed and the volume one-shot first; writes the file, mode 0600, uid 65532; the database keeps only its hash).
3. `... --profile auth up -d auth-service acr-api`

The bootstrap one-shot is not a `depends_on` of acr-api: a later `up` would run it again. `bootstrap-create` refuses while a live credential exists,
and its `-out` refuses a file that exists. Keep the `credential=<id>` line it prints (it holds no value).

- **Rotation** (before the 720 h expiry): rotate into a new file next to the live one,
  `... --profile auth run --rm acr-workload-bootstrap workloads bootstrap-rotate -workload acr-api -out /run/workload/acr-api.bootstrap.next -overlap 1h -apply`
  (the live file is not touched, and the previous credential stays valid for the overlap; keep the `previous credential=<id>` line it prints).
  Then, inside the overlap, deliver the new file over the live one as its owner, in one rename,
  `... --profile auth run --rm --user 65532:65532 --entrypoint sh acr-workload-volume -c 'mv -f /run/workload/acr-api.bootstrap.next /run/workload/acr-api.bootstrap'`.
  acr-api reads the file again for every exchange, so it needs no restart: it presents the new credential at its next exchange (a workload
  token lives at most 300 s). After the overlap, revoke the previous credential (below). If the rotate fails, the live file still holds the
  previous credential and acr-api keeps running on it.
- **Revoke** (a leaked or retired credential): `... run --rm acr-workload-bootstrap workloads bootstrap-revoke -credential <id> -reason <reason> -apply`.
  Revocation is terminal. To issue a new one, remove the file as its owner,
  `... --profile auth run --rm --user 65532:65532 --entrypoint sh acr-workload-volume -c 'rm /run/workload/acr-api.bootstrap'`, and run
  `bootstrap-create` (step 2) again.
  Without a live credential acr-api keeps running: no readiness check depends on the exchange.

`down -v` deletes the volume.

The rotation and revoke steps, with the numbers measured in a drill, are in the
[workload rotation runbook](runbooks/workload-rotation.md).

### NetworkPolicy change: NetworkPolicy apiserver egress and in-release FalkorDB PodSecurity

**ServiceAccounts.** acr-api runs under its own ServiceAccount
`<fullname>-api` (`templates/serviceaccount-api.yaml`): automount off, no
secrets, and shared with no other workload. The projector uses the resolved
`serviceAccount.*` ServiceAccount (default `<fullname>`). The TokenReview
ClusterRoleBinding, rendered only with `workloadTokenExchange.enabled=true`,
names the acr-api ServiceAccount alone. Every ServiceAccount name the chart
renders or binds (acr-api, `serviceAccount.*`, migrate, acr-mcp, each
`workloadTokenExchange.consumerServiceAccounts` entry) must be a valid Kubernetes name (lowercase DNS-1123 subdomain) and unique, with no
consumer empty or `default`; the chart fails closed otherwise and emits every name quoted. Pre-roll record (read-only):
`kubectl get rolebinding,clusterrolebinding -A -o jsonpath='{range .items[*]}{.kind}{"/"}{.metadata.name}{"\t"}{range .subjects[?(@.kind=="ServiceAccount")]}{.namespace}{"/"}{.name}{" "}{end}{"\n"}{end}' | grep -E 'dev-health/dev-health-acr(-api)?( |$)'`
-- the `-api` name must have no binding before the roll.

Two chart-level constraints found during the panel-harness workload-credential change live P6 auth
validation run, both ratified (chris, 2026-08-23) rather than fixed, and
recorded here so a future deployer does not re-open either as a bug.

**NetworkPolicy apiserver egress is a documented posture, not a proven
fix.** `workloadTokenExchange.enabled=true` renders a port-only egress
rule for the Kubernetes apiserver (`templates/networkpolicy.yaml`, gated
by `networkPolicy.egress.kubernetesAPIPort`) with no destination
restriction (no `ipBlock`/`namespaceSelector` naming
`kubernetes.default.svc` -- standard NetworkPolicy cannot name a Service
that way at all; only `ipBlock`/`podSelector`/`namespaceSelector` on
pods/CIDRs). This SHAPE (port-only, no `ipBlock`) is the accepted,
ratified posture for local/dev scope (chris, 2026-08-23) -- the chart does
not know the cluster's real apiserver ClusterIP at author time, so a
tighter rule is not generically possible.

**This is a documented bypass SHAPE, not a proven working fix -- do not
read "the rule renders" as "TokenReview is reachable."** The panel-harness
live P6 A/B/A run found this exact rule PRESENT and RFC 8693 `TokenReview`
STILL timed out on that kind+Calico cluster; only deleting the ENTIRE
NetworkPolicy (not just this rule) restored a 200. Root cause is
unresolved -- plausibly a Calico/kind ClusterIP DNAT interaction specific
to that fixture, not ruled either way. Verify apiserver reachability for
TokenReview on the actual target cluster/CNI before relying on this rule;
do not assume it from the rendered manifest alone. A scale/multi-tenant
deployment that needs the apiserver egress destination-restricted (an
`ipBlock` pinned to the cluster's real apiserver Service IP, once that is
known and stable per environment) is a chart change -- file a new ticket
for it; do not narrow this rule silently, since an environment whose
apiserver IP does not match a hand-pinned `ipBlock` fails closed with no
obvious cause.

That chart change is `networkPolicy.egress.kubernetesAPIEndpoints`
: a list of `{cidr, port}`. When set, each entry renders one
egress rule (`ipBlock` /32 + TCP port) and the port-only rule is not
rendered; an empty list (the default) renders exactly as before. Each
`cidr` must be one IPv4 address as a /32; a missing or wider `cidr`, or a
port outside 1-65535, fails the render. Name the apiserver **endpoint**
(`kubectl get endpointslices -n default -l kubernetes.io/service-name=kubernetes`),
not the `kubernetes` Service ClusterIP: on k3s (kube-router) the policy
matches the packet after the Service DNAT. A k3s proof on the shared dev build host (2026-11-10,
TokenReview from a pod with only that rule) showed `<ClusterIP>/32` port 443
opens nothing and `<endpoint>/32` port 6443 opens the call. This also explains
the panel-harness workload-credential change timeout above. The pinned address is the residual risk: if the
apiserver node address changes, the exchange fails closed (TokenReview refused)
until the value is updated.

**The in-release FalkorDB workload (`contextFabric.falkordb.enabled`)
requires a `baseline` (or looser) PodSecurity Admission namespace.** The
vendored image runs `redis-server` as root with no `USER` directive; a
`restricted`-PSA namespace rejects the StatefulSet's Pod outright (0/1,
`runAsNonRoot` violation). Label the target namespace explicitly before
enabling:

```bash
kubectl label namespace <ns> pod-security.kubernetes.io/enforce=baseline --overwrite
```

This relaxation is namespace-wide -- it does not scope to the FalkorDB
Pod alone -- so prefer a dedicated namespace for the in-release FalkorDB
workload over relaxing PSA on a shared namespace that also runs
acr-api/acr-projector under the `restricted` contract those Deployments
otherwise use. An externally-provisioned FalkorDB (the default posture --
`falkordb.enabled: false`, `contextFabric.falkor.addr` pointed elsewhere)
has no PSA implication for this chart's own namespace. See
`values.yaml`'s `contextFabric.falkordb` comment for the container
security context this workload does apply (dropped capabilities, no
privilege escalation, `RuntimeDefault` seccomp) despite running as root.

### Workload bindings: add, move and disable

`acr.workload_bindings` maps one Kubernetes identity to one organization (or, for a `live_orgs` revoke row, to each organization Dev Health has), one role and a set of repository scopes.
The token exchange looks the row up by the exact tuple of trust domain, namespace, ServiceAccount name, ServiceAccount UID
and, when more than one organization is bound, an organization selector
(`internal/auth/workload_grant_resolver.go`). The table has no HTTP route and no `acr-api` or `acr-migrate` verb by design
(`internal/storage/postgres/workload_bindings.go`, the type comment). An operator changes it with `psql`. A workload with no row gets no
token until an operator adds one.

Who writes. The runtime role holds `SELECT` only on the table (`internal/dbacl/runtime_grants.go`). The purge role holds `SELECT` and
`DELETE` for the organization purge. The migration role owns the table (`deploy/compose/acr-db-init.sh`, the `ALTER TABLE acr.%I OWNER TO` block).
Run the statements below as the migration role (the login in `ACR_POSTGRES_MIGRATION_DSN`), never as the runtime role. Do not print the DSN.

| Column | Meaning |
| --- | --- |
| `binding_id` | Text primary key. Credentials issued for the binding carry it. Choose a stable name and never reuse it. |
| `org_id` | The organization the binding serves (UUID). Null only on a `live_orgs` row. |
| `org_scope` | `org` (the default): the row serves `org_id`. `live_orgs`: the one revoke row that serves every organization Dev Health has (migration 0072, below). |
| `trust_domain` | The deployment trust domain (`ACR_WORKLOAD_TRUST_DOMAIN`). |
| `namespace` | The Kubernetes namespace of the ServiceAccount. |
| `service_account_name` | The ServiceAccount name. |
| `service_account_uid` | The ServiceAccount UID. A recreated ServiceAccount has a new UID. |
| `role` | `read`, `ops`, `reconcile` or `revoke`. The scopes of each role are in `RoleScopes` (`internal/auth/workload_scopes.go`). |
| `repository_scopes` | A JSON array of repository scopes. It must be an array. |
| `created_at` | Required timestamp. |
| `created_by` | Required text: who made the row. |
| `disabled_at` | Null means the binding is active. A time means the resolver treats the row as not found. |

The identity (trust domain, namespace, name, UID) and the organization are unique together
(`uq_acr_workload_bindings_identity_org`, migration 0070). A row is never deleted while a credential row names it
(the foreign key is `ON DELETE RESTRICT`, migration 0030). Disable a row; do not delete it.

Add a binding. Read the UID first with `kubectl get serviceaccount <name> -n <namespace> -o jsonpath='{.metadata.uid}'`
(the UID is not a secret). Then:

```sql
INSERT INTO acr.workload_bindings
  (binding_id, org_id, trust_domain, namespace, service_account_name, service_account_uid,
   role, repository_scopes, created_at, created_by)
VALUES
  ('<binding id>', '<org uuid>', '<trust domain>', '<namespace>', '<service account>', '<uid>',
   'read', '[]'::jsonb, now(), '<operator>');
```

Move a binding (a ServiceAccount was recreated, or the workload moved to another namespace). A move is a disable and an add, in one
transaction, so that the identity is never bound twice and never unbound for longer than the commit:

```sql
BEGIN;
UPDATE acr.workload_bindings SET disabled_at = now()
  WHERE binding_id = '<old binding id>' AND disabled_at IS NULL;
INSERT INTO acr.workload_bindings
  (binding_id, org_id, trust_domain, namespace, service_account_name, service_account_uid,
   role, repository_scopes, created_at, created_by)
VALUES
  ('<new binding id>', '<org uuid>', '<trust domain>', '<new namespace>', '<service account>', '<new uid>',
   '<role>', '<repository scopes json>'::jsonb, now(), '<operator>');
COMMIT;
```

Disable a binding. This stops new issuance for the identity:

```sql
UPDATE acr.workload_bindings SET disabled_at = now() WHERE binding_id = '<binding id>' AND disabled_at IS NULL;
```

Credentials the binding already issued stay valid until they expire (300 seconds,
`authverify.WorkloadAccessTokenLifetime`). To end one at once, revoke it with `acr-api credentials revoke` (see the lost token procedure above).

Check the result with a read, and expect one row per binding:

```sql
SELECT binding_id, org_id, org_scope, role, disabled_at FROM acr.workload_bindings
  WHERE namespace = '<namespace>' AND service_account_name = '<service account>' ORDER BY org_id;
```

A `live_orgs` row (migration 0072). go-api's on-behalf revoke (`POST /internal/v1/credentials/{credential_id}/revoke`) acts in every
organization. Instead of one revoke row per organization, its identity can hold one row with `org_scope = 'live_orgs'` and no
`org_id`. The exchange then binds the credential to the organization the request selects, but only after Dev Health answers,
read fresh on every exchange, that the organization exists (`internal/auth/workload_grant_resolver.go`, `liveOrgsGrant`):

- a row bound to the selected organization still wins over the `live_orgs` row;
- a row bound to one organization (with or without a selector) whose role is not `revoke` is bound only when Dev Health, read
  fresh, says that organization is live: a gone or disabled organization is refused (`invalid_target`), an unreadable answer
  is 503 `upstream_unavailable`, and no credential row is written; a `revoke` row is bound in every organization state with no
  read, so a disabled organization's credentials can always be revoked;
- a gone or unknown organization is refused (`invalid_target`), and no credential row is written;
- a disabled organization (the 404 coded `acr_organization_disabled`) is bound: the grant only revokes, and it is how that
  organization's credentials are revoked;
- if Dev Health cannot be read, the exchange answers 503 `upstream_unavailable` and writes no credential row;
- the credential carries the revoke scope only, with the fixed repository scope `*` that every credential needs, whatever the row holds;
- a request with no organization selector is refused (`invalid_request`).

The table refuses any other use. `ck_acr_workload_bindings_org_scope` ties `org_scope` to `org_id` (`org` with an `org_id`,
`live_orgs` without one). `ck_acr_workload_bindings_live_orgs_revoke` allows only the `revoke` role and `'[]'` repository scopes on a
`live_orgs` row. `uq_acr_workload_bindings_live_orgs_identity` allows at most one enabled `live_orgs` row per identity. A new
organization needs no row; a removed organization is refused at its next exchange. The organization purge deletes per-org rows
only; a `live_orgs` row has no `org_id`.

Add the `live_orgs` row (fcsup's kit, one prod write after the acr roll that ships migration 0072):

```sql
INSERT INTO acr.workload_bindings
  (binding_id, org_id, org_scope, trust_domain, namespace, service_account_name, service_account_uid,
   role, repository_scopes, created_at, created_by)
VALUES
  ('<binding id>', NULL, 'live_orgs', '<trust domain>', '<namespace>', '<service account>', '<uid>',
   'revoke', '[]'::jsonb, now(), '<operator>');
```

Disable it with the same `UPDATE ... SET disabled_at = now()` as any row. The per-org revoke rows of the same identity can be disabled
once an exchange through the `live_orgs` row has read back; until then a per-org row answers for its organization.

Recovery.

- A wrong row (wrong role, wrong scopes, wrong organization): disable it and add the right row under a new `binding_id`.
- A disabled row that should be active again: `UPDATE acr.workload_bindings SET disabled_at = NULL WHERE binding_id = '<binding id>';`.
  An add with the same identity and organization fails on the unique key while the disabled row exists, so clear `disabled_at` instead.
- A recreated ServiceAccount: the old UID no longer matches, so the exchange finds no row. Move the binding with the new UID.
- A transaction that fails stops at the first error and leaves the old row as it was. Read the row, then run it again.
- Two active rows for one identity and different organizations need an organization selector on the exchange request;
  without it the exchange is refused (`ErrWorkloadOrgSelectorRequired`).

## Backup and restore

ACR PostgreSQL is operational state; ClickHouse evidence is read-only and is
not restored by ACR. The repository does not define a backup product, retention
period, replica topology, or recovery-point/recovery-time objective. The
platform operator must own encrypted PostgreSQL backups and a restore exercise.

Before a restore exercise, record the selected backup, target environment,
PostgreSQL role privileges, and current migration status. Restore into an
isolated target, run `acr-migrate status`, verify credential revocation and
repository authorization behavior, then cut over only under the platform
operator's approved procedure. Do not use a restore to erase migration history
or to roll schema backward.

## Observability and incident response

ACR supplies bounded in-process snapshots and structured logs, and can export
its own service telemetry over OTLP (below). The hosting service owns the
collector, retention, alert routing, and tenancy review. Use the metric
mapping and SLOs in [observability](observability.md). Never add bearer
values, DSNs, packet content, evidence URLs, transcripts, organization IDs, or
repository names as log fields or metric labels.

### OpenTelemetry export

`acr-api`, `acr-mcp` (http transport only) and `acr-projector` export over
OTLP/gRPC when `OTEL_ENABLED=true`:

| Variable | Meaning |
| --- | --- |
| `OTEL_ENABLED` | `true`/`false` (unset = false). Any other value, or `true` without an endpoint, fails startup. |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | Collector, e.g. `http://collector:4317` (`http://` = plaintext gRPC). Required when enabled, and it must name a host: a hostless `http://:4317` is refused at startup rather than exporting to the pod's own loopback. Other standard `OTEL_EXPORTER_OTLP_*` variables apply. |
| `OTEL_SERVICE_NAME` | `service.name`; defaults to the binary name. |
| `OTEL_RESOURCE_ATTRIBUTES` | Extra resource attributes. `service.version` is always the build commit. |

What is exported: one server span per HTTP request, named by the matched
route (never the raw path; `/healthz`, `/readyz`, `/livez` are not traced),
the `http.server.*` metrics, the `acr_*` instruments (answers, budget
refusals, answer reuse, requirement outcomes, fact read aborts, investigation
and MCP tool latency; the metric table, labels and the `acr.*` span attributes
are in [observability](observability.md#metric-mapping)), one `projection tick`
span per projector tick, and every structured log line the process writes, at the same level and with
the same fields, correlated to the active span. The STDIO transport of
`acr-mcp` never exports. Each process writes one `acr otel export` line at
start with `state` `enabled` or `disabled`, so a dark backend can be told
apart from a process that was never told to send — at Info, like every other
decision line this service emits, so a deployment running at
`config.logLevel` `warn` or `error` suppresses it together with the
per-request lines (spans and metrics still export).

What is never exported: Genkit's spans, metrics and log lines (they carry model
prompt and response content). The exporter's providers are passed explicitly
to the HTTP handler, the log handler and the tick tracer; nothing installs a
global OpenTelemetry provider or `slog.SetDefault`, so Genkit -- which reads
only the globals, which `modelprovider` keeps exporter-less -- has no path to
the collector. `internal/otelexport`'s `TestNoGlobalTelemetryInstallOutsideModelProvider`
fails on any new global install, and `modelprovider`'s
`TestGenkitTelemetryNeverExported` runs a real generation inside an exported
request and asserts no Genkit span, metric or content reaches the export.

The Helm chart sets these from `otel.enabled`, `otel.endpoint` and
`otel.serviceNames` (off by default); a release whose endpoint is blank,
schemeless or hostless, or whose service name is blank, is refused at render
time. The api and mcp NetworkPolicies gain collector egress when export is on;
no policy selects the projector pods, so its egress is unrestricted — if one
is ever added it must carry the collector port too.

Troubleshoot with safe status, error classes, and deployment logs:

| Symptom | Safe response |
| --- | --- |
| Migration Job fails | Stop the rollout; inspect sanitized Job logs, confirm the separate migration Secret and configured DSN, then run `acr-migrate status`. Do not apply the API Deployment or attempt schema rollback. |
| CA or TLS failure | For an externally exposed ACR origin or an explicitly TLS-enabled dependency, confirm the referenced CA Secret/file is a regular owner-only file and matches the server chain. Keep external origins HTTPS; private service transports follow their configured HTTP origins or DSNs. Exercise the local edge-TLS fixture instead of disabling edge verification. |
| `invalid_token` after rotation or revocation | Confirm the sidecar selected the intended credential source with `doctor --offline`; replace the revoked value through the credential lifecycle. Do not print the token. |
| ClickHouse probe or read failure | Treat evidence as unavailable or degraded, verify the read-only ClickHouse DSN and least-privilege role with the evidence owner, verify a CA only when that DSN explicitly enables TLS, and do not write to ClickHouse. |
| Entitlement denial | Verify `agent_context_runtime` separately from the credential's scope and repository selector. An entitlement does not grant a credential permission. |

The Compose acceptance helper includes migration, CA, revoked-credential, and
ClickHouse-read-denied failure scenarios. It is the reproducible local path;
do not target a shared environment for those failures.

## Sidecar setup and client examples

The sidecar is host-local and communicates over STDIO. Configure only the API
origin and one credential source, then inspect static state without network
access:

```bash
ACR_API_URL=https://acr.internal.example \
ACR_API_TOKEN=fcacr_redacted_example \
  go run ./cmd/acr-mcp doctor --offline
go run ./cmd/acr-mcp metadata
```

`ACR_API_URL` must be an origin. Plain HTTP is permitted only for an explicit
loopback origin; no additional insecure-transport flag is required. The legacy
`ACR_API_ALLOW_INSECURE_LOOPBACK` variable remains accepted for compatibility. For a
corporate/private CA, use `ACR_API_CA_BUNDLE` on macOS or Linux with a
restricted regular file. See [MCP client examples](examples/mcp-clients/),
then run the clean-room STDIO handshake:

```bash
bash scripts/docs/clean-room.sh --mode mcp
```

`doctor --offline` checks configuration but may report incomplete configuration
with a successful process exit; inspect its JSON `status`. The MCP tool surface
is read-only by default (`context_for_task`, `source_evidence`, and, when the
hosted API advertises them, `investigate_question` and `investigation_result`). Episode
writeback remains disabled unless every local and server authorization gate is
enabled; it is not an External Push substitute.

### Optional existing CodeGraph index

The sidecar may consume an existing local CodeGraph index as supplemental,
untrusted evidence. ACR does not install CodeGraph or create, refresh, repair,
or store an index. Configure `ACR_LOCAL_INDEX_PROVIDER=disabled` for explicit
hosted-only behavior, leave it at `auto` for optional discovery, or set it to
`codegraph` to require the provider attempt. The detailed bounds for timeout,
items, tokens, serialized bytes, stale policy, and the optional executable are
in [MCP sidecar](mcp-sidecar.md#optional-local-codegraph-evidence).

Only the existing index's supported read-only JSON commands are used. Do not
operate `init`, `index`, or `sync` through ACR. Missing, stale, incompatible,
timed-out, or mismatched local state remains a local degradation; operators must
not treat it as a hosted outage. `doctor --offline` reports this safely without
hosted network traffic or paths/source/index payloads. CodeGraph's unavailable
indexed commit is reported as `indexed_commit_unknown`, never inferred from the
current workspace.

Fixture harnesses prove protocol and no-upload behavior. `mcp-codegraph-live.sh
--self-test` tests the live harness itself, not a supported installed CodeGraph
or an operator's index. The residual final-wave F2 risk is live mixed evidence:
it requires a supported installed CodeGraph and a pre-existing index, captures
pre/post hashes, and proves no mutation. Do not claim that evidence before F2.

Expected-failure fixture scenarios complete only after their semantic assertions
and emit `ACR_E2E_EXPECTED_FAILURE_VALIDATED` with distinct exit codes: local
timeout `41`, hosted unavailable `42`, incompatible version `43`, and
post-response process failure `44`. A generic nonzero exit is not a valid
expected-failure result. Canonical receipts are ignored local evidence, mode
`0600`, atomically published only after the source revision remains clean, and
record the harness/binary hashes, scenario verdict, and (for mixed MCP) rejected
writeback/session validity/zero hosted episode posts.

## Documentation acceptance drivers

The documentation verifier is offline: it checks local links, documented
commands and environment names, Helm schema/JWKS terminology, and unsafe
claims. Clean-room drivers run real fixtures when required infrastructure is
available and otherwise self-skip without claiming execution:

```bash
bash scripts/docs/verify.sh
bash scripts/clients/clean-room.sh --release-dir .tmp/context-fabric-release --clients opencode,claude-code,codex,cursor
bash scripts/docs/clean-room.sh --mode compose --compose ../compose.yml --overlay deploy/compose/acr.compose.yml
bash scripts/docs/clean-room.sh --mode helm --cluster "$ACR_KIND_CLUSTER"
bash scripts/docs/clean-room.sh --mode mcp
```

The client clean-room consumes a verified Task18 `acr-mcp` archive and uses
temporary HOME/config roots. It exercises exact `acr-mcp serve` registration,
offline doctor, explicit context/evidence, update, uninstall, residue, and
unrelated-config preservation for the four bundled packages. Unix/Linux/macOS
are the exercised platforms. Cursor package/fixture validation is mandatory;
native Cursor is conditional and reports its installed/not-installed state.
Cursor Windows/NTFS lifecycle remains deferred to the Windows/NTFS lifecycle follow-up. No client guide
claims a production release, credential storage, CodeGraph initialization, or
default pre-plan/writeback.
