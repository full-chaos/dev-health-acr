package devhealthfacts

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/devhealthschema"
	"log/slog"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	"github.com/full-chaos/dev-health-acr/internal/contextpacket"
	"github.com/full-chaos/dev-health-go/readers"
)

// CHAOS-7271: the project theme-mix reads are phased so no single statement
// reads every wide column of work_unit_investments.
//
// One statement that reads structural_evidence_json (46% of the table),
// subcategory_distribution_json (27%) and the theme map read ~1.3x the table
// (CHAOS-7257) and grows with it: at twice the prod table it is over the 64 MiB
// max_bytes_to_read. The table's ORDER BY key is (org_id, work_unit_id), the
// window columns are not in it, and the window applies to each unit's LATEST
// version, so the window cannot be pushed into the raw scan; at prod's row count
// the table is a handful of granules, so a row prefilter prunes nothing. The
// bytes come down only by not reading a column a statement does not need.
//
// Phase 0 (projectMixScopeStatement) reads the narrow columns plus the
// membership scope and returns ONE row: the latest-version unit ids that pass
// the supersession filter, the membership run and the window, each with the
// computed_at of the version it selected. Every later phase reads only the
// columns it needs, restricted to exactly those (unit, version) pairs, so a
// version written after phase 0, whatever its date, is invisible to every phase
// and all phases see one version per unit. The membership scope is read once, in
// phase 0; so is the roll-up's project -> repository / team link table, handed
// to the later phases as bound data.
//
//	roll-up:  repo arm      repo_id, effort, theme map, bugfix key of the subcategory map
//	          evidence arm  repo_id, structural_evidence_json
//	native:   placement     structural_evidence_json (issue refs), presence view
//	          unit values   effort, theme map, bugfix key of the subcategory map
//
// The roll-up's two arms are disjoint (repo_id IS NOT NULL vs IS NULL) and the
// arm the old statement counted as excluded_no_repo_link never carried a theme
// value, so the phases merge by project key. The native mix's unit values are
// joined to the placement in Go by work unit id.
//
// The single statements these replace stay (projectRollupMixStatement,
// projectNativeMixStatement) as the parity oracle of
// project_mix_phased_integration_test.go. They weigh every unit 1, so parity
// holds on an org with no unit size; the sized weight is pinned by
// investment_project_issue_size_integration_test.go.

// projectMixPinnedFilter restricts a phase to EXACTLY the (work unit, version)
// pairs phase 0 selected: the unit's computed_at, in whole milliseconds (the
// column is DateTime64(3)), must be the one phase 0 saw. A newer version, or a
// version dated between the unit's selected one and the newest one, is invisible
// to every phase. Two rows of one unit in that millisecond both pass; every phase
// picks between them by workUnitVersionKey, so it picks phase 0's row. A merge
// between the phases keeps that order: it takes a contiguous block range, so it
// either collapses the rows to the one with the largest key or leaves their
// order as it was. A row of the pinned millisecond written after phase 0 would
// win the later phases; projectMixPinnedPresenceStatement retries the attempt.
//
// A pin is (unit, millisecond, rows of the unit in that millisecond at phase 0).
const projectMixPinnedFilter = `
                              AND (work_unit_id, toUnixTimestamp64Milli(computed_at)) IN (
                                  SELECT pin.1, pin.2
                                  FROM (SELECT arrayJoin(JSONExtract({pin_json:String}, '` + projectMixPinType + `')) AS pin)
                              )`

const projectMixPinType = "Array(Tuple(String, Int64, UInt64))"

// projectMixChunkRangeFilter restricts a chunked phase to its chunk's key range:
// (org_id, work_unit_id) is the table's ORDER BY key, so the server reads only
// the granules of that range. The chunk's own pins decide the rows; the range
// only bounds what is read.
const projectMixChunkRangeFilter = `
                              AND work_unit_id >= {chunk_lo:String} AND work_unit_id <= {chunk_hi:String}`

// The phases that read a wide column for every pinned unit (the evidence arm,
// the native placement and the two bugfix phases) run once per chunk of the
// pins. A chunk is cut by the org's RAW rows in key order, never by the pins: a
// window holding a few units spread over the key range would otherwise give
// each chunk a range that covers most of the table.
//
// An org of at most projectMixSingleStatementRows raw rows is one chunk: one
// statement then reads under 60% of half the byte cap (47.7% at 20,000 rows
// on the prod-shaped fixture). A larger org is cut into chunks of at most
// projectMixChunkRows rows, under one granule (adaptive granules hold ~6,700 of
// these rows, the 10 MiB granule byte limit), so a chunk's range touches at most
// two granules of the table, whatever the table's size and the window. The side
// tables a phase joins (attributions, repositories, project presence) are read
// whole by every chunk and grow with the org.
const (
	projectMixSingleStatementRows = 24576
	projectMixChunkRows           = 6144
)

type projectMixChunkingKey struct{}

type projectMixChunking struct{ singleStatementRows, chunkRows uint64 }

func projectMixChunkingOf(ctx context.Context) projectMixChunking {
	if c, ok := ctx.Value(projectMixChunkingKey{}).(projectMixChunking); ok {
		return c
	}
	return projectMixChunking{singleStatementRows: projectMixSingleStatementRows, chunkRows: projectMixChunkRows}
}

// projectMixChunkBoundsStatement returns ONE row: the ids at which a new chunk
// starts, every ceil(rows / chunks) raw rows of the org in key order. It reads
// work_unit_id only.
const projectMixChunkBoundsStatement = `SELECT
    arrayFilter((id, i) -> i > 1 AND toUInt64(i - 1) % step = 0, ids, arrayEnumerate(ids)) AS chunk_bounds
FROM (
    SELECT ids, greatest(1, intDiv(length(ids) + chunks - 1, chunks)) AS step
    FROM (
        SELECT ids,
            if(length(ids) <= {single_statement_rows:UInt64}, 1,
               greatest(1, intDiv(length(ids) + {chunk_rows:UInt64} - 1, {chunk_rows:UInt64}))) AS chunks
        FROM (
            SELECT arraySort(groupArray(work_unit_id)) AS ids
            FROM work_unit_investments
            WHERE org_id = {org_id:String}
        )
    )
)`

func readProjectMixChunkBounds(ctx context.Context, client contextpacket.ClickHouseQueryClient, orgID string, ids []string) ([]string, error) {
	var bounds []string
	c := projectMixChunkingOf(ctx)
	err := readers.QueryOrgScopedNamed(ctx, client, "ReadProjectMixChunkBounds", projectMixChunkBoundsStatement, orgID, ids, func(row contextpacket.ClickHouseRowScanner) error {
		return row.Scan(&bounds)
	}, readers.Binding{Name: "single_statement_rows", Value: c.singleStatementRows}, readers.Binding{Name: "chunk_rows", Value: c.chunkRows})
	return bounds, fixedScopeRead(err)
}

// projectMixChunk is one chunk of the pins: its pins and the key range from its
// first to its last pinned id.
type projectMixChunk struct {
	lo, hi string
	pins   projectMixScope
}

func (c projectMixChunk) bindings() []readers.Binding {
	return append(c.pins.bindings(), readers.Binding{Name: "chunk_lo", Value: c.lo}, readers.Binding{Name: "chunk_hi", Value: c.hi})
}

