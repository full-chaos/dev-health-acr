package genkitruntime

import (
	"bytes"
	"context"
	"testing"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/eventspec"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/eventspec/certify"
	"github.com/full-chaos/dev-health-acr/internal/storage"
)

func tokensOf[T ~string](members []T, extra ...string) []string {
	out := append([]string{}, extra...)
	for _, member := range members {
		out = append(out, string(member))
	}
	return out
}

func decisionField(t *testing.T, event eventspec.Event, key string) eventspec.Field {
	t.Helper()
	for _, field := range event.Fields {
		if field.Key == key {
			return field
		}
	}
	t.Fatalf("%s declares no %q", event.ID, key)
	return eventspec.Field{}
}

func requireSameTokens(t *testing.T, got, want []string, label string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s vocabulary = %v, want %v", label, got, want)
	}
	for i := range got {
		if got[i] != want[i] {
			t.Fatalf("%s vocabulary = %v, want %v", label, got, want)
		}
	}
}

func TestModelDecisionLinesDeclareClosedOutcomeAxisAndFailureVocabularies(t *testing.T) {
	t.Parallel()
	outcomes := contextfabric.ModelReceiptOutcomeVocabulary()
	failures := contextfabric.ModelPrimaryFailureVocabulary()
	axes := contextfabric.InterpretAxisSourceVocabulary()
	wantOutcome := tokensOf(outcomes[:], "")
	wantFailure := tokensOf(failures[:], "")
	wantAxis := tokensOf(axes[:], "")
	for _, event := range []eventspec.Event{eventspec.ModelInterpretDecision, eventspec.ModelSynthesizeDecision, eventspec.ModelPhraseDecision} {
		requireSameTokens(t, decisionField(t, event, "outcome").ClosedVocabulary, wantOutcome, event.ID+" outcome")
	}
	for _, event := range []eventspec.Event{eventspec.ModelInterpretDecision, eventspec.ModelSynthesizeDecision} {
		requireSameTokens(t, decisionField(t, event, "primary_failure_classification").ClosedVocabulary, wantFailure, event.ID+" primary_failure_classification")
	}
	requireSameTokens(t, decisionField(t, eventspec.ModelInterpretDecision, "axis_source").ClosedVocabulary, wantAxis, "interpret axis_source")
}

func TestReceiptOutcomeProducersStayInsideTheDeclaredVocabulary(t *testing.T) {
	t.Parallel()
	outcomes := contextfabric.ModelReceiptOutcomeVocabulary()
	member := map[string]bool{}
	for _, outcome := range outcomes {
		member[string(outcome)] = true
	}
	for _, err := range []error{nil, contextfabric.ErrModelCancelled, contextfabric.ErrModelRateLimited, contextfabric.ErrModelOutput, context.DeadlineExceeded} {
		if got := receiptOutcomeForError(err); !member[got] {
			t.Errorf("receiptOutcomeForError(%v) = %q, outside the vocabulary", err, got)
		}
	}
}

func TestModelDecisionLinesRefuseAnInventedOutcomeAxisOrFailureToken(t *testing.T) {
	t.Parallel()
	principal := storage.Principal{OrgID: "org_1"}
	refuse := func(t *testing.T, event eventspec.Event, emitted []byte, old, invented string, want map[string]any) {
		t.Helper()
		if !bytes.Contains(emitted, []byte(old)) {
			t.Fatalf("emitted line lacks %s:\n%s", old, emitted)
		}
		tampered := bytes.Replace(emitted, []byte(old), []byte(invented), 1)
		log, err := certify.Parse(tampered)
		if err != nil {
			t.Fatalf("certify.Parse: %v", err)
		}
		if _, err := certify.Certify(log, certify.Assertion{Event: event, Want: want}); err == nil {
			t.Fatalf("%s certified with %s", event.ID, invented)
		}
	}
	t.Run("interpret", func(t *testing.T) {
		t.Parallel()
		runtime, buf := certifyRuntime(t, &generatorStub{interpretation: validInterpretationOutput()}, Config{})
		if _, _, err := runtime.InterpretQuestion(context.Background(), principal, validRequest()); err != nil {
			t.Fatalf("InterpretQuestion() error = %v", err)
		}
		want := map[string]any{"request_id": "request_12345678", "operation": "interpret"}
		certifyDecision(t, buf, eventspec.ModelInterpretDecision, want)
		refuse(t, eventspec.ModelInterpretDecision, buf.Bytes(), `"outcome":"success"`, `"outcome":"invented_outcome"`, want)
		refuse(t, eventspec.ModelInterpretDecision, buf.Bytes(), `"axis_source":"model"`, `"axis_source":"invented_axis"`, want)
		refuse(t, eventspec.ModelInterpretDecision, buf.Bytes(), `"primary_failure_classification":""`, `"primary_failure_classification":"invented_failure"`, want)
	})
	t.Run("synthesize", func(t *testing.T) {
		t.Parallel()
		runtime, buf := certifyRuntime(t, &generatorStub{synthesis: validSynthesisOutput()}, Config{})
		if _, _, err := runtime.SynthesizeAnswer(context.Background(), principal, validSynthesisInput()); err != nil {
			t.Fatalf("SynthesizeAnswer() error = %v", err)
		}
		want := map[string]any{"request_id": "request_12345678", "operation": "synthesize"}
		certifyDecision(t, buf, eventspec.ModelSynthesizeDecision, want)
		refuse(t, eventspec.ModelSynthesizeDecision, buf.Bytes(), `"outcome":"success"`, `"outcome":"invented_outcome"`, want)
		refuse(t, eventspec.ModelSynthesizeDecision, buf.Bytes(), `"primary_failure_classification":""`, `"primary_failure_classification":"invented_failure"`, want)
	})
	t.Run("phrase", func(t *testing.T) {
		t.Parallel()
		runtime, buf := certifyRuntime(t, &sequencedGenerator{phrasing: phrasingOutput{}}, Config{PhrasingModel: "test/phrasing"})
		if _, _, err := runtime.PhraseStructureOffers(context.Background(), principal, validPhrasingInput()); err != nil {
			t.Fatalf("PhraseStructureOffers() error = %v", err)
		}
		want := map[string]any{"request_id": "request_00000001", "operation": "phrase_offers"}
		certifyDecision(t, buf, eventspec.ModelPhraseDecision, want)
		refuse(t, eventspec.ModelPhraseDecision, buf.Bytes(), `"outcome":"success"`, `"outcome":"invented_outcome"`, want)
	})
}
