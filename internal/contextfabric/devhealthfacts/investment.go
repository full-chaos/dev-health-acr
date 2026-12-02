package devhealthfacts

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/identity"
	"github.com/full-chaos/dev-health-acr/internal/contextpacket"
	contractsv1 "github.com/full-chaos/dev-health-acr/internal/contracts/v1"
	"github.com/full-chaos/dev-health-acr/internal/storage"
	"github.com/full-chaos/dev-health-go/readers"
)

// InvestmentProvider implements contextfabric.FactProvider for FactInvestment.
// A team's, a project's and a repository's investment is ONLY the canonical
// categorization (work_unit_investments, the Jev categorizer's five themes and
// fifteen subcategories): a team's mix over the repositories it owns (CHAOS-6559), a
// project's roll-up through its owning teams' repositories and its own attribution
// (CHAOS-5930, CHAOS-5935), a repository's own mix. The deprecated
// investment_metrics_daily (the legacy rule classifier's free-form investment_area /
// project_stream keys) is read for NO subject kind any more (CHAOS-9195, D5932: the
// categorization moved to the LLM/Jev path and the rule classifier is removed). A
// project that has no canonical mix gets no fact, never a fabricated one.
type InvestmentProvider struct {
	facts  clickhouseFacts
	scopes *membershipScopeCache
	// scopeLoadTimeout overrides membershipScopeLoadTimeout (tests only).
	scopeLoadTimeout time.Duration
	// operations reads the ops investment breakdowns of the
	// subcategory_breakdown table, and subcategoryBreakdown turns that read on
	// (CHAOS-12554, ProviderOptions.InvestmentSunburstEnabled). Off, no call is
	// made and no fact changes.
	operations           *OperationHolder
	subcategoryBreakdown bool
	// repositoryFromOps reads a repository's mix from ops
	// (ProviderOptions.InvestmentRepositoryFromOps).
	repositoryFromOps bool
	// teamFromOps reads a team's mix from ops (ProviderOptions.InvestmentTeamFromOps).
	teamFromOps bool
	// sankey lets a team mix read from ops carry repository_theme_breakdown,
	// read by readTeamRepositoryFlow (ProviderOptions.InvestmentSankeyEnabled).
	sankey bool
}

func newInvestmentProvider(client contextpacket.ClickHouseQueryClient) *InvestmentProvider {
	return &InvestmentProvider{facts: clickhouseFacts{client: client}, scopes: newMembershipScopeCache()}
}

func (p *InvestmentProvider) Capability() contextfabric.FactCapability {
	capability := newCapability(contextfabric.FactInvestment, "devhealthfacts.investment", []contextfabric.SubjectKind{
		contextfabric.SubjectTeam, contextfabric.SubjectProject, contextfabric.SubjectRepository, contextfabric.SubjectOrganization,
	})
	capability.Tables = map[contextfabric.SubjectKind][]contextfabric.FactTableShape{
		contextfabric.SubjectTeam:         {contextfabric.FactTableBreakdown},
		contextfabric.SubjectRepository:   {contextfabric.FactTableBreakdown},
		contextfabric.SubjectProject:      {contextfabric.FactTableBreakdown},
		contextfabric.SubjectOrganization: {contextfabric.FactTableBreakdown},
	}
	capability.EstimatedItems = 20
	capability.Version = QueryVersionFor(p.repositoryFromOps, p.teamFromOps)
	return capability
}

// LoadPrerequisites loads the membership scope a project, repository or team
// read applies, so a cold load runs under its own bound and not inside the
// capability's budget. The returned context carries the resolved scope; the
// read's statements use it and never load it again.
func (p *InvestmentProvider) LoadPrerequisites(ctx context.Context, principal storage.Principal, query contextfabric.FactQuery) (context.Context, error) {
	orgID, err := requireOrgID(principal.OrgID)
	if err != nil {
		return ctx, err
	}
	_, unitListing := contextfabric.InvestmentUnitsFrom(ctx)
	for _, subject := range query.Subjects {
		// An organization reads the scope only for its unit listing.
		if subject.Kind == contextfabric.SubjectOrganization && !unitListing {
			continue
		}
		switch subject.Kind {
		case contextfabric.SubjectTeam, contextfabric.SubjectProject, contextfabric.SubjectRepository, contextfabric.SubjectOrganization:
			started := clock()
			scope, runID, err := p.resolveMembershipScopeRun(ctx, orgID)
			if err != nil {
				reason := "error"
				switch {
				case errors.Is(err, context.DeadlineExceeded):
					reason = "deadline_exceeded"
				case errors.Is(err, context.Canceled):
					reason = "canceled"
				}
				slog.WarnContext(ctx, "investment membership scope prerequisite load failed", "reason", contextfabric.SanitizeLogAttr(reason), "duration_ms", clock().Sub(started).Milliseconds())
				return ctx, err
			}
			return context.WithValue(ctx, loadedMembershipScopeKey{}, loadedMembershipScope{orgID: orgID, runID: runID, scope: scope}), nil
		}
	}
	return ctx, nil
}

// investmentTimeBound is resolveTimeBound with the current axis resolved as
// every window-bound rollup resolves it (resolveRollupWindow, the rule
// metrics.go applies to its series; CHAOS-12142, lead ruling on DW0): the
// answer's committed evidence window when it carries one, all history for the
// all_time window, else the platform default of the trailing 90 days ending at
// 00:00 UTC today (WindowDefaultPolicy90D). The window bounds the work units:
// each counts whole in the window that holds its end stamp
// (workUnitEndStampPredicate), as in a range read with an exclusive end. The
// rest stays the current axis (factTimeBound.currentAxis): currently-owned
// ownership, no prior-window comparison, current-axis empty-read and grain
// rules. defaulted reports the platform default, which the read discloses
// (investmentDefaultWindowReason).
func investmentTimeBound(query contextfabric.FactQuery) (bound factTimeBound, result contextfabric.FactProviderResult, unsupported, defaulted bool) {
	bound, result, unsupported = resolveTimeBound(query)
	if query.Time.Axis != contextfabric.TemporalCurrent {
		return bound, result, unsupported, false
	}
	// On the current axis resolveRollupWindow gives both ends or neither (the
	// all_time window, which reads all history).
	window := resolveRollupWindow(bound, query.Time.EvidenceWindow, clock())
	if !window.hasStart {
		return bound, result, unsupported, false
	}
	return factTimeBound{active: true, hasStart: true, start: window.start, end: window.end, endExclusive: window.endExclusive, currentAxis: true},
		contextfabric.FactProviderResult{}, false, window.basis == "default_trailing"
}

// investmentDefaultWindowReason names the period a current-axis read with no
// committed window was served over. It names the period, not its dates: the
// dates come from the clock, and the client input carries no clock-derived
// bound (synthesisprompt withoutClockWindowEchoes).
const investmentDefaultWindowReason = "investment_default_window: no period was given, so investment is read over the platform default window, the trailing 90 days ending at 00:00 UTC today, by work-unit end stamp"

