package api

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/full-chaos/dev-health-acr/internal/auth"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/directread"
	contractsv1 "github.com/full-chaos/dev-health-acr/internal/contracts/v1"
	"github.com/full-chaos/dev-health-acr/internal/limits"
	"github.com/full-chaos/dev-health-acr/internal/storage"
	"github.com/full-chaos/dev-health-acr/internal/version"
)

const agentContextRuntimeEntitlement = "agent_context_runtime"

type EntitlementProvider interface {
	HasEntitlement(context.Context, string, string) (bool, error)
}

type EntitlementFunc func(context.Context, string, string) (bool, error)

func (f EntitlementFunc) HasEntitlement(ctx context.Context, orgID, entitlement string) (bool, error) {
	return f(ctx, orgID, entitlement)
}

type ContextPacketAssembler interface {
	Assemble(context.Context, storage.Principal, contractsv1.ContextPacketRequest) (contractsv1.ContextPacket, error)
}

type EpisodeCreator interface {
	Create(context.Context, storage.Principal, contractsv1.AgentEpisodeCreate) (contractsv1.AgentEpisode, bool, error)
}

// StoredResultAuthorizer is the stored-result authorization decision the
// retrieval route consults (contextfabric.StoredResultGate).
type StoredResultAuthorizer interface {
	Authorize(context.Context, storage.Principal, contextfabric.StoredInvestigationResult, contextfabric.StoredResultSurface) contextfabric.StoredResultAuthorization
}

