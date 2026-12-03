package devhealthfacts_test

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/devhealthfacts"
	"github.com/full-chaos/dev-health-acr/internal/storage"
)

// timeAxisCase names one provider/subject combination covering every
// provider file in this package, so the CHAOS-3781 tier behavior is proven
// uniformly rather than for a single representative provider.
//
// answersHistory records which tier the provider belongs to (see
// timebound.go): true for Tier A (as-of native rollups) and Tier B
// (derivable from immutable interval columns), false for Tier C, whose
// fact is a mutable attribute with no recorded history.
type timeAxisCase struct {
	name           string
	kind           contextfabric.FactKind
	subject        contextfabric.SubjectRef
	answersHistory bool
}

func timeAxisCases() []timeAxisCase {
	return []timeAxisCase{
		// Tier C -- no recorded history.
		{"identity", contextfabric.FactIdentity, repoSubject("repo-1"), false},
		{"membership", contextfabric.FactMembership, repoSubject("repo-1"), false},
		{"status", contextfabric.FactStatus, workItemSubject("repo-1", "WIDGET-101"), false},
		{"work", contextfabric.FactWork, workItemSubject("repo-1", "WIDGET-101"), false},
		{"blockers", contextfabric.FactBlockers, workItemSubject("repo-1", "WIDGET-101"), false},
		{"required_children", contextfabric.FactRequiredChildren, workItemSubject("repo-1", "WIDGET-101"), false},
		// Tier B -- derivable from immutable interval columns.
		{"actual_completion", contextfabric.FactActualCompletion, workItemSubject("repo-1", "WIDGET-101"), true},
		{"pull_requests", contextfabric.FactPullRequests, pullRequestSubject("repo-1", "1042"), true},
		{"reviews", contextfabric.FactReviews, reviewSubject("repo-1", "review-1"), true},
		{"continuous_integration", contextfabric.FactContinuousIntegration, ciRunSubject("repo-1", "run-1"), true},
		{"deployments", contextfabric.FactDeployments, deploymentSubject("repo-1", "deploy-1"), true},
		{"incidents", contextfabric.FactIncidents, incidentSubject("incident-1"), true},
		// Tier A -- as-of native rollups.
		{"metrics", contextfabric.FactMetrics, repoSubject("repo-1"), true},
		{"health", contextfabric.FactHealth, repoSubject("repo-1"), true},
		{"workload", contextfabric.FactWorkload, teamSubject("CHAOS"), true},
		{"investment", contextfabric.FactInvestment, teamSubject("CHAOS"), true},
		{"readiness", contextfabric.FactReadiness, teamSubject("CHAOS"), true},
		{"operational_deficiencies", contextfabric.FactOperationalDeficiencies, teamSubject("CHAOS"), true},
	}
}

func historicalQuery(tc timeAxisCase, timeContext contextfabric.TimeContext) contextfabric.FactQuery {
	return contextfabric.FactQuery{
		Time: timeContext, Kind: tc.kind, Subjects: []contextfabric.SubjectRef{tc.subject},
	}
}

// bindingNames lists the parameter names of every captured query (a provider
// may issue an unbounded freshness read after its bounded one), so a
// test can prove the time bound reached ClickHouse as a bound PARAMETER
// rather than as interpolated text.
func (c *fakeClient) bindingNames() []string {
	names := make([]string, 0)
	for _, query := range c.queries {
		for _, binding := range query.bindings {
			names = append(names, binding.Name)
		}
	}
	return names
}

// CHAOS-3781 replaces the H6 blanket refusal. Where that test asserted
// every provider refuses every non-current axis, these assert the tier
// split timebound.go defines: a provider that can answer honestly does,
// and one that cannot degrades honestly instead of guessing.

// TestTierCProvidersRefuseHistoricalFacts is the surviving half of H6. A
// fact with no recorded history -- a work item's status vocabulary, a
// title, a dependency row carrying only last_synced -- still must not be
// answered for a past time, and must not reach ClickHouse to decide that.
//
// The state is now not_applicable rather than unconfigured: the source is
// present and healthy, it simply cannot speak for that time, and §7.6
// keeps those two states distinct.
func TestTierCProvidersRefuseHistoricalFacts(t *testing.T) {
	t.Parallel()
	asOf := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range timeAxisCases() {
		if tc.answersHistory {
			continue
		}
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			client := &fakeClient{}
			provider := findProvider(t, devhealthfacts.NewProviders(client), tc.kind)
			result, err := provider.ReadFacts(context.Background(), storage.Principal{OrgID: "org-1"},
				historicalQuery(tc, contextfabric.TimeContext{Axis: contextfabric.TemporalValidTime, AsOf: &asOf}))
			if err != nil {
				t.Fatalf("ReadFacts() error = %v, want nil (a degradation is a result, not an error)", err)
			}
			if result.State != contextfabric.SourceNotApplicable {
				t.Fatalf("result.State = %q, want %q", result.State, contextfabric.SourceNotApplicable)
			}
			if len(result.Facts) != 0 {
				t.Fatalf("result.Facts = %#v, want empty", result.Facts)
			}
			if strings.TrimSpace(result.Reason) == "" {
				t.Fatal("a degraded result must carry a reason (AC-3781-5)")
			}
			if len(client.queries) != 0 {
				t.Fatalf("client.queries = %#v, want no ClickHouse query for a fact with no history", client.queries)
			}
		})
	}
}

