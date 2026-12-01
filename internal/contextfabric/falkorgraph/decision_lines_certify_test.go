package falkorgraph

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
	"strings"
	"testing"

	"github.com/full-chaos/dev-health-acr/internal/auth"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/eventspec"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/eventspec/certify"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/graphrank"
	"github.com/full-chaos/dev-health-acr/internal/observability"
	"github.com/full-chaos/dev-health-acr/internal/storage"
)

// The certificates below drive each graph read decision line from its real
// producer (the SlogTelemetry sink, or the adapter call that logs it) through
// a real slog JSON handler and certify the bytes against the declaration.

func jsonGraphTelemetry(buf *bytes.Buffer) SlogTelemetry {
	return SlogTelemetry{Logger: slog.New(slog.NewJSONHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug}))}
}

// certifyDecisionLines certifies every line of the event in the log, each
// singled out by its own payload, and returns them. It fails when there is
// none. A line at another level is a sibling event's and is left to it.
func certifyDecisionLines(t *testing.T, raw []byte, event eventspec.Event) []certify.Line {
	t.Helper()
	log, err := certify.Parse(raw)
	if err != nil {
		t.Fatalf("certify.Parse() error = %v", err)
	}
	var lines []certify.Line
	for _, line := range log.LinesWithMsg(event.Msg) {
		if level, _ := line["level"].(string); strings.EqualFold(level, string(event.Level)) {
			lines = append(lines, line)
		}
	}
	if len(lines) == 0 {
		t.Fatalf("%s: the producer wrote no line; the scenario must reach it", event.ID)
	}
	for _, line := range lines {
		want := map[string]any{}
		for key, value := range line {
			if key != "time" && key != "level" && key != "msg" {
				want[key] = value
			}
		}
		assertion := certify.Assertion{Event: event, Want: want}
		if _, ok := line["request_id"]; !ok && slices.Contains(event.Attribution, "request_id") {
			assertion.NoAttribution = []string{"request_id"}
		}
		if _, err := certify.Certify(log, assertion); err != nil {
			t.Errorf("certify %s: %v", event.ID, err)
		}
	}
	return lines
}

func certifySingleDecisionLine(t *testing.T, raw []byte, event eventspec.Event) certify.Line {
	t.Helper()
	lines := certifyDecisionLines(t, raw, event)
	if len(lines) != 1 {
		t.Fatalf("%s: %d lines, want one", event.ID, len(lines))
	}
	return lines[0]
}

const decisionLineRequestID = "req_00000000000000000000000000000a14"

// TestTheSearchLinesCertifyFromTheSink writes every search-scoped line through
// the production sink, on each of its branches, and certifies it.
func TestTheSearchLinesCertifyFromTheSink(t *testing.T) {
	t.Parallel()
	ctx := observability.WithRequestID(context.Background(), decisionLineRequestID)
	causes := map[string]error{QueryEmbedOutcomeTimeout: context.DeadlineExceeded, QueryEmbedOutcomeError: errors.New("embedder refused")}
	for cause, err := range causes {
		var buf bytes.Buffer
		adapter := &Adapter{config: Config{Telemetry: jsonGraphTelemetry(&buf)}}
		adapter.recordQueryEmbedFailure(ctx, "org-1", err)
		if line := certifySingleDecisionLine(t, buf.Bytes(), eventspec.QueryEmbedFallback); line["cause"] != cause {
			t.Errorf("query embed fallback cause = %v, want %s", line["cause"], cause)
		}
	}

	var buf bytes.Buffer
	sink := jsonGraphTelemetry(&buf)
	adapter := &Adapter{config: Config{Telemetry: sink}}
	adapter.recordVectorSuppressed(ctx, "org-1")
	adapter.recordLexiconExpansion(ctx, "org-1", false, 0, 0, false)
	adapter.recordLexiconExpansion(ctx, "org-1", true, 2, 3, false)
	adapter.recordLexiconExpansion(context.Background(), "org-1", true, 1, 4, true)
	sink.RecordSubjectCandidatesAuthzDropped(ctx, "org-1", 2)
	raw := buf.Bytes()
	certifySingleDecisionLine(t, raw, eventspec.VectorRetrievalSuppressed)
	if line := certifySingleDecisionLine(t, raw, eventspec.LexiconExpansionNotFired); line["request_id"] != decisionLineRequestID {
		t.Errorf("lexicon not fired line = %v, want the request id", line)
	}
	certifySingleDecisionLine(t, raw, eventspec.LexiconExpansionFired)
	if line := certifySingleDecisionLine(t, raw, eventspec.LexiconExpansionTruncated); line["request_id"] != "" {
		t.Errorf("lexicon truncated line = %v, want the empty request id a context without one writes", line)
	}
	certifySingleDecisionLine(t, raw, eventspec.SubjectCandidatesAuthzDropped)
}

