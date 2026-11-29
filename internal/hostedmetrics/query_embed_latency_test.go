package hostedmetrics_test

import (
	"context"
	"testing"
	"time"

	"github.com/full-chaos/dev-health-acr/internal/hostedmetrics"
	"github.com/full-chaos/dev-health-acr/internal/hostedmetrics/hostedmetricstest"
)

func TestQueryEmbedLatencyRecordsByProviderModelAndBucketsTheRest(t *testing.T) {
	ctx := context.Background()
	in, read := hostedmetricstest.New(t, hostedmetrics.Vocabularies{})
	in.QueryEmbedLatency(ctx, "openai", "text-embedding-3-large", "ok", time.Second)
	in.QueryEmbedLatency(ctx, "openai", "a question with spaces?", "weird", time.Second)
	got := read()
	if got["acr_query_embed_latency_seconds{model=text-embedding-3-large,outcome=ok,provider=openai}"] != 1 ||
		got["acr_query_embed_latency_seconds{model=other,outcome=other,provider=openai}"] != 1 || len(got) != 2 {
		t.Fatalf("cells %v", got)
	}
	var nilInstruments *hostedmetrics.Instruments
	nilInstruments.QueryEmbedLatency(ctx, "p", "m", "ok", time.Second)
}