// TestTierABProvidersAnswerValidTime is the other half, and the one that
// makes CHAOS-3781 worth doing: a provider that CAN answer for a past time
// must actually run its query, bounded, rather than degrade.
func TestTierABProvidersAnswerValidTime(t *testing.T) {
	t.Parallel()
	asOf := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range timeAxisCases() {
		if !tc.answersHistory {
			continue
		}
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			client := teamOwningClient(tc.kind, "CHAOS")
			provider := findProvider(t, devhealthfacts.NewProviders(client), tc.kind)
			result, err := provider.ReadFacts(context.Background(), storage.Principal{OrgID: "org-1"},
				historicalQuery(tc, contextfabric.TimeContext{Axis: contextfabric.TemporalValidTime, AsOf: &asOf}))
			if err != nil {
				t.Fatalf("ReadFacts() error = %v", err)
			}
			// The point is that the provider ANSWERED rather than
			// declining. It may legitimately come back no_data -- this
			// fake returns zero rows, which post-F8 is reported as
			// out-of-retention rather than as a clean available/empty --
			// but it must never report the not_applicable degradation,
			// which means "I cannot speak for that time at all".
			if result.State == contextfabric.SourceNotApplicable {
				t.Fatalf("result.State = %q, but this provider can answer for a past time", result.State)
			}
			if len(client.queries) == 0 {
				t.Fatal("no ClickHouse query was issued; a Tier A/B provider must answer a valid-time question, not degrade")
			}
			// The instant must travel as a bound parameter. If it were
			// interpolated into the statement instead, this binding would
			// be absent -- and an operator-supplied timestamp would be
			// reaching the query text.
			var bound bool
			for _, name := range client.bindingNames() {
				if name == "time_end" {
					bound = true
				}
			}
			if !bound {
				t.Fatalf("bindings = %v, want the requested instant bound as a parameter", client.bindingNames())
			}
			for _, query := range client.queries {
				if strings.Contains(query.statement, "2026-03-01") {
					t.Fatal("the requested instant was interpolated into the statement text; it must only ever be a bound parameter")
				}
			}
		})
	}
}

// TestEveryProviderDegradesOnObservedTime pins the ruling in
// observedTimeUnsupportedReason: no canonical source retains observation
// history, so NO provider -- not even a Tier A rollup that answers
// valid_time fine -- can say what was KNOWN at a past instant.
func TestEveryProviderDegradesOnObservedTime(t *testing.T) {
	t.Parallel()
	asOf := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range timeAxisCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			client := &fakeClient{}
			provider := findProvider(t, devhealthfacts.NewProviders(client), tc.kind)
			result, err := provider.ReadFacts(context.Background(), storage.Principal{OrgID: "org-1"},
				historicalQuery(tc, contextfabric.TimeContext{Axis: contextfabric.TemporalObservedTime, AsOf: &asOf}))
			if err != nil {
				t.Fatalf("ReadFacts() error = %v", err)
			}
			if result.State != contextfabric.SourceNotApplicable {
				t.Fatalf("result.State = %q, want %q on the observed-time axis", result.State, contextfabric.SourceNotApplicable)
			}
			if len(client.queries) != 0 {
				t.Fatalf("client.queries = %#v, want no query: computed_at and last_synced are rewrite stamps, so any observed-time filter would be wrong, not merely narrow", client.queries)
			}
		})
	}
}

// TestProvidersFailClosedOnAMalformedHistoricalContext guards the
// fail-closed direction: a historical axis missing the bound its own shape
// requires must degrade, never silently fall through to a query with no
// bound at all -- which would answer with current data under a historical
// label.
func TestProvidersFailClosedOnAMalformedHistoricalContext(t *testing.T) {
	t.Parallel()
	malformed := []struct {
		name        string
		timeContext contextfabric.TimeContext
	}{
		{"valid_time without as_of", contextfabric.TimeContext{Axis: contextfabric.TemporalValidTime}},
		{"range without bounds", contextfabric.TimeContext{Axis: contextfabric.TemporalRange}},
		{"empty axis", contextfabric.TimeContext{}},
	}
	for _, tc := range timeAxisCases() {
		for _, malformedCase := range malformed {
			t.Run(tc.name+"/"+malformedCase.name, func(t *testing.T) {
				t.Parallel()
				client := &fakeClient{}
				provider := findProvider(t, devhealthfacts.NewProviders(client), tc.kind)
				result, err := provider.ReadFacts(context.Background(), storage.Principal{OrgID: "org-1"},
					historicalQuery(tc, malformedCase.timeContext))
				if err != nil {
					t.Fatalf("ReadFacts() error = %v", err)
				}
				if result.State != contextfabric.SourceNotApplicable {
					t.Fatalf("result.State = %q, want %q", result.State, contextfabric.SourceNotApplicable)
				}
				if len(client.queries) != 0 {
					t.Fatalf("client.queries = %#v, want no unbounded query for a malformed time context", client.queries)
				}
			})
		}
	}
}

// TestProvidersAllowCurrentTimeAxis is the over-blocking regression guard
// for H6: axis=current must still reach ClickHouse normally.
//
// CHAOS-4521 narrowed what it asserts about the resulting STATE. The
// invariant this guard exists for is "the current axis is not refused" --
// the query reaches ClickHouse and the result is not one of the refusal
// states resolveTimeBound mints (not_applicable). It never was "an empty
// read reports available"; that was incidental, and pinning it here made
// this guard fail for a change that strengthens exactly the honesty H6
// was about. The zero-row state itself is pinned by
// TestCurrentAxisWithNoRowsIsNoDataNotAvailable below.
func TestProvidersAllowCurrentTimeAxis(t *testing.T) {
	t.Parallel()
	for _, tc := range timeAxisCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			client := teamOwningClient(tc.kind, "CHAOS")
			provider := findProvider(t, devhealthfacts.NewProviders(client), tc.kind)
			result, err := provider.ReadFacts(context.Background(), storage.Principal{OrgID: "org-1"}, contextfabric.FactQuery{
				Time:     contextfabric.TimeContext{Axis: contextfabric.TemporalCurrent},
				Kind:     tc.kind,
				Subjects: []contextfabric.SubjectRef{tc.subject},
			})
			if err != nil {
				t.Fatalf("ReadFacts() error = %v", err)
			}
			if result.State == contextfabric.SourceNotApplicable {
				t.Fatalf("result.State = %q: the current axis must never be refused", result.State)
			}
			if len(client.queries) == 0 {
				t.Fatalf("client.queries is empty, want a current-time query to reach ClickHouse")
			}
		})
	}
}

