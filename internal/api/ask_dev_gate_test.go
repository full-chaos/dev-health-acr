package api

import (
	"net/http"
	"strings"
	"testing"
)

// CHAOS-12291, end to end through the real client, decoder and access gate: a
// non-browser credential is admitted on agent_context_runtime when ops sends
// it (ask_dev OR the legacy grant, CHAOS-3695), and on ask_dev when ops has
// dropped the field (CHAOS-12292).
func TestTheRuntimeGateFollowsAskDevWhenOpsDropsAgentContextRuntime(t *testing.T) {
	const sent = `"entitlements":{"ask_dev":true,"agent_context_runtime":true}`
	projects := `{"kind":"projects","projects":[{"provider":"jira","id":"ENG"}]}`
	for name, test := range map[string]struct {
		entitlements string
		admitted     bool
	}{
		"field dropped, ask_dev on":                  {`"entitlements":{"ask_dev":true}`, true},
		"field dropped, ask_dev off":                 {`"entitlements":{"ask_dev":false}`, false},
		"legacy grant only (field on, ask_dev off)":  {`"entitlements":{"ask_dev":false,"agent_context_runtime":true}`, true},
		"field off, ask_dev on (ops sent the field)": {`"entitlements":{"ask_dev":true,"agent_context_runtime":false}`, false},
	} {
		harness, _ := newMemorySubmissionHarness(t, 1)
		app := harness.apps[0]
		app.runtime.PrincipalAccess = realAccessClient(t, http.StatusOK, strings.Replace(opsAccessAnswer(projects), sent, test.entitlements, 1))
		authenticateInProjectOnlyOrg(t, app, []string{"*"})
		recorder, code, seen := serveCapturing(t, app, harness.tokenA)
		switch {
		case test.admitted && (recorder.Code != http.StatusNoContent || seen == nil):
			t.Errorf("%s: %d %s, want admitted: %s", name, recorder.Code, code, recorder.Body.String())
		case !test.admitted && (recorder.Code != http.StatusForbidden || code != "feature_not_enabled" || seen != nil):
			t.Errorf("%s: %d %s, want 403 feature_not_enabled: %s", name, recorder.Code, code, recorder.Body.String())
		}
	}
}