func (p *InvestmentProvider) ReadFacts(ctx context.Context, principal storage.Principal, query contextfabric.FactQuery) (result contextfabric.FactProviderResult, err error) {
	timeBound, unsupportedResult, unsupported, defaultWindow := investmentTimeBound(query)
	if unsupported {
		return unsupportedResult, nil
	}
	orgID, err := requireOrgID(principal.OrgID)
	if err != nil {
		return contextfabric.FactProviderResult{}, err
	}
	ctx, span := withInvestmentSpan(ctx)
	facts := make([]contextfabric.CanonicalFact, 0, len(query.Subjects))
	truncated := false
	omittedUnrepresentableCount := 0
	rejectedCount := 0
	defer func() {
		attachOwnershipNoteToFailure(ctx, p.facts.client, orgID, query.Subjects, p.ownershipForFailureNote, timeBound, err)
	}()
	// CHAOS-5026: deferred so every return path passes through the
	// disclosure -- see ci.go's identical note. A team/project subject
	// named without its "team:"/project v2 shape reads no differently from
	// a subject with genuinely no investment data unless this runs -- see
	// subjectIndex/v2Index's own doc comments.
	defer func() {
		if err == nil {
			applySubjectShapeRejection(ctx, &result, "devhealthfacts.investment", contextfabric.FactInvestment, rejectedCount)
		}
	}()

	var opsMixWithheldSubjects []opsMixWithheld
	var mixUnavailable string
	var projectsNoMix, projectsMixCut []contextfabric.SubjectRef
	var teamsRequested int
	var teamsOwningNothing, teamsNoUnit []contextfabric.SubjectRef
	var teamsZeroEffort []teamZeroEffort
	var teamsNoLinked []teamNoLinkedWork
	var teamsNoUnitCause map[string]emptyCause
	var teamLinksUnwindowed bool
	if teamSubjects := subjectsOfKind(query.Subjects, contextfabric.SubjectTeam); len(teamSubjects) > 0 {
		// CHAOS-6559: a team's investment is ONLY the canonical theme mix
		// (work_unit_investments via owned repositories). The deprecated
		// investment_metrics_daily per-day rows are never served for a team:
		// beside the mix they buried it (the model answered from the day rows
		// and said no shares existed), and without a mix they stood in for
		// it. A team with no mix is disclosed as unavailable instead.
		var teamRejected, unavailable int
		var noOwned, noUnit []contextfabric.SubjectRef
		var noEffort []teamZeroEffort
		var noUnitCause map[string]emptyCause
		var noLinked []teamNoLinkedWork
		var linksUnwindowed bool
		if p.teamFromOps {
			// CHAOS-12690 I2: the number is the ops team answer; a team with no
			// answer is named by its closed reason, not by the SQL causes.
			rejected, withheld := p.readTeamMixFromOps(ctx, principal, teamSubjects, &facts, timeBound)
			teamRejected = rejected
			opsMixWithheldSubjects = append(opsMixWithheldSubjects, withheld...)
			if p.sankey {
				if flowErr := p.attachTeamRepositoryFlow(ctx, orgID, teamSubjects, facts, timeBound); flowErr != nil {
					return contextfabric.FactProviderResult{}, readFailure("query team repository flow", flowErr)
				}
			}
		} else {
			var scanErr error
			teamRejected, unavailable, noOwned, noUnit, noEffort, noUnitCause, noLinked, linksUnwindowed, scanErr = p.readTeamThemeMix(ctx, orgID, teamSubjects, &facts, timeBound)
			if scanErr != nil {
				return contextfabric.FactProviderResult{}, readFailure("query team theme mix", scanErr)
			}
		}
		rejectedCount += teamRejected
		teamLinksUnwindowed = linksUnwindowed
		teamsOwningNothing, teamsNoUnit, teamsZeroEffort, teamsNoUnitCause, teamsNoLinked = noOwned, noUnit, noEffort, noUnitCause, noLinked
		teamsRequested = len(teamSubjects) - teamRejected
		if unavailable > 0 {
			watermark, watermarkErr := p.readInvestmentWatermark(ctx, orgID)
			if watermarkErr != nil {
				return contextfabric.FactProviderResult{}, readFailure("query investment watermark", watermarkErr)
			}
			mixUnavailable = investmentMixUnavailableReason(unavailable, len(noOwned), noEffort, noLinked, len(teamSubjects)-teamRejected, watermark, causeCounts(noUnit, noUnitCause))
		}
	}

	if projectSubjects := subjectsOfKind(query.Subjects, contextfabric.SubjectProject); len(projectSubjects) > 0 {
		// A project's investment is ONLY the canonical theme mix (work_unit_investments,
		// the Jev categorization; CHAOS-9195, D5932). The legacy per-team
		// (investment_area, project_stream, day) rows of investment_metrics_daily (the
		// deprecated rule classifier's keys) are no longer read for a project, as they
		// have not been for a team since CHAOS-6559. The shape rejection of the subjects
		// is counted here, once.
		_, _, projectRejected := v2Index(projectSubjects, identity.KindProject)
		rejectedCount += projectRejected
		// unusableRollup carries the unit population of a roll-up that had
		// units but no positive effort, so a native mix that replaces it can
		// still disclose that population.
		unusableRollup := map[string]int64{}
		themeRowCount, themeCutAfter, themeScanErr := p.readProjectThemeMix(ctx, orgID, projectSubjects, &facts, timeBound, unusableRollup)
		if themeScanErr != nil {
			return contextfabric.FactProviderResult{}, mixReadFailure("query project theme mix", themeScanErr)
		}
		truncated = truncated || themeRowCount > maxProjectPopulationRows
		// The project's OWN attribution replaces the roll-up's shares for a
		// project that has any, and leaves the roll-up in place for one that
		// has none. It reads after the roll-up so it can merge onto the same
		// fact and move the roll-up's population beside it.
		nativeRowCount, nativeCutAfter, nativeScanErr := p.readProjectNativeThemeMix(ctx, orgID, projectSubjects, &facts, timeBound, unusableRollup)
		if nativeScanErr != nil {
			return contextfabric.FactProviderResult{}, mixReadFailure("query project native theme mix", nativeScanErr)
		}
		truncated = truncated || nativeRowCount > maxProjectPopulationRows
		// Missing is not healthy: a project with no canonical mix serves no
		// fact, and says so by a NAMED reason instead of a silent absence.
		// A project the cap cut off the end of a read is not a project with
		// no mix: it was never evaluated.
		projectsNoMix, projectsMixCut = splitProjectsCutByRowCap(projectSubjects, facts, themeCutAfter, nativeCutAfter)
	}

	if repoSubjects := subjectsOfKind(query.Subjects, contextfabric.SubjectRepository); len(repoSubjects) > 0 {
		if p.repositoryFromOps {
			rejected, withheld := p.readRepositoryMixFromOps(ctx, principal, repoSubjects, &facts, timeBound)
			rejectedCount += rejected
			opsMixWithheldSubjects = withheld
		} else {
			rejected, scanErr := p.readRepositoryThemeMix(ctx, orgID, repoSubjects, &facts, timeBound)
			if scanErr != nil {
				return contextfabric.FactProviderResult{}, readFailure("query repository theme mix", scanErr)
			}
			rejectedCount += rejected
		}
	}

	// CHAOS-12554: the sunburst's table, on the read's one team or repository
	// mix fact, before the organization and unit facts join the list.
	var subcategoryWithheldSubjects []subcategoryWithheld
	if p.subcategoryBreakdown {
		subcategoryWithheldSubjects = p.attachSubcategoryBreakdown(ctx, principal, orgID, query.Subjects, facts, timeBound)
	}

	orgUnattributedOnly := false
	if orgSubjects := subjectsOfKind(query.Subjects, contextfabric.SubjectOrganization); len(orgSubjects) > 0 {
		rejected, unattributedOnly, scanErr := p.readOrganizationThemeMix(ctx, orgID, orgSubjects, &facts, timeBound)
		if scanErr != nil {
			return contextfabric.FactProviderResult{}, readFailure("query organization theme mix", scanErr)
		}
		rejectedCount += rejected
		orgUnattributedOnly = unattributedOnly
	}

	var cutSubjects []contextfabric.SubjectRef
	if unitsRequest, wanted := contextfabric.InvestmentUnitsFrom(ctx); wanted {
		ownOrganization, _ := organizationSubjectsOfCaller(query.Subjects, orgID)
		for _, subject := range query.Subjects {
			prefix := teamPrefix
			if subject.Kind == contextfabric.SubjectOrganization {
				// Only the caller's own organization, one listing, and never for
				// a restricted grant: a unit is an evidence row, and it can name
				// a repository outside the grant. The organization fact itself
				// goes to every caller (the lead's ruling on CHAOS-12585).
				if len(ownOrganization) == 0 || subject.CanonicalID != ownOrganization[0].CanonicalID || sourceHealthRestricted(principal) {
					continue
				}
				unitFacts, more, unitErr := p.readInvestmentUnits(ctx, orgID, subject, orgID, unitsRequest, timeBound)
				if unitErr != nil {
					return contextfabric.FactProviderResult{}, readFailure("query investment units", unitErr)
				}
				facts = append(facts, unitFacts...)
				if more {
					cutSubjects = append(cutSubjects, subject)
				}
				continue
			}
			if subject.Kind == contextfabric.SubjectRepository {
				prefix = repositoryPrefix
			} else if subject.Kind != contextfabric.SubjectTeam {
				continue
			}
			raw := strings.TrimPrefix(subject.CanonicalID, prefix)
			if raw == "" || raw == subject.CanonicalID || !bindingSafeKey(raw) {
				continue
			}
			unitFacts, more, unitErr := p.readInvestmentUnits(ctx, orgID, subject, raw, unitsRequest, timeBound)
			if unitErr != nil {
				return contextfabric.FactProviderResult{}, readFailure("query investment units", unitErr)
			}
			facts = append(facts, unitFacts...)
			if more {
				cutSubjects = append(cutSubjects, subject)
			}
		}
	}

	state, retentionReason := timeBound.retentionState(len(facts))
	// CHAOS-4521b: this source has no project dimension, so an all-project
	// read that came back empty says something more specific than "no rows".
	retentionReason = explainTeamScopedProjectAbsence(timeBound, state, retentionReason, query.Subjects)
	if omittedUnrepresentableCount > 0 && retentionReason == "" {
		retentionReason = unrepresentableValueReason
	}
	result = contextfabric.FactProviderResult{Facts: facts, State: state, Reason: retentionReason, Version: QueryVersionFor(p.repositoryFromOps, p.teamFromOps), Grain: timeBound.effectiveGrain(grainDaily), Truncated: truncated || omittedUnrepresentableCount > 0, OmittedCount: omittedUnrepresentableCount}
	applyTeamsOwningNothing(&result, query.Subjects, teamsRequested, teamsOwningNothing)
	discloseProjectRollups(&result)
	projectCauses := applyTeamsOwningProjectsOnly(ctx, p.facts.client, orgID, &result, query.Subjects, teamsRequested, timeBound)
	mixUnavailable = investmentMixNoOwnedCauses(mixUnavailable, len(teamsOwningNothing), projectCauses)
	if mixUnavailable != "" {
		addRequestNote(&result, mixUnavailable)
		for _, subject := range teamsNoUnit {
			cause := teamsNoUnitCause[strings.TrimPrefix(subject.CanonicalID, teamPrefix)]
			addSubjectReasons(&result, []contextfabric.SubjectRef{subject}, cause.reason())
		}
		for _, n := range teamsNoLinked {
			addSubjectReasons(&result, []contextfabric.SubjectRef{n.subject}, investmentTeamPRsWithoutLinkedWorkOwnReason(n.pullRequests))
		}
		for _, z := range teamsZeroEffort {
			addSubjectReasons(&result, []contextfabric.SubjectRef{z.subject}, investmentTeamEffortNotMeasurableOwnReason(z.units))
		}
	}
	if len(projectsNoMix) > 0 {
		addRequestNote(&result, investmentProjectNoCanonicalMixReason(len(projectsNoMix), len(subjectsOfKind(query.Subjects, contextfabric.SubjectProject))-rejectedProjectCount(query.Subjects)))
		addSubjectReasons(&result, projectsNoMix, investmentProjectNoCanonicalMixOwnReason)
	}
	if len(projectsMixCut) > 0 {
		addRequestNote(&result, investmentProjectMixCutReason(len(projectsMixCut), len(subjectsOfKind(query.Subjects, contextfabric.SubjectProject))-rejectedProjectCount(query.Subjects)))
		addSubjectReasons(&result, projectsMixCut, investmentProjectMixCutOwnReason)
	}
	if timeBound.active && !timeBound.currentAxis && !p.teamFromOps {
		addScopedReason(&result, query.Subjects, subjectsOfKind(query.Subjects, contextfabric.SubjectTeam), investmentOwnershipAsSynced)
	}
	if defaultWindow {
		addRequestNote(&result, investmentDefaultWindowReason)
	}
	if teamLinksUnwindowed {
		addScopedReason(&result, query.Subjects, subjectsOfKind(query.Subjects, contextfabric.SubjectTeam), teamProjectLinksUnwindowedReason)
	}
	// Every requested subject is checked, with or without a fact: a window
	// with no overlapping unit serves no fact and must still say the window
	// starts before the stored history.
	for _, subject := range query.Subjects {
		if reason := span.reasonFor(subject.CanonicalID, projectSpanKey(subject), subject.Kind == contextfabric.SubjectProject, timeBound); reason != "" {
			addScopedReason(&result, query.Subjects, []contextfabric.SubjectRef{subject}, reason)
		}
		if reason := span.uncategorizedReasonFor(subject); reason != "" {
			addScopedReason(&result, query.Subjects, []contextfabric.SubjectRef{subject}, reason)
		}
	}
	orgSubjects := subjectsOfKind(query.Subjects, contextfabric.SubjectOrganization)
	if orgUnattributedOnly {
		addScopedReason(&result, query.Subjects, orgSubjects, investmentOrgUnattributedOnlyReason)
	}
	if len(cutSubjects) > 0 {
		result.Truncated = true
		addScopedReason(&result, query.Subjects, cutSubjects, unitFactReasonCut)
	}
	for _, withheld := range opsMixWithheldSubjects {
		addScopedReason(&result, query.Subjects, []contextfabric.SubjectRef{withheld.subject}, withheld.coverageReason())
	}
	// Missing is not zero: a withheld subcategory table is a coverage reason.
	for _, withheld := range subcategoryWithheldSubjects {
		addScopedReason(&result, query.Subjects, []contextfabric.SubjectRef{withheld.subject}, withheld.coverageReason())
	}
	return result, nil
}