// splitProjectMixScope partitions the pins by the chunk start ids: a pin goes to
// the chunk of the last start id at or below it (byte order, the server's String
// order), so one unit id lands in exactly one chunk. A chunk without a pin is
// left out.
func splitProjectMixScope(scope projectMixScope, starts []string) []projectMixChunk {
	order := make([]int, len(scope.unitIDs))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(a, b int) bool { return scope.unitIDs[order[a]] < scope.unitIDs[order[b]] })
	bounds := slices.Clone(starts)
	slices.Sort(bounds)
	bounds = slices.Compact(bounds)
	var chunks []projectMixChunk
	var cur projectMixChunk
	next := 0
	for _, i := range order {
		id := scope.unitIDs[i]
		crossed := false
		for next < len(bounds) && id >= bounds[next] {
			next++
			crossed = true
		}
		if crossed && len(cur.pins.unitIDs) > 0 {
			chunks = append(chunks, cur)
			cur = projectMixChunk{}
		}
		if len(cur.pins.unitIDs) == 0 {
			cur.lo = id
		}
		cur.hi = id
		cur.pins.unitIDs = append(cur.pins.unitIDs, id)
		cur.pins.versionsMs = append(cur.pins.versionsMs, scope.versionsMs[i])
		cur.pins.versionRows = append(cur.pins.versionRows, scope.versionRows[i])
	}
	if len(cur.pins.unitIDs) > 0 {
		chunks = append(chunks, cur)
	}
	return chunks
}

// projectMixBetweenChunksKey carries a test hook run between two chunks of a
// chunked phase.
type projectMixBetweenChunksKey struct{}

// queryProjectMixChunks runs one chunked phase: the statement once per chunk.
func queryProjectMixChunks(ctx context.Context, client contextpacket.ClickHouseQueryClient, reader, statement, orgID string, ids []string, chunks []projectMixChunk, scan func(contextpacket.ClickHouseRowScanner) error, extra ...readers.Binding) error {
	for i, chunk := range chunks {
		if i > 0 {
			if hook, ok := ctx.Value(projectMixBetweenChunksKey{}).(func()); ok {
				hook()
			}
		}
		if err := readers.QueryOrgScopedNamed(ctx, client, reader, statement, orgID, ids, scan, append(chunk.bindings(), extra...)...); err != nil {
			return err
		}
	}
	return nil
}

