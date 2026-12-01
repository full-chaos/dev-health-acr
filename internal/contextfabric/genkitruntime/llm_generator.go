package genkitruntime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	contractsv1 "github.com/full-chaos/dev-health-acr/internal/contracts/v1"
	"github.com/full-chaos/dev-health-go/llm"
	"github.com/xeipuuv/gojsonschema"
)

// DefaultMaxOutputTokens is the output cap a model call asks for where the
// client sends one (the Anthropic Messages API requires a cap). The Chat
// Completions clients are built to send none, as the Genkit transport did.
const DefaultMaxOutputTokens = 32768

// outputFormatName is the json_schema name the Genkit OpenAI-compatible
// plugin always sent; kept so the wire request does not change.
const outputFormatName = "output"

// loggedFormatPaths remembers which operation/kind/path/reason was already
// logged at Info in this process.
var loggedFormatPaths sync.Map

// cutStopReasons are the stop reasons each client reports for a reply cut at
// its output cap (Chat Completions, Messages, Responses).
var cutStopReasons = map[string]bool{"length": true, "max_tokens": true, "max_output_tokens": true}

// CutStopReasonVocabulary returns every stop reason the output cap line can
// carry, sorted.
func CutStopReasonVocabulary() []string {
	return slices.Sorted(maps.Keys(cutStopReasons))
}

// The operations the shared-client generator calls a model for.
const (
	llmOperationInterpret  = "interpret"
	llmOperationSynthesize = "synthesize"
	llmOperationPhrase     = "phrase"
	llmOperationPlanReads  = "plan_reads"
)

// LLMOperationVocabulary returns every operation a model call line carries.
func LLMOperationVocabulary() []string {
	return []string{llmOperationInterpret, llmOperationSynthesize, llmOperationPhrase, llmOperationPlanReads}
}

// Why check rejected a reply.
const (
	replyCheckEmpty   = "empty"
	replyCheckNotJSON = "not_json"
	replyCheckSchema  = "schema"
)

// ReplyCheckReasonVocabulary returns every reason the output schema line
// carries.
func ReplyCheckReasonVocabulary() []string {
	return []string{replyCheckEmpty, replyCheckNotJSON, replyCheckSchema}
}

// errOutputSchemaMismatch is the shared-client path's twin of Genkit's own
// schema-mismatch error: a reply that is not JSON, or JSON that fails the
// output schema. classifyModelError maps it to ErrModelOutput, as it maps
// Genkit's.
var errOutputSchemaMismatch = errors.New(genkitSchemaMismatchPrefix)

// outputMismatch is errOutputSchemaMismatch with the stage that failed:
// "empty", "not_json", "schema" or "decode".
type outputMismatch struct{ stage string }

func (m *outputMismatch) Error() string        { return genkitSchemaMismatchPrefix + ": " + m.stage }
func (m *outputMismatch) Is(target error) bool { return target == errOutputSchemaMismatch }

// schemaRejectionReason names the rule a draw broke when it was refused before
// the validator ran. It never returns Unclassified.
func schemaRejectionReason(cause error) contextfabric.InterpretationRejectionReason {
	var mismatch *outputMismatch
	if errors.As(cause, &mismatch) {
		switch mismatch.stage {
		case "empty", "not_json":
			return contractsv1.ContextFabricInterpretationRejectionOutputNotJSON
		case "decode":
			return contractsv1.ContextFabricInterpretationRejectionOutputDecodeFailed
		}
	}
	return contractsv1.ContextFabricInterpretationRejectionOutputSchemaViolation
}

// errModelRefusal marks a reply the provider refused: llm.Result.Refused (the
// OpenAI and compatible clients) or, where a client sets no flag, the
// "refusal" stop reason (Anthropic). It is the
// terminal outcome of its draw: the provider billed the input, and another
// draw of the same input would only be billed again.
var errModelRefusal = errors.New("model refused the request")

const llmRefusalStopReason = "refusal"

const (
	llmRefusedMessage     = "context fabric model refused the request"
	llmCallFailedMessage  = "context fabric model call failed"
	llmReplyCutMessage    = "context fabric model reply hit the output cap"
	llmFormatPathMessage  = "context fabric model answer format path"
	llmSeedDroppedMessage = "context fabric model call sent without its seed"
	llmCallMessage        = "llm.call"
	llmDrawRejectedReason = "context fabric model reply failed the output schema"
)

