// Package devhealthschema is the SINGLE declared snapshot of the
// production ClickHouse column types the Context Fabric readers depend on.
//
// It exists because the same type drift bit this codebase twice. CHAOS-3789
// found devhealthsource scanning git_pull_requests.number (UInt32) into an
// *int64, which clickhouse-go rejects outright -- every live row failed
// Scan. CHAOS-3781 codex round 2 then found the IDENTICAL defect surviving
// in devhealthfacts, a different package reading the same column. Both
// times the tests agreed with the bug, because each package hand-authored
// its own fixtures and modeled the column as int64.
//
// One declaration, imported by every guard and fixture, is what stops a
// third occurrence: a fixture cannot disagree with the parity guard when
// both are rendered from this map.
//
// The types are read directly off production ClickHouse via
// system.columns and must not be inferred from a neighbouring table --
// the subtypes genuinely diverge. work_items.created_at is DateTime64(3)
// while git_pull_requests.created_at is DateTime64(3, 'UTC'), and the
// operational_* tables use precision 6 where most use 3. A guessed type
// yields a test that passes against a schema production does not have,
// which is worse than a failing one.
//
// SCOPE: only the columns the readers actually SELECT. Drift in a column
// nobody reads cannot break anything, and declaring all 279 columns of
// these tables would add churn without adding a guarantee.
//
// This package is imported only by tests. It is a normal package rather
// than a _test.go file so that BOTH devhealthsource and devhealthfacts can
// import it -- a declaration inside either package's external test package
// would be unreachable from the other.
package devhealthschema

import (
	"fmt"
	"sort"
	"strings"
)

// Column is one column's name and its exact ClickHouse type string, in the
// form system.columns.type reports it.
type Column struct {
	Name string
	Type string
	// AlsoAccepts lists further types the column may carry in a deployment
	// while a type change rolls out. Type stays the canonical one; every
	// listed type is ALSO a shape the readers must serve, and a fixture is
	// rendered for each (DDLWithColumnType).
	AlsoAccepts []string
	// PendingRollout marks a column a migration adds after readers may
	// already run: a deployment may lack it, so a reader names it only after
	// a column probe, and a fixture is rendered with it (DDL) and without it
	// (DDLWithoutPendingRollout).
	PendingRollout bool
}