// canonicalInvestmentThemes is the fixed 5-theme taxonomy
// (ops/src/dev_health_ops/investment_taxonomy.py's THEMES; AGENTS.md: "no
// synonyms/overrides") in a stable iteration order, so readTeamThemeMix's
// normalization is deterministic regardless of map iteration order.
var canonicalInvestmentThemes = [...]string{
	contextfabric.ThemeFeatureDelivery, contextfabric.ThemeOperational,
	contextfabric.ThemeMaintenance, contextfabric.ThemeQuality, contextfabric.ThemeRisk,
}

// readTeamThemeMix reads the CANONICAL investment theme/subcategory
// distribution (CHAOS-4398 §0: work_unit_investments) for the given team
// subjects -- NEVER investment_metrics_daily, the deprecated legacy rule set.
// A team's mix is the sum of the mixes of the repositories the team owns
// (CHAOS-6559, chris ruling 2026-09-24; see investment_repo_mix.go).
//
// Each team with a mix gets ONE standalone FactInvestment fact carrying the
// theme_*/prior_theme_*/theme_quality_bugfix scalars and the theme_breakdown
// table. It is never merged onto another fact: a team's window mix is not an
// attribute of any single day row, and a mix riding on a per-day fact was read
// by the model as that day's attribute and reported as "no shares".
// internal/contextfabric/cohort_ranking.go's investmentMixSignal finds the
// fact by field PRESENCE (theme_feature_delivery), never by position.
//
// timeBound.neutral() bounds the CURRENT window read. When timeBound also
// carries an explicit start (never inferred -- CHAOS-4040: a window this
// producer invented on its own would be exactly the "commit under an
// inferred window" the ticket forbids), the same statement also reads the
// prior comparable window [start-duration, start) for RankCohort's mix-shift
// sub-signal. A team with no prior-window data gets NO prior_theme_* fields
// at all -- omitted, never zero-filled.
//
// A team with zero current-window weighted effort (no owned repository, or
// owned repositories with no persisted work) gets NO fact: a fabricated 0.0
// share across all five themes would read as "we know this team's mix is
// exactly nothing" rather than "we have no mix to report". Such teams are
// counted in unavailable so the caller can say so; shapeRejected counts
// subjects whose id did not have the team shape (CHAOS-5026).
func (p *InvestmentProvider) readTeamThemeMix(ctx context.Context, orgID string, subjects []contextfabric.SubjectRef, facts *[]contextfabric.CanonicalFact, timeBound factTimeBound) (shapeRejected, unavailable int, noOwned, noUnit []contextfabric.SubjectRef, noEffort []teamZeroEffort, noUnitCause map[string]emptyCause, noLinked []teamNoLinkedWork, linksUnwindowed bool, err error) {
	ids, bySubject, shapeRejected := subjectIndex(subjects, teamPrefix)
	if len(ids) == 0 {
		return shapeRejected, 0, nil, nil, nil, nil, nil, false, nil
	}
	// One linked set per (teams, window) for the whole read: the team linked
	// mix and repository_theme_breakdown share it (CHAOS-12580).
	ctx = withLinkedSetMemo(ctx)
	// CHAOS-6559 (chris ruling 2026-09-24): a team's mix is the SUM of the
	// mixes of the repositories the team OWNS (team_repo_ownership), each
	// repository's mix being the PR-ref-share partition of persisted work
	// unit distributions (investment_repo_mix.go). Never a member vote and
	// never a work-item majority vote.
	var priorBound *factTimeBound
	if timeBound.active && timeBound.hasStart && !timeBound.currentAxis {
		duration := timeBound.end.Sub(timeBound.start)
		priorBound = &factTimeBound{active: true, hasStart: true, start: timeBound.start.Add(-duration), end: timeBound.start}
	}
	current, prior, owned, ownedUnits, linked, projectTeams, ownedRepoMix, err := p.teamOwnedRepoMix(ctx, orgID, ids, timeBound, priorBound)
	if err != nil {
		return shapeRejected, 0, nil, nil, nil, nil, nil, false, err
	}
	// A team also reaches repositories through its owned projects' linked
	// pull requests: those count only their linked pull requests (linked), and
	// a team that reaches any is not a team that "owns no repository".
	ownedRepos := make(map[string][]teamOwnedRepo, len(owned))
	for teamID, keys := range owned {
		for _, key := range keys {
			ownedRepos[teamID] = append(ownedRepos[teamID], teamOwnedRepo{key: key})
		}
	}
	var reachedOnly map[string][]teamReachedRepo
	if len(projectTeams) > 0 {
		reachedRepos, reachErr := teamProjectReachedRepositories(ctx, p.facts.client, orgID, projectTeams, timeBound)
		if reachErr != nil {
			return shapeRejected, 0, nil, nil, nil, nil, nil, false, reachErr
		}
		reachedOnly = reachedOnlyRepositories(reachedRepos, ownedRepos)
	}

	teamIDs := make([]string, 0, len(ids))
	for _, teamID := range ids {
		if _, ok := bySubject[teamID]; ok {
			teamIDs = append(teamIDs, teamID)
		}
	}
	sort.Strings(teamIDs)
	gatedOnly := map[string]emptyCause{}
	for _, teamID := range teamIDs {
		subject := bySubject[teamID]
		m, ok := current[teamID]
		if !ok || m.total() <= 0 {
			unavailable++
			if ok && len(m.unitSet) == 0 && len(m.gatedUnitSet) > 0 {
				noUnit = append(noUnit, subject)
				gatedOnly[teamID] = emptyCause{token: investmentUnitsUncategorized, gated: uint64(len(m.gatedUnitSet))}
				continue
			}
			if len(owned[teamID]) == 0 && len(reachedOnly[teamID]) == 0 {
				noOwned = append(noOwned, subject)
			} else if units := ownedUnits[teamID]; units > 0 {
				noEffort = append(noEffort, teamZeroEffort{subject: subject, units: units})
			} else {
				noUnit = append(noUnit, subject)
			}
			continue
		}
		currentTotal := m.total()
		fields := make(map[string]contextfabric.FactValue, 2*len(canonicalInvestmentThemes)+5)
		for _, theme := range canonicalInvestmentThemes {
			fields[contextfabric.FactFieldTheme(theme)] = contextfabric.NumberFactValue(roundMixEffort(m.theme[theme] / currentTotal))
		}
		fields[contextfabric.FactFieldThemeQualityBugfix] = contextfabric.NumberFactValue(roundMixEffort(m.bugfix / currentTotal))
		fields["theme_breakdown"] = themeBreakdownTable(m, timeBound.effectiveGrain(grainDaily))
		// CHAOS-12580: the same effort split by repository, for one team.
		if teamRollupTablesIncluded(len(ids)) {
			table, ok, breakdownErr := p.teamRepositoryThemeBreakdown(ctx, orgID, teamID, owned[teamID], ownedRepoMix, slices.Contains(projectTeams, teamID), m.theme, timeBound)
			if breakdownErr != nil {
				return shapeRejected, 0, nil, nil, nil, nil, nil, false, breakdownErr
			}
			if ok {
				fields[contractsv1.ContextFabricRenderRepositoryFlowTableField] = table
			}
		}
		units, sized := m.sizingUnits()
		investmentSizingFields(fields, currentTotal, units, sized)
		investmentUncategorizedFields(fields, units, m.uncategorizedUnits())
		recordInvestmentUncategorized(ctx, subject, units, m.uncategorizedUnits(), false)
		fields["owned_repository_count"] = contextfabric.IntegerFactValue(m.repos)
		fields["mix_source"] = contextfabric.StringFactValue(repoMixSource)
		fields["attribution_basis"] = contextfabric.StringFactValue(repoMixBasis + "_over_team_repo_ownership")
		if l, ok := linked[teamID]; ok && l.total() > 0 {
			fields["attribution_basis"] = contextfabric.StringFactValue(repoMixBasis + "_over_team_repo_ownership_and_project_links")
			fields["project_reached_repository_count"] = contextfabric.IntegerFactValue(int64(len(reachedOnly[teamID])))
			if timeBound.active && !timeBound.currentAxis {
				linksUnwindowed = true
			}
			if teamRollupTablesIncluded(len(ids)) {
				if table, omitted, ok := projectReachedRepositoriesFactValue(reachedOnly[teamID]); ok {
					fields["project_reached_repositories"] = table
					if omitted > 0 {
						fields["project_reached_repositories_omitted_count"] = contextfabric.IntegerFactValue(int64(omitted))
					}
				}
			}
			weakest := int64(0)
			for _, repo := range reachedOnly[teamID] {
				if weakest == 0 || repo.linkRank < weakest {
					weakest = repo.linkRank
				}
			}
			if tier := blockerLinkTierName(weakest); tier != "" {
				fields["repository_link_basis"] = contextfabric.StringFactValue(tier)
			}
		}

		if priorMix, ok := prior[teamID]; ok && priorMix.total() > 0 {
			priorTotal := priorMix.total()
			for _, theme := range canonicalInvestmentThemes {
				fields[contextfabric.FactFieldPriorTheme(theme)] = contextfabric.NumberFactValue(roundMixEffort(priorMix.theme[theme] / priorTotal))
			}
		}
		*facts = append(*facts, contextfabric.CanonicalFact{
			Kind: contextfabric.FactInvestment, Subject: subject, Fields: fields,
			EvidenceRefIDs: []string{evidenceRefID(contractsv1.ContextFabricEvidenceEntityTeam, teamID)},
		})
	}
	if len(noUnit)+len(noEffort) > 0 {
		unitOwned := make(map[string][]string, len(noUnit)+len(noEffort))
		for _, subject := range noUnit {
			id := strings.TrimPrefix(subject.CanonicalID, teamPrefix)
			if _, gated := gatedOnly[id]; !gated {
				unitOwned[id] = owned[id]
			}
		}
		for _, z := range noEffort {
			id := strings.TrimPrefix(z.subject.CanonicalID, teamPrefix)
			unitOwned[id] = owned[id]
		}
		causes, causeErr := p.teamEmptyCauses(ctx, orgID, unitOwned, timeBound)
		if causeErr != nil {
			return shapeRejected, 0, nil, nil, nil, nil, nil, false, causeErr
		}
		// A named cause (outside the run, or positive-effort units dropped) outranks the zero-effort bucket.
		keptEffort := noEffort[:0:0]
		for _, z := range noEffort {
			if causes[strings.TrimPrefix(z.subject.CanonicalID, teamPrefix)].token != "" {
				noUnit = append(noUnit, z.subject)
				continue
			}
			keptEffort = append(keptEffort, z)
		}
		noEffort = keptEffort
		if causes == nil {
			causes = make(map[string]emptyCause, len(gatedOnly))
		}
		for id, cause := range gatedOnly {
			causes[id] = cause
		}
		noUnitCause = causes
	}
	if len(noUnit) > 0 {
		// A team that already carries a more specific cause token is never read
		// or moved here: the order of the empty-reason tokens holds.
		caused := make(map[string]bool, len(noUnitCause))
		for teamID, cause := range noUnitCause {
			if cause.token != "" {
				caused[teamID] = true
			}
		}
		noUnit, noLinked, err = p.splitTeamsWithoutLinkedWork(ctx, orgID, noUnit, caused, bySubject, owned, reachedOnly, timeBound)
		if err != nil {
			return shapeRejected, 0, nil, nil, nil, nil, nil, false, err
		}
	}
	return shapeRejected, unavailable, noOwned, noUnit, noEffort, noUnitCause, noLinked, linksUnwindowed, nil
}

