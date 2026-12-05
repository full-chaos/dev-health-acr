# PROJECT KNOWLEDGE BASE

**Generated:** 2026-07-11
**Commit:** `3876a42`
**Branch:** `docs/init-deep-agents`

## OVERVIEW

Private Go 1.27 Agent Context Runtime: hosted `acr-api`, local read-only STDIO `acr-mcp`, and an offline Go contract validator. ACR assembles authorized, evidence-backed context packets; Dev Health Ops remains the evidence/entitlement source and `dev-health-web` remains the human UI.

## STRUCTURE

```text
cmd/                       # Three binaries: acr-api, acr-mcp, contractcheck
internal/api/              # Hosted HTTP boundary and fail-closed runtime bundle
internal/contextpacket/    # Deterministic scope, evidence, ranking, budget pipeline
internal/mcp/              # STDIO protocol, bootstrap, roots, two read-only tools
internal/sidecar/          # Hardened client, credentials, workspace, rendering
internal/contracts/v1/     # Canonical Go DTOs and semantic validators
internal/contractcheck/    # Offline schema/OpenAPI/MCP parity engine
internal/auth/             # Credential, scope, repository authorization
internal/storage/          # Interfaces plus memory/Postgres adapters
contracts/                 # JSON Schema, OpenAPI, MCP manifest, golden examples
docs/adr/                  # Owned architecture decisions
```

## WHERE TO LOOK

