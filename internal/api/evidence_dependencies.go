package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/full-chaos/dev-health-acr/internal/auth"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	"github.com/full-chaos/dev-health-acr/internal/contextpacket"
	"github.com/full-chaos/dev-health-acr/internal/hostedmetrics"
	"github.com/full-chaos/dev-health-acr/internal/limits"
	"github.com/full-chaos/dev-health-acr/internal/observability"
	"github.com/full-chaos/dev-health-acr/internal/storage"
)

type AppConfig struct {
	ServiceName              string
	ServiceVersion           string
	RequestTimeout           time.Duration
	MaxRequestBodyBytes      int64
	MaxEvidenceResponseBytes int64
	MaxItems                 int
	MaxOutputTokens          int
	MaxSerializedBytes       int
	RevokedClientVersions    []string
	CORSAllowedOrigins       []string // CHAOS-12086: exact browser origins for CORS on the browser routes (cors.go)
	// ServerCompletenessAuthorityEnabled mirrors
	// config.Config.ServerCompletenessAuthorityEnabled's own doc comment --
	// read live by the by-id investigation-result route, since a stored
	// row never reaches the engine's own gated flip (finalizeServed).
	ServerCompletenessAuthorityEnabled bool
	// ServerCompletenessAuthoritySymmetricEnabled (CHAOS-5743) mirrors
	// config.Config.ServerCompletenessAuthoritySymmetricEnabled's own doc
	// comment, for the same by-id route reason immediately above.
	ServerCompletenessAuthoritySymmetricEnabled bool
	// ContextFabricInvestmentTreemapEnabled mirrors
	// config.Config.ContextFabricInvestmentTreemapEnabled: both doors that
	// serve a result read it (contextfabric.WithoutDisabledRenderShapes).
	ContextFabricInvestmentTreemapEnabled bool
	// ContextFabricInvestmentSunburstEnabled mirrors
	// config.Config.ContextFabricInvestmentSunburstEnabled (CHAOS-12554), for
	// the same two doors.
	ContextFabricInvestmentSunburstEnabled bool
	// ContextFabricInvestmentSankeyEnabled mirrors
	// config.Config.ContextFabricInvestmentSankeyEnabled (CHAOS-12582), for the
	// same two doors.
	ContextFabricInvestmentSankeyEnabled bool
	// ContextFabricComparisonTableEnabled mirrors
	// config.Config.ContextFabricComparisonTableEnabled, for the same two doors.
	ContextFabricComparisonTableEnabled bool
	// ContextFabricLandscapeQuadrantEnabled mirrors
	// config.Config.ContextFabricLandscapeQuadrantEnabled, for the same two doors.
	ContextFabricLandscapeQuadrantEnabled bool
	// ContextFabricCompletionDistributionEnabled mirrors
	// config.Config.CompletionDistributionEnabled (CHAOS-12608), for the same
	// two doors: the forecast shapes and the claim's forecast summary.
	ContextFabricCompletionDistributionEnabled bool
	// ContextFabricEventStreamEnabled mirrors
	// config.Config.ContextFabricEventStreamEnabled: the create-investigation
	// route serves `Accept: text/event-stream` only when it is on.
	ContextFabricEventStreamEnabled bool
	// ContextFabricRunLeaseEnabled mirrors
	// config.Config.ContextFabricRunLeaseEnabled (CHAOS-11949): a streamed
	// run admitted under a client-named submission runs under an ACR-owned
	// lease, and the attach and cancel routes serve. It needs the stream.
	ContextFabricRunLeaseEnabled bool
	// AskDevLimits are the shared admission limits of a request that names
	// X-ACR-Submission-ID (CHAOS-11914). A zero field is the plan's default,
	// never unlimited.
	AskDevLimits contextfabric.SubmissionLimits
}

