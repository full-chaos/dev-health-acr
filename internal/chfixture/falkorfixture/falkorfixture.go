// Package falkorfixture starts FalkorDB test containers. It lives apart from chfixture so the container-start
// gate (RequireContainers) can be imported by the one function that starts the container.
package falkorfixture

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/full-chaos/dev-health-acr/internal/chfixture"
	"github.com/full-chaos/dev-health-acr/internal/chfixture/startterm"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
)

type startFunc func(context.Context, testcontainers.GenericContainerRequest) (testcontainers.Container, error)

// Option changes the container request.
type Option func(*testcontainers.ContainerRequest)

// WithLabels adds container labels.
func WithLabels(labels map[string]string) Option {
	return func(r *testcontainers.ContainerRequest) { r.Labels = labels }
}

// Start runs a FalkorDB container that is serving, and terminates it when the test ends. A failed start
// (readiness timeout, probe error, cancelled context) terminates the container before the test fails, because
// testcontainers returns the container with the start error and does not remove it.
func Start(ctx context.Context, t testing.TB, image string, opts ...Option) testcontainers.Container {
	t.Helper()
	chfixture.RequireContainers(t)
	container, err := startServing(ctx, t, image, opts, testcontainers.GenericContainer)
	if err != nil {
		t.Fatalf("start FalkorDB container: %v", err)
	}
	t.Cleanup(func() {
		if err := container.Terminate(context.Background()); err != nil {
			t.Errorf("terminate FalkorDB container: %v", err)
		}
	})
	return container
}

const (
	serveBudget    = 2 * time.Minute
	minRetryBudget = 45 * time.Second
)

// clockNow is the clock of the restart budget; a test replaces it with a fake one.
var clockNow = time.Now

type logger interface {
	Helper()
	Logf(string, ...any)
}

type strategyFunc func(time.Duration) wait.Strategy

// startServing runs the budgeted start (startRetrying) and, when it ends because a create found no image after
// testcontainers' pull (CHAOS-12855), runs the whole budgeted start again (startterm.StartUntilImageServes). The
// image retry stays outside every budget: inside one, its pauses and starts would stretch the budget (Codex r2 and
// r3 on #2006 found three such paths), so a budgeted start never retries an image and never outlives its budget.
func startServing(ctx context.Context, t logger, image string, opts []Option, create startFunc) (testcontainers.Container, error) {
	t.Helper()
	return startServingWithin(ctx, t, image, opts, create, chfixture.FalkorReadyWithin, serveBudget, minRetryBudget)
}

func startServingWithin(ctx context.Context, t logger, image string, opts []Option, create startFunc, strategy strategyFunc, total, floor time.Duration) (testcontainers.Container, error) {
	t.Helper()
	// startRetryingWithin terminates the container of every failed start itself; a removal that failed is in its
	// error, which ends the retry.
	return startterm.StartUntilImageServes(ctx, func() (testcontainers.Container, error) {
		return startRetryingWithin(ctx, t, image, opts, create, strategy, total, floor)
	})
}

func startRetrying(ctx context.Context, t logger, image string, opts []Option, create startFunc) (testcontainers.Container, error) {
	t.Helper()
	return startRetryingWithin(ctx, t, image, opts, create, chfixture.FalkorReadyWithin, serveBudget, minRetryBudget)
}

