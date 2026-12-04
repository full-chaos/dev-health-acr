package v1

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestVersionSetBoundsCommitGateVersion(t *testing.T) {
	build := func(t *testing.T, commitGate string) ContextFabricVersionSet {
		t.Helper()
		doc, err := json.Marshal(map[string]string{
			"service_version": "acr-v1", "contract_version": "context_fabric_investigation_result.v1", "backend": "test",
			"projection_version": "projection-v1", "query_version": "query-v1", "interpretation_version": "interpret-v1",
			"synthesis_version": "synthesis-v1", "canonical_service_version": "ops-v1", "commit_gate_version": commitGate,
		})
		if err != nil {
			t.Fatal(err)
		}
		var versions ContextFabricVersionSet
		if err := json.Unmarshal(doc, &versions); err != nil {
			t.Fatal(err)
		}
		return versions
	}
	if err := build(t, "cg_test").Validate(); err != nil {
		t.Fatalf("a short commit_gate_version is refused: %v", err)
	}
	if err := build(t, "").Validate(); err != nil {
		t.Fatalf("an absent commit_gate_version is refused: %v", err)
	}
	for name, value := range map[string]string{"too long": strings.Repeat("x", 257), "padded": " cg_test"} {
		if err := build(t, value).Validate(); err == nil {
			t.Errorf("%s: commit_gate_version is accepted", name)
		}
	}
	out, err := json.Marshal(build(t, "cg_test"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), `"commit_gate_version":"cg_test"`) {
		t.Errorf("commit_gate_version does not round trip: %s", out)
	}
	out, err = json.Marshal(build(t, ""))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), "commit_gate_version") {
		t.Errorf("an empty commit_gate_version is emitted: %s", out)
	}
}
