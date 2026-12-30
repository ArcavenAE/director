package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// A restart can cast a seat before the hub is up. The preflight then waits for
// the hub, for a bounded time, instead of exiting and leaving the seat to be
// cast again. Only an answer that an unreachable hub gives is waited on.

const (
	preflightHubWaitTotal = 10 * time.Minute
	preflightHubWaitFirst = time.Second
	preflightHubWaitCap   = 15 * time.Second
	// preflightHubRequestMax is one request's time, the client's own default.
	preflightHubRequestMax = 5 * time.Second
	// preflightLocalGrace is how long a lost local connection may take to come
	// back before it ends the wait. The client retries every 2s.
	preflightLocalGrace = 5 * time.Second
	preflightLocalPoll  = 100 * time.Millisecond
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

// refusedForGood reports a refusal a dropped connection cannot have made: the
// hub answering that the bucket or stream is not there, or the local broker
// having refused a publish. Anything else from an interrupted attempt is unknown.
func refusedForGood(err error, ring *violationRing, since time.Time) bool {
	if errors.Is(err, jetstream.ErrBucketNotFound) || errors.Is(err, jetstream.ErrStreamNotFound) {
		return true
	}
	return !errors.Is(err, nats.ErrNoResponders) && ring.any(since)
}

// preflightAttemptHook runs as each attempt starts, with the bound's deadline
// (zero when there is no wait). A var so a test can watch or disturb attempts.
var preflightAttemptHook = func(*nats.Conn, time.Time) {}

// preflightGlobalWaiting is preflightGlobal, repeated while the hub does not
// answer, until the bound is spent or ctx ends. The bound covers the requests as
// well as the pauses between them. A local broker that stays lost ends the wait;
// one that comes back does not.
func preflightGlobalWaiting(ctx context.Context, nc *nats.Conn, cfg globalConfig, ring *violationRing) error {
	total := preflightHubWaitBound()
	start := time.Now()
	delay := preflightHubWaitFirst
	attemptCtx := ctx
	if total > 0 {
		var cancel context.CancelFunc
		attemptCtx, cancel = context.WithDeadline(ctx, start.Add(total))
		defer cancel()
	}
	lost := nc.StatusChanged(nats.RECONNECTING, nats.CLOSED)
	localLost := func(err error) error {
		return fmt.Errorf("the local broker connection was lost while waiting for the hub in domain %q: %w", cfg.Domain, err)
	}
	// dropped takes the queued notices and reports whether there were any. A
	// notice says the connection was lost, not that it still is.
	dropped := func() (seen bool) {
		for {
			select {
			case <-lost:
				seen = true
			default:
				return seen
			}
		}
	}
	// localUp looks at the connection now, and gives a lost one the grace to
	// come back, inside the bound.
	localUp := func() bool {
		until := time.Now().Add(preflightLocalGrace)
		for !nc.IsConnected() {
			if nc.IsClosed() || !time.Now().Before(until) {
				return false
			}
			select {
			case <-time.After(preflightLocalPoll):
			case <-attemptCtx.Done():
				return false
			}
		}
		return true
	}
	gaveUp := func(err error) error {
		return fmt.Errorf("waited %s for the hub in domain %q and gave up: %w", time.Since(start).Round(time.Second), cfg.Domain, err)
	}
	for attempt := 1; ; attempt++ {
		deadline, _ := attemptCtx.Deadline()
		preflightAttemptHook(nc, deadline)
		err := preflightGlobal(attemptCtx, nc, cfg)
		spent := time.Since(start)
		if err == nil {
			if attempt > 1 {
				fmt.Fprintf(os.Stderr, "director-mcp preflight: the hub answered after %s\n", spent.Round(time.Second))
			}
			return nil
		}
		if total == 0 || ctx.Err() != nil {
			return err
		}
		if refusedForGood(err, ring, start) {
			return err
		}
		// Otherwise an attempt that lost the local connection says nothing
		// about the hub, and is tried again. Requests on a lost connection
		// time out as an unreachable hub's do.
		if dropped() || !nc.IsConnected() {
			if !localUp() {
				if ctx.Err() != nil {
					return err
				}
				return localLost(err)
			}
		} else if !hubNotAnswering(err, ring, start) {
			return err
		}
		spent = time.Since(start)
		if spent >= total {
			return gaveUp(err)
		}
		pause := min(delay, total-spent)
		fmt.Fprintf(os.Stderr, "director-mcp preflight: waiting for the hub, %s of %s spent, next try in %s: %v\n",
			spent.Round(time.Second), total, pause.Round(time.Millisecond), err)
		select {
		case <-time.After(pause):
		case <-lost:
		case <-ctx.Done():
			return err
		}
		if !localUp() {
			if ctx.Err() != nil {
				return err
			}
			return localLost(err)
		}
		if time.Since(start) >= total {
			return gaveUp(err)
		}
		delay = min(delay*2, preflightHubWaitCap)
	}
}
