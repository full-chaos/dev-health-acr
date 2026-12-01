package devhealthfacts

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/dependencyrelation"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/evidenceref"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/identity"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/relationcurrent"
	"github.com/full-chaos/dev-health-acr/internal/contextpacket"
	contractsv1 "github.com/full-chaos/dev-health-acr/internal/contracts/v1"
	"github.com/full-chaos/dev-health-acr/internal/storage"
	"github.com/full-chaos/dev-health-go/readers"
	"golang.org/x/sync/errgroup"
)

// work_item_dependencies has one free-text relationship_type column (see
// devhealthsource/tables.go's queryWorkItemDependencies and its seed fixture
// testdata/fullstack/v1/seed/clickhouse/001_widget_service.sql, whose only
// seeded row uses 'blocks'); there is no published canonical vocabulary for
// every other value the column can hold. blockerRelationshipType is the one
// value this package treats as confirmed: a row where relationship_type is
// this value and target_work_item_id is the subject means the row's source
// work item blocks the subject. Every other relationship_type value sourced
// from the subject is treated as a required-child/dependency edge by
// BlockersProvider's sibling, RequiredChildrenProvider -- see its doc
// comment for why that split, rather than a second hardcoded string, is the
// honest choice here.
const blockerRelationshipType = relationcurrent.RelationshipType

// The counterpart's canonical work item id (CHAOS-7120). A dependency row
// names the OTHER work item by its bare work_item_id, which carries no
// repository and is not unique across repositories, so the direct read gate
// cannot decide it. Both providers therefore also resolve the counterpart's
// repository and emit its canonical "work_item.v2:<repo_id>:<work_item_id>"
// id beside the bare one (blocked_by_work_item_ref /
// required_child_work_item_ref), which the gate decides exactly like a work
// item root. The bare-id field is kept unchanged, so the engine and any
// stored answer read the same value as before; the direct read tool declares
// it opaque.
//
// The id is emitted only when the bare id resolves to exactly ONE
// repository in the organization: with two, which one the row means is not
// knowable from the row, and guessing would name a subject the row may not
// mean. The LEFT JOIN's unmatched default (count 0) also emits nothing.
const counterpartRepositoryColumnsSQL = `ifNull(c.counterpart_repo_id, ''), toUInt64(ifNull(c.counterpart_repo_count, 0))`

func counterpartRepositoryJoinSQL(counterpartColumn string) string {
	return `LEFT JOIN (SELECT work_item_id, toString(any(repo_id)) AS counterpart_repo_id, uniqExact(repo_id) AS counterpart_repo_count
  FROM work_items FINAL WHERE org_id = {org_id:String} GROUP BY work_item_id) AS c ON c.work_item_id = ` + counterpartColumn
}

// blockerCounterpartJoinSQL is counterpartRepositoryJoinSQL for the blocking
// item, with the blocker's open flag from the same predicate the team counts
// use (blockerOpenPredicate): 1 while it is not done or canceled, 0 once it is,
// and the column is NULL when the item has no work_items row. Rows of one id
// in several repositories are open when any of them is, as the team count
// joins the blocker by id alone.
func blockerCounterpartJoinSQL(counterpartColumn string) string {
	return `LEFT JOIN (SELECT work_item_id, toString(any(repo_id)) AS counterpart_repo_id, uniqExact(repo_id) AS counterpart_repo_count,
  max(toUInt8(lower(status) NOT IN ('done', '` + workItemCancelledStatus + `'))) AS counterpart_open
  FROM work_items FINAL WHERE org_id = {org_id:String} GROUP BY work_item_id) AS c ON c.work_item_id = ` + counterpartColumn
}

// counterpartWorkItemRef returns the counterpart's canonical work item id,
// or false when the bare id does not resolve to exactly one repository or
// the id cannot be derived.
func counterpartWorkItemRef(repoID string, repoCount uint64, workItemID string) (string, bool) {
	if repoCount != 1 || repoID == "" || workItemID == "" {
		return "", false
	}
	canonical, omitted, err := identity.Derive(identity.KindWorkItem, []string{repoID, workItemID}, nil)
	if err != nil || omitted {
		return "", false
	}
	return canonical, true
}

// BlockersProvider implements contextfabric.FactProvider for FactBlockers:
// for a work item subject, every work_item_dependencies row where that
// subject is the target and relationship_type is blockerRelationshipType --
// i.e. another work item blocking it.
type BlockersProvider struct{ facts clickhouseFacts }

func newBlockersProvider(client contextpacket.ClickHouseQueryClient) *BlockersProvider {
	return &BlockersProvider{facts: clickhouseFacts{client: client}}
}

func (p *BlockersProvider) Capability() contextfabric.FactCapability {
	capability := newCapability(contextfabric.FactBlockers, "devhealthfacts.blockers", []contextfabric.SubjectKind{contextfabric.SubjectWorkItem, contextfabric.SubjectTeam, contextfabric.SubjectProject})
	capability.Tables = map[contextfabric.SubjectKind][]contextfabric.FactTableShape{
		contextfabric.SubjectTeam: {contextfabric.FactTableBreakdown},
	}
	return capability
}

func (p *BlockersProvider) ReadFacts(ctx context.Context, principal storage.Principal, query contextfabric.FactQuery) (result contextfabric.FactProviderResult, err error) {
	if refused, unsupported := refuseHistoricalFact(query); unsupported {
		return refused, nil
	}
	orgID, err := requireOrgID(principal.OrgID)
	if err != nil {
		return contextfabric.FactProviderResult{}, err
	}
	ids, bySubject, rejected := v2Index(subjectsOfKind(query.Subjects, contextfabric.SubjectWorkItem), identity.KindWorkItem)
	defer func() {
		attachOwnershipNoteToFailure(ctx, p.facts.client, orgID, query.Subjects, teamOwnedOrReachedRepositories, factTimeBound{}, err)
	}()
	// CHAOS-5026: deferred so every return path passes through the
	// disclosure -- see ci.go's identical note.
	defer func() {
		if err == nil {
			applySubjectShapeRejection(ctx, &result, "devhealthfacts.blockers", contextfabric.FactBlockers, rejected)
		}
	}()
	facts := make([]contextfabric.CanonicalFact, 0, len(ids))
	var teamOutcome teamRollupOutcome
	var projectRejected int
	// The team and project rollups and the work item read need nothing from
	// each other, so they run together: the read takes the slower of them, not
	// their sum (the team rollup alone is several statements). Each writes its
	// own facts; the work item facts follow the rollup facts, as before. The
	// first failure cancels the other and fails the read; the read it cancelled
	// is not logged as a failure of its own.
	group, groupCtx := errgroup.WithContext(ctx)
	failed := func(action string, err error) error {
		if ctx.Err() == nil && groupCtx.Err() != nil {
			return err
		}
		return readFailure(action, err)
	}
	group.Go(func() error {
		if teamSubjects := subjectsOfKind(query.Subjects, contextfabric.SubjectTeam); len(teamSubjects) > 0 {
			var teamErr error
			teamOutcome, teamErr = p.readTeamRollup(groupCtx, principal, orgID, query.RequestedRepositoryScope, orgWideFigureAllowed(principal, query.RequestedRepositoryScope), teamSubjects, &facts)
			if teamErr != nil {
				return failed("query team blockers", teamErr)
			}
		}
		if projectSubjects := subjectsOfKind(query.Subjects, contextfabric.SubjectProject); len(projectSubjects) > 0 {
			var projectErr error
			projectRejected, projectErr = p.readProjectRollup(groupCtx, principal, orgID, query.RequestedRepositoryScope, projectSubjects, &facts)
			if projectErr != nil {
				return failed("query project blockers", projectErr)
			}
		}
		return nil
	})
	var workItemFacts []contextfabric.CanonicalFact
	// CHAOS-5438: ONE owner -- see factBudget, and WorkProvider's identical
	// note on why a single-branch provider uses it too.
	budget := newFactBudget()
	if len(ids) > 0 {
		group.Go(func() error {
			return p.readWorkItemBlockers(groupCtx, principal, orgID, query.RequestedRepositoryScope, ids, bySubject, budget, &workItemFacts, failed)
		})
	}
	if err := group.Wait(); err != nil {
		return contextfabric.FactProviderResult{}, err
	}
	rejected += teamOutcome.rejected + projectRejected
	teamFactCount := len(facts)
	if len(ids) == 0 {
		state, emptyReason := currentAxisReadState(teamFactCount)
		result = contextfabric.FactProviderResult{Facts: facts, State: state, Reason: emptyReason, Version: QueryVersion, Truncated: teamOutcome.truncated}
		applyTeamsOwningNothing(&result, query.Subjects, teamOutcome.teamsRequested, teamOutcome.teamsWithoutRepos)
		applyTeamsOwningProjectsOnly(ctx, p.facts.client, orgID, &result, query.Subjects, teamOutcome.teamsRequested, factTimeBound{})
		return result, nil
	}
	facts = append(facts, workItemFacts...)
	state, emptyReason := currentAxisReadState(len(facts))
	result = contextfabric.FactProviderResult{Facts: facts, State: state, Reason: emptyReason, Version: QueryVersion, Truncated: budget.truncated() || teamOutcome.truncated}
	applyTeamsOwningNothing(&result, query.Subjects, teamOutcome.teamsRequested, teamOutcome.teamsWithoutRepos)
	applyTeamsOwningProjectsOnly(ctx, p.facts.client, orgID, &result, query.Subjects, teamOutcome.teamsRequested, factTimeBound{})
	return result, nil
}

