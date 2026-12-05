# Context Fabric architecture diagrams

Mermaid diagrams covering the question-answering pipeline, the
candidate-pool mechanism that hid the subject-pool reachability fix, the subject/graph entity
tree (§3), the fact data model, the two-turn trial harness's measurement
fields, and the N-turn confirmation-carry class. Built
against live code (`codegraph_explore`, file:line cited
throughout) and the live kiac trial graph (`kubectl exec ... redis-cli
GRAPH.QUERY`, counts only, org `70d529e0-3c06-4597-8480-794fd02328b6`,
graph key `acr-cf-fa7030e2106de7411bfbf8ebce74c620-e2`).

Why this page exists (chris, 2026-08-26): a same-day incident
would have been caught immediately by a diagram that drew the candidate-pool
vs. offer-only-pool split. Before this page, `acr/docs` had four mermaid
blocks total and none of them drew that split.

**Legend (node classes, used across the flowchart/state diagrams; the §6
sequence diagram uses plain notes instead, per mermaid's own sequence
syntax):**
- `defect` / `gap` (amber): a known, currently open gap or in-flight fix.
- `fixed` / `terminal` (green): a shipped, ratified behavior.
- `refuse` (red): a broken or refusing branch.
- dashed edges: skipped/discarded path, shown for context only.

## How to read these / update rule

Each diagram is paired with a one-paragraph legend and file:line anchors to
the code it depicts. Anchors are read-time citations, not links — the repo
has no stable line-anchor URL scheme, so re-run `codegraph explore` on the
named symbol if a line has moved.

**Standing rule (chris, 2026-08-26 17:55): any PR touching `graphrank`,
fact planning (`fact_planner.go`, `fact_registry.go`, `fact_scope.go`),
`devhealthfacts`, or `internal/contracts/v1` MUST update the affected
diagram in the same PR.** A diagram that silently drifts from the code it
claims to depict is worse than no diagram.

**Related (2026-08-28):** cohort/team subject resolution — the full subject
model, the corrected team-authorization and cohort-retrieval root causes, the
cohort ranking + drivers + Rows pipeline, and the score formula for the subject-model and cohort-answer design
— is covered in
[context-fabric-subject-model-and-cohort-answers.md](context-fabric-subject-model-and-cohort-answers.md),
not repeated here.

**Related (2026-09-04):** what was built on the intent engine since 2026-09-01
and why — seam status S1 through S7c, the decisions taken after the design of
record's D5 (chain-identity containment, the grouped-budget descope, the
requirement rows and their refinements, the provider shape disclosure), the
known-holes list written for an external reviewer, and the build ledger — is
covered in
[context-fabric-intent-engine-build-state.md](context-fabric-intent-engine-build-state.md).
That page carries its own flow diagram of planning to facts to outcome row to
completeness to serve, showing the four reducing sites and the `finalizeServed`
choke point; the diagrams here are not duplicated there.

---

## 1 — Question flow end-to-end

```mermaid
flowchart TD
  ASKDEV["Ask Dev UI<br/>StructureNeedsPanel.tsx (ask-dev repo)<br/>renders kind/anchor/handle/window/candidate offers"] --> API["POST /api/v1/context-fabric/investigations<br/>internal/api/context_fabric_routes.go"]
  API --> ENGINE["Engine.Investigate<br/>engine.go:435"]
  ENGINE --> REUSEGATE{"answer-reuse bypass<br/>reuseBypassReason (answer_reuse.go)<br/>runs BEFORE Interpret -- that ordering<br/>IS AC-3782-1's zero-model-call guarantee"}
  REUSEGATE -->|"bypass: this turn confirmed structure,<br/>named a prior-subject receipt, or names<br/>ANY prior result the carries can walk<br/>(keyed on carryReferencedResultIDs --<br/>the carries' own seed population, so the<br/>two cannot drift). Reason counted on<br/>cf answer reuse bypass"| INTERP
  REUSEGATE -->|"no bypass: tryReuse.<br/>a HIT RETURNS TO THE CALLER here --<br/>zero model calls, and before every<br/>carry below, which is why a carriable<br/>turn must never reach this arm.<br/>A miss falls through"| INTERP
  INTERP["Interpret (model call)<br/>RuntimeQuestionInterpreter.Interpret<br/>model_runtime.go:510"]
  INTERP --> READFB{"read fallback, the model-planned-reads change<br/>decideReadFallback (read_fallback_engine.go)<br/>F1: a ranking family asked for a judgment<br/>its attention measure cannot serve<br/>F3: a listed kind no capability serves<br/>for the member kind<br/>switch ON: one plan_reads model call,<br/>plan validated by ValidateReadPlan"}
  READFB -->|"applied: the planner's kinds widen the plan LAST,<br/>answer_plan.fallback, the service sentence,<br/>saved never reusable"| PLANSTAGE["<b>PlanAnswer</b> -- deterministic, NO model call<br/>chaos4636_answer_plan.go (the grouped-cohort budget work / S5)<br/>family definition x interpretation x budget<br/>-> AnswerPlan (persisted on the result)"]
  READFB -->|"not_applicable / suppressed_flag_off /<br/>planner_failed / plan_invalid:<br/>the family plan, unchanged"| PLANSTAGE
  PLANSTAGE --> PLANCARRY{"plan carry, ONE hop<br/>resolveCarriedPlan (chaos4636_plan_carry.go)<br/>-- ONLY when this turn resolved no family<br/>carries family / group kind / narrowing basis<br/><b>NEVER the member list</b> (check 18)"}
  PLANCARRY --> STRUCT
  STRUCT["structure needs: kind / anchor / handle / window<br/>composeEffectiveWindow (window.go)<br/>canonicalizeStructure (chaos3900)"]
  STRUCT --> CARRY{"the same-conversation evidence-window carry change same-conversation<br/>window carry<br/>resolveCarriedWindow<br/>(chaos4360_carry.go)<br/>-- ONLY when effectiveWindow<br/>would be inferred_default"}
  CARRY -->|"hit: nearest chain confirmation<br/>found (bounded walk,<br/>the graph-lifecycle design taint gate applied)<br/>effectiveWindow REPLACED,<br/>Source=carried disclosed on<br/>ConfirmedStructure -- never<br/>re-accepts a receipt, the<br/>IsStructureSuperseded guard<br/>is untouched"| KINDCARRY
  CARRY -->|"miss: no reference / unloadable /<br/>stale_graph_epoch / no_confirmed_window /<br/>depth_exceeded"| KINDCARRY
  KINDCARRY{"same-conversation expected_kind carry<br/>resolveCarriedKind (structure_axis_carry.go)<br/>-- ONLY when this turn states no kind of its own,<br/>by RECEIPT or EXPLICITLY (any number of<br/>expected_kinds values blocks it);<br/>receipt/carried sources ONLY.<br/>Runs whether or not the window carried:<br/>the two axes are independent and<br/>neither may suppress the other"}
  KINDCARRY -->|"hit: effectiveConfirmedKind feeds<br/>ResolveSubjects' *ConfirmedExpectedKind<br/>(pool filter, and through it the kind<br/>offer's own cardinality suppression),<br/>Source=carried disclosed on EVERY result<br/>shape, the save-time supersession veto<br/>terminal included.<br/>A kind stated THIS turn always wins"| WGATE
  KINDCARRY -->|"miss: no reference / unloadable /<br/>stale_graph_epoch / no_confirmed_kind /<br/>depth_exceeded / conflicting_kinds"| WGATE
  WGATE{"class-default window gate<br/>WindowCanonicalizationGatedClassDefault<br/>the inferred-window gate and turn-1 offers change"}
  WGATE -->|"regime A: inferred_default"| GATED["gatedOfferMaterial<br/>chaos4234_offers_only.go"]
  GATED --> OFFRES["graph.ResolveSubjects(WithOffersOnlyResolution)<br/>same pool mechanism as regime B,<br/>commit-bearing output DISCARDED"]
  OFFRES --> CLSGATE{"GateOffersByFamily<br/>family ApplicableAxes gate, the family-gate planning change<br/>(subsumes the family ApplicableAxes gate)<br/>chaos4579_cohort_structure_gate.go"}
  CLSGATE -->|"family=discovered_cohort_ranking:<br/>only window applicable -> drop kind/anchor/handle/candidate<br/>rows AND their options together"| WDEC
  CLSGATE -->|"family=subject_investigation / explicit_comparison / unclassified:<br/>no axis restricted -> pass through,<br/>standing zero-candidates ruling unchanged"| WDEC
  WDEC{"decideInferredWindowGate (window.go)<br/>line contextfabric.inferred_window_gate"}
  WDEC -->|"gated: offers_unavailable /<br/>period_shape / offers_beyond_window"| WOFFER
  WDEC -->|"answered: window_only -- decisive path on the<br/>inferred window (provenance kept inferred_default),<br/>window offer + window-only structure_needs beside the answer"| RESOLVE
  WOFFER["windowConfirmationRequiredResult<br/>status=clarification_required, SubjectResolution EMPTY<br/>kind/handle/candidate offers minted BESIDE window offer"]
  WGATE -->|"regime B: explicit / confirmed window"| RESOLVE["graphrank.ResolveSubjects<br/>ResolveDeps: Search / SearchQuestion / SearchKind /<br/>AliasLookup + the kind-scoped coverage-floor change coverage floor<br/>(see diagram 2)"]
  RESOLVE --> POOL["candidate pool split:<br/>pool (commit-eligible) vs offerOnlyPool<br/>-- see diagram 2 for why this matters"]
  POOL --> GATE1["ResolveFromMergedCandidatesWithGateAndBasis<br/>resolution.go:401 -- corroboration -> ranked_cut -> commit decision"]
  GATE1 --> TEAMANCHOR{"scope anchor is a team,<br/>zero committed, candidates exist?<br/>uncommitted_team_anchor.go"}
  TEAMANCHOR -->|"yes: terminal BEFORE DiscoverContext,<br/>clarification_required naming the candidates<br/>(cues: kind on a cross-kind label, provider on a same-label collision,<br/>shortest unique id suffix, then a numbered ordinal), no cohort"| STATUS
  TEAMANCHOR -->|"no"| DISCOVER
  DISCOVER["DiscoverContext<br/>cohort + structure offers, falkorgraph/reader.go"]
  DISCOVER --> SCOPE["FactReadScopeResolver<br/>fact_scope.go -- the unreachable-fact-family disclosure change, activated<br/>project/team origin -> activity-proxy / attributed-team expansion"]
  SCOPE --> PLAN["planFactReads<br/>fact_planner.go:183 -- per-capability<br/>SupportedSubjectKinds partition: prune / narrow / run"]
  PLAN -->|"no supported subject, no scope gap"| PRUNE["pruned (coverage detail code fact_pruned)<br/>proof of absence"]
  PLAN -->|"no supported subject, scope gap disclosed"| UNEXP["unexpanded (outcome on the coverage detail)<br/>the unreachable-fact-family disclosure change -- honest 'reachable but not read'<br/>NEVER SourcePruned"]
  PLAN -->|"some/all subjects supported"| READ["FactCapabilityRegistry.ReadFacts<br/>fan-out over devhealthfacts providers (ClickHouse)<br/>-- see diagram 4"]

  READ --> ROUTE{"project subject:<br/>does the source carry work_scope_id?<br/>the empty-read availability fixb"}
  ROUTE -->|"YES -- flow / readiness / workload<br/>work_scope_id IS work_items.project_id"| OWN["ProjectIdentityJoinSQL + MatchSQL<br/>match on (projects.id OR projects.project_key)<br/>NO team-ownership hop"]
  ROUTE -->|"NO -- health / investment / landscape<br/>team/repo-scoped by construction"| HOP["ProjectOwnershipJoinSQL<br/>keyed on ProjectOwnershipJoinColumn (project_id)<br/>+ tpo.provider = p.provider<br/>empty ⇒ no_data + teamScopedProjectReason"]
  OWN --> ZERO
  HOP --> ZERO
  ZERO{"rows matched?<br/>timebound.go retentionState<br/>the empty-read availability fix"}
  ZERO -->|"rows > 0"| AVAIL["available<br/>(or truncated / stale)"]
  ZERO -->|"0 rows, current axis"| NODATA["<b>no_data</b> + emptyReadReason<br/>'reached and held no rows'<br/>-- NEVER available (check 12)"]
  ZERO -->|"0 rows, historical axis"| RETAIN["no_data + outOfRetentionReason<br/>'may predate the retained corpus'"]
  AVAIL --> MERGE{"mergeFactProviderResult<br/>does the provider result pass every check?<br/>(state, version, subjects in the set and valid,<br/>per-fact state, evidence)"}
  MERGE -->|"yes"| LEDGER
  MERGE -->|"no -- commits NOTHING from the result"| REFUSED["<b>unavailable</b> + fixed reason, for THIS kind only<br/>the read continues with the next kind<br/>WARN 'context fabric fact result rejected'<br/>rejection_cause = closed vocabulary"]
  REFUSED --> LEDGER
  PRUNE --> LEDGER
  UNEXP --> LEDGER
  NODATA --> LEDGER
  RETAIN --> LEDGER
  LEDGER["recordFactRead ledger<br/>ONE record per PLANNED capability:<br/>kind · outcome (unconfigured / scope_gap / pruned / failed / completed / rejected / cancelled)<br/>· state · subjects · subject_kinds · facts · truncated<br/>closed vocabulary + counts only, no labels/IDs<br/>a read that ENDS the investigation carries ErrFactReadAborted<br/>-> failure_classification=fact_read_aborted, never unclassified"]
  LEDGER --> BUNDLE["CanonicalFactBundle + Coverage"]
  BUNDLE --> STAGE2["<b>budget stage 2</b> -- bound what synthesis is GIVEN<br/>chaos4636_grouped_cohort.go<br/>GROUP (owning team read off each member's own fact rows)<br/>-> NARROW (member-first, D2) -> RANK<br/>facts for removed members dropped WITH them<br/>(an ungrounded claim would fail closure)"]
  STAGE2 --> SYN["Synthesize (model call)<br/>RuntimeAnswerSynthesizer.Synthesize<br/>model_runtime.go:596<br/><b>the producer-rows synthesis change follow-up:</b> modelFacingFacts<br/>(genkitruntime/runtime.go) drops every<br/>Rows-shaped field from canonical_facts<br/>BEFORE this prompt is sent<br/><b>input bound:</b> an input over the runtime's byte bound<br/>(ModelInputOverflow) is not sent -- synthesis_input_bound.go<br/>gives the model the same share of every fact kind,<br/>first in read order, committed subjects kept, no kind removed<br/>-> coverage.partial + a fixed limitation<br/>+ one synthesis_input_bounded coverage detail per fact kind (served of declared)<br/>WARN 'context fabric synthesis input bounded'<br/>an input that fits whole logs INFO 'context fabric synthesis input headroom'<br/>(input_bytes, max_input_bytes, input_ratio_permille)<br/>a FAILED model call serves a degraded answer without model prose:<br/>synthesis_model_failed detail with failure_class + retry_hint<br/>a synthesis that ENDS the investigation carries ErrSynthesisAborted<br/>-> model_input_too_large / model_receipt_unrecorded /<br/>synthesis_aborted, never unclassified"]
  SYN --> ROWS["attachCanonicalRows<br/>model-authored Rows STRIPPED + tolerated<br/>(cf_model_rows_stripped), never rejected --<br/>engine copies Rows verbatim from the canonical fact<br/>each claim cites -- model_runtime.go"]
  ROWS --> OVERRIDE["applySynthesisStatusOverride<br/>the clarification-status change -- decisive clarification_required -> no_match<br/>runs BEFORE the commit gate"]
  OVERRIDE --> GATE2{"the no-commit refusal change DP9 commit-affirmation gate<br/>applyCommitAffirmation<br/>chaos4085_commit_affirmation.go:447"}
  GATE2 -->|"exempt / affirmed"| COMMIT["Commit subject(s)"]
  GATE2 -->|"refused"| RETRACT["Retract-only<br/>(fail-closed, never fabricates a commit)"]
  COMMIT --> STAGE3
  RETRACT --> STAGE3
  STAGE3{"<b>budget stage 3</b> -- MEASURE the assembled result<br/>contractsv1.MeasureContextFabricResponse<br/>the SAME encoder + counts the route's 413 gate uses<br/>(one definition, imported by both planes)"}
  STAGE3 -->|"fits"| STATUS
  STAGE3 -->|"over budget, members left to narrow,<br/>reserved deadline available"| RESYN["RE-SYNTHESIZE ONCE with a smaller input<br/>synthesizeAndAssemble re-run (deep-copied)<br/>-- never trims a composed answer"]
  RESYN -->|"now fits"| STATUS
  RESYN -->|"still over"| REFUSE
  STAGE3 -->|"nothing left to narrow,<br/>or too little deadline for a retry"| REFUSE["<b>planned, explained refusal</b> (D5 = C)<br/>AnswerBudgetRefusal -> 413 naming the overrun,<br/>the measured numbers and a narrower question<br/>-- never today's bare acr_rejected_request"]
  STATUS["Answer status:<br/>complete / degraded / no_match / clarification_required"]
  WOFFER --> STATUS
  STATUS --> SAVE["Save (keyed on clamped request context)"]
  SAVE --> RENDERBACK["answerprojection.Project<br/>-> API / MCP -> Ask Dev renders offers + answer"]
  RENDERBACK --> ASKDEV

  classDef gap fill:#78350f,stroke:#f59e0b,color:#ffffff
  classDef fixed fill:#14532d,stroke:#22c55e,color:#ffffff
  classDef refuse fill:#7f1d1d,stroke:#ef4444,color:#ffffff
  class POOL gap
  class UNEXP,GATE2,ROWS,CARRY,KINDCARRY,STAGE2,STAGE3 fixed
  class RETRACT,REFUSE refuse
```

**Caption.** One investigation runs interpretation, a window gate that
forks into a discard-heavy "offers-only" resolution (regime A)
or a decisive resolution (regime B), subject resolution against a split
candidate pool, fact-scope expansion, fact planning, fact reads, synthesis,
and a post-synthesis commit-affirmation gate, in that order. The amber node
is today's open gap: the **candidate pool split** (diagram 2) is where
Subject-pool reachability fix (project/team subjects silently excluded from the commit-eligible
pool) and the status-category fact-kind work (fact routing/coverage widening for those same kinds,
in progress as of 2026-08-26 17:52 PDT) both live. **Two items in the
original brief for this diagram were verified stale and are corrected
here, not drawn as gaps:**
- **Offer-phrasing change (structure-offer renderer) is BUILT, not "not built."**
  `ask-dev/src/components/StructureNeedsPanel.tsx` (547 lines) renders
  kind/anchor/handle/window offers AND `CandidateOptionsSection`
  with model-generated `phrasing` per option; `.remember/today-2026-08-26.md:2`
  records "the offer-phrasing change chain closed." Treat any doc or comment
  still citing an unbuilt renderer as stale.
- Clarification-status change and no-commit refusal change (the status-override and commit-affirmation
  gates) are shipped, ratified behavior — drawn `fixed`, not `gap`, matching
  their state in the retro-diagram work retro diagrams
  (`.remember/retro-4061-diagrams-draft.md`, diagram 1) reused here for
  visual convention.

**Updated 2026-08-27: hop 5 (Rows render) is
BUILT, not "not built."** Status-category fact-kind work (#300) added `Rows` on
`ContextFabricClaimedFact`/`ProjectedFact` additively but left them
unreachable — `SynthesisDraft.ValidateAgainst` rejected any claim that set
Rows (model-authored or otherwise), and nothing else set them, so a
producer's renderable table (e.g. `MetricsProvider`'s project rollup
`team_breakdown`) never survived synthesis. Producer-rows synthesis change closes that gap
WITHOUT letting the model author Rows: `ValidateAgainst` still rejects a
model-supplied `claim.Rows` unconditionally (even one that happens to match
canonical exactly — see
`TestSynthesisDraftValidateAgainstRejectsModelAuthoredRowsEvenWhenTheyMatchCanonical`),
and `attachCanonicalRows` (`model_runtime.go`), which runs INSIDE
`Synthesize` immediately after `ValidateAgainst` passes, is the only place a
`ClaimedFact.Rows` is ever set — copied verbatim from the SAME canonical
fact (`Kind`+`Subject`) the claim's scalar `Value` was already grounded
against, never derived or reworded. `answerprojection.Project` already
carried `Rows` through unchanged since #300 (`project.go`'s
`projectDrivers`), so this was the one missing hop. `RecordProjectedRowsCount`
(`EngineTelemetry`) reports the total rows attached and whether any claim
lost table content -- an unambiguous table capped at
`ContextFabricClaimedFactMaxRows`, or no table attached at all because its
canonical fact carried more than one Rows-shaped field and which one a
claim means is ambiguous (the fact-plan-adjacent "dropped by cap/pruning"
signal) -- once per `Synthesize` call that reaches claim assembly, zero
included. A
call rejected earlier (unavailable runtime, a model draft `ValidateAgainst`
itself rejects, a receipt-sink failure) reports nothing here; that failure
is the receipt sink's own outcome to record.

**Updated 2026-08-27: same-conversation
window carry defeats the class-default gate for a re-verified turn.** Live
walkthrough (cf-rulings.md 06:30/09:10/13:40 08-27): turn 2
confirms a window via `winr_` receipt and asks for a fresh subject
clarification; the Workbench's accumulate-and-re-ask-ONCE batching means
turn 3 carries only the new candidate pick, never the window receipt
(re-sending it would be correctly `vetoed_stale` by
`IsStructureSuperseded` — receipts are single-use by design, unchanged
here). Before this ticket, turn 3's own window canonicalization therefore
produced `inferred_default`, the WGATE node above fired, and
`composePriorSubjectReceiptDispositions` could only ever classify the
carried `PriorSubjectReceipts` entry as `skipped_failed_reauth` — a
project-status question could never reach a decisive answer past two
turns. `resolveCarriedWindow` (`chaos4360_carry.go`) now runs immediately
before WGATE, exactly once per call, ONLY when this turn's own window
would otherwise be inferred: it walks the chain of prior results this
request references (bounded depth/visited count, the SAME the graph-lifecycle design §2.2
ingress taint gate `resolvePriorSubjectHints` already applies), and on a
hit replaces `effectiveWindow` with the nearest genuinely CONFIRMED
(never inferred) window found — so WGATE never fires for that turn, the
REAL `ResolveSubjects` resolution runs, and the existing, unmodified
`PriorSubjectReceipts` re-verification mechanism reaches `applied` against
it. A carry is disclosed, never silent: a new `ContextFabricConfirmedStructureEntry`
with `Source=carried` (a v1-additive fourth `ContextFabricStructureSource`
value, deliberately excluded from `structureSupersessionClaims` — a carry
reads already-stored confirmed structure, it never re-accepts a receipt)
names the origin `PriorResultID`. That ticket carried the WINDOW only (its
proven defect and its literal acceptance bar) and flagged the structure
axes as a follow-up.

**The `expected_kind` half is now built** (`resolveCarriedKind`,
`structure_axis_carry.go`), on the same chain walk, the same
`the graph-lifecycle design` taint gate and the same bounds — because the follow-up turned
out to be a defect of its own, not a nicety. Measured on the kiac pilot:
turn 1 raises `expected_kind` and `window`, turn 2 answers both, turn 2's
response then offers NEITHER, and an honest offer-driven client — one that
only re-presents receipts for needs the latest response still offers — has
nothing left to send, so turn 3 is asked the same two needs again.
Turns-to-terminal on identical input measured 1, 5 and >8, with one
replicate never terminating at all. Only a receipt-confirmed (or itself
carried) kind is eligible: carrying an explicit/inferred-tier value forward
would launder it into caller authority a turn later, which is what
`ConfirmedExpectedKind`'s type-level tripwire (`ports.go`) exists to
prevent. A kind the caller states on THIS turn always wins over a carried one
— by redeemed receipt, or explicitly via `expected_kinds`, whatever number of
values it names (a plural value has no single entry to echo, so the block reads
the request field directly rather than the echo). The carry fills a silence; it
does not argue with a statement. And a carry that applied is disclosed on every
result shape it can reach, the save-time supersession-veto terminal included.

**The limit, stated rather than left to be discovered.** Both carries seed
their walk from a prior result the REQUEST names, and a request names one
only through a receipt (`carryReferencedResultIDs`). On the measured chain
turn 3 named nothing at all, so the window carry missed with
`miss_no_reference` on three separate `request_id`s and the kind carry
would miss identically. This mechanism therefore fixes every LINKED chain
and does not, by itself, close the measured row: that needs chain identity
a client can supply without a receipt, which is a contract question ruled
separately. `subject_anchor`/`subject_handle` carry remains unbuilt.

**Answer reuse is attempted before every carry, so the bypass must cover the
whole carriable population.** `tryReuse` runs before `Interpret` — that
ordering is the entire mechanism behind AC-3782-1's zero-model-call guarantee
and is not negotiable — while both carries run long after it. A reuse hit
therefore returns before any carried value exists, so the ONLY protection for
a turn that would have inherited a confirmed axis is not consulting the cache
at all. That bypass originally named two conditions: a non-empty
`structureCanon.Confirmed`, and `PriorSubjectReceipts`. It was under-inclusive
in a way invisible from the call site: `window` is a member of the SAME closed
`ContextFabricStructureNeedKind` vocabulary the first condition is about, but a
window confirmed by receipt is canonicalized into `windowCanon.ConfirmedMember`
rather than into `structureCanon.Confirmed`. So confirming any of the other
four members bypassed reuse and confirming the window axis did not — and a turn
linked to its predecessor only by a `winr_` receipt could be served a stored
answer produced before that predecessor's `expected_kind` was ever confirmed.
`reuseBypassReason` now keys the third arm on `carryReferencedResultIDs`, the
carries' own seed population, so the bypass and the carry can never again name
different sets; the closed `AnswerReuseBypassReason` counter reports which arm
fired, a branch that was previously silent.

**The model's window class reaches the engine.** The
interpretation model's sanitized `window_class` / `window_confidence` pick is
carried from the interpret receipt onto `InterpretedQuestion`
(`carryWindowPick`, `genkitruntime/runtime.go`), on the server-model path,
the supplied-interpretation path and the file-exchange parser
(`ParseInterpretationOutputSignals`). Before this, the window-inference classification W1 read the field in
`composeEffectiveWindow` but nothing set it, so `ClassifyWindow` always fell
back by shape. An out-of-vocabulary class stays unset (receipt
`window_class_unrecognized`). `WindowInferenceVersion` moved to `win_v2`, so
answers stored under the old inference are not reused.

**A status question about a named handle draws no default window.**
`classifyWindowFor` (`chaos3900_window_class.go`) reads the accepted frame
before the class table. A frame that asks only for the current state of named
handles (goals only `assess_state`, temporal `current`, a `named_subject`
whose stated kind is `pull_request`, `work_item`, `ci_pipeline_run`,
`deployment` or `incident`; one or more terms, because a handle's container
or a second handle needs no window either) classifies as `state_snapshot`,
whatever the model picked; a model pick of `state_snapshot` stays the model's, any other pick is
marked downgraded. So "what is the status of pull request P in R" is no longer
held at the inferred-window gate window gate. A trend, change or driver question about the
same handle, and any question about a repository, team or project, keeps the
shape fallback. The decision and its basis (`model`, `shape_fallback`,
`handle_state`, `none`) are the Info line `context fabric window
classification`, which also carries the model's own sanitized pick.

**An unknown window pick is dropped, not refused.** The output
schema keeps the `window_class` and `window_confidence` enums, as providers
read them. But the schema gate of the LLM generator (`llmGenerator.check`) and
of the supplied path (`SuppliedInterpreter.decode`) used to refuse a whole
otherwise-valid interpretation for one string outside its enum. That gate now
validates a copy of the reply without such a pick
(`withoutUnknownWindowPicks`, `genkitruntime/unknown_window_pick.go`), and
writes one Info line that names the fields, never the value. The decode reads
the reply as written, so the sanitizer leaves the class unset and sets
`window_class_unrecognized`, as on the file-exchange parser. A pick that is
not a string, and every other violation, still refuse. There is no wire
change and no version bump.

**Every current-axis answer states its window.** When the
question names no period and its window class carries no default
(`state_snapshot`, or no class), `composeEffectiveWindow` returns no window and
the fact reads use their own default. The assembled result then states that
default as provenance `server_default` (`server_default_window.go`): the
default trailing window (`trailing_90d`, `[start of today − 90 d, start of
today)` UTC, the devhealthfacts `default_trailing` rollup window) when a
deployments, incidents, investment, metrics or pull_requests read completed, else `as_of`,
the instant the snapshot was read, window class `state_snapshot`. `as_of` is
the effective window's third contract form, legal only with no start, end or
relative_id. The window is stamped on the result only, after the window offer
and the canonicalization outcome and before Validate and Save: the reads, the
synthesis input, the gate and the reuse key are those of the request, so no
number changes. A `server_default` window is no caller authority: it is never
gated, never offered for confirmation, never a carry source
(`carriableWindow`), never a reuse match for a request that states a window,
and does not count as the applied window on a continuation. The kind list is
pinned to the providers by
`TestServerDefaultWindowKindsAreTheProvidersThatReadTheDefaultWindow`. Refusal
and veto results (time bound, continuation, structure and window vetoes) read
no state and carry no window. Investment reads the committed window, else the
same 90-day default, and all history only for `all_time`.

---

## 2 — Candidate pool internals: why an offer-only hit can never commit

```mermaid
flowchart TD
  TERM["Per interpreted term"] --> SEARCH["ResolveDeps.Search -> hybridSearchNodes<br/>falkorgraph/vector.go:531"]
  SEARCH --> LEX["fulltextSearchNodesForResolution (lexical)<br/>MatchLexical, vector.go:565"]
  SEARCH -->|"embedder configured,<br/>current axis, fence readable"| VEC["vectorSearchNodesWithOverFetch<br/>vector.go:643"]
  LEX --> MERGE1["append(lexical, vectorCandidates...)<br/>vector.go:650 -- NOT deduplicated here"]
  VEC --> MERGE1
  QSEARCH["ResolveDeps.SearchQuestion -> questionVectorSearchNodes<br/>vector.go:680 -- once per resolution"] --> MERGE2
  MERGE1 --> MERGE2["mergeSearchResults -> candidatesBySubject<br/>graphrank/resolve.go:3033<br/>= the commit-eligible 'pool'"]

  MERGE2 --> FLOOR{"applyKindCoverageFloor<br/>chaos4038_kind_coverage.go:264<br/>fires when confirmedKind == nil<br/>(resolve.go:1912)"}
  FLOOR -->|"missing kind: pull_request /<br/>work_item / ci_run / pull_request_review<br/>('census kinds')"| POOLIN["merge into pool<br/>(commit-eligible, unchanged)"]
  FLOOR -->|"missing kind: repository /<br/>project / team ('alias-lookup-<br/>scoped' kinds, isAliasLookupScopedKind)"| OFFERONLY["merge into offerOnlyPool<br/>chaos4038_kind_coverage.go:300-327<br/>identity-claim args nilled to avoid<br/>cross-candidate identity collision"]
  POOLIN --> POOL[("pool = candidatesBySubject")]
  OFFERONLY --> OOP[("offerOnlyPool")]

  RESCUE["applyConfirmedKindRescue<br/>chaos4132_confirmed_kind_rescue.go:69<br/>fires when confirmed-kind pool is empty<br/>-- targeted SearchKind for that ONE kind"] -.->|"its truncated/degraded DOES<br/>feed the commit gate here"| POOL

  POOL --> GATE["ResolveFromMergedCandidatesWithGateAndBasis<br/>graphrank/resolution.go:401<br/>corroboration trace (resolution.go:444-462)<br/>-> ranked_cut trace -> MaxSubjectCandidates cut -> commit decision"]
  GATE --> COMMITTABLE["resolution.Candidates / .Committed<br/>ONLY ever built from 'pool'<br/>(resolve.go:1926-1933, explicit doc comment)"]

  GATE -->|"nothing committed AND<br/>searchTruncated AND<br/>confirmedKind == nil<br/>(turn 1's shape)"| LOWPOP{"applyLowPopulationKindOffers<br/>chaos4417_low_population_kind_scope.go<br/>the offer-only rescue for low-population kinds"}
  LOWPOP -->|"deps.VectorMechanismConfigured:<br/>skip entirely, zero SearchKind calls"| DONE4417(("no offer"))
  LOWPOP -->|"else, per kind in {repository,<br/>project, team}: EXHAUSTIVE SearchKind<br/>census, reusing the confirmed-kind truncation change's<br/>buildConfirmedKindScopedSnapshot --<br/>an INCOMPLETE kind is skipped,<br/>NOT fatal (an offer is a suggestion,<br/>not a proof)"| LOWOFFER["candidates from every COMPLETE<br/>kind's own census"]
  LOWOFFER -.->|"NEVER commits -- see caption:<br/>no kind authority pre-confirmation<br/>(team-lead R4 ruling)"| COMMITTABLE

  GATE -->|"nothing committed AND<br/>confirmedKind == nil AND<br/>a hinted repository/project/team kind<br/>"| KSEM["applyKindScopedSemanticOffers<br/>chaos10941_kind_scoped_semantic.go<br/>deps.KindScopedSemantic: ONE embed of the term,<br/>cosine over that kind's stored embeddings,<br/>exact temporal predicate in the read"]
  KSEM -.->|"NEVER commits, never enters 'pool',<br/>no identity claim; admitted to the offer<br/>as OfferAdmittedKindScopedSemantic"| COMMITTABLE
  KSEM -->|"candidate offer ONLY (never the kind,<br/>handle or boundary inputs)"| OFFERS
  OOP --> UNION["unionCandidatesForOffer"]
  POOL -.-> UNION
  LOWOFFER --> UNION
  UNION --> OFFERS["offer builders: kindOfferMaterial,<br/>candidateOfferMaterial, handleOfferMaterial<br/>-- an offer/suggestion only"]
  OFFERS -.->|"turn 2: caller confirms the offered<br/>candidate -> ConfirmedExpectedKind receipt<br/>-> the confirmed-kind rescue change and confirmed-kind truncation change's EXISTING,<br/>already-sound confirmed-kind path commits"| COMMITTABLE

  GATE -.->|"emits 'corroboration' trace event<br/>ONLY for candidates that reached 'pool'"| TRACE["ResolutionTraceEvent Stage=corroboration"]
  TRACE --> EXPPOOL["harness field expected_subject_in_pool<br/>(chaos3742_two_turn_confirmation_test.go:2309)<br/>reads TRUE only if the subject's find<br/>reached POOL, never offerOnlyPool"]

  classDef gap fill:#78350f,stroke:#f59e0b,color:#ffffff
  classDef fixed fill:#14532d,stroke:#22c55e,color:#ffffff
  class OFFERONLY,OOP,EXPPOOL gap
  class COMMITTABLE,LOWPOP,LOWOFFER fixed
```

