package contextfabric_test

import (
	"bytes"
	"context"
	"log/slog"
	"testing"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/eventspec"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/eventspec/certify"
	"github.com/full-chaos/dev-health-acr/internal/observability"
)

// jsonEngineTelemetry is the production sink over a JSON handler at Debug.
func jsonEngineTelemetry(buf *bytes.Buffer) contextfabric.SlogEngineTelemetry {
	return contextfabric.NewSlogEngineTelemetry(slog.New(slog.NewJSONHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
}

// certifyEveryLine certifies every line of the event in the log, each singled
// out by its own payload, and returns them. It fails when there is none.
func certifyEveryLine(t *testing.T, raw []byte, event eventspec.Event) []certify.Line {
	t.Helper()
	log, err := certify.Parse(raw)
	if err != nil {
		t.Fatalf("certify.Parse() error = %v", err)
	}
	lines := log.LinesWithMsg(event.Msg)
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
		if _, ok := line["request_id"]; !ok {
			for _, field := range event.Fields {
				if field.Key == "request_id" && field.Presence == eventspec.PresenceConditional {
					assertion.NoAttribution = []string{"request_id"}
				}
			}
		}
		if _, err := certify.Certify(log, assertion); err != nil {
			t.Errorf("certify %s: %v", event.ID, err)
		}
	}
	return lines
}

func anyLine(lines []certify.Line, key string, value any) bool {
	for _, line := range lines {
		if line[key] == value {
			return true
		}
	}
	return false
}

// TestTheGroupStageLinesCertifyFromTheEngine runs a grouped turn through the
// engine and the production sink and certifies the group read, coverage
// state, member allowance and fact retention lines it writes.
func TestTheGroupStageLinesCertifyFromTheEngine(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	contextfabric.GroupStageTurnForTest(t, jsonEngineTelemetry(&buf))
	for _, event := range []eventspec.Event{eventspec.CohortGroupRead, eventspec.GroupReadCoverageState, eventspec.CohortMemberAllowance, eventspec.FactRetention} {
		for _, line := range certifyEveryLine(t, buf.Bytes(), event) {
			if line["request_id"] != contextfabric.GroupLineRequestIDForTest {
				t.Errorf("%s: request_id = %v, want the turn's", event.ID, line["request_id"])
			}
		}
	}
	coverage := certifyEveryLine(t, buf.Bytes(), eventspec.GroupReadCoverageState)
	if !anyLine(coverage, "read", "member") || !anyLine(coverage, "read", "group") {
		t.Errorf("coverage state lines = %v, want both reads observed", coverage)
	}
}

// TestTheGroupReadLineCertifiesComposedAndRefusedAtReconcile certifies the
// group read line of a read that composes and of one refused at reconcile.
func TestTheGroupReadLineCertifiesComposedAndRefusedAtReconcile(t *testing.T) {
	t.Parallel()
	for _, agree := range []bool{true, false} {
		var buf bytes.Buffer
		contextfabric.GroupReadReconcileTurnForTest(t, jsonEngineTelemetry(&buf), agree)
		lines := certifyEveryLine(t, buf.Bytes(), eventspec.CohortGroupRead)
		refusal := string(contextfabric.GroupReadRefusalMetadataConflict)
		if agree {
			refusal = ""
		}
		if !anyLine(lines, "group_read_refusal", refusal) {
			t.Errorf("agree=%t: group read lines = %v, want refusal %q", agree, lines, refusal)
		}
	}
}

// TestThePlanSeamCollapseLineCertifies runs a turn whose group axis collapsed
// onto the member kind and certifies the plan seam's line.
func TestThePlanSeamCollapseLineCertifies(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	contextfabric.PlanSeamCollapseTurnForTest(t, jsonEngineTelemetry(&buf))
	lines := certifyEveryLine(t, buf.Bytes(), eventspec.PlanGroupAxisCollapsed)
	if len(lines) != 1 || lines[0]["failed_invariant"] != string(contextfabric.FrameInvariantI6) {
		t.Errorf("plan seam lines = %v, want one I6 refusal", lines)
	}
}

// TestTheBudgetLeverLinesCertifyFromTheEngine runs turns the fact row, claim
// depth and path drop levers serve and certifies every lever line.
func TestTheBudgetLeverLinesCertifyFromTheEngine(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	contextfabric.BudgetLeverTurnsForTest(t, jsonEngineTelemetry(&buf))
	for _, event := range []eventspec.Event{eventspec.FactRowTruncation, eventspec.ClaimDepthNarrowing, eventspec.PathDrop} {
		if lines := certifyEveryLine(t, buf.Bytes(), event); !anyLine(lines, "served", true) {
			t.Errorf("%s: no served line in %v", event.ID, lines)
		}
	}
}

// TestTheMemberCutLineCertifies writes the member cut events the engine
// recorded on a served cut through the production sink and certifies them.
func TestTheMemberCutLineCertifies(t *testing.T) {
	var buf bytes.Buffer
	sink := jsonEngineTelemetry(&buf)
	ctx := observability.WithRequestID(context.Background(), contextfabric.GroupLineRequestIDForTest)
	for _, event := range contextfabric.ServedMemberCutEventsForTest(t) {
		sink.RecordMemberCut(ctx, principalOrg1, event)
	}
	if lines := certifyEveryLine(t, buf.Bytes(), eventspec.MemberCut); !anyLine(lines, "served", true) {
		t.Errorf("member cut lines = %v, want the served cut", lines)
	}
}

// TestTheOfferPhrasingLinesCertify runs the offer phraser with no runtime, with
// an applied phrasing and with a failing receipt sink, and certifies the guard
// decision and sink failure lines.
func TestTheOfferPhrasingLinesCertify(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	contextfabric.OfferPhrasingCallsForTest(slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo})))
	guards := certifyEveryLine(t, buf.Bytes(), eventspec.OfferPhrasingGuardDecision)
	if len(guards) != 3 || !anyLine(guards, "operation", "") || !anyLine(guards, "guard_outcome", string(contextfabric.OfferPhrasingGenerated)) {
		t.Errorf("guard lines = %v, want three, the no-runtime one included", guards)
	}
	sinks := certifyEveryLine(t, buf.Bytes(), eventspec.OfferPhrasingReceiptSinkFailed)
	if len(sinks) != 1 || sinks[0]["request_id"] != "req-phrase-sink" {
		t.Errorf("sink failure lines = %v, want one for the failing sink", sinks)
	}
}