type RuntimeDependencies struct {
	Credentials *storage.CredentialLifecycle
	// CredentialLifecycle is the read-only credential listing for
	// reconciliation (CHAOS-11200). Optional: without it the route answers 503.
	CredentialLifecycle        storage.CredentialLifecycleLister
	DeviceAuthorizations       storage.DeviceAuthorizationStore
	DeviceVerificationURL      string
	DeviceAuthorizationLimiter DeviceAuthorizationLimiter
	Audit                      storage.AuditStore
	Entitlements               EntitlementProvider
	// PrincipalAccess is the per-call access read (CHAOS-12092): every
	// protected call by a user-class credential reads it, uncached. Hosted
	// remote entitlement mode always sets it and refuses to start without
	// it; nil (local development and test mode) skips the read, and NewApp
	// logs a Warn.
	PrincipalAccess PrincipalAccessReader
	Assembler       ContextPacketAssembler
	Evidence        storage.EvidenceStore
	Episodes        EpisodeCreator
	// Investigator is optional -- context-fabric composition never fails
	// closed over an unconfigured optional dependency (same convention as
	// falkorgraph.Configured for the graph backend). When nil, the
	// investigations route is not registered at all (see Handler()),
	// mirroring how Episodes being nil leaves the episode route
	// unregistered.
	Investigator contextfabric.Investigator
	// InvestigationResults is optional (CHAOS-3746) and exposes the SAME
	// immutable result store the engine already writes through, so a
	// consumer can re-read a result by ID for replay, diagnostics, or
	// deeper inspection after receiving a bounded projection. It is
	// read-only at this boundary: the retrieval route never writes, and
	// composition keeps ownership of the Save path.
	//
	// It is wired independently of Investigator rather than reached
	// through it. Retrieval is a genuinely different capability from
	// investigation -- reading a stored answer costs no graph, fact, or
	// model work -- and folding it into the Investigator port would widen
	// a domain interface for one consumer's convenience.
	InvestigationResults contextfabric.InvestigationResultStore
	// StoredResultGate decides, live on every read, whether a stored result
	// may be served to the calling principal. It is the SAME gate the engine
	// decides its own prior-result reads with. When InvestigationResults is
	// configured and this is nil, the retrieval route fails closed as
	// unavailable rather than serve an undecided result.
	StoredResultGate StoredResultAuthorizer
	// InvestigationSubmissions is the submission store (CHAOS-11912) the
	// investigation route admits X-ACR-Submission-ID requests through. It
	// must be the store InvestigationResults reads and the engine saves
	// through: a Save completes the submission whose reserved id it saves,
	// in the same statement. Optional: without it a request that names a
	// submission is refused 503 store_unavailable (never run unbound), and a
	// request that names none is unchanged.
	InvestigationSubmissions contextfabric.SubmissionStore
	// InvestigationThreads is the Ask Dev conversation store (CHAOS-11948)
	// the thread routes read and delete through. It must be the store
	// InvestigationSubmissions admits through: a thread turn is written in
	// the submission's own transaction. Optional: without it the thread
	// routes answer 503 store_unavailable.
	InvestigationThreads contextfabric.ThreadStore
	// InvestigationRuns is the run lease and event log store (CHAOS-11949).
	// It must be the store InvestigationSubmissions admits through: the lease
	// is a column of the submission record and the log references it.
	// Optional: without it a streamed submission is connection-owned (as with
	// the run lease off) and the attach and cancel routes answer 503
	// store_unavailable.
	InvestigationRuns contextfabric.RunStore
	// RunHolderID names this replica as a run lease holder and taker
	// (CHAOS-11949). Empty: the App mints one at start.
	RunHolderID string
	// ResultFeedback is the Ask Dev answer feedback store (CHAOS-11950) the
	// feedback route reads and sets through. It must be the store
	// InvestigationResults reads from: its statement holds the result
	// row's owner and closed-thread rules. Optional: without it the
	// feedback route answers 503.
	ResultFeedback contextfabric.ResultFeedbackStore
	// NewResultID mints the result id admission reserves for a submission.
	// Nil uses contextfabric.NewInvestigationResultID.
	NewResultID func() string
	// SourceRows expands a Context Fabric evidence ref to the Dev Health row
	// its id names (CHAOS-6180), before the persisted-record path. Optional:
	// nil (no ClickHouse composed) leaves every ref on the persisted record.
	SourceRows contextfabric.SourceRowResolver
	// DirectReadGate and DirectFactReader are the shared base of the direct
	// data tools (CHAOS-7071): the mandatory subject gate every direct read
	// passes, and the only path from a direct tool to the fact registry.
	// Both are nil when Context Fabric is not composed; a direct data
	// handler then fails closed as unavailable, never reads ungated.
	DirectReadGate   *directread.SubjectGate
	DirectFactReader *directread.FactReader
	// DirectCursorKeyring seals the cursors read_facts issues for the units
	// listing (the hosted evidence identifier keyring). Without a usable one
	// a units request answers unavailable.
	DirectCursorKeyring directread.CursorKeyring
	// DataCatalogue, DataOperations and DataSubjects are the S1a direct
	// data tools (CHAOS-7072), each optional and independent -- same
	// convention as Investigator: an absent one never fails composition.
	//
	// DataCatalogue is the loaded operation policy artifact; nil when it
	// was not loaded (data_catalog then lists no operation and says
	// data_query_not_configured). DataOperations is the run_operation
	// runner; nil unless the internal query service URL is configured AND
	// the catalogue loaded (design E.5): the operations route then answers
	// feature_not_enabled with reason data_query_not_configured.
	// DataSubjects is the find_subjects lookup; nil when no graph is
	// composed: the subjects route then answers 503.
	DataCatalogue  *directread.Catalogue
	DataOperations DataOperationRunner
	DataSubjects   DataSubjectFinder
	// DataGraphQL is the graphql_query runner (CHAOS-7075); nil unless
	// ACR_DATA_GRAPHQL_URL is configured and the root policy derived: the
	// graphql route then answers feature_not_enabled with reason
	// data_graphql_not_configured.
	DataGraphQL DataGraphQLRunner
	// DirectRelationships serves read_relationships (CHAOS-7074) over the
	// same gate. Nil when the graph cannot serve bounded edge pages; the
	// route then fails closed as unavailable.
	DirectRelationships *directread.RelationshipsReader
	// OrgModelConfigs resolves an organization's BYO LLM configuration from
	// the ops settings store. Nil when no per-organization source is wired.
	OrgModelConfigs contextfabric.OrgModelConfigResolver
	// ReadinessChecks gates /readyz -- the k8s readinessProbe target, which
	// pulls the WHOLE pod from every Service's endpoints (including the
	// OAuth/authorization-server routes) the moment any one check fails. It
	// therefore carries only the dependencies EVERY surface on this pod
	// needs: postgres. ClickHouse does not belong here (see DataStoreChecks)
	// -- CHAOS-6745: an OAuth login has no ClickHouse dependency -- and nor
	// does the entitlement provider (CHAOS-12730): the entitlement-gated
	// handlers decide it live per request and refuse fail-closed, so a
	// provider outage must never make the pod unroutable for the OAuth
	// surface.
	ReadinessChecks []ReadinessCheck
	// DataStoreChecks (CHAOS-6745) are checked live, per request, only by
	// the handlers that actually read ClickHouse (agent-context
	// context-packets/evidence, context-fabric investigations) -- never by
	// /readyz. A failing check here degrades those specific calls to a
	// typed, retryable "store unavailable" error; every other route on the
	// pod is unaffected.
	DataStoreChecks []ReadinessCheck
	// WorkloadTokenExchange is optional (CHAOS-4013): nil means no
	// Kubernetes TokenReview integration is configured for this
	// deployment, and the RFC 8693 grant on POST /api/v1/oauth/token
	// degrades to a clean 503 (see handleTokenExchange) -- the same
	// "unconfigured optional dependency never fails closed" convention as
	// Investigator/OrgModelConfigs above. The pre-existing device-code
	// grant on that same endpoint is entirely unaffected either way.
	WorkloadTokenExchange WorkloadTokenExchanger
	// OAuth is optional (nil: no OAuth routes); see OAuthRuntime.
	OAuth *OAuthRuntime
}