type Dependencies struct {
	Capabilities         CapabilitiesProvider
	ReadinessChecks      []ReadinessCheck
	Now                  func() time.Time
	RequestID            func() string
	Observability        *observability.Hooks
	Limits               *limits.Manager
	AuthAttempts         auth.AttemptLimiter
	EvidenceStoreFactory contextpacket.EvidenceStoreFactory
	Runtime              *RuntimeDependencies
	ClientIP             auth.ClientIPResolver
	WebAssertions        *auth.WebAssertionVerifier
	// ApprovalDecisions is the approver check of a device or consent approval
	// (CHAOS-13586); nil asks nothing.
	ApprovalDecisions *auth.ApprovalDecisions
	// MCPHop is the acr-mcp hop check (CHAOS-12094); nil requires none.
	MCPHop *auth.MCPHopPolicy
	// WebAssertionReplays is the shared used-id record the hosted runtime
	// provides; the web assertion verifier fails closed without it.
	WebAssertionReplays auth.WebAssertionReplayStore
	UsageTelemetry      *auth.UsageTelemetry
	// Metrics counts the investigation outcomes the route certifies. nil
	// records nothing.
	Metrics *hostedmetrics.Instruments
}

type App struct {
	config          AppConfig
	capabilities    CapabilitiesProvider
	readinessChecks []ReadinessCheck
	// dataStoreChecks (CHAOS-6745) are the ClickHouse-backed checks that
	// gate the ClickHouse-dependent routes ONLY -- never /readyz. See
	// RuntimeDependencies.DataStoreChecks and requireDataStoresReady.
	dataStoreChecks      []ReadinessCheck
	now                  func() time.Time
	requestID            func() string
	logger               *slog.Logger
	observability        observability.Hooks
	limits               *limits.Manager
	authAttempts         auth.AttemptLimiter
	evidenceStoreFactory contextpacket.EvidenceStoreFactory
	runtime              *RuntimeDependencies
	authenticator        *auth.Authenticator
	credentialService    *auth.Service
	// organizationRevokeBatch overrides auth.OrganizationRevokeBatch (tests); zero keeps it.
	organizationRevokeBatch int
	deviceFlow              *auth.DeviceFlowService
	oauth                   *auth.OAuthService
	oauthConsentURL         string
	clientIP                auth.ClientIPResolver
	usageTelemetry          *auth.UsageTelemetry
	mcpHop                  *auth.MCPHopPolicy
	metrics                 *hostedmetrics.Instruments
	closers                 appClosers
	// readinessTransitions (dictation 811) tracks the last OBSERVED /readyz
	// outcome -- aggregate AND per-check -- so handleReady can log a
	// transition line whenever either actually changes, instead of one
	// line per poll. See ReadinessTransitionLogger's own doc comment.
	readinessTransitions *ReadinessTransitionLogger
	// eventStream holds the investigation event stream's timing (CHAOS-11911).
	// NewApp sets the contract values; tests shorten them.
	eventStream investigationEventStreamSettings
	// runLease holds the run lease's timing and this replica's holder id
	// (CHAOS-11949). NewApp sets the contract values; tests shorten them.
	runLease runLeaseSettings
	// runs are the leased runs this replica holds, for a cancel that lands
	// on the holder's own replica.
	runs *runRegistry
	// detachedRuns counts the accept-first runs this replica still runs after
	// their 202, for DrainDetachedRuns at shutdown.
	detachedRuns sync.WaitGroup
}

