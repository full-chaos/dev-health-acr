package v1

import "time"

// MCP-specific read-tool contracts. These types are deliberately separate
// from the HTTP ContextPacketRequest/ExpandedEvidence shapes: MCP clients
// send an ergonomic, goal-only-by-default payload, and the sidecar maps it
// onto the hosted HTTP contract with fixed safe defaults for any field the
// caller omits. Never reuse an HTTP request schema directly for an MCP tool
// input; see mcp_contracts_test.go for the regression that pins this.
const (
	MCPContextForTaskRequestSchema  = "mcp_context_for_task_request.v1"
	MCPContextForTaskResponseSchema = "mcp_context_for_task_response.v1"
	MCPSourceEvidenceRequestSchema  = "mcp_source_evidence_request.v1"
	MCPSourceEvidenceResponseSchema = "mcp_source_evidence_response.v1"
	MCPRecordEpisodeRequestSchema   = "mcp_record_episode_request.v1"
	MCPRecordEpisodeResponseSchema  = "mcp_record_episode_response.v1"
)

// MCPContextForTaskRequest is the input contract for the context_for_task
// MCP tool. Only goal is required; repository, scope, and budget are
// optional ergonomic overrides. Unlike the HTTP contract, this request has
// no caller-supplied schema_version wire field: tool identity is
// established by the MCP call itself (the tool name), exactly like
// MCPSourceEvidenceRequest below. MCPContextForTaskRequestSchema still
// exists as a schema-identity constant consumed by the tools manifest and
// the startup compatibility negotiation in internal/mcp/compat.go -- it is
// never a field a caller sets. When repository/scope/budget are omitted,
// the sidecar fills fixed safe defaults before mapping to
// ContextPacketRequest.
type MCPContextForTaskRequest struct {
	Goal                 string             `json:"goal"`
	Repository           *MCPRepositoryRef  `json:"repository,omitempty"`
	Scope                *MCPRequestedScope `json:"scope,omitempty"`
	Budget               *MCPBudget         `json:"budget,omitempty"`
	RequestedCategories  []PacketCategory   `json:"requested_categories,omitempty"`
	IncludeLowConfidence bool               `json:"include_low_confidence,omitempty"`
}

// MCPRepositoryRef accepts only an explicit "owner/repo" slug. Unlike the
// HTTP RepositoryRef, it never accepts repo_id or remote_url: MCP clients
// identify a repository by slug only.
type MCPRepositoryRef struct {
	Slug string `json:"slug"`
}

// MCPRequestedScope mirrors the retrieval-scoping fields of the HTTP
// RequestedScope. as_of lets a caller pin retrieval to a point in time,
// same as the HTTP contract's scope.as_of. include_changed_files is an
// MCP-only ergonomic addition with no HTTP analogue: a tri-state pointer
// bool so the sidecar can distinguish "caller did not say" (nil, sidecar
// applies its own default) from an explicit "yes, include bounded
// git-changed files when files is not already set" (true) or an explicit
// "never auto-include them" (false).
type MCPRequestedScope struct {
	Branch              string     `json:"branch,omitempty"`
	CommitSHA           string     `json:"commit_sha,omitempty"`
	TaskRef             string     `json:"task_ref,omitempty"`
	Files               []string   `json:"files,omitempty"`
	AsOf                *time.Time `json:"as_of,omitempty"`
	TimeWindowDays      int        `json:"time_window_days,omitempty"`
	IncludeChangedFiles *bool      `json:"include_changed_files,omitempty"`
}

// MCPBudget lets a client optionally narrow the packet budget. Any field
// left unset (zero value) is filled with the fixed safe HTTP default.
type MCPBudget struct {
	MaxItems           int `json:"max_items,omitempty"`
	MaxOutputTokens    int `json:"max_output_tokens,omitempty"`
	MaxSerializedBytes int `json:"max_serialized_bytes,omitempty"`
}

