// Package interpretprompt assembles the interpretation system prompt. It is
// pure text assembly with no model client, so any surface may serve the exact
// bytes the runtime sends.
package interpretprompt

import (
	"encoding/json"
	"fmt"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
)

// System returns the interpretation system message.
func System() string { return interpretationSystemPrompt }

// FactKindList returns the closed fact-kind set as the prompts quote it.
func FactKindList() string { return contextFabricFactKindList }

// The values below expose the prompt's own data tables so the runtime's tests
// read the same tables the prompt renders.
type ScopedMemberExample = scopedMemberExample

var (
	FlatFieldRows        = interpretationFlatFieldRows
	EmphasisWords        = interpretationEmphasisWords
	DimensionWords       = interpretationDimensionWords
	ScopedMemberExamples = interpretationScopedMemberExamples
	FactKindGlossary     = interpretationFactKindGlossary
)

const (
	// PromptVersion names the interpretation prompt text; bump it on every
	// change to what the model is told.
	//
	// v29 -> v30: the closed fact-kind set, the glossary and the word rules
	// name commitment, and "on track", "behind" and "at risk" list it.
	//
	// v31 -> v32: "system", "service" and "codebase" say repository.
	//
	// v32 -> v33: the commitment glossary line says the fact lists up to 25
	// dated issues, past due open ones first.
	//
	// v33 -> v34: an Anthropic turn sends a closed wire form of the output
	// schema (maps as key/value lists, every property required), so an
	// answer reused under v33 is never served for a differently shaped call.
	//
	// v34 -> v35: question_frame, its subject_expression and the expression
	// kind are required on the Anthropic wire, and the prompt says so, so a
	// follow-up frame never arrives without a kind.
	//
	// v35 -> v36 (CHAOS-12595): the prompt says what each window_class
	// means, so a status question about one handle can name state_snapshot.
	//
	// v36 -> v37 (CHAOS-12632): one pull request named inside its repository
	// keeps the repository's name as the subject term, never the number alone.
	//
	// v37 -> v38 (CHAOS-12632): the same rule names GitLab merge requests
	// ("merge request !N in X", "MR !N in X"), with a worked example.
	//
	// v38 -> v39 (CHAOS-13000): the metrics glossary line says a team's metrics
	// hold the window pull request cycle median, and a rule routes a team's cycle time
	// (and a team's or repository's PR cycle) to metrics; a project's cycle time, work
	// item cycle and lead time stay flow.
	//
	// v39 -> v40 (CHAOS-14818): the work glossary line says the work fact holds
	// a work item's created and last updated times beside its title; a creation
	// date is no longer an example of an attribute no kind holds.
	PromptVersion = "context-fabric-interpretation.v40"
	// OutputVersion names the model-output contract the prompt asks for.
	//
	// v10 -> v11: the fact_requirements kind enum names commitment.
	OutputVersion = "context-fabric-model-output.v12"
)

type interpretationInput struct {
	Question             string                              `json:"question"`
	Conversation         []contextfabric.ConversationTurn    `json:"conversation,omitempty"`
	SubjectHints         []contextfabric.SubjectHint         `json:"subject_hints,omitempty"`
	RequestedScope       contextfabric.RequestedScope        `json:"requested_scope,omitempty"`
	TimeContext          contextfabric.TimeContext           `json:"time_context"`
	PriorSubjectReceipts []contextfabric.BoundSubjectReceipt `json:"prior_subject_receipts,omitempty"`
}

// UserPayload returns the bounded JSON user message the interpret call sends
// for request.
func UserPayload(request contextfabric.InvestigationRequest, maxBytes int) ([]byte, error) {
	encoded, err := json.Marshal(interpretationInput{
		Question:             request.Question,
		Conversation:         request.Conversation,
		SubjectHints:         request.RequestedScope.SubjectHints,
		RequestedScope:       request.RequestedScope,
		TimeContext:          request.TimeContext,
		PriorSubjectReceipts: request.PriorSubjectReceipts,
	})
	if err != nil {
		return nil, fmt.Errorf("encode bounded model input: %w", err)
	}
	if len(encoded) > maxBytes {
		return nil, &contextfabric.ModelInputOverflow{Bytes: len(encoded), MaxBytes: maxBytes}
	}
	return encoded, nil
}