// ProductionColumns is the snapshot: table name -> the columns Context
// Fabric reads from it, with production types.
//
// Columns are listed in PRODUCTION POSITION ORDER, not alphabetically:
// a fixture rendered from this map is then a positional replica of the
// real table, so a seed that lists values without naming columns lands
// them where production would.
//
// Read from dev-health-clickhouse-1 (database `default`) on 2026-08-13;
// CHAOS-3833's embed-text columns (work_items type/native_team_key/
// project_name/labels, git_pull_requests.body, ci_pipeline_runs.
// pipeline_name, repos.tags, teams.project_keys,
// operational_incidents.description) read the same way on 2026-08-14.
// Regenerate with the query in this package's doc, and see
// devhealthsource's freshness test, which fails when production drifts
// from what is declared here.
var ProductionColumns = map[string][]Column{
	// Six tables and their ENGINE come from ops baseline/head.json through cmd/pinopsbaseline
	// (testdata/ops_baseline_pinned_tables.sql); TestOpsBaselinePinnedTablesMatchTheDeclaration
	// fails on any hand edit.
	"ai_workflow_artifact_edges": {
		{Name: "edge_id", Type: "String"},
		{Name: "org_id", Type: "UUID"},
		{Name: "run_id", Type: "String"},
		{Name: "artifact_type", Type: "LowCardinality(String)"},
		{Name: "artifact_id", Type: "String"},
		{Name: "provider", Type: "LowCardinality(String)"},
		{Name: "repo_id", Type: "Nullable(UUID)"},
		{Name: "confidence", Type: "Float32"},
		{Name: "source", Type: "LowCardinality(String)"},
		{Name: "evidence", Type: "String"},
		{Name: "observed_at", Type: "DateTime64(3, 'UTC')"},
		{Name: "computed_at", Type: "DateTime64(3, 'UTC') DEFAULT now64()"},
	},
	"ai_workflow_runs": {
		{Name: "run_id", Type: "String"},
		{Name: "org_id", Type: "UUID"},
		{Name: "provider", Type: "LowCardinality(String)"},
		{Name: "run_kind", Type: "LowCardinality(String)"},
		{Name: "status", Type: "Nullable(String)"},
		{Name: "tool", Type: "Nullable(String)"},
		{Name: "model", Type: "Nullable(String)"},
		{Name: "actor", Type: "Nullable(String)"},
		{Name: "repo_id", Type: "Nullable(UUID)"},
		{Name: "prompts_redacted", Type: "Bool"},
		{Name: "prompt_hash", Type: "Nullable(String)"},
		{Name: "prompt_length", Type: "Nullable(UInt32)"},
		{Name: "started_at", Type: "Nullable(DateTime64(3, 'UTC'))"},
		{Name: "completed_at", Type: "Nullable(DateTime64(3, 'UTC'))"},
		{Name: "observed_at", Type: "DateTime64(3, 'UTC')"},
		{Name: "metadata", Type: "String"},
		{Name: "computed_at", Type: "DateTime64(3, 'UTC') DEFAULT now64()"},
	},
	"git_commit_stats": {
		{Name: "repo_id", Type: "UUID"},
		{Name: "commit_hash", Type: "String"},
		{Name: "file_path", Type: "String"},
		{Name: "additions", Type: "Int32"},
		{Name: "deletions", Type: "Int32"},
		{Name: "old_file_mode", Type: "String"},
		{Name: "new_file_mode", Type: "String"},
		{Name: "last_synced", Type: "DateTime64(3, 'UTC')"},
		{Name: "org_id", Type: "String DEFAULT 'default'"},
	},
	"git_commits": {
		{Name: "repo_id", Type: "UUID"},
		{Name: "hash", Type: "String"},
		{Name: "message", Type: "Nullable(String)"},
		{Name: "author_name", Type: "Nullable(String)"},
		{Name: "author_email", Type: "Nullable(String)"},
		{Name: "author_when", Type: "DateTime64(3, 'UTC')"},
		{Name: "committer_name", Type: "Nullable(String)"},
		{Name: "committer_email", Type: "Nullable(String)"},
		{Name: "committer_when", Type: "DateTime64(3, 'UTC')"},
		{Name: "parents", Type: "UInt32"},
		{Name: "last_synced", Type: "DateTime64(3, 'UTC')"},
		{Name: "org_id", Type: "String DEFAULT 'default'"},
		{Name: "source_id", Type: "Nullable(UUID) DEFAULT NULL"},
	},
	"work_graph_edges": {
		{Name: "edge_id", Type: "String"},
		{Name: "source_type", Type: "String"},
		{Name: "source_id", Type: "String"},
		{Name: "target_type", Type: "String"},
		{Name: "target_id", Type: "String"},
		{Name: "edge_type", Type: "String"},
		{Name: "repo_id", Type: "Nullable(UUID)"},
		{Name: "provider", Type: "Nullable(String)"},
		{Name: "provenance", Type: "String"},
		{Name: "confidence", Type: "Float32"},
		{Name: "evidence", Type: "String"},
		{Name: "discovered_at", Type: "DateTime64(3, 'UTC')"},
		{Name: "last_synced", Type: "DateTime64(3, 'UTC')"},
		{Name: "event_ts", Type: "DateTime64(3, 'UTC') DEFAULT now()"},
		{Name: "day", Type: "Date DEFAULT toDate(event_ts)"},
		{Name: "org_id", Type: "String DEFAULT 'default'"},
		{Name: "is_deleted", Type: "UInt8 DEFAULT 0"},
	},
	"work_graph_pr_review_outcome_edges": {
		{Name: "edge_id", Type: "String"},
		{Name: "org_id", Type: "UUID"},
		{Name: "pr_id", Type: "String"},
		{Name: "review_outcome_id", Type: "String"},
		{Name: "outcome", Type: "Nullable(String)"},
		{Name: "provider", Type: "LowCardinality(String)"},
		{Name: "repo_id", Type: "Nullable(UUID)"},
		{Name: "confidence", Type: "Float32"},
		{Name: "source", Type: "LowCardinality(String)"},
		{Name: "evidence", Type: "String"},
		{Name: "observed_at", Type: "DateTime64(3, 'UTC')"},
		{Name: "computed_at", Type: "DateTime64(3, 'UTC') DEFAULT now64()"},
	},
	// CHAOS-12607: the completion forecast read (dev-health-go
	// ReadTeamCompletionForecasts) also SELECTs simulation_count, the P85/P95
	// days, the three dates and migration 101's two completion_days_*
	// arrays. Types and order are dev-health-go v0.38.0's schema, which is ops'
	// baseline at 8dcc0377 plus migration 101. CHAOS-12634 adds target_items
	// (dev-health-go v0.40.0), in its baseline place after backlog_size.
	"capacity_forecasts": {
		{Name: "forecast_id", Type: "String"},
		{Name: "computed_at", Type: "DateTime64(3, 'UTC')"},
		{Name: "team_id", Type: "Nullable(String)"},
		{Name: "work_scope_id", Type: "Nullable(String)"},
		{Name: "backlog_size", Type: "UInt32"},
		{Name: "target_items", Type: "Nullable(UInt32)"},
		{Name: "simulation_count", Type: "UInt32"},
		{Name: "p50_days", Type: "Nullable(UInt16)"},
		{Name: "p85_days", Type: "Nullable(UInt16)"},
		{Name: "p95_days", Type: "Nullable(UInt16)"},
		{Name: "p50_date", Type: "Nullable(Date)"},
		{Name: "p85_date", Type: "Nullable(Date)"},
		{Name: "p95_date", Type: "Nullable(Date)"},
		{Name: "throughput_mean", Type: "Float64"},
		{Name: "throughput_stddev", Type: "Float64"},
		{Name: "insufficient_history", Type: "UInt8"},
		{Name: "high_variance", Type: "UInt8"},
		{Name: "org_id", Type: "String"},
		{Name: "completion_days_values", Type: "Array(UInt16)"},
		{Name: "completion_days_counts", Type: "Array(UInt32)"},
	},
	"ci_pipeline_runs": {
		{Name: "repo_id", Type: "UUID"},
		{Name: "run_id", Type: "String"},
		{Name: "status", Type: "Nullable(String)"},
		{Name: "started_at", Type: "DateTime64(3, 'UTC')"},
		{Name: "finished_at", Type: "Nullable(DateTime64(3, 'UTC'))"},
		{Name: "last_synced", Type: "DateTime64(3, 'UTC')"},
		{Name: "org_id", Type: "String"},
		// CHAOS-3833: pipeline_name sits at production position 9 --
		// AFTER org_id (8) and before branch (17); several unread columns
		// between them are omitted per this package's scope rule.
		{Name: "pipeline_name", Type: "Nullable(String)"},
		{Name: "branch", Type: "Nullable(String)"},
	},
	"compounding_risk_daily": {
		{Name: "org_id", Type: "String"},
		{Name: "day", Type: "Date"},
		{Name: "scope", Type: "Enum8('repo' = 1, 'team' = 2)"},
		{Name: "scope_id", Type: "String"},
		{Name: "compounding_risk", Type: "Nullable(Float64)"},
		{Name: "severity", Type: "Enum8('unknown' = 0, 'low' = 1, 'elevated' = 2, 'high' = 3)"},
		// CHAOS-4418: the formula's own 4 normalized components sit at
		// production positions 7-10, immediately after severity -- health.go's
		// readScope now reads these to build the risk_rules per-component
		// breakdown.
		{Name: "churn_norm", Type: "Nullable(Float64)"},
		{Name: "complexity_norm", Type: "Nullable(Float64)"},
		{Name: "ownership_norm", Type: "Nullable(Float64)"},
		{Name: "review_norm", Type: "Nullable(Float64)"},
		// positions 11-16 (rework_churn, complexity_delta, bus_factor,
		// ownership_gini, single_owner_ratio, review_latency_p90h) are the
		// RAW inputs behind the norms above -- unread, omitted per this
		// package's scope rule.
		{Name: "w_churn", Type: "Float64"},
		{Name: "w_complexity", Type: "Float64"},
		{Name: "w_ownership", Type: "Float64"},
		{Name: "w_review", Type: "Float64"},
		// positions 21-22 (threshold_elevated, threshold_high) bound the
		// COMBINED compounding_risk score, not any one component -- unread,
		// omitted per this package's scope rule.
		{Name: "computed_at", Type: "DateTime"},
	},
	"deployments": {
		{Name: "repo_id", Type: "UUID"},
		{Name: "deployment_id", Type: "String"},
		{Name: "status", Type: "Nullable(String)"},
		{Name: "environment", Type: "Nullable(String)"},
		{Name: "started_at", Type: "Nullable(DateTime64(3, 'UTC'))"},
		{Name: "finished_at", Type: "Nullable(DateTime64(3, 'UTC'))"},
		{Name: "deployed_at", Type: "Nullable(DateTime64(3, 'UTC'))"},
		{Name: "merged_at", Type: "Nullable(DateTime64(3, 'UTC'))"},
		{Name: "pull_request_number", Type: "Nullable(UInt32)"},
		{Name: "pull_request_tier", Type: "LowCardinality(String) DEFAULT ''", PendingRollout: true},
		{Name: "release_ref", Type: "String"},
		{Name: "release_ref_confidence", Type: "Float64"},
		{Name: "last_synced", Type: "DateTime64(3, 'UTC')"},
		{Name: "org_id", Type: "String"},
	},
	"estimate_coverage_metrics_daily": {
		{Name: "day", Type: "Date"},
		{Name: "provider", Type: "String"},
		{Name: "work_scope_id", Type: "String"},
		{Name: "team_id", Type: "Nullable(String)"},
		{Name: "estimated_count", Type: "UInt32"},
		{Name: "unestimated_count", Type: "UInt32"},
		{Name: "backlog_size", Type: "UInt32"},
		{Name: "ratio", Type: "Nullable(Float64)"},
		{Name: "computed_at", Type: "DateTime64(3, 'UTC')"},
		{Name: "org_id", Type: "String"},
	},
	"git_pull_request_reviews": {
		{Name: "repo_id", Type: "UUID"},
		{Name: "number", Type: "UInt32"},
		{Name: "review_id", Type: "String"},
		{Name: "state", Type: "String"},
		{Name: "submitted_at", Type: "DateTime64(3, 'UTC')"},
		{Name: "last_synced", Type: "DateTime64(3, 'UTC')"},
		{Name: "org_id", Type: "String"},
	},
	"git_pull_requests": {
		{Name: "repo_id", Type: "UUID"},
		{Name: "number", Type: "UInt32"},
		{Name: "title", Type: "Nullable(String)"},
		// CHAOS-3833: body is production position 4, between title and
		// state.
		{Name: "body", Type: "Nullable(String)"},
		{Name: "state", Type: "Nullable(String)"},
		{Name: "created_at", Type: "DateTime64(3, 'UTC')"},
		{Name: "merged_at", Type: "Nullable(DateTime64(3, 'UTC'))"},
		{Name: "closed_at", Type: "Nullable(DateTime64(3, 'UTC'))"},
		{Name: "head_branch", Type: "Nullable(String)"},
		{Name: "base_branch", Type: "Nullable(String)"},
		{Name: "last_synced", Type: "DateTime64(3, 'UTC')"},
		{Name: "org_id", Type: "String"},
	},
	// ic_landscape_rolling_30d is CHAOS-4364's LandscapeProvider's read
	// (landscape.go) -- its first reader in this package. repo_id and
	// identity_id are unread by the provider but ARE part of the live
	// ORDER BY (see EngineFull below), so CREATE TABLE requires them
	// declared regardless of read-scope, same as team_project_ownership's
	// source/valid_from. Read live off the kiac trial ClickHouse
	// (system.columns via kubectl exec, 2026-08-27).
	"ic_landscape_rolling_30d": {
		{Name: "repo_id", Type: "UUID"},
		{Name: "as_of_day", Type: "Date"},
		{Name: "identity_id", Type: "String"},
		{Name: "team_id", Type: "LowCardinality(String)"},
		{Name: "map_name", Type: "LowCardinality(String)"},
		{Name: "x_raw", Type: "Float64"},
		{Name: "y_raw", Type: "Float64"},
		{Name: "x_norm", Type: "Float64"},
		{Name: "y_norm", Type: "Float64"},
		{Name: "churn_loc_30d", Type: "UInt64"},
		{Name: "delivery_units_30d", Type: "UInt32"},
		{Name: "cycle_p50_30d_hours", Type: "Float64", AlsoAccepts: []string{"Nullable(Float64)"}},
		{Name: "wip_max_30d", Type: "UInt32"},
		{Name: "computed_at", Type: "DateTime"},
		{Name: "org_id", Type: "String"},
	},
	"operational_incidents": {
		{Name: "org_id", Type: "String"},
		{Name: "source_version_at", Type: "DateTime64(6, 'UTC')"},
		// Ops migration 067 (ordering contract 2). acr DDL DEFAULTs are
		// test-seed only; acr never inserts in prod. TEST DDL: the revision
		// follows source_version_at and the ingest order follows last_synced,
		// so a fixture that writes a later version without them still reads
		// it as the current row (CurrentOperationalIncidents).
		{Name: "source_revision", Type: "UInt128 DEFAULT toUInt128(toUnixTimestamp64Micro(source_version_at))"},
		{Name: "source_conflict_key", Type: "String"},
		{Name: "ingest_revision", Type: "UInt128 DEFAULT toUInt128(toUnixTimestamp64Micro(last_synced))"},
		{Name: "id", Type: "String"},
		{Name: "source_url", Type: "Nullable(String)"},
		{Name: "source_event_at", Type: "Nullable(DateTime64(6, 'UTC'))"},
		{Name: "observed_at", Type: "DateTime64(6, 'UTC')"},
		{Name: "last_synced", Type: "DateTime64(6, 'UTC')"},
		{Name: "raw_status", Type: "Nullable(String)"},
		{Name: "raw_severity", Type: "Nullable(String)"},
		{Name: "normalized_status", Type: "Nullable(String)"},
		{Name: "normalized_severity", Type: "Nullable(String)"},
		{Name: "relationship_confidence", Type: "Nullable(Float64)"},
		{Name: "service_id", Type: "Nullable(String)"},
		{Name: "title", Type: "String"},
		// CHAOS-3833: description is production position 26, between
		// title (25) and started_at (27). 0% populated in live data today
		// but the natural incident payload when a real provider ships --
		// see the incident template in the embed-text spec.
		{Name: "description", Type: "Nullable(String)"},
		{Name: "started_at", Type: "Nullable(DateTime64(6, 'UTC'))"},
		{Name: "resolved_at", Type: "Nullable(DateTime64(6, 'UTC'))"},
		{Name: "is_deleted", Type: "UInt8"},
		{Name: "deleted_at", Type: "Nullable(DateTime64(6, 'UTC'))"},
	},
	"operational_service_repository_mappings": {
		{Name: "org_id", Type: "String"},
		{Name: "source_version_at", Type: "DateTime64(6, 'UTC')"},
		// Ops migration 067 (ordering contract 2). acr DDL DEFAULTs are
		// test-seed only; acr never inserts in prod. TEST DDL: both revisions
		// follow source_version_at, so a fixture that writes a later version
		// without them still reads it as the current row
		// (CurrentServiceRepositoryMappings).
		{Name: "source_revision", Type: "UInt128 DEFAULT toUInt128(toUnixTimestamp64Micro(source_version_at))"},
		{Name: "source_conflict_key", Type: "String"},
		{Name: "ingest_revision", Type: "UInt128 DEFAULT toUInt128(toUnixTimestamp64Micro(source_version_at))"},
		{Name: "id", Type: "String"},
		// The write time of the mapping's revision, an ended mapping's
		// included: the incident projection's cursor follows it. TEST DDL:
		// it defaults to source_version_at.
		{Name: "last_synced", Type: "DateTime64(6, 'UTC') DEFAULT source_version_at"},
		{Name: "relationship_provenance", Type: "Nullable(String)"},
		{Name: "relationship_confidence", Type: "Nullable(Float64)"},
		{Name: "service_id", Type: "String"},
		{Name: "repo_id", Type: "Nullable(UUID)"},
		{Name: "valid_from", Type: "Nullable(DateTime64(6, 'UTC'))"},
		{Name: "valid_to", Type: "Nullable(DateTime64(6, 'UTC'))"},
		{Name: "is_active", Type: "UInt8"},
	},
	"recommendations_daily": {
		{Name: "team_id", Type: "LowCardinality(String)"},
		{Name: "org_id", Type: "String"},
		{Name: "rule_id", Type: "LowCardinality(String)"},
		{Name: "rule_version", Type: "LowCardinality(String)"},
		{Name: "window_start", Type: "Date"},
		{Name: "window_end", Type: "Date"},
		{Name: "fired", Type: "Bool"},
		{Name: "severity", Type: "LowCardinality(String)"},
		{Name: "title", Type: "String"},
		{Name: "rationale", Type: "String"},
		{Name: "success_criterion", Type: "String"},
		{Name: "computed_at", Type: "DateTime64(3, 'UTC')"},
	},
	"repo_metrics_daily": {
		{Name: "repo_id", Type: "UUID"},
		{Name: "day", Type: "Date"},
		{Name: "commits_count", Type: "UInt32"},
		{Name: "prs_merged", Type: "UInt32"},
		{Name: "median_pr_cycle_hours", Type: "Float64"},
		// CHAOS-4364: FlowProvider's readRepositoryFlow (flow.go) reads
		// these five PR pickup/review-timing columns off the SAME table
		// metrics.go already declared above -- a distinct column set, no
		// conflict. Positions 11-15 on a migrated ClickHouse.
		{Name: "prs_with_first_review", Type: "UInt32"},
		{Name: "pr_first_review_p50_hours", Type: "Nullable(Float64)"},
		{Name: "pr_first_review_p90_hours", Type: "Nullable(Float64)"},
		{Name: "pr_review_time_p50_hours", Type: "Nullable(Float64)"},
		{Name: "pr_pickup_time_p50_hours", Type: "Nullable(Float64)"},
		{Name: "mttr_hours", Type: "Nullable(Float64)"},
		{Name: "change_failure_rate", Type: "Float64", AlsoAccepts: []string{"Nullable(Float64)"}},
		{Name: "computed_at", Type: "DateTime('UTC')"},
		{Name: "bus_factor", Type: "UInt32"},
		{Name: "code_ownership_gini", Type: "Float64"},
		{Name: "org_id", Type: "String"},
		// ops migration 112: revert_rate is reverted / merged pull requests,
		// NULL where nothing was measured. change_failure_rate above is the
		// deprecated revert ratio with a forced denominator; no reader reads
		// it, it stays declared so the table replica keeps its column.
		{Name: "revert_rate", Type: "Nullable(Float64)"},
	},
	// ops migration 112: the stored inputs of the incident-based change
	// failure rate, one row per repository and day with a deployment or an
	// incident; ReplacingMergeTree(computed_at), read with FINAL.
	"repo_change_failure_daily": {
		{Name: "org_id", Type: "String"},
		{Name: "repo_id", Type: "UUID"},
		{Name: "day", Type: "Date"},
		{Name: "deployments_count", Type: "UInt32"},
		{Name: "failed_deployments_native", Type: "UInt32"},
		{Name: "failed_deployments_heuristic", Type: "UInt32"},
		{Name: "incidents_direct", Type: "UInt32"},
		{Name: "incidents_via_deployment", Type: "UInt32"},
		{Name: "computed_at", Type: "DateTime64(3, 'UTC')"},
		// ops migration 125, rolled on its own schedule: deployments with a
		// failed status and no incident link, and deployments with a
		// terminal status. DEFAULT 0 on rows written before it.
		{Name: "failed_deployments_status", Type: "UInt32", PendingRollout: true},
		{Name: "deployments_status_known", Type: "UInt32", PendingRollout: true},
	},
	// CHAOS-4347: team_metrics_daily/cicd_metrics_daily/deploy_metrics_daily
	// read live from the kiac trial ClickHouse (system.columns, 2026-08-26)
	// via `kubectl exec` into the trial-clickhouse pod (ns acr-trial-data),
	// not inferred from the ops migration files -- this package's own doc
	// comment requires reading types off production, and a migration file
	// does not show later ALTERs. Positions match `system.columns.position`
	// as read live.
	"team_metrics_daily": {
		{Name: "day", Type: "Date"},
		{Name: "team_id", Type: "LowCardinality(String)"},
		{Name: "team_name", Type: "String"},
		// ops migration 124 widens the three team counters to Float64 (a
		// co-owning team holds a share of a repository's counts). ACR and ops
		// roll independently, so a deployment may carry either type and the
		// readers serve both.
		{Name: "commits_count", Type: "UInt32", AlsoAccepts: []string{"Float64"}},
		{Name: "after_hours_commits_count", Type: "UInt32", AlsoAccepts: []string{"Float64"}},
		{Name: "weekend_commits_count", Type: "UInt32", AlsoAccepts: []string{"Float64"}},
		{Name: "after_hours_commit_ratio", Type: "Float64"},
		{Name: "weekend_commit_ratio", Type: "Float64"},
		{Name: "computed_at", Type: "DateTime64(6, 'UTC')"},
		{Name: "org_id", Type: "String"},
		// repo_id: one row per (org, team, repo, day); legacy rows are the
		// one '' bucket (ops migration 080 ADD COLUMN, appended last;
		// computed_at widened to DateTime64(6) by the same migration).
		{Name: "repo_id", Type: "String"},
	},
	"cicd_metrics_daily": {
		{Name: "repo_id", Type: "UUID"},
		{Name: "day", Type: "Date"},
		{Name: "pipelines_count", Type: "UInt32"},
		{Name: "success_rate", Type: "Float64"},
		{Name: "avg_duration_minutes", Type: "Nullable(Float64)"},
		{Name: "p90_duration_minutes", Type: "Nullable(Float64)"},
		{Name: "avg_queue_minutes", Type: "Nullable(Float64)"},
		{Name: "computed_at", Type: "DateTime('UTC')"},
		{Name: "org_id", Type: "String"},
	},
	"deploy_metrics_daily": {
		{Name: "repo_id", Type: "UUID"},
		{Name: "day", Type: "Date"},
		{Name: "deployments_count", Type: "UInt32"},
		{Name: "failed_deployments_count", Type: "UInt32"},
		{Name: "deploy_time_p50_hours", Type: "Nullable(Float64)"},
		{Name: "lead_time_p50_hours", Type: "Nullable(Float64)"},
		{Name: "computed_at", Type: "DateTime('UTC')"},
		{Name: "org_id", Type: "String"},
	},
	"file_hotspot_daily": {
		{Name: "repo_id", Type: "UUID"},
		{Name: "day", Type: "Date"},
		{Name: "file_path", Type: "String"},
		{Name: "churn_loc_30d", Type: "UInt64"},
		{Name: "churn_commits_30d", Type: "UInt32"},
		{Name: "cyclomatic_total", Type: "UInt32"},
		{Name: "cyclomatic_avg", Type: "Float64"},
		{Name: "blame_concentration", Type: "Nullable(Float64)"},
		{Name: "risk_score", Type: "Float64"},
		{Name: "computed_at", Type: "DateTime('UTC')", AlsoAccepts: []string{"DateTime"}},
		{Name: "org_id", Type: "String"},
	},
	"file_complexity_snapshots": {
		{Name: "repo_id", Type: "UUID"},
		{Name: "as_of_day", Type: "Date"},
		{Name: "ref", Type: "String"},
		{Name: "file_path", Type: "String"},
		{Name: "computed_at", Type: "DateTime('UTC')", AlsoAccepts: []string{"DateTime"}},
		{Name: "org_id", Type: "String"},
	},
	"security_alerts": {
		{Name: "repo_id", Type: "UUID"},
		{Name: "alert_id", Type: "String"},
		{Name: "source", Type: "String"},
		{Name: "severity", Type: "Nullable(String)"},
		{Name: "state", Type: "Nullable(String)"},
		{Name: "created_at", Type: "DateTime64(3, 'UTC')"},
		{Name: "last_synced", Type: "DateTime64(3, 'UTC')"},
		{Name: "org_id", Type: "String"},
	},
	"repos": {
		{Name: "id", Type: "UUID"},
		{Name: "repo", Type: "String"},
		{Name: "ref", Type: "Nullable(String)"},
		{Name: "created_at", Type: "DateTime64(3, 'UTC')"},
		// CHAOS-3833: tags is production position 6, between created_at
		// (4; unread settings at 5 omitted) and last_synced (7). A JSON
		// array rendered as a string (e.g. `["github","Go"]`), parsed by
		// the producer -- NOT Array(String), unlike teams.project_keys.
		{Name: "tags", Type: "Nullable(String)"},
		{Name: "last_synced", Type: "DateTime64(3, 'UTC')"},
		{Name: "org_id", Type: "String"},
		{Name: "provider", Type: "String"},
	},
	// work_graph_issue_pr is read by the shared work-item authorization
	// relation's pull-request-link path (dev-health-go
	// readers.WorkItemScopeSQL). Read live off the trial ClickHouse
	// (system.columns + SHOW CREATE TABLE, 2026-09-19): version_rank is
	// MATERIALIZED from provenance and last_synced and is the
	// ReplacingMergeTree version, so FINAL keeps the strongest provenance.
	"work_graph_issue_pr": {
		{Name: "repo_id", Type: "UUID"},
		{Name: "work_item_id", Type: "String"},
		{Name: "pr_number", Type: "UInt32"},
		{Name: "confidence", Type: "Float32"},
		{Name: "provenance", Type: "String"},
		{Name: "evidence", Type: "String"},
		{Name: "last_synced", Type: "DateTime64(3, 'UTC')"},
		{Name: "org_id", Type: "String DEFAULT 'default'"},
		{Name: "version_rank", Type: "UInt64 MATERIALIZED ((multiIf(provenance = 'native', 3, provenance = 'explicit_text', 2, provenance = 'heuristic', 1, 0) + 1) * 1125899906842624) + toUnixTimestamp64Milli(last_synced)"},
	},
	"work_graph_deployment_incident_edges": {
		{Name: "edge_id", Type: "String"},
		{Name: "org_id", Type: "UUID"},
		{Name: "deployment_id", Type: "String"},
		{Name: "incident_id", Type: "String"},
		{Name: "repo_id", Type: "Nullable(UUID)"},
		{Name: "confidence", Type: "Float32"},
		{Name: "source", Type: "LowCardinality(String)"},
		{Name: "evidence", Type: "String"},
		{Name: "observed_at", Type: "DateTime64(3, 'UTC')"},
		{Name: "computed_at", Type: "DateTime64(3, 'UTC')"},
		// ops migration 131 (keyed by repository, one row for each pair): the higher link tier wins whatever the time.
		{Name: "version_rank", Type: "UInt64 MATERIALIZED ((multiIf(source = 'native', 3, source = 'explicit_text', 2, source = 'heuristic', 1, 0) + 1) * 1125899906842624) + toUnixTimestamp64Milli(computed_at)"},
	},
	// From the ops migrations (009_raw_work_items.sql plus 024's org_id), not a
	// live probe: only the columns the status-since reader selects and the
	// sorting key names, in production position order.
	"work_item_transitions": {
		{Name: "repo_id", Type: "UUID"},
		{Name: "work_item_id", Type: "String"},
		{Name: "occurred_at", Type: "DateTime64(3)"},
		{Name: "from_status", Type: "String"},
		{Name: "to_status", Type: "String"},
		{Name: "last_synced", Type: "DateTime64(3)"},
		{Name: "org_id", Type: "String"},
		// ops migration 170_work_item_transitions_tie_ordinal.sql: the sorting
		// key ends with it, so a CREATE TABLE cannot omit it.
		{Name: "tie_ordinal", Type: "UInt32"},
	},
	"work_item_dependencies": {
		{Name: "source_work_item_id", Type: "String"},
		{Name: "target_work_item_id", Type: "String"},
		{Name: "relationship_type", Type: "String"},
		{Name: "relationship_type_raw", Type: "String"},
		{Name: "last_synced", Type: "DateTime64(3)"},
		{Name: "org_id", Type: "String"},
		{Name: "relation_started_at", Type: "Nullable(DateTime64(3))"},
		// ops migration 103_work_item_relation_writer_and_read.sql.
		{Name: "relation_writer", Type: "Nullable(String)"},
	},
	// ops migration 103_work_item_relation_writer_and_read.sql: per item, the
	// latest last_synced of a work_items row written by a pass that reads the
	// item's relations; read it as max(relations_read_at) per item.
	"work_item_relations_read": {
		{Name: "org_id", Type: "String"},
		{Name: "provider", Type: "String"},
		{Name: "work_item_id", Type: "String"},
		{Name: "relations_read_at", Type: "DateTime64(3)"},
	},
	// ops migration work_item_link_reads (CHAOS-14835): per item and link kind,
	// a row for each full read of the item's links; read it as max(read_at)
	// per item. Typed from ops migration 177_work_item_link_reads.sql, not yet
	// from production.
	"work_item_link_reads": {
		{Name: "org_id", Type: "String"},
		{Name: "provider", Type: "String"},
		{Name: "work_item_id", Type: "String"},
		{Name: "link_kind", Type: "LowCardinality(String)"},
		{Name: "read_at", Type: "DateTime64(3, 'UTC')"},
	},
	"work_item_dependency_first_seen": {
		{Name: "org_id", Type: "String"},
		{Name: "source_work_item_id", Type: "String"},
		{Name: "target_work_item_id", Type: "String"},
		{Name: "relationship_type", Type: "String"},
		{Name: "first_seen_at", Type: "SimpleAggregateFunction(min, DateTime64(3))"},
	},
	// CHAOS-3802's four tables. Read off live system.columns the same way
	// every entry above was, and listed in production POSITION order with
	// only the columns this epic's readers SELECT -- plus every column
	// each table's sorting key names, which a CREATE TABLE cannot omit.
	//
	// teams.updated_at genuinely carries NO timezone qualifier --
	// DateTime64(6), not DateTime64(6,'UTC') -- while queryTeams'
	// sincePredicate binds a DateTime64(6,'UTC') parameter against it. The
	// Enum8 columns are spelled out in full for the same reason
	// git_pull_requests.number is UInt32 here: a fake cannot tell you
	// whether Scan survives the real type, and both are read through
	// toString().
	"teams": {
		{Name: "id", Type: "String"},
		{Name: "name", Type: "String"},
		{Name: "description", Type: "Nullable(String)"},
		{Name: "updated_at", Type: "DateTime64(6)"},
		// CHAOS-7263: the INGEST stamp the projection cursor keys on
		// (ops 011_ensure_teams.sql: DEFAULT now(), server insert time);
		// updated_at can be provider-stamped (atlassianteams/write.go).
		// Fixtures that depend on the relative order of this stamp set it
		// explicitly. Positional INSERT ... VALUES in fixtures must name their
		// columns.
		{Name: "last_synced", Type: "DateTime64(6) DEFAULT now()"},
		{Name: "org_id", Type: "String"},
		{Name: "provider", Type: "String"},
		{Name: "native_team_key", Type: "Nullable(String)"},
		// CHAOS-3833: project_keys is production position 12, after
		// native_team_key (10; unread parent_team_id at 11 omitted) and
		// before is_active (14). A real Array(String), scanned as
		// []string.
		{Name: "project_keys", Type: "Array(String)"},
		{Name: "is_active", Type: "UInt8"},
		{Name: "gone_at", Type: "Nullable(DateTime64(6))"},
	},
	// project_membership_transitions is ops migration 077 (CHAOS-4193/4194).
	// The FULL declared column set, not a reader-scoped subset: acr's own
	// producer never queries this table directly (it reads through the
	// project_membership_presence VIEW, ProjectMembershipPresenceViewDDL
	// below), but the view's CTEs reference every column here except actor/
	// source_id/last_synced, so an integration fixture that omitted any of
	// them would fail to even CREATE the view it exists to seed.
	"project_membership_transitions": {
		{Name: "org_id", Type: "String"},
		{Name: "source_id", Type: "Nullable(UUID)"},
		{Name: "repo_id", Type: "UUID"},
		{Name: "subject_kind", Type: "LowCardinality(String)"},
		{Name: "subject_id", Type: "String"},
		{Name: "provider", Type: "LowCardinality(String)"},
		{Name: "from_project_id", Type: "String"},
		{Name: "to_project_id", Type: "String"},
		{Name: "from_project_key", Type: "String"},
		{Name: "to_project_key", Type: "String"},
		{Name: "actor", Type: "String"},
		{Name: "occurred_at", Type: "DateTime64(3)"},
		{Name: "last_synced", Type: "DateTime64(3)"},
		{Name: "event_id", Type: "String"},
		// Ops migration 100: server insert time (DEFAULT now64(3) in
		// production). Fixtures that depend on its order set it explicitly.
		{Name: "ingested_at", Type: "DateTime64(3, 'UTC') DEFAULT now64(3)"},
	},
	"projects": {
		{Name: "id", Type: "String"},
		{Name: "org_id", Type: "String"},
		{Name: "provider", Type: "String"},
		{Name: "project_key", Type: "Nullable(String)"},
		{Name: "name", Type: "String"},
		{Name: "is_active", Type: "UInt8"},
		{Name: "state", Type: "LowCardinality(String)"},
		{Name: "state_source", Type: "LowCardinality(String)"},
		{Name: "target_date", Type: "Nullable(Date)"},
		{Name: "url", Type: "String"},
		{Name: "updated_at", Type: "DateTime64(3, 'UTC')"},
		// CHAOS-7263: ingest stamp (ops 051_team_attribution_dimensions.sql:13,
		// DEFAULT now64(3) in production) the projection cursor keys on.
		// Fixtures that depend on its order set it explicitly.
		{Name: "last_synced", Type: "DateTime64(3, 'UTC') DEFAULT now64(3)"},
	},
	// work_unit_investments (CHAOS-4398) is the canonical WorkUnit
	// theme/subcategory distribution source readTeamThemeMix reads --
	// never the deprecated legacy rule set.
	// Read from dev-health-clickhouse-1 (database `default`) on
	// 2026-08-28, matching the same freshness convention as every other
	// entry above. repo_id/4 (Nullable(UUID)) is read here: the project
	// theme-mix roll-up joins it directly to team_repo_ownership.repo_id,
	// and the team mix sums owned repositories through the same column, never
	// the evidence-JSON/work-item-attribution vote -- verified live against
	// the trial ClickHouse (acr-trial-data, db dh_0906, system.columns).
	// categorization_status/13 (String, ops baseline head.json) is read so the
	// mix leaves out a unit the evidence gate stopped before any model call.
	// Remaining unread production columns (provider/5, effort_metric/6,
	// evidence_quality/11, evidence_quality_band/12,
	// categorization_errors_json/14, categorization_model_version/15,
	// categorization_input_hash/16, categorization_run_id/17,
	// work_unit_type/19, work_unit_name/20) stay omitted, matching this
	// package's own documented scope rule.
	"work_unit_investments": {
		{Name: "work_unit_id", Type: "String"},
		{Name: "from_ts", Type: "DateTime64(3, 'UTC')"},
		{Name: "to_ts", Type: "DateTime64(3, 'UTC')"},
		{Name: "repo_id", Type: "Nullable(UUID)"},
		{Name: "effort_value", Type: "Float64"},
		{Name: "theme_distribution_json", Type: "Map(String, Float64)"},
		{Name: "subcategory_distribution_json", Type: "Map(String, Float64)"},
		{Name: "structural_evidence_json", Type: "String"},
		{Name: "categorization_status", Type: "String"},
		{Name: "computed_at", Type: "DateTime64(3, 'UTC')"},
		{Name: "org_id", Type: "String"},
	},
	// CHAOS-7073: the investment repository/team theme mix scopes its
	// latest work-unit set the way ops' LatestWorkUnitInvestmentsSource does
	// (devhealthfacts/investment_membership_scope.go), which reads these
	// three tables. NOT probed from a live server: the types, positions and
	// engines are taken from the dev-health-ops ClickHouse migrations that
	// create them (046/047/049 work_unit_membership and
	// work_unit_membership_runs, 085 work_unit_supersessions). Re-probe with
	// the live freshness test when a DSN is available.
	//
	// work_unit_membership: 046 created positions 1-10, 047 appended run_id
	// (11), 049 rebuilt the table with run_id added to the sorting key.
	// weight/7, is_dominant/8 and categorization_status/9 are unread and
	// omitted; category_kind/category are declared because they are in the
	// sorting key.
	"work_unit_membership": {
		{Name: "org_id", Type: "String"},
		{Name: "node_type", Type: "String"},
		{Name: "node_id", Type: "String"},
		{Name: "work_unit_id", Type: "String"},
		{Name: "category_kind", Type: "String"},
		{Name: "category", Type: "String"},
		{Name: "computed_at", Type: "DateTime64(3, 'UTC')"},
		{Name: "run_id", Type: "String"},
	},
	"work_unit_membership_runs": {
		{Name: "org_id", Type: "String"},
		{Name: "run_id", Type: "String"},
		{Name: "completed_at", Type: "DateTime64(3, 'UTC')"},
	},
	// superseded_by_run_id/3 and superseded_at/4 are not read; superseded_at
	// is declared because it is the ReplacingMergeTree version column.
	"work_unit_supersessions": {
		{Name: "org_id", Type: "String"},
		{Name: "superseded_work_unit_id", Type: "String"},
		{Name: "superseded_at", Type: "DateTime64(9, 'UTC')"},
	},
	// work_unit_issue_size (ops migration 130, CHAOS-9619): the issue size of
	// each work unit, the sum of its issues' positive story points. Read by
	// the investment mix through readers.LatestWorkUnitIssueSizeSource
	// (argMax over computed_at per unit); sized_issue_count/issue_count/
	// categorization_run_id are not read and omitted.
	"work_unit_issue_size": {
		{Name: "org_id", Type: "String"},
		{Name: "work_unit_id", Type: "String"},
		{Name: "issue_size", Type: "Float64"},
		{Name: "computed_at", Type: "DateTime64(3, 'UTC')"},
	},
	"work_item_team_attributions": {
		{Name: "org_id", Type: "String"},
		{Name: "repo_id", Type: "UUID"},
		{Name: "work_item_id", Type: "String"},
		{Name: "team_id", Type: "Nullable(String)"},
		// CHAOS-4398: team_name is production position 6, between team_id
		// (5) and source (7). No acr query reads it; declared so the column
		// layout matches production.
		{Name: "team_name", Type: "Nullable(String)"},
		{Name: "source", Type: "Enum8('native_team' = 1, 'linked_issue' = 2, 'project_ownership' = 3, 'repo_ownership' = 4, 'assignee_membership' = 5, 'unassigned' = 6, 'issue_project' = 7, 'manual_fallback' = 8, 'author_membership' = 9)"},
		{Name: "is_primary", Type: "UInt8"},
		{Name: "confidence", Type: "Enum8('high' = 1, 'medium' = 2, 'low' = 3, 'manual' = 4, 'none' = 5)"},
		{Name: "computed_at", Type: "DateTime64(3, 'UTC')"},
	},
	// Ops migration 147 (stored project -> team ownership groups, ownership_groups.go). Declared from the
	// migration until it is live; TestOwnershipGroupsDDLMirrorsMigration147 holds both tables to it.
	"project_team_ownership_groups_current": {
		{Name: "org_id", Type: "String"},
		{Name: "row_key", Type: "String"},
		{Name: "project_id", Type: "String"},
		{Name: "team_id", Type: "String"},
		{Name: "source_name", Type: "String"},
		{Name: "provider", Type: "String"},
		{Name: "first_valid_from", Type: "DateTime64(3, 'UTC')"},
		{Name: "latest_is_open", Type: "UInt8"},
		{Name: "latest_valid_to", Type: "DateTime64(3, 'UTC')"},
		{Name: "observed_at", Type: "DateTime64(3, 'UTC')"},
		{Name: "edge_suppressed", Type: "UInt8"},
		{Name: "conflict_identities", Type: "Array(String)"},
		{Name: "conflicting_identity_present", Type: "UInt8"},
		{Name: "content_hash", Type: "UInt64"},
		{Name: "stored_at", Type: "DateTime64(6, 'UTC')"},
		{Name: "is_deleted", Type: "UInt8"},
	},
	"project_team_ownership_groups_log": {
		{Name: "org_id", Type: "String"},
		{Name: "row_key", Type: "String"},
		{Name: "project_id", Type: "String"},
		{Name: "team_id", Type: "String"},
		{Name: "source_name", Type: "String"},
		{Name: "provider", Type: "String"},
		{Name: "first_valid_from", Type: "DateTime64(3, 'UTC')"},
		{Name: "latest_is_open", Type: "UInt8"},
		{Name: "latest_valid_to", Type: "DateTime64(3, 'UTC')"},
		{Name: "observed_at", Type: "DateTime64(3, 'UTC')"},
		{Name: "edge_suppressed", Type: "UInt8"},
		{Name: "conflict_identities", Type: "Array(String)"},
		{Name: "conflicting_identity_present", Type: "UInt8"},
		{Name: "content_hash", Type: "UInt64"},
		{Name: "stored_at", Type: "DateTime64(6, 'UTC')"},
		{Name: "is_deleted", Type: "UInt8"},
	},
	"team_project_ownership": {
		{Name: "org_id", Type: "String"},
		{Name: "provider", Type: "String"},
		{Name: "team_id", Type: "String"},
		{Name: "project_id", Type: "String"},
		{Name: "project_key", Type: "Nullable(String)"},
		{Name: "source", Type: "Enum8('native' = 1, 'jira_legacy' = 2, 'provider_access' = 3, 'manual' = 4, 'inferred' = 5)"},
		{Name: "valid_from", Type: "DateTime64(3, 'UTC')"},
		{Name: "valid_to", Type: "Nullable(DateTime64(3, 'UTC'))"},
		{Name: "updated_at", Type: "DateTime64(3, 'UTC')"},
		// Ops migration 099: server insert time (DEFAULT now64(3) in
		// production).
		{Name: "last_synced", Type: "DateTime64(3, 'UTC') DEFAULT now64(3)"},
	},
	// CHAOS-4363: read live off the kiac trial ClickHouse (system.columns,
	// 2026-08-27) via `kubectl exec` into the trial-clickhouse pod (ns
	// acr-trial-data), matching this package's own doc comment requirement
	// -- not inferred from an ops migration file. health.go's project-subject
	// rollup is the first reader of this table (repo layer, one hop past
	// team_project_ownership).
	"team_repo_ownership": {
		{Name: "org_id", Type: "String"},
		{Name: "provider", Type: "String"},
		{Name: "team_id", Type: "String"},
		{Name: "repo_id", Type: "Nullable(UUID)"},
		{Name: "repo_full_name", Type: "String"},
		{Name: "match_type", Type: "Enum8('exact' = 1, 'pattern' = 2)"},
		{Name: "source", Type: "Enum8('native' = 1, 'jira_legacy' = 2, 'provider_access' = 3, 'manual' = 4, 'inferred' = 5)"},
		{Name: "is_primary", Type: "UInt8"},
		{Name: "specificity", Type: "UInt16"},
		{Name: "priority", Type: "Int32"},
		{Name: "valid_from", Type: "DateTime64(3, 'UTC')"},
		{Name: "valid_to", Type: "Nullable(DateTime64(3, 'UTC'))"},
		{Name: "updated_at", Type: "DateTime64(3, 'UTC')"},
		// CHAOS-12691: the owning team's linked share of the repository (D5988),
		// ops migration 122 (ADD COLUMN share Nullable(Float64)), the last column
		// of team_repo_ownership in ops baseline/head.json. NULL is "not
		// measured", never zero. Only the factoracle extract reads it (the
		// owner-share pair); NOT yet read off a live system.columns as this
		// package's doc requires: the live freshness test of devhealthsource is
		// what confirms it against a deployment.
		{Name: "share", Type: "Nullable(Float64)"},
	},
	// work_item_metrics_daily is CHAOS-4364's FlowProvider's read (flow.go),
	// its first reader in this package. provider is unread by the provider
	// but IS part of the live ORDER BY (EngineFull below), so declared
	// regardless, same as ic_landscape_rolling_30d's repo_id/identity_id
	// above. Read live off the kiac trial ClickHouse (2026-08-27).
	"work_item_metrics_daily": {
		{Name: "day", Type: "Date"},
		{Name: "provider", Type: "LowCardinality(String)"},
		{Name: "work_scope_id", Type: "LowCardinality(String)"},
		{Name: "team_id", Type: "LowCardinality(String)"},
		{Name: "items_started", Type: "UInt32"},
		{Name: "items_completed", Type: "UInt32"},
		{Name: "wip_count_end_of_day", Type: "UInt32"},
		{Name: "cycle_time_p50_hours", Type: "Nullable(Float64)"},
		{Name: "cycle_time_p90_hours", Type: "Nullable(Float64)"},
		{Name: "lead_time_p50_hours", Type: "Nullable(Float64)"},
		{Name: "lead_time_p90_hours", Type: "Nullable(Float64)"},
		{Name: "wip_age_p50_hours", Type: "Nullable(Float64)"},
		{Name: "wip_age_p90_hours", Type: "Nullable(Float64)"},
		{Name: "bug_completed_ratio", Type: "Float64"},
		{Name: "story_points_completed", Type: "Float64"},
		{Name: "computed_at", Type: "DateTime('UTC')"},
		{Name: "org_id", Type: "String"},
		// Ops migration 141: the view of a row (empty = legacy, org, scope), the LAST column of the sorting
		// key. A column with no DEFAULT, because ClickHouse refuses a default in a sorting key.
		{Name: "row_view", Type: "LowCardinality(String)"},
	},
	// work_item_measure_capability answers whether a provider tracks a
	// work_item_metrics_daily measure at all (ops migration 111). The
	// reader contract is exact-day: the answer for day D is the row with
	// window_end = D, argMax on computed_at; a missing row is unknown.
	"work_item_measure_capability": {
		{Name: "org_id", Type: "String"},
		{Name: "provider", Type: "LowCardinality(String)"},
		{Name: "measure", Type: "LowCardinality(String)"},
		{Name: "tracked", Type: "UInt8"},
		{Name: "evidence_count", Type: "UInt32"},
		{Name: "item_count", Type: "UInt32"},
		{Name: "window_start", Type: "Date"},
		{Name: "window_end", Type: "Date"},
		{Name: "computed_at", Type: "DateTime64(3, 'UTC')"},
	},
	"sprints": {
		{Name: "provider", Type: "String"},
		{Name: "sprint_id", Type: "String"},
		{Name: "ended_at", Type: "Nullable(DateTime64(3))"},
		{Name: "last_synced", Type: "DateTime64(3)"},
		{Name: "org_id", Type: "String"},
	},
	"work_items": {
		{Name: "repo_id", Type: "UUID"},
		{Name: "work_item_id", Type: "String"},
		// CHAOS-4193: project_membership_presence's work_item_column arm
		// selects w.provider (009_raw_work_items.sql declares it at
		// production position 3, directly after work_item_id); never read
		// by acr before this producer joined through the view.
		{Name: "provider", Type: "String"},
		{Name: "title", Type: "String"},
		// CHAOS-3833: type is production position 6 (title is 4; unread
		// description at 5 omitted), before status (7).
		{Name: "type", Type: "String"},
		{Name: "status", Type: "String"},
		// CHAOS-4193: project_membership_presence's work_item_column arm
		// selects w.project_key too -- production position 9, directly
		// before project_id (10). Distinct from projects.project_key (the
		// dual-arm join target); this is the WORK ITEM row's own carried
		// copy of it.
		{Name: "project_key", Type: "String"},
		// CHAOS-3802: queryWorkItemProjects selects project_id and joins it
		// to projects (CHAOS-4108: on projects.id OR projects.project_key,
		// not id alone). Position 10 in production, i.e. before created_at.
		{Name: "project_id", Type: "String"},
		// CHAOS-3833: native_team_key (11) and project_name (12) follow
		// project_id (10) directly in production.
		{Name: "native_team_key", Type: "String"},
		{Name: "project_name", Type: "String"},
		{Name: "created_at", Type: "DateTime64(3)"},
		{Name: "updated_at", Type: "DateTime64(3)"},
		{Name: "completed_at", Type: "Nullable(DateTime64(3))"},
		{Name: "closed_at", Type: "Nullable(DateTime64(3))"},
		// CHAOS-3833: labels is production position 20, between closed_at
		// (19) and parent_id (24; unread story_points/sprint_* between
		// them omitted). A real Array(String), scanned as []string.
		{Name: "labels", Type: "Array(String)"},
		{Name: "sprint_id", Type: "String"},
		{Name: "parent_id", Type: "String"},
		// The epic a work item belongs to, or the parent epic of an epic
		// (GitLab, and the Jira Epic Link field when a site names one); the
		// hierarchy reads it where parent_id is empty (WorkItemParentRefSQL).
		{Name: "epic_id", Type: "String"},
		{Name: "url", Type: "String"},
		{Name: "last_synced", Type: "DateTime64(3)"},
		{Name: "due_at", Type: "Nullable(DateTime64(3))"},
		{Name: "org_id", Type: "String"},
		// Ops migration 100: server insert time the presence view's
		// work_item_column arm exposes as last_synced; same default as ops.
		{Name: "ingested_at", Type: "DateTime64(3, 'UTC') DEFAULT now64(3)"},
	},
}