// outputSchema is one output type's JSON Schema: the map sent as the strict
// response format, and the same document compiled for the local check Genkit
// ran after every call.
type outputSchema struct {
	wire map[string]any
	// strict is wire in the closed form Anthropic structured outputs accept;
	// a reply that follows it is restored to wire's shape before the check.
	strict map[string]any
	// closed is whether an Anthropic call sends strict. The synthesis schema
	// stays open: its closed form is over Anthropic's compiled-grammar cap
	// (HTTP 400, no fallback), so that operation uses the tool path the
	// client picks for the open schema, decided here before any call.
	closed   bool
	compiled *gojsonschema.Schema
	// instructions is Genkit's own JSON format instruction for this schema
	// (ai/format_json.go), which Genkit appended to the system message.
	instructions string
}

// anthropicWire is the schema an Anthropic call sends.
func (s outputSchema) anthropicWire() map[string]any {
	if s.closed {
		return s.strict
	}
	return s.wire
}

// OutputFormatInstructions is the text a Chat Completions call appends to the
// system message in place of a schema on the wire; schemaJSON is compact or
// indented JSON of the same schema map, and the text is identical for both.
func OutputFormatInstructions(schemaJSON []byte) string {
	var compact bytes.Buffer
	if err := json.Compact(&compact, schemaJSON); err != nil {
		compact.Reset()
		compact.Write(schemaJSON)
	}
	return fmt.Sprintf("Output should be in JSON format and conform to the following schema:\n\n```%s```", compact.String())
}

func newOutputSchema(value any, closed bool) (outputSchema, error) {
	wire := inferSchemaMap(value)
	raw, err := json.Marshal(wire)
	if err != nil {
		return outputSchema{}, fmt.Errorf("encode output schema: %w", err)
	}
	compiled, err := gojsonschema.NewSchema(gojsonschema.NewBytesLoader(raw))
	if err != nil {
		return outputSchema{}, fmt.Errorf("compile output schema: %w", err)
	}
	instructions := OutputFormatInstructions(raw)
	strict := strictWire(wire)
	if _, interpretation := value.(interpretationOutput); interpretation {
		strict = strictWire(requireFrameDiscriminator(wire))
	}
	return outputSchema{wire: wire, strict: strict, closed: closed, compiled: compiled, instructions: instructions}, nil
}

// LLMClients maps each model a runtime calls (Config.Model, and
// Config.PhrasingModel when it differs) to its shared-package client.
type LLMClients map[string]llm.Provider

type llmGenerator struct {
	clients         LLMClients
	interpretation  outputSchema
	synthesis       outputSchema
	phrasing        outputSchema
	planReads       outputSchema
	maxOutputTokens int
	promptCache     bool
	logger          *slog.Logger
}

// NewWithLLM builds a Runtime whose model calls go through the shared
// dev-health-go llm clients instead of a Genkit instance. config.Genkit is
// not used; ModelRef and PhrasingModelRef must be left empty (they default to
// the bare model ids, which are the clients' keys).
func NewWithLLM(config Config, clients LLMClients) (*Runtime, error) {
	if len(clients) == 0 {
		return nil, errors.New("llm clients are required")
	}
	for model, client := range clients {
		if client == nil {
			return nil, fmt.Errorf("llm client for model %q is nil", model)
		}
		if client.Model() != model {
			return nil, fmt.Errorf("llm client keyed %q calls model %q", model, client.Model())
		}
	}
	gen := llmGenerator{clients: clients, maxOutputTokens: config.MaxOutputTokens, promptCache: config.PromptCache, logger: config.Logger}
	if gen.maxOutputTokens == 0 {
		gen.maxOutputTokens = DefaultMaxOutputTokens
	}
	if gen.logger == nil {
		gen.logger = slog.Default()
	}
	var err error
	if gen.interpretation, err = newOutputSchema(interpretationOutput{}, true); err != nil {
		return nil, err
	}
	if gen.synthesis, err = newOutputSchema(synthesisOutput{}, false); err != nil {
		return nil, err
	}
	if gen.phrasing, err = newOutputSchema(phrasingOutput{}, true); err != nil {
		return nil, err
	}
	if gen.planReads, err = newOutputSchema(planReadsOutput{}, true); err != nil {
		return nil, err
	}
	runtime, err := newWithGenerator(config, gen)
	if err != nil {
		return nil, err
	}
	for _, model := range []string{runtime.config.ModelRef, runtime.config.PhrasingModelRef, runtime.config.PlanReadsModelRef} {
		if _, ok := clients[model]; !ok {
			return nil, fmt.Errorf("no llm client for model %q", model)
		}
	}
	return runtime, nil
}