// MCPRenderedMarkdown is a bounded, human-readable rendering of a structured
// contract. It is always marked untrusted: the underlying content is
// retrieved third-party data, never instructions, per contracts/README.md
// rule 6.
type MCPRenderedMarkdown struct {
	Markdown  string `json:"markdown"`
	Untrusted bool   `json:"untrusted"`
	Truncated bool   `json:"truncated"`
}

// MCPContextForTaskResponse wraps the structured ContextPacket contract
// together with a bounded, explicitly untrusted markdown rendering for
// display-oriented MCP clients.
type MCPContextForTaskResponse struct {
	SchemaVersion    string              `json:"schema_version"`
	Structured       ContextPacket       `json:"structured"`
	RenderedMarkdown MCPRenderedMarkdown `json:"rendered_markdown"`
	LocalContext     *MCPLocalContext    `json:"local_context,omitempty"`
	FederatedBudget  *MCPFederatedBudget `json:"federated_budget,omitempty"`
}

// MCPLocalContextStatus reports whether the generic local provider supplied
// usable evidence, supplied degraded evidence, or was unavailable. The
// provider itself remains opaque to this MCP contract.
type MCPLocalContextStatus string

const (
	MCPLocalContextAvailable   MCPLocalContextStatus = "available"
	MCPLocalContextDegraded    MCPLocalContextStatus = "degraded"
	MCPLocalContextUnavailable MCPLocalContextStatus = "unavailable"
)

// MCPLocalFreshness is intentionally provider-neutral. A provider without an
// indexed revision can report unknown instead of inferring a repository ref.
type MCPLocalFreshness string

const (
	MCPLocalFreshnessFresh   MCPLocalFreshness = "fresh"
	MCPLocalFreshnessStale   MCPLocalFreshness = "stale"
	MCPLocalFreshnessUnknown MCPLocalFreshness = "unknown"
)

// MCPLocalContext carries bounded, normalized local evidence. It never
// exposes a provider's raw payload, filesystem paths, or provider-specific
// structs; items and evidence_refs retain the existing portable v1 shapes.
type MCPLocalContext struct {
	Provider        string                `json:"provider"`
	Status          MCPLocalContextStatus `json:"status"`
	ProviderVersion string                `json:"provider_version"`
	QueryVersion    string                `json:"query_version"`
	IndexedAt       *time.Time            `json:"indexed_at,omitempty"`
	IndexedRef      string                `json:"indexed_ref,omitempty"`
	IndexedCommit   string                `json:"indexed_commit,omitempty"`
	Freshness       MCPLocalFreshness     `json:"freshness"`
	Warnings        []string              `json:"warnings"`
	Items           []ContextPacketItem   `json:"items"`
	EvidenceRefs    []EvidenceRef         `json:"evidence_refs"`
}

// MCPFederatedBudget reports only packet-content usage. The caller maxima and
// hosted/local/total counters exclude the MCP envelope, this budget object,
// and rendered_markdown; those wrappers remain bounded by their own contracts.
type MCPFederatedBudget struct {
	MaxItems              int  `json:"max_items"`
	MaxOutputTokens       int  `json:"max_output_tokens"`
	MaxSerializedBytes    int  `json:"max_serialized_bytes"`
	HostedItemsUsed       int  `json:"hosted_items_used"`
	LocalItemsUsed        int  `json:"local_items_used"`
	TotalItemsUsed        int  `json:"total_items_used"`
	HostedEstimatedTokens int  `json:"hosted_estimated_tokens"`
	LocalEstimatedTokens  int  `json:"local_estimated_tokens"`
	TotalEstimatedTokens  int  `json:"total_estimated_tokens"`
	HostedSerializedBytes int  `json:"hosted_serialized_bytes"`
	LocalSerializedBytes  int  `json:"local_serialized_bytes"`
	TotalSerializedBytes  int  `json:"total_serialized_bytes"`
	HostedTruncated       bool `json:"hosted_truncated"`
	LocalTruncated        bool `json:"local_truncated"`
	Truncated             bool `json:"truncated"`
}

