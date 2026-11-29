package contextfabric

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	contractsv1 "github.com/full-chaos/dev-health-acr/internal/contracts/v1"
	"github.com/full-chaos/dev-health-acr/internal/storage"
)

// organizationMemberGraph discovers a member set only for a frame the cohort
// predicate admits, the way the falkorgraph reader does, so a frame no arm can
// build a cohort for reaches the engine with no subject.
type organizationMemberGraph struct {
	retrievalRecordingGraph
	discovered []*QuestionFrame
	// noMembers makes every discovery find no member, as in an organization
	// with nothing synced of the kind.
	noMembers bool
	// committed is a subject resolution committed (a carried hint); the
	// census then does not run, as in the falkorgraph reader.
	committed bool
}

func (g *organizationMemberGraph) DiscoverContext(_ context.Context, _ storage.Principal, request GraphDiscoveryRequest) (GraphContext, error) {
	g.discovered = append(g.discovered, request.Frame)
	graph := g.context
	graph.Cohort = nil
	if request.Frame != nil {
		if kind, _, reason := CohortMemberKindForFrame(*request.Frame); reason == CohortDiscoverable && !g.noMembers && !g.committed {
			graph.Cohort = organizationMembers(kind, 3)
		}
	}
	return graph, nil
}

func organizationMembers(kind SubjectKind, size int) *Cohort {
	members := make([]CohortMember, 0, size)
	for index := 0; index < size; index++ {
		label := fmt.Sprintf("Member %c", rune('A'+index))
		members = append(members, CohortMember{
			Subject:          SubjectRef{Kind: kind, CanonicalID: fmt.Sprintf("%s:org_member_%d", kind, index), Label: label},
			Rank:             index + 1,
			InclusionReasons: []string{"matched"},
		})
	}
	return &Cohort{Kind: kind, Rationale: "scope census match", Members: members, Complete: true}
}

type organizationAnswerRun struct {
	result   InvestigationResult
	graph    *organizationMemberGraph
	subjects [][]SubjectRef
	logs     *engineLoggerCapture
}

// organizationRun is one organization question for runOrganizationQuestionWith.
type organizationRun struct {
	receipt            ModelExecutionReceipt
	proposal           QuestionFrame
	facts              []FactRequirement
	allowClarification bool
	noMembers          bool
	// served are the fact kinds the fact reader returns a readable fact for.
	served []FactKind
	// committed is the subject retrieval commits, when set.
	committed *SubjectRef
	// readErr is the error the fact read returns; the turn then must fail.
	readErr error
}

// runOrganizationQuestion drives Engine.Investigate through the production
// interpreter for one organization-scope proposal and returns the SERVED
// result with what retrieval and the fact read received.
func runOrganizationQuestion(t *testing.T, receipt ModelExecutionReceipt, proposal QuestionFrame, facts []FactRequirement, allowClarification bool) organizationAnswerRun {
	t.Helper()
	return runOrganizationQuestionWith(t, organizationRun{receipt: receipt, proposal: proposal, facts: facts, allowClarification: allowClarification})
}