// EngineFull is each table's COMPLETE physical definition, exactly as
// system.tables.engine_full reports it: engine, version column, PARTITION
// BY, ORDER BY and SETTINGS in one string.
//
// CHAOS-3781 round-4 R4-1: this replaces separate hand-maintained Engines
// and OrderBy maps that carried only the engine CLASS. Dropping
// ReplacingMergeTree's VERSION column changed dedup semantics -- FINAL on
// a versionless table keeps an arbitrary row among those sharing a sort
// key, while production keeps the one with the highest version. Any
// fixture built from the class alone was therefore proving the wrong
// thing about exactly the FINAL behaviour several providers depend on.
//
// It is ONE field on purpose. The engine class, the version column and the
// sorting key are all facets of a single physical definition, and the
// three previous rounds each found a different hand-authored facet drifted
// from live. A field that cannot be authored separately cannot drift
// separately.
var EngineFull = map[string]string{
	// Six tables and their ENGINE come from ops baseline/head.json through cmd/pinopsbaseline
	// (testdata/ops_baseline_pinned_tables.sql); TestOpsBaselinePinnedTablesMatchTheDeclaration
	// fails on any hand edit.
	"ai_workflow_artifact_edges":              "ReplacingMergeTree(computed_at) PARTITION BY toYYYYMM(observed_at) ORDER BY (org_id, run_id, artifact_type, artifact_id, source) SETTINGS index_granularity = 8192",
	"ai_workflow_runs":                        "ReplacingMergeTree(computed_at) PARTITION BY toYYYYMM(observed_at) ORDER BY (org_id, provider, run_id) SETTINGS index_granularity = 8192",
	"git_commit_stats":                        "ReplacingMergeTree(last_synced) ORDER BY (org_id, repo_id, commit_hash, file_path) SETTINGS index_granularity = 8192",
	"git_commits":                             "ReplacingMergeTree(last_synced) ORDER BY (org_id, repo_id, hash) SETTINGS index_granularity = 8192",
	"work_graph_edges":                        "ReplacingMergeTree(last_synced) ORDER BY (org_id, source_type, source_id, edge_type, target_type, target_id) SETTINGS index_granularity = 8192",
	"work_graph_pr_review_outcome_edges":      "ReplacingMergeTree(computed_at) PARTITION BY toYYYYMM(observed_at) ORDER BY (org_id, pr_id, review_outcome_id, source) SETTINGS index_granularity = 8192",
	"capacity_forecasts":                      "ReplacingMergeTree(computed_at) ORDER BY (org_id, forecast_id) SETTINGS index_granularity = 8192",
	"ci_pipeline_runs":                        "ReplacingMergeTree(last_synced) ORDER BY (org_id, repo_id, run_id) SETTINGS index_granularity = 8192",
	"cicd_metrics_daily":                      "ReplacingMergeTree(computed_at) PARTITION BY toYYYYMM(day) ORDER BY (org_id, repo_id, day) SETTINGS index_granularity = 8192",
	"compounding_risk_daily":                  "ReplacingMergeTree(computed_at) PARTITION BY toYYYYMM(day) ORDER BY (org_id, scope, scope_id, day) SETTINGS index_granularity = 8192",
	"deploy_metrics_daily":                    "ReplacingMergeTree(computed_at) PARTITION BY toYYYYMM(day) ORDER BY (org_id, repo_id, day) SETTINGS index_granularity = 8192",
	"deployments":                             "ReplacingMergeTree(last_synced) ORDER BY (org_id, repo_id, deployment_id) SETTINGS index_granularity = 8192",
	"estimate_coverage_metrics_daily":         "ReplacingMergeTree(computed_at) PARTITION BY toYYYYMM(day) ORDER BY (org_id, day, provider, work_scope_id, ifNull(team_id, '')) SETTINGS index_granularity = 8192",
	"git_pull_request_reviews":                "ReplacingMergeTree(last_synced) ORDER BY (org_id, repo_id, number, review_id) SETTINGS index_granularity = 8192",
	"git_pull_requests":                       "ReplacingMergeTree(last_synced) ORDER BY (org_id, repo_id, number) SETTINGS index_granularity = 8192",
	"ic_landscape_rolling_30d":                "ReplacingMergeTree(computed_at) PARTITION BY toYYYYMM(as_of_day) ORDER BY (org_id, repo_id, team_id, map_name, as_of_day, identity_id) SETTINGS index_granularity = 8192",
	"operational_incidents":                   "ReplacingMergeTree(ingest_revision) PRIMARY KEY (org_id, id) ORDER BY (org_id, id, source_revision, source_conflict_key) SETTINGS index_granularity = 8192",
	"project_membership_transitions":          "ReplacingMergeTree(last_synced) ORDER BY (org_id, subject_kind, repo_id, subject_id, occurred_at, event_id) SETTINGS index_granularity = 8192",
	"projects":                                "ReplacingMergeTree(updated_at) ORDER BY (org_id, provider, id) SETTINGS index_granularity = 8192",
	"operational_service_repository_mappings": "ReplacingMergeTree(ingest_revision) PRIMARY KEY (org_id, id) ORDER BY (org_id, id, source_revision, source_conflict_key) SETTINGS index_granularity = 8192",
	"recommendations_daily":                   "ReplacingMergeTree(computed_at) PARTITION BY toYYYYMM(window_end) ORDER BY (org_id, team_id, rule_id, window_end) SETTINGS index_granularity = 8192",
	"repo_change_failure_daily":               "ReplacingMergeTree(computed_at) PARTITION BY toYYYYMM(day) ORDER BY (org_id, repo_id, day) SETTINGS index_granularity = 8192",
	"repo_metrics_daily":                      "ReplacingMergeTree(computed_at) PARTITION BY toYYYYMM(day) ORDER BY (org_id, repo_id, day) SETTINGS index_granularity = 8192",
	"repos":                                   "ReplacingMergeTree(last_synced) ORDER BY (org_id, id) SETTINGS index_granularity = 8192",
	"file_hotspot_daily":                      "ReplacingMergeTree(computed_at) PARTITION BY toYYYYMM(day) ORDER BY (org_id, repo_id, day, file_path) SETTINGS deduplicate_merge_projection_mode = 'rebuild', index_granularity = 8192",
	"file_complexity_snapshots":               "ReplacingMergeTree(computed_at) PARTITION BY toYYYYMM(as_of_day) ORDER BY (org_id, repo_id, as_of_day, file_path) SETTINGS deduplicate_merge_projection_mode = 'rebuild', index_granularity = 8192",
	"security_alerts":                         "ReplacingMergeTree(last_synced) ORDER BY (org_id, repo_id, alert_id) SETTINGS index_granularity = 8192",
	"sprints":                                 "ReplacingMergeTree(last_synced) ORDER BY (org_id, provider, sprint_id) SETTINGS index_granularity = 8192",
	// CHAOS-3802: valid_from is IN team_project_ownership's sorting key, so
	// FINAL cannot collapse two windows of the same edge -- that is exactly
	// what makes queryProjectTeams' GROUP BY load-bearing (its Trap C note).
	// work_item_team_attributions keys on ifNull(team_id, ''), not team_id:
	// two attributions differing only in team are DISTINCT rows in
	// production, and a fixture that dropped the term would collapse them.
	"team_metrics_daily":                    "ReplacingMergeTree(computed_at) PARTITION BY toYYYYMM(day) ORDER BY (org_id, team_id, repo_id, day) SETTINGS index_granularity = 8192",
	"project_team_ownership_groups_current": "ReplacingMergeTree(stored_at) ORDER BY (org_id, row_key) SETTINGS index_granularity = 8192",
	"project_team_ownership_groups_log":     "MergeTree ORDER BY (org_id, stored_at, row_key) SETTINGS index_granularity = 8192",
	"team_project_ownership":                "ReplacingMergeTree(updated_at) ORDER BY (org_id, provider, project_id, team_id, source, valid_from) SETTINGS index_granularity = 8192",
	"team_repo_ownership":                   "ReplacingMergeTree(updated_at) ORDER BY (org_id, provider, repo_full_name, team_id, source, valid_from) SETTINGS index_granularity = 8192",
	"teams":                                 "ReplacingMergeTree(updated_at) ORDER BY (org_id, id) SETTINGS index_granularity = 8192",
	"work_graph_issue_pr":                   "ReplacingMergeTree(version_rank) ORDER BY (org_id, repo_id, work_item_id, pr_number) SETTINGS index_granularity = 8192",
	"work_graph_deployment_incident_edges":  "ReplacingMergeTree(version_rank) ORDER BY (org_id, ifNull(repo_id, toUUID('00000000-0000-0000-0000-000000000000')), deployment_id, incident_id) SETTINGS index_granularity = 8192",
	"work_item_transitions":                 "ReplacingMergeTree(last_synced) PRIMARY KEY (org_id, repo_id, work_item_id, occurred_at) ORDER BY (org_id, repo_id, work_item_id, occurred_at, tie_ordinal) SETTINGS index_granularity = 8192",
	"work_item_dependencies":                "ReplacingMergeTree(last_synced) ORDER BY (org_id, source_work_item_id, target_work_item_id, relationship_type) SETTINGS index_granularity = 8192",
	"work_item_relations_read":              "ReplacingMergeTree(relations_read_at) ORDER BY (org_id, work_item_id) SETTINGS index_granularity = 8192",
	"work_item_link_reads":                  "ReplacingMergeTree(read_at) ORDER BY (org_id, link_kind, work_item_id) SETTINGS index_granularity = 8192",
	"work_item_dependency_first_seen":       "AggregatingMergeTree ORDER BY (org_id, source_work_item_id, target_work_item_id, relationship_type) SETTINGS index_granularity = 8192",
	"work_item_measure_capability":          "ReplacingMergeTree(computed_at) ORDER BY (org_id, provider, measure, window_end) SETTINGS index_granularity = 8192",
	"work_item_metrics_daily":               "ReplacingMergeTree(computed_at) PARTITION BY toYYYYMM(day) PRIMARY KEY (org_id, provider, day, work_scope_id, team_id) ORDER BY (org_id, provider, day, work_scope_id, team_id, row_view) SETTINGS index_granularity = 8192",
	"work_item_team_attributions":           "ReplacingMergeTree(computed_at) ORDER BY (org_id, repo_id, work_item_id, ifNull(team_id, ''), source) SETTINGS index_granularity = 8192",
	"work_items":                            "ReplacingMergeTree(last_synced) ORDER BY (org_id, repo_id, work_item_id) SETTINGS index_granularity = 8192",
	// CHAOS-4398: read from dev-health-clickhouse-1 on 2026-08-28.
	"work_unit_investments": "ReplacingMergeTree(computed_at) ORDER BY (org_id, work_unit_id) SETTINGS index_granularity = 8192",
	// CHAOS-7073: from the ops migrations (see ProductionColumns), not a
	// live probe.
	"work_unit_membership":      "ReplacingMergeTree(computed_at) ORDER BY (org_id, node_type, node_id, category_kind, category, run_id) SETTINGS index_granularity = 8192",
	"work_unit_membership_runs": "ReplacingMergeTree(completed_at) ORDER BY (org_id, run_id) SETTINGS index_granularity = 8192",
	"work_unit_supersessions":   "ReplacingMergeTree(superseded_at) ORDER BY (org_id, superseded_work_unit_id) SETTINGS index_granularity = 8192",
	"work_unit_issue_size":      "ReplacingMergeTree(computed_at) PARTITION BY toYYYYMM(computed_at) ORDER BY (org_id, work_unit_id) SETTINGS index_granularity = 8192",
}

