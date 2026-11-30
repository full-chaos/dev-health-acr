package eventspec

// The genkitruntime model call lines below were written before they were
// declared. None carries model text: a dropped property is named by a digest
// label, a schema violation by its schema path and rule, a reply by its size
// or digest. eventspec cannot import genkitruntime or the shared llm client,
// so each closed list here is checked against the producer's own vocabulary
// by a drift test in genkitruntime.

// LLMOperationLogVocabulary is the closed set of model call operations:
// genkitruntime.LLMOperationVocabulary.
func LLMOperationLogVocabulary() []string {
	return []string{"interpret", "synthesize", "phrase", "plan_reads"}
}

// LLMKindLogVocabulary is the closed set of shared client kinds: llm.Kinds.
func LLMKindLogVocabulary() []string {
	return []string{"anthropic", "gemini", "local", "openai", "qwen"}
}

// LLMErrorClassLogVocabulary is the closed set of shared client failure
// classes, and the empty string an error outside the client carries.
func LLMErrorClassLogVocabulary() []string {
	return []string{"", "generic", "auth", "model_not_found", "invalid_request", "rate_limit", "context_length", "server",
		"timeout", "transport", "output", "batch_timeout"}
}

// LLMFormatPathLogVocabulary is the closed set of answer format paths:
// the shared client's FormatPath values, and the empty string of a request
// with no format.
func LLMFormatPathLogVocabulary() []string {
	return []string{"", "schema", "tool", "object"}
}

// LLMCutStopReasonLogVocabulary is the closed set of stop reasons of a reply
// cut at its output cap: genkitruntime.CutStopReasonVocabulary.
func LLMCutStopReasonLogVocabulary() []string {
	return []string{"length", "max_output_tokens", "max_tokens"}
}

// ReplyCheckReasonLogVocabulary is the closed set of reasons a reply failed
// the output check: genkitruntime.ReplyCheckReasonVocabulary.
func ReplyCheckReasonLogVocabulary() []string {
	return []string{"empty", "not_json", "schema"}
}

// ModelRetryDecisionReasonLogVocabulary is the closed set of retry decision
// reasons: genkitruntime.RetryDecisionReasonVocabulary.
func ModelRetryDecisionReasonLogVocabulary() []string {
	return []string{"wait_then_retry", "client_retry_used", "attempt_budget_used", "class_not_retried", "wait_over_bound", "deadline_too_short"}
}

// WindowPickFieldLogVocabulary is the closed set of window pick fields an
// unknown pick is dropped from: genkitruntime.WindowPickFieldVocabulary.
func WindowPickFieldLogVocabulary() []string {
	return []string{"window_class", "window_confidence"}
}

// ModelReplyLoggedPathsMax is the most schema violations or dropped property
// paths one reply line names.
const ModelReplyLoggedPathsMax = 5

// ModelRefusalOutcome is the outcome the refusal line carries.
const ModelRefusalOutcome = "model_refusal"

const modelCallUnboundedReason = "one line per model call, so the count follows the draws, redraws, retries and ensemble samples a turn runs, which the request does not fix."

// modelCallEvent is the shape every model call line shares: it carries no org
// or request id, so its certify scope is the log it is read from.
func modelCallEvent(id, msg string, level Level, aggregation string, fields ...Field) Event {
	return Event{
		ID:                 id,
		Msg:                msg,
		Level:              level,
		Multiplicity:       MultiplicityZeroOrManyPerRequest,
		Attribution:        []string{},
		UnboundedReason:    modelCallUnboundedReason,
		BoundedAggregation: aggregation,
		Fields:             fields,
	}
}

var (
	operationField = Field{Key: "operation", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: LLMOperationLogVocabulary()}
	llmKindField   = Field{Key: "llm_kind", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: LLMKindLogVocabulary()}
)