func runOrganizationQuestionWith(t *testing.T, run0 organizationRun) organizationAnswerRun {
	t.Helper()
	receipt, proposal, facts, allowClarification, noMembers, served := run0.receipt, run0.proposal, run0.facts, run0.allowClarification, run0.noMembers, run0.served
	logs := captureEngineLogger(t)
	receipt.QuestionFrame = &proposal
	graph := &organizationMemberGraph{retrievalRecordingGraph: retrievalRecordingGraph{graphReaderStub: graphReaderStub{
		resolution: SubjectResolution{Candidates: []SubjectCandidate{}, Committed: []SubjectRef{}},
		context: GraphContext{
			Paths: []RelationshipPath{}, DriverCandidates: []DriverJudgment{},
			FactRequirements: []FactRequirement{}, EvidenceRefIDs: []string{},
			Coverage: Coverage{Sources: []SourceObservation{}, DegradedReasons: []string{}},
		},
	}}, noMembers: noMembers}
	if run0.committed != nil {
		graph.committed = true
		graph.resolution = SubjectResolution{Candidates: []SubjectCandidate{}, Committed: []SubjectRef{*run0.committed}}
		graph.bases = provenCommitBases(*run0.committed)
	}
	run := organizationAnswerRun{graph: graph, logs: logs}
	readFacts := factReaderFunc(func(_ context.Context, _ storage.Principal, request CanonicalFactRequest) (CanonicalFactBundle, error) {
		run.subjects = append(run.subjects, append([]SubjectRef(nil), request.Subjects...))
		read := []CanonicalFact{}
		for _, subject := range request.Subjects {
			for _, requirement := range request.Requirements {
				for _, kind := range served {
					if requirement.Kind == kind {
						read = append(read, CanonicalFact{Kind: kind, Subject: subject, Fields: map[string]FactValue{}, SourceState: SourceAvailable, Source: "ops", SourceVersion: "v1"})
					}
				}
			}
		}
		return CanonicalFactBundle{
			Facts: read, Coverage: Coverage{Sources: []SourceObservation{}, DegradedReasons: []string{}},
			Version: "ops-v1", Versions: map[FactKind]string{}, Watermarks: map[FactKind]string{},
		}, run0.readErr
	})
	interpretation := InterpretedQuestion{
		Shape: ShapeOpen, RequestedJudgment: "the current state",
		TimeContext: TimeContext{Axis: TemporalCurrent}, FactRequirements: facts,
	}
	engine, err := NewEngine(EngineDependencies{
		Interpreter: RuntimeQuestionInterpreter{
			Runtime:        fakeModelRuntime{interpreted: interpretation, receipt: receipt},
			Sink:           &fakeReceiptSink{},
			FrameTelemetry: logs.telemetry,
			Requirements:   registryDeriver{},
		},
		Graph: graph,
		Facts: readFacts,
		Synthesizer: synthesizerFunc(func(context.Context, storage.Principal, SynthesisInput) (InvestigationResult, error) {
			return InvestigationResult{
				Status: InvestigationComplete, DirectJudgment: "Assessed.", CurrentState: "Nominal.",
				StrongestPressures: []string{}, Drivers: []DriverJudgment{}, RemainingWork: []Finding{}, ReadinessGaps: []Finding{},
				Paths: []RelationshipPath{}, Conflicts: []Finding{}, Limitations: []string{}, EvidenceRefIDs: []string{},
				ClaimedFacts: []ClaimedFact{}, Coverage: Coverage{Sources: []SourceObservation{}, DegradedReasons: []string{}},
				DeterministicAnswer: "Assessed.", Warnings: []string{},
				Versions: VersionSet{
					Backend: "test", ProjectionVersion: "projection-v1", QueryVersion: "query-v1",
					InterpretationVersion: "interpret-v1", SynthesisVersion: "synthesis-v1",
				},
			}, nil
		}),
		Results:      &staticResultStore{results: map[string]InvestigationResult{}},
		Telemetry:    logs.telemetry,
		Requirements: registryDeriver{},
	}, EngineOptions{
		ServiceVersion: "acr-test",
		Now:            func() time.Time { return time.Unix(600, 0).UTC() },
		NewResultID:    func() string { return "result_organization_answer_01" },
	})
	if err != nil {
		t.Fatalf("NewEngine() error = %v", err)
	}
	request := validInvestigationRequestWithConfirmedWindow()
	request.RequestID = "request_organization_answer_01"
	request.Options.AllowClarification = allowClarification
	run.result, err = engine.Investigate(context.Background(), storage.Principal{OrgID: "org_role"}, request)
	if run0.readErr != nil {
		if !errors.Is(err, ErrFactReadAborted) {
			t.Fatalf("Investigate() error = %v, want the fact read abort", err)
		}
		return run
	}
	if err != nil {
		t.Fatalf("Investigate() error = %v", err)
	}
	return run
}

func organizationProposal(member *SubjectKind, goals ...InvestigationGoal) QuestionFrame {
	return QuestionFrame{
		Goals:             goals,
		SubjectExpression: SubjectExpression{Kind: SubjectExpressionOrganizationScope, Org: &OrganizationScopeExpression{MemberKind: member}},
		Temporal:          TemporalIntentCurrent,
	}
}

