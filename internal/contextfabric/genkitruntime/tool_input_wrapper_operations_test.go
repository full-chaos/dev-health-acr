package genkitruntime

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"
)

func wrapperOperationGenerator(t *testing.T) llmGenerator {
	t.Helper()
	gen := llmGenerator{logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	var err error
	if gen.interpretation, err = newOutputSchema(interpretationOutput{}, true); err != nil {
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

func wrapperOperations(gen llmGenerator, interpretation string) map[string]struct {
	schema outputSchema
	reply  string
} {
	return map[string]struct {
		schema outputSchema
		reply  string
	}{
		"interpret":  {gen.interpretation, interpretation},
		"phrase":     {gen.phrasing, `{"phrasings":[]}`},
		"plan_reads": {gen.planReads, `{"steps":[]}`},
	}
}

func TestToolInputWrapperIsLiftedForEveryOperation(t *testing.T) {
	gen := wrapperOperationGenerator(t)
	for operation, tc := range wrapperOperations(gen, string(mustMarshalOutput(t, validInterpretationOutput()))) {
		t.Run(operation, func(t *testing.T) {
			if _, err := gen.check(context.Background(), operation, tc.reply, tc.schema); err != nil {
				t.Fatalf("unwrapped control: %v", err)
			}
			got, err := gen.check(context.Background(), operation, `{"input":`+tc.reply+`}`, tc.schema)
			if err != nil {
				t.Fatalf("wrapped reply refused: %v", err)
			}
			if strings.Contains(got, `"input"`) {
				t.Fatalf("reply still wrapped: %s", got)
			}
		})
	}
}

func TestToolInputWrapperIsKeptForEveryOperationWhenItCannotLift(t *testing.T) {
	gen := wrapperOperationGenerator(t)
	for operation, tc := range wrapperOperations(gen, string(mustMarshalOutput(t, validInterpretationOutput()))) {
		t.Run(operation, func(t *testing.T) {
			for name, reply := range map[string]string{
				"input is a string": `{"input":"x"}`,
				"input is an array": `{"input":[` + tc.reply + `]}`,
				"a key collides":    `{"input":` + tc.reply + `,` + tc.reply[1:],
			} {
				if _, err := gen.check(context.Background(), operation, reply, tc.schema); err == nil {
					t.Fatalf("%s: reply admitted", name)
				}
			}
		})
	}
}