// readWorkItemBlockers reads the blockers of the work item subjects (ids, keyed
// in bySubject) into facts.
func (p *BlockersProvider) readWorkItemBlockers(ctx context.Context, principal storage.Principal, orgID string, requestedScope []string, ids []string, bySubject map[string]contextfabric.SubjectRef, budget *factBudget, facts *[]contextfabric.CanonicalFact, failed func(string, error) error) error {
	// blockerRelationshipType is an internal Go constant, not a caller
	// supplied value, so it is safe to inline as a SQL string literal here
	// rather than a bound parameter.
	//
	// work_item_dependencies carries no repo_id of its own (mirroring
	// devhealthsource/tables.go's queryWorkItemDependencies), so the INNER
	// JOIN to work_items resolves the target's repo_id -- the same repo_id
	// component v2Index decoded out of the subject's own canonical id --
	// letting the WHERE clause scope on the composite key rather than the
	// bare (cross-repo-collidable) target_work_item_id alone.
	// CHAOS-5438: the probe limit, not the output limit -- see
	// maxFactRowsProbe. Dependency cardinality can exceed subject
	// cardinality (one work item can have thousands of blockers), so this
	// provider is exactly the shape the row bound was introduced for, and
	// exactly the shape where reporting a full page as truncated is wrong.
	//
	// BOTH ENDS pass the shared work-item authorization rule: the blocked
	// subject and the blocking item it names. A blocker is itself a work
	// item's identity, so an authorized subject must never carry the id of
	// one the principal may not see.
	authorized, authorizationBindings := workItemAuthorizedIDsSQL(workItemRepositoryAuthorization(principal, requestedScope))
	settings, settingsErr := workItemReaderSettings(ctx)
	if settingsErr != nil {
		return failed("query work item blockers", settingsErr)
	}
	statement := readers.WithSettings(withRowProbeLimit(`SELECT d.source_work_item_id, d.target_work_item_id, ifNull(d.relationship_type, ''), toString(t.repo_id), `+counterpartRepositoryColumnsSQL+`, toUInt8(ifNull(c.counterpart_open, `+strconv.Itoa(int(blockerOpenUnknown))+`))
FROM work_item_dependencies AS d FINAL
INNER JOIN work_items AS t FINAL ON t.org_id = d.org_id AND t.work_item_id = `+blockedExpr("d")+`
`+blockerCounterpartJoinSQL(blockerExpr("d"))+`
WHERE `+blockerRowsWhereSQL(authorized)+relationcurrent.BlockerCurrentSQL("d")+` AND concat(toString(t.repo_id), ':', `+blockedExpr("d")+`) IN {ids:Array(String)}
ORDER BY toString(t.repo_id), `+blockedExpr("d")+`, `+blockerExpr("d")+`, `+dependencyrelation.KeySQL("d.relationship_type")+`, lower(ifNull(d.relationship_type, ''))
LIMIT 1 BY toString(t.repo_id), `+blockedExpr("d")+`, `+blockerExpr("d")), settings)
	rowCount := 0
	seenBlockers := map[string]struct{}{}
	scanErr := readers.QueryOrgScopedNamed(ctx, p.facts.client, "ReadWorkItemBlockers", statement, orgID, ids, func(row readers.RowScanner) error {
		var storedSourceID, storedTargetID, relationshipType, targetRepoID, sourceRepoID string
		var sourceRepoCount uint64
		var blockerOpen uint8
		if err := row.Scan(&storedSourceID, &storedTargetID, &relationshipType, &targetRepoID, &sourceRepoID, &sourceRepoCount, &blockerOpen); err != nil {
			return err
		}
		relationKey := dependencyrelation.Key(relationshipType)
		blockedID, blockerID := storedTargetID, storedSourceID
		if relationKey == blockerInverseKey {
			blockedID, blockerID = storedSourceID, storedTargetID
		}
		subject, ok := bySubject[targetRepoID+":"+blockedID]
		if !ok {
			return nil
		}
		// One pair blocks once, whatever spellings or directions its rows
		// are stored under; the SQL order makes the surviving row stable.
		blockKey := targetRepoID + "\x00" + blockedID + "\x00" + blockerID
		if _, dup := seenBlockers[blockKey]; dup {
			return nil
		}
		seenBlockers[blockKey] = struct{}{}
		rowCount++
		if !budget.admit() {
			return nil
		}
		fields := map[string]contextfabric.FactValue{"blocked_by_work_item_id": contextfabric.StringFactValue(blockerID)}
		if blockerOpen != blockerOpenUnknown {
			// The team counts take the same blocker out of
			// blocker_dependencies_current and into
			// blocker_dependencies_excluded_by_status_current when it is not open.
			fields["blocker_active"] = contextfabric.BooleanFactValue(blockerOpen == 1)
			fields["blocker_status_basis"] = contextfabric.StringFactValue(blockerStatusBasisOpen)
		}
		if ref, ok := counterpartWorkItemRef(sourceRepoID, sourceRepoCount, blockerID); ok {
			fields["blocked_by_work_item_ref"] = contextfabric.StringFactValue(ref)
		}
		*facts = append(*facts, contextfabric.CanonicalFact{
			Kind: contextfabric.FactBlockers, Subject: subject,
			Fields:         fields,
			EvidenceRefIDs: []string{dependencyEvidenceRefID(storedSourceID, storedTargetID, relationKey)},
		})
		return nil
	}, authorizationBindings...)
	if scanErr != nil {
		return failed("query work item blockers", scanErr)
	}
	budget.observe(rowCount)
	return nil
}

