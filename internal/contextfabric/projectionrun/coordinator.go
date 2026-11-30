package projectionrun

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"math/rand"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/trace"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/eventspec"
)

// SourcePair binds a configured ProjectionSource to the Source name it
// projects under (matching what devhealthsource writes onto its batches).
type SourcePair struct {
	Name   string
	Source contextfabric.ProjectionSource
}

// Outcome is one (org, source) tick's result, for telemetry and readiness.
type Outcome struct {
	OrgID    string
	Source   string
	Run      contextfabric.ProjectionRun
	Err      error
	Duration time.Duration
	At       time.Time
}

// Observer receives every tick outcome. Implementations must stay
// content-safe: Outcome carries counts, IDs, and errors, never projected
// entity/relationship/episode content.
type Observer interface {
	ObserveProjectionOutcome(Outcome)
	// ObserveProjectionDrain (CHAOS-3826) fires once per (org, source) per
	// Tick, after that pair's in-tick drain loop stops -- see runPair's
	// doc comment. Content-safe by the same rule ObserveProjectionOutcome
	// documents.
	ObserveProjectionDrain(DrainOutcome)
}

// DrainYieldReason is a closed vocabulary naming why one (org, source)
// pair's in-tick drain loop (CHAOS-3826) stopped pulling further batches.
type DrainYieldReason string

const (
	// DrainYieldExhausted: the source reported no further batch available,
	// or reached a terminal build-completion mode -- ordinary steady state.
	DrainYieldExhausted DrainYieldReason = "exhausted"
	// DrainYieldBudgetExceeded: this source's own per-tick drain budget
	// (Config.DrainBatchBudget, applied to each source separately, not shared)
	// was spent and a non-applying peek at budget 0 found a further batch
	// available. When the peek itself fails, or extra draining is disabled, the
	// reason is reported without that proof: work MAY remain.
	// The next Tick resumes from the checkpoint this tick's last batch
	// advanced to -- no work is lost, only deferred.
	DrainYieldBudgetExceeded DrainYieldReason = "budget_exceeded"
	// DrainYieldError: a batch attempt failed mid-drain; the existing
	// due()/recordBackoff per-pair schedule governs the retry, exactly as
	// it did before CHAOS-3826.
	DrainYieldError DrainYieldReason = "error"
	// DrainYieldContextDone: ctx was cancelled mid-drain.
	DrainYieldContextDone DrainYieldReason = "context_done"
)

// DrainOutcome is CHAOS-3826's telemetry for one (org, source) pair's
// in-tick drain: how many RunOnce attempts this Tick actually made for the
// pair (Batches -- a cost signal: every attempt is a real checkpoint-load
// round-trip even when nothing was available to apply, see
// ProjectionWorker.RunOnce's own !available branch) and why the loop
// stopped (drain-yield-reason).
type DrainOutcome struct {
	OrgID  string
	Source string
	// Batches counts every RunOnce attempt this tick, including the final
	// attempt that discovers the source is exhausted (available=false) --
	// see chaos3826_drain_test.go's TestChaos3826_DrainTelemetryReportsBatchesAndYieldReason
	// for why that attempt is deliberately counted (it is a real round-trip,
	// not free). Codex round-1 F1: this means an ordinary tick with exactly
	// ONE new batch reports Batches=2 (apply + confirm-exhausted), which is
	// correct for cost accounting but is NOT by itself the right signal for
	// "did an actual multi-batch drain happen" -- use Applied for that.
	Batches int
	// Applied counts only the attempts within Batches that actually applied
	// a batch (run.Applied == true). Applied > 1 is the true "the fix drained
	// a real backlog" signal; Applied <= 1 is routine steady state even when
	// Batches == 2 from the mandatory confirm-exhausted attempt.
	Applied     int
	YieldReason DrainYieldReason
	// ExtraDrainDisabled is true when the configured drain budget is zero
	// (Config.DrainBatchBudget < 0): one attempt per tick is the design, so
	// budget_exceeded with Applied <= 1 is not starvation.
	ExtraDrainDisabled bool
	Duration           time.Duration
	At                 time.Time
}

type noopObserver struct{}

func (noopObserver) ObserveProjectionOutcome(Outcome)    {}
func (noopObserver) ObserveProjectionDrain(DrainOutcome) {}

// SlogObserver logs every tick outcome through log/slog (codex round-3 F2).
//
// The projector previously defaulted to noopObserver and no production
// construction supplied anything else, so a projection tick that failed --
// including one failing because vector state could not be reconciled (R2-3,
// round-3 F1) -- produced no operational signal at all. A failing tick that
// holds its checkpoint is the correct behavior, but it is only SAFE behavior
// if someone can see it happening; otherwise a stalled organization is
// indistinguishable from an idle one.
//
// Content-safe by the same rule Observer documents: counts, IDs, durations,
// and error text only.
type SlogObserver struct {
	Logger *slog.Logger
	// PairFailure, when set, is called once per failed tick outcome with its
	// failure class.
	PairFailure func(failureClass string)
}

func (o SlogObserver) ObserveProjectionOutcome(outcome Outcome) {
	logger := o.Logger
	if logger == nil {
		logger = slog.Default()
	}
	attrs := []any{
		"org_id", contextfabric.SanitizeLogAttr(outcome.OrgID), "source", contextfabric.SanitizeLogAttr(outcome.Source),
		"duration_ms", outcome.Duration.Milliseconds(),
	}
	if outcome.Err != nil {
		// Codex round-4 F3: a CLASSIFICATION, never the error's own text.
		//
		// Outcome.Err is whatever a source, checkpoint store, or backend
		// returned. The graph adapter sanitizes its own errors
		// (safeDependencyError), but a ClickHouse driver error or a Postgres
		// checkpoint error arrives here unbounded, and logging it verbatim
		// would put raw dependency text into production telemetry -- breaking
		// the guarantee this observer's own doc comment and
		// docs/operations.md both make.
		//
		// Same discipline as the embedder's model-identity error: name the
		// classified thing, never the received text.
		failureClass := classifyOutcomeError(outcome.Err)
		attrs = append(attrs, "failure_class", contextfabric.SanitizeLogAttr(failureClass))
		if cause, ok := contextfabric.DependencyCause(outcome.Err); ok {
			attrs = append(attrs, "dependency_cause", contextfabric.SanitizeLogAttr(cause))
		}
		logger.Error("context_fabric: projection tick failed; checkpoint held for replay", attrs...)
		if o.PairFailure != nil {
			o.PairFailure(failureClass)
		}
		return
	}
	logger.Debug("context_fabric: projection tick completed", attrs...)
}

// ObserveGraphCountCheck logs the Info line of one completed graph count check.
// The below-source and failed-read Warn lines stay with the check itself.
func (o SlogObserver) ObserveGraphCountCheck(check GraphCountCheck) {
	logger := o.Logger
	if logger == nil {
		logger = slog.Default()
	}
	fields := eventspec.NewGraphCountCheckFinishedFields(orgIDHash(check.OrgID), check.Instance, check.Pass, check.Outcome, check.SourcesChecked, check.SourcesUnknown, check.KindsCompared, check.Gaps, check.DaysCompared, check.DayGaps, check.RelationsCompared, check.EdgeGaps, check.RelationsDeferred, check.Errors, int(check.Duration.Milliseconds()))
	logger.Info(eventspec.GraphCountCheckFinished.Msg, fields.SlogArgs()...)
}

// ObserveGraphBelowSource is a no-op: the check logs the gap itself.
func (o SlogObserver) ObserveGraphBelowSource(GraphBelowSource) {}

// ObserveProjectionDrain logs CHAOS-3826's per-pair drain summary. Routine
// pairs (the overwhelming common case: nothing new, or exactly one new
// batch, to project) log at Debug, matching ObserveProjectionOutcome's own
// level; an actual multi-batch drain -- the fix doing its job -- logs at
// Info so it is visible without raising the default log level.
//
// Codex round-1 F1: the level decision keys on outcome.Applied, NOT
// outcome.Batches. Batches includes the mandatory confirm-exhausted
// attempt every drain makes once it runs dry, so an ordinary tick with
// exactly one genuinely new batch reports Batches=2 -- gating on Batches
// would log that routine case at Info as "drained multiple batches" even
// though only one batch actually applied.
func (o SlogObserver) ObserveProjectionDrain(outcome DrainOutcome) {
	logger := o.Logger
	if logger == nil {
		logger = slog.Default()
	}
	attrs := []any{
		"org_id", contextfabric.SanitizeLogAttr(outcome.OrgID), "source", contextfabric.SanitizeLogAttr(outcome.Source),
		"batches", outcome.Batches, "applied", outcome.Applied, "drain_yield_reason", contextfabric.SanitizeLogAttr(string(outcome.YieldReason)),
		"duration_ms", outcome.Duration.Milliseconds(),
	}
	if outcome.Applied > 1 {
		logger.Info("context_fabric: projection tick drained multiple batches", attrs...)
		return
	}
	// budget_exceeded means work MAY remain: a peeker proved a further batch
	// at budget 0, or nothing proved otherwise (the peek failed, or the source
	// has no peeker -- the default for sources other than ClickHouse -- so the
	// answer is unknown, not a confirmed backlog). With
	// Applied > 1 that is healthy progress (the multi-batch line above); with
	// Applied <= 1 it is the budget-spent shape (a source pulling one page
	// per tick with work proven or not disproven), which must be visible at
	// Info. Closed vocabulary only: the reason attr above.
	if outcome.YieldReason == DrainYieldBudgetExceeded && outcome.Applied <= 1 && !outcome.ExtraDrainDisabled {
		logger.Info("context_fabric: projection tick starved with backlog remaining", attrs...)
		return
	}
	logger.Debug("context_fabric: projection tick drain summary", attrs...)
}

// OrgPurgeMarker is the durable per-organization purge fence. IsPurged
// reports whether `acr-projector purge` removed the organization and it has
// not returned to discovery. BeginDiscovery is called before organizations are
// listed and pins the store's view of the markers at that instant: the
// returned clear removes only markers already committed then, so a discovery
// answer that began before a purge committed can never erase that purge's
// marker. clear returns the ids whose marker was removed. release must be
// called once, whether or not clear ran.
type OrgPurgeMarker interface {
	IsPurged(ctx context.Context, orgID string) (bool, error)
	BeginDiscovery(ctx context.Context) (clear func(context.Context, []string) ([]string, error), release func(), err error)
}

// RebuildMarker enforces the CHAOS-3753 codex finding C2 invariant: no code
// path may run incremental projection against a purged-but-not-reset
// graph. PurgeOrganization and resetting every source's checkpoint are two
// separate durable operations with no shared transaction between them (the
// backend and the checkpoint store are different systems), so a crash
// between them must be detectable and resumable rather than silently
// leaving a stale, non-empty checkpoint pointing at data the backend no
// longer has. RebuildMarkerStore (pgprojection) is the production
// implementation; see migrations/postgres/0007_context_fabric_projection_rebuild_markers.sql.
type RebuildMarker interface {
	// BeginRebuild marks orgID as having a rebuild in progress. Idempotent.
	BeginRebuild(ctx context.Context, orgID string) error
	// IsRebuildInProgress reports whether orgID currently has a marker.
	IsRebuildInProgress(ctx context.Context, orgID string) (bool, error)
	// CompleteRebuild clears orgID's marker. Idempotent.
	CompleteRebuild(ctx context.Context, orgID string) error
}

const (
	defaultPollInterval = 15 * time.Second
	defaultConcurrency  = 4
	defaultMaxBackoff   = 5 * time.Minute
	// defaultMaxRefusedBuilds bounds consecutive refused-then-aborted builds
	// per organization before divergence recovery stops opening new ones.
	defaultMaxRefusedBuilds = 3
	baseBackoff             = 5 * time.Second
	// defaultDrainBatchBudget (CHAOS-3826) is how many EXTRA batches (beyond
	// the one every configured source always attempts each tick) EACH
	// source of one organization's Tick may pull before yielding
	// (CHAOS-7171: per source, not shared across sources). 500 extra batches at the 200-row page cap is 100,000 rows
	// per tick -- comfortably drains the ~36k-subject trial organization
	// that motivated this ticket (~180 batches) in a single tick, while
	// still bounding a much larger organization's tick so it cannot starve
	// other organizations queued behind it in the same Tick call (see
	// runPair's doc comment).
	defaultDrainBatchBudget = 500
)

// OrgSource discovers the organizations a deployment should project,
// beyond the static ACR_CONTEXT_FABRIC_PROJECTOR_ORG_IDS allowlist
// (CHAOS-6182). devhealthsource.ClickHouseOrgSource is the production
// implementation: the organizations of the canonical Dev Health catalog
// that own repositories and have moved recently.
//
// It is a DISCOVERY port, never an authorization one. Nothing here decides
// whether a caller may act on an organization -- it only answers "which
// organizations is this deployment meant to project", which is the same
// question the static allowlist answers, from a live source instead of a
// deploy-time list. The read must be cheap, read-only and bounded: it runs
// at the START of every Tick.
type OrgSource interface {
	// ListOrgs returns the currently-eligible organization ids, together
	// with every organization the enumeration saw and did not admit. An
	// error is a transient enumeration failure, never "there are no
	// organizations": Coordinator keeps its last-known set on error and
	// never shrinks to empty on the strength of one failed read.
	//
	// An organization the adapter excluded belongs in Skipped, never
	// silently omitted -- "why is this tenant not being projected" must be
	// answerable from the run's own log line.
	ListOrgs(ctx context.Context) (contextfabric.OrgDiscoveryResult, error)
}

// maxLoggedOrgSkipsPerTick caps how many individual skipped organizations
// one refresh names. A shared environment can hold scores of throwaway
// tenants, and naming every one of them every 15 seconds forever would
// drown the operator's log in a steady state that never changes. The
// per-reason COUNTS are always published in full, on every refresh, so the
// cap costs detail about WHICH organizations were skipped, never the fact
// that they were -- and the line says when it truncated.
const maxLoggedOrgSkipsPerTick = 20

type Config struct {
	OrgIDs []string
	// OrgSource (CHAOS-6182) is optional. When set, Coordinator refreshes
	// the effective organization set at the start of every Tick: the union
	// of OrgIDs (the static allowlist) and whatever ListOrgs returns. When
	// nil the effective set is exactly OrgIDs forever -- byte-identical to
	// pre-CHAOS-6182 behavior, which is why discovery is opt-in at the
	// config layer (ACR_CONTEXT_FABRIC_PROJECTOR_ORG_DISCOVERY) rather than
	// on by default.
	OrgSource OrgSource
	// OrgDiscoveryDeny (CHAOS-6182) names organizations discovery must
	// never admit -- an operator's explicit exclusion, applied to the
	// DISCOVERED set only. OrgIDs is an always-include allowlist and is
	// never filtered by it: an operator who both named an organization and
	// denied it has contradicted themselves, and the explicit inclusion is
	// the more specific instruction. Ignored entirely when OrgSource is
	// nil, because there is nothing to filter.
	OrgDiscoveryDeny []string
	Sources          []SourcePair
	Backend          contextfabric.ProjectionBackend
	Checkpoints      contextfabric.ProjectionCheckpointStore
	RebuildMarkers   RebuildMarker // required -- see RebuildMarker's doc comment
	// PurgeMarkers is the durable purge fence. Optional: nil disables it.
	// When set, every per-organization pass checks it right after taking
	// the organization lock and skips a purged organization, and a
	// successful discovery clears the marker of every organization in the
	// effective set.
	PurgeMarkers OrgPurgeMarker
	Locker       OrgLocker // nil -> NoopOrgLocker (in-process mutex only)
	Observer     Observer  // nil -> discarded
	// ReuseInvalidator is optional (CHAOS-3782). When set, Coordinator
	// calls InvalidateOrganizationReuse for orgID immediately after a
	// rebuild (explicit or crash-resumed) completes -- see
	// performRebuild's call site for why watermark equality alone cannot
	// be trusted to catch a rebuild (TRD §19.7.3's drift item D15
	// hazard). Nil disables this hook entirely; answer reuse then relies
	// solely on watermark comparison, which is a known, accepted gap
	// until this is wired in production composition.
	ReuseInvalidator contextfabric.ReuseInvalidator
	// Lifecycle (CHAOS-3898 S2a-2, design brief §3.1/§3.5/item 8) is
	// optional. When set, Coordinator drives every organization rebuild
	// and every CHAOS-3882 divergence recovery through the
	// build-aside-and-swap lifecycle machine (BeginBuild -> per-epoch
	// ticks -> Flip) instead of the legacy in-place PurgeOrganization
	// path (performRebuild), and every steady-state tick reads/advances
	// the checkpoint set of the organization's CURRENT ACTIVE epoch
	// rather than always epoch 0 (design brief §3.4 -- required for
	// correctness the moment any organization has ever flipped: an
	// unmigrated organization's ActiveEpoch is always 0, so this changes
	// nothing until BeginBuild is first called for it). nil preserves the
	// exact pre-CHAOS-3898 behavior byte-for-byte -- see performRebuild's
	// own doc comment. pglifecycle.Store is the production implementation.
	Lifecycle contextfabric.GraphLifecycleStore
	// EpochCheckpoints resolves an epoch-scoped contextfabric.ProjectionCheckpointStore
	// VIEW (design brief §3.4) -- REQUIRED when Lifecycle is set (NewCoordinator
	// refuses the pairing otherwise), ignored when Lifecycle is nil.
	// pgprojection.CheckpointStore.ForEpoch is the production implementation.
	EpochCheckpoints func(epoch int64) contextfabric.ProjectionCheckpointStore
	// RetireScheduler (design brief §3.5) is optional: when set,
	// Coordinator sweeps due epoch retirements once per Tick, under the
	// SAME per-organization single-flight discipline (in-process mutex +
	// OrgLocker) every other per-org operation in this file already has.
	// pglifecycle.RetireExecutor is the production implementation.
	RetireScheduler RetireScheduler
	// LifecycleTelemetry (design brief §5b) is optional: wires
	// cf_checkpoint_epoch_state, computed from data Coordinator already
	// reads (checkpoint cursor ages) that pglifecycle/falkorgraph have no
	// visibility into on their own.
	LifecycleTelemetry contextfabric.GraphLifecycleTelemetry
	// EpochResolverInvalidator (CHAOS-4208) is optional: when set,
	// Coordinator calls Invalidate(orgID) on it immediately after a
	// beginLifecycleBuild or Flip transition commits, so the FalkorDB
	// adapter's OrgEpochResolver (a separate object over the same
	// Postgres store -- see EpochResolverInvalidator's own doc comment)
	// stops serving a stale pre-transition epoch for the rest of its
	// bounded lease. Nil preserves the pre-CHAOS-4208 behavior: readers
	// simply wait out the lease, which is bounded staleness, not
	// incorrectness. pglifecycle.CachedResolver satisfies this directly.
	EpochResolverInvalidator contextfabric.EpochResolverInvalidator
	// GraceWindow (design brief D11, operator-set) is how long a flipped
	// epoch's predecessor is retained before it becomes eligible for
	// retirement -- Flip's own graceWindow parameter. Defaults to 24h
	// when Lifecycle is set and this is <= 0; ignored when Lifecycle is
	// nil.
	GraceWindow  time.Duration
	PollInterval time.Duration
	Concurrency  int
	MaxBackoff   time.Duration
	// MaxRefusedBuilds caps consecutive builds the epoch activation guard
	// refused and abortRefusedBuild gave up, per organization and source
	// version set. 0 defaults to 3; negative disables the cap.
	MaxRefusedBuilds int
	// DrainBatchBudget (CHAOS-3826) bounds runPair/runBuildPair's in-tick
	// drain -- see defaultDrainBatchBudget's doc comment. 0 (unset)
	// defaults; a NEGATIVE value explicitly disables extra draining (every
	// source still gets its one due()-gated attempt per tick, exactly the
	// pre-CHAOS-3826 cadence) -- unlike every other numeric knob on this
	// Config, 0 is not itself a meaningful "disabled" value here (a
	// disabled drain still makes the one mandatory attempt), so it cannot
	// double as the sentinel the way Concurrency/PollInterval's zero value
	// does.
	DrainBatchBudget int
	// GraphCountCheckInterval is the minimum gap between per-organization
	// source-vs-graph count checks (graph_below_source). 0 defaults to 10m;
	// negative disables the check.
	GraphCountCheckInterval time.Duration
	Now                     func() time.Time
	Logger                  *slog.Logger

	// GraphCountUnknownProbeInterval is the minimum gap between the source and
	// graph count reads made for a source whose owned marker is absent. 0
	// defaults to 1h; negative disables them.
	GraphCountUnknownProbeInterval time.Duration
}

// RetireScheduler drives due per-epoch retirements to completion --
// pglifecycle.RetireExecutor is the production implementation. Defined here
// (an interface this package accepts, not a type it imports) rather than
// depending on pglifecycle directly, matching RebuildMarker/OrgLocker's own
// convention: this package stays backend-neutral; composition supplies the
// concrete Postgres-backed type.
type RetireScheduler interface {
	// DueRetirements lists every retirement whose drain bound has already
	// elapsed -- read-only, never itself mutates anything.
	DueRetirements(ctx context.Context) ([]contextfabric.EpochRetirement, error)
	// RunOne drives ONE (org, epoch) retirement to completion (or refuses
	// it, recording why via Telemetry) -- see pglifecycle.RetireExecutor.RunOne's
	// own doc comment for the guard sequence and its known gaps.
	RunOne(ctx context.Context, orgID string, epoch int64) error
}

// Coordinator schedules contextfabric.ProjectionWorker.RunOnce across every
// configured organization and source, enforcing single-flight per
// organization (CHAOS-3753's amendment), bounded retry with backoff per
// (org, source) pair, cancellation, and failure isolation: one pair's error
// never blocks another org or source.
type Coordinator struct {
	// staticOrgIDs is the deploy-time allowlist (Config.OrgIDs), immutable
	// after construction. orgIDs below is the EFFECTIVE set -- the static
	// allowlist unioned with the most recent successful discovery -- and is
	// the only thing any scheduling or admission path reads.
	staticOrgIDs []string
	orgSource    OrgSource
	// refreshMu serializes WHOLE refreshes -- the ListOrgs call together
	// with the state it produces -- and is therefore held across a network
	// read, unlike every other mutex in this file.
	//
	// orgsMu alone is not enough, and the gap it leaves is not theoretical:
	// with the enumeration outside the lock, two concurrent refreshes (an
	// overlapping Tick, or a tick racing the CLI's RefreshOrgs) commit in
	// COMPLETION order rather than start order, so a slow older read lands
	// last and overwrites the newer one. A newly discovered organization
	// disappears again, and if the older read saw nothing, the effective
	// set collapses back to the static allowlist -- with outcome=succeeded
	// on the line, which is the shape nobody can debug.
	//
	// The cost is that a second refresh waits out the first's ClickHouse
	// read instead of issuing its own. That is the right trade: ticks are
	// 15s apart, the read carries its own 10s bound, and a queued refresh
	// is strictly better than a duplicate concurrent query whose result may
	// be discarded anyway.
	refreshMu sync.Mutex
	// orgSkipLogCursor rotates which window of a large skip list the next
	// refresh names -- see logOrgSkips. Guarded by refreshMu.
	orgSkipLogCursor int
	// orgDiscoveryDeny is Config.OrgDiscoveryDeny as a set, immutable
	// after construction. Empty is the default and means no filtering.
	orgDiscoveryDeny map[string]struct{}
	// orgsMu guards orgIDs and discoveredOrgs. Every reader takes a
	// SNAPSHOT under RLock (see orgs()) rather than ranging over the live
	// slice: refreshOrgs replaces the slice wholesale from Tick's goroutine
	// while LivenessCheck runs concurrently on the readiness-probe
	// goroutine.
	orgsMu sync.RWMutex
	orgIDs []string
	// discoveredOrgs is the last SUCCESSFUL discovery result, retained so a
	// failed enumeration keeps the effective set intact instead of
	// collapsing it back to the static allowlist.
	discoveredOrgs []string
	// orgDiscoveryStarted records whether any discovery has ever succeeded,
	// so the first-ever failure is distinguishable from a later one on the
	// log line (the first has no last-known set to keep).
	orgDiscoveryStarted bool

	sourceNames        []string
	workers            map[string]*contextfabric.ProjectionWorker
	sources            map[string]contextfabric.ProjectionSource // CHAOS-3887: needed for the freshness signal's current_source_version, which ProjectionWorker does not expose
	backend            contextfabric.ProjectionBackend
	checkpoints        contextfabric.ProjectionCheckpointStore
	rebuildMarkers     RebuildMarker
	purgeMarkers       OrgPurgeMarker
	locker             OrgLocker
	observer           Observer
	reuseInvalidator   contextfabric.ReuseInvalidator
	lifecycle          contextfabric.GraphLifecycleStore
	epochCheckpoints   func(int64) contextfabric.ProjectionCheckpointStore
	retireScheduler    RetireScheduler
	lifecycleTelem     contextfabric.GraphLifecycleTelemetry
	epochInvalidator   contextfabric.EpochResolverInvalidator
	graceWindow        time.Duration
	poll               time.Duration
	concurrency        int
	maxBackoff         time.Duration
	maxRefusedBuilds   int
	drainBudget        int
	graphCountInterval time.Duration
	graphCounts        graphCountState
	now                func() time.Time
	logger             *slog.Logger

	orgMu sync.Map // orgID -> *sync.Mutex, in-process first line of defense

	backoffMu sync.Mutex
	backoff   map[string]*pairBackoff // pairStateKey / buildPairStateKey -> state

	// refusedBuilds counts consecutive refused-then-aborted builds per org.
	// A lifecycle store implementing contextfabric.RefusedBuildCounter holds
	// the authoritative count; this map answers only when that store fails.
	refusedMu     sync.Mutex
	refusedBuilds map[string]*refusedBuildState
	// refusedCapWarned holds, per org, the version set and active epoch the
	// cap-reached Warn was last written for, so a capped org logs it once.
	refusedCapWarned map[string]string

	// buildStarted (CHAOS-3826 telemetry) records when THIS process opened
	// an org's currently-building epoch (beginLifecycleBuild's success
	// path), purely so runBuildTick's Flip-success log line can report the
	// build's wall-clock duration. In-process only, like orgMu/backoff: a
	// coordinator restart mid-build loses the start time and simply omits
	// the field, which is a known, accepted gap -- the lifecycle state
	// machine itself (BeginBuild/Flip/durable progress rows) is unaffected.
	buildStarted sync.Map // orgID -> time.Time

	unknownProbeInterval time.Duration
}

// defaultGraceWindow is design brief D11's operator-set retention window,
// applied only when Config.Lifecycle is set and Config.GraceWindow is
// unset. 24h matches D11's own example range (24-72h) at its shorter,
// more conservative end.
const defaultGraceWindow = 24 * time.Hour

// refusedBuildState is one organization's run of builds the activation guard
// refused, keyed by the source versions this binary reported when it did.
// unpersisted marks a count that holds refusals the durable store did not
// take; a durable count never lowers it.
type refusedBuildState struct {
	versions    string
	count       int
	unpersisted bool
}

// sourceVersionsKey names the set of source versions this binary reports.
func (c *Coordinator) sourceVersionsKey() string {
	parts := make([]string, 0, len(c.sourceNames))
	for _, name := range c.sourceNames {
		parts = append(parts, fmt.Sprintf("%q:%q", name, currentSourceVersion(c.sources[name])))
	}
	sort.Strings(parts)
	return strings.Join(parts, ";")
}

// refusedVersionsDigest is the bounded, opaque form of sourceVersionsKey the
// lifecycle row stores.
func refusedVersionsDigest(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}