func (r *RuntimeDependencies) validate() error {
	if r == nil || r.Credentials == nil || storage.IsNil(r.DeviceAuthorizations) || storage.IsNil(r.Audit) || storage.IsNil(r.Entitlements) || storage.IsNil(r.Assembler) || storage.IsNil(r.Evidence) || storage.IsNil(r.DeviceAuthorizationLimiter) {
		return errors.New("hosted read runtime dependencies must be configured together")
	}
	verificationURL, err := url.ParseRequestURI(r.DeviceVerificationURL)
	if err != nil || !verificationURL.IsAbs() || verificationURL.Host == "" {
		return errors.New("hosted device authorization runtime requires an absolute verification URL")
	}
	if r.Episodes != nil && storage.IsNil(r.Episodes) {
		return errors.New("hosted episode runtime must not be typed nil")
	}
	if r.Investigator != nil && storage.IsNil(r.Investigator) {
		return errors.New("hosted context fabric investigator must not be typed nil")
	}
	if r.InvestigationResults != nil && storage.IsNil(r.InvestigationResults) {
		return errors.New("hosted context fabric investigation result store must not be typed nil")
	}
	if r.InvestigationSubmissions != nil && storage.IsNil(r.InvestigationSubmissions) {
		return errors.New("hosted context fabric investigation submission store must not be typed nil")
	}
	if r.InvestigationThreads != nil && storage.IsNil(r.InvestigationThreads) {
		return errors.New("hosted context fabric investigation thread store must not be typed nil")
	}
	if r.InvestigationRuns != nil && storage.IsNil(r.InvestigationRuns) {
		return errors.New("hosted context fabric investigation run store must not be typed nil")
	}
	if r.ResultFeedback != nil && storage.IsNil(r.ResultFeedback) {
		return errors.New("hosted context fabric result feedback store must not be typed nil")
	}
	if r.DataOperations != nil && storage.IsNil(r.DataOperations) {
		return errors.New("hosted data operation runner must not be typed nil")
	}
	if r.DataSubjects != nil && storage.IsNil(r.DataSubjects) {
		return errors.New("hosted data subject lookup must not be typed nil")
	}
	if r.DataOperations != nil && r.DataCatalogue == nil {
		return errors.New("hosted data operation runner requires its loaded catalogue")
	}
	if r.WorkloadTokenExchange != nil && storage.IsNil(r.WorkloadTokenExchange) {
		return errors.New("hosted workload token exchange must not be typed nil")
	}
	// CHAOS-6745/12730: /readyz (r.ReadinessChecks) gates pod-level routing
	// for EVERY surface on this pod, so it carries only what every surface
	// needs -- postgres. Neither clickhouse (r.DataStoreChecks) nor the
	// entitlement provider (decided live per request by the entitlement
	// gates) may sit here.
	required := map[string]bool{"postgres": false}
	for _, check := range r.ReadinessChecks {
		if storage.IsNil(check) {
			return errors.New("hosted read runtime readiness checks must not be nil")
		}
		name := strings.TrimSpace(check.Name())
		if name == "" {
			return errors.New("hosted read runtime readiness checks require a name")
		}
		if name == "clickhouse" {
			return errors.New("hosted read runtime must not gate /readyz on clickhouse -- see DataStoreChecks")
		}
		if name == "entitlement" {
			return errors.New("hosted read runtime must not gate /readyz on the entitlement provider -- entitlement is checked live per request")
		}
		if seen, ok := required[name]; ok {
			if seen {
				return errors.New("hosted read runtime readiness checks must not repeat postgres")
			}
			required[name] = true
		}
	}
	if !required["postgres"] {
		return errors.New("hosted read runtime requires a postgres readiness check")
	}
	if len(r.DataStoreChecks) != 1 || storage.IsNil(r.DataStoreChecks[0]) || strings.TrimSpace(r.DataStoreChecks[0].Name()) != "clickhouse" {
		return errors.New("hosted read runtime requires exactly one clickhouse data-store check")
	}
	return nil
}