// firstProjectKeys keeps the first maxProjectPopulationProbe keys in key order:
// what the population LIMIT of one unchunked statement kept. Every key the
// unchunked statement kept is among the first keys of each chunk that holds it,
// so it survives that chunk's LIMIT with its whole value, and the first keys of
// the union are exactly the keys the unchunked statement kept.
func firstProjectKeys[V any](byKey map[string]V) map[string]V {
	if len(byKey) <= maxProjectPopulationProbe {
		return byKey
	}
	keys := make([]string, 0, len(byKey))
	for key := range byKey {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	kept := make(map[string]V, maxProjectPopulationProbe)
	for _, key := range keys[:maxProjectPopulationProbe] {
		kept[key] = byKey[key]
	}
	return kept
}

// projectMixPinnedPresenceStatement counts the pinned (work unit, version) pairs
// that are still stored, and the pinned units that now hold MORE rows in their
// pinned millisecond than phase 0 saw. work_unit_investments is
// ReplacingMergeTree(computed_at): a newer version and a merge delete the pinned
// one, and every phase that reads through projectMixPinnedFilter then silently
// misses that unit; a row written into the pinned millisecond after phase 0 is
// the unit's latest row for every later phase but not for phase 0. An attempt
// with either is retried, never answered. Fewer rows (a merge collapsed two rows
// of the millisecond) keep phase 0's row, which is the one the merge kept. The
// rows are compared per unit: a collapse in one unit never hides growth in
// another.
const projectMixPinnedPresenceStatement = `SELECT count() AS pinned_present, countIf(stored.stored_rows > pins.pin_rows) AS pinned_grown FROM (
    SELECT work_unit_id, toUnixTimestamp64Milli(computed_at) AS version_ms, count() AS stored_rows
    FROM work_unit_investments
    WHERE org_id = {org_id:String}` + projectMixPinnedFilter + `
    GROUP BY work_unit_id, version_ms
) AS stored
INNER JOIN (
    SELECT pin.1 AS pin_unit, pin.2 AS pin_ms, pin.3 AS pin_rows
    FROM (SELECT arrayJoin(JSONExtract({pin_json:String}, '` + projectMixPinType + `')) AS pin)
) AS pins ON stored.work_unit_id = pins.pin_unit AND stored.version_ms = pins.pin_ms`

// projectMixBoundLinkCTE is the project -> owned repository / owning team link
// table phase 0 captured, bound as data: a phase never re-derives ownership, so
// one answer never mixes two ownership states.
const projectMixBoundLinkCTE = `project_link AS (
	SELECT link.1 AS project_provider, link.2 AS project_id, link.3 AS link_kind, link.4 AS link_key, link.5 AS link_teams
	FROM (SELECT arrayJoin(JSONExtract({link_json:String}, 'Array(Tuple(String, String, String, String, Array(String)))')) AS link)
)`

type projectMixScope struct {
	unitIDs     []string
	versionsMs  []int64  // versionsMs[i] is the computed_at, in ms, of unitIDs[i]'s selected version
	versionRows []uint64 // versionRows[i] is how many rows unitIDs[i] held in that ms at phase 0
}

func (s projectMixScope) bindings() []readers.Binding {
	// The pairs travel as ONE JSON string, not an Array parameter: the server
	// parses an array parameter literal element by element and, on 40,000 ids,
	// runs past the client's 10s timeout; a string parameter is constant work.
	// JSON also keeps any id that contains a separator intact.
	pins := make([][]any, 0, len(s.unitIDs))
	for i, id := range s.unitIDs {
		pins = append(pins, []any{id, s.versionsMs[i], s.versionRows[i]})
	}
	encoded, err := json.Marshal(pins)
	if err != nil {
		encoded = []byte("[]")
	}
	return []readers.Binding{{Name: "pin_json", Value: string(encoded)}}
}

// projectMixBetweenPhasesKey carries a test hook run after phase 0 and before
// the next phase (chaos7257_oracle_test.go).
type projectMixBetweenPhasesKey struct{}

func projectMixBetweenPhases(ctx context.Context) {
	if hook, ok := ctx.Value(projectMixBetweenPhasesKey{}).(func()); ok {
		hook()
	}
}

// resolveProjectMixScope resolves the membership scope of one read attempt. A
// nil provider keeps the scope subqueries in the statement.
func resolveProjectMixScope(ctx context.Context, p *InvestmentProvider, orgID string) (membershipScope, error) {
	if p == nil {
		return subqueryMembershipScope, nil
	}
	return p.resolveMembershipScope(ctx, orgID)
}

func projectMixScopeStatement(timeBound factTimeBound) string {
	return projectMixScopeStatementScoped(timeBound, subqueryMembershipScope)
}

func projectMixScopeStatementScoped(timeBound factTimeBound, scope membershipScope) string {
	return `SELECT groupArrayIf(work_unit_id, in_window) AS unit_ids, groupArrayIf(toUnixTimestamp64Milli(latest_at), in_window) AS version_ms, groupArrayIf(latest_rows, in_window) AS version_rows, min(span_from) AS span_from FROM (
    SELECT work_unit_id, latest_at, latest_rows, from_ts, to_ts, min(from_ts) OVER () AS span_from, (1` + workUnitEndStampPredicate(timeBound, "to_ts") + `) AS in_window FROM (
        SELECT work_unit_id, max(computed_at) AS latest_at,
            countEqual(groupArray(computed_at), max(computed_at)) AS latest_rows,
            argMax(from_ts, ` + workUnitVersionKey + `) AS from_ts,
            argMax(to_ts, ` + workUnitVersionKey + `) AS to_ts
        FROM work_unit_investments
        WHERE org_id = {org_id:String}` + supersededWorkUnitIDsFilter() + scope.filter() + `
        GROUP BY work_unit_id
    )
)`
}

func readProjectMixScope(ctx context.Context, client contextpacket.ClickHouseQueryClient, orgID string, ids []string, timeBound factTimeBound, resolve *InvestmentProvider) (projectMixScope, error) {
	var scope projectMixScope
	membership, err := resolveProjectMixScope(ctx, resolve, orgID)
	if err != nil {
		return scope, err
	}
	extra := make([]readers.Binding, 0, 3)
	extra = append(extra, membership.bindings()...)
	for _, b := range timeBound.bindings() {
		extra = append(extra, readers.Binding{Name: b.Name, Value: b.Value})
	}
	err = readers.QueryOrgScopedNamed(ctx, client, "ReadProjectMixScope", projectMixScopeStatementScoped(timeBound, membership), orgID, ids, func(row contextpacket.ClickHouseRowScanner) error {
		var spanFrom time.Time
		if err := row.Scan(&scope.unitIDs, &scope.versionsMs, &scope.versionRows, &spanFrom); err != nil {
			return err
		}
		recordInvestmentOrgSpan(ctx, spanFrom, true)
		return nil
	}, extra...)
	if err == nil && (len(scope.versionsMs) != len(scope.unitIDs) || len(scope.versionRows) != len(scope.unitIDs)) {
		err = fmt.Errorf("project mix scope arrays disagree: %d ids, %d versions, %d row counts", len(scope.unitIDs), len(scope.versionsMs), len(scope.versionRows))
	}
	return scope, err
}

// projectRollupMixRow is one project's roll-up mix, the columns
// projectRollupMixStatement returns.
type projectRollupMixRow struct {
	ProjectKey                                                               string
	FeatureDelivery, Operational, Maintenance, Quality, Risk, BugfixWeighted float64
	WorkUnits, Repos, Teams, ExcludedNoRepoLink                              uint64
	// SizedUnits counts the counted units that carry an issue size.
	SizedUnits uint64
	// UncategorizedUnits counts the evidence-gated units of the repo arm, none counted above.
	UncategorizedUnits uint64
	// FirstUnitFrom is the earliest start among the counted units, the project's
	// own span within the window.
	FirstUnitFrom time.Time
}

func projectLinkCTEs(ownershipPredicate string) string {
	return `project_team AS (
	SELECT DISTINCT provider AS project_provider, id AS project_id, team_id
	FROM ` + projectOwnershipJoinSQL(ownershipPredicate) + `
),
project_repo_team AS (
	SELECT DISTINCT pt.project_provider AS project_provider, pt.project_id AS project_id, toUUID(tro.repo_key) AS repo_id, pt.team_id AS team_id
	FROM project_team AS pt
	INNER JOIN ` + ownedRepositoriesSource(ownershipPredicate) + ` AS tro ON tro.team_id = pt.team_id
),
project_link AS (
	SELECT project_provider, project_id, 'repo' AS link_kind, concat('r:', toString(repo_id)) AS link_key, groupUniqArray(team_id) AS link_teams
	FROM project_repo_team
	GROUP BY project_provider, project_id, repo_id
	UNION ALL
	SELECT project_provider, project_id, 'team' AS link_kind, concat('t:', team_id) AS link_key, CAST([], 'Array(String)') AS link_teams
	FROM project_team
)`
}

// projectMixLinkStatement returns ONE row of parallel arrays: the roll-up's
// project_link rows (project, link kind, link key, link teams) as ownership
// stands now. Phase 0 reads it once; the later phases are handed the result.
func projectMixLinkStatement(timeBound factTimeBound) string {
	return `SELECT * FROM (
WITH ` + projectLinkCTEs(ownershipValidityPredicate(timeBound)) + `
SELECT groupArray(project_provider), groupArray(project_id), groupArray(link_kind), groupArray(link_key), groupArray(link_teams)
FROM project_link
)`
}

func readProjectMixLinks(ctx context.Context, client contextpacket.ClickHouseQueryClient, orgID string, ids []string, timeBound factTimeBound) (string, error) {
	var provider, project, kind, key []string
	var teams [][]string
	extra := make([]readers.Binding, 0, 2)
	for _, b := range timeBound.bindings() {
		extra = append(extra, readers.Binding{Name: b.Name, Value: b.Value})
	}
	if err := readers.QueryOrgScopedNamed(ctx, client, "ReadProjectMixLinks", projectMixLinkStatement(timeBound), orgID, ids, func(row contextpacket.ClickHouseRowScanner) error {
		return row.Scan(&provider, &project, &kind, &key, &teams)
	}, extra...); err != nil {
		return "", err
	}
	if len(project) != len(provider) || len(kind) != len(provider) || len(key) != len(provider) || len(teams) != len(provider) {
		return "", fmt.Errorf("project mix link arrays disagree: %d/%d/%d/%d/%d", len(provider), len(project), len(kind), len(key), len(teams))
	}
	links := make([][]any, 0, len(provider))
	for i := range provider {
		t := teams[i]
		if t == nil {
			t = []string{}
		}
		links = append(links, []any{provider[i], project[i], kind[i], key[i], t})
	}
	encoded, err := json.Marshal(links)
	if err != nil {
		return "", err
	}
	return string(encoded), nil
}

// projectRollupRepoThemesStatement is the roll-up's counted mix: the units with
// a repo_id, joined to the project's owned repositories. It reads the theme map
// and neither structural_evidence_json nor the subcategory map.
func projectRollupRepoThemesStatement() string {
	return withProjectPopulationLimit(`SELECT * FROM (
WITH ` + projectMixBoundLinkCTE + `
SELECT
	concat(l.project_provider, ':', l.project_id) AS project_key,
	sumIf(u.theme_feature_delivery * u.effort_value, l.link_kind = 'repo' AND NOT u.gated) AS feature_delivery,
	sumIf(u.theme_operational * u.effort_value, l.link_kind = 'repo' AND NOT u.gated) AS operational,
	sumIf(u.theme_maintenance * u.effort_value, l.link_kind = 'repo' AND NOT u.gated) AS maintenance,
	sumIf(u.theme_quality * u.effort_value, l.link_kind = 'repo' AND NOT u.gated) AS quality,
	sumIf(u.theme_risk * u.effort_value, l.link_kind = 'repo' AND NOT u.gated) AS risk,
	uniqExactIf(u.work_unit_id, l.link_kind = 'repo' AND NOT u.gated) AS work_units,
	uniqExactIf(u.repo_id, l.link_kind = 'repo' AND NOT u.gated) AS repos,
	length(groupUniqArrayArrayIf(l.link_teams, l.link_kind = 'repo' AND NOT u.gated)) AS team_count,
	minIf(u.from_ts, l.link_kind = 'repo' AND NOT u.gated AND toUnixTimestamp(u.from_ts) > 0) AS first_unit_from,
	uniqExactIf(u.work_unit_id, l.link_kind = 'repo' AND NOT u.gated AND u.unit_issue_size > 0) AS sized_units,
	uniqExactIf(u.work_unit_id, l.link_kind = 'repo' AND u.gated) AS uncategorized_units
FROM (
	SELECT work_unit_id, repo_id, effort_value, unit_issue_size, from_ts, gated,
		` + themeEntrySumSQL(contextfabric.ThemeFeatureDelivery) + ` AS theme_feature_delivery,
		` + themeEntrySumSQL(contextfabric.ThemeOperational) + ` AS theme_operational,
		` + themeEntrySumSQL(contextfabric.ThemeMaintenance) + ` AS theme_maintenance,
		` + themeEntrySumSQL(contextfabric.ThemeQuality) + ` AS theme_quality,
		` + themeEntrySumSQL(contextfabric.ThemeRisk) + ` AS theme_risk,
		concat('r:', toString(repo_id)) AS link_key
	FROM (
		SELECT *, unit_size_weight AS effort_value
		FROM ` + sizedUnits(`SELECT work_unit_id, org_id,
			(argMax(tuple(repo_id), `+workUnitVersionKey+`)).1 AS repo_id,
			argMax(from_ts, `+workUnitVersionKey+`) AS from_ts,
			argMax(theme_distribution_json, `+workUnitVersionKey+`) AS theme_distribution_json,
			`+latestUnitGatedSQL+` AS gated
		FROM work_unit_investments
		WHERE org_id = {org_id:String}`+projectMixPinnedFilter+`
		GROUP BY work_unit_id, org_id`) + `
	)
	WHERE repo_id IS NOT NULL
) AS u
INNER JOIN project_link AS l ON l.link_key = u.link_key
GROUP BY l.project_provider, l.project_id
HAVING work_units > 0 OR uncategorized_units > 0
)
ORDER BY project_key`)
}

// projectRollupRepoBugfixStatement is the counted mix's bugfix-weighted sum. It
// is the same population and the same join as projectRollupRepoThemesStatement
// and reads the subcategory map instead of the theme map, so no statement reads
// both maps.
func projectRollupRepoBugfixStatement() string {
	return withProjectPopulationLimit(`SELECT * FROM (
WITH ` + projectMixBoundLinkCTE + `
SELECT
	concat(l.project_provider, ':', l.project_id) AS project_key,
	sumIf(u.bugfix_share * u.effort_value, l.link_kind = 'repo' AND NOT u.gated) AS bugfix_weighted
FROM (
	SELECT work_unit_id, repo_id, effort_value, gated, bugfix_share,
		concat('r:', toString(repo_id)) AS link_key
	FROM (
		SELECT *, unit_size_weight AS effort_value
		FROM ` + sizedUnits(`SELECT work_unit_id, org_id,
			(argMax(tuple(repo_id), `+workUnitVersionKey+`)).1 AS repo_id,
			argMax(ifNull(subcategory_distribution_json['`+readers.BugfixSubcategoryKey+`'], 0.0), `+workUnitVersionKey+`) AS bugfix_share,
			`+latestUnitGatedSQL+` AS gated
		FROM work_unit_investments
		WHERE org_id = {org_id:String}`+projectMixPinnedFilter+projectMixChunkRangeFilter+`
		GROUP BY work_unit_id, org_id`) + `
	)
	WHERE repo_id IS NOT NULL
) AS u
INNER JOIN project_link AS l ON l.link_key = u.link_key
GROUP BY l.project_provider, l.project_id
)
ORDER BY project_key`)
}

// projectRollupEvidenceArmStatement counts, per project, the units without a
// repo_id that the owning teams' evidence vote reaches
// (work_units_without_repo_link). It does not read the theme or subcategory
// maps: that arm never carried a theme value.
func projectRollupEvidenceArmStatement() string {
	return withProjectPopulationLimit(`SELECT * FROM (
WITH ` + projectMixBoundLinkCTE + `,
repo_lookup AS (
	SELECT toString(id) AS repo_uuid,
		argMax(repo, last_synced) AS repo,
		if(uniqExact(provider) = 1, argMax(provider, last_synced), '') AS provider
	FROM repos
	WHERE org_id = {org_id:String}
	GROUP BY id
),
wita AS (
	SELECT work_item_id, team_id
	FROM (
		SELECT work_item_id, team_id,
			` + ambiguousEvidenceItemSQL + ` AS ambiguous_item
		FROM work_item_team_attributions FINAL
		WHERE org_id = {org_id:String} AND ` + devhealthschema.TeamAttributionPredicate("", devhealthschema.AttributionScopeOrg) + ` AND ` + devhealthschema.ActiveTeamScopePredicate("team_id") + `
		  AND (work_item_id, computed_at) IN (
			  SELECT work_item_id, max(computed_at)
			  FROM work_item_team_attributions
			  WHERE org_id = {org_id:String} AND ` + devhealthschema.ActiveTeamScopePredicate("team_id") + `
			  GROUP BY work_item_id
		  )
		WINDOW item AS (PARTITION BY work_item_id)
	)
	WHERE NOT ambiguous_item
)
SELECT
	concat(l.project_provider, ':', l.project_id) AS project_key,
	uniqExact(u.work_unit_id) AS excluded_no_repo_link
FROM (
	SELECT voted.work_unit_id AS work_unit_id,
		argMax(voted.vote_team_id, (voted.cnt, voted.vote_team_id)) AS vote_team_id
	FROM (
		SELECT resolved.work_unit_id AS work_unit_id,
			if(resolved.evidence_ref = '', '', ifNull(nullIf(t.team_id, ''), '')) AS vote_team_id,
			uniqExactIf(resolved.resolved_wi_id, ` + evidenceVoteAttributedPredicate + `) AS cnt
		FROM (
			SELECT expanded.work_unit_id AS work_unit_id, expanded.evidence_ref AS evidence_ref,
				multiIf(
					NOT match(expanded.evidence_ref, '^[0-9a-fA-F-]{36}#pr[0-9]+$'), expanded.evidence_ref,
					evidence_repo.repo = '' OR evidence_repo.provider = '', '',
					concat(if(evidence_repo.provider = 'gitlab', 'gitlab:', 'ghpr:'), evidence_repo.repo,
						if(evidence_repo.provider = 'gitlab', '!', '#'), splitByString('#pr', expanded.evidence_ref)[2])
				) AS resolved_wi_id
			FROM (
				SELECT unit.work_unit_id AS work_unit_id, evidence_ref
				FROM (
					SELECT work_unit_id,
						arrayDistinct(arrayConcat(
							JSONExtract(structural_evidence_json, 'issues', 'Array(String)'),
							JSONExtract(structural_evidence_json, 'prs', 'Array(String)')
						)) AS evidence_refs
					FROM (
						SELECT work_unit_id,
							(argMax(tuple(repo_id), ` + workUnitVersionKey + `)).1 AS repo_id,
							argMax(structural_evidence_json, ` + workUnitVersionKey + `) AS structural_evidence_json,
							` + latestUnitGatedSQL + ` AS gated
						FROM work_unit_investments
						WHERE org_id = {org_id:String}` + projectMixPinnedFilter + projectMixChunkRangeFilter + `
						GROUP BY work_unit_id
					)
					WHERE repo_id IS NULL AND NOT gated
				) AS unit
				LEFT ARRAY JOIN unit.evidence_refs AS evidence_ref
			) AS expanded
			LEFT JOIN repo_lookup AS evidence_repo ON evidence_repo.repo_uuid = splitByString('#pr', expanded.evidence_ref)[1]
		) AS resolved
		LEFT JOIN wita AS t ON t.work_item_id = resolved.resolved_wi_id
		GROUP BY resolved.work_unit_id, vote_team_id
	) AS voted
	GROUP BY voted.work_unit_id
) AS u
INNER JOIN project_link AS l ON l.link_key = concat('t:', u.vote_team_id)
WHERE u.vote_team_id != ''
GROUP BY l.project_provider, l.project_id
)
ORDER BY project_key`)
}

// readProjectRollupMixRows runs the roll-up mix: phase 0, then the two arms. A
// project is a row only when its repo arm counted a work unit (the old
// statement's HAVING work_units > 0); the evidence arm only adds its count.
func readProjectRollupMixRowsOnce(ctx context.Context, client contextpacket.ClickHouseQueryClient, orgID string, ids []string, timeBound factTimeBound, resolve *InvestmentProvider) ([]projectRollupMixRow, bool, error) {
	// Nothing is read before the baseline marks: every input below is read after
	// them and checked against the marks read again at the end.
	before, err := readProjectMixInputs(ctx, client, orgID, ids, projectRollupInputSources)
	if err != nil {
		return nil, false, err
	}
	projectMixAfterBaseline(ctx)
	scope, err := readProjectMixScope(ctx, client, orgID, ids, timeBound, resolve)
	if err != nil {
		return nil, false, err
	}
	projectMixAfterScope(ctx)
	if len(scope.unitIDs) == 0 {
		return nil, false, nil
	}
	linkJSON, err := readProjectMixLinks(ctx, client, orgID, ids, timeBound)
	if err != nil {
		return nil, false, err
	}
	bounds, err := readProjectMixChunkBounds(ctx, client, orgID, ids)
	if err != nil {
		return nil, false, err
	}
	chunks := splitProjectMixScope(scope, bounds)
	projectMixBetweenPhases(ctx)
	link := readers.Binding{Name: "link_json", Value: linkJSON}
	extra := append(scope.bindings(), link)
	var rows []projectRollupMixRow
	if err := readers.QueryOrgScopedNamed(ctx, client, "ReadProjectThemeMix", projectRollupRepoThemesStatement(), orgID, ids, func(row contextpacket.ClickHouseRowScanner) error {
		var r projectRollupMixRow
		if scanErr := row.Scan(&r.ProjectKey, &r.FeatureDelivery, &r.Operational, &r.Maintenance, &r.Quality, &r.Risk, &r.WorkUnits, &r.Repos, &r.Teams, &r.FirstUnitFrom, &r.SizedUnits, &r.UncategorizedUnits); scanErr != nil {
			return scanErr
		}
		rows = append(rows, r)
		return nil
	}, extra...); err != nil {
		return nil, false, err
	}
	bugfix := map[string]float64{}
	if err := queryProjectMixChunks(ctx, client, "ReadProjectThemeMixBugfix", projectRollupRepoBugfixStatement(), orgID, ids, chunks, func(row contextpacket.ClickHouseRowScanner) error {
		var key string
		var weighted float64
		if scanErr := row.Scan(&key, &weighted); scanErr != nil {
			return scanErr
		}
		bugfix[key] += weighted
		return nil
	}, link); err != nil {
		return nil, false, err
	}
	bugfix = firstProjectKeys(bugfix)
	excluded := map[string]uint64{}
	if err := queryProjectMixChunks(ctx, client, "ReadProjectThemeMixEvidenceArm", projectRollupEvidenceArmStatement(), orgID, ids, chunks, func(row contextpacket.ClickHouseRowScanner) error {
		var key string
		var n uint64
		if scanErr := row.Scan(&key, &n); scanErr != nil {
			return scanErr
		}
		excluded[key] += n
		return nil
	}, link); err != nil {
		return nil, false, err
	}
	excluded = firstProjectKeys(excluded)
	after, err := readProjectMixInputs(ctx, client, orgID, ids, projectRollupInputSources)
	if err != nil {
		return nil, false, err
	}
	missing, grown, err := readProjectMixPinnedMissing(ctx, client, orgID, ids, scope)
	if err != nil {
		return nil, false, err
	}
	changed := !slices.Equal(before, after)
	if projectMixPinnedMissing(ctx, "owning_team_rollup", missing) {
		changed = true
	}
	if projectMixPinnedGrown(ctx, "owning_team_rollup", grown) {
		changed = true
	}
	for i := range rows {
		rows[i].ExcludedNoRepoLink = excluded[rows[i].ProjectKey]
		rows[i].BugfixWeighted = bugfix[rows[i].ProjectKey]
	}
	return rows, changed, nil
}

// projectNativePlacementStatement returns ONE row of parallel arrays, one
// element per (project, work unit) placement: the units' issue refs joined to
// project membership and the project catalog, before the requested projects
// are selected. It reads structural_evidence_json and no map column.
func projectNativePlacementStatement() string {
	return `SELECT groupArray(work_unit_id), groupArray(project_provider), groupArray(project_id), groupArray(multi_placed) FROM (
    SELECT p.provider AS project_provider, p.id AS project_id, up.work_unit_id AS work_unit_id,
        max(up.multi_placed) AS multi_placed
    FROM ` + readers.ProjectIdentityCatalogSQL() + `
    INNER JOIN (
        SELECT ui.work_unit_id AS work_unit_id, ip.project_id AS project_id, ip.multi_placed AS multi_placed
        FROM (
            SELECT work_unit_id, issue_ref
            FROM (
                SELECT work_unit_id,
                    JSONExtract(structural_evidence_json, 'issues', 'Array(String)') AS issue_refs
                FROM (
                    SELECT work_unit_id,
                        argMax(structural_evidence_json, ` + workUnitVersionKey + `) AS structural_evidence_json
                    FROM work_unit_investments
                    WHERE org_id = {org_id:String}` + projectMixPinnedFilter + projectMixChunkRangeFilter + `
                    GROUP BY work_unit_id
                )
            )
            ARRAY JOIN issue_refs AS issue_ref
        ) AS ui
        INNER JOIN (
            SELECT work_item_id, project_id, toUInt8(repo_count > 1) AS multi_placed
            FROM (
                SELECT subject_id AS work_item_id, project_id,
                    uniqExact(repo_id) OVER (PARTITION BY subject_id) AS repo_count
                FROM project_membership_presence
                WHERE org_id = {org_id:String} AND subject_kind = 'work_item'
            )
        ) AS ip ON ip.work_item_id = ui.issue_ref
    ) AS up ON up.project_id = p.scope
    GROUP BY p.provider, p.id, up.work_unit_id
)`
}

// projectNativeThemeValuesStatement returns ONE row of parallel arrays, one
// element per work unit: effort and the five theme scalars. It reads the theme
// map only.
func projectNativeThemeValuesStatement() string {
	return `SELECT groupArray(work_unit_id), groupArray(effort_value),
    groupArray(theme_feature_delivery), groupArray(theme_operational), groupArray(theme_maintenance),
    groupArray(theme_quality), groupArray(theme_risk), groupArray(from_ts), groupArray(sized), groupArray(gated)
FROM (
    SELECT work_unit_id, effort_value, toUInt8(unit_issue_size > 0) AS sized, from_ts, gated,
        theme_distribution_json['` + contextfabric.ThemeFeatureDelivery + `'] AS theme_feature_delivery,
        theme_distribution_json['` + contextfabric.ThemeOperational + `'] AS theme_operational,
        theme_distribution_json['` + contextfabric.ThemeMaintenance + `'] AS theme_maintenance,
        theme_distribution_json['` + contextfabric.ThemeQuality + `'] AS theme_quality,
        theme_distribution_json['` + contextfabric.ThemeRisk + `'] AS theme_risk
    FROM (
        SELECT *, unit_size_weight AS effort_value
        FROM ` + sizedUnits(`SELECT work_unit_id, org_id,
            argMax(from_ts, `+workUnitVersionKey+`) AS from_ts,
            argMax(theme_distribution_json, `+workUnitVersionKey+`) AS theme_distribution_json,
            `+latestUnitGatedSQL+` AS gated
        FROM work_unit_investments
        WHERE org_id = {org_id:String}`+projectMixPinnedFilter+`
        GROUP BY work_unit_id, org_id`) + `
    )
)`
}

// projectNativeBugfixValuesStatement returns ONE row of parallel arrays, one
// element per work unit: the bugfix share. It reads the subcategory map only.
func projectNativeBugfixValuesStatement() string {
	return `SELECT groupArray(work_unit_id), groupArray(bugfix_share)
FROM (
    SELECT work_unit_id, bugfix_share
    FROM (
        SELECT work_unit_id,
            argMax(ifNull(subcategory_distribution_json[{bugfix_key:String}], 0.0), ` + workUnitVersionKey + `) AS bugfix_share
        FROM work_unit_investments
        WHERE org_id = {org_id:String}` + projectMixPinnedFilter + projectMixChunkRangeFilter + `
        GROUP BY work_unit_id
    )
)`
}

// sortProjectNativePlacement orders the placements by (provider, project, unit)
// in place, so the per-project sums do not depend on how the chunks split them.
func sortProjectNativePlacement(unit, provider, project []string, multi []uint8) {
	order := make([]int, len(unit))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(a, b int) bool {
		x, y := order[a], order[b]
		if provider[x] != provider[y] {
			return provider[x] < provider[y]
		}
		if project[x] != project[y] {
			return project[x] < project[y]
		}
		return unit[x] < unit[y]
	})
	u, pv, pj, m := slices.Clone(unit), slices.Clone(provider), slices.Clone(project), slices.Clone(multi)
	for to, from := range order {
		unit[to], provider[to], project[to], multi[to] = u[from], pv[from], pj[from], m[from]
	}
}