// noteRefusedBuild counts one more refused build and reports the count and
// whether the cap is reached. A changed version set restarts the count. A
// lifecycle store that keeps the count durably holds it across restarts and
// replicas; refusals its write did not take stay in the process count, and
// the larger of the two counts.
func (c *Coordinator) noteRefusedBuild(scope *orgScope, orgID, key string) (count int, capped, versionsChanged bool) {
	if counter, ok := c.lifecycle.(contextfabric.RefusedBuildCounter); ok {
		var durable int
		var changed bool
		err := scope.run(func(ctx context.Context) error {
			var e error
			durable, changed, e = counter.NoteRefusedBuild(ctx, orgID, refusedVersionsDigest(key))
			return e
		})
		if err == nil {
			c.refusedMu.Lock()
			n := durable
			if st := c.refusedBuilds[orgID]; st != nil && st.unpersisted && st.versions == key && st.count+1 > n {
				n = st.count + 1
			}
			c.refusedBuilds[orgID] = &refusedBuildState{versions: key, count: n, unpersisted: n > durable}
			c.refusedMu.Unlock()
			return n, c.maxRefusedBuilds > 0 && n >= c.maxRefusedBuilds, changed
		}
		c.logger.WarnContext(scope.logCtx(), "context_fabric: refused build count not persisted; this process counts it alone until the store answers",
			"org_id", contextfabric.SanitizeLogAttr(orgID), "failure_class", contextfabric.SanitizeLogAttr(classifyOutcomeError(err)))
	}
	c.refusedMu.Lock()
	defer c.refusedMu.Unlock()
	st := c.refusedBuilds[orgID]
	if st == nil || st.versions != key {
		versionsChanged = st != nil
		st = &refusedBuildState{versions: key}
		c.refusedBuilds[orgID] = st
	}
	st.count++
	st.unpersisted = true
	return st.count, c.maxRefusedBuilds > 0 && st.count >= c.maxRefusedBuilds, versionsChanged
}

// refusedBuildsCapped reports whether recovery must not open another build:
// the cap was reached under the version set this binary reports now. When the
// stored state belongs to a different version set it is dropped here, at the
// observation, so a later return to the old set starts from zero; released
// reports that drop so the caller can say why recovery proceeds. A durable
// count is re-read on every call, so a restart or another replica's count is
// seen; the in-process count answers alone only when that read fails.
func (c *Coordinator) refusedBuildsCapped(scope *orgScope, orgID string) (capped, released bool) {
	if c.maxRefusedBuilds <= 0 {
		return false, false
	}
	key := c.sourceVersionsKey()
	if counter, ok := c.lifecycle.(contextfabric.RefusedBuildCounter); ok {
		var stored string
		var count int
		err := scope.run(func(ctx context.Context) error {
			var e error
			stored, count, e = counter.RefusedBuilds(ctx, orgID)
			return e
		})
		if err == nil {
			return c.durableRefusedBuildsCapped(scope, counter, orgID, key, stored, count)
		}
		c.logger.WarnContext(scope.logCtx(), "context_fabric: refused build count unreadable; this process answers from its own count",
			"org_id", contextfabric.SanitizeLogAttr(orgID), "failure_class", contextfabric.SanitizeLogAttr(classifyOutcomeError(err)))
	}
	c.refusedMu.Lock()
	defer c.refusedMu.Unlock()
	st := c.refusedBuilds[orgID]
	if st == nil {
		return false, false
	}
	if st.versions != key {
		delete(c.refusedBuilds, orgID)
		return false, true
	}
	return st.count >= c.maxRefusedBuilds, false
}

// durableRefusedBuildsCapped judges the larger of the count the lifecycle row
// holds and this process's unpersisted count. A durable zero drops only a
// count the store took, so a store that keeps refusing the write cannot keep
// the cap from tripping. A count under another version set is released with a
// compare-and-set on that set, so a count another process took meanwhile under
// a newer set stays.
func (c *Coordinator) durableRefusedBuildsCapped(scope *orgScope, counter contextfabric.RefusedBuildCounter, orgID, key, stored string, count int) (capped, released bool) {
	digest := refusedVersionsDigest(key)
	staleDurable := count > 0 && stored != digest
	durable := 0
	if count > 0 && !staleDurable {
		durable = count
	}
	c.refusedMu.Lock()
	st := c.refusedBuilds[orgID]
	staleLocal := st != nil && st.versions != key
	local := 0
	if st != nil && !staleLocal && st.unpersisted {
		local = st.count
	}
	effective := max(durable, local)
	if effective == 0 {
		delete(c.refusedBuilds, orgID)
	} else {
		c.refusedBuilds[orgID] = &refusedBuildState{versions: key, count: effective, unpersisted: local > durable}
	}
	c.refusedMu.Unlock()
	if staleDurable {
		if err := scope.run(func(ctx context.Context) error { return counter.ReleaseRefusedBuilds(ctx, orgID, stored) }); err != nil {
			c.logger.WarnContext(scope.logCtx(), "context_fabric: refused build count under an old source version set not released; the next read tries again",
				"org_id", contextfabric.SanitizeLogAttr(orgID), "failure_class", contextfabric.SanitizeLogAttr(classifyOutcomeError(err)))
		}
	}
	return effective >= c.maxRefusedBuilds, staleDurable || staleLocal
}

func (c *Coordinator) clearRefusedBuilds(orgID string) {
	c.refusedMu.Lock()
	delete(c.refusedBuilds, orgID)
	delete(c.refusedCapWarned, orgID)
	c.refusedMu.Unlock()
}

// ResetRefusedBuilds is the operator's reset of a capped organization's
// refused build count: the durable count is cleared in the store's own
// transaction, this process's count with it, and the reset is audited with
// the count it cleared. The next divergence recovery opens a build again.
func (c *Coordinator) ResetRefusedBuilds(ctx context.Context, orgID, actor string) (int, error) {
	if strings.TrimSpace(orgID) == "" {
		return 0, errors.New("projectionrun: organization is required")
	}
	if c.lifecycle == nil {
		return 0, errors.New("projectionrun: refused build reset requires a configured graph lifecycle store")
	}
	resetter, ok := c.lifecycle.(contextfabric.RefusedBuildResetter)
	if !ok {
		return 0, errors.New("projectionrun: the graph lifecycle store keeps no durable refused build count to reset")
	}
	if !c.allowsOrg(orgID) {
		return 0, fmt.Errorf("projectionrun: organization %s is not in the configured allowlist", contextfabric.SanitizeLogAttr(orgID))
	}
	previous, err := resetter.ResetRefusedBuilds(ctx, orgID)
	if err != nil {
		return 0, fmt.Errorf("projectionrun: reset refused builds: %w", err)
	}
	c.clearRefusedBuilds(orgID)
	actor = strings.TrimSpace(actor)
	if actor == "" {
		actor = "unknown"
	}
	c.logger.InfoContext(ctx, "context_fabric: refused build count reset by operator",
		"org_id_hash", contextfabric.SanitizeLogAttr(orgIDHash(orgID)), "previous_refused_builds", previous,
		"max_refused_builds", c.maxRefusedBuilds, "actor", contextfabric.SanitizeLogAttr(actor))
	return previous, nil
}

// claimRefusedCapWarn reports whether this refused build is the first to find
// the cap reached under this version set and active epoch. A count below the
// cap drops the claim, so the next time the cap is reached warns again.
func (c *Coordinator) claimRefusedCapWarn(orgID, key string, activeEpoch int64, capped bool) bool {
	c.refusedMu.Lock()
	defer c.refusedMu.Unlock()
	if !capped {
		delete(c.refusedCapWarned, orgID)
		return false
	}
	marker := key + "\x00" + strconv.FormatInt(activeEpoch, 10)
	if prior, ok := c.refusedCapWarned[orgID]; ok && prior == marker {
		return false
	}
	if c.refusedCapWarned == nil {
		c.refusedCapWarned = make(map[string]string)
	}
	c.refusedCapWarned[orgID] = marker
	return true
}

// pairStateKey keys a pair's in-process state by the epoch whose checkpoint
// rows it was decided on, as the durable row is keyed (org_id, epoch, source):
// a new epoch starts with none of an earlier epoch's backoff or rebuild owed.
func pairStateKey(orgID string, epoch int64, source string) string {
	return pairStatePrefix(orgID, epoch) + source
}

func pairStatePrefix(orgID string, epoch int64) string {
	return orgID + "\x00" + strconv.FormatInt(epoch, 10) + "\x00"
}

// buildPairStateKey is pairStateKey for a build drain, a keyspace of its own
// so a build tick and a steady-state tick never share state.
func buildPairStateKey(orgID string, epoch int64, source string) string {
	return buildPairStatePrefix(orgID, epoch) + source
}

func buildPairStatePrefix(orgID string, epoch int64) string {
	return orgID + "\x00build\x00" + strconv.FormatInt(epoch, 10) + "\x00"
}

// forgetPairState drops the state of an epoch this coordinator ended, so the
// map does not keep one entry per source for every epoch it ever ticked.
func (c *Coordinator) forgetPairState(prefix string) {
	c.backoffMu.Lock()
	defer c.backoffMu.Unlock()
	for key := range c.backoff {
		if strings.HasPrefix(key, prefix) {
			delete(c.backoff, key)
		}
	}
}

type pairBackoff struct {
	consecutiveFailures int
	nextAttempt         time.Time
	// lastVersionRefused: the failure that set the CURRENT backoff was a
	// source version refusal, which is a rebuild owed and not an outage.
	lastVersionRefused bool
	// rebuildOwed: a version refusal was seen and no attempt has applied a
	// batch since. Sticky across later failures of another class, because the
	// version mismatch stays in the checkpoint while an outage comes and goes.
	rebuildOwed bool
	// hydrated: the durable flag was read into rebuildOwed once for this key.
	hydrated bool
	// persistPending: the durable write of rebuildOwed failed and is retried,
	// guarded by pendingGuard, before the durable value is trusted again.
	persistPending bool
	// pendingGuard is the checkpoint the refusal behind persistPending read.
	pendingGuard contextfabric.ProjectionCheckpoint
}

// orgs returns a SNAPSHOT of the effective organization set. Every
// iteration site takes one rather than ranging over c.orgIDs directly:
// refreshOrgs replaces the slice wholesale at the start of each Tick while
// LivenessCheck may be running concurrently on the readiness-probe
// goroutine.
func (c *Coordinator) orgs() []string {
	c.orgsMu.RLock()
	defer c.orgsMu.RUnlock()
	return append([]string(nil), c.orgIDs...)
}

// allowsOrg reports whether orgID is in the coordinator's EFFECTIVE
// organization set: the static allowlist (Config.OrgIDs /
// ACR_CONTEXT_FABRIC_PROJECTOR_ORG_IDS) unioned with the currently
// discovered set (CHAOS-6182). Every entry point that acts on an
// organization by ID -- Tick (implicitly, since it only ever iterates the
// effective set) and Rebuild/Rollback (explicitly, since they take an
// arbitrary caller-supplied ID) -- must go through this so an operator
// invoking `acr-projector rebuild --org <id>` can never purge a tenant this
// deployment does not project.
//
// Widening it to include the discovered set is deliberate, and it is NOT a
// widening of authorization: discovery decides what this projector
// projects, so the set of organizations it ticks and the set an operator
// may rebuild MUST be the same set, or `rebuild --org` would be refused for
// exactly the organizations auto-discovery exists to pick up -- an operator
// lever that works for hand-listed tenants and silently not for discovered
// ones. Authorization for the ACR API is decided elsewhere entirely
// (internal/auth, from an authenticated Principal); nothing in this binary
// serves a request on a caller's behalf. A short-lived CLI process has no
// Tick, so it refreshes discovery once before checking -- see RefreshOrgs.
func (c *Coordinator) allowsOrg(orgID string) bool {
	c.orgsMu.RLock()
	defer c.orgsMu.RUnlock()
	for _, allowed := range c.orgIDs {
		if allowed == orgID {
			return true
		}
	}
	return false
}

// EffectiveOrgs returns a snapshot of the effective organization set.
func (c *Coordinator) EffectiveOrgs() []string { return c.orgs() }

// RefreshOrgs re-runs discovery once and updates the effective organization
// set, for a caller that has no Tick loop to do it: `acr-projector rebuild
// --org` / `rollback --org` are separate short-lived processes, so without
// this they would decide admission against the static allowlist alone and
// refuse every auto-discovered organization. A nil OrgSource makes it a
// no-op returning nil, so a discovery-off deployment behaves exactly as
// before. An enumeration failure is returned so the CLI can report it --
// the effective set is left at its last-known value either way.
func (c *Coordinator) RefreshOrgs(ctx context.Context) error {
	return c.refreshOrgs(ctx)
}

// refreshOrgs recomputes the effective organization set from the static
// allowlist and a fresh ListOrgs read. It NEVER shrinks the set to empty on
// a failed read: the last successful discovery is retained, so a ClickHouse
// blip cannot silently stop projecting every discovered tenant (which would
// look exactly like a healthy idle projector -- the CHAOS-3882 failure
// shape one level up).
//
// Every refresh emits its decision basis: the three set sizes, how many
// organizations are new relative to the previous effective set, a
// per-reason count of every organization discovery saw and did NOT admit,
// and a closed-vocabulary outcome. Required, not optional -- "which
// organizations is this projector serving, and why is this one not among
// them" is an outcome-affecting branch, and a diagnosis must be possible
// from the run's own artifacts.
func (c *Coordinator) refreshOrgs(ctx context.Context) error {
	if c == nil || c.orgSource == nil {
		return nil
	}
	// Held across the enumeration AND the state it produces -- see
	// refreshMu's own doc comment for the out-of-order commit this closes.
	c.refreshMu.Lock()
	defer c.refreshMu.Unlock()

	var clearMarkers func(context.Context, []string) ([]string, error)
	releaseMarkers := func() {}
	var markerErr error
	if c.purgeMarkers != nil {
		clearMarkers, releaseMarkers, markerErr = c.purgeMarkers.BeginDiscovery(ctx)
		if releaseMarkers == nil {
			releaseMarkers = func() {}
		}
		defer releaseMarkers()
	}
	discovery, listErr := c.orgSource.ListOrgs(ctx)
	// The deny list is applied HERE rather than inside the adapter so it
	// governs every OrgSource identically, and so the static allowlist's
	// "never filtered" rule lives in one place -- see Config.OrgDiscoveryDeny.
	admitted, denied := c.applyOrgDeny(discovery.OrgIDs)
	skipped := append(append([]contextfabric.SkippedOrg(nil), discovery.Skipped...), denied...)

	c.orgsMu.Lock()
	previous := c.orgIDs
	outcome := orgDiscoveryOutcomeSucceeded
	switch {
	case listErr != nil && c.orgDiscoveryStarted:
		// Keep the last-known discovered set verbatim.
		outcome = orgDiscoveryOutcomeFailed
	case listErr != nil:
		// First-ever attempt failed: there is no last-known set, so the
		// effective set is the static allowlist alone. A distinct outcome
		// because the consequence differs -- nothing is being retained.
		outcome = orgDiscoveryOutcomeFailedNoPriorSet
	default:
		c.discoveredOrgs = sanitizeOrgIDs(admitted)
		c.orgDiscoveryStarted = true
	}
	effective := unionOrgIDs(c.staticOrgIDs, c.discoveredOrgs)
	added := countNewOrgs(previous, effective)
	c.orgIDs = effective
	staticCount, discoveredCount, effectiveCount := len(c.staticOrgIDs), len(c.discoveredOrgs), len(effective)
	discoveredNow := append([]string(nil), c.discoveredOrgs...)
	c.orgsMu.Unlock()

	if listErr == nil {
		c.clearPurgeMarkers(ctx, discoveredNow, clearMarkers, markerErr)
	}
	releaseMarkers()

	skipCounts := countOrgSkips(skipped)
	attrs := []any{
		"org_discovery_outcome", string(outcome),
		"orgs_static", staticCount,
		"orgs_discovered", discoveredCount,
		"orgs_effective", effectiveCount,
		"orgs_new", added,
		// Present on EVERY refresh, at zero when nothing was skipped: a
		// field that appeared only when non-zero could not be told apart
		// from a build that does not report skips at all. Same reasoning
		// the tick summary's own failed-source disclosure gives.
		"orgs_skipped", len(skipped),
	}
	for _, reason := range contextfabric.OrgSkipReasonVocabulary() {
		attrs = append(attrs, "orgs_skipped_"+string(reason), skipCounts[reason])
	}
	if listErr != nil {
		c.logger.WarnContext(ctx, "context_fabric: projection organization discovery failed",
			append(attrs, "failure_class", contextfabric.SanitizeLogAttr(classifyOutcomeError(listErr)))...)
		return listErr
	}
	c.logger.InfoContext(ctx, "context_fabric: projection organization discovery",
		append(attrs, "skipped_truncated", len(skipped) > maxLoggedOrgSkipsPerTick)...)
	c.logOrgSkips(ctx, skipped)
	return nil
}

// orgPurged reports whether the organization carries a purge marker. Callers
// hold the organization lock, so a purge cannot interleave with the answer.
func (c *Coordinator) orgPurged(ctx context.Context, orgID string) (bool, error) {
	if c.purgeMarkers == nil {
		return false, nil
	}
	purged, err := c.purgeMarkers.IsPurged(ctx, orgID)
	c.logger.DebugContext(ctx, "projection organization purge marker checked", "org_id", contextfabric.SanitizeLogAttr(orgID), "purged", purged, "read_failed", err != nil)
	return purged, err
}

// clearPurgeMarkers lifts the fence for organizations this discovery listed.
// A static allowlist entry is not discovery: it never lifts a fence, so an
// operator removes a purged organization from the allowlist instead.
// A failure leaves the marker in place, which keeps the organization fenced.
func (c *Coordinator) clearPurgeMarkers(ctx context.Context, effective []string, clearMarkers func(context.Context, []string) ([]string, error), beginErr error) {
	if c.purgeMarkers == nil || len(effective) == 0 {
		return
	}
	err := beginErr
	var cleared []string
	if err == nil {
		cleared, err = clearMarkers(ctx, effective)
	}
	if err != nil {
		c.logger.WarnContext(ctx, "projection organization purge marker clear failed; organizations stay fenced", "failure_class", contextfabric.SanitizeLogAttr(classifyOutcomeError(err)))
		return
	}
	for _, orgID := range cleared {
		c.logger.InfoContext(ctx, "projection organization purge marker cleared: organization returned to discovery", "org_id", contextfabric.SanitizeLogAttr(orgID))
	}
}

// applyOrgDeny splits a discovered set into the organizations to admit and
// the ones an operator's deny list excludes. It never consults the static
// allowlist: Config.OrgIDs is an always-include list, and an organization
// on it reaches the effective set through unionOrgIDs regardless of what
// this returns.
func (c *Coordinator) applyOrgDeny(discovered []string) (admitted []string, denied []contextfabric.SkippedOrg) {
	if len(c.orgDiscoveryDeny) == 0 {
		return discovered, nil
	}
	admitted = make([]string, 0, len(discovered))
	for _, orgID := range discovered {
		if _, blocked := c.orgDiscoveryDeny[strings.TrimSpace(orgID)]; blocked {
			denied = append(denied, contextfabric.SkippedOrg{OrgID: orgID, Reason: contextfabric.OrgSkipReasonDenied})
			continue
		}
		admitted = append(admitted, orgID)
	}
	return admitted, denied
}

// countOrgSkips tallies skips per reason, seeding EVERY vocabulary member
// at zero so the emitted line carries the whole vocabulary on every
// refresh. A reason present only when it fired is indistinguishable from a
// build that does not know about it.
func countOrgSkips(skipped []contextfabric.SkippedOrg) map[contextfabric.OrgSkipReason]int {
	counts := map[contextfabric.OrgSkipReason]int{}
	for _, reason := range contextfabric.OrgSkipReasonVocabulary() {
		counts[reason] = 0
	}
	for _, skip := range skipped {
		counts[skip.Reason]++
	}
	return counts
}

// logOrgSkips names individual skipped organizations, bounded by
// maxLoggedOrgSkipsPerTick. At Info, not Debug: "this tenant is not being
// projected, and here is why" is exactly the question an operator reaches
// for this log to answer, and a line only visible at a level nobody runs
// in production answers nothing. The per-reason counts on the summary line
// are the unbounded half; this is the detail.
//
// The window ROTATES across refreshes rather than always naming the first
// N. A fixed window makes the cap far worse than a volume bound: with 88
// excluded tenants and a cap of 20, the same 20 are named on every tick
// forever and the other 68 never receive a decision record at all, on any
// tick, at any log level. Rotating keeps the same per-tick volume and
// makes "every skipped organization is eventually named" true -- the whole
// list is covered within ceil(len/cap) ticks, about a minute at the
// default poll interval.
//
// The cursor is deliberately a per-process position, not a per-organization
// one: it needs no bookkeeping that could itself drift, and a restart
// simply begins the sweep again.
func (c *Coordinator) logOrgSkips(ctx context.Context, skipped []contextfabric.SkippedOrg) {
	if len(skipped) == 0 {
		return
	}
	start := c.orgSkipLogCursor % len(skipped)
	count := len(skipped)
	if count > maxLoggedOrgSkipsPerTick {
		count = maxLoggedOrgSkipsPerTick
	}
	for i := 0; i < count; i++ {
		skip := skipped[(start+i)%len(skipped)]
		c.logger.InfoContext(ctx, "context_fabric: projection organization skipped",
			"org_id", contextfabric.SanitizeLogAttr(skip.OrgID),
			"org_skip_reason", contextfabric.SanitizeLogAttr(string(skip.Reason)))
	}
	c.orgSkipLogCursor = (start + count) % len(skipped)
}

// orgDiscoveryOutcome is the closed vocabulary of refreshOrgs' decision
// basis. Three members, because the two failure cases have DIFFERENT
// consequences: one retains a last-known discovered set, the other has none
// to retain and falls back to the static allowlist alone.
type orgDiscoveryOutcome string

const (
	orgDiscoveryOutcomeSucceeded        orgDiscoveryOutcome = "succeeded"
	orgDiscoveryOutcomeFailed           orgDiscoveryOutcome = "failed"
	orgDiscoveryOutcomeFailedNoPriorSet orgDiscoveryOutcome = "failed_no_prior_set"
)

// OrgDiscoveryOutcomeVocabulary is the closed set refreshOrgs' logged
// org_discovery_outcome field may carry. Exported as the ONE list, so a
// test asserting the vocabulary cannot drift from the producer by keeping
// its own copy.
func OrgDiscoveryOutcomeVocabulary() [3]string {
	return [3]string{
		string(orgDiscoveryOutcomeSucceeded),
		string(orgDiscoveryOutcomeFailed),
		string(orgDiscoveryOutcomeFailedNoPriorSet),
	}
}

// sanitizeOrgIDs trims, drops blanks and de-duplicates. A discovered set
// comes from a data store, not a validated config, so a blank or padded
// value is reachable here in a way NewCoordinator's static-allowlist check
// never has to consider -- and a blank org id reaches
// ProjectionWorker.RunOnce's own validation as an unattributable pair
// failure (see that check's own comment).
func sanitizeOrgIDs(ids []string) []string {
	seen := make(map[string]struct{}, len(ids))
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		trimmed := strings.TrimSpace(id)
		if trimmed == "" {
			continue
		}
		if _, duplicate := seen[trimmed]; duplicate {
			continue
		}
		seen[trimmed] = struct{}{}
		out = append(out, trimmed)
	}
	return out
}

// unionOrgIDs merges the static allowlist with the discovered set, sorted,
// so the tick's dispatch order is deterministic regardless of the order a
// store happened to return rows in.
func unionOrgIDs(static, discovered []string) []string {
	merged := sanitizeOrgIDs(append(append([]string(nil), static...), discovered...))
	sort.Strings(merged)
	return merged
}

// countNewOrgs reports how many members of current were absent from
// previous -- the "orgs_new" field, which is what makes a newly discovered
// tenant's first tick visible rather than inferable from a count that
// happened to change.
func countNewOrgs(previous, current []string) int {
	known := make(map[string]struct{}, len(previous))
	for _, id := range previous {
		known[id] = struct{}{}
	}
	added := 0
	for _, id := range current {
		if _, ok := known[id]; !ok {
			added++
		}
	}
	return added
}

func NewCoordinator(cfg Config) (*Coordinator, error) {
	if cfg.Backend == nil || cfg.Checkpoints == nil {
		return nil, errors.New("projectionrun: backend and checkpoint store are required")
	}
	if cfg.RebuildMarkers == nil {
		return nil, errors.New("projectionrun: rebuild markers are required (see RebuildMarker's doc comment)")
	}
	if len(cfg.Sources) == 0 {
		return nil, errors.New("projectionrun: at least one source is required")
	}
	// A blank organization id is refused HERE rather than tolerated downstream.
	// It reaches ProjectionWorker.RunOnce's argument validation, which is the
	// one error RunOnce returns before it can attribute anything to a stage --
	// so the freshness summary named a source that had never been called. The
	// classification cannot be taught to handle it sensibly, because a pair
	// that can never run is not a source outage and not a truncation either.
	// Refusing the configuration is the honest answer; a projector that cannot
	// name which organizations it serves should not start.
	for i, orgID := range cfg.OrgIDs {
		if strings.TrimSpace(orgID) == "" {
			return nil, fmt.Errorf("projectionrun: OrgIDs[%d] is blank; every configured organization must have an id", i)
		}
	}
	if cfg.Lifecycle != nil && cfg.EpochCheckpoints == nil {
		return nil, errors.New("projectionrun: EpochCheckpoints is required when Lifecycle is set")
	}
	if cfg.Lifecycle != nil && cfg.GraceWindow <= 0 {
		cfg.GraceWindow = defaultGraceWindow
	}
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = defaultPollInterval
	}
	if cfg.Concurrency <= 0 {
		cfg.Concurrency = defaultConcurrency
	}
	if cfg.MaxBackoff <= 0 {
		cfg.MaxBackoff = defaultMaxBackoff
	}
	if cfg.MaxRefusedBuilds == 0 {
		cfg.MaxRefusedBuilds = defaultMaxRefusedBuilds
	}
	switch {
	case cfg.DrainBatchBudget == 0:
		cfg.DrainBatchBudget = defaultDrainBatchBudget
	case cfg.DrainBatchBudget < 0:
		cfg.DrainBatchBudget = 0
	}
	switch {
	case cfg.GraphCountCheckInterval == 0:
		cfg.GraphCountCheckInterval = defaultGraphCountCheckInterval
	case cfg.GraphCountCheckInterval < 0:
		cfg.GraphCountCheckInterval = 0
	}
	switch {
	case cfg.GraphCountUnknownProbeInterval == 0:
		cfg.GraphCountUnknownProbeInterval = defaultGraphCountUnknownProbeInterval
	case cfg.GraphCountUnknownProbeInterval < 0:
		cfg.GraphCountUnknownProbeInterval = 0
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	if cfg.Locker == nil {
		cfg.Locker = NoopOrgLocker{}
	}
	if cfg.Observer == nil {
		cfg.Observer = noopObserver{}
	}
	workers := make(map[string]*contextfabric.ProjectionWorker, len(cfg.Sources))
	sources := make(map[string]contextfabric.ProjectionSource, len(cfg.Sources))
	sourceNames := make([]string, 0, len(cfg.Sources))
	for _, pair := range cfg.Sources {
		// TrimSpace, not == "", so this agrees with the check inside
		// ProjectionWorker.RunOnce. They disagreed, and the gap between them
		// was reachable: a whitespace-only name passed here, was refused
		// there, and the summary then named a source called "  " for a pair
		// that had never run. Two validations of one rule that do not agree
		// are worse than one, because the difference is where the defect
		// lives.
		if strings.TrimSpace(pair.Name) == "" || pair.Source == nil {
			return nil, fmt.Errorf("projectionrun: source pair %q is incomplete", pair.Name)
		}
		if _, exists := workers[pair.Name]; exists {
			return nil, fmt.Errorf("projectionrun: duplicate source %q", pair.Name)
		}
		worker, err := contextfabric.NewProjectionWorker(pair.Source, cfg.Backend, cfg.Checkpoints, contextfabric.ProjectionWorkerOptions{Now: cfg.Now})
		if err != nil {
			return nil, fmt.Errorf("projectionrun: build worker for %q: %w", pair.Name, err)
		}
		workers[pair.Name] = worker
		sources[pair.Name] = pair.Source
		sourceNames = append(sourceNames, pair.Name)
	}
	// CHAOS-7283: the epoch activation guard verifies each source's recorded
	// version against the version the source reports, and refuses a source
	// without that capability. Say so once, loudly, at startup, before the
	// first refused flip does.
	if cfg.Lifecycle != nil {
		for _, name := range sourceNames {
			if _, ok := sources[name].(contextfabric.ProjectionSourceVersion); !ok {
				cfg.Logger.Warn("context_fabric: source reports no current version; the epoch activation guard will refuse to activate any epoch holding its data",
					"source", contextfabric.SanitizeLogAttr(name))
			}
		}
	}
	// CHAOS-6182: the static allowlist is BOTH the initial effective set and
	// a permanent floor. A deployment that configures discovery and nothing
	// else starts with an empty effective set and picks its organizations up
	// on the first Tick's refresh; a deployment that configures neither
	// keeps exactly the pre-CHAOS-6182 behavior.
	staticOrgIDs := sanitizeOrgIDs(cfg.OrgIDs)
	orgDiscoveryDeny := make(map[string]struct{}, len(cfg.OrgDiscoveryDeny))
	for _, orgID := range sanitizeOrgIDs(cfg.OrgDiscoveryDeny) {
		orgDiscoveryDeny[orgID] = struct{}{}
	}
	return &Coordinator{
		staticOrgIDs: staticOrgIDs, orgSource: cfg.OrgSource, orgDiscoveryDeny: orgDiscoveryDeny,
		orgIDs: append([]string(nil), staticOrgIDs...), sourceNames: sourceNames, workers: workers, sources: sources,
		backend: cfg.Backend, checkpoints: cfg.Checkpoints, rebuildMarkers: cfg.RebuildMarkers, purgeMarkers: cfg.PurgeMarkers,
		locker: cfg.Locker, observer: cfg.Observer, reuseInvalidator: cfg.ReuseInvalidator,
		lifecycle: cfg.Lifecycle, epochCheckpoints: cfg.EpochCheckpoints, retireScheduler: cfg.RetireScheduler,
		lifecycleTelem: cfg.LifecycleTelemetry, epochInvalidator: cfg.EpochResolverInvalidator, graceWindow: cfg.GraceWindow,
		poll: cfg.PollInterval, concurrency: cfg.Concurrency,
		maxBackoff: cfg.MaxBackoff, maxRefusedBuilds: cfg.MaxRefusedBuilds, refusedBuilds: make(map[string]*refusedBuildState), drainBudget: cfg.DrainBatchBudget, graphCountInterval: cfg.GraphCountCheckInterval, unknownProbeInterval: cfg.GraphCountUnknownProbeInterval, now: cfg.Now, logger: cfg.Logger, backoff: make(map[string]*pairBackoff),
	}, nil
}

