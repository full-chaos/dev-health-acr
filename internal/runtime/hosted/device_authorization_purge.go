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

func startDeviceAuthorizationPurge(ctx context.Context, cfg config.Config, purger deviceAuthorizationPurger, logger *slog.Logger) (func() error, error) {
	return func() error { return nil }, nil
}