// RequiredChildrenProvider implements contextfabric.FactProvider for
// FactRequiredChildren: for a work item subject, every
// work_item_dependencies row where that subject is the source and
// relationship_type is anything other than blockerRelationshipType -- i.e.
// a dependency this work item requires, as distinct from a blocking
// relationship (which BlockersProvider already reports, from the other
// side, as a blocker of whichever work item is being blocked).
type RequiredChildrenProvider struct{ facts clickhouseFacts }

func newRequiredChildrenProvider(client contextpacket.ClickHouseQueryClient) *RequiredChildrenProvider {
	return &RequiredChildrenProvider{facts: clickhouseFacts{client: client}}
}

func (p *RequiredChildrenProvider) Capability() contextfabric.FactCapability {
	return newCapability(contextfabric.FactRequiredChildren, "devhealthfacts.required_children", []contextfabric.SubjectKind{contextfabric.SubjectWorkItem})
}

func (p *RequiredChildrenProvider) ReadFacts(ctx context.Context, principal storage.Principal, query contextfabric.FactQuery) (result contextfabric.FactProviderResult, err error) {
	if refused, unsupported := refuseHistoricalFact(query); unsupported {
		return refused, nil
	}
	orgID, err := requireOrgID(principal.OrgID)
	if err != nil {
		return contextfabric.FactProviderResult{}, err
	}
	ids, bySubject, rejected := v2Index(query.Subjects, identity.KindWorkItem)
	// CHAOS-5026: deferred so every return path passes through the
	// disclosure -- see ci.go's identical note.
	defer func() {
		if err == nil {
			applySubjectShapeRejection(ctx, &result, "devhealthfacts.required_children", contextfabric.FactRequiredChildren, rejected)
		}
	}()
	facts := make([]contextfabric.CanonicalFact, 0, len(ids))
	// CHAOS-5438: ONE owner -- see factBudget, and WorkProvider's identical
	// note on why a single-branch provider uses it too.
	budget := newFactBudget()
	// See BlockersProvider's doc comment on the same JOIN: work_item_dependencies
	// has no repo_id of its own, so the source's repo_id is resolved via
	// work_items the same way devhealthsource's own producer does.
	// CHAOS-5438: probe limit, output bound separate -- see the same note
	// on BlockersProvider above.
	//
	// BOTH ENDS pass the shared work-item authorization rule, as on
	// BlockersProvider: the subject and the required child it names.
	authorized, authorizationBindings := workItemAuthorizedIDsSQL(workItemRepositoryAuthorization(principal, query.RequestedRepositoryScope))
	settings, settingsErr := workItemReaderSettings(ctx)
	if settingsErr != nil {
		return contextfabric.FactProviderResult{}, readFailure("query work item required children", settingsErr)
	}
	statement := readers.WithSettings(withRowProbeLimit(`SELECT d.source_work_item_id, d.target_work_item_id, ifNull(d.relationship_type, ''), toString(s.repo_id), `+counterpartRepositoryColumnsSQL+`
FROM work_item_dependencies AS d FINAL
INNER JOIN work_items AS s FINAL ON s.org_id = d.org_id AND s.work_item_id = d.source_work_item_id
`+counterpartRepositoryJoinSQL("d.target_work_item_id")+`
WHERE d.org_id = {org_id:String} AND concat(toString(s.repo_id), ':', d.source_work_item_id) IN {ids:Array(String)} AND NOT (`+blockerPredicateSQL("d")+`)
  AND d.source_work_item_id IN `+authorized+` AND d.target_work_item_id IN `+authorized+`
ORDER BY toString(s.repo_id), d.source_work_item_id, d.target_work_item_id, `+dependencyrelation.KeySQL("d.relationship_type")+`, lower(ifNull(d.relationship_type, ''))
LIMIT 1 BY toString(s.repo_id), d.source_work_item_id, d.target_work_item_id, `+dependencyrelation.KeySQL("d.relationship_type")), settings)
	rowCount := 0
	seenRelations := map[string]struct{}{}
	scanErr := readers.QueryOrgScopedNamed(ctx, p.facts.client, "ReadWorkItemRequiredChildren", statement, orgID, ids, func(row readers.RowScanner) error {
		var sourceID, targetID, relationshipType, sourceRepoID, targetRepoID string
		var targetRepoCount uint64
		if err := row.Scan(&sourceID, &targetID, &relationshipType, &sourceRepoID, &targetRepoID, &targetRepoCount); err != nil {
			return err
		}
		subject, ok := bySubject[sourceRepoID+":"+sourceID]
		if !ok {
			return nil
		}
		// CHAOS-7177: resolve the row's type through the projector's alias
		// table so a stale 'relates' row and a live 'relates_to' row for one
		// pair yield ONE fact. Dedupe before admit(): a twin must not spend
		// output budget.
		relationKey := dependencyrelation.Key(relationshipType)
		emittedType := dependencyrelation.EmittedSpelling(relationshipType)
		// Empty and whitespace-only types share one key too (':fwd').
		dedupeKey := sourceRepoID + "\x00" + sourceID + "\x00" + targetID + "\x00" + relationKey
		if _, dup := seenRelations[dedupeKey]; dup {
			return nil
		}
		seenRelations[dedupeKey] = struct{}{}
		// Count DISTINCT relations only: the SQL already collapses twins before
		// the probe limit, and a Go-side twin must not read as truncation.
		rowCount++
		if !budget.admit() {
			return nil
		}
		fields := map[string]contextfabric.FactValue{"required_child_work_item_id": contextfabric.StringFactValue(targetID)}
		if ref, ok := counterpartWorkItemRef(targetRepoID, targetRepoCount, targetID); ok {
			fields["required_child_work_item_ref"] = contextfabric.StringFactValue(ref)
		}
		if emittedType != "" {
			fields["relationship_type"] = contextfabric.StringFactValue(emittedType)
		}
		facts = append(facts, contextfabric.CanonicalFact{
			Kind: contextfabric.FactRequiredChildren, Subject: subject, Fields: fields,
			EvidenceRefIDs: []string{dependencyEvidenceRefID(sourceID, targetID, relationKey)},
		})
		return nil
	}, authorizationBindings...)
	if scanErr != nil {
		return contextfabric.FactProviderResult{}, readFailure("query work item required children", scanErr)
	}
	budget.observe(rowCount)
	state, emptyReason := currentAxisReadState(len(facts))
	result = contextfabric.FactProviderResult{Facts: facts, State: state, Reason: emptyReason, Version: QueryVersion, Truncated: budget.truncated()}
	return result, nil
}

// dependencyEvidenceRefID is the evidence identity of ONE dependency relation:
// (source, target, canonical relation key), each component escaped
// (CHAOS-7252: work item ids and relation keys hold ':', so a bare-':' join
// named two relations). It is the same string the projection mints for the
// relation and the one the source-row statement work_item_dependencies.v2
// derives, so the ref expands to exactly this relation.
func dependencyEvidenceRefID(sourceID, targetID, relationKey string) string {
	ref, _ := evidenceref.Mint(contractsv1.ContextFabricEvidenceEntityWorkItemDependencyV2, sourceID, targetID, relationKey)
	return ref
}