// ModelReplySchemaFailed is the Info line of a reply that failed the output
// check: empty, not JSON, or JSON the schema refused.
var ModelReplySchemaFailed = modelCallEvent("genkitruntime.model_reply_schema_failed",
	"context fabric model reply failed the output schema", LevelInfo, "one line per reply the output check refused.",
	operationField,
	Field{Key: "reason", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: ReplyCheckReasonLogVocabulary()},
	Field{Key: "reply_bytes", Type: FieldInt, Presence: PresenceRequired},
	Field{Key: "violations", Type: FieldStringSlice, Presence: PresenceRequired, Nullable: true, MaxItems: ModelReplyLoggedPathsMax},
)

// ModelReplyToolInputLifted is the Info line of a reply whose tool input
// wrapper was lifted before the check.
var ModelReplyToolInputLifted = modelCallEvent("genkitruntime.model_reply_tool_input_lifted",
	"context fabric model reply had its tool input wrapper lifted", LevelInfo, "one line per checked reply that carried the wrapper.",
	operationField,
	Field{Key: "lifted_keys", Type: FieldInt, Presence: PresenceRequired},
	Field{Key: "reply_bytes", Type: FieldInt, Presence: PresenceRequired},
	Field{Key: "reply_digest", Type: FieldString, Presence: PresenceRequired, Pattern: "^[0-9a-f]{64}$", PatternExample: "0000000000000000000000000000000000000000000000000000000000000000"},
)

// ModelReplyUndeclaredDropped is the Info line of a synthesis reply whose
// undeclared properties were dropped before the check.
var ModelReplyUndeclaredDropped = modelCallEvent("genkitruntime.model_reply_undeclared_dropped",
	"context fabric model reply had undeclared properties dropped", LevelInfo, "one line per checked synthesis reply that carried an undeclared property.",
	Field{Key: "operation", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"synthesize"}},
	Field{Key: "dropped_paths", Type: FieldInt, Presence: PresenceRequired},
	Field{Key: "paths", Type: FieldStringSlice, Presence: PresenceRequired, MaxItems: ModelReplyLoggedPathsMax},
	Field{Key: "reply_bytes", Type: FieldInt, Presence: PresenceRequired},
)

var formatPathFields = []Field{
	operationField,
	llmKindField,
	{Key: "format_path", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: LLMFormatPathLogVocabulary()},
	{Key: "format_reason", Type: FieldString, Presence: PresenceRequired},
}

// ModelAnswerFormatPathDebug is the Debug line of how one answered call asked
// for its JSON.
var ModelAnswerFormatPathDebug = modelCallEvent("genkitruntime.model_answer_format_path_debug",
	"context fabric model answer format path", LevelDebug, "one line per answered call, at Debug.", formatPathFields...)

// ModelAnswerFormatPath is the Info line of the first answered call of each
// operation, client kind and format path in the process.
var ModelAnswerFormatPath = modelCallEvent("genkitruntime.model_answer_format_path",
	"context fabric model answer format path", LevelInfo, "once per process per operation, client kind, format path and reason.", formatPathFields...)

// ModelCallFailed is the Debug line of a call the shared client failed.
var ModelCallFailed = modelCallEvent("genkitruntime.model_call_failed",
	"context fabric model call failed", LevelDebug, "one line per failed call, at Debug.",
	operationField, llmKindField,
	Field{Key: "error_class", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: LLMErrorClassLogVocabulary()},
)

// ModelCallSeedDropped is the Debug line of an interpretation call sent
// without its seed to a client that refuses one.
var ModelCallSeedDropped = modelCallEvent("genkitruntime.model_call_seed_dropped",
	"context fabric model call sent without its seed", LevelDebug, "one line per seeded call to a client that refuses a seed, at Debug.",
	operationField, llmKindField,
)

// ModelReplyOutputCap is the Debug line of a reply cut at its output cap.
var ModelReplyOutputCap = modelCallEvent("genkitruntime.model_reply_output_cap",
	"context fabric model reply hit the output cap", LevelDebug, "one line per reply cut at its cap, at Debug.",
	operationField, llmKindField,
	Field{Key: "stop_reason", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: LLMCutStopReasonLogVocabulary()},
	Field{Key: "output_tokens", Type: FieldInt, Presence: PresenceRequired},
	Field{Key: "max_output_tokens", Type: FieldInt, Presence: PresenceRequired},
)