// TestTheDiscoverySinkLinesCertifyOnEveryBranch writes each DiscoverContext
// sink line through the production sink on each of its branches.
func TestTheDiscoverySinkLinesCertifyOnEveryBranch(t *testing.T) {
	t.Parallel()
	withRequest := observability.WithRequestID(context.Background(), decisionLineRequestID)
	cells := []struct {
		name  string
		write func(SlogTelemetry)
		event eventspec.Event
		check func(certify.Line) bool
	}{
		{"edges filtered", func(s SlogTelemetry) {
			s.RecordEdgesFilteredByReason(withRequest, "org-1", 4, 1, 0, EdgeAuthzBasis{})
		}, eventspec.EdgesFilteredByReason, func(l certify.Line) bool { _, ok := l["grant_class"]; return !ok }},
		{"edges filtered for a project-only caller", func(s SlogTelemetry) {
			s.RecordEdgesFilteredByReason(withRequest, "org-1", 9, 0, 1, EdgeAuthzBasis{ProjectOnly: true, Endpoint: 1, AttributionRelation: 2, ProjectList: 3})
		}, eventspec.EdgesFilteredByReason, func(l certify.Line) bool { return l["grant_class"] == string(auth.GrantProjectOnly) }},
		{"cohort denied", func(s SlogTelemetry) { s.RecordCohortDeniedByAuthorization(withRequest, "org-1", 2) },
			eventspec.CohortDeniedByAuthorization, nil},
		{"cohort members dropped", func(s SlogTelemetry) { s.RecordCohortMembersAuthzDropped(withRequest, "org-1", 3) },
			eventspec.CohortMembersAuthzDropped, nil},
		{"census gate without a request id", func(s SlogTelemetry) {
			s.RecordCohortExactNameCensusGate(context.Background(), "org-1", false, CohortExactNameCensusBasisFrameAbsent)
		}, eventspec.CohortExactNameCensusGate, func(l certify.Line) bool { _, ok := l["request_id"]; return !ok }},
		{"kind basis with an undeclared arm", func(s SlogTelemetry) {
			s.RecordCohortKindBasis(withRequest, "org-1", "", graphrank.CohortKindFrameAbsent, false, CohortPoolTruncationTruncated,
				[]CohortPoolTruncationArm{CohortPoolTruncationArmHopWalk, "not_an_arm", CohortPoolTruncationArmFulltext})
		}, eventspec.CohortKindBasisLine, func(l certify.Line) bool { return l["pool_truncation_arms"] == "fulltext,hop_walk,unknown_arm" }},
		{"kind basis with no arm", func(s SlogTelemetry) {
			s.RecordCohortKindBasis(withRequest, "org-1", contextfabric.SubjectTeam, graphrank.CohortKindFromFrameMemberKind, true, CohortPoolTruncationNone, nil)
		}, eventspec.CohortKindBasisLine, func(l certify.Line) bool { return l["pool_truncation_arms"] == "" }},
		{"kind census ran", func(s SlogTelemetry) {
			s.RecordCohortKindCensus(withRequest, "org-1", CohortKindCensusRan, contextfabric.SubjectRepository, []string{"repository"}, 5, 200, false, nil)
		}, eventspec.CohortKindCensus, func(l certify.Line) bool { return l["kinds"] == "repository" && l["pool_size"] == float64(5) }},
		{"kind census not admitted", func(s SlogTelemetry) {
			s.RecordCohortKindCensus(withRequest, "org-1", CohortKindCensusNotAdmitted, "", nil, 0, 200, false, nil)
		}, eventspec.CohortKindCensus, func(l certify.Line) bool { _, ok := l["pool_size"]; return !ok }},
		{"kind census read failed", func(s SlogTelemetry) {
			s.RecordCohortKindCensus(withRequest, "org-1", CohortKindCensusReadFailed, contextfabric.SubjectRepository, []string{"repository"}, 0, 200, false, errors.New("read failed"))
		}, eventspec.CohortKindCensusReadFailed, func(l certify.Line) bool { _, ok := l["error"]; return ok }},
		{"ownership disclosure bounded", func(s SlogTelemetry) {
			s.RecordOwnershipDisclosureBounded(withRequest, "org-1", 1, 2, 0, true)
		}, eventspec.OwnershipDisclosureBounded, nil},
	}
	for _, cell := range cells {
		t.Run(cell.name, func(t *testing.T) {
			t.Parallel()
			var buf bytes.Buffer
			cell.write(jsonGraphTelemetry(&buf))
			line := certifySingleDecisionLine(t, buf.Bytes(), cell.event)
			if cell.check != nil && !cell.check(line) {
				t.Errorf("%s line = %v", cell.event.ID, line)
			}
		})
	}
}

