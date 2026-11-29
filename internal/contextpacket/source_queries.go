package contextpacket

import (
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/dependencyrelation"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/devhealthschema"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/evidenceref"
	contractsv1 "github.com/full-chaos/dev-health-acr/internal/contracts/v1"
)

// dependencyRelationKeySQL is the canonical relation key (see
// dependencyrelation.Key) of a dependency row, rendered from the shared alias
// table. The dependency evidence id carries it (CHAOS-7177).
var dependencyRelationKeySQL = dependencyrelation.KeySQL("d.relationship_type")

const standardColumns = `SELECT evidence_ref_id, system, entity_type, entity_id, display_label, safe_uri, provenance, toFloat64(confidence) confidence, citation, observed_at FROM (`

// typedDependencyColumns appends the typed blocker columns the role rules
// decide on: the canonical relation key, the blocking work item id and its
// stored status (” when the id is unknown or names work items in more than one
// repository).
const typedDependencyColumns = `SELECT evidence_ref_id, system, entity_type, entity_id, display_label, safe_uri, provenance, toFloat64(confidence) confidence, citation, observed_at, relation_key, blocker_work_item_id, blocker_status FROM (`

// typedDeploymentColumns appends the deployment's stored status and the pull
// request number the provider sync tied it to (” when none).
// typedSubjectColumns appends the canonical subject key (pull_request:<repo_id>:<number>)
// that lets one pull request served under two entity types dedupe to one item.
const typedSubjectColumns = `SELECT evidence_ref_id, system, entity_type, entity_id, display_label, safe_uri, provenance, toFloat64(confidence) confidence, citation, observed_at, subject_key FROM (`

// workItemSubjectKeySQL is the pull request subject of a work item that is a
// pull request projected as a work item ("ghpr:<repo>#N", "gitlab:<repo>!N"),
// and ” for any other work item. The repo segment must equal this packet
// repository's own slug, so a reference to another repository never matches.
const workItemSubjectKeySQL = `if(repo.repo != '' AND ((repo.provider = 'github' AND w.work_item_id = concat('ghpr:', repo.repo, '#', extract(w.work_item_id, '[0-9]+$'))) OR (repo.provider = 'gitlab' AND w.work_item_id = concat('gitlab:', repo.repo, '!', extract(w.work_item_id, '[0-9]+$')))), concat('pull_request:', toString(w.repo_id), ':', extract(w.work_item_id, '[0-9]+$')), '')`

// fileFocusKeySQL is the one spelling of a file focus key: backslashes fold to
// "/" so one file keeps one slot whatever separator its source row carries.
func fileFocusKeySQL(repoID, filePath string) string {
	return "concat('file:', toString(" + repoID + "), ':', replaceAll(" + filePath + ", '\\\\', '/'))"
}

// typedFocusColumns appends the focus key (file:<repo_id>:<path>), the entity a
// row is about, so the facts of one file share a packet slot budget. The
// aggregate-only sentinel path of a provider that reports no per-file stats is
// not a file and has no focus key.
const typedFocusColumns = `SELECT evidence_ref_id, system, entity_type, entity_id, display_label, safe_uri, provenance, toFloat64(confidence) confidence, citation, observed_at, focus_key FROM (`

const typedDeploymentColumns = `SELECT evidence_ref_id, system, entity_type, entity_id, display_label, safe_uri, provenance, toFloat64(confidence) confidence, citation, observed_at, deployment_status, pull_request_number, pull_request_tier FROM (`

// typedDeploymentIncidentColumns appends the linked deployment's id.
const typedDeploymentIncidentColumns = `SELECT evidence_ref_id, system, entity_type, entity_id, display_label, safe_uri, provenance, toFloat64(confidence) confidence, citation, observed_at, deployment_id, incident_id FROM (`

var blockerWorkItemIDSQL = "multiIf(" + dependencyRelationKeySQL + " = 'blocks:fwd', d.source_work_item_id, " + dependencyRelationKeySQL + " = 'blocks:inv', d.target_work_item_id, '')"

// blockerSetSQL is the blocking-candidate id set of THIS repository's
// dependency rows: the source and the target of every dependency row whose
// source work item sits in the repository.
const blockerSetSQL = "SELECT d2.source_work_item_id FROM work_item_dependencies AS d2 FINAL INNER JOIN work_items AS w2 FINAL ON d2.source_work_item_id = w2.work_item_id WHERE d2.org_id = {org_id:String} AND w2.org_id = {org_id:String} AND w2.repo_id = {repo_id:UUID} " +
	"UNION ALL SELECT d2.target_work_item_id FROM work_item_dependencies AS d2 FINAL INNER JOIN work_items AS w2 FINAL ON d2.source_work_item_id = w2.work_item_id WHERE d2.org_id = {org_id:String} AND w2.org_id = {org_id:String} AND w2.repo_id = {repo_id:UUID}"

