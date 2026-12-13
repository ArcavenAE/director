package main

import (
	"context"
	"errors"
	"testing"
)

// The cue's count meets three doubts in the FOR-filter subtraction, and each one
// counts the durable's whole number instead of ruling mail out (director#843). The
// counters say which branch a cue with no readable sender came through. They are a
// diagnostic: the counts, the cueing and the cache are as they were.

func doubtsOf(r *pipeRig) map[string]uint64 { return r.bus.global.cueDoubts.snapshot() }

func wantDoubts(t *testing.T, r *pipeRig, peekError, peekFull, roster uint64) {
	t.Helper()
	got := doubtsOf(r)
	if got["peek_error"] != peekError || got["peek_full"] != peekFull || got["roster"] != roster {
		t.Fatalf("doubts = %v, want peek_error=%d peek_full=%d roster=%d", got, peekError, peekFull, roster)
	}
}

// Control: a clean count meets no doubt, so no counter moves.
func TestCueDoubtsStayZeroForACleanCount(t *testing.T) {
	r, _ := forPathRig(t)
	publishForPair(t, r)
	if n := cueCountOf(t, r); n != 1 {
		t.Fatalf("cue count = %d, want 1", n)
	}
	wantDoubts(t, r, 0, 0, 0)
}

// forgetCuePeek empties the cue's stored count, so the next count peeks again. The
// cue's own pending read (pendingTiers) shares the slot, so a test that reads it
// first would otherwise find the peek already done.
func forgetCuePeek(r *pipeRig) {
	d := &r.bus.global.cueDrop
	d.mu.Lock()
	d.ok = false
	d.mu.Unlock()
}