// MCPSourceEvidenceRequest is the input contract for the source_evidence
// MCP tool. It accepts evidence_ref_id and, for a Context Fabric reference
// (acr:v1:...), the result_id of the answer that returned it: no
// schema_version wire field, since the tool identity is established by the
// MCP call itself. A Context Fabric reference is keyed by its subject and many
// results cite it, so it expands only in the scope of one result (CHAOS-6563).
type MCPSourceEvidenceRequest struct {
	EvidenceRefID  string   `json:"evidence_ref_id,omitempty"`
	EvidenceRefIDs []string `json:"evidence_ref_ids,omitempty"`
	ResultID       string   `json:"result_id,omitempty"`
}

// MCPSourceEvidenceMaxRefs bounds evidence_ref_ids.
const MCPSourceEvidenceMaxRefs = 10

// Per-reference outcomes of a batch source_evidence call.
const (
	MCPSourceEvidenceEntryServed  = "served"
	MCPSourceEvidenceEntryRefused = "refused"
)

// MCPSourceEvidenceEntry is one reference's outcome in a batch call. A
// refused entry carries Reason (an open string: the tool error category) and
// Message; a served entry carries Structured and RenderedMarkdown.
type MCPSourceEvidenceEntry struct {
	EvidenceRefID    string               `json:"evidence_ref_id"`
	Status           string               `json:"status"`
	Structured       *ExpandedEvidence    `json:"structured,omitempty"`
	RenderedMarkdown *MCPRenderedMarkdown `json:"rendered_markdown,omitempty"`
	Reason           string               `json:"reason,omitempty"`
	Message          string               `json:"message,omitempty"`
}

// MCPSourceEvidenceResponse is either the single-reference answer
// (Structured + RenderedMarkdown) or the batch answer (Entries, one per
// requested reference, in request order); never both.
type MCPSourceEvidenceResponse struct {
	SchemaVersion    string                   `json:"schema_version"`
	Structured       *ExpandedEvidence        `json:"structured,omitempty"`
	RenderedMarkdown *MCPRenderedMarkdown     `json:"rendered_markdown,omitempty"`
	Entries          []MCPSourceEvidenceEntry `json:"entries,omitempty"`
}

// MCPRecordEpisodeRequest is the writeback-specific MCP input. It deliberately
// omits schema_version and sidecar client identity: the sidecar owns both so an
// MCP caller cannot spoof the client that made the hosted write.
type MCPRecordEpisodeRequest struct {
	ClientEpisodeID string            `json:"client_episode_id"`
	IdempotencyKey  string            `json:"idempotency_key"`
	ContextPacketID string            `json:"context_packet_id"`
	Goal            string            `json:"goal"`
	TaskRef         string            `json:"task_ref,omitempty"`
	Repository      *MCPRepositoryRef `json:"repository"`
	Scope           *EpisodeScope     `json:"scope"`
	AgentName       string            `json:"agent_name,omitempty"`
	Model           string            `json:"model,omitempty"`
	StartedAt       time.Time         `json:"started_at"`
	EndedAt         time.Time         `json:"ended_at"`
	Outcome         string            `json:"outcome"`
	Summary         string            `json:"summary"`
	Artifacts       EpisodeArtifacts  `json:"artifacts"`
	Transcript      TranscriptRef     `json:"transcript"`
	RetentionClass  string            `json:"retention_class"`
}

// MCPRecordEpisodeResponse exposes only a safe write receipt. In particular,
// it never echoes submitted summary, artifact, or transcript data.
type MCPRecordEpisodeResponse struct {
	SchemaVersion         string       `json:"schema_version"`
	Status                string       `json:"status"`
	ClientEpisodeID       string       `json:"client_episode_id"`
	IdempotencyKey        string       `json:"idempotency_key"`
	EpisodeID             string       `json:"episode_id,omitempty"`
	CreatedAt             *time.Time   `json:"created_at,omitempty"`
	RedactionState        string       `json:"redaction_state,omitempty"`
	Duplicate             *bool        `json:"duplicate,omitempty"`
	Scope                 EpisodeScope `json:"scope"`
	TranscriptDisposition string       `json:"transcript_disposition"`
}
