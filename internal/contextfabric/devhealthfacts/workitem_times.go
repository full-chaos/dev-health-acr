package devhealthfacts

import (
	"context"
	"time"

	"github.com/full-chaos/dev-health-go/readers"
)

// workItemTimesRow is one work item's created and last updated times.
type workItemTimesRow struct {
	ID        string
	RepoID    string
	CreatedAt time.Time
	UpdatedAt time.Time
}

// workItemTimesStatement reads work_items.created_at and updated_at in the
// shape of the library's content readers: FINAL rows of the asked ids, under
// the library's own work-item authorization rule (readers.WorkItemScopeSQL),
// ordered on the natural key and cut at the probe limit.
func workItemTimesStatement(scope readers.AuthorizationScope, settings readers.Settings) (string, []readers.Binding) {
	rendered := readers.WorkItemScopeSQL(scope)
	statement := withRowProbeLimit(`SELECT w.work_item_id, toString(w.repo_id), toTimeZone(w.created_at, 'UTC'), toTimeZone(w.updated_at, 'UTC')
FROM work_items AS w FINAL ` + rendered.JoinSQL + `
WHERE w.org_id = {org_id:String} AND concat(toString(w.repo_id), ':', w.work_item_id) IN {ids:Array(String)} AND (` + rendered.AuthorizationExpr + `)
ORDER BY w.repo_id, w.work_item_id`)
	return readers.WithSettings(statement, settings), rendered.Bindings
}

// readWorkItemTimes reads the created and last updated times of ids, at most
// maxFactRowsProbe rows, so a caller can tell a full page from a cut one.
func readWorkItemTimes(ctx context.Context, client readers.QueryClient, orgID string, ids []string, scope readers.AuthorizationScope, settings readers.Settings) ([]workItemTimesRow, error) {
	statement, bindings := workItemTimesStatement(scope, settings)
	var rows []workItemTimesRow
	err := readers.QueryOrgScopedNamed(ctx, client, "ReadWorkItemTimes", statement, orgID, ids, func(row readers.RowScanner) error {
		var r workItemTimesRow
		if scanErr := row.Scan(&r.ID, &r.RepoID, &r.CreatedAt, &r.UpdatedAt); scanErr != nil {
			return scanErr
		}
		rows = append(rows, r)
		return nil
	}, bindings...)
	if err != nil {
		return nil, err
	}
	return rows, nil
}
