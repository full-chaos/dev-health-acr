package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	contractsv1 "github.com/full-chaos/dev-health-acr/internal/contracts/v1"
	"github.com/full-chaos/dev-health-acr/internal/entitlements"
	"github.com/full-chaos/dev-health-acr/internal/storage"
)

// CHAOS-14924: agent_context_runtime is hosted MCP / ACR and ask_dev is the
// in-app Ask Dev chat; neither grants the other. A browser-class credential
// (the Ask Dev web chat) needs ask_dev only on the chat routes and both keys on
// every other route; every other user class needs agent_context_runtime.
// Platform-model spend stays on the service-model gate whatever the key.

func flaggedAccess(askDev, runtime bool) entitlements.PrincipalAccess {
	access := grantedAccess()
	access.AskDev, access.AgentContextRuntime = askDev, runtime
	return access
}

// askDevChatRoute reports whether route is an Ask Dev chat route: evidence,
// the investigation routes and the thread routes.
func askDevChatRoute(route protectedRoute) bool {
	return strings.HasPrefix(route.path, "/api/v1/agent-context/evidence/") ||
		strings.HasPrefix(route.path, ContextFabricInvestigationsPath) ||
		strings.HasPrefix(route.path, ContextFabricThreadsPath)
}

const askDevChatRouteCount = 11

func isCapabilitiesRoute(route protectedRoute) bool {
	return route.path == "/api/v1/agent-context/capabilities"
}

func entitlementOff(recorder *httptest.ResponseRecorder, code string) bool {
	return recorder.Code == http.StatusForbidden && code == "feature_not_enabled"
}

// entitlementRig is the submission harness with the live access read answering
// access for a credential of class. Its provider answers ask_dev as the hosted
// entitlement client does: not at all.
func entitlementRig(t *testing.T, class storage.CredentialClientClass, access entitlements.PrincipalAccess) (*submissionHarness, *fakePrincipalAccess) {
	t.Helper()
	harness, _ := newMemorySubmissionHarness(t, 1)
	app := harness.apps[0]
	reader := &fakePrincipalAccess{}
	reader.set(access, nil)
	app.runtime.PrincipalAccess = reader
	app.runtime.Entitlements = providerWithoutAskDev(app.runtime.Entitlements)
	authenticateAsCredential(t, app, class, []string{"*"})
	return harness, reader
}

func providerWithoutAskDev(provider EntitlementProvider) EntitlementProvider {
	return EntitlementFunc(func(ctx context.Context, orgID, entitlement string) (bool, error) {
		if entitlement == askDevEntitlement {
			return false, errors.New("the entitlement provider does not serve ask_dev")
		}
		return provider.HasEntitlement(ctx, orgID, entitlement)
	})
}

func TestBrowserAskDevOnlyServesChatRoutes(t *testing.T) {
	harness, reader := entitlementRig(t, storage.CredentialClientClassBrowser, flaggedAccess(true, false))
	served := 0
	for _, route := range protectedRoutes() {
		if !askDevChatRoute(route) {
			continue
		}
		served++
		recorder, code := serveProtected(harness.apps[0], harness.tokenA, route, nil)
		calls := reader.reset()
		if entitlementOff(recorder, code) || slices.Contains(accessCodes, code) || recorder.Code == http.StatusServiceUnavailable || len(calls) != 1 {
			t.Errorf("browser, ask_dev only, %s %s: %d %s after %d reads, want served after one read", route.method, route.path, recorder.Code, code, len(calls))
		}
	}
	if served != askDevChatRouteCount {
		t.Fatalf("chat routes = %d, want %d", served, askDevChatRouteCount)
	}
}

func TestBrowserAskDevOnlyRefusesDataRoutes(t *testing.T) {
	harness, reader := entitlementRig(t, storage.CredentialClientClassBrowser, flaggedAccess(true, false))
	for _, route := range protectedRoutes() {
		if askDevChatRoute(route) || isCapabilitiesRoute(route) {
			continue
		}
		recorder, code := serveProtected(harness.apps[0], harness.tokenA, route, nil)
		if calls := reader.reset(); !entitlementOff(recorder, code) || len(calls) != 1 {
			t.Errorf("browser, ask_dev only, %s %s: %d %s after %d reads, want 403 feature_not_enabled", route.method, route.path, recorder.Code, code, len(calls))
		}
	}
}