// TestOrganizationScopeQuestionsAreAnsweredOverTheOrganizationsMembers drives
// the corpus rows the former organization-scope refusal named (ids only)
// through the production interpreter and the engine: an organization-scope
// question that counts nothing is answered as a survey of the organization's
// own members -- the frame's servable kind, else the requested kind, else
// teams -- and is never refused. A counting question keeps the member census.
func TestOrganizationScopeQuestionsAreAnsweredOverTheOrganizationsMembers(t *testing.T) {
	organization := SubjectOrganization
	project := SubjectProject
	health := []FactRequirement{{Kind: FactHealth}}
	for _, testCase := range []struct {
		cell               string
		requested          SubjectKind
		proposal           QuestionFrame
		allowClarification bool
		wantExpression     SubjectExpressionKind
		wantMember         SubjectKind
	}{
		{
			// corpus row cv-b5-org-health, second turn.
			cell: "cv-b5-org-health: organization member kind", requested: SubjectOrganization,
			proposal: organizationProposal(&organization, GoalAssessState), allowClarification: true,
			wantExpression: SubjectExpressionDiscoveredKind, wantMember: SubjectTeam,
		},
		{
			// corpus row cv-b5-org-health, first turn.
			cell:     "cv-b5-org-health: no member kind",
			proposal: organizationProposal(nil, GoalAssessState), allowClarification: true,
			wantExpression: SubjectExpressionDiscoveredKind, wantMember: SubjectTeam,
		},
		{
			// corpus row cv-c7-org-drivers.
			cell:     "cv-c7-org-drivers: a drivers question",
			proposal: organizationProposal(nil, GoalExplainDrivers), allowClarification: true,
			wantExpression: SubjectExpressionDiscoveredKind, wantMember: SubjectTeam,
		},
		{
			cell:     "a caller that declined clarification is answered the same way",
			proposal: organizationProposal(nil, GoalAssessState), allowClarification: false,
			wantExpression: SubjectExpressionDiscoveredKind, wantMember: SubjectTeam,
		},
		{
			cell:     "a count beside an assessment surveys the counted kind",
			proposal: organizationProposal(&project, GoalCountOrAggregate, GoalAssessState), allowClarification: true,
			wantExpression: SubjectExpressionDiscoveredKind, wantMember: SubjectProject,
		},
		{
			cell: "the requested kind decides when the frame names none", requested: SubjectRepository,
			proposal: organizationProposal(nil, GoalAssessState, GoalExplainDrivers), allowClarification: true,
			wantExpression: SubjectExpressionDiscoveredKind, wantMember: SubjectRepository,
		},
		{
			// The control: a counting question keeps the organization-scope
			// member census it is served by today.
			cell:     "a counting question keeps the member census",
			proposal: organizationProposal(&project, GoalCountOrAggregate), allowClarification: true,
			wantExpression: SubjectExpressionOrganizationScope, wantMember: SubjectProject,
		},
	} {
		t.Run(testCase.cell, func(t *testing.T) {
			receipt := validModelReceiptFixture(ModelOperationInterpret)
			receipt.RequestedSubjectKind = testCase.requested
			run := runOrganizationQuestion(t, receipt, testCase.proposal, health, testCase.allowClarification)
			result := run.result
			t.Logf("served status=%s cohort_kind=%s", result.Status, testCase.wantMember)
			if result.Status == InvestigationNoMatch || result.Status == InvestigationClarificationRequired || result.RefusalBasis != "" {
				t.Fatalf("status/basis = %q/%q, want an answered turn", result.Status, result.RefusalBasis)
			}
			if roleContains(result.Limitations, contractsv1.ContextFabricOrganizationScopeUnsupportedLimitation) {
				t.Fatalf("limitations = %#v carry the retired organization-scope refusal", result.Limitations)
			}
			if len(run.graph.discovered) == 0 {
				t.Fatal("discovery was never called")
			}
			for call, frame := range run.graph.discovered {
				if frame == nil || frame.SubjectExpression.Kind != testCase.wantExpression {
					t.Fatalf("discovery call %d received %+v, want a %s frame", call, frame, testCase.wantExpression)
				}
				if kind, ok := frame.SubjectExpression.MemberKind(); !ok || kind != testCase.wantMember {
					t.Fatalf("discovery call %d member kind = %q, want %q", call, kind, testCase.wantMember)
				}
			}
			if len(run.subjects) == 0 {
				t.Fatal("no fact read ran for the answered turn")
			}
			for _, subject := range run.subjects[0] {
				if subject.Kind != testCase.wantMember {
					t.Fatalf("fact read subjects = %+v, want the %s members", run.subjects[0], testCase.wantMember)
				}
			}
			if result.Cohort == nil || result.Cohort.Kind != testCase.wantMember || len(result.Cohort.Members) != 3 {
				t.Fatalf("served cohort = %+v, want the three %s members", result.Cohort, testCase.wantMember)
			}
			sentence, _ := contractsv1.ContextFabricOrganizationSurveyLimitation(testCase.wantMember)
			survey := testCase.wantExpression == SubjectExpressionDiscoveredKind
			if roleContains(result.Limitations, sentence) != survey {
				t.Fatalf("limitations = %#v, want the %s roll-up sentence present=%v", result.Limitations, testCase.wantMember, survey)
			}
		})
	}
}

