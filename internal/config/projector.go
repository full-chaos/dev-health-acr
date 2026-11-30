package config

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"
)

const (
	// defaultProjectorListenAddress: loopback-only, same class fix and same
	// reason as acr-api's defaultListenAddress in config.go -- an
	// unauthenticated readiness HTTP server started with no ACR_PROJECTOR_ADDR
	// configured must not be reachable from the network by default. Every
	// real deployment surface in this repo sets ACR_PROJECTOR_ADDR explicitly
	// to a 0.0.0.0-bound address.
	defaultProjectorListenAddress = "127.0.0.1:8090"
	defaultProjectionPollInterval = 15 * time.Second
	defaultProjectionConcurrency  = 4
	defaultProjectionDrainBudget  = 500
	// defaultProjectionMaxRefusedBuilds matches projectionrun's own default.
	defaultProjectionMaxRefusedBuilds = 3
	maxProjectionMaxRefusedBuilds     = 100
	defaultProjectionCountCheck       = 10 * time.Minute
	defaultProjectionUnknownProbe     = time.Hour
	defaultProjectorPingTimeout       = 5 * time.Second
	envContextFabricProjection        = "ACR_CONTEXT_FABRIC_PROJECTION_ENABLED"
	envContextFabricProjectorOrgs     = "ACR_CONTEXT_FABRIC_PROJECTOR_ORG_IDS"
	envContextFabricOrgDiscovery      = "ACR_CONTEXT_FABRIC_PROJECTOR_ORG_DISCOVERY"
	envContextFabricOrgActivity       = "ACR_CONTEXT_FABRIC_PROJECTOR_ORG_ACTIVITY_WINDOW"
	envContextFabricOverlap           = "ACR_CONTEXT_FABRIC_PROJECTOR_OVERLAP"
	envContextFabricWindowPass        = "ACR_CONTEXT_FABRIC_PROJECTOR_WINDOW_PASS_INTERVAL"
	envContextFabricWindowCarry       = "ACR_CONTEXT_FABRIC_PROJECTOR_WINDOW_CARRY"
	// defaultProjectorWindowPassInterval mirrors
	// devhealthsource.DefaultWindowPassInterval; a test pins the two equal.
	defaultProjectorWindowPassInterval = 5 * time.Minute
	// defaultProjectorOverlap mirrors devhealthsource's defaultReprojectOverlap
	// (CHAOS-7263): the trailing window re-read once caught up.
	defaultProjectorOverlap    = 15 * time.Minute
	envContextFabricOrgDenyIDs = "ACR_CONTEXT_FABRIC_PROJECTOR_ORG_DISCOVERY_DENY_IDS"
	// defaultProjectorOrgActivityWindow mirrors
	// devhealthsource.DefaultOrgActivityWindow. It is restated rather than
	// imported because internal/config must not depend on a Context Fabric
	// adapter package; the two are pinned equal by a test rather than by
	// hope (see TestOrgActivityWindowDefaultMatchesTheAdapter).
	defaultProjectorOrgActivityWindow  = 720 * time.Hour
	envContextFabricPollInterval       = "ACR_CONTEXT_FABRIC_PROJECTION_POLL_INTERVAL"
	envContextFabricConcurrency        = "ACR_CONTEXT_FABRIC_PROJECTION_CONCURRENCY"
	envContextFabricDrainBudget        = "ACR_CONTEXT_FABRIC_PROJECTION_DRAIN_BATCH_BUDGET"
	envContextFabricMaxRefusedBuilds   = "ACR_CONTEXT_FABRIC_PROJECTION_MAX_REFUSED_BUILDS"
	envContextFabricCountCheck         = "ACR_CONTEXT_FABRIC_PROJECTION_COUNT_CHECK_INTERVAL"
	envContextFabricUnknownProbe       = "ACR_CONTEXT_FABRIC_PROJECTION_UNKNOWN_PROBE_INTERVAL"
	envContextFabricTeamsProjects      = "ACR_CONTEXT_FABRIC_PROJECT_TEAMS_PROJECTS_ENABLED"
	envContextFabricWorkItemMembership = "ACR_CONTEXT_FABRIC_PROJECT_WORK_ITEM_PROJECT_MEMBERSHIP_ENABLED"
	envEpisodeWriteback                = "ACR_ENABLE_EPISODE_WRITEBACK"
	envContextFabricGraphReads         = "ACR_CONTEXT_FABRIC_GRAPH_READS_ENABLED"
	envProjectorListenAddress          = "ACR_PROJECTOR_ADDR"
	envProjectorEnvironment            = "ACR_ENVIRONMENT"
)

