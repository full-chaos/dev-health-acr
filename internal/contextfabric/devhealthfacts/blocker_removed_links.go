package devhealthfacts

import (
	"context"
	"log/slog"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric/relationcurrent"
	"github.com/full-chaos/dev-health-go/readers"
)

// readBlockerRemovedLinks counts the blocker links the end rule leaves out as
// removed, per coarse provider bucket, in a read of its own (the blocker
// statements carry the ended keys in a NOT IN subquery, never as rows).
// A failed read warns and increments the telemetry counter while blocker facts are still served.
func (p *BlockersProvider) readBlockerRemovedLinks(ctx context.Context, orgID string, settings readers.Settings) {
	statement := blockerStatement(relationcurrent.BlockerRemovedByProviderSQL(), settings)
	counts := map[string]int64{}
	if err := readers.QueryOrgScopedNamed(ctx, p.facts.client, "ReadBlockerRemovedLinks", statement, orgID, nil, func(row readers.RowScanner) error {
		var provider string
		var removed int64
		if err := row.Scan(&provider, &removed); err != nil {
			return err
		}
		counts[provider] = removed
		return nil
	}); err != nil {
		code, hasCode := clickHouseExceptionCode(err)
		logReadFailure("query blocker removed links", err, code, hasCode)
		p.metrics.TelemetryReadFailure(ctx, "blocker_removed_links")
		return
	}
	logBlockerRemovedLinks(ctx, counts)
}

// logBlockerRemovedLinks records how many blocker links one read left out as
// removed, per provider bucket (a closed vocabulary; no ids, no org data).
func logBlockerRemovedLinks(ctx context.Context, counts map[string]int64) {
	var total int64
	for _, removed := range counts {
		total += removed
	}
	slog.Log(ctx, slog.LevelInfo, "devhealthfacts.blocker_removed_links",
		"removed_github", counts["github"], "removed_gitlab", counts["gitlab"], "removed_jira", counts["jira"],
		"removed_linear", counts["linear"], "removed_other", counts["other"], "removed_total", total)
}
