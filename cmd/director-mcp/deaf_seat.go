package main

// What a seat does when its global side cannot be read (aae-orc-rahpc): a wait
// keeps its budget and says so, the cue goes on raising local mail, and a seat
// that is not waiting is told once.

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

const (
	// hubCallFloor and hubCallCap bound one hub call made on behalf of a wait:
	// never so short that a healthy link reads as silent, never longer than the
	// library's own request timeout.
	hubCallFloor = time.Second
	hubCallCap   = 5 * time.Second

	// globalUnreadAfter is how long the cue fails to read the global side
	// before it says so, and globalUnreadEvery the least time between two such
	// notices.
	globalUnreadAfter = 5 * time.Minute
	globalUnreadEvery = time.Hour

	globalUnreadKind = "global-unread"
)

// hubBudget is one wait's allowance for the hub. The hub is asked once per wait
// whether it answers, and every later step of the same wait takes that answer.
type hubBudget struct {
	deadline time.Time
	mu       sync.Mutex
	asked    bool
	err      error
}

type hubBudgetKey struct{}

func withHubBudget(ctx context.Context, timeout time.Duration) context.Context {
	return context.WithValue(ctx, hubBudgetKey{}, &hubBudget{deadline: time.Now().Add(timeout)})
}

func hubBudgetFrom(ctx context.Context) *hubBudget {
	h, _ := ctx.Value(hubBudgetKey{}).(*hubBudget)
	return h
}

// callContext bounds a hub call by what is left of the wait, inside the floor
// and the cap.
func (h *hubBudget) callContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, max(hubCallFloor, min(hubCallCap, time.Until(h.deadline))))
}

// hubSilent reports whether this wait asked the hub and got no answer. The hub
// reads that follow a wait are left out then: they would only time out.
func hubSilent(ctx context.Context) bool {
	h := hubBudgetFrom(ctx)
	if h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.err != nil
}

// check asks the hub about this session's durable before a wait pulls from it.
// Nothing is pulled from a hub that does not answer, so nothing is acked or
// dropped: the result is unknown and the wait says so.
func (h *hubBudget) check(ctx context.Context, g *globalTier, durable string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.asked {
		return h.err
	}
	cctx, cancel := h.callContext(ctx)
	defer cancel()
	_, err := g.js.Consumer(cctx, g.cfg.streamName(), durable)
	if ctx.Err() != nil {
		return ctx.Err() // a cancelled call says nothing about the hub
	}
	h.asked = true
	// A hub that answers "no such consumer" has answered; the pull recreates it.
	if err != nil && !errors.Is(err, jetstream.ErrConsumerNotFound) {
		h.err = fmt.Errorf("the hub did not answer about this session's global durable within this wait (%v), so this result does not show the global inbox is empty: %s", err, hubHint(g.cfg))
		g.setSilent(h.err.Error())
		return h.err
	}
	g.setSilent("")
	return nil
}

func (g *globalTier) setSilent(why string) {
	g.mu.Lock()
	g.silent = why
	g.mu.Unlock()
}

func (g *globalTier) silentNote() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.silent
}

// globalUnreadError says that the local counts beside it are good and the
// global side could not be read.
type globalUnreadError struct{ err error }

func (e *globalUnreadError) Error() string { return "global inbox unreadable: " + e.err.Error() }
func (e *globalUnreadError) Unwrap() error { return e.err }

// globalOutage is the cue's record of a global side it cannot read.
type globalOutage struct {
	since    time.Time // the first failed read of this outage; zero when reads work
	said     bool      // this outage has had its notice
	lastSaid time.Time
}

// noteGlobalRead records one tick's global read and returns the notice to send,
// if this is the tick for one. The notice waits for a seat that is in a wait,
// which hears the same from the wait's own result. The caller holds c.mu.
func (c *cue) noteGlobalRead(failed *globalUnreadError, now time.Time) map[string]any {
	o := &c.outage
	if failed == nil {
		o.since, o.said = time.Time{}, false
		return nil
	}
	if o.since.IsZero() {
		o.since = now
		c.logOnce("channel cue watcher: %v", failed)
	}
	if o.said || c.openWaits > 0 || now.Sub(o.since) < globalUnreadAfter ||
		(!o.lastSaid.IsZero() && now.Sub(o.lastSaid) < globalUnreadEvery) {
		return nil
	}
	o.said, o.lastSaid = true, now
	since := o.since.UTC().Format(time.RFC3339)
	return map[string]any{
		"content": "director cue: the global inbox could not be read since " + since + ", and global mail may be waiting. Call wait_for_message; its global_warning says whether the hub answers now.",
		"meta":    map[string]any{"kind": globalUnreadKind, "since": since},
	}
}