// TestReadFailureNeverLeaksRawClickHouseError is the M6 regression test:
// readFailure's Reason must be a fixed, non-parameterized string, never the
// raw driver error -- that error text flows straight into the public
// context_fabric_investigation_result.v1 response's
// coverage.sources[].reason (fact_registry.go's classifyFactReadError).
func TestReadFailureNeverLeaksRawClickHouseError(t *testing.T) {
	t.Parallel()
	const marker = "internal-secret-payload-should-never-leak"
	for _, tc := range timeAxisCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			client := &fakeClient{tables: []fakeTable{{match: "SELECT", err: errors.New(marker)}}}
			provider := findProvider(t, devhealthfacts.NewProviders(client), tc.kind)
			_, err := provider.ReadFacts(context.Background(), storage.Principal{OrgID: "org-1"}, contextfabric.FactQuery{
				Time:     contextfabric.TimeContext{Axis: contextfabric.TemporalCurrent},
				Kind:     tc.kind,
				Subjects: []contextfabric.SubjectRef{tc.subject},
			})
			if err == nil {
				t.Fatalf("ReadFacts() error = nil, want a query failure")
			}
			if strings.Contains(err.Error(), marker) {
				t.Fatalf("err = %v, must not contain the raw driver error", err)
			}
			var failure *contextfabric.FactReadFailure
			if errors.As(err, &failure) && strings.Contains(failure.Reason, marker) {
				t.Fatalf("failure.Reason = %q, must not contain the raw driver error", failure.Reason)
			}
		})
	}
}

// TestBoundedHistoricalQueryWithNoRowsReportsOutOfRetention is round-1 F8:
// a historical query that finds nothing must say so as no_data with the
// retention reason, not as a clean `available`.
//
// The two are genuinely different answers -- "nothing happened then"
// versus "we do not retain data that far back" -- and reporting the second
// as the first is a quiet false negative. The rest of the answer survives
// either way (AC-3781-5).
func TestBoundedHistoricalQueryWithNoRowsReportsOutOfRetention(t *testing.T) {
	t.Parallel()
	asOf := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range timeAxisCases() {
		if !tc.answersHistory {
			continue
		}
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			client := teamOwningClient(tc.kind, "CHAOS") // no tables seeded: every query returns zero rows
			provider := findProvider(t, devhealthfacts.NewProviders(client), tc.kind)
			result, err := provider.ReadFacts(context.Background(), storage.Principal{OrgID: "org-1"},
				historicalQuery(tc, contextfabric.TimeContext{Axis: contextfabric.TemporalValidTime, AsOf: &asOf}))
			if err != nil {
				t.Fatalf("ReadFacts() error = %v", err)
			}
			if result.State != contextfabric.SourceNoData {
				t.Fatalf("result.State = %q, want %q for a historical query that retained nothing", result.State, contextfabric.SourceNoData)
			}
			if !strings.Contains(result.Reason, "predate the retained corpus") {
				t.Fatalf("result.Reason = %q, want it to name the retention limitation", result.Reason)
			}
		})
	}
}

// TestCurrentAxisWithNoRowsIsNoDataNotAvailable REPLACES
// TestCurrentAxisWithNoRowsStaysAvailable, and reverses its verdict on
// purpose (CHAOS-4521, Run J wall A).
//
// That test pinned "zero rows on the CURRENT axis stays available",
// reasoning that retention is not the question there and that no_data
// "would change long-standing behavior for every current-axis
// investigation". The behavior change is the point: the long-standing
// behavior made a live failure unreadable. A committed Linear project
// subject produced SIX capabilities reporting `available` over an EMPTY
// canonical fact bundle, so the finished answer asserted its sources had
// contributed while claiming nothing -- see timebound.go's retentionState
// doc comment for the executed evidence.
//
// What F8 actually needed survives, and is asserted here: the current axis
// is still not refused (the query reaches ClickHouse), and a current-axis
// zero is still DISTINGUISHABLE from a retention zero -- by its reason,
// which must be the plain-absence reason and never the retention one.
func TestCurrentAxisWithNoRowsIsNoDataNotAvailable(t *testing.T) {
	t.Parallel()
	for _, tc := range timeAxisCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			client := teamOwningClient(tc.kind, "CHAOS")
			provider := findProvider(t, devhealthfacts.NewProviders(client), tc.kind)
			result, err := provider.ReadFacts(context.Background(), storage.Principal{OrgID: "org-1"},
				historicalQuery(tc, contextfabric.TimeContext{Axis: contextfabric.TemporalCurrent}))
			if err != nil {
				t.Fatalf("ReadFacts() error = %v", err)
			}
			if len(client.queries) == 0 {
				t.Fatalf("client.queries is empty, want the current-axis read to still reach ClickHouse")
			}
			if result.State != contextfabric.SourceNoData {
				t.Fatalf("result.State = %q, want %q: a source reached and holding nothing must not claim it answered", result.State, contextfabric.SourceNoData)
			}
			if strings.Contains(result.Reason, "predate the retained corpus") {
				t.Fatalf("result.Reason = %q: an empty current-axis read is not a retention question", result.Reason)
			}
			if !strings.Contains(result.Reason, "held no rows for the requested subjects") {
				t.Fatalf("result.Reason = %q, want it to name the plain absence", result.Reason)
			}
		})
	}
}

