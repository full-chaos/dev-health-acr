package graphrank

import (
	"bytes"
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"log/slog"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/eventspec"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/eventspec/certify"
	"github.com/full-chaos/dev-health-acr/internal/observability"
	"github.com/full-chaos/dev-health-acr/internal/storage"
)

// The certificates below drive each graphrank line from its real producer
// through a real slog JSON handler and certify the bytes against the
// declaration. Lines written to the default logger are captured by tests
// that do not run in parallel, so no other test writes into the buffer.

func parseCertifyLog(t *testing.T, buf *bytes.Buffer) *certify.Log {
	t.Helper()
	log, err := certify.Parse(buf.Bytes())
	if err != nil {
		t.Fatalf("certify.Parse() error = %v", err)
	}
	return log
}

func certifyLine(t *testing.T, log *certify.Log, event eventspec.Event, want map[string]any) {
	t.Helper()
	if _, err := certify.Certify(log, certify.Assertion{Event: event, Want: want}); err != nil {
		t.Errorf("certify %s: %v", event.ID, err)
	}
}

// captureDefaultSlog routes the default logger to a JSON buffer for one test.
func captureDefaultSlog(t *testing.T, level slog.Level) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&lockedWriter{w: &buf}, &slog.HandlerOptions{Level: level})))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return &buf
}

// TestTheComparisonLinesCertifyOnEveryDecisionPath dispatches a comparison on
// each decision path through the production sink and certifies the policy,
// slot, binding and decision lines it writes.
func TestTheComparisonLinesCertifyOnEveryDecisionPath(t *testing.T) {
	t.Parallel()
	alpha := exactMatchNode(contextfabric.SubjectTeam, "team_alpha", "alpha")
	beta := exactMatchNode(contextfabric.SubjectTeam, "team_beta", "beta")
	cells := []struct {
		name      string
		frame     *contextfabric.QuestionFrame
		backend   *fakeGraphBackend
		admission contextfabric.ComparisonAdmission
		basis     string
		decision  string
		outcomes  []string
		committed int
	}{
		{"published pair", twoNamedSlotGateFrame(),
			&fakeGraphBackend{searchResults: map[string][]CandidateNode{"alpha": {alpha}, "beta": {beta}}},
			contextfabric.ComparisonAdmittedNamedPair, eventspec.ComparisonKindBasisStated, eventspec.ComparisonDecisionPublished,
			[]string{eventspec.OperandSlotResolved, eventspec.OperandSlotResolved}, 2},
		{"scoped hold", scopedSlotGateFrame(),
			&fakeGraphBackend{searchResults: map[string][]CandidateNode{"alpha": {alpha}}},
			contextfabric.ComparisonHeldScopedOperand, eventspec.ComparisonKindBasisNone, eventspec.ComparisonDecisionHeld,
			[]string{eventspec.OperandSlotNoCandidate, eventspec.OperandSlotScoped}, 0},
		{"an operand with no candidate", twoNamedSlotGateFrame(),
			&fakeGraphBackend{searchResults: map[string][]CandidateNode{"beta": {beta}}},
			contextfabric.ComparisonAdmittedNamedPair, eventspec.ComparisonKindBasisStated, eventspec.ComparisonDecisionHeld,
			[]string{eventspec.OperandSlotNoCandidate, eventspec.OperandSlotResolved}, 0},
		{"an operand committed to another kind", twoNamedSlotGateFrame(),
			&fakeGraphBackend{searchResults: map[string][]CandidateNode{
				"alpha": {exactMatchNode(contextfabric.SubjectProject, "project_alpha", "alpha")}, "beta": {beta}}},
			contextfabric.ComparisonAdmittedNamedPair, eventspec.ComparisonKindBasisStated, eventspec.ComparisonDecisionHeld,
			[]string{eventspec.OperandSlotWrongKind, eventspec.OperandSlotResolved}, 0},
	}
	for _, cell := range cells {
		t.Run(cell.name, func(t *testing.T) {
			t.Parallel()
			var buf bytes.Buffer
			deps := cell.backend.deps()
			deps.OperandResolutionSink = NewSlogOperandResolutionSink(slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo})))
			request := slotGateRequest()
			if _, _, _, _, err := ResolveSubjectsWithCommitBasis(context.Background(), storage.Principal{OrgID: "org-1"},
				request, testInterpreted("alpha", "beta"), deps, nil, nil, cell.frame, ""); err != nil {
				t.Fatalf("ResolveSubjectsWithCommitBasis() error = %v", err)
			}
			log := parseCertifyLog(t, &buf)
			certifyLine(t, log, eventspec.ComparisonPolicy, map[string]any{
				"request_id": request.RequestID, "org_id": "org-1", "admission": string(cell.admission),
				"slot_count": 2, "kind_basis": cell.basis, "kind_refusal": "",
			})
			for position, outcome := range cell.outcomes {
				certifyLine(t, log, eventspec.OperandSlot, map[string]any{
					"request_id": request.RequestID, "slot_position": position, "outcome": outcome, "slot_kind": string(contextfabric.SubjectTeam),
				})
			}
			certifyLine(t, log, eventspec.ComparisonReceiptBinding, map[string]any{
				"request_id": request.RequestID, "bound_count": 0, "unbound_count": 0, "bound_slot_positions": []int{},
			})
			certifyLine(t, log, eventspec.ComparisonDecision, map[string]any{
				"request_id": request.RequestID, "decision": cell.decision, "published_committed": cell.committed,
			})
		})
	}
}