type projectNativeUnitValues struct {
	effort, feature, operational, maintenance, quality, risk, bugfix float64
	from                                                             time.Time
	sized, gated                                                     bool
}

// readProjectNativeMixRows runs the native mix: phase 0, the placement, the
// unit values, then the per-project aggregation the single statement did in
// SQL: a unit counts in full for every requested project it is placed in,
// spanning when it is placed in more than one project (requested or not). An
// evidence-gated unit counts only in the returned per-project uncategorized count.
func readProjectNativeMixRowsOnce(ctx context.Context, client contextpacket.ClickHouseQueryClient, orgID string, ids []string, timeBound factTimeBound, rowLimit int, resolve *InvestmentProvider) ([]readers.ProjectThemeMixRow, map[string]time.Time, map[string]uint64, map[string]uint64, bool, error) {
	// Nothing is read before the baseline marks (see the roll-up).
	before, err := readProjectMixInputs(ctx, client, orgID, ids, projectNativeInputSources)
	if err != nil {
		return nil, nil, nil, nil, false, err
	}
	projectMixAfterBaseline(ctx)
	scope, err := readProjectMixScope(ctx, client, orgID, ids, timeBound, resolve)
	if err != nil {
		return nil, nil, nil, nil, false, err
	}
	projectMixAfterScope(ctx)
	if len(scope.unitIDs) == 0 {
		return nil, nil, nil, nil, false, nil
	}
	bounds, err := readProjectMixChunkBounds(ctx, client, orgID, ids)
	if err != nil {
		return nil, nil, nil, nil, false, err
	}
	chunks := splitProjectMixScope(scope, bounds)
	projectMixBetweenPhases(ctx)
	extra := scope.bindings()

	var pUnit, pProvider, pProject []string
	var pMulti []uint8
	if err := queryProjectMixChunks(ctx, client, "ReadProjectThemeMixPlacement", projectNativePlacementStatement(), orgID, ids, chunks, func(row contextpacket.ClickHouseRowScanner) error {
		var unit, provider, project []string
		var multi []uint8
		if scanErr := row.Scan(&unit, &provider, &project, &multi); scanErr != nil {
			return scanErr
		}
		if len(provider) != len(unit) || len(project) != len(unit) || len(multi) != len(unit) {
			return fmt.Errorf("project native mix placement arrays disagree: %d/%d/%d/%d", len(unit), len(provider), len(project), len(multi))
		}
		pUnit, pProvider, pProject, pMulti = append(pUnit, unit...), append(pProvider, provider...), append(pProject, project...), append(pMulti, multi...)
		return nil
	}); err != nil {
		return nil, nil, nil, nil, false, err
	}
	sortProjectNativePlacement(pUnit, pProvider, pProject, pMulti)

	var vUnit []string
	var vEffort, vFeature, vOperational, vMaintenance, vQuality, vRisk []float64
	var vFrom []time.Time
	var vSized, vGated []uint8
	if err := readers.QueryOrgScopedNamed(ctx, client, "ReadProjectThemeMixThemeValues", projectNativeThemeValuesStatement(), orgID, ids, func(row contextpacket.ClickHouseRowScanner) error {
		return row.Scan(&vUnit, &vEffort, &vFeature, &vOperational, &vMaintenance, &vQuality, &vRisk, &vFrom, &vSized, &vGated)
	}, extra...); err != nil {
		return nil, nil, nil, nil, false, err
	}
	bugfix := make(map[string]float64, len(scope.unitIDs))
	if err := queryProjectMixChunks(ctx, client, "ReadProjectThemeMixBugfixValues", projectNativeBugfixValuesStatement(), orgID, ids, chunks, func(row contextpacket.ClickHouseRowScanner) error {
		var bUnit []string
		var bShare []float64
		if scanErr := row.Scan(&bUnit, &bShare); scanErr != nil {
			return scanErr
		}
		if len(bShare) != len(bUnit) {
			return fmt.Errorf("project native mix bugfix arrays disagree: %d/%d", len(bUnit), len(bShare))
		}
		for i, unit := range bUnit {
			bugfix[unit] = bShare[i]
		}
		return nil
	}, readers.Binding{Name: "bugfix_key", Value: readers.BugfixSubcategoryKey}); err != nil {
		return nil, nil, nil, nil, false, err
	}
	values := make(map[string]projectNativeUnitValues, len(vUnit))
	for i, unit := range vUnit {
		values[unit] = projectNativeUnitValues{vEffort[i], vFeature[i], vOperational[i], vMaintenance[i], vQuality[i], vRisk[i], bugfix[unit], vFrom[i], vSized[i] == 1, i < len(vGated) && vGated[i] == 1}
	}

	after, err := readProjectMixInputs(ctx, client, orgID, ids, projectNativeInputSources)
	if err != nil {
		return nil, nil, nil, nil, false, err
	}
	missing, grown, err := readProjectMixPinnedMissing(ctx, client, orgID, ids, scope)
	if err != nil {
		return nil, nil, nil, nil, false, err
	}
	changed := !slices.Equal(before, after)
	if projectMixPinnedMissing(ctx, "project_native", missing) {
		changed = true
	}
	if projectMixPinnedGrown(ctx, "project_native", grown) {
		changed = true
	}

	projectCount := make(map[string]int, len(pUnit))
	for _, unit := range pUnit {
		projectCount[unit]++
	}
	requested := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		requested[id] = struct{}{}
	}
	byProject := map[string]*readers.ProjectThemeMixRow{}
	firstFrom := map[string]time.Time{}
	sized := map[string]uint64{}
	uncategorized := map[string]uint64{}
	for i, unit := range pUnit {
		key := pProvider[i] + ":" + pProject[i]
		if _, ok := requested[key]; !ok {
			continue
		}
		v, ok := values[unit]
		if !ok {
			continue
		}
		if v.gated {
			uncategorized[key]++
			continue
		}
		r := byProject[key]
		if r == nil {
			r = &readers.ProjectThemeMixRow{ProjectSubjectKey: key}
			byProject[key] = r
		}
		r.WorkUnits++
		if v.sized {
			sized[key]++
		}
		if v.from.Unix() > 0 {
			if prev, seen := firstFrom[key]; !seen || v.from.Before(prev) {
				firstFrom[key] = v.from
			}
		}
		r.FeatureDelivery += v.feature * v.effort
		r.Operational += v.operational * v.effort
		r.Maintenance += v.maintenance * v.effort
		r.Quality += v.quality * v.effort
		r.Risk += v.risk * v.effort
		r.BugfixWeighted += v.bugfix * v.effort
		if projectCount[unit] > 1 {
			r.SpanningUnits++
		}
		if pMulti[i] == 1 {
			r.MultiPlacedUnits++
		}
	}
	rows := make([]readers.ProjectThemeMixRow, 0, len(byProject))
	for _, r := range byProject {
		rows = append(rows, *r)
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].ProjectSubjectKey < rows[j].ProjectSubjectKey })
	if rowLimit > 0 && len(rows) > rowLimit {
		rows = rows[:rowLimit]
	}
	return rows, firstFrom, sized, uncategorized, changed, nil
}