// ProjectorConfig is cmd/acr-projector's process configuration. It shares
// the Postgres/ClickHouse connection knobs and env var names with the
// hosted acr-api Config (loadHostedRuntimeValues) -- both binaries reach the
// same PostgreSQL and ClickHouse instances -- but it is independently
// loaded and validated, not a shared Config, because acr-projector has none
// of acr-api's HTTP-serving, sidecar-compatibility, or entitlement
// invariants and must not be forced to satisfy them.
type ProjectorConfig struct {
	Environment   string
	LogLevel      slog.Level
	ListenAddress string // readiness/health HTTP server

	ClickHouseDSN                  string
	ClickHouseCACertPath           string
	ClickHouseMaxBytesToRead       uint64
	PostgresDSN                    string
	PostgresPoolerAdminDSN         string
	PostgresConnectionKind         string
	PostgresMaxOpenConns           int
	PostgresMaxIdleConns           int
	PostgresMaxIdleConnsConfigured bool
	PostgresConnMaxLifetime        time.Duration
	PostgresConnMaxIdleTime        time.Duration
	PostgresPingTimeout            time.Duration
	PostgresStartupAttempts        int
	PostgresStartupBackoff         time.Duration
	RequireBackingStores           bool
	// LocalCompositionReady mirrors Config.LocalCompositionReady (dictation
	// 811): the explicit dev opt-out allowing RequireBackingStores to
	// default false, restricted to ACR_ENVIRONMENT=development by Validate
	// below.
	LocalCompositionReady bool

	// ProjectionEnabled is this binary's own master switch (independent of
	// ACR_CONTEXT_FABRIC_GRAPH_READS_ENABLED, which gates graph reads in
	// acr-api/hosted composition -- Reset 1B/1C scope, reserved here so the
	// two lanes don't collide on the name). When false the coordinator loop
	// never starts; the readiness server still runs and reports disabled.
	ProjectionEnabled bool
	// OrgIDs is the static allowlist of organizations to project. Since
	// CHAOS-6182 it is a FLOOR rather than the whole set: when
	// OrgDiscoveryEnabled is true the coordinator unions it with the
	// organizations it discovers from ClickHouse on every tick. See
	// docs/design/context-fabric-projection-worker.md.
	OrgIDs []string
	// OrgDiscoveryEnabled (CHAOS-6182,
	// ACR_CONTEXT_FABRIC_PROJECTOR_ORG_DISCOVERY) makes acr-projector
	// auto-discover organizations every tick instead of projecting only
	// the hand-maintained OrgIDs list -- so a new tenant gets a graph
	// without a deploy. Default FALSE: a deployment that does not set it
	// behaves exactly as it did before, and the empty-OrgIDs refusal in
	// validate() below still applies to it.
	OrgDiscoveryEnabled bool
	// OrgActivityWindow (ACR_CONTEXT_FABRIC_PROJECTOR_ORG_ACTIVITY_WINDOW)
	// is how recently a DISCOVERED organization's canonical data must have
	// moved for it to be given a graph. It exists because a shared
	// ClickHouse accumulates throwaway tenants -- the trial instance
	// carries 88 organization ids, most of them test junk -- and giving
	// each one a graph is real projection, key and embedding cost for
	// nothing. Zero disables the activity condition (repository ownership
	// still applies); a negative value is refused. Ignored entirely when
	// OrgDiscoveryEnabled is false, and it never affects OrgIDs.
	OrgActivityWindow time.Duration
	// Overlap (ACR_CONTEXT_FABRIC_PROJECTOR_OVERLAP, default 15m, must be > 0)
	// is the trailing window the canonical sources re-read once caught up, so a
	// row whose ingest stamp landed just behind the cursor is still projected
	// (CHAOS-7263).
	Overlap time.Duration
	// WindowPassInterval (ACR_CONTEXT_FABRIC_PROJECTOR_WINDOW_PASS_INTERVAL,
	// default 5m, 0 = a new window pass starts as soon as the last one ends) is
	// the pause between the end of one trailing-window pass and the start of the
	// next. A late or re-stamped row is projected up to this much later; the
	// lateness the window absorbs (Overlap) is unchanged.
	WindowPassInterval time.Duration
	// WindowCarry (ACR_CONTEXT_FABRIC_PROJECTOR_WINDOW_CARRY, default true)
	// lets one window-pass call serve the next page of a table whose read was
	// complete from memory, and re-query only truncated tables. A row of such a
	// table that lands ahead of the walk during the call waits for the next
	// pass. false reads every table on every page, as before; with
	// WINDOW_PASS_INTERVAL=0 that is the previous behaviour.
	WindowCarry bool
	// OrgDiscoveryDenyIDs (ACR_CONTEXT_FABRIC_PROJECTOR_ORG_DISCOVERY_DENY_IDS)
	// names organizations discovery must never admit. It filters the
	// DISCOVERED set only: OrgIDs is an always-include allowlist, so an
	// organization named in both is projected.
	OrgDiscoveryDenyIDs []string
	PollInterval        time.Duration
	Concurrency         int
	// DrainBatchBudget (CHAOS-3826) bounds how many extra batches, beyond
	// the one every configured source always attempts, EACH source of one
	// organization may pull per Tick before yielding to the next poll
	// (per source, not shared: an organization's tick is bounded by
	// sources x budget) -- see projectionrun.Config.DrainBatchBudget's doc comment.
	DrainBatchBudget int
	// MaxRefusedBuilds caps consecutive builds the epoch activation guard
	// refused per organization and source version set before divergence
	// recovery stops opening new ones (1..100, default 3).
	MaxRefusedBuilds int
	// CountCheckInterval is the minimum gap between per-organization
	// source-vs-graph count checks; negative disables them.
	CountCheckInterval time.Duration
	// UnknownProbeInterval is the minimum gap between the source and graph count
	// reads the count check makes for a source whose owned marker is absent
	// (default 1h); negative disables them.
	UnknownProbeInterval time.Duration
	TeamsProjectsEnabled bool
	// WorkItemProjectMembership
	// (ACR_CONTEXT_FABRIC_PROJECT_WORK_ITEM_PROJECT_MEMBERSHIP_ENABLED,
	// default false; CHAOS-12226) states each work item's current project
	// membership on its graph node and adds the membership refresh table.
	// Turning it on backfills nothing by itself: the source's tables share
	// one cursor, so in an organization already projected only work items
	// written afterwards, and membership changes after that cursor, carry
	// it. The backfill is `acr-projector rebuild --org`, which reads every
	// table from zero. Any change of this flag goes with a rebuild in the
	// same approved roll (CHAOS-12107 ruling: chris approves it).
	WorkItemProjectMembership bool
	// EpisodeWriteback mirrors acr-api's flag of the same name. It gates the
	// episodes projection source: with write-back off nothing writes
	// acr.agent_episodes and the runtime role has no grant on it.
	EpisodeWriteback bool
}

