package devhealthsource_test

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/devhealthsource"
	contractsv1 "github.com/full-chaos/dev-health-acr/internal/contracts/v1"
)

func paddedTeamBatch(t *testing.T, teams [][]any, mutate func(*fakeClient)) (contextfabric.ProjectionBatch, string) {
	t.Helper()
	client := liveShapedEdgeClient()
	for i := range client.tables {
		if client.tables[i].match == "FROM teams AS tm FINAL" {
			client.tables[i].rows = teams
		}
	}
	if mutate != nil {
		mutate(client)
	}
	var logs bytes.Buffer
	source := enabledTeamsProjectsSource(t, client).WithLogger(slog.New(slog.NewJSONHandler(&logs, nil)))
	batch, available, err := source.NextProjectionBatch(context.Background(), contextfabric.ProjectionCheckpoint{OrgID: liveOrgID, Source: devhealthsource.TeamsProjectsSourceName})
	if err != nil || !available {
		t.Fatalf("NextProjectionBatch: available=%t err=%v", available, err)
	}
	return batch, logs.String()
}

func teamCanonicalIDs(batch contextfabric.ProjectionBatch) map[string]contractsv1.ContextFabricEntityProjection {
	out := map[string]contractsv1.ContextFabricEntityProjection{}
	for _, entity := range batch.Entities {
		if entity.Subject.Kind == contractsv1.ContextFabricSubjectTeam {
			out[entity.Subject.CanonicalID] = entity
		}
	}
	return out
}

func TestAPaddedOrBlankTeamIDRowIsQuarantinedAndTheRestOfThePageProjects(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	batch, logs := paddedTeamBatch(t, [][]any{
		teamRow(" CHAOS ", "Padded", "", "linear", "CHAOS", 1, at, nil, nil),
		teamRow("\tgh:pad\n", "Tab", "", "github", "pad", 1, at.Add(-time.Hour), nil, nil),
		teamRow("   ", "Blank", "", "github", "blank", 1, at.Add(-2*time.Hour), nil, nil),
		teamRow("gl:full.chaos", "fullchaos", "", "gitlab", "full.chaos", 1, at.Add(-3*time.Hour), nil, nil),
	}, nil)
	teams := teamCanonicalIDs(batch)
	if _, ok := teams["team:gl:full.chaos"]; !ok || len(teams) != 1 {
		t.Fatalf("team entities = %v, want only team:gl:full.chaos (padded and blank ids quarantined)", keysOf(teams))
	}
	if !strings.Contains(logs, `"teams_id_quarantined":3`) {
		t.Errorf("logs missing teams_id_quarantined=3:\n%s", logs)
	}
}

func TestASiblingOfAPaddedTeamIDDoesNotFailTheBatch(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	batch, _ := paddedTeamBatch(t, [][]any{
		teamRow("a", "A", "", "linear", "a", 1, at, nil, nil),
		teamRow(" a", "A padded", "", "linear", "a", 1, at.Add(-time.Hour), nil, nil),
	}, nil)
	teams := teamCanonicalIDs(batch)
	entity, ok := teams["team:a"]
	if !ok || len(teams) != 1 {
		t.Fatalf("team entities = %v, want only team:a", keysOf(teams))
	}
	if entity.Subject.Label != "A" {
		t.Errorf("team:a label = %q, want the unpadded row's %q", entity.Subject.Label, "A")
	}
}

func TestAPaddedTeamsOwnedByTeamEdgesAreQuarantined(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	batch, logs := paddedTeamBatch(t, [][]any{
		teamRow("CHAOS", "Fullchaos", "", "linear", "CHAOS", 1, at, nil, nil),
	}, func(client *fakeClient) {
		for i := range client.tables {
			switch client.tables[i].match {
			case "FROM work_item_team_attributions AS a FINAL":
				client.tables[i].rows = append(client.tables[i].rows,
					workItemTeamRow("linear:CHAOS-3803", " CHAOS ", "native_team", "high", zeroRepositoryUUID, "", at))
			case ownershipGroupsMarker:
				client.tables[i].rows = append(client.tables[i].rows,
					projectTeamRow("70d529e0-3c06-4597-8480-794fd02328b6:gitlab:71133891", " gl:full.chaos", "native",
						at, 1, time.Unix(0, 0).UTC(), at))
			case repositoryTeamsMarker:
				client.tables[i].rows = append(client.tables[i].rows,
					openRepositoryTeam("cd620f84-2602-8dea-7809-8d1f11825cf4", "full.chaos/dev-health-ops", " gl:full.chaos", "gitlab", "native", at).row())
			}
		}
	})
	for _, edge := range batch.Relationships {
		id := strings.TrimPrefix(edge.To.CanonicalID, "team:")
		if edge.To.Kind == contractsv1.ContextFabricSubjectTeam && strings.TrimSpace(id) != id {
			t.Errorf("edge %s minted toward padded team %q", edge.RelationshipID, edge.To.CanonicalID)
		}
		for _, teamID := range edge.Authorization.TeamIDs {
			if strings.TrimSpace(teamID) != teamID {
				t.Errorf("edge %s authorization carries padded team id %q", edge.RelationshipID, teamID)
			}
		}
	}
	for _, padded := range []string{
		devhealthsource.WorkItemTeamRelationshipIDForTest(t, zeroRepositoryUUID, "linear:CHAOS-3803", " CHAOS "),
	} {
		for _, edge := range batch.Relationships {
			if edge.RelationshipID == padded {
				t.Errorf("padded work item team edge %s was minted", padded)
			}
		}
	}
	// The clean edge of the same page still projects.
	relationshipByID(t, batch, devhealthsource.WorkItemTeamRelationshipIDForTest(t, zeroRepositoryUUID, "linear:CHAOS-3802", "CHAOS"))
	if !strings.Contains(logs, `"team_edges_id_quarantined":3`) {
		t.Errorf("logs missing team_edges_id_quarantined=3:\n%s", logs)
	}
}

func keysOf[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func manyPaddedTeamRows(padded int) [][]any {
	at := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	rows := make([][]any, 0, padded+1)
	for i := 0; i < padded; i++ {
		rows = append(rows, teamRow(fmt.Sprintf(" pad-%d", i), "Padded", "", "linear", "pad", 1, at.Add(-time.Duration(i)*time.Second), nil, nil))
	}
	return append(rows, teamRow("good", "Good", "", "linear", "good", 1, at.Add(-time.Hour), nil, nil))
}

// A quarantined row must still advance the cursor: with more of them than one
// page holds, the read must not be rejected as one cursor position holding more
// rows than a page.
func TestManyPaddedTeamRowsDoNotFailTheTeamsRead(t *testing.T) {
	t.Parallel()
	for _, padded := range []int{150, 201} {
		client := liveShapedTeamsProjectsClient()
		client.tables[0].rows = manyPaddedTeamRows(padded)
		source := enabledTeamsProjectsSource(t, client)
		batch, available, err := source.NextProjectionBatch(context.Background(), contextfabric.ProjectionCheckpoint{OrgID: liveOrgID, Source: devhealthsource.TeamsProjectsSourceName})
		if err != nil {
			t.Fatalf("%d padded rows: NextProjectionBatch: %v", padded, err)
		}
		if padded == 150 {
			if _, ok := teamCanonicalIDs(batch)["team:good"]; !available || !ok {
				t.Fatalf("%d padded rows: available=%t team entities = %v, want team:good", padded, available, keysOf(teamCanonicalIDs(batch)))
			}
		}
	}
}
