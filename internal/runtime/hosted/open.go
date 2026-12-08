package hosted

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/full-chaos/dev-health-acr/internal/entitlements"
	storagepostgres "github.com/full-chaos/dev-health-acr/internal/storage/postgres"
	"github.com/full-chaos/dev-health-acr/internal/telemetryscrub"
	"log/slog"
	"os"
	"reflect"
	"strings"
	"time"

	"github.com/full-chaos/dev-health-acr/internal/api"
	"github.com/full-chaos/dev-health-acr/internal/auth"
	"github.com/full-chaos/dev-health-acr/internal/config"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/devhealthfacts"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/devhealthsource"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/directread"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/embedcache"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/falkorgraph"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/genkitruntime"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/graphrank"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/modelprovider"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/modelruntimeresolver"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/pgclarification"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/pginvestigation"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/pglifecycle"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/pgstructurepriors"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/pgstructureselection"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/synthesisprompt"
	"github.com/full-chaos/dev-health-acr/internal/contextpacket"
	contractsv1 "github.com/full-chaos/dev-health-acr/internal/contracts/v1"
	"github.com/full-chaos/dev-health-acr/internal/hostedmetrics"
	"github.com/full-chaos/dev-health-acr/internal/limits"
	"github.com/full-chaos/dev-health-acr/internal/observability"
	"github.com/full-chaos/dev-health-acr/internal/storage"
	"github.com/full-chaos/dev-health-acr/internal/trustedproxy"
	"github.com/full-chaos/dev-health-go/readers"
)

// contextFabricSynthesisDeadlineReserveDivisor is the fraction of the request
// deadline held back for one re-synthesis (CHAOS-4636 / decision D5, whose
// reserved-deadline half is non-negotiable under any of the three rulings:
// without it the terminal case is a 504 rather than a partial answer or a
// designed refusal). Named rather than inlined so the choice is visible and
// movable in one place.
const contextFabricSynthesisDeadlineReserveDivisor = 3

const dataStoreCheckTTL = time.Second

var errSourceHealthOperationsUnbound = errors.New("source_health fact has no operation runner: data query is configured but the runner was not composed")

// bindSourceHealthOperations binds the source_health fact to the data
// operation runner. With an investigator composed and the data query
// configured the runner must exist; anything less is a startup failure.
// Without a data query the holder stays unset on purpose and the provider
// answers a limitation row.
func bindSourceHealthOperations(holder *devhealthfacts.OperationHolder, investigatorComposed, dataQueryConfigured bool, runner *directread.OperationRunner) error {
	if !investigatorComposed || !dataQueryConfigured {
		return nil
	}
	if runner == nil || holder == nil {
		return errSourceHealthOperationsUnbound
	}
	holder.Set(newFactOperationCaller(runner))
	if !holder.IsSet() {
		return errSourceHealthOperationsUnbound
	}
	return nil
}

func Open(ctx context.Context, cfg config.Config, options Options) (*Runtime, error) {
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("validate hosted runtime configuration: %w", err)
	}
	return open(ctx, buildRequest{config: cfg, options: options, factories: productionFactories()})
}