// TestAnOrganizationInvestmentQuestionReadsTheOrganizationSubject holds that
// "where is our effort going" reads the organization's own investment fact:
// the organization subject, never a refusal and never a sum over members. The
// served sentence names the fact only when it was read, and the decision line
// records the read.
func TestAnOrganizationInvestmentQuestionReadsTheOrganizationSubject(t *testing.T) {
	for _, testCase := range []struct {
		cell     string
		served   []FactKind
		sentence string
		absent   string
		read     float64
	}{
		{"the organization fact is read", []FactKind{FactInvestment}, contractsv1.ContextFabricOrganizationInvestmentRollUpLimitation, contractsv1.ContextFabricOrganizationFactAbsentLimitation, 1},
		{"no organization fact is found", nil, contractsv1.ContextFabricOrganizationFactAbsentLimitation, contractsv1.ContextFabricOrganizationInvestmentRollUpLimitation, 0},
	} {
		t.Run(testCase.cell, func(t *testing.T) {
			run := runOrganizationQuestionWith(t, organizationRun{
				receipt: validModelReceiptFixture(ModelOperationInterpret), proposal: organizationProposal(nil, GoalAllocateInvestment),
				facts: []FactRequirement{{Kind: FactInvestment}}, allowClarification: true, served: testCase.served,
			})
			result := run.result
			t.Logf("served status=%s", result.Status)
			if result.Status == InvestigationNoMatch || result.Status == InvestigationClarificationRequired || result.RefusalBasis != "" {
				t.Fatalf("status/basis = %q/%q, want an answered turn", result.Status, result.RefusalBasis)
			}
			if !roleContains(result.Limitations, testCase.sentence) || roleContains(result.Limitations, testCase.absent) {
				t.Fatalf("limitations = %#v, want %q and not %q", result.Limitations, testCase.sentence, testCase.absent)
			}
			for call, frame := range run.graph.discovered {
				if frame == nil || frame.SubjectExpression.Kind != SubjectExpressionOrganizationScope {
					t.Fatalf("discovery call %d received %+v, want the organization-scope frame", call, frame)
				}
			}
			want := SubjectRef{Kind: SubjectOrganization, CanonicalID: "organization:org_role", Label: "org_role"}
			if len(run.subjects) == 0 || len(run.subjects[0]) != 1 || run.subjects[0][0] != want {
				t.Fatalf("fact read subjects = %+v, want only %+v", run.subjects, want)
			}
			lines := linesWithMessage(t, run.logs.configured.String(), OrganizationSubjectReadLogMessage)
			if len(lines) != 1 {
				t.Fatalf("organization subject read lines = %d, want 1", len(lines))
			}
			assertRepairLine(t, lines[0], map[string]any{"reason": "investment", "survey_member_kind": "none", "organization_facts_read": testCase.read})
		})
	}
}

// TestTheOrganizationSubjectLineIsEmittedWhenTheFactReadFails holds that a
// turn answered from the organization subject records its decision line even
// when the fact read fails: the failed turn is the one an operator most needs
// the line for.
func TestTheOrganizationSubjectLineIsEmittedWhenTheFactReadFails(t *testing.T) {
	for _, testCase := range []struct {
		cell     string
		proposal QuestionFrame
		facts    []FactRequirement
		reason   string
		member   string
	}{
		{"investment", organizationProposal(nil, GoalAllocateInvestment), []FactRequirement{{Kind: FactInvestment}}, "investment", "none"},
		{"survey with no members", organizationProposal(nil, GoalAssessState, GoalExplainDrivers), []FactRequirement{{Kind: FactHealth}}, "survey_no_members", "team"},
	} {
		t.Run(testCase.cell, func(t *testing.T) {
			run := runOrganizationQuestionWith(t, organizationRun{
				receipt: validModelReceiptFixture(ModelOperationInterpret), proposal: testCase.proposal,
				facts: testCase.facts, allowClarification: true, noMembers: true, readErr: errors.New("fact source down"),
			})
			if len(run.subjects) == 0 {
				t.Fatalf("the fact read never ran")
			}
			lines := linesWithMessage(t, run.logs.configured.String(), OrganizationSubjectReadLogMessage)
			if len(lines) != 1 {
				t.Fatalf("organization subject read lines = %d, want 1", len(lines))
			}
			assertRepairLine(t, lines[0], map[string]any{"reason": testCase.reason, "survey_member_kind": testCase.member, "organization_facts_read": float64(0)})
		})
	}
}