// TestTheComparisonBindingLineCertifiesABoundSelection binds a selection to
// operand one through the real dispatch and certifies the binding line.
func TestTheComparisonBindingLineCertifiesABoundSelection(t *testing.T) {
	t.Parallel()
	subject := contextfabric.SubjectRef{Kind: contextfabric.SubjectTeam, CanonicalID: "team_alpha", Label: "Alpha Team"}
	node := candidateNode(subject.Kind, subject.CanonicalID, subject.Label, 1, "*")
	claimant := candidateNode(subject.Kind, subject.CanonicalID, subject.Label, 1, "*")
	claimant.Mechanism = contextfabric.MatchAlias
	claimant.FromKeyedIdentityLookup = true
	backend := &fakeGraphBackend{
		exactHints:           map[string]CandidateNode{SubjectKey(subject): node},
		searchResults:        map[string][]CandidateNode{"beta": {exactMatchNode(contextfabric.SubjectTeam, "team_beta", "beta")}},
		enableAliasLookup:    true,
		aliasLookupClaimants: map[string][]CandidateNode{"alpha": {claimant}},
		aliasLookupComplete:  true,
	}
	var buf bytes.Buffer
	deps := backend.deps()
	deps.OperandResolutionSink = NewSlogOperandResolutionSink(slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo})))
	request := slotGateRequest()
	request.RequestedScope.SubjectHints = []contextfabric.SubjectHint{{Kind: subject.Kind, ID: subject.CanonicalID, Label: subject.Label, Source: "candidate"}}
	if _, _, _, _, err := ResolveSubjectsWithCommitBasis(context.Background(), storage.Principal{OrgID: "org-1"},
		request, testInterpreted("alpha", "beta"), deps, nil, nil, twoNamedSlotGateFrame(), ""); err != nil {
		t.Fatalf("ResolveSubjectsWithCommitBasis() error = %v", err)
	}
	log := parseCertifyLog(t, &buf)
	certifyLine(t, log, eventspec.ComparisonReceiptBinding, map[string]any{
		"request_id": request.RequestID, "receipts_considered": 1, "bound_count": 1, "unbound_count": 0, "bound_slot_positions": []int{0},
	})
	certifyLine(t, log, eventspec.OperandSlot, map[string]any{"request_id": request.RequestID, "slot_position": 0, "receipt_bound": true})
	certifyLine(t, log, eventspec.ComparisonDecision, map[string]any{
		"request_id": request.RequestID, "decision": eventspec.ComparisonDecisionPublished, "published_committed": 2, "unbound_receipts": 0,
	})
}

// TestTheOperandSlotBoundIsTheComparisonCut pins the declared slot line bound
// to the operand count the comparison cut admits.
func TestTheOperandSlotBoundIsTheComparisonCut(t *testing.T) {
	t.Parallel()
	frame := twoNamedSlotGateFrame()
	if got := len(contextfabric.ClassifyComparisonOperands(frame).Slots); got != eventspec.OperandSlot.MaxLinesPerScope {
		t.Fatalf("an admitted pair has %d slots, the operand slot line declares at most %d", got, eventspec.OperandSlot.MaxLinesPerScope)
	}
	if got := len(contextfabric.ClassifyComparisonOperands(scopedSlotGateFrame()).Slots); got != eventspec.OperandSlot.MaxLinesPerScope {
		t.Fatalf("a held pair has %d slots, the operand slot line declares at most %d", got, eventspec.OperandSlot.MaxLinesPerScope)
	}
}