// investmentWatermarkStatement reads the newest computed_at of the org's
// persisted work unit distributions: how fresh the data behind a mix is.
const investmentWatermarkStatement = `SELECT toString(max(computed_at)), count() FROM work_unit_investments WHERE org_id = {org_id:String}`

// readInvestmentWatermark returns the newest computed_at of the org's
// work_unit_investments, or "" when the table holds no row for the org.
func (p *InvestmentProvider) readInvestmentWatermark(ctx context.Context, orgID string) (string, error) {
	watermark := ""
	err := readers.QueryOrgScopedNamed(ctx, p.facts.client, "ReadInvestmentWatermark", withRowLimit(investmentWatermarkStatement), orgID, []string{}, func(row contextpacket.ClickHouseRowScanner) error {
		var maxComputedAt string
		var rows uint64
		if err := row.Scan(&maxComputedAt, &rows); err != nil {
			return err
		}
		if rows > 0 {
			watermark = maxComputedAt
		}
		return nil
	})
	return watermark, fixedScopeRead(err)
}

// Closed reason set of an empty team window.
const (
	investmentTeamNoOwnedRepository   = "investment_team_no_owned_repository"
	investmentTeamNoUnitInWindow      = "investment_team_no_unit_in_window"
	investmentTeamEffortNotMeasurable = "investment_team_effort_not_measurable"
	investmentTeamNoUnitReason        = "the team owns repositories, and none of them has persisted work unit effort in the requested window"
	investmentOwnershipAsSynced       = "investment_ownership_as_synced: team ownership is read from the synced ownership assertions (not historical); a past window includes every assertion not ended before the window start"
)

// investmentProjectNoCanonicalMix is the closed reason token of a project that has no
// canonical theme mix in the requested window (CHAOS-9195): no owning-team roll-up and no
// native attribution carries positive effort. It is not a zero mix and not a healthy project.
const investmentProjectNoCanonicalMix = "investment_project_no_canonical_mix"

const investmentProjectNoCanonicalMixOwnReason = investmentProjectNoCanonicalMix + ": no canonical theme mix (work_unit_investments) for the project in the requested window"

func investmentProjectNoCanonicalMixReason(noMix, requested int) string {
	return fmt.Sprintf("%s for %d of %d requested projects: no canonical theme mix (work_unit_investments) for the project in the requested window; the deprecated per-team investment_area breakdown is not served", investmentProjectNoCanonicalMix, noMix, requested)
}

// investmentProjectMixCut is the closed reason token of a project the row cap
// cut off the end of a project mix read: the project was not evaluated, which
// is not the same as having no mix.
const investmentProjectMixCut = "investment_project_mix_cut_by_row_cap"

const investmentProjectMixCutOwnReason = investmentProjectMixCut + ": the project theme mix read reached its row cap before this project; the project was not fully evaluated (a native mix may exist beyond the cap, and any mix served for it is the owning-team roll-up), and that is not a finding that it has no mix"

func investmentProjectMixCutReason(cut, requested int) string {
	return fmt.Sprintf("%s for %d of %d requested projects: the project theme mix read reached its row cap of %d before these projects; they were not fully evaluated (a native mix may exist beyond the cap, and any mix served for them is the owning-team roll-up), and that is not a finding that they have no mix", investmentProjectMixCut, cut, requested, maxProjectPopulationRows)
}

