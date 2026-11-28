package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	contractsv1 "github.com/full-chaos/dev-health-acr/internal/contracts/v1"
)

func TestContextForTaskForwardsIncludeLowConfidence(t *testing.T) {
	for _, tc := range []struct {
		name string
		args map[string]any
		want bool
	}{
		{"omitted_is_false", map[string]any{}, false},
		{"explicit_false", map[string]any{"include_low_confidence": false}, false},
		{"explicit_true", map[string]any{"include_low_confidence": true}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := newFixtureServer(t)
			var got contractsv1.ContextPacketRequest
			fx.ContextPacketHandler = func(w http.ResponseWriter, r *http.Request) {
				if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
					t.Error(err)
				}
				writeJSONFixture(t, w, http.StatusOK, validContextPacketFixture(got.RequestID))
			}
			boot := newFixtureBootstrap(t, fx)
			args := map[string]any{"goal": "investigate flaky checkout tests", "repository": map[string]any{"slug": "acme/widgets"}}
			for k, v := range tc.args {
				args[k] = v
			}
			result, err := invokeContextForTask(context.Background(), boot, callToolRequest(t, args))
			if err != nil {
				t.Fatal(err)
			}
			if result.IsError {
				t.Fatalf("expected success, got error result: %#v", result.Content)
			}
			if got.Options.IncludeLowConfidence != tc.want {
				t.Fatalf("forwarded include_low_confidence = %v, want %v", got.Options.IncludeLowConfidence, tc.want)
			}
		})
	}
}
