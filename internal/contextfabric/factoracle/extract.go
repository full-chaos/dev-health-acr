package factoracle

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric/devhealthschema"
	"github.com/full-chaos/dev-health-acr/internal/outboundhttp"
)

// Window is the one extract window: [Start, End), both UTC midnights.
type Window struct {
	Start time.Time `json:"start"`
	End   time.Time `json:"end"`
}

// MaxWindowDays bounds the extract window.
const MaxWindowDays = 31

// Validate refuses a window that is not whole UTC days or is too long.
func (w Window) Validate() error {
	if !w.Start.Before(w.End) {
		return fmt.Errorf("window start must be before its end")
	}
	for _, t := range []time.Time{w.Start, w.End} {
		if t.Location() != time.UTC || !t.Equal(t.Truncate(24*time.Hour)) {
			return fmt.Errorf("window bounds must be UTC midnights")
		}
	}
	if w.End.Sub(w.Start) > MaxWindowDays*24*time.Hour {
		return fmt.Errorf("window is longer than %d days", MaxWindowDays)
	}
	return nil
}

func (w Window) startDate() string { return w.Start.Format("2006-01-02") }
func (w Window) endDate() string   { return w.End.Format("2006-01-02") }

// lastDay is the last whole day inside the window.
func (w Window) lastDay() string { return w.End.Add(-24 * time.Hour).Format("2006-01-02") }

// columnRule says what the scrubber does with one column.
type columnRule int

const (
	ruleKeep columnRule = iota + 1
	ruleOrg
	ruleUUID
	ruleTeam
	ruleWorkScope
	ruleWorkUnit
	ruleRun
	ruleNode
	ruleSlug
	ruleHash
	ruleDrop
	ruleDropArray
	ruleEvidence
	ruleScopeID
	// ruleTaxonomyMap: a map keyed by terms of the investment taxonomy. A key
	// of another shape than a taxonomy identifier is replaced by a token.
	ruleTaxonomyMap
)

// tableSpec is one extracted table: its row predicate (the org predicate is
// always added) and one rule per column the fact readers select. The column
// list itself is devhealthschema.ProductionColumns, the declaration the fact
// reader fixtures are built from; a declared column with no rule here stops
// the capture.
type tableSpec struct {
	Table string
	// Where uses {start:String} and {end:String} (YYYY-MM-DD) and
	// {org:String}.
	Where string
	// OrderBy and LimitBy keep the first row of each LimitBy group.
	OrderBy string
	LimitBy string
	Rules   map[string]columnRule
}

const unitsInWindow = `work_unit_id IN (
	SELECT work_unit_id FROM work_unit_investments
	WHERE org_id = {org:String}
	  AND to_ts >= toDateTime64({start:String}, 3, 'UTC')
	  AND to_ts < toDateTime64({end:String}, 3, 'UTC'))`

