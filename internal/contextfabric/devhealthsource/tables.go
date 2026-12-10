package devhealthsource

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/dependencyrelation"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/devhealthschema"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/evidenceref"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/identity"
	"github.com/full-chaos/dev-health-acr/internal/contextpacket"
	contractsv1 "github.com/full-chaos/dev-health-acr/internal/contracts/v1"
)

type entityTable struct {
	name string
	// dimension marks a table of entities other producers' rows refer to. A
	// from-zero build reads such a table whole before the fact walk when the
	// first read did not return all of it (dimension_phase.go).
	dimension bool
	// carry says the window walk may serve this table's next page from the rows of an earlier complete read within one call. Set only for tables the carry parity test passes.
	carry bool
	query func(ctx context.Context, client contextpacket.ClickHouseQueryClient, orgID string, cursor cursorState, limit int) (rows []candidate, truncated bool, err error)
	// subjectKinds names the ENTITY subject kinds this producer emits, and
	// it is declared here rather than in any consumer because a consumer's
	// copy is a second list that drifts. A relationship-only producer
	// declares none.
	//
	// The declaration is not taken on trust: a pin test executes every
	// producer in this registry against seeded rows and fails unless the
	// kinds it actually emits are exactly the kinds declared here, in both
	// directions. So the registry is the authority and execution is the
	// proof; a producer added with no declaration, or with a stale one,
	// fails that pin rather than going unasserted.
	subjectKinds []contractsv1.ContextFabricSubjectKind
	// stampsSyncedAt (CHAOS-12649) says the table pages on its rows' own
	// last_synced, so a row's walk position is its sync stamp, and readTable
	// writes it on each entity of a declared kind
	// (contextfabric.ProjectionSyncedAtProperty). A pin requires the table's
	// declared cursor expression to be that column.
	stampsSyncedAt bool
}

// devhealthschema:not-a-production-replica this is the PRODUCER REGISTRY -- it pairs each table
// with the query that reads it. It mirrors no column types,
// engines or sort keys, so it cannot drift from production the way a rival
// schema declaration would; devhealthschema remains the only physical source.
// entityTables is the bounded, documented coverage of canonical Dev Health
// data this source projects today. Every table here is one this repository
// already reads for context packets (internal/contextpacket/source_queries.go);
// no new ingest path is introduced. work_graph_edges and
// work_graph_pr_review_outcome_edges are intentionally excluded: their
// source_id/target_id columns don't carry a subject kind, and guessing one
// would risk mis-typed relationships entering the graph -- see
// docs/design/context-fabric-projection-worker.md. git_pull_request_reviews
// and ci_pipeline_runs (CHAOS-3753 codex finding C7) are included: PR
// reviews and CI runs are core work-graph signal, and both are already read
// for context packets (source_queries.go's pull_request_reviews.v1 /
// ci_pipeline_runs.v1), so this reuses that same join shape rather than
// inventing a new one. work_items_hierarchy (CHAOS-3779) is not a distinct
// ClickHouse table -- it self-joins work_items on parent_id, a column
// work_item_dependencies never carries, to project the PART_OF edge type.
var entityTables = []entityTable{
	{name: "repos", dimension: true, stampsSyncedAt: true, query: queryRepositories, subjectKinds: []contractsv1.ContextFabricSubjectKind{contractsv1.ContextFabricSubjectRepository}},
	{name: "work_items", stampsSyncedAt: true, query: queryWorkItems, subjectKinds: []contractsv1.ContextFabricSubjectKind{contractsv1.ContextFabricSubjectWorkItem}},
	{name: "git_pull_requests", stampsSyncedAt: true, query: queryPullRequests, subjectKinds: []contractsv1.ContextFabricSubjectKind{contractsv1.ContextFabricSubjectPullRequest}},
	{name: "deployments", stampsSyncedAt: true, query: queryDeployments, subjectKinds: []contractsv1.ContextFabricSubjectKind{contractsv1.ContextFabricSubjectDeployment}},
	{name: "operational_incidents", query: queryIncidents, subjectKinds: []contractsv1.ContextFabricSubjectKind{contractsv1.ContextFabricSubjectIncident}},
	{name: "work_item_dependencies", query: queryWorkItemDependencies},
	{name: "work_items_hierarchy", query: queryWorkItemHierarchy},
	// The Issue <> Pull request link of record. Relationship-only: it
	// projects LINKS_PULL_REQUEST between nodes other producers write.
	{name: "work_graph_issue_pr", query: queryIssuePullRequestLinks},
	// devhealthschema:not-a-production-replica registry TAIL -- the same producer list continues here,
	// past the reach of the marker on the declaration above. Still a
	// table-to-query pairing that mirrors no column type, engine or sort key.
	{name: "work_graph_deployment_incident_edges", query: queryDeploymentIncidentEdges},
	{name: "git_pull_request_reviews", stampsSyncedAt: true, query: queryPullRequestReviews, subjectKinds: []contractsv1.ContextFabricSubjectKind{contractsv1.ContextFabricSubjectPullRequestReview}},
	{name: "ci_pipeline_runs", stampsSyncedAt: true, query: queryCIRuns, subjectKinds: []contractsv1.ContextFabricSubjectKind{contractsv1.ContextFabricSubjectCIRun}},
}

// ProjectedSubjectKinds returns, sorted, every entity subject kind the
// canonical Dev Health ClickHouse projection emits -- the union of what the
// producer registries themselves declare, never a list maintained beside
// them.
//
// WHY A CONSUMER NEEDS THIS AT ALL. Whether a subject kind can be served as
// a COHORT is two facts, and only one of them lives with the fact providers:
// a provider declares which kinds it can read facts FOR, but nothing in that
// declaration says the graph holds any member of that kind to read facts
// ABOUT. A kind admitted as servable with no projected population yields an
// answer over an empty set; a kind with a population and a declaring
// producer that is NOT admitted is a question the service refuses while
// holding everything needed to answer it. The seam allow-list is the
// decision; this is the population half of the evidence for it.
//
// Relationship-only producers contribute nothing: they emit edges between
// subjects other producers already project, so counting their endpoints
// would claim a population this projection never creates on its own.
func ProjectedSubjectKinds() []contractsv1.ContextFabricSubjectKind {
	seen := map[contractsv1.ContextFabricSubjectKind]bool{}
	for _, table := range entityTables {
		for _, kind := range table.subjectKinds {
			seen[kind] = true
		}
	}
	for _, table := range teamsProjectsTables(nil, nil, nil, nil) {
		for _, kind := range table.subjectKinds {
			seen[kind] = true
		}
	}
	kinds := make([]contractsv1.ContextFabricSubjectKind, 0, len(seen))
	for kind := range seen {
		kinds = append(kinds, kind)
	}
	sort.Slice(kinds, func(i, j int) bool { return kinds[i] < kinds[j] })
	return kinds
}

// sincePredicate builds the keyset-pagination predicate. rowKeyExpr MUST be
// a SQL expression that, for a given row, evaluates to exactly the same
// string every candidate scanned from that row uses as candidate.sortKey
// (see each query function below) -- CHAOS-3753 codex finding C5: a
// mismatched or ambiguous tiebreaker (the previous version hardcoded the
// bare identifier "id", which -- in every query joining "repos AS r" --
// resolved to repos.id, not the entity's own id, silently paginating on
// the wrong column for every table except repos itself) causes rows to be
// skipped or replayed whenever two rows share the same timestampExpr
// value, which is common (bulk syncs land in the same second).
//
// CHAOS-7263: the bound is sent as an Int64 of MICROSECONDS and rebuilt in
// SQL (sinceBoundSQL), never as a bound time value: the driver sends a
// DateTime64 parameter at millisecond precision, and against a DateTime64(6)
// cursor column (teams.last_synced, operational_incidents.last_synced) a
// truncated bound re-reads every row of its millisecond on every page. With
// an ingest-time cursor, one sync batch stamping hundreds of rows with one
// value is the normal case, so a page of rows sharing one millisecond
// repeated forever. Executed: 1,000 teams sharing one microsecond-exact
// stamp, and 1,000 differing only in microseconds, each stalled on page 2
// with the truncated bound (ingest_cursor_integration_test.go).
func sincePredicate(cursor cursorState, timestampExpr, rowKeyExpr string) string {
	if cursor.Since.IsZero() && cursor.After == "" {
		return ""
	}
	return fmt.Sprintf(" AND (%s > %s OR (%s = %s AND toString(%s) > {after:String}))", timestampExpr, sinceBoundSQL, timestampExpr, sinceBoundSQL, rowKeyExpr)
}

// sinceBoundSQL is the keyset bound at full DateTime64(6) precision, from the
// since_us binding (rowLimitBindings).
const sinceBoundSQL = "fromUnixTimestamp64Micro({since_us:Int64}, 'UTC')"

// orderBy is sincePredicate's ORDER BY counterpart: the same
// (timestampExpr, rowKeyExpr) pair, so the rows this query returns are in
// exactly the order the predicate above assumes for the next page. Every
// query below builds its ORDER BY through this helper rather than
// hand-writing a possibly-divergent one.
func orderBy(timestampExpr, rowKeyExpr string) string {
	return fmt.Sprintf(" ORDER BY %s ASC, toString(%s) ASC LIMIT {row_limit:UInt32}", timestampExpr, rowKeyExpr)
}

// havingSincePredicate is sincePredicate for a query whose pagination
// timestamp is an AGGREGATE (CHAOS-4542): the identical keyset condition,
// emitted as HAVING because a WHERE cannot reference an aggregate.
//
// It DELEGATES rather than restating the condition. The two spellings
// drifting apart would mean a page boundary that skips or replays rows --
// silently, and exactly the class sincePredicate's own doc comment was
// written about. One definition, two placements.
func havingSincePredicate(cursor cursorState, timestampExpr, rowKeyExpr string) string {
	predicate := sincePredicate(cursor, timestampExpr, rowKeyExpr)
	if predicate == "" {
		return ""
	}
	// sincePredicate emits a leading " AND " to extend an existing WHERE;
	// a HAVING clause opens the condition instead.
	return " HAVING " + strings.TrimPrefix(predicate, " AND ")
}

func rowLimitBindings(orgID string, cursor cursorState, limit int) []contextpacket.ClickHouseBinding {
	since := cursor.Since
	if since.IsZero() {
		since = time.Unix(0, 0).UTC()
	}
	return []contextpacket.ClickHouseBinding{
		{Name: "org_id", Value: orgID}, {Name: "since_us", Value: since.UnixMicro()}, {Name: "after", Value: cursor.After},
		{Name: "row_limit", Value: uint32(limit) + 1},
	}
}

