package modeloracle

import "testing"

func TestContextArgumentsMatchTheDirectRequestOptions(t *testing.T) {
	args := Plan{Goal: "g", RepositorySlug: "acme/widgets"}.contextArguments()
	if args["include_low_confidence"] != true {
		t.Fatalf("include_low_confidence = %v, want true", args["include_low_confidence"])
	}
	budget, _ := args["budget"].(map[string]any)
	if budget["max_items"] != 30 || budget["max_output_tokens"] != 4000 || budget["max_serialized_bytes"] != 262144 {
		t.Fatalf("budget = %v, want the direct request budget", budget)
	}
}