// splitProjectsCutByRowCap separates the projects a capped read never reached
// from the rest. A read returns its projects in key order and serves up to a
// cap of them, so a project whose key sorts after the last served key of a cut
// read was not reached by it. A project with no fact that a cut read did not
// reach was never evaluated. A project served from the owning-team roll-up
// whose native read was cut before it may also have a native mix, which would
// replace the roll-up, so it is cut as well. A fact that carries no mix (only a
// count) hides a roll-up the same way, so either cut reaches it.
func splitProjectsCutByRowCap(subjects []contextfabric.SubjectRef, facts []contextfabric.CanonicalFact, rollupCutAfter, nativeCutAfter string) (noMix, cut []contextfabric.SubjectRef) {
	served := map[string]string{}
	for _, f := range facts {
		if f.Kind != contextfabric.FactInvestment {
			continue
		}
		source := ""
		if value, ok := f.Fields[contextfabric.FactFieldInvestmentMixSource]; ok && value.String != nil {
			source = *value.String
		}
		served[contextfabric.FactSubjectKey(f.Subject)] = source
	}
	for _, subject := range subjects {
		key := projectSpanKey(subject)
		if key == "" {
			continue
		}
		source, hasFact := served[contextfabric.FactSubjectKey(subject)]
		nativeUnreached := nativeCutAfter != "" && key > nativeCutAfter
		rollupUnreached := rollupCutAfter != "" && key > rollupCutAfter
		switch {
		case hasFact && source == contextfabric.InvestmentMixSourceProjectNative:
		case hasFact && source == contextfabric.InvestmentMixSourceOwningTeamRollup && nativeUnreached:
			cut = append(cut, subject)
		case hasFact && source != contextfabric.InvestmentMixSourceOwningTeamRollup && (nativeUnreached || rollupUnreached):
			cut = append(cut, subject)
		case !hasFact && (nativeUnreached || rollupUnreached):
			cut = append(cut, subject)
		case !hasFact:
			noMix = append(noMix, subject)
		}
	}
	return noMix, cut
}

// rejectedProjectCount: project subjects whose id has no project v2 shape.
func rejectedProjectCount(subjects []contextfabric.SubjectRef) int {
	n := 0
	for _, subject := range subjects {
		if subject.Kind == contextfabric.SubjectProject && projectSpanKey(subject) == "" {
			n++
		}
	}
	return n
}

// causeCounts counts the teams per named cause; a team with no cause stays in
// the generic no-unit-in-window count.
func causeCounts(teams []contextfabric.SubjectRef, cause map[string]emptyCause) map[string]int {
	counts := map[string]int{}
	for _, subject := range teams {
		if token := cause[strings.TrimPrefix(subject.CanonicalID, teamPrefix)].token; token != "" {
			counts[token]++
		}
	}
	return counts
}

// teamZeroEffort is a team whose owned repositories hold work units in the
// window, all with no theme weights.
type teamZeroEffort struct {
	subject contextfabric.SubjectRef
	units   int64
}

// investmentTeamEffortNotMeasurableOwnReason is the per-team reason of a team
// whose units all lack theme weights. A unit weighs 1 whatever its persisted
// effort, so the cause is the empty theme distribution, not zero effort. The
// token keeps its name.
func investmentTeamEffortNotMeasurableOwnReason(units int64) string {
	return fmt.Sprintf("%s: %d work unit(s) attributed to the team's owned repositories in the requested window, all with no theme weights (every unit weighs 1, but no unit carries a positive theme share); no mix is served", investmentTeamEffortNotMeasurable, units)
}

// investmentMixNoOwnedCauses splits the "no owned repository" clause of the mix
// disclosure by cause once the project read has run: a team that owns projects
// owns work whose linked pull requests reach no repository, and a team whose
// project check did not run is unknown; only the remainder owns nothing.
func investmentMixNoOwnedCauses(reason string, noOwned int, causes teamProjectCauses) string {
	if reason == "" || noOwned == 0 {
		return reason
	}
	old := fmt.Sprintf("; %s for %d: the team owns no repository", investmentTeamNoOwnedRepository, noOwned)
	var parts []string
	if none := noOwned - causes.owning - causes.unchecked; none > 0 {
		parts = append(parts, fmt.Sprintf("; %s for %d: the team owns no repository", investmentTeamNoOwnedRepository, none))
	}
	if causes.owning > 0 {
		parts = append(parts, fmt.Sprintf("; %s for %d: the team owns projects whose linked pull requests reach no repository", investmentTeamNoOwnedRepository, causes.owning))
	}
	if causes.unchecked > 0 {
		parts = append(parts, fmt.Sprintf("; %s for %d: the project-link check could not run, so ownership through projects is unknown", investmentTeamNoOwnedRepository, causes.unchecked))
	}
	return strings.Replace(reason, old, strings.Join(parts, ""), 1)
}

// investmentMixUnavailableReason is the disclosure for teams that have no
// canonical mix: unknown is not healthy and is not a zero mix (North Star
// check 12), and the watermark says how fresh the data that was searched is.
func investmentMixUnavailableReason(unavailable, noOwned int, noEffort []teamZeroEffort, noLinked []teamNoLinkedWork, requested int, watermark string, caused map[string]int) string {
	reason := fmt.Sprintf("investment mix unavailable for %d of %d requested teams", unavailable, requested)
	if noOwned > 0 {
		reason += fmt.Sprintf("; %s for %d: the team owns no repository", investmentTeamNoOwnedRepository, noOwned)
	}
	if len(noEffort) > 0 {
		units := int64(0)
		for _, z := range noEffort {
			units += z.units
		}
		reason += fmt.Sprintf("; %s for %d: the team's owned repositories hold %d work unit(s) in the requested window, all with no theme weights (every unit weighs 1, but no unit carries a positive theme share)", investmentTeamEffortNotMeasurable, len(noEffort), units)
	}
	causedTotal := 0
	for _, token := range []string{investmentUnitsUncategorized, investmentTeamUnitsOutsideRun, investmentTeamUnitsUnattrib} {
		if n := caused[token]; n > 0 {
			causedTotal += n
			reason += fmt.Sprintf("; %s for %d: %s", token, n, emptyCause{token: token}.summary())
		}
	}
	if len(noLinked) > 0 {
		prs := int64(0)
		for _, n := range noLinked {
			prs += n.pullRequests
		}
		reason += fmt.Sprintf("; %s for %d: %d pull request(s) counted per team (one in a repository two of these teams share counts for each) in the teams' repositories in the requested window; %s", investmentTeamPRsWithoutLinkedWork, len(noLinked), prs, investmentTeamPRsWithoutLinkedWorkRule)
	}
	if noUnit := unavailable - noOwned - len(noEffort) - len(noLinked) - causedTotal; noUnit > 0 {
		reason += fmt.Sprintf("; %s for %d: no repository the team owns and no pull request linked to its owned projects has persisted work unit effort in the requested window", investmentTeamNoUnitInWindow, noUnit)
	}
	if watermark == "" {
		return reason + "; work_unit_investments holds no rows for this organization"
	}
	return reason + "; work_unit_investments last computed at " + watermark
}

// evidenceVoteAttributedPredicate is the ONE "does this evidence-vote row
// carry a real team attribution" check for a nullable/empty-able join key --
// a LEFT JOIN miss against wita leaves t.team_id NULL, and this expression
// must stay NULL (not fall back to a concrete value) for that row, or an
// unmatched row reads as attributed. nullIf(t.team_id, ”) alone has this
// property: NULL stays NULL, an empty-string team_id also collapses to
// NULL, and only a real, non-empty team_id survives to compare NOT NULL.
// readers.ReadTeamThemeMix's own analogous count expression has this same
// no-fallback shape; this is the one definition for this producer's
// evidence vote, so a second call site reuses it rather than re-deriving
// an equivalent-looking expression that quietly adds a fallback and stops
// discriminating.
const evidenceVoteAttributedPredicate = "nullIf(t.team_id, '') IS NOT NULL"

// ambiguousEvidenceItemSQL marks a primary attribution row of an evidence
// vote's wita whose work_item_id is held under more than one repository by
// more than one team. An evidence ref carries no repository, so such an id
// cannot say which item it means and gives no vote (fail closed). The same
// team under two repositories still votes once; several primary teams on one
// repository's item keep the vote's tie-break. It is a window over the rows
// wita already reads (WINDOW item AS (PARTITION BY work_item_id)), so it
// adds no table read.
const ambiguousEvidenceItemSQL = "min(repo_id) OVER item != max(repo_id) OVER item AND ifNull(min(nullIf(team_id, '')) OVER item != max(nullIf(team_id, '')) OVER item, 0)"

// workUnitEndStampPredicate is the one window rule of every work-unit read of
// Investment: a unit belongs to the window [start, end) that holds its end
// stamp (toColumn, the unit's last-evidence instant), whole, in exactly one
// window, so adjacent windows add up to the whole period. A unit that spans a
// window boundary counts in the window it ends in, never in both. This is ops'
// analytics.InvestmentWindowClause. An inactive bound (the current axis)
// applies no predicate.
func workUnitEndStampPredicate(b factTimeBound, toColumn string) string {
	if !b.active {
		return ""
	}
	predicate := " AND " + toColumn + " < {" + boundEndParam + ":DateTime64(6,'UTC')}"
	if b.hasStart {
		predicate += " AND " + toColumn + " >= {" + boundStartParam + ":DateTime64(6,'UTC')}"
	}
	return predicate
}