func open(ctx context.Context, request buildRequest) (*Runtime, error) {
	if err := validateBuildRequest(request); err != nil {
		return nil, err
	}
	if request.options.Now == nil {
		request.options.Now = time.Now
	}
	hooks := observability.NewHooks(observability.NewSlogSink(request.options.Logger), nil)
	assemblyObserver := observability.NewAssemblyObserver(hooks)
	expansionObserver := observability.NewEvidenceExpansionObserver(hooks)

	postgres, err := request.factories.openPostgres(ctx, request.config, request.options.Logger)
	if err != nil {
		return nil, fmt.Errorf("initialize PostgreSQL runtime: %w", err)
	}
	runtime := &Runtime{postgresClose: postgres.close}
	usageTelemetry, err := auth.NewUsageTelemetry(postgres.credentials, postgres.audit, auth.UsageTelemetryOptions{Logger: request.options.Logger})
	if err != nil {
		return nil, closeAfterError(runtime, fmt.Errorf("initialize credential usage telemetry: %w", err))
	}
	runtime.usageTelemetry = usageTelemetry
	clickhouse, err := request.factories.openClickHouse(ctx, clickHouseOpenRequest{
		config: request.config, assemblyObserver: assemblyObserver, expansionObserver: expansionObserver,
		logger: request.options.Logger, metrics: request.options.Metrics,
	})
	if err != nil {
		return nil, closeAfterError(runtime, fmt.Errorf("initialize ClickHouse runtime: %w", err))
	}
	runtime.closers = []func() error{clickhouse.close}
	entitlement, err := request.factories.newEntitlement(request.config, entitlementDeps{logger: request.options.Logger, metrics: request.options.Metrics})
	if err != nil {
		return nil, closeAfterError(runtime, fmt.Errorf("initialize entitlement runtime: %w", err))
	}
	runtime.closers = []func() error{entitlement.Close, clickhouse.close}
	// CHAOS-12092: every user-class call is re-checked live through the
	// entitlement provider's principal access read. In remote entitlement
	// mode a provider without one refuses the start (fail closed); only local
	// entitlement mode (development and test) runs without it.
	if request.config.EntitlementMode() == config.EntitlementModeRemote && principalAccessReader(entitlement) == nil {
		return nil, closeAfterError(runtime, errors.New("initialize entitlement runtime: the entitlement provider serves no principal access read"))
	}

	var episodeCreator api.EpisodeCreator
	if request.config.EnableEpisodeWriteback {
		episodeCreator, err = request.factories.newEpisode(episodeServiceRequest{postgres: postgres, options: request.options, hooks: hooks})
		if err != nil {
			return nil, closeAfterError(runtime, fmt.Errorf("initialize episode runtime: %w", err))
		}
	}
	// CHAOS-6745/12730: livenessChecks gate /readyz, the k8s readinessProbe
	// target that pulls the WHOLE pod from every Service's endpoints --
	// including the OAuth/authorization-server routes -- the moment any one
	// check fails. It therefore carries only what EVERY surface needs
	// (postgres), never clickhouse and never the entitlement provider: an
	// OAuth login needs neither, so an outage of either must not make this
	// pod unroutable for it. dataStoreChecks (clickhouse) is checked live,
	// per request, by the ClickHouse-backed handlers; entitlement is decided
	// live, per request, by the entitlement-gated handlers, which refuse
	// fail-closed when the provider cannot answer.
	livenessChecks := []api.ReadinessCheck{
		api.CheckFunc{CheckName: "postgres", Fn: postgres.check},
	}
	// CHAOS-12092: the start is still fail-closed on the entitlement provider.
	startupChecks := []api.ReadinessCheck{livenessChecks[0], api.CheckFunc{CheckName: "entitlement", Fn: entitlement.Check}}
	for _, check := range startupChecks {
		if err := check.Check(ctx); err != nil {
			return nil, closeAfterError(runtime, fmt.Errorf("initial %s readiness check: %w", check.Name(), err))
		}
	}
	// CHAOS-7118: concurrent guarded requests share one ClickHouse probe, and a
	// result is reused for dataStoreCheckTTL, so a stop or recovery shows within it.
	dataStoreChecks := []api.ReadinessCheck{
		api.NewCachedCheck(api.CheckFunc{CheckName: "clickhouse", Fn: clickhouse.check}, dataStoreCheckTTL, request.options.Now),
	}
	// A ClickHouse outage at boot must not stop this pod from starting: the
	// same incident class CHAOS-6745 fixes for a RUNNING pod also applies
	// to a pod trying to start DURING an outage (a rolling restart or
	// scale-up would otherwise never recover auth availability either).
	// Logged loud, never fatal; the identical check runs again before every
	// ClickHouse-backed request once the pod is up.
	if err := dataStoreChecks[0].Check(ctx); err != nil {
		request.options.Logger.WarnContext(ctx, "initial clickhouse readiness check failed; starting anyway, auth surface unaffected", "error", telemetryscrub.ErrorClass(err))
	}

	manager, err := limits.NewManager(request.config.LimitOptions())
	if err != nil {
		return nil, closeAfterError(runtime, fmt.Errorf("initialize request controls: %w", err))
	}
	trustedProxies, err := trustedproxy.Parse(request.config.TrustedProxyCIDRs)
	if err != nil {
		return nil, closeAfterError(runtime, fmt.Errorf("initialize client address resolver: %w", err))
	}
	request.options.Logger.InfoContext(ctx, "trusted proxies", "networks", trustedProxies.Networks(), "exclusions", trustedProxies.Exclusions())
	clientIP := auth.TrustedProxyClientIPResolver(trustedProxies)
	var actionFindingsGate *directread.SubjectGate
	assembler := contextpacket.NewAssembler(clickhouse.evidence, contextpacket.Options{
		Now: request.options.Now, ServiceVersion: request.options.ServiceVersion,
		MinimumSidecarVersion: request.config.MinimumSidecarVersion, SnapshotStore: postgres.packets,
		Observer: assemblyObserver, StoreBackend: contextpacket.StoreBackendClickHouse,
		Tracer: observability.NewAssemblyTraceBoundary(hooks, nil),
		ActionFindings: devhealthfacts.NewActionFindingsSource(clickhouse.queryClient, func(ctx context.Context, principal storage.Principal, teams []contextfabric.SubjectRef) (map[string]bool, error) {
			return actionFindingsGate.AdmittedTeams(ctx, principal, teams), nil
		}),
	})
	capabilities := api.StaticCapabilitiesProvider{Value: contractsv1.Capabilities{
		SchemaVersion: contractsv1.CapabilitiesSchema, Service: "dev-health-acr", ServiceVersion: request.options.ServiceVersion,
		MinimumSidecarVersion: request.config.MinimumSidecarVersion, SupportedSchemaVersions: contractsv1.AllSchemaVersions,
		EnabledTools: []string{}, Entitlements: contractsv1.CapabilityEntitlements{}, Permissions: contractsv1.CapabilityPermissions{},
		Limits: contractsv1.CapabilityLimits{MaxItems: request.config.MaxItems, MaxOutputTokens: request.config.MaxOutputTokens,
			MaxSerializedBytes: request.config.MaxSerializedBytes, RequestsPerMinute: request.config.ContextRequestsPerMinute()},
	}, Now: request.options.Now}
	authAttempts := auth.NewBoundedMemoryLimiter(auth.MemoryLimiterOptions{
		Window: request.config.RequestControls.Auth.Window, AttemptLimit: request.config.RequestControls.Auth.Requests,
		FailureLimit: request.config.RequestControls.AuthFailures, MaxTrackedKeys: request.config.RequestControls.AuthTrackedKeys, MaxInFlight: request.config.RequestControls.AuthMaxInFlight,
	})
	orgModelConfigResolver := buildOrgModelConfigResolver(entitlement, os.LookupEnv, request.options.Logger)
	request.sourceHealthOperations = devhealthfacts.NewOperationHolder()
	investigator, investigationResultStore, clarificationSink, structureSelectionSink, err := buildContextFabricInvestigator(ctx, request, postgres, clickhouse, orgModelConfigResolver)
	if err != nil {
		return nil, closeAfterError(runtime, fmt.Errorf("initialize context fabric investigator: %w", err))
	}
	workloadTokenExchange, err := buildWorkloadTokenExchange(postgres, api.OrganizationPresenceFor(entitlement), request.options.Now, os.LookupEnv)
	if err != nil {
		return nil, closeAfterError(runtime, fmt.Errorf("initialize workload token exchange: %w", err))
	}
	mcpHop, err := buildMCPHopPolicy(request.config, request.options.Now, os.LookupEnv)
	if err != nil {
		return nil, closeAfterError(runtime, fmt.Errorf("initialize mcp hop check: %w", err))
	}
	// CHAOS-3859: clarificationSink owns a background worker goroutine
	// that must stop BEFORE postgres.close() tears down the pool it
	// writes through -- same ordering Runtime.Close already gives
	// usageTelemetry, and for the identical reason (a worker still
	// draining when the pool closes underneath it would just add
	// DeliveryFailures for writes that were never going to land). nil
	// whenever the investigator itself was not composed; Sink.Close
	// nil-guards itself, so Runtime.Close can call it unconditionally.
	runtime.clarificationSink = clarificationSink
	// CHAOS-3927 P4: structureSelectionSink gets the identical treatment,
	// same reasoning, same nil-guarded unconditional Close.
	runtime.structureSelectionSink = structureSelectionSink
	// Same typed-nil guard: investigationResultStore is a concrete
	// *pginvestigation.Store and is nil whenever the investigator itself
	// was not composed.
	var investigationResults contextfabric.InvestigationResultStore
	// CHAOS-11912: the submission store is the SAME *pginvestigation.Store
	// the engine saves through, because a Save completes the submission
	// whose reserved id it saves in the same statement; and its sweeper.
	var investigationSubmissions contextfabric.SubmissionStore
	// CHAOS-11948: the thread store is the same store too: admission writes
	// a thread turn in the submission's own transaction.
	var investigationThreads contextfabric.ThreadStore
	// CHAOS-11949: the run lease and its event log are the same store too:
	// the lease is a column of the record and the log references it. Every
	// replica takes over runs whose holder stopped renewing.
	var investigationRuns contextfabric.RunStore
	runHolderID := api.NewRunHolderID()
	// CHAOS-11950: the feedback store is the same store: its statement holds
	// the result row's owner and closed-thread rules.
	var resultFeedback contextfabric.ResultFeedbackStore
	if investigationResultStore != nil {
		investigationResults = investigationResultStore
		investigationSubmissions = investigationResultStore
		investigationThreads = investigationResultStore
		investigationRuns = investigationResultStore
		resultFeedback = investigationResultStore
		runtime.submissionSweeper = startSubmissionSweeper(investigationResultStore, request.options.Logger, request.options.Now, submissionSweepInterval)
		runtime.runTakeover = startRunTakeover(investigationResultStore, runHolderID, request.options.Logger, request.options.Now, runTakeoverInterval)
	}
	// The retrieval route decides every read with the engine's own gate, so
	// a stored answer and a prior-result read take one decision. Nil only
	// when the investigator was not composed, in which case the route has no
	// store either.
	var storedResultGate api.StoredResultAuthorizer
	if engine, ok := investigator.(interface {
		StoredResultGate() *contextfabric.StoredResultGate
	}); ok {
		if gate := engine.StoredResultGate(); gate != nil {
			storedResultGate = gate
		}
	}
	// CHAOS-7071: the direct-read subject gate and fact reader.
	directReadGate, directFactReader := buildDirectReads(investigator, request.options.Logger)
	actionFindingsGate = directReadGate
	// CHAOS-7072 (S1a): data_catalog, find_subjects and run_operation.
	dataReads, err := buildDataReads(request.config.DataQueryURL(), request.config.DataQueryPath(), request.config.DataGraphQLURL(), request.config.DataQueryTimeout(), investigator, directReadGate, request.options.Logger)
	if err != nil {
		return nil, closeAfterError(runtime, err)
	}
	// The source_health fact shares the data operation runner. Bound before
	// anything serves; with the data query configured and a composed
	// investigator an unbound holder is a startup failure, never a request-time
	// surprise.
	if err := bindSourceHealthOperations(request.sourceHealthOperations, investigator != nil, request.config.DataQueryURL() != "", dataReads.runner); err != nil {
		return nil, closeAfterError(runtime, err)
	}
	// CHAOS-7126: find_subjects owned_by and handle.
	if lookup, ok := dataReads.subjects.(*directread.SubjectLookup); ok {
		composeFindModes(lookup, investigator, clickhouse.queryClient, request.options.Logger)
	}
	directRelationships := buildDirectRelationships(investigator, directReadGate, directread.CursorKeyring{ActiveKID: request.config.EvidenceIDActiveKID, Keys: request.config.EvidenceIDKeys}, request.options.Logger)
	// CHAOS-6180: source-row expansion of Context Fabric evidence refs, on
	// the same ClickHouse client. Nil without one: every ref then stays on
	// the persisted-record path.
	sourceRows := buildSourceRows(clickhouse.queryClient, assemblyObserver, expansionObserver, directReadGate, request.options.Logger)
	// Same typed-nil guard: workloadTokenExchange is a concrete
	// *authverify.WorkloadTokenExchangeService, nil whenever CHAOS-4013 is
	// unconfigured (see buildWorkloadTokenExchange's doc comment).
	var workloadTokenExchanger api.WorkloadTokenExchanger
	if workloadTokenExchange != nil {
		workloadTokenExchanger = workloadTokenExchange
	}
	var webAssertionReplays auth.WebAssertionReplayStore
	if postgres.db != nil {
		replayStore, err := storagepostgres.NewWebAssertionReplayStore(postgres.db, request.options.Logger)
		if err != nil {
			return nil, closeAfterError(runtime, fmt.Errorf("initialize web assertion replay store: %w", err))
		}
		webAssertionReplays = replayStore
	}
	runtime.Dependencies = api.Dependencies{
		Capabilities: capabilities, Now: request.options.Now, Observability: &hooks, Limits: manager, AuthAttempts: authAttempts,
		EvidenceStoreFactory: clickhouse.factory, ClientIP: clientIP, UsageTelemetry: usageTelemetry,
		WebAssertionReplays: webAssertionReplays, MCPHop: mcpHop,
		Runtime: &api.RuntimeDependencies{
			Credentials: postgres.credentials, CredentialLifecycle: postgres.lifecycleList, Audit: postgres.audit, Entitlements: entitlement, PrincipalAccess: principalAccessReader(entitlement),
			Assembler: assembler,
			Evidence:  clickhouse.evidence, Episodes: episodeCreator, ReadinessChecks: livenessChecks, DataStoreChecks: dataStoreChecks,
			DeviceAuthorizations: postgres.devices, DeviceVerificationURL: request.config.DeviceVerificationURL,
			DeviceAuthorizationLimiter: api.NewDeviceAuthorizationLimiter(api.ClockFunc(request.options.Now)),
			Investigator:               investigator,
			InvestigationResults:       investigationResults,
			StoredResultGate:           storedResultGate,
			InvestigationSubmissions:   investigationSubmissions,
			InvestigationThreads:       investigationThreads,
			InvestigationRuns:          investigationRuns,
			RunHolderID:                runHolderID,
			ResultFeedback:             resultFeedback,
			NewResultID:                newInvestigationResultID,
			SourceRows:                 sourceRows,
			DirectReadGate:             directReadGate,
			DirectFactReader:           directFactReader,
			DirectCursorKeyring:        directread.CursorKeyring{ActiveKID: request.config.EvidenceIDActiveKID, Keys: request.config.EvidenceIDKeys},
			DataCatalogue:              dataReads.catalogue,
			DataOperations:             dataReads.operations,
			DataGraphQL:                dataReads.graphql,
			DataSubjects:               dataReads.subjects,
			DirectRelationships:        directRelationships,
			OrgModelConfigs:            orgModelConfigResolver,
			// CHAOS-4013: nil unless ACR_WORKLOAD_TOKEN_EXCHANGE_AUDIENCE
			// and ACR_WORKLOAD_TRUST_DOMAIN are both set -- see
			// buildWorkloadTokenExchange's own doc comment.
			WorkloadTokenExchange: workloadTokenExchanger,
			// nil unless ACR_OAUTH_ISSUER and ACR_OAUTH_RESOURCES are set;
			// config validation already required web assertions for it.
			OAuth: oauthRuntime(request.config, postgres.oauth, postgres.browserRefresh),
		},
	}
	return runtime, nil
}

// buildContextFabricInvestigator composes a real contextfabric.Investigator
// (CHAOS-3755) when the operator opted in AND the graph backend is
// separately configured. It never fails composition over an unconfigured
// optional dependency (ADR 0007's convention): if either condition is
// false, it returns all-nil and the investigations route degrades to a
// static 503 (see api.App.investigator / handleRuntimeUnavailable).
//
// The model runtime is a third, INDEPENDENT enablement (CHAOS-3770): it is
// constructed by newContextFabricModelRuntime only when a provider is
// configured, and stays nil otherwise. A nil model runtime does not stop
// the investigator from being composed -- the graph and canonical-fact
// layers are real and live either way, and every request degrades to a
// clean ErrModelUnavailable 503 instead. See newContextFabricModelRuntime.
//
// orgModelConfigStore is CHAOS-3775's per-organization layer over that same
// model runtime: when non-nil, the deployment-default runtime built here is
// wrapped in a modelruntimeresolver.Resolver so each request's actual
// runtime is chosen by the requesting organization's own stored
// configuration (falling through to this deployment default when the
// organization has none). When nil (no encryption key configured), the
// deployment-default runtime is used completely unwrapped, unchanged from
// pre-CHAOS-3775 behavior.
//
// The second return value is the immutable result store this engine already
// writes every answer through. open() wires it into
// api.RuntimeDependencies.InvestigationResults so the retrieval route
// (CHAOS-3746) reads back exactly what the investigation persisted, rather
// than composing a second store over the same table that could drift from
// it.

// falkorGraphTelemetry builds the falkorgraph.GraphTelemetry sink this
// package wires into every graph adapter it constructs. Factored out to a
// named, directly-testable function (CHAOS-3835 round-4 finding 3) rather
// than an inline SlogTelemetry{Logger: ...} literal, so a unit test can
// assert the wiring -- "the constructed sink carries the passed-in logger"
// -- without needing a graph backend configured or a live connection.
func falkorGraphTelemetry(logger *slog.Logger) falkorgraph.GraphTelemetry {
	return falkorGraphTelemetryWithMetrics(logger, nil)
}

// falkorGraphTelemetryWithMetrics is falkorGraphTelemetry plus the query-embed
// fallback counter: the sink counts each question whose query embed failed or
// timed out. A nil metrics leaves the sink log-only, exactly as before.
func falkorGraphTelemetryWithMetrics(logger *slog.Logger, metrics *hostedmetrics.Instruments) falkorgraph.GraphTelemetry {
	sink := falkorgraph.SlogTelemetry{Logger: logger}
	if metrics != nil {
		sink.QueryEmbedFallback = metrics.QueryEmbedFallback
		sink.BootstrapWait = metrics.GraphBootstrapWait
		sink.QueryEmbedLatency = metrics.QueryEmbedLatency
	}
	return sink
}