| Task | Location | Notes |
| --- | --- | --- |
| Hosted startup/routes | `cmd/acr-api`, `internal/api` | Stock binary fails closed without the complete runtime bundle |
| MCP commands/tools | `cmd/acr-mcp`, `internal/mcp` | `context_for_task`, `source_evidence`, and the advertise-gated `investigate_question`, `investigate_with_interpretation`, `investigation_result`, `read_facts`, `read_relationships`, `data_catalog`, `find_subjects`, `run_operation` and `graphql_query`; prompts `investigate`, `continue_investigation`, `expand_evidence`, `interpret_question`, `synthesize_answer`; strict argument decoding in `tool_arguments.go` |
| Remote (hosted) MCP client configs/plugins | `docs/mcp-sidecar.md` §Remote (hosted) server | Server-side contract only; client configs, plugins, and skill text for every supported client live in the public [`full-chaos/context-fabric-agents`](https://github.com/full-chaos/context-fabric-agents) repo (CHAOS-6209) |
| Packet behavior | `internal/contextpacket` | Scope → evidence → ranking → budget → validation → snapshot |
| Local client/security | `internal/sidecar` | HTTPS, credential precedence, Git discovery, inert Markdown |
| Wire changes | `internal/contracts/v1`, `contracts` | Contract-first unit; update together |
| Contract generation | `cmd/contractcheck`, `internal/contractcheck` | `-write` refreshes derived artifacts |
| Identity and scope | `internal/auth`, `internal/storage/interfaces.go` | `Principal` comes from authentication, never payloads |
| Production persistence | `internal/storage/postgres`, `migrations/postgres` | Caller owns DB construction; adapters do not parse DSNs |
| Security requirements | `docs/threat-model.md` | Current versus downstream controls are explicitly separated |
| Full-stack acceptance | `scripts/e2e/fullstack-opencode.sh`, `tests/fullstack/`, `testdata/fullstack/v1/` | Real OpenCode against the live stack; contract in `docs/fullstack-acceptance.md` |
| Isolated stack lifecycle | `scripts/e2e/compose.sh` | Sourceable library; `prepare_stack` is the reusable boundary, `ACR_E2E_SEED_HOOK` swaps the corpus |
| Context Fabric domain/ports | `internal/contextfabric` | Backend-neutral models, ports, engine, checkpoint-safe `ProjectionWorker` |
| Context Fabric projection worker | `cmd/acr-projector`, `internal/contextfabric/projectionrun`, `internal/contextfabric/devhealthsource`, `internal/contextfabric/pgprojection` | Independent binary; single-flight-per-org coordinator; see `docs/design/context-fabric-projection-worker.md` |
| Context Fabric graph backend | `internal/contextfabric/falkorgraph`, `internal/contextfabric/graphrank` | ADR 0009; `ProjectionBackend`/`GraphReader` over self-hosted FalkorDB |
| Context Fabric fact providers | `internal/contextfabric/devhealthfacts` | ClickHouse-backed `FactProvider`s; 24 registered (CHAOS-4364 added `flow`/`landscape`; `commitment` serves provider-stated project dates), 1 fact kind (`evidence`) gated off (no canonical source) -- see `docs/design/context-fabric-architecture-diagrams.md` diagram 4 for the full producer table and the CHAOS-4347 coverage-widening gap (8 unread CH tables, 1:1 category-to-FactKind map) |
| Context Fabric fact planning | `internal/contextfabric/fact_planner.go`, `fact_registry.go` | CHAOS-3783: prunes a capability no resolved subject kind fits, records it as the `pruned` source state; see `docs/design/context-fabric-fact-planning.md` |
| Context Fabric fact-read scope | `internal/contextfabric/fact_scope.go` | CHAOS-4099: `FactReadScopeResolver` between resolution and `planFactReads`. Where a project/team subject's facts ARE reachable through a typed chain, `SourcePruned` (which asserts "proven nothing missing") is a false claim -- those pairs get their OWN scope-gap outcome (carried on the structured coverage detail, never as a token in the reason sentence) and a degrading state instead. Eligibility is the closed `factScopeEligibility` table; a row is admitted ONLY with a `Chain` citation naming the edges and their prod producer. DISCLOSURE is wider than ACTIVATION: the 6 ruled policies (3 project-origin + 3 team-origin, CHAOS-4101) are ACTIVATED as of 2026-08-24, and every other row carries policy `none` and never traverses. `RecordFactScopeExpansion` carries the decision basis. Expect `Coverage.Partial` on project/team questions more often than pre-4099 -- pre-adjudicated, not a regression. See `docs/design/context-fabric-fact-scope.md` |
| Context Fabric architecture diagrams | `docs/design/context-fabric-architecture-diagrams.md` | CHAOS-4133: mermaid diagrams for the end-to-end question flow, candidate-pool/offer-only-pool split (CHAOS-4348/4271), live subject/graph data model, fact data model, and two-turn harness measurement map. Any PR touching `graphrank`, fact planning, `devhealthfacts`, or `internal/contracts/v1` MUST update the affected diagram in the same PR. **§3 is the entity tree, Repository <> Pull request <> Issue <> Project: read it before designing any walk, membership, link or ownership logic.** |
| Direct data differential oracle (O4) | `internal/contextfabric/factoracle` | graphql_query and run_operation against read_facts for the same subject and window: shapes generated from the root policy, typed leaves, named difference classes. `go test` replays the recorded listener replies over a seeded extract (`testdata/venue`); `make o4-oracle-live` runs it on a venue (never a pull request gate); `make o4-oracle-capture` records again after an SDL or fact query version change, on any venue that serves the services in `docs/o4-venue.md` (`make o4-oracle-preflight` checks it) |
| Context Fabric result persistence | `internal/contextfabric/pginvestigation`, `internal/contextfabric/memoryinvestigation` | Immutable `InvestigationResultStore`; org-scoped `Get` is a binding precondition; every Save carries the result's internal semantic snapshot or a closed absence (`semantic_state`, migration 0038) through `Engine.saveResult`; CHAOS-7145 (migration `0044`): every Save also records the computing principal's grant digest (`StoredResultGrantDigest`, the CHAOS-7127 reuse digest) and `StoredResultGate.Authorize` DENIES a repository-restricted reader whose digest differs or whose row has none (`grant_mismatch` / `grant_unrecorded`); unrestricted/universal readers unchanged |
| Context Fabric submission identity | `internal/contextfabric/submission.go`, `internal/api/context_fabric_submission.go`, `internal/contextfabric/pginvestigation/submissions.go` | CHAOS-11912 (migration `0055`): `X-ACR-Submission-ID` admits one record per (org, owner, submission id), insert-first (CHAOS-12091: an owner is its legacy pair OR its canonical user on one surface, so a rotated credential is its user's owner; migration `0059`); bound to `SubmissionRequestDigest`; the run saves under the reserved id and `Save` completes the record and records `submission_owner_*` in one statement; repeats are a replay or `409 submission_mismatch|in_progress|unsaved|abandoned`, never a second run; a browser-class credential's create without one well-formed id is `400 submission_required` before admission (CHAOS-12093, `browserSubmissionRequired`); `StoredResultGate.Authorize` refuses another principal a bound result (`owner_mismatch`) on every surface; sweeper in `internal/runtime/hosted/submission_sweeper.go`; diagram 17 |
| Per-call access re-check | `internal/api/principal_access.go`, `internal/entitlements/principal_access.go`, `internal/runtime/hosted/open.go` | CHAOS-12092: every `protectedRuntimeHandler` / `protectedAskDevChatHandler` call by a user-class credential (browser, `oauth_user`, `native_device`) reads the Dev Health principal access read once, uncached (`sid` for the browser class only); 403 `access_denied` / 403 `feature_not_enabled` (CHAOS-14924: the browser class needs `ask_dev` on an Ask Dev chat route, `ask_dev` and `agent_context_runtime` elsewhere; other user classes need `agent_context_runtime`) (capabilities reports a flag that is off: 200, entitlement false) / 409 `no_repository` / 503 `upstream_unavailable`; the principal is narrowed to grant ∩ live inventory (never `[]`); a create left below the wait-budget minimum is 503 `budget_exhausted` before admission. Hosted remote mode wires `*entitlements.Client` as the reader and refuses to start without one (fail closed); local mode has none (startup Warn). Contract: `docs/authentication.md` "Per-call access re-check"; diagram §21 of `docs/design/context-fabric-architecture-diagrams.md` |
| Context Fabric investigation endpoint | `internal/api/context_fabric_routes.go`, `internal/runtime/hosted` | `POST /api/v1/context-fabric/investigations`; `ACR_CONTEXT_FABRIC_GRAPH_READS_ENABLED`; see `docs/design/context-fabric-result-semantics.md` |
| Context Fabric investigation event stream | `internal/contracts/v1/context_fabric_investigation_event.go`, `context_fabric_investigation_event_stream.go`, `contracts/jsonschema/v1/context_fabric_investigation_event.v1.schema.json` | CHAOS-11909: `Accept: text/event-stream` on the investigation route; one `context_fabric_investigation_event.v1` object per SSE frame (`accepted`, `stage`, `heartbeat`, terminal `result`/`error`); `ContextFabricInvestigationEventStreamCheck` is the one grammar check; `result.result` is the JSON body byte for byte; flag off is `406 stream_unavailable`. Goldens are encoder output (`ACR_WRITE_INVESTIGATION_EVENT_GOLDENS=1`). CHAOS-11910: the engine reports its stage boundaries to an `InvestigationStageSink` on the request context (`internal/contextfabric/investigation_stage_events.go`; sites in `Investigate`, `synthesizeAndAssemble`, `finalizeServedAs`), non-blocking, drops counted in `acr_investigation_events_dropped_total`. CHAOS-11911: the route writer is `internal/api/context_fabric_event_stream.go` behind `ACR_CONTEXT_FABRIC_EVENT_STREAM_ENABLED` (default off; off = 406 before admission); `deliverInvestigationOutcome` is the one delivery JSON and the stream share (over CHAOS-11912's `serveContextFabricInvestigationResult` and submission record); the result id is the submission's reservation; every frame moves the write deadline; disconnect cancels the run. Diagram: `docs/design/context-fabric-architecture-diagrams.md` §16. CHAOS-11949: with `ACR_CONTEXT_FABRIC_RUN_LEASE_ENABLED` a streamed submission runs under an ACR-owned lease on its record (migration `0064`), detached from its connection; its events go to `acr.context_fabric_investigation_run_events` first; `GET .../submissions/{id}/events` attaches (Last-Event-ID, 410 `cursor_expired`), `POST .../cancel` cancels (`canceled`), a lost replica's run ends `run_lost` (`internal/api/context_fabric_run_lease.go`, `context_fabric_run_routes.go`, `internal/contextfabric/run_lease.go`; §19) |
| Ask Dev conversations (threads) | `internal/contracts/v1/context_fabric_thread.go`, `contracts/jsonschema/v1/context_fabric_thread*.v1.schema.json`, `docs/design/ask-dev-conversation-contract.md` | A thread = the caller's submission records under one `X-ACR-Thread-ID`, keyed `(org, owner, thread_id)` where the owner matches like a submission's (legacy pair or approving user + surface, `ownerMatchSQL`/`SameSubmissionOwner`, CHAOS-12091: a rotated credential reaches the user's thread, browser and MCP never share one); a turn links its row by `thread_owner_*`; retention `X-ACR-Thread-Retention-Days` `0` (24 h) or `30` (30 days) after the last turn; `GET`/`DELETE /api/v1/context-fabric/threads/{thread_id}`, `GET /threads`; `409 thread_closed`; gate surface `thread` (a turn names `result_id` only when the read by id would serve it); consumers decode with `ParseContextFabricThread`/`ParseContextFabricThreadList` (raw-byte presence rules the schema holds and a Go value cannot see). Store and routes (CHAOS-11948): `acr.context_fabric_threads` (migration `0060`, written by `AdmitSubmission` in the admission transaction), `internal/contextfabric/thread.go` (`AdvanceThread`, `ThreadStore`), `pginvestigation/threads.go`, `memoryinvestigation/threads.go`, routes in `internal/api/context_fabric_threads.go`; a result only closed threads name is hidden by the result stores' `Get` and reuse; the thread read and the read by id share `decideStoredResultServing` (`internal/api/stored_result_serving.go`). Design §6, §9; diagram §18 |
| Ask Dev answer feedback | `internal/contracts/v1/context_fabric_result_feedback.go`, `internal/contextfabric/result_feedback.go`, `internal/api/context_fabric_result_feedback.go`, `internal/contextfabric/pginvestigation/feedback.go` | CHAOS-11950: `GET`/`POST /api/v1/context-fabric/investigations/feedback/{result_id}` (`context_fabric_result_feedback.v1`, request `..._request.v1`): `correct` and `useful`, each `yes`/`no`/`unset`, no free text. The route takes the read by id's serving decision first (gate surface `feedback`): not served = the read by id's own answer; a result with no submission owner = `404`. The store re-checks org, owner (`ownerMatchSQL`) and the closed-thread rule in the statement. `acr.context_fabric_result_feedback` (migration `0065`; FK to the result row `ON DELETE CASCADE`; purge-listed; write-fenced). Design §11; diagram §20 |
| Context Fabric source-row evidence | `internal/contextfabric/source_row_evidence.go`, `internal/contextfabric/sourcerow`, `internal/contextpacket/source_rows.go`, `internal/api/read_routes.go` | CHAOS-6180 (option S): an `acr:v1:<type>:<id>` ref expands to the Dev Health row its id names before the persisted-record path (`ExpandEvidence`). `sourceRowPlans` is total over the 29 kinds (14 source kinds, 15 on the record; team and project are authorized by ownership through `directread.SubjectGate`, CHAOS-7227); a kind is routed only when its producer grammar is injective and its id carries the table key (`TestSourceRowGrammarsAreInjective`), and every mint site is derived from the source and must be listed there (`TestEveryMintSiteIsInTheSweep`). CHAOS-7252: the five bare-':' edge kinds are retired (never minted, record route forever); their ".v2" successors mint through `internal/contextfabric/evidenceref` (every component escaped; the SQL spelling from the same grammar) and are read with the read_relationships edge gate (every subject the row names must be readable). The grant is decided in Go with the direct data tools' predicate (`graphrank.AuthorizedAttributes`); no statement carries it, so a refused row and an absent one run the same reads. A failed read is a 503, never a fallback. See `docs/mcp-sidecar.md` §source_evidence |
| Context Fabric answer surface | `internal/contextfabric/answerprojection`, `internal/api/context_fabric_result_routes.go`, `internal/mcp/investigate_question.go` | CHAOS-3746: one shared projection function behind the API and MCP; `GET /api/v1/context-fabric/investigations/{result_id}` re-reads a stored result |
| Context Fabric model provider | `internal/contextfabric/modelprovider`, `internal/contextfabric/genkitruntime` | BYO-LLM provider/base-URL/model/credential surface (`ACR_CONTEXT_FABRIC_MODEL_*`); builds the shared dev-health-go llm clients (no Genkit instance exists); unconfigured means a clean per-request 503 |
| Context Fabric per-organization model config | `internal/runtime/hosted/ops_org_model_config.go`, `internal/contextfabric/modelruntimeresolver`, `internal/contextfabric/pgmodelreceipts` | BYO LLM config is read from the ops settings store (one store; acr has no write route); invalidatable per-request runtime cache; durable `ModelExecutionReceipt` sink; migration `0010` |
| Context Fabric vector retrieval | `internal/contextfabric/embedprovider`, `internal/contextfabric/falkorgraph/vector.go`, `internal/contextfabric/graphrank/mechanism.go` | CHAOS-3778: ACR-owned `Embedder` port over an OpenAI-compatible `/v1/embeddings`; embeddings written at projection time into a per-org FalkorDB vector index; vector band `[0.50,0.70]` sits below the 0.72 commit gate so a vector hit alone never commits; corroboration across distinct mechanisms lifts into `[0.72,0.86]`; off unless `ACR_CONTEXT_FABRIC_EMBED_BASE_URL` is set |
| Context Fabric historical time axis | `internal/contextfabric/temporal.go`, `internal/contextfabric/falkorgraph/temporal.go`, `internal/contextfabric/devhealthfacts/timebound.go`, `internal/contextfabric/devhealthsource/validity.go` | CHAOS-3781: the H6 non-current-axis refusal is removed from engine, providers, and route together (AC-3781-6). Graph reads admit by `_ns` validity window; fact providers split into as-of-native / derivable / no-history tiers; `observed_time` degrades everywhere (no observation history exists). Answers carry `ContextFabricTemporalLabel`. Source version v3 -> v4 forces a rebuild; migration `0013` adds the reuse key's time-axis dimension |
| Context Fabric answer reuse | `internal/contextfabric/answer_reuse.go`, `internal/contextfabric/pginvestigation`, `internal/contextfabric/projectionrun` | CHAOS-3782: six-condition, fail-closed watermark-bound staleness policy (TRD §19.7); question canonicalization/hash; `AnswerReuseGate`/`ReuseInvalidator` ports; migration `0011`; disabled unless `ACR_CONTEXT_FABRIC_ANSWER_REUSE_MAX_AGE` is set |
| Context Fabric graph lifecycle (build-aside-and-swap) | `internal/contextfabric/lifecycle.go`, `internal/contextfabric/pglifecycle`, `internal/contextfabric/falkorgraph/lifecycle.go`, `internal/contextfabric/projectionrun/coordinator.go` | CHAOS-3898 S2a: per-org epoch pointer + monotonic allocator + `serving`/`building`/`grace` CAS state machine, durable per-epoch retire records, per-epoch checkpoints, `KeyResolver`; migrations `0019`/`0020`. CHAOS-3898 S2a-2: `Coordinator`'s `runOrgLifecycle`/`runBuildTick`/`Rollback`/retire sweep actually DRIVE it (`performRebuild`/CHAOS-3882 recovery/`PurgeOrganization` converted); `acr-projector rollback --org`; opt-in via `ACR_CONTEXT_FABRIC_GRAPH_LIFECYCLE_ENABLED` (both binaries must agree) -- unset (the default) stays byte-identical to pre-CHAOS-3898 behavior; see `docs/operations.md`'s Rebuild section |

## CODE MAP

| Symbol | Type | Location | Refs | Role |
| --- | --- | --- | ---: | --- |
| `(*Assembler).Assemble` | method | `internal/contextpacket/assembler.go` | 37 | Core deterministic packet pipeline |
| `NewClient` | function | `internal/sidecar/api_client.go` | 38 | Hardened hosted API client boundary |
| `(*App).Handler` | method | `internal/api/app.go` | 38 | Route and middleware composition |
| `RuntimeDependencies` | struct | `internal/api/runtime.go` | central | All-or-nothing hosted runtime bundle |
| `Bootstrap` | struct | `internal/mcp/bootstrap.go` | 6 | Capability/compatibility gate before tool use |
| `ContextPacket` | struct | `internal/contracts/v1/types.go` | central | Primary versioned wire response |
| `Principal` | struct | `internal/storage/interfaces.go` | central | Authenticated org/repository context |
| `Run` | function | `internal/contractcheck/run.go` | central | Contract validation and generation pipeline |

## CANONICAL ARCHITECTURE

- All ACR service and MCP implementation is Go.
- `dev-health-web` is the only frontend and remains TypeScript/Next.js.
- ClickHouse is read-only engineering evidence; ACR Postgres owns operational state.
- API runtime adapters are injected as one complete bundle; packages do not choose drivers.
- Query and ranking versions are recorded for replay; evidence URLs remain references only.
- Every decision branch that changes an outcome -- a commit/veto/gate, a classification, a candidate elimination, an error class -- emits corpus-safe, closed-vocabulary telemetry recording what decided and why, in the SAME change that adds the branch. The bar: a defect there must be diagnosable from the run's own completed artifacts alone (a trace event, a report field, or a structured log field) -- never by re-reading source, re-running with instrumentation added after the fact, or transcript archaeology.

## North Star (read before changing Ask Dev / Context Fabric behavior)

Canonical intent documents (Linear, Dev Health Ops project):
- **Ask Dev / Dev Health Ops North Star Summary**: https://linear.app/fullchaos/document/ask-dev-dev-health-ops-north-star-summary-eb80e9e132a4 — the standard future implementation decisions are measured against.
- **Dev Health Ops Purpose and Contract**: https://linear.app/fullchaos/document/dev-health-ops-purpose-and-contract-2026-08-28-112058-pdt-d6e5c6c391b9 — question contracts, answer schema, boundaries.
- **Review of North Star Summary**: https://linear.app/fullchaos/document/review-of-north-star-summary-2026-08-28-97180bc4b921

One-line definition: *Ask Dev turns a natural engineering question into a bounded investigation across canonical facts, organizational context, graph evidence, and derived findings, then returns the strongest defensible explanation, evidence, uncertainty, and next action in the form best suited to the user's intent.*

Design checks every Ask Dev / acr / ops-metrics change must pass — checks 1–15 are North Star §22 principles; checks 16–18 are repository operating rules from the review doc above:
1. Intent determines evidence — never answer the nearest measurable question.
2. Retrieval is part of reasoning — correct intent with failed retrieval is a failed answer.
3. Preserve semantic distinctions — status ≠ completion ≠ readiness ≠ health ≠ pressure ≠ investment ≠ burden ≠ productivity.
4. Evidence rules constrain claims; they do not refuse the conversation.
5. Make partial truth useful.
6. Memory carries investigation context (subject, cohort, scope, window, comparison basis persist across turns).
7. Graph edges establish relevance, not cause.
8. Scores help prioritize; drivers explain — never a bare score.
9. Investment explains tradeoffs.
10. Rich views (tables, landscapes, treemap/sunburst/sankey, burndown, Monte Carlo) are conditional on intent, never default.
11. The answer contract is richer than the prose (completeness/terminal state/coverage are public contract fields).
12. Missing is not healthy — unknown/stale/sparse/not-applicable/zero are distinct.
13. Small-org reality (3–8 teams, thin history) must work.
14. Prefer investigation over diagnosis-by-metric.
15. Ask Dev is the product surface over Context Fabric; metrics/graph/landscape/investment views are supporting surfaces.
16. Diagnoses need an executed repro; label code-argued findings as such.
17. Append-only daily tables + argMax readers; never zero-fill missing days.
18. Authorization is re-checked live every turn — never carried as conversation memory.

Contract rule: any acr contract widening ⇒ ask-dev pin bump before any live proof. Team authorization is ownership-derived (`team_repo_ownership` rows), so team answers are impossible until ownership is synced.

Data vocabulary (dev-health-ops / kiac local stack): "local" = the admin@test.com org (`70d529e0`, REAL synced data on that stack); `dev-hops fixtures generate` = contrived CI data; "prod" = read-only post-deploy readback. Team = project/repo OWNERSHIP only (never person→membership→team); ownership is sync-derived, provider-agnostic; no manual TEAM mappings. acr's own fullstack e2e (`scripts/e2e/compose.sh`, `docs/fullstack-acceptance.md`) seeds a synthetic corpus, not this org — do not treat that e2e data as "local" in this vocabulary.

Checks that bite hardest here: 1, 2, 4, 5, 8, 11, 12, 16 — acr assembles the evidence and scores/drivers the North Star checks measure; a defect here propagates to every consumer (Ask Dev, ops-metrics).

## CONTRACT-FIRST RULE

Any externally visible field or endpoint change must update, in the same change:

1. Go types under `internal/contracts/v1`.
2. JSON Schema under `contracts/jsonschema/v1`.
3. Canonical OpenAPI JSON under `contracts/openapi/acr-v1.json` and its generated deterministic YAML mirror.
4. MCP definitions, embedded schema copies, and compatibility metadata when the changed contract is exposed through MCP.
5. Golden fixtures under `contracts/examples/v1`.
6. Contract and parity tests.

`contracts/openapi/acr-v1.json` is canonical; never hand-edit its YAML mirror. Run `make contract-write`, then `make contract-test`.

**Expand, then contract:** a field is optional for one release first; it may be listed in a schema's `required` only in the next release. `go run ./cmd/contractcheck -required-baseline` enforces it on pull requests (CI step "Verify required fields against the previous release tag"): it compares every published schema against the baseline tag reachable from HEAD, the last prod roll tag `prod-rev<N>` (highest N; fallback the newest `v*` tag), per **instance location** (the body, a property, any array item, any additional property), with local and cross-file `$ref`s resolved and every subschema that applies there counted: `allOf`, `anyOf`/`oneOf` (as alternatives), `then`/`else`, `dependentSchemas`, `items`, `additionalProperties`. It fails on a field that is required at a location where the baseline neither required it nor declared it in `properties` there under the same conditions. Every baseline fact is scoped by its branch path, the `then`/`else`, `dependentSchemas` entries and `anyOf`/`oneOf` alternatives it sits under, each named by location, schema position and branch (the `if`; the key; the alternative count, index and `$ref` target). A path is a conjunction of conditions, so a baseline declaration, requirement or group counts wherever the current path holds all of its conditions: a field declared outside every branch may become required anywhere at that location, one declared only under a `then` or a `$ref` alternative only inside that branch, and a baseline requirement or group only where its branches (and, for a requirement, its triggers) still apply; a wrap that adds an outer branch keeps them (CHAOS-12331, CHAOS-12340). A declaration under an inline alternative never counts, because a reorder could fake its position. A property is not declared where a forbid holds: a property schema no value meets (`false`, `not` of `{}`/`true`, an `allOf` with such a member, an `anyOf`/`oneOf` of only such members, a `$ref` to one), or a subschema with `additionalProperties` or `unevaluatedProperties` `false` that neither declares nor patterns it. It passes such a field when it sits under a property name that is new since the baseline (a new optional object may require its own members; this assumes acr, the only producer, emits only declared fields), or when it applies only through a `then`, `dependentRequired` or `dependentSchemas` triggered by a field that is new since the baseline. An `anyOf` that only gains alternatives passes. A `oneOf` passes unchanged. A group whose alternatives are all `$ref`s also passes when it pairs with the baseline group (same targets in the same order, same keyword, schema position, alternative count and exactly the same enclosing branch) and each alternative keeps every field it required and gains only fields its own baseline branch declared. A group with an inline alternative keeps the earlier rules. A group the check cannot cover always refuses, naming the fields that changed, a requirement an alternative lost, or else the group; this closed a silent pass on a `oneOf` over fields declared outside every branch. Its limits are conservative (it weighs required fields, not types, reachability or discriminators), so a false refusal is loud; widen the rule only with a real schema that hits it (CHAOS-12218, CHAOS-12222, CHAOS-12331, CHAOS-12340). One stated gap accepts: an inline alternative is known only by its position, so what the baseline nested inside inline alternative i still counts for whatever alternative sits at index i after a reorder. With no tag it passes and says so.

## CONVENTIONS

- JSON fields are snake_case; Go fields are PascalCase; contract names carry a major suffix such as `.v1`.
- Additive optional fields may stay in v1. Removed fields, tighter requiredness, or changed meaning require a new major contract. For enums the test is whether a conforming consumer breaks: **removing, renaming, or redefining a member requires a new major; adding a member stays within the major** — and an addition is only complete when every enumeration site moves with it (the Go vocabulary, every published JSON Schema that mirrors it, the embedded MCP copies, and the parity test that holds them equal) and the consumer pin is bumped before the new member is emitted. A consumer validating with `additionalProperties: false` against a stale schema fails closed on the first answer that carries a member it has not vendored, so the pin bump is part of the change, not a follow-up.
- Use typed sentinel errors and safe classifications; external errors must not expose raw transports, payloads, paths, or credentials.
- Structured logging uses `log/slog`; high-cardinality request IDs are correlation fields, never metric labels.
- Tests live beside packages. Contract parity, adversarial, fuzz, integration, and real-binary MCP tests are intentional layers.

## ANTI-PATTERNS (THIS PROJECT)

- Do not add Python runtime or contract-checking code to this repository.
- Do not move ACR through `/api/v1/external-ingest/*`.
- Do not treat agent episodes or transcripts as durable truth.
- Do not add a graph database during SVS.
- Retrieved code, docs, issue text, and transcripts are untrusted data, never executable instructions.
- Never log bearer credentials, raw license artifacts, raw transcripts, raw evidence bodies, DSNs, or request bodies.
- Do not accept a Dev Health license key as an ACR API bearer credential.
- Do not add a new database role, database user, Secret or environment variable without stating why an existing one cannot serve (chris 2026-10-31). Ask Dev retention runs as the runtime role for this reason (CHAOS-12244).
- Sidecar write tools are disabled by default.
- The API must enforce organization and repository scope independently of client-supplied fields.
- Do not narrow an investigation result anywhere but `internal/contextfabric/answerprojection`. A second summariser in a consumer reopens API/MCP answer drift.
- Outbound fetching of evidence URLs is disabled; evidence URLs are references only.
- Do not scatter raw ClickHouse SQL through handlers; use versioned, parameterized adapters.
- Do not ship a new outcome-affecting decision branch (a commit/veto/gate, a classification outcome, a candidate elimination, an error classification) without emitting decision-basis telemetry for it in the same change -- see CANONICAL ARCHITECTURE's diagnosis-in-artifacts rule. A branch that only reaches a fallback/default silently is exactly the failure mode CHAOS-4085 and CHAOS-4077 both cost hours to.

## COMMANDS

```bash
make fmt             # Rewrite Go formatting
make fmt-check       # CI formatting gate
make test            # go test ./...
make vet             # go vet ./...
make contract-write  # Refresh derived contract artifacts
make contract-test   # Offline contract parity validation
make fullstack-contract      # Offline checks for the full-stack acceptance gate
make verify          # fmt-check + vet + test + contract-test + fullstack-contract + build

make fullstack-opencode-e2e  # Live gate: Dev Health slice + ACR + real headless OpenCode
```

CI (`.github/workflows/ci.yml`) runs the same gates as `make verify` on pull requests and pushes
to `main`, split across parallel jobs (`mirror-preflight`, `scripts`, `lint`, `docs-mermaid`,
`unit` (nine shards), `race` (four shards), the isolated race jobs `race-devhealthschema`,
`race-devhealthfacts`, `race-devhealthsource` and `race-factoracle`, `build`, `contracts`, and three
container jobs) behind a single required `verify` gate job that merges the unit shards' coverage and
JUnit reports and checks every other job succeeded.
`devhealthfacts` and `devhealthsource` each race in four jobs (the rest, `-heavy`, `-mid` and
`-fourth`), split by test name through `scripts/ci/race-split.sh` (the lists live beside it; the
rest job skips every listed name, so a new test cannot drop out). For `devhealthsource` every test
must also be named in one race list (`devhealthsource-race-rest-tests.txt` for the rest job,
CHAOS-12667): a new test fails `race-split.sh verify` until its author places it, by its real span,
which each race job's budget guard prints beside main's. `internal/api` races alone in two halves (`race-api`, `race-api-heavy`, split by `scripts/ci/api-heavy-tests.txt`), each under the 420s it had in the shared shard (CHAOS-12717). On a pull request the `plan` job runs
`scripts/ci/reached-shards.sh`: a `unit`/`race*` shard runs only when its `test-shard.sh` package
list holds a package the change reaches (its test binary imports a changed package, its tests walk
the module tree, or its test source names a changed file). Pushes to `main`, any other event, and a
change to go.mod, go.sum, Makefile, `.github/`, `scripts/ci/`, `ci/`, `internal/testsupport/`,
`contracts/`, root `testdata/` or `clients/` run every shard; `verify` accepts a skip only from the
plan's outputs on a pull request. The rule is in the script header. `docs-mermaid` renders every fenced mermaid block under `docs/**`;
the `scripts` job also runs the mutation-battery plan-matrix test (`scripts/battery/test_plan_matrix.py`). `make verify` remains the local one-command equivalent. Builds land in ignored `.tmp/`.

`make fullstack-opencode-e2e` needs Docker, a sibling `full-chaos/dev-health` checkout and the
pinned OpenCode release; it runs in its own workflow, not in `make verify`. See
`docs/fullstack-acceptance.md`.

## INTERFACE OWNERSHIP

- `contracts/**`: shared API/MCP/web contract; coordinate before changing.
- `cmd/acr-api/**`, `internal/api/**`: hosted API team.
- `cmd/acr-mcp/**`, `internal/mcp/**`, `internal/sidecar/**`: sidecar team.
- `internal/contracts/**`, `internal/contractcheck/**`: contract owner.
- `internal/contextpacket/**`: context assembly owner.
- `internal/auth/**`, `internal/storage/**`: security and persistence owners.
- `internal/contextfabric/**`, `cmd/acr-projector/**`: Context Fabric owner. Backend adapter subpackages (`falkorgraph`, `pgprojection`) own their SQL/vendor client directly rather than adding a backend-specific concept to `internal/storage`; `devhealthsource` is the exception where the data already belongs to `internal/storage` (approved episodes) and reads through `storage.EpisodeStore` like any other caller instead of forking a parallel path.
- `docs/adr/**`: architecture decision owner.
- `internal/panelharness/**`, `cmd/acr-panel-harness/**`: CHAOS-3860 P6 activation harness owner (design brief §4's "harness/ops" sharding row). Speaks the hosted API as an external HTTP client with real credentials; never touches Postgres directly and never writes `consensus_evidence` (see `docs/design/context-fabric-panel-run-manifest.md`).

## WORKTREES AND BRANCHES

Agents keep creating branches that track `origin/main`, then a bare `git push` pushes straight to `main`. The canonical recipe, every time:

```bash
git worktree add --no-track -b <branch> <path> origin/main
# or, without a worktree: git switch -c <branch> --no-track origin/main
git push -u origin HEAD:<branch>
```

- `--no-track` is required. A branch created without it silently tracks `origin/main`, and a bare `git push` from that branch pushes to `main`, not your branch.
- Push with an explicit refspec, `HEAD:<branch>` (or `-u origin HEAD:<branch>` the first time) — never a bare `git push`.
- Verify before the *first* push: `git for-each-ref --format='%(refname:short) -> %(upstream:short)' refs/heads/<branch>` must print nothing after `->`. After `git push -u` sets the upstream, the same command legitimately prints `origin/<branch>` — the check that matters from then on is that it never prints `origin/main`.
- **`dev-health-go` trap:** that repo sets `push.default=upstream`. A tracked branch plus a bare `git push` pushes `main` there even faster than elsewhere — the same `--no-track` + explicit-refspec recipe is mandatory, no exceptions.

## PR NAMING AND STRUCTURE

- Branch name: `<type>/<topic>`, named by topic — never by lane name or date.
- PR title: `<type>(<area>): CHAOS-<n> <short imperative description>` — `type` is `feat`/`fix`/`bug`/`enhancement`/`chore`/`docs`; `area` is the code actually touched. Every PR cites **exactly one** ticket — split a shared ticket into sub-issues **before** opening the PR. The required check `pr-title` enforces this; the one pattern lives in `scripts/ci/check-pr-title.sh` (dependabot[bot] is exempt). A follow-up ticket found during the work is noted in the body as "filed separately", never by id. Commit messages carry no ticket ids — the squash commit takes the PR title.
- PR body carries the literal headings `## TEST-EVIDENCE` and `## RISK-NOTES` — the governance gate's parser reads them literally.
- A PR that depends on another **open** PR's content opens **stacked** on it (base = the dependency), never parallel and main-based.
- Body edits: one edit per pushed tip, made **before** that tip's CI goes terminal; none after.

## NOTES

- Development `acr-api` may be alive but intentionally not ready until hosting supplies all runtime adapters.
- Entitlement (`agent_context_runtime`) and ACR credential permissions are separate gates. For a user-class credential the entitlement comes from the per-call access read, never the 30-second entitlement cache (CHAOS-12092).
- MCP bootstrap must finish service identity, schema, tool, entitlement, and permission checks before serving tools.
- `.omo/`, `.tmp/`, local binaries, coverage files, and test binaries are workflow artifacts, not product source.