// Rebuild purges an organization's projected graph state and resets every
// configured source's checkpoint to the zero cursor, under the same
// single-flight guard as ordinary ticks (org lock, then in-process mutex).
// The next Tick for this organization then replays each source's bounded
// full-snapshot batch (see devhealthsource's empty-cursor convention) --
// Rebuild itself does not project anything; it only clears the way.
func (c *Coordinator) Rebuild(ctx context.Context, orgID string) error {
	if strings.TrimSpace(orgID) == "" {
		return errors.New("projectionrun: organization is required")
	}
	if !c.allowsOrg(orgID) {
		return fmt.Errorf("projectionrun: organization %s is not in the configured allowlist", orgID)
	}
	mutexAny, _ := c.orgMu.LoadOrStore(orgID, &sync.Mutex{})
	mutex := mutexAny.(*sync.Mutex)
	mutex.Lock()
	defer mutex.Unlock()

	unlock, err := c.locker.Lock(ctx, orgID)
	if err != nil {
		return fmt.Errorf("projectionrun: acquire organization lock for rebuild: %w", err)
	}
	defer func() {
		if unlockErr := unlock(); unlockErr != nil {
			c.logger.WarnContext(ctx, "projection organization unlock failed after rebuild", "org_id", contextfabric.SanitizeLogAttr(orgID), "failure_class", contextfabric.SanitizeLogAttr(classifyOutcomeError(unlockErr)))
		}
	}()
	if purged, err := c.orgPurged(ctx, orgID); err != nil {
		return fmt.Errorf("projectionrun: read purge marker for rebuild: %w", err)
	} else if purged {
		return fmt.Errorf("projectionrun: organization %s was purged and has not returned to discovery", contextfabric.SanitizeLogAttr(orgID))
	}
	if c.lifecycle != nil {
		_, err := c.beginLifecycleBuild(ctx, orgID)
		return err
	}
	return c.performRebuild(ctx, orgID)
}

// Rollback restores orgID's active epoch to the one a prior flip retained
// during its grace window (design brief §3.1 step 4/§3.4), under the same
// single-flight guard as Rebuild. Legal only while the organization's
// lifecycle row is in LifecycleStatusGrace; a rollback attempted outside
// that window returns contextfabric.ErrLifecycleTransitionRefused (grace
// has already ended -- begin_retire or the retire executor may already have
// acted) or contextfabric.ErrLifecycleConflict (a race). The restored
// epoch's own checkpoint set was frozen at flip time and is untouched by
// this call -- ordinary ticks resume from it on the very next tick and
// replay exactly the gap (pglifecycle's own TestRollback_ResumesOwnCheckpoints_NoRowSkipped
// pins this at the storage layer). Fires the SAME reuse-invalidation bump a
// flip fires (design brief §3.4's "belt and braces": the epoch predicate
// alone would already reject stale reuse rows, but the bump is immediate).
func (c *Coordinator) Rollback(ctx context.Context, orgID string) error {
	if c.lifecycle == nil {
		return errors.New("projectionrun: rollback requires a configured graph lifecycle store")
	}
	if strings.TrimSpace(orgID) == "" {
		return errors.New("projectionrun: organization is required")
	}
	if !c.allowsOrg(orgID) {
		return fmt.Errorf("projectionrun: organization %s is not in the configured allowlist", orgID)
	}
	mutexAny, _ := c.orgMu.LoadOrStore(orgID, &sync.Mutex{})
	mutex := mutexAny.(*sync.Mutex)
	mutex.Lock()
	defer mutex.Unlock()

	unlock, err := c.locker.Lock(ctx, orgID)
	if err != nil {
		return fmt.Errorf("projectionrun: acquire organization lock for rollback: %w", err)
	}
	defer func() {
		if unlockErr := unlock(); unlockErr != nil {
			c.logger.WarnContext(ctx, "projection organization unlock failed after rollback", "org_id", contextfabric.SanitizeLogAttr(orgID), "failure_class", contextfabric.SanitizeLogAttr(classifyOutcomeError(unlockErr)))
		}
	}()

	row, found, err := c.lifecycle.Get(ctx, orgID)
	if err != nil {
		return fmt.Errorf("projectionrun: read graph lifecycle row: %w", err)
	}
	if !found || row.Status != contextfabric.LifecycleStatusGrace {
		return fmt.Errorf("%w: organization is not currently in a rollback-eligible grace window", contextfabric.ErrLifecycleTransitionRefused)
	}
	if row.GraceEpoch == nil {
		return fmt.Errorf("%w: the grace window retains no epoch to roll back to", contextfabric.ErrLifecycleTransitionRefused)
	}
	// Rollback re-activates the epoch the flip retained. That epoch was
	// built by whatever binary ran then; if it recorded a source version
	// other than this binary's, restoring it serves data projected under
	// retired producer logic (CHAOS-7242 r2: a pre-fix epoch that admits a
	// restricted principal the current epoch denies).
	if _, err := c.guardEpochActivation(ctx, orgID, contextfabric.LifecycleTransitionRollback, row.ActiveEpoch, *row.GraceEpoch); err != nil {
		return fmt.Errorf("projectionrun: rollback: %w", err)
	}
	rolled, err := c.lifecycle.Rollback(ctx, orgID, row.ActiveEpoch, c.now())
	if err != nil {
		return fmt.Errorf("projectionrun: rollback: %w", err)
	}
	c.logger.WarnContext(ctx, "context_fabric: graph epoch rollback", "org_id", contextfabric.SanitizeLogAttr(orgID), "from_epoch", row.ActiveEpoch, "to_epoch", rolled.ActiveEpoch)
	c.invalidateEpochResolution(ctx, orgID, contextfabric.LifecycleTransitionRollback)
	if c.reuseInvalidator != nil {
		if invalidateErr := c.reuseInvalidator.InvalidateOrganizationReuse(ctx, orgID); invalidateErr != nil {
			c.logger.WarnContext(ctx, "invalidate answer reuse after rollback failed", "org_id", contextfabric.SanitizeLogAttr(orgID), "failure_class", contextfabric.SanitizeLogAttr(classifyOutcomeError(invalidateErr)))
		}
	}
	return nil
}

// beginLifecycleBuild is the CHAOS-3898 S2a-2 replacement for performRebuild's
// purge-then-reset sequence (design brief item 8's MANDATORY conversion): it
// durably opens a build-aside epoch (BeginBuild) and returns immediately --
// matching performRebuild's OWN fast-return contract exactly (Rebuild's own
// doc comment: "the next serve tick replays a full snapshot from scratch").
// This call never itself projects anything or touches the backend; the
// actual replay happens over subsequent ticks, driven by runOrgLifecycle's
// build branch (runBuildTick) below.
//
// Idempotent the same way performRebuild is: BeginBuild refuses
// (ErrLifecycleTransitionRefused) when a build or grace window is already
// open for this organization, which is treated as "already in progress"
// rather than an error -- an operator re-running `rebuild --org` while a
// prior rebuild is still replaying must not fail loudly for doing the
// obviously safe thing.
//
// Returns opened=true only when THIS call actually transitioned the row
// serving->building (CHAOS-4208): a caller (recoverFromDivergenceLifecycle)
// must be able to tell that apart from every other reason BeginBuild can
// return a nil error -- a build genuinely already in progress, OR the row
// being refused for an entirely different, non-error reason such as a
// post-flip grace window, which BeginBuild's own SQL predicate (WHERE
// status = 'serving') refuses identically to "already building" but which
// is NOT "already in progress": nothing will start replaying, and a caller
// that can't tell the difference ends up logging that it did (the
// self-contradicting "opened a build-aside epoch" WARN this ticket fixes).
func (c *Coordinator) beginLifecycleBuild(ctx context.Context, orgID string) (opened bool, err error) {
	_, err = c.lifecycle.BeginBuild(ctx, orgID, c.sourceNames, c.now())
	if err == nil {
		c.logger.InfoContext(ctx, "context_fabric: build-aside epoch opened; replay will proceed over subsequent ticks", "org_id", contextfabric.SanitizeLogAttr(orgID))
		c.buildStarted.Store(orgID, c.now())
		c.invalidateEpochResolution(ctx, orgID, contextfabric.LifecycleTransitionBeginBuild)
		return true, nil
	}
	if !errors.Is(err, contextfabric.ErrLifecycleTransitionRefused) {
		return false, fmt.Errorf("projectionrun: begin build-aside epoch: %w", err)
	}
	// Refused. Re-read to report WHY, distinguishing "a build is already
	// open" (routine, matches this call's own intent) from any other
	// observed status (e.g. grace) that refuses BeginBuild for a reason
	// that has nothing to do with a build already running. A re-read
	// FAILURE (a transient dependency error, context cancellation) must
	// propagate as an error, never default to "serving" and report success
	// -- CHAOS-4208 round-2: silently treating "I don't know the current
	// state" as a benign, already-handled refusal let an operator's Rebuild
	// call report nil and let automatic recovery clear its backoff as
	// though nothing were wrong.
	row, found, getErr := c.lifecycle.Get(ctx, orgID)
	if getErr != nil {
		return false, fmt.Errorf("projectionrun: begin build-aside epoch: re-read lifecycle row after CAS refusal: %w", getErr)
	}
	if found && row.Status == contextfabric.LifecycleStatusBuilding {
		c.logger.InfoContext(ctx, "context_fabric: build-aside epoch already open for this organization; not restarting", "org_id", contextfabric.SanitizeLogAttr(orgID))
		return false, nil
	}
	status := contextfabric.LifecycleStatusServing
	if found {
		status = row.Status
	}
	c.logger.InfoContext(ctx, "context_fabric: cannot open a build-aside epoch right now; organization is not in a rebuildable state",
		"org_id", contextfabric.SanitizeLogAttr(orgID), "observed_status", contextfabric.SanitizeLogAttr(string(status)))
	return false, nil
}

// invalidateEpochResolution notifies a wired EpochResolverInvalidator that
// a lifecycle transition just committed for orgID (CHAOS-4208's fix for
// the missing "flip/rollback call this as a courtesy" wiring
// EpochResolverInvalidator's own doc comment describes). Nil-safe --
// EpochResolverInvalidator is optional, matching every other invalidator
// field on Config (e.g. ReuseInvalidator).
func (c *Coordinator) invalidateEpochResolution(ctx context.Context, orgID string, transition contextfabric.LifecycleTransition) {
	if c.epochInvalidator == nil {
		return
	}
	c.epochInvalidator.Invalidate(orgID)
	if c.lifecycleTelem != nil {
		c.lifecycleTelem.RecordEpochResolverInvalidation(ctx, orgID, transition)
	}
}

// guardEpochActivation is the ONE activation guard (CHAOS-7283). Both
// lifecycle transitions that move the active epoch -- Flip (runBuildTick)
// and Rollback -- call it, under the organization lock, immediately before
// the CAS that would activate candidateEpoch. It refuses unless every
// checkpoint row the candidate epoch holds recorded the SAME version the
// running binary's source of that exact name reports now. Fail closed
// throughout: anything the guard cannot prove current is refused.
//
// The rows are the epoch's own record of who wrote into it, read as stored
// (ProjectionCheckpointLister): no source name or version is normalized, so
// a row cannot hide behind a padded name and two different producer
// identities cannot compare equal after trimming. A configured source with
// no row never wrote into the epoch. For each row:
//
//   - recorded "": the source never claimed a version there, so it wrote
//     nothing (RunOnce claims the version BEFORE any apply, and a reset
//     clears both together). Allowed -- the same "empty is unclaimed" rule
//     RunOnce applies.
//   - no configured source has the row's exact name: refused
//     (source_not_configured).
//   - the source reports no current version (blank after trimming, or no
//     contextfabric.ProjectionSourceVersion capability): refused
//     (source_version_unknown). NewCoordinator warns at startup.
//   - recorded != current, compared byte for byte: refused
//     (source_version_mismatch). Not only "older": a version string is an
//     opaque producer identity, the same rule ProjectionWorker.RunOnce
//     applies to a batch.
//
// The rows cannot be read: refused (checkpoint_unreadable); the error is NOT
// ErrLifecycleTransitionRefused, so the next attempt re-reads. A read the
// caller's own context ended is truncation and claims no refusal. The view
// cannot list rows at all: refused (checkpoint_sources_unlistable), a wiring
// defect.
//
// A version refusal returns ErrLifecycleTransitionRefused wrapping
// ErrEpochSourceVersionStale. Every refusal is logged at Warn and emitted as
// cf_epoch_activation_refused with every input of the decision, and the
// refusals are returned so a flip can place the organization in the tick
// summary bucket that names why.
func (c *Coordinator) guardEpochActivation(ctx context.Context, orgID string, transition contextfabric.LifecycleTransition, activeEpoch, candidateEpoch int64) ([]contextfabric.EpochActivationRefusal, error) {
	base := contextfabric.EpochActivationRefusal{OrgID: orgID, Transition: transition, ActiveEpoch: activeEpoch, CandidateEpoch: candidateEpoch}
	var refusals []contextfabric.EpochActivationRefusal
	var readErr error
	var rows []contextfabric.ProjectionCheckpoint
	if lister, ok := c.checkpointsForEpoch(candidateEpoch).(contextfabric.ProjectionCheckpointLister); !ok {
		refusal := base
		refusal.Reason = contextfabric.EpochActivationRefusedSourcesUnlistable
		refusals = append(refusals, refusal)
	} else if listed, err := lister.ListProjectionCheckpoints(ctx, orgID); err != nil {
		if ctx.Err() != nil {
			// The read failed because the caller's context ended (a tick
			// cut short, a shutdown): truncation, not a verdict about the
			// epoch. Nothing activates, and no refusal is claimed.
			return nil, fmt.Errorf("projectionrun: epoch activation guard: %w", ctx.Err())
		}
		refusal := base
		refusal.Reason = contextfabric.EpochActivationRefusedCheckpointUnreadable
		refusals = append(refusals, refusal)
		readErr = err
	} else {
		rows = listed
	}
	for _, row := range rows {
		if row.SourceVersion == "" {
			continue
		}
		refusal := base
		refusal.Source, refusal.RecordedSourceVersion = row.Source, row.SourceVersion
		projectionSource, configured := c.sources[row.Source]
		if !configured {
			refusal.Reason = contextfabric.EpochActivationRefusedSourceNotConfigured
			refusals = append(refusals, refusal)
			continue
		}
		current := currentSourceVersion(projectionSource)
		switch {
		case strings.TrimSpace(current) == "":
			refusal.Reason = contextfabric.EpochActivationRefusedSourceVersionUnknown
			refusals = append(refusals, refusal)
		case row.SourceVersion != current:
			refusal.Reason = contextfabric.EpochActivationRefusedSourceVersion
			refusal.CurrentSourceVersion = current
			refusals = append(refusals, refusal)
		}
	}
	if len(refusals) == 0 {
		c.logger.DebugContext(ctx, "context_fabric: epoch activation guard passed",
			"org_id", contextfabric.SanitizeLogAttr(orgID), "transition", contextfabric.SanitizeLogAttr(string(transition)),
			"active_epoch", activeEpoch, "candidate_epoch", candidateEpoch, "checkpoint_rows", len(rows))
		return nil, nil
	}
	stale, unlistable := 0, false
	for _, refusal := range refusals {
		switch refusal.Reason {
		case contextfabric.EpochActivationRefusedCheckpointUnreadable:
		case contextfabric.EpochActivationRefusedSourcesUnlistable:
			unlistable = true
		default:
			stale++
		}
		c.logger.WarnContext(ctx, "context_fabric: graph epoch activation refused; the candidate epoch cannot be proven to hold only data recorded under this binary's source versions -- rebuild the organization, or fix the checkpoint read",
			"org_id", contextfabric.SanitizeLogAttr(orgID), "transition", contextfabric.SanitizeLogAttr(string(refusal.Transition)),
			"active_epoch", refusal.ActiveEpoch, "candidate_epoch", refusal.CandidateEpoch,
			"source", contextfabric.SanitizeLogAttr(refusal.Source), "reason", contextfabric.SanitizeLogAttr(string(refusal.Reason)),
			"recorded_source_version", contextfabric.SanitizeLogAttr(refusal.RecordedSourceVersion),
			"current_source_version", contextfabric.SanitizeLogAttr(refusal.CurrentSourceVersion))
		if c.lifecycleTelem != nil {
			c.lifecycleTelem.RecordEpochActivationRefused(ctx, refusal)
		}
	}
	switch {
	case stale > 0:
		return refusals, fmt.Errorf("%w: %w: %d source(s) of epoch %d", contextfabric.ErrLifecycleTransitionRefused, contextfabric.ErrEpochSourceVersionStale, stale, candidateEpoch)
	case unlistable:
		return refusals, fmt.Errorf("%w: epoch %d checkpoints cannot be listed", contextfabric.ErrLifecycleTransitionRefused, candidateEpoch)
	default:
		return refusals, fmt.Errorf("projectionrun: epoch activation guard could not read epoch %d checkpoints: %w", candidateEpoch, readErr)
	}
}

// epochCheckpointSourcesName names, on the tick summary, a refusal about the
// candidate epoch's checkpoint rows as a whole rather than one source.
const epochCheckpointSourcesName = "epoch_checkpoint_sources"

// checkpointsForEpoch is the checkpoint view that holds epoch's recorded
// source versions: Config.Checkpoints for epoch 0 (the legacy row set, the
// same convention runOrgLifecycle and resolveOrgCheckpoints use), the
// epoch-scoped view otherwise.
func (c *Coordinator) checkpointsForEpoch(epoch int64) contextfabric.ProjectionCheckpointStore {
	if epoch == 0 || c.epochCheckpoints == nil {
		return c.checkpoints
	}
	return c.epochCheckpoints(epoch)
}

// performRebuild is the crash-resumable rebuild sequence, callable either as
// an explicit Rebuild or as runOrg's automatic resume of a rebuild a prior
// crash interrupted. Every step is idempotent (BeginRebuild, PurgeOrganization
// per ADR 0007, and a checkpoint reset that's a no-op when already ""), so
// re-running the whole sequence from scratch is always safe regardless of
// which step a previous attempt actually reached. The caller must already
// hold both the in-process mutex and the OrgLocker for orgID.
//
// Order matters for the CHAOS-3753 codex finding C2 invariant (no code path
// may run incremental projection against a purged-but-not-reset graph): the
// marker is durably persisted BEFORE the purge, so a crash at any point
// after that leaves it in place; runOrg refuses ordinary ticks and instead
// resumes this exact sequence while the marker is present. It is cleared
// only after every checkpoint is confirmed reset.
func (c *Coordinator) performRebuild(ctx context.Context, orgID string) error {
	if err := c.rebuildMarkers.BeginRebuild(ctx, orgID); err != nil {
		return fmt.Errorf("projectionrun: mark rebuild in progress: %w", err)
	}
	if err := c.backend.PurgeOrganization(ctx, orgID); err != nil {
		return fmt.Errorf("projectionrun: purge organization: %w", err)
	}
	if err := c.resetAllCheckpoints(ctx, orgID); err != nil {
		return err
	}
	// CHAOS-3782, AC-3782-4 (Codex round-1 F5): invalidate answer reuse
	// for this organization BEFORE clearing the rebuild marker, and treat
	// a failure here as a rebuild failure (the marker stays set, so the
	// NEXT tick's crash-resume path -- runOrg's IsRebuildInProgress check
	// -- reruns this entire idempotent sequence, including this call,
	// until it succeeds).
	//
	// This order matters. The prior order (invalidate AFTER
	// CompleteRebuild, best-effort/log-and-continue on failure) had a
	// silent crash window: a crash or a failure between clearing the
	// marker and recording the invalidation left the marker gone --
	// runOrg would then see IsRebuildInProgress == false and never retry
	// -- with AC-3782-4's guarantee permanently unmet for that
	// organization and nothing surfacing it beyond a log line (D15's
	// watermark/window bounds are the OTHER, independent safety net, not
	// a substitute for this one actually firing). Invalidate-then-complete
	// closes that window: InvalidateOrganizationReuse is idempotent (its
	// ON CONFLICT clause only ever moves invalidated_at forward), so a
	// crash between the two steps, or a resumed retry after a transient
	// failure, safely re-invalidates rather than skipping it.
	if c.reuseInvalidator != nil {
		if err := c.reuseInvalidator.InvalidateOrganizationReuse(ctx, orgID); err != nil {
			return fmt.Errorf("projectionrun: invalidate answer reuse: %w", err)
		}
	}
	if err := c.rebuildMarkers.CompleteRebuild(ctx, orgID); err != nil {
		return fmt.Errorf("projectionrun: clear rebuild marker: %w", err)
	}
	c.logger.InfoContext(ctx, "projection checkpoints reset", "org_id", contextfabric.SanitizeLogAttr(orgID), "sources", len(c.sourceNames))
	c.logger.InfoContext(ctx, "projection organization rebuilt", "org_id", contextfabric.SanitizeLogAttr(orgID))
	return nil
}

func (c *Coordinator) resetAllCheckpoints(ctx context.Context, orgID string) error {
	var resetErrs []error
	for _, source := range c.sourceNames {
		current, err := c.checkpoints.LoadProjectionCheckpoint(ctx, orgID, source)
		if err != nil {
			resetErrs = append(resetErrs, fmt.Errorf("load checkpoint for %s: %w", source, err))
			continue
		}
		// CHAOS-3779 codex round-4 M2: Cursor == "" alone no longer means
		// "nothing to reset" -- the H2-residual claim mechanism
		// (ProjectionWorker.RunOnce, internal/contextfabric/projector.go)
		// can durably persist a checkpoint with Cursor == "" but a
		// non-empty SourceVersion (zero progress claimed under a version
		// that then failed to apply). Skipping that checkpoint here would
		// leave the claimed SourceVersion in place forever: the very
		// mismatch guard the claim exists to protect would then refuse
		// EVERY future batch for this organization, including the ones
		// this rebuild is supposed to unblock -- a permanent wedge, not
		// merely a missed reset. Only skip when BOTH fields are already
		// empty; that is the sole state that is genuinely "never
		// projected, or already reset."
		if current.Cursor == "" && current.SourceVersion == "" {
			continue
		}
		// A reset applies nothing, so it must not resolve an owed rebuild:
		// only the batch applied under the new version does.
		reset := contextfabric.ProjectionCheckpoint{OrgID: orgID, Source: source, UpdatedAt: c.now().UTC(), RebuildOwed: current.RebuildOwed}
		if err := c.checkpoints.CompareAndSwapProjectionCheckpoint(ctx, current, reset); err != nil {
			resetErrs = append(resetErrs, fmt.Errorf("reset checkpoint for %s: %w", source, err))
		}
	}
	if len(resetErrs) > 0 {
		return errors.Join(resetErrs...)
	}
	return nil
}

// Run schedules ticks on PollInterval until ctx is canceled. It never
// returns early because of a single organization's or source's failure.
func (c *Coordinator) Run(ctx context.Context) error {
	return c.RunTraced(ctx, nil)
}

// TickSpanName names the span RunTraced opens around each tick.
const TickSpanName = "projection tick"