// graphLifecycleTelemetry builds the CHAOS-3898 S2a
// contextfabric.GraphLifecycleTelemetry sink, same factoring reasoning as
// falkorGraphTelemetry above. Wired unconditionally (design brief v4.1 F4's
// instrument-before-flip sub-order): cf_resolved_graph_key already fires on
// every graph call this process makes, at epoch 0, today -- proving the
// signal pipeline live in production before any organization's first real
// build/flip (a follow-up slice; Config.EpochResolver stays nil here).
func graphLifecycleTelemetry(logger *slog.Logger) contextfabric.GraphLifecycleTelemetry {
	return contextfabric.SlogGraphLifecycleTelemetry{Logger: logger}
}

// defaultRawSignalObserver is CHAOS-3890's default for
// graphConfig.RawSignalObserver: override, when non-nil, wins unchanged --
// this is the CHAOS-3858 measurement-harness escape hatch (the generative
// trial harness sets its own trialRawSignalCollector), and it must keep
// taking priority exactly as before. A nil override (every real deployment,
// per Options.RawSignalObserver's own doc comment) now falls through to
// graphrank.NewSlogRawSignalObserver rather than staying nil -- the SAME
// "wired unconditionally, gated by log level, no separate config knob"
// convention graphConfig.ResolutionTracer below already uses. Factored out
// to a named, directly-testable function for the same reason
// falkorGraphTelemetry above is: asserting this wiring should not require a
// graph backend configured or a live connection.
func defaultRawSignalObserver(override graphrank.RawSignalObserver, logger *slog.Logger) graphrank.RawSignalObserver {
	if override != nil {
		return override
	}
	return graphrank.NewSlogRawSignalObserver(logger)
}

// defaultResolutionTracer is the deployed construction of
// graphConfig.ResolutionTracer: override, when non-nil, wins unchanged --
// the CHAOS-3742 acceptance-debt escape hatch (a test or in-process
// harness capturing trace events directly rather than parsing slog
// output), nil for every real caller per Options.ResolutionTracer's own
// doc comment. A nil override falls through to
// graphrank.NewSlogResolutionTracer, wired unconditionally since
// CHAOS-3884 under the same "always on, gated by log level, no separate
// config knob" convention Telemetry and defaultRawSignalObserver above
// use.
//
// The stage lines this sink emits are NOT uniformly Debug: the rig
// visibility work promoted the retrieval stages and every folded summary
// to Info, and the per-candidate lines below them stayed Debug (see
// graphrank.SlogResolutionTracer's own switch for which is which). A
// deployment running at Info therefore gets the resolution's decisions
// and folds, not silence.
//
// Factored out to a named, directly-testable function for the same reason
// defaultRawSignalObserver above is, and for one more: this is the
// construction a deployed-wiring proof must drive. A test that builds its
// own sink proves formatting only -- it cannot fail when the runtime
// stops installing one.
func defaultResolutionTracer(override graphrank.ResolutionTracer, logger *slog.Logger) graphrank.ResolutionTracer {
	if override != nil {
		return override
	}
	return graphrank.NewSlogResolutionTracer(logger)
}

// contextFabricEngineTelemetry is CHAOS-4103's default for
// EngineDependencies.Telemetry: options.EngineTelemetry, when non-nil, WINS
// unchanged -- the CHAOS-3742 generative trial harness sets its own
// capturing implementation so a synthesis-status override's outcome reaches
// the trial report row instead of only a slog WARN line (see
// Options.EngineTelemetry's own doc comment). A nil override (every real
// deployment) falls through to contextfabric.NewSlogEngineTelemetry, exactly
// the AC-3782-8 wiring this replaces -- byte-identical production behavior.
// Factored out to a named, directly-testable function for the same reason
// defaultRawSignalObserver above is.
func contextFabricEngineTelemetry(options Options) contextfabric.EngineTelemetry {
	if options.EngineTelemetry != nil {
		return options.EngineTelemetry
	}
	var record func(string)
	if metrics := options.Metrics; metrics != nil {
		record = func(string) { metrics.LimitationDisclosureSkipped(context.Background()) }
	}
	contextfabric.SetLimitationDisclosureSkipSink(options.Logger, record)
	return contextfabric.NewSlogEngineTelemetry(options.Logger).WithMetrics(options.Metrics)
}

// buildGraphLifecycleResolver returns the CHAOS-3898 S2a-2 read-side
// OrgEpochResolver, or nil when pglifecycle.EnvConfig.Enabled is false (the
// default) -- see that type's own doc comment for why this master switch
// exists and why acr-api and acr-projector MUST be configured with the
// SAME value. db is postgresComponents.db, the one PostgreSQL pool this
// package ever opens.
func buildGraphLifecycleResolver(db *sql.DB, telemetry contextfabric.GraphLifecycleTelemetry) (contextfabric.OrgEpochResolver, error) {
	envCfg, err := pglifecycle.ConfigFromEnv(os.LookupEnv)
	if err != nil {
		return nil, err
	}
	if !envCfg.Enabled {
		return nil, nil
	}
	store, err := pglifecycle.NewStore(db)
	if err != nil {
		return nil, err
	}
	store.Telemetry = telemetry
	resolver, err := pglifecycle.NewResolver(store)
	if err != nil {
		return nil, err
	}
	return pglifecycle.NewCachedResolver(resolver, envCfg.Lease, pglifecycle.CachedResolverOptions{})
}

// buildContextFabricGraphReader composes the falkorgraph.Adapter (plus its
// paired embed-retrieval identity, which callers of buildContextFabricInvestigator
// still need downstream for EngineOptions.ReuseVersionAuthorities) --
// factored out of buildContextFabricInvestigator (CHAOS-3884 replay
// harness, team-lead ruling 2026-08-17 option (c)) so a SECOND graph reader
// pointed at the SAME live graph, differing ONLY in wireIdentityUniverse,
// can be built without duplicating this composition logic. Production
// (buildContextFabricInvestigator) always passes wireIdentityUniverse=true
// -- this parameter exists for the replay harness alone; no other caller
// should ever pass false.
//
// wireIdentityUniverse=false leaves graphConfig.IdentityUniverse unset,
// which is EXACTLY pre-CHAOS-3884 behavior (Config.IdentityUniverse's own
// doc comment: nil-safe, degrades to no identity fast path). This is the
// replay harness's "arm A" / baseline: the OLD resolver behavior recovered
// inside the NEW binary, by construction, because CHAOS-3884's entire
// commit-path change sits behind this one nil-checked dependency.
// Returns *falkorgraph.Adapter, not the narrower contextfabric.GraphReader
// interface (CHAOS-4042 PR3): buildContextFabricInvestigator's own
// anchorMembershipVerifier wiring needs the concrete adapter's AnchorMember
// method, which is deliberately NOT part of the GraphReader interface (see
// graphrank.GraphAnchorMemberFunc's own doc comment for why -- a new
// interface method would ripple through every fake GraphReader
// implementation in the test suite for a capability only one caller needs).
// Every other caller of this return value already only needs
// contextfabric.GraphReader's own methods, which *Adapter satisfies
// implicitly.
func buildContextFabricGraphReader(request buildRequest, postgres postgresComponents, clickhouse clickHouseComponents, wireIdentityUniverse bool) (*falkorgraph.Adapter, string, error) {
	graphConfig, err := falkorgraph.ConfigFromEnv(os.LookupEnv)
	if err != nil {
		return nil, "", fmt.Errorf("load context fabric graph configuration: %w", err)
	}
	// Codex round-3 F2: supply a real telemetry sink. Left nil, every graph
	// signal -- including the per-request vector-degradation signal -- was
	// discarded, while documentation claimed operators could observe it.
	//
	// CHAOS-3835 round-4 finding 3: the sink must carry THIS process's
	// configured logger (request.options.Logger -- the same one every
	// other sink in this function already uses, e.g. NewSlogEngineTelemetry
	// below), not slog.Default() -- SlogTelemetry{} (no Logger) falls back
	// to slog.Default(), which ignores ACR_LOG_LEVEL and whatever handler
	// main.go actually configured. Every signal this package emits --
	// including the CHAOS-3835 id-only skip counts, whose entire purpose is
	// being visible at the operator's configured level -- was reaching a
	// DIFFERENT, unconfigured logger instead, satisfying
	// internal/contextfabric/AGENTS.md's "reported, never inferred"
	// invariant only cosmetically.
	graphConfig.Telemetry = falkorGraphTelemetryWithMetrics(request.options.Logger, request.options.Metrics)
	// CHAOS-3898 S2a (design brief §2.0): startup/config assertion, and the
	// §5b signal sink wired unconditionally.
	graphConfig.LifecycleTelemetry = graphLifecycleTelemetry(request.options.Logger)
	if err := falkorgraph.AssertResolvedPrefix(request.options.Logger, graphConfig.LifecycleTelemetry, graphConfig.GraphPrefix); err != nil {
		return nil, "", fmt.Errorf("context fabric graph key prefix: %w", err)
	}
	// CHAOS-3898 S2a-2 (design brief §3.1): non-nil ONLY when an operator
	// has set pglifecycle.EnvEnabled -- see buildGraphLifecycleResolver's
	// own doc comment. This is the READ side of the same KeyResolver
	// acr-projector's write side must agree with: once ANY organization
	// has actually flipped, investigation reads MUST resolve the new
	// active epoch too, or they would keep reading the OLD epoch's key --
	// which, once retired, no longer exists and would silently
	// auto-recreate as an EMPTY graph (FalkorDB's own auto-create-on-read
	// behavior, identity.go:99). Every production deployment stays
	// byte-identical to pre-CHAOS-3898 output until this flag is
	// explicitly set (and stays a correctness no-op even then, until some
	// organization's first BeginBuild).
	epochResolver, err := buildGraphLifecycleResolver(postgres.db, graphConfig.LifecycleTelemetry)
	if err != nil {
		return nil, "", fmt.Errorf("context fabric graph lifecycle resolver: %w", err)
	}
	graphConfig.EpochResolver = epochResolver
	// CHAOS-3890: see defaultRawSignalObserver's own doc comment -- a nil
	// Options.RawSignalObserver (every real deployment) now defaults to a
	// debug-gated slog sink instead of staying nil forever; an explicit
	// override (the generative-trial harness) still takes priority
	// unchanged.
	graphConfig.RawSignalObserver = defaultRawSignalObserver(request.options.RawSignalObserver, request.options.Logger)
	graphConfig.ResolutionTracer = defaultResolutionTracer(request.options.ResolutionTracer, request.options.Logger)
	// THE COMPARISON OBSERVABLE, WIRED UNCONDITIONALLY AND AT INFO.
	//
	// The resolution tracer wired on the line above logs at Debug, so it is
	// silent for any deployment running at its usual Info/Warn level. That is
	// a correct description of a DEBUGGING aid, and it is exactly why it
	// cannot be the observable for a behaviour change -- on a deployed rig it
	// emits nothing, and it carries a background context so even raising the
	// level would not let an operator correlate a line to a request.
	//
	// This sink is the other kind of thing. It emits at Info, on the caller's
	// own context, so every comparison decision is legible under the DEPLOYED
	// configuration rather than only under a debugging one. There is no
	// boolean toggle for the same reason the tracer has none: an observable
	// behind a flag somebody has to remember to flip is an observable that
	// will be off when it is needed.
	graphConfig.OperandResolutionSink = graphrank.NewSlogOperandResolutionSink(request.options.Logger)
	// CHAOS-3972 P3: wired UNCONDITIONALLY, not gated alongside
	// wireIdentityUniverse below -- graphrank.ValidateHandleGrammar/
	// HandleSourceColumn are pure, no-I/O registry lookups (no ClickHouse
	// client to share or withhold), so there is no "arm A baseline" reason
	// to leave this off the way CensusFunc/IdentityUniverse are gated.
	graphConfig.HandleGrammarChecker = func(kind contractsv1.ContextFabricSubjectKind, patternID, value string) (string, bool) {
		if !graphrank.ValidateHandleGrammar(graphrank.CensusKind(kind), patternID, value) {
			return "", false
		}
		return graphrank.HandleSourceColumn(graphrank.CensusKind(kind), patternID)
	}
	// CHAOS-4042 (team-lead ruling): default false -- see
	// config.Config.AnchorMembershipOffersEnabled's own doc comment for
	// why this stays off until a follow-up ships pinned-epoch
	// reconciliation and redemption-time re-authorization.
	graphConfig.AnchorMembershipOffersEnabled = request.config.AnchorMembershipOffersEnabled
	if wireIdentityUniverse {
		// CHAOS-3884 (Option C): closes over the SAME ClickHouse query client
		// devhealthfacts.NewProviders already uses below, so the identity
		// universe read shares the deployment's one live ClickHouse connection
		// rather than opening a second one. Nil-safe by construction --
		// falkorgraph.Config.IdentityUniverse's doc comment -- so leaving this
		// unset (e.g. in a future caller) degrades to no identity fast path,
		// never a startup failure.
		graphConfig.IdentityUniverse = func(ctx context.Context, orgID string) ([]graphrank.IdentityRow, time.Time, bool, error) {
			return devhealthsource.IdentityUniverse(ctx, clickhouse.queryClient, orgID)
		}
		// CHAOS-3896 Slice C (design brief v6 §1.3/§1.4): the source census
		// -- shares the SAME live ClickHouse query client IdentityUniverse
		// above already uses, rather than opening a second connection.
		// Nil-safe by construction (graphrank.ResolveDeps.CensusFunc's own
		// doc comment: nil means the round never runs, at zero cost, for
		// every caller that leaves this unset) -- gated alongside
		// IdentityUniverse, not unconditionally, because the census round's
		// own anchor binding (BindAnchor) consumes the SAME AliasLookup
		// completeness signal IdentityUniverse feeds (reader.go); leaving
		// both off together keeps the replay harness's wireIdentityUniverse=false
		// "arm A" baseline a clean, fully pre-CHAOS-3884/3896/3899 comparison,
		// exactly as this function's own doc comment describes that arm.
		graphConfig.CensusFunc = devhealthsource.NewCensusFunc(clickhouse.queryClient)
		// CHAOS-12463: a ticket key binds only through this read, so it goes
		// wherever the census goes.
		graphConfig.WorkItemKeyPrefix = devhealthsource.NewWorkItemKeyPrefixFunc(clickhouse.queryClient)
	}
	// CHAOS-3778: vector retrieval is optional. An unconfigured embedder
	// leaves the lexical retrieval path exactly as it was.
	embedderOptions, err := falkorgraph.EmbedderFromEnv(os.LookupEnv)
	if err != nil {
		return nil, "", fmt.Errorf("load context fabric embedder configuration: %w", err)
	}
	// CHAOS-3841: an optional LRU over the READ path's single-text (query)
	// Embed calls only -- see embedcache's package doc. Wired here, not in
	// falkorgraph.EmbedderFromEnv, so acr-projector's batch-embedding writer
	// (cmd/acr-projector/runtime.go) never carries this cache: it is a
	// read-path concern, and EmbedderFromEnv is the one construction point
	// both binaries share. Wrap is a no-op (returns embedderOptions.Embedder
	// unchanged) when the cache is not enabled or no embedder is configured.
	embedCacheConfig, err := embedcache.ConfigFromEnv(os.LookupEnv)
	if err != nil {
		return nil, "", fmt.Errorf("load context fabric embed query cache configuration: %w", err)
	}
	embedderOptions.Embedder = embedcache.Wrap(embedderOptions.Embedder, embedCacheConfig)
	// CHAOS-3833: the deployment-current embed retrieval identity for
	// answer reuse, derived from the SAME embedprovider configuration the
	// embedder above was built from ("none" when vector retrieval is off).
	// Threaded into EngineOptions below so every Save persists it and
	// every reuse lookup compares it conjunctively -- see
	// contextfabric.ReuseKey's CHAOS-3833 doc comment.
	embedRetrievalIdentity, err := falkorgraph.EmbedRetrievalIdentityFromEnv(os.LookupEnv)
	if err != nil {
		return nil, "", fmt.Errorf("load context fabric embed retrieval identity: %w", err)
	}
	graphReader, err := falkorgraph.NewWithEmbedder(graphConfig, embedderOptions)
	if err != nil {
		return nil, "", fmt.Errorf("initialize context fabric graph adapter: %w", err)
	}
	return graphReader, embedRetrievalIdentity, nil
}

