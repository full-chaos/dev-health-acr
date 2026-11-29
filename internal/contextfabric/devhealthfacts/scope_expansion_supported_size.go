package devhealthfacts

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	"github.com/full-chaos/dev-health-acr/internal/contextpacket"
	runtimeclickhouse "github.com/full-chaos/dev-health-go/clickhouse"
)

// asOfScopeSupportedRequestedWorkItems is the most requested work items
// (requestedProjectHistoryWorkItemIDsSQL) the as-of project repositories
// expansion serves. Its statements grow with the requested work items, not
// with the organization. Measured on hosted CI over a 200k-row organization,
// merged parts: at 25,000 the highest read was 178.4 MB (unlinked) and the
// highest peak 170.8 MB (drop); at 30,000 the drop peaked at 211.2 MB; at
// 35,000 it broke the 256 MiB memory bound (code 241) and at 50,000 the
// repositories statement broke max_bytes_to_read (code 307). 25,000 keeps
// every statement more than a third under both bounds.
const asOfScopeSupportedRequestedWorkItems = 25_000

// ErrScopeExpansionAboveSupportedSize is wrapped, beside
// contextfabric.ErrFactScopeReadLimitExceeded, by the expansion the
// supported-size guard refused before it sent any of its statements.
var ErrScopeExpansionAboveSupportedSize = errors.New("devhealthfacts: requested work items above the supported scope expansion size")

// ScopeExpansionSizeRefusedMessage is the Warn line of a supported-size
// refusal: the statement it guards, the bound, and the requested count as the
// guard read it (at most the bound plus one).
const ScopeExpansionSizeRefusedMessage = "devhealthfacts.scope_expansion_size_refused"

// The readers of the as-of project repositories expansion: each statement's
// name in its log_comment and in its read-budget Warn line.
const (
	asOfScopeSizeReader         = "ScopeAsOfRequestedWorkItems"
	asOfScopeRepositoriesReader = "ScopeAsOfProjectRepositories"
	asOfScopeUnlinkedReader     = "ScopeAsOfProjectUnlinkedIssues"
	asOfScopeTouchReader        = "ScopeAsOfMembershipTouchCounts"
	asOfScopeDropReader         = "ScopeAsOfHistoricalDropCount"
)

// asOfRequestedWorkItemsStatement counts the distinct requested work items of
// the as-of chain, reading at most one id past the bound.
var asOfRequestedWorkItemsStatement = `SELECT count() FROM (SELECT DISTINCT work_item_id FROM ` + requestedProjectHistoryWorkItemIDsSQL(requestedProjectKeysPredicate) + ` LIMIT ` + strconv.Itoa(asOfScopeSupportedRequestedWorkItems+1) + `)`

// refuseAsOfScopeAboveSupportedSize refuses the as-of expansion of the
// requested projects when they hold more requested work items than
// asOfScopeSupportedRequestedWorkItems, before any of its statements is sent.
func (e *ScopeExpander) refuseAsOfScopeAboveSupportedSize(ctx context.Context, orgID string, projectKeys []string) error {
	requested, err := e.namedScalarCount(ctx, asOfScopeSizeReader, asOfRequestedWorkItemsStatement, []contextpacket.ClickHouseBinding{
		{Name: "org_id", Value: orgID},
		{Name: "project_ids", Value: projectKeys},
	})
	if err != nil {
		return err
	}
	if requested <= asOfScopeSupportedRequestedWorkItems {
		return nil
	}
	slog.WarnContext(ctx, ScopeExpansionSizeRefusedMessage,
		"reader", asOfScopeRepositoriesReader,
		"requested_work_items", requested,
		"supported_work_items", asOfScopeSupportedRequestedWorkItems,
	)
	return fmt.Errorf("devhealthfacts: as-of project scope expansion: %w: %w", contextfabric.ErrFactScopeReadLimitExceeded, ErrScopeExpansionAboveSupportedSize)
}

// namedQuery sends statement with reader as its log_comment. A read-budget
// exception (code 307 or 158), when the statement is sent or while its rows
// are read, is logged at Warn with reader and wrapped as
// contextfabric.ErrFactScopeReadLimitExceeded.
func (e *ScopeExpander) namedQuery(ctx context.Context, reader, statement string, bindings []contextpacket.ClickHouseBinding) (contextpacket.ClickHouseRowScanner, error) {
	ctx = contextpacket.WithStatementReader(ctx, reader)
	rows, err := e.client.Query(ctx, statement, bindings)
	if err != nil {
		return nil, scopeStatementError(ctx, reader, err)
	}
	return &namedScopeRows{ClickHouseRowScanner: rows, ctx: ctx, reader: reader}, nil
}

func (e *ScopeExpander) namedScalarCount(ctx context.Context, reader, statement string, bindings []contextpacket.ClickHouseBinding) (int, error) {
	rows, err := e.namedQuery(ctx, reader, statement, bindings)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	var count uint64
	if rows.Next() {
		if err := rows.Scan(&count); err != nil {
			return 0, err
		}
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	return int(count), nil
}

type namedScopeRows struct {
	contextpacket.ClickHouseRowScanner
	ctx    context.Context
	reader string
}

func (r *namedScopeRows) Err() error {
	if err := r.ClickHouseRowScanner.Err(); err != nil {
		return scopeStatementError(r.ctx, r.reader, err)
	}
	return nil
}

func scopeStatementError(ctx context.Context, reader string, err error) error {
	code, exceeded := runtimeclickhouse.QueryBudgetExceededCode(err)
	if !exceeded {
		return err
	}
	slog.WarnContext(ctx, ReadBudgetExceededMessage,
		"reason", ReadBudgetExceededReason,
		"reader", contextfabric.SanitizeLogAttr(reader),
		"clickhouse_code", int(code),
	)
	return fmt.Errorf("devhealthfacts: scope statement %s: %w: %w", reader, contextfabric.ErrFactScopeReadLimitExceeded, err)
}