// EngineFullMatchesLive reports whether live, the engine_full that a server
// reports for table, is exactly the string in EngineFull. A table EngineFull
// does not declare never matches.
func EngineFullMatchesLive(table, live string) bool {
	canonical, ok := EngineFull[table]
	return ok && live == canonical
}

// AcceptsColumnType reports whether typ is the canonical type of the column or
// one of its declared alternates.
func AcceptsColumnType(table, column, typ string) bool {
	for _, c := range ProductionColumns[table] {
		if c.Name != column {
			continue
		}
		if c.Type == typ {
			return true
		}
		for _, alt := range c.AlsoAccepts {
			if alt == typ {
				return true
			}
		}
	}
	return false
}

// DDLWithColumnType renders the table's CREATE statement with one column
// carrying typ instead of its canonical type, created in database when that is
// not empty. typ must be accepted by
// AcceptsColumnType; anything else panics, so a fixture cannot invent a type.
func DDLWithColumnType(database, table, column, typ string) string {
	return DDLWithColumnTypes(database, table, map[string]string{column: typ})
}

// DDLWithColumnTypes is DDLWithColumnType for several columns at once, each
// named column carrying its type from types. Every type must be accepted by
// AcceptsColumnType and every named column must exist; anything else panics.
func DDLWithColumnTypes(database, table string, types map[string]string) string {
	for column, typ := range types {
		if !AcceptsColumnType(table, column, typ) {
			panic("devhealthschema: " + table + "." + column + " does not accept type " + typ)
		}
	}
	columns := ProductionColumns[table]
	rendered := make([]string, 0, len(columns))
	for _, c := range columns {
		t := c.Type
		if typ, ok := types[c.Name]; ok {
			t = typ
		}
		rendered = append(rendered, c.Name+" "+t)
	}
	engine, ok := EngineFull[table]
	if !ok {
		panic("devhealthschema: no declared engine for table " + table)
	}
	qualified := table
	if database != "" {
		qualified = database + "." + table
	}
	return fmt.Sprintf("CREATE TABLE %s (%s) ENGINE = %s", qualified, strings.Join(rendered, ", "), withNullableKeySetting(engine))
}