func buildContextFabricInvestigator(ctx context.Context, request buildRequest, postgres postgresComponents, clickhouse clickHouseComponents, orgModelConfigs contextfabric.OrgModelConfigResolver) (contextfabric.Investigator, *pginvestigation.Store, *pgclarification.Sink, *pgstructureselection.Sink, error) {
	if !request.config.EnableContextFabricInvestigations || !falkorgraph.Configured(os.LookupEnv) {
		return nil, nil, nil, nil, nil
	}
	// An unset request timeout (zero) is defaulted by the route layer to a
	// value above the reserve; only a set value is checked here.
	if err := contextfabric.ValidateSynthesisCompositionReserve(request.config.RequestTimeout); request.config.RequestTimeout > 0 && err != nil {
		return nil, nil, nil, nil, err
	}
	graphReader, embedRetrievalIdentity, err := buildContextFabricGraphReader(request, postgres, clickhouse, true)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	// handleVerifier (CHAOS-3900 P1.E) adapts graphrank.VerifyHandle over
	// the SAME devhealthsource.NewCensusFunc(clickhouse.queryClient)
	// construction buildContextFabricGraphReader above already wires onto
	// graphConfig.CensusFunc (when wireIdentityUniverse=true, which this
	// caller always passes -- see that function's own doc comment) --
	// wrapping the client a second time here is cheap (NewCensusFunc is a
	// stateless closure constructor, not a new connection) and keeps this
	// dependency visible at Engine's own construction site rather than
	// threading it out of buildContextFabricGraphReader's unrelated return
	// signature. contextfabric.Engine fails a handr_ redemption CLOSED
	// when this is nil (HandleVerifier's own doc comment); it is never
	// nil here because request.config.EnableContextFabricInvestigations
	// gating above already requires falkorgraph.Configured, and this
	// function's own ClickHouse component is always live by the time it
	// is called.
	censusFunc := devhealthsource.NewCensusFunc(clickhouse.queryClient)
	handleVerifier := contextfabric.HandleVerifier(func(ctx context.Context, orgID string, kind contractsv1.ContextFabricSubjectKind, patternID, value string) (bool, contextfabric.HandleVerificationReason) {
		ok, reason := graphrank.VerifyHandle(ctx, orgID, kind, patternID, value, censusFunc)
		return ok, contextfabric.HandleVerificationReason(reason)
	})
	// anchorVerifier (CHAOS-3900 P1.E, team-lead ruling) adapts
	// graphrank.VerifyAnchorClaimantUnique over the SAME
	// devhealthsource.IdentityUniverse construction
	// buildContextFabricGraphReader above already wires onto
	// graphConfig.IdentityUniverse -- same "wrap the client a second time,
	// cheaply" reasoning as handleVerifier above. contextfabric.Engine
	// fails an ancr_ redemption CLOSED when this is nil (AnchorVerifier's
	// own doc comment).
	identityUniverse := graphrank.IdentityUniverseFunc(func(ctx context.Context, orgID string) ([]graphrank.IdentityRow, time.Time, bool, error) {
		return devhealthsource.IdentityUniverse(ctx, clickhouse.queryClient, orgID)
	})
	anchorVerifier := contextfabric.AnchorVerifier(func(ctx context.Context, orgID string, kind contractsv1.ContextFabricSubjectKind, canonicalID, matchedTermHash string) (bool, contextfabric.AnchorVerificationReason) {
		ok, reason := graphrank.VerifyAnchorClaimantUnique(ctx, orgID, kind, canonicalID, matchedTermHash, identityUniverse)
		return ok, contextfabric.AnchorVerificationReason(reason)
	})
	// anchorMembershipVerifier (CHAOS-4042, sol-max ruling) adapts
	// graphrank.VerifyAnchorClaimantMembership over the SAME identityUniverse
	// construction anchorVerifier above uses, PLUS (PR3) graphReader's own
	// AnchorMember method for the graph-side pinned-epoch reconciliation +
	// redemption re-authorization half -- binding/scope now actually reach
	// the graph read they were always threaded here for.
	anchorMembershipVerifier := contextfabric.AnchorMembershipVerifier(func(ctx context.Context, principal storage.Principal, scope contractsv1.ContextFabricRequestedScope, binding contextfabric.ResolvedGraphBinding, kind contractsv1.ContextFabricSubjectKind, canonicalID, matchedTermHash string) (bool, contextfabric.AnchorVerificationReason) {
		ok, reason := graphrank.VerifyAnchorClaimantMembership(ctx, principal, scope, binding, kind, canonicalID, matchedTermHash, identityUniverse, graphReader.AnchorMember)
		return ok, contextfabric.AnchorVerificationReason(reason)
	})
	// candidateVerifier (CHAOS-4012) adapts the SAME graphReader.AnchorMember
	// construction anchorMembershipVerifier above uses -- the graph-side
	// existence+re-authorization half ALONE, no identityUniverse layer:
	// see CandidateVerifier's own doc comment (structure.go) for why a
	// candidate offer's redemption proof stops at "does this (kind,
	// canonical_id) still exist and remain authorized," never a term-
	// uniqueness claim. No new graph backend method, no new composition-
	// root dependency.
	candidateVerifier := contextfabric.CandidateVerifier(func(ctx context.Context, principal storage.Principal, scope contractsv1.ContextFabricRequestedScope, binding contextfabric.ResolvedGraphBinding, kind contractsv1.ContextFabricSubjectKind, canonicalID string) (bool, contextfabric.CandidateVerificationReason) {
		result, err := graphReader.AnchorMember(ctx, principal, scope, binding, kind, canonicalID)
		if err != nil {
			return false, contextfabric.CandidateVerificationGraphUnverifiable
		}
		if result.Unverifiable {
			return false, contextfabric.CandidateVerificationGraphUnverifiable
		}
		if !result.Exists || !result.Authorized {
			return false, contextfabric.CandidateVerificationClaimLost
		}
		return true, contextfabric.CandidateVerificationValid
	})
	// priorConsultant (CHAOS-3977 P5, design brief §3.4) is nil unless
	// ACR_CONTEXT_FABRIC_STRUCTURE_PRIORS_ENABLED is set -- the deployment-
	// wide half of the "flag-gated per org, default OFF" gate; the per-org
	// half is the active-version pointer itself (pgstructurepriors.Store.GetActive
	// degrades to "no active version" for any org that was never flipped,
	// DP8(a)). Shares postgres.db with every other Postgres-backed
	// dependency in this function -- read-only, no separate connection.
	var priorConsultant contextfabric.PriorConsultant
	var priorHandleGrammarChecker contextfabric.HandleGrammarChecker
	if request.config.StructurePriorsEnabled {
		priorStore, err := pgstructurepriors.NewStore(postgres.db)
		if err != nil {
			return nil, nil, nil, nil, fmt.Errorf("initialize structure prior store: %w", err)
		}
		priorConsultant = contextfabric.NewPriorConsultant(priorStore)
		// priorHandleGrammarChecker mirrors graphConfig.HandleGrammarChecker
		// (buildContextFabricGraphReader, above) exactly -- the SAME pure,
		// no-I/O registry lookup, duplicated here because Engine's own prior
		// consultation (priors_consult.go) merges AFTER ResolveSubjects
		// returns, outside that function's own call boundary -- see
		// EngineDependencies.PriorHandleGrammarChecker's own doc comment.
		priorHandleGrammarChecker = func(kind contractsv1.ContextFabricSubjectKind, patternID, value string) (string, bool) {
			if !graphrank.ValidateHandleGrammar(graphrank.CensusKind(kind), patternID, value) {
				return "", false
			}
			return graphrank.HandleSourceColumn(graphrank.CensusKind(kind), patternID)
		}
	}
	factRegistry, err := contextfabric.NewFactCapabilityRegistry(
		// CHAOS-4377: wired through NewInstrumentedProviders, not
		// NewProviders directly, with readers.NewSlogInstrumentation over
		// this runtime's own request.options.Logger -- see
		// devhealthfacts.NewInstrumentedProviders' own doc comment for why
		// this is log/slog and never readers.NewOTelInstrumentation
		// (suppressModelTelemetryExport below leaves no live OTel exporter
		// for it to report through).
		//
		// CHAOS-7257: the slog instrumentation is wrapped so a ClickHouse
		// read-budget exception (Code 307/158) on a fact statement is also a
		// Warn with the closed reason read_budget_exceeded and the statement id.
		//
		// CHAOS-12607: the completion distribution is emitted only when the
		// deployment turns it on (Config.CompletionDistributionEnabled).
		devhealthfacts.NewInstrumentedProvidersWithOptions(clickhouse.queryClient, devhealthfacts.NewBudgetWarningInstrumentation(
			devhealthfacts.NewReadStatsInstrumentation(readers.NewSlogInstrumentation(request.options.Logger, slog.LevelInfo), request.options.Logger, request.options.Now), request.options.Logger),
			devhealthfacts.ProviderOptions{
				Operations: request.sourceHealthOperations, CompletionDistributionEnabled: request.config.CompletionDistributionEnabled, Metrics: request.options.Metrics,
				// CHAOS-12554: the sunburst's table, read through the same
				// operation holder (see Config.ContextFabricInvestmentSunburstEnabled).
				InvestmentSunburstEnabled: request.config.ContextFabricInvestmentSunburstEnabled,
				// CHAOS-12690: the repository mix from the ops breakdown.
				InvestmentRepositoryFromOps: request.config.ContextFabricInvestmentRepositoryFromOpsEnabled,
				InvestmentTeamFromOps:       request.config.ContextFabricInvestmentTeamFromOpsEnabled,
				// CHAOS-13070: the team table of the sankey, read from SQL
				// beside the ops mix (Config.ContextFabricInvestmentSankeyEnabled).
				InvestmentSankeyEnabled: request.config.ContextFabricInvestmentSankeyEnabled,
			}),
		// CHAOS-4099 stage 2: the real ScopeExpander over the SAME
		// ClickHouse client every FactProvider above shares -- activating
		// the 3 ratified project-origin policies (fact_scope.go's own
		// Enabled flip). No control-flow change: an unwired ScopeExpander
		// would have made every enabled policy fail closed to
		// policy_unavailable exactly as stage 1 did (NewFactReadScopeResolver's
		// own doc comment), so this line is the ENTIRE activation.
		// CHAOS-4521: Logger is request.options.Logger, never left nil.
		// A nil Logger falls back to slog.Default(), which ignores
		// ACR_LOG_LEVEL and this runtime's configured handler -- the same
		// reasoning already recorded above for falkorgraph.SlogTelemetry.
		contextfabric.FactRegistryOptions{Now: request.options.Now, Logger: request.options.Logger, ScopeExpander: devhealthfacts.NewScopeExpander(clickhouse.queryClient)},
	)
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("initialize canonical fact registry: %w", err)
	}
	// CHAOS-3782: WithAnswerReuse turns on Save's reuse-column bookkeeping
	// and FindReusable/InvalidateOrganizationReuse. request.config.AnswerReuseMaxAge
	// is condition 4's staleness window -- see its doc comment (D15
	// hazard) for why it must stay conservative. Zero (the unset default;
	// config.Config.Validate lets zero through as "disabled") means
	// answer reuse stays off entirely: WithAnswerReuse is not passed, so
	// Save never writes reuse columns and FindReusable always misses.
	reuseEnabled := request.config.AnswerReuseMaxAge > 0
	// CHAOS-11948: Get and FindReusable decide the closed-thread rule on the
	// runtime's clock, the one the thread routes pass.
	// CHAOS-11952: the read rule for a submission with no thread follows the
	// retention switch, the one the retention job runs on.
	storeOpts := []pginvestigation.StoreOption{pginvestigation.WithClock(request.options.Now), pginvestigation.WithUnthreadedRecordRetention(request.config.AskDevRetentionEnabled)}
	if reuseEnabled {
		storeOpts = append(storeOpts, pginvestigation.WithAnswerReuse(request.config.AnswerReuseMaxAge))
	}
	investigationStore, err := pginvestigation.NewStore(postgres.db, storeOpts...)
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("initialize investigation result store: %w", err)
	}
	// reuseSnapshotter and reuseEpochSnapshotter both
	// stay nil when reuse is disabled -- Engine then never queries
	// checkpoints for a snapshot it would immediately discard
	// (reuseColumnsFor short-circuits on !s.reuseEnabled before ever
	// consulting one).
	// CHAOS-3782 Codex round-3 finding 1: these two MUST be wired
	// together, from the same reuseEnabled switch -- the same
	// *pginvestigation.Store satisfies both SourceWatermarkSnapshotter
	// and RebuildEpochSnapshotter, and Engine treats a nil
	// ReuseEpochSnapshotter exactly like reuse being off entirely (see
	// EngineDependencies.ReuseEpochSnapshotter's doc comment): a saved
	// row with a nil invalidation_epoch never satisfies store.go's
	// FindReusable, so wiring only the watermark half silently disables
	// reuse for every new result while looking fully configured.
	var reuseSnapshotter contextfabric.SourceWatermarkSnapshotter
	var reuseEpochSnapshotter contextfabric.RebuildEpochSnapshotter
	if reuseEnabled {
		reuseSnapshotter = investigationStore
		reuseEpochSnapshotter = investigationStore
	}
	// CHAOS-4355: resolved once, here (before either model runtime is
	// built) and shared with BOTH newContextFabricModelRuntime and
	// wrapWithOrgModelRuntimeResolver below AND RuntimeAnswerSynthesizer
	// further down, so every one of this investigation's engine-telemetry
	// signals -- RecordProjectedRowsCount, RecordModelRowsStripped -- reports
	// through the IDENTICAL sink, never a second, independently-resolved
	// instance that could silently diverge from the CHAOS-4103
	// Options.EngineTelemetry override.
	engineTelemetry := contextFabricEngineTelemetry(request.options)
	// nil when no model provider is configured; see the function doc
	// comment and newContextFabricModelRuntime. CHAOS-3742: an explicit
	// ModelRuntimeOverride takes priority over the env-driven deployment
	// runtime -- see Options.ModelRuntimeOverride's doc comment. Every
	// real caller leaves this nil, so behavior is unchanged unless a
	// caller opts in.
	deploymentDefaultRuntime := request.options.ModelRuntimeOverride
	if deploymentDefaultRuntime == nil {
		deploymentDefaultRuntime, err = newContextFabricModelRuntime(ctx, os.LookupEnv, engineTelemetry, request.options.Logger)
		if err != nil {
			return nil, nil, nil, nil, err
		}
	}
	modelRuntime, orgResolver, err := wrapWithOrgModelRuntimeResolver(deploymentDefaultRuntime, orgModelConfigs, os.LookupEnv, engineTelemetry, request.options.Logger)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	receiptSink, err := buildModelReceiptSink(postgres)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	// Offer phrasing resolves through the same per-organization resolver as
	// interpretation and synthesis: the organization's own model first, the
	// deployment default only when the turn may use it. With no
	// per-organization support wired, a resolver over the deployment default
	// alone still honors a withheld turn. No deployment runtime and no
	// resolver leaves offerPhraser nil, the same "optional dependency
	// absent" degradation every other EngineDependencies field uses.
	var offerPhraser contextfabric.OfferPhraser
	phrasingRuntime := offerPhrasingRuntimeFor(orgResolver, deploymentDefaultRuntime)
	if phrasingRuntime != nil {
		offerPhraser = contextfabric.RuntimeOfferPhraser{Runtime: phrasingRuntime, Sink: receiptSink, Logger: request.options.Logger}
	}
	// CHAOS-13002: the read planner resolves the same way, and it is wired
	// whatever the switch says; EngineOptions.ReadFallbackEnabled decides
	// whether it is ever called.
	var readPlanner contextfabric.ReadPlanner
	if planningRuntime := readPlanningRuntimeFor(orgResolver, deploymentDefaultRuntime); planningRuntime != nil {
		readPlanner = contextfabric.RuntimeReadPlanner{Runtime: planningRuntime, Sink: receiptSink, Logger: request.options.Logger}
	}
	// orgModelConfigs is already an interface value that is nil when no
	// per-organization source is configured (buildOrgModelConfigResolver
	// never returns a typed nil).
	reuseModelIdentityConfigs := orgModelConfigs
	// CHAOS-3859 (capture-only phase): unconditional, independent of
	// reuseEnabled -- capture only needs PriorSubjectReceipts resolution
	// (e.results != nil, i.e. the investigator itself being composed),
	// which does not require answer reuse to be turned on. Constructed
	// here, as the LAST fallible step before NewEngine, deliberately: an
	// earlier construction point would need its own Close() on every
	// subsequent error return in this function to avoid leaking its
	// background worker goroutine, and this is the only remaining one.
	// See pgclarification.Sink's own doc comment for the fail-open,
	// bounded-queue contract it upholds; open() below is responsible for
	// Close()-ing it before the Postgres pool it shares with everything
	// else in this function.
	clarificationSink, err := pgclarification.NewSink(postgres.db, pgclarification.SinkOptions{Logger: request.options.Logger})
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("initialize clarification selection sink: %w", err)
	}
	// CHAOS-3927 P4: clarificationSink's own structure-offer twin, SAME
	// unconditional/reuseEnabled-independent construction reasoning as
	// clarificationSink immediately above -- capture only needs
	// e.results != nil, not answer reuse.
	structureSelectionSink, err := pgstructureselection.NewSink(postgres.db, pgstructureselection.SinkOptions{Logger: request.options.Logger})
	if err != nil {
		closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = clarificationSink.Close(closeCtx)
		cancel()
		return nil, nil, nil, nil, fmt.Errorf("initialize structure selection sink: %w", err)
	}
	// engineTelemetry was resolved earlier (before either model runtime was
	// built -- see that declaration's own doc comment) so this and the
	// model runtimes above share one instance.
	// Graph-only composition remains available when ClickHouse is absent.
	// A tuple cannot reuse without this port; the engine then takes a miss.
	var workItemMembership contextfabric.WorkItemMembershipPort
	var treeWorkItemFilter contextfabric.TreeWorkItemFilter
	if clickhouse.queryClient != nil {
		reader, err := devhealthfacts.NewWorkItemMembershipReader(clickhouse.queryClient, devhealthfacts.WorkItemMembershipReaderOptions{
			Telemetry: contextfabric.NewSlogWorkItemMembershipTelemetry(request.options.Logger),
		})
		if err != nil {
			return nil, nil, nil, nil, fmt.Errorf("initialize work item membership reader: %w", err)
		}
		workItemMembership = reader
		// The status and completion qualifier of a repository's walked
		// work items reads the same ClickHouse client the fact providers share.
		treeWorkItemFilter = devhealthfacts.NewTreeWorkItemFilterReader(clickhouse.queryClient)
	}
	// The repository's work items are walked in the graph store, by the same
	// adapter the engine reads the graph through, and held under a bounded
	// admission as the project read's census is.
	treeWorkItemGate, err := contextfabric.NewWorkItemMembershipGate(contextfabric.DefaultWorkItemMembershipMaxInFlight, contextfabric.DefaultWorkItemMembershipQueueCapacity)
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("initialize repository work item admission: %w", err)
	}
	questionInterpreter, err := newContextFabricQuestionInterpreter(modelRuntime, receiptSink, engineTelemetry, factRegistry, request.options.InterpretationEnsembleSize, request.options.Logger)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	suppliedSynthesizer, err := genkitruntime.NewSuppliedSynthesizer(genkitruntime.SuppliedSynthesizerConfig{})
	if err != nil {
		return nil, nil, nil, nil, err
	}
	clientSynthesis := synthesisprompt.ClientAssembly()
	clientSynthesis.ParseDraft = suppliedSynthesizer.Parse
	engine, err := contextfabric.NewEngine(contextfabric.EngineDependencies{
		// CHAOS-12632: the free-text handle grammar, for the interpretation
		// terms line's handle_bound field.
		QuestionHandleProbe: func(question string) bool { return len(graphrank.BindHandles(question)) > 0 },
		WorkItemMembership:  workItemMembership,
		TreeWorkItemGraph:   graphReader,
		TreeWorkItemFilter:  treeWorkItemFilter,
		TreeWorkItemGate:    treeWorkItemGate,
		// FrameTelemetry is wired here and NOT discovered by a type
		// assertion, for the reason FamilyTelemetry beside it is: an
		// optional telemetry interface that nothing implements in
		// production is how an entire signal disappeared once already
		// while every test passed. There is no repairer to wire: the
		// bounded repair and its bound are deferred to their own change,
		// so an invalid frame is REFUSED and recorded as such -- the
		// honest outcome, and never a silent pass-through.
		// Requirements is the SAME factRegistry wired as Facts below. It
		// is passed for its DECLARATIONS, not for reading: the obligation
		// -> requirement derivation crosses a validated frame with what
		// each producer declares it can serve, and reads nothing. Wiring
		// it here is what makes the requirement telemetry a live signal
		// rather than a counter on an unreachable function -- the
		// disposition recorded when the declaration slice shipped without
		// telemetry.
		// CHAOS-5638: SampledRuntime is the SAME resolved runtime the
		// single-sample path uses, so an ensemble can never read a
		// different per-organization runtime than an ordinary interpret
		// would have. sampledModelRuntime returns nil unless that runtime
		// really implements the port, and EnsembleSize defaults to 1, so
		// the pair is inert until a composition asks for N>1.
		Interpreter: questionInterpreter,
		// The SAME factRegistry again, for the engine's own derivation of
		// this turn's requirement rows at assembly. It is wired rather
		// than discovered for the reason stated above, and it is wired at
		// all for a second one: an outcome layer whose deriver is nil
		// derives no rows, and every answer would then serve the
		// `not_derived` completeness state -- the layer present in the
		// contract and dead in production, which is the disposition this
		// file's own comment records happening once already.
		Requirements: factRegistry,
		// The SAME factRegistry again, for the observation-key snapshot the
		// engine's read evaluator and read-population layer thread through
		// one finalization -- see ObservationKeys' own doc comment
		// (EngineDependencies) and *FactCapabilityRegistry.ObservationKeyAssignment.
		// Wired for the identical reason Requirements is: left nil, every
		// threshold comparison falls back to counting fact KINDS, silently
		// losing the "two kinds, one observation" disclosure this registry
		// declares.
		ObservationKeys: factRegistry,
		Graph:           graphReader,
		Facts:           factRegistry,
		Synthesizer:     contextfabric.RuntimeAnswerSynthesizer{Runtime: modelRuntime, Sink: receiptSink, Options: contextFabricSynthesizerOptions(request.options.ServiceVersion, request.config.ContextFabricInvestmentRepositoryFromOpsEnabled, request.config.ContextFabricInvestmentTeamFromOpsEnabled), Telemetry: engineTelemetry, ClientSynthesis: clientSynthesis, FactCapabilities: factRegistry.Capabilities()},
		Results:         investigationStore,
		ReuseGate:       investigationStore,
		// CHAOS-3782 Codex round-1 F1: same *pginvestigation.Store also
		// implements SourceWatermarkSnapshotter, so Engine can capture
		// the reuse snapshot itself, before the graph read, rather than
		// Save taking a later (too late) one.
		ReuseSnapshotter: reuseSnapshotter,
		// CHAOS-3782 Codex round-3 finding 1: wired from the same
		// reuseEnabled switch, on the same investigationStore, as
		// ReuseSnapshotter immediately above -- see that variable's
		// declaration for why these two must never be set independently.
		ReuseEpochSnapshotter: reuseEpochSnapshotter,
		// Wired unconditionally: the anchor binding's ownership freshness is
		// read whether or not answer reuse is enabled.
		AnchorFreshness: investigationStore,
		// CHAOS-3782 Codex round-2 finding #3: resolve the reuse lookup's
		// model identity per-organization, from the SAME orgModelConfigStore
		// wrapWithOrgModelRuntimeResolver above already uses for the actual
		// model runtime, rather than binding every organization's lookups
		// to one static deployment-wide identity -- see
		// contextFabricReuseModelIdentityResolver's doc comment. orgModelConfigStore
		// may be nil (no per-organization support configured at all); the
		// resolver handles that by always returning fallback, so it is
		// still safe -- and still correct, since there is then no
		// per-organization divergence possible -- to wire unconditionally.
		ReuseModelIdentityResolver: contextFabricReuseModelIdentityResolver{
			configs:  reuseModelIdentityConfigs,
			fallback: contextFabricReuseModelIdentities(os.LookupEnv),
		},
		// CHAOS-3782 AC-3782-8: the first production EngineTelemetry
		// wiring (previously always nil -- see SlogEngineTelemetry's doc
		// comment). Also covers the pre-existing
		// RecordPriorSubjectReceiptsSkipped counter, which had a port and
		// a call site but no production implementation until now.
		//
		// CHAOS-4103: request.options.EngineTelemetry, when set, REPLACES
		// this default -- same convention graphConfig.ResolutionTracer
		// below already uses (see Options.EngineTelemetry's own doc
		// comment) -- letting a caller capture events (e.g. the synthesis-
		// status override's outcome) in-process instead of only reaching
		// them by parsing slog output.
		Telemetry: engineTelemetry,
		// CHAOS-3859 (capture-only phase): unconditional -- see
		// clarificationSink's own construction comment above for why this
		// does not depend on reuseEnabled.
		ClarificationSelectionSink: clarificationSink,
		// CHAOS-3927 P4: see structureSelectionSink's own construction
		// comment above for why this does not depend on reuseEnabled.
		StructureSelectionSink: structureSelectionSink,
		// CHAOS-3900 P1.E: see handleVerifier's own construction comment
		// above.
		HandleVerifier: handleVerifier,
		// CHAOS-3900 P1.E: see anchorVerifier's own construction comment
		// above.
		AnchorVerifier: anchorVerifier,
		// CHAOS-4042: see anchorMembershipVerifier's own construction
		// comment above.
		AnchorMembershipVerifier: anchorMembershipVerifier,
		// CHAOS-4012: see candidateVerifier's own construction comment above.
		CandidateVerifier: candidateVerifier,
		// CHAOS-3977 P5: nil unless ACR_CONTEXT_FABRIC_STRUCTURE_PRIORS_ENABLED
		// -- see priorConsultant's own construction comment above.
		PriorConsultant:           priorConsultant,
		PriorHandleGrammarChecker: priorHandleGrammarChecker,
		// CHAOS-4171 PR2: nil unless deploymentDefaultRuntime implements
		// contextfabric.OfferPhrasingModelRuntime -- see offerPhraser's
		// own construction comment above.
		OfferPhraser: offerPhraser,
		// CHAOS-13002: see readPlanner's own construction comment above.
		ReadPlanner: readPlanner,
	}, contextfabric.EngineOptions{
		ServiceVersion: request.options.ServiceVersion, Now: request.options.Now, NewResultID: newInvestigationResultID,
		// CHAOS-4636: the engine measures its own assembled answer against
		// the SAME ceilings the investigation route's 413 gate enforces, so
		// an over-budget answer is re-synthesized once with a smaller input
		// before validation and persistence -- instead of being refused
		// after the whole investigation has already been paid for. Wired
		// from request.config so the two can never be configured apart.
		MaxItems:           request.config.MaxItems,
		MaxSerializedBytes: int64(request.config.MaxSerializedBytes),
		// See Config.ContextFabricInvestmentTreemapEnabled.
		InvestmentTreemapEnabled: request.config.ContextFabricInvestmentTreemapEnabled,
		// See Config.ContextFabricInvestmentSunburstEnabled.
		InvestmentSunburstEnabled: request.config.ContextFabricInvestmentSunburstEnabled,
		// See Config.ContextFabricInvestmentSankeyEnabled (CHAOS-12582).
		InvestmentSankeyEnabled: request.config.ContextFabricInvestmentSankeyEnabled,
		// See Config.ContextFabricComparisonTableEnabled.
		ComparisonTableEnabled: request.config.ContextFabricComparisonTableEnabled,
		// See Config.ContextFabricLandscapeQuadrantEnabled.
		LandscapeQuadrantEnabled: request.config.ContextFabricLandscapeQuadrantEnabled,
		// See Config.ContextFabricReadFallbackEnabled.
		ReadFallbackEnabled: request.config.ContextFabricReadFallbackEnabled,
		// CHAOS-12608: the forecast draws the distribution the same switch serves.
		CompletionForecastEnabled: request.config.CompletionDistributionEnabled,
		FactCapabilities:          factRegistry.Capabilities(),
		// See Config.ServerCompletenessAuthorityEnabled's own doc comment.
		ServerCompletenessAuthorityEnabled: request.config.ServerCompletenessAuthorityEnabled,
		// See Config.AnchorBindingCountEnabled.
		AnchorBindingCountEnabled: request.config.AnchorBindingCountEnabled,
		// See Config.AnchorBindingCarryEnabled.
		AnchorBindingCarryEnabled: request.config.AnchorBindingCarryEnabled,
		// See Config.ServerCompletenessAuthoritySymmetricEnabled's own doc
		// comment.
		ServerCompletenessAuthoritySymmetricEnabled: request.config.ServerCompletenessAuthoritySymmetricEnabled,
		// The reserved synthesis deadline (decision D5, "non-negotiable
		// under any option"). DERIVED from the request timeout rather than
		// configured beside it: the whole request shares that one timeout,
		// so a separately-configured reserve could exceed it and would then
		// refuse every retry while looking correct. A third leaves two
		// thirds for the first pass, which on the deployment default
		// (ACR_REQUEST_TIMEOUT) is comfortably more than a real
		// investigation takes, and refuses the retry exactly when a first
		// synthesis ran long enough that a second would have 504'd.
		SynthesisDeadlineReserve: request.config.RequestTimeout / contextFabricSynthesisDeadlineReserveDivisor,
		// ReuseProjectionVersion mirrors RuntimeAnswerSynthesizerOptions
		// above verbatim (contextFabricProjectionVersion, so a fresh
		// answer's Versions.ProjectionVersion and what reuse compares
		// against can never drift apart), and ReuseModelIdentities (CHAOS-3786)
		// mirrors the FULL chain (primary, then fallback) the configured
		// provider/model(s) can produce via model_runtime.go's
		// modelIdentity helper -- see contextFabricReuseModelIdentities'
		// doc comment for why this is a chain, not a single value.
		ReuseProjectionVersion: contextFabricProjectionVersion,
		ReuseModelIdentities:   contextFabricReuseModelIdentities(os.LookupEnv),
		// CHAOS-3833: one options field carries both retrieval
		// discriminators to BOTH sides (every Save and every lookup key),
		// so the persisted columns and the compared predicates cannot
		// drift within this process.
		ReuseRetrievalIdentity: contextfabric.ReuseRetrievalIdentity{
			EmbedRetrievalIdentity: embedRetrievalIdentity,
			RetrievalPolicyVersion: falkorgraph.RetrievalPolicyVersion,
		},
		// CHAOS-3862: the deployment-current interpretation/synthesis
		// prompt versions, read from the SAME genkitruntime defaulting
		// newContextFabricModelRuntime's underlying genkitruntime.New call
		// uses whenever Config leaves either field unset (which every
		// production caller does today -- see modelprovider.runtimeConfig)
		// -- so a prompt bump can never drift from what this value reports.
		// Wired unconditionally, the same way ReuseProjectionVersion and
		// ReuseModelIdentities above are: independent of whether
		// Options.ModelRuntimeOverride is set for a diagnostic trial run,
		// mirroring how those two dimensions are already deployment-static
		// rather than override-aware.
		ReusePromptVersions: contextfabric.ReusePromptVersions{
			InterpretationPromptVersion: genkitruntime.DefaultInterpretationPromptVersion,
			SynthesisPromptVersion:      genkitruntime.DefaultSynthesisPromptVersion,
		},
		// CHAOS-3862 round 2 (sol review class-close): three MORE
		// deployment-current version authorities, read from the SAME
		// constants contextFabricSynthesizerOptions above already stamps
		// on every fresh result's Versions.QueryVersion/
		// CanonicalServiceVersion (devhealthfacts.QueryVersion,
		// contextfabric.CanonicalFactRegistryVersion), plus the same
		// genkitruntime schema-version default the prompt-version pair
		// above already reads from. Wired unconditionally for the same
		// reason as ReusePromptVersions immediately above.
		ReuseVersionAuthorities: contextfabric.ReuseVersionAuthorities{
			QueryVersion:             devhealthfacts.QueryVersionFor(request.config.ContextFabricInvestmentRepositoryFromOpsEnabled, request.config.ContextFabricInvestmentTeamFromOpsEnabled),
			CanonicalServiceVersion:  contextfabric.CanonicalFactRegistryVersion,
			ModelOutputSchemaVersion: genkitruntime.DefaultSchemaVersion,
			// CHAOS-3884: one more deployment-current version authority --
			// graphrank's own NormalizeAliasTerm definition. Wired
			// unconditionally, same reasoning as its three siblings.
			IdentityNormalizationVersion: graphrank.IdentityNormalizationVersion,
			// CHAOS-3900 W1: one more deployment-current version authority --
			// contextfabric's own window class/default-table/binder rules.
			// Wired unconditionally, same reasoning as its four siblings.
			WindowInferenceVersion: contextfabric.WindowInferenceVersion,
			// CHAOS-4085: one more deployment-current version authority --
			// contextfabric's own commit-gate rules. Wired unconditionally,
			// same reasoning as its five siblings; see
			// ReuseKey.CommitGateVersion for why this dimension's absence
			// would be a safety hole rather than a staleness one.
			CommitGateVersion: contextfabric.CommitGateVersion,
			// CHAOS-4398 PR3 (R4 ruling): one more deployment-current
			// version authority -- contextfabric's own cohort ranking
			// formula (RankCohort's weights/thresholds/signal set). Wired
			// unconditionally, same reasoning as its six siblings; see
			// ReuseKey.RankingFormulaVersion for why RankCohort running
			// after FindReusable makes fencing on it mandatory.
			RankingFormulaVersion: contextfabric.RankingFormulaVersion,
			// CHAOS-4634 (S4): one more deployment-current version
			// authority -- the family definition table
			// (chaos4632_question_family_registry.go: ApplicableAxes,
			// AskOrder, RequireDrivers, RequireRanking, RenderKinds,
			// Budget) that GateOffersByFamily now reads before Interpret's
			// own reuse lookup could otherwise serve a pre-edit
			// disclosure from cache. Wired unconditionally, same reasoning
			// as its seven siblings; see ReuseKey.QuestionFamilyVersion.
			//
			// Codex #1949 r2: the render switches that are on join it
			// (ReuseQuestionFamilyVersion), from the same config fields the
			// engine's selection reads, so an answer stored while a switch
			// was off is not reused once it is on.
			QuestionFamilyVersion: contextfabric.ReuseQuestionFamilyVersion(contextfabric.RenderShapeOptions{
				InvestmentThemeShare: request.config.ContextFabricInvestmentTreemapEnabled,
				// CHAOS-12554: the sunburst switch joins the key by its rule name.
				InvestmentSubcategoryShare: request.config.ContextFabricInvestmentSunburstEnabled,
				ComparisonSideBySide:       request.config.ContextFabricComparisonTableEnabled,
				CompletionForecast:         request.config.CompletionDistributionEnabled,
				// CHAOS-12675: the quadrant switch joins the key.
				LandscapePosition: request.config.ContextFabricLandscapeQuadrantEnabled,
				// CHAOS-12582.
				InvestmentRepositoryFlow: request.config.ContextFabricInvestmentSankeyEnabled,
			}),
			// One more deployment-current version authority -- the
			// ownership-routing gate's own arm-selection rules (falkorgraph:
			// ownership census vs. hopWalk graph-proximity for a
			// repository-anchored team count). Wired unconditionally, same
			// reasoning as its eight siblings; see
			// ReuseKey.OwnershipRoutingVersion for the full reasoning.
			OwnershipRoutingVersion: contextfabric.OwnershipRoutingVersion,
			// The graph walk's edge-budget rules; see ReuseKey.GraphWalkVersion.
			GraphWalkVersion: contextfabric.GraphWalkVersion,
		},
	})
	if err != nil {
		// clarificationSink/structureSelectionSink's workers must not
		// outlive this function on a failed composition -- NewEngine is
		// the only fallible step after both are constructed, so this is
		// the only cleanup site that needs them. A short bounded context
		// is enough: both queues are guaranteed empty (nothing has called
		// RecordSelection on an engine that was never returned), so Close
		// only needs to signal each worker to exit.
		closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = clarificationSink.Close(closeCtx)
		_ = structureSelectionSink.Close(closeCtx)
		cancel()
		return nil, nil, nil, nil, fmt.Errorf("initialize context fabric engine: %w", err)
	}
	return engine, investigationStore, clarificationSink, structureSelectionSink, nil
}