// The roll-up and the native mix read tables beyond work_unit_investments that
// change while a read is in flight (team attributions, repository names, project
// ownership, work items, project membership transitions, the project catalog,
// supersessions, membership runs). Pinning every one of them to a version would
// mean forking ops' project_membership_presence view and rewriting the
// attribution dedup, so they are VALIDATED instead: the first thing a read does
// is take a content digest of each of them for the organisation, every other
// read (scope, links, phases) follows, and the digests are taken again at the
// end; if any moved the whole read starts over. After projectMixMaxAttempts
// attempts the read fails rather than serve an answer that mixes two states.
//
// A digest is count() and sum(cityHash64(<identity columns, version column>))
// over the table's raw rows (no FINAL, no max): any insert, backdated or not,
// changes both, where a max(timestamp) mark misses every write below the table's
// current maximum. A background merge that collapses duplicate versions between
// the two digests also moves the count; that is a retry, never a wrong answer.
// The digest statements read the input tables only, never work_unit_investments.
//
// work_unit_investments is pinned instead (projectMixPinnedFilter), and a pin can
// be lost: a newer version and a merge delete the pinned one, after which every
// phase silently misses the unit. So an attempt also counts, after its last
// phase, the pinned pairs still stored (projectMixPinnedPresenceStatement); a
// shortfall is retried exactly like a moved digest, and exhausts into the same
// ProjectMixContendedError.

