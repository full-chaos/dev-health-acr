package api

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	contractsv1 "github.com/full-chaos/dev-health-acr/internal/contracts/v1"
	"github.com/full-chaos/dev-health-acr/internal/limits"
	"github.com/full-chaos/dev-health-acr/internal/storage"
)

// A run that ends without an answer (error, cancel, run_lost) is charged the
// model tokens it spent before its end (CHAOS-14327, owner decision F41).

// failedRunSpentTokens is over the harness class MaxTokens (16000), so a
// charge checked against the class budget would be denied, not recorded.
const failedRunSpentTokens = 17321

type unavailablePlanRuntime struct{}

func (unavailablePlanRuntime) PlanReads(context.Context, storage.Principal, contextfabric.ReadPlanningInput) (contextfabric.ReadPlan, contextfabric.ModelExecutionReceipt, error) {
	started := time.Date(2026, 1, 5, 12, 0, 0, 0, time.UTC)
	return contextfabric.ReadPlan{}, contextfabric.ModelExecutionReceipt{
		Operation: contextfabric.ModelOperationPlanReads, Provider: "synthetic", Model: "model-test", ModelVersion: "model-test",
		PromptVersion: "plan-reads-v1", SchemaVersion: "plan-reads-output-v1", EvaluatorVersion: "eval-v1",
		StartedAt: started, CompletedAt: started.Add(time.Second), Attempts: 1,
		InputDigest: strings.Repeat("a", 64), Outcome: "unavailable",
		Usage: contextfabric.ModelUsage{InputTokens: 12000, OutputTokens: 5321, TotalTokens: failedRunSpentTokens},
	}, contextfabric.ErrModelUnavailable
}

// spendingInvestigator makes one model call through the service's own
// receipt path before it runs inner.
type spendingInvestigator struct{ inner contextfabric.Investigator }

func (s spendingInvestigator) Investigate(ctx context.Context, principal storage.Principal, request contextfabric.InvestigationRequest) (contextfabric.InvestigationResult, error) {
	contextfabric.RuntimeReadPlanner{Runtime: unavailablePlanRuntime{}, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}.PlanReads(ctx, principal, contextfabric.ReadPlanningInput{Question: request.Question, RequestID: request.RequestID})
	return s.inner.Investigate(ctx, principal, request)
}

func syncJSON(r *http.Request) { r.Header.Del(contractsv1.ContextFabricPreferHeader) }

// closedRunUsage waits until the run's claim on app 0 is closed and returns
// its usage.
func closedRunUsage(t *testing.T, harness *submissionHarness) limits.UsageCounters {
	t.Helper()
	waitFor(t, func() bool { return harness.investigator.lastPrincipal.Load() != nil })
	principal := harness.runPrincipal(t)
	waitFor(t, func() bool { return contextUsage(t, harness.apps[0], principal).Completed == 1 })
	if err := harness.apps[0].DrainDetachedRuns(context.Background()); err != nil {
		t.Fatal(err)
	}
	return contextUsage(t, harness.apps[0], principal)
}

func streamTerminalCode(t *testing.T, stream *liveStream) string {
	t.Helper()
	frames := stream.rest(5 * time.Second)
	if len(frames) == 0 {
		t.Fatal("stream ended with no frame")
	}
	last := frames[len(frames)-1].event
	if last.Error == nil {
		t.Fatalf("stream terminal %+v, want an error", last)
	}
	return last.Error.Error.Code
}

func openSpendingStream(t *testing.T, harness *submissionHarness, server *httptest.Server, submissionID string) *liveStream {
	t.Helper()
	request := harness.streamRequest(server, harness.tokenA, submissionID)
	stream, response := openLiveStream(t, request)
	if stream == nil {
		body, _ := io.ReadAll(response.Body)
		t.Fatalf("stream create = %d %s", response.StatusCode, body)
	}
	return stream
}