// requiredStores names the specific backing stores ONE CALLER of
// ProjectorConfig actually opens -- r2 P1 finding: acr-projector's
// commands do not all open the same stores (serve/rebuild/rollback run the
// full projection composition, Postgres AND ClickHouse; the priors
// operator surface, CHAOS-3977 P5, is deliberately Postgres-only, see
// openPriorsDB's own doc comment in cmd/acr-projector/priors.go), so a
// single binary-wide "backing stores required" boolean cannot validate
// both correctly -- requiring ClickHouse for a command that never opens it
// would refuse a legitimately-configured priors deployment, and NOT
// requiring it for serve would reintroduce the original defect this whole
// change exists to close. RequireBackingStores itself still answers "is
// validation active at all" (the dev-flag exemption); requiredStores
// answers "which DSNs does THIS validation enforce".
type requiredStores struct {
	postgres   bool
	clickhouse bool
	// projection marks a caller that actually RUNS the projection
	// coordinator loop (serve/rebuild/rollback) and therefore cares about
	// ACR_CONTEXT_FABRIC_PROJECTION_ENABLED/_ORG_IDS. priors (r3 P1
	// finding 1) never runs that loop, so it must not be refused for a
	// projection-enabled-without-org-ids combination that a shared
	// operator environment (the same env a co-located `serve` reads) may
	// carry for reasons entirely unrelated to priors.
	projection bool
}