func (a *App) protectedRuntimeHandler(class limits.RequestClass, scope string, entitlement, allowWebAssertions bool, next http.Handler) http.Handler {
	return a.protectedRuntimeChain(class, scope, entitlement, allowWebAssertions, true, false, next)
}

// protectedAskDevChatHandler is the chain of an Ask Dev chat route
// (CHAOS-14924): a browser-class credential needs ask_dev there, not
// agent_context_runtime; every other class needs agent_context_runtime, as on
// every protected route.
func (a *App) protectedAskDevChatHandler(class limits.RequestClass, scope string, allowWebAssertions bool, next http.Handler) http.Handler {
	return a.protectedRuntimeChain(class, scope, true, allowWebAssertions, true, true, next)
}

// protectedCapabilitiesHandler is the capabilities route's chain: the live
// access read refuses a lost member, an impersonating user or a dead browser
// session, but reports a flag that is off (200, the entitlement false) rather
// than refusing it, because capabilities is how a client learns what is
// enabled (CHAOS-12092, lead ruling).
func (a *App) protectedCapabilitiesHandler(next http.Handler) http.Handler {
	return a.protectedRuntimeChain(limits.RequestClassCapabilities, auth.ScopeContextRead, false, true, false, false, next)
}

func (a *App) protectedRuntimeChain(class limits.RequestClass, scope string, entitlement, allowWebAssertions, enforceLiveFlags, askDevChat bool, next http.Handler) http.Handler {
	if a.runtime == nil || a.authenticator == nil {
		return http.HandlerFunc(a.handleRuntimeUnavailable)
	}
	handler := next
	if entitlement {
		handler = a.requireEntitlement(askDevChat, handler)
	}
	// CHAOS-12092: a user-class call is re-checked live, after the client
	// version and the rate limit (a refused or throttled call costs Dev
	// Health nothing) and before every handler and entitlement decision.
	handler = a.requireLiveAccess(enforceLiveFlags, askDevChat, handler)
	handler = a.requireClientVersion(handler)
	handler = LimitMiddleware(a.limits, class, handler)
	handler = a.authenticator.RequireScope(scope, handler)
	return a.authenticator.MiddlewareFor(allowWebAssertions, handler)
}

func (a *App) unauthenticatedRuntimeHandler(next http.Handler) http.Handler {
	if a.runtime == nil {
		return http.HandlerFunc(a.handleRuntimeUnavailable)
	}
	return next
}