// startRetryingWithin starts a container and restarts it ONCE, on a new port mapping with what is left of total and
// only when at least floor is left, when the failed container was terminated cleanly and the wait named one of two
// causes: the published port never answered while the server did inside the container, or the server answered PING
// and then stalled everywhere (a FalkorDB 4.20.2 deadlock at start; chris 2026-12-06 on CHAOS-14821 allows a restart
// here and supersedes ruling b' of CHAOS-11313 for this fixture only). The one restart is shared by both causes; a
// second failure of either kind is final and names the first. Every other failure is final.
func startRetryingWithin(ctx context.Context, t logger, image string, opts []Option, create startFunc, strategy strategyFunc, total, floor time.Duration) (testcontainers.Container, error) {
	t.Helper()
	began := clockNow()
	deadline := began.Add(total)
	req := request(image, opts)
	req.WaitingFor = strategy(total)
	container, err := create(ctx, req)
	if err == nil {
		return container, nil
	}
	if cleanupErr := startterm.Terminate(container); cleanupErr != nil {
		// Joined as startterm's terminate failure, which startterm.StartUntilImageServes never retries over.
		return container, startterm.JoinTerminateFailure(err, cleanupErr)
	}
	wedgedFirst := errors.Is(err, chfixture.ErrServerWedged)
	if !wedgedFirst && !errors.Is(err, chfixture.ErrPublishedPortUnreachable) {
		return container, err
	}
	// One absolute deadline from the first create: the replacement request is built first (an Option may take time),
	// then the floor check and the strategy budget both read deadline - now, so the restart never outlives total.
	req = request(image, opts)
	budget := deadline.Sub(clockNow())
	if budget < floor {
		return container, fmt.Errorf("no restart: %s of the %s budget left, less than %s: %w", budget.Round(time.Millisecond), total, floor, err)
	}
	var wedged *chfixture.ServerWedgedError
	var unreachable *chfixture.PortUnreachableError
	switch {
	case wedgedFirst && errors.As(err, &wedged):
		t.Logf("falkordb-fixture: server wedged, restarting once attempt=2 graph=%s served_try=%d silent=%s elapsed=%s", wedged.Graph, wedged.ServedTry, wedged.Silent, wedged.Elapsed)
	case wedgedFirst:
		t.Logf("falkordb-fixture: server wedged, restarting once attempt=2 graph=unknown served_try=0 silent=0s elapsed=%s", clockNow().Sub(began).Round(time.Millisecond))
	case errors.As(err, &unreachable):
		t.Logf("falkordb-fixture: published port unreachable, restarting once port=%s tries=%d elapsed=%s", unreachable.Port, unreachable.Tries, unreachable.Elapsed)
	default:
		t.Logf("falkordb-fixture: published port unreachable, restarting once port=unknown tries=0 elapsed=%s", clockNow().Sub(began).Round(time.Millisecond))
	}
	// The first failure carries the stack trace of a stalled server; it is logged before the second start.
	t.Logf("falkordb-fixture: first failure (retry budget %s):\n%v", budget, err)
	req.WaitingFor = strategy(budget)
	container, err2 := start(ctx, req, create)
	if err2 != nil {
		first, _, _ := strings.Cut(err.Error(), "\n")
		return container, startterm.NoRetry(fmt.Errorf("falkordb restarted once (first failure: %s) and failed again: %w", first, err2))
	}
	if wedgedFirst {
		t.Logf("falkordb-fixture: restart won attempt=2")
	}
	return container, nil
}

func request(image string, opts []Option) testcontainers.GenericContainerRequest {
	// Not an `Image:` field on purpose: scripts/ci/test-testcontainers-image-pins.sh checks the pin at each Start call site.
	req := testcontainers.ContainerRequest{
		ExposedPorts: []string{"6379/tcp"},
		WaitingFor:   chfixture.FalkorReady(),
	}
	req.Image = image
	for _, opt := range opts {
		opt(&req)
	}
	return testcontainers.GenericContainerRequest{ContainerRequest: req, Started: true}
}

// start returns the container that failed to start only so a caller can prove it is gone; it is already terminated.
func start(ctx context.Context, req testcontainers.GenericContainerRequest, create startFunc) (testcontainers.Container, error) {
	container, err := create(ctx, req)
	return container, startterm.TerminateFailed(container, err)
}

// imageRetried is create with the missing-image retry (CHAOS-12855), for a start with no budget: the live
// readiness test. A refused create's container is terminated before the next start.
func imageRetried(create startFunc) startFunc {
	return func(ctx context.Context, req testcontainers.GenericContainerRequest) (testcontainers.Container, error) {
		return startterm.StartUntilImageServes(ctx, func() (testcontainers.Container, error) {
			container, err := create(ctx, req)
			if err != nil && startterm.ImageMissingAtCreate(err) {
				return nil, startterm.TerminateFailed(container, err)
			}
			return container, err
		})
	}
}