// contextFabricSynthesizerOptions is the complete static version identity
// hosted composition stamps on every InvestigationResult.
//
// It is a named function, not an inline literal, because CHAOS-3810 codex
// round-1 P1 was exactly a half-filled literal: Backend and
// ProjectionVersion were supplied while QueryVersion and
// CanonicalServiceVersion were left to the "unwired" placeholder even though
// both have real authorities in this repository. A field omitted from a
// literal is invisible; a field omitted from this function is a test failure
// (see the hosted composition test that asserts every field against its
// authority).
//
// Why this matters most on the terminal path: a synthesized result could
// still recover CanonicalServiceVersion from the fact bundle it read
// (Engine falls back to facts.Version), but Engine's terminal
// clarification_required/no_match result reads NO bundle -- it takes its
// static versions from this struct alone, through
// RuntimeAnswerSynthesizer.StaticResultVersions -- so an unset field there
// is permanently unattributable across a rebuild.
func contextFabricSynthesizerOptions(serviceVersion string, repositoryFromOps, teamFromOps bool) contextfabric.RuntimeAnswerSynthesizerOptions {
	return contextfabric.RuntimeAnswerSynthesizerOptions{
		ServiceVersion:          serviceVersion,
		Backend:                 "graph",
		ProjectionVersion:       contextFabricProjectionVersion,
		QueryVersion:            devhealthfacts.QueryVersionFor(repositoryFromOps, teamFromOps),
		CanonicalServiceVersion: contextfabric.CanonicalFactRegistryVersion,
	}
}