var (
	// requiredStoresAll is every acr-projector command except priors:
	// serve, rebuild, rollback.
	requiredStoresAll = requiredStores{postgres: true, clickhouse: true, projection: true}
	// requiredStoresPostgresOnly is the priors operator surface's own
	// requirement (curate, flip, rollback, revoke) -- never ClickHouse,
	// never projection.
	requiredStoresPostgresOnly = requiredStores{postgres: true}
)

// LoadProjector reads cmd/acr-projector's configuration from the process
// environment and validates it against the FULL backing-store requirement
// (Postgres AND ClickHouse) -- the requirement every acr-projector command
// EXCEPT priors actually has. Use LoadProjectorPriors for the priors
// operator surface.
func LoadProjector() (ProjectorConfig, error) {
	return loadProjector(os.LookupEnv, requiredStoresAll)
}

// LoadProjectorPriors reads cmd/acr-projector's configuration for the
// priors operator surface (CHAOS-3977 P5) -- Postgres-only, never
// ClickHouse, unlike every other acr-projector command. Validating against
// the full requirement here would refuse a legitimately-configured
// Postgres-only priors deployment for a store it never opens (r2 P1
// finding, reproduced live: a fully-valid Postgres-only environment was
// refused with "ACR_CLICKHOUSE_DSN is required...").
func LoadProjectorPriors() (ProjectorConfig, error) {
	return loadProjector(os.LookupEnv, requiredStoresPostgresOnly)
}