// rangeOverlapPredicate includes a row whose own [fromColumn, toColumn] range
// overlaps the requested [start, end). It is for rows that are not work units
// (a pull request's open-to-close life); work units use
// workUnitEndStampPredicate. An inactive bound applies no predicate.
func rangeOverlapPredicate(b factTimeBound, fromColumn, toColumn string) string {
	if !b.active {
		return ""
	}
	predicate := " AND " + fromColumn + " < {" + boundEndParam + ":DateTime64(6,'UTC')}"
	if b.hasStart {
		predicate += " AND " + toColumn + " >= {" + boundStartParam + ":DateTime64(6,'UTC')}"
	}
	return predicate
}

// readProjectThemeMix rolls FactInvestment's canonical theme_*/
// theme_quality_bugfix fields up for a PROJECT (CHAOS-5930): the top-level
// scalar cohort_ranking.go's investmentMixSignal reads
// (theme_feature_delivery, subject-kind-blind) off ANY FactInvestment fact,
// promoted here for project subjects.
//
// Population/join: a team-weighted roll-up via the project's owning teams'
// repositories, into work_unit_investments -- projects ->
// team_project_ownership (the project's owning teams,
// deduplicated the same way readProjectHealth/readProjectInvestment already
// dedupe a team owning a project through more than one ownership `source`
// row) -> team_repo_ownership (those teams' owned repos, deduplicated per
// (project, repo) so a repo owned through more than one source, or by more
// than one of the project's owning teams, is never counted twice) ->
// work_unit_investments, joined DIRECTLY on its own repo_id column.
//
// This is deliberately NOT readTeamThemeMix's join. That reader resolves a
// work unit's structural_evidence_json (issue/PR refs) to a repo and then
// to ONE team via work_item_team_attributions' majority vote, because it
// must decide which single team a work unit belongs to. A project's
// roll-up asks a narrower, repo-membership question instead -- "is this
// work unit's own repo one this project's owning teams own" -- answerable
// directly off work_unit_investments.repo_id (declared in devhealthschema's
// read set; live-schema verified against the trial ClickHouse,
// acr-trial-data/dh_0906), without parsing structural_evidence_json or the
// team-attribution vote at all. A work unit whose repo_id IS NULL is
// invisible to this roll-up -- disclosed by omission (work_unit_count
// counts only what was reachable), never fabricated into a share.
//
// One row per (project, work_unit_id) by construction: a work unit carries
// exactly one repo_id, and project_repo below is already deduplicated to
// one row per (project, repo), so the join cannot fan a work unit out more
// than once for the same project. A repo (or team) belonging to more than
// one project legitimately contributes to EACH project's own roll-up -- a
// shared repo or team is a coverage filter, never a weight -- and a work
// unit is never double-attributed WITHIN one project's own total.
//
// A project with zero attributed work units, or whose attributed work
// units sum to zero effort across the five canonical themes, gets NO theme
// fields at all (never a fabricated 0.0 share) -- the same
// degrade-not-fabricate rule readTeamThemeMix's own doc comment states for
// the team subject.
//
// Fields MERGE onto the project's existing FactInvestment fact
// (readProjectInvestment's team_breakdown fact, appended BEFORE this call in
// ReadFacts) when one exists. That fact is ONE per project and carries only
// the Rows-shaped team_breakdown table (which the model-facing projection
// drops) plus rollup_basis/team_count scalars, so the merged fact stays the
// project's single investment fact and the theme scalars are model-visible
// on it. A project with no such fact still gets a standalone one. (A team is
// different: it never merges, see readTeamThemeMix.)
//
// The statement returns at most ONE row per requested project (every
// aggregate collapses to project_key), probed at maxFactRowsProbe
// (withRowProbeLimit) rather than a plain LIMIT, so a project population
// sitting exactly at the served cap is distinguishable from one that
// overflowed it -- the same discipline workItemProjectCompletionStatement
// documents for its own project-grain aggregate.
func (p *InvestmentProvider) readProjectThemeMix(ctx context.Context, orgID string, subjects []contextfabric.SubjectRef, facts *[]contextfabric.CanonicalFact, timeBound factTimeBound, unusableRollup map[string]int64) (rowCount int, cutAfter string, err error) {
	ids, bySubject, _ := v2Index(subjects, identity.KindProject)
	if len(ids) == 0 {
		return 0, "", nil
	}
	// readers.QueryOrgScopedNamed, never p.facts.query: this is genuinely
	// raw SQL (not a readers.ReadXxx call), but it must still report
	// through the SAME readers.Instrumentation hook NewInstrumentedProviders
	// wires into ctx (instrumentation.go's own doc comment) -- p.facts.query
	// is devhealthfacts's own acr-side mirror of this exact function,
	// deliberately without the readers-package instrumentation piece, so
	// using it here would silently drop this read out of the slog/span/
	// counter coverage every other reader-backed read in this package
	// carries (readRepositoryMetricsSeries's identical raw-SQL shape
	// already makes this same choice, for the same reason).
	// contextpacket.ClickHouseQueryClient and readers.QueryClient share the
	// identical underlying method signature (both alias dev-health-go/
	// clickhouse's own Binding/RowScanner types), so p.facts.client
	// satisfies readers.QueryClient directly, no adapter needed.
	// "ReadProjectThemeMix" names the reader for attribution -- distinct
	// from "ReadTeamThemeMix" (dev-health-go's own reader for the team
	// subject), never conflated with that reader's own instrumentation.
	// CHAOS-7271: phased reads (investment_project_mix_phased.go); every
	// phase reports through readers.QueryOrgScopedNamed.
	mixRows, readErr := readProjectRollupMixRows(ctx, p.facts.client, orgID, ids, timeBound, p)
	if readErr != nil {
		return 0, "", readErr
	}
	lastServedKey := ""
	serve := func(mix projectRollupMixRow) error {
		rowCount++
		if mix.WorkUnits > 0 {
			recordInvestmentProjectSpan(ctx, mix.ProjectKey, mix.FirstUnitFrom)
		}
		projectKey, featureDelivery, operational, maintenance, quality, risk, bugfixWeighted := mix.ProjectKey, mix.FeatureDelivery, mix.Operational, mix.Maintenance, mix.Quality, mix.Risk, mix.BugfixWeighted
		workUnits, repoCount, teamCount, excludedNoRepoLink := mix.WorkUnits, mix.Repos, mix.Teams, mix.ExcludedNoRepoLink
		// The probe row (maxFactRowsProbe = maxFactRowsPerQuery+1) is
		// counted toward rowCount, so ReadFacts' rowCount>maxFactRowsPerQuery
		// check reports Truncated, but it must not itself be served -- an
		// unbounded LIMIT+1 read still needs the SAME served-output cap
		// every other provider here enforces.
		if rowCount > maxProjectPopulationRows {
			cutAfter = lastServedKey
			return nil
		}
		lastServedKey = projectKey
		subject, ok := bySubject[projectKey]
		if !ok {
			return nil
		}
		currentTotal := featureDelivery + operational + maintenance + quality + risk
		if currentTotal <= 0 {
			recordInvestmentUncategorized(ctx, subject, int64(workUnits), int64(mix.UncategorizedUnits), false)
			if workUnits > 0 {
				unusableRollup[projectKey] = int64(workUnits)
			}
			return nil
		}
		recordInvestmentUncategorized(ctx, subject, int64(workUnits), int64(mix.UncategorizedUnits), true)
		themeValues := map[string]float64{
			contextfabric.ThemeFeatureDelivery: featureDelivery,
			contextfabric.ThemeOperational:     operational,
			contextfabric.ThemeMaintenance:     maintenance,
			contextfabric.ThemeQuality:         quality,
			contextfabric.ThemeRisk:            risk,
		}
		fields := make(map[string]contextfabric.FactValue, 2*len(canonicalInvestmentThemes)+4)
		for _, theme := range canonicalInvestmentThemes {
			fields[contextfabric.FactFieldTheme(theme)] = contextfabric.NumberFactValue(roundMixEffort(themeValues[theme] / currentTotal))
		}
		fields[contextfabric.FactFieldThemeQualityBugfix] = contextfabric.NumberFactValue(roundMixEffort(bugfixWeighted / currentTotal))
		// rollup_basis names both hops (owning teams, then their owned
		// repos) so a synthesizer never presents this as a project-native
		// attribution computed directly from the project's own work items.
		investmentSizingFields(fields, currentTotal, int64(workUnits), int64(mix.SizedUnits))
		investmentUncategorizedFields(fields, int64(workUnits), int64(mix.UncategorizedUnits))
		fields["rollup_basis"] = contextfabric.StringFactValue("team_project_ownership_via_owned_repos_work_unit_investments")
		fields[contextfabric.FactFieldInvestmentMixSource] = contextfabric.StringFactValue(contextfabric.InvestmentMixSourceOwningTeamRollup)
		fields["team_count"] = contextfabric.IntegerFactValue(int64(teamCount))
		fields["repo_count"] = contextfabric.IntegerFactValue(int64(repoCount))
		fields["work_unit_count"] = contextfabric.IntegerFactValue(int64(workUnits))
		// work_units_without_repo_link is the SAME population partition as
		// work_unit_count, not a separate estimate: it counts work units the
		// project's owning teams' own evidence-attribution vote (the SAME
		// mechanism readTeamThemeMix uses for the team subject) assigns to
		// one of those teams, but whose work_unit_investments row carries no
		// repo_id at all -- so this producer's repo-keyed join (this
		// function's own doc comment) never reaches them. counted
		// (work_unit_count) and excluded (work_units_without_repo_link) are
		// disjoint by construction (repo_id IS NOT NULL vs IS NULL on the
		// SAME row) and their sum is this project's disclosed work-unit
		// population for the theme mix -- never silently folded into the
		// counted share. A work unit reachable by neither path (evidence
		// vote assigns it to a DIFFERENT team than any repo-ownership match,
		// a rarer disagreement between the two attribution mechanisms) is
		// outside this roll-up's disclosed partition; not claimed as counted
		// or excluded.
		fields["work_units_without_repo_link"] = contextfabric.IntegerFactValue(int64(excludedNoRepoLink))
		// population_window states, in the fact's own structure, which axis
		// the disclosed population/basis fields above were computed over --
		// this producer supports both current and an explicit requested
		// range (workUnitEndStampPredicate), unlike the sibling
		// completion roll-up's current-only scope.
		if timeBound.active && !timeBound.currentAxis {
			fields["population_window"] = contextfabric.StringFactValue("requested_range")
		} else {
			fields["population_window"] = contextfabric.StringFactValue("current")
		}

		// Merge onto the project's existing FactInvestment fact when one
		// exists -- see this function's own doc comment for why.
		mergeProjectInvestmentFact(facts, subject, projectKey, fields, nil)
		return nil
	}
	for _, mix := range mixRows {
		if serveErr := serve(mix); serveErr != nil {
			return rowCount, cutAfter, serveErr
		}
	}
	return rowCount, cutAfter, nil
}