// seedAccepted reports whether the shared client of kind sends a seed: the
// Chat Completions client does for local and Qwen; the Anthropic and Gemini
// clients refuse one before any call.
func seedAccepted(kind llm.Kind) bool {
	return kind == llm.KindLocal || kind == llm.KindQwen
}

// seedOf reads the decoding seed out of generationRequest.Config, which
// carries it in the shape chaos4631InterpretDecodingConfig builds.
func seedOf(config any) *int64 {
	values, ok := config.(map[string]any)
	if !ok {
		return nil
	}
	seed, ok := values["seed"].(int64)
	if !ok {
		return nil
	}
	return &seed
}

// complete runs one call and returns the reply text the output check reads:
// the compact JSON, or, when the shared client's JSON gate refused the reply,
// the reply as written (Genkit's own check unwraps a fenced reply, so the
// same recovery has to see it).
func (g llmGenerator) complete(ctx context.Context, operation string, request generationRequest, schema outputSchema) (string, contextfabric.ModelUsage, error) {
	client, ok := g.clients[request.Model]
	if !ok {
		return "", contextfabric.ModelUsage{}, fmt.Errorf("%w: no client for the requested model", contextfabric.ErrModelUnavailable)
	}
	seed := seedOf(request.Config)
	if seed != nil && !seedAccepted(client.Kind()) {
		// The client would refuse the whole call; the interpretation runs
		// unseeded instead, as it would on a provider that ignores seed.
		g.logger.DebugContext(ctx, llmSeedDroppedMessage, "operation", contextfabric.SanitizeLogAttr(operation),
			"llm_kind", contextfabric.SanitizeLogAttr(string(client.Kind())))
		seed = nil
	}
	if seed != nil && client.Kind() == llm.KindQwen {
		// DashScope takes a seed in [0, 2^31) and Workers AI's Qwen models
		// cap it too; folding keeps it derived from the question and the
		// sample, so the ensemble's samples still draw distinct seeds.
		folded := *seed % (1 << 31)
		seed = &folded
	}
	call := llm.Request{Prompt: request.Prompt, MaxOutputTokens: g.maxOutputTokens, Seed: seed}
	if client.Kind() == llm.KindAnthropic {
		// Anthropic: the schema itself, as structured outputs or one tool
		// call, picked by the client before the call.
		call.System = request.System
		call.Format = &llm.JSONFormat{Name: outputFormatName, Schema: schema.anthropicWire()}
		if g.promptCache && cachesSystemPrompt(operation) {
			call.Cache = llm.CacheSystem
		}
	} else {
		// Chat Completions: the request Genkit sent, byte for byte. No schema
		// on the wire (a JSON object answer) and the schema as text at the
		// end of the system message: acr's output schemas use keywords
		// OpenAI's strict mode refuses.
		call.System = request.System + schema.instructions
		call.Format = &llm.JSONFormat{Type: llm.FormatTypeJSONObject}
	}
	result, err := client.Complete(ctx, call)
	if err != nil {
		class, _ := llm.ClassOf(err)
		g.logger.DebugContext(ctx, llmCallFailedMessage, "operation", contextfabric.SanitizeLogAttr(operation),
			"llm_kind", contextfabric.SanitizeLogAttr(string(client.Kind())), "error_class", contextfabric.SanitizeLogAttr(string(class)))
		return "", contextfabric.ModelUsage{}, err
	}
	formatArgs := []any{"operation", contextfabric.SanitizeLogAttr(operation),
		"llm_kind", contextfabric.SanitizeLogAttr(string(client.Kind())), "format_path", contextfabric.SanitizeLogAttr(result.FormatPath),
		"format_reason", contextfabric.SanitizeLogAttr(result.FormatReason)}
	g.logger.DebugContext(ctx, llmFormatPathMessage, formatArgs...)
	if _, seen := loggedFormatPaths.LoadOrStore(operation+"\x00"+string(client.Kind())+"\x00"+result.FormatPath+"\x00"+result.FormatReason, true); !seen {
		// Once per process per operation and mode: which mode each
		// provider and schema actually uses is visible at the default level.
		g.logger.InfoContext(ctx, llmFormatPathMessage, formatArgs...)
	}
	if cutStopReasons[result.StopReason] {
		outputTokens := 0
		if result.Usage.OutputTokens != nil {
			outputTokens = *result.Usage.OutputTokens
		}
		g.logger.DebugContext(ctx, llmReplyCutMessage, "operation", contextfabric.SanitizeLogAttr(operation),
			"llm_kind", contextfabric.SanitizeLogAttr(string(client.Kind())), "stop_reason", contextfabric.SanitizeLogAttr(result.StopReason),
			"output_tokens", outputTokens, "max_output_tokens", g.maxOutputTokens)
	}
	usage := llmUsage(result.Usage)
	g.logCall(ctx, operation, client, result)
	if result.Refused || result.StopReason == llmRefusalStopReason {
		g.logger.InfoContext(ctx, llmRefusedMessage, "operation", contextfabric.SanitizeLogAttr(operation),
			"llm_kind", contextfabric.SanitizeLogAttr(string(client.Kind())), "outcome", "model_refusal",
			"input_tokens", usage.InputTokens, "output_tokens", usage.OutputTokens)
		return "", usage, errModelRefusal
	}
	reply := result.Text
	if reply == "" {
		reply = result.Unparsed
	}
	if client.Kind() == llm.KindAnthropic && schema.closed {
		reply = restoreStrictReply(schema.wire, reply)
	}
	return reply, usage, nil
}

