package main

// The hold the class-aware cue keeps mail under, and the strict rule for what
// does not wait for it. A held message is never dropped: it waits in the
// durable, and one cue covers it when the hold ends, or sooner when the seat is
// woken for anything else.

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"time"
)

const (
	envCueHold   = "DIRECTOR_CUE_HOLD_SECONDS"
	envCueStrict = "DIRECTOR_CUE_STRICT"

	minCueHoldSeconds = 30
	maxCueHoldSeconds = 86400

	// strictBatchBytes stops a wait with no max from returning more than a
	// client can take in one result. What is left stays unread and is counted
	// in remaining. One message may take the total past it.
	strictBatchBytes = 60000
)

// holdFromEnv reads the hold. A value that is not a whole number of seconds in
// range keeps the default and says so in one line.
func holdFromEnv(v string, def time.Duration, logf func(string, ...any)) time.Duration {
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil || n < minCueHoldSeconds || n > maxCueHoldSeconds {
		logf("director-mcp: %s=%q is not a whole number of seconds from %d to %d; keeping %d", envCueHold, v, minCueHoldSeconds, maxCueHoldSeconds, int(def/time.Second))
		return def
	}
	return time.Duration(n) * time.Second
}

// stalledAfter is the age of the oldest waiting message at which a live seat
// reads stalled: twice the longest it is meant to leave mail waiting.
func (cfg cueConfig) stalledAfter() time.Duration {
	d := cfg.Window
	if cfg.ClassAware {
		d = max(d, cfg.Hold)
	}
	return 2 * d
}

// holdOver reports that the hold has ended. A clock that now reads before the
// hold began ends it too: waiting out the difference could hold mail for any
// length of time.
func (c *cue) holdOver(cs *classState, now time.Time) bool {
	now = now.Round(0)
	return now.Before(cs.holdStart) || !now.Before(cs.holdStart.Add(c.cfg.Hold))
}

// wakesNow says whether a message is cued at once. With the strict rule off
// that is every act message. With it on: wake now, a FAILURE, a message
// of any kind whose reply_by falls within the hold, and anything that cannot be
// read, which fails open.
func (c *cue) wakesNow(class msgClass, it summaryItem, now time.Time) bool {
	if !c.cfg.Strict {
		return class == classAct
	}
	e := it.Env
	if e == nil || e.MessageID == "" || it.Seq == 0 || !performatives[e.Performative] {
		return true
	}
	if e.Wake == wakeNow || e.Performative == "FAILURE" {
		return true
	}
	// Any message due within the hold, whatever its performative.
	if e.ReplyBy == "" {
		return false
	}
	t, err := time.Parse(time.RFC3339, e.ReplyBy)
	if err != nil {
		return true
	}
	return !t.After(now.Add(c.cfg.Hold))
}

// takeAllHeld puts every held message under the cue about to go out, under the
// strict rule only. The caller holds mu.
func (c *cue) takeAllHeld() {
	cs := c.cs
	if !c.cfg.Strict || cs == nil || len(cs.held) == 0 {
		return
	}
	c.fold += uint64(len(cs.held))
	cs.clearHeld()
}

// noteHeld records when a message was first held, for the drain to report.
func (c *classifier) noteHeld(k classKey, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.heldAt == nil {
		c.heldAt = map[classKey]time.Time{}
	}
	if _, ok := c.heldAt[k]; !ok && len(c.heldAt) < classifyMemoCap {
		c.heldAt[k] = now.Round(0)
	}
}

// takeHeld counts which of these messages were held, forgets them, and gives
// the longest any of them has been held.
func (c *classifier) takeHeld(items []drained, now time.Time) (n int, oldest time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, it := range items {
		k := classKey{it.Tier, it.Seq}
		if at, ok := c.heldAt[k]; ok {
			n++
			oldest = max(oldest, now.Round(0).Sub(at))
			delete(c.heldAt, k)
		}
	}
	return n, oldest
}

// addHeld puts in a wait's result how many of its messages were held and how
// long the oldest of those has been.
func (b *Bus) addHeld(out map[string]any, items []drained) {
	if n, oldest := b.classifier().takeHeld(items, time.Now()); n > 0 {
		out["held"], out["oldest_held_s"] = n, int64(oldest/time.Second)
	}
}

// toolWaitAll answers a wait that named no max on a strict seat: everything
// waiting, one message at a time so the size can be watched, up to maxDrain.
func toolWaitAll(ctx context.Context, bus *Bus, a waitArgs) (any, error) {
	res, err := bus.receiveBatch(ctx, time.Duration(a.TimeoutSeconds)*time.Second, 1)
	if err != nil {
		return nil, err
	}
	size := func(items []drained) (n int) {
		for _, it := range items {
			data, _ := json.Marshal(it.Env)
			n += len(data)
		}
		return n
	}
	for len(res.Items) > 0 && len(res.Items) < maxDrain && size(res.Items) < strictBatchBytes {
		before := len(res.Items)
		if err := bus.drainWaiting(ctx, 1, &res); err != nil {
			return nil, err
		}
		if len(res.Items) == before {
			break
		}
	}
	orderDrained(res.Items)
	return batchResultOf(ctx, bus, res)
}