// blockerRollupRepo is one owned repository's recorded blocker edges whose
// target work item lives in it.
type blockerRollupRepo struct {
	blockedItems, blockerEdges, excludedEdges int64
	// weakestLinkRank is the weakest tier (linkTierRankSQL: native 3,
	// explicit_text 2, heuristic 1) among the links that placed this
	// repository's blocked items in it.
	weakestLinkRank int64
}

// blockerTeamTotals are one team's distinct blocked items and edges across its
// owned repositories.
type blockerTeamTotals struct {
	blockedItems, blockerEdges, excludedEdges int64
	// projectBlockedItems and projectWeakestRank describe the blocked items
	// reached through the team's owned projects' linked pull request rows
	// (they are inside the totals above, counted once with owned-repository
	// items); projectWeakestRank is 0 when no project item contributed.
	projectBlockedItems, projectWeakestRank int64
	// writerUnresolved is the open blocker edges counted although the writer
	// of their link could not be derived (internal/contextfabric/relationcurrent).
	writerUnresolved int64
}

// blockerTeamAge is one team's open blocker edges by what is known of their
// start: openEdges are the distinct open edges, edgesWithStart those with a
// known start, edgesWithExactStart those whose start is the provider's own
// time of the link. oldestStartMillis is the earliest known start in unix
// milliseconds (0 when no open edge has one).
type blockerTeamAge struct {
	openEdges, edgesWithStart, edgesWithExactStart, oldestStartMillis int64
}

const (
	blockerAgeBasisExact       = "exact"
	blockerAgeBasisLowerBound  = "lower_bound"
	blockerAgeNoneOpen         = "none_open"
	blockerAgeNoRelationStart  = "no_relation_start"
	blockerAgeStartUnavailable = "start_unavailable"
	millisPerDay               = int64(86400000)
)

// ageReadFailure decides what a failed age statement does to the read: the age
// is an addition to the counts, so a failure other than the caller's own
// cancellation leaves the age absent with a reason and a warning, and the
// counts are still served. The warning names the ClickHouse exception code and
// the limit it stands for (never the exception text), so a cap or timeout that
// cut the age is told apart from a missing table.
func ageReadFailure(ctx context.Context, subject string, err error) error {
	if ctx.Err() != nil {
		return err
	}
	if code, ok := clickHouseExceptionCode(err); ok {
		slog.WarnContext(ctx, "devhealthfacts.blocker_age_read_failed", "subject_kind", contextfabric.SanitizeLogAttr(subject), "reason", contextfabric.SanitizeLogAttr(blockerAgeStartUnavailable), "error_type", contextfabric.SanitizeLogAttr(fmt.Sprintf("%T", err)), "clickhouse_code", int(code), "limit_class", contextfabric.SanitizeLogAttr(clickHouseLimitClass(code)))
		return nil
	}
	slog.WarnContext(ctx, "devhealthfacts.blocker_age_read_failed", "subject_kind", contextfabric.SanitizeLogAttr(subject), "reason", contextfabric.SanitizeLogAttr(blockerAgeStartUnavailable), "error_type", contextfabric.SanitizeLogAttr(fmt.Sprintf("%T", err)))
	return nil
}

// clickHouseLimitClass names the reader limit a ClickHouse exception code
// stands for; any other code is "other". A closed vocabulary.
func clickHouseLimitClass(code int32) string {
	switch code {
	case clickHouseMemoryLimitExceededCode:
		return "memory"
	case 159:
		return "execution_time"
	case budgetRowsCode:
		return "rows_to_read"
	case 307:
		return "bytes_to_read"
	case 396:
		return "result_rows"
	default:
		return "other"
	}
}

// blockerOldestAgeOrUnavailable is blockerOldestAge, or the start_unavailable
// reason when the age statement failed.
func blockerOldestAgeOrUnavailable(a blockerTeamAge, now time.Time, unavailable bool) (days int64, basis, reason string, ok bool) {
	if unavailable {
		return 0, "", blockerAgeStartUnavailable, false
	}
	return blockerOldestAge(a, now)
}

// blockerOldestAge is the age of the oldest open blocker edge in whole days at
// now. A known start gives a lower bound on the oldest age whatever the edges
// without a start hold, so the largest known age is served with a basis: exact
// when every open edge carries the provider's time of the link, lower_bound
// otherwise. With no open edge, or no open edge with a start, days is absent
// (ok false) and reason says which; an age is never zero for missing.
func blockerOldestAge(a blockerTeamAge, now time.Time) (days int64, basis, reason string, ok bool) {
	switch {
	case a.openEdges <= 0:
		return 0, "", blockerAgeNoneOpen, false
	case a.edgesWithStart <= 0 || a.oldestStartMillis <= 0:
		return 0, "", blockerAgeNoRelationStart, false
	}
	days = (now.UnixMilli() - a.oldestStartMillis) / millisPerDay
	if days < 0 {
		days = 0
	}
	basis = blockerAgeBasisLowerBound
	if a.edgesWithExactStart == a.openEdges {
		basis = blockerAgeBasisExact
	}
	return days, basis, "", true
}

// blockerPairSeparator joins a team id and a repository id in the pair list
// bound to the totals query; the unit separator is in neither identifier.
const blockerPairSeparator = "\x1f"

// blockerEndpointIDsSQL is the ids at either end of the organization's blocker
// edges. The team blocker statements read work items, their link rows and
// their authorization for these ids only, so a statement's cost follows the
// blocker edges, not the size of the organization's work item table.
var blockerEndpointIDsSQL = relationcurrent.BlockerEndpointIDsSQL

// blockerWorkItemsSQL is the work_items rows of the blocker edge endpoints
// under alias, with the columns the team blocker statements read.
func blockerWorkItemsSQL(alias string) string {
	return `(SELECT org_id, work_item_id, status, type FROM work_items FINAL WHERE org_id = {org_id:String} AND work_item_id IN ` + blockerEndpointIDsSQL + `) AS ` + alias
}

// The age statements give each blocker edge its start: the provider's time of
// the link when the synced payload carries one, else the first time a sync
// wrote the relation (work_item_dependency_first_seen). Both tables are
// insert-only, so a link the provider removed keeps its first-seen row. The
// shipped form ("") reads the edge rows first, each with its edge key, and
// joins the first-seen rows onto them (blockerWithStartSQL): the join builds
// its table from the edge rows, which the current filter has already cut to
// the links the provider still reports, and streams the first-seen rows, so no
// join table or aggregation holds the removed-link history. "unrestricted" is
// the form before it, the first-seen rows of every key grouped into the join
// table (the planted control of the history bound).
var blockerStartVariant = ""

// blockerUnrestrictedStartJoinSQL is the "unrestricted" join.
func blockerUnrestrictedStartJoinSQL() string {
	return ` LEFT JOIN (SELECT source_work_item_id, target_work_item_id, relationship_type, min(first_seen_at) AS first_seen, 1 AS seen
    FROM work_item_dependency_first_seen AS fsr WHERE fsr.org_id = {org_id:String} AND ` + blockerPredicateSQL("fsr") + `
    GROUP BY source_work_item_id, target_work_item_id, relationship_type) AS fs
    ON fs.source_work_item_id = d.source_work_item_id AND fs.target_work_item_id = d.target_work_item_id AND fs.relationship_type = d.relationship_type`
}