// TestTheGraphrankVocabulariesAreTheDeclaredOnes requires every constant of a
// graphrank type a declared line carries to take its value from eventspec, and
// every declared member to have one, so the producer and the declaration read
// one list.
func TestTheGraphrankVocabulariesAreTheDeclaredOnes(t *testing.T) {
	t.Parallel()
	fset := token.NewFileSet()
	packages, err := parser.ParseDir(fset, ".", func(info fs.FileInfo) bool { return !strings.HasSuffix(info.Name(), "_test.go") }, 0)
	if err != nil {
		t.Fatalf("parse graphrank: %v", err)
	}
	named := map[string][]string{}
	for _, pkg := range packages {
		for _, file := range pkg.Files {
			for _, decl := range file.Decls {
				gen, ok := decl.(*ast.GenDecl)
				if !ok || gen.Tok != token.CONST {
					continue
				}
				for _, spec := range gen.Specs {
					value := spec.(*ast.ValueSpec)
					typeName := ""
					if ident, ok := value.Type.(*ast.Ident); ok {
						typeName = ident.Name
					}
					for i, name := range value.Names {
						if i >= len(value.Values) {
							continue
						}
						key := typeName
						if typeName == "" && strings.HasPrefix(name.Name, "comparisonDecision") {
							key = "comparisonDecision"
						}
						if key == "" {
							continue
						}
						sel, ok := value.Values[i].(*ast.SelectorExpr)
						if !ok {
							named[key] = append(named[key], "literal:"+name.Name)
							continue
						}
						if x, ok := sel.X.(*ast.Ident); !ok || x.Name != "eventspec" {
							named[key] = append(named[key], "literal:"+name.Name)
							continue
						}
						named[key] = append(named[key], sel.Sel.Name)
					}
				}
			}
		}
	}
	values := map[string]string{
		"ComparisonKindBasisNone": eventspec.ComparisonKindBasisNone, "ComparisonKindBasisStated": eventspec.ComparisonKindBasisStated,
		"ComparisonKindBasisExactLabel": eventspec.ComparisonKindBasisExactLabel,
		"ExactLabelKindRefusalNoCensus": eventspec.ExactLabelKindRefusalNoCensus, "ExactLabelKindRefusalCensusFailed": eventspec.ExactLabelKindRefusalCensusFailed,
		"ExactLabelKindRefusalTruncated": eventspec.ExactLabelKindRefusalTruncated, "ExactLabelKindRefusalSideNoMatch": eventspec.ExactLabelKindRefusalSideNoMatch,
		"ExactLabelKindRefusalSideSeveral": eventspec.ExactLabelKindRefusalSideSeveral, "ExactLabelKindRefusalMixedKinds": eventspec.ExactLabelKindRefusalMixedKinds,
		"OperandSlotResolved": eventspec.OperandSlotResolved, "OperandSlotNoCandidate": eventspec.OperandSlotNoCandidate,
		"OperandSlotAmbiguous": eventspec.OperandSlotAmbiguous, "OperandSlotWrongKind": eventspec.OperandSlotWrongKind,
		"OperandSlotOverCommitted": eventspec.OperandSlotOverCommitted, "OperandSlotScoped": eventspec.OperandSlotScoped,
		"ComparisonDecisionPublished": eventspec.ComparisonDecisionPublished, "ComparisonDecisionHeld": eventspec.ComparisonDecisionHeld,
	}
	for typeName, vocabulary := range map[string][]string{
		"ComparisonKindBasis":   eventspec.ComparisonKindBasisVocabulary(),
		"ExactLabelKindRefusal": eventspec.ExactLabelKindRefusalVocabulary(),
		"operandSlotState":      eventspec.OperandSlotOutcomeVocabulary(),
		"comparisonDecision":    eventspec.ComparisonDecisionVocabulary(),
	} {
		var got []string
		for _, name := range named[typeName] {
			value, ok := values[name]
			if !ok {
				t.Errorf("%s constant %s does not take its value from a declared eventspec constant", typeName, name)
				continue
			}
			got = append(got, value)
		}
		var want []string
		for _, member := range vocabulary {
			if member != "" {
				want = append(want, member)
			}
		}
		sort.Strings(got)
		sort.Strings(want)
		if !slices.Equal(got, want) {
			t.Errorf("%s constants = %v, the declared vocabulary is %v", typeName, got, want)
		}
	}
}

