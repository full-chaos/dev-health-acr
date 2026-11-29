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
)

// The tombstone count is the tombstones the batch carries: the row the page
// read past its limit is not in the batch and must not be in the count.
func TestWorkItemTeamTombstoneCountIsTheTombstonesOfTheBatch(t *testing.T) {
	at := time.Date(2026, 10, 8, 12, 0, 0, 0, time.UTC)
	rows := make([][]any, 0, 260)
	for i := 0; i < 260; i++ {
		row := workItemTeamRow(fmt.Sprintf("wi-%04d", i), "T-A", "native_team", "high", zeroRepositoryUUID, "", at.Add(time.Duration(i)*time.Minute))
		row[len(row)-1] = uint64(0)
		rows = append(rows, row)
	}
	source, err := devhealthsource.NewTeamsProjectsSource(&fakeClient{tables: []fakeTable{
		{match: "FROM work_item_team_attributions AS a FINAL", rows: rows},
	}}, true)
	if err != nil {
		t.Fatal(err)
	}
	logged := &bytes.Buffer{}
	source.WithLogger(slog.New(slog.NewTextHandler(logged, nil)))
	batch, ok, err := source.NextProjectionBatch(context.Background(), contextfabric.ProjectionCheckpoint{OrgID: "org-1", Source: devhealthsource.TeamsProjectsSourceName})
	if err != nil || !ok {
		t.Fatalf("NextProjectionBatch: ok=%v err=%v", ok, err)
	}
	if len(batch.Tombstones) == 0 || len(batch.Tombstones) >= len(rows) {
		t.Fatalf("batch carries %d tombstones of %d rows: the page must end before the last row", len(batch.Tombstones), len(rows))
	}
	if want := fmt.Sprintf("work_item_team_edge_tombstones=%d", len(batch.Tombstones)); !strings.Contains(logged.String(), want) {
		t.Errorf("log lacks %q:\n%s", want, logged.String())
	}
}