// contextFabricProjectionVersion is Versions.ProjectionVersion for every
// investigation this composition produces, and (CHAOS-3782 Codex round-1
// F9) EngineOptions.ReuseProjectionVersion's value too -- the same
// constant on both sides so they cannot drift.
//
// Before this fix neither call site set a real ProjectionVersion at all
// (both defaulted to the literal "unwired" via nonEmptyVersion), so this
// dimension of the reuse key never actually distinguished anything: a
// projection shape change (e.g. CHAOS-3779's edge vocabulary expansion)
// would NOT have forced already-stored results to be treated as stale,
// defeating AC-3782-7's version-mismatch guarantee for this specific
// dimension.
//
// devhealthsource.ClickHouseSourceVersion, .EpisodesSourceVersion, and
// .TeamsProjectsSourceVersion are the real, deliberately-bumped identities
// devhealthsource itself already uses to force a rebuild when its own
// projection mapping changes (see ClickHouseSourceVersion's doc comment) --
// composing them is the most direct, already-established authority
// available, short of this binary (acr-api, the READ side) somehow tracking
// every possible acr-projector (the WRITE side, a different binary) source
// version live, which nothing here has a channel for.
//
// ALL source versions compose here (CHAOS-3833, embed-text spec v2 §4
// P1-2). The previous form omitted TeamsProjectsSourceVersion -- the
// omission comment ("still a stub returning zero rows") had gone stale the
// moment CHAOS-3802 made it a real producer -- so a teams/projects-only
// producer change would not have moved the reuse key at all, and stored
// answers would have kept reusing across a semantic change to those
// subjects' projection.
const contextFabricProjectionVersion = devhealthsource.ClickHouseSourceVersion + "+" + devhealthsource.EpisodesSourceVersion + "+" + devhealthsource.TeamsProjectsSourceVersion