func loadProjector(lookup lookupEnv, required requiredStores) (ProjectorConfig, error) {
	environment := stringValue(lookup, envProjectorEnvironment, defaultEnvironment)
	// requireStoresDefault: same class fix as acr-api's load() in config.go
	// -- backing stores are required by default in every environment now,
	// exempted only by ACR_ENVIRONMENT=development with the explicit
	// ACR_LOCAL_COMPOSITION_READY dev flag; this is ALSO the force argument
	// passed to loadHostedRuntimeValues below (r1 P2 finding 1 class sweep:
	// a bare ACR_REQUIRE_BACKING_STORES=false must not, by itself, disable
	// the requirement). A separate "staging || production" disjunct would
	// be dead here: for any environment other than "development" the
	// negated clause below is unconditionally true regardless, so
	// staging/production's force-to-true falls entirely out of "not
	// (development with the dev flag)".
	localCompositionReadyRequested, _ := boolValue(lookup, "ACR_LOCAL_COMPOSITION_READY", false)
	requireStoresDefault := !(environment == "development" && localCompositionReadyRequested)
	logLevel, err := parseLogLevel(stringValue(lookup, "ACR_LOG_LEVEL", "info"))
	if err != nil {
		return ProjectorConfig{}, err
	}
	cfg := ProjectorConfig{
		Environment: environment, LogLevel: logLevel,
		ListenAddress: stringValue(lookup, envProjectorListenAddress, defaultProjectorListenAddress),
	}
	// Reuses the exact acr-api Postgres/ClickHouse env var names and
	// loading/validation (ACR_POSTGRES_DSN, ACR_CLICKHOUSE_DSN, pool knobs,
	// ACR_REQUIRE_BACKING_STORES): both binaries are configured against the
	// same instances, and this keeps that one loading path authoritative.
	var hosted Config
	// r1 P2 finding 1 (class sweep): same fix as acr-api's load() in
	// config.go -- the dev opt-out flag is the ONLY way to turn backing
	// stores off for the projector too.
	//
	// r3 P1 finding 1: required.clickhouse also gates whether ClickHouse
	// config is even READ -- priors (requiredStoresPostgresOnly) must
	// never touch ACR_CLICKHOUSE_DSN/_FILE at all, not just skip
	// validating it. See loadHostedRuntimeValues's own doc comment.
	if err := loadHostedRuntimeValues(lookup, &hosted, requireStoresDefault, requireStoresDefault, required.clickhouse); err != nil {
		return ProjectorConfig{}, err
	}
	cfg.ClickHouseDSN, cfg.ClickHouseCACertPath = hosted.ClickHouseDSN, hosted.ClickHouseCACertPath
	cfg.ClickHouseMaxBytesToRead = hosted.ClickHouseMaxBytesToRead
	cfg.PostgresDSN, cfg.PostgresPoolerAdminDSN = hosted.PostgresDSN, hosted.PostgresPoolerAdminDSN
	cfg.PostgresConnectionKind = hosted.PostgresConnectionKind
	cfg.PostgresMaxOpenConns, cfg.PostgresMaxIdleConns = hosted.PostgresMaxOpenConns, hosted.PostgresMaxIdleConns
	cfg.PostgresMaxIdleConnsConfigured = hosted.PostgresMaxIdleConnsConfigured
	cfg.PostgresConnMaxLifetime, cfg.PostgresConnMaxIdleTime = hosted.PostgresConnMaxLifetime, hosted.PostgresConnMaxIdleTime
	cfg.PostgresPingTimeout = hosted.PostgresPingTimeout
	if cfg.PostgresPingTimeout <= 0 {
		cfg.PostgresPingTimeout = defaultProjectorPingTimeout
	}
	cfg.PostgresStartupAttempts, cfg.PostgresStartupBackoff = hosted.PostgresStartupAttempts, hosted.PostgresStartupBackoff
	cfg.RequireBackingStores = hosted.RequireBackingStores
	cfg.LocalCompositionReady = hosted.LocalCompositionReady

	if cfg.ProjectionEnabled, err = boolValue(lookup, envContextFabricProjection, false); err != nil {
		return ProjectorConfig{}, err
	}
	cfg.OrgIDs = stringListValue(lookup, envContextFabricProjectorOrgs)
	if cfg.OrgDiscoveryEnabled, err = boolValue(lookup, envContextFabricOrgDiscovery, false); err != nil {
		return ProjectorConfig{}, err
	}
	if cfg.Overlap, err = durationValue(lookup, envContextFabricOverlap, defaultProjectorOverlap); err != nil {
		return ProjectorConfig{}, err
	}
	if cfg.WindowPassInterval, err = durationValue(lookup, envContextFabricWindowPass, defaultProjectorWindowPassInterval); err != nil {
		return ProjectorConfig{}, err
	}
	if cfg.WindowCarry, err = boolValue(lookup, envContextFabricWindowCarry, true); err != nil {
		return ProjectorConfig{}, err
	}
	if cfg.OrgActivityWindow, err = durationValue(lookup, envContextFabricOrgActivity, defaultProjectorOrgActivityWindow); err != nil {
		return ProjectorConfig{}, err
	}
	cfg.OrgDiscoveryDenyIDs = stringListValue(lookup, envContextFabricOrgDenyIDs)
	if cfg.PollInterval, err = durationValue(lookup, envContextFabricPollInterval, defaultProjectionPollInterval); err != nil {
		return ProjectorConfig{}, err
	}
	if cfg.Concurrency, err = intValue(lookup, envContextFabricConcurrency, defaultProjectionConcurrency); err != nil {
		return ProjectorConfig{}, err
	}
	if cfg.DrainBatchBudget, err = intValue(lookup, envContextFabricDrainBudget, defaultProjectionDrainBudget); err != nil {
		return ProjectorConfig{}, err
	}
	if cfg.MaxRefusedBuilds, err = intValue(lookup, envContextFabricMaxRefusedBuilds, defaultProjectionMaxRefusedBuilds); err != nil {
		return ProjectorConfig{}, err
	}
	if cfg.MaxRefusedBuilds < 1 || cfg.MaxRefusedBuilds > maxProjectionMaxRefusedBuilds {
		return ProjectorConfig{}, fmt.Errorf("%s must be between 1 and %d", envContextFabricMaxRefusedBuilds, maxProjectionMaxRefusedBuilds)
	}
	if cfg.CountCheckInterval, err = durationValue(lookup, envContextFabricCountCheck, defaultProjectionCountCheck); err != nil {
		return ProjectorConfig{}, err
	}
	if cfg.UnknownProbeInterval, err = durationValue(lookup, envContextFabricUnknownProbe, defaultProjectionUnknownProbe); err != nil {
		return ProjectorConfig{}, err
	}
	// Defaults to true as of CHAOS-3802 (was false). The old default existed
	// only because devhealthsource.TeamsProjectsSource was a stub that failed
	// loudly when switched on; now that it is a real canonical source, a
	// default-off feature whose acceptance criterion ("an org rebuild picks
	// the new kinds up with no second migration") requires it on would be a
	// dead guard. Still explicitly disableable -- this gates ONLY the
	// teams/projects source, never the repository/work-item projection that
	// ACR_CONTEXT_FABRIC_PROJECTION_ENABLED above governs.
	if cfg.TeamsProjectsEnabled, err = boolValue(lookup, envContextFabricTeamsProjects, true); err != nil {
		return ProjectorConfig{}, err
	}
	if cfg.WorkItemProjectMembership, err = boolValue(lookup, envContextFabricWorkItemMembership, false); err != nil {
		return ProjectorConfig{}, err
	}
	if cfg.EpisodeWriteback, err = boolValue(lookup, envEpisodeWriteback, false); err != nil {
		return ProjectorConfig{}, err
	}

	if err := cfg.validate(required); err != nil {
		return ProjectorConfig{}, err
	}
	return cfg, nil
}