// loseRun stalls app 0's holder, moves past the lease and has app 1 take
// the run over; the holder then wakes and ends its run lost.
func loseRun(t *testing.T, harness *submissionHarness, stalled *stallingRunStore) {
	t.Helper()
	waitEntered(t, harness.investigator.entered)
	stalled.stall()
	harness.clock.Advance(contextfabric.RunLeaseTTL + time.Second)
	count, err := harness.apps[1].TakeOverLostRuns(context.Background())
	if err != nil || count != 1 {
		t.Fatalf("takeover = %d (%v), want 1", count, err)
	}
	stalled.resume()
}

func TestFailedRunChargesSpentModelUsage(t *testing.T) {
	for _, tc := range []struct {
		name string
		run  func(t *testing.T, harness *submissionHarness, stalled *stallingRunStore, submissionID string)
	}{
		{"error/sse", func(t *testing.T, h *submissionHarness, _ *stallingRunStore, id string) {
			h.investigator.mode.Store(int32(runFail))
			stream := openSpendingStream(t, h, h.serveApp(0), id)
			if code := streamTerminalCode(t, stream); code != "upstream_unavailable" {
				t.Fatalf("terminal %s, want upstream_unavailable", code)
			}
		}},
		{"error/json", func(t *testing.T, h *submissionHarness, _ *stallingRunStore, id string) {
			h.investigator.mode.Store(int32(runFail))
			response, body := h.respondAsync(h.serveApp(0), h.tokenA, id, syncJSON)
			if code, _ := errorCodeOf(t, body); response.StatusCode != http.StatusServiceUnavailable || code != "upstream_unavailable" {
				t.Fatalf("create = %d %s, want 503 upstream_unavailable", response.StatusCode, body)
			}
		}},
		{"error/json-async", func(t *testing.T, h *submissionHarness, _ *stallingRunStore, id string) {
			h.investigator.mode.Store(int32(runFail))
			if response, body := h.respondAsync(h.serveApp(0), h.tokenA, id, nil); response.StatusCode != http.StatusAccepted {
				t.Fatalf("create = %d %s", response.StatusCode, body)
			}
		}},
		{"cancel/sse", func(t *testing.T, h *submissionHarness, _ *stallingRunStore, id string) {
			h.investigator.mode.Store(int32(runBlockThenSave))
			stream := openSpendingStream(t, h, h.serveApp(0), id)
			waitEntered(t, h.investigator.entered)
			if recorder := h.cancelRun(1, h.tokenA, id); recorder.Code != http.StatusAccepted {
				t.Fatalf("cancel = %d %s", recorder.Code, recorder.Body.String())
			}
			if code := streamTerminalCode(t, stream); code != contractsv1.ErrorCodeCanceled {
				t.Fatalf("terminal %s, want canceled", code)
			}
		}},
		{"cancel/json", func(t *testing.T, h *submissionHarness, _ *stallingRunStore, id string) {
			h.investigator.mode.Store(int32(runBlockThenSave))
			server := h.serveApp(0)
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan error, 1)
			go func() {
				request := h.streamRequest(server, h.tokenA, id).WithContext(ctx)
				response, err := http.DefaultClient.Do(request)
				if err == nil {
					_ = response.Body.Close()
				}
				done <- err
			}()
			waitEntered(t, h.investigator.entered)
			cancel()
			if err := <-done; !errors.Is(err, context.Canceled) {
				t.Fatalf("client request ended %v, want canceled by the client", err)
			}
		}},
		{"cancel/json-async", func(t *testing.T, h *submissionHarness, _ *stallingRunStore, id string) {
			h.investigator.mode.Store(int32(runBlockThenSave))
			if response, body := h.respondAsync(h.serveApp(0), h.tokenA, id, nil); response.StatusCode != http.StatusAccepted {
				t.Fatalf("create = %d %s", response.StatusCode, body)
			}
			waitEntered(t, h.investigator.entered)
			if recorder := h.cancelRun(1, h.tokenA, id); recorder.Code != http.StatusAccepted {
				t.Fatalf("cancel = %d %s", recorder.Code, recorder.Body.String())
			}
		}},
		{"run_lost/sse", func(t *testing.T, h *submissionHarness, stalled *stallingRunStore, id string) {
			h.investigator.mode.Store(int32(runBlockThenSave))
			stream := openSpendingStream(t, h, h.serveApp(0), id)
			loseRun(t, h, stalled)
			if code := streamTerminalCode(t, stream); code != contractsv1.ErrorCodeRunLost {
				t.Fatalf("terminal %s, want run_lost", code)
			}
		}},
		{"run_lost/json-async", func(t *testing.T, h *submissionHarness, stalled *stallingRunStore, id string) {
			h.investigator.mode.Store(int32(runBlockThenSave))
			if response, body := h.respondAsync(h.serveApp(0), h.tokenA, id, nil); response.StatusCode != http.StatusAccepted {
				t.Fatalf("create = %d %s", response.StatusCode, body)
			}
			loseRun(t, h, stalled)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			harness, store, _ := newLeaseHarness(t, 2)
			stalled := &stallingRunStore{RunStore: store}
			harness.apps[0].runtime.InvestigationRuns = stalled
			t.Cleanup(stalled.resume)
			harness.useInvestigator(spendingInvestigator{inner: harness.investigator})
			tc.run(t, harness, stalled, "submission-spent-"+strings.NewReplacer("/", "-", "_", "-").Replace(tc.name))
			got := closedRunUsage(t, harness)
			if got.Tokens != failedRunSpentTokens || got.Items != 0 || got.Bytes != 0 || got.Admitted != 1 || got.Completed != 1 || got.Denied != 0 {
				t.Fatalf("usage after a %s end %+v, want Tokens %d (the model tokens spent), Items 0, Bytes 0 on one closed claim", tc.name, got, failedRunSpentTokens)
			}
		})
	}
}