// mergeProjectInvestmentFact merges fields onto the project's existing
// FactInvestment fact, or appends a standalone one when none exists. A field
// named in remove is deleted from an existing fact first, so a project keeps
// ONE investment fact rather than a mix fact beside a breakdown fact.
func mergeProjectInvestmentFact(facts *[]contextfabric.CanonicalFact, subject contextfabric.SubjectRef, projectKey string, fields map[string]contextfabric.FactValue, remove []string) {
	targetKey := contextfabric.FactSubjectKey(subject)
	for i := range *facts {
		if (*facts)[i].Kind != contextfabric.FactInvestment || contextfabric.FactSubjectKey((*facts)[i].Subject) != targetKey {
			continue
		}
		for _, field := range remove {
			delete((*facts)[i].Fields, field)
		}
		for field, value := range fields {
			(*facts)[i].Fields[field] = value
		}
		return
	}
	*facts = append(*facts, contextfabric.CanonicalFact{
		Kind: contextfabric.FactInvestment, Subject: subject, Fields: fields,
		EvidenceRefIDs: []string{evidenceRefID(contractsv1.ContextFabricEvidenceEntityProject, projectKey)},
	})
}

// projectNativeMixBasis names the attribution behind a project_native mix:
// the project's own issue evidence, never pull requests and never the owning
// teams' repositories.
const projectNativeMixBasis = "project_work_items_issue_evidence_work_unit_investments"

// readProjectNativeThemeMix attributes FactInvestment's canonical theme
// fields to a project through the project's OWN work items
// (readers.ReadProjectThemeMix), and makes that the project's mix when it has
// any weight. The owning-team roll-up (readProjectThemeMix) stays for a
// project with no native weight; the two are never blended, and the fact says
// which one it carries in investment_mix_source.
//
// A project with native work units but no positive effort keeps the roll-up
// and gains nothing: a zero total is not a mix. When the native mix replaces
// the roll-up, the roll-up's population is not carried as the native
// population: team_count, repo_count and work_units_without_repo_link are
// removed because they describe a different attribution, and the roll-up's
// work_unit_count moves to owning_team_rollup_work_unit_count so both
// populations stay visible.
//
// A work unit that touches several projects counts in full for each;
// spanning_unit_count discloses how many of the project's units do. A work
// item id that project membership places under more than one repository
// counts for each project it is placed in, like a spanning unit;
// native_multi_placed_unit_count discloses how many of the project's units
// were counted through such an id (a data defect shows as a non-zero count),
// on the mix fact when there is a native mix and on the project's fact (the
// roll-up's, or a fact carrying only that count) when there is not.
func (p *InvestmentProvider) readProjectNativeThemeMix(ctx context.Context, orgID string, subjects []contextfabric.SubjectRef, facts *[]contextfabric.CanonicalFact, timeBound factTimeBound, unusableRollup map[string]int64) (rowCount int, cutAfter string, err error) {
	ids, bySubject, _ := v2Index(subjects, identity.KindProject)
	if len(ids) == 0 {
		return 0, "", nil
	}
	rows, sizedByProject, uncategorizedByProject, err := readProjectNativeThemeMixRows(ctx, p.facts.client, orgID, ids, timeBound, maxProjectPopulationProbe, p)
	if err != nil {
		return 0, "", err
	}
	withRow := make(map[string]bool, len(rows))
	// ownUnits is each project's own work units in the window, whatever their
	// effort and categorization: the count a roll-up served for the project
	// discloses (CHAOS-12160). An evidence-gated unit is one of them
	// (CHAOS-12181); ownGated says how many.
	ownUnits := make(map[string]int64, len(rows))
	ownGated := make(map[string]int64, len(uncategorizedByProject))
	rowCount = len(rows)
	if rowCount > maxProjectPopulationRows {
		cutAfter = rows[maxProjectPopulationRows-1].ProjectSubjectKey
	}
	for i, row := range rows {
		// The probe row is evidence of truncation, never served.
		if i >= maxProjectPopulationRows {
			break
		}
		subject, ok := bySubject[row.ProjectSubjectKey]
		if !ok {
			continue
		}
		withRow[row.ProjectSubjectKey] = true
		ownUnits[row.ProjectSubjectKey] = int64(row.WorkUnits)
		gated := int64(uncategorizedByProject[row.ProjectSubjectKey])
		currentTotal := row.FeatureDelivery + row.Operational + row.Maintenance + row.Quality + row.Risk
		if row.WorkUnits == 0 || currentTotal <= 0 {
			recordInvestmentUncategorized(ctx, subject, int64(row.WorkUnits), gated, false)
			// No native mix. A project whose only counted units carry no
			// effort still discloses its multi-placed units.
			if row.MultiPlacedUnits > 0 {
				mergeProjectInvestmentFact(facts, subject, row.ProjectSubjectKey, map[string]contextfabric.FactValue{
					"native_multi_placed_unit_count": contextfabric.IntegerFactValue(int64(row.MultiPlacedUnits)),
				}, nil)
			}
			continue
		}
		themeValues := map[string]float64{
			contextfabric.ThemeFeatureDelivery: row.FeatureDelivery,
			contextfabric.ThemeOperational:     row.Operational,
			contextfabric.ThemeMaintenance:     row.Maintenance,
			contextfabric.ThemeQuality:         row.Quality,
			contextfabric.ThemeRisk:            row.Risk,
		}
		fields := make(map[string]contextfabric.FactValue, 2*len(canonicalInvestmentThemes)+8)
		for _, theme := range canonicalInvestmentThemes {
			fields[contextfabric.FactFieldTheme(theme)] = contextfabric.NumberFactValue(roundMixEffort(themeValues[theme] / currentTotal))
		}
		fields[contextfabric.FactFieldThemeQualityBugfix] = contextfabric.NumberFactValue(roundMixEffort(row.BugfixWeighted / currentTotal))
		fields[contextfabric.FactFieldInvestmentMixSource] = contextfabric.StringFactValue(contextfabric.InvestmentMixSourceProjectNative)
		fields["rollup_basis"] = contextfabric.StringFactValue(projectNativeMixBasis)
		investmentSizingFields(fields, currentTotal, int64(row.WorkUnits), int64(sizedByProject[row.ProjectSubjectKey]))
		investmentUncategorizedFields(fields, int64(row.WorkUnits), gated)
		recordInvestmentUncategorized(ctx, subject, int64(row.WorkUnits), gated, true)
		fields["work_unit_count"] = contextfabric.IntegerFactValue(int64(row.WorkUnits))
		fields["effort_unit_count"] = contextfabric.IntegerFactValue(int64(row.WorkUnits))
		fields["spanning_unit_count"] = contextfabric.IntegerFactValue(int64(row.SpanningUnits))
		fields["native_multi_placed_unit_count"] = contextfabric.IntegerFactValue(int64(row.MultiPlacedUnits))
		if timeBound.active && !timeBound.currentAxis {
			fields["population_window"] = contextfabric.StringFactValue("requested_range")
		} else {
			fields["population_window"] = contextfabric.StringFactValue("current")
		}
		// The roll-up's unit population moves aside rather than being
		// overwritten by a count of a different population. A roll-up with no
		// positive effort served no fact, so its population comes from the
		// side channel instead.
		if count, unusable := unusableRollup[row.ProjectSubjectKey]; unusable {
			fields["owning_team_rollup_work_unit_count"] = contextfabric.IntegerFactValue(count)
		}
		targetKey := contextfabric.FactSubjectKey(subject)
		for j := range *facts {
			existing := &(*facts)[j]
			if existing.Kind != contextfabric.FactInvestment || contextfabric.FactSubjectKey(existing.Subject) != targetKey {
				continue
			}
			// Only the roll-up writes work_unit_count onto the project's fact.
			if count, hasCount := existing.Fields["work_unit_count"]; hasCount {
				fields["owning_team_rollup_work_unit_count"] = count
			}
			break
		}
		mergeProjectInvestmentFact(facts, subject, row.ProjectSubjectKey, fields, []string{"team_count", "repo_count", "work_units_without_repo_link", "sizing_coverage", "sizing_note"})
	}
	// A project placed only through evidence-gated units has no native row.
	for key, gated := range uncategorizedByProject {
		if subject, ok := bySubject[key]; ok && !withRow[key] {
			recordInvestmentUncategorized(ctx, subject, 0, int64(gated), false)
		}
	}
	// CHAOS-12181: the reducer skips a gated unit before it makes a row, so a
	// project whose own units are all gated has no row. Its gated units are
	// still its own units in the window: counted here, never read as 0.
	for key, gated := range uncategorizedByProject {
		if _, ok := bySubject[key]; ok && gated > 0 {
			ownUnits[key] += int64(gated)
			ownGated[key] = int64(gated)
		}
	}
	stampAndLogProjectOwnWorkUnits(ctx, *facts, bySubject, ownUnits, ownGated)
	return rowCount, cutAfter, nil
}