// TestQueryVersionMovedPastTheHealthFreshnessWindowBump pins the CURRENT
// query version away from the specific prior literal a period-delta
// comparison must never be served under -- a candidate saved under that
// prior version never issued the second as-of read the comparison depends
// on. Every other test in this package reads the exported constant rather
// than a re-spelled literal, which is correct for NOT hardcoding an
// arbitrary string, but it also means a mutation reverting the bump would
// pass every one of them: they would simply compare the (reverted)
// constant against itself. This test is what would fail: the version must
// have moved past the specific string it was before this comparison
// shipped.
func TestQueryVersionMovedPastTheHealthFreshnessWindowBump(t *testing.T) {
	t.Parallel()
	const versionBeforeThisComparisonShipped = "devhealthfacts.clickhouse.v10"
	if devhealthfacts.QueryVersion == versionBeforeThisComparisonShipped {
		t.Fatalf("QueryVersion = %q, want it moved past %q -- a stored candidate saved under that version never issued the second as-of read a period-delta comparison depends on and must not be served as though it had", devhealthfacts.QueryVersion, versionBeforeThisComparisonShipped)
	}
}

// TestQueryVersionMovedPastTheLegacyTeamInvestmentShape pins the CURRENT query
// version away from the one under which a team's investment fact was the legacy
// per-day rows. Answer reuse keys on this version: a candidate saved under
// v15 carries four day rows and reads "no normalized shares", and must never be
// served for a team whose fact is now the canonical mix.
func TestQueryVersionMovedPastTheLegacyTeamInvestmentShape(t *testing.T) {
	t.Parallel()
	const versionBeforeTheTeamMixShape = "devhealthfacts.clickhouse.v15"
	if devhealthfacts.QueryVersion == versionBeforeTheTeamMixShape {
		t.Fatalf("QueryVersion = %q, want it moved past %q -- an answer stored under that version holds the legacy team day rows and would be reused", devhealthfacts.QueryVersion, versionBeforeTheTeamMixShape)
	}
}

func TestQueryVersionMovedPastTheUnnamedFlowHeadlineWindow(t *testing.T) {
	t.Parallel()
	const versionBeforeFlowHeadlinesNamedTheirWindow = "devhealthfacts.clickhouse.v21"
	if devhealthfacts.QueryVersion == versionBeforeFlowHeadlinesNamedTheirWindow {
		t.Fatalf("QueryVersion = %q, want it moved past %q -- an answer stored under that version carries the flow headline items_started/items_completed whose window is unnamed and would be reused", devhealthfacts.QueryVersion, versionBeforeFlowHeadlinesNamedTheirWindow)
	}
}

func TestQueryVersionMovedPastTheUnfilteredWorkItemMembershipRead(t *testing.T) {
	t.Parallel()
	const versionBeforeMembersCouldBeFilteredByStatus = "devhealthfacts.clickhouse.v31"
	if devhealthfacts.QueryVersion == versionBeforeMembersCouldBeFilteredByStatus {
		t.Fatalf("QueryVersion = %q, want it moved past %q -- a stored work-item member answer saved before the member read took a status filter must not be served as one", devhealthfacts.QueryVersion, versionBeforeMembersCouldBeFilteredByStatus)
	}
}

func TestQueryVersionMovedPastTheScopeAnchorHintShadow(t *testing.T) {
	t.Parallel()
	const versionBeforeAHintedAnchorStoppedShadowingAHandle = "devhealthfacts.clickhouse.v32"
	if devhealthfacts.QueryVersion == versionBeforeAHintedAnchorStoppedShadowingAHandle {
		t.Fatalf("QueryVersion = %q, want it moved past %q -- an answer saved when an exact repository hint shadowed a named pull request answers about the repository alone and must not be reused", devhealthfacts.QueryVersion, versionBeforeAHintedAnchorStoppedShadowingAHandle)
	}
}

func TestQueryVersionMovedPastTheMemberReadWithoutAWindow(t *testing.T) {
	t.Parallel()
	const versionBeforeMembersCouldBeWindowed = "devhealthfacts.clickhouse.v33"
	if devhealthfacts.QueryVersion == versionBeforeMembersCouldBeWindowed {
		t.Fatalf("QueryVersion = %q, want it moved past %q -- a stored work-item member refusal saved before the member read took a window must not be served as one", devhealthfacts.QueryVersion, versionBeforeMembersCouldBeWindowed)
	}
}

func TestQueryVersionMovedPastTheLexicalDeploymentCohort(t *testing.T) {
	t.Parallel()
	const versionBeforeAnchoredDeploymentCohortsHeldToTheirReach = "devhealthfacts.clickhouse.v34"
	if devhealthfacts.QueryVersion == versionBeforeAnchoredDeploymentCohortsHeldToTheirReach {
		t.Fatalf("QueryVersion = %q, want it moved past %q -- an answer saved before a named anchor's deployment cohort was held to the anchor's reach holds deployments the question text matched across the organization and must not be reused", devhealthfacts.QueryVersion, versionBeforeAnchoredDeploymentCohortsHeldToTheirReach)
	}
}

func TestQueryVersionMovedPastTheIssueFirstProjectWalk(t *testing.T) {
	t.Parallel()
	const versionBeforeTheProjectWalkReadLinksFirst = "devhealthfacts.clickhouse.v36"
	if devhealthfacts.QueryVersion == versionBeforeTheProjectWalkReadLinksFirst {
		t.Fatalf("QueryVersion = %q, want it moved past %q -- an answer saved when the project walk read issues before links holds a cut or empty answer for a project whose links sort past the budget and must not be reused", devhealthfacts.QueryVersion, versionBeforeTheProjectWalkReadLinksFirst)
	}
}

func TestQueryVersionMovedPastTheTwoHopAnchorDeploymentReach(t *testing.T) {
	t.Parallel()
	const versionBeforeTheDirectedAnchorReach = "devhealthfacts.clickhouse.v39"
	if devhealthfacts.QueryVersion == versionBeforeTheDirectedAnchorReach {
		t.Fatalf("QueryVersion = %q, want it moved past %q -- an answer saved when a named team's deployments came from the generic two-hop walk can hold an empty cohort and must not be reused", devhealthfacts.QueryVersion, versionBeforeTheDirectedAnchorReach)
	}
}

