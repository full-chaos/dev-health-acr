package devhealthfacts_test

import (
	"context"
	"errors"
	"maps"
	"reflect"
	"strings"
	"testing"
	"time"

	clickhousedriver "github.com/ClickHouse/clickhouse-go/v2"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/devhealthfacts"
	"github.com/full-chaos/dev-health-acr/internal/contextpacket"
	"github.com/full-chaos/dev-health-acr/internal/hostedmetrics"
	"github.com/full-chaos/dev-health-acr/internal/hostedmetrics/hostedmetricstest"
	"github.com/full-chaos/dev-health-acr/internal/storage"
)

const (
	projectPullRequestRollupMatch = "lp.project_key"
	projectBlockerRollupMatch     = "SELECT project_key, toInt64(uniqExactIf(tgt, is_open = 1))"
)

func projectRollupSubject(t *testing.T, id string) contextfabric.SubjectRef {
	t.Helper()
	return contextfabric.SubjectRef{Kind: contextfabric.SubjectProject, CanonicalID: projectCanonicalID(t, "github", id), Label: id}
}

func readProjectRollup(t *testing.T, client *fakeClient, kind contextfabric.FactKind, timeContext contextfabric.TimeContext, subjects ...contextfabric.SubjectRef) contextfabric.FactProviderResult {
	t.Helper()
	provider := findProvider(t, devhealthfacts.NewProviders(client), kind)
	result, err := provider.ReadFacts(context.Background(), storage.Principal{OrgID: "org-a", RepositoryScopes: []string{"*"}}, contextfabric.FactQuery{
		Kind: kind, Subjects: subjects, Time: timeContext,
	})
	if err != nil {
		t.Fatalf("ReadFacts: %v", err)
	}
	return result
}

func TestProjectPullRequestRollupCountsEachPullRequestOnceAndNamesTheWeakestTier(t *testing.T) {
	t.Parallel()
	project := projectRollupSubject(t, "P1")
	client := &fakeClient{tables: []fakeTable{{match: projectPullRequestRollupMatch, rows: [][]any{
		{"github:P1", int64(1), int64(1), int64(0), int64(0), int64(1)},
		{"github:P1", int64(3), int64(2), int64(1), int64(1), int64(0)},
	}}}}
	result := readProjectRollup(t, client, contextfabric.FactPullRequests, contextfabric.TimeContext{Axis: contextfabric.TemporalCurrent}, project)
	fact := factFor(t, result, project)
	wantInt(t, fact.Fields, "pull_requests_open_current", 3)
	wantInt(t, fact.Fields, "pull_requests_opened_window", 1)
	wantInt(t, fact.Fields, "pull_requests_merged_window", 1)
	wantInt(t, fact.Fields, "pull_requests_closed_unmerged_window", 1)
	if got := fact.Fields["pull_request_link_basis"]; got.String == nil || *got.String != "heuristic" {
		t.Fatalf("pull_request_link_basis = %#v, want heuristic (the weakest tier counted)", got)
	}
	if got := fact.Fields["rollup_basis"]; got.String == nil || *got.String != "project_issues" {
		t.Fatalf("rollup_basis = %#v, want project_issues", got)
	}
	table := fact.Fields["link_tier_breakdown"].Table
	if table == nil || len(table.Rows) != 2 {
		t.Fatalf("link_tier_breakdown = %#v, want one row per tier", fact.Fields["link_tier_breakdown"])
	}
	if tier := table.Rows[0].Fields["link_tier"]; tier.String == nil || *tier.String != "native" {
		t.Fatalf("first tier row = %#v, want native first", table.Rows[0].Fields)
	}
	if open := table.Rows[0].Fields["pull_requests_open_current"]; open.Integer == nil || *open.Integer != 2 {
		t.Fatalf("native open = %#v, want 2", table.Rows[0].Fields)
	}
	if len(fact.EvidenceRefIDs) != 1 || !strings.Contains(fact.EvidenceRefIDs[0], "project") {
		t.Fatalf("evidence = %v, want the project reference", fact.EvidenceRefIDs)
	}
	if ids := client.idsBinding(); len(ids) != 1 || ids[0] != "github:P1" {
		t.Fatalf("ids binding = %v, want the requested project only", ids)
	}
}