func TestBrowserAgentContextRuntimeOnlyRefusesChat(t *testing.T) {
	harness, reader := entitlementRig(t, storage.CredentialClientClassBrowser, flaggedAccess(false, true))
	for _, route := range protectedRoutes() {
		if isCapabilitiesRoute(route) {
			continue
		}
		recorder, code := serveProtected(harness.apps[0], harness.tokenA, route, nil)
		if calls := reader.reset(); !entitlementOff(recorder, code) || len(calls) != 1 {
			t.Errorf("browser, agent_context_runtime only, %s %s: %d %s after %d reads, want 403 feature_not_enabled", route.method, route.path, recorder.Code, code, len(calls))
		}
	}
}

func TestUserClassAgentContextRuntimeOnlyServesDataTools(t *testing.T) {
	for _, class := range []storage.CredentialClientClass{storage.CredentialClientClassOAuthUser, storage.CredentialClientClassNativeDevice} {
		harness, reader := entitlementRig(t, class, flaggedAccess(false, true))
		for _, route := range protectedRoutes() {
			recorder, code := serveProtected(harness.apps[0], harness.tokenA, route, nil)
			if calls := reader.reset(); entitlementOff(recorder, code) || slices.Contains(accessCodes, code) || len(calls) != 1 {
				t.Errorf("%s, agent_context_runtime only, %s %s: %d %s after %d reads, want served", class, route.method, route.path, recorder.Code, code, len(calls))
			}
		}
	}
}

func TestUserClassAskDevOnlyRefusesDataTools(t *testing.T) {
	for _, class := range []storage.CredentialClientClass{storage.CredentialClientClassOAuthUser, storage.CredentialClientClassNativeDevice} {
		harness, reader := entitlementRig(t, class, flaggedAccess(true, false))
		for _, route := range protectedRoutes() {
			if isCapabilitiesRoute(route) {
				continue
			}
			recorder, code := serveProtected(harness.apps[0], harness.tokenA, route, nil)
			if calls := reader.reset(); !entitlementOff(recorder, code) || len(calls) != 1 {
				t.Errorf("%s, ask_dev only, %s %s: %d %s after %d reads, want 403 feature_not_enabled", class, route.method, route.path, recorder.Code, code, len(calls))
			}
		}
	}
}

func TestNeitherKeyRefusesEveryRoute(t *testing.T) {
	for _, class := range userClasses() {
		harness, reader := entitlementRig(t, class, flaggedAccess(false, false))
		for _, route := range protectedRoutes() {
			if isCapabilitiesRoute(route) {
				continue
			}
			attempts := harness.investigator.executions.Load()
			recorder, code := serveProtected(harness.apps[0], harness.tokenA, route, nil)
			if calls := reader.reset(); !entitlementOff(recorder, code) || len(calls) != 1 {
				t.Errorf("%s, neither key, %s %s: %d %s after %d reads, want 403 feature_not_enabled", class, route.method, route.path, recorder.Code, code, len(calls))
			}
			if got := harness.investigator.executions.Load(); got != attempts {
				t.Errorf("%s, neither key, %s %s: %d model attempts, want 0", class, route.method, route.path, got-attempts)
			}
		}
	}
}

// spendCaller is one caller class of the investigation route, with the live
// access a user class reads.
type spendCaller struct {
	name   string
	class  storage.CredentialClientClass
	access *entitlements.PrincipalAccess
}

func spendCallers() []spendCaller {
	askDevOnly, both, runtimeOnly := flaggedAccess(true, false), flaggedAccess(true, true), flaggedAccess(false, true)
	return []spendCaller{
		{name: "browser ask_dev only", class: storage.CredentialClientClassBrowser, access: &askDevOnly},
		{name: "browser both keys", class: storage.CredentialClientClassBrowser, access: &both},
		{name: "oauth_user agent_context_runtime only", class: storage.CredentialClientClassOAuthUser, access: &runtimeOnly},
		{name: "native_device agent_context_runtime only", class: storage.CredentialClientClassNativeDevice, access: &runtimeOnly},
		{name: "org_bearer", class: storage.CredentialClientClassOrgBearer},
	}
}

func postSpendInvestigation(t *testing.T, rig *clientRouteRig, submissionID string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	body := investigationRequestBody()
	body.SynthesisMode = contractsv1.ContextFabricSynthesisModeServer
	body.TimeContext.EvidenceWindow = &contractsv1.ContextFabricRequestedEvidenceWindow{RelativeID: contextfabric.RelativeWindowTrailing90D}
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, ContextFabricInvestigationsPath, strings.NewReader(string(encoded)))
	request.Header.Set("Authorization", "Bearer "+rig.token)
	request.Header.Set("X-ACR-Client-Version", "1.0.0")
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set(contractsv1.ContextFabricSubmissionIDHeader, submissionID)
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	recorder := httptest.NewRecorder()
	rig.app.Handler().ServeHTTP(recorder, request)
	return recorder
}