// ModelRefused is the Info line of a call the provider refused.
var ModelRefused = modelCallEvent("genkitruntime.model_refused",
	"context fabric model refused the request", LevelInfo, "one line per refused call.",
	operationField, llmKindField,
	Field{Key: "outcome", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{ModelRefusalOutcome}},
	Field{Key: "input_tokens", Type: FieldInt, Presence: PresenceRequired},
	Field{Key: "output_tokens", Type: FieldInt, Presence: PresenceRequired},
)

// LLMCall is the Info line of one answered call: counts and format path only.
// A cache count the provider did not report is left off the line.
var LLMCall = modelCallEvent("genkitruntime.llm_call",
	"llm.call", LevelInfo, "one line per answered call.",
	operationField, llmKindField,
	Field{Key: "model", Type: FieldString, Presence: PresenceRequired},
	Field{Key: "input_tokens", Type: FieldInt, Presence: PresenceRequired},
	Field{Key: "output_tokens", Type: FieldInt, Presence: PresenceRequired},
	Field{Key: "format_path", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: LLMFormatPathLogVocabulary()},
	Field{Key: "format_reason", Type: FieldString, Presence: PresenceRequired},
	Field{Key: "cache_creation_input_tokens", Type: FieldInt, Presence: PresenceConditional, Applicability: "written when the provider reported a cache creation count"},
	Field{Key: "cached_input_tokens", Type: FieldInt, Presence: PresenceConditional, Applicability: "written when the provider reported a cached input count"},
)

// ModelAttemptStarted is the Info line of one model attempt that passed its
// pre-call cancellation check. The request id is the context's, empty when it
// carries none.
var ModelAttemptStarted = Event{
	ID:                 "genkitruntime.model_attempt_started",
	Msg:                "context fabric model attempt started",
	Level:              LevelInfo,
	Multiplicity:       MultiplicityZeroOrManyPerRequest,
	Attribution:        []string{"request_id"},
	UnboundedReason:    modelCallUnboundedReason,
	BoundedAggregation: "one line per started attempt.",
	Fields: []Field{
		{Key: "request_id", Type: FieldString, Presence: PresenceRequired},
		{Key: "attempt", Type: FieldInt, Presence: PresenceRequired},
		{Key: "started_at", Type: FieldString, Presence: PresenceRequired},
	},
}

// ModelCallRetryDecision is the Info line of whether a failed attempt is
// retried, and why.
var ModelCallRetryDecision = modelCallEvent("genkitruntime.model_call_retry_decision",
	"context fabric model call retry decision", LevelInfo, "one line per failed attempt the retry loop decides on.",
	Field{Key: "error_class", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: LLMErrorClassLogVocabulary()},
	Field{Key: "attempt", Type: FieldInt, Presence: PresenceRequired},
	Field{Key: "wait_ms", Type: FieldInt, Presence: PresenceRequired},
	Field{Key: "retrying", Type: FieldBool, Presence: PresenceRequired},
	Field{Key: "reason", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: ModelRetryDecisionReasonLogVocabulary()},
)

// UnknownWindowPickDropped is the Info line of an interpretation reply whose
// unknown window pick was left out of what the schema judges. It names the
// fields only, never the value the model wrote.
var UnknownWindowPickDropped = modelCallEvent("genkitruntime.unknown_window_pick_dropped",
	"context fabric interpretation reply had an unknown window pick dropped before the schema check", LevelInfo,
	"one line per checked interpretation reply with an unknown pick.",
	Field{Key: "operation", Type: FieldString, Presence: PresenceRequired, ClosedVocabulary: []string{"interpret"}},
	Field{Key: "fields", Type: FieldStringSlice, Presence: PresenceRequired, MaxItems: len(WindowPickFieldLogVocabulary()), ClosedVocabulary: WindowPickFieldLogVocabulary()},
)