// Validate checks cfg against the FULL backing-store requirement
// (Postgres AND ClickHouse) -- every acr-projector command except priors.
// cmd/acr-projector/main.go's rebuild/rollback re-validate after forcing
// ProjectionEnabled=true using this same zero-argument form, since they
// too need the full set.
func (c ProjectorConfig) Validate() error {
	return c.validate(requiredStoresAll)
}

func (c ProjectorConfig) validate(required requiredStores) error {
	switch c.Environment {
	case "development", "test", "staging", "production":
	default:
		return fmt.Errorf("%s must be development, test, staging, or production", envProjectorEnvironment)
	}
	if strings.TrimSpace(c.ListenAddress) == "" {
		return fmt.Errorf("%s is required", envProjectorListenAddress)
	}
	if c.PollInterval <= 0 {
		return fmt.Errorf("%s must be positive", envContextFabricPollInterval)
	}
	if c.Concurrency < 1 {
		return fmt.Errorf("%s must be at least 1", envContextFabricConcurrency)
	}
	// r3 P1 finding 1 (class sweep): gated on required.clickhouse for the
	// same reason the DSN load itself is -- priors never reads ClickHouse
	// at all, so a shared environment's ACR_CLICKHOUSE_MAX_BYTES_TO_READ=0
	// (meaningless to priors, meaningful to serve/rebuild/rollback) must
	// not refuse it.
	if required.clickhouse && c.ClickHouseMaxBytesToRead == 0 {
		return errors.New("ACR_CLICKHOUSE_MAX_BYTES_TO_READ must be positive")
	}
	if c.LocalCompositionReady && (c.Environment != "development" || c.RequireBackingStores) {
		return errors.New("ACR_LOCAL_COMPOSITION_READY requires development with backing stores disabled")
	}
	if c.RequireBackingStores {
		// r2 P1 finding: required is per-CALLER (see requiredStores' own
		// doc comment) -- a Postgres-only caller (priors) must never be
		// refused for a ClickHouse DSN it never opens, and a full-stack
		// caller (serve/rebuild/rollback) must still require both.
		if required.postgres && strings.TrimSpace(c.PostgresDSN) == "" {
			return errors.New("ACR_POSTGRES_DSN is required when backing stores are required")
		}
		if required.clickhouse && strings.TrimSpace(c.ClickHouseDSN) == "" {
			return errors.New("ACR_CLICKHOUSE_DSN is required when backing stores are required")
		}
	}
	if err := ValidateClickHouseDSNScheme(c.ClickHouseDSN); err != nil {
		return err
	}
	// r3 P1 finding 1 (class sweep): gated on required.projection -- priors
	// never runs the projection coordinator loop, so a shared operator
	// environment's ACR_CONTEXT_FABRIC_PROJECTION_ENABLED=true (set for a
	// co-located `serve` process, not for priors) without org ids must not
	// refuse a priors start that has nothing to do with that loop.
	//
	// CHAOS-6182: ...unless auto-discovery is on. The refusal exists because
	// a projector that can name NO organizations projects nothing while
	// looking healthy. With ACR_CONTEXT_FABRIC_PROJECTOR_ORG_DISCOVERY=true
	// an empty static list is not that state: the coordinator enumerates
	// its organizations at the start of every tick and reports the outcome
	// of every enumeration, so "which organizations does this projector
	// serve" is still an answerable question -- answered live rather than
	// at deploy time. An empty list with discovery OFF is refused exactly
	// as before.
	// A negative window is refused rather than silently coerced: it can
	// only be a mistake, and coercing it to "disabled" or to the default
	// would each be a different guess at what the operator meant. Zero IS
	// meaningful (the activity condition off), so it cannot double as the
	// sentinel -- the same reasoning DrainBatchBudget's own doc comment
	// gives for its sign convention.
	if required.projection && c.Overlap <= 0 {
		return fmt.Errorf("%s must be > 0 (the trailing re-read window that recovers late-landing rows)", envContextFabricOverlap)
	}
	if required.projection && c.WindowPassInterval < 0 {
		return fmt.Errorf("%s must not be negative (0 starts the next window pass at once)", envContextFabricWindowPass)
	}
	if required.projection && c.OrgActivityWindow < 0 {
		return fmt.Errorf("%s must not be negative (0 disables the activity condition)", envContextFabricOrgActivity)
	}
	if required.projection && c.ProjectionEnabled && c.RequireBackingStores && !c.OrgDiscoveryEnabled && len(c.OrgIDs) == 0 {
		return fmt.Errorf("%s is required when %s is true in an environment that requires backing stores (or set %s=true to auto-discover organizations)", envContextFabricProjectorOrgs, envContextFabricProjection, envContextFabricOrgDiscovery)
	}
	return nil
}