// blockerStartOutputSQL are the per-edge start columns carried through the
// edge grouping: start_unix is the provider time of the link when the synced
// payload carries one, else the first time a sync wrote the relation (never an
// item's creation time), in unix milliseconds, NULL when neither is stored.
// start_exact is 1 when the provider time is the source. The first sync time
// is later than or equal to the true start, so an age from it never
// overstates.
const blockerStartOutputSQL = `, min(if(d.relation_started_at IS NOT NULL, toNullable(toUnixTimestamp64Milli(d.relation_started_at)), if(fs.seen = 1, toNullable(toUnixTimestamp64Milli(fs.first_seen)), NULL))) AS start_unix, min(toUInt8(d.relation_started_at IS NOT NULL)) AS start_exact`

// blockerStartKeyOutputSQL and blockerStartKeyGroupSQL carry, in the shipped
// form, each edge row's key and provider time to blockerWithStartSQL.
const (
	blockerStartKeyOutputSQL = `, d.source_work_item_id AS start_s, d.target_work_item_id AS start_t, d.relationship_type AS start_rt, any(d.relation_started_at) AS start_at`
	blockerStartKeyGroupSQL  = `, start_s, start_t, start_rt`
)

// blockerStartShape is what an edge rows statement adds for its starts: its
// output columns, its extra grouping, its join, and whether it is wrapped in
// blockerWithStartSQL.
func blockerStartShape(withStart bool) (output, group, join string, wrap bool) {
	switch {
	case !withStart:
		return "", "", "", false
	case blockerStartVariant == "unrestricted":
		return blockerStartOutputSQL, "", blockerUnrestrictedStartJoinSQL(), false
	}
	return blockerStartKeyOutputSQL, blockerStartKeyGroupSQL, "", true
}

// blockerWithStartSQL regroups inner, edge rows with their keys, by keys and
// adds the start columns (blockerStartOutputSQL's meaning). A key with several
// first-seen rows (parts not yet merged) takes the earliest.
func blockerWithStartSQL(inner string, keys []string, carried string) string {
	outer := make([]string, len(keys))
	for i, key := range keys {
		outer[i] = "e." + key + " AS " + key
	}
	return `SELECT ` + strings.Join(outer, ", ") + carried + `,
    min(if(e.start_at IS NOT NULL, toNullable(toUnixTimestamp64Milli(e.start_at)), if(fs.seen = 1, toNullable(toUnixTimestamp64Milli(fs.first_seen)), NULL))) AS start_unix, min(toUInt8(e.start_at IS NOT NULL)) AS start_exact
  FROM (SELECT source_work_item_id, target_work_item_id, relationship_type, CAST(first_seen_at AS DateTime64(3)) AS first_seen, 1 AS seen
    FROM work_item_dependency_first_seen AS fsr WHERE fsr.org_id = {org_id:String} AND ` + blockerPredicateSQL("fsr") + `) AS fs
  RIGHT JOIN (` + inner + `) AS e ON fs.source_work_item_id = e.start_s AND fs.target_work_item_id = e.start_t AND fs.relationship_type = e.start_rt
  GROUP BY ` + strings.Join(keys, ", ")
}

// blockerEdgeRowsSQL is the one reading of a blocker edge's repository: the
// distinct (repository, blocked item, blocker) rows with the item's strongest
// link tier in that repository. A blocked item reaches a repository only
// through its linked pull request rows (work_graph_issue_pr, the pull
// request's repository), never through the work item's own repo_id column,
// read with the same strict link semantics as the project scope expansion
// (linkedPullRequestOnSQL, workItemIsIssueSQL).
func blockerEdgeRowsSQL(statusPredicate, authorized, current string, withStart bool) string {
	startOutput, startGroup, startJoin, wrap := blockerStartShape(withStart)
	inner := `SELECT l.pr_repo_id AS rid, ` + blockedExpr("d") + ` AS tgt, ` + blockerExpr("d") + ` AS src, (` + statusPredicate + `) AS is_open, max(l.link_rank) AS item_rank, max(toUInt8(` + relationcurrent.WriterCodeSQL("d") + ` = 4)) AS writer_unresolved` + startOutput + `
  FROM work_item_dependencies AS d FINAL` + startJoin + `
  INNER JOIN ` + admittedIssueLinksAmongSQL(blockerEndpointIDsSQL) + ` AS l ON l.work_item_id = ` + blockedExpr("d") + `
  INNER JOIN ` + blockerWorkItemsSQL("s") + ` ON s.org_id = d.org_id AND s.work_item_id = ` + blockerExpr("d") + `
  WHERE ` + blockerRowsWhereSQL(authorized) + current + ` AND toString(l.pr_repo_id) IN {ids:Array(String)}
  GROUP BY rid, tgt, src, is_open` + startGroup
	if wrap {
		return blockerWithStartSQL(inner, []string{"rid", "tgt", "src", "is_open"}, ", max(e.item_rank) AS item_rank, max(e.writer_unresolved) AS writer_unresolved")
	}
	return inner
}

// blockerProjectEdgeRowsSQL is the project arm of the same reading: the
// distinct (team, blocked item, blocker) rows of items that belong to a
// project the team owns and reach a repository through a linked pull request
// row (teamProjectLinkRowsSQL), with the item's strongest link tier. Same
// issue, status and authorization rules as blockerEdgeRowsSQL.
func blockerProjectEdgeRowsSQL(statusPredicate, authorized, current string, withStart bool) string {
	startOutput, startGroup, startJoin, wrap := blockerStartShape(withStart)
	inner := `SELECT pl.team_id AS team_id, ` + blockedExpr("d") + ` AS tgt, ` + blockerExpr("d") + ` AS src, (` + statusPredicate + `) AS is_open, max(pl.link_rank) AS item_rank, max(toUInt8(` + relationcurrent.WriterCodeSQL("d") + ` = 4)) AS writer_unresolved` + startOutput + `
  FROM work_item_dependencies AS d FINAL` + startJoin + `
  INNER JOIN ` + blockerWorkItemsSQL("t") + ` ON t.org_id = d.org_id AND t.work_item_id = ` + blockedExpr("d") + `
  INNER JOIN ` + teamProjectLinkRowsAmongSQL("team_ids", factTimeBound{}, blockerEndpointIDsSQL) + ` AS pl ON pl.work_item_id = ` + blockedExpr("d") + `
  INNER JOIN ` + blockerWorkItemsSQL("s") + ` ON s.org_id = d.org_id AND s.work_item_id = ` + blockerExpr("d") + `
  WHERE ` + blockerRowsWhereSQL(authorized) + current + `
    AND ` + workItemIsIssueSQL("t") + `
  GROUP BY team_id, tgt, src, is_open` + startGroup
	if wrap {
		return blockerWithStartSQL(inner, []string{"team_id", "tgt", "src", "is_open"}, ", max(e.item_rank) AS item_rank, max(e.writer_unresolved) AS writer_unresolved")
	}
	return inner
}

// blockerLinkTierName names a link rank; a rank outside 1..3 is never emitted.
func blockerLinkTierName(rank int64) string {
	switch rank {
	case 3:
		return "native"
	case 2:
		return "explicit_text"
	case 1:
		return "heuristic"
	}
	return ""
}