// extractTables are the tables the value-compared pairs read.
var extractTables = []tableSpec{
	{Table: tableWorkUnitInvestments, Where: unitsInWindow, Rules: map[string]columnRule{
		"work_unit_id": ruleWorkUnit, "from_ts": ruleKeep, "to_ts": ruleKeep, "repo_id": ruleUUID, "effort_value": ruleKeep,
		"theme_distribution_json": ruleTaxonomyMap, "subcategory_distribution_json": ruleTaxonomyMap, "structural_evidence_json": ruleEvidence,
		"categorization_status": ruleKeep, "computed_at": ruleKeep, "org_id": ruleOrg,
	}},
	{Table: tableWorkUnitSupersessions, Where: strings.Replace(unitsInWindow, "work_unit_id IN", "superseded_work_unit_id IN", 1), Rules: map[string]columnRule{
		"org_id": ruleOrg, "superseded_work_unit_id": ruleWorkUnit, "superseded_at": ruleKeep,
	}},
	{Table: tableWorkUnitMembershipRuns, Where: "1", Rules: map[string]columnRule{
		"org_id": ruleOrg, "run_id": ruleRun, "completed_at": ruleKeep,
	}},
	// One membership row per work unit of the latest complete run is enough
	// for the scope filter, which reads DISTINCT work_unit_id of that run.
	{Table: tableWorkUnitMembership, LimitBy: "work_unit_id",
		Where: unitsInWindow + ` AND run_id = (SELECT argMax(run_id, completed_at) FROM work_unit_membership_runs WHERE org_id = {org:String})`,
		Rules: map[string]columnRule{
			"org_id": ruleOrg, "node_type": ruleKeep, "node_id": ruleNode, "work_unit_id": ruleWorkUnit, "category_kind": ruleKeep,
			"category": ruleHash, "computed_at": ruleKeep, "run_id": ruleRun,
		}},
	{Table: tableRepos, Where: "1", Rules: map[string]columnRule{
		"id": ruleUUID, "repo": ruleSlug, "ref": ruleDrop, "created_at": ruleKeep, "tags": ruleDrop, "last_synced": ruleKeep,
		"org_id": ruleOrg, "provider": ruleKeep,
	}},
	{Table: tableTeams, Where: "1", Rules: map[string]columnRule{
		"id": ruleTeam, "name": ruleHash, "description": ruleDrop, "updated_at": ruleKeep, "org_id": ruleOrg, "provider": ruleKeep,
		"native_team_key": ruleDrop, "project_keys": ruleDropArray, "is_active": ruleKeep, "gone_at": ruleDrop, "last_synced": ruleKeep,
	}},
	// Ownership rows that ended before the window can match no read of it.
	// The source writes one more row, equal but for valid_from and
	// updated_at, at every sync; of such rows the earliest is valid whenever
	// a later one is, so it alone decides every read.
	//
	// share (CHAOS-12691) is in the group: rows that differ in their share
	// are not one row. A changed share is a new version of the row under the
	// same sorting key (same valid_from, newer updated_at; ops
	// team-attribution.md section 1.1), so of one valid_from the NEWEST
	// version is kept, the one FINAL keeps. A capture taken before share was
	// captured holds no share key; the store reads it as NULL (not measured).
	{Table: tableTeamRepoOwnership, Where: "valid_to IS NULL OR valid_to >= toDateTime64({start:String}, 3, 'UTC')",
		OrderBy: "valid_from ASC, updated_at DESC",
		LimitBy: "provider, team_id, repo_id, repo_full_name, match_type, source, is_primary, specificity, priority, valid_to, share",
		Rules: map[string]columnRule{
			"org_id": ruleOrg, "provider": ruleKeep, "team_id": ruleTeam, "repo_id": ruleUUID, "repo_full_name": ruleSlug, "match_type": ruleKeep,
			"source": ruleKeep, "is_primary": ruleKeep, "specificity": ruleKeep, "priority": ruleKeep, "valid_from": ruleKeep, "valid_to": ruleKeep,
			"updated_at": ruleKeep, "share": ruleKeep,
		}},
	{Table: tableCapacityForecasts, Where: "toDate(computed_at) >= toDate({start:String}) AND toDate(computed_at) < toDate({end:String})", Rules: map[string]columnRule{
		"forecast_id": ruleUUID, "computed_at": ruleKeep, "team_id": ruleTeam, "work_scope_id": ruleWorkScope, "backlog_size": ruleKeep,
		"p50_days": ruleKeep, "throughput_mean": ruleKeep, "throughput_stddev": ruleKeep, "insufficient_history": ruleKeep,
		"high_variance": ruleKeep, "org_id": ruleOrg,
		// CHAOS-12607: the completion forecast's columns, numbers and dates
		// only, so the next capture carries them (CHAOS-12638).
		"simulation_count": ruleKeep, "target_items": ruleKeep, "p85_days": ruleKeep, "p95_days": ruleKeep, "p50_date": ruleKeep, "p85_date": ruleKeep,
		"p95_date": ruleKeep, "completion_days_values": ruleKeep, "completion_days_counts": ruleKeep,
	}},
	{Table: tableCompoundingRiskDaily, Where: "day >= toDate({start:String}) AND day < toDate({end:String})", Rules: map[string]columnRule{
		"org_id": ruleOrg, "day": ruleKeep, "scope": ruleKeep, "scope_id": ruleScopeID, "compounding_risk": ruleKeep, "severity": ruleKeep,
		"churn_norm": ruleKeep, "complexity_norm": ruleKeep, "ownership_norm": ruleKeep, "review_norm": ruleKeep, "w_churn": ruleKeep,
		"w_complexity": ruleKeep, "w_ownership": ruleKeep, "w_review": ruleKeep, "computed_at": ruleKeep,
	}},
	{Table: tableWorkItemMetricsDaily, Where: "day >= toDate({start:String}) AND day < toDate({end:String}) AND row_view IN ('', 'org', 'scope')", Rules: map[string]columnRule{
		"day": ruleKeep, "provider": ruleKeep, "work_scope_id": ruleWorkScope, "team_id": ruleTeam, "items_started": ruleKeep,
		"items_completed": ruleKeep, "wip_count_end_of_day": ruleKeep, "cycle_time_p50_hours": ruleKeep, "cycle_time_p90_hours": ruleKeep,
		"lead_time_p50_hours": ruleKeep, "lead_time_p90_hours": ruleKeep, "wip_age_p50_hours": ruleKeep, "wip_age_p90_hours": ruleKeep,
		"bug_completed_ratio": ruleKeep, "story_points_completed": ruleKeep, "computed_at": ruleKeep, "org_id": ruleOrg,
		"row_view": ruleKeep,
	}},
	{Table: tableEstimateCoverageMetricsDaily, Where: "day >= toDate({start:String}) AND day < toDate({end:String})", Rules: map[string]columnRule{
		"day": ruleKeep, "provider": ruleKeep, "work_scope_id": ruleWorkScope, "team_id": ruleTeam, "estimated_count": ruleKeep,
		"unestimated_count": ruleKeep, "backlog_size": ruleKeep, "ratio": ruleKeep, "computed_at": ruleKeep, "org_id": ruleOrg,
	}},
}

