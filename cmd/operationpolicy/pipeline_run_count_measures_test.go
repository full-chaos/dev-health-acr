package main

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

var pipelineRunCountMeasures = []string{
	"PIPELINE_COMPLETED_RUNS",
	"PIPELINE_CANCELLED_RUNS",
	"PIPELINE_SKIPPED_RUNS",
	"PIPELINE_UNFINISHED_RUNS",
	"PIPELINE_UNFINISHED_STALE_RUNS",
}

func TestPipelineRunCountMeasuresAreInTheContract(t *testing.T) {
	sdl, err := os.ReadFile("../../contracts/mcp/ops-catalogue/schema.graphql")
	if err != nil {
		t.Fatal(err)
	}
	enum := regexp.MustCompile(`(?s)enum MeasureInput \{(.*?)\n\}`).FindStringSubmatch(string(sdl))
	if enum == nil {
		t.Fatal("the vendored SDL has no MeasureInput enum")
	}
	values := strings.Fields(enum[1])
	for _, m := range pipelineRunCountMeasures {
		if !slices.Contains(values, m) {
			t.Errorf("the vendored MeasureInput enum lacks %s", m)
		}
		if !slices.Contains(measures, m) {
			t.Errorf("the policy measures list lacks %s", m)
		}
		for _, p := range []string{"../../contracts/mcp/operations.v1.json", "../../internal/contextfabric/directread/operations.v1.json"} {
			raw, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(raw), "\""+m+"\"") {
				t.Errorf("%s does not list %s", p, m)
			}
		}
	}
}