const blockerStatusBasisOpen = "open"

// blockerOpenUnknown marks, in the blocker read, an item with no work_items
// row: neither active nor excluded, so the fact serves no active marker.
const blockerOpenUnknown uint8 = 2

// blockerBreakdownProjectLimitation is served beside a total that includes
// blocked items reached through an owned project: the per-repository
// breakdown lists the owned repositories only.
const blockerBreakdownProjectLimitation = "repository_breakdown lists the team's owned repositories only; blocked work items reached through its owned projects' linked pull requests are in the totals and in project_blocked_work_items_current, not per repository"

// blockerOpenPredicate is the SQL over the blocking item's normalized
// status: a blocker counts while it is not done or canceled. Both ends of an
// edge pass the work-item authorization rule, which is built from work_items
// rows, so a blocker with no work_items row is outside the caller's authorized
// population and is counted nowhere, neither as open nor as excluded.
const blockerOpenPredicate = "lower(s.status) NOT IN ('done', '" + workItemCancelledStatus + "')"

// blockerStatementMaxMemoryUsage is the statement memory cap of the team blocker
// reads. The edge-row statements are about twenty subqueries (the repository
// arm 13.4 MiB, the project arm 23.6 MiB, measured one at a time on an
// organization with 60 dependencies, so the footprint is the statement's shape,
// not the data) plus about 0.7 KiB per work item of the organization: 36.5 to
// 50.6 MiB on askdev-1 (21,341 work items), and the prod read stopped at the
// former 64 MiB cap on every team, 0 successes in 7 days (ClickHouse 241,
// CHAOS-13003). 192 MiB is 3x the largest peak seen and under the API's 256 MiB
// statement default; max_threads stays 1.
//
// Headroom: the fixed footprint (about 29 to 36 MiB, the planning and IN-set
// building of the statement) plus about 0.7 KiB per work item holds to roughly
// 200,000 work items of one organization. Past that the fix is not a higher cap:
// it is team blocker totals the ops side precomputes into an append-only daily
// table that this read takes with an argMax reader (CHAOS-13003 follow-up).
//
// memory-limit-measured: 50.61 MiB 2026-11-04 askdev-1 system.query_log team blocker totals with age (prod stopped at 64 MiB)
const blockerStatementMaxMemoryUsage = uint64(192 << 20)

// blockerReaderSettings is workItemReaderSettings with the blockers' own memory cap.
func blockerReaderSettings(ctx context.Context) (readers.Settings, error) {
	settings, err := workItemReaderSettings(ctx)
	if err != nil {
		return readers.Settings{}, err
	}
	settings.MaxMemoryUsage = blockerStatementMaxMemoryUsage
	return settings, nil
}

// teamBlockerTotalsSQL is the team totals statement: distinct blocked items and
// edges across two arms, the team's owned repositories (one row per team and
// repository pair) and the items of its owned projects that reach a repository
// through a linked pull request row. One item in both arms is one blocked item.
// The read groups by team, so team ids go in chunks under the statement's
// result row cap; a team's rows live in one chunk only. withStart reads each
// edge's start too and adds the age columns (edges with a start, edges with an
// exact start, the earliest start), over the same rows.
func teamBlockerTotalsSQL(statusPredicate, authorized, current string, withStart bool) string {
	const projectArm = "arm = 'project'"
	ageColumns, repositoryStart, projectStart := "", "", ""
	if withStart {
		ageColumns = `,
  toInt64(uniqExactIf((tgt, src), is_open AND start_unix IS NOT NULL)), toInt64(uniqExactIf((tgt, src), is_open AND start_exact = 1)),
  ifNull(toInt64(minIf(start_unix, is_open)), 0)`
		repositoryStart = ", e.start_unix AS start_unix, e.start_exact AS start_exact"
		projectStart = ", start_unix, start_exact"
	}
	return `SELECT team_id, toInt64(uniqExactIf(tgt, is_open)), toInt64(uniqExactIf((tgt, src), is_open)), toInt64(uniqExactIf((tgt, src), NOT is_open)),
  toInt64(uniqExactIf(tgt, is_open AND ` + projectArm + `)),
  toInt64(if(countIf(is_open AND ` + projectArm + `) > 0, minIf(item_rank, is_open AND ` + projectArm + `), minIf(item_rank, ` + projectArm + `))),
  toInt64(uniqExactIf((tgt, src), is_open AND writer_unresolved = 1))` + ageColumns + `
FROM (
  SELECT tp.team_id AS team_id, e.tgt AS tgt, e.src AS src, toUInt8(e.is_open) AS is_open, toInt64(e.item_rank) AS item_rank, toUInt8(e.writer_unresolved) AS writer_unresolved, 'repository' AS arm` + repositoryStart + `
  FROM (` + blockerEdgeRowsSQL(statusPredicate, authorized, current, withStart) + `) AS e
  INNER JOIN (
    SELECT splitByChar(char(31), pair)[1] AS team_id, splitByChar(char(31), pair)[2] AS rid_str
    FROM (SELECT arrayJoin({team_repo_pairs:Array(String)}) AS pair)
  ) AS tp ON tp.rid_str = toString(e.rid)
  UNION ALL
  SELECT team_id, tgt, src, toUInt8(is_open) AS is_open, toInt64(item_rank) AS item_rank, toUInt8(writer_unresolved) AS writer_unresolved, 'project' AS arm` + projectStart + `
  FROM (` + blockerProjectEdgeRowsSQL(statusPredicate, authorized, current, withStart) + `)
)
GROUP BY team_id
ORDER BY team_id`
}