// RunTraced is Run with one span per tick on tracer, so every line a tick
// logs carries that tick's trace ID. A nil tracer traces nothing.
func (c *Coordinator) RunTraced(ctx context.Context, tracer trace.Tracer) error {
	ticker := time.NewTicker(c.poll)
	defer ticker.Stop()
	// Count checks outlive the tick that started them, so a slow one holds no
	// poll; shutdown still waits for each to end.
	checks := c.newGraphCountChecks()
	defer checks.wg.Wait()
	for {
		c.tickTraced(ctx, tracer, checks)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

// tickTraced runs one Tick, inside a span on tracer when tracer is set.
func (c *Coordinator) tickTraced(ctx context.Context, tracer trace.Tracer, checks *graphCountChecks) {
	if tracer == nil {
		c.tick(ctx, checks)
		return
	}
	tickCtx, span := tracer.Start(ctx, TickSpanName, trace.WithSpanKind(trace.SpanKindInternal))
	defer span.End()
	c.tick(tickCtx, checks)
}

// tickFreshnessStats is the CHAOS-3887 (H12) fleet aggregate: one Tick's
// per-organization freshness classification, so "how many organizations are
// pending a rebuild" is a single logged number instead of a grep across
// every replica's per-pair lines. Counters, never IDs -- content-safe.
//
// Classification is per ORGANIZATION, not per (org, source) pair: an
// organization counts as rebuildRequired if ANY of its configured sources'
// freshness check found checkpoint_source_version != current_source_version
// this tick. ok means every pair that was actually evaluated this tick came
// back fresh. backoff means no pair was evaluated at all this tick (the
// organization's lock was busy, a rebuild was in progress, or every source
// is presently in its per-pair failure backoff window) -- distinct from ok
// because "fresh" is not something this tick observed for it.
type tickFreshnessStats struct {
	orgsOK              int64
	orgsRebuildRequired int64
	orgsBackoff         int64
	// orgsSourceFailed counts organizations for which at least one
	// configured source failed every attempt it made this tick. It is a
	// bucket of its own rather than a flavour of ok, because the line this
	// summary IS reported orgs_ok:1, orgs_rebuild_required:0 every 15
	// seconds through an outage in which one required source failed on
	// every single tick: runPair discarded the pair's error and reported
	// "evaluated, not stale", and one healthy sibling source was enough to
	// carry the whole organization to ok.
	orgsSourceFailed int64
	// orgsUnevaluated counts organizations this tick did NOT reach a
	// classification for: never dispatched because the tick was already
	// cancelled, or dispatched and cut short mid-drain by cancellation.
	//
	// It exists because cancellation is deliberately NOT a source failure,
	// and that correct decision produced an incorrect line: a mid-drain
	// cancellation reached the ordinary switch and recorded orgs_ok:1 on a
	// tick that had not finished, while the cancellation warning sat below
	// Info. An organization the tick did not finish evaluating must never
	// count as healthy.
	orgsUnevaluated int64
	// purgeFenced counts organizations this tick skipped because a purge
	// marker is present or unreadable; purgeFencedHashes names them. They
	// are also counted in the backoff bucket so the bucket identity holds.
	purgeFenced       int64
	purgeFencedHashes []string
	// sourcesEvaluated/sourcesFailed count (org, source) PAIRS across the
	// whole tick, and failedSources names the distinct sources behind
	// sourcesFailed -- a count alone cannot tell an operator whether the
	// source that is down is the one their question depends on. Guarded by
	// mu rather than atomics because the name set is not a counter; Tick
	// dispatches organizations concurrently.
	mu               sync.Mutex
	sourcesEvaluated int64
	sourcesFailed    int64
	failedSources    []string
	// sourcesWithheld/withheldSources are the third state, and the reason
	// the two above are not enough. A pair that is not due did not run this
	// tick, and by construction the only thing that makes a pair not due is
	// its own failure backoff (recordBackoff sets nextAttempt on error and
	// clears it on success), so "did not run" here always means "is still
	// failing, quietly". Counting it as neither success nor failure is what
	// kept the outage silent from the SECOND tick onward: tick one
	// disclosed the failure, the failing pair then backed off, and every
	// later tick reported a healthy sibling and nothing else.
	//
	// A source that ran and legitimately found nothing is NOT here -- it is
	// a success, counted in sourcesEvaluated. A successful empty population
	// is a real answer and must never be reported as a gap.
	sourcesWithheld int64
	withheldSources []string
	// buildSourcesFailed/buildFailedSources are the same disclosure for the
	// BUILD phase, kept as their own counters beside the shared ones so a
	// reader can tell a steady-state outage from one during a graph build --
	// the operator response differs -- while the shared sources_failed still
	// answers "is any required source down" in one number.
	// pairFailures/pairFailed disclose a failure of the PAIR that the SOURCE
	// did not cause: a checkpoint load, a CAS, the backend apply, argument
	// validation. They are separate from sourcesFailed because naming a
	// source for them pages whoever owns that dependency about a fault in
	// ours. Names carry "source:stage" so the reader knows which pair and
	// which step, without the source appearing in failed_sources.
	pairFailures       int64
	pairFailed         []string
	buildSourcesFailed int64
	buildFailedSources []string
	// orgsDivergenceRecovered (CHAOS-3882) counts organizations for which
	// THIS tick detected checkpoint-vs-store divergence and drove an
	// automatic recovery (successful or not) -- distinct from
	// orgsRebuildRequired, which is CHAOS-3887's "an operator must run
	// `acr-projector rebuild --org`" signal. This one means the opposite:
	// no operator action was needed, the coordinator already acted.
	orgsPairFailed          int64
	orgsDivergenceRecovered int64
	// orgsTruncated counts organizations whose evaluation was cut short by
	// the tick's own cancellation. It is NOT a bucket and is deliberately
	// outside the bucket identity: an organization can be truncated AND
	// have established a fact worth publishing (a required source that
	// failed before the cancellation arrived), in which case its bucket is
	// that fact and this counter is what still says the tick did not finish.
	//
	// Without it, tick_complete -- derived from orgs_unevaluated -- would
	// read TRUE for a tick cancelled mid-flight as soon as an established
	// failure outranked truncation, and "cancelled while the source was
	// already down" would be indistinguishable on the line from "ran to
	// completion with the source down".
	orgsTruncated int64
	// orgsStale counts organizations whose freshness check found a
	// producer-identity drift pending rebuild, whatever bucket they ended in.
	//
	// It exists because the ladder puts ESTABLISHED FAILURES above the stale
	// reading, so an organization that is both stale and has a failing
	// required source is bucketed source_failed -- correct, and it would
	// otherwise have taken pending_rebuild_orgs_total down with it, hiding
	// from an operator that a rebuild is owed. A bucket is one per
	// organization; a FACT about that organization is counted on its own.
	// Same shape and same reason as orgsTruncated.
	orgsStale int64
	// orgsBuildRefusedCapped counts organizations whose divergence recovery
	// was withheld this tick by the refused build cap. A fact beside the
	// buckets, outside the bucket identity.
	orgsBuildRefusedCapped int64
	// orgsWindowBehind is the window_behind bucket: a source's re-read of the
	// trailing window has been open for longer than the lateness the window
	// absorbs, so a row that landed behind the frontier can be unprojected
	// for longer than the source promises. A source that stops at its
	// per-call bound reports nothing available, exactly as a caught-up source
	// does; without this bucket such an organization reads ok on every tick.
	orgsWindowBehind int64
	// orgsWindowPassOpen counts organizations that ended the tick with such a
	// re-read open, overdue or not. A fact beside the buckets, outside the
	// bucket identity: an open pass inside its bound is the ordinary state of
	// an organization whose window holds more rows than one tick walks.
	orgsWindowPassOpen int64
	// orgsCatchingUp is the catching_up bucket: a source of the organization
	// ended the tick with work left (endedWithWorkLeft). The tick did not read
	// everything there was to read, so the organization is not ok and the
	// tick is not complete, however healthy every attempt was.
	orgsCatchingUp int64
	// catchingUpSources names the sources behind it; sourcesCatchingUp counts
	// the (org, source) pairs; catchUpLagMax is the largest distance between
	// such a pair's cursor and now, in seconds, and catchUpLagKnown says
	// one of them could place its cursor. Guarded by mu.
	sourcesCatchingUp int64
	catchingUpSources []string
	catchUpLagMax     int64
	catchUpLagKnown   bool
	// sourcesRebuildRequired counts the (org, source) pairs that owe a
	// rebuild this tick (a version refusal not yet cleared, or a stale
	// watermark), and rebuildRequiredSources names them. Guarded by mu.
	sourcesRebuildRequired int64
	rebuildRequiredSources []string
}

func (s *tickFreshnessStats) recordOK()              { atomic.AddInt64(&s.orgsOK, 1) }
func (s *tickFreshnessStats) recordRebuildRequired() { atomic.AddInt64(&s.orgsRebuildRequired, 1) }
func (s *tickFreshnessStats) recordBuildRefusedCapped() {
	atomic.AddInt64(&s.orgsBuildRefusedCapped, 1)
}
func (s *tickFreshnessStats) recordBackoff()         { atomic.AddInt64(&s.orgsBackoff, 1) }
func (s *tickFreshnessStats) recordSourceFailedOrg() { atomic.AddInt64(&s.orgsSourceFailed, 1) }
func (s *tickFreshnessStats) recordPairFailedOrg()   { atomic.AddInt64(&s.orgsPairFailed, 1) }
func (s *tickFreshnessStats) recordWindowBehind()    { atomic.AddInt64(&s.orgsWindowBehind, 1) }
func (s *tickFreshnessStats) recordCatchingUp()      { atomic.AddInt64(&s.orgsCatchingUp, 1) }

// recordPairCatchingUp notes one (org, source) pair that ended the tick with
// work left. lagSeconds is negative when the source could not place its
// cursor.
func (s *tickFreshnessStats) recordPairCatchingUp(source string, lagSeconds int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sourcesCatchingUp++
	s.catchingUpSources = appendDistinctSourceName(s.catchingUpSources, source)
	if lagSeconds < 0 {
		return
	}
	s.catchUpLagKnown = true
	if lagSeconds > s.catchUpLagMax {
		s.catchUpLagMax = lagSeconds
	}
}

// recordPairRebuildRequired notes one (org, source) pair that owes a rebuild.
func (s *tickFreshnessStats) recordPairRebuildRequired(source string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sourcesRebuildRequired++
	s.rebuildRequiredSources = appendDistinctSourceName(s.rebuildRequiredSources, source)
}

func (s *tickFreshnessStats) snapshotRebuildRequired() (pairs int64, names []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	names = make([]string, len(s.rebuildRequiredSources))
	copy(names, s.rebuildRequiredSources)
	return s.sourcesRebuildRequired, names
}

// snapshotCatchUp returns the catch-up fields of the summary line. The lag is
// -1 when pairs are catching up and none could place its cursor: an unknown
// lag must not read as zero, and a known lag of zero must not read as unknown.
func (s *tickFreshnessStats) snapshotCatchUp() (pairs int64, names []string, lagMax int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	names = make([]string, len(s.catchingUpSources))
	copy(names, s.catchingUpSources)
	lagMax = s.catchUpLagMax
	if s.sourcesCatchingUp > 0 && !s.catchUpLagKnown {
		lagMax = -1
	}
	return s.sourcesCatchingUp, names, lagMax
}

// orgOutcome is the CLOSED vocabulary of per-organization freshness buckets.
// An organization sits in exactly one, which is what makes the buckets sum to
// orgs_configured on the summary line.
type orgOutcome string

const (
	orgOutcomeOK              orgOutcome = "ok"
	orgOutcomeRebuildRequired orgOutcome = "rebuild_required"
	orgOutcomeBackoff         orgOutcome = "backoff"
	orgOutcomeSourceFailed    orgOutcome = "source_failed"
	orgOutcomePairFailed      orgOutcome = "pair_failed"
	orgOutcomeUnevaluated     orgOutcome = "unevaluated"
	orgOutcomeWindowBehind    orgOutcome = "window_behind"
	orgOutcomeCatchingUp      orgOutcome = "catching_up"
)

// orgSignals is what one per-organization path OBSERVED. It carries no
// decision: orgOutcomeOf owns the precedence ladder, and the paths only fill
// this in.
type orgSignals struct {
	// evaluated: this organization was actually looked at this tick.
	evaluated bool
	// stale: a producer-identity drift pending rebuild was found.
	stale bool
	// sourceFailed: a configured source failed an attempt, or is withheld
	// by the failure backoff its own previous failure set. The second half
	// is what keeps the disclosure alive past tick one -- a failing pair is
	// not due on the next tick, so a signal that fired only while the
	// source was RUNNING went quiet with the source still broken.
	sourceFailed bool
	// pairBroke: something that is NOT the source failed -- a checkpoint
	// load, a CAS, the backend apply. Its own bucket, so the bucket and
	// pair_failed beside it answer the same question.
	pairBroke bool
	// truncated: the tick's own cancellation reached this organization.
	// Filled in by orgScope.finish() at commit time, never by a path -- a
	// cancellation can arrive after the last thing a path observed (the
	// deferred organization unlock is one), so reading it any earlier
	// would answer a question about the wrong moment.
	truncated bool
	// windowOpen: a source ended this tick with its trailing-window re-read
	// open. windowBehind: that re-read is older than its bound
	// (contextfabric.ProjectionWindowPass.Overdue).
	windowOpen, windowBehind bool
	// catchingUp: a source ended this tick with work left (runPair's
	// workLeft).
	catchingUp bool
	// healthy names the bucket for "evaluated, and nothing was wrong".
	// Steady state is ok. A build in progress is backoff, because "still
	// building" is not a claim of health and never was one.
	healthy orgOutcome
}

// orgOutcomeOf is the ONE place a per-organization bucket is decided, for all
// three paths.
//
// It exists because the decision used to be carried by hand in
// runOrgLegacy, runOrgLifecycle and runBuildTick. That shape lost sourceFailed
// once and cost three review findings after it, the latest being that the
// build copy fed its failures into the per-source counters but could only ever
// override the bucket for pairBroke -- so a required source failing through a
// live build reported orgs_backoff:1 orgs_source_failed:0 on every tick, the
// bucket contradicting the counter printed beside it. Patching that copy would
// have left three copies to drift again; there is now one, and the build path
// reaches the source bucket through the same ladder as the other two.
//
// PRECEDENCE, and the reasoning for each step, because the order is the whole
// content of this function:
//
//  1. ESTABLISHED FACTS FIRST -- sourceFailed, then pairBroke. A source that
//     failed, failed; a checkpoint store that refused, refused. Neither is
//     un-observed by the tick dying afterwards. This is the pair-level rule
//     recordPairFailure already obeys, applied at organization granularity:
//     truncation suppresses claims of HEALTH, never facts already in hand.
//     A required source down and unnamed is this ticket's own defect, and
//     letting a late cancellation swallow the bucket would reintroduce it one
//     level up.
//
//  2. TRUNCATION NEXT. A tick cut short established nothing else about this
//     organization, and unevaluated is the honest bucket for that.
//
//  3. READINGS LAST -- backoff, then stale. Both are claims about a tick that
//     FINISHED LOOKING: "not due" and "the producer identity has drifted" are
//     answers, and a cancelled evaluation has no answer to give. Truncation
//     therefore outranks both, or a cancelled build would land in backoff,
//     which an operator reads as "building, nothing wrong".
//
// source_failed sits above pair_failed, and both above the rest, so the bucket
// can never disagree with the per-source disclosure printed beside it.
func orgOutcomeOf(signals orgSignals) orgOutcome {
	switch {
	case signals.sourceFailed:
		return orgOutcomeSourceFailed
	case signals.pairBroke:
		return orgOutcomePairFailed
	case signals.truncated:
		return orgOutcomeUnevaluated
	case !signals.evaluated:
		return orgOutcomeBackoff
	case signals.stale:
		return orgOutcomeRebuildRequired
	case signals.catchingUp:
		return orgOutcomeCatchingUp
	case signals.windowBehind:
		return orgOutcomeWindowBehind
	default:
		return signals.healthy
	}
}

// recorderFor maps the closed vocabulary onto this tick's counters as an
// ALLOW-LIST naming every member -- never a switch with a default arm, which
// would silently admit a member added later, and the zero value with it.
//
// A member with no recorder returns nil, and orgScope.finish() counts a nil
// bucket as unevaluated: visible on the line as an organization that reached
// no verdict, rather than silently joining a bucket it does not belong to.
// TestEveryOrgOutcomeHasARecorder asserts the map is total.
func (s *tickFreshnessStats) recorderFor(outcome orgOutcome) func() {
	switch outcome {
	case orgOutcomeOK:
		return s.recordOK
	case orgOutcomeRebuildRequired:
		return s.recordRebuildRequired
	case orgOutcomeBackoff:
		return s.recordBackoff
	case orgOutcomeSourceFailed:
		return s.recordSourceFailedOrg
	case orgOutcomePairFailed:
		return s.recordPairFailedOrg
	case orgOutcomeUnevaluated:
		return s.recordUnevaluated
	case orgOutcomeWindowBehind:
		return s.recordWindowBehind
	case orgOutcomeCatchingUp:
		return s.recordCatchingUp
	}
	return nil
}

// recordPairFailure discloses a failure of the PAIR that the source did not
// cause. The source is deliberately NOT added to failedSources: a checkpoint
// store that is down must not page whoever owns the source. The name carries
// "source:stage" so a reader still knows which pair and which step broke.
//
// It takes no truncated flag, and that absence is the fix, not an omission.
// This recorder used to return early on a truncated tick, discarding a failure
// pairOutcomeOf had ALREADY classified as named -- the same defect confirm6
// caught in the source counters, reintroduced here. recordPair's own doc
// comment states the rule it broke: truncation suppresses claims of HEALTH,
// readings the tick never finished taking, and never a fact already
// established. A dependency going down and a process being drained happen
// together during exactly one event -- a shutdown -- which is when an operator
// most needs to tell them apart.
//
// The guard was also redundant once markPair's identity check could actually
// run: a bare propagated cancellation classifies as TRUNCATION, so
// pairOutcomeOf reports no pair failure and this recorder is never reached for
// it. Everything that does reach it is a real failure with a stage. That
// coupling is why these are one change and not two.
func (s *tickFreshnessStats) recordPairFailure(source string, stage contextfabric.PairStage) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pairFailures++
	s.pairFailed = appendDistinctSourceName(s.pairFailed, source+":"+string(stage))
}

// snapshotPairFailures returns the pair-failure count and names for the log
// line. Names are non-nil so an empty set logs [] and never null.
func (s *tickFreshnessStats) snapshotPairFailures() (count int64, names []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	names = make([]string, len(s.pairFailed))
	copy(names, s.pairFailed)
	return s.pairFailures, names
}
func (s *tickFreshnessStats) recordPurgeFenced(orgHash string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.purgeFenced++
	s.purgeFencedHashes = append(s.purgeFencedHashes, orgHash)
}

func (s *tickFreshnessStats) snapshotPurgeFenced() (int64, []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.purgeFenced, append([]string(nil), s.purgeFencedHashes...)
}

func (s *tickFreshnessStats) recordUnevaluated() { atomic.AddInt64(&s.orgsUnevaluated, 1) }

// orgScope is one organization's evaluation, and the ONLY way a bucket is
// ever recorded for it. Installed once per organization with a deferred
// finish(), it makes "exactly one bucket per organization" true by
// construction rather than by every exit remembering to do its bookkeeping.
//
// It exists because the same defect was found at FOUR exits across three
// review rounds -- the classification switch, the per-source loop's early
// return, the organization-lock error path, and the lifecycle-build path.
// Each fix was a patch at one more site, and each time a reviewer found
// another. The bug was never any individual exit: it was that every exit had
// to remember, and the ones that forgot published a confident wrong answer.
//
// A per-site check (the earlier form of this) closed the cancellation half
// only. It could not catch an exit that recorded NO bucket on a path that was
// not cancelled, nor one that recorded TWO. The finalizer catches both,
// because it -- not the call site -- decides what is committed.
type orgScope struct {
	stats  *tickFreshnessStats
	parent context.Context
	bucket func()
	// signals is set by the three classified paths instead of a bucket, so
	// the LADDER runs at finish() with the truncation this scope observed --
	// including a cancellation that arrived after the path's own last
	// observation, such as the deferred organization unlock.
	signals   *orgSignals
	truncated bool
	// refusedCapped: the refused build cap withheld recovery this tick. A
	// fact beside the bucket, committed by finish().
	refusedCapped bool
}

// beginOrg opens one organization's scope. The caller MUST defer finish().
func (s *tickFreshnessStats) beginOrg(ctx context.Context) *orgScope {
	return &orgScope{stats: s, parent: ctx}
}

// record names the bucket this organization belongs in. Last call wins, and
// nothing is committed until finish() -- so an exit that changes its mind, or
// one that never decides at all, cannot leave a half-written verdict behind.
func (o *orgScope) record(bucket func()) { o.bucket = bucket }

// recordOutcome is record's form for the three CLASSIFIED paths: they hand
// over what they OBSERVED and orgOutcomeOf chooses the bucket at finish().
//
// The bucket is not chosen here on purpose. Truncation is a member of the
// vocabulary now, and a path that resolved it at its own last line would be
// answering "was the tick cancelled" at a moment that is not the moment the
// verdict is committed -- the same class of mistake as the six models that
// recorded completion at sites chosen by hand.
func (o *orgScope) recordOutcome(signals orgSignals) { o.signals = &signals }

// run executes ONE context-taking operation and observes its outcome. It is
// the only way to reach the tick's context for anything that can be
// cancelled: the per-org functions take no context.Context at all, so an
// operation cannot be invoked outside this method even by accident.
//
// Six earlier models tried to record completion, or truncation, at sites
// chosen by hand. Each failed on a site the previous one had not considered
// -- before the build tick ran, before recovery finished, at a classification
// the drain had been cut short before reaching, and finally at an operation
// nobody had noticed took a context at all. Enumerating the sites is what
// kept failing; removing the ability to have a site is what this replaces it
// with.
//
// The discriminator is the TICK's own context, read HERE, immediately after
// the operation returned -- never from the error's identity. A cancellation
// arriving with no error of its own is still caught, because the context is
// what is read; and a source returning context.Canceled under a live tick has
// FAILED, and is counted and named as a failing source rather than
// disappearing into unevaluated work.
func (o *orgScope) run(op func(context.Context) error) error {
	err := op(o.parent)
	if o.parent.Err() != nil {
		o.truncated = true
	}
	return err
}

// logCtx hands the context to a slog call and nothing else. A log line cannot
// be cancelled and has no outcome to observe, so routing the 18 logging sites
// through run() would be churn that protects nothing. A structural test pins
// that logCtx() appears ONLY as the ctx argument of a c.logger.*Context call.
func (o *orgScope) logCtx() context.Context { return o.parent }

// done reports whether the tick's context is finished, for loop guards that
// stop early. It OBSERVES, like run(): a cancellation can land between two
// operations, where no run() reads it, and a guard that stops the work on it
// cut the evaluation short. Use it only where a true answer abandons work;
// runOrg's tail runs after the work is done and reads the context itself.
func (o *orgScope) done() bool {
	if o.parent.Err() != nil {
		o.truncated = true
		return true
	}
	return false
}

// recordPair folds ONE (org, source) pair's outcome into the tick aggregate,
// unless this organization's evaluation was truncated. A tick cut short
// mid-drain has no reading to report for the pair it interrupted: recording
// one asserts work it did not finish. That is the model 1-7 defect at PAIR
// granularity -- the organization was correctly marked unevaluated while the
// per-source counters beside it claimed the drain had happened.
//
// It is a method on the scope rather than a check at each call site for the
// same reason model 7 exists: a rule that lives at call sites is a rule the
// next call site forgets. The build path was added without it and reported a
// reading for a cancelled drain.
// truncated is passed to the recorder rather than gating the whole call,
// because the two are different claims. A pair that FAILED, or that was
// withheld by its own backoff, established a fact the tick cannot un-observe
// by dying afterwards -- and dropping a failure is this ticket's own defect,
// a required source down and unnamed. A pair that ran CLEANLY established
// nothing if its drain was cut short, and that claim must still go.
func (o *orgScope) recordPair(record func(truncated bool)) {
	record(o.truncated)
}

// finish commits exactly one bucket. A cancelled evaluation that never chose
// one is unevaluated and marks the tick incomplete: the tick did not
// establish a verdict about this organization, whatever exit it left through.
// An evaluation that chose nothing without being cancelled is ALSO counted
// unevaluated rather than dropped -- that is a defect, and the bucket
// identity on the line is what makes it visible instead of silent.
func (o *orgScope) finish() {
	if o.refusedCapped {
		o.stats.recordBuildRefusedCapped()
	}
	// Completion is derived, never asserted: see run(). finish() does not
	// read the context -- by the time it runs, a cancellation that
	// interrupted the work and one that arrived after it finished look
	// identical, which is the mistake three earlier versions made. It reads
	// the truncation run() OBSERVED, which is a different fact.
	if o.truncated {
		// Counted beside the bucket, never instead of it. An organization
		// that established a required source is down is published as
		// source_failed AND as truncated: the bucket carries the fact, this
		// counter carries "the tick did not finish", and tick_complete is
		// derived from it rather than from the bucket.
		atomic.AddInt64(&o.stats.orgsTruncated, 1)
	}
	if o.signals != nil {
		signals := *o.signals
		signals.truncated = o.truncated
		if signals.stale {
			// Counted whether or not stale WON the bucket: an established
			// failure outranks it, and an operator still has to be told a
			// rebuild is owed.
			atomic.AddInt64(&o.stats.orgsStale, 1)
		}
		if signals.windowOpen {
			// Counted beside the bucket, like stale: the bucket says whether
			// the open pass is overdue, this says that one is open.
			atomic.AddInt64(&o.stats.orgsWindowPassOpen, 1)
		}
		if bucket := o.stats.recorderFor(orgOutcomeOf(signals)); bucket != nil {
			bucket()
			return
		}
		// A member of the vocabulary with no recorder. Counted rather than
		// dropped, so the bucket identity on the line makes it visible.
		o.stats.recordUnevaluated()
		return
	}
	// The unclassified paths -- an organization lock that could not be taken,
	// divergence recovery -- name their bucket directly. Truncation still
	// outranks those, for the same reason it outranks backoff and stale in
	// the ladder: each of them is a reading, and a cancelled evaluation took
	// none.
	if o.truncated || o.bucket == nil {
		// bucket == nil is "completed without choosing one": a defect rather
		// than a legal state, counted rather than dropped so the identity on
		// the line makes it visible instead of silent.
		o.stats.recordUnevaluated()
		return
	}
	o.bucket()
}

// freshnessFailedSourceNameCap bounds the failed_sources array on one log
// line independently of how many sources a deployment configures, the same
// reasoning the resolution trace's own summary caps use: the true count
// always travels beside the names, so a truncated sample never hides the
// size of the problem.
const freshnessFailedSourceNameCap = 25

// freshnessSummaryScope names, on the summary line itself, which pass the
// per-source counters describe. A health summary that does not declare its
// scope gets read as covering everything -- the exact way the line this
// disclosure repairs was trusted as a readiness signal while a required
// source failed on every tick behind it.
const freshnessSummaryScope = "steady_state_and_build"

// recordPairOutcome folds one (org, source) pair's tick result into the
// per-tick aggregate. The three states are disjoint and all three are
// disclosed: it ran (evaluated -- a success, including a successful empty
// population), it ran and errored (failed), or it did not run because its
// own failure backoff withheld it (withheld). A pair that was simply not
// due is none of those -- it is the pair having no reading this tick, and
// it is deliberately counted in neither direction.
func (s *tickFreshnessStats) recordPairOutcome(source string, evaluated, failed, withheld, truncated bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case withheld:
		s.sourcesWithheld++
		s.withheldSources = appendDistinctSourceName(s.withheldSources, source)
	case !evaluated:
		// Did not run and is not in a failure backoff. Unreachable today
		// -- due() has no other reason to refuse -- so nothing is counted
		// rather than inventing a state nothing can produce. Left as an
		// explicit branch so a future scheduling reason has to come here
		// and be classified, instead of silently joining the successes.
	case failed:
		s.sourcesEvaluated++
		s.sourcesFailed++
		s.failedSources = appendDistinctSourceName(s.failedSources, source)
	default:
		if truncated {
			// Ran clean, but the drain was cut short: nothing was
			// established, so nothing is claimed. Failures and withheld
			// above are facts and survive the truncation.
			return
		}
		s.sourcesEvaluated++
	}
}

// recordBuildPairOutcome folds a BUILD-phase pair into the same source
// counters as the steady-state drain, and additionally into the build-only
// pair, so neither question loses its answer: "is a required source down"
// stays one number, and "was it down during a build" is still answerable.
func (s *tickFreshnessStats) recordBuildPairOutcome(source string, evaluated, failed, withheld, truncated bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case withheld:
		// A build pair serving its own failure backoff is the previous
		// failure still in force, and it goes in the SHARED withheld
		// counters so the source keeps being named on every tick. Without
		// this the source ran on tick one, was withheld on tick two, and
		// disappeared from the line while still down.
		s.sourcesWithheld++
		s.withheldSources = appendDistinctSourceName(s.withheldSources, source)
	case !evaluated:
		// Did not run and is not in a failure backoff -- the same
		// structurally unreachable branch recordPairOutcome carries, left
		// explicit so a future reason has to come here and be classified.
	case failed:
		s.sourcesEvaluated++
		s.sourcesFailed++
		s.failedSources = appendDistinctSourceName(s.failedSources, source)
		// and again in the build-only pair, so "was it down during a build"
		// stays answerable without the shared counters losing it.
		s.buildSourcesFailed++
		s.buildFailedSources = appendDistinctSourceName(s.buildFailedSources, source)
	default:
		if truncated {
			// Ran clean, but the drain was cut short: nothing was
			// established, so nothing is claimed. Failures and withheld
			// above are facts and survive the truncation.
			return
		}
		s.sourcesEvaluated++
	}
}

// appendDistinctSourceName adds source to names once, up to the cap. The
// true totals are always the counters beside these lists, never len(names),
// so a truncated sample can never understate the size of the problem.
func appendDistinctSourceName(names []string, source string) []string {
	for _, existing := range names {
		if existing == source {
			return names
		}
	}
	if len(names) >= freshnessFailedSourceNameCap {
		return names
	}
	return append(names, source)
}

// snapshotSources returns the pair counts and the distinct failed-source
// names for the log line. Names are returned as a non-nil slice so a
// healthy tick logs an empty array rather than a null -- "no source failed"
// and "this build does not report failed sources" must never read alike.
func (s *tickFreshnessStats) snapshotSources() (evaluated, failed, withheld int64, failedNames, withheldNames []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	failedNames = make([]string, len(s.failedSources))
	copy(failedNames, s.failedSources)
	withheldNames = make([]string, len(s.withheldSources))
	copy(withheldNames, s.withheldSources)
	return s.sourcesEvaluated, s.sourcesFailed, s.sourcesWithheld, failedNames, withheldNames
}

// snapshotBuild returns the BUILD-phase share of the failure counts for
// the log line. Names are returned as a non-nil slice for the same reason
// snapshotSources does it: an empty array and a null must never read alike.
func (s *tickFreshnessStats) snapshotBuild() (failed int64, names []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	names = make([]string, len(s.buildFailedSources))
	copy(names, s.buildFailedSources)
	return s.buildSourcesFailed, names
}

