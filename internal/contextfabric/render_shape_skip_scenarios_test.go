package contextfabric

import (
	"fmt"
	"strings"

	contractsv1 "github.com/full-chaos/dev-health-acr/internal/contracts/v1"
)

// RenderShapeSkipScenario is one run of the real selector and the decision
// record it wrote. Direct marks a reason no input of SelectRenderShapes reaches
// today: the producing helper is called itself.
type RenderShapeSkipScenario struct {
	Name   string
	Event  RenderShapeSelectionEvent
	Direct bool
}

type skipScenarioInput struct {
	name    string
	result  InvestigationResult
	frame   *QuestionFrame
	options RenderShapeOptions
}

// RenderShapeSkipScenarios drives SelectRenderShapes through one scenario for
// every skip the rules can write. It is exported for the certify test in the
// external package.
func RenderShapeSkipScenarios() []RenderShapeSkipScenario {
	var inputs []skipScenarioInput
	add := func(name string, result InvestigationResult, frame *QuestionFrame, options RenderShapeOptions) {
		inputs = append(inputs, skipScenarioInput{name, result, frame, options})
	}

	// Cohort and dated-fact trend rules.
	cohort := func(edit func(*InvestigationResult)) InvestigationResult {
		result := declaredTrendAnswer()
		edit(&result)
		return result
	}
	frameOf := func(result InvestigationResult) *QuestionFrame { return frameForRenderFixture(result) }
	for name, edit := range map[string]func(*InvestigationResult){
		"cohort: not cohort intent": func(r *InvestigationResult) { r.Interpretation.Shape = contractsv1.ContextFabricShapeSingleSubject },
		"cohort: no ranked member": func(r *InvestigationResult) {
			m := &r.Cohort.Members[0]
			m.RankingComputed, m.Score, m.AttentionRank, m.Drivers = false, nil, 0, nil
		},
		"cohort: no drivers": func(r *InvestigationResult) {
			r.Cohort.Members[0].Score = renderFloat(0)
			r.Cohort.Members[0].Drivers = nil
		},
		"cohort: too many signals": func(r *InvestigationResult) {
			var drivers []contractsv1.ContextFabricCohortMemberDriver
			for i := range contractsv1.ContextFabricRenderSeriesMaxCount + 1 {
				drivers = append(drivers, contractsv1.ContextFabricCohortMemberDriver{Signal: fmt.Sprintf("signal.s%d", i), Value: 1, Weight: 1, WeightContributed: 1})
			}
			r.Cohort.Members[0].Drivers = drivers
			r.Cohort.Members[0].Score = renderFloat(float64(len(drivers)))
		},
		"cohort: plan authorizes only a table": func(r *InvestigationResult) {
			r.AnswerPlan = &contractsv1.ContextFabricAnswerPlan{
				Family: contractsv1.ContextFabricQuestionFamilyGroupedCohortStatus, FamilySource: contractsv1.ContextFabricQuestionFamilySourceFallback,
				FamilyVersion: "v1", RenderKinds: []contractsv1.ContextFabricRenderKind{contractsv1.ContextFabricRenderKindTable},
			}
		},
		"trend: declared, not a time series": func(r *InvestigationResult) {
			r.ClaimedFacts[0].Table.Shape = contractsv1.ContextFabricFactTableShapeBreakdown
		},
		"trend: field is not a measure": func(r *InvestigationResult) { r.ClaimedFacts[0].Field = "not_a_measure" },
		"trend: measure is not a quantity": func(r *InvestigationResult) {
			r.ClaimedFacts[0].Table.Measures = []string{"coverage_ratio", "severity"}
			for i := range r.ClaimedFacts[0].Rows {
				r.ClaimedFacts[0].Rows[i].Fields["severity"] = renderScalarString("elevated")
			}
		},
		"trend: axis is not an instant": func(r *InvestigationResult) {
			for i := range r.ClaimedFacts[0].Rows {
				r.ClaimedFacts[0].Rows[i].Fields["day"] = renderScalarString("week " + string(rune('a'+i)))
			}
		},
	} {
		result := cohort(edit)
		add(name, result, frameOf(result), RenderShapeOptions{})
	}
	undeclared := chrisTeamsAnswer()
	add("trend: undeclared table", undeclared, frameOf(undeclared), RenderShapeOptions{})

	// Investment theme share (treemap) and sunburst, which one answer shares.
	themeEdits := map[string]func(*InvestigationResult){
		"theme: unrelated family":    func(r *InvestigationResult) { r.AnswerPlan.Family = QuestionFamilySubjectInvestigation },
		"theme: no table claim":      func(r *InvestigationResult) { r.ClaimedFacts = nil },
		"theme: cohort answer":       func(r *InvestigationResult) { r.Cohort = &Cohort{} },
		"theme: subject kind":        func(r *InvestigationResult) { r.ClaimedFacts[0].Subject.Kind = contractsv1.ContextFabricSubjectProject },
		"theme: table cut":           func(r *InvestigationResult) { r.ClaimedFacts[0].Rows = r.ClaimedFacts[0].Rows[:2] },
		"theme: row without a theme": func(r *InvestigationResult) { delete(r.ClaimedFacts[0].Rows[1].Fields, "theme") },
		"theme: one part": func(r *InvestigationResult) {
			value := 0.0
			r.ClaimedFacts[0].Rows[1].Fields["share"] = ScalarValue{Number: &value}
		},
		"theme: not plan authorized": func(r *InvestigationResult) {
			r.AnswerPlan.RenderKinds = []contractsv1.ContextFabricRenderKind{contractsv1.ContextFabricRenderKindTable}
		},
		"theme: two breakdowns": func(r *InvestigationResult) {
			second := themeShareResultFor(contractsv1.ContextFabricSubjectRepository, 0.5, 0.5).ClaimedFacts[0]
			second.ClaimID = "claim_theme_share_second"
			second.Subject.CanonicalID = "subject:two"
			r.ClaimedFacts = append(r.ClaimedFacts, second)
		},
	}
	for name, edit := range themeEdits {
		result := themeShareResultFor(contractsv1.ContextFabricSubjectRepository, 0.5, 0.5)
		edit(&result)
		add(name, result, themeShareFrame(), RenderShapeOptions{InvestmentThemeShare: true})
	}
	disabled := themeShareResultFor(contractsv1.ContextFabricSubjectRepository, 0.5, 0.5)
	add("every investment rule off", disabled, themeShareFrame(), RenderShapeOptions{})

	frameWithout := goalFrame(allocationSubject())
	sunburstOn := sunburstOptions()
	for name, tc := range map[string]struct {
		edit  func(*InvestigationResult)
		frame *QuestionFrame
	}{
		"sunburst: frame without the goal": {frame: &frameWithout},
		"sunburst: another field":          {edit: func(r *InvestigationResult) { r.ClaimedFacts[0].Field = "theme_quality" }, frame: themeShareFrame()},
		"sunburst: cut table": {edit: func(r *InvestigationResult) {
			r.ClaimedFacts[0].Rows = r.ClaimedFacts[0].Rows[:14]
		}, frame: themeShareFrame()},
		"sunburst: unknown subcategory": {edit: func(r *InvestigationResult) {
			other := "quality.flaky"
			r.ClaimedFacts[0].Rows[10].Fields["subcategory"] = ScalarValue{String: &other}
		}, frame: themeShareFrame()},
		"sunburst: theme share off the sum": {edit: func(r *InvestigationResult) {
			for _, row := range r.ClaimedFacts[0].Rows {
				if *row.Fields["theme"].String == "quality" {
					off := *row.Fields["theme_share"].Number + 1e-3
					row.Fields["theme_share"] = ScalarValue{Number: &off}
				}
			}
		}, frame: themeShareFrame()},
		"sunburst: single share": {edit: func(r *InvestigationResult) {
			r.ClaimedFacts[0].Rows = subcategoryRows(map[string]float64{"quality.bugfix": 1})
		}, frame: themeShareFrame()},
		"sunburst: two tables": {edit: func(r *InvestigationResult) {
			second := subcategoryClaim(contractsv1.ContextFabricSubjectRepository, subcategoryRows(sunburstShares()))
			second.ClaimID, second.Subject.CanonicalID = "claim_subcategory_share_other", "subject:two"
			r.ClaimedFacts = append(r.ClaimedFacts, second)
		}, frame: themeShareFrame()},
		"sunburst: drawn, so no treemap": {frame: themeShareFrame()},
	} {
		result := sunburstResultFor(contractsv1.ContextFabricSubjectRepository, sunburstShares())
		if tc.edit != nil {
			tc.edit(&result)
		}
		add(name, result, tc.frame, sunburstOn)
	}

	// Repository flow (sankey).
	teams := goalFrame(SubjectExpression{Kind: SubjectExpressionChildrenOfScope, Scoped: &ScopedSetExpression{
		AnchorTerms: []string{"Platform"}, MemberKind: contractsv1.ContextFabricSubjectTeam,
	}}, GoalAllocateInvestment)
	flowLinks := func(repositories int) []repositoryFlowLink {
		var links []repositoryFlowLink
		for index := range repositories {
			links = append(links, repositoryFlowLink{fmt.Sprintf("repository:r%02d", index), fmt.Sprintf("acme/r%02d", index), ThemeFeatureDelivery, 1})
		}
		return links
	}
	for name, tc := range map[string]struct {
		frame *QuestionFrame
		edit  func(*InvestigationResult)
		links []repositoryFlowLink
	}{
		"flow: not a repository question": {frame: &teams},
		"flow: no table claim": {frame: repositoryFlowFrameOf(), edit: func(r *InvestigationResult) {
			r.ClaimedFacts[0].Table.Field = "theme_breakdown"
		}},
		"flow: two teams' tables": {frame: repositoryFlowFrameOf(), edit: func(r *InvestigationResult) {
			second := repositoryFlowClaimFor("claim_second_team", repositoryFlowLinks())
			second.Subject.CanonicalID = "team:other"
			r.ClaimedFacts = append(r.ClaimedFacts, second)
		}},
		"flow: unprovable": {frame: repositoryFlowFrameOf(), edit: func(r *InvestigationResult) {
			delete(r.ClaimedFacts[0].Rows[0].Fields, "repository_label")
		}},
		"flow: one repository":        {frame: repositoryFlowFrameOf(), links: flowLinks(1)},
		"flow: too many repositories": {frame: repositoryFlowFrameOf(), links: flowLinks(65)},
	} {
		links := tc.links
		if links == nil {
			links = repositoryFlowLinks()
		}
		result := repositoryFlowResult(links)
		if tc.edit != nil {
			tc.edit(&result)
		}
		add(name, result, tc.frame, sankeyOn)
	}

	// Comparison table.
	sides := func(count int) []SubjectRef {
		out := make([]SubjectRef, 0, count)
		for index := range count {
			out = append(out, SubjectRef{Kind: tableAPI.Kind, CanonicalID: "repository:" + strings.Repeat("x", index+1), Label: "x"})
		}
		return out
	}
	for name, edit := range map[string]func(*InvestigationResult, **QuestionFrame, *RenderShapeOptions){
		"comparison: flag off":     func(_ *InvestigationResult, _ **QuestionFrame, o *RenderShapeOptions) { o.ComparisonSideBySide = false },
		"comparison: not explicit": func(r *InvestigationResult, _ **QuestionFrame, _ *RenderShapeOptions) { r.AnswerPlan = nil },
		"comparison: plan authorizes": func(r *InvestigationResult, _ **QuestionFrame, _ *RenderShapeOptions) {
			r.AnswerPlan.RenderKinds = []contractsv1.ContextFabricRenderKind{contractsv1.ContextFabricRenderKindQuadrant}
		},
		"comparison: one side": func(r *InvestigationResult, _ **QuestionFrame, _ *RenderShapeOptions) {
			r.SubjectResolution.Committed = r.SubjectResolution.Committed[:1]
		},
		"comparison: too many sides": func(r *InvestigationResult, _ **QuestionFrame, _ *RenderShapeOptions) {
			r.SubjectResolution.Committed = sides(contractsv1.ContextFabricRenderSeriesMaxCount + 1)
		},
		"comparison: mixed kinds": func(r *InvestigationResult, _ **QuestionFrame, _ *RenderShapeOptions) {
			r.SubjectResolution.Committed[1].Kind = contractsv1.ContextFabricSubjectTeam
		},
		"comparison: kind not charted": func(r *InvestigationResult, _ **QuestionFrame, _ *RenderShapeOptions) {
			r.SubjectResolution.Committed[0].Kind = contractsv1.ContextFabricSubjectWorkItem
			r.SubjectResolution.Committed[1].Kind = contractsv1.ContextFabricSubjectWorkItem
		},
		"comparison: no shared measure": func(r *InvestigationResult, _ **QuestionFrame, _ *RenderShapeOptions) { r.ClaimedFacts = nil },
		"comparison: unprovable table": func(r *InvestigationResult, _ **QuestionFrame, _ *RenderShapeOptions) {
			r.ClaimedFacts[2].Subject.Kind = contractsv1.ContextFabricSubjectTeam
			r.ClaimedFacts[3].Subject.Kind = contractsv1.ContextFabricSubjectTeam
		},
	} {
		result, frame, options := tableResult(), tableFrame(), tableOptions()
		edit(&result, &frame, &options)
		add(name, result, frame, options)
	}

	// Landscape quadrant.
	teamsOf := quadrantTeamFixtures
	day := teamsOf()[0].day
	for name, edit := range map[string]func(*InvestigationResult){
		"landscape: no landscape requirement": func(r *InvestigationResult) {
			r.Interpretation.FactRequirements = []FactRequirement{{Kind: FactFlow}, {Kind: FactMetrics}}
		},
		"landscape: not plan authorized": func(r *InvestigationResult) { r.AnswerPlan = nil },
		"landscape: one team": func(r *InvestigationResult) {
			r.SubjectResolution.Committed = r.SubjectResolution.Committed[:1]
		},
		"landscape: days differ": func(r *InvestigationResult) {
			*r = quadrantResult(append(teamsOf()[:2], quadrantTeamFixture{"gl:full.chaos", "Full Chaos", "2026-07-12", 2, 0, 4})...)
		},
		"landscape: one point": func(r *InvestigationResult) {
			*r = quadrantResult(teamsOf()[0], quadrantTeamFixture{"gh:ops-team", "Ops", day, 1, 900, 12})
		},
		"landscape: unprovable": func(r *InvestigationResult) {
			*r = quadrantResult(teamsOf()[0], quadrantTeamFixture{"gh:ops-team", "Chaos", day, 3, 900, 12})
		},
		"landscape: too many teams": func(r *InvestigationResult) {
			var many []quadrantTeamFixture
			for index := range contractsv1.ContextFabricRenderPointsMaxCount + 1 {
				many = append(many, quadrantTeamFixture{fmt.Sprintf("gh:team-%d", index), fmt.Sprintf("Team %d", index), day, 2, 10, 1})
			}
			*r = quadrantResult(many...)
		},
	} {
		result := quadrantResult(teamsOf()...)
		edit(&result)
		add(name, result, nil, quadrantOn)
	}

	// Completion forecast and its percentiles table.
	rows := forecastDistributionRows([]int64{5, 12}, []float64{0.5, 1})
	other := forecastClaim("claim_forecast_other", forecastDistributionRows([]int64{3}, []float64{1}))
	other.CompletionForecast.WorkScopeID = "scope-b"
	noDistribution := forecastClaim(forecastTestClaim, rows)
	noDistribution.Rows, noDistribution.Table = nil, nil
	badRow := forecastClaim(forecastTestClaim, forecastDistributionRows([]int64{5, 12}, []float64{0.5, 1.5}))
	cohortFrame := &QuestionFrame{
		SubjectExpression: SubjectExpression{Kind: SubjectExpressionDiscoveredKind, Discovered: &DiscoveredSetExpression{MemberKind: contractsv1.ContextFabricSubjectTeam}},
		Obligations:       []AnswerObligation{ObligationCompletion},
	}
	add("forecast: a state question", forecastResult(forecastClaim(forecastTestClaim, rows)), forecastFrame(ObligationState), forecastOn)
	add("forecast: two scopes", forecastResult(forecastClaim(forecastTestClaim, rows), other), forecastFrame(ObligationCompletion), forecastOn)
	add("forecast: no distribution", forecastResult(noDistribution), forecastFrame(ObligationCompletion), forecastOn)
	add("forecast: unusable distribution", forecastResult(badRow), forecastFrame(ObligationCompletion), forecastOn)
	add("forecast: a cohort question", forecastResult(forecastClaim(forecastTestClaim, rows)), cohortFrame, forecastOn)
	add("forecast: a curve is drawn", forecastResult(forecastClaim(forecastTestClaim, rows)), forecastFrame(ObligationCompletion), forecastOn)
	bare := noDistribution
	bare.CompletionForecast = forecastSummary(contractsv1.ContextFabricCompletionDistributionNotStored)
	add("forecast: no percentiles", forecastResult(bare), forecastFrame(ObligationCompletion), forecastOn)
	var scopes []ClaimedFact
	for index := range contractsv1.ContextFabricRenderSeriesMaxCount + 1 {
		claim := forecastClaim(fmt.Sprintf("claim_forecast_scope_%d", index), nil)
		claim.Rows, claim.Table = nil, nil
		claim.CompletionForecast = forecastSummary(contractsv1.ContextFabricCompletionDistributionNotStored, 7)
		claim.CompletionForecast.WorkScopeID = fmt.Sprintf("scope-%d", index)
		scopes = append(scopes, claim)
	}
	add("forecast: too many scopes", forecastResult(scopes...), forecastFrame(ObligationCompletion), forecastOn)
	unlabeled := noDistribution
	unlabeled.CompletionForecast = forecastSummary(contractsv1.ContextFabricCompletionDistributionNotStored, 7)
	unlabeled.CompletionForecast.WorkScopeID, unlabeled.Subject.Label = "", ""
	add("forecast: a scope with no label", forecastResult(unlabeled), forecastFrame(ObligationCompletion), forecastOn)

	var out []RenderShapeSkipScenario
	for _, input := range inputs {
		_, event := selectRenderShapes(input.result, input.frame, input.options)
		out = append(out, RenderShapeSkipScenario{Name: input.name, Event: event})
	}

	// No input of SelectRenderShapes spends the shape budget before the trend
	// rule runs, so the rule's own exit is driven.
	budget := declaredTrendAnswer()
	_, omitted, reason := datedFactTrendShapes(budget, contractsv1.ContextFabricRenderShapesMaxCount)
	direct := RenderShapeSelectionEvent{Shape: budget.Interpretation.Shape, TrendsOmitted: omitted}
	direct.skip(contractsv1.ContextFabricRenderRuleDatedFactTrend, reason)
	out = append(out, RenderShapeSkipScenario{Name: "trend: shape budget spent", Event: direct, Direct: true})
	return out
}