// TestASurveyWhoseRetrievalCommittedASubjectClaimsNoRollUp holds the survey
// sentence to what was served: a carried hint that commits one repository
// replaces the census, so the answer is about that repository and must not
// say it is a roll-up over the organization's members.
func TestASurveyWhoseRetrievalCommittedASubjectClaimsNoRollUp(t *testing.T) {
	committed := SubjectRef{Kind: SubjectRepository, CanonicalID: "repository:hinted", Label: "hinted"}
	receipt := validModelReceiptFixture(ModelOperationInterpret)
	receipt.RequestedSubjectKind = SubjectRepository
	run := runOrganizationQuestionWith(t, organizationRun{
		receipt: receipt, proposal: organizationProposal(nil, GoalAssessState),
		facts: []FactRequirement{{Kind: FactHealth}}, allowClarification: true, committed: &committed,
	})
	result := run.result
	t.Logf("served status=%s", result.Status)
	for _, kind := range []SubjectKind{SubjectTeam, SubjectProject, SubjectRepository, SubjectPullRequest, SubjectIncident} {
		sentence, _ := contractsv1.ContextFabricOrganizationSurveyLimitation(kind)
		if roleContains(result.Limitations, sentence) {
			t.Fatalf("limitations = %#v claim a roll-up over the organization's %ss that was never read", result.Limitations, kind)
		}
	}
	if len(run.subjects) == 0 || len(run.subjects[0]) != 1 || run.subjects[0][0] != committed {
		t.Fatalf("fact read subjects = %+v, want only the committed repository", run.subjects)
	}
}

// TestTheDemoOrganizationQuestionsAreNeverRefused drives the demo set, each
// question as the frame the interpretation prompt asks for, through the
// production interpreter and the engine: every one is served, none ends in
// no_match or a clarification, and every roll-up names its basis. The model
// is a fixture: the frames are what the prompt rules state for each question,
// including the system -> repository kind word.
func TestTheDemoOrganizationQuestionsAreNeverRefused(t *testing.T) {
	repository := SubjectRepository
	for _, testCase := range []struct {
		question  string
		requested SubjectKind
		frame     QuestionFrame
		facts     []FactRequirement
		basis     string
	}{
		{
			question: "what is our biggest delivery risk",
			frame:    organizationProposal(nil, GoalAssessState, GoalExplainDrivers),
			facts:    []FactRequirement{{Kind: FactHealth}, {Kind: FactFlow}},
			basis:    contractsv1.ContextFabricOrganizationSurveyTeamLimitation,
		},
		{
			question: "where is delivery stuck across the org", requested: SubjectOrganization,
			frame: organizationProposal(nil, GoalAssessState, GoalExplainDrivers),
			facts: []FactRequirement{{Kind: FactFlow}, {Kind: FactBlockers}},
			basis: contractsv1.ContextFabricOrganizationSurveyTeamLimitation,
		},
		{
			question: "which systems are most at risk (read as an organization question)", requested: SubjectRepository,
			frame: organizationProposal(nil, GoalAssessState),
			facts: []FactRequirement{{Kind: FactHealth}},
			basis: contractsv1.ContextFabricOrganizationSurveyRepositoryLimitation,
		},
		{
			question: "which systems are most at risk (read as a repository cohort)", requested: SubjectRepository,
			frame: QuestionFrame{Goals: []InvestigationGoal{GoalAssessState, GoalRankOrSurvey}, SubjectExpression: discoveredExpression(SubjectRepository), Temporal: TemporalIntentCurrent},
			facts: []FactRequirement{{Kind: FactHealth}},
		},
		{
			question: "how is the org investing its effort", requested: SubjectOrganization,
			frame: organizationProposal(nil, GoalAllocateInvestment),
			facts: []FactRequirement{{Kind: FactInvestment}},
			basis: contractsv1.ContextFabricOrganizationInvestmentRollUpLimitation,
		},
		{
			question: "how many repositories are in the organization", requested: SubjectRepository,
			frame: organizationProposal(&repository, GoalCountOrAggregate),
			facts: []FactRequirement{},
		},
	} {
		t.Run(testCase.question, func(t *testing.T) {
			receipt := validModelReceiptFixture(ModelOperationInterpret)
			receipt.RequestedSubjectKind = testCase.requested
			for _, allowClarification := range []bool{true, false} {
				result := runOrganizationQuestionWith(t, organizationRun{receipt: receipt, proposal: testCase.frame, facts: testCase.facts, allowClarification: allowClarification, served: []FactKind{FactInvestment}}).result
				t.Logf("allow_clarification=%v served status=%s", allowClarification, result.Status)
				if (result.Status != InvestigationComplete && result.Status != InvestigationPartial) || result.RefusalBasis != "" {
					t.Fatalf("status/basis = %q/%q, want complete or partial", result.Status, result.RefusalBasis)
				}
				if roleContains(result.Limitations, contractsv1.ContextFabricOrganizationScopeUnsupportedLimitation) {
					t.Fatalf("limitations = %#v carry the retired refusal", result.Limitations)
				}
				if testCase.basis != "" && !roleContains(result.Limitations, testCase.basis) {
					t.Fatalf("limitations = %#v, want the roll-up basis %q", result.Limitations, testCase.basis)
				}
			}
		})
	}
}

