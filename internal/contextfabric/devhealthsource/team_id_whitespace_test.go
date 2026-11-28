package devhealthsource_test

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/devhealthsource"
	contractsv1 "github.com/full-chaos/dev-health-acr/internal/contracts/v1"
)

func paddedTeamIDClient() *fakeClient {
	at := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	client := liveShapedEdgeClient()
	for i := range client.tables {
		switch client.tables[i].match {
		case "FROM teams AS tm FINAL":
			client.tables[i].rows = [][]any{
				teamRow(" CHAOS ", "Padded", "", "linear", "CHAOS", 1, at, nil, nil),
				teamRow("\tgh:pad\n", "Tab", "", "github", "pad", 1, at.Add(-time.Hour), nil, nil),
				teamRow("   ", "Blank", "", "github", "blank", 1, at.Add(-2*time.Hour), nil, nil),
				teamRow("gl:full.chaos", "fullchaos", "", "gitlab", "full.chaos", 1, at.Add(-3*time.Hour), nil, nil),
			}
		case "FROM work_item_team_attributions AS a FINAL":
			client.tables[i].rows = [][]any{
				workItemTeamRow("linear:CHAOS-3802", " CHAOS ", "native_team", "high", zeroRepositoryUUID, "", at),
			}
		}
	}
	return client
}

func TestTeamIDsWithSurroundingWhitespaceAreMintedTrimmed(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	source := enabledTeamsProjectsSource(t, paddedTeamIDClient()).WithLogger(slog.New(slog.NewJSONHandler(&logs, nil)))
	batch, available, err := source.NextProjectionBatch(context.Background(), contextfabric.ProjectionCheckpoint{OrgID: liveOrgID, Source: devhealthsource.TeamsProjectsSourceName})
	if err != nil || !available {
		t.Fatalf("NextProjectionBatch: available=%t err=%v", available, err)
	}
	teams := map[string]contractsv1.ContextFabricEntityProjection{}
	for _, entity := range batch.Entities {
		if entity.Subject.Kind != contractsv1.ContextFabricSubjectTeam {
			continue
		}
		if strings.TrimSpace(entity.Subject.CanonicalID) != entity.Subject.CanonicalID || strings.HasSuffix(entity.Subject.CanonicalID, "team:") {
			t.Errorf("padded team id minted as canonical id %q", entity.Subject.CanonicalID)
		}
		teams[entity.Subject.CanonicalID] = entity
	}
	for _, want := range []string{"team:CHAOS", "team:gh:pad", "team:gl:full.chaos"} {
		entity, ok := teams[want]
		if !ok {
			t.Errorf("team entity %q not projected; got %d team entities", want, len(teams))
			continue
		}
		id := strings.TrimPrefix(want, "team:")
		if got := entity.Authorization.TeamIDs; len(got) != 1 || got[0] != id {
			t.Errorf("%s authorization TeamIDs = %q, want [%q]", want, got, id)
		}
		if got, wantRef := entity.EvidenceRefIDs, contractsv1.EvidenceRefID(contractsv1.ContextFabricEvidenceEntityTeam, id); len(got) != 1 || got[0] != wantRef {
			t.Errorf("%s evidence refs = %q, want [%q]", want, got, wantRef)
		}
	}
	if len(teams) != 3 {
		t.Errorf("projected %d team entities, want 3 (the blank id is quarantined)", len(teams))
	}
	for _, edge := range batch.Relationships {
		if edge.To.Kind == contractsv1.ContextFabricSubjectTeam && strings.TrimSpace(edge.To.CanonicalID) != edge.To.CanonicalID {
			t.Errorf("edge %s points at padded team canonical id %q", edge.RelationshipID, edge.To.CanonicalID)
		}
	}
	edge := relationshipByID(t, batch, devhealthsource.WorkItemTeamRelationshipIDForTest(t, zeroRepositoryUUID, "linear:CHAOS-3802", "CHAOS"))
	if edge.To.CanonicalID != "team:CHAOS" {
		t.Errorf("work item team edge To = %q, want team:CHAOS", edge.To.CanonicalID)
	}
	out := logs.String()
	for _, want := range []string{`"teams_id_trimmed":2`, `"teams_id_quarantined":1`} {
		if !strings.Contains(out, want) {
			t.Errorf("logs missing %s; logs:\n%s", want, out)
		}
	}
}