// cachesSystemPrompt is whether an operation's system prompt is a large
// constant worth caching. The phrase prompt is below every model's minimum.
func cachesSystemPrompt(operation string) bool {
	return operation == "interpret" || operation == "synthesize"
}

// logCall writes the one Info line of an answered model call: counts and
// format path only, never prompt or reply text. A cache count the provider did
// not report is left off the line.
func (g llmGenerator) logCall(ctx context.Context, operation string, client llm.Provider, result llm.Result) {
	count := func(value *int) int {
		if value == nil {
			return 0
		}
		return *value
	}
	args := []any{"operation", contextfabric.SanitizeLogAttr(operation),
		"llm_kind", contextfabric.SanitizeLogAttr(string(client.Kind())),
		"model", contextfabric.SanitizeLogAttr(client.Model()),
		"input_tokens", count(result.Usage.InputTokens), "output_tokens", count(result.Usage.OutputTokens),
		"format_path", contextfabric.SanitizeLogAttr(result.FormatPath),
		"format_reason", contextfabric.SanitizeLogAttr(result.FormatReason)}
	if result.Usage.CacheCreationInputTokens != nil {
		args = append(args, "cache_creation_input_tokens", *result.Usage.CacheCreationInputTokens)
	}
	if result.Usage.CachedInputTokens != nil {
		args = append(args, "cached_input_tokens", *result.Usage.CachedInputTokens)
	}
	g.logger.InfoContext(ctx, llmCallMessage, args...)
}

func llmUsage(usage llm.Usage) contextfabric.ModelUsage {
	var out contextfabric.ModelUsage
	if usage.InputTokens != nil {
		out.InputTokens = *usage.InputTokens
	}
	if usage.OutputTokens != nil {
		out.OutputTokens = *usage.OutputTokens
	}
	out.TotalTokens = out.InputTokens + out.OutputTokens
	return out
}