// contextFabricReuseModelIdentities computes the CURRENT deployment-default
// model CHAIN's identities, primary first and then the fallback (if
// modelprovider.EnvFallbackModel is configured), each in the exact
// "<provider>/<model>" shape model_runtime.go's modelIdentity helper
// produces from a receipt, for EngineOptions.ReuseProjectionVersion's
// sibling ReuseModelIdentities. It reads modelprovider.ConfigFromEnv a
// second time (newContextFabricModelRuntime already read it once, to
// build the runtime itself) rather than threading the config out through
// that function's return value, to avoid changing a signature other call
// sites and tests depend on for what is a purely additive, optional reuse
// concern.
//
// CHAOS-3786: previously returned only the primary's identity, so a
// result actually synthesized by the fallback model (§19.3.4 records this
// happening often -- 16 of 17 successful investigations needed it in the
// measured batch) computed a ReuseKey that never matched it -- reuse
// simply missed for every fallback-produced answer. Returning the whole
// chain and matching on chain MEMBERSHIP (see
// ReuseKey.ModelIdentities' doc comment) fixes that without needing to
// predict ahead of a model call which of the two will answer.
// isNilRuntime reports whether runtime is a TYPED nil -- a non-nil
// interface value wrapping a nil concrete pointer (codex review finding:
// the classic typed-nil trap this file's own doc comments warn about
// elsewhere, here on the RECEIVING side of a type assertion rather than
// before an interface assignment). deploymentDefaultRuntime may come from
// request.options.ModelRuntimeOverride, a test-only field a caller could
// set to a typed-nil *genkitruntime.Runtime; without this check, the
// subsequent contextfabric.OfferPhrasingModelRuntime type assertion would
// succeed (the method set is present even on a nil receiver), and
// genkitruntime.(*Runtime).PhraseStructureOffers would panic on its first
// field read the moment it was actually called. Only Ptr/Interface/Map/
// Slice/Chan/Func kinds support IsNil(); every other kind (a struct or
// non-pointer implementation) cannot be a typed nil, so it reports false.
func isNilRuntime(runtime any) bool {
	value := reflect.ValueOf(runtime)
	switch value.Kind() {
	case reflect.Pointer, reflect.Interface, reflect.Map, reflect.Slice, reflect.Chan, reflect.Func:
		return value.IsNil()
	default:
		return false
	}
}