func (a *App) requireClientVersion(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		providerRequest := r.Clone(r.Context())
		providerRequest.Header = r.Header.Clone()
		providerRequest.Header.Del("Authorization")
		providerRequest.Body = nil
		capabilities, err := a.capabilities.Capabilities(r.Context(), providerRequest)
		if err != nil {
			attrs := append([]any{"request_id", contextfabric.SanitizeLogAttr(RequestID(r.Context())), "failure_class", "capabilities_provider"}, dependencyErrorClassAttrs(err)...)
			a.logger.ErrorContext(r.Context(), "capabilities resolution failed", attrs...)
			writeError(w, r, http.StatusServiceUnavailable, "upstream_unavailable", "Capabilities are temporarily unavailable", true, nil)
			return
		}
		clientVersion := strings.TrimSpace(r.Header.Get("X-ACR-Client-Version"))
		if clientVersion == "" || !clientVersionCompatible(clientVersion, capabilities.MinimumSidecarVersion) || revokedClientVersion(clientVersion, a.config.RevokedClientVersions) {
			writeError(w, r, http.StatusUpgradeRequired, "version_mismatch", "ACR client version is not supported", false, map[string]any{"minimum_client_version": capabilities.MinimumSidecarVersion})
			return
		}
		next.ServeHTTP(w, r)
	})
}

func revokedClientVersion(clientVersion string, revokedVersions []string) bool {
	return slices.ContainsFunc(revokedVersions, func(revoked string) bool {
		return version.Exact(clientVersion, revoked)
	})
}

func (a *App) requireEntitlement(askDevChat bool, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		principal, ok := auth.PrincipalFromContext(r.Context())
		if !ok {
			writeError(w, r, http.StatusUnauthorized, "invalid_token", "Missing or invalid ACR credential", false, nil)
			return
		}
		entitlement := routeEntitlement(principal, askDevChat)
		enabled, err := a.entitlementEnabled(r.Context(), principal, entitlement)
		if err != nil {
			a.writeEntitlementLookupError(w, r, err)
			return
		}
		if !enabled {
			a.recordReadAudit(r.Context(), principal, "entitlement_denied", "acr_entitlement", entitlement, "denied", nil)
			writeError(w, r, http.StatusForbidden, "feature_not_enabled", entitlementOffMessage(entitlement), false, nil)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// entitlementEnabled answers entitlement for principal; agent_context_runtime
// and ask_dev come from the request's live access read when one ran
// (CHAOS-12092): the entitlement provider does not serve ask_dev.
func (a *App) entitlementEnabled(ctx context.Context, principal storage.Principal, entitlement string) (bool, error) {
	switch entitlement {
	case agentContextRuntimeEntitlement:
		return a.agentContextRuntimeEntitled(ctx, principal)
	case askDevEntitlement:
		if live, ok := liveAccessFromContext(ctx); ok {
			return live.access.AskDev, nil
		}
	}
	return a.runtime.Entitlements.HasEntitlement(ctx, principal.OrgID, entitlement)
}

func (a *App) handleRuntimeUnavailable(w http.ResponseWriter, r *http.Request) {
	writeError(w, r, http.StatusServiceUnavailable, "upstream_unavailable", "Hosted read runtime is temporarily unavailable", true, nil)
}

func (a *App) recordReadAudit(ctx context.Context, principal storage.Principal, action, resourceType, resourceID, status string, metadata map[string]any) {
	if a.runtime == nil || a.runtime.Audit == nil || strings.TrimSpace(principal.OrgID) == "" {
		return
	}
	actorType, actorID := principal.AuditActor()
	if status == "success" && a.usageTelemetry != nil {
		a.usageTelemetry.Enqueue(auth.UsageRecord{
			OrgID: principal.OrgID, ActorType: actorType, ActorID: actorID, Action: action,
			ResourceType: resourceType, ResourceID: resourceID, RequestID: RequestID(ctx), Metadata: cloneAuditMetadata(metadata), UsedAt: a.now().UTC(),
		})
		return
	}
	if status != "denied" {
		return
	}
	auditCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	if err := a.runtime.Audit.Record(auditCtx, storage.AuditEvent{
		OrgID: principal.OrgID, ActorType: actorType, ActorID: actorID,
		Action: action, ResourceType: resourceType, ResourceID: resourceID, Status: "denied",
		RequestID: RequestID(ctx), Metadata: metadata, CreatedAt: a.now().UTC(),
	}); err != nil {
		a.logger.WarnContext(ctx, "credential denial audit delivery failed", "failure_class", "denial_audit_delivery")
	}
}

func cloneAuditMetadata(metadata map[string]any) map[string]any {
	if metadata == nil {
		return nil
	}
	copy := make(map[string]any, len(metadata))
	maps.Copy(copy, metadata)
	return copy
}
