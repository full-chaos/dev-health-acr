package main

import (
	"encoding/json"
	"os"
	"testing"
)

// ops applies the complexityTimeseries team scope, so the refusal of a client input.teamIds
// names acr's choice, not an ops gap.
func TestComplexityTimeseriesTeamIdsRefusalNamesAcrChoice(t *testing.T) {
	raw, err := os.ReadFile("../../contracts/mcp/operations.v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var cat struct {
		Operations []struct {
			Name      string `json:"name"`
			Variables []struct {
				Path    string `json:"path"`
				Allowed bool   `json:"allowed"`
				Refusal *struct {
					Code   string `json:"code"`
					Reason string `json:"reason"`
				} `json:"refusal"`
			} `json:"variables"`
		} `json:"operations"`
	}
	if err := json.Unmarshal(raw, &cat); err != nil {
		t.Fatal(err)
	}
	const want = "acr does not accept a client team scope for this operation; scope by input.repoIds (design D.3)"
	found := 0
	for _, op := range cat.Operations {
		if op.Name != "complexityTimeseries" {
			continue
		}
		for _, v := range op.Variables {
			if v.Path != "input.teamIds" {
				continue
			}
			found++
			if v.Allowed || v.Refusal == nil {
				t.Fatalf("input.teamIds must stay refused: allowed=%v refusal=%v", v.Allowed, v.Refusal)
			}
			if v.Refusal.Code != "variable_not_allowed" {
				t.Errorf("code %q, want variable_not_allowed", v.Refusal.Code)
			}
			if v.Refusal.Reason != want {
				t.Errorf("reason %q, want %q", v.Refusal.Reason, want)
			}
		}
	}
	if found != 1 {
		t.Fatalf("want one complexityTimeseries input.teamIds row, got %d", found)
	}
}
