package genkitruntime

import (
	"bytes"
	"context"
	"log/slog"
	"testing"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/eventspec"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/eventspec/certify"
	contractsv1 "github.com/full-chaos/dev-health-acr/internal/contracts/v1"
	"github.com/full-chaos/dev-health-acr/internal/storage"
)

// TestTheRejectedInterpretDrawLineCertifies drives two rejected draws and a
// served one through the production runtime and a slog JSON handler and
// certifies each rejected-draw line against its declaration.
func TestTheRejectedInterpretDrawLineCertifies(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo}))
	rt, _ := scriptedLLMRuntime(t, "certify-draw-", []string{
		invalidDrawText(t, drawOutOfEnumKind), invalidDrawText(t, drawUnknownProperty), validDrawText(t),
	}, Config{MaxSynthesisResynthesisAttempts: invalidDrawCeiling, Logger: logger})
	request := validRequest()
	if _, _, err := rt.InterpretQuestion(context.Background(), storage.Principal{OrgID: "org_1"}, request); err != nil {
		t.Fatalf("InterpretQuestion() error = %v, want the third draw to serve", err)
	}
	log, err := certify.Parse(buf.Bytes())
	if err != nil {
		t.Fatalf("certify.Parse() error = %v", err)
	}
	for _, want := range []map[string]any{
		{"request_id": request.RequestID, "sample": 0, "attempt": 1, "rejection_reason": "fact_requirement_kind_invalid",
			"rejected_fact_kind": "unrecognised", "rejected_fact_kind_length": len("kind_outside_the_enum")},
		{"request_id": request.RequestID, "sample": 1, "attempt": 2, "rejection_reason": "output_schema_violation"},
	} {
		if _, err := certify.Certify(log, certify.Assertion{Event: eventspec.InterpretDrawRejected, Want: want}); err != nil {
			t.Errorf("certify %s: %v", eventspec.InterpretDrawRejected.ID, err)
		}
	}
	if bytes.Contains(buf.Bytes(), []byte("kind_outside_the_enum")) {
		t.Errorf("a log line carries the model's own fact kind: %s", buf.String())
	}
}

// TestTheRejectedFactKindIsLoggedAsAKnownKindOrTheClass pins the value the
// rejected-draw line logs: a contract fact kind as itself, anything else as
// the class.
func TestTheRejectedFactKindIsLoggedAsAKnownKindOrTheClass(t *testing.T) {
	t.Parallel()
	known := string(contractsv1.ContextFabricFactKindVocabulary()[0])
	for raw, want := range map[string]string{
		known: known,
		string(contractsv1.ContextFabricFactCardinality): string(contractsv1.ContextFabricFactCardinality),
		"kind_outside_the_enum":                          "unrecognised",
		" " + known:                                      "unrecognised",
		"":                                               "unrecognised",
	} {
		if got := contextfabric.FactKindLogValue(raw); got != want {
			t.Errorf("FactKindLogValue(%q) = %q, want %q", raw, got, want)
		}
	}
}