// fetch runs statement (which must select exactly the columns scan expects,
// in order) and reports whether more than limit rows were available. scan
// may return more than one candidate per row (e.g. an entity plus its
// BELONGS_TO_REPOSITORY relationship); truncation is still decided per row,
// not per candidate, to match the SQL LIMIT. Every candidate scan returns
// for one row MUST share the same sortKey (the row's keyset-pagination
// identity -- see sincePredicate) regardless of how many candidates that
// row produces.
func fetch(ctx context.Context, client contextpacket.ClickHouseQueryClient, statement string, bindings []contextpacket.ClickHouseBinding, limit int, scan func(contextpacket.ClickHouseRowScanner) ([]candidate, error)) ([]candidate, bool, error) {
	rows, err := client.Query(ctx, statement, bindings)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	rowGroups := make([][]candidate, 0, limit)
	for rows.Next() {
		items, err := scan(rows)
		if err != nil {
			return nil, false, err
		}
		rowGroups = append(rowGroups, items)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	truncated := len(rowGroups) > limit
	if truncated {
		beyond := rowGroups[limit]
		rowGroups = rowGroups[:limit]
		// The first row past the limit shares its cursor position with the
		// last rows kept. A page that ends on that position makes the next
		// keyset predicate (strictly after it) pass the row past the limit, so
		// every row on the position is left for the next page.
		for len(rowGroups) > 0 && sharesPosition(rowGroups[len(rowGroups)-1], beyond) {
			rowGroups = rowGroups[:len(rowGroups)-1]
		}
	}
	result := make([]candidate, 0, len(rowGroups))
	for _, group := range rowGroups {
		result = append(result, group...)
	}
	return result, truncated, nil
}

// sharesPosition reports whether two scanned rows hold one place in the keyset
// order: the same position and the same row key.
func sharesPosition(row, other []candidate) bool {
	return len(row) > 0 && len(other) > 0 && row[0].position().Equal(other[0].position()) && row[0].sortKey == other[0].sortKey
}

// trailingCursorScanner appends the row's INGEST timestamp (the statement's
// LAST selected column) to whatever the producer's own scan reads, so a
// producer needs no change to its scan list (CHAOS-7263).
type trailingCursorScanner struct {
	contextpacket.ClickHouseRowScanner
	at *time.Time
}

func (t trailingCursorScanner) Scan(dest ...any) error {
	return t.ClickHouseRowScanner.Scan(append(dest[:len(dest):len(dest)], t.at)...)
}

// fetchIngest is fetch for a producer whose statement selects the row's
// INGEST timestamp as its LAST column and paginates on it (CHAOS-7263): every
// candidate the row yields takes that timestamp as its cursor position, while
// its exposed observedAt is untouched.
func fetchIngest(ctx context.Context, client contextpacket.ClickHouseQueryClient, statement string, bindings []contextpacket.ClickHouseBinding, limit int, scan func(contextpacket.ClickHouseRowScanner) ([]candidate, error)) ([]candidate, bool, error) {
	return fetch(ctx, client, statement, bindings, limit, func(r contextpacket.ClickHouseRowScanner) ([]candidate, error) {
		var ingestAt time.Time
		items, err := scan(trailingCursorScanner{ClickHouseRowScanner: r, at: &ingestAt})
		if err != nil {
			return nil, err
		}
		for i := range items {
			if items[i].cursorAt.IsZero() && !ingestAt.IsZero() {
				items[i].cursorAt = ingestAt.UTC()
			}
		}
		return items, nil
	})
}

func queryRepositories(ctx context.Context, client contextpacket.ClickHouseQueryClient, orgID string, cursor cursorState, limit int) ([]candidate, bool, error) {
	statement := repositoryColumns + `
WHERE org_id = {org_id:String}` + sincePredicate(cursor, "last_synced", "id") + orderBy("last_synced", "id")
	return fetchRepositories(ctx, client, orgID, statement, rowLimitBindings(orgID, cursor, limit), limit, cursor.Since.IsZero())
}

// repositoriesReconcileQuery is queryRepositories' reconcile-pass read
// (reconcile.go): the organization's current repos in id order after `after`,
// without the cursor predicate, through the same row scan, first-seen rule and
// row labels as readTable gives the paged read.
func repositoriesReconcileQuery(ctx context.Context, client contextpacket.ClickHouseQueryClient, orgID, after string, limit int) ([]candidate, bool, error) {
	statement := repositoryColumns + `
WHERE org_id = {org_id:String} AND toString(id) > {after:String}
ORDER BY toString(id) ASC LIMIT {row_limit:UInt32}`
	rows, truncated, err := fetchRepositories(ctx, client, orgID, statement, rowLimitBindings(orgID, cursorState{After: after}, limit), limit, false)
	for _, table := range entityTables {
		if table.name == "repos" {
			labelRows(table, rows)
		}
	}
	return rows, truncated, err
}

// repositoryColumns is the SELECT the repository row scan reads.
const repositoryColumns = `SELECT toString(id), repo, ifNull(provider, ''), last_synced, created_at, ifNull(tags, '') FROM repos FINAL`

// fetchRepositories is the one builder of the repository entity: the paged
// read and the reconcile pass both run it. fromZero is only the start
// decision line's level (applyRepositoryFirstSeen).
func fetchRepositories(ctx context.Context, client contextpacket.ClickHouseQueryClient, orgID, statement string, bindings []contextpacket.ClickHouseBinding, limit int, fromZero bool) ([]candidate, bool, error) {
	items, truncated, err := fetch(ctx, client, statement, bindings, limit, func(r contextpacket.ClickHouseRowScanner) ([]candidate, error) {
		var id, slug, provider, rawTags string
		var observedAt, createdAt time.Time
		if err := r.Scan(&id, &slug, &provider, &observedAt, &createdAt, &rawTags); err != nil {
			return nil, err
		}
		observedAt = observedAt.UTC()
		subject := contractsv1.ContextFabricSubjectRef{Kind: contractsv1.ContextFabricSubjectRepository, CanonicalID: contextfabric.RepositoryCanonicalID(id), Label: slug}
		// CHAOS-3833 (embed-text spec §2): the repository template's tags
		// field -- a JSON-rendered string array in production, parsed,
		// sorted and joined at the producer so the same row always yields
		// one canonical value.
		properties := map[string]contractsv1.ContextFabricScalarValue{}
		setStringProperty(properties, "tags", parsedRepoTags(rawTags), 0)
		if len(properties) == 0 {
			properties = nil
		}
		// repos records no deletion column, so a repository's window is
		// open-ended, with no recorded end. Its start is settled after the
		// page is read (applyRepositoryFirstSeen): created_at alone is
		// rewritten to the sync stamp on every sync, so it is only a start
		// while it is earlier than the sync.
		entity := contractsv1.ContextFabricEntityProjection{
			Subject: subject, Properties: properties, Authorization: repoAuthorization(slug), EvidenceRefIDs: []string{contractsv1.EvidenceRefID(contractsv1.ContextFabricEvidenceEntityRepository, id)},
			ObservedAt: observedAt, ValidFrom: repositoryCreatedStart(createdAt, observedAt), SourceVersion: ClickHouseSourceVersion,
		}
		if provider != "" {
			entity.ProviderIDs = map[string]string{provider: id}
		}
		// CHAOS-3884 Part A: bare-name and provider-variant aliases, so a
		// bare-name/provider-qualified query surfaces this repository in
		// the clarification pool (retrievalHandles/repositorySearchText
		// already fold entity.Aliases/ProviderAliases into the SAME
		// indexed search text the canonical slug uses -- no falkorgraph
		// search-path change needed for this half; only projection-time
		// data was missing). distinctNonEmpty (teams_projects.go, same
		// package) drops "" entries so an unqualified slug or an unset
		// provider contributes nothing rather than a spurious empty alias.
		if alias := repositoryBareNameAlias(slug); alias != "" {
			entity.Aliases = distinctNonEmpty(alias)
		}
		if alias := repositoryProviderAlias(provider, slug); alias != "" {
			entity.ProviderAliases = distinctNonEmpty(alias)
		}
		return []candidate{{observedAt: observedAt, sortKey: id, entity: &entity}}, nil
	})
	if err != nil {
		return nil, false, err
	}
	applyRepositoryFirstSeen(ctx, client, orgID, fromZero, items)
	return items, truncated, nil
}

// queryWorkItems LEFT JOINs repos (CHAOS-3785; was INNER JOIN): Linear-sourced
// work items carry repo_id = the zero UUID at ingest (Linear issues are not
// tied to a single git repo), which never matches any repos row. An INNER
// JOIN therefore silently dropped ~every row for a Linear-only or
// Linear-dominant organization -- live-verified against org
// 70d529e0-3c06-4597-8480-794fd02328b6: 3282 of 3288 work items carried the
// zero repo_id and never projected. w.org_id = {org_id:String} in the WHERE
// clause is already the organization-scope guard (it does not depend on the
// repos join); the repos join now does one thing only -- resolve optional
// repo attributes (slug, BELONGS_TO_REPOSITORY) when a real repository
// exists. ifNull(r.repo, ”) covers a backend with join_use_nulls enabled;
// this deployment's repos.repo is a non-Nullable String, so an unmatched
// LEFT JOIN already yields ” by default, but every other optional column
// in this file guards the same way.
// queryWorkItems mints work_item.v2:<repo_id>:<enc(work_item_id)> (design
// brief D-4/§1.3: the work_item exemption is withdrawn -- repo_id is used
// VERBATIM including the zero-UUID sentinel a Linear-sourced row carries,
// because that value IS the row's own natural-key value, not an absence to
// special-case). The pagination rowKey (D-6) carries the same qualifier.
func queryWorkItems(ctx context.Context, client contextpacket.ClickHouseQueryClient, orgID string, cursor cursorState, limit int) ([]candidate, bool, error) {
	statement := workItemColumns + `, w.last_synced
FROM work_items AS w FINAL LEFT JOIN repos AS r FINAL ON r.id = w.repo_id AND r.org_id = w.org_id
WHERE w.org_id = {org_id:String}` + sincePredicate(cursor, "w.last_synced", workItemRowKey) + orderBy("w.last_synced", workItemRowKey)
	return fetchIngest(ctx, client, statement, rowLimitBindings(orgID, cursor, limit), limit, scanWorkItemRow)
}

// workItemRowKey is the work-item keyset tiebreaker, the row's own
// (repo_id, work_item_id).
const workItemRowKey = "concat(toString(w.repo_id), ':', w.work_item_id)"

// workItemColumns is the SELECT list scanWorkItemRow reads, before the
// trailing cursor column each statement adds.
var workItemColumns = `SELECT w.work_item_id, toString(w.repo_id), ifNull(r.repo, ''), ifNull(w.title, ''), ifNull(w.status, ''), ifNull(w.url, ''), w.updated_at,
       w.created_at, ` + nullableTimestamp("coalesce(w.completed_at, w.closed_at)") + `,
       ifNull(w.type, ''), ifNull(w.native_team_key, ''), ifNull(w.project_name, ''), w.labels`

// scanWorkItemRow builds one work item's entity (and its repository edge)
// from a row of workItemColumns. It is the one row builder of the work-item
// entity: queryWorkItems and the membership refresh (CHAOS-12226) both use
// it, so the two cannot write a work item differently.
func scanWorkItemRow(r contextpacket.ClickHouseRowScanner) ([]candidate, error) {
	{
		var workItemID, repoID, repoSlug, title, status, url string
		var itemType, teamKey, projectName string
		var labels []string
		var observedAt, createdAt, endedAt time.Time
		var hasEnded uint8
		if err := r.Scan(&workItemID, &repoID, &repoSlug, &title, &status, &url, &observedAt, &createdAt, &hasEnded, &endedAt,
			&itemType, &teamKey, &projectName, &labels); err != nil {
			return nil, err
		}
		observedAt = observedAt.UTC()
		canonicalID, omitted, err := identity.Derive(identity.KindWorkItem, []string{repoID, workItemID}, nil)
		if err != nil {
			return nil, err
		}
		rowSortKey := repoID + ":" + workItemID
		if omitted {
			return []candidate{progressCandidate(observedAt, rowSortKey)}, nil
		}
		// A work item is valid from creation until it completed or
		// closed, whichever the source recorded; an open item has no end.
		validFrom, validTo := requiredTime(createdAt), optionalTime(hasEnded, endedAt)
		// Deliberately assigns the RAW title: item_normalization.go's pass
		// trims every label in this package, and it is the only place that
		// counts the repair. An earlier revision of that change trimmed here
		// as well, which repaired the row just as well and made it INVISIBLE
		// -- the three title sites are the ones an operator most wants on the
		// label_trimmed counter, and a repair applied before the counter is a
		// silent rewrite. The emptiness fallback still tests the TRIMMED
		// value, so a whitespace-only title falls back exactly as before.
		label := title
		if strings.TrimSpace(label) == "" {
			// The raw id stays the stored label: it feeds the search text, whose
			// composition tag would otherwise have to move. The read gives it its
			// reader form (CHAOS-12619).
			label = workItemID
		}
		subject := contractsv1.ContextFabricSubjectRef{Kind: contractsv1.ContextFabricSubjectWorkItem, CanonicalID: canonicalID, Label: label}
		properties := map[string]contractsv1.ContextFabricScalarValue{}
		if status != "" {
			properties["status"] = stringScalar(status)
		}
		// CHAOS-3833 (embed-text spec §2): the fields the work_item
		// template composes. status stays a structured property and is
		// deliberately NOT part of the text (it flips constantly ->
		// re-embed churn); description stays unread (0% populated).
		setStringProperty(properties, "type", itemType, 0)
		setStringProperty(properties, "native_team_key", teamKey, 0)
		setStringProperty(properties, "project_name", projectName, 0)
		setStringProperty(properties, "labels", joinedSortedList(labels, 10, 40, ", "), 0)
		evidenceRefID := contractsv1.EvidenceRefID(contractsv1.ContextFabricEvidenceEntityWorkItem, repoID+":"+workItemID)
		entity := contractsv1.ContextFabricEntityProjection{
			Subject: subject, Properties: properties, Authorization: workItemAuthorization(repoID, repoSlug),
			EvidenceRefIDs: []string{evidenceRefID}, ObservedAt: observedAt,
			ValidFrom: validFrom, ValidTo: validTo, SourceVersion: ClickHouseSourceVersion,
		}
		// CHAOS-3833 (spec §2, review R2): the ticket-key alias derived
		// from work_item_id by the exact first-colon rule. It enters
		// Aliases -- lexical exact-match gains it too -- and the
		// composition leads the text with it.
		if alias := ticketKeyAlias(workItemID); alias != "" {
			entity.Aliases = []string{alias}
		}
		_ = url
		candidates := []candidate{{observedAt: observedAt, sortKey: rowSortKey, entity: &entity}}
		// repoSlug is '' exactly when the LEFT JOIN found no repos match --
		// there is no real repository entity to point a BELONGS_TO_REPOSITORY
		// edge at, so this row emits an entity candidate only.
		if repoSlug != "" {
			candidates = append(candidates, belongsToRepository(subject, repoSlug, repoID, observedAt, evidenceRefID, rowSortKey, validFrom, validTo))
		}
		// A pull request item gets no lower-tier link, and ops deletes the
		// rows of the ones projected while it was an issue, so only its own
		// row can name their edges for retraction.
		if _, isPullRequest := pullRequestWorkItemTypes[strings.ToLower(strings.TrimSpace(itemType))]; isPullRequest {
			tombstone := contractsv1.ContextFabricProjectionTombstone{
				Kind: contextfabric.TombstoneKindOutrankedIssueLinks, CanonicalID: canonicalID,
				Reason:      "a pull request work item gets no lower-tier link",
				EffectiveAt: observedAt, SourceVersion: ClickHouseSourceVersion,
			}
			candidates = append(candidates, candidate{observedAt: observedAt, sortKey: rowSortKey, tombstone: &tombstone})
		}
		return candidates, nil
	}
}

// queryPullRequests scans git_pull_requests.number into a uint32 (CHAOS-3789):
// the column is UInt32 in production, and clickhouse-go's native driver
// rejects scanning a UInt32 column into an int64 destination outright
// ("converting UInt32 to *int64 is unsupported") -- this was never caught by
// a test because the package's fixtures modeled the column as int64, a
// different type than the real backend. The int64 conversion happens right
// after Scan, once the value is safely in Go, so every downstream use
// (canonicalID, label, sort key) is unchanged.
func queryPullRequests(ctx context.Context, client contextpacket.ClickHouseQueryClient, orgID string, cursor cursorState, limit int) ([]candidate, bool, error) {
	const rowKey = "concat(toString(p.repo_id), ':', toString(p.number))"
	// Two reads (CHAOS-8683, prod 307 after the v8 rebuild). The page is
	// chosen on narrow columns only (key, repository slug, version); the wide
	// columns (body above all) are then read for the page's rows alone, a few
	// rows per statement. git_pull_requests is keyed (org_id, repo_id,
	// number) and its cursor column last_synced is the version, not part of
	// the key: a statement that selects body under the cursor predicate reads
	// the body of every granule holding a row the predicate admits, before
	// the LIMIT applies, and each row's older versions in other parts too. On
	// the first ticks after a rebuild (a cursor days back) that is the whole
	// organization, and the read crosses max_bytes_to_read.
	keys, truncated, err := pullRequestPageKeys(ctx, client, `SELECT toString(p.repo_id) AS page_repo_id, r.repo, p.number, p.last_synced
FROM git_pull_requests AS p FINAL INNER JOIN repos AS r FINAL ON r.id = p.repo_id AND r.org_id = p.org_id
WHERE p.org_id = {org_id:String}`+sincePredicate(cursor, "p.last_synced", rowKey)+orderBy("p.last_synced", rowKey), rowLimitBindings(orgID, cursor, limit), limit)
	if err != nil {
		return nil, false, err
	}
	rows, err := readPullRequestRows(ctx, client, orgID, keys, scanPullRequestRow)
	if err != nil {
		return nil, false, err
	}
	return rows, truncated, nil
}

// The wide read's size. ClickHouse reads whole granules: a granule of the
// wide columns is the least one row's body costs, and it is cut at
// index_granularity_bytes (the ClickHouse default, 10 MiB; the pull request
// table sets no other). Each row is read from the one version the page chose,
// without FINAL, so a statement naming n rows reads at most n granules of the
// wide columns. pullRequestWideReadRows keeps n granules within four fifths of
// the client's max_bytes_to_read, the fifth left for the narrow columns
// PREWHERE reads: 5 rows under prod's 64 MiB.
var pullRequestGranuleBytes uint64 = 10 << 20

// defaultReadByteLimit is the dev-health-go client's own max_bytes_to_read,
// what a source with no recorded limit reads under.
const defaultReadByteLimit uint64 = 64 << 20

type readByteLimitKey struct{}

func withReadByteLimit(ctx context.Context, limit uint64) context.Context {
	if limit == 0 {
		return ctx
	}
	return context.WithValue(ctx, readByteLimitKey{}, limit)
}

func pullRequestWideReadRows(ctx context.Context) int {
	limit, _ := ctx.Value(readByteLimitKey{}).(uint64)
	if limit == 0 {
		limit = defaultReadByteLimit
	}
	rows := int(limit / 5 * 4 / pullRequestGranuleBytes)
	return max(rows, 1)
}

// pullRequestPageKey is one row of a pull request page: its key, its
// repository's slug and the version (last_synced) the page chose.
type pullRequestPageKey struct {
	repoID, repoSlug string
	number           uint32
	version          time.Time
}

// pullRequestPageKeys runs the narrow page read: at most limit rows, and
// whether more were available.
func pullRequestPageKeys(ctx context.Context, client contextpacket.ClickHouseQueryClient, statement string, bindings []contextpacket.ClickHouseBinding, limit int) ([]pullRequestPageKey, bool, error) {
	rows, err := client.Query(ctx, statement, bindings)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	var keys []pullRequestPageKey
	for rows.Next() {
		var key pullRequestPageKey
		if err := rows.Scan(&key.repoID, &key.repoSlug, &key.number, &key.version); err != nil {
			return nil, false, err
		}
		keys = append(keys, key)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	// A pull request is one row per key, so the row past the limit never
	// shares its keyset position with a kept one (fetch's tie rule).
	truncated := len(keys) > limit
	if truncated {
		keys = keys[:limit]
	}
	return keys, truncated, nil
}

// readPullRequestRows reads the wide columns of the page's rows, a few per
// statement, each from the exact version the page chose (no FINAL: the page
// already resolved the final version, and the version names it), and returns
// their candidates in page order. A row whose version changed between the two
// reads is not in this page; the next page reads its new version.
func readPullRequestRows(ctx context.Context, client contextpacket.ClickHouseQueryClient, orgID string, keys []pullRequestPageKey, scan func(contextpacket.ClickHouseRowScanner) ([]candidate, error)) ([]candidate, error) {
	slugs := make(map[string]string, len(keys))
	read := make(map[string][]candidate, len(keys))
	perStatement := pullRequestWideReadRows(ctx)
	for start := 0; start < len(keys); start += perStatement {
		chunk := keys[start:min(start+perStatement, len(keys))]
		bindings := []contextpacket.ClickHouseBinding{{Name: "org_id", Value: orgID}}
		terms := make([]string, len(chunk))
		for i, key := range chunk {
			slugs[key.repoID] = key.repoSlug
			terms[i] = fmt.Sprintf("(p.repo_id = toUUID({r%[1]d:String}) AND p.number = {n%[1]d:UInt32} AND p.last_synced = {v%[1]d:DateTime64(3, 'UTC')})", i)
			bindings = append(bindings,
				contextpacket.ClickHouseBinding{Name: fmt.Sprintf("r%d", i), Value: key.repoID},
				contextpacket.ClickHouseBinding{Name: fmt.Sprintf("n%d", i), Value: key.number},
				contextpacket.ClickHouseBinding{Name: fmt.Sprintf("v%d", i), Value: key.version.UTC()})
		}
		statement := `SELECT toString(p.repo_id) AS wide_repo_id, p.number, ifNull(p.title, ''), ifNull(p.state, ''), p.last_synced,
       p.created_at, ` + nullableTimestamp("coalesce(p.merged_at, p.closed_at)") + `,
       ifNull(p.head_branch, ''), ifNull(p.body, '')
FROM git_pull_requests AS p
PREWHERE p.org_id = {org_id:String} AND (` + strings.Join(terms, " OR ") + `)`
		rows, err := client.Query(ctx, statement, bindings)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			items, err := scan(slugScanner{ClickHouseRowScanner: rows, slugs: slugs})
			if err != nil {
				rows.Close()
				return nil, err
			}
			if len(items) > 0 {
				if _, seen := read[items[0].sortKey]; !seen {
					read[items[0].sortKey] = items
				}
			}
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
	}
	result := make([]candidate, 0, 2*len(keys))
	for _, key := range keys {
		result = append(result, read[fmt.Sprintf("%s:%d", key.repoID, key.number)]...)
	}
	return result, nil
}

// slugScanner reads a wide row, which carries no repository slug, into the
// pull request scan's columns: the slug the page read is placed second.
type slugScanner struct {
	contextpacket.ClickHouseRowScanner
	slugs map[string]string
}

func (s slugScanner) Scan(dest ...any) error {
	if len(dest) < 2 {
		return s.ClickHouseRowScanner.Scan(dest...)
	}
	if err := s.ClickHouseRowScanner.Scan(append([]any{dest[0]}, dest[2:]...)...); err != nil {
		return err
	}
	repoID, ok := dest[0].(*string)
	slug, okSlug := dest[1].(*string)
	if ok && okSlug {
		*slug = s.slugs[*repoID]
	}
	return nil
}

// scanPullRequestRow is the pull request row's scan: the entity and its
// BELONGS_TO_REPOSITORY edge.
func scanPullRequestRow(r contextpacket.ClickHouseRowScanner) ([]candidate, error) {
	var repoID, repoSlug, state string
	var rawNumber uint32
	var title, headBranch, body string
	var observedAt, createdAt, endedAt time.Time
	var hasEnded uint8
	if err := r.Scan(&repoID, &repoSlug, &rawNumber, &title, &state, &observedAt, &createdAt, &hasEnded, &endedAt,
		&headBranch, &body); err != nil {
		return nil, err
	}
	number := int64(rawNumber)
	observedAt = observedAt.UTC()
	// A pull request is valid from creation until it merged or
	// closed; an open one has no end.
	validFrom, validTo := requiredTime(createdAt), optionalTime(hasEnded, endedAt)
	canonicalID := pullRequestCanonicalID(repoID, number)
	rowSortKey := fmt.Sprintf("%s:%d", repoID, number)
	// Raw title, trimmed and counted by item_normalization.go -- see
	// queryWorkItems' note on why the trim does not happen here.
	label := title
	if strings.TrimSpace(label) == "" {
		label = identity.PullRequestLabel(number)
	}
	subject := contractsv1.ContextFabricSubjectRef{Kind: contractsv1.ContextFabricSubjectPullRequest, CanonicalID: canonicalID, Label: label}
	properties := map[string]contractsv1.ContextFabricScalarValue{}
	if state != "" {
		properties["state"] = stringScalar(state)
	}
	// CHAOS-3833 (embed-text spec §2): the pull_request template's
	// fields. head_branch is a free alias carrier (ticket keys inside
	// branch names, e.g. "feat/chaos-1725-..."). Only the BODY HEAD is
	// persisted (first 1,200 runes -- the thesis-bearing part of a PR
	// description, avg 4,485 runes live); whether it joins the
	// composed text at all is the §3 provider-locality body gate's
	// decision at composition time, not this producer's.
	// author_name/author_email stay unread (person PII, spec §3).
	properties["number"] = intScalar(number)
	setStringProperty(properties, "repo", repoSlug, 0)
	setStringProperty(properties, "branch", headBranch, 0)
	setStringProperty(properties, "body", body, 1200)
	evidenceRefID := contractsv1.EvidenceRefID(contractsv1.ContextFabricEvidenceEntityPullRequest, repoID+":"+fmt.Sprint(number))
	entity := contractsv1.ContextFabricEntityProjection{
		Subject: subject, Properties: properties, Authorization: repoAuthorization(repoSlug),
		EvidenceRefIDs: []string{evidenceRefID}, ObservedAt: observedAt,
		ValidFrom: validFrom, ValidTo: validTo, SourceVersion: ClickHouseSourceVersion,
	}
	return []candidate{
		{observedAt: observedAt, sortKey: rowSortKey, entity: &entity},
		belongsToRepository(subject, repoSlug, repoID, observedAt, evidenceRefID, rowSortKey, validFrom, validTo),
	}, nil
}

// queryDeployments mints deployment.v2:<repo_id>:<enc(deployment_id)>
// (design brief D-3, §1.2), the same cross-repo-collision fix as
// queryCIRuns above, applied to an audit-found defect rather than a
// live-verified collision.
func queryDeployments(ctx context.Context, client contextpacket.ClickHouseQueryClient, orgID string, cursor cursorState, limit int) ([]candidate, bool, error) {
	const timestampExpr = "coalesce(d.deployed_at, d.started_at, d.last_synced)"
	const rowKey = "concat(toString(d.repo_id), ':', d.deployment_id)"
	statement := `SELECT toString(d.repo_id), r.repo, d.deployment_id, ifNull(d.status, ''), ifNull(d.environment, ''), ` + timestampExpr + `,
       ` + nullableTimestamp("coalesce(d.started_at, d.deployed_at)") + `, ` + nullableTimestamp("d.finished_at") + `,
       ifNull(d.release_ref, ''), d.last_synced
FROM deployments AS d FINAL INNER JOIN repos AS r FINAL ON r.id = d.repo_id AND r.org_id = d.org_id
WHERE d.org_id = {org_id:String}` + sincePredicate(cursor, "d.last_synced", rowKey) + orderBy("d.last_synced", rowKey)
	return fetchIngest(ctx, client, statement, rowLimitBindings(orgID, cursor, limit), limit, func(r contextpacket.ClickHouseRowScanner) ([]candidate, error) {
		var repoID, repoSlug, deploymentID, status, environment string
		var releaseRef string
		var observedAt, startedAt, finishedAt time.Time
		var hasStarted, hasFinished uint8
		if err := r.Scan(&repoID, &repoSlug, &deploymentID, &status, &environment, &observedAt, &hasStarted, &startedAt, &hasFinished, &finishedAt, &releaseRef); err != nil {
			return nil, err
		}
		observedAt = observedAt.UTC()
		canonicalID, omitted, err := identity.Derive(identity.KindDeployment, []string{repoID, deploymentID}, nil)
		if err != nil {
			return nil, err
		}
		rowSortKey := repoID + ":" + deploymentID
		if omitted {
			return []candidate{progressCandidate(observedAt, rowSortKey)}, nil
		}
		// A deployment is valid while it is running; one still in flight
		// has no recorded end.
		validFrom, validTo := optionalTime(hasStarted, startedAt), optionalTime(hasFinished, finishedAt)
		label := deploymentID
		if environment != "" {
			label = environment + " deployment"
		}
		subject := contractsv1.ContextFabricSubjectRef{Kind: contractsv1.ContextFabricSubjectDeployment, CanonicalID: canonicalID, Label: label}
		properties := map[string]contractsv1.ContextFabricScalarValue{}
		if status != "" {
			properties["status"] = stringScalar(status)
		}
		if environment != "" {
			properties["environment"] = stringScalar(environment)
		}
		// CHAOS-3833 (embed-text spec §2): the deployment template's
		// fields. status is 0% populated live -- nothing to add there.
		setStringProperty(properties, "release_ref", releaseRef, 0)
		setStringProperty(properties, "repo", repoSlug, 0)
		evidenceRefID := contractsv1.EvidenceRefID(contractsv1.ContextFabricEvidenceEntityDeployment, repoID+":"+deploymentID)
		entity := contractsv1.ContextFabricEntityProjection{
			Subject: subject, Properties: properties, Authorization: repoAuthorization(repoSlug),
			EvidenceRefIDs: []string{evidenceRefID}, ObservedAt: observedAt,
			ValidFrom: validFrom, ValidTo: validTo, SourceVersion: ClickHouseSourceVersion,
		}
		return []candidate{
			{observedAt: observedAt, sortKey: rowSortKey, entity: &entity},
			belongsToRepository(subject, repoSlug, repoID, observedAt, evidenceRefID, rowSortKey, validFrom, validTo),
		}, nil
	})
}

// queryIncidents mirrors the existing incidents.v1 evidence query's join
// through operational_service_repository_mappings (internal/contextpacket/
// source_queries.go) rather than inventing a new repo-scoping path.
// is_deleted is the one confirmed soft-delete signal in this schema and
// becomes a ProjectionTombstone.
//
// A row is one incident with the current mappings of its service
// (incidentServiceMappings). The keyset position is the later of the
// incident's ingest stamp and the last write to a current mapping of its
// service (incidentCursorExpr), so a mapping that moves or ends re-reads every
// incident of the service, and the read leaves what a from-zero read leaves:
// an edge per repository an active mapping names, a retracted edge per
// repository only ended mappings name, and no incident when no active mapping
// names a known repository.
func queryIncidents(ctx context.Context, client contextpacket.ClickHouseQueryClient, orgID string, cursor cursorState, limit int) ([]candidate, bool, error) {
	const timestampExpr = "coalesce(i.started_at, i.source_event_at, i.observed_at)"
	// Two reads, as for pull requests: the page is read without the wide
	// description (the statement selects an empty one in its place), then
	// each page row's description is read from the version the page chose, a
	// few incidents per statement (readIncidentDescriptions).
	statement := `SELECT i.id, s.active_repos, s.ended_repos, s.mapping_state, ifNull(i.title, ''),
       ifNull(i.normalized_status, ifNull(i.raw_status, '')), ifNull(i.normalized_severity, ifNull(i.raw_severity, '')),
       ` + timestampExpr + `, i.is_deleted,
       ` + nullableTimestamp("i.started_at") + `, ` + nullableTimestamp("coalesce(i.resolved_at, i.deleted_at)") + `,
       '' AS description_read_later, i.last_synced, ` + incidentCursorExpr + `
FROM ` + devhealthschema.CurrentOperationalIncidents + ` AS i
INNER JOIN ` + incidentServiceMappings + ` AS s ON s.service_id = i.service_id
WHERE i.org_id = {org_id:String}` + sincePredicate(cursor, incidentCursorExpr, "i.id") + orderBy(incidentCursorExpr, "i.id")
	versions := map[string]time.Time{}
	var stats incidentPageStats
	page, truncated, err := fetch(ctx, client, statement, rowLimitBindings(orgID, cursor, limit), limit, func(r contextpacket.ClickHouseRowScanner) ([]candidate, error) {
		var incidentID, mappingState, title, status, severity, description string
		var activeRepos, endedRepos []string
		var observedAt, startedAt, endedAt, ingestedAt, cursorAt time.Time
		var isDeleted, hasStarted, hasEnded uint8
		if err := r.Scan(&incidentID, &activeRepos, &endedRepos, &mappingState, &title, &status, &severity, &observedAt, &isDeleted, &hasStarted, &startedAt, &hasEnded, &endedAt, &description, &ingestedAt, &cursorAt); err != nil {
			return nil, err
		}
		observedAt, cursorAt, ingestedAt = observedAt.UTC(), cursorAt.UTC(), ingestedAt.UTC()
		rows := incidentRowCandidates(incidentRow{
			id: incidentID, activeRepos: parseIncidentRepos(activeRepos), endedRepos: endedRepos,
			title: title, status: status, severity: severity, description: description, deleted: isDeleted != 0,
			observedAt: observedAt, cursorAt: cursorAt,
			validFrom: optionalTime(hasStarted, startedAt), validTo: optionalTime(hasEnded, endedAt),
		}, &stats)
		if cursorAt.After(ingestedAt) {
			stats.mappingRereads++
		}
		versions[incidentID] = ingestedAt
		for i := range rows {
			rows[i].cursorAt = cursorAt
			rows[i].memoVersion = mappingState
		}
		return rows, nil
	})
	if err != nil {
		return nil, false, err
	}
	if stats != (incidentPageStats{}) {
		startLogger(ctx).DebugContext(ctx, "incident page read",
			"org_id", contextfabric.SanitizeLogAttr(orgID),
			"incidents_reread_for_mapping_change", stats.mappingRereads,
			"repository_edges_retracted", stats.edgesRetracted,
			"incidents_unmapped", stats.unmapped)
	}
	if err := readIncidentDescriptions(ctx, client, orgID, page, versions); err != nil {
		return nil, false, err
	}
	return page, truncated, nil
}

// incidentCursorExpr is queryIncidents' keyset position: the incident's ingest
// stamp, or the last write to a current mapping of its service when that is
// later. A mapping write stamps last_synced, an ended mapping included (ops
// providersync/pagerduty_services_effects_clickhouse.go
// pagerDutyServiceMappingTombstone).
const incidentCursorExpr = "greatest(i.last_synced, s.changed_at)"

// incidentServiceMappings is one row per service over its current mappings:
// when one was last written; the repositories its active mappings name, as
// "id|slug", for the repositories the organization knows; the repositories
// its ended mappings name; and a digest of the whole set (mapping_state),
// which tells a late mapping write apart in the overlap memo when it moves no
// keyset position.
const incidentServiceMappings = `(SELECT ms.service_id AS service_id, max(ms.last_synced) AS changed_at,
        arraySort(groupUniqArrayIf(concat(ifNull(toString(ms.repo_id), ''), '|', ifNull(rs.repo, '')), ms.is_active = 1 AND isNotNull(ms.repo_id) AND ifNull(rs.repo, '') != '')) AS active_repos,
        arraySort(groupUniqArrayIf(ifNull(toString(ms.repo_id), ''), ms.is_active = 0 AND isNotNull(ms.repo_id))) AS ended_repos,
        toString(cityHash64(arraySort(groupArray(concat(ms.id, '|', toString(ms.is_active), '|', ifNull(toString(ms.repo_id), ''), '|', ifNull(rs.repo, '')))))) AS mapping_state
    FROM ` + devhealthschema.CurrentServiceRepositoryMappings + ` AS ms
    LEFT JOIN repos AS rs FINAL ON rs.id = ms.repo_id AND rs.org_id = ms.org_id
    GROUP BY ms.service_id)`

// incidentUnmappedReason is the tombstone reason of an incident whose service
// has no active mapping to a known repository; source_deleted is a deleted one.
const incidentUnmappedReason = "unmapped"

type incidentPageStats struct {
	mappingRereads, edgesRetracted, unmapped int
}

type incidentRepo struct{ id, slug string }

type incidentRow struct {
	id, title, status, severity, description string
	activeRepos                              []incidentRepo
	endedRepos                               []string
	deleted                                  bool
	observedAt, cursorAt                     time.Time
	validFrom, validTo                       *time.Time
}

// parseIncidentRepos splits incidentServiceMappings' "id|slug" entries.
func parseIncidentRepos(entries []string) []incidentRepo {
	out := make([]incidentRepo, 0, len(entries))
	for _, entry := range entries {
		if id, slug, ok := strings.Cut(entry, "|"); ok && id != "" && slug != "" {
			out = append(out, incidentRepo{id: id, slug: slug})
		}
	}
	return out
}

// incidentRowCandidates is what one incident row of queryIncidents projects.
func incidentRowCandidates(row incidentRow, stats *incidentPageStats) []candidate {
	canonicalID := "incident:" + row.id
	// A retraction must not be older than what it retracts: the backend
	// deletes only rows observed at or before it, and the incident's node and
	// edges carry its own observed time.
	retractAt := row.cursorAt
	if row.observedAt.After(retractAt) {
		retractAt = row.observedAt
	}
	tombstone := func(kind, id, reason string, effectiveAt time.Time) candidate {
		t := contractsv1.ContextFabricProjectionTombstone{Kind: kind, CanonicalID: id, Reason: reason, EffectiveAt: effectiveAt, SourceVersion: ClickHouseSourceVersion}
		return candidate{observedAt: row.observedAt, sortKey: row.id, tombstone: &t}
	}
	switch {
	case row.deleted:
		return []candidate{tombstone("incident", canonicalID, "source_deleted", row.observedAt)}
	case len(row.activeRepos) == 0:
		// The one place an unmapped incident is decided. A from-zero read
		// does not project it, and its authorization is its repositories: an
		// incident no active mapping ties to a known repository is visible to
		// no repository (fail closed). So it is retracted, with its own reason,
		// told apart from a deleted one.
		stats.unmapped++
		return []candidate{tombstone("incident", canonicalID, incidentUnmappedReason, retractAt)}
	}
	// Raw title, trimmed and counted by item_normalization.go -- see
	// queryWorkItems' note on why the trim does not happen here.
	label := row.title
	if strings.TrimSpace(label) == "" {
		label = row.id
	}
	subject := contractsv1.ContextFabricSubjectRef{Kind: contractsv1.ContextFabricSubjectIncident, CanonicalID: canonicalID, Label: label}
	properties := map[string]contractsv1.ContextFabricScalarValue{}
	if row.status != "" {
		properties["status"] = stringScalar(row.status)
	}
	if row.severity != "" {
		properties["severity"] = stringScalar(row.severity)
	}
	// Only the description HEAD (first 800 runes) is persisted (embed-text
	// spec §2); it is body-class text and follows the §3 provider-locality
	// gate at composition time.
	setStringProperty(properties, "description", row.description, 800)
	evidenceRefID := contractsv1.EvidenceRefID(contractsv1.ContextFabricEvidenceEntityIncident, row.id)
	// The incident belongs to every repository an active mapping names, so a
	// caller of any of them reads it.
	slugs := make([]string, 0, len(row.activeRepos))
	active := map[string]bool{}
	for _, repo := range row.activeRepos {
		slugs = append(slugs, repo.slug)
		active[repo.id] = true
	}
	sort.Strings(slugs)
	entity := contractsv1.ContextFabricEntityProjection{
		Subject: subject, Properties: properties, Authorization: contractsv1.ContextFabricAuthorizationScope{RepositorySlugs: slices.Compact(slugs)},
		EvidenceRefIDs: []string{evidenceRefID}, ObservedAt: row.observedAt,
		ValidFrom: row.validFrom, ValidTo: row.validTo, SourceVersion: ClickHouseSourceVersion,
	}
	out := []candidate{{observedAt: row.observedAt, sortKey: row.id, entity: &entity}}
	for _, repo := range row.activeRepos {
		edge := belongsToRepository(subject, repo.slug, repo.id, row.observedAt, evidenceRefID, row.id, row.validFrom, row.validTo)
		edge.relationship.RelationshipID = incidentRepositoryRelationshipID(canonicalID, repo.id)
		out = append(out, edge)
	}
	for _, repoID := range row.endedRepos {
		if active[repoID] {
			continue
		}
		stats.edgesRetracted++
		out = append(out, tombstone("relationship", incidentRepositoryRelationshipID(canonicalID, repoID), "the service mapping to the repository ended", retractAt))
	}
	return out
}

// incidentRepositoryRelationshipID names an incident's BELONGS_TO_REPOSITORY
// edge per repository: an incident mapped to two repositories has two edges,
// and an edge to a repository whose mapping ended is retracted by its own id.
func incidentRepositoryRelationshipID(incidentCanonicalID, repoID string) string {
	return identity.DeriveRelationship(identity.RelationshipFamilyIncidentRepository, incidentCanonicalID, contextfabric.RepositoryCanonicalID(repoID), "BELONGS_TO_REPOSITORY")
}

// readIncidentDescriptions reads the description of the page's incidents, a
// few per statement, each from the version the page chose (its ingest time),
// without FINAL, and sets it on the page's incident entities. An incident
// whose version moved between the reads keeps no description in this page;
// its new version has a later ingest time, so a later page reads it whole.
func readIncidentDescriptions(ctx context.Context, client contextpacket.ClickHouseQueryClient, orgID string, page []candidate, ingested map[string]time.Time) error {
	type version struct {
		id string
		at time.Time
	}
	var versions []version
	entities := map[string][]*contractsv1.ContextFabricEntityProjection{}
	for i := range page {
		entity := page[i].entity
		if entity == nil || entity.Subject.Kind != contractsv1.ContextFabricSubjectIncident {
			continue
		}
		id := page[i].sortKey
		if _, seen := entities[id]; !seen {
			versions = append(versions, version{id: id, at: ingested[id]})
		}
		entities[id] = append(entities[id], entity)
	}
	perStatement := pullRequestWideReadRows(ctx)
	for start := 0; start < len(versions); start += perStatement {
		chunk := versions[start:min(start+perStatement, len(versions))]
		bindings := []contextpacket.ClickHouseBinding{{Name: "org_id", Value: orgID}}
		terms := make([]string, len(chunk))
		for i, v := range chunk {
			// The version is bound as text with its microseconds: the
			// client renders a time binding to the millisecond, and the
			// incident's ingest time is DateTime64(6).
			terms[i] = fmt.Sprintf("(i.id = {k%[1]d:String} AND i.last_synced = toDateTime64({v%[1]d:String}, 6, 'UTC'))", i)
			bindings = append(bindings,
				contextpacket.ClickHouseBinding{Name: fmt.Sprintf("k%d", i), Value: v.id},
				contextpacket.ClickHouseBinding{Name: fmt.Sprintf("v%d", i), Value: v.at.Format("2006-01-02 15:04:05.000000")})
		}
		statement := `SELECT i.id AS description_incident_id, argMax(ifNull(i.description, ''), ` + devhealthschema.OperationalRowVersion("i") + `)
FROM operational_incidents AS i
PREWHERE i.org_id = {org_id:String} AND (` + strings.Join(terms, " OR ") + `)
GROUP BY i.id`
		if err := readIncidentDescriptionChunk(ctx, client, statement, bindings, entities); err != nil {
			return err
		}
	}
	return nil
}

// readIncidentDescriptionChunk closes its rows (deferred, so a panic in Scan
// still closes them) before the next chunk's statement opens.
func readIncidentDescriptionChunk(ctx context.Context, client contextpacket.ClickHouseQueryClient, statement string, bindings []contextpacket.ClickHouseBinding, entities map[string][]*contractsv1.ContextFabricEntityProjection) error {
	rows, err := client.Query(ctx, statement, bindings)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id, description string
		if err := rows.Scan(&id, &description); err != nil {
			return err
		}
		for _, entity := range entities[id] {
			setStringProperty(entity.Properties, "description", description, 800)
		}
	}
	return rows.Err()
}

// queryWorkItemDependencies' natural key is (org, source, target,
// relationship_type) -- work_item_dependencies allows more than one row
// for the same (source, target) pair when relationship_type differs, and
// this is not hypothetical: live ClickHouse holds real rows where the
// same (source, target) pair carries BOTH 'blocks' and 'relates_to'
// (CHAOS-3779 codex round-1 finding H2, verified against the running
// database). rowKey, sortKey, and RelationshipID all include
// relationship_type for exactly that reason -- omitting it, as an earlier
// version of this function did, collapses two genuinely different edges
// onto one identity: within a single page both rows share one
// RelationshipID, which ContextFabricProjectionBatch.Validate() rejects
// outright ("relationship IDs must be unique within a batch"), and across
// two pages (or two incremental ticks) with the SAME rowKey, the
// keyset-pagination predicate (sincePredicate's own doc comment, C5) could
// skip one row entirely, or a later write could silently overwrite the
// earlier edge's Type in the graph via relationship_id-keyed MERGE.
// The INNER JOIN to work_items stays INNER (CHAOS-3785 does not touch it):
// it proves source_work_item_id resolves to a real work item in this
// organization, which live data shows is not guaranteed -- some
// work_item_dependencies rows carry a cross-system PR reference
// ("ghpr:owner/repo#N") in source_work_item_id instead of a work item id,
// and those are correctly not this producer's concern. Only the repos join
// (resolving the source work item's optional repo attributes) relaxes to
// LEFT, for the same zero-UUID reason queryWorkItems does.
// dependencyRelationshipTypeExpr is the relationship type as the cursor key and
// the scanned row both see it: a NULL type reads as related_to.
const dependencyRelationshipTypeExpr = "ifNull(d.relationship_type, 'related_to')"

// dependencyRowKeySQL is queryWorkItemDependencies' keyset tiebreaker, shared
// by the predicate and the ORDER BY. It is injective over the row identity
// (repository, source, target, type): ids carry ':' and '%', so a bare concat
// let two distinct rows share one key and the strict `>` dropped the second at
// a page boundary.
var dependencyRowKeySQL = rowKeySQL("toString(w.repo_id)", "d.source_work_item_id", "d.target_work_item_id", dependencyRelationshipTypeExpr)

// dependencyRowKey is dependencyRowKeySQL's Go half: the string a scanned row
// carries as its sortKey and a saved cursor resumes from. The two must agree
// byte for byte.
func dependencyRowKey(repoID, sourceID, targetID, relationshipType string) string {
	return identity.JoinSegments(repoID, sourceID, targetID, relationshipType)
}

// dependencyFromSQL is the row source of queryWorkItemDependencies up to its
// organization predicate. The dependency edge counts read the same text.
func dependencyFromSQL() string {
	return `FROM work_item_dependencies AS d FINAL
INNER JOIN work_items AS w FINAL ON w.org_id = d.org_id AND w.work_item_id = d.source_work_item_id
LEFT JOIN work_items AS t FINAL ON t.org_id = d.org_id AND t.work_item_id = d.target_work_item_id
LEFT JOIN repos AS r FINAL ON r.id = w.repo_id AND r.org_id = w.org_id
LEFT JOIN repos AS tr FINAL ON tr.id = t.repo_id AND tr.org_id = t.org_id
` + endedLinksJoinSQL + `
WHERE d.org_id = {org_id:String}`
}

// queryWorkItemDependencies mints work_item.v2 endpoint references (design
// brief D-4/§1.3) AND, since S2b, closes §1.5 (P5) for the one endpoint
// that can genuinely fail to resolve: a row whose target_work_item_id does
// not name a real work_items row (see this function's doc comment on
// cross-system PR references) mints a NON-AUTHORITATIVE work_item_ref
// stub subject and a relationship.v2 edge to it, rather than being
// omitted -- an honest "we know this dependency exists, not what it
// resolves to" placeholder, never a dangling reference to a work_item.v2
// node that will never exist.
//
// Healing: whenever this SAME source row's target LATER resolves (a
// later sync sees a real work_items row for target_work_item_id), the
// resolved-edge branch below UNCONDITIONALLY derives what the ref-form
// ids WOULD have been (the same deterministic DeriveWorkItemRef/
// DeriveRelationship calls, from the SAME row data) and emits a
// ProjectionTombstone for both the ref-form edge and the ref-form stub
// node, in the SAME batch as the resolved edge. This is idempotent
// whether or not the ref-form was ever actually minted (applyTombstone's
// edge/node deletes are no-ops against a key that was never written), so
// no cross-row bookkeeping is needed to know WHETHER healing is
// "necessary" -- design brief §1.5.
//
// Cross-row bookkeeping IS needed for one narrow reason: the SAME
// unresolved target can be the To of more than one row within a single
// page (CHAOS-3779's own two-relationship-type case -- "blocks" AND
// "relates_to" between the identical (source, target) pair, or two
// DIFFERENT sources depending on the same target). The node tombstone's
// CanonicalID depends only on the target's raw id, never on source or
// type, so two such rows resolving in the same page would derive the
// IDENTICAL node tombstone twice -- which
// ContextFabricProjectionBatch.Validate() rejects outright ("tombstone
// kind and canonical ID must be unique within a batch"). seenNodeTombstones
// (a plain local map, fresh on every call -- this function is invoked
// once per tick/page, never itself a persistent closure) dedupes exactly
// that, and only that: the EDGE tombstone is always per-row-unique
// already (it is keyed by source+target+type together, the row's own
// identity) and is never deduped.
//
// queryWorkItemHierarchy, by contrast, does NOT need any of this: its
// parent join is INNER (see that function's own doc comment), so an
// unresolved parent can never reach a candidate row in the first place --
// there is no ref-stub case to close there.
func queryWorkItemDependencies(ctx context.Context, client contextpacket.ClickHouseQueryClient, orgID string, cursor cursorState, limit int) ([]candidate, bool, error) {
	seenNodeTombstones := make(map[string]struct{})
	// CHAOS-15232: resolved targets whose repository row did not resolve on
	// this page; counted once per page below.
	unresolvedTargetRepositories := 0
	ended, err := endedLinksFor(ctx, client, orgID)
	if err != nil {
		return nil, false, err
	}
	rowKey := dependencyRowKeySQL
	isEnded := dependencyEndedSQL()
	position := dependencyCursorExpr()
	statement := `SELECT d.source_work_item_id, d.target_work_item_id, ` + dependencyRelationshipTypeExpr + `, toString(w.repo_id), ifNull(r.repo, ''), d.last_synced,
       w.created_at, ` + nullableTimestamp("coalesce(w.completed_at, w.closed_at)") + `,
       ` + nullableTimestamp("t.created_at") + `, ` + nullableTimestamp("coalesce(t.completed_at, t.closed_at)") + `, toString(t.repo_id), ifNull(tr.repo, ''),
       toUInt8(` + isEnded + `), ` + position + `, ` + position + `
` + dependencyFromSQL() + sincePredicate(cursor, position, rowKey) + orderBy(position, rowKey)
	items, truncated, err := fetchIngest(ctx, client, statement, append(rowLimitBindings(orgID, cursor, limit), ended.bindings()...), limit, func(r contextpacket.ClickHouseRowScanner) ([]candidate, error) {
		var sourceID, targetID, relationshipType, repoID, repoSlug, targetRepoID, targetRepoSlug string
		var observedAt, sourceCreatedAt, sourceEndedAt, targetCreatedAt, targetEndedAt, endedAt time.Time
		var sourceHasEnded, targetHasCreated, targetHasEnded, linkEnded uint8
		if err := r.Scan(&sourceID, &targetID, &relationshipType, &repoID, &repoSlug, &observedAt,
			&sourceCreatedAt, &sourceHasEnded, &sourceEndedAt,
			&targetHasCreated, &targetCreatedAt, &targetHasEnded, &targetEndedAt, &targetRepoID, &targetRepoSlug, &linkEnded, &endedAt); err != nil {
			return nil, err
		}
		observedAt = observedAt.UTC()
		rowSortKey := dependencyRowKey(repoID, sourceID, targetID, relationshipType)
		if ignored, ok := ignoredDependencyType(relationshipType); ok {
			return []candidate{{observedAt: observedAt, sortKey: rowSortKey, ignoredType: ignored}}, nil
		}
		sourceCanonicalID, sourceOmitted, err := identity.Derive(identity.KindWorkItem, []string{repoID, sourceID}, nil)
		if err != nil {
			return nil, err
		}
		if sourceOmitted {
			return []candidate{progressCandidate(observedAt, rowSortKey)}, nil
		}
		sourceValidFrom, sourceValidTo := requiredTime(sourceCreatedAt), optionalTime(sourceHasEnded, sourceEndedAt)
		sourceSubject := contractsv1.ContextFabricSubjectRef{Kind: contractsv1.ContextFabricSubjectWorkItem, CanonicalID: sourceCanonicalID, Label: contextfabric.ReadableSourceID(contextfabric.SubjectWorkItem, sourceID)}
		if linkEnded != 0 {
			return endedDependencyCandidates(relationshipType, sourceSubject, targetID, targetHasCreated != 0, targetRepoID, endedAt.UTC(), observedAt, rowSortKey, seenNodeTombstones)
		}
		// CHAOS-7252 (and CHAOS-7238): the ref names the canonical RELATION
		// (source, target, dependencyrelation.Key) with every component
		// escaped, the same string the fact providers mint for it -- never
		// the raw spelling joined with a bare ':'. A relation's spelling
		// twins share it, as they share one fact (CHAOS-7177). A ref above
		// the contract bound reaches the item validator and is quarantined
		// there, never truncated.
		evidenceRefID, _ := evidenceref.Mint(contractsv1.ContextFabricEvidenceEntityWorkItemDependencyV2, sourceID, targetID, dependencyrelation.Key(relationshipType))

		// The target join is LEFT: a target_work_item_id is not
		// guaranteed to name a work item at all (see this function's doc
		// comment on cross-system PR references). targetHasCreated is
		// exactly "did the target resolve" -- see this function's top doc
		// comment for the §1.5 work_item_ref stub this branch mints
		// instead of omitting the row.
		if targetHasCreated == 0 {
			refID, refOmitted := identity.DeriveWorkItemRef(targetID, nil)
			if refOmitted {
				return []candidate{progressCandidate(observedAt, rowSortKey)}, nil
			}
			refSubject := contractsv1.ContextFabricSubjectRef{Kind: contractsv1.ContextFabricSubjectWorkItemRef, CanonicalID: refID, Label: contextfabric.ReadableSourceID(contextfabric.SubjectWorkItemRef, targetID)}
			// The stub's own window is the SOURCE row's window alone
			// (edgeValidity with nil target bounds reduces to exactly
			// that, laterTime/earlierTime's own nil-is-unbounded
			// convention) -- nothing in this row says anything about
			// the unresolved target's own lifecycle, so asserting more
			// would be a guess this producer's own discipline forbids.
			stubValidFrom, stubValidTo := edgeValidity(sourceValidFrom, sourceValidTo, nil, nil)
			stubEntity := contractsv1.ContextFabricEntityProjection{
				Subject: refSubject,
				// Repo-scoped to the SOURCE row's own repo, not the
				// target's (unknown) -- the stub is reachable only
				// through this source work item's edge, so it can never
				// be visible more broadly than the row that revealed it.
				Authorization:  workItemAuthorization(repoID, repoSlug),
				EvidenceRefIDs: []string{evidenceRefID},
				ObservedAt:     observedAt, ValidFrom: stubValidFrom, ValidTo: stubValidTo, SourceVersion: ClickHouseSourceVersion,
			}
			// CHAOS-4874: translate the source spelling before it becomes a
			// wire type. An inverted spelling (BLOCKED_BY) emits its
			// vocabulary member with the endpoints exchanged, so it converges
			// on the same edge as the equivalent forward row; anything the
			// vocabulary does not know passes through and is quarantined
			// per-item rather than rejecting the whole batch.
			refType, refSwap, refSpelling := dependencyRelationshipType(relationshipType)
			refFrom, refTo := orientDependencyEndpoints(sourceSubject, refSubject, refSwap)
			refRelationshipID := identity.DeriveRelationship(identity.RelationshipFamilyWorkItemDependency, refFrom.CanonicalID, refTo.CanonicalID, refSpelling)
			refRelationship := contractsv1.ContextFabricRelationshipProjection{
				RelationshipID: refRelationshipID, Type: refType,
				From: refFrom, To: refTo,
				Derivation: contractsv1.ContextFabricDerivationCanonicalStructured, EpistemicStatus: contractsv1.ContextFabricEpistemicObserved,
				Authorization: workItemAuthorization(repoID, repoSlug), EvidenceRefIDs: []string{evidenceRefID},
				ObservedAt: observedAt, ValidFrom: stubValidFrom, ValidTo: stubValidTo, SourceVersion: ClickHouseSourceVersion,
			}
			return []candidate{
				// The stub exists only to be refRelationship's endpoint, so
				// it must not outlive it: if the edge is quarantined the
				// stub is an unreachable orphan node, not a partial success.
				{observedAt: observedAt, sortKey: rowSortKey, entity: &stubEntity, supports: refRelationshipID},
				{observedAt: observedAt, sortKey: rowSortKey, relationship: &refRelationship},
			}, nil
		}

		targetCanonicalID, targetOmitted, err := identity.Derive(identity.KindWorkItem, []string{targetRepoID, targetID}, nil)
		if err != nil {
			return nil, err
		}
		if targetOmitted {
			return []candidate{progressCandidate(observedAt, rowSortKey)}, nil
		}
		// work_item_dependencies carries only last_synced -- no interval
		// of its own -- so the edge's window is its endpoints'
		// intersection (CHAOS-3781 round-1 F5). F5 fixed the earlier
		// source-only version, which asserted the edge was valid while
		// the target did not yet exist, and made the window depend on
		// which endpoint happened to be joined rather than on the data.
		validFrom, validTo := edgeValidity(
			sourceValidFrom, sourceValidTo,
			optionalTime(targetHasCreated, targetCreatedAt), optionalTime(targetHasEnded, targetEndedAt))
		// CHAOS-4874: see the ref-form branch above for why the source
		// spelling is translated here rather than cast straight through.
		edgeType, edgeSwap, edgeSpelling := dependencyRelationshipType(relationshipType)
		targetSubject := contractsv1.ContextFabricSubjectRef{Kind: contractsv1.ContextFabricSubjectWorkItem, CanonicalID: targetCanonicalID, Label: contextfabric.ReadableSourceID(contextfabric.SubjectWorkItem, targetID)}
		edgeFrom, edgeTo := orientDependencyEndpoints(sourceSubject, targetSubject, edgeSwap)
		relationshipID := identity.DeriveRelationship(identity.RelationshipFamilyWorkItemDependency, edgeFrom.CanonicalID, edgeTo.CanonicalID, edgeSpelling)
		// CHAOS-15232: the scope of a converged dependency edge is both ends'
		// repositories, the same from either row that states it.
		edgeAuthorization, targetRepositoryUnresolved := dependencyEdgeAuthorization(repoID, repoSlug, targetRepoID, targetRepoSlug)
		if targetRepositoryUnresolved {
			unresolvedTargetRepositories++
		}
		relationship := contractsv1.ContextFabricRelationshipProjection{
			RelationshipID: relationshipID, Type: edgeType,
			From:       edgeFrom,
			To:         edgeTo,
			Derivation: contractsv1.ContextFabricDerivationCanonicalStructured, EpistemicStatus: contractsv1.ContextFabricEpistemicObserved,
			Authorization: edgeAuthorization, EvidenceRefIDs: []string{evidenceRefID},
			ObservedAt: observedAt, ValidFrom: validFrom, ValidTo: validTo, SourceVersion: ClickHouseSourceVersion,
		}
		candidates := []candidate{{observedAt: observedAt, sortKey: rowSortKey, relationship: &relationship}}

		// §1.5 tombstone healing: derive what the ref-form ids WOULD have
		// been from this SAME row's own data and tombstone both,
		// unconditionally -- idempotent no-ops if the ref-form was never
		// actually minted (applyTombstone's edge/node deletes match zero
		// rows against a key that was never written). No cross-row state
		// is needed to know whether healing is "necessary".
		if refID, refOmitted := identity.DeriveWorkItemRef(targetID, nil); !refOmitted {
			// Must mint the SAME id the ref-form branch above would have,
			// including the CHAOS-4874 translation -- a healing tombstone
			// derived under a different spelling or endpoint order would
			// match nothing and silently leave the stale edge behind.
			healFrom, healTo := orientDependencyEndpoints(
				sourceSubject,
				contractsv1.ContextFabricSubjectRef{Kind: contractsv1.ContextFabricSubjectWorkItemRef, CanonicalID: refID},
				edgeSwap)
			refRelationshipID := identity.DeriveRelationship(identity.RelationshipFamilyWorkItemDependency, healFrom.CanonicalID, healTo.CanonicalID, edgeSpelling)
			edgeTombstone := contractsv1.ContextFabricProjectionTombstone{
				Kind: "relationship", CanonicalID: refRelationshipID,
				Reason:      "work_item target resolved: healing the ref-form work_item_dependency edge",
				EffectiveAt: observedAt, SourceVersion: ClickHouseSourceVersion,
			}
			candidates = append(candidates, candidate{observedAt: observedAt, sortKey: rowSortKey, tombstone: &edgeTombstone})
			// seenNodeTombstones: see this function's own top doc comment
			// -- the node tombstone depends only on refID, so more than
			// one row in this page resolving the SAME target must emit it
			// exactly once, never once per row.
			if _, seen := seenNodeTombstones[refID]; !seen {
				seenNodeTombstones[refID] = struct{}{}
				nodeTombstone := contractsv1.ContextFabricProjectionTombstone{
					Kind: "work_item_ref", CanonicalID: refID,
					Reason:      "work_item target resolved: healing the ref-form stub node if orphaned",
					EffectiveAt: observedAt, SourceVersion: ClickHouseSourceVersion,
				}
				candidates = append(candidates, candidate{observedAt: observedAt, sortKey: rowSortKey, tombstone: &nodeTombstone})
			}
		}
		return candidates, nil
	})
	if unresolvedTargetRepositories > 0 {
		// One line per page, content-safe: a closed reason and a count, never
		// an organization, a row id or a repository.
		startLogger(ctx).WarnContext(ctx, "devhealthsource dependency edge target repository not resolved; the edge carries the source repository scope only",
			"reason", dependencyTargetRepositoryUnresolvedReason, "rows", unresolvedTargetRepositories)
	}
	return items, truncated, err
}

// dependencyTargetRepositoryUnresolvedReason names a resolved dependency target
// whose repo_id has no repos row: its repository adds nothing to the edge scope.
const dependencyTargetRepositoryUnresolvedReason = "dependency_target_repository_unresolved"

// hierarchyCursorExpr is queryWorkItemHierarchy's keyset position: the later of
// the child's own ingest stamp and the newest stamp of any work item row that
// carries its parent id. A child's edge depends on the rows that name its
// parent (a second holder of a qualified key turns it ambiguous; the parent's
// own window bounds the edge), so those rows bring the child back.
const hierarchyCursorExpr = "greatest(c.last_synced, pa.latest_synced)"

const hierarchyParentRef = "c.parent_ref"

// hierarchyFromSQL is the row source of queryWorkItemHierarchy up to its
// organization predicate: one row per work item with its parent candidates. The
// PART_OF edge count reads the same text.
func hierarchyFromSQL(parentRef string) string {
	return `FROM (SELECT org_id, work_item_id, repo_id, created_at, completed_at, closed_at, updated_at, last_synced, ` + devhealthschema.WorkItemParentRefSQL("") + ` AS parent_ref FROM work_items FINAL WHERE org_id = {org_id:String}) AS c
LEFT JOIN work_items AS p FINAL ON p.org_id = c.org_id AND p.work_item_id = ` + parentRef + ` AND p.repo_id = c.repo_id
LEFT JOIN (SELECT work_item_id AS parent_key, count() AS candidates, max(last_synced) AS latest_synced, any(created_at) AS created_at, any(coalesce(completed_at, closed_at)) AS ended_at, toString(any(repo_id)) AS repo FROM work_items FINAL WHERE org_id = {org_id:String} GROUP BY work_item_id) AS pa ON pa.parent_key = ` + parentRef + `
LEFT JOIN repos AS r FINAL ON r.id = c.repo_id AND r.org_id = c.org_id
WHERE c.org_id = {org_id:String}`
}

// queryWorkItemHierarchy (CHAOS-3779, §19.5.3 PART_OF) projects
// work_items.parent_id, or epic_id where parent_id is empty -- a distinct column from work_item_dependencies,
// carrying real hierarchy data (verified live: 2082 of 3282 work_items
// rows have a non-empty parent_id, and every one of those resolves to a
// real work_items row in the same organization). A child row whose
// parent_id names a work item that does not exist (a different organization,
// or a row deleted out from under it) is never projected as a dangling
// PART_OF edge: it retracts the edges it holds instead.
//
// c.parent_id != c.work_item_id (CHAOS-3779 codex round-1 finding M3) is a
// SELF-reference filter, not cycle detection. A multi-node cycle (A part_of
// B part_of A) is accepted graph state -- deciding whether a hierarchy may
// legitimately cycle is a graph-shape policy question outside this issue's
// scope (see docs/design/context-fabric-projection-worker.md's "PART_OF
// cycles" note). A SELF-reference is different in kind: it is never a
// legitimate hierarchy (a work item cannot be its own parent) and
// ContextFabricRelationshipProjection.Validate() unconditionally rejects
// any relationship with From == To ("relationship cannot be
// self-referential"). Because ContextFabricProjectionBatch.Validate() is
// all-or-nothing, ONE such row -- a source-system data bug, not a modeling
// choice -- would poison the ENTIRE batch and wedge this organization's
// projection forever, silently, until someone traced the failure back to
// one bad row. Filtering it at the SQL boundary, before it ever becomes a
// candidate, is cheap and permanent; live ClickHouse holds zero such rows
// today (verified), but the filter guards against a future one.
// The parent join is LEFT: a child whose parent_id is empty, names no work
// item in the child's own repository is read too, and emits a part_of_edges tombstone instead of an edge, so a changed
// parent never leaves the old edge open. The repos join is LEFT for the
// zero-UUID reason queryWorkItems has -- a Linear-sourced child work item's
// repo_id is the zero UUID.
func queryWorkItemHierarchy(ctx context.Context, client contextpacket.ClickHouseQueryClient, orgID string, cursor cursorState, limit int) ([]candidate, bool, error) {
	const rowKey = "concat(toString(c.repo_id), ':', c.work_item_id)"
	// A row names its parent by work item id: its parent_id, or its epic_id when
	// parent_id is empty (devhealthschema.WorkItemParentRefSQL; the GitLab epic
	// and the Jira Epic Link are written there, each as a qualified id). A
	// qualified id (a known
	// integration prefix and a key: parent_key.go) is unique in its provider's
	// namespace and names its parent org-wide: pa holds the one candidate's
	// data, and two or more candidates name no parent. Any other id is a
	// per-container number and names the work item of that id in the CHILD'S
	// OWN repository (p), and nothing else. pa.candidates also tells a parent
	// that does not exist from one that cannot be told apart. A child gets one
	// row: its parent, or a row that retracts its PART_OF edges.
	// The reference is a column of the child's derived table, so no JOIN ON
	// holds an expression (chaos4549_join_on_shape_test.go).
	const parentRef = hierarchyParentRef
	qualified := qualifiedParentSQL(parentRef)
	statement := `SELECT c.work_item_id, ` + parentRef + `, toString(c.repo_id), ifNull(r.repo, ''), c.updated_at,
       c.created_at, ` + nullableTimestamp("coalesce(c.completed_at, c.closed_at)") + `,
       if(` + qualified + `, pa.created_at, p.created_at), ` + nullableTimestamp("if("+qualified+", pa.ended_at, coalesce(p.completed_at, p.closed_at))") + `,
       if(` + qualified + `, pa.repo, toString(p.repo_id)),
       toUInt32(ifNull(pa.candidates, 0)), toUInt8(ifNull(p.work_item_id, '') != ''), toUInt8(` + qualified + `), toUInt8(` + emptyKeyParentSQL(parentRef) + `), ` + hierarchyCursorExpr + `
` + hierarchyFromSQL(parentRef) + sincePredicate(cursor, hierarchyCursorExpr, rowKey) + orderBy(hierarchyCursorExpr, rowKey)
	notResolved := map[string]int{}
	unmapped := map[string]int{}
	items, truncated, err := fetchIngest(ctx, client, statement, rowLimitBindings(orgID, cursor, limit), limit, func(r contextpacket.ClickHouseRowScanner) ([]candidate, error) {
		var childID, parentID, repoID, repoSlug, parentRepoID string
		var observedAt, childCreatedAt, childEndedAt, parentCreatedAt, parentEndedAt time.Time
		var childHasEnded, parentHasEnded, ownRepoCandidate, qualifiedKey, emptyKey uint8
		var candidates uint32
		if err := r.Scan(&childID, &parentID, &repoID, &repoSlug, &observedAt,
			&childCreatedAt, &childHasEnded, &childEndedAt, &parentCreatedAt, &parentHasEnded, &parentEndedAt, &parentRepoID, &candidates, &ownRepoCandidate, &qualifiedKey, &emptyKey); err != nil {
			return nil, err
		}
		observedAt = observedAt.UTC()
		rowSortKey := repoID + ":" + childID
		childCanonicalID, childOmitted, err := identity.Derive(identity.KindWorkItem, []string{repoID, childID}, nil)
		if err != nil {
			return nil, err
		}
		if childOmitted {
			return []candidate{progressCandidate(observedAt, rowSortKey)}, nil
		}
		// No parent now (cleared, a self-reference, an empty key, none found)
		// or one the id cannot name (a qualified key held more than once, a
		// number held only outside the child's repository): the edges the
		// child still holds are retracted, and none is asserted.
		retract := ""
		switch {
		case parentID == "" || parentID == childID:
			retract = "part_of_parent_cleared"
		case emptyKey != 0:
			retract = "part_of_parent_empty_key"
		case candidates == 0:
			retract = "part_of_parent_unresolved"
		case qualifiedKey != 0 && candidates > 1:
			retract = "part_of_parent_key_not_unique"
		case qualifiedKey == 0 && ownRepoCandidate == 0:
			retract = "part_of_parent_not_in_own_repository"
		}
		if retract != "" {
			notResolved[retract]++
		}
		if prefix, ok := unmappedParentPrefix(parentID); ok {
			unmapped[prefix]++
		}
		if retract != "" {
			tombstone := contractsv1.ContextFabricProjectionTombstone{
				Kind: contextfabric.TombstoneKindPartOfEdges, CanonicalID: childCanonicalID,
				Reason: retract, EffectiveAt: observedAt, SourceVersion: ClickHouseSourceVersion,
			}
			return []candidate{{observedAt: observedAt, sortKey: rowSortKey, tombstone: &tombstone}}, nil
		}
		parentCanonicalID, parentOmitted, err := identity.Derive(identity.KindWorkItem, []string{parentRepoID, parentID}, nil)
		if err != nil {
			return nil, err
		}
		if parentOmitted {
			return []candidate{progressCandidate(observedAt, rowSortKey)}, nil
		}
		// Both endpoints are joined here, so the PART_OF edge gets the
		// true intersection of the two work items' windows: a child is
		// part of its parent only while both exist.
		validFrom, validTo := edgeValidity(
			requiredTime(childCreatedAt), optionalTime(childHasEnded, childEndedAt),
			requiredTime(parentCreatedAt), optionalTime(parentHasEnded, parentEndedAt))
		// CHAOS-3898 §1.5 P1-2 fix-forward: the endpoint-derived id scheme
		// (RelationshipFamilyWorkItemHierarchy). The parent is a resolved
		// real work_item.v2 node, so there is no unresolved-ref stub case.
		// The id names the parent, so a re-parent mints a new id; the sink
		// keeps one PART_OF edge per child (falkorgraph retractOpenEdges).
		relationshipID := identity.DeriveRelationship(identity.RelationshipFamilyWorkItemHierarchy, childCanonicalID, parentCanonicalID, string(contractsv1.ContextFabricRelationshipPartOf))
		// CHAOS-7252: the child row's key (repo, work item) and the parent
		// it names, each escaped.
		hierarchyRef, _ := evidenceref.Mint(contractsv1.ContextFabricEvidenceEntityWorkItemHierarchyV2, repoID, childID, parentID)
		relationship := contractsv1.ContextFabricRelationshipProjection{
			RelationshipID: relationshipID, Type: contractsv1.ContextFabricRelationshipPartOf,
			From:       contractsv1.ContextFabricSubjectRef{Kind: contractsv1.ContextFabricSubjectWorkItem, CanonicalID: childCanonicalID, Label: contextfabric.ReadableSourceID(contextfabric.SubjectWorkItem, childID)},
			To:         contractsv1.ContextFabricSubjectRef{Kind: contractsv1.ContextFabricSubjectWorkItem, CanonicalID: parentCanonicalID, Label: contextfabric.ReadableSourceID(contextfabric.SubjectWorkItem, parentID)},
			Derivation: contractsv1.ContextFabricDerivationCanonicalStructured, EpistemicStatus: contractsv1.ContextFabricEpistemicObserved,
			Authorization: workItemAuthorization(repoID, repoSlug), EvidenceRefIDs: []string{hierarchyRef},
			ObservedAt: observedAt, ValidFrom: validFrom, ValidTo: validTo, SourceVersion: ClickHouseSourceVersion,
		}
		return []candidate{{observedAt: observedAt, sortKey: rowSortKey, relationship: &relationship}}, nil
	})
	for reason, count := range notResolved {
		level := slog.LevelWarn
		if reason == "part_of_parent_cleared" || reason == "part_of_parent_unresolved" {
			level = slog.LevelInfo
		}
		startLogger(ctx).Log(ctx, level, "devhealthsource part_of parent not resolved",
			"org_id", contextfabric.SanitizeLogAttr(redactOrg(orgID)), "reason", contextfabric.SanitizeLogAttr(reason), "children", count)
	}
	for prefix, count := range unmapped {
		startLogger(ctx).WarnContext(ctx, "devhealthsource part_of parent id prefix is not mapped",
			"org_id", contextfabric.SanitizeLogAttr(redactOrg(orgID)), "prefix", contextfabric.SanitizeLogAttr(prefix), "children", count,
			"reason", "the id resolves in the child's own repository only until the prefix is added to qualifiedParentPrefixes")
	}
	return items, truncated, err
}

// queryDeploymentIncidentEdges derives its validity window from its two
// ENDPOINTS (CHAOS-3781 round-1 F4), because
// work_graph_deployment_incident_edges carries no interval of its own --
// only observed_at and computed_at, which are derivation stamps, not the
// span over which the correlation was true.
//
// The semantic interval IS knowable from the source, so leaving the edge
// unbounded would have been the wrong kind of honest: an unbounded edge is
// admitted at EVERY requested time, so a deployment would have appeared
// correlated with an incident years before either happened. Both endpoint
// tables are joined LEFT, so an edge whose endpoint row cannot be resolved
// still projects -- with the window absent, which is the admit-count-label
// path, and the correct answer when the interval genuinely is unknowable.
//
// CHAOS-3898 D-7: the deployments join used to key on (org_id,
// deployment_id) only. deployment_id is not globally unique -- two
// different repos can both run a deployment_id that collides -- so the
// join could pick up the WRONG repo's deployment row: either a
// duplicate-RelationshipID wedge (two edges resolving to endpoint data
// that implies the same RelationshipID) or, for the org-isolation-safe
// direction, a silently wrong deploy/finish window borrowed from an
// unrelated repo's deployment. The join now also equates d.repo_id =
// e.repo_id, matching e's own already-qualified join to repos (the line
// above). The chaos3898_d7_join_fix_test.go regression test pins the SQL
// text so this predicate cannot be dropped by a future edit without a test
// failing. operational_incidents carries no repo_id in its schema (see
// devhealthschema.EngineFull["operational_incidents"]), so the incidents
// join is unaffected -- this fix is scoped exactly to the join the design
// brief's defect inventory (v4.1 §0, D-7) names.
func queryDeploymentIncidentEdges(ctx context.Context, client contextpacket.ClickHouseQueryClient, orgID string, cursor cursorState, limit int) ([]candidate, bool, error) {
	// The cursor position is the row's own key (repository, deployment, incident), length-prefixed so two keys never
	// spell one string: ops' edge_id is shared by every repository that runs one deployment id, so it cannot order a page.
	const rowKey = "concat(toString(e.repo_id), ':', toString(length(e.deployment_id)), ':', e.deployment_id, ':', e.incident_id)"
	statement := `SELECT e.edge_id, e.deployment_id, e.incident_id, r.repo, e.observed_at,
       ` + nullableTimestamp("coalesce(d.started_at, d.deployed_at)") + `, ` + nullableTimestamp("d.finished_at") + `,
       ` + nullableTimestamp("i.started_at") + `, ` + nullableTimestamp("coalesce(i.resolved_at, i.deleted_at)") + `, toString(e.repo_id), toString(e.source), e.computed_at
FROM work_graph_deployment_incident_edges AS e FINAL
INNER JOIN repos AS r FINAL ON r.id = e.repo_id AND r.org_id = toString(e.org_id)
LEFT JOIN deployments AS d FINAL ON d.org_id = toString(e.org_id) AND d.deployment_id = e.deployment_id AND d.repo_id = e.repo_id
LEFT JOIN ` + devhealthschema.CurrentOperationalIncidents + ` AS i ON i.org_id = toString(e.org_id) AND i.id = e.incident_id
WHERE toString(e.org_id) = {org_id:String} AND e.deployment_id != '' AND e.incident_id NOT IN ('', 'none')` + sincePredicate(cursor, "e.computed_at", rowKey) + orderBy("e.computed_at", rowKey)
	return fetchIngest(ctx, client, statement, rowLimitBindings(orgID, cursor, limit), limit, func(r contextpacket.ClickHouseRowScanner) ([]candidate, error) {
		var edgeID, deploymentID, incidentID, repoSlug, repoID, source string
		var observedAt, deployStartedAt, deployFinishedAt, incidentStartedAt, incidentEndedAt time.Time
		var hasDeployStart, hasDeployEnd, hasIncidentStart, hasIncidentEnd uint8
		if err := r.Scan(&edgeID, &deploymentID, &incidentID, &repoSlug, &observedAt,
			&hasDeployStart, &deployStartedAt, &hasDeployEnd, &deployFinishedAt,
			&hasIncidentStart, &incidentStartedAt, &hasIncidentEnd, &incidentEndedAt, &repoID, &source); err != nil {
			return nil, err
		}
		observedAt = observedAt.UTC()
		rowSortKey := fmt.Sprintf("%s:%d:%s:%s", repoID, len(deploymentID), deploymentID, incidentID)
		// The correlation is valid only while BOTH ends are -- the same
		// endpoint-intersection rule every other edge here uses.
		validFrom, validTo := edgeValidity(
			optionalTime(hasDeployStart, deployStartedAt), optionalTime(hasDeployEnd, deployFinishedAt),
			optionalTime(hasIncidentStart, incidentStartedAt), optionalTime(hasIncidentEnd, incidentEndedAt))
		// CHAOS-3898: the deployment endpoint now references
		// deployment.v2:<repo_id>:<enc(deployment_id)> (the SAME canonical
		// id queryDeployments mints for this row's own deployment, since
		// e.repo_id = e's already-qualified join to d.repo_id above proves
		// this edge's deployment_id belongs to THIS repo) -- a dangling
		// endpoint reference would otherwise point at a node that no
		// longer exists once deployment's canonical id format changes.
		deploymentCanonicalID, omitted, err := identity.Derive(identity.KindDeployment, []string{repoID, deploymentID}, nil)
		if err != nil {
			return nil, err
		}
		if omitted {
			return []candidate{progressCandidate(observedAt, rowSortKey)}, nil
		}
		// CHAOS-7252: the ref carries the row's full key (deployment,
		// incident, source) and the repository the row names. edge_id is
		// not a key: it hashes (deployment, incident) without the repository
		// or the source, so it can name two rows.
		deploymentIncidentRef, _ := evidenceref.Mint(contractsv1.ContextFabricEvidenceEntityDeploymentIncidentV2, repoID, deploymentID, incidentID, source)
		relationship := contractsv1.ContextFabricRelationshipProjection{
			RelationshipID: identity.DeriveRelationship(identity.RelationshipFamilyDeploymentIncident, deploymentCanonicalID, "incident:"+incidentID, "CORRELATED_WITH_INCIDENT"), Type: "CORRELATED_WITH_INCIDENT",
			From:       contractsv1.ContextFabricSubjectRef{Kind: contractsv1.ContextFabricSubjectDeployment, CanonicalID: deploymentCanonicalID, Label: deploymentID},
			To:         contractsv1.ContextFabricSubjectRef{Kind: contractsv1.ContextFabricSubjectIncident, CanonicalID: "incident:" + incidentID, Label: incidentID},
			Derivation: contractsv1.ContextFabricDerivationRuleInferred, EpistemicStatus: contractsv1.ContextFabricEpistemicSourceAsserted,
			Authorization: repoAuthorization(repoSlug), EvidenceRefIDs: []string{deploymentIncidentRef},
			ObservedAt: observedAt, ValidFrom: validFrom, ValidTo: validTo, SourceVersion: ClickHouseSourceVersion,
		}
		return []candidate{{observedAt: observedAt, sortKey: rowSortKey, relationship: &relationship}}, nil
	})
}

// queryPullRequestReviews scans git_pull_request_reviews.number into a
// uint32 (CHAOS-3789), the same UInt32-vs-int64 class as queryPullRequests
// above -- this table carries its own copy of the PR number, and the fix
// found by the schema-parity sweep this issue added.
//
// queryPullRequestReviews and queryCIRuns (CHAOS-3753 codex finding C7,
// corrected for codex round-2 finding K1) reuse the JOIN shape
// internal/contextpacket/source_queries.go already uses for
// pull_request_reviews.v1 / ci_pipeline_runs.v1, with one deliberate
// difference: that existing query never filters git_pull_request_reviews
// or ci_pipeline_runs by their own org_id, but both tables DO carry one in
// production (testdata/fullstack/v1/README.md:96 -- migration
// 027_add_org_id_to_sorting_keys.py added it to six tables, including
// these two, and made it part of each ReplacingMergeTree's dedup ORDER BY
// key). K1: the first version of this code copied that existing query's
// omission verbatim, repeating the exact class of bug W1 already fixed
// elsewhere in this file -- see the design doc's "every join carries
// org_id equality, no exceptions" class rule, and the full join inventory
// there.
func queryPullRequestReviews(ctx context.Context, client contextpacket.ClickHouseQueryClient, orgID string, cursor cursorState, limit int) ([]candidate, bool, error) {
	const rowKey = "concat(toString(r.repo_id), ':', toString(r.number), ':', r.review_id)"
	statement := `SELECT r.review_id, toString(r.repo_id), r.number, ifNull(r.state, ''), r.submitted_at, repo.repo,
       p.created_at, ` + nullableTimestamp("coalesce(p.merged_at, p.closed_at)") + `,
       ifNull(p.title, ''), r.last_synced
FROM git_pull_request_reviews AS r FINAL
INNER JOIN git_pull_requests AS p FINAL ON r.repo_id = p.repo_id AND r.number = p.number AND r.org_id = p.org_id
INNER JOIN repos AS repo FINAL ON repo.id = r.repo_id AND repo.org_id = r.org_id
WHERE r.org_id = {org_id:String}` + sincePredicate(cursor, "r.last_synced", rowKey) + orderBy("r.last_synced", rowKey)
	return fetchIngest(ctx, client, statement, rowLimitBindings(orgID, cursor, limit), limit, func(r contextpacket.ClickHouseRowScanner) ([]candidate, error) {
		var reviewID, repoID, state, repoSlug, pullRequestTitle string
		var rawNumber uint32
		var observedAt, pullRequestCreatedAt, pullRequestEndedAt time.Time
		var pullRequestHasEnded uint8
		if err := r.Scan(&reviewID, &repoID, &rawNumber, &state, &observedAt, &repoSlug, &pullRequestCreatedAt, &pullRequestHasEnded, &pullRequestEndedAt, &pullRequestTitle); err != nil {
			return nil, err
		}
		number := int64(rawNumber)
		observedAt = observedAt.UTC()
		numberStr := fmt.Sprint(number)
		canonicalID, omitted, err := identity.Derive(identity.KindPullRequestReview, []string{repoID, numberStr, reviewID}, nil)
		if err != nil {
			return nil, err
		}
		rowSortKey := repoID + ":" + numberStr + ":" + reviewID
		if omitted {
			return []candidate{progressCandidate(observedAt, rowSortKey)}, nil
		}
		// A review is a point event: it becomes true when it is
		// submitted and is never retracted, so its window is open-ended
		// from submitted_at. observedAt IS submitted_at for this query.
		validFrom, validTo := requiredTime(observedAt), (*time.Time)(nil)
		subject := contractsv1.ContextFabricSubjectRef{Kind: contractsv1.ContextFabricSubjectPullRequestReview, CanonicalID: canonicalID, Label: identity.PullRequestReviewLabel(number)}
		properties := map[string]contractsv1.ContextFabricScalarValue{}
		if state != "" {
			properties["state"] = stringScalar(state)
		}
		// CHAOS-3833 (embed-text spec §2): the pull_request_review
		// template's fields. The producer already pays for the
		// git_pull_requests join, so the PR title is free -- it is what
		// turns 1,121 "PR #N review" near-clones into distinguishable
		// texts. reviewer stays unread (person PII, spec §3).
		properties["number"] = intScalar(number)
		setStringProperty(properties, "pr_title", pullRequestTitle, 0)
		setStringProperty(properties, "repo", repoSlug, 0)
		// The review's full key: a review id repeats across one
		// repository's pull requests (an approval is named by its approver).
		evidenceRefID, _ := evidenceref.Mint(contractsv1.ContextFabricEvidenceEntityReviewV2, repoID, numberStr, reviewID)
		entity := contractsv1.ContextFabricEntityProjection{
			Subject: subject, Properties: properties, Authorization: repoAuthorization(repoSlug),
			EvidenceRefIDs: []string{evidenceRefID}, ObservedAt: observedAt,
			ValidFrom: validFrom, ValidTo: validTo, SourceVersion: ClickHouseSourceVersion,
		}
		pullRequestID := pullRequestCanonicalID(repoID, number)
		// The BELONGS_TO_PULL_REQUEST edge is valid only while BOTH ends
		// are, so it inherits the pull request's own window as well as
		// the review's -- a review submitted on a pull request that has
		// since merged stops being a live association when the pull
		// request ends.
		edgeValidFrom, edgeValidTo := edgeValidity(validFrom, validTo,
			requiredTime(pullRequestCreatedAt), optionalTime(pullRequestHasEnded, pullRequestEndedAt))
		relationship := contractsv1.ContextFabricRelationshipProjection{
			RelationshipID: "relationship:belongs_to_pull_request:" + canonicalID, Type: "BELONGS_TO_PULL_REQUEST",
			From:       subject,
			To:         contractsv1.ContextFabricSubjectRef{Kind: contractsv1.ContextFabricSubjectPullRequest, CanonicalID: pullRequestID, Label: identity.PullRequestLabel(number)},
			Derivation: contractsv1.ContextFabricDerivationCanonicalStructured, EpistemicStatus: contractsv1.ContextFabricEpistemicObserved,
			Authorization: repoAuthorization(repoSlug), EvidenceRefIDs: []string{evidenceRefID},
			ObservedAt: observedAt, ValidFrom: edgeValidFrom, ValidTo: edgeValidTo, SourceVersion: ClickHouseSourceVersion,
		}
		return []candidate{
			{observedAt: observedAt, sortKey: rowSortKey, entity: &entity},
			{observedAt: observedAt, sortKey: rowSortKey, relationship: &relationship},
		}, nil
	})
}

// queryCIRuns mints ci_pipeline_run.v2:<repo_id>:<enc(run_id)> (design brief
// D-1, §1.2), fixing the cross-repo collision a bare run_id canonical id
// carried: two different repos' CI runs sharing the same raw run_id used to
// collapse onto one canonical id (last-write-wins payload AND
// authorization). The pagination rowKey (D-6) carries the same repo_id
// qualifier for the identical reason, one level down: two different repos'
// rows sharing a run_id also tied at the SQL keyset-pagination tiebreaker,
// which could silently skip one of them at a page boundary.
func queryCIRuns(ctx context.Context, client contextpacket.ClickHouseQueryClient, orgID string, cursor cursorState, limit int) ([]candidate, bool, error) {
	statement := ciRunsStatement(cursor)
	return fetchIngest(ctx, client, statement, rowLimitBindings(orgID, cursor, limit), limit, func(r contextpacket.ClickHouseRowScanner) ([]candidate, error) {
		var runID, repoID, branch, status, repoSlug, pipelineName string
		var observedAt, startedAt, finishedAt time.Time
		var hasFinished uint8
		if err := r.Scan(&runID, &repoID, &branch, &status, &repoSlug, &observedAt, &startedAt, &hasFinished, &finishedAt, &pipelineName); err != nil {
			return nil, err
		}
		observedAt = observedAt.UTC()
		canonicalID, omitted, err := identity.Derive(identity.KindCIPipelineRun, []string{repoID, runID}, nil)
		if err != nil {
			return nil, err
		}
		rowSortKey := repoID + ":" + runID
		if omitted {
			return []candidate{progressCandidate(observedAt, rowSortKey)}, nil
		}
		// A CI run is valid while it is executing; a run still in
		// progress has no recorded end.
		validFrom, validTo := requiredTime(startedAt), optionalTime(hasFinished, finishedAt)
		subject := contractsv1.ContextFabricSubjectRef{Kind: contractsv1.ContextFabricSubjectCIRun, CanonicalID: canonicalID, Label: contextpacket.CIRunLabel(pipelineName, runID)}
		properties := map[string]contractsv1.ContextFabricScalarValue{}
		if status != "" {
			properties["status"] = stringScalar(status)
		}
		if branch != "" {
			properties["branch"] = stringScalar(branch)
		}
		// CHAOS-3833 (embed-text spec §2): the ci_pipeline_run template's
		// fields -- pipeline_name is populated on 78% of live rows and is
		// the only semantic text a CI run carries.
		setStringProperty(properties, "pipeline_name", pipelineName, 0)
		setStringProperty(properties, "repo", repoSlug, 0)
		evidenceRefID := contractsv1.EvidenceRefID(contractsv1.ContextFabricEvidenceEntityCI, repoID+":"+runID)
		entity := contractsv1.ContextFabricEntityProjection{
			Subject: subject, Properties: properties, Authorization: repoAuthorization(repoSlug),
			EvidenceRefIDs: []string{evidenceRefID}, ObservedAt: observedAt,
			ValidFrom: validFrom, ValidTo: validTo, SourceVersion: ClickHouseSourceVersion,
		}
		return []candidate{
			{observedAt: observedAt, sortKey: rowSortKey, entity: &entity},
			belongsToRepository(subject, repoSlug, repoID, observedAt, evidenceRefID, rowSortKey, validFrom, validTo),
		}, nil
	})
}

// ciRunsSettings bounds the page read's memory: measured on a store shaped like
// prod's, the join and FINAL buffers follow the thread count and block size,
// not the rows the page returns (63 MB to 29 MB at the catch-up cursor).
const ciRunsSettings = "\nSETTINGS max_threads = 1, max_block_size = 8192"

// ciRunsStatement is queryCIRuns' statement for one page at cursor.
func ciRunsStatement(cursor cursorState) string {
	const timestampExpr = "coalesce(c.finished_at, c.started_at)"
	const rowKey = "concat(toString(c.repo_id), ':', c.run_id)"
	return `SELECT c.run_id, toString(c.repo_id), ifNull(c.branch, ''), ifNull(c.status, ''), repo.repo, ` + timestampExpr + `,
       c.started_at, ` + nullableTimestamp("c.finished_at") + `,
       ifNull(c.pipeline_name, ''), c.last_synced
FROM ci_pipeline_runs AS c FINAL
INNER JOIN repos AS repo FINAL ON repo.id = c.repo_id AND repo.org_id = c.org_id
WHERE c.org_id = {org_id:String}` + sincePredicate(cursor, "c.last_synced", rowKey) + orderBy("c.last_synced", rowKey) + ciRunsSettings
}

// dependencyCursorExpr is queryWorkItemDependencies' keyset position: the
// row's ingest stamp, or for a row the provider no longer reports the time
// the link ended.
func dependencyCursorExpr() string {
	return "if(" + dependencyEndedSQL() + ", rr.ended_at, d.last_synced)"
}

// dependencyEndedSQL is true for a work_item_dependencies row d that the
// provider no longer reports: the shared relation-current rule, evaluated once
// per call (endedLinks) and joined as rr.
func dependencyEndedSQL() string {
	return "ifNull(rr.ended, 0) = 1"
}

// endedDependencyCandidates retracts the edge of a link the provider removed.
// The row is insert-only and keeps its old last_synced, so the producer's
// cursor position for it is the time the link ended (dependencyEndedSQL): the
// row is read again then, and what the graph holds for it is deleted by the
// same ids the asserting branch derives. Both spellings of the target are
// retracted, because the edge was projected as the form the target had then.
// Each tombstone is idempotent against an id that was never written.
func endedDependencyCandidates(relationshipType string, sourceSubject contractsv1.ContextFabricSubjectRef, targetID string, targetResolved bool, targetRepoID string, endedAt, observedAt time.Time, rowSortKey string, seenNodeTombstones map[string]struct{}) ([]candidate, error) {
	_, swap, spelling := dependencyRelationshipType(relationshipType)
	const reason = "work_item_dependency ended: the provider no longer reports the link"
	var out []candidate
	tombstone := func(kind, id string) candidate {
		t := contractsv1.ContextFabricProjectionTombstone{Kind: kind, CanonicalID: id, Reason: reason, EffectiveAt: endedAt, SourceVersion: ClickHouseSourceVersion}
		return candidate{observedAt: observedAt, sortKey: rowSortKey, tombstone: &t}
	}
	edgeID := func(target contractsv1.ContextFabricSubjectRef) string {
		from, to := orientDependencyEndpoints(sourceSubject, target, swap)
		return identity.DeriveRelationship(identity.RelationshipFamilyWorkItemDependency, from.CanonicalID, to.CanonicalID, spelling)
	}
	if targetResolved {
		canonicalID, omitted, err := identity.Derive(identity.KindWorkItem, []string{targetRepoID, targetID}, nil)
		if err != nil {
			return nil, err
		}
		if !omitted {
			out = append(out, tombstone("relationship", edgeID(contractsv1.ContextFabricSubjectRef{Kind: contractsv1.ContextFabricSubjectWorkItem, CanonicalID: canonicalID})))
		}
	}
	if refID, omitted := identity.DeriveWorkItemRef(targetID, nil); !omitted {
		out = append(out, tombstone("relationship", edgeID(contractsv1.ContextFabricSubjectRef{Kind: contractsv1.ContextFabricSubjectWorkItemRef, CanonicalID: refID})))
		if _, seen := seenNodeTombstones[refID]; !seen {
			seenNodeTombstones[refID] = struct{}{}
			out = append(out, tombstone("work_item_ref", refID))
		}
	}
	return out, nil
}