**Caption.** Every resolution builds candidates through two independently
merged mechanisms — ordinary unscoped lexical+vector search
(`hybridSearchNodes`) and a kind-scoped, lexical-only `SearchKind` pass used
by the kind-scoped coverage-floor change coverage floor and the confirmed-kind rescue change confirmed-kind rescue.
The floor's own split (`chaos4038_kind_coverage.go:300-327`) is
the load-bearing fact this diagram exists to draw: a find for one of the
four "census kinds" (pull request, work item, CI run, review) merges into
the same `pool` the commit gate reads, but a find for repository, project,
or team merges into a **separate `offerOnlyPool`** that only ever reaches
offer builders — `ResolveFromMergedCandidatesWithGateAndBasis` builds its
ranked/committed candidates exclusively from `pool`, never
`offerOnlyPool`, by explicit construction (`resolve.go:1926-1933`). This is
also why the harness's `expected_subject_in_pool` field can read **false**
for a repository/project/team subject that was genuinely retrieved and
offered: the "corroboration" trace event that field scans for is only
emitted for candidates in `pool`. `wrong_commit=0` on such a run proves no
*wrong* subject was affirmed — it says nothing about whether the *right*
subject was ever a reachable commit candidate, because an offer-only hit
was never in a position to become one. This split is the mechanism behind
Subject-pool reachability fix (project/team subjects showing 0/20 "in pool" on 2026-08-26,
`.remember/now.md:73`) and the reason the status-category fact-kind work's fact-routing work
started from a false premise of unreachability rather than the real
gap — missing facts, not missing pool membership (see diagram 4).

