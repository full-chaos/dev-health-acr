package genkitruntime

import (
	"context"
	"testing"
	"time"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	"github.com/full-chaos/dev-health-acr/internal/storage"
)

type exampleModelRuntime struct {
	interpreted contextfabric.InterpretedQuestion
	receipt     contextfabric.ModelExecutionReceipt
}

func (f exampleModelRuntime) InterpretQuestion(context.Context, storage.Principal, contextfabric.InvestigationRequest) (contextfabric.InterpretedQuestion, contextfabric.ModelExecutionReceipt, error) {
	return f.interpreted, f.receipt, nil
}

func (f exampleModelRuntime) SynthesizeAnswer(context.Context, storage.Principal, contextfabric.SynthesisInput) (contextfabric.SynthesisDraft, contextfabric.ModelExecutionReceipt, error) {
	return contextfabric.SynthesisDraft{}, contextfabric.ModelExecutionReceipt{}, nil
}

type exampleReceiptSink struct{}

func (exampleReceiptSink) RecordModelExecution(context.Context, storage.Principal, contextfabric.ModelExecutionReceipt) error {
	return nil
}

// The final gate is the one the engine reads: the interpreter's frame gate
// after the work-item arm and the routed-family tighten.
func finalGateOfExample(t *testing.T, example scopedMemberExample, question string) contextfabric.FrameGate {
	t.Helper()
	capture := sanitizedExampleFrame(t, example)
	expression := capture.Frame.SubjectExpression
	now := time.Date(2026, 8, 11, 20, 0, 0, 0, time.UTC)
	receipt := contextfabric.ModelExecutionReceipt{
		StartedAt: now, CompletedAt: now,
		Operation: contextfabric.ModelOperationInterpret, Provider: "test-provider", Model: "test-model", ModelVersion: "model-v1",
		PromptVersion: "prompt-v1", SchemaVersion: "schema-v1", EvaluatorVersion: "eval-v1", Attempts: 1,
		InputDigest:   "0000000000000000000000000000000000000000000000000000000000000000",
		OutputDigest:  "1111111111111111111111111111111111111111111111111111111111111111",
		Outcome:       "success",
		QuestionFrame: &capture.Frame,
	}
	interpreted := contextfabric.InterpretedQuestion{
		Shape: contextfabric.DeriveShape(expression), RequestedJudgment: "survey",
		TimeContext:      contextfabric.TimeContext{Axis: contextfabric.TemporalCurrent},
		FactRequirements: []contextfabric.FactRequirement{{Kind: contextfabric.FactStatus}},
		SubjectTerms:     expression.SubjectTerms(),
	}
	interpreter := contextfabric.RuntimeQuestionInterpreter{
		Runtime: exampleModelRuntime{interpreted: interpreted, receipt: receipt},
		Sink:    exampleReceiptSink{},
	}
	request := contextfabric.InvestigationRequest{
		SchemaVersion: contextfabric.InvestigationRequestSchemaV1, RequestID: "request_12345678", Question: question,
		TimeContext: contextfabric.TimeContext{Axis: contextfabric.TemporalCurrent},
		Options: contextfabric.InvestigationOptions{
			MaxSubjectCandidates: 10, MaxCohortMembers: 50, MaxRelationshipPaths: 50,
			MaxDrivers: 10, MaxEvidenceRefs: 100, MaxSerializedBytes: 1 << 20, AllowClarification: true,
		},
		Consumer: contextfabric.ConsumerInfo{Name: "test", Version: "0.1.0", Surface: "test"},
	}
	_, outcome, err := interpreter.Interpret(context.Background(), storage.Principal{OrgID: "org_1"}, request)
	if err != nil {
		t.Fatalf("example %q: Interpret() error = %v", question, err)
	}
	return outcome.Gate
}

// Only an assignee qualifier on work items stays refused after the work-item
// arm; a status qualifier with a closed-set value is admitted there.
var scopedMemberExamplesRefusedByTheFinalGate = map[string]bool{
	"List the work items assigned to the Vesper team.": true,
}

// Every worked example is served end to end: the interpreter's final gate
// passes it, except the one named above.
func TestScopedMemberExamplesPassTheFinalGate(t *testing.T) {
	t.Parallel()
	for _, example := range interpretationScopedMemberExamples {
		gate := finalGateOfExample(t, example, example.Question)
		if got, want := gate.Refuses(), scopedMemberExamplesRefusedByTheFinalGate[example.Question]; got != want {
			t.Errorf("example %q: final gate refuses = %v (%s), want %v", example.Question, got, gate.Observable(), want)
		}
	}
}