// TestAnOrganizationSurveyWithNoMembersIsAnsweredNotRefused holds the empty
// organization: a survey whose discovery finds no member reads the
// organization's own subject and says that no member was found, instead of
// ending in no_match. Missing is disclosed, never served as healthy.
func TestAnOrganizationSurveyWithNoMembersIsAnsweredNotRefused(t *testing.T) {
	receipt := validModelReceiptFixture(ModelOperationInterpret)
	run := runOrganizationQuestionWith(t, organizationRun{receipt: receipt, proposal: organizationProposal(nil, GoalAssessState, GoalExplainDrivers), facts: []FactRequirement{{Kind: FactHealth}}, allowClarification: true, noMembers: true})
	result := run.result
	t.Logf("served status=%s completeness=%+v coverage_partial=%v", result.Status, result.Completeness, result.Coverage.Partial)
	if result.Status == InvestigationNoMatch || result.Status == InvestigationClarificationRequired || result.RefusalBasis != "" {
		t.Fatalf("status/basis = %q/%q, want an answered turn", result.Status, result.RefusalBasis)
	}
	if !roleContains(result.Limitations, contractsv1.ContextFabricOrganizationSurveyNoMembersLimitation) {
		t.Fatalf("limitations = %#v, want the no-members sentence", result.Limitations)
	}
	if result.Status != InvestigationPartial || result.Completeness.TerminalStatus != InvestigationPartial {
		t.Fatalf("status/terminal = %q/%q, want partial: facts the organization subject does not serve were not read", result.Status, result.Completeness.TerminalStatus)
	}
	if result.Completeness.State == contractsv1.ContextFabricAnswerCompletenessComplete {
		t.Fatalf("completeness state = %q, want the unread requirements disclosed", result.Completeness.State)
	}
	if roleContains(result.Limitations, contractsv1.ContextFabricOrganizationSurveyTeamLimitation) {
		t.Fatalf("limitations = %#v claim a roll-up over teams that were never read", result.Limitations)
	}
	want := SubjectRef{Kind: SubjectOrganization, CanonicalID: "organization:org_role", Label: "org_role"}
	if len(run.subjects) == 0 || len(run.subjects[0]) != 1 || run.subjects[0][0] != want {
		t.Fatalf("fact read subjects = %+v, want only %+v", run.subjects, want)
	}
	lines := linesWithMessage(t, run.logs.configured.String(), OrganizationSubjectReadLogMessage)
	if len(lines) != 1 {
		t.Fatalf("organization subject read lines = %d, want 1", len(lines))
	}
	assertRepairLine(t, lines[0], map[string]any{"reason": "survey_no_members", "survey_member_kind": "team", "organization_facts_read": float64(0)})
}

