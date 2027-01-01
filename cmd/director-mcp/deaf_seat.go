package main

// What a seat does when its global side cannot be read (aae-orc-rahpc): a wait
// keeps its budget and says so, the cue goes on raising local mail, and a seat
// that is not waiting is told once.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

const (
	// hubCallFloor and hubCallCap bound how long a wait stays on the hub
	// question. The floor is not enough for every healthy link: an answer that
	// comes after the wait gave up is kept for the next one (askHub).
	hubCallFloor = time.Second
	hubCallCap   = 5 * time.Second
	// hubLateLimit is how long a kept answer may stand for the hub. Older, it
	// says nothing about the link now and the next wait asks again.
	hubLateLimit = 5 * time.Second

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

// patience is how long this wait may stay on the hub question.
func (h *hubBudget) patience() time.Duration {
	return max(hubCallFloor, min(hubCallCap, time.Until(h.deadline)))
}

// hubAsk is one question to the hub about this session's durable, in flight or
// answered.
type hubAsk struct {
	done      chan struct{}
	err       error     // read after done
	at        time.Time // when the answer came in, wall clock; read after done
	abandoned bool      // a wait gave up on it; under globalTier.mu
}

// hubPending is the question in flight and an answer that came too late for the
// wait that asked. Under globalTier.mu.
type hubPending struct {
	ask    *hubAsk
	lateAt time.Time     // when the kept answer came in; zero when none is kept
	took   time.Duration // how long the last answer took
}

// askHub puts the question, or joins the one in flight. The request only reads
// consumer info, so a wait may stop listening to it: nothing is acked or
// dropped. It runs to its own timeout, whatever the wait does.
func (g *globalTier) askHub(durable string) *hubAsk {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.hub.ask != nil {
		return g.hub.ask
	}
	a := &hubAsk{done: make(chan struct{})}
	g.hub.ask = a
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), hubCallCap)
		defer cancel()
		start := time.Now()
		_, err := g.js.Consumer(ctx, g.cfg.streamName(), durable)
		took := time.Since(start)
		// A hub that answers "no such consumer" has answered; the pull recreates it.
		if errors.Is(err, jetstream.ErrConsumerNotFound) {
			err = nil
		}
		g.mu.Lock()
		// Wall clock: the monotonic one stops while a laptop sleeps. The price is
		// that a clock set back can make an old answer pass as young, and then one
		// wait pulls without asking the hub first.
		a.err, a.at = err, time.Now().Round(0)
		g.hub.ask = nil
		if err == nil {
			g.hub.took = took
		}
		g.hub.lateAt = time.Time{}
		if a.abandoned && err == nil {
			g.hub.lateAt = a.at
		}
		// Closed under the lock, so settle sees the question answered or not.
		close(a.done)
		g.mu.Unlock()
	}()
	return a
}

// settle ends one wait's interest in a question, under the lock the answer is
// recorded under. With the answer in, it returns it: a wait that uses it leaves
// nothing kept, and one that will not use it keeps a good answer for another.
// With no answer yet the question is given up, and its answer will be kept.
func (g *globalTier) settle(a *hubAsk, use bool) (answered bool, err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	select {
	case <-a.done:
	default:
		a.abandoned = true
		return false, nil
	}
	switch {
	case use:
		g.hub.lateAt = time.Time{}
	case a.err == nil:
		g.hub.lateAt = a.at
	}
	return true, a.err
}

// takeLate consumes an answer no wait has used, if it is still young enough to
// stand for the hub. One wait gets it, with the time the answer came in.
func (g *globalTier) takeLate() (time.Time, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	at := g.hub.lateAt
	g.hub.lateAt = time.Time{}
	if at.IsZero() || time.Since(at) > hubLateLimit {
		return time.Time{}, false
	}
	return at, true
}