// ExtractTableNames lists the extracted tables, in seeding order.
func ExtractTableNames() []string {
	out := make([]string, 0, len(extractTables))
	for _, spec := range extractTables {
		out = append(out, spec.Table)
	}
	return out
}

// Row is one table row as ClickHouse prints it in JSONEachRow.
type Row map[string]any

// decodeRow reads one JSONEachRow line, numbers kept as json.Number. Every
// extract reader uses it: the venue capture (CaptureExtract), the recorded
// capture (ReadExtract) and the operator's ownership extract
// (LoadOwnershipExtract).
func decodeRow(line []byte) (Row, error) {
	decoded, err := decodeJSON(line)
	if err != nil {
		return nil, fmt.Errorf("a row is not JSON: %v", err)
	}
	row, ok := decoded.(map[string]any)
	if !ok {
		return nil, errors.New("a row is not an object")
	}
	return row, nil
}

// Extract is the rows of the extracted tables.
type Extract struct {
	Tables map[string][]Row
}

// RowQuerier runs a statement with named string parameters and yields the
// first column of every row.
type RowQuerier interface {
	QueryStrings(ctx context.Context, statement string, params map[string]string, each func(string) error) error
}

func declaredColumns(table string) ([]string, error) {
	columns, ok := devhealthschema.ProductionColumns[table]
	if !ok {
		return nil, fmt.Errorf("table %s has no declared columns", table)
	}
	out := make([]string, 0, len(columns))
	for _, c := range columns {
		out = append(out, c.Name)
	}
	return out, nil
}

// checkSpecs proves every declared column of every extract table has a rule
// and no rule names a column that is not declared.
func checkSpecs() error { return checkSpecList(extractTables) }