// TestAnOrganizationSubjectAnswerIsPartialWhenAKindWasNotRead holds the
// organization subject's own limit through the engine: it serves investment and
// source health only, so an investment question that also asks for health is
// served partial with the health requirement unavailable, never complete.
func TestAnOrganizationSubjectAnswerIsPartialWhenAKindWasNotRead(t *testing.T) {
	receipt := validModelReceiptFixture(ModelOperationInterpret)
	proposal := organizationProposal(nil, GoalAllocateInvestment, GoalAssessState)
	result := runOrganizationQuestionWith(t, organizationRun{receipt: receipt, proposal: proposal, facts: []FactRequirement{{Kind: FactInvestment}, {Kind: FactHealth}}, allowClarification: true, served: []FactKind{FactInvestment}}).result
	t.Logf("served status=%s completeness_state=%s", result.Status, result.Completeness.State)
	if result.Status != InvestigationPartial || result.Completeness.TerminalStatus != InvestigationPartial || result.RefusalBasis != "" {
		t.Fatalf("status/terminal/basis = %q/%q/%q, want partial", result.Status, result.Completeness.TerminalStatus, result.RefusalBasis)
	}
	if result.Completeness.State == contractsv1.ContextFabricAnswerCompletenessComplete {
		t.Fatalf("completeness state = %q, want the unread requirement disclosed", result.Completeness.State)
	}
}

// TestTheOrganizationSubjectStatusFloorOverItsDomain holds the floor's bound:
// it lowers only a complete answer read from the organization subject whose
// outcome rows are not all satisfied.
func TestTheOrganizationSubjectStatusFloorOverItsDomain(t *testing.T) {
	t.Parallel()
	row := func(stage contractsv1.ContextFabricOutcomeStage, outcome contractsv1.ContextFabricPlanRequirementOutcome) contractsv1.ContextFabricPlanRequirementOutcomeRow {
		impact := contractsv1.ContextFabricAnswerImpactNone
		if outcome != contractsv1.ContextFabricRequirementSatisfied {
			impact = contractsv1.ContextFabricAnswerImpactDimension
		}
		return contractsv1.ContextFabricPlanRequirementOutcomeRow{Stage: stage, Requirement: "allocation_breakdown/subject/organization", Obligation: "allocation_breakdown", Outcome: outcome, Impact: impact}
	}
	read := []contractsv1.ContextFabricPlanRequirementOutcomeRow{
		row(contractsv1.ContextFabricOutcomeStagePlanning, contractsv1.ContextFabricRequirementSatisfied),
		row(contractsv1.ContextFabricOutcomeStageAssembledResult, contractsv1.ContextFabricRequirementSatisfied),
	}
	unread := []contractsv1.ContextFabricPlanRequirementOutcomeRow{row(contractsv1.ContextFabricOutcomeStagePlanning, contractsv1.ContextFabricRequirementUnavailable)}
	for _, testCase := range []struct {
		cell       string
		status     InvestigationStatus
		limitation string
		rows       []contractsv1.ContextFabricPlanRequirementOutcomeRow
		want       InvestigationStatus
	}{
		{"investment read in full stays complete", InvestigationComplete, contractsv1.ContextFabricOrganizationInvestmentRollUpLimitation, read, InvestigationComplete},
		{"investment with an unread kind is partial", InvestigationComplete, contractsv1.ContextFabricOrganizationInvestmentRollUpLimitation, unread, InvestigationPartial},
		{"no members with an unread kind is partial", InvestigationComplete, contractsv1.ContextFabricOrganizationSurveyNoMembersLimitation, unread, InvestigationPartial},
		{"a survey over members is not this floor's", InvestigationComplete, contractsv1.ContextFabricOrganizationSurveyTeamLimitation, unread, InvestigationComplete},
		{"a degraded answer is never raised", InvestigationDegraded, contractsv1.ContextFabricOrganizationInvestmentRollUpLimitation, read, InvestigationDegraded},
	} {
		t.Run(testCase.cell, func(t *testing.T) {
			t.Parallel()
			result := InvestigationResult{Status: testCase.status, Limitations: []string{testCase.limitation}}
			result.Completeness.Outcomes = testCase.rows
			applyOrganizationSubjectStatusFloor(&result)
			if result.Status != testCase.want {
				t.Fatalf("status = %q, want %q", result.Status, testCase.want)
			}
		})
	}
}