// (a) A peek that fails counts everything and counts one peek_error.
func TestCueDoubtCountsAFailedPeek(t *testing.T) {
	r, _ := forPathRig(t)
	publishForPair(t, r)
	c, err := r.bus.pendingTiers(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	forgetCuePeek(r)
	before := doubtsOf(r)
	dead, cancel := context.WithCancel(r.ctx)
	cancel()
	if n := leaveOutDropped(dead, c); n != c.global {
		t.Fatalf("count = %d, want the durable's %d when the peek fails", n, c.global)
	}
	got := doubtsOf(r)
	if got["peek_error"] != before["peek_error"]+1 || got["peek_full"] != before["peek_full"] || got["roster"] != before["roster"] {
		t.Fatalf("doubts %v -> %v, want peek_error up by one and the others unmoved", before, got)
	}
}

// (b) A peek that returns its whole limit counts everything and counts one peek_full.
func TestCueDoubtCountsAPeekAtItsLimit(t *testing.T) {
	setCuePeekLimit(t, summaryDefault)
	r, _ := forPathRig(t)
	sub := r.bus.global.cfg.inboxSubject()
	for i := 0; i < summaryDefault; i++ {
		pubEnv(t, r.ctx, r.gjs, sub, "m"+string(rune('a'+i)), "INFORM", "FOR alpha-supervisor\nnot for you")
	}
	if n := cueCountOf(t, r); n != uint64(summaryDefault) {
		t.Fatalf("cue count = %d, want %d", n, summaryDefault)
	}
	wantDoubts(t, r, 0, 1, 0)
}

// (c) A message delivered only because the roster could not place it counts one roster.
func TestCueDoubtCountsARosterDoubt(t *testing.T) {
	r, _ := forPathRig(t)
	r.bus.global.forFilter.roster = func(context.Context) ([]map[string]any, error) {
		return nil, errors.New("roster unreadable")
	}
	publishForPair(t, r)
	c, err := r.bus.pendingTiers(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	forgetCuePeek(r)
	before := doubtsOf(r)
	if n := leaveOutDropped(r.ctx, c); n != 2 {
		t.Fatalf("cue count = %d, want 2 when the roster cannot be read", n)
	}
	got := doubtsOf(r)
	if got["roster"] != before["roster"]+1 || got["peek_error"] != before["peek_error"] || got["peek_full"] != before["peek_full"] {
		t.Fatalf("doubts %v -> %v, want roster up by one and the others unmoved", before, got)
	}
}

// The drain calls the same function with its own slot. Its doubts are left
// uncounted, so a doubt there does not read as the cue's.
func TestCueDoubtsLeaveTheDrainsDoubtsUncounted(t *testing.T) {
	r, _ := forPathRig(t)
	r.bus.global.forFilter.roster = func(context.Context) ([]map[string]any, error) {
		return nil, errors.New("roster unreadable")
	}
	publishForPair(t, r)
	c, err := r.bus.pendingTiers(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	before := doubtsOf(r)
	if n := leaveOutDroppedIn(r.ctx, c, &r.bus.global.drainDrop, nil); n != 2 {
		t.Fatalf("drain count = %d, want 2", n)
	}
	dead, cancel := context.WithCancel(r.ctx)
	cancel()
	_ = leaveOutDroppedIn(dead, c, &r.bus.global.drainDrop, nil)
	if got := doubtsOf(r); got["roster"] != before["roster"] || got["peek_error"] != before["peek_error"] {
		t.Fatalf("doubts %v -> %v, want the drain's doubts uncounted", before, got)
	}
}

// A cached count skips the peek, so a doubt is counted once per peek, not per poll.
func TestCueDoubtCountsOncePerPeekNotPerPoll(t *testing.T) {
	setCuePeekLimit(t, summaryDefault)
	r, _ := forPathRig(t)
	sub := r.bus.global.cfg.inboxSubject()
	for i := 0; i < summaryDefault; i++ {
		pubEnv(t, r.ctx, r.gjs, sub, "m"+string(rune('a'+i)), "INFORM", "FOR alpha-supervisor\nnot for you")
	}
	cueCountOf(t, r)
	cueCountOf(t, r)
	wantDoubts(t, r, 0, 1, 0)
	// Each cueCountOf reads the slot twice (the pending read and the count): four
	// reads, one peek, so three are answered from the stored doubt.
	if v := doubtsOf(r)["cached_doubt"]; v != 3 {
		t.Fatalf("cached_doubt = %d, want 3", v)
	}
}

// A read answered from the stored count of a full-limit peek counts one cached_doubt,
// and none of the three peek reasons, since no peek ran (director#843, capture 6).
// The same key then gives the cue slot and the drain slot different answers: the cue
// slot still holds the doubt's whole number, while a drain peek rules the mail out.
func TestCueDoubtCountsACachedDoubtAndTheSlotsDisagree(t *testing.T) {
	setCuePeekLimit(t, summaryDefault)
	r, _ := forPathRig(t)
	sub := r.bus.global.cfg.inboxSubject()
	for i := 0; i < summaryDefault; i++ {
		pubEnv(t, r.ctx, r.gjs, sub, "m"+string(rune('a'+i)), "INFORM", "FOR alpha-supervisor\nnot for you")
	}
	c, err := r.bus.pendingTiers(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	forgetCuePeek(r)
	if n := leaveOutDropped(r.ctx, c); n != uint64(summaryDefault) {
		t.Fatalf("first cue count = %d, want %d (the peek met its limit)", n, summaryDefault)
	}
	cueFilterPeekMax = 1000 // a later peek sees the whole list; setCuePeekLimit restores the value
	before := doubtsOf(r)
	if n := leaveOutDropped(r.ctx, c); n != uint64(summaryDefault) {
		t.Fatalf("second cue count = %d, want the stored doubt's %d", n, summaryDefault)
	}
	got := doubtsOf(r)
	if got["cached_doubt"] != before["cached_doubt"]+1 || got["peek_error"] != before["peek_error"] ||
		got["peek_full"] != before["peek_full"] || got["roster"] != before["roster"] {
		t.Fatalf("doubts %v -> %v, want cached_doubt up by one and no peek reason moved", before, got)
	}
	if n := leaveOutDroppedIn(r.ctx, c, &r.bus.global.drainDrop, nil); n != 0 {
		t.Fatalf("drain count = %d, want 0: its own peek rules every message out", n)
	}
	if after := doubtsOf(r); after["cached_doubt"] != got["cached_doubt"] {
		t.Fatalf("the drain's read moved cached_doubt: %v -> %v", got, after)
	}
}

// A stored count that came from a clean peek is a cache hit, and not a doubt.
func TestCueDoubtDoesNotCountACachedCleanAnswer(t *testing.T) {
	r, _ := forPathRig(t)
	publishForPair(t, r)
	c, err := r.bus.pendingTiers(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	forgetCuePeek(r)
	leaveOutDropped(r.ctx, c)
	leaveOutDropped(r.ctx, c)
	leaveOutDropped(r.ctx, c)
	wantDoubts(t, r, 0, 0, 0)
	if v := doubtsOf(r)["cached_doubt"]; v != 0 {
		t.Fatalf("cached_doubt = %d, want 0 for a clean stored answer", v)
	}
}

// The drain's own stored doubt is left uncounted too.
func TestCueDoubtLeavesTheDrainsCachedDoubtUncounted(t *testing.T) {
	setCuePeekLimit(t, summaryDefault)
	r, _ := forPathRig(t)
	sub := r.bus.global.cfg.inboxSubject()
	for i := 0; i < summaryDefault; i++ {
		pubEnv(t, r.ctx, r.gjs, sub, "m"+string(rune('a'+i)), "INFORM", "FOR alpha-supervisor\nnot for you")
	}
	c, err := r.bus.pendingTiers(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	before := doubtsOf(r)
	leaveOutDroppedIn(r.ctx, c, &r.bus.global.drainDrop, nil)
	leaveOutDroppedIn(r.ctx, c, &r.bus.global.drainDrop, nil)
	leaveOutDroppedIn(r.ctx, c, &r.bus.global.drainDrop, nil)
	after := doubtsOf(r)
	for _, k := range []string{"peek_error", "peek_full", "roster", "cached_doubt"} {
		if after[k] != before[k] {
			t.Fatalf("doubts %v -> %v: the drain's reads moved %s", before, after, k)
		}
	}
}