// readTeamRollup serves a team subject on the current axis only:
// work_item_dependencies carries no event time, so no window is claimed and
// the counts are *_current. A blocker edge counts while the blocking item is
// open (not done or canceled); the edges the status excluded are counted apart. Both ends pass the shared
// work-item authorization rule, so the counts cover the caller's authorized
// items and are declared caller-scoped.
func (p *BlockersProvider) readTeamRollup(ctx context.Context, principal storage.Principal, orgID string, requestedScope []string, orgWide bool, subjects []contextfabric.SubjectRef, facts *[]contextfabric.CanonicalFact) (outcome teamRollupOutcome, err error) {
	teamIDs, bySubject, rejected := subjectIndex(subjects, teamPrefix)
	outcome.rejected = rejected
	outcome.teamsRequested = len(teamIDs)
	if len(teamIDs) == 0 {
		return outcome, nil
	}
	owned, err := teamOwnedRepositories(ctx, p.facts.client, orgID, teamIDs, factTimeBound{})
	if err != nil {
		return outcome, err
	}
	reached, err := teamProjectReachedRepositories(ctx, p.facts.client, orgID, teamIDs, factTimeBound{})
	if err != nil {
		return outcome, err
	}
	reachedOnly := reachedOnlyRepositories(reached, owned)
	statusPredicate := blockerOpenPredicate
	byRepo := map[string]blockerRollupRepo{}
	totals := map[string]blockerTeamTotals{}
	ages := map[string]blockerTeamAge{}
	ageUnavailable := map[string]bool{}
	var authorizedMemo *blockerAuthorizationMemo
	if repoKeys := repoKeysOf(owned); len(repoKeys) > 0 || len(reached) > 0 {
		settings, settingsErr := blockerReaderSettings(ctx)
		if settingsErr != nil {
			return outcome, settingsErr
		}
		authorized, current, authorizationBindings, authErr := p.blockerScope(ctx, principal, orgID, requestedScope, settings)
		if authErr != nil {
			return outcome, authErr
		}
		authorizedMemo = &blockerAuthorizationMemo{authorized, current, authorizationBindings, settings}
		edgeRows := blockerEdgeRowsSQL(statusPredicate, authorized, current, false)
		// The weakest tier of a repository's counted items; the per-repository
		// counts feed the breakdown only. A team total is NOT the sum of these:
		// an item linked to two owned repositories is one blocked item.
		statement := blockerStatement(`SELECT toString(rid), toInt64(uniqExactIf(tgt, is_open)), toInt64(uniqExactIf((tgt, src), is_open)), toInt64(uniqExactIf((tgt, src), NOT is_open)), toInt64(if(countIf(is_open) > 0, minIf(item_rank, is_open), min(item_rank)))
FROM (`+edgeRows+`)
GROUP BY rid
ORDER BY rid`, settings)
		// Team totals: distinct blocked items and edges across two arms, the
		// team's owned repositories (one row per team and repository pair) and
		// the items of its owned projects that reach a repository through a
		// linked pull request row. One item in both arms is one blocked item.
		// The read groups by team, so team ids go in chunks under the
		// statement's result row cap; a team's rows live in one chunk only.
		// The totals-with-age statement reads both arms once, with each edge's
		// start: the age is a reading of the same edge rows, so one statement
		// serves both and the edge rows are evaluated once, not twice. The
		// totals-only statement is its fallback when it fails (the age's start
		// read is the part a stack can lack): the counts are served and the age
		// is absent with a reason.
		totalsWithAgeStatement := blockerStatement(teamBlockerTotalsSQL(statusPredicate, authorized, current, true), settings)
		totalsStatement := blockerStatement(teamBlockerTotalsSQL(statusPredicate, authorized, current, false), settings)
		// A team chunk's owned repository keys and the bindings of its totals
		// statements.
		teamChunkScope := func(teamChunk []string) ([]string, []readers.Binding) {
			chunkOwned := make(map[string][]teamOwnedRepo, len(teamChunk))
			var pairs []string
			for _, teamID := range teamChunk {
				chunkOwned[teamID] = owned[teamID]
				for _, repo := range owned[teamID] {
					pairs = append(pairs, teamID+blockerPairSeparator+repo.key)
				}
			}
			return repoKeysOf(chunkOwned), append([]readers.Binding{{Name: "team_repo_pairs", Value: pairs}, {Name: "team_ids", Value: teamChunk}}, authorizationBindings...)
		}
		// The per-repository rollup and the team totals with age need nothing
		// but the scope above, so they run together: the read takes the slower
		// of them, not their sum. One after another they took the read past its
		// provider budget on a ClickHouse the run's other fact reads were
		// loading at the same time. Each writes its own maps; the first failure
		// cancels the other and fails the read, as it did one after another.
		group, groupCtx := errgroup.WithContext(ctx)
		if len(repoKeys) > 0 {
			group.Go(func() error {
				return forEachRepoKeyChunk(repoKeys, func(chunk []string) error {
					return readers.QueryOrgScopedNamed(groupCtx, p.facts.client, "ReadTeamBlockerRollup", statement, orgID, chunk, func(row readers.RowScanner) error {
						var repoID string
						var r blockerRollupRepo
						if err := row.Scan(&repoID, &r.blockedItems, &r.blockerEdges, &r.excludedEdges, &r.weakestLinkRank); err != nil {
							return err
						}
						byRepo[repoID] = r
						return nil
					}, authorizationBindings...)
				})
			})
		}
		group.Go(func() error {
			return forEachTeamIDChunk(teamIDs, func(teamChunk []string) error {
				chunkRepoKeys, extra := teamChunkScope(teamChunk)
				chunkTotals, chunkAges := map[string]blockerTeamTotals{}, map[string]blockerTeamAge{}
				combinedErr := readers.QueryOrgScopedNamed(groupCtx, p.facts.client, "ReadTeamBlockerTotalsWithAge", totalsWithAgeStatement, orgID, chunkRepoKeys, func(row readers.RowScanner) error {
					var teamID string
					var t blockerTeamTotals
					var a blockerTeamAge
					if err := row.Scan(&teamID, &t.blockedItems, &t.blockerEdges, &t.excludedEdges, &t.projectBlockedItems, &t.projectWeakestRank, &t.writerUnresolved, &a.edgesWithStart, &a.edgesWithExactStart, &a.oldestStartMillis); err != nil {
						return err
					}
					// The open edges the age is over are the totals' open edges.
					a.openEdges = t.blockerEdges
					chunkTotals[teamID], chunkAges[teamID] = t, a
					return nil
				}, extra...)
				if combinedErr == nil {
					for teamID, t := range chunkTotals {
						totals[teamID], ages[teamID] = t, chunkAges[teamID]
					}
					return nil
				}
				// groupCtx: a cancellation, the caller's or a sibling
				// statement's failure, fails the read; any other failure
				// leaves the age absent with a reason, and the totals-only
				// statement serves the counts.
				if err := ageReadFailure(groupCtx, "team", combinedErr); err != nil {
					return err
				}
				for _, teamID := range teamChunk {
					ageUnavailable[teamID] = true
				}
				return readers.QueryOrgScopedNamed(groupCtx, p.facts.client, "ReadTeamBlockerTotals", totalsStatement, orgID, chunkRepoKeys, func(row readers.RowScanner) error {
					var teamID string
					var t blockerTeamTotals
					if err := row.Scan(&teamID, &t.blockedItems, &t.blockerEdges, &t.excludedEdges, &t.projectBlockedItems, &t.projectWeakestRank, &t.writerUnresolved); err != nil {
						return err
					}
					totals[teamID] = t
					return nil
				}, extra...)
			})
		})
		if scanErr := group.Wait(); scanErr != nil {
			return outcome, scanErr
		}
	}
	// Blocked items that are in no link row reach no repository, so they are
	// counted under no team. The count is organization-wide (caller-authorized)
	// and withheld from a repository-restricted caller, like the incident
	// rollup's not-attributable figure.
	var withoutLink int64
	if orgWide && (len(owned) > 0 || len(reached) > 0) {
		memo := authorizedMemo
		if memo == nil {
			settings, settingsErr := blockerReaderSettings(ctx)
			if settingsErr != nil {
				return outcome, settingsErr
			}
			authorized, current, authorizationBindings, authErr := p.blockerScope(ctx, principal, orgID, requestedScope, settings)
			if authErr != nil {
				return outcome, authErr
			}
			memo = &blockerAuthorizationMemo{authorized, current, authorizationBindings, settings}
		}
		authorized, current, authorizationBindings, settings := memo.sql, memo.current, memo.bindings, memo.settings
		statement := blockerStatement(`SELECT toInt64(uniqExact(`+blockedExpr("d")+`))
FROM work_item_dependencies AS d FINAL
INNER JOIN `+blockerWorkItemsSQL("t")+` ON t.org_id = d.org_id AND t.work_item_id = `+blockedExpr("d")+`
INNER JOIN `+blockerWorkItemsSQL("s")+` ON s.org_id = d.org_id AND s.work_item_id = `+blockerExpr("d")+`
WHERE `+blockerRowsWhereSQL(authorized)+current+`
  AND `+statusPredicate+` AND `+workItemIsIssueSQL("t")+`
  AND `+blockedExpr("d")+` NOT IN (SELECT work_item_id FROM `+admittedIssueLinksAmongSQL(blockerEndpointIDsSQL)+`)`, settings)
		if scanErr := readers.QueryOrgScopedNamed(ctx, p.facts.client, "ReadTeamBlockerUnlinkedItems", statement, orgID, nil, func(row readers.RowScanner) error {
			return row.Scan(&withoutLink)
		}, authorizationBindings...); scanErr != nil {
			return outcome, fixedScopeRead(scanErr)
		}
	}
	tables := teamRollupTablesIncluded(len(teamIDs))
	for _, teamID := range teamIDs {
		subject := bySubject[teamID]
		repos := owned[teamID]
		if len(repos) == 0 && len(reachedOnly[teamID]) == 0 {
			outcome.teamsWithoutRepos = append(outcome.teamsWithoutRepos, subject)
			continue
		}
		var blockedItems, blockerEdges, excludedEdges, writerUnresolved, withData int64
		weakest := int64(0)
		breakdown := make([]contextfabric.FactValueRow, 0, len(repos))
		for _, repo := range repos {
			r, ok := byRepo[repo.key]
			if !ok {
				continue
			}
			outcome.contributed++
			withData++
			if weakest == 0 || (r.weakestLinkRank > 0 && r.weakestLinkRank < weakest) {
				weakest = r.weakestLinkRank
			}
			if tables {
				cells := map[string]contextfabric.FactValue{
					"repository_id":                contextfabric.StringFactValue(repo.key),
					"blocked_work_items_current":   contextfabric.IntegerFactValue(r.blockedItems),
					"blocker_dependencies_current": contextfabric.IntegerFactValue(r.blockerEdges),
				}
				if tier := blockerLinkTierName(r.weakestLinkRank); tier != "" {
					cells["link_tier"] = contextfabric.StringFactValue(tier)
				}
				if repo.name != "" {
					cells["repository_name"] = contextfabric.StringFactValue(repo.name)
				}
				breakdown = append(breakdown, contextfabric.FactValueRow{Fields: cells})
			}
		}
		fields := map[string]contextfabric.FactValue{
			"rollup_basis":                    contextfabric.StringFactValue(teamRollupBasis),
			"repository_tables_basis":         contextfabric.StringFactValue(teamRollupTablesBasis(tables)),
			"blocker_status_basis":            contextfabric.StringFactValue(blockerStatusBasisOpen),
			"owned_repository_count":          contextfabric.IntegerFactValue(int64(len(repos))),
			"repositories_with_data_count":    contextfabric.IntegerFactValue(withData),
			"repositories_without_data_count": contextfabric.IntegerFactValue(int64(len(repos)) - withData),
		}
		if table, omitted, ok := ownedRepositoriesFactValue(repos); ok && tables {
			fields["owned_repositories"] = table
			if omitted > 0 {
				outcome.truncated = true
				fields["owned_repositories_omitted_count"] = contextfabric.IntegerFactValue(int64(omitted))
			}
		}
		if orgWide {
			fields["blocked_work_items_without_link_count"] = contextfabric.IntegerFactValue(withoutLink)
		}
		projectData := false
		if t, ok := totals[teamID]; ok {
			blockedItems, blockerEdges, excludedEdges, writerUnresolved = t.blockedItems, t.blockerEdges, t.excludedEdges, t.writerUnresolved
			if t.projectWeakestRank > 0 {
				projectData = true
				if weakest == 0 || t.projectWeakestRank < weakest {
					weakest = t.projectWeakestRank
				}
				fields["project_blocked_work_items_current"] = contextfabric.IntegerFactValue(t.projectBlockedItems)
				fields["repository_breakdown_limitation"] = contextfabric.StringFactValue(blockerBreakdownProjectLimitation)
			}
		}
		if n := len(reachedOnly[teamID]); n > 0 {
			fields["project_reached_repository_count"] = contextfabric.IntegerFactValue(int64(n))
		}
		if withData > 0 || projectData {
			if tier := blockerLinkTierName(weakest); tier != "" {
				fields["repository_link_basis"] = contextfabric.StringFactValue(tier)
			}
			fields["blocked_work_items_current"] = contextfabric.IntegerFactValue(blockedItems)
			fields["blocker_dependencies_current"] = contextfabric.IntegerFactValue(blockerEdges)
			fields["blocker_dependencies_excluded_by_status_current"] = contextfabric.IntegerFactValue(excludedEdges)
			fields["blocker_dependencies_writer_unresolved_current"] = contextfabric.IntegerFactValue(writerUnresolved)
			if days, basis, reason, ok := blockerOldestAgeOrUnavailable(ages[teamID], clock(), ageUnavailable[teamID]); ok {
				fields["oldest_blocked_age_days"] = contextfabric.IntegerFactValue(days)
				fields["oldest_blocked_age_basis"] = contextfabric.StringFactValue(basis)
			} else {
				fields["oldest_blocked_age_unavailable_reason"] = contextfabric.StringFactValue(reason)
			}
			if table, omitted, ok := repositoryBreakdownFactValue(breakdown, "",
				[]string{"blocked_work_items_current", "blocker_dependencies_current"}, []string{"repository_name", "link_tier"}); ok && tables {
				fields["repository_breakdown"] = table
				if omitted > 0 {
					outcome.truncated = true
					fields["repository_breakdown_omitted_count"] = contextfabric.IntegerFactValue(int64(omitted))
				}
			}
		}
		*facts = append(*facts, contextfabric.CanonicalFact{
			Kind: contextfabric.FactBlockers, Subject: subject, Fields: fields,
			EvidenceRefIDs: []string{evidenceRefID(contractsv1.ContextFabricEvidenceEntityTeam, teamID)},
		})
	}
	return outcome, nil
}