func TestFailedRunThatSpentNothingChargesZero(t *testing.T) {
	for _, tc := range []struct {
		name string
		run  func(t *testing.T, harness *submissionHarness, id string)
	}{
		{"error/sse", func(t *testing.T, h *submissionHarness, id string) {
			stream := openSpendingStream(t, h, h.serveApp(0), id)
			if code := streamTerminalCode(t, stream); code != "upstream_unavailable" {
				t.Fatalf("terminal %s, want upstream_unavailable", code)
			}
		}},
		{"error/json", func(t *testing.T, h *submissionHarness, id string) {
			if response, body := h.respondAsync(h.serveApp(0), h.tokenA, id, syncJSON); response.StatusCode != http.StatusServiceUnavailable {
				t.Fatalf("create = %d %s, want 503", response.StatusCode, body)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			harness, _, _ := newLeaseHarness(t, 1)
			harness.investigator.mode.Store(int32(runFail))
			tc.run(t, harness, "submission-nospend-"+strings.ReplaceAll(tc.name, "/", "-"))
			got := closedRunUsage(t, harness)
			if got.Tokens != 0 || got.Items != 0 || got.Bytes != 0 || got.Completed != 1 || got.Denied != 0 {
				t.Fatalf("usage after a %s end with no model spend %+v, want zero on one closed claim", tc.name, got)
			}
		})
	}
}

func TestCompletedRunIsChargedOnceForItsAnswer(t *testing.T) {
	harness, _, _ := newLeaseHarness(t, 1)
	harness.useInvestigator(spendingInvestigator{inner: harness.investigator})
	response, body := harness.respondAsync(harness.serveApp(0), harness.tokenA, "submission-spent-result", syncJSON)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("create = %d %s", response.StatusCode, body)
	}
	got := closedRunUsage(t, harness)
	if got.Bytes == 0 || got.Tokens != (got.Bytes+3)/4 || got.Completed != 1 || got.Denied != 0 {
		t.Fatalf("usage after a result %+v, want only the served answer's charge (tokens = ceil(bytes/4)), not the model tokens added", got)
	}
}