func TestQueryVersionMovedPastUnwindowedCurrentWorkItemMembers(t *testing.T) {
	t.Parallel()
	const versionBeforeCallerWindowReachedMembers = "devhealthfacts.clickhouse.v40"
	if devhealthfacts.QueryVersion == versionBeforeCallerWindowReachedMembers {
		t.Fatalf("QueryVersion = %q, want it moved past %q -- an answer saved before a committed window reached the work-item members holds members the period never filtered and must not be reused", devhealthfacts.QueryVersion, versionBeforeCallerWindowReachedMembers)
	}
}

func TestQueryVersionMovedPastTheProximityOwnershipTeams(t *testing.T) {
	t.Parallel()
	const versionBeforeALabelNamedRepositoryRoutedOwnership = "devhealthfacts.clickhouse.v41"
	if devhealthfacts.QueryVersion == versionBeforeALabelNamedRepositoryRoutedOwnership {
		t.Fatalf("QueryVersion = %q, want it moved past %q -- an answer saved when the teams of a label-named repository came from graph proximity and the question text holds teams that do not own it and must not be reused", devhealthfacts.QueryVersion, versionBeforeALabelNamedRepositoryRoutedOwnership)
	}
}

func TestQueryVersionMovedPastTheClauseOnlyMemberTimeRole(t *testing.T) {
	t.Parallel()
	for _, versionBeforeTheNounPhraseRole := range []string{"devhealthfacts.clickhouse.v44", "devhealthfacts.clickhouse.v45", "devhealthfacts.clickhouse.v46"} {
		if devhealthfacts.QueryVersion != versionBeforeTheNounPhraseRole {
			continue
		}
		t.Fatalf("QueryVersion = %q, want it moved past %q -- an answer saved when a modifier of the item noun made the member time role ambiguous holds a refusal and must not be reused", devhealthfacts.QueryVersion, versionBeforeTheNounPhraseRole)
	}
}

func TestQueryVersionMovedPastTheArbitraryRowLimitCut(t *testing.T) {
	t.Parallel()
	for _, versionBeforeTheTotalOrder := range []string{"devhealthfacts.clickhouse.v47", "devhealthfacts.clickhouse.v48", "devhealthfacts.clickhouse.v49"} {
		if devhealthfacts.QueryVersion != versionBeforeTheTotalOrder {
			continue
		}
		t.Fatalf("QueryVersion = %q, want it moved past %q -- an answer saved when a read cut at the row limit without a total order can hold an arbitrary subset of the matching rows and must not be reused", devhealthfacts.QueryVersion, versionBeforeTheTotalOrder)
	}
}

func TestQueryVersionMovedPastTheWithheldLabelNamedRepositoryCount(t *testing.T) {
	t.Parallel()
	for _, versionBeforeTheLabelCount := range []string{"devhealthfacts.clickhouse.v50", "devhealthfacts.clickhouse.v51", "devhealthfacts.clickhouse.v52"} {
		if devhealthfacts.QueryVersion != versionBeforeTheLabelCount {
			continue
		}
		t.Fatalf("QueryVersion = %q, want it moved past %q -- an answer saved when a count over a repository named by its label was withheld must not be reused", devhealthfacts.QueryVersion, versionBeforeTheLabelCount)
	}
}

func TestQueryVersionMovedPastTheCopulaStatusMemberTimeRole(t *testing.T) {
	t.Parallel()
	for _, versionBeforeTheCopulaStatus := range []string{"devhealthfacts.clickhouse.v47", "devhealthfacts.clickhouse.v48", "devhealthfacts.clickhouse.v49", "devhealthfacts.clickhouse.v50", "devhealthfacts.clickhouse.v51", "devhealthfacts.clickhouse.v52", "devhealthfacts.clickhouse.v53"} {
		if devhealthfacts.QueryVersion == versionBeforeTheCopulaStatus {
			t.Fatalf("QueryVersion = %q, want it moved past %q -- an answer saved when a status after a present copula made the member time role ambiguous holds a refusal and must not be reused", devhealthfacts.QueryVersion, versionBeforeTheCopulaStatus)
		}
	}
}

func TestQueryVersionMovedPastTheSuppliedRangeOnAStatedPeriod(t *testing.T) {
	t.Parallel()
	for _, versionBeforeTheStatedPeriodAxis := range []string{"devhealthfacts.clickhouse.v50", "devhealthfacts.clickhouse.v51", "devhealthfacts.clickhouse.v52", "devhealthfacts.clickhouse.v53", "devhealthfacts.clickhouse.v54"} {
		if devhealthfacts.QueryVersion == versionBeforeTheStatedPeriodAxis {
			t.Fatalf("QueryVersion = %q, want it moved past %q -- an answer saved when a supplied range kept a stated trailing period off the current axis ran with no window and must not be reused", devhealthfacts.QueryVersion, versionBeforeTheStatedPeriodAxis)
		}
	}
}

func TestQueryVersionMovedPastTheDraftStatusAnswerHead(t *testing.T) {
	t.Parallel()
	for _, versionBeforeTheServedStatusHead := range []string{"devhealthfacts.clickhouse.v54", "devhealthfacts.clickhouse.v55", "devhealthfacts.clickhouse.v56", "devhealthfacts.clickhouse.v57", "devhealthfacts.clickhouse.v58", "devhealthfacts.clickhouse.v59"} {
		if devhealthfacts.QueryVersion == versionBeforeTheServedStatusHead {
			t.Fatalf("QueryVersion = %q, want it moved past %q -- an answer saved with a head stating the model draft status must not be reused", devhealthfacts.QueryVersion, versionBeforeTheServedStatusHead)
		}
	}
}