func contextFabricReuseModelIdentities(lookup func(string) (string, bool)) []string {
	if !modelprovider.Configured(lookup) {
		return nil
	}
	modelConfig, err := modelprovider.ConfigFromEnv(lookup)
	if err != nil {
		return nil
	}
	provider := strings.TrimSpace(modelConfig.Provider)
	model := strings.TrimSpace(modelConfig.Model)
	if provider == "" || model == "" {
		return nil
	}
	identities := []string{provider + "/" + model}
	if fallbackModel := strings.TrimSpace(modelConfig.FallbackModel); fallbackModel != "" {
		identities = appendReuseIdentity(identities, provider+"/"+fallbackModel)
	}
	return identities
}

// newInvestigationResultID mints the identifier every stored investigation
// result is addressed by. 16 bytes of crypto/rand, hex-encoded: 128 bits.
//
// The entropy matters more than it used to. A result id is a BEARER
// REFERENCE under the chain-identity field -- a caller who names a prior
// result id inherits that result's confirmed axes -- so a predictable id
// would be an in-org privilege-escalation primitive, not merely an ugly
// identifier.
//
// crypto/rand.Read's error is deliberately NOT handled, and that is a
// statement about the toolchain rather than an oversight: since Go 1.24 it
// never returns a non-nil error. On an entropy failure it calls fatal() and
// terminates the process (go.dev/issue/66821) -- the toolchain source ends
// that path with panic("unreachable"). go.mod requires go 1.27.0.
//
// This function previously carried a `result_fallback_<UnixNano>` fallback
// on that error branch. It was removed rather than repaired: the value was
// guessable, and the branch was unreachable, so the fallback could never
// have executed but did advertise a degraded-entropy mode that does not
// exist. Crashing on an entropy failure is the correct behaviour for an
// identifier with a security property; silently minting a weaker id is not.
func newInvestigationResultID() string {
	buf := make([]byte, 16)
	//nolint:errcheck // see the doc comment: this error is unreachable by construction.
	rand.Read(buf)
	return "result_" + hex.EncodeToString(buf)
}

func validateBuildRequest(request buildRequest) error {
	if request.options.Logger == nil || request.options.ServiceVersion == "" {
		return errors.New("hosted runtime options are incomplete")
	}
	if request.factories.openPostgres == nil || request.factories.openClickHouse == nil || request.factories.newEntitlement == nil || request.factories.newEpisode == nil {
		return errors.New("hosted runtime factories are incomplete")
	}
	return nil
}

func closeAfterError(runtime *Runtime, cause error) error {
	if closeErr := runtime.Close(); closeErr != nil {
		return errors.Join(cause, fmt.Errorf("close hosted runtime: %w", closeErr))
	}
	return cause
}

// principalAccessReader is the per-call access read (CHAOS-12092) of the
// entitlement provider: the remote Dev Health client serves it; the local
// development provider does not, and the read is then off (NewApp warns).
// A signature drift must break the build, not silently turn the read off.
var _ api.PrincipalAccessReader = (*entitlements.Client)(nil)

func principalAccessReader(entitlement entitlementChecker) api.PrincipalAccessReader {
	if reader, ok := entitlement.(api.PrincipalAccessReader); ok {
		return reader
	}
	return nil
}

// oauthRuntime composes the OAuth login for hosted MCP clients, or nil when
// it is not configured. Client ID metadata documents are fetched only from
// publicly routable addresses.
func oauthRuntime(cfg config.Config, store storage.OAuthStore, browserRefresh storage.BrowserRefreshStore) *api.OAuthRuntime {
	if !cfg.OAuthConfigured() {
		return nil
	}
	runtime := &api.OAuthRuntime{
		Store: store, Issuer: cfg.OAuthIssuer, Resources: append([]string(nil), cfg.OAuthResources...), ConsentURL: cfg.OAuthConsentURL,
		BrowserClients: append([]string(nil), cfg.OAuthBrowserClients...), DevBrowserRedirectURIs: append([]string(nil), cfg.OAuthDevBrowserRedirectURIs...),
		BrowserRefresh: browserRefresh,
	}
	if cfg.OAuthClientMetadataDocuments {
		runtime.ClientMetadata = auth.NewPublicClientMetadataFetcher()
	}
	return runtime
}

// directReadSourcer is the Engine's DirectReadSources method. The assertion
// below keeps a signature drift from silently turning buildDirectReads into
// "no gate" (the handlers would fail closed, but the capability would be
// gone without a build failure).
type directReadSourcer interface {
	DirectReadSources() (contextfabric.GraphReader, contextfabric.CanonicalFactReader)
}

var _ directReadSourcer = (*contextfabric.Engine)(nil)

// buildDirectReads builds the direct-read subject gate and fact reader
// (CHAOS-7071) over the SAME graph and fact registry the engine reads. Both
// are nil when the investigator was not composed or its graph cannot
// authorize subjects; the direct data handlers then fail closed. A composed
// engine whose graph is not a gate authority is logged loudly: that is a
// wiring defect, not a configuration choice.
func buildDirectReads(investigator contextfabric.Investigator, logger *slog.Logger) (*directread.SubjectGate, *directread.FactReader) {
	engine, ok := investigator.(directReadSourcer)
	if !ok || storage.IsNil(investigator) {
		return nil, nil
	}
	graph, facts := engine.DirectReadSources()
	authority, ok := graph.(directread.GraphAuthority)
	if !ok || storage.IsNil(graph) || storage.IsNil(facts) {
		if logger != nil {
			logger.Error("context fabric direct read gate not composed", "reason", "graph_or_facts_unsupported")
		}
		return nil, nil
	}
	gate := directread.NewSubjectGate(authority, directread.NewSlogRecorder(logger))
	// The direct fact reader reads through the engine's own registry, scope
	// expander included (FactCapabilityRegistry.DirectReadFactSource).
	if sourcer, ok := facts.(contextfabric.DirectReadFactSourcer); ok {
		if direct := sourcer.DirectReadFactSource(); !storage.IsNil(direct) {
			return gate, directread.NewFactReader(direct)
		}
	}
	if logger != nil {
		logger.Error("context fabric direct read gate not composed", "reason", "fact_registry_unsupported")
	}
	return gate, nil
}

// buildDirectRelationships builds the read_relationships reader (CHAOS-7074)
// over the SAME graph the engine reads and the direct-read gate. It is nil
// when the gate is nil or the graph cannot serve bounded edge pages; a
// composed gate over a graph that cannot is a wiring defect and is logged
// loudly.
func buildDirectRelationships(investigator contextfabric.Investigator, gate *directread.SubjectGate, keyring directread.CursorKeyring, logger *slog.Logger) *directread.RelationshipsReader {
	engine, ok := investigator.(directReadSourcer)
	if !ok || storage.IsNil(investigator) || gate == nil {
		return nil
	}
	graph, _ := engine.DirectReadSources()
	edges, ok := graph.(directread.EdgeGraph)
	if !ok || storage.IsNil(graph) {
		if logger != nil {
			logger.Error("context fabric direct relationships reader not composed", "reason", "graph_edges_unsupported")
		}
		return nil
	}
	// The cursor key derives from the evidence identifier keyring
	// (directread.CursorKeyring); without a usable one there is no reader.
	reader, err := directread.NewRelationshipsReader(gate, edges, directread.NewSlogRelationshipsRecorder(logger), keyring)
	if err != nil {
		if logger != nil {
			logger.Error("context fabric direct relationships reader not composed", "reason", "cursor_keyring_unusable")
		}
		return nil
	}
	return reader
}

// offerPhrasingRuntimeFor picks the runtime offer phrasing resolves through:
// the per-organization resolver when it is wired, otherwise a resolver over
// the deployment default alone (so a withheld turn is still honored). It
// returns nil when there is no usable deployment runtime and no resolver.
// readPlanningRuntimeFor is offerPhrasingRuntimeFor for the read planner.
func readPlanningRuntimeFor(resolver *modelruntimeresolver.Resolver, deploymentDefault contextfabric.ModelRuntime) contextfabric.ReadPlanningModelRuntime {
	if resolver != nil {
		return resolver
	}
	if deploymentDefault == nil || isNilRuntime(deploymentDefault) {
		return nil
	}
	if _, ok := deploymentDefault.(contextfabric.ReadPlanningModelRuntime); !ok {
		return nil
	}
	return modelruntimeresolver.New(deploymentDefault, nil, nil)
}

func offerPhrasingRuntimeFor(resolver *modelruntimeresolver.Resolver, deploymentDefault contextfabric.ModelRuntime) contextfabric.OfferPhrasingModelRuntime {
	if resolver != nil {
		return resolver
	}
	if deploymentDefault == nil || isNilRuntime(deploymentDefault) {
		return nil
	}
	if _, ok := deploymentDefault.(contextfabric.OfferPhrasingModelRuntime); !ok {
		return nil
	}
	return modelruntimeresolver.New(deploymentDefault, nil, nil)
}