// TestTheCensusLinesCertifyFromTheEvidenceRound runs the evidence round on
// each refusal and certifies the link scope and filtered census lines.
func TestTheCensusLinesCertifyFromTheEvidenceRound(t *testing.T) {
	buf := captureDefaultSlog(t, slog.LevelInfo)
	cut := &linkScope{decided: map[string]string{}, read: func(context.Context, []string) (map[string]string, bool, error) { return nil, false, nil }}
	runRound := func(requestID, question string, scope *linkScope, outcome CensusOutcome, narrow SatisfierNarrower) {
		input := baseInput()
		input.RequestID = requestID
		input.Question = question
		input.CensusRepositories = []string{filterRepo(1)}
		input.workItemScope = scope
		input.NarrowSatisfiers = narrow
		input.CensusFunc = func(context.Context, string, CensusKind, string, bool, contextfabric.SubjectKind, string, bool) (CensusOutcome, error) {
			return outcome, nil
		}
		RunShadowEvidenceRound(context.Background(), input, nil)
	}
	now := time.Now().UTC()
	keep := func(_ context.Context, _ CensusKind, ids []string) ([]string, bool) { return ids, true }
	runRound("req-link-cut", "What is the state of CHAOS-77?", cut,
		CensusOutcome{Count: 1, SatisfierCanonicalID: "work_item.v2:r-1:linear:CHAOS-77", CensusReadAt: now}, keep)
	runRound("req-link-unwired", "What is the state of CHAOS-77?", nil,
		CensusOutcome{Count: 1, SatisfierCanonicalID: "work_item.v2:r-1:linear:CHAOS-77", CensusReadAt: now}, keep)
	runRound("req-link-unlisted", "What is the state of CHAOS-77?", cut, CensusOutcome{Count: 1, CensusReadAt: now}, keep)
	failed := &linkScope{decided: map[string]string{}, read: func(context.Context, []string) (map[string]string, bool, error) {
		return nil, false, errors.New("graph down")
	}}
	runRound("req-link-failed", "What is the state of CHAOS-77?", failed,
		CensusOutcome{Count: 1, SatisfierCanonicalID: "work_item.v2:r-1:linear:CHAOS-77", CensusReadAt: now}, keep)
	pr := "What is the state of pull request 747?"
	filtered := CensusOutcome{Count: 1, SatisfierCanonicalID: "pull_request:r-1:747", CensusReadAt: now, RepositoryFilterApplied: true}
	runRound("req-refused-read", pr, nil, filtered, func(context.Context, CensusKind, []string) ([]string, bool) { return nil, false })
	runRound("req-refused-outside", pr, nil, filtered, func(context.Context, CensusKind, []string) ([]string, bool) { return []string{}, true })
	runRound("req-refused-identity", pr, nil, CensusOutcome{Count: 1, CensusReadAt: now, RepositoryFilterApplied: true}, keep)

	log := parseCertifyLog(t, buf)
	certifyLine(t, log, eventspec.CensusLinkScopeUnread, map[string]any{"request_id": "req-link-cut", "reason": eventspec.CensusLinkScopeReadCut})
	certifyLine(t, log, eventspec.CensusLinkScopeUnread, map[string]any{"request_id": "req-link-unwired", "reason": eventspec.CensusLinkScopeReadUnavailable})
	certifyLine(t, log, eventspec.CensusLinkScopeUnread, map[string]any{"request_id": "req-link-unlisted", "reason": eventspec.CensusLinkScopeSatisfiersUnlisted})
	certifyLine(t, log, eventspec.CensusLinkScopeUnread, map[string]any{"request_id": "req-link-failed", "reason": eventspec.CensusLinkScopeReadFailed})
	for requestID, refusal := range map[string]string{
		"req-refused-read":     eventspec.CensusFilteredRefusalKeyedReadFailed,
		"req-refused-outside":  eventspec.CensusFilteredRefusalOutsideNarrowing,
		"req-refused-identity": eventspec.CensusFilteredRefusalNoIdentity,
	} {
		certifyLine(t, log, eventspec.CensusFilteredRefused, map[string]any{
			"request_id": requestID, "kind": string(contextfabric.SubjectPullRequest), "refusal": refusal,
		})
	}
}