func TestQueryVersionMovedPastTheRelatesToDeploymentWalk(t *testing.T) {
	t.Parallel()
	for _, versionBeforeTheWalkReadTheLinkOfRecord := range []string{"devhealthfacts.clickhouse.v54", "devhealthfacts.clickhouse.v55", "devhealthfacts.clickhouse.v56", "devhealthfacts.clickhouse.v57", "devhealthfacts.clickhouse.v58", "devhealthfacts.clickhouse.v59", "devhealthfacts.clickhouse.v60", "devhealthfacts.clickhouse.v61", "devhealthfacts.clickhouse.v62", "devhealthfacts.clickhouse.v63", "devhealthfacts.clickhouse.v64", "devhealthfacts.clickhouse.v65", "devhealthfacts.clickhouse.v66"} {
		if devhealthfacts.QueryVersion == versionBeforeTheWalkReadTheLinkOfRecord {
			t.Fatalf("QueryVersion = %q, want it moved past %q -- an answer saved when the deployment walk read RELATES_TO between work items holds the deployments of that topology and must not be reused", devhealthfacts.QueryVersion, versionBeforeTheWalkReadTheLinkOfRecord)
		}
	}
}

func TestQueryVersionMovedPastTheOneWindowSeriesAndComparison(t *testing.T) {
	t.Parallel()
	for _, versionBeforeThePeriodShape := range []string{"devhealthfacts.clickhouse.v55", "devhealthfacts.clickhouse.v56", "devhealthfacts.clickhouse.v57", "devhealthfacts.clickhouse.v58", "devhealthfacts.clickhouse.v59", "devhealthfacts.clickhouse.v60", "devhealthfacts.clickhouse.v61", "devhealthfacts.clickhouse.v62", "devhealthfacts.clickhouse.v63"} {
		if devhealthfacts.QueryVersion == versionBeforeThePeriodShape {
			t.Fatalf("QueryVersion = %q, want it moved past %q -- an answer saved when a series or a period comparison ran as one current-state window must not be reused", devhealthfacts.QueryVersion, versionBeforeThePeriodShape)
		}
	}
}

func TestQueryVersionMovedPastTheRefusedRepositoryWorkItemAnchor(t *testing.T) {
	t.Parallel()
	for _, versionBeforeTheRepositoryWalk := range []string{"devhealthfacts.clickhouse.v65", "devhealthfacts.clickhouse.v66", "devhealthfacts.clickhouse.v67"} {
		if devhealthfacts.QueryVersion == versionBeforeTheRepositoryWalk {
			t.Fatalf("QueryVersion = %q, want it moved past %q -- an answer saved when the work items of a repository were refused holds that refusal and must not be reused", devhealthfacts.QueryVersion, versionBeforeTheRepositoryWalk)
		}
	}
}

func TestQueryVersionMovedPastTheOwnRepositoryScope(t *testing.T) {
	t.Parallel()
	for _, versionBeforeTheScopeFollowedTheLink := range []string{"devhealthfacts.clickhouse.v66", "devhealthfacts.clickhouse.v67", "devhealthfacts.clickhouse.v68", "devhealthfacts.clickhouse.v69", "devhealthfacts.clickhouse.v70", "devhealthfacts.clickhouse.v71"} {
		if devhealthfacts.QueryVersion == versionBeforeTheScopeFollowedTheLink {
			t.Fatalf("QueryVersion = %q, want it moved past %q -- an answer saved when a requested repository scope was tested on a work item's own repository holds the old relation and must not be reused", devhealthfacts.QueryVersion, versionBeforeTheScopeFollowedTheLink)
		}
	}
}

func TestQueryVersionMovedPastTheGraphLagLabelCount(t *testing.T) {
	t.Parallel()
	const prefix = "devhealthfacts.clickhouse.v"
	if !strings.HasPrefix(devhealthfacts.QueryVersion, prefix) {
		t.Fatalf("QueryVersion = %q, want the %q form", devhealthfacts.QueryVersion, prefix)
	}
	number, err := strconv.Atoi(strings.TrimPrefix(devhealthfacts.QueryVersion, prefix))
	if err != nil {
		t.Fatalf("QueryVersion = %q: %v", devhealthfacts.QueryVersion, err)
	}
	if number < 149 {
		t.Fatalf("QueryVersion = %q, want v149 or later -- an answer saved when a label-named repository count was withheld over a same-label claimant missing from the graph holds that refusal and must not be reused", devhealthfacts.QueryVersion)
	}
}

func TestQueryVersionMovedPastTheTruncatedSearchLabelCount(t *testing.T) {
	t.Parallel()
	const prefix = "devhealthfacts.clickhouse.v"
	number, err := strconv.Atoi(strings.TrimPrefix(devhealthfacts.QueryVersion, prefix))
	if err != nil {
		t.Fatalf("QueryVersion = %q: %v", devhealthfacts.QueryVersion, err)
	}
	if number < 153 {
		t.Fatalf("QueryVersion = %q, want v153 or later -- an answer saved when a label-named repository count was withheld after a truncated lexical search holds that refusal and must not be reused", devhealthfacts.QueryVersion)
	}
}

func TestQueryVersionMovedPastTheZeroOwnerCount(t *testing.T) {
	t.Parallel()
	const prefix = "devhealthfacts.clickhouse.v"
	number, err := strconv.Atoi(strings.TrimPrefix(devhealthfacts.QueryVersion, prefix))
	if err != nil {
		t.Fatalf("QueryVersion = %q: %v", devhealthfacts.QueryVersion, err)
	}
	if number < 157 {
		t.Fatalf("QueryVersion = %q, want v157 or later -- an answer saved when a zero-owner repository count was unavailable holds that refusal and must not be reused", devhealthfacts.QueryVersion)
	}
}