func submissionStatusCode(rig *clientRouteRig, submissionID string) int {
	request := httptest.NewRequest(http.MethodGet, ContextFabricInvestigationsPath+"/submissions/"+submissionID, nil)
	request.Header.Set("Authorization", "Bearer "+rig.token)
	request.Header.Set("X-ACR-Client-Version", "1.0.0")
	recorder := httptest.NewRecorder()
	rig.app.Handler().ServeHTTP(recorder, request)
	return recorder.Code
}

// Every caller class of the investigation route, the Ask Dev browser with
// ask_dev only among them, draws the platform model only with spend approval
// (acr_service_model AND platform_model_fallback) or runs on the org's own
// model. Without approval the create is refused 403 service_model_not_entitled
// in every response mode, with no model call, no result and no submission row.
func TestEveryCallerClassSpendsThePlatformModelOnlyWithSpendApproval(t *testing.T) {
	refusals := []struct {
		name string
		ops  opsStandIn
	}{
		{name: "nothing held", ops: opsStandIn{llmConfig: "none"}},
		{name: "acr_service_model alone", ops: opsStandIn{serviceModel: true, fallback: boolRef(false), llmConfig: "none"}},
		{name: "platform_model_fallback alone", ops: opsStandIn{fallback: boolRef(true), llmConfig: "none"}},
	}
	modes := map[string]map[string]string{
		"sync":          nil,
		"stream":        {"Accept": "text/event-stream"},
		"respond-async": {contractsv1.ContextFabricPreferHeader: "respond-async"},
	}
	served := []struct {
		name            string
		ops             opsStandIn
		own, deployment int
	}{
		{name: "both flags with no own model", ops: opsStandIn{serviceModel: true, fallback: boolRef(true), llmConfig: "none"}, deployment: 2},
		{name: "own model", ops: opsStandIn{serviceModel: true, llmConfig: "saved"}, own: 2},
	}
	for _, caller := range spendCallers() {
		rigFor := func(t *testing.T, ops opsStandIn) (*clientRouteRig, *modelSides) {
			rig, sides := opsBackedRouteRig(t, ops)
			rig.app.runtime.InvestigationSubmissions = rig.store
			rig.app.config.ContextFabricEventStreamEnabled = true
			rig.app.config.ContextFabricRunLeaseEnabled = true
			rig.app.runtime.InvestigationRuns = rig.store
			if caller.access != nil {
				reader := &fakePrincipalAccess{}
				reader.set(*caller.access, nil)
				rig.app.runtime.PrincipalAccess = reader
			}
			authenticateAsCredential(t, rig.app, caller.class, []string{"*"})
			return rig, sides
		}
		for _, refusal := range refusals {
			for mode, headers := range modes {
				t.Run(caller.name+"/"+refusal.name+"/"+mode, func(t *testing.T) {
					rig, sides := rigFor(t, refusal.ops)
					recorder := postSpendInvestigation(t, rig, "submission-spend-0001", headers)
					body := decodeServiceModelRefusal(t, recorder, http.StatusForbidden)
					if body.Error.Code != "feature_not_enabled" || body.Error.Details["reason"] != "service_model_not_entitled" {
						t.Fatalf("error = %+v, want feature_not_enabled, reason service_model_not_entitled", body.Error)
					}
					assertNoModelCallAndNoResult(t, rig)
					if own, deployment := sides.count("own"), sides.count("deployment"); own != 0 || deployment != 0 {
						t.Fatalf("model calls = own %d deployment %d, want 0 and 0", own, deployment)
					}
					if status := submissionStatusCode(rig, "submission-spend-0001"); status != http.StatusNotFound {
						t.Fatalf("submission status after the refusal = %d, want 404 (no row)", status)
					}
				})
			}
		}
		for _, tc := range served {
			t.Run(caller.name+"/"+tc.name, func(t *testing.T) {
				rig, sides := rigFor(t, tc.ops)
				if recorder := postSpendInvestigation(t, rig, "submission-spend-0002", nil); recorder.Code != http.StatusOK {
					t.Fatalf("status = %d body=%s, want 200", recorder.Code, recorder.Body.String())
				}
				if own, deployment := sides.count("own"), sides.count("deployment"); own != tc.own || deployment != tc.deployment {
					t.Fatalf("model calls = own %d deployment %d, want %d and %d", own, deployment, tc.own, tc.deployment)
				}
			})
		}
	}
}