// blockerStatusSubquerySQL reads the stored status of the work items in
// blockerSetSQL: the id set is the small IN subquery, never the organization's
// work items. The status is the THIS-repository copy's, and only when the id
// names a work item in exactly one repository of the organization: an id that
// occurs in several repositories, or only in another repository, carries no
// status (unknown, never pressure), so a repository-scoped answer never
// discloses another repository's work item state. A request with an as_of
// instant carries no status either: only the current status is stored.
const blockerStatusSubquerySQL = "SELECT work_item_id, if({as_of:Nullable(DateTime64(3, 'UTC'))} IS NULL AND uniqExact(repo_id) = 1, anyIf(status, repo_id = {repo_id:UUID}), '') AS status FROM work_items FINAL WHERE org_id = {org_id:String} AND work_item_id IN (" + blockerSetSQL + ") GROUP BY work_item_id"

// deploymentTierExpression selects the stored match tier of the deployment's
// pull request link. The table that predates ops migration 126 has no such
// column; the statement shape for that table (statementShapes) selects the
// sentinel deploymentTierColumnAbsent instead, so a missing column is told
// apart from an empty tier.
const (
	deploymentTierExpression   = "d.pull_request_tier"
	deploymentTierColumnAbsent = "column_absent"
)

// v7: incidents.v1 reads the latest revision of each incident and mapping.
// v8: pull_requests.v1 and work_items.v1 carry a pull request subject key.
// v9: file_hotspots.v1, file_complexity.v1 and git_commit_files.v1 carry a file focus key.
const SourceQueryCatalogVersionV1 = "dev-health-source-catalog.v9"

// workGraphEndpointLabelSQL renders one edge endpoint as words. Only a pull
// request of the scoped repository carries the repository name and its title;
// an endpoint in any other repository is named by kind and number alone, and a
// bare identifier never reaches the label. An issue is named by its key, and
// by its title only where workGraphIssueTitlesMapSQL served exactly one. A
// commit the writers name "<repo_id>@<sha>" is named by the first eight
// characters of its sha, never by the repository id inside its id.
func workGraphEndpointLabelSQL(id, kind, pr string) string {
	return "multiIf(" + pr + ".ref != '', concat(" + pr + ".slug, '#', toString(" + pr + ".number), if(" + pr + ".title = '', '', concat(' ', " + pr + ".title))), " +
		"match(" + id + ", '^[0-9a-fA-F-]{36}#pr[0-9]+$'), concat('pull request #', splitByString('#pr', " + id + ")[2]), " +
		"match(" + id + ", '^[0-9a-fA-F-]{36}$'), concat(replaceAll(" + kind + ", '_', ' '), ' ', substring(" + id + ", 1, 8)), " +
		"match(" + id + ", '^[0-9a-fA-F-]{36}@[0-9a-fA-F]+$'), concat('commit ', substring(splitByString('@', " + id + ")[2], 1, 8)), " +
		kind + " = 'issue', trimRight(concat(" + id + ", ' ', " + workGraphIssueTitleOf(id) + ")), " + id + ")"
}

// WorkGraphEdgeScopeSQL is the repository scope of a work_graph_edges read.
// The table key is (org_id, source_type, source_id, ...) with no repo_id, so
// a bare repo_id equality prunes nothing. Every writer of a pull-request-sourced
// edge sets repo_id to the repository in the source id's "<repo_id>#pr" prefix,
// every writer of a commit-sourced edge gives it the id "<repo_id>@<sha>" and
// that repo_id, and issue-sourced edges carry no repo_id; the other source
// types are small families read whole. qualifier is "" or an alias with a
// trailing dot.
func WorkGraphEdgeScopeSQL(qualifier string) string {
	return qualifier + "repo_id = {repo_id:UUID} AND ((" + qualifier + "source_type = 'pr' AND startsWith(" + qualifier + "source_id, concat(toString({repo_id:UUID}), '#pr'))) OR (" + qualifier + "source_type = 'commit' AND startsWith(" + qualifier + "source_id, concat(toString({repo_id:UUID}), '@'))) OR " + qualifier + "source_type NOT IN ('pr', 'issue', 'commit'))"
}

const workGraphPullRequestsSQL = `SELECT concat(toString(p.repo_id), '#pr', toString(p.number)) ref, p.number number, ifNull(p.title, '') title, r.repo slug FROM git_pull_requests AS p FINAL INNER JOIN repos AS r FINAL ON r.id = p.repo_id AND r.org_id = p.org_id WHERE p.org_id = {org_id:String} AND p.repo_id = {repo_id:UUID}`

// Each run is a replacement slice, so files from an earlier run must not be merged into the latest one.
const fileHotspotLatestSnapshotFilter = ` AND (day, computed_at) = (SELECT day, computed_at FROM file_hotspot_daily WHERE org_id = {org_id:String} AND repo_id = {repo_id:UUID} AND ({as_of:Nullable(DateTime64(3, 'UTC'))} IS NULL OR toDateTime(day) <= {as_of:Nullable(DateTime64(3, 'UTC'))}) GROUP BY org_id, repo_id, day, computed_at ORDER BY day DESC, computed_at DESC LIMIT 1 SETTINGS force_optimize_projection_name='prj_acr_file_hotspot_runs')`