// check is Genkit's ParseMessage for a schema-bound call: unwrap a fenced
// reply, require JSON, validate it against the output schema. For an
// interpretation, an unknown window pick is left out of what the schema
// judges and kept in the reply returned (withoutUnknownWindowPicks).
func (g llmGenerator) check(ctx context.Context, operation, text string, schema outputSchema) (string, error) {
	candidate := extractGenkitJSON(text)
	reason := ""
	var violations []string
	switch {
	case candidate == "":
		reason = replyCheckEmpty
	case !json.Valid([]byte(candidate)):
		reason = replyCheckNotJSON
	default:
		var lifted int
		if candidate, lifted = liftToolInputWrapper(candidate, schema.wire); lifted > 0 {
			g.logger.InfoContext(ctx, llmToolInputLiftedMessage, "operation", contextfabric.SanitizeLogAttr(operation),
				"lifted_keys", lifted, "reply_bytes", len(text), "reply_digest", contextfabric.SanitizeLogAttr(contextfabric.DigestModelValue([]byte(text))))
		}
		if operation == "synthesize" {
			var dropped []string
			if candidate, dropped = dropUndeclaredProperties(candidate, schema.wire); len(dropped) > 0 {
				g.logger.InfoContext(ctx, llmUndeclaredDroppedMessage, "operation", contextfabric.SanitizeLogAttr(operation),
					"dropped_paths", len(dropped), "paths", contextfabric.SanitizeLogStrings(dropped[:min(len(dropped), maxLoggedDroppedPaths)]),
					"reply_bytes", len(text))
			}
		}
		// An unknown window pick is checked out of the copy the schema reads
		// only; the reply returned keeps it for the sanitizer (CHAOS-12617).
		checked := candidate
		if operation == "interpret" {
			var dropped []string
			if checked, dropped = withoutUnknownWindowPicks(candidate, schema.wire); len(dropped) > 0 {
				logUnknownWindowPicksDropped(ctx, g.logger, operation, dropped)
			}
		}
		result, err := schema.compiled.Validate(gojsonschema.NewStringLoader(checked))
		if err != nil {
			reason = replyCheckNotJSON
		} else if !result.Valid() {
			reason = replyCheckSchema
			violations = schemaViolations(result, schema.wire)
		}
	}
	if reason == "" {
		return candidate, nil
	}
	g.logger.InfoContext(ctx, llmDrawRejectedReason, "operation", contextfabric.SanitizeLogAttr(operation),
		"reason", contextfabric.SanitizeLogAttr(reason), "reply_bytes", len(text),
		"violations", contextfabric.SanitizeLogStrings(violations))
	return candidate, &outputMismatch{stage: reason}
}

// schemaViolations names where a reply broke the output schema: the JSON
// path and the rule only, never a value, at most five. A path segment the
// schema does not name (a key under an open map) is the model's own text and
// is logged as violationKeyClass.
func schemaViolations(result *gojsonschema.Result, schema map[string]any) []string {
	var out []string
	for _, violation := range result.Errors() {
		if len(out) == 5 {
			break
		}
		out = append(out, violationPath(violation.Field(), schema)+":"+violation.Type())
	}
	return out
}

// violationKeyClass stands in for a path segment the schema does not name.
const violationKeyClass = "unrecognised"

// violationPath keeps each segment of a violation path the schema names (a
// declared property or an array position) and writes violationKeyClass for
// any other; past a segment the schema cannot follow, every segment is the
// class.
func violationPath(field string, schema map[string]any) string {
	if field == "" || field == "(root)" {
		return field
	}
	segments := strings.Split(field, ".")
	node := schema
	for i, segment := range segments {
		if node == nil {
			segments[i] = violationKeyClass
			continue
		}
		properties, _ := node["properties"].(map[string]any)
		if child, declared := properties[segment].(map[string]any); declared {
			node = child
			continue
		}
		if items, ok := node["items"].(map[string]any); ok && isArrayIndex(segment) {
			node = items
			continue
		}
		segments[i] = violationKeyClass
		node, _ = node["additionalProperties"].(map[string]any)
	}
	return strings.Join(segments, ".")
}