// TestADeniedCohortCertifiesItsDecisionLinesThroughDiscoverContext runs a
// cohort question whose only member authorization denies through the adapter
// and the production sink, and certifies every graph decision line it writes.
func TestADeniedCohortCertifiesItsDecisionLinesThroughDiscoverContext(t *testing.T) {
	t.Parallel()
	fake := &fakeConn{queryFunc: func(ctx context.Context, graphKey, cypher string, params map[string]interface{}, readOnly bool) ([]row, error) {
		switch {
		case strings.Contains(cypher, "fulltext"):
			return nil, nil
		case strings.Contains(cypher, "$kinds"):
			teamRow := fakeSubjectNodeRow("team", "team_platform", "Platform")
			teamRow["n"].(*node).Properties["authorization_repositories"] = []string{"acr-context-fabric:no-team-repository-ownership"}
			teamRow["n"].(*node).Properties["authorization_teams"] = []string{"team_platform"}
			return []row{teamRow}, nil
		default:
			return nil, nil
		}
	}}
	var buf bytes.Buffer
	adapter := newFakeAdapterWithTelemetry(t, fake, jsonGraphTelemetry(&buf))
	principal := storage.Principal{OrgID: "org-1", RepositoryScopes: []string{"full-chaos/dev-health-acr"}}
	ctx := observability.WithRequestID(context.Background(), decisionLineRequestID)
	if _, err := adapter.DiscoverContext(ctx, principal, cohortDiscoveryRequest(contextfabric.ShapeDiscoveredCohort)); err != nil {
		t.Fatalf("DiscoverContext() error = %v", err)
	}
	raw := buf.Bytes()
	if line := certifySingleDecisionLine(t, raw, eventspec.CohortExactNameCensusGate); line["admitted"] != true || line["request_id"] != decisionLineRequestID {
		t.Errorf("census gate line = %v, want an admitted census for the request", line)
	}
	certifySingleDecisionLine(t, raw, eventspec.CohortKindCensus)
	if line := certifySingleDecisionLine(t, raw, eventspec.CohortKindBasisLine); line["discovered"] != false {
		t.Errorf("kind basis line = %v, want no cohort discovered", line)
	}
	if line := certifySingleDecisionLine(t, raw, eventspec.CohortDeniedByAuthorization); line["count"] != float64(1) {
		t.Errorf("cohort denied line = %v, want one denied member", line)
	}
	certifySingleDecisionLine(t, raw, eventspec.CohortMembersAuthzDropped)
}