const projectMixMaxAttempts = 3

// projectMixInputSource is one table a mix reads, as the FROM clause that reads it,
// and the columns that identify and version its rows. The table is named inside
// the clause (the way every other statement here names its tables), never as a
// bare string literal: the schema closure guard treats a file that lists several
// declared tables as literals as a second physical source.
type projectMixInputSource struct{ from, columns string }

var projectMixCommonInputSources = []projectMixInputSource{
	{"FROM projects", "provider, id, project_key, is_active, state, updated_at"},
	{"FROM work_unit_supersessions", "superseded_work_unit_id, superseded_at"},
	{"FROM work_unit_membership_runs", "run_id, completed_at"},
	{"FROM work_unit_issue_size", "work_unit_id, issue_size, computed_at"},
}

// projectRollupInputSources: everything the roll-up's link capture and arms read.
var projectRollupInputSources = append(append([]projectMixInputSource{}, projectMixCommonInputSources...),
	projectMixInputSource{"FROM team_project_ownership", "provider, team_id, project_id, source, valid_from, valid_to, updated_at"},
	projectMixInputSource{"FROM team_repo_ownership", "provider, team_id, repo_id, match_type, source, is_primary, valid_from, valid_to, updated_at"},
	projectMixInputSource{"FROM teams", "id, provider, is_active, updated_at"},
	projectMixInputSource{"FROM repos", "id, repo, provider, last_synced"},
	projectMixInputSource{"FROM work_item_team_attributions", "repo_id, work_item_id, team_id, source, is_primary, computed_at"},
)

