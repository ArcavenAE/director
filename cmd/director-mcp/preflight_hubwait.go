package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/nats-io/nats.go"
)

// A restart can cast a seat before the hub is up. The preflight then waits for
// the hub, for a bounded time, instead of exiting and leaving the seat to be
// cast again. Only an answer that an unreachable hub gives is waited on.

const (
	preflightHubWaitTotal = 10 * time.Minute
	preflightHubWaitFirst = time.Second
	preflightHubWaitCap   = 15 * time.Second
)

// preflightHubWaitEnv overrides the bound, as a Go duration. "0" is no wait. An
// unreadable or negative value keeps the default and says so.
const preflightHubWaitEnv = "DIRECTOR_PREFLIGHT_HUB_WAIT"

func preflightHubWaitBound() time.Duration {
	v := os.Getenv(preflightHubWaitEnv)
	if v == "" {
		return preflightHubWaitTotal
	}
	d, err := time.ParseDuration(v)
	if err != nil || d < 0 {
		fmt.Fprintf(os.Stderr, "director-mcp preflight: %s=%q is not a duration of zero or more; keeping %s\n", preflightHubWaitEnv, v, preflightHubWaitTotal)
		return preflightHubWaitTotal
	}
	return d
}

// hubNotAnswering reports the two shapes an unreachable hub takes: no
// responders, and a request that ran out of time. A wrong domain name and a
// credential without this cluster's stream take the first shape too, and cannot
// be told apart from here. A timeout after the local broker refused a publish
// on this connection is a permission on this cluster, not the hub.
func hubNotAnswering(err error, ring *violationRing, since time.Time) bool {
	if errors.Is(err, nats.ErrNoResponders) {
		return true
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, nats.ErrTimeout) {
		return !ring.any(since)
	}
	return false
}

// preflightGlobalWaiting is preflightGlobal, repeated while the hub does not
// answer, until the bound is spent or ctx ends.
func preflightGlobalWaiting(ctx context.Context, nc *nats.Conn, cfg globalConfig, ring *violationRing) error {
	total := preflightHubWaitBound()
	start := time.Now()
	delay := preflightHubWaitFirst
	for attempt := 1; ; attempt++ {
		err := preflightGlobal(ctx, nc, cfg)
		spent := time.Since(start)
		if err == nil {
			if attempt > 1 {
				fmt.Fprintf(os.Stderr, "director-mcp preflight: the hub answered after %s\n", spent.Round(time.Second))
			}
			return nil
		}
		if total == 0 || ctx.Err() != nil || !hubNotAnswering(err, ring, start) {
			return err
		}
		if spent >= total {
			return fmt.Errorf("waited %s for the hub in domain %q and gave up: %w", spent.Round(time.Second), cfg.Domain, err)
		}
		pause := min(delay, total-spent)
		fmt.Fprintf(os.Stderr, "director-mcp preflight: waiting for the hub, %s of %s spent, next try in %s: %v\n",
			spent.Round(time.Second), total, pause.Round(time.Millisecond), err)
		select {
		case <-time.After(pause):
		case <-ctx.Done():
			return err
		}
		delay = min(delay*2, preflightHubWaitCap)
	}
}