// DDLWithoutPendingRollout renders the table's CREATE statement in the shape
// before its pending rollout columns exist, created in database when that is
// not empty.
func DDLWithoutPendingRollout(database, table string) string {
	columns, ok := ProductionColumns[table]
	if !ok {
		panic("devhealthschema: no declared columns for table " + table)
	}
	rendered := make([]string, 0, len(columns))
	for _, c := range columns {
		if c.PendingRollout {
			continue
		}
		rendered = append(rendered, c.Name+" "+c.Type)
	}
	engine, ok := EngineFull[table]
	if !ok {
		panic("devhealthschema: no declared engine for table " + table)
	}
	qualified := table
	if database != "" {
		qualified = database + "." + table
	}
	return fmt.Sprintf("CREATE TABLE %s (%s) ENGINE = %s", qualified, strings.Join(rendered, ", "), withNullableKeySetting(engine))
}

// DDL renders CREATE TABLE statements for the named tables, in a
// deterministic order so a failure message is stable. A caller passing no
// names gets every declared table.
//
// Each table uses its PRODUCTION engine (see Engines), not a uniform one.
// That is load-bearing rather than cosmetic: the readers query the
// ReplacingMergeTree tables with FINAL, and FINAL against a plain
// MergeTree is a query error -- so a fixture that simplified the engine
// would fail every provider for a reason that has nothing to do with the
// type parity under test, which is exactly the false red it produced when
// first written.
func DDL(tables ...string) []string {
	if len(tables) == 0 {
		for table := range ProductionColumns {
			tables = append(tables, table)
		}
	}
	sort.Strings(tables)
	statements := make([]string, 0, len(tables))
	for _, table := range tables {
		columns, ok := ProductionColumns[table]
		if !ok {
			panic("devhealthschema: no declared columns for table " + table)
		}
		rendered := make([]string, 0, len(columns))
		for _, column := range columns {
			rendered = append(rendered, column.Name+" "+column.Type)
		}
		engine, ok := EngineFull[table]
		if !ok {
			panic("devhealthschema: no declared engine for table " + table)
		}
		statements = append(statements, fmt.Sprintf(
			"CREATE TABLE %s (%s) ENGINE = %s",
			table, strings.Join(rendered, ", "), withNullableKeySetting(engine)))
	}
	return statements
}