// projectNativeInputSources: everything the native placement reads.
var projectNativeInputSources = append(append([]projectMixInputSource{}, projectMixCommonInputSources...),
	projectMixInputSource{"FROM work_items", "repo_id, work_item_id, project_id, last_synced"},
	projectMixInputSource{"FROM project_membership_transitions", "repo_id, subject_kind, subject_id, from_project_id, to_project_id, occurred_at, event_id, last_synced"},
)

// projectMixInputsStatement returns ONE row: per source, (count, digest).
func projectMixInputsStatement(sources []projectMixInputSource) string {
	withs := make([]string, 0, len(sources))
	cols := make([]string, 0, 2*len(sources))
	for i, src := range sources {
		withs = append(withs, fmt.Sprintf("(SELECT (count(), sum(cityHash64(%s))) %s WHERE org_id = {org_id:String}) AS d%d", src.columns, src.from, i))
		cols = append(cols, fmt.Sprintf("d%d.1, d%d.2", i, i))
	}
	return "SELECT * FROM (WITH " + strings.Join(withs, ",\n") + "\nSELECT " + strings.Join(cols, ", ") + ")"
}

func readProjectMixInputs(ctx context.Context, client contextpacket.ClickHouseQueryClient, orgID string, ids []string, sources []projectMixInputSource) ([]uint64, error) {
	digests := make([]uint64, 2*len(sources))
	err := readers.QueryOrgScopedNamed(ctx, client, "ReadProjectMixInputs", projectMixInputsStatement(sources), orgID, ids, func(row contextpacket.ClickHouseRowScanner) error {
		dest := make([]any, len(digests))
		for i := range dest {
			dest[i] = &digests[i]
		}
		return row.Scan(dest...)
	})
	return digests, fixedScopeRead(err)
}