// TestQueryVersionMovedPastThePriorReadFailedBump pins the CURRENT query
// version away from v146 (main before this fix), under which a prior-period health read whose
// provider did not complete was served as unknown_prior (CHAOS-7404). Answer
// reuse keys on this version, so a candidate saved under v146 must never be
// served.
func TestQueryVersionMovedPastThePriorReadFailedBump(t *testing.T) {
	t.Parallel()
	const versionBeforeThePriorReadFailedFix = "devhealthfacts.clickhouse.v146"
	if devhealthfacts.QueryVersion == versionBeforeThePriorReadFailedFix {
		t.Fatalf("QueryVersion = %q, want it moved past %q -- an answer stored under that version may serve a false unknown_prior", devhealthfacts.QueryVersion, versionBeforeThePriorReadFailedFix)
	}
}

func TestQueryVersionMovedPastTheSelectorScopeKey(t *testing.T) {
	t.Parallel()
	const prefix = "devhealthfacts.clickhouse.v"
	number, err := strconv.Atoi(strings.TrimPrefix(devhealthfacts.QueryVersion, prefix))
	if err != nil {
		t.Fatalf("QueryVersion = %q: %v", devhealthfacts.QueryVersion, err)
	}
	if number < 153 {
		t.Fatalf("QueryVersion = %q, want v153 or later -- an answer saved before project and team selectors were part of the reuse key carries no selector identity and must not be reused", devhealthfacts.QueryVersion)
	}
}

func TestQueryVersionMovedPastTheProjectStatusDrivers(t *testing.T) {
	t.Parallel()
	const prefix = "devhealthfacts.clickhouse.v"
	number, err := strconv.Atoi(strings.TrimPrefix(devhealthfacts.QueryVersion, prefix))
	if err != nil {
		t.Fatalf("QueryVersion = %q: %v", devhealthfacts.QueryVersion, err)
	}
	if number < 190 {
		t.Fatalf("QueryVersion = %q, want v190 or later -- an answer saved before a project status answer carried drivers must not be reused", devhealthfacts.QueryVersion)
	}
}

func TestQueryVersionMovedPastTheTeamBlockersDrivers(t *testing.T) {
	t.Parallel()
	const prefix = "devhealthfacts.clickhouse.v"
	number, err := strconv.Atoi(strings.TrimPrefix(devhealthfacts.QueryVersion, prefix))
	if err != nil {
		t.Fatalf("QueryVersion = %q: %v", devhealthfacts.QueryVersion, err)
	}
	if number < 199 {
		t.Fatalf("QueryVersion = %q, want v199 or later -- an answer saved before a team blockers answer carried drivers must not be reused", devhealthfacts.QueryVersion)
	}
}

func TestQueryVersionMovedPastTheStatusWithoutTimeInState(t *testing.T) {
	t.Parallel()
	for _, before := range []string{"devhealthfacts.clickhouse.v157", "devhealthfacts.clickhouse.v158", "devhealthfacts.clickhouse.v159", "devhealthfacts.clickhouse.v160", "devhealthfacts.clickhouse.v161", "devhealthfacts.clickhouse.v162", "devhealthfacts.clickhouse.v163", "devhealthfacts.clickhouse.v164", "devhealthfacts.clickhouse.v165", "devhealthfacts.clickhouse.v166", "devhealthfacts.clickhouse.v167", "devhealthfacts.clickhouse.v168", "devhealthfacts.clickhouse.v169", "devhealthfacts.clickhouse.v170", "devhealthfacts.clickhouse.v171", "devhealthfacts.clickhouse.v172", "devhealthfacts.clickhouse.v173", "devhealthfacts.clickhouse.v174", "devhealthfacts.clickhouse.v175", "devhealthfacts.clickhouse.v176", "devhealthfacts.clickhouse.v177", "devhealthfacts.clickhouse.v178", "devhealthfacts.clickhouse.v179", "devhealthfacts.clickhouse.v180", "devhealthfacts.clickhouse.v181"} {
		if devhealthfacts.QueryVersion != before {
			continue
		}
		t.Fatalf("QueryVersion = %q, want it moved past v167 -- an answer saved with a status fact that carries no time in the current status must not be reused", devhealthfacts.QueryVersion)
	}
}

// A QueryVersion bump also bumps currentQueryVersionNumber below.
func TestQueryVersionMovedPastTheThreeCopyLandscape(t *testing.T) {
	t.Parallel()
	const prefix = "devhealthfacts.clickhouse.v"
	const currentQueryVersionNumber = 292
	number, err := strconv.Atoi(strings.TrimPrefix(devhealthfacts.QueryVersion, prefix))
	if err != nil {
		t.Fatalf("QueryVersion = %q: %v", devhealthfacts.QueryVersion, err)
	}
	if number < currentQueryVersionNumber {
		t.Fatalf("QueryVersion = %q, want v%d or later -- a stamp must never decrease: an answer saved under a later stamp must not be reused", devhealthfacts.QueryVersion, currentQueryVersionNumber)
	}
}

func TestQueryVersionMovedPastTheOverlapInvestmentWindow(t *testing.T) {
	t.Parallel()
	const prefix = "devhealthfacts.clickhouse.v"
	number, err := strconv.Atoi(strings.TrimPrefix(devhealthfacts.QueryVersion, prefix))
	if err != nil {
		t.Fatalf("QueryVersion = %q: %v", devhealthfacts.QueryVersion, err)
	}
	if number < 244 {
		t.Fatalf("QueryVersion = %q, want v244 or later -- an answer saved when an Investment read counted a work unit in every window it overlapped must not be reused", devhealthfacts.QueryVersion)
	}
}

func TestQueryVersionMovedPastTheUnresolvedCandidateReceipt(t *testing.T) {
	t.Parallel()
	const prefix = "devhealthfacts.clickhouse.v"
	number, err := strconv.Atoi(strings.TrimPrefix(devhealthfacts.QueryVersion, prefix))
	if err != nil {
		t.Fatalf("QueryVersion = %q: %v", devhealthfacts.QueryVersion, err)
	}
	if number < 245 {
		t.Fatalf("QueryVersion = %q, want v245 or later -- an answer saved when a redeemed candidate receipt left the subject unresolved must not be reused", devhealthfacts.QueryVersion)
	}
}