func TestProjectPullRequestRollupWithholdsTheOpenCountOnAHistoricalRead(t *testing.T) {
	t.Parallel()
	project := projectRollupSubject(t, "P1")
	client := &fakeClient{tables: []fakeTable{{match: projectPullRequestRollupMatch, rows: [][]any{
		{"github:P1", int64(3), int64(2), int64(1), int64(1), int64(0)},
	}}}}
	start, end := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 9, 30, 0, 0, 0, 0, time.UTC)
	result := readProjectRollup(t, client, contextfabric.FactPullRequests, contextfabric.TimeContext{Axis: contextfabric.TemporalRange, Start: &start, End: &end}, project)
	fact := factFor(t, result, project)
	if _, ok := fact.Fields["pull_requests_open_current"]; ok {
		t.Fatalf("a historical read serves pull_requests_open_current: %#v", fact.Fields)
	}
	for _, row := range fact.Fields["link_tier_breakdown"].Table.Rows {
		if _, ok := row.Fields["pull_requests_open_current"]; ok {
			t.Fatalf("a historical read serves an open count per tier: %#v", row.Fields)
		}
	}
	wantInt(t, fact.Fields, "pull_requests_opened_window", 1)
	if !strings.Contains(result.Reason, "link rows carry no validity window") {
		t.Fatalf("reason = %q, want the unwindowed link limitation", result.Reason)
	}
}

func TestProjectRollupsServeNoFactForAProjectWithNothingCounted(t *testing.T) {
	t.Parallel()
	project := projectRollupSubject(t, "P1")
	for _, kind := range []contextfabric.FactKind{contextfabric.FactPullRequests, contextfabric.FactBlockers} {
		result := readProjectRollup(t, &fakeClient{}, kind, contextfabric.TimeContext{Axis: contextfabric.TemporalCurrent}, project)
		if len(result.Facts) != 0 {
			t.Fatalf("%s: facts = %#v, want none (absent, never zero)", kind, result.Facts)
		}
	}
}

func TestProjectBlockerRollupServesTheProjectIssueCounts(t *testing.T) {
	t.Parallel()
	project := projectRollupSubject(t, "P1")
	client := &fakeClient{tables: []fakeTable{{match: projectBlockerRollupMatch, rows: [][]any{
		{"github:P1", int64(2), int64(3), int64(1), int64(0)},
	}}}}
	result := readProjectRollup(t, client, contextfabric.FactBlockers, contextfabric.TimeContext{Axis: contextfabric.TemporalCurrent}, project)
	fact := factFor(t, result, project)
	wantInt(t, fact.Fields, "blocked_work_items_current", 2)
	wantInt(t, fact.Fields, "blocker_dependencies_current", 3)
	wantInt(t, fact.Fields, "blocker_dependencies_excluded_by_status_current", 1)
	if got := fact.Fields["blocker_status_basis"]; got.String == nil || *got.String != "open" {
		t.Fatalf("blocker_status_basis = %#v, want open", got)
	}
}

type blockerRemovedLinksClient struct {
	*fakeClient
	scanErr error
}

const blockerRemovedLinksMatch = "AS removed\n"

func (c blockerRemovedLinksClient) Query(ctx context.Context, statement string, bindings []contextpacket.ClickHouseBinding) (contextpacket.ClickHouseRowScanner, error) {
	rows, err := c.fakeClient.Query(ctx, statement, bindings)
	if err == nil && c.scanErr != nil && strings.Contains(statement, blockerRemovedLinksMatch) {
		return blockerRemovedLinksScanError{rows, c.scanErr}, nil
	}
	return rows, err
}

type blockerRemovedLinksScanError struct {
	contextpacket.ClickHouseRowScanner
	err error
}

