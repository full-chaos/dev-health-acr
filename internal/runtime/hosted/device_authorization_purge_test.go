package hosted

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/full-chaos/dev-health-acr/internal/config"
)

type fakeDeviceAuthorizationPurger struct {
	mu        sync.Mutex
	purges    []time.Duration
	limits    []int
	deleted   int
	remaining int
	err       error
	countErr  error
	counts    int
}

func (f *fakeDeviceAuthorizationPurger) PurgeExpiredDeviceAuthorizations(_ context.Context, _ time.Time, grace time.Duration, limit int) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.purges = append(f.purges, grace)
	f.limits = append(f.limits, limit)
	return f.deleted, f.err
}

func (f *fakeDeviceAuthorizationPurger) CountExpiredDeviceAuthorizations(_ context.Context, _ time.Time, _ time.Duration, _ int) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.counts++
	return f.remaining, f.countErr
}

// The device authorization purge has its own tick: a config with no OAuth
// login still runs it at startup, with the request grace and the batch limit.
func TestStartDeviceAuthorizationPurge_runsWithoutOAuthConfigured(t *testing.T) {
	cfg := config.Config{OAuthRequestPurgeGrace: 48 * time.Hour, OAuthClientIdleTTL: 24 * time.Hour}
	if cfg.OAuthConfigured() {
		t.Fatal("fixture must have OAuth unconfigured")
	}
	purger := &fakeDeviceAuthorizationPurger{}

	closeLoop, err := startDeviceAuthorizationPurge(context.Background(), cfg, purger, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = closeLoop() })

	purger.mu.Lock()
	defer purger.mu.Unlock()
	if len(purger.purges) != 1 || purger.purges[0] != 48*time.Hour || purger.limits[0] != defaultDeviceAuthorizationPurgeBatchLimit {
		t.Fatalf("startup purge grace=%v limits=%v; want one run with 48h and %d", purger.purges, purger.limits, defaultDeviceAuthorizationPurgeBatchLimit)
	}
}

// A missing DELETE grant fails startup loudly, like the other purge loops.
func TestStartDeviceAuthorizationPurge_missingDeleteGrantFailsStartup(t *testing.T) {
	wantErr := errors.New("permission denied for table acr.device_authorizations")
	purger := &fakeDeviceAuthorizationPurger{err: wantErr}

	closeLoop, err := startDeviceAuthorizationPurge(context.Background(), config.Config{OAuthRequestPurgeGrace: time.Hour}, purger, nil)

	if !errors.Is(err, wantErr) || closeLoop != nil {
		t.Fatalf("error = %v, closer present = %t; want %v and no closer", err, closeLoop != nil, wantErr)
	}
}

// Every tick logs one Info line with the deleted and remaining-eligible
// counts, zeros included; a failed purge is not probed.
func TestStartDeviceAuthorizationPurge_logsDeletedAndRemainingOnEveryTick(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelInfo}))
	purger := &fakeDeviceAuthorizationPurger{deleted: 3, remaining: 7}

	closeLoop, err := startDeviceAuthorizationPurge(context.Background(), config.Config{OAuthRequestPurgeGrace: time.Hour}, purger, logger)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = closeLoop() })

	line := strings.TrimSpace(logs.String())
	for _, want := range []string{`msg="device authorization purge"`, "device_authorizations=3", "device_authorizations_remaining=7"} {
		if !strings.Contains(line, want) {
			t.Fatalf("line %q lacks %q", line, want)
		}
	}
	if strings.Count(line, "\n") != 0 {
		t.Fatalf("want exactly one line, got %q", line)
	}
}

func TestStartDeviceAuthorizationPurge_failedPurgeIsNotProbed(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelInfo}))
	purger := &fakeDeviceAuthorizationPurger{err: errors.New("boom")}

	if closeLoop, err := startDeviceAuthorizationPurge(context.Background(), config.Config{OAuthRequestPurgeGrace: time.Hour}, purger, logger); err == nil || closeLoop != nil {
		t.Fatalf("want a startup error and no closer, got err=%v", err)
	}
	purger.mu.Lock()
	defer purger.mu.Unlock()
	if purger.counts != 0 || strings.Contains(logs.String(), "remaining") {
		t.Fatalf("a failed purge was probed or logged remaining: counts=%d logs=%q", purger.counts, logs.String())
	}
}