func TestQueryVersionMovedPastTheCommitmentDueDateTable(t *testing.T) {
	t.Parallel()
	const prefix = "devhealthfacts.clickhouse.v"
	number, err := strconv.Atoi(strings.TrimPrefix(devhealthfacts.QueryVersion, prefix))
	if err != nil {
		t.Fatalf("QueryVersion = %q: %v", devhealthfacts.QueryVersion, err)
	}
	if number < 246 {
		t.Fatalf("QueryVersion = %q, want v246 or later -- an answer saved when a commitment fact had no due date table must not be reused", devhealthfacts.QueryVersion)
	}
}

func TestQueryVersionMovedPastTheProjectPopulationRead(t *testing.T) {
	t.Parallel()
	const prefix = "devhealthfacts.clickhouse.v"
	number, err := strconv.Atoi(strings.TrimPrefix(devhealthfacts.QueryVersion, prefix))
	if err != nil {
		t.Fatalf("QueryVersion = %q: %v", devhealthfacts.QueryVersion, err)
	}
	if number < 247 {
		t.Fatalf("QueryVersion = %q, want v247 or later -- an answer saved when a project past the shared scan budget was omitted must not be reused", devhealthfacts.QueryVersion)
	}
}

func TestQueryVersionMovedPastTheGraphQLQueryPageCut(t *testing.T) {
	t.Parallel()
	const prefix = "devhealthfacts.clickhouse.v"
	number, err := strconv.Atoi(strings.TrimPrefix(devhealthfacts.QueryVersion, prefix))
	if err != nil {
		t.Fatalf("QueryVersion = %q: %v", devhealthfacts.QueryVersion, err)
	}
	if number < 248 {
		t.Fatalf("QueryVersion = %q, want v248 or later -- an answer saved when an over-budget graphql_query list was refused must not be reused", devhealthfacts.QueryVersion)
	}
}

func TestQueryVersionMovedPastTheCIRunLabel(t *testing.T) {
	t.Parallel()
	const prefix = "devhealthfacts.clickhouse.v"
	number, err := strconv.Atoi(strings.TrimPrefix(devhealthfacts.QueryVersion, prefix))
	if err != nil {
		t.Fatalf("QueryVersion = %q: %v", devhealthfacts.QueryVersion, err)
	}
	if number < 249 {
		t.Fatalf("QueryVersion = %q, want v249 or later -- an answer saved when a CI run label read \"CI CI #run\" must not be reused", devhealthfacts.QueryVersion)
	}
}

func TestQueryVersionMovedPastTheProjectLinkTierCover(t *testing.T) {
	t.Parallel()
	const prefix = "devhealthfacts.clickhouse.v"
	number, err := strconv.Atoi(strings.TrimPrefix(devhealthfacts.QueryVersion, prefix))
	if err != nil {
		t.Fatalf("QueryVersion = %q: %v", devhealthfacts.QueryVersion, err)
	}
	if number < 250 {
		t.Fatalf("QueryVersion = %q, want v250 or later -- an answer saved when a lower-tier link a native link covers was served, or two providers' project roots collapsed, must not be reused", devhealthfacts.QueryVersion)
	}
}

func TestQueryVersionMovedPastTheRefusalFallback(t *testing.T) {
	t.Parallel()
	const prefix = "devhealthfacts.clickhouse.v"
	number, err := strconv.Atoi(strings.TrimPrefix(devhealthfacts.QueryVersion, prefix))
	if err != nil {
		t.Fatalf("QueryVersion = %q: %v", devhealthfacts.QueryVersion, err)
	}
	if number < 251 {
		t.Fatalf("QueryVersion = %q, want v251 or later -- an answer saved when a fallback model served a question the primary model refused must not be reused", devhealthfacts.QueryVersion)
	}
}

// The wording of a failed fact read changed (a budget stop of a whole-organization
// statement gives no advice to narrow; a contended read did not complete). An
// answer saved under v292 holds the old wording and must not be reused, so the
// version is v293 or later: a version below it (v291, v290) would also reuse it.
func TestQueryVersionMovedPastTheFailedReadWording(t *testing.T) {
	t.Parallel()
	const prefix = "devhealthfacts.clickhouse.v"
	number, err := strconv.Atoi(strings.TrimPrefix(devhealthfacts.QueryVersion, prefix))
	if err != nil {
		t.Fatalf("QueryVersion = %q: %v", devhealthfacts.QueryVersion, err)
	}
	if number < 293 {
		t.Fatalf("QueryVersion = %q, want v293 or later -- an answer saved under v292 holds the old failed-read wording and must not be reused", devhealthfacts.QueryVersion)
	}
}

func TestQueryVersionMovedPastTheWorkFactWithoutTimes(t *testing.T) {
	t.Parallel()
	const prefix = "devhealthfacts.clickhouse.v"
	number, err := strconv.Atoi(strings.TrimPrefix(devhealthfacts.QueryVersion, prefix))
	if err != nil {
		t.Fatalf("QueryVersion = %q: %v", devhealthfacts.QueryVersion, err)
	}
	if number < 301 {
		t.Fatalf("QueryVersion = %q, want v301 or later -- an answer saved under v300 has a work fact without created_at and updated_at and must not be reused", devhealthfacts.QueryVersion)
	}
}

func TestQueryVersionMovedPastRequiredChildrenWithRemovedLinks(t *testing.T) {
	t.Parallel()
	const prefix = "devhealthfacts.clickhouse.v"
	number, err := strconv.Atoi(strings.TrimPrefix(devhealthfacts.QueryVersion, prefix))
	if err != nil {
		t.Fatalf("QueryVersion = %q: %v", devhealthfacts.QueryVersion, err)
	}
	if number < 302 {
		t.Fatalf("QueryVersion = %q, want v302 or later -- an answer saved under v301 may name a removed required_children link", devhealthfacts.QueryVersion)
	}
}