const fileComplexityLatestSnapshotFilter = ` AND (ref, as_of_day, computed_at) = (SELECT ref, as_of_day, computed_at FROM file_complexity_snapshots WHERE org_id = {org_id:String} AND repo_id = {repo_id:UUID} AND ({branch:String} = '' OR ref = {branch:String}) AND ({as_of:Nullable(DateTime64(3, 'UTC'))} IS NULL OR toDateTime(as_of_day) <= {as_of:Nullable(DateTime64(3, 'UTC'))}) GROUP BY org_id, repo_id, ref, as_of_day, computed_at ORDER BY as_of_day DESC, computed_at DESC, ref ASC LIMIT 1 SETTINGS force_optimize_projection_name='prj_acr_file_complexity_runs')`

// Provenance is the first evidence-ranking key, so these adapters map only raw
// values whose meaning has been reviewed for that source. Every final empty
// string is deliberately outside the fixed provenance enum: unknown input must
// fail downstream validation without returning or logging the raw value. Never
// replace an invalid fallback with a valid default; that launders corrupt data
// into ranked evidence.

// aiWorkflowArtifactProvenanceMapping maps:
//   - 'pr_body' -> 'explicit_text': the linkage was stated in human-authored PR text.
//   - 'branch_name' -> 'heuristic': the linkage was inferred from a naming convention.
//   - 'native' -> 'native': the upstream artifact relation is already canonical evidence.
const aiWorkflowArtifactProvenanceMapping = `multiIf(source = 'pr_body', ` + sqlProvenanceExplicitText + `, source = 'branch_name', ` + sqlProvenanceHeuristic + `, source = 'native', ` + sqlProvenanceNative + `, '')`

// aiReviewOutcomeProvenanceMapping maps:
//   - 'native' -> 'native': the review outcome relation is recorded directly by its source.
const aiReviewOutcomeProvenanceMapping = `multiIf(source = 'native', ` + sqlProvenanceNative + `, '')`

// deploymentIncidentProvenanceMapping maps:
//   - 'native' -> 'native': the source directly records the deployment-incident relation.
//   - 'heuristic' -> 'heuristic': the source inferred the correlation rather than asserting it.
const deploymentIncidentProvenanceMapping = `multiIf(source = 'native', ` + sqlProvenanceNative + `, source = 'heuristic', ` + sqlProvenanceHeuristic + `, '')`

// incidentRelationshipProvenanceMapping maps:
//   - 'bounded_service_repository_heuristic' -> 'heuristic': the relationship is explicitly inferred.
//   - 'native' -> 'native': the relationship is source-native.
//   - 'native_repository_context' -> 'native': repository context is source-native.
//   - 'admin_configuration' -> 'native': an administrator explicitly configured the relationship.
//   - 'pagerduty_service_metadata' -> 'native': authoritative service metadata supplies the relationship.
//   - 'compass_service_catalog' -> 'native': authoritative catalog metadata supplies the relationship.
//   - 'explicit_text' -> 'explicit_text': the value already uses the canonical authored-text meaning.
//   - 'heuristic' -> 'heuristic': the value already uses the canonical inference meaning.
//   - 'derived' -> 'derived': the value already uses the canonical computed-fact meaning.
const incidentRelationshipProvenanceMapping = `multiIf(m.relationship_provenance = 'bounded_service_repository_heuristic', ` + sqlProvenanceHeuristic + `, m.relationship_provenance IN ('native', 'native_repository_context', 'admin_configuration', 'pagerduty_service_metadata', 'compass_service_catalog'), ` + sqlProvenanceNative + `, m.relationship_provenance IN ('explicit_text', 'heuristic', 'derived'), m.relationship_provenance, '')`