func (r blockerRemovedLinksScanError) Scan(...any) error { return r.err }

func TestBlockerRemovedLinksReadFailuresWarnAndCountWithoutChangingFacts(t *testing.T) {
	const orgID = "org-removed-links-test"
	const metricCell = "acr_telemetry_read_failures_total{read=blocker_removed_links}"
	project := projectRollupSubject(t, "P1")
	read := func(t *testing.T, options devhealthfacts.ProviderOptions, queryErr, scanErr error) contextfabric.FactProviderResult {
		t.Helper()
		client := blockerRemovedLinksClient{fakeClient: &fakeClient{tables: []fakeTable{
			{match: blockerRemovedLinksMatch, rows: [][]any{{"github", int64(2)}}, err: queryErr},
			{match: projectBlockerRollupMatch, rows: [][]any{{"github:P1", int64(2), int64(3), int64(1), int64(0)}}},
		}}, scanErr: scanErr}
		provider := findProvider(t, devhealthfacts.NewProvidersWithOptions(client, options), contextfabric.FactBlockers)
		result, err := provider.ReadFacts(context.Background(), storage.Principal{OrgID: orgID, RepositoryScopes: []string{"*"}}, contextfabric.FactQuery{
			Kind: contextfabric.FactBlockers, Subjects: []contextfabric.SubjectRef{project},
			Time: contextfabric.TimeContext{Axis: contextfabric.TemporalCurrent},
		})
		if err != nil {
			t.Fatalf("ReadFacts: %v", err)
		}
		return result
	}
	for _, cell := range []struct {
		name              string
		queryErr, scanErr error
		errorType         string
		clickhouseCode    string
	}{
		{name: "query", queryErr: &clickhousedriver.Exception{Code: 60, Message: "private query error text"}, errorType: "*proto.Exception", clickhouseCode: "clickhouse_code=60"},
		{name: "scan", scanErr: errors.New("private scan error text"), errorType: "*errors.errorString"},
	} {
		t.Run(cell.name, func(t *testing.T) {
			logs := captureSlog(t)
			metrics, collect := hostedmetricstest.New(t, hostedmetrics.Vocabularies{})
			options := devhealthfacts.ProviderOptions{Metrics: metrics}
			want := read(t, options, nil, nil)
			wantInt(t, factFor(t, want, project).Fields, "blocked_work_items_current", 2)
			if got := collect(); len(got) != 0 {
				t.Errorf("successful read metric cells = %v, want none", got)
			}
			logs.Reset()
			if got := read(t, options, cell.queryErr, cell.scanErr); !reflect.DeepEqual(got, want) {
				t.Errorf("failure changed blocker result: got %+v, want %+v", got, want)
			}

			line := strings.TrimSpace(logs.String())
			if strings.Count(line, "devhealthfacts.read_failed") != 1 || strings.Contains(line, "\n") ||
				!strings.Contains(line, `level=WARN msg=devhealthfacts.read_failed action="query blocker removed links"`) ||
				!strings.Contains(line+" ", " error_type="+cell.errorType+" ") {
				t.Errorf("read log = %q, want one WARN with the action and error_type=%s", line, cell.errorType)
			}
			if strings.Contains(line, "private ") || strings.Contains(line, orgID) || strings.Contains(line, "org_id") {
				t.Errorf("read log leaked error text or organization: %q", line)
			}
			if cell.clickhouseCode != "" && !strings.Contains(line, cell.clickhouseCode) ||
				cell.clickhouseCode == "" && strings.Contains(line, "clickhouse_code=") {
				t.Errorf("read log = %q, want ClickHouse code attribute %q", line, cell.clickhouseCode)
			}
			if got := collect(); !maps.Equal(got, map[string]int64{metricCell: 1}) {
				t.Errorf("failure metric cells = %v, want %s = 1", got, metricCell)
			}
		})
	}
}