func NewApp(cfg AppConfig, deps Dependencies, logger *slog.Logger) (*App, error) {
	if strings.TrimSpace(cfg.ServiceName) == "" {
		return nil, errors.New("service name is required")
	}
	if strings.TrimSpace(cfg.ServiceVersion) == "" {
		return nil, errors.New("service version is required")
	}
	if cfg.RequestTimeout <= 0 {
		return nil, errors.New("request timeout must be positive")
	}
	if cfg.MaxRequestBodyBytes == 0 {
		cfg.MaxRequestBodyBytes = 1 << 20
	}
	if cfg.MaxEvidenceResponseBytes == 0 {
		cfg.MaxEvidenceResponseBytes = 1 << 20
	}
	if cfg.MaxItems == 0 {
		cfg.MaxItems = 50
	}
	if cfg.MaxOutputTokens == 0 {
		cfg.MaxOutputTokens = 16_000
	}
	if cfg.MaxSerializedBytes == 0 {
		cfg.MaxSerializedBytes = 1 << 20
	}
	if cfg.MaxRequestBodyBytes < 1 || cfg.MaxEvidenceResponseBytes < 1 || cfg.MaxItems < 1 || cfg.MaxItems > 50 || cfg.MaxOutputTokens < 500 || cfg.MaxOutputTokens > 16_000 || cfg.MaxSerializedBytes < 8_192 || cfg.MaxSerializedBytes > 1<<20 {
		return nil, errors.New("hosted read limits are invalid")
	}
	if deps.Capabilities == nil {
		return nil, errors.New("capabilities provider is required")
	}
	if logger == nil {
		return nil, errors.New("logger is required")
	}
	if deps.Now == nil {
		deps.Now = time.Now
	}
	if deps.RequestID == nil {
		deps.RequestID = newRequestID
	}
	if deps.Observability == nil {
		hooks := observability.NewHooks(nil, nil)
		deps.Observability = &hooks
	}
	if deps.AuthAttempts == nil {
		deps.AuthAttempts = auth.NoopLimiter{}
	}
	var authenticator *auth.Authenticator
	var credentialService *auth.Service
	var deviceFlow *auth.DeviceFlowService
	var oauth *auth.OAuthService
	if deps.Runtime != nil {
		if err := deps.Runtime.validate(); err != nil {
			return nil, err
		}
		if deps.Limits == nil {
			return nil, errors.New("hosted read runtime requires request controls")
		}
		var err error
		authenticator, err = auth.NewAuthenticator(deps.Runtime.Credentials, deps.Runtime.Audit, auth.AuthenticatorOptions{Now: deps.Now, Limiter: deps.AuthAttempts, Logger: logger, ClientIP: deps.ClientIP, WebAssertions: deps.WebAssertions, UsageTelemetry: deps.UsageTelemetry, MCPHop: deps.MCPHop, OrgPresence: organizationPresence(deps.Runtime.Entitlements)})
		if err != nil {
			return nil, err
		}
		if deps.UsageTelemetry == nil {
			deps.UsageTelemetry = authenticator.UsageTelemetry()
		}
		credentialService, err = auth.NewService(deps.Runtime.Credentials, auth.ServiceOptions{Now: deps.Now})
		if err != nil {
			return nil, err
		}
		// Wired here, before newOAuthService below constructs anything from it,
		// so Poll can refuse an RFC 8628 device code the moment OAuth login is
		// configured (deps.Runtime.OAuth is config data present on deps
		// already, not something derived from deviceFlow or oauth).
		// NewDeviceFlowService below REFUSES a nil OAuthDeviceGrants -- so a
		// future edit here that fails to wire the real store when OAuth IS
		// configured fails App construction loudly, never silently, in
		// contrast to a nil that Poll used to treat as "OAuth is off".
		oauthDeviceGrants := auth.OAuthDeviceGrantLookup(auth.NoOAuthDeviceGrants{})
		if deps.Runtime.OAuth != nil {
			oauthDeviceGrants = deps.Runtime.OAuth.Store
		}
		deps.ApprovalDecisions.UseRequestID(func(ctx context.Context) string {
			id, _ := observability.RequestIDFromContext(ctx)
			return string(id)
		})
		deviceFlow, err = auth.NewDeviceFlowService(deps.Runtime.DeviceAuthorizations, credentialService, auth.DeviceFlowOptions{Now: deps.Now, OAuthDeviceGrants: oauthDeviceGrants, Organizations: organizationPresence(deps.Runtime.Entitlements), ApprovalDecisions: deps.ApprovalDecisions})
		if err != nil {
			return nil, err
		}
		deps.ReadinessChecks = append(deps.ReadinessChecks, deps.Runtime.ReadinessChecks...)
		oauth, err = newOAuthService(deps, deviceFlow)
		if err != nil {
			return nil, err
		}
	}
	for _, check := range deps.ReadinessChecks {
		if check == nil || strings.TrimSpace(check.Name()) == "" {
			return nil, errors.New("readiness checks require a name")
		}
	}
	// CHAOS-6745: dataStoreChecks travels separately from ReadinessChecks --
	// see RuntimeDependencies.DataStoreChecks's doc comment for why it must
	// never reach /readyz.
	var dataStoreChecks []ReadinessCheck
	if deps.Runtime != nil {
		for _, check := range deps.Runtime.DataStoreChecks {
			if check == nil || strings.TrimSpace(check.Name()) == "" {
				return nil, errors.New("data store readiness checks require a name")
			}
		}
		dataStoreChecks = append([]ReadinessCheck(nil), deps.Runtime.DataStoreChecks...)
	}
	app := &App{
		config:               cfg,
		capabilities:         deps.Capabilities,
		readinessChecks:      append([]ReadinessCheck(nil), deps.ReadinessChecks...),
		dataStoreChecks:      dataStoreChecks,
		now:                  deps.Now,
		requestID:            deps.RequestID,
		logger:               logger,
		observability:        *deps.Observability,
		limits:               deps.Limits,
		authAttempts:         deps.AuthAttempts,
		evidenceStoreFactory: deps.EvidenceStoreFactory,
		runtime:              deps.Runtime,
		authenticator:        authenticator,
		clientIP:             deps.ClientIP,
		usageTelemetry:       deps.UsageTelemetry,
		mcpHop:               deps.MCPHop,
		metrics:              deps.Metrics,
		credentialService:    credentialService,
		deviceFlow:           deviceFlow,
		oauth:                oauth,
		oauthConsentURL:      oauthConsentURL(deps),
		readinessTransitions: NewReadinessTransitionLogger(),
		eventStream:          defaultInvestigationEventStreamSettings(cfg.MaxSerializedBytes),
		runLease:             defaultRunLeaseSettings(deps.Runtime),
		runs:                 newRunRegistry(),
	}
	if cfg.ContextFabricRunLeaseEnabled && !cfg.ContextFabricEventStreamEnabled {
		return nil, errors.New("the context fabric run lease needs the investigation event stream")
	}
	if app.clientIP == nil {
		app.clientIP = auth.RemoteAddressClientIP
	}
	app.trackAuthenticator(authenticator)
	if app.runtime != nil && app.principalAccess() == nil {
		// CHAOS-12092: without a reader a user-class call is not re-checked
		// live. Only local entitlement mode (development and test) composes
		// a runtime this way; the hosted remote composition always sets it.
		logger.Warn("per-call principal access read is off: user-class calls are not re-checked live")
	}
	return app, nil
}

