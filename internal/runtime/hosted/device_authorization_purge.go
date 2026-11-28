package hosted

import (
	"context"
	"log/slog"
	"time"

	"github.com/full-chaos/dev-health-acr/internal/config"
)

const (
	defaultDeviceAuthorizationPurgeInterval   = 5 * time.Minute
	defaultDeviceAuthorizationPurgeBatchLimit = 500
	deviceAuthorizationPurgeFailureMessage    = "device authorization purge tick failed; retrying on next tick"
)

type deviceAuthorizationPurger interface {
	PurgeExpiredDeviceAuthorizations(ctx context.Context, now time.Time, grace time.Duration, limit int) (int, error)
	CountExpiredDeviceAuthorizations(ctx context.Context, now time.Time, grace time.Duration, limit int) (int, error)
}

// startDeviceAuthorizationPurge runs the device authorization purge on its own
// tick, whether or not the OAuth login is configured: the plain CLI device flow
// writes acr.device_authorizations rows in every deployment. Its initial purge
// proves DELETE on the table, so a missing grant fails startup. Every tick logs
// one Info line (counts only): the rows deleted and, after a purge that did not
// fail, how many are still eligible (capped at the batch limit + 1).
func startDeviceAuthorizationPurge(ctx context.Context, cfg config.Config, purger deviceAuthorizationPurger, logger *slog.Logger) (func() error, error) {
	grace := cfg.OAuthRequestPurgeGrace
	purge := func(ctx context.Context, before time.Time, limit int) (int, error) {
		deleted, err := purger.PurgeExpiredDeviceAuthorizations(ctx, before, grace, limit)
		attrs := []any{"device_authorizations", deleted}
		if err == nil {
			var remaining int
			if remaining, err = purger.CountExpiredDeviceAuthorizations(ctx, before, grace, limit); err == nil {
				attrs = append(attrs, "device_authorizations_remaining", remaining)
			}
		}
		if logger != nil {
			logger.InfoContext(ctx, "device authorization purge", attrs...)
		}
		return deleted, err
	}
	return startBoundedPurgeLoop(ctx, purge, nil, packetPurgeSlogObserver(logger), defaultDeviceAuthorizationPurgeInterval, defaultDeviceAuthorizationPurgeBatchLimit, deviceAuthorizationPurgeFailureMessage)
}
