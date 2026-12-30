package main

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

// I-1074: a seat's presence row said its oldest message had waited for hours
// while the seat held no mail. The pending tracker is cleared only by a later
// sample, and the heartbeat samples only when the cue is not sampling
// (bus.go, heartbeat). sampling() said "yes" whenever the cue was switched on,
// so a cue tick that stopped completing left nothing to sample: the age grew
// from the last message the seat took, the row kept a fresh timestamp, and the
// cue read live. These tests pin that a stalled tick hands sampling back to
// the heartbeat.

// stallRig is a seat with the global tier, the FOR filter and an active cue on
// a clock the test moves, safe to read from the heartbeat goroutine.
type stallRig struct {
	*pipeRig
	c   *cue
	mu  sync.Mutex
	now time.Time
}

func (r *stallRig) clock() time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.now
}

func (r *stallRig) advance(d time.Duration) {
	r.mu.Lock()
	r.now = r.now.Add(d)
	r.mu.Unlock()
}

func newStallRig(t *testing.T) *stallRig {
	t.Helper()
	pr, _ := forPathRig(t)
	r := &stallRig{pipeRig: pr, now: time.Now()}
	cfg := defaultCueConfig()
	cfg.Enabled = true
	r.c = newCue(cfg, busCueSource{r.bus},
		func(map[string]any) {},
		func([]string, string) {},
		r.clock,
		func() string { return "nonce" },
	)
	if v, ch := r.c.handshake("2025-11-25"); v != "2025-11-25" || !ch {
		t.Fatalf("handshake: got %q channel=%v", v, ch)
	}
	r.c.initialized()
	r.bus.attachCue(r.c)
	return r
}

// takeOneKeptMessage publishes a message the seat keeps, lets the cue tick see
// it, and has the seat take it, so the tracker holds a batch for a message that
// is gone.
func (r *stallRig) takeOneKeptMessage(t *testing.T) {
	t.Helper()
	pubEnv(t, r.ctx, r.gjs, r.bus.global.cfg.inboxSubject(), "own1", "INFORM", "no FOR line")
	r.advance(3 * time.Second)
	r.c.tick(r.ctx)
	time.Sleep(50 * time.Millisecond)
	if age := r.bus.pending.age(time.Now()); age == 0 {
		t.Fatal("setup: the tick that saw the message left no pending age")
	}
	res, err := r.bus.receiveBatch(r.ctx, time.Second, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Items) != 1 {
		t.Fatalf("setup: took %d messages, want 1", len(res.Items))
	}
}

// presenceAge is the oldest_pending_s the seat's presence row carries now.
func presenceAge(t *testing.T, r *stallRig) int64 {
	t.Helper()
	v, ok := presenceRecordOf(t, r.pipeRig)["oldest_pending_s"].(float64)
	if !ok {
		t.Fatal("presence row has no oldest_pending_s")
	}
	return int64(v)
}

// While ticks complete, the cue samples and the heartbeat leaves sampling to it.
func TestCueSamplesWhileTicksComplete(t *testing.T) {
	r := newStallRig(t)
	r.advance(3 * time.Second)
	r.c.tick(r.ctx)
	if !r.c.sampling() {
		t.Error("sampling() = false right after a completed tick, want true")
	}
	r.advance(2 * pollOf(r.c))
	if !r.c.sampling() {
		t.Error("sampling() = false two polls after a completed tick, want true")
	}
}

// pollOf is one poll of the cue under test.
func pollOf(c *cue) time.Duration { return c.cfg.Poll }

// A tick that has not completed for more than a few polls no longer counts as
// sampling.
func TestCueStopsSamplingWhenTheTickStalls(t *testing.T) {
	r := newStallRig(t)
	r.advance(3 * time.Second)
	r.c.tick(r.ctx)
	r.advance(10 * pollOf(r.c))
	if r.c.sampling() {
		t.Error("sampling() = true ten polls after the last completed tick, want false so the heartbeat samples")
	}
	r.advance(0)
	r.c.tick(r.ctx)
	if !r.c.sampling() {
		t.Error("sampling() = false after a tick completed again, want true")
	}
}

// The seat's own heartbeat, run for real: a message taken, then no cue tick
// completes. The row's oldest_pending_s must return to 0, and it was growing
// before the fix (observed on a seat for 72 minutes, I-1074).
func TestHeartbeatClearsThePendingAgeWhenTheCueTickStalls(t *testing.T) {
	r := newStallRig(t)
	r.takeOneKeptMessage(t)
	r.advance(10 * pollOf(r.c)) // the cue tick has not completed for ten polls

	ctx, cancel := context.WithCancel(r.ctx)
	defer cancel()
	go r.bus.heartbeat(ctx, 100*time.Millisecond, func(f string, a ...any) {})

	var got int64
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		time.Sleep(200 * time.Millisecond)
		got = presenceAge(t, r)
		if got == 0 && r.bus.pending.age(time.Now()) == 0 {
			return
		}
	}
	n, _ := r.bus.waitingNow(r.ctx)
	t.Fatal(strings.TrimSpace(fmt.Sprintf("presence oldest_pending_s = %d after 3 s of heartbeats with the cue tick stalled and %d messages waiting at the broker, want 0", got, n)))
}