// TestTheUnknownRelationshipTypeLineCertifiesThroughDiscoverContext reads an
// edge whose type is outside the closed vocabulary and certifies the Warn line.
func TestTheUnknownRelationshipTypeLineCertifiesThroughDiscoverContext(t *testing.T) {
	var buf bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(previous) })
	origin := contextfabric.SubjectRef{Kind: contextfabric.SubjectWorkItem, CanonicalID: "work_legacy", Label: "Legacy Work"}
	fake := &fakeConn{queryFunc: func(ctx context.Context, graphKey, cypher string, params map[string]interface{}, readOnly bool) ([]row, error) {
		switch {
		case strings.Contains(cypher, "fulltext"):
			return nil, nil
		case strings.Contains(cypher, "UNION"):
			if params["id"] != "work_legacy" {
				return nil, nil
			}
			return []row{{
				"r":       &edge{Properties: map[string]interface{}{propRelationType: "LEGACY_UNKNOWN_TYPE", propRelationshipID: "relationship_legacy_1", propEvidenceRefs: []string{"evidence_legacy_1"}}},
				"srcKind": "work_item", "srcId": "work_legacy", "dstKind": "work_item", "dstId": "work_other",
			}}, nil
		default:
			switch params["id"] {
			case "work_legacy":
				return []row{fakeSubjectNodeRow("work_item", "work_legacy", "Legacy Work")}, nil
			case "work_other":
				return []row{fakeSubjectNodeRow("work_item", "work_other", "Other Work")}, nil
			default:
				return nil, nil
			}
		}
	}}
	if _, err := newFakeAdapter(t, fake).DiscoverContext(context.Background(), storage.Principal{OrgID: "org-1"}, fakeDiscoveryRequest(origin, 10)); err != nil {
		t.Fatalf("DiscoverContext() error = %v", err)
	}
	line := certifySingleDecisionLine(t, buf.Bytes(), eventspec.UnknownRelationshipTypesDropped)
	if types, _ := line["types"].([]any); line["count"] != float64(1) || len(types) != 1 || types[0] != "LEGACY_UNKNOWN_TYPE" {
		t.Errorf("unknown type line = %v, want the one dropped type", line)
	}
}

// TestTheSharedEdgeBudgetLineCertifiesThroughDiscoverContext reads a committed
// subject whose owner edge the question names and certifies the budget line.
func TestTheSharedEdgeBudgetLineCertifiesThroughDiscoverContext(t *testing.T) {
	var buf bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(previous) })
	project := contextfabric.SubjectRef{Kind: contextfabric.SubjectProject, CanonicalID: "project:checkout", Label: "checkout"}
	fake := committedWalkFake(map[string][][3]string{"project:checkout": {{"relationship.v2:a:00", "work_item", "work_item:0"}}})
	inner := fake.queryFunc
	fake.queryFunc = func(ctx context.Context, graphKey, cypher string, params map[string]interface{}, readOnly bool) ([]row, error) {
		rows, err := inner(ctx, graphKey, cypher, params, readOnly)
		if strings.Contains(cypher, "UNION") && params["id"] == "project:checkout" {
			rows = append(rows, row{
				"r":       &edge{Properties: map[string]interface{}{propRelationType: "OWNED_BY_TEAM", propRelationshipID: "relationship.v2:z:owner", propEvidenceRefs: []string{"evidence_relationship.v2:z:owner"}}},
				"srcKind": "project", "srcId": "project:checkout", "dstKind": "team", "dstId": "team:core",
			})
		}
		return rows, err
	}
	request := committedRequest(5, project)
	request.Interpretation.FactRequirements = []contextfabric.FactRequirement{{Kind: contextfabric.FactIdentity}}
	if _, err := newFakeAdapter(t, fake).DiscoverContext(context.Background(), storage.Principal{OrgID: "org-1"}, request); err != nil {
		t.Fatalf("DiscoverContext() error = %v", err)
	}
	if line := certifySingleDecisionLine(t, buf.Bytes(), eventspec.SharedEdgeBudget); line["question_named_edges"] != float64(1) {
		t.Errorf("shared edge budget line = %v, want one question-named edge", line)
	}
}

// TestTheRemovedTeamLookupLineCertifiesThroughDiscoverContext asks about a
// team its source proved gone and certifies the lookup line.
func TestTheRemovedTeamLookupLineCertifiesThroughDiscoverContext(t *testing.T) {
	var buf bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(previous) })
	askAboutTeamTango(t, map[string]interface{}{propPropertyPrefix + "gone_at": "2001-01-01 00:00:00.000000"})
	line := certifySingleDecisionLine(t, buf.Bytes(), eventspec.RemovedTeamLookup)
	if ids, _ := line["removed_ids"].([]any); line["removed"] != float64(1) || len(ids) != 1 || ids[0] != "team:tango" {
		t.Errorf("removed team lookup line = %v, want the one removed team", line)
	}
}