// Each projection is scoped by independently bound authenticated org_id and
// server-resolved repo_id. FINAL is required for ReplacingMergeTree sources.
var SourceQueryCatalogV1 = []SourceQuery{
	{"repository_freshness.v1", "repository", EvidenceScopeBranch, standardColumns + ` SELECT concat('acr:v1:` + string(contractsv1.ContextFabricEvidenceEntityRepository) + `:', toString(id)) evidence_ref_id, 'dev_health' system, 'repository' entity_type, toString(id) entity_id, if(lengthUTF8(ifNull(repo, '')) BETWEEN 1 AND 1000, ifNull(repo, ''), concat('repository ', toString(id))) display_label, '' safe_uri, ` + sqlProvenanceNative + ` provenance, 1.0 confidence, 'repository freshness' citation, last_synced observed_at FROM repos FINAL WHERE org_id = {org_id:String} AND id = {repo_id:UUID} AND repo = {repo_slug:String} AND ({branch:String} = '' OR ref = {branch:String}) AND ({as_of:Nullable(DateTime64(3, 'UTC'))} IS NULL OR last_synced <= {as_of:Nullable(DateTime64(3, 'UTC'))}) )`},
	{"work_items.v1", "work_items", EvidenceScopeRepo, typedSubjectColumns + ` SELECT concat('acr:v1:` + string(contractsv1.ContextFabricEvidenceEntityWorkItem) + `:', w.work_item_id) evidence_ref_id, 'dev_health' system, 'work_item' entity_type, w.work_item_id entity_id, if(lengthUTF8(ifNull(w.title, '')) BETWEEN 1 AND 1000, ifNull(w.title, ''), concat('work item ', w.work_item_id)) display_label, if(lengthUTF8(ifNull(w.url, '')) <= 2048 AND match(ifNull(w.url, ''), '^[A-Za-z][A-Za-z0-9+.-]*:'), ifNull(w.url, ''), '') safe_uri, ` + sqlProvenanceNative + ` provenance, 1.0 confidence, if(lengthUTF8(ifNull(w.status, '')) BETWEEN 1 AND 2000, ifNull(w.status, ''), concat('work_item_id=', w.work_item_id)) citation, w.updated_at observed_at, ` + workItemSubjectKeySQL + ` subject_key FROM work_items AS w FINAL LEFT JOIN repos AS repo FINAL ON repo.id = w.repo_id AND repo.org_id = w.org_id WHERE w.org_id = {org_id:String} AND w.repo_id = {repo_id:UUID} AND ({task_ref:String} = '' OR w.work_item_id = {task_ref:String}) AND ({as_of:Nullable(DateTime64(3, 'UTC'))} IS NULL OR w.updated_at <= {as_of:Nullable(DateTime64(3, 'UTC'))}) AND ({time_window_days:UInt16} = 0 OR w.updated_at >= coalesce({as_of:Nullable(DateTime64(3, 'UTC'))}, now64(3)) - toIntervalDay({time_window_days:UInt16})) )`},
	{"work_item_dependencies.v1", "work_items", EvidenceScopeRepo, typedDependencyColumns + ` SELECT ` + evidenceref.SQL(contractsv1.ContextFabricEvidenceEntityWorkItemDependencyV2, "d.source_work_item_id", "d.target_work_item_id", dependencyRelationKeySQL) + ` evidence_ref_id, 'dev_health' system, 'work_item_dependency' entity_type, concat(d.source_work_item_id, ':', d.target_work_item_id, ':', ` + dependencyRelationKeySQL + `) entity_id, concat(d.source_work_item_id, ' ', d.relationship_type, ' ', d.target_work_item_id) display_label, '' safe_uri, ` + sqlProvenanceNative + ` provenance, 1.0 confidence, if(lengthUTF8(ifNull(d.relationship_type_raw, '')) BETWEEN 1 AND 2000, ifNull(d.relationship_type_raw, ''), concat('dependency=', d.source_work_item_id, ':', d.target_work_item_id)) citation, d.last_synced observed_at, ` + dependencyRelationKeySQL + ` relation_key, ` + blockerWorkItemIDSQL + ` blocker_work_item_id, multiIf(` + dependencyRelationKeySQL + ` = 'blocks:fwd', ifNull(bs.status, ''), ` + dependencyRelationKeySQL + ` = 'blocks:inv', ifNull(bt.status, ''), '') blocker_status FROM work_item_dependencies AS d FINAL INNER JOIN work_items AS w FINAL ON d.source_work_item_id = w.work_item_id LEFT JOIN (` + blockerStatusSubquerySQL + `) AS bs ON bs.work_item_id = d.source_work_item_id LEFT JOIN (` + blockerStatusSubquerySQL + `) AS bt ON bt.work_item_id = d.target_work_item_id WHERE d.org_id = {org_id:String} AND w.org_id = {org_id:String} AND w.repo_id = {repo_id:UUID} AND ({task_ref:String} = '' OR d.source_work_item_id = {task_ref:String} OR d.target_work_item_id = {task_ref:String}) AND ({as_of:Nullable(DateTime64(3, 'UTC'))} IS NULL OR d.last_synced <= {as_of:Nullable(DateTime64(3, 'UTC'))}) ORDER BY d.source_work_item_id, d.target_work_item_id, ` + dependencyRelationKeySQL + `, d.last_synced DESC, d.relationship_type ASC LIMIT 1 BY d.source_work_item_id, d.target_work_item_id, ` + dependencyRelationKeySQL + ` )`},
	{"git_commits.v1", "git", EvidenceScopeCommit, standardColumns + ` SELECT concat('acr:v1:` + string(contractsv1.ContextFabricEvidenceEntityCommit) + `:', c.hash) evidence_ref_id, 'dev_health' system, 'commit' entity_type, c.hash entity_id, if(lengthUTF8(ifNull(c.message, '')) BETWEEN 1 AND 1000, ifNull(c.message, ''), concat('commit ', c.hash)) display_label, '' safe_uri, ` + sqlProvenanceNative + ` provenance, 1.0 confidence, if(lengthUTF8(ifNull(c.message, '')) BETWEEN 1 AND 2000, ifNull(c.message, ''), concat('commit ', c.hash)) citation, c.committer_when observed_at FROM git_commits AS c FINAL INNER JOIN repos AS repo FINAL ON repo.id = c.repo_id AND repo.org_id = c.org_id WHERE c.org_id = {org_id:String} AND repo.org_id = {org_id:String} AND repo.id = {repo_id:UUID} AND ({commit_sha:String} = '' OR c.hash = {commit_sha:String}) AND ({as_of:Nullable(DateTime64(3, 'UTC'))} IS NULL OR c.committer_when <= {as_of:Nullable(DateTime64(3, 'UTC'))}) AND ({time_window_days:UInt16} = 0 OR c.committer_when >= coalesce({as_of:Nullable(DateTime64(3, 'UTC'))}, now64(3)) - toIntervalDay({time_window_days:UInt16})) )`},
	{"git_commit_files.v1", "git", EvidenceScopeCommit, typedFocusColumns + ` SELECT concat('acr:v1:` + string(contractsv1.ContextFabricEvidenceEntityCommitFile) + `:', c.commit_hash, ':', c.file_path) evidence_ref_id, 'dev_health' system, 'commit_file' entity_type, concat(c.commit_hash, ':', c.file_path) entity_id, if(lengthUTF8(ifNull(c.file_path, '')) BETWEEN 1 AND 1000, ifNull(c.file_path, ''), concat('commit file ', c.commit_hash)) display_label, '' safe_uri, ` + sqlProvenanceNative + ` provenance, 1.0 confidence, concat(toString(c.additions), ' additions, ', toString(c.deletions), ' deletions') citation, c.last_synced observed_at, if(c.file_path = '__AGGREGATE__', '', ` + fileFocusKeySQL("c.repo_id", "c.file_path") + `) focus_key FROM git_commit_stats AS c FINAL INNER JOIN repos AS repo FINAL ON repo.id = c.repo_id AND repo.org_id = c.org_id WHERE c.org_id = {org_id:String} AND repo.org_id = {org_id:String} AND repo.id = {repo_id:UUID} AND ({commit_sha:String} = '' OR c.commit_hash = {commit_sha:String}) AND (empty({files:Array(String)}) OR has({files:Array(String)}, c.file_path)) AND ({as_of:Nullable(DateTime64(3, 'UTC'))} IS NULL OR c.last_synced <= {as_of:Nullable(DateTime64(3, 'UTC'))}) )`},
	{"pull_requests.v1", "git", EvidenceScopeBranch, typedSubjectColumns + ` SELECT concat('acr:v1:` + string(contractsv1.ContextFabricEvidenceEntityPullRequest) + `:', toString(p.number)) evidence_ref_id, 'dev_health' system, 'pull_request' entity_type, toString(p.number) entity_id, if(lengthUTF8(ifNull(p.title, '')) BETWEEN 1 AND 1000, ifNull(p.title, ''), concat('PR #', toString(p.number))) display_label, '' safe_uri, ` + sqlProvenanceNative + ` provenance, 1.0 confidence, if(lengthUTF8(ifNull(p.state, '')) BETWEEN 1 AND 2000, ifNull(p.state, ''), concat('PR #', toString(p.number))) citation, p.last_synced observed_at, concat('pull_request:', toString(p.repo_id), ':', toString(p.number)) subject_key FROM git_pull_requests AS p FINAL INNER JOIN repos AS repo FINAL ON repo.id = p.repo_id AND repo.org_id = p.org_id WHERE p.org_id = {org_id:String} AND repo.org_id = {org_id:String} AND repo.id = {repo_id:UUID} AND ({branch:String} = '' OR p.head_branch = {branch:String} OR p.base_branch = {branch:String}) AND ({as_of:Nullable(DateTime64(3, 'UTC'))} IS NULL OR p.last_synced <= {as_of:Nullable(DateTime64(3, 'UTC'))}) AND ({time_window_days:UInt16} = 0 OR p.last_synced >= coalesce({as_of:Nullable(DateTime64(3, 'UTC'))}, now64(3)) - toIntervalDay({time_window_days:UInt16})) )`},
	{"pull_request_reviews.v1", "git", EvidenceScopeBranch, standardColumns + ` SELECT ` + evidenceref.SQL(contractsv1.ContextFabricEvidenceEntityReviewV2, "r.repo_id", "toString(r.number)", "r.review_id") + ` evidence_ref_id, 'dev_health' system, 'pull_request_review' entity_type, r.review_id entity_id, concat('PR #', toString(r.number), ' review') display_label, '' safe_uri, ` + sqlProvenanceNative + ` provenance, 1.0 confidence, if(lengthUTF8(ifNull(r.state, '')) BETWEEN 1 AND 2000, ifNull(r.state, ''), concat('review_id=', r.review_id)) citation, r.submitted_at observed_at FROM git_pull_request_reviews AS r FINAL INNER JOIN git_pull_requests AS p FINAL ON r.repo_id = p.repo_id AND r.number = p.number AND r.org_id = p.org_id INNER JOIN repos AS repo FINAL ON repo.id = r.repo_id AND repo.org_id = r.org_id WHERE r.org_id = {org_id:String} AND repo.org_id = {org_id:String} AND repo.id = {repo_id:UUID} AND ({branch:String} = '' OR p.head_branch = {branch:String} OR p.base_branch = {branch:String}) AND ({as_of:Nullable(DateTime64(3, 'UTC'))} IS NULL OR r.submitted_at <= {as_of:Nullable(DateTime64(3, 'UTC'))}) AND ({time_window_days:UInt16} = 0 OR r.submitted_at >= coalesce({as_of:Nullable(DateTime64(3, 'UTC'))}, now64(3)) - toIntervalDay({time_window_days:UInt16})) )`},
	{"ci_pipeline_runs.v1", "ci", EvidenceScopeBranch, standardColumns + ` SELECT concat('acr:v1:` + string(contractsv1.ContextFabricEvidenceEntityCI) + `:', c.run_id) evidence_ref_id, 'dev_health' system, 'ci_pipeline_run' entity_type, c.run_id entity_id, ` + CIRunLabelSQL("c.pipeline_name", "c.run_id") + ` display_label, '' safe_uri, ` + sqlProvenanceNative + ` provenance, 1.0 confidence, if(lengthUTF8(ifNull(c.status, '')) BETWEEN 1 AND 2000, ifNull(c.status, ''), concat('run_id=', c.run_id)) citation, coalesce(c.finished_at, c.started_at) observed_at FROM ci_pipeline_runs AS c FINAL INNER JOIN repos AS repo FINAL ON repo.id = c.repo_id AND repo.org_id = c.org_id WHERE c.org_id = {org_id:String} AND repo.org_id = {org_id:String} AND repo.id = {repo_id:UUID} AND ({branch:String} = '' OR c.branch = {branch:String}) AND ({as_of:Nullable(DateTime64(3, 'UTC'))} IS NULL OR c.started_at <= {as_of:Nullable(DateTime64(3, 'UTC'))}) AND ({time_window_days:UInt16} = 0 OR c.started_at >= coalesce({as_of:Nullable(DateTime64(3, 'UTC'))}, now64(3)) - toIntervalDay({time_window_days:UInt16})) )`},
	{"work_graph.v1", "work_graph", EvidenceScopeRepo, standardColumns + ` SELECT concat('acr:v1:` + string(contractsv1.ContextFabricEvidenceEntityGraph) + `:', e.edge_id) evidence_ref_id, 'dev_health' system, 'work_graph_edge' entity_type, e.edge_id entity_id, leftUTF8(concat(` + workGraphEndpointLabelSQL("e.source_id", "e.source_type", "ps") + `, ' ', replaceAll(e.edge_type, '_', ' '), ' ', ` + workGraphEndpointLabelSQL("e.target_id", "e.target_type", "pt") + `), 1000) display_label, '' safe_uri, e.provenance provenance, e.confidence confidence, if(lengthUTF8(ifNull(evidence, '')) BETWEEN 1 AND 2000, ifNull(evidence, ''), concat('edge_id=', edge_id)) citation, e.discovered_at observed_at FROM work_graph_edges AS e FINAL LEFT JOIN (` + workGraphPullRequestsSQL + `) AS ps ON ps.ref = e.source_id LEFT JOIN (` + workGraphPullRequestsSQL + `) AS pt ON pt.ref = e.target_id WHERE e.org_id = {org_id:String} AND ` + WorkGraphEdgeScopeSQL("e.") + ` AND ({task_ref:String} = '' OR e.source_id = {task_ref:String} OR e.target_id = {task_ref:String}) AND ({commit_sha:String} = '' OR e.source_id = {commit_sha:String} OR e.target_id = {commit_sha:String} OR e.source_id = concat(toString({repo_id:UUID}), '@', {commit_sha:String}) OR e.target_id = concat(toString({repo_id:UUID}), '@', {commit_sha:String})) AND ({as_of:Nullable(DateTime64(3, 'UTC'))} IS NULL OR e.discovered_at <= {as_of:Nullable(DateTime64(3, 'UTC'))}) )`},
	{"ai_workflow_runs.v1", "ai_workflow", EvidenceScopeRepo, standardColumns + ` SELECT concat('acr:v1:` + string(contractsv1.ContextFabricEvidenceEntityAIRun) + `:', run_id) evidence_ref_id, 'dev_health' system, 'ai_workflow_run' entity_type, run_id entity_id, if(lengthUTF8(trimBoth(concat(ifNull(provider, ''), ' ', ifNull(run_kind, ''), ' ', ifNull(status, '')))) BETWEEN 1 AND 1000, concat(ifNull(provider, ''), ' ', ifNull(run_kind, ''), ' ', ifNull(status, '')), concat('AI workflow ', run_id)) display_label, '' safe_uri, ` + sqlProvenanceNative + ` provenance, 1.0 confidence, if(lengthUTF8(ifNull(status, '')) BETWEEN 1 AND 2000, ifNull(status, ''), concat('run_id=', run_id)) citation, observed_at FROM ai_workflow_runs FINAL WHERE toString(org_id) = {org_id:String} AND repo_id = {repo_id:UUID} AND ({as_of:Nullable(DateTime64(3, 'UTC'))} IS NULL OR observed_at <= {as_of:Nullable(DateTime64(3, 'UTC'))}) AND ({time_window_days:UInt16} = 0 OR observed_at >= coalesce({as_of:Nullable(DateTime64(3, 'UTC'))}, now64(3)) - toIntervalDay({time_window_days:UInt16})) )`},
	{"ai_workflow_artifacts.v1", "ai_workflow", EvidenceScopeRepo, standardColumns + ` SELECT concat('acr:v1:` + string(contractsv1.ContextFabricEvidenceEntityAIArtifact) + `:', edge_id) evidence_ref_id, 'dev_health' system, artifact_type entity_type, artifact_id entity_id, concat('AI artifact ', artifact_id) display_label, '' safe_uri, ` + aiWorkflowArtifactProvenanceMapping + ` provenance, confidence, if(lengthUTF8(ifNull(evidence, '')) BETWEEN 1 AND 2000, ifNull(evidence, ''), concat('artifact_id=', artifact_id)) citation, observed_at FROM ai_workflow_artifact_edges FINAL WHERE toString(org_id) = {org_id:String} AND repo_id = {repo_id:UUID} AND ({as_of:Nullable(DateTime64(3, 'UTC'))} IS NULL OR observed_at <= {as_of:Nullable(DateTime64(3, 'UTC'))}) )`},
	{"ai_review_outcomes.v1", "ai_workflow", EvidenceScopeRepo, standardColumns + ` SELECT concat('acr:v1:` + string(contractsv1.ContextFabricEvidenceEntityReviewOutcome) + `:', edge_id) evidence_ref_id, 'dev_health' system, 'review_outcome' entity_type, review_outcome_id entity_id, concat('PR ', pr_id, ' review outcome') display_label, '' safe_uri, ` + aiReviewOutcomeProvenanceMapping + ` provenance, confidence, if(lengthUTF8(trimBoth(concat(ifNull(outcome, ''), ifNull(evidence, '')))) BETWEEN 1 AND 2000, concat(ifNull(outcome, ''), ': ', ifNull(evidence, '')), concat('review_outcome_id=', review_outcome_id)) citation, observed_at FROM work_graph_pr_review_outcome_edges FINAL WHERE toString(org_id) = {org_id:String} AND repo_id = {repo_id:UUID} AND ({as_of:Nullable(DateTime64(3, 'UTC'))} IS NULL OR observed_at <= {as_of:Nullable(DateTime64(3, 'UTC'))}) )`},
	{"deployments.v1", "delivery", EvidenceScopeRepo, typedDeploymentColumns + ` SELECT concat('acr:v1:` + string(contractsv1.ContextFabricEvidenceEntityDeployment) + `:', d.deployment_id) evidence_ref_id, 'dev_health' system, 'deployment' entity_type, d.deployment_id entity_id, if(lengthUTF8(ifNull(d.environment, '')) BETWEEN 1 AND 1000, concat(ifNull(d.environment, ''), ' deployment'), concat('deployment ', d.deployment_id)) display_label, '' safe_uri, ` + sqlProvenanceNative + ` provenance, 1.0 confidence, if(d.release_ref != '', concat('status=', ifNull(d.status, ''), ', release_ref=', d.release_ref, ', release_ref_confidence=', toString(d.release_ref_confidence)), concat('status=', ifNull(d.status, ''), ', deployment_id=', d.deployment_id)) citation, coalesce(d.deployed_at, d.started_at, d.last_synced) observed_at, ifNull(d.status, '') deployment_status, ifNull(toString(d.pull_request_number), '') pull_request_number, ` + deploymentTierExpression + ` pull_request_tier FROM deployments AS d FINAL INNER JOIN repos AS repo FINAL ON repo.id = d.repo_id AND repo.org_id = d.org_id WHERE d.org_id = {org_id:String} AND repo.org_id = {org_id:String} AND repo.id = {repo_id:UUID} AND ({as_of:Nullable(DateTime64(3, 'UTC'))} IS NULL OR coalesce(d.deployed_at, d.started_at, d.last_synced) <= {as_of:Nullable(DateTime64(3, 'UTC'))}) )`},
	{"incidents.v1", "delivery", EvidenceScopeRepo, standardColumns + ` SELECT concat('acr:v1:` + string(contractsv1.ContextFabricEvidenceEntityIncident) + `:', i.id) evidence_ref_id, 'dev_health' system, 'incident' entity_type, i.id entity_id, i.title display_label, ifNull(i.source_url, '') safe_uri, ` + incidentRelationshipProvenanceMapping + ` provenance, greatest(0, least(1, coalesce(m.relationship_confidence, i.relationship_confidence, 1.0))) confidence, concat('status=', ifNull(i.normalized_status, ifNull(i.raw_status, '')), ', severity=', ifNull(i.normalized_severity, ifNull(i.raw_severity, ''))) citation, coalesce(i.started_at, i.source_event_at, i.observed_at) observed_at FROM ` + devhealthschema.CurrentOperationalIncidents + ` AS i INNER JOIN ` + devhealthschema.CurrentServiceRepositoryMappings + ` AS m ON i.org_id = m.org_id AND i.service_id = m.service_id WHERE i.org_id = {org_id:String} AND m.org_id = {org_id:String} AND m.repo_id = {repo_id:UUID} AND m.is_active = 1 AND m.valid_from <= coalesce({as_of:Nullable(DateTime64(3, 'UTC'))}, now64(6)) AND (m.valid_to IS NULL OR m.valid_to > coalesce({as_of:Nullable(DateTime64(3, 'UTC'))}, now64(6))) AND i.is_deleted = 0 AND ({as_of:Nullable(DateTime64(3, 'UTC'))} IS NULL OR coalesce(i.started_at, i.source_event_at, i.observed_at) <= {as_of:Nullable(DateTime64(3, 'UTC'))}) AND ({time_window_days:UInt16} = 0 OR coalesce(i.started_at, i.source_event_at, i.observed_at) >= coalesce({as_of:Nullable(DateTime64(3, 'UTC'))}, now64(3)) - toIntervalDay({time_window_days:UInt16})) ORDER BY m.repo_id, i.id, m.relationship_confidence DESC, i.last_synced DESC, m.id ASC LIMIT 1 BY m.repo_id, i.id )`},
	{"deployment_incident_provenance.v1", "work_graph", EvidenceScopeRepo, typedDeploymentIncidentColumns + ` SELECT ` + evidenceref.SQL(contractsv1.ContextFabricEvidenceEntityDeploymentIncidentV2, "assumeNotNull(repo_id)", "deployment_id", "incident_id", "toString(source)") + ` evidence_ref_id, 'dev_health' system, 'deployment_incident_edge' entity_type, edge_id entity_id, concat(deployment_id, ' linked to ', incident_id) display_label, '' safe_uri, ` + deploymentIncidentProvenanceMapping + ` provenance, confidence, if(lengthUTF8(ifNull(evidence, '')) BETWEEN 1 AND 2000, ifNull(evidence, ''), concat('edge_id=', edge_id)) citation, observed_at, deployment_id, incident_id FROM work_graph_deployment_incident_edges FINAL WHERE toString(org_id) = {org_id:String} AND repo_id = {repo_id:UUID} AND ({as_of:Nullable(DateTime64(3, 'UTC'))} IS NULL OR observed_at <= {as_of:Nullable(DateTime64(3, 'UTC'))}) )`},
	// Hotspots are directly observed facts. risk_score is a signed z-score sum (risk magnitude,
	// not evidential confidence), so it remains in the citation and confidence is 1.0.
	{"file_hotspots.v1", "code_metrics", EvidenceScopeRepo, typedFocusColumns + ` SELECT concat('acr:v1:` + string(contractsv1.ContextFabricEvidenceEntityHotspot) + `:', file_path) evidence_ref_id, 'dev_health' system, 'file_hotspot' entity_type, file_path entity_id, file_path display_label, '' safe_uri, ` + sqlProvenanceNative + ` provenance, 1.0 confidence, concat('churn=', toString(churn_loc_30d), ', complexity=', toString(cyclomatic_total)) citation, toDateTime(day) observed_at, ` + fileFocusKeySQL("repo_id", "file_path") + ` focus_key FROM file_hotspot_daily WHERE org_id = {org_id:String} AND repo_id = {repo_id:UUID} AND (empty({files:Array(String)}) OR has({files:Array(String)}, file_path)) AND ({as_of:Nullable(DateTime64(3, 'UTC'))} IS NULL OR toDateTime(day) <= {as_of:Nullable(DateTime64(3, 'UTC'))})` + fileHotspotLatestSnapshotFilter + ` )`},
	{"file_complexity.v1", "code_metrics", EvidenceScopeBranch, typedFocusColumns + ` SELECT concat('acr:v1:` + string(contractsv1.ContextFabricEvidenceEntityComplexity) + `:', file_path) evidence_ref_id, 'dev_health' system, 'file_complexity' entity_type, file_path entity_id, file_path display_label, '' safe_uri, ` + sqlProvenanceNative + ` provenance, 1.0 confidence, concat('complexity=', toString(cyclomatic_total)) citation, toDateTime(as_of_day) observed_at, ` + fileFocusKeySQL("repo_id", "file_path") + ` focus_key FROM file_complexity_snapshots WHERE org_id = {org_id:String} AND repo_id = {repo_id:UUID} AND ({branch:String} = '' OR ref = {branch:String}) AND (empty({files:Array(String)}) OR has({files:Array(String)}, file_path)) AND ({as_of:Nullable(DateTime64(3, 'UTC'))} IS NULL OR toDateTime(as_of_day) <= {as_of:Nullable(DateTime64(3, 'UTC'))})` + fileComplexityLatestSnapshotFilter + ` )`},
}