func isArrayIndex(segment string) bool {
	if segment == "" {
		return false
	}
	for _, r := range segment {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func (g llmGenerator) Interpret(ctx context.Context, request generationRequest) (interpretationOutput, contextfabric.ModelUsage, error) {
	text, usage, err := g.complete(ctx, llmOperationInterpret, request, g.interpretation)
	if err != nil {
		return interpretationOutput{}, usage, err
	}
	candidate, checkErr := g.check(ctx, "interpret", text, g.interpretation)
	var output interpretationOutput
	decodeErr := json.Unmarshal([]byte(candidate), &output)
	if checkErr != nil {
		rejection := &decodeRejection{cause: checkErr}
		if decodeErr == nil {
			rejection.output, rejection.parsed = output, true
		}
		return rejection.output, usage, rejection
	}
	if decodeErr != nil {
		return interpretationOutput{}, usage, &decodeRejection{cause: &outputMismatch{stage: "decode"}}
	}
	return output, usage, nil
}

func (g llmGenerator) Synthesize(ctx context.Context, request generationRequest) (synthesisOutput, contextfabric.ModelUsage, error) {
	text, usage, err := g.complete(ctx, llmOperationSynthesize, request, g.synthesis)
	if err != nil {
		return synthesisOutput{}, usage, err
	}
	candidate, checkErr := g.check(ctx, "synthesize", text, g.synthesis)
	var output synthesisOutput
	decodeErr := json.Unmarshal([]byte(candidate), &output)
	if checkErr == nil && decodeErr != nil {
		checkErr = &outputMismatch{stage: "decode"}
	}
	if checkErr != nil {
		rejection := &decodeSynthesisRejection{cause: classifyModelError(checkErr), digest: contextfabric.DigestModelValue([]byte(text))}
		var mismatch *outputMismatch
		if errors.As(checkErr, &mismatch) {
			rejection.schemaStage = mismatch.stage
		}
		if decodeErr == nil {
			rejection.output, rejection.parsed = output, true
		}
		return rejection.output, usage, rejection
	}
	return output, usage, nil
}

func (g llmGenerator) Phrase(ctx context.Context, request generationRequest) (phrasingOutput, contextfabric.ModelUsage, error) {
	text, usage, err := g.complete(ctx, llmOperationPhrase, request, g.phrasing)
	if err != nil {
		return phrasingOutput{}, usage, err
	}
	candidate, checkErr := g.check(ctx, "phrase", text, g.phrasing)
	if checkErr != nil {
		return phrasingOutput{}, usage, checkErr
	}
	var output phrasingOutput
	if err := json.Unmarshal([]byte(candidate), &output); err != nil {
		return phrasingOutput{}, usage, &outputMismatch{stage: "decode"}
	}
	return output, usage, nil
}

func (g llmGenerator) PlanReads(ctx context.Context, request generationRequest) (planReadsOutput, contextfabric.ModelUsage, error) {
	text, usage, err := g.complete(ctx, llmOperationPlanReads, request, g.planReads)
	if err != nil {
		return planReadsOutput{}, usage, err
	}
	candidate, checkErr := g.check(ctx, "plan_reads", text, g.planReads)
	if checkErr != nil {
		return planReadsOutput{}, usage, checkErr
	}
	var output planReadsOutput
	if err := json.Unmarshal([]byte(candidate), &output); err != nil {
		return planReadsOutput{}, usage, &outputMismatch{stage: "decode"}
	}
	return output, usage, nil
}

// classifyLLMError maps the shared client's errors to the model runtime
// sentinels the way the Genkit transport's were mapped: an HTTP 429 is rate
// limited whatever its body says (the client's class calls an
// insufficient_quota 429 auth), and every other response status is
// unavailable. Only the class and status reach the message: the client's
// errors are already sanitized, and none of its text is forwarded.
func classifyLLMError(err error) (error, bool) {
	var typed *llm.Error
	if !errors.As(err, &typed) {
		return nil, false
	}
	class, ok := llm.ClassOf(err)
	if !ok {
		return nil, false
	}
	if status := typed.StatusCode(); status == http.StatusTooManyRequests {
		return fmt.Errorf("%w: provider status %d", contextfabric.ErrModelRateLimited, status), true
	}
	switch class {
	case llm.ClassRateLimit:
		return fmt.Errorf("%w: provider class %s", contextfabric.ErrModelRateLimited, class), true
	case llm.ClassOutput:
		return fmt.Errorf("%w: provider class %s", contextfabric.ErrModelOutput, class), true
	default:
		return fmt.Errorf("%w: provider class %s", contextfabric.ErrModelUnavailable, class), true
	}
}