// SafeAttributes returns content-safe structured-logging fields: counts and
// booleans only, never DSNs or org identifiers as free text at startup.
func (c ProjectorConfig) SafeAttributes() []any {
	return []any{
		"environment", c.Environment, "listen_address", c.ListenAddress,
		"projection_enabled", c.ProjectionEnabled,
		"organization_count", len(c.OrgIDs), "org_discovery_enabled", c.OrgDiscoveryEnabled,
		"org_activity_window", c.OrgActivityWindow.String(), "org_discovery_deny_count", len(c.OrgDiscoveryDenyIDs),
		"poll_interval", c.PollInterval.String(), "overlap", c.Overlap.String(), "window_pass_interval", c.WindowPassInterval.String(), "window_carry", c.WindowCarry,
		"concurrency", c.Concurrency, "drain_batch_budget", c.DrainBatchBudget, "max_refused_builds", c.MaxRefusedBuilds, "teams_projects_enabled", c.TeamsProjectsEnabled, "work_item_project_membership_enabled", c.WorkItemProjectMembership, "episode_writeback_enabled", c.EpisodeWriteback,
		"require_backing_stores", c.RequireBackingStores, "local_composition_ready", c.LocalCompositionReady,
	}
}

// GraphReadsEnabledEnvVar is the independent graph-read enablement flag
// CHAOS-3755's hosted composition reads (see loadHostedRuntimeValues in
// hosted_runtime.go, which sets Config.EnableContextFabricInvestigations
// from it) -- not read in this file, which owns the write-side projector
// config instead. Exported so both lanes, and Helm/Compose docs, agree on
// the exact spelling.
const GraphReadsEnabledEnvVar = envContextFabricGraphReads