// check asks the hub about this session's durable before a wait pulls from it.
// Nothing is pulled from a hub that has not answered, so nothing is acked or
// dropped: the result is unknown and the wait says so. A late answer lets this
// wait, or the next one, pull. heard is when the hub gave the answer this call
// has something new from, and zero when it repeats what the wait already knew.
func (h *hubBudget) check(ctx context.Context, g *globalTier, durable string) (heard time.Time, err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.asked && h.err == nil {
		return time.Time{}, nil
	}
	if at, ok := g.takeLate(); ok {
		h.asked, h.err = true, nil
		g.setSilent("")
		return at, nil
	}
	if h.asked {
		return time.Time{}, h.err
	}
	a := g.askHub(durable)
	t := time.NewTimer(h.patience())
	defer t.Stop()
	select {
	case <-a.done:
		_, err = g.settle(a, true)
	case <-ctx.Done():
		g.settle(a, false)
		return time.Time{}, ctx.Err() // a cancelled call says nothing about the hub
	case <-t.C:
		answered, aerr := g.settle(a, true)
		if err = aerr; !answered {
			err = context.DeadlineExceeded
		}
	}
	h.asked = true
	if err != nil {
		h.err = fmt.Errorf("the hub did not answer about this session's global durable within this wait (%v), so this result does not show the global inbox is empty: %s", err, hubHint(g.cfg))
		g.setSilent(h.err.Error())
		return time.Time{}, h.err
	}
	g.setSilent("")
	return a.at, nil
}

// addHubNotes adds to a wait's warning what the hub reads could not see. with
// says whether the result carries mail.
func (b *Bus) addHubNotes(warn string, with bool) string {
	b.globalMu.Lock()
	g := b.global
	b.globalMu.Unlock()
	if g == nil {
		return warn
	}
	for _, why := range []string{g.silentNote(), g.unheardNote()} {
		if with {
			why = strings.Replace(why, "this empty result", "this result", 1)
		}
		if !strings.Contains(warn, why) {
			warn = joinWarn(warn, why)
		}
	}
	return warn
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
type globalUnreadError struct {
	err   error
	local uint64 // the local count alone
}

func (e *globalUnreadError) Error() string { return "global inbox unreadable: " + e.err.Error() }
func (e *globalUnreadError) Unwrap() error { return e.err }

// globalOutage is the cue's record of a global side it cannot read.
type globalOutage struct {
	since    time.Time // the first failed read of this outage; zero when reads work
	said     bool      // this outage has had its notice
	lastSaid time.Time
	failed   time.Time // the last failed read, wall clock like a hub answer's time
}

// hubHeard ends the outage: a wait heard the hub at the given time, so a later
// notice must not date from before it. An answer older than the last failed read
// says nothing about the outage that read saw.
//
// Both times are wall clock, so a clock set back can misorder them: an older
// answer then clears a later failure, or an outage that a later answer ended is
// kept. Until the cue's next good read, a notice can then give a wrong start, or
// one can be missing or extra.
// A notice already sent still counts toward the hourly limit after that read.
func (c *cue) hubHeard(at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.outage.failed.After(at) {
		return
	}
	c.outage.since, c.outage.said = time.Time{}, false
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
	o.failed = time.Now().Round(0)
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

// hubSlow is the answer time past which a pull may not use FetchNoWait. The
// client gives that request one second, while the hub still counts what it sent
// as delivered: the mail is then held until the ack wait ends, and the next
// short pull loses it the same way.
const hubSlow = 500 * time.Millisecond

// boundedPull is a consumer whose no-wait pull waits a bounded time, long
// enough for a slow hub's reply to arrive.
type boundedPull struct {
	jetstream.Consumer
	wait time.Duration
}

func (p boundedPull) FetchNoWait(n int) (jetstream.MessageBatch, error) {
	return p.Consumer.Fetch(n, jetstream.FetchMaxWait(p.wait))
}

// drainCons is the consumer a drain pulls from.
func (g *globalTier) drainCons() jetstream.Consumer {
	g.mu.Lock()
	took := g.hub.took
	g.mu.Unlock()
	if took < hubSlow {
		return g.cons()
	}
	return boundedPull{g.cons(), min(hubCallCap, max(2*time.Second, 2*took))}
}