// TestTheGraphDecisionVocabulariesAreTheProducers requires each closed list a
// declared graph decision line carries to be the producer's own vocabulary, in
// order, so the declaration and the producer read one list.
func TestTheGraphDecisionVocabulariesAreTheProducers(t *testing.T) {
	t.Parallel()
	toStrings := func(values any) []string {
		var out []string
		switch v := values.(type) {
		case []CohortExactNameCensusBasis:
			for _, x := range v {
				out = append(out, string(x))
			}
		case []CohortPoolTruncationBasis:
			for _, x := range v {
				out = append(out, string(x))
			}
		case []CohortPoolTruncationArm:
			for _, x := range v {
				out = append(out, string(x))
			}
		case []CohortKindCensusDecision:
			for _, x := range v {
				out = append(out, string(x))
			}
		case []string:
			out = v
		}
		return out
	}
	kindBases := graphrank.CohortKindBasisVocabulary()
	var kindBasisStrings []string
	for _, basis := range kindBases {
		kindBasisStrings = append(kindBasisStrings, string(basis))
	}
	censusDecisions := toStrings(CohortKindCensusDecisionVocabulary())
	infoDecisions := slices.DeleteFunc(slices.Clone(censusDecisions), func(d string) bool { return d == string(CohortKindCensusReadFailed) })
	cells := []struct {
		name     string
		declared []string
		producer []string
	}{
		{"query embed fallback cause", eventspec.QueryEmbedFallbackCauseVocabulary(), QueryEmbedFallbackCauseVocabulary()},
		{"exact-name census basis", eventspec.CohortExactNameCensusBasisVocabulary(), toStrings(CohortExactNameCensusBasisVocabulary())},
		{"cohort kind basis", eventspec.CohortKindBasisLogVocabulary(), kindBasisStrings},
		{"pool truncation", eventspec.CohortPoolTruncationBasisLogVocabulary(), toStrings(CohortPoolTruncationBasisVocabulary())},
		{"pool truncation arms", eventspec.CohortPoolTruncationArmLogVocabulary(), append(toStrings(CohortPoolTruncationArmVocabulary()), cohortPoolTruncationUnknownArm)},
		{"kind census Info decision", eventspec.CohortKindCensusDecisionLogVocabulary(), infoDecisions},
		{"kind census Warn decision", []string{eventspec.CohortKindCensusReadFailedDecision}, []string{string(CohortKindCensusReadFailed)}},
	}
	for _, cell := range cells {
		if !slices.Equal(cell.declared, cell.producer) {
			t.Errorf("%s: declared %v, producer %v", cell.name, cell.declared, cell.producer)
		}
	}
	if eventspec.RemovedTeamLookupLoggedIDsMax != maxLoggedRemovedTeams {
		t.Errorf("removed team ids bound: declared %d, producer %d", eventspec.RemovedTeamLookupLoggedIDsMax, maxLoggedRemovedTeams)
	}
}

// TestTheExactNameCensusBasisVocabularyNamesEveryConstant requires the
// producer's basis vocabulary to name every constant of its type, so a basis
// added without it cannot reach the gate line undeclared.
func TestTheExactNameCensusBasisVocabularyNamesEveryConstant(t *testing.T) {
	t.Parallel()
	fset := token.NewFileSet()
	packages, err := parser.ParseDir(fset, ".", func(info fs.FileInfo) bool { return !strings.HasSuffix(info.Name(), "_test.go") }, 0)
	if err != nil {
		t.Fatalf("parse falkorgraph: %v", err)
	}
	var constants []string
	for _, pkg := range packages {
		for _, file := range pkg.Files {
			for _, decl := range file.Decls {
				gen, ok := decl.(*ast.GenDecl)
				if !ok || gen.Tok != token.CONST {
					continue
				}
				for _, spec := range gen.Specs {
					value, ok := spec.(*ast.ValueSpec)
					if !ok {
						continue
					}
					if ident, ok := value.Type.(*ast.Ident); ok && ident.Name == "CohortExactNameCensusBasis" {
						for _, name := range value.Names {
							constants = append(constants, name.Name)
						}
					}
				}
			}
		}
	}
	if len(constants) == 0 {
		t.Fatal("the scan found no CohortExactNameCensusBasis constant")
	}
	if got := len(CohortExactNameCensusBasisVocabulary()); got != len(constants) {
		t.Errorf("CohortExactNameCensusBasisVocabulary names %d bases, the package declares %d: %v", got, len(constants), constants)
	}
}
