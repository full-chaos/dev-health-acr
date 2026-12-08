package hostedmetrics_test

import (
	"context"
	"testing"
	"time"

	"github.com/full-chaos/dev-health-acr/internal/hostedmetrics"
	"github.com/full-chaos/dev-health-acr/internal/hostedmetrics/hostedmetricstest"
)

func TestLabelsAreClosedVocabularies(t *testing.T) {
	ctx := context.Background()
	instruments, read := hostedmetricstest.New(t, hostedmetrics.Vocabularies{
		Tools: []string{"read_facts"}, ResultClasses: []string{"ok"},
		ReuseOutcomes: []string{"hit"}, RequirementOutcomes: []string{"satisfied"},
	})
	instruments.ToolCall(ctx, "read_facts", "ok", 200, time.Second)
	instruments.ToolCall(ctx, "tool-from-a-caller", "free text", 502, time.Second)
	instruments.Answer(ctx, "partial", "read_facts")
	instruments.Answer(ctx, "a question about acme", "someone")
	instruments.BudgetRefusal(ctx)
	instruments.AnswerReuse(ctx, "hit")
	instruments.AnswerReuse(ctx, "org-123")
	instruments.RequirementOutcome(ctx, "satisfied", 2)
	instruments.RequirementOutcome(ctx, "satisfied", 0)
	instruments.FactReadAbort(ctx, "no_fact_requirements")
	instruments.FactReadAbort(ctx, "fact query subjects must be unique: team:X")
	instruments.TelemetryReadFailure(ctx, "blocker_removed_links")
	instruments.TelemetryReadFailure(ctx, "org-123")
	instruments.InvestigationLatency(ctx, "complete", time.Second)
	instruments.InvestigationLatency(ctx, "error", time.Second)

	want := map[string]int64{
		"acr_mcp_tool_calls_total{result_class=ok,status=2xx,tool=read_facts}": 1,
		"acr_mcp_tool_calls_total{result_class=other,status=5xx,tool=other}":   1,
		"acr_mcp_tool_latency_seconds{tool=read_facts}":                        1,
		"acr_mcp_tool_latency_seconds{tool=other}":                             1,
		"acr_answers_total{status=partial,tool=read_facts}":                    1,
		"acr_answers_total{status=other,tool=other}":                           1,
		"acr_budget_refusals_total{}":                                          1,
		"acr_answer_reuse_total{outcome=hit}":                                  1,
		"acr_answer_reuse_total{outcome=other}":                                1,
		"acr_requirement_outcomes_total{outcome=satisfied}":                    2,
		"acr_fact_read_aborts_total{cause=no_fact_requirements}":               1,
		"acr_fact_read_aborts_total{cause=other}":                              1,
		"acr_telemetry_read_failures_total{read=blocker_removed_links}":        1,
		"acr_telemetry_read_failures_total{read=other}":                        1,
		"acr_investigation_latency_seconds{status=complete}":                   1,
		"acr_investigation_latency_seconds{status=error}":                      1,
	}
	got := read()
	if len(got) != len(want) {
		t.Fatalf("cells %v, want %v", got, want)
	}
	for cell, value := range want {
		if got[cell] != value {
			t.Errorf("%s = %d, want %d", cell, got[cell], value)
		}
	}
}

func TestNilInstrumentsRecordNothing(t *testing.T) {
	var instruments *hostedmetrics.Instruments
	ctx := context.Background()
	instruments.ToolCall(ctx, "x", "y", 200, time.Second)
	instruments.Answer(ctx, "x", "y")
	instruments.BudgetRefusal(ctx)
	instruments.AnswerReuse(ctx, "x")
	instruments.RequirementOutcome(ctx, "x", 1)
	instruments.FactReadAbort(ctx, "x")
	instruments.TelemetryReadFailure(ctx, "x")
	instruments.InvestigationLatency(ctx, "x", time.Second)
}

func TestLatencyBucketsReachTheObservedP99(t *testing.T) {
	buckets := hostedmetrics.LatencyBucketsSeconds()
	if buckets[len(buckets)-1] != 300 {
		t.Fatalf("top bucket %v, want 300 s", buckets[len(buckets)-1])
	}
	for i := 1; i < len(buckets); i++ {
		if buckets[i] <= buckets[i-1] {
			t.Fatalf("buckets not increasing: %v", buckets)
		}
	}
}

// CHAOS-12008: the dropped-event counter adds the supplied count, not 1 per
// call (grouped drops must not be undercounted), buckets an unknown stage, and
// ignores a non-positive count.
func TestInvestigationEventsDroppedRecordsTheSuppliedCount(t *testing.T) {
	ctx := context.Background()
	instruments, read := hostedmetricstest.New(t, hostedmetrics.Vocabularies{})
	instruments.InvestigationEventsDropped(ctx, "reading_facts", 3)
	instruments.InvestigationEventsDropped(ctx, "reading_facts", 2)
	instruments.InvestigationEventsDropped(ctx, "synthesizing", 4)
	instruments.InvestigationEventsDropped(ctx, "a stage from a caller", 7)
	instruments.InvestigationEventsDropped(ctx, "validating", 0)
	instruments.InvestigationEventsDropped(ctx, "validating", -2)
	name := hostedmetrics.InvestigationEventsDroppedName
	want := map[string]int64{
		name + "{stage=reading_facts}": 5,
		name + "{stage=synthesizing}":  4,
		name + "{stage=other}":         7,
	}
	got := read()
	for cell, value := range want {
		if got[cell] != value {
			t.Errorf("%s = %d, want %d", cell, got[cell], value)
		}
	}
	for cell := range got {
		if _, ok := want[cell]; !ok {
			t.Errorf("unexpected cell %s = %d", cell, got[cell])
		}
	}
}

func TestEntitlementCredentialBucketsBothLabels(t *testing.T) {
	ctx := context.Background()
	instruments, read := hostedmetricstest.New(t, hostedmetrics.Vocabularies{})
	instruments.EntitlementCredential(ctx, "workload", "sent")
	instruments.EntitlementCredential(ctx, "workload", "sent")
	instruments.EntitlementCredential(ctx, "workload", "token_unavailable")
	instruments.EntitlementCredential(ctx, "a retired class", "sent")
	instruments.EntitlementCredential(ctx, "retired_a1b2", "a free text outcome")
	name := hostedmetrics.EntitlementCredentialName
	want := map[string]int64{
		name + "{class=workload,outcome=sent}":              2,
		name + "{class=workload,outcome=token_unavailable}": 1,
		name + "{class=other,outcome=sent}":                 1,
		name + "{class=other,outcome=other}":                1,
	}
	got := read()
	for cell, value := range want {
		if got[cell] != value {
			t.Errorf("%s = %d, want %d", cell, got[cell], value)
		}
	}
	for cell := range got {
		if _, ok := want[cell]; !ok {
			t.Errorf("unexpected cell %s", cell)
		}
	}
}
