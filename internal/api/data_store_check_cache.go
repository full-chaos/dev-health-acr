package api

import (
	"context"
	"errors"
	"sync"
	"time"
)

const cachedCheckProbeTimeout = 10 * time.Second

// NewCachedCheck wraps inner so concurrent calls share one probe and a result
// (success or failure) is reused for ttl. A stop or a recovery is therefore
// seen within ttl. A ttl <= 0 returns inner unchanged.
func NewCachedCheck(inner ReadinessCheck, ttl time.Duration, now func() time.Time) ReadinessCheck {
	if ttl <= 0 {
		return inner
	}
	if now == nil {
		now = time.Now
	}
	return &cachedCheck{inner: inner, ttl: ttl, now: now}
}

type cachedCheck struct {
	inner ReadinessCheck
	ttl   time.Duration
	now   func() time.Time

	mu        sync.Mutex
	flight    *probeFlight
	have      bool
	checkedAt time.Time
	err       error
}

type probeFlight struct {
	done chan struct{}
	err  error
}

func (c *cachedCheck) Name() string { return c.inner.Name() }

func (c *cachedCheck) Check(ctx context.Context) error {
	c.mu.Lock()
	if c.have && c.now().Sub(c.checkedAt) < c.ttl {
		err := c.err
		c.mu.Unlock()
		return err
	}
	flight := c.flight
	if flight == nil {
		flight = &probeFlight{done: make(chan struct{})}
		c.flight = flight
		go c.probe(ctx, flight)
	}
	c.mu.Unlock()
	select {
	case <-flight.done:
		return flight.err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// probe runs detached from the first caller's cancellation so one cancelled
// request cannot fail the callers that share its probe.
func (c *cachedCheck) probe(ctx context.Context, flight *probeFlight) {
	probeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cachedCheckProbeTimeout)
	defer cancel()
	var err error
	func() {
		defer func() {
			if recover() != nil {
				err = errors.New("data store check panicked")
			}
		}()
		err = c.inner.Check(probeCtx)
	}()
	c.mu.Lock()
	c.have, c.checkedAt, c.err = true, c.now(), err
	c.flight = nil
	flight.err = err
	c.mu.Unlock()
	close(flight.done)
}