**Offer-only rescue for low-population kinds (repository/project/team, PRE-confirmation, OFFER-only):**
even when a find genuinely reaches `pool`, `resolution.go`'s commit-gate
switch checks resolution-wide `searchTruncated` before LoneFloor/TopFloor
-- a single unscoped `Search`/`SearchQuestion` call truncating on a
HIGH-population kind (e.g. 37,001 `ci_pipeline_run` nodes) forces the
whole resolution `ambiguous`, even for a genuinely lone, low-population
repository/project/team candidate the SAME call also found, and the
shared cut can ALSO crowd such a candidate out of the offer boundary
entirely. Confirmed-kind truncation change already built an isolated-census-and-re-decide
mechanism for a RECEIPT-confirmed kind (`confirmedKind != nil`), but that
mechanism's soundness rests on CALLER AUTHORITY: a confirmed kind makes
every OTHER kind categorically out of scope, not merely improbable, which
is what lets it safely bypass `searchTruncated` for a STATISTICAL
LoneFloor/TopFloor commit. Offer-only rescue for low-population kinds has no such authority
pre-confirmation -- `request.ExpectedKinds` (the only "the interpreted
question implies a kind" signal available) is DELIBERATELY walled off
from candidate-pool narrowing today without the structure-fields change
`kindInsensitivityProof` precondition (`ports.go`'s own doc comment) --
so an earlier LoneFloor-commit design for this ticket (codex rounds 1-3,
Offer-only rescue for low-population kinds PR #320) was caught unsound at R3: only STRING EQUALITY can
survive resolution-wide truncation (`internal/contextfabric/AGENTS.md:313`,
Subject-resolution diagnosability change -- "no unseen row can outrank it"), never a statistical
ranking decided over a population this ticket cannot prove complete for
every kind that could rank above it.
**Paraphrase-offer change (repository/project/team, hinted kind, OFFER-only, semantic):**
a paraphrase that shares no token with the node ("self-hosted CI executor
setup repository" for `full-chaos/action-runners-local`, E7 case 56) cannot
reach it through any lexical arm (kind-hint, coverage floor, exact name),
the unscoped vector arm is crowded by high-population kinds and withheld on
a historical axis, and the offer-only rescue for low-population kinds's census is skipped whenever a vector
mechanism is configured. `KindScopedSemantic` embeds the term once and
scores the hinted kind's own stored embeddings (identity-fenced, bounded by
the exact-name census cap, over-cap = degraded and nothing returned) with the
exact temporal predicate in the read, so it is correct on a historical axis.
Its finds are offered, strongest similarity first, in the candidate offer only
(never the expected_kind or handle offers), after any non-vector candidate
(they lead only when they are the only candidates; `ClassifyOffer`'s vector-only refusal, a
Similarity-floor change lane-level choice, is overridden only for this arm) and never
committed. One `kind_scoped_semantic` Info line per run of the arm carries
result_count (0 = measured miss), truncated and authz_dropped.
**Team-lead R4 ruling: this rescue NEVER commits.** It reuses
`buildConfirmedKindScopedSnapshot` PRE-confirmation, for the fixed,
small, identity-census-enumerable kind set (`isAliasLookupScopedKind`)
only, to produce OFFER candidates -- the SAME "additive, never touches
`pool`/`candidatesBySubject`" contract the kind-scoped coverage-floor change's own coverage floor
already carries for these three kinds, just EXHAUSTIVE rather than
bounded/early-exit. An incomplete kind's own census is skipped, not
fatal (an offer is a suggestion, not a proof, so the fail-closed
discipline a commit needs does not apply); a live vector mechanism still
skips the whole pass up front (buildConfirmedKindScopedSnapshot can never
prove completeness there). The offered candidates join `coverageCandidates`
into the SAME `unionCandidatesForOffer` union the kind-scoped coverage-floor change already feeds --
one bucket, one contract. Commit still happens ONLY through the EXISTING,
already-sound the confirmed-kind rescue change and confirmed-kind truncation change confirmed-kind path once the caller
confirms the offered candidate at turn 2 -- the two-turn shape the corpus
harness measures directly. Follow-up ticket (not built here): "Turn-1
commit under interpretation kind authority requires kindInsensitivityProof
wiring" (CF, Medium, related 4417/3972).

**Whole-candidate proof (in-process only):** phase 4 of
`resolveFromMergedCandidatesWithAnchorSlot` records `CandidatesUncut` (the
offered subjects) only when no search was truncated, no retrieval way failed
and the candidate budget cut nothing; the offer-pool exclusion is an offer
rule, not a cut. `wholeCandidates` (`resolve.go`), at `resolveSubjects`' final
return only, turns it into `WholeCandidates` when nothing committed, no
offer-only search was truncated, no census round ran, no limitation sentence
is owed and every offer-only find (`coverageCandidates`) is already listed.
`CandidateSetProvenWhole` re-checks the membership against the served
candidates, so a later change to the list voids it. Neither field is
serialized: the hosted API states the proof to the MCP server as the
`X-ACR-Subject-Candidates-Complete: true` header on a fresh clarification
only (`serveContextFabricInvestigationResult`), and the sidecar rebuilds it
from that header (`InvestigateWithSynthesisInput`).

**In-flight fix (not yet merged as of this writing):** the project-subject work stream
(branch `the subject-pool reachability fix-project-team-pool`) is building two new search arms
scoped to repository/project/team (`graphrank/chaos4348_reachability.go`,
`falkorgraph/chaos4348_exact_name.go`) that merge into the real `pool`
through the existing identity-collision guard, plus confirms two more
contributing mechanisms not drawn above: ordinary unscoped `Search`/
`SearchQuestion` lose the fulltext ranking race for these kinds against
~34,000+ activity nodes sharing a token (`resolve.go` per-term loop,
~line 1713), and `IsObservationAttributionRelation`
(`graphrank/subject.go:208`) is a closed 2-member set that has nothing to
do with `BELONGS_TO_PROJECT`/`OWNED_BY_TEAM`, so observation-traversal
does not cover the project/team edges either. Update this diagram in the
same PR that merges that fix, per the update rule above.

---

## 3 — Subject hierarchy and graph data model: the entity tree

Every node carries label `Subject` with a `subject_kind` property; every edge
carries relationship type `Relates` with a `relation_type` property (never a
distinct Cypher relationship type per edge kind). The edge names below are
`relation_type` values.

The tree (ruled, every integration): **Repository <> Pull request <> Issue <>
Project**. A pull request or merge request is the `pull_request` node
(`git_pull_requests`); an issue is a `work_item` that is not typed as a pull
request (`pr` or `merge_request`). The Issue <> Pull request hop is the link of
record, `LINKS_PULL_REQUEST`, directed issue -> pull request.

```mermaid
flowchart TB
  REPO["Repository<br/>repos"]
  PR["Pull request / merge request<br/>pull_request node, git_pull_requests"]
  ISSUE["Issue<br/>work_item, not typed pr or merge_request"]
  PROJ["Project<br/>projects"]
  TEAM["Team<br/>teams"]
  DEP["Deployment<br/>deployments"]
  CIRUN["CI run<br/>ci_pipeline_runs"]
  INC["Incident<br/>operational_incidents"]
  PRREV["Pull request review<br/>git_pull_request_reviews"]
  PRW["pull-request work item<br/>work_item, type pr or merge_request<br/>(not in the tree)"]

  PR ==>|"BELONGS_TO_REPOSITORY<br/>git_pull_requests.repo_id<br/>queryPullRequests"| REPO
  ISSUE ==>|"LINKS_PULL_REQUEST<br/>link of record: work_graph_issue_pr<br/>tier on the edge: native 3 > explicit_text 2 > heuristic 1<br/>queryIssuePullRequestLinks"| PR
  ISSUE ==>|"BELONGS_TO_PROJECT<br/>project_membership_presence<br/>querySubjectProjectMemberships"| PROJ
  REPO -.->|"OWNED_BY_TEAM<br/>team_repo_ownership<br/>queryRepositoryTeams"| TEAM
  PROJ -.->|"OWNED_BY_TEAM<br/>team_project_ownership<br/>queryProjectTeams"| TEAM
  DEP -.->|"BELONGS_TO_REPOSITORY<br/>deployments.repo_id<br/>queryDeployments"| REPO
  CIRUN -.->|"BELONGS_TO_REPOSITORY<br/>ci_pipeline_runs.repo_id<br/>queryCIRuns"| REPO
  INC -.->|"BELONGS_TO_REPOSITORY, one per mapped repository<br/>the active service repository mappings<br/>queryIncidents"| REPO
  DEP -.->|"CORRELATED_WITH_INCIDENT, relevance only<br/>work_graph_deployment_incident_edges"| INC
  PRREV -.->|"BELONGS_TO_PULL_REQUEST<br/>git_pull_request_reviews<br/>queryPullRequestReviews"| PR
  REPO x-.-|"NOT tree: BELONGS_TO_REPOSITORY<br/>of the issue's own repo_id"| ISSUE
  ISSUE -.-x|"NOT ownership: OWNED_BY_TEAM<br/>work_item_team_attributions (attribution)"| TEAM
  PRW -.-x|"NOT a link: RELATES_TO<br/>work_item_dependencies<br/>(issue-to-issue relations only)"| ISSUE

  classDef tree fill:#14532d,stroke:#22c55e,color:#ffffff
  classDef leaf fill:#1e3a5f,stroke:#60a5fa,color:#ffffff
  classDef aside fill:#3f3f46,stroke:#a1a1aa,color:#ffffff
  class REPO,PR,ISSUE,PROJ tree
  class TEAM,DEP,CIRUN,INC,PRREV leaf
  class PRW aside
```

**Legend.** Every integration (each issue tracker, each code host) writes these
same rows; no edge is provider-specific. Producers are in
`internal/contextfabric/devhealthsource` (`tables.go`, `teams_projects_edges.go`).

- Thick edges, green nodes: the ruled tree. Repository <- pull request (the
  `pull_request` node's own repository), issue -> pull request (the link of
  record), issue -> project. Tree membership is found only by walking these
  edges.
- Dotted edges: hang off the tree. A team owns a repository or a project; a
  deployment belongs to a repository.
- Crossed edges: exist in the graph but are never tree membership. An issue's
  own `repo_id` is not its link to a repository, and a work item's team
  attribution is not ownership.
- `LINKS_PULL_REQUEST` (issue `work_item` -> `pull_request` node) is the link
  of record from the ops table `work_graph_issue_pr`
  (`devhealthsource/issue_pull_request_link.go`), and the one edge the tree's
  Issue <> Pull request hop reads. It is directed, issue -> pull request. It
  carries the link's provenance tier as the edge properties `link_provenance`
  and `link_provenance_rank`: `native` (3) > `explicit_text` (2) > `heuristic`
  (1). Text and heuristic links are a fallback only: the team linked mix
  drops a fallback row whose issue or pull request a native row covers
  (`devhealthfacts/native_first_cover.go`), as does a pull request's
  project_breakdown (`devhealthfacts/pull_request_project_rows.go` and
  `pull_request_project_cover.go`: a project reached only through covered
  fallback links is not served; a second statement, sent only for the pull
  requests with a row below native, decides the cover with a fixed state per
  pull request and project, so a group's links are never collected),
  as ops does at
  the source (`issueprlinks/fallback.go`). The issue end is the issue's own `work_items` row (its own `repo_id`);
  the table's `repo_id` is the pull request's repository. A row is projected
  only when the work item resolves and is not a pull request (`pr` or
  `merge_request`), the `pull_request` node exists, the tier is one of the
  three, and the row is not a lower-tier row a native row of the organization
  covers (by its issue or its pull request: the skip
  `issue_pull_request_link:outranked_by_native`); each skip is counted. A row
  names no issue repository and `work_items` is keyed by
  `(org_id, repo_id, work_item_id)`, so an id with several work item rows, a
  pull request item among them, cannot be resolved: nothing says which issue the
  link means. It gives no edge and is counted (the skip
  `issue_pull_request_link:ambiguous_links`), and so also when one of the rows is
  the true issue: a missed link is a gap, a wrong edge crosses a grant, because a
  repository-restricted caller reaches a repository-less issue through its link.
  An id with one row stays, in any repository. The edge count and the fact reads
  take the same rule. A native row of such an id still covers its pull request
  and names no issue. The
  graph keeps the same rule: ops deletes the outranked rows, so no row names an
  outranked edge projected before its native link arrived, and the projection
  of a native edge deletes every `explicit_text` and `heuristic`
  `LINKS_PULL_REQUEST` edge of the same issue and of the same pull request in
  the same batch (`falkorgraph/projection.go` `retractOutrankedLinks`, a debug
  line with the counts). A native row the producer cannot project (its pull
  request node is missing, or its issue is not a work item or is a pull
  request item) still covers its ends: its skip names each end that has a node
  (for a pull request item, the item too, since it may have been an issue when
  an earlier link of it was projected) by an `outranked_issue_links` or
  `outranked_pull_request_links` tombstone, and the same rule retracts that
  end's lower-tier links. A work item that is a pull request item gets no
  lower-tier link, and ops deletes its rows, so its own work item row names it
  by an `outranked_issue_links` tombstone on every sync, and the same rule
  retracts its lower-tier links; its native links stay. An edge with no tier
  is left as it is. `RELATES_TO`
  from `work_item_dependencies` stays for issue-to-issue relations and is no
  part of the tree. One rebuild per projected organization is needed to gain
  the edge (`ClickHouseSourceVersion` v8), and one to drop the outranked edges
  projected before the rule (v16).
- The tiers the walk admits are one table, `linkTiers` in
  `falkorgraph/tree_walk.go`: all three. The link read keeps only edges whose
  `link_provenance` is in it, orders the links by rank, highest first, and a
  spent budget keeps the higher tiers first. An edge with no tier, or one the
  table does not list, is not a link. To veto a tier, delete its row.
- **A link grants authority only when native.** A repository-less issue is
  admitted only through a native link to a pull request the caller is granted;
  an `explicit_text` or `heuristic` link does not admit it. An issue authorized
  by its own repository is admitted through a link of any tier. The rule binds
  a repository-restricted caller; an unrestricted caller needs no authority
  from a link.
- The grey `PRW` node is the work item of a pull request (`pr` or
  `merge_request`). It is not the pull-request position of the tree, the link
  of record never targets it, and a pull-request work item that belongs to a
  project is not an issue, so no link it holds is followed.

**The two rules.**

1. A link is an actual linked row: a `work_graph_issue_pr` row
   (`LINKS_PULL_REQUEST`, the link of record, with its tier). Never an
   issue-key prefix, never an `extkey:` stub, never an issue's own repository
   column, never a `work_item_dependencies` relation.
2. Team = ownership only (`team_repo_ownership`, `team_project_ownership`).
   Never person membership, never a computed attribution.

**Walks are derived from the tree.** The edges above are one
table, `entityTree` in `internal/contextfabric/falkorgraph/tree_walk.go`. A
named anchor's members are read along `treePath(anchor position, member
position)`, the shortest path of that table; team and deployment are leaves,
so a path never passes through them, and a pair with no path or two shortest
paths is refused. The hop from the anchor that only feeds the issue <> pull
request link is read fused with the link, paged and link-first, so issues or
pull requests with no link do not spend the budget. Every disclosed node
passes the caller's authorization; a repository-less issue is admitted only by
a native link to a granted pull request (see the tier rule above).

A restricted caller's link read carries the caller's grants as a necessary
condition of that per-row rule, and the condition follows
`graphrank.ScopeMatch`: the grant `*` admits everything (the caller is then
unrestricted and the read has no grant clause); the grant `owner/*` admits an
entry whose normalized slug (`auth.NormalizeRepositorySlug`: lower-case, trimmed,
`owner/name`) has that owner; any other grant admits an entry with the same
normalized slug, or the same raw text when a side does not normalize. The read
binds three lists computed in Go from the grants (raw, lower-cased and
trimmed, and `owner/` prefixes) and tests each entry of a node's
`authorization_repositories` against them. The project, team and repository
deployment walks are instances of this one executor.

**A committed team anchor.** The repositories or projects of a committed team
are read from the team over its own ownership edges (`OWNED_BY_TEAM`), the one
executor above. Every owned node and every edge passes the caller's
authorization; what the caller may not read is not served and is counted as
denied reach. A read that serves no member and had members, or the team
itself, hidden by authorization is `denied`, which is not `no_members`. An
ownership edge is read under the question's window, or under the adapter
clock for a question about now, because an ended assertion is history. On a
question about now the window applies to the edge alone: the edge says the
team owns the node, so an owned project whose own node validity ended is still
owned.

**A cohort that authorization cut is partial.** A requested member set whose
members the caller's authorization removed carries the degrading
`graph_cohort_denied_by_authorization` coverage row (its label counts the
members excluded by authorization). The served status is floored from
`complete` to `partial` whatever shape the plan had, so a cut member set is
never read as the whole one. The completeness state says the same
: a count over the cut set is a `narrowed` outcome row with impact
`scope` and cause `graph_cohort_denied_by_authorization`, served the members
the answer carries over declared those members plus the members the row's count
names, so `completeness.state` is never `complete` for it. Before this, the
cohort could still say complete (its census was complete; the cut came after),
the count row read `satisfied`, and the state read `complete` beside a partial
coverage. A result stored before this keeps its stored row: every serving
surface (fresh, reused, read by id) runs `ApplyServedStatusFloors`, which
appends the narrowed row to the served copy when the last count row is still
`satisfied`, and never rewrites the stored one. A member READ over the cut set
says the same: its `each_member` population declares the members
read plus the same denied count (`MembershipCardinality.AuthorizationDenied`,
the field the count row reads), its chain begins with the cut, and the row is
`narrowed` with that cause. A stored `satisfied` member read row is restated
the same way, appended to the served copy. Both restatements stay within the
contract's outcome cap: at the cap the lowest-ranked row gives way first and the
eviction is disclosed in the limitations, as for a lever row.

**An unverified project narrowing is partial.** When a request narrowed by
`scope.project_ids` admitted a node or edge only on the `"*"` project list, the
graph read adds a degrading `read_population_unverified` detail with raw
`project_narrowing_unverified`. Its served status is floored
from `complete` to `partial` (the unverified-narrowing downgrade, `applyUnverifiedProjectNarrowingStatusFloor`
in `ApplyServedStatusFloors`, so fresh, reused and read-by-id answers alike),
through the same swap as the other floors. Completeness is recomputed from the
outcome rows, which do not state the narrowing, so it can stay `complete`
below the partial status (§9, "A status floor can put status below
completeness"). It
matches the code and the raw together, because `read_population_unverified`
also names read-population outcome rows; it never promotes and leaves
`degraded`, `no_match`, a clarification and a refusal as they are. A stored
document is not rewritten.

**Stated project membership decides a requested project narrowing
.** A `"*"` project list proves no project. Before the first graph
read, the engine resolves the request's raw `scope.project_ids` to canonical
`project.v2` identities through the project nodes (a project node's
`authorization_projects` is its own raw id; its canonical id is its identity):
the optional `ProjectNarrowingResolver`, implemented by the FalkorDB adapter.
A raw id that resolves to none, or to more than one (the same id under two
providers), is never widened; it makes the resolution incomplete. The resolved
narrowing travels on the request scope as a Go-only field, not on the wire.
For a node whose project list is `"*"`, `graphrank.ProjectMembershipOf` over
its stated `authorization_project_identities` then decides:

| Stated membership | Resolution | Admitted | Reported unverified |
|---|---|---|---|
| holds a requested project | any | yes | no |
| holds none (or is empty) | complete | no | — |
| holds none (or is empty) | incomplete | yes | yes |
| not stated (no list) | any | yes | yes |
| any | did not run (no resolver, or it failed) | yes | yes |

A node with a real project list is still decided by that list. The repository
grant is checked first, as before. An edge's own `"*"` defers to its endpoints
(they decide; the edge is reported only when an endpoint is unverified). Tree
walks read `authorization_project_identities` with the node, so a walked work
item's stated membership decides too. A pull request states the union of its
linked issues' sets with the weakest link tier: a native tier
decides like a work item, and a lower tier stays admitted and reported
unverified, with a count per tier in `graph_answer_pull_requests_on_*_links`.
Each resolution is one Info
line, `context fabric project narrowing resolution` (outcome, requested ids,
resolved identities; never an id).

**Reuse never hides an unverified project narrowing.** The resolution is not in
the reuse key, so a stored answer made while the narrowing was proven can meet
a request whose narrowing is not. A stored answer that does not disclose
`project_narrowing_unverified` is then not served, and the request takes the
fresh path:

- the general recheck, when its graph read discloses an unverified narrowing
  (reuse outcome `miss_project_narrowing_unverified`);
- the work-item tuple reuse, when its re-walk admitted a member only on `"*"`
  (decision `project_narrowing_unverified`);
- a stored answer with no evidence references, rechecked without a graph
  context read, when the request narrows by project and its resolution is
  none or incomplete (the same outcome).

A stored answer that already discloses it is still reused.

**A project-narrowing exclusion is scope, not authorization.**
A node the caller's grants admit that a requested project narrowing leaves out
is out of the requested scope. The repository walk decides each link row
without the narrowing as well: a row that passes then is counted apart
(`project_excluded` on the walk's Info line), never in the walk's authorization
count, so it gives no authorization-gap disclosure and no degraded answer. What
the grants hide is still denied. A cohort member walk (an anchor's members over
its tree and ownership hops) applies the same rule on every hop, and to its
anchor: an anchor the narrowing alone refuses (its own project
list is outside the requested projects) is out of scope, not hidden, so every
member under it is out of scope too. Such members are counted apart
(`project_excluded` on the team anchor walk line) and never reach the walk's
authorization counts, so no `graph_cohort_denied_by_authorization` detail and no
denied-cohort floor come from them. The deployment route
(`anchorDeploymentMembers`) decides its anchor the same way: an anchor out of
the narrowing reads no deployment (`anchor_out_of_scope` on the project
deployment walk line).

**A requested team narrowing on the repository walk.**
Repository, project and work-item nodes carry the `"*"` team list, so the node
rule narrows none of them; `"*"` is never team evidence. Team = ownership only.
Under `scope.team_ids` (`falkorgraph/team_narrowing.go`) an issue is admitted
when either:

- (i) it is an issue of the anchor (the walk reaches every member through an
  actual `LINKS_PULL_REQUEST` row, its tier named) and the anchor is currently
  `OWNED_BY_TEAM` a requested team (any current edge, co-owners included); or
- (ii) its own project (`BELONGS_TO_PROJECT`) is currently `OWNED_BY_TEAM` a
  requested team.

An issue that passes neither is out of the requested scope. It is not a member
and not a denial: never in the walk's authorization count, and no
authorization-gap disclosure. The walk is floored (truncated: the partial
limitation and the population floor) only where the ownership it needed is
absent, not current, or cut, and only for an issue the rest of the request
admits (the narrowing reads nothing for an issue already refused); an absent
ownership row is missing data, not "not owned". The link-scoped census of a
requested repository scope applies the same narrowing to each repository it
walks, and is incomplete where that walk was floored. When no requested team owns the anchor, the anchor stays the subject
and its own totals are not the team's: a walk with no member is `no_match`,
never `no_pull_requests` or `unlinked`. The caller's grants and the rest of the
request still decide first; the narrowing never widens. The walk's Info line
(`context_fabric: repository work item walk`) carries the decision basis when
the request narrows by team: `team_narrowing` (`anchor_owned` or
`issue_project`), `team_excluded` (issues left out of scope) and
`team_floor_reason` (empty, `anchor_ownership_unknown`, `project_owner_absent`
or `ownership_read_cut`). Counts and closed values only; no id.

**A requested team narrowing on the general graph read.** The
same reach rule decides every subject `DiscoverContext` serves
(`falkorgraph/team_narrowing_discover.go`, one call on the path edges and one on
the cohort candidates). Under `scope.team_ids`:

- a team is decided by its own team list (the node rule, unchanged);
- a repository or a project is in scope when it is currently `OWNED_BY_TEAM` a
  requested team (any current edge, co-owners included). "Currently" holds on
  every time axis: the ownership edge is read at the adapter clock, never at a
  historical question's instant, as the repository walk's narrowing reads it;
- a pull request is in scope when its repository (`BELONGS_TO_REPOSITORY`) is;
- a work item is in scope by (i) an actual `LINKS_PULL_REQUEST` row of an
  admitted tier to a pull request of such a repository, or (ii) its own project;
- a pull request review is in scope when its pull request
  (`BELONGS_TO_PULL_REQUEST`) is;
- a CI run or a deployment is in scope when its repository
  (`BELONGS_TO_REPOSITORY`) is owned so;
- an incident is in scope when a repository it belongs to is owned so (one
  `BELONGS_TO_REPOSITORY` edge for each repository its service maps to). Never
  through `CORRELATED_WITH_INCIDENT`: that is relevance, not ownership. An
  incident with no repository edge has missing ownership: it is undecided, not
  out of scope;
- the caller's organization node and the committed subjects stay (the subject is
  what the question names); every other kind has no ownership path to a team
  and is out of scope.

A path is served only when both of its ends are in scope; an edge's own
attributes are decided by the edge rule the read uses (`AuthorizedEdge`), so a
project-only caller's paths are narrowed like any other. An exclusion is scope:
never a denial, never an authorization detail, never a floor. The read is
floored only where the ownership it needed for a subject the rest of the request
admits is absent, not current, or cut: the cohort's population floor (the
cohort is truncated; an empty member set has a population lower bound), on its
own pool-truncation arm `team_narrowing_undecided`, which no census covers (a
census fetches nodes, not their ownership). The member status walk's matches are
narrowed the same way before they set the population, and its count-only
disclosures are read inside the narrowing too: the measured zero,
the outside-the-set count (a missing ownership makes it a lower bound, never a
floor), and the pool cut, whose total is stated only when every committed anchor
is a repository currently owned by a requested team, or a requested team. An
owned project's total is not stated: its pull requests follow their own
repository's owner. The kind census's declared figure counts the
candidates inside the narrowing. Each such read logs one
`contextfabric.team_narrowing_general_read` line (requested teams, subjects
decided, subjects excluded, and the floor value; log-only).

**A cut read says so.** A read that is not a cohort
read is served as paths, so it has no cohort to carry the floor above, and its
coverage says what it lost. "Not a cohort read" is the reader's own test:
`CohortMemberKindForFrame` gives no servable member kind, the test
`DiscoveredCohort` gates a cohort on. A cohort read that found no member stays a
cohort read and keeps its floor. A cohort read has one case of its own: a node
read cut at its limit that its floor does not show, beside a team anchor or under
a census that covers the pool. Its population can be whole with path edges
missing, so it files the first row below and is partial. Two degrading graph
rows, each paired with its reason:

- `graph_hop_walk_truncated` (raw `hop_walk_truncated`, no count): on a read that
  is not a cohort read, a committed subject's hop walk spent its edge budget with
  candidates left. On a read of either kind, a read of one node's edges stopped at
  its limit of 5,000 rows, in the hop walk or in the text arm. The read sorts
  structural kinds first and CI runs last, and edges past the cut do not compete
  for the budget.
- A failed observation traversal is not a graph row, because it happens during
  resolution: a read cut at its limit or a backend failure leaves the observation
  unable to commit and its parent not proposed, and sets `RetrievalDegraded`, so
  the answer carries the retrieval limitation.
- `graph_team_narrowing_undecided_paths` (raw
  `team_narrowing_undecided_paths:<n>`): under `scope.team_ids`, a path edge was
  dropped because an endpoint's ownership was absent, not current, or cut. The
  count is the distinct endpoints whose missing ownership removed an edge. The
  drop of an endpoint decided out of scope is scope and sets nothing. An edge
  with one end decided out of scope counts neither end, because that end alone
  removes the edge.

Both set `coverage.partial` and reach the client as coverage details, and each
floors a `complete` answer to `partial` (`applyCutGraphReadStatusFloor`, last in
`ApplyServedStatusFloors`, so fresh, reused and read-by-id answers alike). The
answer stands: this floor uses `floorKeepingNarrative`, the status-only swap, so
it states no narrative-withheld sentence and writes no lead prose. Each cause
adds one limitation sentence. `direct_judgment` and `deterministic_answer` are
server-composed and state the status, so `restateServedStatusHead` adds the
partial sentence to a head the server composed, as on any partial answer, and
leaves any other head as it is. `current_state` and everything the model wrote
stay verbatim. The floor never promotes and leaves `degraded`, `no_match`, a
clarification and a refusal as they are. `cohortTerminalCoverageCode` holds
neither code: they say nothing about a member set.

**Subject resolution under `scope.team_ids`** (the requested-team resolution change, lead ruling (i)/(ii);
`graphrank/team_narrowing_resolution.go`, decided by the same reach rule through
`ResolveDeps.TeamNarrowing`). The first decision runs as today. When it commits
nothing and offers at least one candidate inside the requested teams, the
candidates decided outside them leave the pool as scope (never an authorization
drop), and the pool is decided again. This is how a repository narrowing's
candidate admission decides: one candidate left commits, several stay ambiguous
among those. A candidate leaves only when every term it matched also matched an
in-team offer. A candidate the question names by identity (exact label, alias,
provider key), or one whose ownership is missing, never leaves. With no in-team
offer, today's offers stand, so the conversation never dead-ends. A commit
stands: the subject is what the question names (Anchor B). For an unrestricted
principal's team-only narrowing, the resolution census runs, as it does for a
repository narrowing; a project-only caller is never an unrestricted principal. Its satisfier narrower keeps the satisfiers inside the
requested teams' repositories (repository ownership only; a work item through a
linked pull request), and the `shadow_caller_narrowing` trace line names the
outcome. A team narrowing has no in-query census filter, so a single satisfier
outside the team still commits.

**A count of a repository's owning teams.** For a question about now, a read
that found no owner, was not cut, and found ownership projected for the org
(the active census holds a team, or the repository's own ownership edges name
one) is a certified zero, not a gap. Teams the ownership edges name that the
count leaves out ride the cohort as exclusions with a closed reason:
`inactive_team` (the source marks the team inactive) or `ended_assertion`
(the assertion ended). An assertion that has not started is counted, not
excluded; a team the caller may not read is never named. A historical
question never certifies a zero.

**A label-named repository anchor.** A count over a repository the question
names only by label is certified complete when the label resolved to exactly
that one repository: the commit gate is the exact label tier, the identity
lookup (`identity_lookup` on the commit decision digest) is `complete` or
`graph_lag` (the identity universe was read complete and a claimant it matched
is not in the graph yet), and no other candidate of a possible anchor kind
matched an anchor term by an identity mechanism. A truncated lexical search
refuses only beside an identity lookup that was not complete; `incomplete`,
`not_run_time_axis` and `not_wired` admit nothing.

**Code that follows the tree.** The team blocker rollup
(`devhealthfacts/dependencies.go`, `readTeamRollup`) places a blocked item in
the repositories its linked pull request rows name, never its own `repo_id`;
it reads the link with the same strict semantics as the project scope
expansion (the pull request must exist, pull-request-typed work items are not
issues) and names the weakest counted tier (`link_tier` per repository,
`repository_link_basis` per fact). Blocked items in no admitted link row are
disclosed in `blocked_work_items_without_link_count`. A team reaches work
through its `team_repo_ownership` rows AND through the projects it owns
(`team_project_ownership`): the issues of an owned project reach repositories
only through their linked pull request rows. The blocker total is the union of
both arms, an item in an owned repository and an owned project counted once,
and `project_blocked_work_items_current` says how many came through a project.
The pull request rollup counts an owned repository whole and a repository
reached only through an owned project by its linked pull requests alone
(`reach_basis`, `link_tier`, `project_reached_repository_count`); deployments,
incidents and metrics stay owned-repository rollups and name the
project-reached repositories they have no rows for (`not_applicable` with the
cause when nothing else was served). The as-of project chain
(`projectRepositoriesAsOf`) first counts the requested projects' work items
and, above its measured supported size
(`devhealthfacts/scope_expansion_supported_size.go`), refuses with the
`read_limit_exceeded` failure class before it sends any expansion statement;
each of its statements carries its reader name as `log_comment` and in the
read-budget Warn line. The
Unreachable-fact-family disclosure change fact-scope expander
(`devhealthfacts/chaos4099_scope_expander.go`, `projectRepositories`,
`projectRepositoriesAsOf`; `teamRepositories` in
`devhealthfacts/fact_scope_entity_tree.go`) follows the tree:
a project reaches repositories through its issues' linked pull request rows
(tier carried per target), a team through ownership rows and its owned
projects' linked pull requests. `incident` is a supported `SubjectKind`
with its own producer; it is not part of the tree.

**Wildcard authorization closed (2026-09-28):** the shared
predicate `graphrank.AuthorizedAttributes` no longer admits a node or edge
whose `authorization_repositories` is the `"*"` wildcard to a
repository-restricted caller (a specific repository list, including an owner
wildcard such as `acme/*`). Unrestricted callers (no list) and universal
callers (`*`) are unchanged. The one wildcard node a restricted caller keeps is
its own organization, identified by the reserved organization scope id in
`authorization_projects`. Before this, every project node (projection writes a
project's empty repository list as `"*"`), every pre-team-authorization-from-ownership-change team, every
project→team `OWNED_BY_TEAM` edge, and every node whose repository slug did
not resolve was visible to every restricted caller, and the engine then read
the project's facts (including other repositories' names and risk) for it.
Projects stay visible to a restricted caller through ownership:
`falkorgraph` substitutes, on each read of a principal-bearing adapter call,
the project's live ownership reach (the union of the repository lists of the
teams its current `OWNED_BY_TEAM` edges name) for its `"*"`
(`falkorgraph/project_reach.go`). The engine re-checks every committed root
against the same decision before the fact read
(`contextfabric/fact_root_recheck.go`). An unresolved repository slug is now
projected as a sentinel list that admits no repository, never as `"*"`
(`devhealthsource.repoAuthorization`).

**Team authorization (2026-08-28, the team-authorization-from-ownership change, MERGED #313) and cohort
retrieval (IN FLIGHT, not yet merged as of this writing):** team
nodes' `authorization_repositories` is now derived from `team_repo_ownership`
at projection time (never left empty — an empty list falls back to a shared
wildcard convention that over-exposed every team to every repository-scoped
principal until this fix, #313). Cohort discovery (`DiscoverContext`) still
sources members from `fulltextSearchNodes` only on `main` as of this writing
— #314/the cohort exact-name candidate change, which adds `ExactNameCandidates`/kind census so a termless
"which teams..." question can populate a cohort at all, is open but not
merged. Full corrected mechanism, the pipeline this feeds into
(ranking/drivers/Rows), and the score formula:
[context-fabric-subject-model-and-cohort-answers.md](context-fabric-subject-model-and-cohort-answers.md).

**Clarification:** the absence of a direct repository↔project
edge describes the **graph** projection only. `HealthProvider`'s new project-subject rollup
(diagram 4) reads `team_repo_ownership` directly off **ClickHouse** -- a
real per-team repository-ownership table this package had not read before
-- to chain `project -> team_project_ownership -> team_repo_ownership ->
repository` for the `compounding_risk_daily` repo layer. That is a
ClickHouse fact-producer join, not a graph edge: it does not add a
`REPO -> PROJ` edge to this diagram.

**Update (2026-08-30):** that zero-row gap also starves
`queryTeams`' authorization join above -- with no CURRENT `team_repo_ownership`
row, every Team node is stamped with the team-authorization-from-ownership change's fail-closed sentinel
(`acr-context-fabric:no-team-repository-ownership`) instead of real owned
repositories, so a repository-scoped principal (Ask Dev's only kind) is
denied every team and the North Star teams question always terminates
`no_match`. `deploy/local/trial-data.sh seed-team-repo-ownership` now seeds
CURRENT rows for the documented local trial org (`deploy/local/README.md`
traps #10) so a graph rebuilt on this plane authorizes teams as prod does;
run it once after `restore-clickhouse`, before `acr-projector rebuild`. Prod
itself is unaffected (real `team_repo_ownership` rows exist there since
2026-08-29 14:00Z) -- this closes the trial/kiac-only exposure.

**Update (2026-09-24): repository→team ownership is now a
graph edge.** `queryRepositoryTeams` (`devhealthsource/teams_projects_edges.go`)
projects `repository -OWNED_BY_TEAM-> team` from `team_repo_ownership`, the
ownership source of truth (never membership). One edge per
(provider, repo_id, team_id, source) group, id family
`relationship.v2:repository_team:` (provider and source are in the digest).
Validity follows the sibling project→team edge: earliest `valid_from`, ended
at the LATEST assertion's `valid_to` when that is closed (history, not a
tombstone). Provenance properties: `attribution_source`, `match_type`,
`is_primary`, `specificity`, `priority` -- no `attribution_confidence`,
because the table has no confidence column. `epistemic_status` is
`source_asserted` only for an asserted source
(`native`/`jira_legacy`/`provider_access`/`manual`) with an `exact` match,
otherwise `inferred`. A NULL `repo_id` row is omitted and counted
(`repository_team_rows_omitted_null_repo_id`); a `repo_id` with no `repos`
row still projects but is scoped to the orphaned-repository sentinel.
`TeamsProjectsSourceVersion` moved v11 → v12, so an already-projected
organization needs one rebuild to gain the edge. The "no direct
repository↔team edge" statements above are superseded by this; there is
still no repository↔project edge, and the project rollup rows work ClickHouse join is
unchanged.

**Update (2026-09-29): NULL `repo_id` rows resolve by name.**
The sentence above about NULL `repo_id` is superseded. The edge now reads
`team_repo_ownership` through `internal/contextfabric/ownershipresolve`, the
one rule the fact reads also use (the read_facts change K11, a port of ops teamscope
`RepoCondition`): a row's own `repo_id` wins; otherwise a (provider,
case-insensitive name) match in `repos`, proven by the join's `matched`
sentinel, makes the row an ordinary edge to that repository, scoped to the
repository's own slug. A row that still resolves to nothing (glob, ghost
name, provider mismatch) is omitted and counted per (provider, team, source)
group (`repository_team_groups_unresolved`). The group key is
(provider, resolved repo_id, team_id, source) -- `null_repo_name` left the
SQL, GROUP BY, row key and scan together, so a name row and an id row for
one repository are one edge, never a duplicate RelationshipID. A `repo_id`
with no `repos` row keeps the orphaned-repository sentinel (the fact reads
drop it; default pending a ruling). `TeamsProjectsSourceVersion` moved
v12 → v13: one rebuild per projected organization (operations.md). The team
node's `authorization_repositories` list was raw names at v13; since v15
 it is DERIVED FROM the repository -> team edge's own rows: the
per-(provider, resolved repository, team, source) latest assertion
(`repositoryTeamsGroupedSQL`: one `ownershipresolve` source with the
`valid_from <= now` arm, one latest order, one open predicate), aggregated per
team, canonical `repos.repo` slug, listed when any stream's latest is open. It
equals the set of open repository -> team edges by construction; future-dated
assertions are ignored by both.

**Stale doc comment found (report only, no Go edit per this work stream's scope):**
`internal/contextfabric/devhealthsource/teams_projects.go:54` and
`internal/contextfabric/devhealthsource/clickhouse.go:29` both assert,
in a the graph-lifecycle design-era comment, "live-verified zero project.v2:-shaped nodes
exist anywhere in that org's graph today." Project nodes are now projected with a
`project.v2:<provider>:<id>` canonical id; a rebuild has happened since that
comment was written. The comment is a historical decision record (why the version was
bumped) and is not wrong about *why*, but its present-tense "today" claim is
stale and could mislead a reader checking current graph state.

**Repository -> work items.** The members of a repository are the
issues its pull requests link to: the walk reads them from the graph over
`LINKS_PULL_REQUEST` (issue -> pull request), names the link tier per member
(`native`, `explicit_text`, `heuristic`), and counts the heuristic-only ones. A
link grants authority only when it is `native`: an issue with its own
repository is admitted by that repository's grant through a link of any tier,
and a repository-less issue is admitted for a repository-restricted caller
only through a native link to a pull request the caller is granted. The
`status` and `completed` member filters read the canonical work-item facts, not
the graph; `created` and `updated` are refused. Freshness limitation: the links
come from the last `work_graph_issue_pr` build in ops, so a link made since then
is not a member yet, and the answer says so. The rule is held by a differential
oracle, `TestChaos8667RepositoryWorkItemMembersGraphAgreesWithLibraryRule`
(`devhealthfacts/chaos8667_tree_member_oracle_integration_test.go`): it seeds
one ClickHouse organization, projects it with the real producer into a real
FalkorDB, and compares the graph walk with the issues linked to the same
repository's pull requests and filtered by the dev-health-go
`readers.WorkItemScopeSQL` relation, per principal. Each designed difference
(project ownership, the anchor gate, requested scope) is a named exception in
the test, asserted exactly.

**A requested repository scope refuses, and says so.** A subject
term whose match lies outside the requested repositories is not a candidate and
is not offered: the narrowing is the caller's. A terminal result states the
count of such subjects in a closed limitation, with no names, so the caller can
widen the scope. The count holds only subjects the caller's own grant admits
: a subject outside the grant never counts, because for it the
count is an existence oracle, and a subject inside the grant is no oracle. A
credential that names repositories or owners gets it: the access read narrows it
to the live inventory, so it is restricted at runtime. A web user's `*` grant
stays `*`, so it reads the whole organization and counts every
match outside the requested repositories. A project-only
caller never gets the count. A stored result that carries it is refused to a
reader of another grant by the grant check every stored read takes. A node
counts when the offer rule would admit it without the narrowing, in any arm that
finds a subject term, and a subject the resolution committed is not counted. A
comparison states the distinct subjects of both operands. The window confirmation runs before any search, so it has
nothing to state.

**A bare-name comparison of exact full labels resolves its kind.**
A comparison of two named sides that state no kind (`out_of_cut_unstated_kind`)
gets one check before the flat path, over the shared exact-name population
(`ExactNameCandidates`, read once for the check and the comparison it enables).
Each side counts the subjects whose name or label equals its first term,
case-folded; an alias match does not count. When every side has exactly one such
subject and all are one kind, the kind is resolved, not inferred: the pair runs
through `resolveNamedComparison` with that kind, as a stated kind does, and the
answer carries the service sentence "Both sides were read as repositories: ..."
(`ContextFabricExactLabelKindLimitation`). A truncated population, no match or
two matches on a side, or mixed kinds keep the kind question. The
comparison policy line carries `kind_basis` (`stated`, `exact_label`, `none`)
and, for a refused check, `kind_refusal`.

**A requested repository scope follows the link.** An issue is in
a requested repository scope when it is linked to a pull request of a named
repository, whatever its own repository: the scope is tested on the pull
request at the other end of the link, and the issue only against the caller's
grants and the rest of the request (`graphrank.AuthorizedThroughLink`, the one
predicate). It holds in every walk that crosses the link (the repository
work-item walk and the project deployment walk) and in the work-item census
under a requested repository scope: that census reads the handle's satisfiers
over the whole organization and keeps those that link into the scope. Since
Census-satisfier key change that is one graph read keyed on the census's own satisfier ids
(`falkorgraph` `linkScopedWorkItemsOf`): from those work items, their
LINKS_PULL_REQUEST rows to pull requests of a scoped repository, each row
decided by the repository walk's own rule (the repository and the pull request
by the node rule, the issue by `admitted`, a requested team narrowing per
repository, the strongest tier). Its cost is bounded by the ids and their
links, never by a repository's size. The repository walk of the scope
(`linkScopedIssues`) is kept as its test oracle only: on a real store, wherever
the walk is not cut, the keyed read's answer for any ids is the walk's members
intersected with them. The cross-check and the commit test the issue with the
same predicate. The census never filters a work item on its own repository
column. A keyed read that fails, or is cut at its bound (more than 5000 link
rows, kept below FalkorDB's result cap of 10,000, which drops rows past it with
no error; or a team narrowing it cannot decide), is no
census: the round reports it incomplete, and a terminal states that the pull
request links could not be read, never "No work item matched". A
repository-less issue still needs a native link under a requested scope. The
work items this request's link predicate admitted (every member of a repository
walk, a resolved work item the scoped census admitted on this call) are passed
to the fact read as `CanonicalFactRequest.LinkScopedSubjects`; their own facts
(status, title, completion) are read without the requested repository
selector, which would test their own repository column, and the caller's grants
still apply in the library. Every other read keeps the selector. Nothing is
carried to another request: a reused repository answer re-walks under the
current grants and scope, and a reused answer of another shape rechecks its
subjects with the requested scope. A work item the census admitted through a
text or heuristic link says so in the answer; it is never shown as native.

**A work item hint under a requested repository scope follows the link too
.** A hint that names a work item (a prior-result receipt, a
confirmed candidate, an engine carry, a caller's canonical id) is tested as the
census tests its satisfiers: `graphrank.AuthorizedThroughLink` for the grants
and the rest of the request, then the keyed link read for the repository part
(`graphrank.admitHint`). The issue's own repository column never admits it, so
a GitHub or GitLab issue tied to the scoped repository only by its own column is
not admitted by a hint. A failed, cut or unwired read admits nothing. An admitted
hint is recorded as the census records a satisfier, so the fact read and the
link-tier sentence treat it the same, and it commits on the caller's canonical
id, which client synthesis does not retract. The answer-reuse recheck is the one
exception: it keeps the issue's own node test, so a link admission is re-derived
by a fresh turn, never carried by a stored answer. The comparison receipt
binding still tests a work item operand against the whole requested scope.

---

## 4 — Fact data model

```mermaid
erDiagram
    FACT_CAPABILITY ||--|| FACT_PROVIDER : "Capability() declares"
    FACT_PROVIDER ||--o{ CLICKHOUSE_TABLE : reads
    FACT_PROVIDER {
        FactKind kind
        SubjectKind[] supported_subject_kinds
        bool requires_evidence
    }
    DRIVER_CATEGORY ||--o| FACT_KIND : "contextFabricDriverCategoryFactKind (1:1 map)"
    FACT_PLANNER ||--|| FACT_PROVIDER : "planFactReads: prune / narrow / run"
    FACT_SCOPE_RESOLVER ||--|| FACT_PLANNER : "expands ReadSubjects before planning"
```

**23 registered `FactProvider`s** (`internal/contextfabric/devhealthfacts`,
wired at `NewProviders`, `providers.go:14-37`; composed at
`internal/runtime/hosted/open.go:597`):

**Updated 2026-08-27:** two NEW v1-additive
FactKinds, `flow` and `landscape` (`flow.go`, `landscape.go`), following
Status-category fact-kind work's own "widen by a real table join, never a proxy" discipline.
Both are added to `statusCategoryFactKindComposition`'s `team` entry
(`chaos4347_status_category_composition.go`) — hand-merged with the project rollup rows work's
concurrent `investment` addition to the SAME entry, so `team` now composes
`{health, workload, readiness, investment, flow, landscape}` (all six).
`project`'s FIRST entry (codex R2 fix) composes every kind of
those six whose `Capability()` actually supports `SubjectProject` — which
is all six, since the project rollup rows work already widened health/workload/readiness/
investment to answer for a project directly (see the project rollup rows work update
below) by the time this ticket rebased onto it.

**Updated 2026-08-26/27 (the team-subject work stream, PR #300):** the
`metrics`/`continuous_integration`/`deployments` rows below are widened by
REAL table joins/reads, never by proxying one kind's data as another's —
see `metrics.go`'s package doc comment
(`internal/contextfabric/devhealthfacts/metrics.go:1-83`) and
`context-fabric-fact-scope.md` §11 for why this is architecturally
distinct from a `FactReadScopeResolver` expansion (the resolver grants a
disclosed READ permission onto a kind a capability does NOT itself
support; this widening gives the capability a genuine second/third
source for the SAME kind).

| FactKind | ClickHouse table | Supported subject kinds |
| --- | --- | --- |
| identity | `repos`, `work_items`; a repository fact also carries an `owning_teams` table (active teams that currently own it: `team_repo_ownership` ⋈ `teams`, never membership), capped per repository with `owning_teams_omitted_count` for the rest | repository, work_item |
| membership | `repos`, `work_items` ⋈ `repos` | repository, work_item |
| status | `work_items`; selector mode uses a same-statement `work_items` ↔ `repos` join; **+`work_item_transitions`** (a second, keyed read over ONLY the (repository, work item) pairs the scoped status read returned in the same request — no authorization relation repeated, same SETTINGS, probe limit one past the output bound): `status_since` is the occurred_at of the item's latest instant when the transitions of that instant (ordered by the status chain, as the ops readers order them) end in its current status, `status_duration_seconds` is measured at read time, `status_since_basis` is `transition_observed`, `no_transition_recorded` (no rows, or the item has no status) or `transition_inconsistent` (the latest instant ends elsewhere, holds more than 16 transitions, or is dated after the clock); null is never zero and never the creation time | work_item |
| work | `work_items`; selector mode uses a same-statement `work_items` ↔ `repos` join | work_item |
| actual_completion | `work_items`; selector mode uses a same-statement `work_items` ↔ `repos` join | work_item |
| blockers | `work_item_dependencies` (insert-only: a link the provider removed leaves its row, so every blocker read keeps only rows no writer item has synced past without rewriting them, the ops `RelationIsCurrent` rule in `internal/contextfabric/relationcurrent`, the same rule the graph projection (`devhealthsource` `queryWorkItemDependencies`) applies: it retracts the edge at the time the link ended and bumps the source version so a rebuild drops edges projected earlier; `blocker_dependencies_writer_unresolved_current` counts kept links whose writer could not be derived); team: ⋈ `work_items` over the repositories the team owns (`team_repo_ownership`), counting OPEN blockers only (blocking item not done or canceled; `blocker_status_basis`), the excluded edges counted apart; `oldest_blocked_age_days` = whole days from the earliest known edge start (`relation_started_at`, else the first sync that wrote the relation, `work_item_dependency_first_seen`; never an item's creation time) to read time, with `oldest_blocked_age_basis` `exact` (every open edge has the provider time) or `lower_bound`, and `oldest_blocked_age_unavailable_reason` (`none_open` / `no_relation_start` / `start_unavailable` when the age statement failed and the counts are still served) instead when no age is known | work_item, **team** |
| required_children | `work_item_dependencies` (insert-only, like blockers: a non-blocks link the provider removed is no longer served. The read applies the graph projection's end rule through `relationcurrent.NonBlockerCurrentSQL` (`ProjectionRowsSQL`: ended and not a kept kind), so a link whose writer item or both items synced past without rewriting it is dropped, a link of a kept kind is never ended, and a link whose writer is unknown stays while only one item was read again; `external_issue_key` links are ignored) | work_item |
| pull_requests | `git_pull_requests` (`state`: member state and drivers); team: rollup over the repositories the team owns, with a `pull_requests_by_state` table (repository, stored state, count; a state with no pull request has no row); a team read serves no fact per pull request unless the question asks for pull requests (status filter or pull request members) | pull_request, **team** |
| reviews | `git_pull_request_reviews` | pull_request_review |
| continuous_integration | `ci_pipeline_runs` (per-run status); **+`cicd_metrics_daily`** (repository aggregate) | ci_pipeline_run, **repository** |
| deployments | `deployments` (per-deployment status/environment); **+`deploy_metrics_daily`** (repository aggregate); team: rollup over owned repositories | deployment, **repository, team** |
| incidents | `operational_incidents` (`status`: member state and drivers); team: rollup over owned repositories | incident, **team** |
| metrics | `repo_metrics_daily` — **own raw query (not `readers.ReadRepositoryMetrics`, which collapses to one row), `daily_metrics` per-day Rows table over the caller's own evidence window (explicit Start/End verbatim, else the platform's 90-day default policy width — the repository rows change)**; **+`team_metrics_daily`** (team, direct, still one-row scalar); **+`team_project_ownership` ⋈ `team_metrics_daily`** (project, summed-counts rollup); **window change failure rate (repository; team = one rate over the union of its owned repositories): `repo_change_failure_daily`, the counts of every stored day in the window summed and one rule applied, never an average of daily rates; `change_failure_rate_state` is `measured`, `not_applicable_no_deployments` or `unknown_no_incident_evidence` (no rate for the last two, so a repository that deploys with no incident evidence never reads 0) and `change_failure_link_tier` is `native` or `heuristic`**; `revert_rate` is a per-day `repo_metrics_daily` value whose NULL days are not applicable (not zero), and a coverage reason names how many days lacked it | repository, **team, project** |
| health | `compounding_risk_daily` — scalar `severity`/`compounding_risk` **+ `risk_rules` Rows table, one row per formula component (churn/complexity/ownership/review norm × weight)**, repository and team; **+`team_project_ownership` ⋈ `compounding_risk_daily` (team layer) and +`team_project_ownership` ⋈ `team_repo_ownership` ⋈ `compounding_risk_daily` (repo layer, one hop further), both landing in one `risk_breakdown` Rows table (project); the repo layer resolves an ownership row with no `repo_id` by repository name (`ownedRepositoriesSource`)** | repository, team, **project** |
| workload | `capacity_forecasts`; team: the same latest row's p85/p95 days, the three percentile dates, `simulation_count`, and its fixed-scope completion distribution as a `distribution` table (`completion_days` key; `runs`, `cumulative_share` measures, the share copied from ops `binsToModel` and held to it by the `forecast-oracle` CI job), with `completion_distribution_state` (`available`, `not_stored`, `no_run_within_horizon`, `over_limit`, `malformed`, `scope_ambiguous`, `unmatched`) on every team fact; **+`team_project_ownership` ⋈ `capacity_forecasts`, per-team `team_breakdown` Rows, never summed/averaged (project)**; project: `latest_run_day` is the day of the organization's newest forecast run, and a project whose freshest forecast `day` is older is served `stale` (that run did not forecast it again; its `backlog_size` is the in-progress count of its own day, never zeroed) | team, **project** |
| investment | `work_unit_investments` only (the deprecated `investment_metrics_daily` is read for no subject and is no longer declared in `devhealthschema`); **project (D5932): ONLY the canonical theme mix (`work_unit_investments`, owning-team roll-up or the project's own attribution); NO `team_breakdown` and none of the legacy `investment_metrics_daily` day fields are served for a project, and a project with no canonical mix serves no fact but a named coverage reason `investment_project_no_canonical_mix`**; **+`work_unit_investments` ⋈ `work_item_team_attributions`, the CANONICAL 5-theme distribution — `theme_*`/`theme_quality_bugfix`/`prior_theme_*` SCALAR fields on the SAME team fact, never `investment_metrics_daily`'s deprecated legacy taxonomy; see §7**; **Team-investment-mix change: the team mix is now the SUM of its OWNED repositories' mixes (`team_repo_ownership`, once per repo per team), no work-item majority vote, plus a declared `theme_breakdown` table (allocation_breakdown)**; **Repository-theme-breakdown change: on a single-team read the team fact also serves the declared detail table `repository_theme_breakdown` (one row per (repository, theme) with effort; owned repositories whole, project-reached repositories by their linked pull requests only through a per-(team, repository) linked read; each repository named by its `repos` handle; row bound 320; withheld, with `devhealthfacts.repository_theme_breakdown_withheld`, for a nameless repository, a cut linked read, or more than 320 links)**; **+repository scope: `work_unit_investments` effort split across the repos of its PR refs by PR-ref share (partition; unresolvable refs null-carrying; `repo_id` fallback when no PR ref), emitted as `theme_*` scalars + a declared `theme_breakdown` table with source/attribution provenance**; **Read_facts change: the repository/team mix reads the latest work-unit set ops' `LatestWorkUnitInvestmentsSource` reads (superseded units excluded via `work_unit_supersessions`, only the latest complete membership run, a NULL latest `repo_id` kept NULL), and a `team_repo_ownership` row with no `repo_id` resolves by (provider, lower-cased name) against `repos` as ops `teamscope.RepoCondition` does (`ownedRepositoriesSource`, also used by the project theme mix)**; **Newest-daily-row pin's project `team_breakdown` investment row (legacy day sums) was removed by the investment team-breakdown removal; `FactMetrics`' own `team_breakdown` is unchanged**; **organization: the canonical theme mix over every work unit of the organization, with an `unattributed_effort_share` for effort that reaches no resolved repository (withheld from a repository-restricted caller, who gets a named reason instead of a partial total)**; **ownership is read as synced, not historical: an ownership row counts for a window when it has not ended before the window start (`valid_from` is a sync stamp, never a window filter), disclosed by `investment_ownership_as_synced`, and an empty team window names `investment_team_no_owned_repository` or `investment_team_no_unit_in_window`, and a team whose owned repositories hold units that all have no theme weights names `investment_team_effort_not_measurable` with the unit count (no fact, no zero mix; an unmeasured or capped unit is not told apart from a measured zero)**; **a team with no work unit in the window and pull requests in its repositories (window: created before the end, not merged or closed before the start; none on the current axis), none with an admitted `work_graph_issue_pr` link (a known provenance tier for the pull request, where an explicit_text or heuristic row counts only when its issue has no native row in the team's repositories; a native row of the same issue in a repository nobody asked about is a named gap; the linked work item's type is not read; the decision is logged as `devhealthfacts.team_pr_link_state_native_first`), names `investment_team_prs_without_linked_work` with the pull request count and says only that no pull request in the window has an admitted link; a team with no pull request or any linked pull request keeps `investment_team_no_unit_in_window`**; **Current-axis windowing change (lead ruling on DW0): the current axis takes a window, as every window-bound rollup does (`resolveRollupWindow`, the metrics rule): the answer's committed evidence window when it carries one (any provenance), all history for `all_time`, else the platform default of the trailing 90 days ending at 00:00 UTC today, disclosed by `investment_default_window`; the window bounds the work units (each counts whole in the window that holds its end stamp) and the pull requests behind an empty team's `investment_team_prs_without_linked_work` cause, and the rest stays the current axis (currently-owned ownership, no prior-window comparison, the current-axis empty-read reason, `population_window` `current`), and its stored-history span reason names the earliest stored unit but not the window's clock-derived bounds**; **Owning-team roll-up disclosure (the project theme-mix roll-up decision A, a disclosed roll-up): a project fact served the owning teams' roll-up carries `project_own_work_unit_count` (the project's own work units in the window: 0, or units with no measurable effort; an evidence-gated unit counts), the fact field `project_own_uncategorized_unit_count` (how many of those are evidence-gated; not on the claim) and the coverage reason `investment_project_owning_team_rollup` with both unit counts, naming the gated part when there is one; every served investment claim whose grounding fact names an `investment_mix_source` carries the contract field `investment_mix` {`investment_mix_source`, `rollup_basis`, `work_unit_count`, `project_own_work_unit_count`}, set by the server after every claim is minted (`discloseInvestmentMix`), never draft-authored, and copied onto the answer projection's key facts**; **the widest window is per kind (`data_catalog` `facts.kinds[].max_window_days`; a wider request is refused with `window_beyond_kind_max`), and a window that starts before the stored history is served over the stored span with `investment_window_beyond_stored_history` (organization) or `investment_project_window_first_unit` (the project's own earliest linked unit)**; **a direct read may ask for the work units behind the allocation (`units` argument: page of 100, at most 150, `next_cursor`; a `work_unit_page` summary fact and one `work_unit_share` fact per unit; an organization unit whose effort reaches no resolved repository carries `unattributed_no_resolved_repository`)** | team, **project**, **repository**, **organization** |
| readiness | `estimate_coverage_metrics_daily`; **+`team_project_ownership` ⋈ `estimate_coverage_metrics_daily`, per-team `team_breakdown` Rows, never summed across work scopes (project)** | team, **project** |
| operational_deficiencies | `recommendations_daily` | team |
| source_health | ops `sourceHealth` root via the direct-read operation runner (no ClickHouse table) | organization |
| flow | `work_item_metrics_daily` (team, per-scope Rows; `work_item_cycle_times`'s flow_efficiency is DELIBERATELY NOT read -- ops sink omits it, see flow.go's doc comment); **+`team_project_ownership` ⋈ `work_item_metrics_daily`**, summed/averaged across a team's own (provider, work_scope_id) rows into one row per team (project, codex R2 fix); **+`repo_metrics_daily`** (repository, PR pickup/review timings, distinct shape) | team, project, repository |
| security_alerts | `security_alerts` (newest stored version per alert; open states `open`/`detected`/`confirmed` only) joined to `repos.provider` — counts by source and severity, repository only; closed alerts and secret scanning are `not_collected`, a provider with no security source (Jira, Linear) is `not_collected`, and a repository with no stored rows is `no_alerts_stored_collection_state_unknown`, never zero | repository |
| file_hotspots | `file_hotspot_daily` (ReplacingMergeTree by computed_at; rows of the repository's latest `(day, computed_at)` run inside the window, read through the run projection) plus an existence check on `file_complexity_snapshots` — the top 10 files per repository by stored `risk_score`, with the run size; repository only; a repository with no row says `no_hotspot_rows_in_window`, a repository with no complexity snapshot serves cyclomatic fields null and says the score reflects churn only |
| landscape | `ic_landscape_rolling_30d` aggregated to team, one copy of each identity's stats — never per-identity (no person-to-person ranking); a read of two or more teams whose own latest days differ also carries `common_live_day` (latest day every team has live rows for >=2 identities; only an offer for the refused quadrant); **+`team_project_ownership` ⋈ `ic_landscape_rolling_30d`** (project, owning-teams rollup) | team, project |
| commitment | `projects` (`target_date`, `state`, `state_source` as stored) ⋈ the project's issues in `work_items` FINAL (resolved project key, never an issue repository column or key prefix; latest row per item; caller-authorized items only) ⋈ `sprints` FINAL on (provider, `sprint_id`): provider-stated dates and raw counts as of the request day (`as_of_day`, the UTC date, so a client input does not move with the clock; `items_open` counts only the known open statuses backlog, todo, in_progress, in_review, blocked; an unknown or empty status is `unknown_status_count`, never open; `items_past_due_open` = known open and `due_at` before the start of `as_of_day`; `items_unreadable_count` = the project's issues the caller cannot read, a count only, and with any such issue and no stated date `commitment_status` is left out, never `none_stated`; a github project carries `iteration_basis` `not_collected` because Projects iterations have no sprint row, and with nothing stated it carries no `commitment_status`, never `none_stated`; `sprint_refs_unresolved` counts issues whose `sprint_id` names no sprint row with an end date, with `sprint_refs_unresolved_reason` `sprint_not_found_or_without_end`, and with nothing stated such a project also carries no `commitment_status`; `issue_due_dates` lists up to 25 of the project's caller-authorized dated issues as `work_item_id`, `due_at`, `status` and `past_due`, known open issues with a `due_at` before the start of `as_of_day` first, then by `due_at`, and `issue_due_dates_truncated` is true when more dated issues exist; the table is left out when no authorized issue has a `due_at`), the sprint end named by kind (`cycle` linear, `milestone` github/gitlab, `sprint` jira), `commitment_status` `stated` or `none_stated` (`none_stated` only when the project has readable issues, every issue is readable and nothing states a date; no issue rows serves the zero counts and no status), never a risk verdict; current axis only | project |

**Updated 2026-09-15 (request-carried work-item repository scope).** The
status, work-title, and actual-completion providers now share this bounded
path. `RequestedScope.RepositorySlugs` is copied into the canonical request
and then into `FactQuery`; it remains separate from the resolver's `Scope`
and from model-authored requirement parameters. The adapter translates the
current principal and current request into the typed reader selector sets.
The reader package renders one statement with the organization-qualified
`work_items` ↔ `repos` relation. The adapter supplies typed slug/owner
selectors and wildcard flags. The reader evaluates them against current
`r.repo` metadata, with repository-presence guards; it does not perform a
separate metadata lookup. The library's optional ID-only mode is a separate
compatibility path and is not used by this adapter.

```mermaid
flowchart LR
    REQ["InvestigationRequest<br/>RequestedScope.RepositorySlugs"] --> CFR["CanonicalFactRequest<br/>owned raw copy"]
    CFR --> BFQ["buildFactQuery"] --> FQ["FactQuery<br/>RequestedRepositoryScope<br/>separate from Scope and Parameters"]
    FQ --> AD["workItemRepositoryAuthorization<br/>current Principal + request"]
    AD --> TS["typed Granted / Requested<br/>RepositorySelectorSet"]
    TS --> SQL["WorkItemScopeSQL<br/>bound slug/owner selectors + presence guards<br/>same-statement LEFT JOIN repos AS r FINAL"]
    SQL --> READ["status / title / actual-completion<br/>WithScopeAndRowLimit"]
    READ --> BOUNDS["SETTINGS: physical rows 8192<br/>memory 64 MiB · threads 1 · result 201<br/>native limit failures throw"]
    CTX{"context deadline"} -->|"remaining ≥ 1 second"| SEC["server max_execution_time =<br/>whole-second floor"]
    CTX -->|"remaining < 1 second"| REFUSE["bounded refusal before query<br/>never rounds upward"]
    SEC --> BOUNDS
```

The content reader intersects the requested work-item identities with the
principal and request selector predicates. A current principal is
re-evaluated for each content read, and
the request selector is not carried from a prior query. A canceled or already
expired context returns its context error before statement execution. A live
sub-second budget is refused because the released reader API accepts only
whole-second server execution ceilings; longer deadlines use the floored
server value and the client context remains an additional bound.

The resource constants in `workitem_scope.go` are shared with dormant
membership S1: 8192 physical rows, 64 MiB of query memory and one requested
query thread, supplied through typed reader settings. The policy is
independent of fixture size. It does not
promise that every valid history or storage layout fits. A native limit
failure is a failed content read, never a successfully measured partial
stream. The thread setting is per statement and does not change the shared
client pool or server defaults.

**`FactMetrics` serves the window PR cycle time beside the repo-day median.** `window_pr_cycle_hours_median` (hours) with `window_pr_count` is the median of `merged_at - created_at` over EVERY pull request merged in the window (`git_pull_requests FINAL`, merged rows only, one weight per pull request), for a repository subject and for a team subject (one median over the union of the pull requests of the repositories the team owns, never a combination of per-repository medians). Both fields are absent when no pull request merged in the window: never 0, never carried from an earlier window. Never average, or take the median of, the daily `median_pr_cycle_hours` to build a weekly or monthly value; read this field. Project and organization subjects do not carry it.

**A team subject's pull-request, blocker, incident and deployment facts are rollups over its owned repositories.**
Each fact carries `rollup_basis = team_owned_repositories`, the owned set
(`team_repo_ownership`, resolved once for all four kinds, never membership) and
the per-repository counts. A team that owns no resolvable repository is
`not_applicable`, not a measured zero. The per-repository tables
(`owned_repositories`, `repository_breakdown`) ride only on a read of one team;
a read over several teams serves the totals and counts alone, and the fact says
so with `repository_tables_basis = omitted_multi_team_read` (`included`
otherwise). Blockers count a blocker edge only while the blocking item is open
(not done or canceled, `blocker_status_basis = open`) and count the excluded
edges apart; the repository of an edge is the repository of the blocked work
item, so this rollup is an activity proxy, not tree membership.

**`FactMetrics`'s project rollup never averages a rate across
differently-sized teams.** Additive counts (commits, after-hours/weekend
commit counts) are SUMMED across the project's current owning teams
(`team_project_ownership`, `valid_to IS NULL` / as-of the requested
instant); each team's own rate (e.g. `after_hours_commit_ratio`) rides
unmodified in a new per-team `team_breakdown` field instead, disclosed via
a `rollup_basis` field on the fact. This is what
`ContextFabricClaimedFact.Rows` / `ContextFabricProjectedFact.Rows`
(new, additive, `context_fabric_types.go` / `context_fabric_answer_projection.go`,
Status-category fact-kind work) exist for: a renderable table on a fact/claim whose evidence
is genuinely a set of rows, not a lossy single scalar. Deliberately does
NOT touch `ContextFabricScalarValue` itself (also the projection-write
contract's property-value type, which documents "nested objects and
arrays remain disallowed" as a deliberate invariant for THAT surface).
**Updated 2026-08-27: now wired into synthesis.** A driver's
cited claim now carries `Rows`: `attachCanonicalRows`
(`internal/contextfabric/model_runtime.go`), the one place a `ClaimedFact.Rows`
is ever set, copies it verbatim from the canonical fact each claim cites,
immediately after `SynthesisDraft.ValidateAgainst` passes.
`answerprojection.Project` carries it through unchanged (`project.go`'s
`projectDrivers`, unchanged since #300).

**Updated 2026-08-31 (the declaration-driven render-shapes work / S6): the rows now say what they ARE.**
`ContextFabricClaimedFact.table` / `ContextFabricProjectedFact.table` (new,
additive, OPTIONAL) carry the producer's the FactTable declaration change `FactTable` declaration —
`shape` (`time_series` / `breakdown` / `ranking`), the COMPOSITE `key`,
`measures`, `order_by` — beside the rows they describe. `canonicalFieldTable`
reads it off the SAME field `canonicalRowsField` chose for the rows, so the
declaration and the rows can never come from two different fields: a
divergence there would be invisible on the wire and would make the
declaration a lie rather than a guard. Absent means undeclared, and an
undeclared table is never charted (§8).

**Updated 2026-11-02: a measure states its unit.** The table
declaration gains an optional `measure_units` list, one `{measure, unit}` per
measure whose producer declares a unit from the closed vocabulary `count`,
`ratio`, `hours`, `days`, `points`. The unit comes from the producer's own
column declaration (`FactColumnDeclaration.Unit`), never from the model and
never from the rows: `finalizeResult` replaces whatever a claimed table carries
with `DeclaredMeasureUnits` over the engine's fact declarations, on both `table`
and `time_series_table`, before any render shape reads them. A declared token
outside the vocabulary (`axis`, `score`, `share`, `loc`, `lines`, or none) is not
served, so that measure has no unit on the wire, and a consumer adds none. Each
served token has a word in the label registry under `measure_unit:<unit>`.

**Updated 2026-11-02 (the render-shape ruling ruling 4): a fourth shape,
`distribution`.** A completion forecast is one entity's Monte Carlo outcomes,
one row per distinct day to the ops 365-day horizon; the largest latest
forecast on askdev-1 has 359 rows (37,457 row bytes and 1,077 cells as the served
table, keyed by `completion_days`, encodes them). The claimed-fact row cap is one cap for every table (64), so a
`breakdown` cannot carry it: `TestABreakdownCannotCarryAWholeCompletionDistribution`
shows the refusal. Raising 64 for every table was ruled out, so the shape has
its own cap: `ContextFabricClaimedFactDistributionMaxRows` = 366 (days 0 to
365), enforced by `ContextFabricClaimedFactRowsMax(table)` and in the published
schemas by an `allOf` clause that holds every non-distribution `rows` to 64.
The combined cell (2,048) and byte (262,144) bounds still apply unchanged. A
distribution declares exactly one key column, an integer on every row, strictly
ascending. It is never cut: the answer-size row cut withholds a distribution
over its cap whole, table and declaration together
(`tables_distribution_withheld` on the truncation line), and a producer serves
a distribution past its cap as a state, not a shorter table. A team's
`repository_theme_breakdown` is withheld whole the same way (the team sankey change,
`tables_repository_flow_withheld`), because a cut can take every link of one
theme while every other theme still adds up. Adding a value to
the frozen `ClaimedFactTable.shape` enum is a contract change: an MCP client
that cached the previous output schema, and ask-dev on its previous pin,
refuse an answer that carries the new shape until they move. So the
workload provider emits the distribution only when the deployment sets
`ACR_CONTEXT_FABRIC_COMPLETION_DISTRIBUTION_ENABLED` (default off,
`ProviderOptions.CompletionDistributionEnabled`), turned on only after the
ask-dev pin, the web pin and the web deploy hold the shape. Off, the team fact
still carries the row's scalar percentiles, dates and run count, and nothing
about the distribution: no table, no state, no horizon.

**Updated 2026-11-04: a forecast of some of a team's work scopes
says so.** A team is forecast under several work scopes at once and the
workload provider emits one fact per scope. A claim states one of them, so an
answer that claims fewer scopes than the team has must not read as the team's
forecast. `discloseForecastScopes` (after `discloseCompletionForecast`, from the
facts already read, no new query) sets `scope_count` on each forecast summary:
the number of the claimed team's scopes the read held, this scope included, and
`scope_count_at_least` when the workload read was truncated (a floor). When a
team's claims cover fewer scopes than that count, it adds one service-authored
limitation and sets `coverage.partial`, e.g. `This forecast for team "Fullchaos"
covers work scope "CHAOS" only: 1 of the team's 14 work scopes. Left out of this
answer: 13 work scopes.` The sentence is recognised by
`IsContextFabricForecastScopeLimitation`, so no composer displaces it. A team
whose scopes are all claimed, or that has one, gets the count and no sentence.
This discloses which scopes were used; it does not choose a forecast source, so
the question whether a team answer should use the capacity page's team-wide
forecast, one named scope, or a table of all scopes stays open. It
widens the forecast summary (optional fields, absent when unknown): ask-dev and
web move by pin before the count is drawn.

```mermaid
flowchart LR
    DECL["producer declaration<br/>FactColumnDeclaration.Unit<br/>(devhealthfacts/fact_field_declarations.go)"]
    FIN["finalizeResult<br/>withDeclaredMeasureUnits<br/>replaces measure_units"]
    TBL["claimed_facts[].table / .time_series_table<br/>measure_units[] = {measure, unit}<br/>unit ∈ count · ratio · hours · days · points"]
    VAL["ContextFabricClaimedFactTable.Validate<br/>measure ∈ measures, once<br/>unit ∈ closed vocabulary"]
    WORD["vocabulary_labels<br/>measure_unit:&lt;unit&gt;"]
    DECL --> FIN --> TBL --> VAL
    TBL --> WORD
    DECL -. "token outside the vocabulary" .-> NONE["no entry: no unit shown"]
```

**Updated 2026-11-02: a daily series states its cadence.** The
table declaration gains an optional `cadence`, a closed vocabulary with one
member, `day`: one row per UTC calendar day, every key value a date written
`YYYY-MM-DD`, no day repeated. It is stated only on a `time_series` table, from
the producer's daily-series declaration (`FactFieldDeclaration.DailySeries`), and
only when the served rows keep it (`ContextFabricClaimedFactTable.CadenceAligned`,
the same rule the validator holds every served table to). A day with no row
between two served rows is a day with no stored row, never a zero, so a consumer
may break the line there; with no cadence it joins consecutive points, as before.
A daily table whose rows do not keep the cadence is served without one and
counted on the render shape selection line
(`render_shape_tables_cadence_withheld`).

```mermaid
flowchart LR
    DS["producer declaration<br/>FactFieldDeclaration.DailySeries"]
    FIN["finalizeResult<br/>withDeclaredCadence"]
    ALIGN{"time_series AND<br/>rows keep one row per day?<br/>(CadenceAligned)"}
    YES["table.cadence = day"]
    NO["no cadence<br/>render_shape_tables_cadence_withheld += 1"]
    VAL["validator: cadence only on time_series,<br/>rows keep it"]
    DS --> FIN --> ALIGN
    ALIGN -->|yes| YES --> VAL
    ALIGN -->|no| NO
```

**Correction, same day (the producer-rows synthesis change follow-up):** the paragraph above
originally claimed "the prompt itself was NOT changed -- the model is never
told Rows exist." That was never actually true and was never verified
against the running code: `synthesisInputFromDomain`
(`internal/contextfabric/genkitruntime/runtime.go`) put `input.Facts.Facts`
straight into the `canonical_facts` prompt payload, unfiltered, since
Status-category fact-kind work (#300) first added `FactValue.Rows` -- any producer's
Rows-shaped field (by the flow-and-landscape fact-kind change, six of them: health/workload/readiness/
investment/flow/landscape) was serialized to the model verbatim. This is
exactly what taught the model to echo a fabricated `Rows` array back onto
its own `ClaimedFacts`, which `ValidateAgainst` unconditionally rejects --
the kiac pilot rev 19 3/3 `synthesis_rejected` 422s (the producer-rows synthesis change diagnosis,
19:10 08-27), live-reproduced again through the Workbench during this
follow-up. The fix: `modelFacingFacts` (same file) drops every Rows-shaped
field from the canonical facts BEFORE they reach the prompt -- the model
still sees every scalar field on the same fact, just never the table --
and `StripModelAuthoredClaimedFactRows` (`internal/contextfabric/model_runtime.go`)
tolerates (strips, with `cf_model_rows_stripped` telemetry) a claim that
still authors `Rows` despite that, rather than rejecting the whole answer.
`ValidateAgainst` itself is UNCHANGED and still rejects a model-authored
`Rows` unconditionally (defense in depth); `diagnoseSynthesisDraftBound`
now mirrors that check so a bypass of the strip is at least diagnosable
(`violated_bound`/`claim_index`, logged server-side, not only in the
response body). The SYSTEM prompt template text (`synthesisSystemPrompt`)
is unchanged, but `modelFacingFacts` genuinely changes what bytes
`synthesisInputFromDomain` sends the model -- codex R1 correctly flagged
that as a "prompt change" under this constant's own standing rule, since
the reuse key binds on it: `DefaultSynthesisPromptVersion` moved
`v12` -> `v13` so a row saved under the OLD (Rows-visible) payload can
never satisfy a reuse lookup as though it were generated under the NEW
(Rows-excluded) one. The sidecar's own answer-rendering
closure test (`internal/sidecar/render_answer_untrusted_test.go`) still
carves out the render-layer half of this: a claim can now carry Rows, but
nothing in `dev-health-web`/Ask Dev renders them yet (see
`context-fabric-fact-scope.md` for the exact projected shape a renderer
would consume).

**Gated off: `evidence` (1 kind, not 8).** `doc.go:37-46` and
`providers_test.go:48-52` name exactly one deliberately unregistered
`FactKind` — no ClickHouse table maps honestly to it (`report_provenance`
exists but is empty in every environment; no subject-ID convention for
`artifact_id`/`plan_id`). `internal/contracts/v1/context_fabric_types.go:313-332`
declares 20 `ContextFabricFactKind` members total: the 19 above + `evidence`.

**Stale claim found:** `internal/contextfabric/AGENTS.md`'s WHERE-TO-LOOK
table (line 45) reads "ClickHouse-backed `FactProvider`s; 8 fact kinds gated
off (no canonical source)." Only 1 is gated off in code today. The "8" most
likely conflates with the 8 unread CH tables below — report to team-lead;
not corrected in this PR (docs-only, different file, out of this page's
scope, flagging per this lane's discrepancy-reporting mandate).

**Update (PR #300): 3 of the original 8 CH tables now have a
reading `FactProvider`** — `team_metrics_daily`, `cicd_metrics_daily`,
`deploy_metrics_daily` (see the widened table above). Their production
column types were verified LIVE off the kiac trial ClickHouse
(`system.columns`, `kubectl exec` into the `trial-clickhouse` pod, ns
`acr-trial-data`) and added to `devhealthschema`'s shared production
declaration, not inferred from the ops migration files alone.

**Historical count, no longer current:** this paragraph once listed 5 CH tables
with no reading `FactProvider`. Today `work_item_metrics_daily` is read by
`flow`, and `repo_change_failure_daily` (never in that list) by the window
change failure rate; `dora_metrics_daily`, `issue_type_metrics_daily`,
`user_metrics_daily` and `ai_impact_metrics_daily` are read by no provider
and are not declared in `devhealthschema`. **Correction to this
page's own earlier text:** `dora_metrics_daily` is keyed by
**`repo_id`**, not `team_id` (`repo_id UUID, day Date, metric_name String,
value Float64` — verified against both the ops migration
(`023b_dora_metrics.sql`) and the live kiac schema) — an earlier framing
of this table as team-scoped was wrong; it was out of scope for the
metrics team/project widening for exactly that reason, not merely
unstarted. (One unrelated hit remains: `cicd_metrics_daily` also appears
in a trial-harness table-name classification map,
`internal/runtime/hosted/frontier_trial_live_test.go:1459`, explicitly
commented as not a read or a schema declaration — that reference is
unrelated to the new FactProvider read path above.)

**Category → FactKind is a 1:1 map today, and that is the status-category fact-kind work's other
half.** `contextFabricDriverCategoryFactKind`
(`internal/contracts/v1/context_fabric_types.go:483-498`) maps exactly 14 of
16 driver categories to exactly one `FactKind` each (`relationship` and
`narrative` map to none — no canonical fact backs either judgment kind).
Because the map is 1:1, `status` routes only to `FactStatus`
(work_item-only, per the table above) — a repository- or project-scoped
"status" question has no fact route by construction, not because the
subject is unreachable (diagram 3 shows it usually is reachable). Ruled
2026-08-26 (`cf-rulings.md:316`, chris): a new v1 `FactKind` (working name
`project_status`) or a widened `StatusProvider.SupportedSubjectKinds` is the
fix, lane's choice; approved in principle, implementation "Phase 2 held
pending trial-case validation" as of 17:42 PDT — **not yet in
`context_fabric_types.go` on `main`**.

**Correction (flagged by the team-subject work stream, not fixed in this PR — out of this
work stream's scope): the paragraph above is now stale.** The status-category work stream's fact-kind work
PR #298 (`internal/contextfabric/chaos4347_status_category_composition.go`)
merged as `1e9815c7`, ahead of this page's own cited baseline `569f0f39`.
It does not touch the 1:1 `contextFabricDriverCategoryFactKind` map itself,
but adds a composition step (`composeStatusCategoryRequirements`) between
that map and the providers: a resolved-subject-kind repository/team
`status` requirement now expands into repository→{metrics, health,
identity} / team→{health, workload, readiness} before planning, so
"status routes only to FactStatus" is no longer true post-resolution for
those two kinds (work_item stays 1:1). The `project_status`
new-FactKind-vs-widen-`StatusProvider` decision above is unaffected and
still open — that is a separate, still-unbuilt slice
(the project-subject work stream, the subject-pool reachability fix reachability work is currently ahead of
it in that lane's queue).

**Update (4347-A, routing slice):** `statusCategoryFactKindComposition`'s
`SubjectTeam` entry now also composes `FactInvestment`, so the team leg of
the paragraph above was `team→{health, workload, readiness, investment}`
at this ticket's own tip; the flow-and-landscape fact-kind change (rebased on top, see above) adds
`flow`/`landscape` to the same entry and adds the first `project` entry.
Repository's set is unchanged.

**Update (4347-A, producer slice — completes this ticket):**
investment/workload/readiness/health (see the widened table above) all now
answer for a **project** subject directly, by a real
`team_project_ownership` join (health also chains one hop further through
`team_repo_ownership`) -- the SAME real-join pattern `metrics.go` set for
`FactMetrics` in the status-category fact-kind work, never the `FactReadScopeResolver` activity-proxy
route. Unlike `FactMetrics`' commit counts, none of these four sum or
average across owning teams (investment is no longer one of them for a project: its `team_breakdown` is gone, the investment team-breakdown removal; it carries only the canonical theme mix): each source table partitions by a dimension
(`investment_area`/`project_stream`, `work_scope_id`, or the forecast's own
Monte Carlo statistics) that would be meaningless mixed across teams, so
every other project-level fact instead carries a `team_breakdown` (or, for health,
`risk_breakdown`) `Rows` table with each contributing team's (and, for
health, repository's) own row verbatim, disclosed via `rollup_basis`. A
project-status question now reaches ≥3 `Rows` tables (backlog
risk via workload/readiness, completion risk via health; investment no
longer carries one for a project) with a `team_name`
axis, per this ticket's acceptance criterion. `investment_classifications_daily`
is deliberately NOT read for the "classification breakdown" the ticket
proposed: its live production schema (`system.columns`, kiac trial
ClickHouse, 2026-08-27) carries `repo_id`/`artifact_id`/`artifact_type`, no
`team_id` column at all -- the same "no team-keyed source" gap the status-category fact-kind work's
disposition inventory found for cognitive load (`user_metrics_daily`).

**Project status drivers name each number for what it measures and date it.**
The two `backlog_size` fields are different measures: the workload fact's is
the capacity forecast's backlog, the items in progress when ops last forecast
the project (`capacity_forecasts`, from `wip_count_end_of_day`); the readiness
fact's is the open items of a day (`estimate_coverage_metrics_daily`: created
and not completed or closed by the end of that day). The answer leads with the
quick answer, "Open items: N (DAY)" from the readiness fact; the details follow.
The workload driver
reads "Forecast backlog: N items in progress (capacity forecast of DAY)", with
", not refreshed by the forecast run of DAY" and a stale label when the newest
run did not forecast the project, and the readiness driver reads "Estimate
coverage: E of N open items estimated (DAY)", then the risk severity. A number with no day is not
served (its kind reports `no_value`). Each status claim names the fact it
restates (`fact_id`) and carries that fact's rows, so its number traces to the
dated rows it was read from. The rows are served once per answer: when another
claim already carries the rows of the same fact, the status claim names the
fact and carries none.

**Lead prose leads with the quick answer, details after** (chris
2026-10-30: "always lean towards whatever the quick answer is with details
afterwards"). For an answer (complete, partial, degraded), `direct_judgment`
and `deterministic_answer` open with the quick answer, then the status
sentence, then the details. The quick answer is chosen from served data, never
by sorting on driver id:

| Answer shape | Quick answer |
|---|---|
| A question that owes a count (any family) | the server's count sentence ("Counted N …"), then a single subject's period totals and the period they rest on; both fields |
| Project status (`subject_investigation`) | the first engine-ranked status driver: "Open items: N (DAY)" |
| Team blockers | the principal driver that explains the most blocked team (engine rank by blocked count) |
| A ranked cohort (`discovered_cohort_ranking`, a cohort whose ranking ran) | the first principal driver about the member of attention rank 1 |
| Any other answer (single subject, ownership, unranked cohort, trend, investment) | the first principal driver in served order |

Order of principal drivers (`principalDriversInAnswerOrder`): engine `Rank`
first, by rank; then, for a ranked cohort, the drivers about its top member;
then the rest in served order. A cohort answer whose drivers were narrated
states the quick answer and the status sentence only (no driver list, as
before); every other answer states the remaining principal drivers after the
status sentence. No display language is added: the quick answer is a served
driver title or the server's count sentence. A no_match or clarification head
keeps the status sentence first. The served-status restate replaces the first
model-path status sentence at a sentence boundary after the quick answer, so a
head that leads with the quick answer still states its served status. A late
status floor recomposes the lead prose keeping the count sentences that lead it
and the narrated-cohort form; a reused answer stored with its count last is
served with the count moved to the head, once.

**The status sentence states no status word.** A person is never
shown ACR's own status or completeness word (chris 2026-10-31); web shows the
lead prose verbatim above its status pill. So the status sentence says what was
limited, and a complete answer has none:

| Served status | Status sentence |
|---|---|
| complete | none |
| partial | "Some canonical or graph coverage was unavailable." |
| degraded | "Coverage was limited." |

A complete answer with no principal driver and no count sentence has an empty
head; it takes current_state's first sentence, as composed (a provider's fact
value in it is evidence and is kept). The same function settles the head of a
fresh answer before it is validated and saved, and of every served copy (fresh,
reused, read by id), whether or not its status changed: a stored answer's
legacy sentence ("This investigation is complete." and its partial and
degraded forms) is replaced by the served status's sentence, or removed for
complete. A head composed for complete that is served at a lower status (a
budget lever, the completeness authority, a status floor) is recomposed from
complete, so the served sentence stands after the count, where the composer
states it. A complete head with no principal driver has no composed part to
match, so it is a composition only when it is empty, current_state's fallback
sentence, or the server's own count and period sentences. Any other head --
prose the server did not write -- is composed afresh by a status floor (whose
limitation says the narrative was withheld), and left alone by a served copy,
as is the client synthesis text. A stored head with nothing to state in its place (no other content
and an empty current_state) is served as stored, never as an invalid document;
the completeness authority line counts it (`lead_prose_served_as_stored`). No
producing path composes that case. current_state's clause for drivers whose
source read was cut or is out of date reads "Limited read: …" (it was "Not
complete: …"); a stored clause is restated on the served copy. The stored
document is never rewritten.

**A cut source read is labelled in plain words.** A driver whose
source read was cut is qualified "(truncated: the source read was cut)" (it was
"(partial: the source read was truncated)", ACR's own state word), in the lead
driver sentence, the principal driver list, current_state's limited-read
clause and a project status summary; its server note reads "The service marks
this driver as truncated: the source read was cut.". A stale read keeps "(stale:
the source read is out of date)". Every served copy restates the stored words,
and only where the server wrote them: anchored on a driver whose source read
was cut, by its own title or category, or as the exact note or summary. The
quick answer and the details list are rebuilt from the drivers in answer order
and replaced only where they stand as whole sentences; current_state's closing
clause is replaced only when it is exactly the clause the composer writes for
this answer's own qualified drivers. A
title or provider value that carries the same words is left as it is. A status
floor reads a stored head in the current words before it recomposes.

**Live data gap disclosed, not hidden (CH readback, 2026-08-27, org
`70d529e0-3c06-4597-8480-794fd02328b6`):** investment (6 rows), workload (12
rows), and readiness (17 rows) each returned real, non-zero rows for the
project `linear:CHAOS` is currently owned by. Health's project rollup
returned **zero** rows against this data plane -- verified as a genuine
upstream ingestion gap, not a query defect: `compounding_risk_daily` holds
2455 `repo`-scope rows for this org and **zero** `team`-scope rows, and
`team_repo_ownership` holds **zero** rows across every org in this data
plane. The query itself is proven correct by this package's own unit tests
(synthetic fixtures exercising both UNION branches) AND a real-ClickHouse
integration test (`chaos4363_project_rollups_integration_test.go`) that
seeds both a team-scope and a repo-scope row and asserts both survive in one
read. A "completion risk" Rows table for a project therefore will not
populate on THIS pilot data until Ops backfills team-scope
`compounding_risk_daily` and/or `team_repo_ownership` -- flagged to
team-lead as a follow-up, out of this ticket's ACR-side scope.

**Codex round-1 findings, all fixed:** (1) each project
rollup's breakdown Rows table is now capped at 64 entries
(`maxProjectRollupBreakdownRows`, shared.go) before `RowsFactValue` --
`FactValue.Validate` rejects a table over that bound outright, which would
otherwise turn a large project's fact into a hard read error instead of a
truncated answer; (2) `QueryVersion` bumped `v1` -> `v2` (a conjunctive
answer-reuse key dimension shared by every capability in this package, so
this bump invalidates ALL prior reuse candidates, not only the four changed
kinds -- the safe direction); (3) health's team+repo UNION ALL is now
wrapped in an outer `SELECT ... ORDER BY ... LIMIT`, since appending LIMIT
directly after two UNION ALL'd SELECTs binds only to the second (repo)
branch in ClickHouse, and UNION ALL's own output order is otherwise
unspecified; (4) `readProjectInvestment` now counts (not silently drops) a
row omitted for `churn_loc` UInt64 overflow, folding it into
`OmittedCount`/`Truncated` the same way the team-level read already did;
(5) `team_repo_ownership` added to `devhealthschema`'s production column
declaration and to a new real-ClickHouse integration test -- it had no
production-typed test coverage at all before this fix.

`FactCapability.SupportedSubjectKinds` (`fact_registry.go:50-58`) is set
once, in each provider's own `Capability()` method — code-declared, never
model/phrasing-derived (`internal/contextfabric/AGENTS.md:49`).
`planFactReads` (`fact_planner.go:183`) compares resolved subjects against
that declared set and prunes/narrows before any provider runs; the
`FactReadScopeResolver` (`fact_scope.go`, the unreachable-fact-family disclosure change, **activated** —
project and team policies both ruled and shipped, `context-fabric-fact-scope.md`
§9-10) sits one seam earlier, expanding a project/team origin to its
activity-proxy repositories/PRs/reviews so the honest "unexpanded, but
reachable" disclosure replaces a false "pruned, proven absent" one where a
verified typed chain exists. Five more pairs (continuous integration from a
team or project, deployments, incidents and operational deficiencies from a
project) are reached through the entity tree: ownership rows, and a project's
issues' linked pull request rows, never an issue's own repository column
(`context-fabric-fact-scope.md` §12). The served census sheds rows when a small
byte budget cannot carry every cell, and serves the count it cut.

---

## 5 — Two-turn trial harness measurement map

```mermaid
flowchart LR
  subgraph RES["Resolution hop"]
    A1["expected_subject_in_pool<br/>chaos3742_two_turn_confirmation_test.go:2309<br/>reads 'corroboration' trace -- TRACE-WIDE,<br/>true if reached POOL anywhere in the call<br/>(diagram 2: never true for offerOnlyPool hits)"]
    A2["expected_subject_rank /<br/>expected_subject_at_offer_boundary<br/>reads 'ranked_cut' trace (resolve.go:943-961)<br/>-- CALL-BOUNDARY scoped, after the final cut"]
  end
  subgraph COMMIT["Commit hop"]
    B1["committed_count<br/>= len(SubjectResolution.Committed)"]
    B2["wrong_commit<br/>twoTurnCommittedWrong -- FALSE when<br/>committed_count==0 too, not just when correct"]
  end
  subgraph WGATE["Regime-A window-gate hop"]
    C1["window_gated_count<br/>Turn2=clarification_required AND<br/>TierRoutedCorrectly AND committed_count==0"]
    C2["window_gated_offered / _silent /<br/>_already_widest_count<br/>PRs #292/#293/#294 -- partitions window_gated_count<br/>by whether window_expand was recommended"]
  end
  subgraph SYNTH["Synthesis/terminal hop"]
    D1["false_no_match<br/>expectID!='' AND status==no_match"]
    D2["answer_rate NUMERATOR<br/>anchored: complete AND claimed_facts&gt;=1<br/>cohort: (complete|partial|degraded)<br/>AND claimed_facts&gt;=1<br/>AND cohort_ranked_member_count&gt;=1"]
    D3["answer_rate DENOMINATOR<br/>arm==positive AND<br/>(expected_id!='' OR cohort_answer_expected)<br/>cohort_answer_expected = annex<br/>census.terminal_expectation=='aggregate_assessment'"]
    D3 --> D2
  end
  subgraph MISSING["No field exists for this hop"]
    E1["canonical_facts_count -- NOT a real field.<br/>No per-case field measures fact-planning/<br/>ReadFacts output count anywhere in the harness."]
  end

  RES -->|"pool membership proves NEITHER<br/>offer-eligibility NOR commit"| COMMIT
  COMMIT -->|"wrong_commit=0 alone proves only<br/>'no incorrect commit', never 'reachable'"| WGATE
  WGATE -->|"fires only on the regime-A gate;<br/>says nothing about pool or commit"| SYNTH

  classDef gap fill:#78350f,stroke:#f59e0b,color:#ffffff
  classDef fixed fill:#14532d,stroke:#22c55e,color:#ffffff
  class A1,E1 gap
  class B2 fixed
```

**Caption.** Five field families, five different hops, and none of them
implies another. `expected_subject_in_pool` is the crux of the incident this
page exists to prevent a repeat of: it is scanned from a "corroboration"
trace event emitted only for candidates that reached the commit-eligible
`pool` (diagram 2) — a repository/project/team subject correctly retrieved
into the repository coverage-floor change `offerOnlyPool` reads **false** here even though it was
genuinely found and offered. `wrong_commit=0` is the second trap: the field
is `false` both when the commit was correct and when nothing committed at
all, so it certifies safety, never reachability. `window_gated_*` measures
a completely separate concern — whether the inferred-window gate regime-A gate fired
and disclosed a window-widening offer — and has no bearing on pool or
commit correctness. **`canonical_facts_count`, named in this diagram's
original brief, does not exist in the harness as a field** — no
`twoTurnCaseResult` field, no `cmd/acr-trial-merge-two-turn/main.go` report
field, projects fact-planning/`ReadFacts` output count. Flagged to
team-lead as aspirational, not a stale-vs-current discrepancy, since no
prior doc claimed it existed.

**The answer-rate denominator is the sixth hop, and it was silently
class-blind until the answerable-band corpus change.** `answer_rate` asks "of the
questions whose oracle expects an answer, how many got one" — and it read
"the oracle expects an answer" as `expected_id != ""`. That is a correct
test for an ANCHORED subject question and a false negative for a
discovered cohort: a cohort question's answer IS the ranked cohort, so its
annex entry carries `anchor.positive_key: null` by construction and its
corpus row's `expect_id` is empty. Every `cohort_assessment` case in ext65
therefore sat outside the denominator no matter what it did — including
the North Star's own team-cohort bar question, which the cohort bar-question run (Run J)
found the corpus could not express in an answerable band at all. Answerable-band corpus change
adds the seeds AND the second gate: `cohort_answer_expected`, read from the
annex's own `oracles.census.terminal_expectation`, admitted only for
`aggregate_assessment`. `witnessed_no_match` (index 61) and
`clarification_required` (index 63) stay out on purpose — their correct
terminal state is a refusal or a question, and counting them as unanswered
would penalise correct behaviour. The two gates are a union: an anchored
case still qualifies on `expected_id` alone.

**The numerator is class-shaped too, for a measured reason.** It required
`terminal_status == "complete"`, which is right for an anchored subject
answer and wrong for a cohort: the cohort-grounding fix's first successful cohort answer
against real data is delivered as **`degraded`, with claimed facts and three
ranked teams** — a real answer, in the user's hands, that a complete-only
numerator scores 0. `degraded` is the honest status there under North Star
check 12, because some members genuinely have thin evidence; scoring it 0
would penalise the contract for telling the truth about its own coverage and
would make `answer_rate` read "still broken" for exactly the outcome the fix
produces. So cohort rows admit `complete`/`partial`/`degraded` and add a
condition anchored rows do not have: at least one **ranked** member
(`ContextFabricCohortMember.RankingComputed`, never `len(Members)`). That
third condition is what keeps the loosening honest — without it, a delivered
cohort object full of merely-discovered, unscored members would score the
same as a ranked, driver-backed answer. `clarification_required` and
`no_match` remain unanswered for both classes.

---

## 6 — N-turn confirmation-carry class

The two-turn harness (§5) never sends a third request — every arm it
defines is a fixed two-call shape. Producer-rows synthesis change's live walkthrough (13:40
08-27) found a defect that shape structurally cannot see: the live
Workbench batches window+candidate receipts into one turn-2 call, which
can leave candidate unresolved (superseded by the SAME call's own
window-driven pool change) and forces a third turn redeeming a FRESH
candidate offer. This harness reproduces the underlying the same-conversation evidence-window carry change gap
directly, WITHOUT depending on that specific supersession path: it
deliberately never batches window and candidate in the same call at all
(codex review round 2, P1 — see `runNTurnCase`'s own doc comment) — window
alone on one turn, candidate alone on a LATER turn — which guarantees any
case needing both members takes a genuine third turn and isolates the
carry gap precisely: nothing carries the confirmed window across that
turn-2→turn-3 boundary server-side (this ticket's own acr half), so it
arrives inferred again and the candidate redemption cannot land.
`chaos4360_nturn_confirmation_test.go` is the harness that walks this —
`TestChaos4360NTurnConfirmationCarry` (live, kiac) and
`TestChaos4360NTurnCarryDetectsCurrentDefect` (fixture, red-first).

```mermaid
sequenceDiagram
  participant C as Harness (runNTurnCase)
  participant E as acr Engine

  C->>E: turn 1: question, no receipts
  E-->>C: clarification_required<br/>StructureNeeds{window, subject_candidate}

  C->>E: turn 2: PriorWindowReceipts ONLY<br/>(window and candidate are NEVER batched -- runNTurnCase's own rule)
  Note over E: window_canonicalization_outcome=receipt_confirmed
  E-->>C: window: applied<br/>StructureNeeds{subject_candidate: still offered, untouched this turn}

  C->>E: turn 3: PriorCandidateReceipts ONLY<br/>window NEVER re-sent (already applied)
  Note over E: nothing carries the confirmed window<br/>across this call server-side (the same-conversation evidence-window carry change gap) --<br/>it arrives INFERRED again
  E-->>C: window_canonicalization_outcome=gated_class_default (reverted!)<br/>window re-appears in missing -- candidate receipt applies<br/>but resolution stays subjectless -- never decisive
```

**Carry measurement.** `ContextFabricConfirmedStructureEntry.Source`
already carries a closed pre-same-conversation-evidence-window-carry-change vocabulary of exactly three values
(`receipt`, `explicit`, `explicit_unattributed` — `nTurnKnownPreCarrySource`).
Per the same-conversation-carry work stream (PR #306, team communication 2026-08-27): a carried
window keeps `Provenance=clarification_confirmed` unchanged and instead
reports the carry on `Source`, a new closed-vocab value `"carried"`. The
harness reads `Source` generically (`nTurnIsCarriedSource`, the primary
signal) and `Provenance` generically as a secondary, forward-compatible
one (`nTurnIsCarriedProvenance`): any value outside the known set on either
field is, by construction, a new carry tier the same-conversation-carry work stream mints — the
class runs green on `origin/main` today (neither field can carry an
out-of-vocabulary value yet) and starts measuring the fix the moment it
ships, with no harness-side code change and no coordination on an exact
new spelling.

**RED baseline (2026-08-27, kiac, cases 57/60 — the project-candidate
class this ticket seeds from; indices only, no question text; predates
the same-conversation-carry work stream's own carry fix, PR #306, still in review at the time of this
run).** Both safety invariants held (`wrong_commit_count=0`,
`window_unsafe_commit_count=0`); neither case reached the acceptance bar
(decisive AND `rows_count>0`); `carry_hit_count=0` on both, as expected
pre-fix. `resolved_active_epoch=2` (`graph_lifecycle_enabled=true`) —
confirmed live-read via this run's own epoch resolver (codex review round 1
P1 fix; the launcher enables graph-lifecycle mode for every run, so the
report now proves what epoch was actually read instead of silently
defaulting to 0/false).

Codex review round 2 (P1, confirmed) found the first re-run's own
window+candidate BATCHING (both receipts in one call, mirroring the
two-turn harness's `runTwoTurnPositiveArm`) let case 57 stall inside turn 2
alone — the harness never actually attempted the genuine turn-3
candidate-only exchange this class exists to walk.
`nTurnReportExercisedCarryTransition` now fails the run loudly if that
never happens; fixing it required splitting window and candidate across
SEPARATE turns (never batched) — see `runNTurnCase`'s own doc comment.
Re-run with the split algorithm, `candidate_only_turn_attempted_count=1`:

- **case 57** (needs both window and candidate): turn 1 discloses both
  offers; turn 2 sends window ONLY — applies
  (`window_canonicalization_outcome=receipt_confirmed`); turn 3 sends the
  candidate receipt ONLY (window never resent, per the never-resend
  contract) — **this is the literal the same-conversation evidence-window carry change defect, reproduced exactly**:
  `window_canonicalization_outcome` reverts to `gated_class_default`
  (inferred again) and `window` re-appears in `missing`, even though it was
  genuinely confirmed one turn earlier. The candidate receipt itself
  disposes `applied`, but the overall resolution stays subjectless/
  `clarification_required` — nothing carries the confirmed window across
  the turn-2→turn-3 boundary server-side, so the candidate redemption can
  never stick.
- **case 60** (needs window only, no candidate ever offered): turn 2 sends
  window only, converges to a decisive `degraded` terminal with a
  **retracted** commit (`commit_affirmation retraction final_committed=0`)
  and `rows_count=0` — unaffected by the split (it never needed candidate).

Full artifact:
`.remember/trial-results/gen-trial-chaos4360_nturn-20260827T220625Z-23437.json`
(schema v40).

**GREEN measurement (2026-08-27, kiac, same cases 57/60) — the same-conversation-carry work stream's
carry fix, PR #306, SHA `02c44254`, merged to `origin/main`.** Run from a
disposable scratch worktree at `origin/main` (carries #306) with this
harness's own test files copied in — never committed to either branch;
this PR's own branch is untouched and still built against the pre-fix
base. The carry mechanism is **definitively fixed and directly observed**:
case 57 turn 3's `window_canonicalization_outcome` is now `carried`
(was `gated_class_default` pre-fix), `confirmed_structure[].source`
reports `"carried"` for the window member, and — the clearest signal —
**`window` no longer appears in turn 3's own `missing` list at all**
(RED: `[window, expected_kind, subject_candidate, subject_anchor,
subject_handle]`; GREEN: `[expected_kind, subject_candidate,
subject_anchor, subject_handle]`, `window` gone). `carry_hit_count=1`
(was 0). Engine telemetry confirms the mechanism directly: `context
fabric window carry outcome=hit chain_depth=0` on turn 3, vs
`outcome=miss_no_reference` on turn 1 (no earlier confirmation to carry
yet).

Case 57 is still NOT decisive end-to-end (`clarification_required`,
`subject_candidate` still lists `applied` yet reappears in `missing` — a
subjectless/`ambiguous` terminal): the candidate's own commit still needs
something past what redeeming its receipt alone provides, plausibly the
`prior_subject_receipts` reauth path the same-conversation-carry work stream's own scope note names
as separate and unmodified in PR #306 ("expected_kind/subject_anchor
carry is NOT built... `prior_subject_receipts` re-verification already
resolves the candidate-commit gap on its own once the window stops being
gated"). This harness's turn 3 sends `PriorCandidateReceipts` only, never
`PriorSubjectReceipts` — flagged to the same-conversation-carry work stream/team-lead as a possible
follow-up rather than assumed to be this ticket's own residual gap. Case
60 unaffected (never needed candidate; same decisive `degraded` result
both before and after). Both safety invariants held in the GREEN run too
(`wrong_commit_count=0`, `window_unsafe_commit_count=0`). Artifact (not
committed, reproduced from this doc's own numbers):
`.remember/trial-results/gen-trial-chaos4360_nturn-20260827T221125Z-17687.json`.

### 6a — Window-only continuation: admission, composition, and the refusal basis

A turn that repeats the prior question byte for byte and redeems exactly one
window offer, with no other prior reference or typed selection, is a
CONTINUATION of that prior turn's reading. The engine admits the carrier,
composes the carried reading into a frame and validates the composition, and
only then lets a semantic value reach planning or retrieval. A carrier that
cannot be established is WITHHELD, and a withheld continuation now ends the
turn above retrieval with the wire refusal basis
`continuation_context_unverifiable` and its fixed sentence
(`ContextFabricContinuationContextUnverifiableLimitation`). It never answers
under the fresh reading. A fresh frame the gate already refused keeps its own
refusal and basis, and so does a carried reading whose own gate refuses
(`carried_frame_refused`): the turn serves that gate's basis, for example
`member_kind_unservable`, over the carried reading. The decision line (`context fabric window continuation
decision`, Info) carries `continuation_disposition`, `decision_reason` and
`refusal_basis` (`none` when nothing was refused; the carrier refusal or the
carried gate's frame basis when one was served).

```mermaid
flowchart TD
  REQ["request carries a window receipt"] --> SHAPE{"window-only shape?<br/>one receipt, same bytes,<br/>no other reference"}
  SHAPE -->|"no"| NA1["not_applicable / not_window_only<br/>the other transition governs"]
  SHAPE -->|"yes"| ADMIT{"admitWindowContinuation<br/>store read, epoch, identity,<br/>family-table version"}
  ADMIT -->|"changed question,<br/>indeterminate identity,<br/>nothing recorded"| NA2["not_applicable<br/>fresh path"]
  ADMIT -->|"unreadable, other epoch,<br/>version not in force"| WH["withheld"]
  ADMIT -->|"admitted"| COMP{"composeAcceptedContext<br/>validate the composition"}
  COMP -->|"usable"| APPLIED["applied<br/>family_source=carried"]
  COMP -->|"invalid composition"| WH
  WH --> GATE{"fresh gate or the carried<br/>reading gate refuses?"}
  GATE -->|"yes"| FRAME["frame refusal stands<br/>refusal_basis = frame member"]
  GATE -->|"no"| REFUSE["continuationRefusalResult<br/>no_match, limitation_disclosed,<br/>refusal_basis=continuation_context_unverifiable<br/>no plan, no resolution, no fact read"]
  class APPLIED fixed
  class REFUSE,FRAME refuse
  classDef fixed fill:#14532d,stroke:#22c55e,color:#ffffff
  classDef refuse fill:#7f1d1d,stroke:#ef4444,color:#ffffff
```

Anchors: `internal/contextfabric/engine.go:1694` (admission), `:1699`
(composition), `:1747` (the refusal branch), `:2075` (the frame-gate refusal
it defers to); `chaos5465_continuation_refusal.go:59` (`refusesTurn`, four
conjuncts), `:95` (`continuationRefusalResult`);
`internal/contracts/v1/context_fabric_refusal_basis.go`
(`ContextFabricRefusalBasisContinuationContextUnverifiable`,
`ValidContextFabricFrameRefusalBasis` — the member-kind sentence and the frame
gate name frame members only). The result validator requires the member to
carry its fixed sentence; the sentence alone is an ordinary caveat, because a
model can echo it and a validator cannot tell who wrote a string. The carrier
is read ONCE per request: window-receipt redemption's successful read is the
read admission uses (the per-request memo), so a store failure is the
retryable window veto, never a persisted refusal. The decision line names the
carrier (`referenced_result_id`) and what admission's read returned
(`carrier_read`: `not_read` / `read` / `failed`).

### 6b — The persisted semantic snapshot a continuation carries

Every result saves its ACCEPTED READING in the same row as its payload: the
nullable `semantic_state` jsonb column (migration 0038), written in the same
insert, never attached afterwards. The snapshot (`PersistedSemanticState`,
`internal/contextfabric/semantic_state.go`, format `semantic-state.v1`) holds the
accepted family and table version, the complete normalized frame, the
validation and gate verdict with the emitted shape it was validated against,
the frame's role slots with stable slot ids, and the requirement declarations
planning consumed (required/advisory, derivation version). It is bounded at
65,536 canonical bytes and per collection, and a snapshot over a bound is
rejected, never truncated. A turn that ends before interpretation, a refused
continuation, and a rejected snapshot save a closed absence reason instead.

```mermaid
flowchart LR
  T1["turn one<br/>accepted reading"] -->|"capture: saveResult"| ROW[("result row<br/>payload + semantic_state")]
  ROW -->|"Get: decode, validate,<br/>canonical check"| READ{"read status"}
  READ -->|"available"| ADMIT["admission<br/>versions in force?<br/>family = public plan?"]
  READ -->|"absent / malformed /<br/>oversized / unreported"| WH["withheld<br/>semantic_state_absent / _invalid"]
  READ -->|"unsupported_version"| WH2["withheld<br/>context_version_mismatch"]
  ADMIT --> COMP["composeAcceptedContext<br/>revalidate the CARRIED frame;<br/>fresh frame is comparison only"]
  COMP -->|"usable"| PLAN["plan on the carried frame<br/>and carried declarations"]
  PLAN -->|"capture materializes<br/>the carried reading"| ROW2[("turn two row<br/>complete snapshot")]
  WH --> REF["continuation refusal (6a)"]
  WH2 --> REF
  class REF refuse
  classDef refuse fill:#7f1d1d,stroke:#ef4444,color:#ffffff
```

Replay compares the snapshot too: an identical payload with a different
snapshot, or a present snapshot against an absent one, is refused
(`ErrSemanticStateReplayConflict`) by both adapters and on both PostgreSQL save
paths. Every Save emits `context fabric semantic state persistence` at Info
with the site, the decision, the absence reason or the snapshot's closed values,
the encoded size against the cap, and `reject_reason` (the closed token of the work-item payload rule that refused the save, `none` otherwise); the decision line carries
`carried_state_read` and both readings (`carried_state`, `fresh_state`). Neither
line carries a retrieval term.

Anchors: `internal/contextfabric/semantic_state.go` (codec, bounds, capture),
`semantic_state_persistence.go` (`saveResult`, the engine's only Save),
`chaos5465_semantic_carry.go` (admission and comparison),
`chaos5465_composition_boundary.go` (`composeAcceptedContext`),
`pginvestigation/store.go` and `memoryinvestigation/store.go` (insert, replay,
Get).

---

## 7 — Cohort ranking (PR1+PR2)

`ContextFabricCohort.Members` used to carry only pool order (a fixed
`InclusionReasons` sentence, no score) — "which teams are struggling and
why?" had no DATA behind it, only an offers-only list. `RankCohort`
(`internal/contextfabric/cohort_ranking.go`) is a NEW deterministic pass,
wired between the fact read and `Synthesize` — the same discipline
`attachCanonicalRows` already applies to `ClaimedFact.Rows`: the server
computes a number from facts it already read, the model only ever narrates
a number it was given, never re-derives one.

**Full design (score formula, sub-formula, contract shape, and the P1
resolutions for fact-requirement injection / zero-signal handling /
multi-scope aggregation) lives in
[`context-fabric-subject-model-and-cohort-answers.md`](context-fabric-subject-model-and-cohort-answers.md)
§3–§6 — the ratified, four-round-reviewed source of truth (merged as #316
before this PR). Duplicating it here would create a second copy that could
drift; this section stays a short pointer plus the two diagrams that doc
does not carry.**

```mermaid
flowchart TB
    A["DiscoverContext<br/>graphrank.DiscoveredCohort<br/>(pool order only)"] --> B["ReadFacts<br/>CanonicalFactRequest.Cohort<br/>already wired (fact_planner.go);<br/>5 ranking kinds INJECTED (§3a)<br/>= rank_cohort's declared inputs (§11)"]
    B --> C{"graphContext.Cohort != nil?"}
    C -- no --> F["Synthesize<br/>(single-subject path, unchanged)"]
    C -- yes --> D["RankCohort(cohort, facts.Facts, facts.Coverage)<br/>NEW, engine.go, between B and F"]
    D --> D1["per member: 5 signal families,<br/>renormalized over AVAILABLE only<br/>(missing excluded, never zero-filled;<br/>Score=nil if zero available -- §5b)"]
    D1 --> D2["AttentionRank = score-sorted position<br/>(nil-Score last); Members/Rank NEVER reordered"]
    D2 --> E["RecordCohortRanked telemetry<br/>member_count, formula_version,<br/>degraded_member_count, signals_available{}"]
    D2 --> F
    F --> G["result.Cohort = graphContext.Cohort<br/>(already ranked; synthesizer never sets it)"]
```

**Updated 2026-08-29: the cohort → synthesis handoff has TWO
closures, and both were half-wired.** The diagram above stops at
"Synthesize", which hid the fact that `SynthesisDraft.ValidateAgainst`
re-derives its OWN view of what the model was allowed to say, from
`SynthesisInput` — and that view did not match what
`synthesisInputFromDomain` actually SHOWS the model. Two symmetric gaps,
both fatal to every discovered-cohort answer on real data (HTTP 422
`synthesis_rejected`, 6 of 6 attempts, org `70d529e0`):

```mermaid
flowchart LR
    IN["synthesisInputFromDomain<br/>SHOWS the model:<br/>Cohort (members + evidence_ref_ids),<br/>Resolution, Paths, DriverCandidates,<br/>modelFacingFacts(Facts)"] --> M["model drafts<br/>claims / drivers / findings"]
    M --> V["SynthesisDraft.ValidateAgainst"]
    V --> S["allowedSubjects = synthesisSubjects<br/>ONE walk: forEachCitableSynthesisSubject<br/>Committed + <b>Cohort.Members[].Subject</b><br/>+ <b>Cohort.Groups[].Subject</b> + Paths[].Nodes<br/>+ <b>Paths[].Edges[].From/To</b> + Facts[].Subject<br/>+ <b>DriverCandidates[].AffectedSubjects</b>"]
    S --> L["canonicalSubjectLabels = Candidates<br/>+ the SAME walk<br/>(binding ⊇ admission, by construction)"]
    V --> U["shown-but-uncitable, on purpose:<br/>Resolution.Candidates · Cohort.Exclusions<br/>(citable wins when a subject is both)"]
    V --> E["allowedEvidence<br/>Paths + Graph + Facts + Candidates<br/>+ <b>Cohort.Members[].EvidenceRefIDs</b><br/>+ <b>DriverCandidates[].EvidenceRefIDs</b>"]
    V --> G2["groundClaim(Facts, claim)<br/>closes over <b>EVERY</b> fact sharing<br/>(Kind, Subject)<br/>(was: FIRST match only)"]
    G2 --> R["attachCanonicalRows uses the fact<br/>that GROUNDED the claim"]
    V -. rejects .-> T["rejection_reason (closed vocab)<br/>+ fact_group_max<br/>+ <b>subject_scope_basis</b>: absent /<br/>shown_uncitable_by_policy /<br/><b>shown_should_be_citable</b> = OUR defect"]
```

**Why admission and label binding are ONE walk.** A subject admitted to
`allowedSubjects` with no entry in `canonicalSubjectLabels` is citable under
any label the model invents: `requireBoundLabel` is deliberately a no-op for an
id it holds no binding for, because an unbound id is out of bounds and the
membership check has already rejected it. Two hand-maintained lists drifted
apart three times — groups, the payload census, and finally edge endpoints,
which shipped admitted-and-unbound and were caught by adversarial review. So
both consumers now derive from `forEachCitableSynthesisSubject` and a source
added later is admitted and bound in the same edit. Resolution candidates are
the one deliberate asymmetry: bound but NOT admitted, which is the safe
direction.

**Where a refusal on the grouped axis is disclosed:** see §10b, which draws the
grouping refusal and the single bounded path into the answer's `Limitations`.

- **Grounding.** `ClaimedFact` addresses a fact by `(Kind, Subject, Field)`
  only — `CanonicalFact` carries no identifier — and the lookup returned the
  FIRST match. But a cohort's fact bundle holds MANY facts per
  `(kind, subject)`: the live three-team answer carries 40 team-subject
  facts, of which 17 are `readiness|team:CHAOS`, one row per work
  scope/day. `cohort_ranking.go`'s `findFact` already documented that
  ("readiness/workload/deficiency aggregate across every fact of their kind
  … because those producers can legitimately emit several"); the subject-model and cohort-answer design gave
  the RANKING that treatment and the validator never got it. The first of
  those 17 carries no `estimate_coverage_ratio`, so every claim about the
  readiness coverage gap — one of the four families the v2 formula is built
  on — was rejected as "not canonically observed" while the value sat in the
  next fact of the same group. `groundClaim` now closes over the group; the
  guarantee is unchanged in strength (a claim is admitted iff some fact the
  model was shown observed that field with exactly that value), only the
  slice-order tiebreak is gone.
- **Evidence.** `synthesisSubjects` has admitted `Cohort.Members[].Subject`
  since the subject-model and cohort-answer design, but `allowedEvidence` was never widened to match, so a
  member's `EvidenceRefIDs` — shown to the model as part of the Cohort —
  came back as "references unknown evidence". The live cohort ranks
  `team:gh:ops-team`, whose only evidence ref is `acr:v1:team:gh:ops-team`
  and for which no canonical fact exists, so nothing else in the closure
  could ever supply it.
- **Diagnosability.** Every `ValidateAgainst` rejection previously collapsed
  into `outcome=invalid_output` / `failure_classification=synthesis_rejected`;
  `violated_bound` names only the contracts/v1-bound subset, so both defects
  above reached the operator unnamed. Each rejecting statement now carries a
  closed-vocabulary `SynthesisRejectionReason`, emitted on the model
  decision line (with `fact_group_max`, which separates "a multi-fact
  grounding problem" from "the model claimed a field that does not exist"),
  the route failure line, and the 422 body beside `violated_bound`. The
  second defect above was found BY that telemetry, on the first replicate
  after the first fix landed.


**Team-investment-mix change (2026-09-25): a team's `FactInvestment` is now ONLY the canonical
theme mix, one standalone fact per team.** The legacy team read
(`readTeamInvestment`, described below) was removed: on prod the mix was merged
onto the first per-day legacy row, the model answered from the day rows and
reported "no normalized shares". A team with no mix gets no fact and the
provider's reason reads `investment mix unavailable for N of M requested teams`
with the `work_unit_investments` watermark (max `computed_at`). The paragraph
below is the history of why the legacy read was never the canonical source.

**The theme-mix producer is a NEW acr fact read, not a reuse of the existing
`FactInvestment`.** The pre-existing team read (HISTORICAL, since removed: `investment_metrics_daily`
is no longer read or declared; `readTeamInvestment`) was fed by a **deprecated** legacy rule set
(`ops/src/dev_health_ops/config/investment_areas.yaml`: "do not use this
file for canonical WorkUnit categorization") — its `investment_area` values
are free-form legacy labels, not the canonical 5-theme taxonomy AGENTS.md
fixes. `readTeamThemeMix` (`devhealthfacts/investment.go`) instead reads
`work_unit_investments.theme_distribution_json`/`subcategory_distribution_json`
(computed once at categorization time, never recomputed) via a NEW shared
reader, `readers.ReadTeamThemeMix`
(`github.com/full-chaos/dev-health-go` v0.3.0, `readers/investment_theme.go`),
attributed to teams through the SAME the ownership-precedence rule ownership-precedence
majority-vote bridge ops's `investment.py` `build_unit_team_subquery`/
`PRIMARY_WORK_ITEM_TEAM_ATTRIBUTION_SOURCE` already computes for the
Investment view — never `author_membership`/`assignee_membership`
(ownership only, never a person's memberships). The two
`FactInvestment` facts a team can now carry (legacy per-`(area,stream)`
rows, plus one NEW fact carrying the canonical `theme_*` fields) are kept
SEPARATE and found by field PRESENCE, never by list position — mixing them
into one fact would make which one carries the canonical fields a matter of
query result ordering.

```mermaid
flowchart LR
    WUI["work_unit_investments<br/>theme_distribution_json<br/>subcategory_distribution_json"] -->|ARRAY JOIN theme_kv| J
    WITA["work_item_team_attributions<br/>FINAL, is_primary=1,<br/>latest computed_at"] -->|majority vote per work unit,<br/>lexicographically-largest tie-break,<br/>an id under 2+ repositories naming 2+ teams<br/>gives no vote| J["ReadTeamThemeMix<br/>(dev-health-go/readers)"]
    J -->|current window| P["readTeamThemeMix<br/>(acr devhealthfacts/investment.go)<br/>normalizes to shares, sums to ~1.0"]
    J -.->|"SECOND explicit query,<br/>[start-duration, start)<br/>ONLY when window has an explicit start<br/>(never inferred)"| P
    P --> F2["FactInvestment (team)<br/>theme_*, theme_quality_bugfix,<br/>prior_theme_* (omitted if no prior data)"]
```

**PR2 (evidence-bearing Drivers, the structured primitive §5a's narration layers on):** each
`CohortMember` gains `Drivers []ContextFabricCohortMemberDriver` — one
entry per signal family `RankCohort` found available for that member,
computed inside `RankCohort` itself (before synthesis, no answer-wide
budget/`Standing` contention): `signal` (closed vocab), `value` (the
family's own `[0,1]` contribution), `weight` (fixed formula weight),
`weight_contributed` (points added to `Score`), `window` (`current` /
`current_vs_prior` — only investment_mix's mix-shift sub-signal makes a
prior-window comparison), `threshold_labels` (the subset of that family's
own `RankingBasis` sub-labels that fired). `Sum(weight_contributed)` across
a member's Drivers reconstructs `Score` exactly — Go-validated
(`validateDrivers`), so a driver can be cited BY NUMBER, never by an
untraceable narrated claim. Per the orchestrator's ruling (§5a), this is the
**primitive** §5a's `ContextFabricDriverJudgment`/50-cap/`Standing` scheme
narrates FROM, not a competing scheme: every narrated entry PR3 emits must
cite a member driver by `(team, signal)` and introduce no number absent
from it.

```mermaid
flowchart TB
    S["scoreMember<br/>(cohort_ranking.go)"] --> W["per available signal family:<br/>weightedSum += weight*value<br/>availableWeight += weight"]
    W --> SC["Score = 100*weightedSum/availableWeight"]
    W --> DR["Drivers: one entry per available family<br/>weight_contributed = 100*weight*value/availableWeight"]
    DR -.->|"Sum(weight_contributed) == Score,<br/>enforced by validateDrivers"| SC
    DR -.->|"PR3: narrated result.Drivers cites<br/>a member driver by (team, signal),<br/>introduces no new numbers"| ND["ContextFabricDriverJudgment<br/>(§5a budget/Standing rules, unchanged)"]
```

**Not yet built** (tracked follow-ups, subject-model-and-cohort-answers.md
§5a/§7, delivered together in PR3 per the orchestrator's ruling): the
model-NARRATED `ContextFabricDriverJudgment` driver-sentence layer on top of
PR2's structured Drivers (50-cap budget math, post-synthesis timing,
`Standing`/`DriverID` tuned to survive the 5/10 projection-render budget —
all UNCHANGED by PR2); the `RankingTable` Rows panel on
`ContextFabricProjectedCohort` + `ContextFabricProjectedCohortMember`/
`ContextFabricProjectedDriver` extension + synthesis prompt bump (§4a); and
(PR4) the harness cohort-question seeds + ask-dev contract pin bump (per
the 20:50 08-27 standing rule: any acr PR widening the investigation
contract lists an ask-dev pin bump as a follow-up).

**Update (2026-08-29):** the harness cohort-question seeds are
now built. Two answerable `cohort_assessment`/`team` cases and two
answerable `subject_status`/`project` cases (plus a `no_match` control)
were appended to the trial corpus and its oracle annex by
`scripts/trial/seed-corpus-cases.sh`, which proves every oracle claim
against the live read-only graph before writing and then hands
`expect_kind`/`expect_id` to `cmd/acr-corpus-annex-sync`. Diagram 5's
caption covers the measurement half — the answer-rate denominator had to
widen in the same change, or the cohort seeds would have been rows no
metric could see. Corpus question text is deliberately absent from this
page and every other durable artifact; cases are named by index and band.

---

## 8 — Conditional render shapes (the conditional-render-shapes work slice 1; the declaration-driven render-shapes work/S6 made them declaration-driven)

**What it answers.** "Why did this answer get a chart and that one not?" —
and, harder, "how do I know the chart is telling the truth?"

Before the conditional-render-shapes work the answer surface carried tables only
(`ClaimedFact.rows`, `ProjectedCohort.ranking_table`) and every consumer
decided for itself whether to draw a chart from them. Two consumers reading
one answer could legitimately draw different pictures, or none — which is
what chris reported on 2026-08-29 19:59 PDT: the teams answer showed the
ranked-teams table and nothing else, though it carried a per-team attention
score, a per-driver contribution breakdown, and dated readiness records.

Selection now lives in the service, and a chart is a claimed fact.

**Updated 2026-08-31 (the declaration-driven render-shapes work / S6): the last inference is deleted.**
`dated_fact_trend` was withdrawn in #340 rather than fixed a fourth time,
because deciding which columns of a row table are MEASURES and which are
DIMENSIONS cannot be done from the table alone. It is back, and it now reads
a DECLARATION: `ContextFabricClaimedFact.table` (new, additive, OPTIONAL)
carries the producer's own `FactTable` statement — shape, composite key,
measures, order_by — to the wire. Three questions the selector used to guess
at are now looked up:

| question | before (inference, defeated three times) | after (declaration) |
|---|---|---|
| is this a series? | "a distinct same-shaped date column plus numeric columns" | `table.shape == time_series` |
| which column is the axis? | first column that parses as a date on every row | `table.key[0]` — arity 1 by contract |
| which columns are measures? | "numeric, and not id-named" → a numeric `team_id` plotted; a column called `year` walked through | `table.measures ∩ {claim.field}` — exactly one |

A table with NO declaration is never charted (the table-charting ruling's ruled default,
and the behaviour before this change). Exactly one measure is plotted:
several on one value axis would assert a commensurability nothing declares,
which is the comparison-shape design's own designed comparison shape, expressible precisely
because `measures` is a declared list.

The declaration carries NO rows of its own — it describes the rows beside
it. A second copy would double a row table's bytes against the same
`ContextFabricResponseBudget` §10's stage 3 measures, making the declaration
a cause of the refusals it exists to help avoid.

```mermaid
flowchart TD
    subgraph engine["engine.Investigate — AFTER synthesis, commit affirmation, and every composer"]
        RES["final InvestigationResult<br/>interpretation.shape · cohort · claimed_facts"]
        SEL["SelectRenderShapes<br/>internal/contextfabric/render_shapes.go"]
        RES --> SEL
    end

    subgraph rules["deterministic rules — no fallback branch, no 'looks chartable'"]
        R1{"shape ∈ explicit_cohort,<br/>discovered_cohort<br/>AND a member has a score?"}
        R2{"rule 1 fired AND<br/>ranked members carry drivers?"}
        R3{"dated_fact_trend<br/>claim.table.shape == time_series<br/>AND claim.field ∈ table.measures?"}
    end
    PLAN{"answer_plan.render_kinds<br/>authorizes 'series'?<br/>(the grouped-cohort budget work and declaration-driven render-shapes work — North Star check 10)"}
    SEL --> PLAN
    PLAN -->|yes| R1 --> R2
    PLAN -->|yes| R3
    PLAN -->|no| SKIP

    S1["series / bars<br/>cohort_attention_score<br/>value ← CohortMember.Score"]
    S2["series / stacked_bars<br/>cohort_driver_contribution<br/>value ← Driver.WeightContributed"]
    S3["series / line, time axis<br/>dated_fact_trend<br/>axis ← table.key[0]<br/>value ← rows[i][claim.field]"]
    R1 -->|yes| S1
    R2 -->|yes| S2
    R3 -->|yes| S3
    R1 -->|no| SKIP["no shape · EXACTLY ONE closed skip reason<br/>per rule (the render-selection invariant invariant)<br/>RecordRenderShapeSelection"]
    R2 -->|no| SKIP
    R3 -->|no| SKIP

    subgraph guard["the guard that makes a chart checkable"]
        VAL["validateRenderShapes<br/>resolve every point.source in THIS document<br/>and require EXACT float equality"]
    end
    S1 --> VAL
    S2 --> VAL
    S3 --> VAL
    VAL -->|any mismatch| REJ["result rejected<br/>'a chart number is never re-derived'"]
    VAL -->|all resolve| OUT["result.render_shapes"]

    OUT --> PROJ["answerprojection.Project<br/>carry WHOLE or drop WHOLE<br/>+ render_shapes_omitted"]
    OUT --> ASKDEV["ask-dev renders the canonical result"]

    classDef fixed fill:#123d1c,stroke:#3fa45b,color:#e8ffe8
    classDef gate fill:#3d2a12,stroke:#c08a3e,color:#fff3e0
    classDef bad fill:#4a1414,stroke:#c0392b,color:#ffecec
    class S1,S2,S3,OUT,PROJ,ASKDEV fixed
    class R1,R2,R3,PLAN,VAL gate
    class REJ,SKIP bad
```

**The five things this diagram is making non-obvious-but-true.**

1. **Selection is downstream of everything.** `SelectRenderShapes` runs on
   the FINAL result, after the commit-affirmation gate, immediately before
   `Validate`. A model has no draft field for a shape, so it cannot author
   one; and a shape can never describe content a later composer removed.
2. **The arrow from a shape to a value is always a COPY.** Each point
   carries a `render_point_source` — `cohort_member_score`,
   `cohort_driver_weight_contributed`, `claimed_fact_row`, or
   `claimed_fact_value` — and
   validation resolves it and compares exactly. There is no tolerance,
   because there is no legitimate arithmetic for a shape to do: a derived
   number belongs in a canonical fact, where it gets provenance and coverage
   of its own.
3. **The projection drops rather than degrades.** A projected cohort member
   carries no `drivers` array (the subject-model and cohort-answer design PR3 narrowed it deliberately;
   only each member's top-2 driver weights survive as ranking-table cells),
   so the stacked contribution shape usually cannot resolve there. It is
   dropped WHOLE and counted in `projection_budget.render_shapes_omitted` —
   never trimmed to the segments that happen to fit, because a stacked bar
   claims its parts sum to the score, and a stack missing segments claims
   something false. ask-dev is unaffected: it reads the canonical result.

4. **The PLAN gates the KIND before any geometry is consulted (the grouped-cohort budget work,
   extended to the trend rule by the declaration-driven render-shapes work).** North Star check 10 — "rich
   views are conditional on intent, never default" — is enforced by what the
   question asked for, not by what the data happened to allow. A grouped
   status list plans `render_kinds=[table]`, so it gets no chart however
   chartable its facts are. A NIL plan, and a plan declaring no render kinds,
   authorize everything: inferring a restriction from silence is how a chart
   quietly disappears. The gate is stated TWICE on purpose — once in the
   selector and once in `ContextFabricInvestigationResult.Validate` — because
   a result also arrives from storage, from a replay, and from any future
   producer, and the property belongs to the DOCUMENT rather than to one
   function that happened to check.
5. **Every rule exits through exactly one recorded outcome.**
   Selected, or exactly one closed skip reason; never both, never neither,
   never two. `RenderShapeSelectionEvent.Accounted()` is that invariant as
   code, and the production sink logs its verdict as
   `render_shape_accounting=ok|violated`, so a lost outcome is diagnosable
   from the run's own artifacts. The same defect class — a refusal leaving no
   trace, recording the wrong reason, or going invisible once another rule
   produced a shape — was closed FOUR times case by case before this. A
   trend the shape budget had no room for is a COUNT
   (`render_shape_trends_omitted`), never a skip: a rule that fired cannot
   also be recorded as skipped without the accounting saying two things at
   once.

**What still cannot be charted, and why that is correct.** A fact carrying
BOTH a legacy breakdown and a the team and project time-series change time series serves the LEGACY
field's rows (the team and project time-series change's ruling, pinned against real data), and the
declaration travels with the rows through the SAME field selector
(`canonicalRowsField`) so the two can never describe different fields. Such
a fact therefore declares itself a `breakdown` and is correctly refused as a
trend. Serving both tables is design §5.1's P2 dual-read cutover — a
separate slice.

**Update rule.** A new render kind's producer updates this diagram in the
same PR. The seven kinds declared but unproduced in slice 1 (`table`,
`quadrant`, `treemap`, `sunburst`, `sankey`, `burndown`, `forecast`) each
have a the conditional-render-shapes work sub-issue; each adds one rule node and one shape node
here.

---

## 9 — Answer completeness promotion, and the outcome set that now derives it (S7c)

**What it answers.** "Did this answer stop early, and why — and how much of
an answer is actually here?"

Before the terminal-fields change, `terminal_status`/`terminal_reason`/`claimed_facts_count`/
`rows_count` existed only inside `cmd/acr-trial-merge-two-turn`'s
`twoTurnCaseResult` row (PR #315) — a corpus-report shape no
consumer of the real answer ever sees. `coverage` was already public.
North Star check 11 ("the answer contract is richer than the prose") had no
literal field for the other four; ask-dev and any other bounded consumer had
no way to render "missing/stale/partial/unavailable" without reading a trial
report that does not exist in production.

```mermaid
flowchart TD
    subgraph exits["every independent Investigate() exit — five, not one"]
        E1["engine.go — the decisive/synthesized path"]
        E2["unresolved.go — terminalResult (subjectless terminal)"]
        E3["structure.go — structureVetoResult"]
        E4["window.go — windowVetoResult"]
        E5["window.go — windowConfirmationRequiredResult"]
    end

    subgraph stamp["ComputeAnswerCompleteness — internal/contextfabric/completeness.go"]
        CAC["ComputeAnswerCompleteness(result)<br/>pure, reads Status/ClaimedFacts/Coverage/Limitations/Warnings"]
    end
    E1 -->|"immediately before Validate,<br/>AFTER SelectRenderShapes"| CAC
    E2 -->|"immediately before its own Validate"| CAC
    E3 -->|"immediately before its own Validate"| CAC
    E4 -->|"immediately before its own Validate"| CAC
    E5 -->|"immediately before its own Validate"| CAC

    CAC --> TS["terminal_status ← Status<br/>(verbatim, self-contained)"]
    CAC --> TR{"status == complete?"}
    TR -->|yes| TREMPTY["terminal_reason: absent"]
    TR -->|no| TRWHICH{"which channel disclosed why?"}
    TRWHICH -->|"SubjectResolution.ClarificationPrompt<br/>or Interpretation.ClarificationReason"| RC["clarification_reason_disclosed"]
    TRWHICH -->|"Coverage.DegradedReasons non-empty"| RD["degraded_reason_disclosed"]
    TRWHICH -->|"Limitations non-empty"| RL["limitation_disclosed"]
    TRWHICH -->|"Warnings non-empty"| RW["warning_disclosed"]
    TRWHICH -->|"none of the above"| RU["undisclosed"]
    CAC --> CFC["claimed_facts_count ← len(ClaimedFacts)"]
    CAC --> RWC["rows_count ← Σ len(fact.Rows)"]

    subgraph outcomes["S7c — the outcome set: what became of each requirement"]
        SEED["seedRequirementOutcomes(frame, deriver)<br/>calls the SHIPPED RequirementDeriver.DeriveRequirements —<br/>one authority, never a second derivation rule"]
        SEED --> ROWS["PlanRequirementOutcomeRow[]<br/>stage · requirement · obligation · outcome · impact<br/>· cause_* · served/declared"]
        ROWS --> OC{"outcome, closed ×5"}
        OC --> OSAT["satisfied"]
        OC --> ONAR["narrowed"]
        OC --> OUNA["unavailable"]
        OC --> ONAT["not_attempted — considered, not evaluated; the cause says why"]
        OC --> ONAP["not_applicable — UNREACHABLE in this slice"]
        ROWS --> IC{"impact, closed ×4:<br/>what the reader LOSES"}
        IC --> INONE["none"]
        IC --> ISCOPE["scope"]
        IC --> IDEPTH["depth"]
        IC --> IDIM["dimension"]
        DERIVE["DeriveAnswerCompletenessState(rows)<br/>TOTAL over the whole set — degraded is absorbing"]
        ROWS --> DERIVE
        DERIVE --> SCOMP["complete"]
        DERIVE --> SPART["partial"]
        DERIVE --> SDEG["degraded"]
        DERIVE --> SND["not_derived — the fourth state.<br/>An EMPTY set derives 'complete' vacuously under any<br/>total function over the other three, so an answer whose<br/>outcomes were never derived would claim the strongest<br/>completeness there is"]
    end
    CAC --> SEED
    SCOMP --> ST
    SPART --> ST
    SDEG --> ST
    SND --> ST
    ROWS --> OUTROWS["completeness.outcomes[]<br/>optional, append-only"]
    ST["completeness.state<br/>REQUIRED, closed ×4"]

    TS --> OUT["result.completeness<br/>REQUIRED field, exact-equality validated"]
    TREMPTY --> OUT
    RC --> OUT
    RD --> OUT
    RL --> OUT
    RW --> OUT
    RU --> OUT
    CFC --> OUT
    RWC --> OUT
    ST --> OUT
    OUTROWS --> OUT

    OUT --> REUSE["the REUSE degrade — a narrowing stage like any other.<br/>Strips evidence this caller may no longer see and, when<br/>stripping empties an object the contract requires to carry<br/>evidence, DROPS whole candidates, members, drivers,<br/>findings and paths. APPENDS one row (stage=reuse,<br/>cause=reuse_auxiliary_refs_stripped) and re-derives.<br/>Impact is decided by WHAT was lost: depth for references<br/>alone, scope when whole objects went."]
    REUSE --> OUT
    OUT --> PROJ["answerprojection.Project — APPENDS a row per cut it makes,<br/>then RE-DERIVES state from the extended set.<br/>SUPERSEDES 'copied verbatim, never re-derived' for the<br/>outcome layer only: a copied block cannot carry a NAME it<br/>never had, and naming the reduced requirement is the point.<br/>The counts below are still copied verbatim, un-clamped."]
    OUT --> HARNESS["cmd/acr-trial-merge-two-turn's chaos4525StampTerminal<br/>now reads result.completeness — no longer a side channel"]
    OUT --> ASKDEV["ask-dev renders result.completeness<br/>(pin bump required before this is consumed)"]

    classDef fixed fill:#123d1c,stroke:#3fa45b,color:#e8ffe8
    classDef gate fill:#3d2a12,stroke:#c08a3e,color:#fff3e0
    classDef unreachable fill:#3a1b1b,stroke:#a4453f,color:#ffe8e8
    class OUT,PROJ,REUSE,HARNESS,ASKDEV,ST,OUTROWS fixed
    class TR,TRWHICH,OC,IC gate
    class ONAT,ONAP unreachable
```

**The two things this diagram is making non-obvious-but-true.**

1. **There is no single funnel.** Unlike a naive reading of `engine.go`
   alone, `Investigate()` has FIVE independent result-construction-and-
   validate exit points (the decisive path plus four veto/terminal paths in
   `unresolved.go`/`structure.go`/`window.go`), each with its OWN `Validate`
   call. `Completeness`, like every other required field, has to be stamped
   at each one — a promotion that only patched the decisive path would 500
   on every clarification/no-match/veto answer the moment the field became
   required.
2. **`claimed_facts_count`/`rows_count` are the UN-CLAMPED totals, always.**
   The projection copies them verbatim from the canonical result rather than
   counting its own `key_facts` — a budget-clamped projection's array length
   answers "how much of the answer did THIS bounded read keep", never "how
   much did the investigation actually produce". A consumer that wants the
   full total reads `completeness`, not `len(key_facts)`.

3. **Completeness is DERIVED LAST, from the outcome set, at the surface that
   serves the answer.** Two invariants hold the layer together, and together
   they forbid the failure it exists to prevent — measuring completeness and
   then shrinking the document somewhere the measurement cannot see:

   > **APPEND.** Every narrowing stage between planning and the served
   > document appends outcome rows. No stage rewrites or removes another
   > stage's row.
   > **DERIVE LAST.** Completeness is a pure function of the whole set,
   > computed at the surface that serves the answer.

   The shrink is *itself* a row the measurement reads. This is why the
   `answerprojection.Project` edge above changed direction: under a census the
   old copy-verbatim rule was coherent, because counters travel with the
   document they describe. Under an outcome set it is not — every row could
   read `satisfied` while the served document had lost members and whole
   groups.

   **A status floor can put `status` below `completeness.state`**
. Completeness counts outcome rows only (vol 3 D25). A
   served-status floor that reads a coverage detail or a limitation which no
   outcome row states lowers the status alone. Three floors do this today:
   `applyUnverifiedProjectNarrowingStatusFloor` (the degrading
   `read_population_unverified` detail with raw `project_narrowing_unverified`),
   `applyStatusPoolCutStatusFloor` (the member-status pool-cut limitation) and
   `applyCutGraphReadStatusFloor` (the two degrading cut graph read details,
   Narrowed-graph-read disclosure).
   Such an answer reads `status: partial` beside `completeness.state:
   complete`: every requirement was met over the served population, and the
   status plus the detail or limitation carry the disclosure. That is not the
   authorization cut's case (the narrowed-cohort count), where the cut removed members
   and completeness itself was wrong, so outcome rows restate it.
   `terminal_status` still equals `status`, and the completeness authority
   never lifts a partial status back to complete.

4. **`not_derived` is a state, not a missing field.** No frame, or no
   deriver, and the answer says its outcomes were never derived rather than
   that nothing was lost. One outcome token is still unreachable
   (`not_applicable`): it needs the post-resolution requirement-refinement
   step, which belongs to the requirement-derivation seam, and a vocabulary
   member no producer can reach is a promise rather than a member.
   `not_attempted` is reachable: the read evaluator emits it (causes
   `fact_pruned`, `requirement_not_evaluable`), and the gap builder emits it
   for a turn that ended first. It means the requirement was not evaluated,
   not that no read was made.

5. **The stage vocabulary has FOUR members, and the fourth is the one that
   proves the rule.** `planning`, `assembled_result`, `projection`, `reuse`.
   The reuse degrade was missed on the first pass and found by adversarial
   review, serving an answer that had lost six of seven evidence references
   and three whole objects while still reporting `complete`. It is a WORSE
   instance than the assembly case this layer was built for — assembly
   refused, reuse serves — and it gets its own member rather than borrowing
   `assembled_result` because a reader must be able to tell which surface cut
   the answer: a budget the caller can widen is a different problem from an
   authorization that changed underneath a cached answer.

   The reuse stage also re-derives INSIDE the degrade, not only at the
   serving surface. That looks redundant and is not: the degrade validates
   the payload before anything is served, and the single-authority check
   rejects a block whose state disagrees with its own rows — so appending
   without re-deriving would turn every degraded reuse into a refusal,
   trading a usable narrowed answer for a disclosure gap.

**Not every `assembled_result` row is a narrowing.** The outcome set is also
where a COMPUTED obligation states its server step's result: the `count`
requirement's row carries the `membership_cardinality` step's cardinality in
`served`/`declared`, appended by `finalizeResult` (§11). A reader can tell it
from a reduction by its outcome token — an exact count is `satisfied`, and
the validator forbids a `satisfied` row from naming a cause or claiming an
impact. That is why the state derivation is unaffected by it: a satisfied row
contributes nothing to the running state, so an answer that served its count
in full still reads `complete`.

**Update rule.** A new `Investigate()` exit path (a sixth veto/terminal
shape) must stamp `Completeness` before its own `Validate`, in the same PR,
and add its box to this diagram. **Any narrowing surface between planning and
the served document APPENDS its own outcome rows and re-derives the state —
it never rewrites another stage's row — declares its own member of the stage
vocabulary, and adds itself to this diagram in the same PR.** The reuse stage
is here because that rule was applied to a surface nobody had counted as a
narrowing stage; the next one will be found the same way if it is not
declared.

**Served-status head.** The first sentence of `direct_judgment` and
`deterministic_answer` states the status the document is served with, not the
status the model draft carried when the head was composed. `restateServedStatusHead`
(`served_status_head.go`) swaps an opening complete/partial/degraded sentence for
the served one and keeps the rest; it runs at the end of
`ApplyServerCompletenessAuthority` (every serving path and the stored read route)
and inside `servedMeasurementShape`, so each budget measurement and lever weighs
the answer with its served-status head. A head with no such opening sentence
(no_match, clarification, client-written text) is left alone. `QueryVersion` v60.

---

## 10 — The grouped cohort and the three-stage budget (the grouped-cohort budget work / S5), and stage 3's two decision arms (S7c)

```mermaid
erDiagram
  ANSWER_PLAN ||--|| QUESTION_FAMILY : "resolved to"
  ANSWER_PLAN {
    QuestionFamily Family "closed, 8 members -- promoted to the wire by S5"
    QuestionFamilySource FamilySource "closed -- model / consensus / CARRIED / fallback"
    string FamilyVersion "question-family.v1, the reuse-key fence"
    SubjectKind GroupKind "grouped family ONLY; never read off another family"
    SubjectKind MemberKind "stamped from the cohort the graph returned"
    bool RequireDrivers "grouped_cohort_status: true"
    bool RequireRanking "grouped_cohort_status: FALSE -- a cross-group ranking was not asked for"
    RenderKind_list RenderKinds "authorizes; a shape outside it is refused, not drawn"
    FactKind_list FactKinds "WIDENING ONLY -- may add a kind, never remove one"
    PlanBudget Budget "the ceiling it was built against"
    PlanNarrowing_list Narrowing "every step actually taken -- this IS the disclosure"
  }
  ANSWER_PLAN ||--|| PLAN_BUDGET : declares
  PLAN_BUDGET {
    int MaxItems "effective: service config narrowed by the caller"
    int64 MaxSerializedBytes "effective: min(service, caller) -- what the route enforces"
    int MaxMembers "stage 1's pre-read clamp = MaxItems - SynthesisHeadroom"
    int SynthesisHeadroom "reserved for what synthesis will ADD -- MEASURED, not derived"
    NarrowingBasis NarrowingBasis "declared even when stage 1 does not act"
  }
  ANSWER_PLAN ||--o{ PLAN_NARROWING : records
  PLAN_NARROWING {
    PlanNarrowingStage Stage "cardinality / synthesis_input / assembled_result"
    NarrowingBasis Basis "canonical_id_lexical / largest_group_round_robin / attention_rank"
    int Before
    int After
    bool Groups "true only if GROUPS were dropped -- D2 makes this rare"
    BudgetOverrun Overrun "items / bytes; absent at stage 1, which measures nothing"
  }
  ANSWER_PLAN ||--o{ PLAN_REQUIREMENT_OUTCOME : "discloses (S7c, append-only)"
  PLAN_REQUIREMENT_OUTCOME {
    OutcomeStage Stage "planning / assembled_result / projection / reuse -- ITS OWN vocabulary, NOT the plan's"
    string Requirement "the obligation/role/subject COORDINATE, never a minted id"
    AnswerObligation Obligation "wire-mirrored, both-directions parity test"
    PlanRequirementOutcome Outcome "satisfied / narrowed / unavailable / not_attempted / not_applicable"
    AnswerImpactKind Impact "none / scope / depth / dimension -- what the READER loses"
    BudgetOverrun CauseOverrun "the DECLARED CEILING, not a selection order: no selection ran"
    CoverageDetailCode CauseCoverage "carried from the derivation's own reason, never re-classified"
    bool CauseObserved "false means DEFAULTED -- a defaulted cause may never read as an observed one"
    int Served "must be strictly less than Declared on a narrowed row"
    int Declared
  }
  COHORT ||--o{ COHORT_MEMBER : "flattened union (authoritative)"
  COHORT ||--o{ COHORT_GROUP : "group axis, absent on every flat cohort"
  COHORT {
    SubjectKind Kind
    bool Complete "CONJUNCTION over groups when grouped"
    bool Truncated "disjunction over groups when grouped"
  }
  COHORT_GROUP {
    SubjectRef Subject "the GROUP entity (a team), never one of its members"
    string_list MemberCanonicalIDs "references into Members -- not nested copies"
    bool Complete "the group's OWN completeness"
    bool Truncated "mutually exclusive with Complete, as on the cohort"
    int Total "size BEFORE narrowing"
  }
  COHORT_GROUP }o--o{ COHORT_MEMBER : "MANY-TO-MANY, deliberately"
```

**Why the group axis is many-to-many.** Ownership is a relation, not a
function: `devhealthfacts/shared.go`'s project rollups order
`team_project_ownership` by `source`, so a project's native and manual
ownership rows can both be current, and every rollup "must dedupe by
team_id". A validator forbidding a member in two groups would force the
engine either to drop a true ownership or to pick one silently. Member
IDENTITY stays unique — the flattened list is one entry per member, so the
item budget charges each member once.

**Why groups are references, not nested members.** The flattened list stays
authoritative, so a consumer that never learned about groups reads one member
list rather than two that could disagree; and a grouped cohort is exactly the
shape that strains the byte budget, so paying for every member twice would
make the grouping the cause of the refusal it exists to avoid.

**What a grouped cohort says it left out.** A grouped answer does not mark
itself partial, because the grouping is complete for the members it placed.
It instead appends one service-authored limitation per count that is not zero
(through the bounded limitation appender): members placed under no group
(ungrouped), members whose owning teams exceed what the facts list so each
appears under only some of them (cut, read off a member's
`owning_teams_omitted_count`), and members that appear in more than one group
(overlap). The cut count comes from the repository identity fact's
`owning_teams_omitted_count`, the rows its `owning_teams` table left out. A
read that could not load ownership discloses `owning_teams_unread`, and one
that cut the table `owning_teams_truncated`: ownership is unknown there, not
empty.

**Where the grouping comes from, and why it is the inverse of the design's own
phrasing.** §6.2 describes resolving groups then their members. That direction
is not reachable for a subjectless cohort: `hopWalk` runs only for committed
subjects and Q-A commits nothing, the subjectless path
(`chaos4348ExactNameCandidates`) never touches `Paths`, and the unreachable-fact-family disclosure change's
eligibility table has no team↔project policy and rejects that direction in its
own "deliberately absent" block. What IS available, free, at the right moment:
the owning team sits inside the project-subject facts the plan already reads —
`metrics.team_breakdown`, `workload`'s breakdown, `health.risk_breakdown` rows
where `scope == "team"`, and `flow`'s scope rows. So the group is read off the
members' own facts. **The consequence, stated rather than hidden: groups exist
only AFTER the fact read**, which is why the pre-read stage can clamp nothing
but the flat member cap and why member-first narrowing lives in stages 2 and 3.

**Why three stages.** Each budget becomes knowable at a different moment, and
§6.3a records three earlier specifications that all failed the same way —
enforcing a budget where the quantity did not yet exist, or where the measuring
code was not reachable. Stage 1 knows only cardinality. Stage 2 cannot count
the answer because synthesis is what *creates* the drivers, findings and claims
the budget charges. Only stage 3 can measure, and it measures with a
`contracts/v1` function both planes import — the route's 413 gate is an
assertion over the same numbers, not a second measurement.

### 10a — Stage 3's decision arms after S7c: narrow instead of refusing

**What it answers.** "This answer is over the ceiling. What happens next, and
if we still refuse, WHY did every lever fail?"

Before S7c the answer was short: the cohort is the only lever stage 3 has, so
a single-subject question arrived at `!canNarrow` with its entire repertoire
empty and refused — while the unresolved `SubjectResolution.Candidates`,
charged against that same ceiling, sat untouched.

```mermaid
flowchart TD
    M["MeasureContextFabricResponse(result)<br/>contracts/v1 — the SAME function the route's 413 gate uses"]
    M --> OV{"Overrun(budget)"}
    OV -->|fits| SERVE1["serve; emit the FIT event —<br/>the denominator for every narrowing rate"]
    OV -->|items or bytes| NSI["narrowSynthesisInput(params, plan)"]
    NSI --> CAN{"canNarrow?<br/>false when Cohort == nil or ≤1 member"}

    CAN -->|"no — declined:<br/>nothing_to_narrow / no_reserve /<br/>insufficient_deadline"| ARM1["ARM 1 — planCandidateNarrowing"]
    CAN -->|yes| RETRY["ONE bounded retry:<br/>re-synthesize over the halved cohort"]
    RETRY --> RM{"retry Overrun(budget)"}
    RM -->|fits| SERVE2["serve the retry"]
    RM -->|"still over"| ARM2["ARM 2 — planCandidateNarrowing"]

    ARM1 --> RED
    ARM2 --> RED
    RED{"narrowCandidatesToBudget:<br/>allowance = MaxItems − (Budgeted − declared)"}
    RED -->|"declared candidates cut to the allowance"| APPEND["APPEND one outcome row:<br/>outcome=narrowed, impact=scope,<br/>cause_overrun=items, stage=assembled_result"]
    APPEND --> FIN["finalizeResult → completeness RE-DERIVED<br/>from the extended set (never before the append)"]
    FIN --> REM{"re-measure — the stage's OWN fit check"}
    REM -->|"fits HERE"| SERVE3["narrowed and DISCLOSED<br/>outcome_reduction_applied=true<br/>outcome_reduction_inner_fit=true"]
    REM -->|"still over"| DECL
    SERVE3 --> FINAL{"the FINAL byte assertion, after the plan<br/>re-stamp and the display labels — both add bytes,<br/>so THIS is the first measurement of the document<br/>the route actually serializes"}
    FINAL -->|fits| SERVE200["serve 200"]
    FINAL -->|"over on bytes"| LATE413["413 — measured window ~9,550-9,599 bytes.<br/>The reduction dimensions stay TRUE: the cut WAS<br/>applied and it DID pass the stage's own fit.<br/>The refusal carries its own telemetry."]

    RED -->|"precondition failed"| DECL
    DECL{"OutcomeReductionDeclined —<br/>closed vocabulary, on the refusal event"}
    DECL --> D1["not_items_axis — a BYTE overrun.<br/>The arithmetic is exact on items and has no<br/>equivalent here; the alternatives are a guess<br/>dressed as arithmetic or an iterated shrink loop"]
    DECL --> D2["nothing_reducible — the resolver left no alternatives"]
    DECL --> D3["insufficient — the cut RAN and was not enough"]
    DECL --> D4["no_item_budget / would_not_reduce —<br/>total-function guards, unreachable from either call site"]
    D1 --> REFUSE
    D2 --> REFUSE
    D3 --> REFUSE
    D4 --> REFUSE
    REFUSE["planRefusal → AnswerBudgetRefusal → 413<br/>refusal_planned=true, and it NAMES which lever failed<br/>(retry declined as insufficient_deadline or nothing_to_narrow: a facts-only answer that fits is served first, facts_only_served=true)"]

    classDef fixed fill:#123d1c,stroke:#3fa45b,color:#e8ffe8
    classDef gate fill:#3d2a12,stroke:#c08a3e,color:#fff3e0
    classDef unreachable fill:#3a1b1b,stroke:#a4453f,color:#ffe8e8
    class SERVE1,SERVE2,SERVE3,SERVE200,APPEND,FIN fixed
    class OV,CAN,RM,RED,REM,DECL,FINAL gate
    class D4 unreachable
```

**Why the candidates and nothing else.** Drivers, findings and claimed facts
are cited by the composed judgment; dropping one leaves prose describing
content that is no longer present, which this seam may not introduce.
Resolution candidates are alternatives the resolver did NOT commit to —
nothing in the answer cites them — so removing them changes how many options
the caller is shown and nothing else. That is a real loss, which is why it is
disclosed as one rather than performed silently.

**Why the reduction's dimensions stop short of the final outcome.** The
stage's fit check is not the last word: the plan re-stamp (carrying the
narrowing step just appended) and the coverage display labels both add bytes
afterwards, so the final assertion is the first measurement of the document
the route serializes. An earlier revision published a single
`outcome_narrowed_instead_of_refused` flag, which asserted the answer was
SERVED — something this emitter cannot observe, and measurably false in the
~50-byte window drawn above. The dimensions now report what the stage itself
decided; the refusal, when it comes, carries its own telemetry.

**Why `refusal_planned` is decided AFTER the arm, not before.** The retry
arm used to build and emit its event before asking the outcome layer, so every
investigation the reduction went on to serve with a 200 also published
`refusal_planned=true` — a refusal counter counting answers that were never
refused. The decision is now taken first and the event describes the answer
that is actually served.

**Enforcement versus quota, as the boundary is drawn.** S7c owns
ENFORCEMENT — what happens when a quota is blown — for every shape, grouped
included, because the outcome set is the single disclosure authority. The
QUOTA side (per-group item attribution, the single allocator, `itemsPerGroup`,
`predicted_items`) belongs to the allocator seam, which will expose per-group
over-quota counts at assembly for this layer to act on. The candidates-only
reduction term above is S7c's; nothing here allocates, predicts or
apportions.

**Half of that seam has landed and half has not — see 10c**, which carries the
per-bucket item attribution now on every assembled-result line, and the reasons
the apportioning half was deliberately left out rather than shipped.

**Candidates are reducible and are NOT committed.** The allocator charges the
mandatory cohort member ROWS off the top and grants the rest; resolution
candidates are never part of that commitment basis, so `Agreement()` stays green
while S7c trims them. Their allowance is the REMAINDER — the ceiling less every
non-candidate bucket's real measured spend, with members floored at the
committed rows — read from the allocation the assembling stage already measured,
never recounted from the raw ceiling. That keeps one authority over the
apportionment while leaving candidates in the shared non-member headroom they
have always occupied: a bounded, disclosed reduction rather than a share
predicted before synthesis ran.

**What this does NOT deliver.** Assembly still MEASURES and then reduces.
Bounding assembly BY CONSTRUCTION — planning against declared caps so the
unfittable shape is never created — is a separate, larger change. A post-hoc
cap on candidates that called itself a plan would be that change renamed
rather than made.

### 10c — Item attribution: what the charged items were about, and why the allocator that would apportion them was not built

**What landed.** `AttributeContextFabricResultItems` splits exactly the
quantity `CountContextFabricResultItems(...).Budgeted()` reports into four
buckets from a closed vocabulary — `global`, `member`, `group`,
`multi_group` — and `MeasureContextFabricResponse` computes the split and the
count from ONE document in ONE call, so the two can never describe different
answers. The four counts ride on every `assembled_result` plan-narrowing line,
served and refused alike.

```mermaid
flowchart TD
    R["assembled InvestigationResult"] --> M["MeasureContextFabricResponse(result)<br/>contracts/v1 — one document, one call"]
    M --> C["Items — per-COLLECTION counts<br/>Budgeted() = Total() − Paths"]
    M --> A["Attribution — per-BUCKET counts<br/>global · member · group · multi_group"]
    VOCAB["ContextFabricItemBucketVocabulary()<br/>closed, four members"] -.->|"the only names a bucket can have"| A
    C --> INV{"Attribution.Total() == Items.Budgeted()"}
    A --> INV
    INV -->|"holds by construction: same result, same call"| STAMP

    STAMP["PlanNarrowingEvent.recordMeasurement(measurement)<br/><b>the ONE stamping path</b><br/>MeasuredItems · MeasuredBytes · Attribution together"]
    ARM1["arm 1 — measured FIT"] --> STAMP
    ARM2["arm 2 — retry synthesis FAILED"] --> STAMP
    ARM3["arm 3 — retry did not fit"] --> STAMP
    ARM4["arm 4 — planned REFUSAL"] --> STAMP
    ARM5["arm 5 — outcome layer served a narrowing"] --> STAMP
    STAMP --> LINE["context fabric plan narrowing<br/>stage=assembled_result<br/>measured_items · predicted_items ·<br/>attribution_global · attribution_member ·<br/>attribution_group · attribution_multi_group"]

    A -.->|"NEVER apportions · NEVER reserves · NEVER bounds"| X["✗"]
```

**Why one stamping path.** The five arms above each construct their own event.
Every decision dimension this seam has added was, at some point, present on
some arms and absent from others — written at three sites and read at none,
then reaching the served emitter and dropped on both refusal arms, then dropped
on the retry-that-fits path. Each fix was correct for the arm it addressed and
the omission moved one branch over. So the three numbers that describe one
measured document are written together by one method, and an AST walk over the
package fails the build if any arm assigns them directly again. That is a
structural remedy for a class four behavioural tests did not catch.

**Why the buckets, and not a flat total.** `measured_items=34 max_items=30`
tells an operator the answer was four items too big and nothing about where
the thirty-four went. Whether one group's items dominated, whether the cohort
rows alone consumed the ceiling, or whether cross-cutting drivers are landing
in a bucket nobody expected are different problems with different fixes, and
none of them is visible in a per-collection breakdown, because a collection
count does not know what an item is ABOUT.

**Attribution is not pricing.** An item naming several groups is ONE item and
is charged ONCE, to `multi_group`. What such an item would COST under some
per-group apportioning rule is a separate question, and answering it here would
break the totals-sum invariant the moment the rule changed. The invariant is
the only property this split must hold, so nothing that could threaten it lives
in the same function.

---

#### The allocator: a decision, recorded

The change that added the split was scoped to add an ALLOCATOR beside it — a
function apportioning `MaxItems` into per-bucket pools, publishing a per-group
`itemsPerGroup`, deriving the narration budget from the plan instead of the
static contract caps, and exposing per-group over-quota counts for enforcement
to act on. **That half was cut and is not in this codebase.** It was cut
because three consecutive adversarial reviews of it each found the same two
classes, and the fourth attempt would have been the fourth patch to a shape
whose failure mode is structural. The reasoning is written down here rather
than left in a branch, because the next person to reach for a per-group quota
will reach for the same shape.

**The shape that failed: partition with a remainder.** The allocator published

```
Reserved + NarrationBudget + TotalPooled() + Remainder == MaxItems
```

as an exact invariant, swept over ceilings {1, 2, 5, 30, 45, 300} × groups 0–4
× members 0–10. It is exact, it is well tested, and it is **structurally
incapable of catching a wrong pool**, for two independent reasons.

1. **`Remainder` is defined as whatever is left.** Any error in any pool is
   absorbed by it and the equation still balances. The only thing between that
   and a silent under-allocation is the remainder's own bound — which was set
   to the bucket VOCABULARY size (4) where the correct bound is the number of
   pools actually active (2 when there are no groups), so the guard was
   weakest in exactly the regime the live defect lived in. A mutation that
   under-allocated the member pool by one passed both packages green.
2. **It is an invariant over the PLAN, not over the RESULT.** It says the
   allocator's own numbers add up. It says nothing about whether the answer
   that gets built stays inside them — and `Budgeted()` charges quantities the
   partition never modelled. An answer with ten cohort member rows, nine global
   items, nine member-attributed items and six narration items satisfies every
   published pool and totals **34 against a ceiling of 30**.

**The class history, because one instance reads as carelessness and four read
as a property of the design.**

| class | round 1 | round 2 | round 3 |
|---|---|---|---|
| **A — a charged quantity with no pool** | narration: the whole budget apportioned, then narration given a share on top (39 vs 30) | the **member bucket** had no pool at all (34 vs 30) | member **ROWS** are charged to `Budgeted()` and never debited (34 vs 30) |
| **B — a quota written, never read at the line** | written at 3 sites, read at **none** | reached the served emitter, dropped on **both refusal arms** (round 1's pin was lexical, so it proved the text existed, not that anything consumed it) | both arms pinned only lexically again; and the **retry-that-FITS** path emitted zeros |

Four findings in each round. Each fix was correct for the instance it
addressed, and the class simply moved. The second revision made *"a bucket in
the vocabulary with no pool"* structurally unexpressible by deriving the pools
from the bucket vocabulary itself — and class A promptly reappeared as a
charged quantity **that is not a bucket at all**. That is the lesson in one
sentence: **an invariant that can only see the quantities it enumerated will
keep missing the ones it did not.**

**The candidate shape, for whoever builds it: a LEDGER, asserted on the real
result.** Instead of apportioning a budget into pools up front, record every
quantity that reaches `Budgeted()` — member rows, narration, and each bucket —
as a DEBIT against one budget, and make the invariant

```
Σ debits == CountContextFabricResultItems(result).Budgeted()
```

checked on the **served document**, never on the plan. This closes class A by
construction: a charged quantity with no debit makes the sum disagree, and the
sum is checked against what was actually measured, so a quantity nobody
modelled cannot hide. It also removes the second-authority problem — exposure
and allocation read one structure rather than computing the same number twice.

Its honest costs: a ledger is a *reconciliation*, and deciding a per-group
quota before synthesis runs still requires a forward projection, so a ledger
validates an allocator rather than replacing one. It also needs a ruling on
what happens when the ledger disagrees, and that is ENFORCEMENT, which §10a
draws as S7c's. The attribution above is the ledger's measuring half, built
first and on its own, which is why it asserts its total against `Budgeted()`
rather than against any plan.

**What stays broken, said plainly rather than left to be rediscovered.**
Narration still reads the static contract caps — 50 drivers and 250 claimed
facts — which say what a document may legally CARRY and nothing about what the
item budget can AFFORD. Measured by calling the function itself:
`cohortDriverNarrationBudget(50, 4, 250, 0)` returns 15 members at 3 drivers
each, so with four drivers from synthesis it authorises **45 narrated judgments
and as many minted claims — 90 items on top of synthesis' four, against a
ceiling of 30**. (A live cohort narrates only members carrying a ranked driver,
so a given run charges less than the authorisation; the authorisation is what
the caps permit and what the item budget never sees.) It is a second spender on
one ceiling and it is the largest single source of the overrun. **It is not
fixed here and it is tracked separately**; the split above is what makes it
visible from a run's own artifacts for the first time, which is the whole
reason this half was worth shipping before the half that would bound it.

**And one arithmetic fact that reframes the fix for whoever takes it on.**
`planBudget` sets `MaxMembers = MaxItems − SynthesisHeadroom`, and the grouped
headroom is a CONSTANT 20:

```
ceiling 30 (the rig default)  → MaxMembers 10 → 20 items left for everything else
ceiling 45 (the prod overlay) → MaxMembers 25 → 20 items left for everything else
```

The non-member allowance is **20 at both ceilings** — five per group at four
groups, identically. Raising `MaxItems` buys member slots and exactly zero
extra items for drivers, claims, findings and candidates, so no amount of
raising the ceiling relieves the per-group squeeze. Group-aware headroom
(equivalently: lowering `MaxMembers` when groups are present) is the lever;
expecting a bigger ceiling to make grouped answers fit is an arithmetic mistake
rather than a measurement question.

**Update rule.** Any change to the bucket vocabulary,
`AttributeContextFabricResultItems`, `MeasureContextFabricResponse`'s
measurement shape, or the arms that stamp it updates this sub-diagram in the
same PR. A new spender on the item budget is the class this section exists to
record: it belongs in one place that can see every claimant, never given a
ceiling of its own.

### 10b — The grouping REFUSAL, and how its disclosure reaches the reader

The group axis is read off the members' own facts, so the plan's declared
`GroupKind` and the kind the fact rows actually carry can disagree. When they
do, grouping is refused **wholesale** — keeping the members whose source
happened to agree would present a partial axis as a complete one — and the
question is answered flat.

**There are TWO ways the axis fails, not one, and the reader is owed the
difference.** A *mismatch* means the source disagreed: it grouped by something,
just not the asked-for thing, so the disclosure can name where to look instead.
*No placement* means the source was **silent** — not one member's facts carried
a group-scoped row of any kind — so there is no second axis to name, and the
outcome carries the planned kind and the unplaced COUNT rather than a second
kind. Both deliver no group axis, both clear `plan.GroupKind`, both owe the
reader a sentence; they are two members of one closed vocabulary
(`CohortGroupingRefusal`), not two mechanisms.

The no-placement arm used to be **silent in both directions**: it returned a
zero-valued outcome and its engine branch emitted no telemetry line at all, so
the only surviving trace was the cleared `plan.GroupKind` — indistinguishable
from a plan that never asked for a group axis. Neither the operator nor the
reader was told.

**A partial placement is neither of these and is not a refusal.** Some members
unplaced while groups were built is a served grouped answer; the unplaced
members ride the flat list and the outcome stays zero-valued. The firing
condition for `no_member_placed` is ZERO groups built.

A flat answer to a grouped question is only honest if the reader is told. That
is the half this sub-diagram exists to make visible, because it is the half
that broke: the disclosure was composed correctly and then silently **dropped**
by a later composer, and nothing in this document showed that such a thing
could happen. That hazard is now doubled and named: the two disclosure families
share their opening and closing words, so each must be **registered** in
`IsContextFabricServiceAuthoredLimitation` and each recogniser must refuse the
other's sentence — an unregistered interpolated disclosure is, to the
displacement rule, a model caveat.

```mermaid
flowchart TD
    PLAN["AnswerPlan.GroupKind<br/>(the model's question frame)"]
    ROWS["group assignment rows<br/>(kind read where the row was ACCEPTED)"]
    PLAN --> ANY{"any row names a group?"}
    ROWS --> ANY
    ANY -->|"no row, any member"| NONE["REFUSE — SOURCE SILENT<br/>outcome.Refusal = no_member_placed<br/>+ planned_group_kind, ungrouped_members<br/>on grouping telemetry"]
    ANY -->|yes| CMP{"kinds agree?"}
    CMP -->|"yes, every row"| BUILD["build groups<br/>COHORT_GROUP per group<br/>(members with no row stay ungrouped —<br/>a SERVED answer, not a refusal)"]
    CMP -->|"no"| REFUSE["REFUSE WHOLESALE — SOURCE DISAGREED<br/>outcome.Refusal = group_kind_source_mismatch<br/>+ planned_group_kind on grouping telemetry"]

    REFUSE --> FLAT["answer is composed FLAT"]
    NONE --> FLAT
    REFUSE --> DISC["applyGroupingRefusalDisclosure"]
    NONE --> DISC

    subgraph bounded["appendBoundedLimitations — the ONE path into Limitations"]
        DEDUP["dedup → normalize to cap → append"]
        FULL{"list at the contract cap?"}
        DROP["displace the LAST MODEL-AUTHORED caveat<br/>never a service disclosure"]
        COUNT["displaced count → result.LimitationsDisplaced"]
        DEDUP --> FULL
        FULL -->|yes| DROP --> COUNT
        FULL -->|no| COUNT
    end

    DISC -->|"ALLOW-LIST per vocabulary member (D10)<br/>mismatch → ContextFabricGroupingRefusalLimitation(planned, source)<br/>no_member_placed → ContextFabricGroupingUnplaceableLimitation(planned)<br/>unknown → discloses NOTHING (fail closed)"| DEDUP
    REG["IsContextFabricServiceAuthoredLimitation<br/>= fixed list OR a PARSE of EITHER interpolated family<br/>(every interpolated kind must be a closed-vocabulary member;<br/>the two parses must refuse each other's sentence)"]
    REG -.->|"answers 'service or model?'"| DROP
    REG -.->|"coherence oracle for a positive count"| VAL

    COUNT --> LATER["commit affirmation — the ONLY composer<br/>that runs AFTER this one, and the one<br/>that displaced this disclosure"]
    LATER --> DEDUP
    COUNT --> VAL["result Validate → served answer"]
```

**Assembly order, because "a later composer" is only checkable if the order is
written down.** Every one of these appends through the bounded appender, in
this sequence inside `synthesizeAndAssemble`:

```mermaid
flowchart LR
    RD["1 retrieval degradation"] --> TL["2 temporal"] --> SO["3 status override"]
    SO --> FS["4 fact scope"] --> GR["5 GROUPING REFUSAL"] --> CA["6 tuple-aware commit affirmation<br/>census-bearing tuple skips anchor status"]
    CA --> V["Validate → Save → served"]
```

`applyCommitAffirmationForWorkItemTuple` is the final wrapper. It calls the
ordinary composer when there is no work-item census; a census-bearing tuple
skips anchor-status affirmation because its content concerns retained members.

So the grouping refusal is fifth of six, and **commit affirmation is the only
composer that runs after it** — which is precisely why that one, and no other,
was able to displace it. Retrieval degradation, temporal and fact scope all run
BEFORE the refusal and can only contribute to the list it finds already full;
they are not candidates for having dropped it.

**The defect this drawing would have prevented.** The refusal sentence is
**interpolated** — it names the axis asked for and the axis the facts support —
so the exact-match registry of service-authored disclosures could not hold it.
To the displacement rule an unrecognised disclosure is a model caveat, so on a
full limitation list the commit-affirmation composer displaced it and the
served flat answer said nothing about having been answered on a different axis.
The dotted edges are the fix: recognition is a **parse** whose two interpolated
segments must be closed subject-kind vocabulary members, so a model caveat that
merely opens with the same wording cannot become undisplaceable and take a real
caveat's slot.

**Two properties worth reading off the shape.** Every arrow into `Limitations`
passes through the bounded appender — there is no second door — and every
displacement is counted, because a displaced list and a list that simply had
room are the same length and end the same way, so the count is the only record
the dropped caveat existed.

**Update rule.** Any new service-authored disclosure, any new composer that
runs on a composed result, or any change to the recognition rule updates this
sub-diagram in the same PR. An **interpolated** disclosure additionally needs a
sole composer and a parse-based recogniser; a list of constants cannot hold it.

**Update rule.** Any change to `PlanAnswer`, the narrowing stages,
`ContextFabricCohortGroup`, the outcome row, or stage 3's decision arms
updates this diagram in the same PR.

---

## 11 — Obligation → requirement derivation, and what a COMPUTED obligation consumes

The requirement layer crosses a validated frame's derived obligation set with
the registry's own declarations and produces one row per cell. Each obligation
is classified READ or COMPUTED (the §13.2.3 kinds table): a read row names the
fact kinds that can serve it, a computed row names the SERVER STEP that
satisfies it.

**The amendment this diagram records (§13.2.3, seam S7b-ii).** A computed row
used to name its step and nothing else. The derivation's own rule said a
computed obligation "is unavailable only when ITS INPUTS ARE" — while naming
no inputs, so nothing could act on it. The six-authority parity proof was the
first thing that had to: it could not rule that a fact kind lost by retiring a
planning authority was *not* an input of a computed step, so it had to assume
every such loss might be, and **no authority was retirable on that evidence.**

A computed step now declares what it consumes, as a CLASS plus (for the
fact-reading class) the kinds:

```mermaid
flowchart TB
    OB["frame's derived obligation"] --> K{"KindOfObligation<br/>(§13.2.3 kinds table)"}

    K -- read --> R1["seed.KindsFor(obligation, subject)<br/>from the producers' own declarations"]
    R1 --> RR["row.FactKinds = serving kinds<br/>row.Dimensions = their declared dimensions"]

    K -- computed --> S["StepForComputedObligation<br/>rank_cohort | membership_cardinality"]
    S --> P{"stepNeedsAResolvedMemberSet<br/>reads RunsOverResolvedMemberSet,<br/>NOT the input class"}
    P -->|"does not run over a member set"| I
    P -->|"runs over a member set"| Q{"contextfabric.CohortMemberKindFor<br/>ONE predicate, read by this layer<br/>AND by the discovery seam"}
    Q -- discoverable --> I
    Q -->|"not_a_cohort_variant<br/>no_member_kind<br/>member_kind_unservable"| U["row.Unavailable =<br/>computed_population_absent<br/>Step stays EMPTY, Quantifier none<br/>so no read is planned for its inputs"]
    I["InputsForComputedStep<br/>THE AMENDMENT"]
    I --> IC{"input CLASS"}
    IC -- fact_kinds --> IK["row.InputFactKinds<br/>= cohortRankingFormulaKinds<br/>(health, workload, readiness,<br/>operational_deficiencies, investment)"]
    IC -- resolved_member_set --> IN["no fact input<br/>row.InputFactKinds empty,<br/>stated POSITIVELY by the class"]
    IK --> CR["row.FactKinds stays EMPTY<br/>a computed cell plans no read of its own"]
    IN --> CR

    I --> EX{"row.StepExecution<br/>does the SERVER run it?"}
    EX -- server_executed --> XR["RankCohort<br/>between the fact read and Synthesize"]
    XR --> RO["finalizeResult: join published ranking requirement<br/>to served member qualification and population<br/>append one assembled_result outcome before completeness"]
    EX -- server_executed --> XC["ComputeMembershipCardinality<br/>in finalizeResult, over the SERVED member set"]
    XC --> OUT["appended as the count requirement's<br/>assembled_result outcome row:<br/>served / declared + the outcome token"]
    OUT --> TEL["RecordMembershipCardinality<br/>reads the SERVED row, never recounts"]
    XC --> XU["appendUnresolvedMemberSetOutcomes<br/>in finalizeResult, immediately AFTER the count sibling<br/>over EVERY step the declaration table says<br/>runs over the resolved member set"]
    XU --> OUT2["a SERVABLE kind whose search retained no members:<br/>assembled_result row, unavailable,<br/>computed_population_absent<br/>(idempotent, so the count sibling's richer row stands)"]

    RR --> T["RequirementDerivationSummary<br/>+ requirement_computed_input_kind_* counts<br/>+ ComputedStepExecutions<br/>(histograms over the closed vocabularies,<br/>zeroes included)"]
    CR --> T
```

Ranking outcomes use the server-computed member qualification. All members must
have qualified scores over a complete population for `satisfied`. Provisional
scores report reduced evidence depth; no scored members report `unavailable`.
An incomplete or narrowed population reports scope loss. Missing signals remain
on the members. The fallback evidence cause is marked unobserved when no provider
reported a cause. Empty or unresolved sets have no ranking to serve. Finalization
appends once per published requirement; fresh retries evaluate the new document.
The canonical pull-request state and incident status each contribute one served
state reading. The corroborated state requirement remains `narrowed/depth` at
1 of 2 readings. Neither fact satisfies the separate required health obligation,
which retains its own unavailable outcome when unsupported.

**Why the class exists, rather than just a kinds list.** `membership_cardinality`
counts the resolved member set and reads no fact. Spelling that as an empty
kinds list would be indistinguishable from "nobody has declared this step's
inputs yet" — the silent emptiness the seam exists to forbid, reproduced
inside its own fix. The class makes "consumes no fact" an assertion.

**Why producibility is decided in TWO places, and why that is not two authorities.**
A computed step that runs over the resolved member set can fail to run for four
reasons, and only three of them are knowable before retrieval: the expression
enumerates nothing, it declares no member kind, or it declares a kind no
discovery arm serves. Those three are one closed decision,
`CohortMemberKindFor`, and it lives in `internal/contextfabric` beside the
subject-kind vocabulary precisely so BOTH readers can reach it — this
derivation, and the discovery seam one layer up, which imports this package and
could never be imported back. It was rebuilt by hand here once, a conjunct per
review round, and over the fifteen published subject kinds the two answers
disagreed for TWELVE: a ranking row named `rank_cohort` as its server while the
seam refused to build the cohort, so nothing computed the ordering the answer
claimed.

A kind may also be servable ONLY as the members of a named anchor
(`scopedOnlyCohortKinds`, today `deployment`): `CohortMemberKindFor` admits it
for `children_of_scope` and refuses it for `discovered_kind`, `grouped_members`
and a counted `organization_scope`. After anchor resolution the engine refuses
a deployment cohort unless exactly one repository, team or project is committed
and the interpretation declared no other anchor kind. A repository reaches its
deployments in one hop and a team in two (through the repository's
`OWNED_BY_TEAM` edge); a project has no repository edge, so the adapter runs a
dedicated bounded read instead of a wider pool radius: project
`<-BELONGS_TO_PROJECT-` issue `-LINKS_PULL_REQUEST->` pull request
`-BELONGS_TO_REPOSITORY->` repository
`<-BELONGS_TO_REPOSITORY-` deployment (`falkorgraph/project_deployment_walk.go`).
A project none of whose issues links a pull request is the named
`graph_project_deployments_unlinked` limitation, never an empty cohort. The cohort then asks for the
per-deployment facts (`cohortFactRequirements`). The deployments requirement
applies to every investigation subject, so the committed anchor repository's
own deployments rollup is read beside them; a deployment and its repository
carry the same repository grant (`repoAuthorization`), so the rollup reveals
nothing the cohort list does not. The repository and team cohorts do not ask
for the rollups.

An `organization_scope` frame that counts nothing ("what is our biggest
delivery risk", "where is delivery stuck across the organization") is answered,
never refused. The organization as one subject has only the investment and
source-health facts, so the bounded repair `organization_scope_survey`
(`frame_repair.go`) re-reads the frame as a `discovered_kind` survey of the
organization's own members, with `rank_or_survey` added: the frame's own member
kind when servable, else the interpretation's requested kind when servable,
else `team` (the ownership unit every burden composite fact serves). The answer
then carries the cohort's evidence, coverage and uncertainty like any cohort
survey, and a fixed sentence that names its basis: a roll-up over the
organization's teams (or projects, repositories, ...), not an organization-wide
measure. The repair stamps `QuestionFrame.OrganizationSurveyMemberKind` so the
served answer, and a carried frame, can say so; the sentence is attached only
when the served member set is that kind, has members and no subject was
committed in its place. When the survey finds no
member, the engine reads the caller's organization subject instead of ending in
`no_match`, and the answer says no member was found: a missing member set is
not a healthy one. An organization-scope investment question
(`allocate_investment`) is not repaired: when no subject resolves, the engine
reads the caller's organization subject, whose investment fact covers every
repository once, and the answer names that roll-up only when the fact was read
(else it says the fact was not found). An answer read from the organization
subject is served `partial`, never `complete`, while any requirement it derived
is unavailable (`applyOrganizationSubjectStatusFloor`), and the decision line
`context fabric organization subject read` records the reason and the facts
read. The former
`organization_scope_unsupported` refusal has no producer; the basis stays in
the contract only so stored results that carry it still validate.

The FOURTH reason is a runtime fact nobody can decide at derivation time: a
perfectly servable kind whose search retains no members. `DiscoveredCohort`
returns a nil cohort in that case, so the correction belongs on the served
document, and `finalizeResult` makes it beside the count sibling — for every
step the declaration table says runs over the member set, not for the two that
exist today. The two places are one decision each, taken where its fact lives;
what is not duplicated is the predicate.

**Why the inputs are NOT folded into `FactKinds`.** `FactKinds` means *kinds
that can SERVE this cell*, and every existing reader — the plan projection
included — treats it as a planned read. A computation's inputs are facts some
*other* cell is responsible for reading. Two fields keep both statements true
at once: this cell reads nothing, AND these are the kinds its step consumes.

**Where `rank_cohort`'s inputs come from.** Not from its docstring, which
claimed it "depends on the read obligation `principal_drivers`". `RankCohort`
reads no obligation: its five signal families each read one named fact kind
(`investmentMixSignal` → `FactInvestment`, `healthRiskSignal` → `FactHealth`,
`deficiencySeveritySignal` → `FactOperationalDeficiencies`,
`readinessGapSignal` → `FactReadiness`, `workloadPressureSignal` →
`FactWorkload`). Those five are `cohortRankingFormulaKinds`, already named
once in this package — the SAME set §7's diagram shows the engine injecting
unconditionally whenever the resolved graph context carries a cohort. The
declaration references that variable rather than restating it, so the engine's
injection and the step's declared inputs cannot drift.

**Declaring an input is not planning a read**, and the parity proof depends on
the difference. A lost kind that is a declared input *and* unserved by any read
row still blocks a retirement (`computed_step_input_unserved`), because
retiring the authority would remove the only thing planning to read it. What
changed is that this is now decided per cell against the declaration, instead
of assumed for every loss on any frame with a computation.

**Declaring a step is not running one, and that is the second half of the
amendment.** A computed obligation's row also declares its EXECUTION.
`membership_cardinality` was `declared_only` — named by the vocabulary and
satisfied by nothing, so the count reached a reader through the model
narrating over whatever facts the plan happened to read. Under that mechanism
retiring an authority's reads CAN change the answer, which is exactly what a
`superior` ruling asserts it cannot; the parity proof therefore blocked five
cells on `computed_step_not_wired` rather than clearing them on the strength
of a step nobody ran.

**Where the step now runs.** `ComputeMembershipCardinality` counts the
resolved member set, and `finalizeResult` states the result on the served
document as the `count` requirement's own `assembled_result` outcome row —
`served` and `declared`, with the row's closed outcome token distinguishing a
count exact over the resolved set (`satisfied`) from one served over a set a
stage narrowed (`narrowed`, which the row's validator forces to name the
mechanism that cut it). It runs in `finalizeResult` and nowhere earlier
because stage 3 can narrow the cohort and re-synthesize: a cardinality
computed before that would name a member set the reader never receives.

**What the count does NOT claim.** It counts the RESOLVED member set, which is
the step's own declared input. Whether that set is the whole population is a
coverage question, and `Cohort.Complete`/`Cohort.Truncated` already answer it
— they ride the telemetry line beside the number for that reason. A count
over a cohort the graph read stopped short of is a true count of the resolved
set and a lower bound on the population. Making the population itself
countable needs a census the pre-read clamp (§10) makes unobservable.
Synthesis prose is also still the model's: this makes the count a server
result, it does not stop the model stating a number in words.

**Update rule.** Any change to the obligation kinds table, the computed-step
table, the input declaration, the EXECUTION declaration or where a
server-executed step runs, or `DerivedRequirement`'s fields updates this
diagram in the same PR.

---

## 12 — Work-item membership S1 and admission gate

```mermaid
flowchart TD
  INPUT["resolved project anchor<br/>current authenticated principal<br/>raw repository selector<br/>positive plan/request caps<br/>context deadline"] --> PORT["WorkItemMembershipPort.BeginWorkItemMembership<br/>internal/contextfabric/work_item_membership.go"]
  PORT --> ADAPTER["devhealthfacts.WorkItemMembershipReader<br/>validate project identity<br/>derive scope from principal + raw selector<br/>5751 helper is the only selector translation"]
  ADAPTER --> GATE["shared default process gate<br/>WorkItemMembershipGate.Acquire<br/>32 in-flight permits + 32 queue slots"]
  GATE -->|"permit or queued admission"| LEASE["register lease with response owner<br/>before S1 or telemetry"]
  GATE -->|"queue full / cancelled"| GREFUSE["refuse before query<br/>gate Info record"]
  LEASE --> SETTINGS{"deadline has at least one whole second?"}
  SETTINGS -->|"no"| DREFUSE["refuse before S1<br/>deadline_too_short Info record"]
  SETTINGS -->|"yes"| RESOURCE["shared workitem_scope resource constants<br/>typed Settings: rows 8192 · memory 64 MiB · threads 1<br/>S1 result ceiling K+1 · overflow modes throw"]
  RESOURCE --> SQL["ONE atomic S1 statement<br/>project_membership_presence m<br/>INNER JOIN work_items FINAL<br/>WorkItemScopeSQL repos join + org predicate<br/>unique provider-qualified project resolution<br/>optional w.status = status_filter predicate<br/>optional w.&lt;created|completed|updated&gt;_at window<br/>same authorization expression as the mask<br/>authorized-first, canonical order, LIMIT C+1"]
  SQL --> COUNTS["12-column stream: member identities and counts<br/>future-boundary and transition assertions<br/>one identity-free anchor sentinel"]
  COUNTS --> FAILURE{"query, scan, iterator, or row error?"}
  FAILURE -->|"yes"| UNMEASURED["discard every scanned row<br/>state=unmeasured<br/>existing limitation string"]
  FAILURE -->|"no"| VALIDATE["exactly one valid resolved sentinel<br/>resolved member rows<br/>validate finite counters and<br/>same-row counter consistency<br/>authorized flag 0/1<br/>derive + compare canonical identity<br/>dedup, then canonical sort"]
  VALIDATE -->|"invalid"| VUNMEASURED["state=unmeasured<br/>no member claim"]
  VALIDATE -->|"valid"| EXCLUDED{"GitLab anchor, or GitHub<br/>without ghprojv2 project column?"}
  EXCLUDED -->|"yes"| XUNMEASURED["state=unmeasured<br/>retain transition/future assertions"]
  EXCLUDED -->|"no"| ZERO{"zero authorized AND<br/>capped population reached C+1?"}
  ZERO -->|"yes"| DENIAL["zero-authorized overflow<br/>state=unmeasured denial"]
  ZERO -->|"no"| CENSUS{"authorized population reached C+1?"}
  CENSUS -->|"no"| EXACT["state=exact<br/>including measured zero"]
  CENSUS -->|"yes"| FLOOR["state=floor<br/>population_complete=false<br/>authorized lower bound"]
  FLOOR --> SERVE["serve up to K=min(200,<br/>positive plan cap, positive request cap)"]
  EXACT --> SERVE
  SERVE --> RESULT["WorkItemMembershipResult<br/>+ held lease"]
  UNMEASURED --> RESULT
  VUNMEASURED --> RESULT
  XUNMEASURED --> RESULT
  DENIAL --> RESULT
  RESULT --> EVENTS["configured slog Info path<br/>eventspec declaration + certifier<br/>finite fields; missing remains distinct from zero"]
  RESULT --> RESPONSE["response owner holds through HTTP writes<br/>or direct Engine return"]
  RESPONSE --> RUNTIME["hosted Engine tuple reuse and fresh dispatch are wired<br/>fresh dispatch reads retained status/title content<br/>reuse runs no S2 or S3"]

  classDef fixed fill:#14532d,stroke:#22c55e,color:#ffffff
  classDef refuse fill:#7f1d1d,stroke:#ef4444,color:#ffffff
  classDef gap fill:#78350f,stroke:#f59e0b,color:#ffffff
  class LEASE,RESOURCE,SQL,COUNTS,VALIDATE,EXACT,FLOOR,SERVE,RESULT,EVENTS fixed
  class GREFUSE,DREFUSE,UNMEASURED,VUNMEASURED,XUNMEASURED,DENIAL refuse
  class RUNTIME fixed
```

**Caption.** The reader is used by stored tuple reuse and fresh dispatch.
It accepts a project anchor, the live authenticated principal, and the raw
repository selector. It derives the library authorization scope inside S1,
then uses the same rendered authorization expression for the mask and the
joined work-item relation. No pre-read lookup supplies a grant, and no
caller-supplied typed scope is trusted. The statement reads the production
membership view with organization-qualified `work_items` and `repos` joins,
projects the transition counters, and takes an authorized-first C+1 window so
an exact census can be separated from a floor. S1 consumes the same private
row, memory and thread constants as the content readers through typed
`readers.Settings`; it adds no SQL settings suffix. Its own whole-second
deadline handling, five-second default, `ErrWorkItemMembershipDeadlineTooShort`
and K+1 result ceiling remain separate from the content settings helper.
Native limit failures discard the stream rather than reporting a partial census.

Unknown and zero remain different outcomes. Query or scan failure, invalid
row shape, excluded GitLab/GitHub column arms, and zero-authorized overflow
do not claim a population. A resolved, identity-free sentinel with no member
rows is an exact measured zero; a missing, duplicate, malformed or unresolved
sentinel is unmeasured. C+1 authorized rows establish a lower-bound floor;
denied rows alone do not establish that floor. The response cap K can only
narrow the fixed 200-member serving limit. The lease is registered with the
response owner immediately after acquisition and is not released when S1 returns. S1 and gate decisions
reach the configured Info collection path and eventspec certifier with finite
fields only.

**Activation boundary.** Hosted composition constructs the membership reader
for tuple reuse and the narrow fresh tuple described in §14. Reuse reads only
S1 and serves stored member status/title facts. Fresh dispatch uses the same
authorization renderer and response owner, then reads retained-member content.

**Anchors.** The request/result/port and telemetry types are in
`internal/contextfabric/work_item_membership.go:15-145,147-287`; admission
and lease behavior is in `internal/contextfabric/work_item_membership_gate.go:8-106`;
the adapter, settings, census validation, and query are in
`internal/contextfabric/devhealthfacts/work_item_membership.go`; shared resource
constants are in `internal/contextfabric/devhealthfacts/workitem_scope.go`. The
certified `WorkItemMembershipS1` and `WorkItemMembershipGate` declarations are in
`internal/contextfabric/eventspec/spec.go`, with constructors generated in
`internal/contextfabric/eventspec/zz_generated.go`.

**Update rule.** Any later activation, SQL-shape change, admission-bound
change, lease-owner change, or event-field change updates this boundary
diagram in the same PR.

---


## 13 — Persisted work-item tuple reuse and response ownership

```mermaid
flowchart TD
  SAVE["Engine.saveResult<br/>preserve bounded pre-membership terminals<br/>otherwise require retained-member evidence"] --> ROW[("immutable Postgres row<br/>payload + semantic_state.work_item_census<br/>state, value, retained count<br/>requested repository scope + grant digest")]
  ROW --> FIND["FindReusable returns payload + decoded reading<br/>same semantic codec as Get"]
  FIND --> CLAR["stored clarification determination first"]
  CLAR --> CLASS{"available project / children_of_scope /<br/>work_item / scoped_cohort_status reading?"}
  CLASS -->|"other result"| GENERIC["existing generic authorization recheck"]
  CLASS -->|"tuple"| CHECK["payload closure + valid census<br/>current-grant/requested-repository digest equality"]
  CHECK --> ANCHOR["CandidateVerifier → live AnchorMember<br/>CURRENT principal, repository/project/team scope<br/>CURRENT pinned binding"]
  ANCHOR --> S1["bounded BeginWorkItemMembership<br/>register permit immediately<br/>then one S1 statement"]
  S1 --> EQUAL{"same measured state, value<br/>and retained identity set?"}
  EQUAL -->|"yes"| HIT["serve stored census and facts<br/>no population-0 backfill<br/>derive D47 served from final cohort"]
  CLASS -->|"payload tuple, reading unavailable"| MISS
  CHECK -->|"declined"| MISS
  ANCHOR -->|"declined"| MISS
  S1 -->|"refused / error / unmeasured"| MISS
  EQUAL -->|"no"| MISS["ordinary miss<br/>release and remove discarded lease<br/>BEFORE fresh continuation"]
  HIT --> CAPACITY{"transformed coverage fits v1<br/>and detail/reason pairing?"}
  CAPACITY -->|"valid"| WRITE["marshal → audit → response write<br/>including error and recovered-panic writes"]
  CAPACITY -->|"invalid"| ERROR["safe 500 / internal_error<br/>no fresh investigation; no dropped failures"]
  ERROR --> WRITE
  WRITE --> COMPLETE["creator completes owner<br/>on synchronous handler exit or unwind"]
  ROW --> GET["Get by id; MCP forwards API result<br/>NO S1 and NO lease"]
  GET --> DIGEST{"valid census and equal digest<br/>over current grants + persisted scope?"}
  DIGEST -->|"equal"| STORED["derive persisted census D47 on detached coverage"]
  STORED --> CAPACITY
  DIGEST -->|"unequal"| NOTFOUND["audited not-found"]
  GET -->|"census unavailable, or payload-classified<br/>tuple without available reading"| AUTH{"explicit current * grant<br/>after organization-scoped Get?"}
  AUTH -->|"no: authorization unverifiable"| NOTFOUND
  AUTH -->|"yes"| LIMITED["serve stored cardinality<br/>existing bounded limitation; no D47<br/>no semantic_reading on non-clarification"]
  LIMITED --> CAPACITY
```

The response owner is request-local and holds at most one lease. HTTP order
is request ID → access log → timeout → response owner → recovery → route.
Only the creator completes it. Engine borrows a caller owner, or creates a
fallback whose completion boundary is the method return. A raw Begin caller
without an owner receives the lease on success; abnormal exits before handoff
release it. Cancellation alone does not release an active synchronous write.
MCP's later projection does not acquire or extend a server permit.

Current repository authorization precedes census fallback. An available census
keeps its digest comparison. Without available proof, only a current explicit
organization-wide repository grant permits the classified tuple to use the
stored-copy fallback. Restricted grants, including unchanged former grants,
return audited not-found when metadata loss prevents proof. Other result
families retain their existing behavior.

Mandatory coverage pairs never yield. After detached tuple coverage composition,
shared coverage validation runs before completeness, projection, or success.
An overflow is a safe non-retryable internal error, including on an already
accepted reuse candidate; it does not cause a fresh investigation. Configured
Info telemetry records the closed decision and coverage counts without content.

The census uses the shared semantic codec. Valid census values use canonical
encoding so an identical save remains idempotent after PostgreSQL storage.
An unavailable nested census does not erase an available semantic reading. The digest covers sorted raw grants
and requested repository selectors; project/team scope reaches live anchor
authorization. Neither reuse nor by-id rewrites the stored row. Tuple reuse
never calls ResolveSubjects or DiscoverContext. Fresh tuple dispatch follows
the separate admission and read path in §14.

**Construction anchors:** `internal/runtime/hosted/open.go` constructs
`NewWorkItemMembershipReader` when the ClickHouse query client is present and
passes `EngineDependencies.WorkItemMembership`. With no ClickHouse client,
graph-only composition remains available and tuple reuse takes an ordinary miss;
`internal/contextfabric/work_item_reuse.go` owns the tuple guards and release
on miss; `semantic_state.go` and `work_item_census.go` own the shared codec;
`semantic_state_persistence.go` owns save rejection; `pginvestigation/store.go`
loads semantic state for reuse. `internal/api/context_fabric_result_routes.go`
uses `ServeStoredWorkItemTuple`; `response_owner_middleware.go` encloses recovery.
`work_item_response_owner.go` owns registration and completion, and
`devhealthfacts/work_item_membership.go` registers before S1.


## 14 — Fresh project work-item tuple

```mermaid
flowchart TD
  REUSE["Try reuse first"] -->|"miss: release discarded lease"| INTERPRET["Validate and interpret frame + TimeContext"]
  INTERPRET --> POLICY["LookupQuestionFamily: private tuple policy<br/>true only for scoped_cohort_status; unknown denies<br/>question-family.v8 reuse/carry fence"]
  POLICY --> INITIAL{"Initial tuple admission:<br/>children_of_scope + work_item<br/>assess_state/count_or_aggregate only<br/>current intent AND current axis<br/>qualifier absent, or a status qualifier<br/>whose value is in the closed status set<br/>(assignee and unrecognized stay refused).<br/>A bounded_window frame is admitted only with a<br/>server-committed window and exactly one time<br/>field bound from the question verb"}
  INITIAL -->|"refused / invalid"| REFUSE["existing refusal; no ResolveSubjects or S1"]
  INITIAL -->|"prospective"| FINAL["Final family routing + accepted continuation + plan carry<br/>lookup final family policy; tighten gate using policy and effective time"]
  FINAL -->|"refused"| REFUSE
  FINAL -->|"passed"| RESOLVE["ResolveSubjects<br/>project-only anchor answerability"]
  RESOLVE --> AUTH{"Exactly one project + live CandidateVerifier<br/>current principal, raw scope, pinned binding"}
  AUTH -->|"not authorized / unresolved"| TERMINAL["existing terminal; no S1 or facts<br/>preserve accepted prospective reading, no census"]
  AUTH -->|"authorized"| S1["BeginWorkItemMembership<br/>register lease with response owner immediately<br/>bounded S1 census; no DiscoverContext"]
  S1 -->|"unmeasured"| UNKNOWN["nil cohort; no fact read or count claim"]
  S1 -->|"measured zero"| ZERO["non-nil empty cohort; count 0; no fact read"]
  S1 -->|"measured members"| RETAIN["M in canonical ID order<br/>K = min of 200 and positive plan/request caps<br/>record canonical_id_lexical narrowing"]
  RETAIN --> CONTENT["FactStatus + FactWork<br/>each requirement explicitly names M<br/>no anchor facts, expansion or ranking"]
  CONTENT --> PARTIAL["retain M across content failures<br/>successful status/title evidence; ID title fallback"]
  UNKNOWN --> ASSEMBLE
  ZERO --> ASSEMBLE
  PARTIAL --> ASSEMBLE["assemble and fit; retry may only narrow M<br/>no RankCohort at either attempt"]
  ASSEMBLE -->|"retry selected"| SELECT["Info: initial measured overrun + selected narrowing<br/>before second synthesis; retry outcome flags false"]
  SELECT --> ASSEMBLE
  ASSEMBLE -->|"fits with required anchor"| SAVE["final retained-member evidence closure<br/>D47 served from final canonical cohort<br/>save raw-scope census + digest"]
  ASSEMBLE -->|"still over budget / retry declined"| BUDGET["preserve sole project candidate<br/>existing explained budget refusal; no save<br/>(retry declined for deadline: a fitting facts-only answer is served instead)"]
  SAVE --> WRITE["HTTP encode and synchronous write<br/>creator completes lease owner at exit"]
```

Initial frame admission can replace the ordinary unsupported-kind refusal only
for the complete tuple. Later family routing and family-only plan carry can
restrict a passed gate but cannot promote an earlier refusal. Existing accepted
clarification composition retains its own frame and gate precedence. Every
refusing tuple ends before either ordinary or offers-only subject resolution.

S1 owns the measured population. Content gaps do not erase measured membership,
and an unmeasured read does not imply zero. An exact count remains the full
measured population when the answer retains fewer members; the existing count
sentence uses “work item” or “work items.” A floor census says “Counted at least
2000 work items.” using its measured lower bound. Health remains independently required
for `assess_state`, including when its own evidence is unavailable.

The plan-cap reduction (for example, 234 to 200) is recorded separately from
measured population-to-retained narrowing. Budget reduction cannot remove the
sole authorized project candidate: if the answer still exceeds the ceiling
after its one bounded retry, or a retry is declined, it returns the existing
explained budget refusal. When a retry is selected, the configured Info logger
records the initial measured overrun before the second synthesis. This selection
does not assert that the retry ran or fit; the final narrowing record reports
the executed outcome separately. Before membership, an ordinary subjectless or window
clarification can preserve the accepted reading only without a census,
committed anchor, cohort, or answer-bearing evidence.

**Construction anchors:** `RuntimeQuestionInterpreter.resolveFrame` and
`finishFamilyResolution` in `model_runtime.go` establish initial and final
admission; `work_item_tuple_admission.go` owns the narrow conditions.
`role_answerability.go` restricts the anchor slot to projects.
`Engine.Investigate` checks the final gate before resolution and dispatches
immediately after live anchor verification. `work_item_dispatch.go` builds the
retained set, explicit content requests and census; `fact_registry.go` rejects
empty or foreign tuple subjects. `chaos4636_synthesis_assembly.go` carries the
census through assembly and `chaos4636_budget_stage3.go` excludes tuple ranking
on retries. Save, reuse, by-id and response-owner boundaries remain those in §13.


## 15 — Graph edge admission: which edges fit the path budget (graph-walk.v3)

```mermaid
flowchart TD
  WALK["DiscoverContext walks each committed subject<br/>hopWalk collects a hop in questionEdgesFirst order:<br/>own edges the question names, then gate edges, then the rest"] --> TEXT["full-text arm: matched subjects<br/>RankEdgesByOrigin, no classes"]
  WALK --> ATTR["attributeEdgesByFewestHops<br/>breadth-first over every resolved edge;<br/>tie: the earlier origin; own = one hop"]
  WALK --> CUT["edge budget spent with candidates left on a read<br/>that is not a cohort read, or a node's edge read cut<br/>at its limit that a population floor does not show: degrading<br/>graph_hop_walk_truncated, status floored to partial (§3)"]
  TEXT --> ATTR
  ATTR --> CLASS["committedEdgeClasses (committed subjects only)<br/>0 own + NamedByQuestion (fact kind in the question's<br/>fact_requirements; for a type with From kinds,<br/>the origin is the From end, of a kind the table names)<br/>1 gate edge: DriverSubject is the subject<br/>2 other own; 3 further out"]
  CLASS --> RANK["RankEdgesByOrigin<br/>tier 1 committed (resolution order), tier 2 text matches<br/>per tier: runs of equal confidence; origins take turns per run<br/>per origin: class, then id"]
  RANK --> ADMIT["AdmitEdges: paths up to MaxRelationshipPaths<br/>drivers only for drives=true types (BLOCKS)"]
  ADMIT --> LOG["INFO context_fabric: shared edge budget<br/>(two or more origins, or a named edge)<br/>graph_walk_version, question_named_edges, counts only"]
```

One table decides both meanings of an edge type: `relationMeaningTable`
(`graphrank/discover.go`). `drives` says whether the type makes a driver (only
`BLOCKS`; `TestOnlyTheListedRelationshipTypesMakeDrivers` pins the set), and
`factKind` + `namedFrom` say which question names it: `BLOCKS` for a `blockers`
requirement, `OWNED_BY_TEAM` for an `identity` requirement when its From end is
a project or a repository and that end is the origin (ownership; a work item's
`OWNED_BY_TEAM` is a team attribution and is never named). A committed team is
the To end of its ownership edges, so its identity question names none of them:
they do not crowd out the work-item attribution edges its identity facts are
scoped by. Naming an edge moves it within its own
subject's turns only; it makes no driver and does not change the commit gate.
`contextfabric.GraphWalkVersion` fences answer reuse across these rules.

**Construction anchors:** `graphrank.NamedByQuestion`, `MakesDriver`,
`RankEdgesByOrigin`, `InterleaveByOrigin` (`graphrank/discover.go`);
`questionEdgesFirst` and `hopWalk` (`falkorgraph/queries.go`);
`committedEdgeClasses`, `attributeEdgesByFewestHops`, `logSharedEdgeBudget` and
the admission call in `DiscoverContext` (`falkorgraph/reader.go`).

## 16 — Investigation event stream

`POST /api/v1/context-fabric/investigations` with `Accept: text/event-stream`
answers with Server-Sent Events, one `context_fabric_investigation_event.v1`
object per frame. Investigation event-stream contract is the contract only: the schema, the Go type and
validator, the stream grammar check, the frame encoder and decoder, and the
goldens. The engine sink and the route writer behind
`ACR_CONTEXT_FABRIC_EVENT_STREAM_ENABLED` produce it; the
submission binding and the thread link fill the
optional `submission_id` and `thread_id` of `accepted`. Until the route writer
lands, no request is served a stream.

```mermaid
sequenceDiagram
  participant W as Caller (web route)
  participant R as acr-api route
  participant E as Engine (request sink)

  W->>R: POST investigations<br/>Accept: text/event-stream
  alt stream flag off
    R-->>W: 406 stream_unavailable (error.v1 JSON)<br/>before admission work, no JSON fallback
  else failure before the stream starts
    R-->>W: its HTTP status + error.v1 JSON (unchanged)
  else admitted
    R-->>W: 200 text/event-stream + accepted (seq 1)<br/>reserved_result_id, started_at, budget_seconds
    R->>E: Investigate(ctx with sink)
    E-->>R: stage started / completed, fixed order, skips allowed
    R-->>W: stage events, then a heartbeat after 10 s with no other event
    E-->>R: result or error
    R-->>W: exactly one terminal, then close<br/>result.result = the JSON body, byte for byte<br/>error.error = the error.v1 envelope the JSON path writes
  end
  Note over W,R: a stream that ends with no terminal was interrupted:<br/>never read as answered, never read as failed
```

The grammar every stream follows. `ContextFabricInvestigationEventStreamCheck`
(`internal/contracts/v1/context_fabric_investigation_event_stream.go`) is the
one implementation of it; producer and consumer tests both use it.

```mermaid
stateDiagram-v2
  [*] --> Accepted: accepted, seq 1
  Accepted --> Open: stage started
  Accepted --> Done: result
  Accepted --> Done: error, no stage
  Open --> Between: stage completed (the open stage)
  Between --> Open: stage started, a LATER stage
  Open --> Open: heartbeat naming the open stage
  Between --> Between: heartbeat with no stage
  Accepted --> Accepted: heartbeat with no stage
  Between --> Done: result
  Open --> Done: error naming the open stage
  Between --> Done: error naming the last stage started
  Done --> [*]
```

Rules the diagram does not draw: `seq` grows by exactly one (the writer assigns
it, so a gap is a lost frame), `request_id` never changes, `elapsed_ms` never
decreases and steps by at most 11 s (the 10 s heartbeat plus 1 s of scheduling
slack; `accepted` counts as 0; the silence before a terminal is not measurable
from the stream; the bound is on silence, so a heartbeat sooner than 10 s is
valid), and the `error` event repeats `accepted`'s
`reserved_result_id`. The data line is the writer's own encoding of the event:
compact JSON in the writer's key order, no field present as empty, zero or null.
Two Go decoders read it: `ParseContextFabricInvestigationEventData`, the
consumer decode, accepts any JSON spelling of a valid event and refuses what the
schema refuses (the result body included, validated in full against its own
schema version); `DecodeContextFabricInvestigationEventData` additionally
requires the writer's exact bytes, and `DecodeContextFabricInvestigationEventFrames`
requires the writer's exact frames. `Validate`, which the encoder calls, runs the
same result-body and error-`details` checks, so the writer cannot encode an
event a consumer refuses. An empty stream, like one that ends before its
terminal, is interrupted (`ErrContextFabricInvestigationStreamInterrupted`).
Stage order is `interpreting`, `resolving_subjects`, `reading_facts`,
`synthesizing`, `validating`; it is a wire vocabulary, distinct from the
engine's internal failure stages (`internal/contextfabric/stage.go`). Progress
events carry no claims.

**Engine sites.** The engine reports stage boundaries to an
`InvestigationStageSink` carried on the request context
(`internal/contextfabric/investigation_stage_events.go`, the
`WithSynthesisInputCollector` pattern). One site per stage: the interpreter
call and the decisive `ResolveSubjects` call and the canonical fact read in
`Investigate` (`engine.go`), `synthesizeAndAssemble` for `synthesizing`, and
`finalizeServedAs` for `validating` (every serving path finalizes before its
Save, so the Save is inside the stage). Each started/completed
pair brackets its port call, except `synthesizing`, which completes when
`validating` starts, so the stage-3 budget re-synthesis stays inside it; the sink keeps the grammar (a repeat or an earlier
stage is ignored, a stage still open when a later one starts is completed
first), and `Investigate` completes the open stage when it returns a served
answer. A failure leaves the stage open for the error terminal to name. The sink
is a buffered channel of 32 and never blocks the engine or runs caller code on
its goroutine. One slot is held back: when only it is left, the sink stops
sending and counts each later transition it drops, so a reader always receives
a prefix of the run's transitions (a valid stage sequence), and on a served
answer the held-back slot completes the stage the reader last saw start, so the
stream ends with no stage open. The route records the drop counts in
`acr_investigation_events_dropped_total` after the run; a run makes at most 10
transitions. No sink installed: every report is a no-op, and the
served answer is byte-equal to the goldens recorded before the sites existed
(`testdata/investigation_stage_scenarios`).

**Route writer.** `internal/api/context_fabric_event_stream.go`.
`Accept: text/event-stream` exactly, and `ACR_CONTEXT_FABRIC_EVENT_STREAM_ENABLED`
on, select the stream; flag off is `406 stream_unavailable` before any admission
work. Every check before the investigation runs, a repeat of a submission
included, answers as on the JSON path. The route proves it can move the write
deadline before anything is admitted. The result id is the submission's
reservation (`admitInvestigationSubmission`); a stream whose request
names no submission reserves one with the same generator
(`contextfabric.NewInvestigationResultID`, `WithReservedResultID`). The route
installs the sink and writes the 200, the headers and `accepted` (with the
submission id and the thread id the request sent) together. The writer caps
bytes on the wire, framing included: a frame at most max serialized bytes + 64
KiB (not written when over; a result over it ends as `error{budget_refusal}`),
the stream at most 8 MiB, with the last max serialized bytes + 64 KiB reserved
for the terminal -- a non-terminal frame that would cross into the reserve is
not written, the stream ends with `error{budget_refusal}` inside it and the run
is cancelled. A pump goroutine writes the sink's transitions and the
heartbeats. When `Investigate` returns, the pump drains and stops, and the handler
runs `deliverInvestigationOutcome` -- the ONE delivery the JSON path runs too
(abandon or finish the submission, then `writeContextFabricError` or
`serveContextFabricInvestigationResult`) -- into a capture, then writes it as the
one terminal: a 200 body as `result` byte for byte, an error body as `error`. A
panic after the 200 ends the stream with an `internal_error` terminal instead of
reaching the recovery middleware; a panic on the pump goroutine is recovered there,
marks the stream failed and cancels the run. Every frame write moves the write deadline 30 s
ahead. A disconnect or a failed write cancels the run, logged once as `cancel
effective` with `t_eff`; the model runtime logs one line per attempt start.

**Construction anchors:** `ContextFabricInvestigationEvent`, `Validate`,
`contextFabricEventShapes`, `MarshalContextFabricInvestigationEventFrame`
(`internal/contracts/v1/context_fabric_investigation_event.go`);
`DecodeContextFabricInvestigationEventFrames` and the stream check
(`context_fabric_investigation_event_stream.go`); the schema
`contracts/jsonschema/v1/context_fabric_investigation_event.v1.schema.json`;
the 406 code `stream_unavailable` in `error.v1.schema.json`; the OpenAPI
`text/event-stream` body and `ContextFabricInvestigationStreamUnavailable`
response. The goldens `contracts/examples/v1/context_fabric_investigation_event_*`
are encoder output, regenerated with `ACR_WRITE_INVESTIGATION_EVENT_GOLDENS=1`
(`context_fabric_investigation_event_golden_test.go`).

## 17 — Submission identity, its owner, its status and the shared limits

A create-investigation request that names `X-ACR-Submission-ID` is one user
submit. Admission inserts one record keyed (organization, owner, submission id)
before anything runs; the insert-first primary key decides every race, on every
replica, so exactly one request of a key executes. The record is bound to the
request's semantic digest (`SubmissionRequestDigest`: every body field but
`request_id` and `consumer.name`/`consumer.version`; `consumer.surface` is
included, trimmed, because the engine reads it as behaviour). The run executes under the result id the record
reserved (`WithReservedResultID` into the engine's one mint,
`mintResultID`), and the result store's `Save` completes the record and records
its owner on the result row in the same statement. A request without the header
is unchanged: no record, and its result keeps organization-bearer reads.

```mermaid
sequenceDiagram
  participant C as Caller
  participant R as acr-api route (any replica)
  participant S as Submission record (Postgres)
  participant E as Engine
  participant T as Result row (Postgres)

  C->>R: POST investigations + X-ACR-Submission-ID
  R->>S: INSERT running (digest, reserved_result_id, expires_at)<br/>ON CONFLICT DO NOTHING
  alt inserted (admitted)
    R->>E: Investigate(ctx carries reserved id)
    alt answer stored
      E->>T: Save: ONE statement inserts the row with<br/>submission_owner_* and sets the record done
    else answer served, save skipped (payload rejected)
      E->>S: done_unsaved (where the save is skipped)
    else run failed
      R->>S: running → abandoned (at once)
    end
    R->>S: FinishSubmission backstop (running only):<br/>served id stored → done, else done_unsaved
    R-->>C: the answer, or the error
  else the key exists
    R->>S: read, reconciled
    alt digest differs
      R-->>C: 409 submission_mismatch
    else done
      R->>T: read result_id, decided by StoredResultGate (result_by_id)
      R-->>C: the stored result, as GET by id serves it
    else running
      R-->>C: 409 submission_in_progress, Retry-After 3
    else done_unsaved
      R-->>C: 409 submission_unsaved
    else abandoned
      R-->>C: 409 submission_abandoned
    end
  end
  Note over R,S: no outcome of a repeated key runs the request again
```

Gate order. Authentication, scope, the rate limit, the body and the headers are
checked first. A repeat of an admitted key is then answered, before the
investigator, ClickHouse readiness and service-model gates: it executes nothing
and reads only the submission and result stores, like a read by id. A new key
meets those three gates, then admission (the race on admission is answered
as a repeat).

Repeat-key outcomes (the owner's retry of the same key):

| Record state | How it was reached | A same-key retry gets |
| --- | --- | --- |
| any, request digest differs | — | `409 submission_mismatch` |
| `done` | `Save` of the reserved id; reconcile; backstop (a reused answer was served) | the stored result, authorized live by `StoredResultGate` as GET by id is |
| `running` | admitted, the run is in progress | `409 submission_in_progress`, `Retry-After: 3` |
| `done_unsaved` | the engine skipped the save; backstop | `409 submission_unsaved` |
| `abandoned` | the run returned an error (abandoned at once) | `409 submission_abandoned` |
| `abandoned` | running past `expires_at` (a pod that died mid-run), by reconcile or the sweeper | `409 submission_abandoned`, byte-identical to the row above |

A browser-class credential must name the key: its create with a
missing, malformed or repeated `X-ACR-Submission-ID` is `400
submission_required`, before admission and model work, and leaves no record.
The class comes from the credential row, never from the request; every other
class keeps the optional header (a missing one is an implicit admission,
Shared-limits count).

A client cannot tell the two `abandoned` causes apart, by design: the plan's
recovery maps both to "Interrupted — ask again". Another principal's request
on the same submission id is a new key of its own and never reaches the
record.

The record's states. A stored reserved result always wins over the clock: the
reconcile rule (on read and in the 30 s sweeper of every replica) completes a
running record whose reserved result exists bound to the record's owner, and
abandons a running record past
`expires_at` = run budget + 30 s. A save that lands after its record was
abandoned is still bound to the owner and completes the record.

```mermaid
stateDiagram-v2
  [*] --> running: admitted (insert won)
  running --> done: Save of the reserved id (same statement)
  running --> done: reconcile, reserved result stored
  running --> done: backstop, a reused answer was served
  running --> done_unsaved: engine skipped the save / backstop
  running --> abandoned: run failed
  running --> abandoned: reconcile, past expires_at
  abandoned --> done: late Save of the reserved id
  done --> [*]
  done_unsaved --> [*]
  abandoned --> [*]
```

**The owner.** A `SubmissionOwner` is the legacy pair
(authentication method, subject) plus a canonical owner: the approving user of
a user-approved credential (its immutable provenance, migration 0058) or the
web assertion's subject, on a surface -- `browser` (web assertion, browser
class) or `mcp` (OAuth user, native device). Two owners are one when the
legacy pair is the same OR the canonical user and surface are the same
(`SameSubmissionOwner`; SQL `ownerMatchSQL`). So a rotated credential -- and
every browser token refresh -- repeats, reads, completes and counts against its
user's records, while the same user's other surface, another user and an
operator or workload credential (no canonical owner) do not. The canonical
owner lives in new columns (`owner_user_id`/`owner_surface`, and
`submission_owner_user_id`/`submission_owner_surface` on results, migration
0059) beside the unchanged legacy primary key, with a partial unique index on
(organization, canonical owner, submission id); admission resolves an existing
record of the same owner under the organization's advisory lock before it
inserts. A replica on the previous release keeps reading and writing the legacy
pair only.

INV-1: `StoredResultGate.Authorize` refuses a result whose
`SubmissionOwner` is not the reader (`owner_mismatch`, decided before the
grant check) on every surface that reads a stored row: `result_by_id` (and
the submission replay), `prior_result` (parent chain, every
`prior_*_receipts` namespace, window carry, structure claims, through
`authorizedResultStore`), `answer_reuse` (and `FindReusable` offers a bound row
to its owner only) and `evidence_expansion`. The refusal is the unknown-id
answer. `fact_root_recheck` reads no stored row: it re-decides the turn's own
committed roots, which a carried root reached only through `prior_result`.

**Shared limits.** A NEW key is admitted inside one
transaction under a per-organization advisory lock: insert the record, count
the live running records (inside their budget, reserved result not stored)
for the principal and the organization, then, for a run on the deployment's
model, increment `acr.context_fabric_usage_monthly` under the monthly
allowance. Any refusal rolls all three back and answers `429
concurrency_limited{limit}` or `429 allowance_exhausted`. A repeat of an
existing key is decided before any limit and is never refused by one.
Retention and result deletion keep the aggregate; the organization purge
deletes the organization's rows, and the write fence covers the table.
A create WITHOUT the header that runs on the deployment's model
is admitted the same way under a server-minted key (`acr-implicit-<hex>`):
it counts against the three limits, its reservation never reaches the engine
(the answer stays organization-bearer), and its record is released when the
run ends, or at its expiry if the store cannot record the end (over-counted,
never under-counted).

```mermaid
flowchart TD
  A[POST with X-ACR-Submission-ID] --> L[advisory lock: org]
  L --> I{INSERT record<br/>ON CONFLICT DO NOTHING}
  I -- conflict: a repeat --> R[commit, nothing written<br/>answer from the record]
  I -- inserted --> P{principal running >= limit?}
  P -- yes --> X1[rollback: 429 concurrency_limited limit=principal]
  P -- no --> O{org running >= limit?}
  O -- yes --> X2[rollback: 429 concurrency_limited limit=org]
  O -- no --> M{platform-model run?}
  M -- no --> C[commit: admitted]
  M -- yes --> U{month aggregate < allowance?<br/>then +1}
  U -- no --> X3[rollback: 429 allowance_exhausted]
  U -- yes --> C
```

**Status read and thread link.** Admission stores the request's
`X-ACR-Thread-ID` on the record (`thread_id`, migration `0056`; not part of the
digest, so a retry keeps the first thread). `GET
/api/v1/context-fabric/investigations/submissions/{submission_id}` serves the
caller's own record as `context_fabric_submission_status.v1`: `state`,
`reserved_result_id`, `result_id` (exactly when `done`), `thread_id`,
`updated_at`. The record is keyed by the principal, so another principal's id,
an unknown id and a malformed id are one 404; the read applies the reconcile
rule and runs nothing.

```mermaid
sequenceDiagram
  participant C as Client (lost the create response)
  participant R as acr-api route (any replica)
  participant S as Submission record (Postgres)
  loop every 3 s until done, done_unsaved, abandoned or the deadline
    C->>R: GET investigations/submissions/{submission_id}
    R->>S: read the caller's key, reconciled
    alt no record for this principal
      R-->>C: 404 not_found (same as unknown or malformed)
    else record
      R-->>C: 200 state, reserved_result_id, result_id?, thread_id, updated_at
    end
  end
  C->>R: GET investigations/{result_id} (re-authorized)
```

**Construction anchors:** `SubmissionStore`, `SubmissionRequestDigest`,
`WithReservedResultID`, `mintResultID`, `markSubmissionUnsaved`
(`internal/contextfabric/submission.go`); `storedResultOwnerRefusal`
(`stored_result_authorization.go`); `admitInvestigationSubmission`,
`finishInvestigationSubmission`, `abandonInvestigationSubmission`
(`internal/api/context_fabric_submission.go`);
`ContextFabricSubmissionStatusHandler`
(`internal/api/context_fabric_submission_status.go`);
`ContextFabricSubmissionStatus` (`internal/contracts/v1/context_fabric_submission.go`); `serveStoredInvestigationResult`
(`context_fabric_result_routes.go`); the Postgres store
(`internal/contextfabric/pginvestigation/submissions.go`, `Save`'s
`insertResultSQL` in `store.go`); migration
`0055_context_fabric_investigation_submissions.sql`; the sweeper
(`internal/runtime/hosted/submission_sweeper.go`). Goldens
`contracts/examples/v1/error_context_fabric_submission_*.v1.json` are the
route's own bodies, regenerated with `ACR_WRITE_SUBMISSION_GOLDENS=1`.

## 18 — Ask Dev conversations: the thread contract

A thread is one owner's Ask Dev conversation: the submission records the
owner admitted with one `X-ACR-Thread-ID`, keyed `(org_id, owner,
thread_id)` with the owner matched like a submission's (legacy pair or
approving user and surface, the approving-user key-owner change), in turn order (`admitted_at`, then `submission_id`), plus its
retention (`X-ACR-Thread-Retention-Days`: `0` = until 24 h after the last
turn, `30` = until 30 days after it; the latest turn that named one decides;
none named = `0`). The contract (`context_fabric_thread.v1`,
`context_fabric_thread_list.v1`, the `thread_closed` 409, the gate surface
`thread`) is served by the store and routes of the Ask Dev conversation-storage work: the thread row
`acr.context_fabric_threads` (migration `0060`) is written by admission in the
submission's own transaction, and the routes read and close it. Design and
obligations: `docs/design/ask-dev-conversation-contract.md` (§6, §9).

```mermaid
sequenceDiagram
  participant W as web (per user, fresh assertion)
  participant R as acr-api thread route (any replica)
  participant S as Submission records + thread metadata (Postgres)
  participant G as One serving decision (StoredResultGate surface thread + read-by-id rules)

  W->>R: GET threads/{thread_id}?before=cursor
  R->>S: the caller's thread row (closed or expired = not found), reconcile, one page of at most 100 turns
  alt no open thread for this principal (unknown, another principal's, deleted, expired, malformed)
    R-->>W: 404 not_found (one body)
  else open thread
    loop each done turn on the page
      R->>G: would GET investigations/{result_id} serve it to the caller now?
      alt served
        G-->>R: result_id
      else denied or withheld
        G-->>R: result_withheld (no id)
      else decision unavailable
        R-->>W: 503 (never a partial thread)
      end
    end
    R-->>W: 200 thread: retention, expires_at, turn_count, turns (state, question, result_id or result_withheld), earlier_turns_cursor?
  end
  W->>R: GET investigations/{result_id} (decided again)
```

The thread never carries answer content: a turn carries the caller's own
admitted question, its submission state, and a result id only when the read
by id would serve it now. A running turn is found again through the thread
after a reload (plan §2.7.9).

```mermaid
stateDiagram-v2
  [*] --> open: first turn admitted with X-ACR-Thread-ID
  open --> open: turn admitted (last_turn_at and expires_at move)
  open --> closed: DELETE threads/{thread_id}
  open --> closed: now reaches expires_at
  closed --> removed: retention job, after expires_at (closure record kept until then)
  removed --> [*]
  note right of closed
    every read fails closed as unknown,
    and a turn with its thread id or one of its
    submission ids is 409 thread_closed
  end note
```

What the store, the routes and the retention job must keep (design §6): the
closure record outlives the content (T1); a reserved result is saved bound or
not at all (T2); a result shared by answer reuse lives as long as a live turn
names it (T3); one serving decision for the thread and the read by id (T4);
an unsaved answer stays unsaved (T5); closed is closed on every read (T6); a
thread holds at most 1000000 turns (T7). A thread read writes one aggregated
decision line, not one `StoredResultAuthorization` line per turn.

Admission of a thread turn, in one transaction under the organization's
admission lock: the repeat check, the thread row the caller reaches read `FOR
UPDATE` (owner matched like a submission's, the approving-user key-owner change: a rotated
credential of the same user on the same surface reaches the user's row; a
user's browser and MCP never share one), a closed thread refused (`409
thread_closed`, nothing written), the submission INSERT linking the row's
legacy pair, the shared limits, then `AdvanceThread` writes the row. The result
stores' `Get` and answer reuse hide a result that only closed threads' turns
name, so every reader of a deleted or expired conversation's answers fails
closed.

**Construction anchors (store and routes):** `AdvanceThread`, `ThreadStore`
(`internal/contextfabric/thread.go`); `pginvestigation` `threads.go`
(`ListThreads`, `GetThread`, `CloseThread`, `hiddenByClosedThreadSQL`) and
`AdmitSubmission`; `memoryinvestigation/threads.go`;
`ContextFabricThreadListHandler`, `ContextFabricThreadHandler`
(`internal/api/context_fabric_threads.go`); `decideStoredResultServing`
(`internal/api/stored_result_serving.go`); migration
`0060_context_fabric_threads.sql`.

**Construction anchors (contract):** `ContextFabricThread`, `ContextFabricThreadList`,
`ParseContextFabricThreadRetention`, `ContextFabricThreadExpiresAt`,
`ValidContextFabricThreadCursor`, `ErrorCodeThreadClosed`
(`internal/contracts/v1/context_fabric_thread.go`); the consumer decoders
`ParseContextFabricThread`, `ParseContextFabricThreadList`
(`context_fabric_thread_parse.go`);
`StoredResultSurfaceThread` (`internal/contextfabric/stored_result_authorization.go`);
schemas `contracts/jsonschema/v1/context_fabric_thread.v1.schema.json` and
`context_fabric_thread_list.v1.schema.json`; goldens
`contracts/examples/v1/context_fabric_thread*.v1.json` and
`error_context_fabric_thread_closed.v1.json`, encoder output regenerated with
`ACR_WRITE_THREAD_GOLDENS=1`.

## 19 — Ask Dev run lease, event log, attach and cancel

Plan of record §2.7.9 (INV-7, Phase 4). With
`ACR_CONTEXT_FABRIC_RUN_LEASE_ENABLED` on (default off; it needs the event
stream), a create request that asks for the stream and names
`X-ACR-Submission-ID` runs under a lease ACR holds, not under its connection.
Off, every run is connection-owned exactly as §16 says, and the attach and
cancel routes answer 404.

```mermaid
sequenceDiagram
    autonumber
    participant B as Browser
    participant A as acr-api replica A (holder)
    participant P as Postgres
    participant C as acr-api replica C (other)
    B->>A: POST /investigations (Accept: text/event-stream, X-ACR-Submission-ID)
    A->>P: admission tx: submission row + lease_holder=A, lease_expires_at=now+15s, run_request_id
    A->>P: append accepted (seq 1) to run_events
    A-->>B: 200 + accepted
    loop every event (stage, heartbeat)
        A->>P: append event (seq n), prune to the latest 128
        A-->>B: frame seq n (skipped once the viewer is gone)
    end
    Note over B,A: disconnect: the viewer is gone, the run is not (detached context)
    loop holder loop (1 s)
        A->>P: renew lease every 5 s / read cancel_requested_at
    end
    B->>C: GET /submissions/{id}/events, Last-Event-ID: n
    C->>P: read run_events after n (410 cursor_expired if the log cannot serve n)
    C-->>B: frames n+1.. (the run's own bytes), ': keepalive' while quiet
    B->>C: POST /submissions/{id}/cancel
    C->>P: cancel_requested_at = t_req (first request only), 202
    A->>P: poll sees t_req
    A->>A: cancel run ctx (t_eff, cancel effective line, cause cancel_requested)
    A->>P: record abandoned, terminal marker error{canceled}
    C-->>B: terminal error{canceled}
    Note over A,C: pod loss, no renewal, after 15 s any replica takes over
    C->>P: one tx, running and lease ended, so abandoned, lease_holder=C, terminal error{run_lost} once
```

- **Owner.** The lease is four columns of the submission record (migration
  `0064`): `lease_holder`, `lease_expires_at`, `run_request_id`,
  `cancel_requested_at`. Admission writes the first three in its own
  transaction. The holder (`holdRunLease`, `internal/api/context_fabric_run_lease.go`)
  renews every `RunLeaseRenewInterval` (5 s) for `RunLeaseTTL` (15 s) and reads
  the record every `RunCancelPollInterval` (1 s). A renewal and a takeover are
  both conditional updates of the row, so exactly one applies.
- **Event log.** `acr.context_fabric_investigation_run_events`, keyed
  `(org_id, reserved_result_id, seq)`, foreign key to the submission row `ON
  DELETE CASCADE`: whatever removes the record (retention, purge) removes the
  log. A non-terminal row is the event's data payload byte for byte, written
  BEFORE the frame goes to the connection, so a client that saw seq n finds
  n+1 in the log. The terminal row is a marker: the final result id,
  `unsaved`, or the error.v1 envelope; never result content (plan N2). The
  writer keeps the latest `ContextFabricInvestigationRunEventLogMaxEvents`
  (128) non-terminal rows; the terminal is never pruned. Each row carries
  the last stage started, so a terminal written by another replica names it.
- **Attach.** `GET .../submissions/{id}/events` replays from the log with the
  run's seq and request id (prefix + attach = one stream of the §16 grammar)
  and tails it every 500 ms. A cursor the log cannot serve (malformed, ahead,
  older than the window, at the terminal; no log at all) is `410
  cursor_expired` before any stream. The `result` terminal is the stored
  result read by id now, through the gate on surface `submission_attach`.
- **Cancel.** `POST .../submissions/{id}/cancel`: 202 records t_req (first
  request only); the holder sees it at once on its own replica (registry) or
  at its next poll, cancels the run's context (cause `cancel_requested`) and
  logs `t_eff` with `t_req`. The run ends `error{canceled}` unless its answer
  had already finished. 204 for a final record; 409 `submission_in_progress`
  (`not_leased`) for a running record admitted without a lease.
- **Pod loss.** Every replica's takeover loop (5 s, `internal/runtime/hosted/run_takeover.go`)
  and an attach whose record's lease ended take over the run: abandoned,
  `lease_holder` = the taker, terminal `error{run_lost}`, once. The old
  holder, if it wakes, finds the run not its own and cancels it (cause
  `lease_lost`); its own terminal does not replace `run_lost`.
- **Ownership.** Both routes resolve the record by the caller's own key
  (INV-1): another principal's, unknown, malformed and closed-thread ids are
  one 404.

Code: `internal/contextfabric/run_lease.go` (types, `RunStore`),
`internal/contextfabric/pginvestigation/runs.go`,
`internal/contextfabric/memoryinvestigation/runs.go`,
`internal/api/context_fabric_run_lease.go` (holder, registry, log writer),
`internal/api/context_fabric_run_routes.go` (attach, cancel),
`internal/api/context_fabric_event_stream.go` (lease mode of the writer),
`internal/contracts/v1/context_fabric_run_lease.go` (codes, cap, cursor
grammar). Proofs: `internal/api/context_fabric_run_lease_test.go` (memory) and
`context_fabric_run_lease_pg_test.go` (Postgres, one pool per replica).

## 20 — Ask Dev answer feedback

The owner of an Ask Dev result says whether it was correct and useful (`yes`,
`no` or `unset` each; no free text). `GET` and `POST
/api/v1/context-fabric/investigations/feedback/{result_id}`
(`context_fabric_result_feedback.v1`, request
`context_fabric_result_feedback_request.v1`). The route takes the read by
id's serving decision first (gate surface `feedback`), so a caller gets
nothing the read by id would not give it; the store holds the owner and
closed-thread rules again in the statement that reads or writes the row.
Design: `docs/design/ask-dev-conversation-contract.md` §11.

```mermaid
sequenceDiagram
  participant W as browser (owner)
  participant R as acr-api feedback route
  participant G as One serving decision (StoredResultGate surface feedback + read-by-id rules)
  participant S as Result row + feedback row (Postgres)

  W->>R: POST investigations/feedback/{result_id} {correct, useful}
  R->>R: body checked first (400 for any id)
  R->>G: would GET investigations/{result_id} serve it to the caller now?
  alt not served (unknown, another principal's, denied, withheld, closed thread)
    R-->>W: the read by id's own 404 (or 503 when undecidable)
  else served, but no submission owner (MCP or Workbench result)
    R-->>W: 404 not_found
  else served and owned
    R->>S: INSERT ... SELECT FROM the result row WHERE org, owner match, not hidden by a closed thread ON CONFLICT DO UPDATE
    S-->>R: stored flags and updated_at (no row: 404)
    R-->>W: 200 feedback
  end
```

The feedback row is in the result's backing set: its foreign key removes it
with its result (`ON DELETE CASCADE`, so the retention job, I-30, removes it
with the result), the organization purge lists it, and the write fence
refuses a purged organization's write.

**Construction anchors:** `ResultFeedbackStore`, `ResultFeedback`
(`internal/contextfabric/result_feedback.go`); `pginvestigation/feedback.go`
(`GetResultFeedback`, `SetResultFeedback`, `feedbackResultSQL`);
`memoryinvestigation/feedback.go`; `ContextFabricResultFeedbackHandler`
(`internal/api/context_fabric_result_feedback.go`); `StoredResultSurfaceFeedback`;
`ContextFabricResultFeedback`, `ContextFabricResultFeedbackRequest`,
`ParseContextFabricResultFeedbackRequest`
(`internal/contracts/v1/context_fabric_result_feedback.go`); migration
`0065_context_fabric_result_feedback.sql`; parity table
`paritytest.RunResultFeedbackSuite`.

## 21 — Per-call access re-check

Every protected call by a user-class credential (browser, OAuth user, native
device) re-reads the user's access in Dev Health, live and uncached (North Star
check 18), before its handler. The read decides membership, impersonation, the
browser session, the two flags and the effective repository scope; the
investigation create also checks the budget the read left. Refusals answer
before admission, so they leave no submission row and start no model attempt.

```mermaid
sequenceDiagram
  participant C as Browser / MCP client (user-class bearer)
  participant A as acr-api protectedRuntimeHandler / protectedAskDevChatHandler
  participant O as Dev Health go-api (principal access read)
  participant H as Route handler

  C->>A: request (bearer)
  A->>A: authenticate row, scope, rate limit, client version
  alt operator / workload / legacy / web assertion
    A->>H: unchanged (no read)
  else browser, oauth_user, native_device
    A->>O: GET .../orgs/{org}/principals/{approving user}/access [?sid browser only]
    alt read failed (transport, timeout, 4xx/5xx, bad body)
      A-->>C: 503 upstream_unavailable
    else 404 / invalid sid / not member / impersonating / session not live
      A-->>C: 403 access_denied (one code)
    else a required flag off, on any route but capabilities: browser = ask_dev on an Ask Dev chat route, ask_dev and agent_context_runtime elsewhere; oauth_user / native_device = agent_context_runtime
      A-->>C: 403 feature_not_enabled (capabilities: 200, entitlement false)
    else grant ∩ live inventory is empty
      A-->>C: 409 no_repository (never an [] scope)
    else granted
      A->>H: a star grant kept whole, any other grant narrowed to grant ∩ inventory, read kept for the request
      opt POST investigations
        H->>H: budget left < 10 s? → 503 budget_exhausted (before admission)
      end
    end
  end
```

Legend: the read is made once per request and reused inside it
(`liveAccessFromContext`); `requireEntitlement`, the capabilities route and the
context-packet route read `agent_context_runtime` from it, not from the
30-second entitlement cache; `requireEntitlement` reads `ask_dev` from it for
the browser class on an Ask Dev chat route (`protectedAskDevChatHandler`,
CHAOS-14924). Anchors: `requireLiveAccess`,
`effectiveRepositoryScope`, `liveAccessBudgetExhausted`
(`internal/api/principal_access.go`); the wrapper order in
`protectedRuntimeHandler` (`internal/api/runtime.go`); the budget check in
`ContextFabricInvestigationHandler` (`internal/api/context_fabric_routes.go`);
`auth.NarrowRepositoryScopes` (`internal/auth/middleware.go`); the client
`(*entitlements.Client).PrincipalAccess` and its strict decoder
(`internal/entitlements/principal_access.go`); the hosted wiring
`principalAccessReader` (`internal/runtime/hosted/open.go`); the codes
`ErrorCodeAccessDenied`, `ErrorCodeNoRepository`, `ErrorCodeBudgetExhausted`
(`internal/contracts/v1/principal_access.go`). The Dev Health side of the read
is ops `internal/apiservice/acr/access.go`.

## 22 — Ask Dev retention

The retention job removes the Ask Dev backing set (plan §2.6, D-22), behind
`ACR_ASK_DEV_RETENTION_ENABLED` (default off): a bounded loop in every
`acr-api` replica on acr-api's own pool as the runtime role (the retention runtime-role change;
`internal/dbacl.RuntimeGrants` holds `RetentionPrivileges`), one
transaction per unit under the organization's admission lock, results first. A unit is an expired thread
(whole), a deleted thread (content now, the content-free closure record at
expiry), or a submission with no thread (24 h after its admission). Kept: the
usage aggregate, model receipts, results no record names (MCP, Workbench), a
result a live record names (T3), and any unit with a record that can still
save (T2). Design: `docs/design/ask-dev-conversation-contract.md` §12.

```mermaid
flowchart TD
  S{"ACR_ASK_DEV_RETENTION_ENABLED?"} -->|off| O["no probe, nothing removed; one 'disabled' line"]
  S -->|on| P["runtime role pool; grant probe (every statement kind, on no row)"]
  P --> T["acr-api tick (5 min; first pass at startup)"]
  T --> D{"due units, oldest first, at most 500"}
  D -->|"thread: expires_at <= now"| X["expired thread"]
  D -->|"thread: closed_at set, a record not erased"| C["deleted thread"]
  D -->|"record: no thread, admitted_at + 24 h <= now"| L["record with no thread"]
  X --> F{"a record running, or abandoned < 1 h past its deadline? (T2)"}
  C --> F
  L --> F
  F -->|yes| K["left for a later pass (fenced)"]
  F -->|no| R["one transaction, org admission lock:<br/>results not named by a live record (T3)<br/>+ selections and claims on them<br/>(feedback by cascade)"]
  R --> X2["expired: records (event log by cascade), thread row"]
  R --> C2["deleted: event logs; records erased<br/>(no question, no result id, reserved id = erased_ + sha256)"]
  R --> L2["no thread: the record"]
  X2 --> E["commit; one counts-only log line per pass"]
  C2 --> E
  L2 --> E
```

## Sources

- Live code via `codegraph_explore` / `rg` on `dev-health-acr`: `engine.go`
  (`Investigate`), `chaos4234_offers_only.go`, `chaos4038_kind_coverage.go`,
  `chaos4132_confirmed_kind_rescue.go`, `graphrank/resolve.go`,
  `graphrank/resolution.go`, `falkorgraph/vector.go`, `falkorgraph/reader.go`,
  `fact_planner.go`, `fact_registry.go`, `fact_scope.go`,
  `internal/contracts/v1/context_fabric_types.go`,
  `internal/contextfabric/devhealthfacts/*.go`,
  `internal/contextfabric/render_shapes.go`,
  `internal/contextfabric/chaos4636_answer_plan.go`,
  `internal/contextfabric/chaos4636_grouped_cohort.go`,
  `internal/contextfabric/chaos4636_budget_stage3.go`,
  `internal/contextfabric/chaos4636_synthesis_assembly.go`,
  `internal/contextfabric/chaos4636_plan_carry.go`,
  `internal/contracts/v1/context_fabric_response_budget.go`,
  `internal/contracts/v1/validate_context_fabric_render_shapes.go`,
  `internal/contextfabric/completeness.go`,
  `internal/contracts/v1/context_fabric_completeness.go`,
  `internal/contextfabric/unresolved.go`, `internal/contextfabric/structure.go`,
  `internal/contextfabric/window.go`,
  `internal/contextfabric/devhealthsource/teams_projects.go`,
  `internal/contextfabric/devhealthsource/teams_projects_edges.go`,
  `internal/contextfabric/devhealthsource/clickhouse.go`,
  `internal/runtime/hosted/chaos3742_two_turn_confirmation_test.go`,
  `internal/runtime/hosted/chaos4234_regime_a_harness_test.go`,
  `internal/runtime/hosted/chaos4360_nturn_confirmation_test.go`,
  `internal/runtime/hosted/chaos4360_nturn_confirmation_redfirst_test.go`,
  `cmd/acr-trial-merge-two-turn/main.go`, `scripts/trial/run-n-turn.sh`.
- Live kiac trial graph: `kubectl -n acr-trial-data exec pod/trial-falkordb-...
  -- redis-cli GRAPH.QUERY acr-cf-fa7030e2106de7411bfbf8ebce74c620-e2 "..."`,
  2026-08-26, counts only, org `70d529e0-3c06-4597-8480-794fd02328b6`.
- Design docs: `docs/design/context-fabric-team-project-subjects.md`,
  `docs/design/context-fabric-regime-a-offers.md`,
  `docs/design/context-fabric-fact-planning.md`,
  `docs/design/context-fabric-fact-scope.md`,
  `docs/design/context-fabric-vector-retrieval.md`,
  `internal/contextfabric/AGENTS.md`, `acr/AGENTS.md`.
- Session state (cited as session notes, not committed fact):
  `.remember/context-fabric-reset-handoff.md`,
  `.remember/context-fabric/cf-rulings.md`, `.remember/now.md`,
  `.remember/today-2026-08-26.md`, `.remember/retro-4061-diagrams-draft.md`
  (diagram-style precedent reused here).

**Updated 2026-10-10: a caller hint that names an inactive team is answered as that team.** In `resolveSubjects` (`graphrank/resolve.go`), a caller-sourced team hint whose exact read finds nothing asks `ResolveDeps.ExactHintInactive` (falkorgraph: the `InactiveTeams` authority, which applies the caller's read predicate and names the one same-name active team as a pointer). A hint reported inactive is terminal for that hint: it is recorded in `SubjectResolution.inactive_hints` (`answer: team_inactive`, optional `active_canonical_id`), no hybrid search runs for it, and the same-named active team is never committed. The engine serves a no_match with a service-authored limitation and the terminal reason `team_inactive`; the projection mirrors `inactive_hints` verbatim. Receipt-sourced hints keep the search they had. Results that carry inactive hints are never stored as answer-reuse sources.

**Updated 2026-10-31: the outcome of each Ask Dev page-context hint is counted.** In `resolveSubjects` (`graphrank/resolve.go`), a hint whose source is `ask_dev_page_context` (`hintsource.AskDevPageContext`, caller authored, not in the engine-minted registry) takes one outcome: `exact_hit` when `ExactHint` finds its node, else `label_fallback` when it has a label and the call's term search completes without error (the labels are searched after the interpreted terms, and the pass stops at its first failing term), else `unresolved`. `pageHintLookupTally` (`graphrank/page_hint_lookup.go`) is built at the hint loop and emitted by one deferred call, so the short circuit, the inactive-team answer, the identity-question exit and every error return all write the one INFO line `context fabric resolution trace: page hint lookup` (eventspec `PageHintLookup`; one per request, because a request runs either the gated offers-only resolution or the decisive one with its page hints, never both): counts per outcome and per subject kind, never an id, label or question. Resolution behaviour is unchanged. The ids web builds are pinned by the generated `contracts/examples/v1/context_fabric_canonical_id_vectors.v1.json`.
