package falkorgraph

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
)

type embedLatencyObservation struct {
	provider, model, outcome string
	elapsed                  time.Duration
}

func embedLatencyRun(t *testing.T, embedder contextfabric.Embedder) []embedLatencyObservation {
	t.Helper()
	fake := &fakeConn{queryFunc: func(ctx context.Context, key, cypher string, params map[string]interface{}, readOnly bool) ([]row, error) {
		return nil, nil
	}}
	adapter := vectorAdapter(t, fake, embedder, 0.55)
	var seen []embedLatencyObservation
	adapter.config.Telemetry = SlogTelemetry{QueryEmbedLatency: func(_ context.Context, provider, model, outcome string, elapsed time.Duration) {
		seen = append(seen, embedLatencyObservation{provider, model, outcome, elapsed})
	}}
	_, _, _, err := adapter.kindScopedSemanticSearchNodes(context.Background(), "k", "org-1", "self-hosted CI executor setup repository", contextfabric.SubjectRepository, 20, temporalFilter{})
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	return seen
}

func TestQueryEmbedLatencyRecordsOneObservationPerCall(t *testing.T) {
	cases := []struct {
		name     string
		embedder contextfabric.Embedder
		outcome  string
	}{
		{"ok", &stubEmbedder{vector: []float32{1, 0, 0, 0}}, QueryEmbedOutcomeOK},
		{"timeout", &stubEmbedder{vector: []float32{1, 0, 0, 0}, err: context.DeadlineExceeded}, QueryEmbedOutcomeTimeout},
		{"error", &stubEmbedder{vector: []float32{1, 0, 0, 0}, err: errors.New("boom")}, QueryEmbedOutcomeError},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			seen := embedLatencyRun(t, tc.embedder)
			if len(seen) != 1 {
				t.Fatalf("%d observations, want exactly one", len(seen))
			}
			if got := seen[0]; got.provider != "stub" || got.model != "stub-embed" || got.outcome != tc.outcome || got.elapsed < 0 {
				t.Fatalf("observation %+v, want provider stub, model stub-embed, outcome %s", got, tc.outcome)
			}
		})
	}
}
