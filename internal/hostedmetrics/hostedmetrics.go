// Package hostedmetrics holds the OpenTelemetry instruments of the hosted MCP
// and API processes. Every label is a closed vocabulary: a value outside its
// vocabulary is recorded as "other", never as the raw string, so a caller
// cannot widen a series. No label carries an organization, a subject, a
// question or any free text.
package hostedmetrics

import (
	"context"
	"errors"
	"slices"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// Instrument names. docs/observability.md documents exactly these.
const (
	ToolCallsName                = "acr_mcp_tool_calls_total"
	ToolLatencyName              = "acr_mcp_tool_latency_seconds"
	AnswersName                  = "acr_answers_total"
	BudgetRefusalsName           = "acr_budget_refusals_total"
	AnswerReuseName              = "acr_answer_reuse_total"
	RequirementOutcomesName      = "acr_requirement_outcomes_total"
	FactReadAbortsName           = "acr_fact_read_aborts_total"
	TelemetryReadFailuresName    = "acr_telemetry_read_failures_total"
	InvestigationLatencyName     = "acr_investigation_latency_seconds"
	ClickHouseNearMemoryCapName  = "acr_clickhouse_statement_near_memory_cap_total"
	ClickHousePeakUnobservedName = "acr_clickhouse_statement_peak_unobserved_total"
	OutcomeRowsEvictedName       = "acr_outcome_rows_evicted_total"
	LimitationSkippedName        = "acr_limitation_disclosure_skipped_total"
	QueryEmbedFallbacksName      = "acr_query_embed_fallbacks_total"
	ProjectionPairFailuresName   = "acr_projection_pair_failures_total"
	GraphBootstrapWaitsName      = "acr_graph_bootstrap_waits_total"
	GraphBootstrapWaitName       = "acr_graph_bootstrap_wait_seconds"
	QueryEmbedLatencyName        = "acr_query_embed_latency_seconds"
	// CHAOS-11910: a stage transition the investigation event sink refused
	// because its buffer was full.
	InvestigationEventsDroppedName = "acr_investigation_events_dropped_total"
	// CHAOS-11203: one count per Dev Health entitlement client call, by the credential it carries.
	EntitlementCredentialName = "acr_entitlement_credential_total"
)

// Names lists every instrument this package creates.
func Names() []string {
	return []string{ToolCallsName, ToolLatencyName, AnswersName, BudgetRefusalsName, AnswerReuseName, RequirementOutcomesName, FactReadAbortsName, TelemetryReadFailuresName, InvestigationLatencyName, ClickHouseNearMemoryCapName, ClickHousePeakUnobservedName, OutcomeRowsEvictedName, LimitationSkippedName, QueryEmbedFallbacksName, ProjectionPairFailuresName, GraphBootstrapWaitsName, GraphBootstrapWaitName, QueryEmbedLatencyName, InvestigationEventsDroppedName, EntitlementCredentialName}
}

// LatencyBucketsSeconds are the explicit histogram boundaries. They reach 300 s
// because observed p99 is about 125 s for an MCP request and about 21 s for an
// investigation; the OTel default tops out at 10 s and would put both in the
// overflow bucket.
func LatencyBucketsSeconds() []float64 {
	return []float64{0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 20, 30, 45, 60, 90, 120, 180, 300}
}

const other = "other"

// answerStatuses are the investigation statuses plus "error" (no answer).
var answerStatuses = []string{"complete", "partial", "degraded", "no_match", "clarification_required", "error"}

var factReadAbortCauses = []string{"no_fact_requirements", "no_investigation_subjects", "other"}

var telemetryReadNames = []string{"blocker_removed_links"}

// Vocabularies are the closed label sets a process supplies. A value outside
// its set is recorded as "other". An empty set records every value as "other".
type Vocabularies struct {
	Tools               []string
	ResultClasses       []string
	ReuseOutcomes       []string
	RequirementOutcomes []string
}

// Instruments records the hosted telemetry. A nil *Instruments records nothing,
// so a process without export runs the same code path.
type Instruments struct {
	toolCalls          metric.Int64Counter
	toolLatency        metric.Float64Histogram
	answers            metric.Int64Counter
	budgetRefusals     metric.Int64Counter
	answerReuse        metric.Int64Counter
	requirementOutcome metric.Int64Counter
	factReadAborts     metric.Int64Counter
	telemetryReadFails metric.Int64Counter
	investigationLat   metric.Float64Histogram
	nearMemoryCap      metric.Int64Counter
	peakUnobserved     metric.Int64Counter
	outcomeRowsEvicted metric.Int64Counter
	limitationSkipped  metric.Int64Counter
	queryEmbedFallback metric.Int64Counter
	pairFailures       metric.Int64Counter
	bootstrapWaits     metric.Int64Counter
	bootstrapWait      metric.Float64Histogram
	queryEmbedLatency  metric.Float64Histogram
	eventsDropped      metric.Int64Counter
	entitlementCred    metric.Int64Counter
	vocab              Vocabularies
}

// New creates the instruments on meter.
func New(meter metric.Meter, vocab Vocabularies) (*Instruments, error) {
	if meter == nil {
		return nil, errors.New("hostedmetrics: meter is required")
	}
	var errs []error
	counter := func(name, description string) metric.Int64Counter {
		c, err := meter.Int64Counter(name, metric.WithDescription(description))
		errs = append(errs, err)
		return c
	}
	histogram := func(name, description string) metric.Float64Histogram {
		h, err := meter.Float64Histogram(name, metric.WithDescription(description), metric.WithUnit("s"),
			metric.WithExplicitBucketBoundaries(LatencyBucketsSeconds()...))
		errs = append(errs, err)
		return h
	}
	in := &Instruments{
		toolCalls:          counter(ToolCallsName, "MCP tools/call requests by tool, result class and HTTP status class."),
		toolLatency:        histogram(ToolLatencyName, "MCP tools/call request latency by tool."),
		answers:            counter(AnswersName, "Investigation answers delivered by status and tool."),
		budgetRefusals:     counter(BudgetRefusalsName, "Investigations refused because the answer did not fit the response budget."),
		answerReuse:        counter(AnswerReuseName, "Answer reuse attempts by outcome."),
		requirementOutcome: counter(RequirementOutcomesName, "Plan requirement outcome rows of served investigations by outcome."),
		factReadAborts:     counter(FactReadAbortsName, "Investigations aborted in the fact read by cause."),
		telemetryReadFails: counter(TelemetryReadFailuresName, "Failed telemetry-only reads by read name."),
		investigationLat:   histogram(InvestigationLatencyName, "Investigation request latency by terminal status."),
		peakUnobserved:     counter(ClickHousePeakUnobservedName, "ClickHouse statements that finished with no peak memory value from the server."),
		outcomeRowsEvicted: counter(OutcomeRowsEvictedName, "Served lever applications that evicted an outcome row at the row cap, by lever."),
		limitationSkipped:  counter(LimitationSkippedName, "Service disclosures left out of a served answer because the limitation list was full of service-looking entries."),
		queryEmbedFallback: counter(QueryEmbedFallbacksName, "Questions whose query embed failed or timed out, so vector retrieval fell back to lexical, by cause."),
		nearMemoryCap:      counter(ClickHouseNearMemoryCapName, "ClickHouse statements that finished above half of their memory cap."),
		pairFailures:       counter(ProjectionPairFailuresName, "Projection tick outcomes that ended in an error, by failure class."),
		bootstrapWaits:     counter(GraphBootstrapWaitsName, "Graph writers that waited behind another writer's bootstrap of the same graph key, by outcome."),
		bootstrapWait:      histogram(GraphBootstrapWaitName, "Time a graph writer waited behind another writer's bootstrap of the same graph key, by outcome."),
		queryEmbedLatency:  histogram(QueryEmbedLatencyName, "Query embed call latency by embedder provider, model and outcome."),
		eventsDropped:      counter(InvestigationEventsDroppedName, "Investigation stage transitions the event stream sink dropped because its buffer was full, by stage."),
		entitlementCred:    counter(EntitlementCredentialName, "Dev Health entitlement client calls by credential and outcome."),
		vocab:              vocab,
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return in, nil
}

func bucket(value string, vocabulary []string) string {
	if slices.Contains(vocabulary, value) {
		return value
	}
	return other
}

// ToolCall records one tools/call request: its counter and, when the call ran
// a tool, its latency.
func (i *Instruments) ToolCall(ctx context.Context, tool, resultClass string, httpStatus int, latency time.Duration) {
	if i == nil {
		return
	}
	tool = bucket(tool, i.vocab.Tools)
	i.toolCalls.Add(ctx, 1, metric.WithAttributes(
		attribute.String("tool", tool),
		attribute.String("result_class", bucket(resultClass, i.vocab.ResultClasses)),
		attribute.String("status", StatusClass(httpStatus)),
	))
	i.toolLatency.Record(ctx, latency.Seconds(), metric.WithAttributes(attribute.String("tool", tool)))
}

// Answer records one delivered investigation answer.
func (i *Instruments) Answer(ctx context.Context, status, tool string) {
	if i == nil {
		return
	}
	i.answers.Add(ctx, 1, metric.WithAttributes(
		attribute.String("status", bucket(status, answerStatuses)),
		attribute.String("tool", bucket(tool, i.vocab.Tools)),
	))
}

// BudgetRefusal records one investigation refused for not fitting its budget.
func (i *Instruments) BudgetRefusal(ctx context.Context) {
	if i == nil {
		return
	}
	i.budgetRefusals.Add(ctx, 1)
}

// AnswerReuse records one answer reuse attempt.
func (i *Instruments) AnswerReuse(ctx context.Context, outcome string) {
	if i == nil {
		return
	}
	i.answerReuse.Add(ctx, 1, metric.WithAttributes(attribute.String("outcome", bucket(outcome, i.vocab.ReuseOutcomes))))
}

// RequirementOutcome records n requirement outcome rows of one outcome.
func (i *Instruments) RequirementOutcome(ctx context.Context, outcome string, n int) {
	if i == nil || n <= 0 {
		return
	}
	i.requirementOutcome.Add(ctx, int64(n), metric.WithAttributes(attribute.String("outcome", bucket(outcome, i.vocab.RequirementOutcomes))))
}

// FactReadAbort records one investigation aborted in the fact read.
func (i *Instruments) FactReadAbort(ctx context.Context, cause string) {
	if i == nil {
		return
	}
	i.factReadAborts.Add(ctx, 1, metric.WithAttributes(attribute.String("cause", bucket(cause, factReadAbortCauses))))
}

func (i *Instruments) TelemetryReadFailure(ctx context.Context, read string) {
	if i == nil {
		return
	}
	i.telemetryReadFails.Add(ctx, 1, metric.WithAttributes(attribute.String("read", bucket(read, telemetryReadNames))))
}

// investigationEventStages is the closed stage label of the dropped-event
// counter: the wire stage vocabulary of the investigation event stream.
var investigationEventStages = []string{"interpreting", "resolving_subjects", "reading_facts", "synthesizing", "validating"}

// InvestigationEventsDropped records count stage transitions of one stage
// that one request's investigation event sink did not send because its buffer
// was full. The route records it after the run, off the engine's goroutine. A
// production sink cannot fill (ten transitions at most, 32 slots), so any
// count is a defect signal.
func (i *Instruments) InvestigationEventsDropped(ctx context.Context, stage string, count int64) {
	if i == nil || count <= 0 {
		return
	}
	i.eventsDropped.Add(ctx, count, metric.WithAttributes(attribute.String("stage", bucket(stage, investigationEventStages))))
}

var (
	entitlementCredentials = []string{"workload"}
	entitlementOutcomes    = []string{"sent", "token_unavailable"}
)

// EntitlementCredential records one Dev Health entitlement client call: which credential it carries, and whether it
// was sent or held back because no workload token could be minted.
func (i *Instruments) EntitlementCredential(ctx context.Context, credential, outcome string) {
	if i == nil {
		return
	}
	i.entitlementCred.Add(ctx, 1, metric.WithAttributes(
		attribute.String("class", bucket(credential, entitlementCredentials)),
		attribute.String("outcome", bucket(outcome, entitlementOutcomes))))
}

// InvestigationLatency records one investigation request's latency by its
// terminal status ("error" when no answer was produced).
func (i *Instruments) InvestigationLatency(ctx context.Context, status string, latency time.Duration) {
	if i == nil {
		return
	}
	i.investigationLat.Record(ctx, latency.Seconds(), metric.WithAttributes(attribute.String("status", bucket(status, answerStatuses))))
}

// ClickHouseNearMemoryCap records one ClickHouse statement that finished above
// half of its memory cap.
func (i *Instruments) ClickHouseNearMemoryCap(ctx context.Context) {
	if i == nil {
		return
	}
	i.nearMemoryCap.Add(ctx, 1)
}

// ClickHousePeakUnobserved records one ClickHouse statement that finished with
// no peak memory value, which blinds the near-cap check for it.
func (i *Instruments) ClickHousePeakUnobserved(ctx context.Context) {
	if i == nil {
		return
	}
	i.peakUnobserved.Add(ctx, 1)
}

// StatusClass buckets an HTTP status.
func StatusClass(status int) string {
	switch {
	case status >= 200 && status < 300:
		return "2xx"
	case status >= 300 && status < 400:
		return "3xx"
	case status >= 400 && status < 500:
		return "4xx"
	case status >= 500 && status < 600:
		return "5xx"
	default:
		return "unknown"
	}
}

// AnswerStatusVocabulary and FactReadAbortCauseVocabulary expose the closed
// label sets this package owns.
func AnswerStatusVocabulary() []string       { return slices.Clone(answerStatuses) }
func FactReadAbortCauseVocabulary() []string { return slices.Clone(factReadAbortCauses) }

var queryEmbedFallbackCauses = []string{"timeout", "error"}

var evictionLevers = []string{"claim_depth", "fact_row", "path_drop", "candidate"}

// OutcomeRowEvicted records one served stage-3 lever application whose answer
// carries an outcome-row eviction.
func (i *Instruments) OutcomeRowEvicted(ctx context.Context, lever string) {
	if i == nil {
		return
	}
	i.outcomeRowsEvicted.Add(ctx, 1, metric.WithAttributes(attribute.String("lever", bucket(lever, evictionLevers))))
}

// LimitationDisclosureSkipped records one service disclosure that could not be
// placed in a full limitation list and was left out of the served answer.
func (i *Instruments) LimitationDisclosureSkipped(ctx context.Context) {
	if i == nil {
		return
	}
	i.limitationSkipped.Add(ctx, 1)
}

// QueryEmbedFallback records one question whose query embed failed or timed out
// and fell back to lexical retrieval. cause is "timeout" or "error"; anything
// else is recorded as "other".
func (i *Instruments) QueryEmbedFallback(ctx context.Context, cause string) {
	if i == nil {
		return
	}
	i.queryEmbedFallback.Add(ctx, 1, metric.WithAttributes(attribute.String("cause", bucket(cause, queryEmbedFallbackCauses))))
}

// projectionFailureClasses mirrors projectionrun's failure class vocabulary;
// a test in projectionrun pins the two lists to each other.
var projectionFailureClasses = []string{"canceled", "checkpoint_conflict", "organization_locked", "rebuild_required", "dependency_rate_limited", "query_budget_exceeded", "dependency_unavailable", "invalid_result", "unclassified"}

var bootstrapWaitOutcomes = []string{"bootstrapped", "took_over"}

func ProjectionFailureClassVocabulary() []string { return slices.Clone(projectionFailureClasses) }

// ProjectionPairFailure records one projection tick outcome that ended in an
// error. failureClass is projectionrun's classification; a value outside the
// closed set is recorded as "other".
func (i *Instruments) ProjectionPairFailure(ctx context.Context, failureClass string) {
	if i == nil {
		return
	}
	i.pairFailures.Add(ctx, 1, metric.WithAttributes(attribute.String("failure_class", bucket(failureClass, projectionFailureClasses))))
}

// GraphBootstrapWait records one graph writer that waited behind another
// writer's bootstrap of the same graph key. outcome is "bootstrapped" (the
// holder finished the bootstrap) or "took_over" (the holder failed and the
// waiter ran it); anything else is recorded as "other".
func (i *Instruments) GraphBootstrapWait(ctx context.Context, outcome string, wait time.Duration) {
	if i == nil {
		return
	}
	attrs := metric.WithAttributes(attribute.String("outcome", bucket(outcome, bootstrapWaitOutcomes)))
	i.bootstrapWaits.Add(ctx, 1, attrs)
	i.bootstrapWait.Record(ctx, wait.Seconds(), attrs)
}

var queryEmbedOutcomes = []string{"ok", "timeout", "error", "fallback"}

// embedIdentityLabel keeps a configured provider or model name as a label when
// it is short and made of name characters; anything else is "other".
func embedIdentityLabel(value string) string {
	if value == "" || len(value) > 64 {
		return other
	}
	for _, r := range value {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '-' || r == '_' || r == '/' || r == ':') {
			return other
		}
	}
	return value
}

// QueryEmbedLatency records the duration of one query embed call by the
// embedder's provider and model and its outcome ("ok", "timeout", "error" or
// "fallback"; anything else is "other").
func (i *Instruments) QueryEmbedLatency(ctx context.Context, provider, model, outcome string, elapsed time.Duration) {
	if i == nil {
		return
	}
	i.queryEmbedLatency.Record(ctx, elapsed.Seconds(), metric.WithAttributes(
		attribute.String("provider", embedIdentityLabel(provider)),
		attribute.String("model", embedIdentityLabel(model)),
		attribute.String("outcome", bucket(outcome, queryEmbedOutcomes)),
	))
}