func (s *tickFreshnessStats) recordDivergenceRecovered() {
	atomic.AddInt64(&s.orgsDivergenceRecovered, 1)
}

// Tick runs one bounded-concurrency pass over every configured organization.
// Exported so hosting composition (and tests) can drive ticks explicitly
// instead of waiting on PollInterval. It returns once the graph count checks
// it started have ended; they run after each organization's locks are
// released.
func (c *Coordinator) Tick(ctx context.Context) {
	checks := c.newGraphCountChecks()
	c.tick(ctx, checks)
	checks.wg.Wait()
}

func (c *Coordinator) tick(ctx context.Context, checks *graphCountChecks) {
	// CHAOS-6182: refresh BEFORE anything else this tick, so an
	// organization that appeared since the last tick is projected on this
	// one rather than the next. A failed refresh is logged loudly and the
	// tick proceeds against the last-known set -- a discovery outage must
	// degrade to "project what we knew about", never to "project nothing".
	_ = c.refreshOrgs(ctx)
	orgIDs := c.orgs()
	sem := make(chan struct{}, c.concurrency)
	var wg sync.WaitGroup
	stats := &tickFreshnessStats{}
	for i, orgID := range orgIDs {
		if ctx.Err() != nil {
			// Every remaining organization is unevaluated, and the tick is
			// partial. Counting them is what keeps the bucket identity
			// total: silence here made an organization simply disappear
			// from the line.
			// Through the finalizer like every other organization, so
			// "finish() is the only commit path" is literally true rather
			// than nearly true. Each of these was never dispatched, so each
			// scope is incomplete by construction.
			for range orgIDs[i:] {
				undispatched := stats.beginOrg(ctx)
				undispatched.finish()
			}
			break
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(orgID string) {
			defer wg.Done()
			defer func() { <-sem }()
			if c.runOrg(ctx, orgID, stats) {
				checks.start(ctx, func(ctx context.Context) { c.checkGraphCounts(ctx, orgID) })
			}
		}(orgID)
	}
	wg.Wait()
	// CHAOS-3887 (H12): logged every tick, not only when something is
	// wrong, so "no signal" and "zero orgs pending rebuild" stay
	// distinguishable -- the same reasoning SlogObserver's doc comment
	// gives for logging successful ticks, not just failures.
	sourcesEvaluated, sourcesFailed, sourcesWithheld, failedSources, withheldSources := stats.snapshotSources()
	buildSourcesFailed, buildFailedSources := stats.snapshotBuild()
	pairFailures, pairFailedNames := stats.snapshotPairFailures()
	sourcesCatchingUp, catchingUpSources, catchUpLagMax := stats.snapshotCatchUp()
	sourcesRebuildRequired, rebuildRequiredSources := stats.snapshotRebuildRequired()
	if fenced, hashes := stats.snapshotPurgeFenced(); fenced > 0 {
		c.logger.WarnContext(ctx, "context_fabric: projection tick skipped organizations fenced by a purge marker",
			"orgs_purge_fenced", fenced, "org_id_hashes", contextfabric.SanitizeLogStrings(hashes))
	}
	c.logger.InfoContext(ctx, "context_fabric: projection tick freshness summary",
		"orgs_ok", atomic.LoadInt64(&stats.orgsOK),
		"orgs_rebuild_required", atomic.LoadInt64(&stats.orgsRebuildRequired),
		"orgs_backoff", atomic.LoadInt64(&stats.orgsBackoff),
		// The failed-source disclosure. Present on EVERY tick, at zero when
		// nothing failed: a field that appeared only when non-zero could
		// not be told apart from a projector that does not emit it at all,
		// which is the same ambiguity one level up that let a source fail
		// every tick behind an orgs_ok:1 line.
		//
		// SCOPE is stated ON THE LINE, not only in this comment: a summary
		// that does not say what it covers invites being read as covering
		// everything, which is how the line this one replaces came to be
		// trusted as a readiness signal it never was.
		//
		// The counters now cover BOTH the steady-state drain and the build
		// phase. They covered only steady state until a reviewer drove a
		// source failing during a live build and watched this line report
		// sources_failed:0 with the failing source unnamed. The scope note
		// was accurate and still wrong: declaring a gap does not excuse a
		// required source going unnamed, which is the one thing this line
		// exists to publish.
		"summary_scope", freshnessSummaryScope,
		// The bucket IDENTITY, stated on the line so a consumer can check it
		// rather than trust it: orgs_configured == ok + rebuild_required +
		// backoff + source_failed + pair_failed + divergence_recovered +
		// window_behind + catching_up + unevaluated.
		// It did NOT hold before this: divergence recovery returned after
		// recording orgs_divergence_recovered and no bucket at all, so one
		// configured organization summed to zero and simply vanished from
		// the line. A reviewer executed that. orgs_divergence_recovered is
		// now a full member of the identity, not a side note beside it.
		"orgs_configured", int64(len(orgIDs)),
		// tick_complete says the tick finished dispatching and evaluating.
		// Present on every line so a finished tick is an assertion, not the
		// absence of a warning -- a cancelled tick used to be visible only
		// as a Warn below the operator's level.
		// DERIVED, never assigned: a tick is complete when every configured
		// organization reached a verdict and the buckets account for all of
		// them. It was a hand-set flag until the seventh model, and the flag
		// disagreed with orgs_unevaluated on the paths nobody remembered to
		// set it -- two fields describing one fact is one field too many.
		// DERIVED from BOTH: an organization can now carry an established
		// fact (a required source down) out of a truncated tick, so it is
		// no longer unevaluated -- and a tick cancelled mid-flight must
		// still report itself unfinished. orgs_truncated is the input the
		// bucket no longer supplies.
		// catching_up is a bucket of the identity above and is deliberately
		// NOT in the sum below: a tick that left a source with work to read
		// evaluated every organization and still did not read everything, so
		// an organization in that bucket makes the sum fall short and the
		// tick incomplete. "Complete" said of such a tick is the claim this
		// line exists to refuse.
		"tick_complete", atomic.LoadInt64(&stats.orgsUnevaluated) == 0 &&
			atomic.LoadInt64(&stats.orgsTruncated) == 0 &&
			int64(len(orgIDs)) == atomic.LoadInt64(&stats.orgsOK)+
				atomic.LoadInt64(&stats.orgsRebuildRequired)+
				atomic.LoadInt64(&stats.orgsBackoff)+
				atomic.LoadInt64(&stats.orgsSourceFailed)+
				atomic.LoadInt64(&stats.orgsPairFailed)+
				atomic.LoadInt64(&stats.orgsDivergenceRecovered)+
				atomic.LoadInt64(&stats.orgsWindowBehind)+
				atomic.LoadInt64(&stats.orgsUnevaluated),
		"orgs_unevaluated", atomic.LoadInt64(&stats.orgsUnevaluated),
		// NOT a bucket, and deliberately outside the identity above: an
		// organization is truncated AND in whatever bucket its established
		// facts earned. Present on every tick at zero, like everything else
		// here, so "no truncation" and "a projector that does not report
		// truncation" stay different readings.
		"orgs_truncated", atomic.LoadInt64(&stats.orgsTruncated),
		"orgs_source_failed", atomic.LoadInt64(&stats.orgsSourceFailed),
		"orgs_pair_failed", atomic.LoadInt64(&stats.orgsPairFailed),
		"sources_evaluated", sourcesEvaluated,
		"sources_failed", sourcesFailed,
		"failed_sources", contextfabric.SanitizeLogStrings(failedSources),
		// The THIRD state, and the one that decides whether this
		// disclosure survives past the first tick: a source withheld this
		// tick by its OWN failure backoff. It did not run, so it cannot
		// appear in sources_failed, and without this it appears nowhere at
		// all -- which is exactly how the outage went quiet after tick one
		// while the source stayed broken. A source that ran and found
		// nothing is NOT here; that is a success.
		"sources_in_failure_backoff", sourcesWithheld,
		"failure_backoff_sources", contextfabric.SanitizeLogStrings(withheldSources),
		// The build phase's own share of the counts above, so steady-state
		// and build outages are distinguishable without either disappearing.
		// Explicit zeros every pass, like everything else on this line.
		// A failure of the PAIR that the SOURCE did not cause -- a checkpoint
		// load, a CAS, the backend apply, argument validation. Named
		// "source:stage" and kept OUT of failed_sources, because naming a
		// source for a fault in our own io pages the wrong team.
		"pair_failures", pairFailures,
		"pair_failed", contextfabric.SanitizeLogStrings(pairFailedNames),
		"build_sources_failed", buildSourcesFailed,
		"build_failed_sources", contextfabric.SanitizeLogStrings(buildFailedSources),
		// The number of organizations that OWE A REBUILD, which is not the
		// same as the number bucketed rebuild_required: an organization
		// whose required source is also down is bucketed source_failed, and
		// reading this off the bucket would tell an operator the rebuild
		// queue had shrunk when a source outage started.
		"orgs_stale", atomic.LoadInt64(&stats.orgsStale),
		// The per-source share of the rebuild owed: how many (org, source)
		// pairs owe one, and which sources. Present on every tick, at zero.
		"sources_rebuild_required", sourcesRebuildRequired,
		"rebuild_required_sources", contextfabric.SanitizeLogStrings(rebuildRequiredSources),
		"orgs_build_refused_capped", atomic.LoadInt64(&stats.orgsBuildRefusedCapped),
		"pending_rebuild_orgs_total", atomic.LoadInt64(&stats.orgsStale),
		// CHAOS-3882: how many organizations this tick found in
		// checkpoint-vs-store divergence and drove an automatic recovery
		// for -- see checkpointStoreDiverged's doc comment.
		"orgs_divergence_recovered", atomic.LoadInt64(&stats.orgsDivergenceRecovered),
		// The trailing-window re-read. orgs_window_behind is a bucket: an
		// organization there is NOT in orgs_ok. orgs_window_pass_open is the
		// count of organizations that ended the tick with a pass open,
		// overdue or not. Both present on every tick, at zero.
		"orgs_window_behind", atomic.LoadInt64(&stats.orgsWindowBehind),
		"orgs_window_pass_open", atomic.LoadInt64(&stats.orgsWindowPassOpen),
		// The catch-up. orgs_catching_up is a bucket: an organization there
		// is NOT in orgs_ok, and tick_complete is false while it is not zero.
		// catch_up_lag_seconds_max is the largest distance between a
		// catching-up pair's cursor and now; -1 when the only such pairs
		// could not place their cursor. All present on every tick.
		"orgs_catching_up", atomic.LoadInt64(&stats.orgsCatchingUp),
		"sources_catching_up", sourcesCatchingUp,
		"catching_up_sources", contextfabric.SanitizeLogStrings(catchingUpSources),
		"catch_up_lag_seconds_max", catchUpLagMax,
	)
	// CHAOS-3898 S2a-2 (design brief §3.1 step 5/§3.5): sweep organizations
	// whose grace window has elapsed into begin_retire (creating the
	// grace_expired EpochRetirement record), THEN sweep every retirement
	// whose OWN drain bound has elapsed to actual deletion -- a no-op pair
	// when Lifecycle/RetireScheduler are unconfigured. Order matters only
	// for freshness (a just-expired grace can be picked up by the SAME
	// tick's retirement sweep once its own drain bound separately elapses,
	// not this one).
	c.sweepGraceExpirations(ctx)
	c.sweepRetirements(ctx)
}

// runOrg enforces single-flight per organization across a whole multi-source
// pass: the in-process mutex is a fast, always-on first line of defense; the
// OrgLocker (PostgresOrgLocker in production) makes the guarantee hold
// across acr-projector replicas too. Both are non-blocking (TryLock /
// pg_try_advisory_lock): a busy organization is skipped this tick, not
// queued, so one slow organization can never starve the others.
//
// Dispatches to runOrgLifecycle when Config.Lifecycle is set (CHAOS-3898
// S2a-2's build-aside-and-swap conversion), else to runOrgLegacy -- the
// EXACT pre-CHAOS-3898 marker-based purge/reset behavior, byte-for-byte
// unchanged, which every existing composition root and test that does not
// configure Lifecycle continues to exercise.
//
// It reports whether the organization's graph count check is owed. The check
// only reads, so the caller runs it after both locks are released: under them
// it skipped the organization's writes for as long as it read.
func (c *Coordinator) runOrg(ctx context.Context, orgID string, stats *tickFreshnessStats) bool {
	// ONE scope per organization, committed on every exit below including the
	// ones that return early. See orgScope's own doc comment for why this is
	// a finalizer rather than a check at each return.
	scope := stats.beginOrg(ctx)
	defer scope.finish()
	mutexAny, _ := c.orgMu.LoadOrStore(orgID, &sync.Mutex{})
	mutex := mutexAny.(*sync.Mutex)
	if !mutex.TryLock() {
		// Another goroutine in this process is already ticking this
		// organization. Nothing cancellable happened, so there is nothing to
		// observe and the scope stays untruncated.
		scope.record(scope.stats.recordBackoff)
		return false
	}
	defer mutex.Unlock()

	var unlock func() error
	err := scope.run(func(ctx context.Context) error {
		var e error
		unlock, e = c.locker.Lock(ctx, orgID)
		return e
	})
	if err != nil {
		scope.record(scope.stats.recordBackoff)
		if !errors.Is(err, ErrOrgLocked) {
			c.logger.WarnContext(ctx, "projection organization lock failed", "org_id", contextfabric.SanitizeLogAttr(orgID), "failure_class", contextfabric.SanitizeLogAttr(classifyOutcomeError(err)))
		}
		return false
	}
	defer func() {
		if unlockErr := unlock(); unlockErr != nil {
			c.logger.WarnContext(ctx, "projection organization unlock failed", "org_id", contextfabric.SanitizeLogAttr(orgID), "failure_class", contextfabric.SanitizeLogAttr(classifyOutcomeError(unlockErr)))
		}
	}()

	var purged bool
	err = scope.run(func(ctx context.Context) error {
		var e error
		purged, e = c.orgPurged(ctx, orgID)
		return e
	})
	if err != nil {
		scope.record(scope.stats.recordBackoff)
		scope.stats.recordPurgeFenced(orgIDHash(orgID))
		c.logger.WarnContext(scope.logCtx(), "projection organization purge marker read failed; skipping tick", "org_id_hash", contextfabric.SanitizeLogAttr(orgIDHash(orgID)), "failure_class", contextfabric.SanitizeLogAttr(classifyOutcomeError(err)))
		return false
	}
	if purged {
		scope.record(scope.stats.recordBackoff)
		scope.stats.recordPurgeFenced(orgIDHash(orgID))
		c.logger.WarnContext(scope.logCtx(), "projection organization skipped: purge marker present", "org_id_hash", contextfabric.SanitizeLogAttr(orgIDHash(orgID)))
		return false
	}

	c.graphCounts.resetOrg(orgID, c.sourceNames)
	if c.lifecycle != nil {
		c.runOrgLifecycle(scope, orgID)
	} else {
		c.runOrgLegacy(scope, orgID)
	}
	return ctx.Err() == nil
}

// runOrgLegacy is the pre-CHAOS-3898 per-org tick body, unchanged: marker-based
// crash-resume, epoch-0-pinned divergence check, epoch-0-pinned per-source
// ticking. The caller (runOrg) already holds both organization locks.
func (c *Coordinator) runOrgLegacy(scope *orgScope, orgID string) {
	// CHAOS-3753 codex finding C2 invariant: never run incremental
	// projection against a purged-but-not-reset graph. A marker present
	// here means a prior Rebuild (this replica or another) crashed between
	// purging the backend and confirming every checkpoint reset -- resume
	// that exact sequence instead of proceeding, and skip ordinary
	// projection for this org this tick regardless of outcome (the marker
	// state, not a stale checkpoint, is the true source of truth right now).
	var inProgress bool
	err := scope.run(func(ctx context.Context) error {
		var e error
		inProgress, e = c.rebuildMarkers.IsRebuildInProgress(ctx, orgID)
		return e
	})
	if err != nil {
		scope.record(scope.stats.recordBackoff)
		c.logger.WarnContext(scope.logCtx(), "check rebuild marker failed; skipping tick", "org_id", contextfabric.SanitizeLogAttr(orgID), "failure_class", contextfabric.SanitizeLogAttr(classifyOutcomeError(err)))
		return
	} else if inProgress {
		scope.record(scope.stats.recordBackoff)
		if err := scope.run(func(ctx context.Context) error { return c.performRebuild(ctx, orgID) }); err != nil {
			c.logger.WarnContext(scope.logCtx(), "resume interrupted rebuild failed; will retry next tick", "org_id", contextfabric.SanitizeLogAttr(orgID), "failure_class", contextfabric.SanitizeLogAttr(classifyOutcomeError(err)))
		} else {
			c.logger.InfoContext(scope.logCtx(), "resumed an interrupted rebuild", "org_id", contextfabric.SanitizeLogAttr(orgID))
		}
		return
	}

	// CHAOS-3882: never run ordinary projection against an organization
	// whose durable checkpoint has outrun the graph backend's own state --
	// the incident this ticket closes. Checked AFTER the rebuild-in-progress
	// resume above (a marker already in flight is the higher-priority signal)
	// and BEFORE the ordinary per-source loop below, exactly like that
	// resume branch: skip ordinary projection this tick regardless of
	// outcome and drive recovery through the SAME performRebuild sequence,
	// under the SAME org lock this method already holds.
	diverged := false
	var realigns []graphRealign
	_ = scope.run(func(ctx context.Context) error {
		diverged, realigns = c.checkpointStoreDiverged(ctx, orgID, c.checkpoints)
		return nil
	})
	if diverged {
		c.recoverFromDivergence(scope, orgID)
		return
	}
	// CHAOS-12630: a graph that reloaded an older copy of itself resumes from its
	// own watermark, before any source reads from the checkpoint. The same read
	// as the divergence check found it: no read of its own.
	_ = scope.run(func(ctx context.Context) error {
		c.realignToGraphWatermarks(ctx, orgID, c.checkpoints, realigns)
		return nil
	})

	evaluated, stale, sourceFailed := false, false, false
	pairBrokeAny := false
	windowOpen, windowBehind, catchingUp := false, false, false
	for _, source := range c.sourceNames {
		if scope.done() {
			// No bookkeeping here on purpose: the org-scope finalizer
			// commits the verdict for every exit, including this one, and
			// done() has observed the truncation.
			return
		}
		// CHAOS-7171: each source gets its OWN drain budget. One budget shared
		// across sources let a large first source (clickhouse) starve every
		// later source (teams_projects) down to one page per tick.
		budget := c.drainBudget
		var pairEvaluated, pairStale, pairFailed, pairWithheld, pairBroke bool
		var pairStage contextfabric.PairStage
		var reading pairReading
		_ = scope.run(func(ctx context.Context) error {
			var err error
			pairEvaluated, pairStale, pairFailed, pairWithheld, pairStage, pairBroke, reading, err = c.runPair(ctx, orgID, source, 0, c.checkpoints, &budget)
			return err
		})
		evaluated = evaluated || pairEvaluated || pairStale
		stale = stale || pairStale
		windowOpen = windowOpen || reading.window.Open
		windowBehind = windowBehind || reading.window.Overdue
		catchingUp = catchingUp || reading.workLeft
		pairBrokeAny = pairBrokeAny || pairBroke
		// A pair withheld by its own failure backoff counts as a failing
		// source for the organization's bucket too. Otherwise a healthy
		// sibling carries the organization back to ok on every tick after
		// the first, which is precisely the shape this disclosure exists
		// to end.
		sourceFailed = sourceFailed || pairFailed || pairWithheld
		scope.recordPair(func(truncated bool) {
			scope.stats.recordPairOutcome(source, pairEvaluated, pairFailed, pairWithheld, truncated)
			if pairBroke {
				scope.stats.recordPairFailure(source, pairStage)
			}
			if pairStale {
				scope.stats.recordPairRebuildRequired(source)
			}
			if reading.workLeft {
				scope.stats.recordPairCatchingUp(source, catchUpLagSeconds(c.now(), reading.catchUp))
			}
		})
	}
	// The bucket is DECIDED by orgOutcomeOf, shared with the lifecycle and
	// build paths. This path fills in what it OBSERVED and decides nothing:
	// three hand-maintained copies of this ladder are what lost sourceFailed
	// once and cost three review findings after it, the last of them a build
	// that could not reach the source bucket at all.
	scope.recordOutcome(orgSignals{
		evaluated:    evaluated,
		stale:        stale,
		sourceFailed: sourceFailed,
		pairBroke:    pairBrokeAny,
		windowOpen:   windowOpen,
		windowBehind: windowBehind,
		catchingUp:   catchingUp,
		healthy:      orgOutcomeOK,
	})
}

// runOrgLifecycle is runOrgLegacy's CHAOS-3898 S2a-2 replacement, active
// whenever Config.Lifecycle is set (design brief item 8's MANDATORY
// conversion): the lifecycle row itself -- not a separate marker table --
// is the durable "is a build in progress" signal, and steady-state ticking
// reads/advances the organization's CURRENT ACTIVE epoch's checkpoint set
// (design brief §3.4), not always epoch 0. The caller (runOrg) already
// holds both organization locks.
func (c *Coordinator) runOrgLifecycle(scope *orgScope, orgID string) {
	var row contextfabric.OrgGraphLifecycle
	var found bool
	err := scope.run(func(ctx context.Context) error {
		var e error
		row, found, e = c.lifecycle.Get(ctx, orgID)
		return e
	})
	if err != nil {
		scope.record(scope.stats.recordBackoff)
		c.logger.WarnContext(scope.logCtx(), "read graph lifecycle row failed; skipping tick", "org_id", contextfabric.SanitizeLogAttr(orgID), "failure_class", contextfabric.SanitizeLogAttr(classifyOutcomeError(err)))
		return
	}
	if found && row.Status == contextfabric.LifecycleStatusBuilding {
		// No bucket is pre-set here any more. Pre-recording backoff and
		// letting runBuildTick override it for ONE of the things that can
		// go wrong is what left a required source failing through a live
		// build reading orgs_backoff:1 orgs_source_failed:0 every tick.
		// runBuildTick commits exactly one bucket through the shared
		// classifier, on every exit including its early ones.
		c.runBuildTick(scope, orgID, row)
		return
	}

	epoch := int64(0)
	checkpoints := c.checkpoints
	if found && row.ActiveEpoch != 0 {
		epoch = row.ActiveEpoch
		checkpoints = c.epochCheckpoints(epoch)
	}

	diverged := false
	var realigns []graphRealign
	_ = scope.run(func(ctx context.Context) error {
		diverged, realigns = c.checkpointStoreDiverged(ctx, orgID, checkpoints)
		return nil
	})
	if diverged {
		c.recoverFromDivergenceLifecycle(scope, orgID)
		return
	}
	// CHAOS-12630: as in the path without a lifecycle row, on the active epoch.
	_ = scope.run(func(ctx context.Context) error {
		c.realignToGraphWatermarks(ctx, orgID, checkpoints, realigns)
		return nil
	})

	evaluated, stale, sourceFailed := false, false, false
	pairBrokeAny := false
	windowOpen, windowBehind, catchingUp := false, false, false
	for _, source := range c.sourceNames {
		if scope.done() {
			// No bookkeeping here on purpose: the org-scope finalizer
			// commits the verdict for every exit, including this one, and
			// done() has observed the truncation.
			return
		}
		// CHAOS-7171: each source gets its OWN drain budget. One budget shared
		// across sources let a large first source (clickhouse) starve every
		// later source (teams_projects) down to one page per tick.
		budget := c.drainBudget
		var pairEvaluated, pairStale, pairFailed, pairWithheld, pairBroke bool
		var pairStage contextfabric.PairStage
		var reading pairReading
		_ = scope.run(func(ctx context.Context) error {
			var err error
			pairEvaluated, pairStale, pairFailed, pairWithheld, pairStage, pairBroke, reading, err = c.runPair(ctx, orgID, source, epoch, checkpoints, &budget)
			return err
		})
		evaluated = evaluated || pairEvaluated || pairStale
		stale = stale || pairStale
		windowOpen = windowOpen || reading.window.Open
		windowBehind = windowBehind || reading.window.Overdue
		catchingUp = catchingUp || reading.workLeft
		pairBrokeAny = pairBrokeAny || pairBroke
		// A pair withheld by its own failure backoff counts as a failing
		// source for the organization's bucket too. Otherwise a healthy
		// sibling carries the organization back to ok on every tick after
		// the first, which is precisely the shape this disclosure exists
		// to end.
		sourceFailed = sourceFailed || pairFailed || pairWithheld
		scope.recordPair(func(truncated bool) {
			scope.stats.recordPairOutcome(source, pairEvaluated, pairFailed, pairWithheld, truncated)
			if pairBroke {
				scope.stats.recordPairFailure(source, pairStage)
			}
			if pairStale {
				scope.stats.recordPairRebuildRequired(source)
			}
			if reading.workLeft {
				scope.stats.recordPairCatchingUp(source, catchUpLagSeconds(c.now(), reading.catchUp))
			}
		})
	}
	_ = scope.run(func(ctx context.Context) error {
		c.recordCheckpointEpochState(ctx, orgID, epoch, contextfabric.CheckpointEpochActive, checkpoints)
		return nil
	})
	// Same classifier as runOrgLegacy and runBuildTick -- see orgOutcomeOf.
	scope.recordOutcome(orgSignals{
		evaluated:    evaluated,
		stale:        stale,
		sourceFailed: sourceFailed,
		pairBroke:    pairBrokeAny,
		windowOpen:   windowOpen,
		windowBehind: windowBehind,
		catchingUp:   catchingUp,
		healthy:      orgOutcomeOK,
	})
}

// runBuildTick drives one round of per-source ticks for an organization
// whose lifecycle row is LifecycleStatusBuilding (design brief §3.1 step 2,
// §3.3): every configured source's tick writes into TargetEpoch's own
// checkpoint set and graph key (the latter resolved transparently by the
// backend's own KeyResolver -- see falkorgraph.Config.EpochResolver), and
// this method classifies each tick's outcome into design brief item 5's
// four completion shapes, persisting progress via RecordSourceProgress
// EVERY tick (not only on completion) so a source's cumulative
// rows_projected survives a crash/restart between ticks -- see
// classifyBuildCompletion's own doc comment. Once every required source has
// reported a non-pending mode, it attempts Flip; Flip's own gate refuses
// harmlessly until that is true, so calling it unconditionally every tick
// once a build is open is always safe.
//
// byName (from SourceProgress) is still read to decide which sources are
// ALREADY terminal (skip them) -- but, since CHAOS-4305, it is no longer
// the source of the row-count runBuildPair seeds a fresh tick's
// accumulator from. That now comes from the target epoch's own checkpoint
// (ProjectionRun.RowsApplied, via runBuildPair's first RunOnce call): the
// checkpoint's rows_applied column moves in the SAME CAS statement as its
// cursor, so it cannot go stale independently of cf_build_source_progress
// the way byName[source].RowsProjected could.
func (c *Coordinator) runBuildTick(scope *orgScope, orgID string, row contextfabric.OrgGraphLifecycle) {
	// ONE bucket, committed on EVERY exit including the early ones, through
	// the SAME classifier the two serving paths use.
	//
	// evaluated is true unconditionally, and deliberately: an organization
	// whose lifecycle row says building HAS been looked at, and "no required
	// source ran this tick" (all already terminal, none configured, the
	// target epoch missing) is the building state, not the unevaluated one.
	// stale is not a signal a build can produce and stays false; saying so
	// here keeps a zero value from carrying meaning by accident.
	//
	// healthy is backoff, not ok: "this organization is building" is not a
	// claim of health. That is the whole reason the ladder needed a healthy
	// PARAMETER rather than a fourth copy of itself.
	// evaluated is set only when the build RAN TO A VERDICT -- see the
	// assignment after the loop. A build cut by the tick's own cancellation
	// is truncated, not evaluated, and finish() supplies that fact.
	signals := orgSignals{healthy: orgOutcomeBackoff}
	defer func() { scope.recordOutcome(signals) }()
	if row.TargetEpoch == nil {
		c.logger.WarnContext(scope.logCtx(), "graph lifecycle row is building with no target epoch; skipping", "org_id", contextfabric.SanitizeLogAttr(orgID))
		return
	}
	targetEpoch := *row.TargetEpoch
	checkpoints := c.epochCheckpoints(targetEpoch)

	var progress []contextfabric.BuildSourceProgress
	err := scope.run(func(ctx context.Context) error {
		var e error
		progress, e = c.lifecycle.SourceProgress(ctx, orgID, targetEpoch)
		return e
	})
	if err != nil {
		c.logger.WarnContext(scope.logCtx(), "read build source progress failed; skipping build tick", "org_id", contextfabric.SanitizeLogAttr(orgID), "failure_class", contextfabric.SanitizeLogAttr(classifyOutcomeError(err)))
		return
	}
	byName := make(map[string]contextfabric.BuildSourceProgress, len(progress))
	for _, p := range progress {
		byName[p.Source] = p
	}

	// Iterates row.RequiredSources -- the set FROZEN at BeginBuild -- not
	// c.sourceNames (today's live config). A source added to configuration
	// after this build opened must not retroactively become required (it
	// was never frozen into the flip gate); a source REMOVED from
	// configuration while a build is open must still surface as a loud,
	// permanently-pending gap rather than the build silently ticking
	// c.sourceNames and never reaching it -- the exact "a source that
	// cannot report exhaustion MUST fail the flip gate, never silently
	// pass" rule (design brief §9 item 3) applies here too.
	// CHAOS-3826/7171: every required source's in-tick drain gets its own
	// budget (see runOrgLegacy), so a large-backlog source cannot starve a
	// sibling source; the org's tick stays bounded by sources x budget.
	for _, source := range row.RequiredSources {
		if scope.done() {
			return
		}
		if existing, ok := byName[source]; ok && existing.CompletionMode != contextfabric.BuildCompletionPending {
			continue // already terminal for this build; nothing more to do
		}
		projectionSource, configured := c.sources[source]
		if !configured {
			c.logger.WarnContext(scope.logCtx(), "required build source is no longer configured; flip will remain blocked until it is restored", "org_id", contextfabric.SanitizeLogAttr(orgID), "source", contextfabric.SanitizeLogAttr(source))
			continue
		}
		if enablement, ok := projectionSource.(contextfabric.ProjectionSourceEnablement); ok && !enablement.Enabled() {
			if rerr := scope.run(func(ctx context.Context) error {
				return c.lifecycle.RecordSourceProgress(ctx, orgID, targetEpoch, source, contextfabric.BuildCompletionDisabledAtFreeze, 0, c.now())
			}); rerr != nil {
				c.logger.WarnContext(scope.logCtx(), "record disabled-at-freeze source progress failed", "org_id", contextfabric.SanitizeLogAttr(orgID), "source", contextfabric.SanitizeLogAttr(source), "failure_class", contextfabric.SanitizeLogAttr(classifyOutcomeError(rerr)))
			}
			continue
		}
		budget := c.drainBudget // CHAOS-7171: per-source, see runOrgLegacy
		var buildEvaluated, buildFailed, buildWithheld, buildRebuild, buildBroke bool
		var buildStage contextfabric.PairStage
		var buildReading pairReading
		_ = scope.run(func(ctx context.Context) error {
			buildEvaluated, buildFailed, buildWithheld, buildRebuild, buildStage, buildBroke, buildReading = c.runBuildPair(ctx, orgID, source, targetEpoch, checkpoints, &budget)
			return nil
		})
		// Folded into signals AS OBSERVED, never into locals copied out
		// after the loop: this loop has an early return, and a copy step
		// at the bottom is one more thing an exit has to remember -- the
		// shape this file already replaced once with orgScope.finish().
		//
		// A required source that failed an attempt, or that its own failure
		// backoff withheld, is a failing source for this organization's
		// BUCKET too, not only for the counter beside it. Withheld counts
		// because a pair that errored is not due next tick, so a signal
		// that fired only while the source was RUNNING went quiet after
		// tick one with the source still broken.
		signals.pairBroke = signals.pairBroke || buildBroke
		signals.stale = signals.stale || buildRebuild
		signals.sourceFailed = signals.sourceFailed || buildFailed || buildWithheld
		signals.catchingUp = signals.catchingUp || buildReading.workLeft
		scope.recordPair(func(truncated bool) {
			scope.stats.recordBuildPairOutcome(source, buildEvaluated, buildFailed, buildWithheld, truncated)
			if buildBroke {
				scope.stats.recordPairFailure(source, buildStage)
			}
			if buildRebuild {
				scope.stats.recordPairRebuildRequired(source)
			}
			if buildReading.workLeft {
				scope.stats.recordPairCatchingUp(source, catchUpLagSeconds(c.now(), buildReading.catchUp))
			}
		})
	}
	// The per-source loop returned normally rather than through its
	// scope.done() guard, so this build reached a verdict about every
	// required source it was going to look at this tick. A build cut short
	// never gets here, and finish() classifies it as truncated.
	signals.evaluated = true
	_ = scope.run(func(ctx context.Context) error {
		c.recordCheckpointEpochState(ctx, orgID, targetEpoch, contextfabric.CheckpointEpochBuilding, checkpoints)
		return nil
	})

	// Every flip -- a fresh build, a build this process resumed from an
	// earlier binary, a source that went dormant or was disabled mid-build --
	// passes the activation guard first. A source that reached a terminal
	// mode without a batch (skipped above as already terminal, exhausted
	// with nothing to read, disabled) never met RunOnce's own version check,
	// so the epoch's recorded versions are checked here, where they are
	// about to become what every reader resolves.
	var refusals []contextfabric.EpochActivationRefusal
	guardErr := scope.run(func(ctx context.Context) error {
		var e error
		refusals, e = c.guardEpochActivation(ctx, orgID, contextfabric.LifecycleTransitionFlip, row.ActiveEpoch, targetEpoch)
		return e
	})
	if guardErr != nil {
		// Nothing flips, and the tick summary says why. A stale epoch is a
		// rebuild-required organization, exactly like a steady-state
		// producer drift, and its build is aborted: it can never flip.
		// Checkpoint rows the guard could not read (or
		// list) are a failure of the checkpoint load, not of a source and
		// not staleness: named "epoch_checkpoint_sources:checkpoint_load"
		// on the line, in the pair-failed bucket a checkpoint-load failure
		// inside a build pair already lands in. It is a different read from
		// any build pair's own checkpoint load, so it is counted on its own.
		if errors.Is(guardErr, contextfabric.ErrEpochSourceVersionStale) {
			signals.stale = true
			c.abortRefusedBuild(scope, orgID, targetEpoch, refusals)
		}
		for _, refusal := range refusals {
			if refusal.Reason != contextfabric.EpochActivationRefusedCheckpointUnreadable && refusal.Reason != contextfabric.EpochActivationRefusedSourcesUnlistable {
				continue
			}
			signals.pairBroke = true
			scope.recordPair(func(bool) {
				scope.stats.recordPairFailure(epochCheckpointSourcesName, contextfabric.PairStageCheckpointLoad)
			})
		}
		return
	}
	var flipped contextfabric.OrgGraphLifecycle
	err = scope.run(func(ctx context.Context) error {
		var e error
		flipped, e = c.lifecycle.Flip(ctx, orgID, targetEpoch, c.graceWindow, c.now())
		return e
	})
	switch {
	case err == nil:
		c.clearRefusedBuilds(orgID)
		c.forgetPairState(buildPairStatePrefix(orgID, targetEpoch))
		c.forgetPairState(pairStatePrefix(orgID, row.ActiveEpoch))
		attrs := []any{"org_id", contextfabric.SanitizeLogAttr(orgID), "from_epoch", row.ActiveEpoch, "to_epoch", flipped.ActiveEpoch}
		// CHAOS-3826: report the build's wall-clock duration when this
		// process is the one that opened it (buildStarted's doc comment).
		if started, ok := c.buildStarted.LoadAndDelete(orgID); ok {
			attrs = append(attrs, "build_wall_clock_ms", c.now().Sub(started.(time.Time)).Milliseconds())
		}
		c.logger.InfoContext(scope.logCtx(), "context_fabric: graph epoch flip", attrs...)
		_ = scope.run(func(ctx context.Context) error {
			c.invalidateEpochResolution(ctx, orgID, contextfabric.LifecycleTransitionFlip)
			return nil
		})
		if c.reuseInvalidator != nil {
			if invalidateErr := scope.run(func(ctx context.Context) error {
				return c.reuseInvalidator.InvalidateOrganizationReuse(ctx, orgID)
			}); invalidateErr != nil {
				c.logger.WarnContext(scope.logCtx(), "invalidate answer reuse after flip failed", "org_id", contextfabric.SanitizeLogAttr(orgID), "failure_class", contextfabric.SanitizeLogAttr(classifyOutcomeError(invalidateErr)))
			}
		}
	case errors.Is(err, contextfabric.ErrLifecycleTransitionRefused):
		// Expected, ordinary mid-build state: not every required source has
		// reported a terminal completion yet. Next tick tries again.
	case errors.Is(err, contextfabric.ErrLifecycleConflict):
		c.logger.WarnContext(scope.logCtx(), "flip lost a lifecycle CAS race", "org_id", contextfabric.SanitizeLogAttr(orgID), "failure_class", contextfabric.SanitizeLogAttr(classifyOutcomeError(err)))
	default:
		c.logger.WarnContext(scope.logCtx(), "flip attempt failed", "org_id", contextfabric.SanitizeLogAttr(orgID), "failure_class", contextfabric.SanitizeLogAttr(classifyOutcomeError(err)))
	}
}

// abortRefusedBuild gives up a build whose target epoch the activation guard
// refused for a source version: that epoch holds data this binary can never
// activate, and no later tick can change what it recorded. The organization
// returns to serving its unchanged active epoch, where ordinary ticks and a
// new rebuild are legal again, and the refused epoch is queued for retirement.
// Refusals the guard could not decide (unreadable or unlistable checkpoint
// rows) never reach here: the build stays open and the next tick re-reads.
func (c *Coordinator) abortRefusedBuild(scope *orgScope, orgID string, targetEpoch int64, refusals []contextfabric.EpochActivationRefusal) {
	var aborted contextfabric.OrgGraphLifecycle
	err := scope.run(func(ctx context.Context) error {
		var e error
		aborted, e = c.lifecycle.AbortBuild(ctx, orgID, targetEpoch, c.now())
		return e
	})
	if err != nil {
		c.logger.WarnContext(scope.logCtx(), "context_fabric: abort of a build the epoch activation guard refused failed; the organization stays building and the next tick tries again",
			"org_id", contextfabric.SanitizeLogAttr(orgID), "refused_epoch", targetEpoch, "failure_class", contextfabric.SanitizeLogAttr(classifyOutcomeError(err)))
		return
	}
	c.forgetPairState(buildPairStatePrefix(orgID, targetEpoch))
	for _, refusal := range refusals {
		c.logger.WarnContext(scope.logCtx(), "context_fabric: build aborted because the epoch activation guard refused its epoch, which is queued for retirement -- the organization serves its active epoch again and needs a rebuild under this binary",
			"org_id", contextfabric.SanitizeLogAttr(orgID), "active_epoch", aborted.ActiveEpoch, "refused_epoch", targetEpoch,
			"source", contextfabric.SanitizeLogAttr(refusal.Source), "reason", contextfabric.SanitizeLogAttr(string(refusal.Reason)),
			"recorded_source_version", contextfabric.SanitizeLogAttr(refusal.RecordedSourceVersion),
			"current_source_version", contextfabric.SanitizeLogAttr(refusal.CurrentSourceVersion))
	}
	key := c.sourceVersionsKey()
	count, capped, versionsChanged := c.noteRefusedBuild(scope, orgID, key)
	if versionsChanged {
		c.logger.WarnContext(scope.logCtx(), "context_fabric: refused build count restarted because the source version set changed",
			"org_id", contextfabric.SanitizeLogAttr(orgID))
	}
	c.logger.WarnContext(scope.logCtx(), "context_fabric: refused build count for organization",
		"org_id", contextfabric.SanitizeLogAttr(orgID), "refused_builds", count, "max_refused_builds", c.maxRefusedBuilds)
	if c.claimRefusedCapWarn(orgID, key, aborted.ActiveEpoch, capped) {
		c.logger.WarnContext(scope.logCtx(), "context_fabric: refused build cap reached; divergence recovery opens no more builds for this organization until a source version changes or another epoch becomes active",
			"org_id", contextfabric.SanitizeLogAttr(orgID), "refused_builds", count, "max_refused_builds", c.maxRefusedBuilds)
	}
	_ = scope.run(func(ctx context.Context) error {
		c.invalidateEpochResolution(ctx, orgID, contextfabric.LifecycleTransitionAbortBuild)
		return nil
	})
}

// runBuildPair drains ONE source's build-epoch batches within THIS tick
// (CHAOS-3826), under the SAME due()/recordBackoff() per-pair scheduling
// gate ordinary runPair ticks use (buildPairStateKey, its own keyspace
// per epoch, so a build tick and a steady-state tick for the same
// (org, source) never share backoff state, and neither does the next build). The first attempt is always made
// (due()-gated only, preserving every required source's pre-3826 per-tick
// cadence); once a batch applies and the build is still non-terminal
// (classifyBuildCompletion's pending case -- more pages remain), the next
// batch is fetched immediately under the SAME org lock instead of waiting
// a full poll interval, bounded by budget (this source's own counter;
// the call site hands each required source a fresh one -- see runPair's
// doc comment for the fairness rationale). RecordSourceProgress
// is durably upserted after every applied batch, not only at the end, so
// a mid-drain failure never loses credit for the batches that DID apply.
//
// total (CHAOS-4305) is seeded and refreshed from run.RowsApplied on every
// RunOnce call, never from a caller-supplied priorRows. run.RowsApplied is
// the target epoch's own checkpoint.RowsApplied, which advances in the
// SAME CAS statement as the checkpoint's cursor -- so even when EVERY
// RecordSourceProgress write in a drain fails, including the finalizing
// retry below, the NEXT tick's runBuildPair call still starts from the
// correct cumulative total via its own first RunOnce's checkpoint read.
// This is what closes the permanent undercount: before, a whole-drain
// RecordSourceProgress outage left the NEXT tick seeding from
// cf_build_source_progress's own last-successful (now stale) value, with
// no way to recover the lost batches' rows once the checkpoint had already
// advanced past them.
func (c *Coordinator) runBuildPair(ctx context.Context, orgID, source string, epoch int64, checkpoints contextfabric.ProjectionCheckpointStore, budget *int) (evaluated, failed, withheld, rebuild bool, pairStage contextfabric.PairStage, pairBroke bool, reading pairReading) {
	key := buildPairStateKey(orgID, epoch, source)
	started := c.now()
	var total int64
	batches, applied := 0, 0
	reason := DrainYieldExhausted
	// lastMode/progressStale track the durable RecordSourceProgress write
	// that would need retrying if the loop exits before it succeeds --
	// see the finalizing write below.
	var lastMode contextfabric.BuildCompletionMode
	// lastErr carries the final attempt's error out of the loop so failure is
	// decided by the TICK's context rather than by the yield reason. A source
	// returning context.Canceled from its own internals yields
	// DrainYieldContextDone, and reading that as "not a failure" let a
	// terminal source outage read healthy under build while the identical
	// shape counted as a failure under steady state.
	var lastErr error
	progressStale := false
	for {
		// ONE clock read decides both "may it attempt" and "is it withheld by
		// its own failure backoff" -- see dueState. The build drain has its
		// OWN backoff key, so without the withheld answer a source that
		// failed on tick one simply vanished from the line on tick two: the
		// CHAOS-4789 silence, reproduced inside the phase this disclosure had
		// just claimed to cover.
		observed, observedOK := c.hydrateRebuildOwed(ctx, key, orgID, source, checkpoints)
		due, withheldByBackoff, withheldRebuild := c.dueState(key)
		if !due {
			if batches == 0 {
				withheld = withheldByBackoff
				rebuild = withheldRebuild
			}
			break
		}
		batches++ // Codex round-2 F3: every attempt counts, matching runPair -- a worker-construction or RunOnce failure is still a real round-trip.
		// The last attempt's reading, as in runPair: an attempt that fails
		// reports none.
		reading = pairReading{}
		attemptStarted := c.now()
		worker, werr := c.workerFor(source, checkpoints)
		if werr != nil {
			lastErr = werr
			c.recordBackoff(key, werr)
			c.logger.WarnContext(ctx, "build tick worker construction failed", "org_id", contextfabric.SanitizeLogAttr(orgID), "source", contextfabric.SanitizeLogAttr(source), "failure_class", contextfabric.SanitizeLogAttr(classifyOutcomeError(werr)))
			reason = DrainYieldError
			break
		}
		run, err := worker.RunOnce(ctx, orgID, source)
		lastErr = err
		c.recordBackoff(key, err)
		c.persistRebuildOwed(ctx, key, orgID, source, checkpoints, err, observed, observedOK)
		outcome := Outcome{OrgID: orgID, Source: source, Run: run, Err: err, Duration: c.now().Sub(attemptStarted), At: c.now()}
		c.observer.ObserveProjectionOutcome(outcome)
		if err != nil {
			// Codex round-2 F2: classify on whether err ITSELF is a
			// cancellation, not on the ambient ctx.Err() -- checking ctx.Err()
			// independently could misclassify a genuine concrete backend
			// error as DrainYieldContextDone if ctx happened to also be
			// cancelled (e.g. process shutdown) at the moment of the check,
			// hiding the real failure from drain telemetry (retry/backoff
			// still sees the real error either way via recordBackoff above).
			// Same predicate as the summary -- see runPair's yield switch.
			if truncatedBy(ctx, err) {
				reason = DrainYieldContextDone
			} else {
				c.logger.WarnContext(ctx, "build tick pair failed", "org_id", contextfabric.SanitizeLogAttr(orgID), "source", contextfabric.SanitizeLogAttr(source), "failure_class", contextfabric.SanitizeLogAttr(classifyOutcomeError(err)), "duration_ms", outcome.Duration.Milliseconds())
				reason = DrainYieldError
			}
			break
		}
		// CHAOS-4305: always take the checkpoint-derived total, applied or
		// not -- on a no-op attempt (available=false) it is simply the
		// unchanged pre-existing count, still correct.
		total = run.RowsApplied
		reading = pairReading{window: run.WindowPass, catchUp: run.CatchUp}
		if run.Applied {
			applied++
			c.clearRebuildOwed(key)
		}
		mode, terminal := classifyBuildCompletion(run)
		if !terminal {
			mode = contextfabric.BuildCompletionPending
		} else {
			c.logger.InfoContext(ctx, "context_fabric: build source completed", "org_id", contextfabric.SanitizeLogAttr(orgID), "source", contextfabric.SanitizeLogAttr(source), "epoch", epoch, "completion_mode", contextfabric.SanitizeLogAttr(string(mode)), "rows_projected", total)
		}
		lastMode = mode
		if rerr := c.lifecycle.RecordSourceProgress(ctx, orgID, epoch, source, mode, total, c.now()); rerr != nil {
			// Codex round-2 F1: log and KEEP DRAINING (do not stop here).
			// The next batch's own RecordSourceProgress call writes the
			// FULL `total` accumulated so far -- since the checkpoint has
			// already advanced regardless of whether THIS write succeeded,
			// a later successful write within the same runBuildPair call
			// self-heals the gap completely. CHAOS-4305: even if NO later
			// write in this drain (nor the finalizing retry below) ever
			// succeeds, `total` itself can no longer go stale across ticks
			// -- it is re-derived from run.RowsApplied (the checkpoint's own
			// durable counter) on every call, never carried forward from
			// this table. progressStale only tracks whether
			// cf_build_source_progress's own DISPLAY row still needs the
			// finalizing retry below; it no longer gates future-tick
			// correctness.
			c.logger.WarnContext(ctx, "record build source progress failed; will retry before the drain returns", "org_id", contextfabric.SanitizeLogAttr(orgID), "source", contextfabric.SanitizeLogAttr(source), "failure_class", contextfabric.SanitizeLogAttr(classifyOutcomeError(rerr)))
			progressStale = true
		} else {
			progressStale = false
		}
		if terminal {
			reason = DrainYieldExhausted
			break
		}
		if ctx.Err() != nil {
			reason = DrainYieldContextDone
			break
		}
		if budget == nil || *budget <= 0 {
			reason = c.budgetSpentReason(ctx, worker, orgID, source, run.CompleteEnumeration)
			break
		}
		*budget--
	}
	// Finalizing write (Codex round-2 F1): if the LAST RecordSourceProgress
	// attempt in the loop above failed and nothing afterward re-wrote it,
	// retry once more with the final accumulated total before this call
	// returns. CHAOS-4305: this is no longer the last chance to avoid a
	// permanent undercount -- `total` is checkpoint-derived (run.RowsApplied),
	// so the NEXT tick's runBuildPair call re-derives the correct value on
	// its own regardless of whether this retry succeeds. A failure here only
	// means cf_build_source_progress's own rows_projected DISPLAY column
	// (read by SourceProgress/Flip's completion-mode check, telemetry, and
	// any external status read) stays stale until some future write for
	// this (org, epoch, source) succeeds -- logged loudly, not silently
	// accepted, and never affects Flip (which gates on CompletionMode only)
	// or a later tick's accumulation (which no longer reads this column at
	// all).
	if progressStale {
		if rerr := c.lifecycle.RecordSourceProgress(ctx, orgID, epoch, source, lastMode, total, c.now()); rerr != nil {
			c.logger.WarnContext(ctx, "record build source progress failed after retry; the cf_build_source_progress display row may stay stale until a future successful write (rows_projected accumulation itself is unaffected -- see runBuildPair's own doc comment)", "org_id", contextfabric.SanitizeLogAttr(orgID), "source", contextfabric.SanitizeLogAttr(source), "failure_class", contextfabric.SanitizeLogAttr(classifyOutcomeError(rerr)))
		}
	}
	// The graph is still being built aside from the active epoch: never a basis for a count comparison.
	c.graphCounts.markPair(orgID, source, false)
	if batches > 0 {
		c.observer.ObserveProjectionDrain(DrainOutcome{
			OrgID: orgID, Source: source, Batches: batches, Applied: applied, YieldReason: reason,
			Duration: c.now().Sub(started), At: c.now(), ExtraDrainDisabled: c.drainBudget <= 0,
		})
	}
	// The build phase reports its pair outcome under exactly the steady-state
	// contract -- see runPair, whose three states these mirror. It did not,
	// until a reviewer drove a source failing during a live build and watched
	// the summary print sources_failed:0 with the failing source unnamed. A
	// required source that is down is the one fact this line exists to
	// publish, and which PHASE it was down in does not make it less true.
	//
	// failed is decided by the tick's context and not by the yield reason,
	// for the reason lastErr exists above.
	_, buildFailed, buildBroke, buildStage := pairOutcomeOf(ctx, lastErr)
	if c.rebuildOwed(key) {
		rebuild = true
	}
	// A build that stopped with rows still to read is not "still building,
	// nothing to say": its tick left work, exactly as a steady-state drain's.
	if c.endedWithWorkLeft(reason, reading) {
		reading.workLeft = true
		c.logWorkLeft(ctx, orgID, source, batches, applied, reading.catchUp)
	}
	return batches > 0, buildFailed, withheld, rebuild, buildStage, buildBroke, reading
}

// classifyBuildCompletion maps one build tick's ProjectionRun onto design
// brief §3.3/item 5's four completion shapes:
//
//   - Applied && CompleteEnumeration: the source itself claims this batch
//     enumerated everything through the current cursor -- paged_final.
//   - Applied && !CompleteEnumeration: still paging; NOT terminal. The next
//     tick's own outcome is what eventually decides -- a source is never
//     penalized for not claiming CompleteEnumeration on every intermediate
//     page (episodes.go's own doc comment: only a from-scratch, untruncated
//     page claims it truthfully today).
//   - !Applied && PreviousCursor == "": nothing was EVER available for this
//     organization/source, from the very first tick -- empty_first_tick.
//   - !Applied && PreviousCursor != "": paged through some rows across
//     earlier ticks, now genuinely caught up -- cursor_exhausted. This is
//     the general-purpose exhaustion signal a multi-page source that never
//     claims CompleteEnumeration on its last page still reaches correctly.
func classifyBuildCompletion(run contextfabric.ProjectionRun) (mode contextfabric.BuildCompletionMode, terminal bool) {
	if run.Applied {
		if run.CompleteEnumeration {
			return contextfabric.BuildCompletionPagedFinal, true
		}
		return "", false
	}
	if run.PreviousCursor == "" {
		return contextfabric.BuildCompletionEmptyFirstTick, true
	}
	return contextfabric.BuildCompletionCursorExhausted, true
}

// workerFor constructs a contextfabric.ProjectionWorker bound to a specific
// checkpoint view -- always freshly, never from a precomputed map:
// NewProjectionWorker does no I/O, so there is no meaningful cost to
// constructing one per tick, and doing so is what lets ordinary ticks,
// build ticks, and any future epoch all share one code path with no
// epoch-keyed cache to keep coherent. c.workers (built once at construction
// time) exists ONLY to validate every configured source's wiring fails
// loudly at startup, never to be read at tick time.
func (c *Coordinator) workerFor(source string, checkpoints contextfabric.ProjectionCheckpointStore) (*contextfabric.ProjectionWorker, error) {
	return contextfabric.NewProjectionWorker(c.sources[source], c.backend, checkpoints, contextfabric.ProjectionWorkerOptions{Now: c.now})
}

// divergenceBackoffKey is a synthetic "source" name for reusing the
// coordinator's existing due()/recordBackoff() pair-scheduling gate
// (designed for ordinary (org, source) ticks in runPair) to also throttle
// CHAOS-3882 divergence-recovery attempts, one per organization. Prefixed
// with a NUL byte so it can never collide with a real SourcePair.Name --
// devhealthsource callers choose those freely, but never with an embedded
// NUL (the same separator runPair's own key already relies on being unique).
const divergenceBackoffKey = "\x00chaos3882-projection-liveness-divergence"

// checkpointStoreDiverged is the CHAOS-3882 liveness check: it reports
// whether ANY of orgID's configured sources shows checkpoint-vs-store
// divergence -- the durable Postgres checkpoint recorded a successful
// ApplyProjectionBatch for that source (BackendWatermark != ""), but the
// graph backend's own durable sentinel for that (org, source) is now
// CONFIRMED absent. This is exactly the CHAOS-3882 incident: a FalkorDB
// container restart lost the projected graph -- and the projection-time
// watermark node with it -- while the Postgres checkpoint, a wholly
// separate durable store, stayed advanced. Nothing then replayed, and ACR
// silently served resolution against an empty graph: an empty result set
// reads as "no candidates found" (clean no-match/clarification behavior),
// not as an outage.
//
// Cheap by construction: one Postgres checkpoint read and one single-node
// graph read (ProjectionWatermark -- the exact same MATCH-by-key lookup
// emitProjectionFreshness already performs for the CHAOS-3887 signal) per
// configured source. Never a graph scan.
//
// Deliberately conservative about what counts as "confirmed absent": only
// errors.Is(err, contextfabric.ErrProjectionWatermarkNotFound) -- the
// backend's durable, deliberate "no such sentinel" answer, see
// ProjectionBackend's doc comment -- counts. Any OTHER error (a transient
// dependency outage, a timeout) reports "not diverged" for that source,
// exactly like emitProjectionFreshness's own "unknown must never masquerade
// as needs rebuild" discipline: a flaky network blip must never trigger
// performRebuild's PurgeOrganization against organization data that is
// actually still fine.
//
// A source whose checkpoint was never durably applied to the backend
// (BackendWatermark == "", e.g. a never-projected organization, or one
// already reset by a prior rebuild) is never divergent -- there is nothing
// for the graph to have lost. This is what keeps this check silent on
// TestCHAOS3887_NeverProjectedOrgReportsUnknownNotStale's exact fixture: a
// backend watermark read failure alone, with no corroborating durable
// checkpoint claim, is not evidence of anything.
//
// The same reads also return the sources whose graph watermark names another
// batch than their checkpoint (CHAOS-12630), for realignToGraphWatermarks: no
// tick reads a checkpoint or a watermark twice for it. A diverged organization
// returns none; the rebuild resets every checkpoint.
func (c *Coordinator) checkpointStoreDiverged(ctx context.Context, orgID string, checkpoints contextfabric.ProjectionCheckpointStore) (bool, []graphRealign) {
	var realigns []graphRealign
	for _, source := range c.sourceNames {
		checkpoint, err := checkpoints.LoadProjectionCheckpoint(ctx, orgID, source)
		if err != nil {
			continue // cannot read the durable baseline; not evidence either way
		}
		if strings.TrimSpace(checkpoint.BackendWatermark) == "" {
			continue // never durably applied here, or already reset -- nothing to lose
		}
		watermark, err := c.backend.ProjectionWatermark(ctx, orgID, source)
		if err == nil && strings.TrimSpace(watermark.SourceVersion) != "" {
			// The backend still has its sentinel; healthy. It may name another
			// batch than the checkpoint (CHAOS-12630).
			if strings.TrimSpace(watermark.BackendWatermark) != "" && watermark.BackendWatermark != checkpoint.BackendWatermark {
				realigns = append(realigns, graphRealign{source: source, checkpoint: checkpoint, watermark: watermark})
			}
			continue
		}
		if err != nil && !errors.Is(err, contextfabric.ErrProjectionWatermarkNotFound) {
			continue // unknown (dependency error), not a confirmed divergence
		}
		return true, nil
	}
	return false, realigns
}

// graphRealign is one source whose graph watermark names another batch than its
// checkpoint, as checkpointStoreDiverged read the two (CHAOS-12630).
type graphRealign struct {
	source     string
	checkpoint contextfabric.ProjectionCheckpoint
	watermark  contextfabric.ProjectionWatermark
}

// realignToGraphWatermarks (CHAOS-12630) moves a source's checkpoint back to the
// graph's own watermark when the two name different batches. The graph writes its
// watermark node in the same batch apply as the batch's rows (falkorgraph
// writeWatermark), so the node says what the graph holds. The checkpoint lives in
// another store (Postgres) and is advanced after the apply. A graph that reloads an
// older copy of itself (FalkorDB restarted from a snapshot older than its last
// writes) keeps a watermark node, with the older batch's cursor, while the
// checkpoint keeps the newer one. checkpointStoreDiverged sees only a missing
// watermark, so before this the projector resumed from the checkpoint and the
// batches the graph lost were never walked again: on askdev-1, every row of 33
// hours of source stamps (CHAOS-12630).
//
// The cursor follows the graph; nothing else changes. Re-walking from the graph's
// cursor is safe both ways: if the graph is behind, the lost batches are walked
// again (every write is an idempotent merge); if the graph is ahead (its apply
// landed and the checkpoint's advance did not), nothing it holds is skipped. The
// source version stays the checkpoint's, so the version guard of the batch path
// decides as before. A graph watermark of another source version than the
// checkpoint's is not followed: the graph holds rows under another identity, and
// a re-walk under the checkpoint's would merge new rows beside them, which the
// version guard exists to stop. That is one WARN each tick and no move; the
// recovery is a rebuild. A watermark that cannot be read, or that the graph never
// wrote, decides nothing here: a missing one is checkpointStoreDiverged's case.
// It reads nothing: checkpointStoreDiverged read both stores in the same tick,
// under the same organization lock, and the move is a compare-and-swap on the
// checkpoint it read.
func (c *Coordinator) realignToGraphWatermarks(ctx context.Context, orgID string, checkpoints contextfabric.ProjectionCheckpointStore, realigns []graphRealign) {
	hash := orgIDHash(orgID)
	for _, r := range realigns {
		// Every key, and every value's sanitizer, is written out at each call:
		// the emit scan reads the keys (internal/cigates/emitscan R9) and the
		// sanitizer pin reads each value's own construction site.
		if r.checkpoint.SourceVersion != "" && r.watermark.SourceVersion != r.checkpoint.SourceVersion {
			c.logger.WarnContext(ctx, "context_fabric: the graph's watermark names a batch of another source version than its projection checkpoint; the checkpoint is not moved, and the organization needs a rebuild",
				"org_id_hash", contextfabric.SanitizeLogAttr(hash), "source", contextfabric.SanitizeLogAttr(r.source),
				"checkpoint_backend_watermark", contextfabric.SanitizeLogAttr(r.checkpoint.BackendWatermark), "graph_backend_watermark", contextfabric.SanitizeLogAttr(r.watermark.BackendWatermark),
				"checkpoint_source_version", contextfabric.SanitizeLogAttr(r.checkpoint.SourceVersion),
				"graph_source_version", contextfabric.SanitizeLogAttr(r.watermark.SourceVersion))
			continue
		}
		realigned := r.checkpoint
		realigned.Cursor = r.watermark.Cursor
		realigned.BackendWatermark = r.watermark.BackendWatermark
		realigned.UpdatedAt = c.now().UTC()
		if err := checkpoints.CompareAndSwapProjectionCheckpoint(ctx, r.checkpoint, realigned); err != nil {
			c.logger.WarnContext(ctx, "context_fabric: the graph's watermark differs from its projection checkpoint, and the checkpoint could not be moved to it; the next tick tries again",
				"org_id_hash", contextfabric.SanitizeLogAttr(hash), "source", contextfabric.SanitizeLogAttr(r.source),
				"checkpoint_backend_watermark", contextfabric.SanitizeLogAttr(r.checkpoint.BackendWatermark), "graph_backend_watermark", contextfabric.SanitizeLogAttr(r.watermark.BackendWatermark),
				"failure_class", contextfabric.SanitizeLogAttr(classifyOutcomeError(err)))
			continue
		}
		c.logger.WarnContext(ctx, "context_fabric: the graph's watermark differs from its projection checkpoint; the projection resumes from the graph's own watermark",
			"org_id_hash", contextfabric.SanitizeLogAttr(hash), "source", contextfabric.SanitizeLogAttr(r.source),
			"checkpoint_backend_watermark", contextfabric.SanitizeLogAttr(r.checkpoint.BackendWatermark), "graph_backend_watermark", contextfabric.SanitizeLogAttr(r.watermark.BackendWatermark))
	}
}

// LivenessCheck is the CHAOS-3882 readiness-path leg of the same liveness
// signal Tick already checks at startup (Run's first loop iteration) and on
// every poll interval: it lets cmd/acr-projector's /readyz probe (see
// api.ReadinessCheck) surface checkpoint-vs-store divergence immediately,
// rather than an operator only finding out from the tick logs. Read-only --
// it never purges or resets anything itself; ordinary Tick scheduling
// (recoverFromDivergence, under the org lock) remains the only place
// recovery actually happens, so a readiness probe running concurrently with
// a tick can never race a rebuild.
//
// Cheap the same way checkpointStoreDiverged is: bounded by the configured
// organization allowlist, one Postgres read and one single-node graph read
// per (org, source), never a graph scan. A deployment with a very large
// allowlist should poll /readyz less often, not avoid this check -- the
// alternative is the CHAOS-3882 incident itself: a healthy-looking probe
// while resolution is silently served against an empty graph.
func (c *Coordinator) LivenessCheck(ctx context.Context) error {
	var diverged []string
	// Snapshot, never the live slice: this runs on the readiness-probe
	// goroutine while Tick's refreshOrgs may be replacing it (CHAOS-6182).
	// Read-only here too -- a readiness probe never triggers discovery.
	for _, orgID := range c.orgs() {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if orgDiverged, _ := c.checkpointStoreDiverged(ctx, orgID, c.resolveOrgCheckpoints(ctx, orgID)); orgDiverged {
			diverged = append(diverged, orgIDHash(orgID))
		}
	}
	if len(diverged) == 0 {
		return nil
	}
	// Content-safe: org_id_hash values only, joined into the error text --
	// never a raw organization identifier, matching every other CHAOS-3882
	// signal's discipline.
	return fmt.Errorf("projection checkpoint-store divergence pending recovery for %d organization(s): %s", len(diverged), strings.Join(diverged, ","))
}

// recoverFromDivergence drives the CHAOS-3882 recovery for an organization
// checkpointStoreDiverged flagged. It reuses performRebuild -- the SAME
// crash-resumable, idempotent purge-then-reset-checkpoints-then-invalidate-
// reuse sequence an explicit `acr-projector rebuild --org` already runs --
// rather than inventing a second, parallel recovery mechanism: a fresh
// PurgeOrganization against a graph the backend already confirms is empty
// is a documented no-op (PurgeOrganization's own doc comment), and resetting
// every source's checkpoint is precisely "invalidate the checkpoint so the
// normal replay machinery re-projects" -- the ticket's own framing.
//
// Never a rebuild loop: a successful performRebuild resets EVERY configured
// source's checkpoint (resetAllCheckpoints), which clears BackendWatermark
// back to "" for all of them -- so checkpointStoreDiverged reports false
// again on the very next tick purely as a side effect of the fix, with no
// separate "already recovered" bit to maintain. The divergenceBackoffKey gate
// below exists for the OTHER case: a performRebuild attempt that itself
// fails (e.g. the backend is genuinely down) must not be retried on every
// poll tick with no backoff -- it reuses the same due()/recordBackoff()
// pair-scheduling gate runPair already relies on for ordinary tick failures,
// rather than adding a second backoff table.
//
// Every log line here is content-safe: org_id_hash and a bounded failure
// class only, matching classifyOutcomeError's closed vocabulary -- never a
// raw organization identifier or dependency error text.
func (c *Coordinator) recoverFromDivergence(scope *orgScope, orgID string) {
	key := orgID + "\x00" + divergenceBackoffKey
	if !c.due(key) {
		scope.record(scope.stats.recordBackoff)
		return
	}
	hash := orgIDHash(orgID)
	// LOUD and unconditional (Error, not Debug/Info): this is an active
	// incident signal -- the durable checkpoint says data was projected and
	// the graph backend says otherwise -- not routine scheduling chatter.
	c.logger.ErrorContext(scope.logCtx(), "context_fabric: projection checkpoint-store divergence detected (CHAOS-3882); the durable checkpoint outran the graph backend's own state -- triggering automatic recovery instead of serving resolution against a silently empty or stale graph",
		"org_id_hash", contextfabric.SanitizeLogAttr(hash))
	err := scope.run(func(ctx context.Context) error { return c.performRebuild(ctx, orgID) })
	c.recordBackoff(key, err)
	scope.record(scope.stats.recordDivergenceRecovered)
	if err != nil {
		c.logger.ErrorContext(scope.logCtx(), "context_fabric: automatic projection-liveness recovery failed; will retry with backoff",
			"org_id_hash", contextfabric.SanitizeLogAttr(hash), "failure_class", contextfabric.SanitizeLogAttr(classifyOutcomeError(err)))
		return
	}
	c.logger.WarnContext(scope.logCtx(), "context_fabric: automatic projection-liveness recovery completed; every configured source's checkpoint was reset and replay will resume on the next tick",
		"org_id_hash", contextfabric.SanitizeLogAttr(hash))
}

// recoverFromDivergenceLifecycle is recoverFromDivergence's CHAOS-3898
// S2a-2 replacement (design brief item 8's MANDATORY conversion of the
// CHAOS-3882 recovery path): it opens a build-aside epoch (beginLifecycleBuild)
// instead of purging the organization's serving graph in place. The SAME
// divergenceBackoffKey gate throttles a failing attempt; a SUCCEEDING
// beginLifecycleBuild call needs no "already recovered" bit either -- once
// the build flips, runOrgLifecycle's steady branch resolves the NEW active
// epoch and checkpointStoreDiverged naturally reports false again, the same
// way resetAllCheckpoints made the legacy path self-clearing.
func (c *Coordinator) recoverFromDivergenceLifecycle(scope *orgScope, orgID string) {
	key := orgID + "\x00" + divergenceBackoffKey
	if !c.due(key) {
		scope.record(scope.stats.recordBackoff)
		return
	}
	hash := orgIDHash(orgID)
	capped, released := c.refusedBuildsCapped(scope, orgID)
	if released {
		c.logger.WarnContext(scope.logCtx(), "context_fabric: refused build count released because the source version set changed; automatic recovery proceeds",
			"org_id_hash", contextfabric.SanitizeLogAttr(hash))
	}
	if capped {
		scope.refusedCapped = true
		scope.record(scope.stats.recordDivergenceRecovered)
		c.logger.WarnContext(scope.logCtx(), "context_fabric: automatic recovery withheld; the refused build cap is reached for this organization's source versions",
			"org_id_hash", contextfabric.SanitizeLogAttr(hash), "max_refused_builds", c.maxRefusedBuilds)
		return
	}
	c.logger.ErrorContext(scope.logCtx(), "context_fabric: projection checkpoint-store divergence detected (CHAOS-3882); the durable checkpoint outran the graph backend's own state -- triggering automatic build-aside recovery instead of serving resolution against a silently empty or stale graph",
		"org_id_hash", contextfabric.SanitizeLogAttr(hash))
	var opened bool
	err := scope.run(func(ctx context.Context) error {
		var e error
		opened, e = c.beginLifecycleBuild(ctx, orgID)
		return e
	})
	c.recordBackoff(key, err)
	scope.record(scope.stats.recordDivergenceRecovered)
	if err != nil {
		c.logger.ErrorContext(scope.logCtx(), "context_fabric: automatic projection-liveness recovery failed to open a build-aside epoch; will retry with backoff",
			"org_id_hash", contextfabric.SanitizeLogAttr(hash), "failure_class", contextfabric.SanitizeLogAttr(classifyOutcomeError(err)))
		return
	}
	if !opened {
		// beginLifecycleBuild already logged WHY (a build already in
		// progress, or the organization isn't in a rebuildable state right
		// now, e.g. a post-flip grace window) -- nothing NEW happened this
		// tick, so don't claim otherwise (CHAOS-4208: this used to fire the
		// WARN below unconditionally, including when the CAS was refused
		// for an unrelated reason and no epoch was opened).
		return
	}
	c.logger.WarnContext(scope.logCtx(), "context_fabric: automatic projection-liveness recovery opened a build-aside epoch; replay will proceed over subsequent ticks",
		"org_id_hash", contextfabric.SanitizeLogAttr(hash))
}

// budgetSpentReason picks the yield reason once a source's drain budget is
// spent right after an applied batch. A batch that completed enumeration says
// nothing remains. Otherwise ONE non-applying peek asks the source whether a
// further batch exists: available -> budget_exceeded, not available ->
// exhausted. The peek is not an apply: it never advances the checkpoint and
// never counts against the budget, so the per-source apply bound is unchanged.
// A peek that errors is unknown, so the conservative budget_exceeded stands.
func (c *Coordinator) budgetSpentReason(ctx context.Context, worker *contextfabric.ProjectionWorker, orgID, source string, complete bool) DrainYieldReason {
	if complete {
		return DrainYieldExhausted
	}
	if c.drainBudget <= 0 {
		// Extra draining is disabled: the one-batch-per-tick pacing has no
		// budget to report on, so no extra source read is spent on it.
		return DrainYieldBudgetExceeded
	}
	available, known, err := worker.PeekAvailable(ctx, orgID, source)
	if !known && err == nil {
		return DrainYieldBudgetExceeded // source cannot peek side-effect free: unknown
	}
	if err != nil {
		c.logger.WarnContext(ctx, "projection budget-exit peek failed; reporting budget_exceeded", "org_id", contextfabric.SanitizeLogAttr(orgID), "source", contextfabric.SanitizeLogAttr(source), "failure_class", contextfabric.SanitizeLogAttr(classifyOutcomeError(err)))
		return DrainYieldBudgetExceeded
	}
	if !available {
		return DrainYieldExhausted
	}
	return DrainYieldBudgetExceeded
}

func (c *Coordinator) budgetSpentReasonFor(ctx context.Context, orgID, source string, checkpoints contextfabric.ProjectionCheckpointStore, complete bool) DrainYieldReason {
	if complete {
		return DrainYieldExhausted
	}
	if c.drainBudget <= 0 {
		return DrainYieldBudgetExceeded
	}
	worker, err := c.workerFor(source, checkpoints)
	if err != nil {
		return DrainYieldBudgetExceeded
	}
	return c.budgetSpentReason(ctx, worker, orgID, source, false)
}

// pairReading is what a pair's drain left behind besides its verdict: the
// source's trailing-window pass and catch-up as the last attempt read them,
// and whether the drain ended with work left.
type pairReading struct {
	window   contextfabric.ProjectionWindowPass
	catchUp  contextfabric.ProjectionCatchUp
	workLeft bool
}

// endedWithWorkLeft says a pair's drain, steady state or build, stopped with
// rows still to read. Two readings say so. The source says it: its last read
// stopped with rows beyond it (WorkAhead), whatever made the drain stop, so a
// read that ends without a batch and a drain of one attempt per tick are both
// covered. Or the drain says it: budget_exceeded is the one yield reason that
// says a further batch exists (a peek proved it) or could not be ruled out.
// With extra draining disabled that reason is a constant and proves nothing,
// so there only the source's word counts.
func (c *Coordinator) endedWithWorkLeft(reason DrainYieldReason, reading pairReading) bool {
	return reading.catchUp.WorkAhead || (reason == DrainYieldBudgetExceeded && c.drainBudget > 0)
}

// catchUpLagSeconds is the distance between a cursor and now. Negative means
// unknown: the source could not place the cursor on its clock.
func catchUpLagSeconds(now time.Time, catchUp contextfabric.ProjectionCatchUp) int64 {
	if !catchUp.CursorKnown {
		return -1
	}
	lag := int64(now.Sub(catchUp.CursorAt).Seconds())
	if lag < 0 {
		return 0
	}
	return lag
}

// logWorkLeft writes the line of a pair that ended the tick with work left:
// how far its cursor is behind, and how far from the edge of its catch-up
// pass. -1 means the source did not say.
func (c *Coordinator) logWorkLeft(ctx context.Context, orgID, source string, batches, applied int, catchUp contextfabric.ProjectionCatchUp) {
	cursorAt, passEdge, toEdge := "", "", int64(-1)
	if catchUp.CursorKnown {
		cursorAt = catchUp.CursorAt.UTC().Format(time.RFC3339Nano)
	}
	if catchUp.PassOpen {
		passEdge = catchUp.PassEdge.UTC().Format(time.RFC3339Nano)
		if catchUp.CursorKnown {
			toEdge = int64(catchUp.PassEdge.Sub(catchUp.CursorAt).Seconds())
			if toEdge < 0 {
				toEdge = 0
			}
		}
	}
	c.logger.InfoContext(ctx, "context_fabric: projection pair ended the tick with work left",
		"org_id", contextfabric.SanitizeLogAttr(orgID), "source", contextfabric.SanitizeLogAttr(source),
		"batches", batches, "applied", applied,
		"cursor_known", catchUp.CursorKnown, "cursor_at", contextfabric.SanitizeLogAttr(cursorAt),
		"lag_seconds", catchUpLagSeconds(c.now(), catchUp),
		"pass_open", catchUp.PassOpen, "pass_edge", contextfabric.SanitizeLogAttr(passEdge),
		"remaining_to_edge_seconds", toEdge)
}

// runPairOnce attempts exactly ONE RunOnce call for (orgID, source),
// gated by the due()/recordBackoff per-pair schedule -- the same
// single-attempt body this function always was before CHAOS-3826.
// evaluated is false only when due() refused the attempt outright;
// applied mirrors ProjectionRun.Applied (a batch existed and was
// projected -- the signal runPair's drain loop keeps going on); err
// reports a RunOnce/worker-construction failure (a distinct yield reason
// from "no more work", even though both currently leave applied false)
// -- returned as the concrete error, not a bool, so runPair (Codex round-2
// F2) can classify cancellation by inspecting THIS error's own identity
// rather than the ambient ctx.Err(), which could coincidentally be set by
// an unrelated cancellation and mislabel a genuine backend error.
func (c *Coordinator) runPairOnce(ctx context.Context, orgID, source string, epoch int64, checkpoints contextfabric.ProjectionCheckpointStore) (evaluated, applied bool, err error, stale, withheldByBackoff, complete bool, reading pairReading) {
	key := pairStateKey(orgID, epoch, source)
	// ONE clock read decides both "may it attempt" and "is it withheld by its
	// own failure backoff" -- see dueState's own doc comment for the race two
	// reads opened.
	observed, observedOK := c.hydrateRebuildOwed(ctx, key, orgID, source, checkpoints)
	due, withheld, withheldRebuild := c.dueState(key)
	if !due {
		return false, false, nil, withheldRebuild, withheld, false, pairReading{}
	}
	started := c.now()
	worker, werr := c.workerFor(source, checkpoints)
	if werr != nil {
		c.recordBackoff(key, werr)
		c.logger.WarnContext(ctx, "projection worker construction failed", "org_id", contextfabric.SanitizeLogAttr(orgID), "source", contextfabric.SanitizeLogAttr(source), "failure_class", contextfabric.SanitizeLogAttr(classifyOutcomeError(werr)))
		return true, false, werr, false, false, false, pairReading{}
	}
	run, runErr := worker.RunOnce(ctx, orgID, source)
	outcome := Outcome{OrgID: orgID, Source: source, Run: run, Err: runErr, Duration: c.now().Sub(started), At: c.now()}
	c.recordBackoff(key, runErr)
	c.persistRebuildOwed(ctx, key, orgID, source, checkpoints, runErr, observed, observedOK)
	c.observer.ObserveProjectionOutcome(outcome)
	if runErr != nil {
		c.logger.WarnContext(ctx, "projection pair failed", "org_id", contextfabric.SanitizeLogAttr(orgID), "source", contextfabric.SanitizeLogAttr(source), "failure_class", contextfabric.SanitizeLogAttr(classifyOutcomeError(runErr)), "duration_ms", outcome.Duration.Milliseconds())
		return true, false, runErr, c.rebuildOwed(key), false, false, pairReading{}
	}
	if run.Applied {
		c.clearRebuildOwed(key)
		c.logger.InfoContext(ctx, "projection batch applied", "org_id", contextfabric.SanitizeLogAttr(orgID), "source", contextfabric.SanitizeLogAttr(source), "batch_id", contextfabric.SanitizeLogAttr(run.BatchID), "backend_watermark", contextfabric.SanitizeLogAttr(run.BackendWatermark), "duration_ms", outcome.Duration.Milliseconds())
	}
	// CHAOS-3887 (H1): computed and logged regardless of run.Applied/err --
	// the whole point is that the prior guard (projector.go RunOnce) only
	// ever compared checkpoint SourceVersion against a batch's SourceVersion
	// INSIDE the available==true branch, so a dormant organization (no new
	// rows, available=false, no error) got no freshness signal at all.
	// complete: the applied batch itself claims the source has nothing more, so
	// a drain that stops here has no backlog whatever its budget says.
	freshnessStale := c.emitProjectionFreshness(ctx, orgID, source)
	return true, run.Applied, nil, freshnessStale || c.rebuildOwed(key), false, run.Applied && run.CompleteEnumeration, pairReading{window: run.WindowPass, catchUp: run.CatchUp}
}

// runPair drains (org, source)'s pending batches within THIS tick
// (CHAOS-3826): after a batch applies and NextProjectionBatch still has
// more available, the next batch is fetched immediately under the SAME
// org lock instead of waiting a full poll interval -- the drip-feed this
// ticket exists to close. The first attempt always runs (due()-gated
// only), preserving every configured source's pre-3826 per-tick freshness
// cadence regardless of budget; only ADDITIONAL attempts spend budget.
// Also reports the CHAOS-3887 freshness classification back to runOrg for
// the per-tick fleet aggregate: evaluated is true when this pair was
// actually checked this tick (it was due), and stale is true when the
// LAST attempt's check found a producer-identity drift pending rebuild.
// budget is a POINTER to a per-source counter (CHAOS-7171: runOrgLegacy/
// runOrgLifecycle hand each source a fresh c.drainBudget; a shared counter
// let the first source starve later ones). Bounding each source keeps this
// ORGANIZATION's runOrg call bounded (sources x budget), so it cannot starve other organizations dispatched
// in the same Tick (Tick.wg.Wait blocks the next poll on every dispatched
// runOrg returning). The 200-row page cap (batch size) is unchanged --
// only the inter-batch idle inside one tick is removed.
func (c *Coordinator) runPair(ctx context.Context, orgID, source string, epoch int64, checkpoints contextfabric.ProjectionCheckpointStore, budget *int) (evaluated, stale, failed, withheld bool, pairStage contextfabric.PairStage, pairBroke bool, reading pairReading, yieldErr error) {
	started := c.now()
	batches, applied := 0, 0
	reason := DrainYieldExhausted
	var lastErr error
	for {
		pairEvaluated, pairApplied, pairErr, pairStale, pairWithheld, pairComplete, pairReadingNow := c.runPairOnce(ctx, orgID, source, epoch, checkpoints)
		if !pairEvaluated {
			if batches == 0 {
				// Nothing ran at all. If the pair is serving its own
				// failure backoff, that is not silence -- it is the
				// previous failure still in force, and the summary has to
				// keep saying so on every tick. The withheld fact comes
				// from the SAME clock read that refused the attempt, so
				// the two can no longer disagree.
				return false, pairStale, false, pairWithheld, "", false, pairReading{}, nil
			}
			break
		}
		evaluated = true
		// The LAST attempt's reading, overwritten: the pass state and the
		// cursor are facts about where the drain stopped. An attempt that
		// failed reports none.
		reading = pairReadingNow
		// failed describes THIS attempt, overwritten rather than OR-ed:
		// a drain whose later attempt succeeds has recovered within the
		// tick, and reporting it as failed would make the disclosure fire
		// on ordinary transient blips. The inverse (an early success
		// followed by a failure) leaves failed true, which is correct --
		// the pair ended this tick unable to read its source. Cancellation
		// is not a source failure and is excluded below.
		// Decided by the TICK's context, not by this error's identity -- the
		// same rule observe() uses, and the last place the identity check
		// survived. A source returning context.Canceled while the tick is
		// live has FAILED and must be counted and named; only a genuinely
		// cancelled tick makes an error not-a-failure, and that case is
		// truncation, which observe() records.
		// The split: only the SOURCE's own error may name the source.
		_, failed, pairBroke, pairStage = pairOutcomeOf(ctx, pairErr)
		// Codex round-3 F1: OR across every attempt this drain makes, never
		// overwrite. Before CHAOS-3826's in-tick draining, runPair made
		// exactly ONE attempt per tick, so assignment and OR were
		// equivalent; now a drain can make several attempts, and an
		// attempt that errors out reports pairStale=false unconditionally
		// (runPairOnce never reaches the freshness check on an error) --
		// plain assignment let that false overwrite a REAL staleness
		// signal an earlier attempt in the SAME tick already found,
		// silently clearing runOrg's per-tick freshness aggregate
		// (tickFreshnessStats) to "OK" despite the tick having genuinely
		// observed drift.
		stale = stale || pairStale
		lastErr = pairErr
		batches++
		if pairApplied {
			applied++
		}
		switch {
		// Codex round-2 F2 (refining round-1 F3): classify on whether
		// pairErr ITSELF is a cancellation, not on the ambient ctx.Err().
		// Checking ctx.Err() independently could misclassify a genuine
		// concrete backend error as DrainYieldContextDone if ctx happened
		// to also be cancelled (e.g. process shutdown) at the moment of
		// the check, hiding the real failure from drain telemetry --
		// recordBackoff (inside runPairOnce) still sees the real error
		// either way, so retry/backoff behavior is unaffected.
		// Classified by the SAME predicate the summary uses. They disagreed
		// once -- the line named a source failed while this said the pair
		// merely yielded to a cancelled context, about one event -- and two
		// of our own outputs contradicting each other is worse than either
		// being wrong alone.
		case pairErr != nil && truncatedBy(ctx, pairErr):
			reason = DrainYieldContextDone
		case pairErr != nil:
			reason = DrainYieldError
		case !pairApplied:
			reason = DrainYieldExhausted
		case ctx.Err() != nil:
			reason = DrainYieldContextDone
		case budget == nil || *budget <= 0:
			// budget_exceeded means work may remain (a peeker proved it, or
			// the source has no peeker and the answer is unknown). A batch
			// that itself completed enumeration says none does.
			reason = c.budgetSpentReasonFor(ctx, orgID, source, checkpoints, pairComplete)
		default:
			*budget--
			continue
		}
		break
	}
	c.graphCounts.markPair(orgID, source, batches > 0 && lastErr == nil && reason == DrainYieldExhausted)
	if batches > 0 {
		c.observer.ObserveProjectionDrain(DrainOutcome{
			OrgID: orgID, Source: source, Batches: batches, Applied: applied, YieldReason: reason,
			Duration: c.now().Sub(started), At: c.now(), ExtraDrainDisabled: c.drainBudget <= 0,
		})
	}
	// The drain's own last error, handed to scope.observe -- which decides
	// truncation from the TICK's context at that moment, not from this
	// error's identity. A source returning context.Canceled under a live
	// tick has failed and is named as a failing source; a cancellation with
	// no error of its own is still caught, because the context is what is
	// read.
	if c.endedWithWorkLeft(reason, reading) {
		reading.workLeft = true
		c.logWorkLeft(ctx, orgID, source, batches, applied, reading.catchUp)
	}
	return evaluated, stale, failed, false, pairStage, pairBroke, reading, lastErr
}

// emitProjectionFreshness is the CHAOS-3887 (H1) per-org, per-source
// freshness signal: it reads the durably-written falkorgraph
// ProjectionWatermark (SourceVersion + projected_at per org/source) --
// previously written on every successful apply and read only by the
// acr-projector /readyz probe, which discards the value -- and compares its
// SourceVersion against the source's CURRENT producer SourceVersion.
//
// Unlike the ProjectionWorker.RunOnce guard this signal is not gated on
// batch availability: it runs for every (org, source) pair this tick
// actually evaluates, including a dormant organization that has no new
// rows and so never builds a batch. That is precisely the gap this ticket
// closes -- a dormant organization's already-projected nodes staying
// computed under stale producer logic, with no signal distinguishing it
// from a freshly-projected one.
//
// stale reports true only when both a durable watermark and the source's
// current version are known AND they differ. No watermark yet (a
// never-projected organization/source) and no known current version (a
// source that does not implement ProjectionSourceVersion) both report
// stale=false -- "unknown" must never masquerade as "needs rebuild".
//
// Content-safe: every field is a count, version string, bool, or the
// one-way org_id_hash -- never a raw organization identifier or any
// projected row content.
func (c *Coordinator) emitProjectionFreshness(ctx context.Context, orgID, source string) bool {
	watermark, err := c.backend.ProjectionWatermark(ctx, orgID, source)
	hash := orgIDHash(orgID)
	if err != nil || strings.TrimSpace(watermark.SourceVersion) == "" {
		// Not found (never durably projected yet) and a real read failure
		// are deliberately not distinguished here (codex-round style
		// discipline: no raw error text, and Coordinator has no
		// backend-specific sentinel to classify by without coupling this
		// backend-agnostic scheduler to one ProjectionBackend
		// implementation's error types). Either way there is no durable
		// baseline to compare against this tick, so nothing further to
		// report but "unknown".
		c.logger.DebugContext(ctx, "context_fabric: projection freshness unknown; no durable watermark yet",
			"org_id_hash", contextfabric.SanitizeLogAttr(hash), "source", contextfabric.SanitizeLogAttr(source))
		return false
	}
	current := currentSourceVersion(c.sources[source])
	staleFields := []any{
		"org_id_hash", contextfabric.SanitizeLogAttr(hash), "source", contextfabric.SanitizeLogAttr(source),
		"checkpoint_source_version", contextfabric.SanitizeLogAttr(watermark.SourceVersion), "current_source_version", contextfabric.SanitizeLogAttr(current),
	}
	if strings.TrimSpace(current) == "" {
		// Source does not implement the optional ProjectionSourceVersion
		// capability -- no code-current baseline to compare the durable
		// watermark against, so staleness is unknown, not false-positive.
		c.logger.DebugContext(ctx, "context_fabric: projection freshness unknown; source does not report a current version", staleFields...)
		return false
	}
	stale := watermark.SourceVersion != current
	ageSeconds := c.now().UTC().Sub(watermark.ProjectedAt.UTC()).Seconds()
	if ageSeconds < 0 {
		ageSeconds = 0
	}
	fields := append(staleFields, "stale", stale, "projected_at_age_seconds", ageSeconds)
	if stale {
		c.logger.WarnContext(ctx, "context_fabric: projection freshness stale; rebuild required", fields...)
	} else {
		c.logger.DebugContext(ctx, "context_fabric: projection freshness", fields...)
	}
	return stale
}

// resolveOrgCheckpoints returns the checkpoint-store VIEW an ordinary
// (non-build) operation for orgID should read -- the organization's current
// ACTIVE epoch's own set (design brief §3.4), or c.checkpoints (epoch 0)
// when Lifecycle is unconfigured or the organization has never migrated
// (no lifecycle row, or ActiveEpoch == 0 -- the SAME legacy row set either
// way, since epoch 0 IS c.checkpoints' own rows). Used by LivenessCheck,
// which -- unlike runOrgLifecycle -- has no already-fetched lifecycle row
// to reuse.
func (c *Coordinator) resolveOrgCheckpoints(ctx context.Context, orgID string) contextfabric.ProjectionCheckpointStore {
	if c.lifecycle == nil {
		return c.checkpoints
	}
	row, found, err := c.lifecycle.Get(ctx, orgID)
	if err != nil || !found || row.ActiveEpoch == 0 {
		return c.checkpoints
	}
	return c.epochCheckpoints(row.ActiveEpoch)
}

// recordCheckpointEpochState emits cf_checkpoint_epoch_state (design brief
// §5b) for one (org, epoch): a no-op when LifecycleTelemetry is unconfigured.
// cursorAge is the MAX age across every configured source's checkpoint for
// this epoch -- "how stale is the least-fresh source", the more
// operationally meaningful aggregate for an "at a glance" signal than a
// per-source breakdown the interface's own (org, epoch) shape does not
// carry.
func (c *Coordinator) recordCheckpointEpochState(ctx context.Context, orgID string, epoch int64, state contextfabric.CheckpointEpochState, checkpoints contextfabric.ProjectionCheckpointStore) {
	if c.lifecycleTelem == nil {
		return
	}
	var maxAge time.Duration
	for _, source := range c.sourceNames {
		checkpoint, err := checkpoints.LoadProjectionCheckpoint(ctx, orgID, source)
		if err != nil || checkpoint.UpdatedAt.IsZero() {
			continue
		}
		age := c.now().Sub(checkpoint.UpdatedAt)
		if age < 0 {
			age = 0
		}
		if age > maxAge {
			maxAge = age
		}
	}
	c.lifecycleTelem.RecordCheckpointEpochState(ctx, orgID, epoch, state, maxAge)
}

// sweepRetirements drives every due epoch retirement to completion (design
// brief §3.5), once per Tick, after the ordinary per-org pass -- a no-op
// when RetireScheduler is unconfigured. Bounded by the SAME organization
// allowlist every other entry point enforces (allowsOrg's own doc comment):
// a replica group scoped to a subset of organizations must never retire an
// epoch belonging to one it was not configured to project.
func (c *Coordinator) sweepRetirements(ctx context.Context) {
	if c.retireScheduler == nil {
		return
	}
	due, err := c.retireScheduler.DueRetirements(ctx)
	if err != nil {
		c.logger.WarnContext(ctx, "list due epoch retirements failed", "failure_class", contextfabric.SanitizeLogAttr(classifyOutcomeError(err)))
		return
	}
	for _, retirement := range due {
		if ctx.Err() != nil {
			return
		}
		if !c.allowsOrg(retirement.OrgID) {
			continue
		}
		c.retireOne(ctx, retirement.OrgID, retirement.Epoch)
	}
}

// retireOne drives ONE (org, epoch) retirement under the SAME per-organization
// single-flight discipline (in-process mutex + OrgLocker) every other
// per-org operation in this file already has -- so a retirement can never
// run concurrently with a build/flip/rollback for the SAME organization,
// even though RetireScheduler's own CAS machinery independently prevents a
// double-delete.
func (c *Coordinator) retireOne(ctx context.Context, orgID string, epoch int64) {
	mutexAny, _ := c.orgMu.LoadOrStore(orgID, &sync.Mutex{})
	mutex := mutexAny.(*sync.Mutex)
	if !mutex.TryLock() {
		return // an ordinary tick or build for this organization is in flight; retry next sweep
	}
	defer mutex.Unlock()

	unlock, err := c.locker.Lock(ctx, orgID)
	if err != nil {
		if !errors.Is(err, ErrOrgLocked) {
			c.logger.WarnContext(ctx, "acquire organization lock for retirement failed", "org_id", contextfabric.SanitizeLogAttr(orgID), "failure_class", contextfabric.SanitizeLogAttr(classifyOutcomeError(err)))
		}
		return
	}
	defer func() {
		if unlockErr := unlock(); unlockErr != nil {
			c.logger.WarnContext(ctx, "organization unlock failed after retirement", "org_id", contextfabric.SanitizeLogAttr(orgID), "failure_class", contextfabric.SanitizeLogAttr(classifyOutcomeError(unlockErr)))
		}
	}()
	if err := c.retireScheduler.RunOne(ctx, orgID, epoch); err != nil {
		c.logger.WarnContext(ctx, "retire epoch failed", "org_id", contextfabric.SanitizeLogAttr(orgID), "epoch", epoch, "failure_class", contextfabric.SanitizeLogAttr(classifyOutcomeError(err)))
		return
	}
	c.logger.InfoContext(ctx, "context_fabric: epoch retired", "org_id", contextfabric.SanitizeLogAttr(orgID), "epoch", epoch)
}

// sweepGraceExpirations transitions every configured organization whose
// lifecycle row is LifecycleStatusGrace with an elapsed GraceDeadline into
// begin_retire (design brief §3.1 step 5): the point of no return, creating
// the grace_expired EpochRetirement record RetireScheduler later drains.
// Bounded by the SAME organization allowlist LivenessCheck iterates, one
// Postgres read per organization -- a no-op when Lifecycle is unconfigured.
func (c *Coordinator) sweepGraceExpirations(ctx context.Context) {
	if c.lifecycle == nil {
		return
	}
	for _, orgID := range c.orgs() {
		if ctx.Err() != nil {
			return
		}
		c.tryBeginRetire(ctx, orgID)
	}
}

// tryBeginRetire attempts begin_retire for orgID under the SAME per-organization
// single-flight discipline every other per-org operation in this file has.
// A non-grace status, a not-yet-elapsed deadline, or a lock held by an
// in-flight tick/build for this organization are all ordinary, expected
// outcomes -- silently skipped, retried on the next tick -- never logged as
// failures.
func (c *Coordinator) tryBeginRetire(ctx context.Context, orgID string) {
	mutexAny, _ := c.orgMu.LoadOrStore(orgID, &sync.Mutex{})
	mutex := mutexAny.(*sync.Mutex)
	if !mutex.TryLock() {
		return
	}
	defer mutex.Unlock()
	unlock, err := c.locker.Lock(ctx, orgID)
	if err != nil {
		return
	}
	defer func() {
		if unlockErr := unlock(); unlockErr != nil {
			c.logger.WarnContext(ctx, "organization unlock failed after grace-expiration sweep", "org_id", contextfabric.SanitizeLogAttr(orgID), "failure_class", contextfabric.SanitizeLogAttr(classifyOutcomeError(unlockErr)))
		}
	}()

	row, found, err := c.lifecycle.Get(ctx, orgID)
	if err != nil {
		c.logger.WarnContext(ctx, "read graph lifecycle row failed during grace sweep", "org_id", contextfabric.SanitizeLogAttr(orgID), "failure_class", contextfabric.SanitizeLogAttr(classifyOutcomeError(err)))
		return
	}
	if !found || row.Status != contextfabric.LifecycleStatusGrace || row.GraceDeadline == nil {
		return
	}
	now := c.now()
	if now.Before(*row.GraceDeadline) {
		return
	}
	_, retirement, err := c.lifecycle.BeginRetire(ctx, orgID, row.ActiveEpoch, now, false)
	if err != nil {
		// ErrLifecycleTransitionRefused/ErrLifecycleConflict are ordinary
		// races (a concurrent rollback won, or the deadline moved) -- only
		// anything else is worth a warning.
		if !errors.Is(err, contextfabric.ErrLifecycleTransitionRefused) && !errors.Is(err, contextfabric.ErrLifecycleConflict) {
			c.logger.WarnContext(ctx, "begin retire failed", "org_id", contextfabric.SanitizeLogAttr(orgID), "failure_class", contextfabric.SanitizeLogAttr(classifyOutcomeError(err)))
		}
		return
	}
	c.logger.InfoContext(ctx, "context_fabric: grace window elapsed; epoch queued for retirement", "org_id", contextfabric.SanitizeLogAttr(orgID), "epoch", retirement.Epoch)
}

// currentSourceVersion reads the CHAOS-3887 optional
// contextfabric.ProjectionSourceVersion capability off source, returning ""
// when source is nil or does not implement it -- the caller treats that as
// "unknown", never as a mismatch.
func currentSourceVersion(source contextfabric.ProjectionSource) string {
	versioned, ok := source.(contextfabric.ProjectionSourceVersion)
	if !ok {
		return ""
	}
	return versioned.CurrentProjectionSourceVersion()
}

// orgIDHash one-way hashes orgID for telemetry (CHAOS-3887 corpus safety):
// counts/enums/versions/hashes/bools only, never a raw organization
// identifier. Same construction (SHA-256, first 6 bytes, hex) as
// devhealthsource's redactOrg -- this package cannot import devhealthsource
// (which itself imports contextfabric) without a cycle, so the scheme is
// duplicated rather than shared, not reinvented.
func orgIDHash(orgID string) string {
	sum := sha256.Sum256([]byte(orgID))
	return hex.EncodeToString(sum[:6])
}

func (c *Coordinator) due(key string) bool {
	due, _, _ := c.dueState(key)
	return due
}

// dueState answers "may this pair attempt now" and "is it being withheld by
// its own failure backoff" from ONE clock read, under ONE lock.
//
// They used to be two calls -- due() here and inFailureBackoff() in runPair --
// each taking its own c.now(). A backoff expiring BETWEEN those two reads
// made due() refuse the attempt while inFailureBackoff() answered false, so
// the pair came out unevaluated, unfailed AND unwithheld: it appeared in no
// counter at all, and a healthy sibling then carried the organization to
// orgs_ok while the failing source was never retried that tick. A reviewer
// reproduced it with a deterministic clock. Two reads deciding one question
// is the defect; one read deciding both is the fix.
// pairOutcomeOf classifies ONE pair error into the three things the freshness
// summary discloses. It is the only place that decision is made.
//
// INVARIANT OF RECORD:
//
//	failed_sources / sources_failed contain a source ONLY for an error the
//	SOURCE ITSELF produced and did not merely inherit from the tick's
//	cancellation.
//
// Everything else this worker can fail at -- loading a checkpoint, a CAS, the
// backend apply, argument validation -- is a failure of the PAIR, not of the
// source, and is disclosed under its own name in pair_failures / pair_failed.
// A checkpoint store that is down must not page whoever owns
// dev_health_teams_projects.
//
// truncated: the tick's cancellation reached this pair. Ownership of a context
// error is not recoverable downstream, because RunOnce wraps everything, so it
// is decided at the raw site and travels as PairRunError. A BARE sentinel is
// the cancellation passing through a stage that added nothing of its own;
// anything WRAPPED carries that stage's own description of its own failure. In
// doubt, NAME it -- an unnamed outage is invisible, while an over-named one is
// visible beside tick_complete:false.
//
// An UNMARKED error never entered RunOnce (worker construction). It has no
// stage, so it cannot be attributed to the source: it is a pair failure.
func pairOutcomeOf(ctx context.Context, err error) (truncated, sourceFailed, pairFailed bool, stage contextfabric.PairStage) {
	if err == nil {
		return false, false, false, ""
	}
	var pairErr *contextfabric.PairRunError
	if !errors.As(err, &pairErr) {
		// Worker construction: no stage, so never the source's.
		if ctx.Err() != nil && (err == context.Canceled || err == context.DeadlineExceeded) {
			return true, false, false, ""
		}
		return false, false, true, contextfabric.PairStageValidation
	}
	if ctx.Err() != nil && pairErr.PropagatedCancellation {
		return true, false, false, pairErr.Stage
	}
	if versionRefused(err) {
		return false, false, false, pairErr.Stage
	}
	if pairErr.FromSourceRead() {
		return false, true, false, pairErr.Stage
	}
	return false, false, true, pairErr.Stage
}

// versionRefused reports a source refused for a version mismatch. It is a
// rebuild owed, never a source outage: pairOutcomeOf keeps it out of
// sourceFailed and the pair loops report it as stale instead.
func versionRefused(err error) bool {
	return errors.Is(err, contextfabric.ErrProjectionSourceVersionChanged)
}

// truncatedBy is pairOutcomeOf's truncation answer, kept as a helper because
// the drain-yield switches ask only that question. They MUST ask it here: when
// they classified with errors.Is of their own, one tick emitted
// drain_yield_reason="context_done" while the summary named the same pair as a
// failed source, about one event.
func truncatedBy(ctx context.Context, err error) bool {
	truncated, _, _, _ := pairOutcomeOf(ctx, err)
	return truncated
}

func (c *Coordinator) dueState(key string) (due, withheldByBackoff, withheldRebuild bool) {
	c.backoffMu.Lock()
	defer c.backoffMu.Unlock()
	state, ok := c.backoff[key]
	if !ok {
		return true, false, false
	}
	now := c.now()
	if !now.Before(state.nextAttempt) {
		return true, false, false
	}
	withheld := state.consecutiveFailures > 0
	return false, withheld && !state.lastVersionRefused, withheld && state.rebuildOwed
}

// clearRebuildOwed records that an attempt APPLIED a batch under the current
// source version. A no-op attempt resolves nothing: RunOnce returns nil
// without a version check when no batch is available.
func (c *Coordinator) clearRebuildOwed(key string) {
	c.backoffMu.Lock()
	defer c.backoffMu.Unlock()
	if state, ok := c.backoff[key]; ok {
		state.rebuildOwed = false
	}
}

// rebuildOwed reports a version refusal on this pair not yet cleared by a
// successful attempt.
func (c *Coordinator) rebuildOwed(key string) bool {
	c.backoffMu.Lock()
	defer c.backoffMu.Unlock()
	state, ok := c.backoff[key]
	return ok && state.rebuildOwed
}

// hydrateRebuildOwed keeps the in-process flag in step with the durable one
// and returns the checkpoint it read, which guards a mark this attempt writes.
//
// With a marker, every attempt re-reads the durable row, so another replica's
// mark (true) and another replica's applied batch (false, cleared in its CAS)
// both reach this process; the durable row is the truth. First sight of a key
// only adds the durable flag to what this process saw. The exception is a flag
// whose write failed (persistPending): it is retried first, guarded by the
// checkpoint its refusal read, instead of being overwritten by the stale
// durable value. Without a marker the row is read once. Only configured pairs
// reach this, so a source removed from the configured set never keeps an
// organization stale. A failed read is logged and retried next attempt; it
// never fails the pair, and this attempt writes no mark.
func (c *Coordinator) hydrateRebuildOwed(ctx context.Context, key, orgID, source string, checkpoints contextfabric.ProjectionCheckpointStore) (observed contextfabric.ProjectionCheckpoint, ok bool) {
	marker, hasMarker := checkpoints.(contextfabric.ProjectionRebuildOwedMarker)
	c.backoffMu.Lock()
	state, known := c.backoff[key]
	hydrated, pending := known && state.hydrated, known && state.persistPending
	var guard contextfabric.ProjectionCheckpoint
	if pending {
		guard = state.pendingGuard
	}
	c.backoffMu.Unlock()
	if pending && hasMarker {
		if err := c.markRebuildOwed(ctx, key, orgID, source, marker, guard); err != nil {
			return contextfabric.ProjectionCheckpoint{}, false
		}
	}
	if hydrated && !hasMarker {
		return contextfabric.ProjectionCheckpoint{}, false
	}
	checkpoint, err := checkpoints.LoadProjectionCheckpoint(ctx, orgID, source)
	if err != nil {
		c.logger.WarnContext(ctx, "rebuild-owed hydrate failed", "org_id", contextfabric.SanitizeLogAttr(orgID), "source", contextfabric.SanitizeLogAttr(source), "failure_class", contextfabric.SanitizeLogAttr(classifyOutcomeError(err)))
		return contextfabric.ProjectionCheckpoint{}, false
	}
	c.backoffMu.Lock()
	defer c.backoffMu.Unlock()
	state, known = c.backoff[key]
	if !known {
		state = &pairBackoff{}
		c.backoff[key] = state
	}
	if state.persistPending {
		return checkpoint, true
	}
	if state.hydrated {
		state.rebuildOwed = checkpoint.RebuildOwed
		return checkpoint, true
	}
	state.hydrated = true
	state.rebuildOwed = state.rebuildOwed || checkpoint.RebuildOwed
	return checkpoint, true
}

// persistRebuildOwed writes the flag through when err is a version refusal,
// guarded by observed, the checkpoint read before this attempt. A store
// without the capability leaves the flag in-process only. With no observed
// checkpoint there is nothing to guard on, so no mark is written: the
// refusal still backs off and reports, and the next refusal marks.
func (c *Coordinator) persistRebuildOwed(ctx context.Context, key, orgID, source string, checkpoints contextfabric.ProjectionCheckpointStore, err error, observed contextfabric.ProjectionCheckpoint, observedOK bool) {
	if !versionRefused(err) {
		return
	}
	marker, ok := checkpoints.(contextfabric.ProjectionRebuildOwedMarker)
	if !ok {
		return
	}
	if !observedOK {
		c.logger.WarnContext(ctx, "rebuild-owed not persisted; no checkpoint was read to guard the mark", "org_id", contextfabric.SanitizeLogAttr(orgID), "source", contextfabric.SanitizeLogAttr(source))
		return
	}
	_ = c.markRebuildOwed(ctx, key, orgID, source, marker, observed)
}

// markRebuildOwed writes the durable flag guarded by the checkpoint a refusal
// read. A guard miss means another writer moved the row since (an applied
// batch, a reset): the mark is moot, nothing is retried, and the next
// attempt's re-read takes the row as the truth. Any other failure is logged
// and retried by hydrateRebuildOwed under the same guard.
func (c *Coordinator) markRebuildOwed(ctx context.Context, key, orgID, source string, marker contextfabric.ProjectionRebuildOwedMarker, guard contextfabric.ProjectionCheckpoint) error {
	err := marker.MarkProjectionRebuildOwed(ctx, orgID, source, guard)
	moot := errors.Is(err, contextfabric.ErrProjectionConflict)
	c.backoffMu.Lock()
	if state, ok := c.backoff[key]; ok {
		state.persistPending = err != nil && !moot
		state.pendingGuard = guard
	}
	c.backoffMu.Unlock()
	switch {
	case moot:
		c.logger.InfoContext(ctx, "rebuild-owed mark skipped; the checkpoint moved after the refusal read it", "org_id", contextfabric.SanitizeLogAttr(orgID), "source", contextfabric.SanitizeLogAttr(source))
		return nil
	case err != nil:
		c.logger.WarnContext(ctx, "rebuild-owed persist failed", "org_id", contextfabric.SanitizeLogAttr(orgID), "source", contextfabric.SanitizeLogAttr(source), "failure_class", contextfabric.SanitizeLogAttr(classifyOutcomeError(err)))
		return err
	}
	return nil
}

func (c *Coordinator) recordBackoff(key string, err error) {
	c.backoffMu.Lock()
	defer c.backoffMu.Unlock()
	state, ok := c.backoff[key]
	if !ok {
		state = &pairBackoff{}
		c.backoff[key] = state
	}
	if err == nil {
		state.consecutiveFailures = 0
		state.nextAttempt = time.Time{}
		state.lastVersionRefused = false
		return
	}
	state.lastVersionRefused = versionRefused(err)
	state.rebuildOwed = state.rebuildOwed || state.lastVersionRefused
	state.consecutiveFailures++
	delay := baseBackoff * time.Duration(1<<min(state.consecutiveFailures-1, 10))
	if delay > c.maxBackoff {
		delay = c.maxBackoff
	}
	jitter := time.Duration(rand.Int63n(int64(baseBackoff))) //nolint:gosec // scheduling jitter, not security-sensitive
	state.nextAttempt = c.now().Add(delay + jitter)
}

// Outcome failure classes. A closed, bounded vocabulary: an unrecognized error
// reports failureClassUnclassified rather than leaking anything about itself.
const (
	failureClassCanceled      = "canceled"
	failureClassConflict      = "checkpoint_conflict"
	failureClassLocked        = "organization_locked"
	failureClassRebuildNeeded = "rebuild_required"
	failureClassUnavailable   = "dependency_unavailable"
	failureClassRateLimited   = "dependency_rate_limited"
	// failureClassBudgetExceeded (CHAOS-3848) is a permanent per-query
	// condition (e.g. ClickHouse TOO_MANY_BYTES/TOO_MANY_ROWS), distinct
	// from failureClassUnavailable's transient-dependency-outage meaning:
	// identical retry against unchanged data fails the identical way, so an
	// operator needs to see this is not "wait for the dependency to come
	// back".
	failureClassBudgetExceeded = "query_budget_exceeded"
	failureClassInvalidResult  = "invalid_result"
	failureClassUnclassified   = "unclassified"
)

// ClassifyFailure is classifyOutcomeError exported for the projector binary,
// which logs its own lifecycle failures and must use the SAME bounded
// vocabulary. Codex round-5: a second logging site with its own error
// formatting is how the first sanitized one gets bypassed.
//
// ADD SENTINELS TO failureClasses, NOT HERE AND NOT AS AN INLINE CHECK. The
// probe test enumerates that table, so a sentinel added to it is automatically
// covered; a check written inline -- above the loop, or in this function -- is
// invisible to the probes and reintroduces exactly the gap the table exists to
// close.
func ClassifyFailure(err error) string { return classifyOutcomeError(err) }

// failureClasses is THE single place a sentinel-to-class pairing lives.
//
// ORDERED: the first errors.Is match wins, so entries that must share a class
// (cancellation and deadline) sit adjacent and both resolve to it. Reordering
// changes classification, so treat the order as part of the contract.
//
// classifyOutcomeError loops over this table, and the probe test in
// observer_test.go RANGES OVER THE SAME TABLE. That is the point of it being a
// table at all (codex round 7): the previous form kept the classifier's
// sentinels as inline switch arms and the probes as a separate hand-written
// list, so adding a branch without adding a probe left the new branch
// untested while every existing probe stayed green. Deriving both from one
// declaration makes that mistake structurally impossible rather than merely
// less likely.
var failureClasses = []struct {
	sentinel error
	class    string
}{
	// Cancellation and deadline share a class; adjacency plus first-match
	// ordering is what expresses that.
	{context.Canceled, failureClassCanceled},
	{context.DeadlineExceeded, failureClassCanceled},
	{contextfabric.ErrProjectionConflict, failureClassConflict},
	{ErrOrgLocked, failureClassLocked},
	{contextfabric.ErrProjectionSourceVersionChanged, failureClassRebuildNeeded},
	{contextfabric.ErrRateLimited, failureClassRateLimited},
	// Must precede ErrUnavailable: a query-budget error is a permanent
	// per-query condition, and letting the more generic sentinel match
	// first would silently reclassify it as a transient dependency outage.
	{contextfabric.ErrQueryBudgetExceeded, failureClassBudgetExceeded},
	{contextfabric.ErrUnavailable, failureClassUnavailable},
	{contextfabric.ErrInvalidResult, failureClassInvalidResult},
}

// classifyOutcomeError maps a tick failure onto the closed vocabulary above.
//
// It deliberately offers NO escape hatch to the raw text -- not even at debug
// level. A guarantee that holds only at some log levels is not a guarantee: it
// makes leak-or-not depend on deployment configuration, which is precisely how
// this class of defect recurs. Operators who need dependency-specific detail
// have it at the dependency, which logs its own errors with its own
// sanitization; what this signal is FOR is answering "is this organization
// stalled, and roughly why", which the class answers.
//
// failureClassUnclassified is a real answer, not a shrug: it means a failure
// arrived that this vocabulary does not yet name, which is itself the signal
// that the vocabulary needs extending.
func classifyOutcomeError(err error) string {
	if err == nil {
		return ""
	}
	for _, entry := range failureClasses {
		if errors.Is(err, entry.sentinel) {
			return entry.class
		}
	}
	return failureClassUnclassified
}