// stampProjectOwnWorkUnits gives every project fact still served the owning
// teams' roll-up the number of work units of its own the window holds
// (CHAOS-12160): 0, or units with no measurable effort; only those projects
// keep the roll-up (CHAOS-5935). An evidence-gated unit counts (CHAOS-12181),
// and project_own_uncategorized_unit_count says how many of the own units are
// gated. ownUnits and ownGated are keyed by project key, as bySubject is; a
// project absent from them has none. It returns how many roll-up facts it
// stamped and the own and gated unit totals over them, for the Info line.
func stampProjectOwnWorkUnits(facts []contextfabric.CanonicalFact, bySubject map[string]contextfabric.SubjectRef, ownUnits, ownGated map[string]int64) (rollups int, own, gated int64) {
	for key, subject := range bySubject {
		for i := range facts {
			fact := &facts[i]
			if fact.Kind != contextfabric.FactInvestment || fact.Subject.CanonicalID != subject.CanonicalID {
				continue
			}
			if source, ok := fact.Fields[contextfabric.FactFieldInvestmentMixSource]; ok && source.String != nil && *source.String == contextfabric.InvestmentMixSourceOwningTeamRollup {
				fact.Fields[investmentProjectOwnWorkUnitCountField] = contextfabric.IntegerFactValue(ownUnits[key])
				fact.Fields[investmentProjectOwnUncategorizedUnitCountField] = contextfabric.IntegerFactValue(ownGated[key])
				rollups++
				own += ownUnits[key]
				gated += ownGated[key]
			}
		}
	}
	return rollups, own, gated
}

// stampAndLogProjectOwnWorkUnits stamps the roll-up facts and writes the
// devhealthfacts.project_owning_team_rollup Info line when it stamped any:
// counts only, so a gated-unit undercount shows at Info (CHAOS-12181).
func stampAndLogProjectOwnWorkUnits(ctx context.Context, facts []contextfabric.CanonicalFact, bySubject map[string]contextfabric.SubjectRef, ownUnits, ownGated map[string]int64) {
	rollups, own, gated := stampProjectOwnWorkUnits(facts, bySubject, ownUnits, ownGated)
	if rollups == 0 {
		return
	}
	slog.InfoContext(ctx, "devhealthfacts.project_owning_team_rollup", append([]any{"rollup_projects", rollups, "project_own_work_unit_count", own, "project_own_uncategorized_unit_count", gated}, requestIDLogAttrs(ctx)...)...)
}

// investmentProjectOwnWorkUnitCountField is the project's own work units in
// the window, on a fact served the owning teams' roll-up (CHAOS-12160).
const investmentProjectOwnWorkUnitCountField = "project_own_work_unit_count"

// investmentProjectOwnUncategorizedUnitCountField is how many of those own
// units are evidence-gated (insufficient_evidence or no_text_sources on the
// unit's latest row), on the same fact (CHAOS-12181). A fact field only: the
// served claim's investment_mix carries project_own_work_unit_count alone.
const investmentProjectOwnUncategorizedUnitCountField = "project_own_uncategorized_unit_count"

// investmentProjectOwningTeamRollup names a project fact whose theme mix is
// the owning teams' roll-up (CHAOS-5930 decision A: a disclosed roll-up).
const investmentProjectOwningTeamRollup = "investment_project_owning_team_rollup"

// discloseProjectRollups gives every project fact served the owning teams'
// roll-up its own coverage reason, with the roll-up's units and the
// project's own: the answer must not read the team's mix as the project's.
func discloseProjectRollups(result *contextfabric.FactProviderResult) {
	rollups, projects := 0, 0
	for _, fact := range result.Facts {
		if fact.Kind == contextfabric.FactInvestment && fact.Subject.Kind == contextfabric.SubjectProject {
			projects++
		}
	}
	for _, fact := range result.Facts {
		if fact.Kind != contextfabric.FactInvestment || fact.Subject.Kind != contextfabric.SubjectProject {
			continue
		}
		source, ok := fact.Fields[contextfabric.FactFieldInvestmentMixSource]
		if !ok || source.String == nil || *source.String != contextfabric.InvestmentMixSourceOwningTeamRollup {
			continue
		}
		var units, own, gated int64
		if v, ok := fact.Fields["work_unit_count"]; ok && v.Integer != nil {
			units = *v.Integer
		}
		if v, ok := fact.Fields[investmentProjectOwnWorkUnitCountField]; ok && v.Integer != nil {
			own = *v.Integer
		}
		if v, ok := fact.Fields[investmentProjectOwnUncategorizedUnitCountField]; ok && v.Integer != nil {
			gated = *v.Integer
		}
		addSubjectReasons(result, []contextfabric.SubjectRef{fact.Subject}, investmentProjectOwningTeamRollupReason(fact.Subject, units, own, gated))
		rollups++
	}
	// The request-level note leads the coverage reason, which is bounded: a
	// read of many projects can cut the per-project reasons, never this one.
	if rollups > 0 {
		addRequestNote(result, fmt.Sprintf("%s for %d of %d projects with an investment fact: the theme mix is the owning teams' roll-up, not the project's own, because the project has no measurable work of its own in the window", investmentProjectOwningTeamRollup, rollups, projects))
	}
}

func investmentProjectOwningTeamRollupReason(subject contextfabric.SubjectRef, units, own, gated int64) string {
	reason := fmt.Sprintf("%s: %s: the theme mix is the owning teams' roll-up over %d work units in the window, not the project's own; the project has %d work units of its own in the window", investmentProjectOwningTeamRollup, subject.CanonicalID, units, own)
	if gated > 0 {
		// CHAOS-12181: the gated part is named, so a count of own units beside
		// a roll-up does not read as measured work the mix left out.
		reason += fmt.Sprintf(", %d of them uncategorized (too little text to categorize: insufficient_evidence or no_text_sources)", gated)
	}
	return reason
}

// projectSpanKey is the "provider:id" key the project mixes name a project by
// (v2Index's key), empty for a subject that is not a project v2 id.
func projectSpanKey(subject contextfabric.SubjectRef) string {
	if subject.Kind != contextfabric.SubjectProject {
		return ""
	}
	segments, ok := identity.Segments(identity.KindProject, subject.CanonicalID)
	if !ok || len(segments) < 2 {
		return ""
	}
	return segments[0] + ":" + segments[len(segments)-1]
}

// ownershipForFailureNote is teamOwnedOrReachedRepositories over the readers
// this kind's success path uses, so a failed mix read still knows which
// requested teams own no repository.
func (p *InvestmentProvider) ownershipForFailureNote(ctx context.Context, client contextpacket.ClickHouseQueryClient, orgID string, teamIDs []string, bound factTimeBound) (map[string][]teamOwnedRepo, error) {
	owned, err := p.readTeamOwnedRepositories(ctx, orgID, teamIDs, bound)
	if err != nil {
		return nil, err
	}
	out := make(map[string][]teamOwnedRepo, len(owned))
	for teamID, keys := range owned {
		for _, key := range keys {
			out[teamID] = append(out[teamID], teamOwnedRepo{key: key})
		}
	}
	projectTeams, err := teamsOwningAnyProject(ctx, client, orgID, teamIDs)
	if err != nil || len(projectTeams) == 0 {
		return out, err
	}
	reached, err := teamProjectReachedRepositories(ctx, client, orgID, projectTeams, bound)
	if err != nil {
		return nil, err
	}
	for teamID, repos := range reachedOnlyRepositories(reached, out) {
		if len(out[teamID]) == 0 && len(repos) > 0 {
			out[teamID] = []teamOwnedRepo{{key: "reached"}}
		}
	}
	return out, nil
}
