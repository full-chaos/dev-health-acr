package api

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
)

// A reader tells a row stored after the commit gate from one stored before it
// by versions.commit_gate_version: present on the first, absent on the second.
// A row saved without a reuse snapshot still names the version.
func TestAStoredResultReadByIDNamesItsCommitGateVersion(t *testing.T) {
	rig := newClientRouteRig(t, singleSubjectFixture())
	written := decodeEnvelope(t, rig.post(t, "", nil))
	stored, err := rig.store.Get(context.Background(), seedPrincipal(callerOrgID), written.ResultID)
	if err != nil {
		t.Fatal(err)
	}
	seed := func(id string, snapshot contextfabric.SourceWatermarkSnapshot, authorities contextfabric.ReuseVersionAuthorities) {
		row := stored.Result
		row.ResultID = id
		if err := rig.store.Save(context.Background(), seedPrincipal(callerOrgID), row, snapshot, nil,
			contextfabric.TimeAxisKeyFor(contextfabric.TimeContext{Axis: contextfabric.TemporalCurrent}), contextfabric.ReuseRetrievalIdentity{},
			contextfabric.ReusePromptVersions{}, authorities, 0, "", contextfabric.SemanticStateOf(stored.SemanticState)); err != nil {
			t.Fatalf("seed %s: %v", id, err)
		}
	}
	seed("result_post_gate_with_key", contextfabric.SourceWatermarkSnapshot{}, contextfabric.ReuseVersionAuthorities{CommitGateVersion: "cg_test"})
	seed("result_post_gate_no_key", nil, contextfabric.ReuseVersionAuthorities{CommitGateVersion: "cg_test"})
	seed("result_pre_gate", contextfabric.SourceWatermarkSnapshot{}, contextfabric.ReuseVersionAuthorities{})

	for _, row := range []struct {
		id      string
		want    string
		present bool
	}{
		{"result_post_gate_with_key", "cg_test", true},
		{"result_post_gate_no_key", "cg_test", true},
		{"result_pre_gate", "", false},
	} {
		for _, view := range []string{"", "?view=projection"} {
			recorder := rig.get(row.id + view)
			if recorder.Code != http.StatusOK {
				t.Fatalf("%s%s: status = %d body=%s", row.id, view, recorder.Code, recorder.Body.String())
			}
			var served struct {
				Versions map[string]json.RawMessage `json:"versions"`
			}
			if err := json.Unmarshal(recorder.Body.Bytes(), &served); err != nil {
				t.Fatal(err)
			}
			raw, present := served.Versions["commit_gate_version"]
			if present != row.present {
				t.Errorf("%s%s: commit_gate_version present = %v, want %v", row.id, view, present, row.present)
				continue
			}
			var got string
			if present {
				if err := json.Unmarshal(raw, &got); err != nil {
					t.Fatal(err)
				}
			}
			if got != row.want {
				t.Errorf("%s%s: commit_gate_version = %q, want %q", row.id, view, got, row.want)
			}
		}
	}
}
