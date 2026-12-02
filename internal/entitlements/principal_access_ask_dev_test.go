package entitlements_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

// CHAOS-12291: ops sends agent_context_runtime as ask_dev OR the legacy grant
// (CHAOS-3695) and drops it once the legacy grants are migrated (CHAOS-12292).
// A present field decides; an absent one falls to ask_dev.

const accessEntitlements = `"entitlements":{"ask_dev":true,"agent_context_runtime":false}`

func accessWithEntitlements(entitlements string) string {
	return strings.Replace(accessDocument(false, `{"kind":"none"}`), accessEntitlements, entitlements, 1)
}

func TestPrincipalAccessWithoutAgentContextRuntimeFollowsAskDev(t *testing.T) {
	for _, askDev := range []bool{true, false} {
		body := accessWithEntitlements(`"entitlements":{"ask_dev":` + boolText(askDev) + `}`)
		server, _, _ := accessServer(t, http.StatusOK, body)
		access, err := newAccessClient(t, server).PrincipalAccess(context.Background(), accessOrg, accessUser, "")
		if err != nil || !access.Member || access.AskDev != askDev || access.AgentContextRuntime != askDev {
			t.Errorf("ask_dev %v, no agent_context_runtime: access %+v err %v, want agent_context_runtime = ask_dev", askDev, access, err)
		}
	}
}

// A null agent_context_runtime reads as the absent field, as every other
// optional field does (TestPrincipalAccessNullFieldsReadAsTheirAbsentForm).
func TestPrincipalAccessReadsANullAgentContextRuntimeAsAbsent(t *testing.T) {
	for _, askDev := range []bool{true, false} {
		body := accessWithEntitlements(`"entitlements":{"ask_dev":` + boolText(askDev) + `,"agent_context_runtime":null}`)
		server, _, _ := accessServer(t, http.StatusOK, body)
		access, err := newAccessClient(t, server).PrincipalAccess(context.Background(), accessOrg, accessUser, "")
		if err != nil || access.AskDev != askDev || access.AgentContextRuntime != askDev {
			t.Errorf("ask_dev %v, agent_context_runtime null: access %+v err %v, want agent_context_runtime = ask_dev", askDev, access, err)
		}
	}
}

func TestPrincipalAccessKeepsAPresentAgentContextRuntime(t *testing.T) {
	for _, test := range []struct{ askDev, runtime bool }{{false, true}, {true, false}, {true, true}, {false, false}} {
		body := accessWithEntitlements(`"entitlements":{"ask_dev":` + boolText(test.askDev) + `,"agent_context_runtime":` + boolText(test.runtime) + `}`)
		server, _, _ := accessServer(t, http.StatusOK, body)
		access, err := newAccessClient(t, server).PrincipalAccess(context.Background(), accessOrg, accessUser, "")
		if err != nil || access.AskDev != test.askDev || access.AgentContextRuntime != test.runtime {
			t.Errorf("ask_dev %v, agent_context_runtime %v: access %+v err %v, want the sent agent_context_runtime", test.askDev, test.runtime, access, err)
		}
	}
}

func TestPrincipalAccessStillRefusesOtherEntitlementShapes(t *testing.T) {
	for name, entitlements := range map[string]string{
		"unknown field beside ask_dev":       `"entitlements":{"ask_dev":true,"acr":true}`,
		"unknown field beside both":          `"entitlements":{"ask_dev":true,"agent_context_runtime":true,"extra":true}`,
		"ask_dev missing":                    `"entitlements":{"agent_context_runtime":true}`,
		"empty entitlements":                 `"entitlements":{}`,
		"agent_context_runtime a string":     `"entitlements":{"ask_dev":false,"agent_context_runtime":"true"}`,
		"agent_context_runtime twice":        `"entitlements":{"ask_dev":false,"agent_context_runtime":false,"agent_context_runtime":true}`,
		"agent_context_runtime case variant": `"entitlements":{"ask_dev":false,"agent_context_runtime":false,"Agent_Context_Runtime":true}`,
	} {
		server, _, _ := accessServer(t, http.StatusOK, accessWithEntitlements(entitlements))
		access, err := newAccessClient(t, server).PrincipalAccess(context.Background(), accessOrg, accessUser, "")
		if err == nil || access.Member || access.AgentContextRuntime {
			t.Errorf("%s: access %+v err %v, want an unavailable rejection", name, access, err)
		}
	}
}

func boolText(value bool) string {
	if value {
		return "true"
	}
	return "false"
}