// withNullableKeySetting appends allow_nullable_key to a definition's
// SETTINGS. Several production sort keys are Nullable (team_id,
// work_scope_id); the fixture carries the DECLARED types rather than
// altering them to satisfy the default, because altering them would
// rebuild the exact drift these guards exist to catch.
func withNullableKeySetting(engineFull string) string {
	if strings.Contains(engineFull, "allow_nullable_key") {
		return engineFull
	}
	if strings.Contains(engineFull, "SETTINGS") {
		return engineFull + ", allow_nullable_key = 1"
	}
	return engineFull + " SETTINGS allow_nullable_key = 1"
}

// ProjectMembershipPresenceViewDDL is the verbatim CREATE OR REPLACE VIEW
// statement from ops migration 100
// (internal/chmigrate/sql/100_project_membership_ingested_at.sql in ops, which
// replaces migration 077's definition with the same view plus a last_synced
// column), copied byte-for-byte (comments stripped; the executable SQL is
// unchanged) rather than derived, because DDL() only ever renders a plain
// CREATE TABLE from a column list and this object's CTEs/arrayJoin/UNION
// ALL shape has no such mechanical rendering -- ops's own migration file
// is the only source of truth for it. A future edit to the view body
// must update this constant too, or the view devhealthsource's
// integration tests build against will silently disagree with what
// production actually runs.
const ProjectMembershipPresenceViewDDL = `CREATE OR REPLACE VIEW project_membership_presence AS
WITH touched AS (
    SELECT
        org_id,
        subject_kind,
        repo_id,
        subject_id,
        provider,
        occurred_at,
        ingested_at,
        event_id,
        to_project_id,
        arrayJoin(arrayFilter(
            pair -> pair.1 != '',
            if(from_project_id = to_project_id,
               [(to_project_id, to_project_key)],
               [(to_project_id, to_project_key), (from_project_id, from_project_key)])
        )) AS touch
    FROM project_membership_transitions FINAL
),
latest_membership AS (
    SELECT
        org_id,
        subject_kind,
        repo_id,
        subject_id,
        touch.1 AS project_id,
        argMax(touch.2, (occurred_at, event_id)) AS project_key,
        argMax(provider, (occurred_at, event_id)) AS provider,
        argMax(to_project_id, (occurred_at, event_id)) AS latest_to_project_id,
        max(occurred_at) AS observed_at,
        max(ingested_at) AS max_ingested_at
    FROM touched
    GROUP BY org_id, subject_kind, repo_id, subject_id, project_id
),
subjects_with_history AS (
    SELECT DISTINCT org_id, subject_kind, repo_id, subject_id
    FROM project_membership_transitions FINAL
)
SELECT
    org_id,
    subject_kind,
    repo_id,
    subject_id,
    provider,
    project_id,
    project_key,
    observed_at,
    max_ingested_at AS last_synced,
    'transition' AS source
FROM latest_membership
WHERE latest_to_project_id = project_id
UNION ALL
SELECT
    w.org_id AS org_id,
    'work_item' AS subject_kind,
    w.repo_id AS repo_id,
    w.work_item_id AS subject_id,
    w.provider AS provider,
    w.project_id AS project_id,
    w.project_key AS project_key,
    w.updated_at AS observed_at,
    w.ingested_at AS last_synced,
    'work_item_column' AS source
FROM work_items AS w FINAL
WHERE w.project_id != ''
    AND w.provider != 'gitlab'
    AND (w.provider != 'github' OR startsWith(w.project_id, 'ghprojv2:'))
    AND (w.org_id, 'work_item', w.repo_id, w.work_item_id) NOT IN (
        SELECT org_id, subject_kind, repo_id, subject_id FROM subjects_with_history
    )`
