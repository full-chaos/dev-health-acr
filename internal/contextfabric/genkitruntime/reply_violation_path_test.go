package genkitruntime

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
)

// TestASchemaViolationUnderAnOpenMapLogsNoKeyTheModelWrote: a violation path
// that crosses an open map names the model's key there by the class, never as
// written. The rest of the path, schema names and array positions, is kept.
func TestASchemaViolationUnderAnOpenMapLogsNoKeyTheModelWrote(t *testing.T) {
	t.Parallel()
	const modelKey = "MODEL_WRITTEN_KEY"
	var logs strings.Builder
	gen := llmGenerator{logger: slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))}
	var err error
	if gen.interpretation, err = newOutputSchema(interpretationOutput{}, true); err != nil {
		t.Fatal(err)
	}
	reply := windowPickReply(t, "", "", func(object map[string]json.RawMessage) {
		object["fact_requirements"] = json.RawMessage(`[{"kind":"status","parameters":{"` + modelKey + `":5}}]`)
	})
	if _, err := gen.check(context.Background(), "interpret", string(reply), gen.interpretation); err == nil {
		t.Fatal("a reply with a non-string parameter passed the check")
	}
	logged := logs.String()
	if strings.Contains(logged, modelKey) {
		t.Fatalf("the violation line names a key the model wrote: %s", logged)
	}
	if !strings.Contains(logged, "fact_requirements.0.parameters.unrecognised:invalid_type") {
		t.Fatalf("the violation line does not name the path with the class: %s", logged)
	}
}