func checkSpecList(specs []tableSpec) error {
	for _, spec := range specs {
		columns, err := declaredColumns(spec.Table)
		if err != nil {
			return err
		}
		declared := map[string]bool{}
		for _, c := range columns {
			declared[c] = true
			if _, ok := spec.Rules[c]; !ok {
				return fmt.Errorf("table %s: column %s has no scrub rule", spec.Table, c)
			}
		}
		for c := range spec.Rules {
			if !declared[c] {
				return fmt.Errorf("table %s: rule for %s, which is not a declared column", spec.Table, c)
			}
		}
	}
	return nil
}

// CaptureExtract reads the extract tables for one organization and window.
// It runs SELECT statements only. The rows are NOT scrubbed.
func CaptureExtract(ctx context.Context, db RowQuerier, orgID string, window Window) (*Extract, error) {
	if err := window.Validate(); err != nil {
		return nil, err
	}
	if err := checkSpecs(); err != nil {
		return nil, err
	}
	params := map[string]string{"org": orgID, "start": window.startDate(), "end": window.endDate()}
	out := &Extract{Tables: map[string][]Row{}}
	for _, spec := range extractTables {
		columns, _ := declaredColumns(spec.Table)
		statement := "SELECT formatRow('JSONEachRow', " + strings.Join(columns, ", ") + ") FROM " + spec.Table +
			" WHERE org_id = {org:String} AND (" + spec.Where + ")"
		if spec.OrderBy != "" {
			statement += " ORDER BY " + spec.OrderBy
		}
		if spec.LimitBy != "" {
			statement += " LIMIT 1 BY " + spec.LimitBy
		}
		rows := []Row{}
		err := db.QueryStrings(ctx, statement, params, func(line string) error {
			row, derr := decodeRow([]byte(line))
			if derr != nil {
				return fmt.Errorf("table %s: %w", spec.Table, derr)
			}
			rows = append(rows, row)
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("table %s: %w", spec.Table, err)
		}
		out.Tables[spec.Table] = rows
	}
	return out, nil
}

// Scrubbed returns a copy of the extract with every column rule applied.
func (e *Extract) Scrubbed(s *Scrubber) (*Extract, error) {
	if err := checkSpecs(); err != nil {
		return nil, err
	}
	out := &Extract{Tables: map[string][]Row{}}
	for _, spec := range extractTables {
		rows := make([]Row, 0, len(e.Tables[spec.Table]))
		for _, row := range e.Tables[spec.Table] {
			clean := Row{}
			for column, value := range row {
				rule, ok := spec.Rules[column]
				if !ok {
					return nil, fmt.Errorf("table %s: column %s has no scrub rule", spec.Table, column)
				}
				scrubbed, err := scrubValue(s, rule, value, row)
				if err != nil {
					return nil, fmt.Errorf("table %s column %s: %w", spec.Table, column, err)
				}
				clean[column] = scrubbed
			}
			rows = append(rows, clean)
		}
		out.Tables[spec.Table] = rows
	}
	return out, nil
}

func scrubValue(s *Scrubber, rule columnRule, value any, row Row) (any, error) {
	if rule == ruleKeep {
		return value, nil
	}
	if rule == ruleDropArray {
		return []any{}, nil
	}
	if rule == ruleTaxonomyMap && value != nil {
		rv := reflect.ValueOf(value)
		if rv.Kind() != reflect.Map || rv.Type().Key().Kind() != reflect.String {
			return nil, fmt.Errorf("want a map keyed by strings, got %T", value)
		}
		out := make(map[string]any, rv.Len())
		for _, key := range rv.MapKeys() {
			out[taxonomyTerm(s, key.String())] = rv.MapIndex(key).Interface()
		}
		return out, nil
	}
	if value == nil {
		return nil, nil
	}
	text, ok := value.(string)
	if !ok {
		return nil, fmt.Errorf("want a string value, got %T", value)
	}
	switch rule {
	case ruleOrg:
		return s.Org(text)
	case ruleUUID:
		return s.UUID(text), nil
	case ruleTeam:
		return s.Token("team", text), nil
	case ruleWorkScope:
		return s.Token("scope", text), nil
	case ruleWorkUnit:
		return s.Token("wu", text), nil
	case ruleRun:
		if text == "" || text == legacyRunID {
			return text, nil
		}
		return s.Token("run", text), nil
	case ruleNode:
		return s.Token("node", text), nil
	case ruleSlug:
		return s.Slug(text), nil
	case ruleHash:
		return s.Token("h", text), nil
	case ruleDrop:
		return "", nil
	case ruleEvidence:
		return s.Evidence(text), nil
	case ruleScopeID:
		if scope, _ := row["scope"].(string); scope == "repo" {
			return s.UUID(text), nil
		}
		return s.Token("team", text), nil
	default:
		return nil, fmt.Errorf("scrub rule %d is not known", rule)
	}
}

// legacyRunID is the reserved run id of the ops legacy membership marker.
const legacyRunID = "__legacy__"

func extractFile(dir, table string) string { return filepath.Join(dir, table+".jsonl.gz") }

// Write stores the extract, one gzip JSON-lines file per table, rows in a
// stable order.
func (e *Extract) Write(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for _, spec := range extractTables {
		lines := make([]string, 0, len(e.Tables[spec.Table]))
		for _, row := range e.Tables[spec.Table] {
			encoded, err := json.Marshal(row)
			if err != nil {
				return err
			}
			lines = append(lines, string(encoded))
		}
		sort.Strings(lines)
		var buf bytes.Buffer
		zw, _ := gzip.NewWriterLevel(&buf, gzip.BestCompression)
		for _, line := range lines {
			_, _ = zw.Write([]byte(line))
			_, _ = zw.Write([]byte{'\n'})
		}
		if err := zw.Close(); err != nil {
			return err
		}
		if err := os.WriteFile(extractFile(dir, spec.Table), buf.Bytes(), 0o644); err != nil {
			return err
		}
	}
	return nil
}

// ReadExtract loads an extract written by Write. A missing table file is an
// error: an absent table is never read as an empty one.
func ReadExtract(dir string) (*Extract, error) {
	out := &Extract{Tables: map[string][]Row{}}
	for _, spec := range extractTables {
		file, err := os.Open(extractFile(dir, spec.Table))
		if err != nil {
			return nil, err
		}
		zr, err := gzip.NewReader(file)
		if err != nil {
			_ = file.Close()
			return nil, fmt.Errorf("table %s: %w", spec.Table, err)
		}
		rows := []Row{}
		scanner := bufio.NewScanner(zr)
		scanner.Buffer(make([]byte, 0, 1<<20), 64<<20)
		for scanner.Scan() {
			row, derr := decodeRow(scanner.Bytes())
			if derr != nil {
				_ = file.Close()
				return nil, fmt.Errorf("table %s: %w", spec.Table, derr)
			}
			rows = append(rows, row)
		}
		err = scanner.Err()
		_ = file.Close()
		if err != nil {
			return nil, fmt.Errorf("table %s: %w", spec.Table, err)
		}
		out.Tables[spec.Table] = rows
	}
	return out, nil
}

// Clone copies the extract so a case can change rows without touching the
// shared one.
func (e *Extract) Clone() *Extract {
	out := &Extract{Tables: map[string][]Row{}}
	for table, rows := range e.Tables {
		copied := make([]Row, 0, len(rows))
		for _, row := range rows {
			next := Row{}
			for k, v := range row {
				next[k] = v
			}
			copied = append(copied, next)
		}
		out.Tables[table] = copied
	}
	return out
}

// SeedTarget is a ClickHouse HTTP endpoint the extract is loaded into.
type SeedTarget struct {
	// BaseURL is the HTTP interface, for example http://127.0.0.1:8123.
	BaseURL  string
	User     string
	Password string
	Database string
	Client   *http.Client
}

func (t SeedTarget) exec(ctx context.Context, database, statement string, body io.Reader) error {
	_, err := t.query(ctx, database, statement, body)
	return err
}

// query runs one statement and returns the text of the answer.
func (t SeedTarget) query(ctx context.Context, database, statement string, body io.Reader) (string, error) {
	query := url.Values{}
	query.Set("query", statement)
	if database != "" {
		query.Set("database", database)
	}
	if body == nil {
		body = strings.NewReader("")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(t.BaseURL, "/")+"/?"+query.Encode(), body)
	if err != nil {
		return "", err
	}
	req.SetBasicAuth(t.User, t.Password)
	client := outboundhttp.WithTransport(t.Client)
	if client == nil {
		client = &http.Client{Transport: outboundhttp.SharedTransport()}
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	text, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("clickhouse answered %d: %s", resp.StatusCode, strings.TrimSpace(string(text)))
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	return strings.TrimSpace(string(text)), nil
}

// seededEmptyTables are tables a served provider reads that no compared pair
// does: the seeded store creates them empty so the read runs, and the values
// they would qualify are excluded from comparison by factPlan.
// work_item_measure_capability qualifies the flow bug_completed_ratio and
// story_points_completed, both excluded there; empty, the provider serves them
// as capability_unknown. team_project_ownership is read to decide whether a team
// reaches repositories through an owned project; the venue's teams own none, so it
// is created empty. git_pull_requests and work_graph_issue_pr are read to name why a
// team without a work unit has none (pull requests with no admitted link); empty, no team is moved
// to that reason. work_unit_issue_size is read by the investment weight; empty, every unit weighs 1,
// the weight the pairs were recorded under.
//
// devhealthschema:not-a-production-replica the name indexes devhealthschema.ProductionColumns; nothing physical is declared here.
var seededEmptyTables = []string{"work_item_measure_capability", "team_project_ownership", "git_pull_requests", "work_graph_issue_pr", "work_unit_issue_size"}

// Seed creates the database and the extract tables, with the declared
// production types and engines, and loads the rows. ClickHouse parses its own
// JSONEachRow, so no value passes through a Go type on the way in.
//
// The seeded table must hold every row of the extract, as the venue's parts
// held them when they were read. A ReplacingMergeTree collapses the rows of
// one sorting key inside an inserted block (optimize_on_insert), which would
// drop every older generation of a work unit before a reader sees it: the
// insert turns that off, and the row count is read back. A table with one
// part is not merged afterwards.
func (e *Extract) Seed(ctx context.Context, target SeedTarget) error {
	if err := target.exec(ctx, "", "CREATE DATABASE "+target.Database, nil); err != nil {
		return err
	}
	names := ExtractTableNames()
	for _, statement := range devhealthschema.DDL(names...) {
		if err := target.exec(ctx, target.Database, statement, nil); err != nil {
			return err
		}
	}
	for _, statement := range devhealthschema.DDL(seededEmptyTables...) {
		if err := target.exec(ctx, target.Database, statement, nil); err != nil {
			return err
		}
	}
	for _, table := range names {
		rows := e.Tables[table]
		if len(rows) == 0 {
			continue
		}
		var body bytes.Buffer
		for _, row := range rows {
			encoded, err := json.Marshal(row)
			if err != nil {
				return err
			}
			body.Write(encoded)
			body.WriteByte('\n')
		}
		if err := target.exec(ctx, target.Database, "INSERT INTO "+table+" SETTINGS optimize_on_insert = 0 FORMAT JSONEachRow", &body); err != nil {
			return fmt.Errorf("table %s: %w", table, err)
		}
		count, err := target.query(ctx, target.Database, "SELECT count() FROM "+table, nil)
		if err != nil {
			return fmt.Errorf("table %s: %w", table, err)
		}
		if count != fmt.Sprint(len(rows)) {
			return fmt.Errorf("table %s holds %s rows after the load, the extract has %d: the seeded store is not the extract", table, count, len(rows))
		}
	}
	return nil
}