// Every work_items read of a project rollup statement is narrowed to the ids
// a link row or a blocker edge names, or is the requested projects' candidate
// id read (no FINAL, by project join key), and none reads the whole
// organization.
func TestProjectRollupStatementsReadWorkItemsOnlyForNamedIDs(t *testing.T) {
	t.Parallel()
	project := projectRollupSubject(t, "P1")
	client := &fakeClient{}
	readProjectRollup(t, client, contextfabric.FactPullRequests, contextfabric.TimeContext{Axis: contextfabric.TemporalCurrent}, project)
	readProjectRollup(t, client, contextfabric.FactBlockers, contextfabric.TimeContext{Axis: contextfabric.TemporalCurrent}, project)
	seen := 0
	for _, query := range client.queries {
		statement := strings.Join(strings.Fields(query.statement), " ")
		if !strings.Contains(statement, projectPullRequestRollupMatch) && !strings.Contains(statement, projectBlockerRollupMatch) {
			continue
		}
		seen++
		for offset := strings.Index(statement, "FROM work_items"); offset >= 0; {
			where := sameLevelWhereClause(statement[offset+len("FROM work_items"):])
			if !strings.Contains(where, "work_item_id IN") && !strings.Contains(where, "(provider, project_id) IN (SELECT provider, join_key FROM") {
				t.Fatalf("a work_items read is not narrowed to named ids (WHERE %q) in: %s", where, statement)
			}
			next := strings.Index(statement[offset+1:], "FROM work_items")
			if next < 0 {
				break
			}
			offset += next + 1
		}
		if strings.Contains(statement, "LEFT JOIN work_items") {
			t.Fatalf("statement joins the whole work_items table: %s", statement)
		}
	}
	if seen != 2 {
		t.Fatalf("project rollup statements seen = %d, want 2 (measurement did not happen)", seen)
	}
}

// sameLevelWhereClause returns the WHERE clause of the SELECT whose FROM the
// text follows: the first WHERE at the same parenthesis depth, up to the end
// of that SELECT.
func sameLevelWhereClause(text string) string {
	depth, start := 0, -1
	for i := 0; i < len(text); i++ {
		switch text[i] {
		case '(':
			depth++
		case ')':
			depth--
			if depth < 0 {
				if start >= 0 {
					return text[start:i]
				}
				return ""
			}
		}
		if depth != 0 {
			continue
		}
		if start < 0 && strings.HasPrefix(text[i:], "WHERE ") {
			start = i
		} else if start >= 0 && (strings.HasPrefix(text[i:], "GROUP BY ") || strings.HasPrefix(text[i:], "ORDER BY ")) {
			return text[start:i]
		}
	}
	if start >= 0 {
		return text[start:]
	}
	return ""
}

// A project rollup field is a count, never a score: pull request counts are
// aggregates over every linked pull request, blocker counts are over the
// caller's authorized items.
func TestProjectRollupDeclarationMarks(t *testing.T) {
	t.Parallel()
	for kind, mark := range map[contextfabric.FactKind]string{contextfabric.FactPullRequests: "aggregate", contextfabric.FactBlockers: "caller_scoped"} {
		capability := findProvider(t, devhealthfacts.NewProviders(&fakeClient{}), kind).Capability()
		counts := 0
		for _, field := range capability.Fields {
			if len(field.SubjectKinds) != 1 || field.SubjectKinds[0] != contextfabric.SubjectProject {
				continue
			}
			if field.Score {
				t.Errorf("%s %s: a project rollup field is a count, never a score", kind, field.Name)
			}
			if field.Type != contextfabric.FactFieldInteger {
				continue
			}
			counts++
			if (mark == "aggregate" && !field.Aggregate) || (mark == "caller_scoped" && !field.CallerScoped) {
				t.Errorf("%s %s: Aggregate=%v CallerScoped=%v, want %s", kind, field.Name, field.Aggregate, field.CallerScoped, mark)
			}
		}
		if counts == 0 {
			t.Fatalf("%s declares no project count", kind)
		}
	}
}