func (a *App) ProtectedHandler(class limits.RequestClass, next http.Handler) http.Handler {
	return LimitMiddleware(a.limits, class, next)
}

func (a *App) AuthenticatedHandler(credentials storage.CredentialStore, audit storage.AuditStore, class limits.RequestClass, next http.Handler) (http.Handler, error) {
	var orgPresence auth.OrganizationPresence
	if a.runtime != nil {
		orgPresence = organizationPresence(a.runtime.Entitlements)
	}
	authenticator, err := auth.NewAuthenticator(credentials, audit, auth.AuthenticatorOptions{Now: a.now, Limiter: a.authAttempts, Logger: a.logger, ClientIP: a.clientIP, UsageTelemetry: a.usageTelemetry, MCPHop: a.mcpHop, OrgPresence: orgPresence})
	if err != nil {
		return nil, err
	}
	a.trackAuthenticator(authenticator)
	return authenticator.Middleware(a.ProtectedHandler(class, next)), nil
}

func (a *App) NewEvidenceStore(rows contextpacket.ClickHouseRows) (*contextpacket.ClickHouseEvidenceStore, error) {
	if a.evidenceStoreFactory == nil {
		return nil, errors.New("evidence store factory is not configured")
	}
	return a.evidenceStoreFactory(rows)
}

func oauthConsentURL(deps Dependencies) string {
	if deps.Runtime == nil || deps.Runtime.OAuth == nil {
		return ""
	}
	return deps.Runtime.OAuth.ConsentURL
}