// TestTheCensusRefusalBoundIsTheRegistry pins the declared filtered census
// bound to the census kinds one round can read.
func TestTheCensusRefusalBoundIsTheRegistry(t *testing.T) {
	t.Parallel()
	if len(censusKindRegistry) != eventspec.CensusFilteredRefused.MaxLinesPerScope {
		t.Fatalf("the census kind registry has %d kinds, the filtered census line declares at most %d", len(censusKindRegistry), eventspec.CensusFilteredRefused.MaxLinesPerScope)
	}
}

// TestTheTeamHandleLinesCertify reads a handle beside a team whose
// repositories cannot be read, and one cut at the bound.
func TestTheTeamHandleLinesCertify(t *testing.T) {
	buf := captureDefaultSlog(t, slog.LevelInfo)
	stated := statedFrame(contextfabric.SubjectPullRequest)
	for requestID, w := range map[string]teamWorld{
		"req-team-cut":    {owned: teamOwned(), ownedOK: false},
		"req-team-failed": {ownedErr: errors.New("graph down")},
	} {
		requestID := requestID
		w.principal, w.question, w.frame, w.census = besideCallers(t)["unrestricted"], teamQuestion("pull request 747"), stated, &besideCensus{rows: teamRows()}
		w.edit = func(request *contextfabric.InvestigationRequest) { request.RequestID = requestID }
		runTeam(t, w)
	}
	log := parseCertifyLog(t, buf)
	certifyLine(t, log, eventspec.TeamHandleRepositoriesCut, map[string]any{
		"request_id": "req-team-cut", "kind": string(contextfabric.SubjectPullRequest), "repositories_read": len(teamOwned()), "limit": teamOwnedRepositoryLimit,
	})
	certifyLine(t, log, eventspec.TeamHandleRepositoriesUnread, map[string]any{
		"request_id": "req-team-failed", "kind": string(contextfabric.SubjectPullRequest),
	})
}

// TestTheTeamNarrowingLinesCertify narrows a pool by team, then fails the
// ownership read for the candidates, and for the offer-only finds.
func TestTheTeamNarrowingLinesCertify(t *testing.T) {
	buf := captureDefaultSlog(t, slog.LevelDebug)
	node := func(kind contextfabric.SubjectKind, id, label string, relevance float64) CandidateNode {
		n := candidateNode(kind, id, label, relevance, "*")
		n.Attributes["authorization_teams"] = "*"
		return n
	}
	run := func(requestID string, failOnCall int) {
		backend := &fakeGraphBackend{
			enableSearchKind: true,
			searchResults: map[string][]CandidateNode{"outage": {
				node(contextfabric.SubjectWorkItem, "wi_in_1", "Outage work item one", 0.8),
				node(contextfabric.SubjectWorkItem, "wi_in_2", "Outage work item two", 0.8),
				node(contextfabric.SubjectWorkItem, "wi_out", "Outage work item three", 0.8),
			}},
			searchKindResults: map[string]map[contextfabric.SubjectKind][]CandidateNode{
				"outage": {contextfabric.SubjectPullRequest: {node(contextfabric.SubjectPullRequest, "pr_out", "Outage PR", 0.68)}},
			},
		}
		deps := backend.deps()
		decide := poolTeamNarrowing(inTeam("wi_in_1", "wi_in_2"), inTeam("wi_out", "pr_out"))
		calls := 0
		deps.TeamNarrowing = func(ctx context.Context, subjects []contextfabric.SubjectRef, repositoriesOnly bool) (TeamNarrowingDecision, error) {
			if !repositoriesOnly {
				calls++
				if calls == failOnCall {
					return TeamNarrowingDecision{}, errors.New("ownership read failed")
				}
			}
			return decide(ctx, subjects, repositoriesOnly)
		}
		request := testRequest()
		request.RequestID = requestID
		request.RequestedScope.TeamIDs = []string{"team-b"}
		if _, _, err := ResolveSubjects(context.Background(), storage.Principal{OrgID: "org_1"}, request, testInterpreted("outage"), deps, nil, nil); err != nil {
			t.Fatalf("ResolveSubjects() error = %v", err)
		}
	}
	run("req-narrowed", 0)
	run("req-candidates-undecided", 1)
	run("req-offers-undecided", 2)
	log := parseCertifyLog(t, buf)
	certifyLine(t, log, eventspec.TeamNarrowingPoolNarrowed, map[string]any{"request_id": "req-narrowed", "dropped": 2, "kept": 2})
	certifyLine(t, log, eventspec.TeamNarrowingCandidatesUndecided, map[string]any{"request_id": "req-candidates-undecided"})
	certifyLine(t, log, eventspec.TeamNarrowingOffersUndecided, map[string]any{"request_id": "req-offers-undecided"})
}