// readProjectMixPinnedMissing reports how many of scope's pinned pairs are no
// longer stored, and how many pinned units hold more rows in their pinned
// millisecond than phase 0 saw. It runs after the last phase of an attempt: a
// pinned version deleted before any phase read it is still missing then.
func readProjectMixPinnedMissing(ctx context.Context, client contextpacket.ClickHouseQueryClient, orgID string, ids []string, scope projectMixScope) (missing, grown int, err error) {
	var present, grownUnits uint64
	if err := readers.QueryOrgScopedNamed(ctx, client, "ReadProjectMixPinnedVersions", projectMixPinnedPresenceStatement, orgID, ids, func(row contextpacket.ClickHouseRowScanner) error {
		return row.Scan(&present, &grownUnits)
	}, scope.bindings()...); err != nil {
		return 0, 0, err
	}
	pinned := uint64(len(scope.unitIDs))
	if present < pinned {
		missing = int(pinned - present)
	}
	return missing, int(grownUnits), nil
}

// projectMixPinnedMissing marks an attempt whose pinned versions were not all
// stored at its end: the attempt is retried like one whose inputs moved, and the
// event names the mix and how many pins were gone.
func projectMixPinnedMissing(ctx context.Context, mix string, missing int) bool {
	if missing == 0 {
		return false
	}
	slog.WarnContext(ctx, "devhealthfacts.project_mix_pinned_versions_missing", "mix", contextfabric.SanitizeLogAttr(mix), "missing", missing)
	return true
}

// projectMixPinnedGrown marks an attempt in which a pinned unit gained a row in
// its pinned millisecond: that row wins the later phases but not phase 0, so the
// attempt is retried like one whose inputs moved, and the event names the mix
// and how many units grew.
func projectMixPinnedGrown(ctx context.Context, mix string, grown int) bool {
	if grown == 0 {
		return false
	}
	slog.WarnContext(ctx, "devhealthfacts.project_mix_pinned_versions_grown", "mix", contextfabric.SanitizeLogAttr(mix), "grown", grown)
	return true
}

// projectMixAfterBaselineKey carries a test hook run right after the baseline
// digests and before the scope read (the gap a write must not hide in).
type projectMixAfterBaselineKey struct{}

// projectMixAfterScopeKey carries a test hook run right after the scope read (the
// gap before the roll-up's link capture).
type projectMixAfterScopeKey struct{}

func projectMixAfterScope(ctx context.Context) {
	if hook, ok := ctx.Value(projectMixAfterScopeKey{}).(func()); ok {
		hook()
	}
}

func projectMixAfterBaseline(ctx context.Context) {
	if hook, ok := ctx.Value(projectMixAfterBaselineKey{}).(func()); ok {
		hook()
	}
}

// ProjectMixContendedError is the failure of a project mix read whose inputs moved
// on every attempt (projectMixMaxAttempts). It is retryable: the same read, a
// moment later, is expected to succeed. The investment provider maps it to a
// contextfabric.FactReadFailure with State SourceUnavailable and a "contended"
// reason (mixReadFailure), so the answer degrades as a retryable unavailable
// source and not as a generic read failure.
type ProjectMixContendedError struct {
	Mix      string
	Attempts int
}

func (e *ProjectMixContendedError) Error() string {
	return fmt.Sprintf("devhealthfacts: project %s mix inputs changed during every one of %d attempts", e.Mix, e.Attempts)
}

// Retryable marks the class: the caller may repeat the read.
func (e *ProjectMixContendedError) Retryable() bool { return true }

// The reader names under which the retry path reports through the same
// readers.Instrumentation hook every other read here uses (its counter and span
// carry the reader name and the error class): a retry is a success event of
// ProjectMixInputsRetry, the terminal failure an error event of
// ProjectMixContended. A noisy-ingest deployment shows up as a rate of either.
const (
	projectMixRetryReader     = "ProjectMixInputsRetry"
	projectMixContendedReader = "ProjectMixContended"
	// membershipScopeFallbackReader names the event of a scope load that failed
	// and degraded to the scope subqueries.
	membershipScopeFallbackReader = "MembershipScopeFallback"
)

type projectMixInstrumentationKey struct{}

// projectMixEvent reports one event through the instrumentation the provider
// wrapper put on the context (none: nothing to report to).
func projectMixEvent(ctx context.Context, reader string, err error) {
	instr, ok := ctx.Value(projectMixInstrumentationKey{}).(readers.Instrumentation)
	if !ok || instr == nil {
		return
	}
	_, finish := instr.StartQuery(ctx, reader, true)
	finish(err)
}

func readProjectRollupMixRows(ctx context.Context, client contextpacket.ClickHouseQueryClient, orgID string, ids []string, timeBound factTimeBound, resolve *InvestmentProvider) ([]projectRollupMixRow, error) {
	for attempt := 1; attempt <= projectMixMaxAttempts; attempt++ {
		rows, changed, err := readProjectRollupMixRowsOnce(ctx, client, orgID, ids, timeBound, resolve)
		if err != nil || !changed {
			return rows, err
		}
		slog.WarnContext(ctx, "devhealthfacts.project_mix_inputs_changed", "mix", "owning_team_rollup", "attempt", attempt, "max_attempts", projectMixMaxAttempts)
		if attempt < projectMixMaxAttempts {
			projectMixEvent(ctx, projectMixRetryReader, nil)
		}
	}
	contended := &ProjectMixContendedError{Mix: "owning_team_rollup", Attempts: projectMixMaxAttempts}
	slog.WarnContext(ctx, "devhealthfacts.project_mix_contended", "mix", contextfabric.SanitizeLogAttr(contended.Mix), "attempts", contended.Attempts)
	projectMixEvent(ctx, projectMixContendedReader, contended)
	return nil, contended
}

func readProjectNativeMixRows(ctx context.Context, client contextpacket.ClickHouseQueryClient, orgID string, ids []string, timeBound factTimeBound, rowLimit int, resolve *InvestmentProvider) ([]readers.ProjectThemeMixRow, map[string]uint64, map[string]uint64, error) {
	for attempt := 1; attempt <= projectMixMaxAttempts; attempt++ {
		rows, firstFrom, sized, uncategorized, changed, err := readProjectNativeMixRowsOnce(ctx, client, orgID, ids, timeBound, rowLimit, resolve)
		if err != nil || !changed {
			if err == nil {
				for key, from := range firstFrom {
					recordInvestmentProjectSpan(ctx, key, from)
				}
			}
			return rows, sized, uncategorized, err
		}
		slog.WarnContext(ctx, "devhealthfacts.project_mix_inputs_changed", "mix", "project_native", "attempt", attempt, "max_attempts", projectMixMaxAttempts)
		if attempt < projectMixMaxAttempts {
			projectMixEvent(ctx, projectMixRetryReader, nil)
		}
	}
	contended := &ProjectMixContendedError{Mix: "project_native", Attempts: projectMixMaxAttempts}
	slog.WarnContext(ctx, "devhealthfacts.project_mix_contended", "mix", contextfabric.SanitizeLogAttr(contended.Mix), "attempts", contended.Attempts)
	projectMixEvent(ctx, projectMixContendedReader, contended)
	return nil, nil, nil, contended
}
