package contextpacket_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/full-chaos/dev-health-acr/internal/contextpacket"
)

func TestRankingVersionExamplesMatchLiveRanker(t *testing.T) {
	cases := []struct {
		file string
		path []string
	}{
		{"../../contracts/examples/v1/context_packet.v1.json", []string{"ranking_version"}},
		{"../../contracts/examples/v1/mcp_context_for_task_response.v1.json", []string{"structured", "ranking_version"}},
		{"../../contracts/examples/v1/mcp_context_for_task_response_mixed.v1.json", []string{"structured", "ranking_version"}},
		{"../mcp/testdata/cached_output_payloads_main/mcp_context_for_task_response.v1.json", []string{"structured", "ranking_version"}},
	}
	for _, tc := range cases {
		t.Run(filepath.Base(tc.file), func(t *testing.T) {
			raw, err := os.ReadFile(tc.file)
			if err != nil {
				t.Fatal(err)
			}
			var doc map[string]any
			if err := json.Unmarshal(raw, &doc); err != nil {
				t.Fatal(err)
			}
			var cur any = doc
			for _, key := range tc.path {
				m, ok := cur.(map[string]any)
				if !ok {
					t.Fatalf("path %v: not an object at %q", tc.path, key)
				}
				cur = m[key]
			}
			if cur != contextpacket.RankingVersionV1 {
				t.Fatalf("ranking_version = %v, want %s", cur, contextpacket.RankingVersionV1)
			}
		})
	}
}
