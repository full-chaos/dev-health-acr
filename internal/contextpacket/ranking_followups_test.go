package contextpacket_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/full-chaos/dev-health-acr/internal/contextpacket"
	contractsv1 "github.com/full-chaos/dev-health-acr/internal/contracts/v1"
	"github.com/full-chaos/dev-health-acr/internal/storage"
)

func assembleRanked(t *testing.T, goal string, maxItems int, requested []contractsv1.PacketCategory, evidence []contractsv1.EvidenceRef) (contractsv1.ContextPacket, map[string]any) {
	t.Helper()
	var out bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&out, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(previous) })
	request := fixtureRequest("req-ranking-followups", "main", "")
	request.Goal = goal
	request.Options.MaxItems, request.Options.MaxOutputTokens, request.Options.MaxSerializedBytes = maxItems, 8000, 200000
	request.Options.RequestedCategories = requested
	store := testStore{bundle: storage.EvidenceBundle{
		ResolvedScope: contractsv1.ResolvedScope{RepoID: "repo", RepoSlug: request.Repository.Slug, Resolution: contractsv1.ScopeBranchFiltered},
		Evidence:      evidence, QueryVersion: contextpacket.QueryVersionV1,
	}}
	packet, err := contextpacket.NewAssembler(store, fixedOptions()).Assemble(context.Background(), fixturePrincipal(), request)
	if err != nil {
		t.Fatalf("assemble: %v", err)
	}
	for _, line := range strings.Split(out.String(), "\n") {
		var record map[string]any
		if json.Unmarshal([]byte(line), &record) == nil && record["event"] == "ranking_decided" {
			return packet, record
		}
	}
	t.Fatalf("no ranking_decided log in %q", out.String())
	return packet, nil
}

func TestRankingDecidedDuplicatesDroppedIgnoresTheCategoryFilter(t *testing.T) {
	at := time.Date(2026, 10, 14, 12, 0, 0, 0, time.UTC)
	state := roleRow("ev-state", "state", "s1", "checkout state", "ok", at)
	sameID := roleRow("ev-state", "state", "s1", "checkout state again", "ok", at)
	pressure := roleRow("ev-pressure", "ci_pipeline_run", "r1", "checkout pipeline", "failed", at)
	reference := roleRow("ev-reference", "pull_request", "9", "checkout change", "merged", at)
	_, record := assembleRanked(t, "checkout", 10, []contractsv1.PacketCategory{contractsv1.CategoryState}, []contractsv1.EvidenceRef{state, sameID, pressure, reference})
	if record["evidence_in"] != float64(4) || record["duplicates_dropped"] != float64(1) || record["kept"] != float64(1) {
		t.Fatalf("log = %v, want evidence_in=4 duplicates_dropped=1 kept=1: rows the category filter removes are not duplicates", record)
	}
}

// Goal-naming rows of the evidence category take the first half of a small
// budget; the state, pressure and cause rows name nothing, so which of them
// takes the slots that remain is decided by the quota order alone.
func smallBudgetEvidence() []contractsv1.EvidenceRef {
	at := time.Date(2026, 10, 14, 12, 0, 0, 0, time.UTC)
	return []contractsv1.EvidenceRef{
		roleRow("ev-ref-1", "pull_request", "1", "checkout change one", "open", at),
		roleRow("ev-ref-2", "pull_request", "2", "checkout change two", "open", at.Add(-time.Hour)),
		roleRow("ev-ref-3", "pull_request", "3", "checkout change three", "open", at.Add(-2*time.Hour)),
		roleRow("ev-state", "state", "s1", "Unrelated state", "ok", at),
		roleRow("ev-pressure", "ci_pipeline_run", "r1", "Unrelated pipeline", "failed", at),
		roleRow("ev-pr-cause", "pull_request", "7", "Unrelated title", "merged", at),
		tieredDeploymentRow("ev-d-cause", "d7", "failure", "7", "exact_merge_sha", at),
	}
}

func TestSmallBudgetSelectionIsCauseFirst(t *testing.T) {
	cases := []struct {
		maxItems                   int
		reference, state, pressure int
		cause                      int
	}{
		{3, 2, 0, 0, 1},
		{4, 2, 1, 0, 1},
		{5, 3, 1, 0, 1},
	}
	for _, tc := range cases {
		packet, _ := assembleRanked(t, "checkout", tc.maxItems, nil, smallBudgetEvidence())
		got := map[contractsv1.PacketCategory]int{}
		for _, item := range packet.Items {
			got[item.Category]++
		}
		if got[contractsv1.CategoryEvidence] != tc.reference || got[contractsv1.CategoryState] != tc.state || got[contractsv1.CategoryPressure] != tc.pressure || got[contractsv1.CategoryCause] != tc.cause {
			t.Errorf("max_items=%d: evidence=%d state=%d pressure=%d cause=%d (%v), want %d/%d/%d/%d", tc.maxItems, got[contractsv1.CategoryEvidence], got[contractsv1.CategoryState], got[contractsv1.CategoryPressure], got[contractsv1.CategoryCause], itemEvidenceIDs(packet), tc.reference, tc.state, tc.pressure, tc.cause)
		}
	}
}