var (
	blockerForwardKey = dependencyrelation.Key(blockerRelationshipType)
	blockerInverseKey = dependencyrelation.Key("blocked_by")
)

// blockerPredicateSQL holds for a stored row that states a blocker in either
// direction: every spelling the graph projection maps onto a blocks edge. It is
// generated from the same spelling map as the projection's key.
func blockerPredicateSQL(alias string) string {
	return dependencyrelation.BlockerPredicateSQL(alias + ".relationship_type")
}

// blockedExpr and blockerExpr name the two ends of a stored blocker row
// whatever its direction: an inverse spelling (blocked_by) states the blocked
// item as the source. Function-call syntax only, so they can sit in a JOIN ON.
func blockedExpr(alias string) string {
	return "if(" + dependencyrelation.BlockerInverseSQL(alias+".relationship_type") + ", " + alias + ".source_work_item_id, " + alias + ".target_work_item_id)"
}

func blockerExpr(alias string) string {
	return "if(" + dependencyrelation.BlockerInverseSQL(alias+".relationship_type") + ", " + alias + ".target_work_item_id, " + alias + ".source_work_item_id)"
}

// blockerRowsWhereSQL selects the blocker rows of the organization whose two
// stored ends are authorized. The authorization test stays on the table's own
// columns so the read prunes by them before the FINAL merge.
func blockerRowsWhereSQL(authorized string) string {
	return "d.org_id = {org_id:String} AND " + blockerPredicateSQL("d") + " AND d.source_work_item_id IN " + authorized + " AND d.target_work_item_id IN " + authorized
}