// TestTheRefusedDecisionSummaryCertifiesBothArms traces an unconstructed
// summary and a summary built for another request.
func TestTheRefusedDecisionSummaryCertifiesBothArms(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	tracer := NewSlogResolutionTracer(slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo})))
	tracer.Trace(ResolutionTraceEvent{RequestID: "req-unconstructed", Stage: "decision_summary", DecisionEventCount: 2})
	tracer.Trace(ResolutionTraceEvent{
		RequestID: "req-mismatched", Stage: "decision_summary",
		DecisionSummaryFields: eventspec.NewDecisionSummaryFields(
			"typed-request", 0, 0, 0, 0,
			[]string{}, []string{}, []string{},
			false, "none", "none",
			0, 0, false, 0, "none", "none", []string{}, 0,
			"none", "none", "none", []string{}, []string{},
		),
	})
	log := parseCertifyLog(t, &buf)
	certifyLine(t, log, eventspec.DecisionSummaryRefused, map[string]any{"request_id": "req-unconstructed", "stage": "decision_summary"})
	certifyLine(t, log, eventspec.DecisionSummaryRefused, map[string]any{"request_id": "req-mismatched", "typed_request_id": "typed-request"})
	for _, line := range log.LinesWithMsg(eventspec.DecisionSummaryRefused.Msg) {
		if line["request_id"] == "req-unconstructed" {
			if _, ok := line["typed_request_id"]; ok {
				t.Errorf("the unconstructed arm wrote typed_request_id: %v", line)
			}
		}
	}
}

// TestTheDebugTraceLinesCertify drives a resolution at Debug and certifies a
// ranked cut line, then traces an unknown stage and observes one raw signal.
func TestTheDebugTraceLinesCertify(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	team := candidateNode(contextfabric.SubjectTeam, "team:alpha", "Alpha", 0.6, "*")
	backend := &fakeGraphBackend{searchResults: map[string][]CandidateNode{"alpha": {team}}}
	deps := backend.deps()
	deps.ResolutionTracer = NewSlogResolutionTracer(logger)
	request := testRequest()
	request.RequestID = "req-debug-trace"
	if _, _, err := ResolveSubjects(context.Background(), storage.Principal{OrgID: "org_1"}, request, testInterpreted("alpha"), deps, nil, nil); err != nil {
		t.Fatalf("ResolveSubjects() error = %v", err)
	}
	NewSlogResolutionTracer(logger).Trace(ResolutionTraceEvent{RequestID: "req-unknown-stage", Stage: "no_such_stage"})
	similarity, matched, terms := 0.75, 1, 2
	ctx := observability.WithRequestID(context.Background(), testRequestID)
	NewSlogRawSignalObserver(logger).ObserveCandidate(ctx, SubjectKey(contextfabric.SubjectRef{Kind: contextfabric.SubjectProject, CanonicalID: "p1"}),
		CandidateNode{Mechanism: contextfabric.MatchLexical, VectorSimilarity: &similarity, LexicalMatchedTerms: &matched, LexicalTermCount: &terms})

	log := parseCertifyLog(t, &buf)
	rankedCut := 0
	for _, line := range log.LinesWithMsg(eventspec.RankedCutCandidate.Msg) {
		if line["request_id"] == request.RequestID && line["subject_canonical_id"] == "team:alpha" {
			rankedCut++
		}
	}
	if rankedCut == 0 {
		t.Fatalf("the resolution wrote no ranked cut line for its candidate")
	}
	certifyLine(t, log, eventspec.RankedCutCandidate, map[string]any{
		"request_id": request.RequestID, "subject_canonical_id": "team:alpha", "rank": 1, "subject_kind": string(contextfabric.SubjectTeam),
	})
	certifyLine(t, log, eventspec.UnknownTraceStage, map[string]any{"request_id": "req-unknown-stage", "stage": "no_such_stage"})
	certifyLine(t, log, eventspec.RawRetrievalSignal, map[string]any{
		"request_id": testRequestID, "mechanism": string(contextfabric.MatchLexical),
		"vector_similarity": similarity, "lexical_matched_terms": matched, "lexical_term_count": terms,
	})
}
