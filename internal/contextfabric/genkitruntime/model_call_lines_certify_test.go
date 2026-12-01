package genkitruntime

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric/eventspec"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/eventspec/certify"
	"github.com/full-chaos/dev-health-acr/internal/observability"
	"github.com/full-chaos/dev-health-go/llm"
)

// The certificates below drive each model call line from its real producer
// (the shared-client generator's call and check, and the runtime's retry
// loop) through a real slog JSON handler and certify the bytes against the
// declaration.

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) Bytes() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.buf.Bytes())
}

func jsonModelLogger(buf *syncBuffer) *slog.Logger {
	return slog.New(slog.NewJSONHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

func certifyGenerator(t *testing.T, buf *syncBuffer, client *scriptedLLM) llmGenerator {
	t.Helper()
	gen := llmGenerator{clients: LLMClients{client.model: client}, logger: jsonModelLogger(buf), maxOutputTokens: 512}
	var err error
	if gen.interpretation, err = newOutputSchema(interpretationOutput{}, true); err != nil {
		t.Fatal(err)
	}
	if gen.synthesis, err = newOutputSchema(synthesisOutput{}, false); err != nil {
		t.Fatal(err)
	}
	if gen.phrasing, err = newOutputSchema(phrasingOutput{}, true); err != nil {
		t.Fatal(err)
	}
	if gen.planReads, err = newOutputSchema(planReadsOutput{}, true); err != nil {
		t.Fatal(err)
	}
	return gen
}

// certifyModelLines certifies every line of the event in the log, each
// singled out by its own payload, and returns them. A line at another level is
// a sibling event's and is left to it.
func certifyModelLines(t *testing.T, raw []byte, event eventspec.Event) []certify.Line {
	t.Helper()
	log, err := certify.Parse(raw)
	if err != nil {
		t.Fatalf("certify.Parse() error = %v", err)
	}
	var lines []certify.Line
	for _, line := range log.LinesWithMsg(event.Msg) {
		if level, _ := line["level"].(string); strings.EqualFold(level, string(event.Level)) {
			lines = append(lines, line)
		}
	}
	if len(lines) == 0 {
		t.Fatalf("%s: the producer wrote no line; the scenario must reach it", event.ID)
	}
	for _, line := range lines {
		want := map[string]any{}
		for key, value := range line {
			if key != "time" && key != "level" && key != "msg" {
				want[key] = value
			}
		}
		if _, err := certify.Certify(log, certify.Assertion{Event: event, Want: want}); err != nil {
			t.Errorf("certify %s: %v", event.ID, err)
		}
	}
	return lines
}

func anyModelLine(lines []certify.Line, key string, value any) bool {
	for _, line := range lines {
		if fmt.Sprint(line[key]) == fmt.Sprint(value) {
			return true
		}
	}
	return false
}

var formatReasonSeq atomic.Int64

// uniqueFormatReason keeps the once-per-process Info format line reachable in
// a test that runs after another wrote the same operation and path.
func uniqueFormatReason() string {
	return fmt.Sprintf("certify-reason-%d", formatReasonSeq.Add(1))
}

// TestTheModelCallLinesCertifyOnEveryBranch drives the generator's call path
// on each branch through the production logger and certifies every line.
func TestTheModelCallLinesCertifyOnEveryBranch(t *testing.T) {
	t.Parallel()
	var buf syncBuffer
	cached, created, input, output := 7, 3, 40, 600
	answered := llm.Result{Text: "{}", FormatPath: llm.FormatPathSchema, FormatReason: uniqueFormatReason(),
		Usage: llm.Usage{InputTokens: &input, OutputTokens: &output, CachedInputTokens: &cached, CacheCreationInputTokens: &created}}
	cut := llm.Result{Text: "{}", FormatPath: llm.FormatPathTool, FormatReason: uniqueFormatReason(), StopReason: "max_tokens", Usage: llm.Usage{OutputTokens: &output}}
	refused := llm.Result{Refused: true, FormatPath: llm.FormatPathObject, FormatReason: uniqueFormatReason()}
	calls := []struct {
		kind  llm.Kind
		reply llmReply
		run   func(llmGenerator) error
	}{
		{llm.KindAnthropic, llmReply{result: answered}, func(g llmGenerator) error {
			_, _, err := g.Interpret(context.Background(), generationRequest{Model: "m", Config: map[string]any{"seed": int64(9)}})
			return err
		}},
		{llm.KindLocal, llmReply{result: cut}, func(g llmGenerator) error {
			_, _, err := g.Synthesize(context.Background(), generationRequest{Model: "m"})
			return err
		}},
		{llm.KindQwen, llmReply{result: refused}, func(g llmGenerator) error {
			_, _, err := g.Phrase(context.Background(), generationRequest{Model: "m"})
			return err
		}},
		{llm.KindOpenAI, llmReply{err: clientError(llm.ClassServer)}, func(g llmGenerator) error {
			_, _, err := g.PlanReads(context.Background(), generationRequest{Model: "m"})
			return err
		}},
		{llm.KindGemini, llmReply{err: errors.New("not the shared client's")}, func(g llmGenerator) error {
			_, _, err := g.PlanReads(context.Background(), generationRequest{Model: "m"})
			return err
		}},
	}
	for _, call := range calls {
		gen := certifyGenerator(t, &buf, &scriptedLLM{model: "m", kind: call.kind, replies: []llmReply{call.reply}})
		_ = call.run(gen)
	}
	raw := buf.Bytes()
	if lines := certifyModelLines(t, raw, eventspec.ModelCallSeedDropped); !anyModelLine(lines, "llm_kind", llm.KindAnthropic) {
		t.Errorf("seed dropped lines = %v, want the anthropic call", lines)
	}
	if lines := certifyModelLines(t, raw, eventspec.ModelCallFailed); !anyModelLine(lines, "error_class", llm.ClassServer) || !anyModelLine(lines, "error_class", "") {
		t.Errorf("call failed lines = %v, want a client class and the empty class", lines)
	}
	if lines := certifyModelLines(t, raw, eventspec.ModelAnswerFormatPathDebug); len(lines) != 3 {
		t.Errorf("format path Debug lines = %d, want one per answered call", len(lines))
	}
	if lines := certifyModelLines(t, raw, eventspec.ModelAnswerFormatPath); len(lines) != 3 {
		t.Errorf("format path Info lines = %d, want one per new operation and path", len(lines))
	}
	if lines := certifyModelLines(t, raw, eventspec.ModelReplyOutputCap); !anyModelLine(lines, "stop_reason", "max_tokens") {
		t.Errorf("output cap lines = %v", lines)
	}
	certifyModelLines(t, raw, eventspec.ModelRefused)
	llmCalls := certifyModelLines(t, raw, eventspec.LLMCall)
	if !anyModelLine(llmCalls, "cached_input_tokens", cached) || !anyModelLine(llmCalls, "operation", llmOperationPhrase) {
		t.Errorf("llm.call lines = %v, want one with cache counts and one without", llmCalls)
	}
	if lines := certifyModelLines(t, raw, eventspec.ModelReplySchemaFailed); !anyModelLine(lines, "reason", replyCheckSchema) {
		t.Errorf("schema failed lines = %v, want the refused interpretation", lines)
	}
}

// TestTheReplyCheckLinesCertifyOnEveryBranch drives check, the producer of
// the reply lines, on each branch and certifies every line.
func TestTheReplyCheckLinesCertifyOnEveryBranch(t *testing.T) {
	t.Parallel()
	var buf syncBuffer
	gen := certifyGenerator(t, &buf, &scriptedLLM{model: "m"})
	ctx := context.Background()
	_, _ = gen.check(ctx, llmOperationInterpret, "", gen.interpretation)
	_, _ = gen.check(ctx, llmOperationInterpret, "{not json", gen.interpretation)
	_, _ = gen.check(ctx, llmOperationInterpret, `{"shape":"x"}`, gen.interpretation)
	_, _ = gen.check(ctx, llmOperationInterpret, string(windowPickReply(t, `"quarterly"`, `"certain"`, nil)), gen.interpretation)
	_, _ = gen.check(ctx, llmOperationSynthesize, encodeDraw(t, map[string]any{"input": validDrawFields(t)}), gen.synthesis)
	_, _ = gen.check(ctx, llmOperationSynthesize, drawWithExtras(t, map[string]any{"reasoning": "x"}, map[string]any{"citation": "y"}), gen.synthesis)
	raw := buf.Bytes()
	failed := certifyModelLines(t, raw, eventspec.ModelReplySchemaFailed)
	for _, reason := range ReplyCheckReasonVocabulary() {
		if !anyModelLine(failed, "reason", reason) {
			t.Errorf("schema failed lines = %v, want reason %s", failed, reason)
		}
	}
	certifyModelLines(t, raw, eventspec.ModelReplyToolInputLifted)
	if lines := certifyModelLines(t, raw, eventspec.ModelReplyUndeclaredDropped); !anyModelLine(lines, "dropped_paths", 2) {
		t.Errorf("undeclared dropped lines = %v, want two paths", lines)
	}
	if lines := certifyModelLines(t, raw, eventspec.UnknownWindowPickDropped); len(lines) != 1 {
		t.Errorf("window pick lines = %v, want one", lines)
	}
	for _, text := range []string{"quarterly", "certain", `"x"`, `"y"`, "reasoning", "citation"} {
		if bytes.Contains(raw, []byte(text)) {
			t.Errorf("a reply line carries model text %q: %s", text, raw)
		}
	}
}

// TestTheAttemptAndRetryLinesCertifyFromTheRetryLoop runs the runtime's retry
// loop with and without a request id and certifies the attempt and retry
// decision lines.
func TestTheAttemptAndRetryLinesCertifyFromTheRetryLoop(t *testing.T) {
	t.Parallel()
	const requestID = "req_00000000000000000000000000000b14"
	var buf syncBuffer
	runtime := mustRuntime(t, &generatorStub{}, Config{MaxAttempts: 2, Logger: jsonModelLogger(&buf)})
	runtime.sleep = (&sleepLog{}).sleep
	failures := []error{clientError(llm.ClassServer), nil}
	call := 0
	_, _ = runtime.withRetry(observability.WithRequestID(context.Background(), requestID), func(context.Context) error {
		failure := failures[call]
		call++
		return failure
	})
	_, _ = runtime.withRetry(context.Background(), func(context.Context) error { return clientError(llm.ClassOutput) })
	_, _ = runtime.withRetry(context.Background(), func(context.Context) error { return rateLimitWithRetryAfter(time.Minute) })
	raw := buf.Bytes()
	attempts := certifyModelLines(t, raw, eventspec.ModelAttemptStarted)
	if !anyModelLine(attempts, "request_id", requestID) || !anyModelLine(attempts, "request_id", "") {
		t.Errorf("attempt lines = %v, want one with the request id and one without", attempts)
	}
	decisions := certifyModelLines(t, raw, eventspec.ModelCallRetryDecision)
	for _, reason := range []string{retryAfterWait, retrySkipClass, retrySkipWaitOverBound} {
		if !anyModelLine(decisions, "reason", reason) {
			t.Errorf("retry decision lines = %v, want reason %s", decisions, reason)
		}
	}
}

// TestTheModelCallVocabulariesAreTheProducers requires each closed list a
// model call line carries to be the producer's own, in order.
func TestTheModelCallVocabulariesAreTheProducers(t *testing.T) {
	t.Parallel()
	kinds := []string{}
	for _, kind := range llm.Kinds() {
		kinds = append(kinds, string(kind))
	}
	classes := []string{""}
	for _, class := range []llm.ErrorClass{llm.ClassGeneric, llm.ClassAuth, llm.ClassModelNotFound, llm.ClassInvalidRequest, llm.ClassRateLimit,
		llm.ClassContextLength, llm.ClassServer, llm.ClassTimeout, llm.ClassTransport, llm.ClassOutput, llm.ClassBatchTimeout} {
		classes = append(classes, string(class))
	}
	cells := []struct {
		name               string
		declared, producer []string
	}{
		{"operation", eventspec.LLMOperationLogVocabulary(), LLMOperationVocabulary()},
		{"llm kind", eventspec.LLMKindLogVocabulary(), kinds},
		{"error class", eventspec.LLMErrorClassLogVocabulary(), classes},
		{"format path", eventspec.LLMFormatPathLogVocabulary(), []string{"", llm.FormatPathSchema, llm.FormatPathTool, llm.FormatPathObject}},
		{"cut stop reason", eventspec.LLMCutStopReasonLogVocabulary(), CutStopReasonVocabulary()},
		{"reply check reason", eventspec.ReplyCheckReasonLogVocabulary(), ReplyCheckReasonVocabulary()},
		{"retry decision reason", eventspec.ModelRetryDecisionReasonLogVocabulary(), RetryDecisionReasonVocabulary()},
		{"window pick field", eventspec.WindowPickFieldLogVocabulary(), WindowPickFieldVocabulary()},
	}
	for _, cell := range cells {
		if !slices.Equal(cell.declared, cell.producer) {
			t.Errorf("%s: declared %v, producer %v", cell.name, cell.declared, cell.producer)
		}
	}
	if eventspec.ModelReplyLoggedPathsMax != maxLoggedDroppedPaths {
		t.Errorf("logged paths bound: declared %d, producer %d", eventspec.ModelReplyLoggedPathsMax, maxLoggedDroppedPaths)
	}
}
