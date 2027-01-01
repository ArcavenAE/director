package main

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"testing"
	"time"
)

// The cue's count meets three doubts in the FOR-filter subtraction, and each one
// counts the durable's whole number instead of ruling mail out (director#843). The
// counters say which branch a cue with no readable sender came through. They are a
// diagnostic: the counts, the cueing and the cache are as they were.

var allDoubtKeys = []string{"peek_error", "peek_full", "roster_deadline", "roster_unread", "maybe_consumed", "cached_doubt", "saved_roster"}

func doubtsOf(r *pipeRig) map[string]uint64 { return r.bus.global.cueDoubts.snapshot() }

func wantDoubts(t *testing.T, r *pipeRig, peekError, peekFull, roster uint64) {
	t.Helper()
	got := doubtsOf(r)
	if got["peek_error"] != peekError || got["peek_full"] != peekFull || got["roster_unread"] != roster || got["roster_deadline"] != 0 || got["maybe_consumed"] != 0 {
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
	if n := leaveOutDroppedCounting(dead, c); n != c.global {
		t.Fatalf("count = %d, want the durable's %d when the peek fails", n, c.global)
	}
	got := doubtsOf(r)
	if got["peek_error"] != before["peek_error"]+1 || got["peek_full"] != before["peek_full"] || got["roster_unread"] != before["roster_unread"] || got["roster_deadline"] != before["roster_deadline"] || got["maybe_consumed"] != before["maybe_consumed"] {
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
	c, err := r.bus.pendingTiers(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	forgetCuePeek(r)
	if n := leaveOutDroppedCounting(r.ctx, c); n != uint64(summaryDefault) {
		t.Fatalf("cue count = %d, want %d", n, summaryDefault)
	}
	wantDoubts(t, r, 0, 1, 0)
}

// The presence beat reads the cue's slot through pendingTiers (samplePending, and
// deliverableNow). Its doubts are not the poll's, so it moves nothing, even when
// it peeks and stores the doubt itself.
func TestCueDoubtLeavesThePresenceBeatsReadsUncounted(t *testing.T) {
	setCuePeekLimit(t, summaryDefault)
	r, _ := forPathRig(t)
	sub := r.bus.global.cfg.inboxSubject()
	for i := 0; i < summaryDefault; i++ {
		pubEnv(t, r.ctx, r.gjs, sub, "m"+string(rune('a'+i)), "INFORM", "FOR alpha-supervisor\nnot for you")
	}
	for i := 0; i < 3; i++ {
		if _, err := r.bus.pendingTiers(r.ctx); err != nil {
			t.Fatal(err)
		}
	}
	got := doubtsOf(r)
	for _, k := range allDoubtKeys {
		if got[k] != 0 {
			t.Fatalf("doubts = %v, want the beat's reads uncounted", got)
		}
	}
}

// A cue poll that meets the doubt the beat stored counts the stored reason on its
// first hit, and then cached_doubt on later hits: at most one key per counted hit.
func TestCueDoubtCountsTheReasonAFullLimitBeatStoredOnTheFirstHitOnly(t *testing.T) {
	setCuePeekLimit(t, summaryDefault)
	r, _ := forPathRig(t)
	sub := r.bus.global.cfg.inboxSubject()
	for i := 0; i < summaryDefault; i++ {
		pubEnv(t, r.ctx, r.gjs, sub, "m"+string(rune('a'+i)), "INFORM", "FOR alpha-supervisor\nnot for you")
	}
	if _, err := r.bus.pendingTiers(r.ctx); err != nil { // the beat peeks and stores the doubt
		t.Fatal(err)
	}
	if n := cueCountOf(t, r); n != uint64(summaryDefault) { // the first counted hit
		t.Fatalf("cue count = %d, want %d", n, summaryDefault)
	}
	if got := doubtsOf(r); got["peek_full"] != 1 || got["cached_doubt"] != 0 || got["peek_error"] != 0 || got["maybe_consumed"] != 0 {
		t.Fatalf("first hit: doubts = %v, want peek_full=1 and cached_doubt=0", got)
	}
	cueCountOf(t, r) // a later counted hit on the same entry
	if got := doubtsOf(r); got["peek_full"] != 1 || got["cached_doubt"] != 1 {
		t.Fatalf("second hit: doubts = %v, want peek_full=1 and cached_doubt=1", got)
	}
}

// A clean peek the beat stored whose maybeConsumed lowering cancelled a drop counts
// maybe_consumed on the poll's first hit, and nothing on a later hit.
func TestCueDoubtCountsTheLoweringABeatStoredOnTheFirstHitOnly(t *testing.T) {
	r, _ := forPathRig(t)
	ackedDropBehindAnUnackedMessage(t, r)
	if _, err := r.bus.pendingTiers(r.ctx); err != nil { // the beat peeks and stores the clean entry
		t.Fatal(err)
	}
	if n := cueCountOf(t, r); n != 1 {
		t.Fatalf("cue count = %d, want 1", n)
	}
	if got := doubtsOf(r); got["maybe_consumed"] != 1 || got["cached_doubt"] != 0 || got["peek_full"] != 0 {
		t.Fatalf("first hit: doubts = %v, want maybe_consumed=1 alone", got)
	}
	before := doubtsOf(r)
	cueCountOf(t, r)
	after := doubtsOf(r)
	for _, k := range allDoubtKeys {
		if after[k] != before[k] {
			t.Fatalf("second hit moved %s: %v -> %v", k, before, after)
		}
	}
}

// ackedDropBehindAnUnackedMessage leaves plain0 unacked and drop1 acked above the
// floor, so the peek lists both and the durable counts one.
func ackedDropBehindAnUnackedMessage(t *testing.T, r *pipeRig) {
	t.Helper()
	sub := r.bus.global.cfg.inboxSubject()
	pubEnv(t, r.ctx, r.gjs, sub, "plain0", "INFORM", "no FOR line")
	pubEnv(t, r.ctx, r.gjs, sub, "drop1", "INFORM", "FOR alpha-supervisor\nnot for you")
	batch, err := r.bus.global.cons().FetchNoWait(2)
	if err != nil {
		t.Fatal(err)
	}
	for m := range batch.Messages() {
		var e Envelope
		if err := json.Unmarshal(m.Data(), &e); err != nil {
			t.Fatal(err)
		}
		if e.MessageID == "drop1" {
			if err := m.DoubleAck(r.ctx); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := batch.Error(); err != nil {
		t.Fatal(err)
	}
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
	if n := leaveOutDroppedCounting(r.ctx, c); n != 2 {
		t.Fatalf("cue count = %d, want 2 when the roster cannot be read", n)
	}
	got := doubtsOf(r)
	if got["roster_unread"] != before["roster_unread"]+1 || got["roster_deadline"] != before["roster_deadline"] || got["maybe_consumed"] != before["maybe_consumed"] || got["peek_error"] != before["peek_error"] || got["peek_full"] != before["peek_full"] {
		t.Fatalf("doubts %v -> %v, want roster_unread up by one and the others unmoved", before, got)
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
	if n := leaveOutDroppedIn(r.ctx, c, &r.bus.global.drainDrop, nil, true); n != 2 {
		t.Fatalf("drain count = %d, want 2", n)
	}
	dead, cancel := context.WithCancel(r.ctx)
	cancel()
	_ = leaveOutDroppedIn(dead, c, &r.bus.global.drainDrop, nil, true)
	if got := doubtsOf(r); got["roster_unread"] != before["roster_unread"] || got["roster_deadline"] != before["roster_deadline"] || got["maybe_consumed"] != before["maybe_consumed"] || got["peek_error"] != before["peek_error"] {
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
	c, err := r.bus.pendingTiers(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	forgetCuePeek(r)
	for i := 0; i < 3; i++ {
		leaveOutDroppedCounting(r.ctx, c)
	}
	wantDoubts(t, r, 0, 1, 0)
	if v := doubtsOf(r)["cached_doubt"]; v != 2 {
		t.Fatalf("cached_doubt = %d, want 2: three polls, one peek", v)
	}
}

// A read answered from the stored count of a full-limit peek counts one cached_doubt,
// and none of the three peek reasons, since no peek ran (director#843, capture 6).
// The same key then gives the cue slot and the drain slot different answers: the cue
// slot still holds the doubt's whole number, while a drain peek rules the mail out.
//
// The test forces that disagreement by raising cueFilterPeekMax in the middle of the
// test, a step production cannot take: it shows that the counter works, and not that
// this shape occurs live.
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
	if n := leaveOutDroppedCounting(r.ctx, c); n != uint64(summaryDefault) {
		t.Fatalf("first cue count = %d, want %d (the peek met its limit)", n, summaryDefault)
	}
	cueFilterPeekMax = 1000 // a later peek sees the whole list; setCuePeekLimit restores the value
	before := doubtsOf(r)
	if n := leaveOutDroppedCounting(r.ctx, c); n != uint64(summaryDefault) {
		t.Fatalf("second cue count = %d, want the stored doubt's %d", n, summaryDefault)
	}
	got := doubtsOf(r)
	if got["cached_doubt"] != before["cached_doubt"]+1 || got["peek_error"] != before["peek_error"] ||
		got["peek_full"] != before["peek_full"] || got["roster_unread"] != before["roster_unread"] || got["roster_deadline"] != before["roster_deadline"] || got["maybe_consumed"] != before["maybe_consumed"] {
		t.Fatalf("doubts %v -> %v, want cached_doubt up by one and no peek reason moved", before, got)
	}
	if n := leaveOutDroppedIn(r.ctx, c, &r.bus.global.drainDrop, nil, true); n != 0 {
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
	leaveOutDroppedCounting(r.ctx, c)
	leaveOutDroppedCounting(r.ctx, c)
	leaveOutDroppedCounting(r.ctx, c)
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
	leaveOutDroppedIn(r.ctx, c, &r.bus.global.drainDrop, nil, true)
	leaveOutDroppedIn(r.ctx, c, &r.bus.global.drainDrop, nil, true)
	leaveOutDroppedIn(r.ctx, c, &r.bus.global.drainDrop, nil, true)
	after := doubtsOf(r)
	for _, k := range allDoubtKeys {
		if after[k] != before[k] {
			t.Fatalf("doubts %v -> %v: the drain's reads moved %s", before, after, k)
		}
	}
}

// A roster doubt taken after the shared read deadline had passed counts as
// roster_deadline: the slow read and every read behind it, not an unreadable roster.
func TestCueDoubtCountsARosterDoubtTakenAtTheDeadline(t *testing.T) {
	prev := streamReadTimeout
	streamReadTimeout = 300 * time.Millisecond
	t.Cleanup(func() { streamReadTimeout = prev })
	r, _ := forPathRig(t)
	r.bus.global.forFilter.roster = func(context.Context) ([]map[string]any, error) {
		time.Sleep(450 * time.Millisecond) // past the poll's deadline
		return nil, errors.New("roster read ran past the deadline")
	}
	publishForPair(t, r)
	c, err := r.bus.pendingTiers(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	forgetCuePeek(r)
	before := doubtsOf(r)
	leaveOutDroppedCounting(r.ctx, c)
	got := doubtsOf(r)
	if got["roster_deadline"] != before["roster_deadline"]+1 || got["roster_unread"] != before["roster_unread"] {
		t.Fatalf("doubts %v -> %v, want roster_deadline up by one and roster_unread unmoved", before, got)
	}
}

// A listed drop that the durable no longer counts (acked above the floor) cancels the
// peek's uncertain drop. That lowering is counted as maybe_consumed, and the count
// still reads as the kept message alone.
func TestCueDoubtCountsAMaybeConsumedLowering(t *testing.T) {
	r, _ := forPathRig(t)
	sub := r.bus.global.cfg.inboxSubject()
	pubEnv(t, r.ctx, r.gjs, sub, "plain0", "INFORM", "no FOR line")
	pubEnv(t, r.ctx, r.gjs, sub, "drop1", "INFORM", "FOR alpha-supervisor\nnot for you")
	batch, err := r.bus.global.cons().FetchNoWait(2)
	if err != nil {
		t.Fatal(err)
	}
	for m := range batch.Messages() {
		var e Envelope
		if err := json.Unmarshal(m.Data(), &e); err != nil {
			t.Fatal(err)
		}
		if e.MessageID == "drop1" {
			if err := m.DoubleAck(r.ctx); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := batch.Error(); err != nil {
		t.Fatal(err)
	}
	c, err := r.bus.pendingTiers(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	forgetCuePeek(r)
	before := doubtsOf(r)
	if n := leaveOutDroppedCounting(r.ctx, c); n != 1 {
		t.Fatalf("cue count = %d, want 1 (plain0 is unacked; drop1 is acked above the floor)", n)
	}
	got := doubtsOf(r)
	if got["maybe_consumed"] != before["maybe_consumed"]+1 {
		t.Fatalf("doubts %v -> %v, want maybe_consumed up by one", before, got)
	}
	for _, k := range []string{"peek_error", "peek_full", "roster_deadline", "roster_unread", "cached_doubt"} {
		if got[k] != before[k] {
			t.Fatalf("doubts %v -> %v: %s moved", before, got, k)
		}
	}
}

// A clean count with no lowering leaves maybe_consumed at zero.
func TestCueDoubtDoesNotCountALoweringThatDidNotHappen(t *testing.T) {
	r, _ := forPathRig(t)
	publishForPair(t, r)
	c, err := r.bus.pendingTiers(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	forgetCuePeek(r)
	leaveOutDroppedCounting(r.ctx, c)
	if v := doubtsOf(r)["maybe_consumed"]; v != 0 {
		t.Fatalf("maybe_consumed = %d, want 0", v)
	}
}

// A kept message acked above the floor is listed and no longer counted, but nothing
// of the peek's drops is cancelled by it, so maybe_consumed stays at zero.
func TestCueDoubtDoesNotCountAnAckedKeptMessageAsALowering(t *testing.T) {
	r, _ := forPathRig(t)
	sub := r.bus.global.cfg.inboxSubject()
	pubEnv(t, r.ctx, r.gjs, sub, "plain0", "INFORM", "no FOR line")
	pubEnv(t, r.ctx, r.gjs, sub, "plain1", "INFORM", "no FOR line")
	batch, err := r.bus.global.cons().FetchNoWait(2)
	if err != nil {
		t.Fatal(err)
	}
	for m := range batch.Messages() {
		var e Envelope
		if err := json.Unmarshal(m.Data(), &e); err != nil {
			t.Fatal(err)
		}
		if e.MessageID == "plain1" {
			if err := m.DoubleAck(r.ctx); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := batch.Error(); err != nil {
		t.Fatal(err)
	}
	c, err := r.bus.pendingTiers(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	forgetCuePeek(r)
	leaveOutDroppedCounting(r.ctx, c)
	if v := doubtsOf(r)["maybe_consumed"]; v != 0 {
		t.Fatalf("maybe_consumed = %d, want 0: no drop was cancelled", v)
	}
}

// The tests below drive the poll as production does (cueCountOf, no forgetCuePeek):
// the poll's own tier read peeks first and stores the slot, so it is the read that
// counts, and the read after it hits the stored entry and counts nothing.

func TestCueDoubtCountsPeekFullOnALivePoll(t *testing.T) {
	setCuePeekLimit(t, summaryDefault)
	r, _ := forPathRig(t)
	sub := r.bus.global.cfg.inboxSubject()
	for i := 0; i < summaryDefault; i++ {
		pubEnv(t, r.ctx, r.gjs, sub, "m"+string(rune('a'+i)), "INFORM", "FOR alpha-supervisor\nnot for you")
	}
	if n := cueCountOf(t, r); n != uint64(summaryDefault) {
		t.Fatalf("cue count = %d, want %d", n, summaryDefault)
	}
	got := doubtsOf(r)
	if got["peek_full"] != 1 || got["cached_doubt"] != 0 {
		t.Fatalf("doubts = %v, want peek_full=1 and cached_doubt=0 for the poll that peeked", got)
	}
	cueCountOf(t, r)
	if got := doubtsOf(r); got["peek_full"] != 1 || got["cached_doubt"] != 1 {
		t.Fatalf("doubts after a second poll = %v, want peek_full=1 and cached_doubt=1", got)
	}
}

func TestCueDoubtCountsMaybeConsumedOnALivePoll(t *testing.T) {
	r, _ := forPathRig(t)
	sub := r.bus.global.cfg.inboxSubject()
	pubEnv(t, r.ctx, r.gjs, sub, "plain0", "INFORM", "no FOR line")
	pubEnv(t, r.ctx, r.gjs, sub, "drop1", "INFORM", "FOR alpha-supervisor\nnot for you")
	batch, err := r.bus.global.cons().FetchNoWait(2)
	if err != nil {
		t.Fatal(err)
	}
	for m := range batch.Messages() {
		var e Envelope
		if err := json.Unmarshal(m.Data(), &e); err != nil {
			t.Fatal(err)
		}
		if e.MessageID == "drop1" {
			if err := m.DoubleAck(r.ctx); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := batch.Error(); err != nil {
		t.Fatal(err)
	}
	if n := cueCountOf(t, r); n != 1 {
		t.Fatalf("cue count = %d, want 1", n)
	}
	first := doubtsOf(r)
	if v := first["maybe_consumed"]; v != 1 {
		t.Fatalf("maybe_consumed = %d, want 1 from one live poll", v)
	}
	// The poll counted its own peek's reason, so a hit on that entry counts nothing.
	if n := cueCountOf(t, r); n != 1 {
		t.Fatalf("second cue count = %d, want 1", n)
	}
	if got := doubtsOf(r); !maps.Equal(got, first) {
		t.Fatalf("second poll: doubts %v -> %v, want no key moved", first, got)
	}
}

// One peek can meet both: a listed drop acked above the floor (maybe_consumed)
// and a FOR line the roster does not place (roster_unread). Both keys move.
func TestCueDoubtCountsALoweringAndARosterDoubtFromOnePeek(t *testing.T) {
	r, _ := forPathRig(t)
	r.bus.global.forFilter.role = supervisorOfRecordRole // an unplaced name is its doubt
	sub := r.bus.global.cfg.inboxSubject()
	pubEnv(t, r.ctx, r.gjs, sub, "plain0", "INFORM", "no FOR line")
	pubEnv(t, r.ctx, r.gjs, sub, "drop1", "INFORM", "FOR alpha-supervisor\nnot for you")
	pubEnv(t, r.ctx, r.gjs, sub, "doubt1", "INFORM", "FOR nobody-here\nunplaced")
	batch, err := r.bus.global.cons().FetchNoWait(2)
	if err != nil {
		t.Fatal(err)
	}
	for m := range batch.Messages() {
		var e Envelope
		if err := json.Unmarshal(m.Data(), &e); err != nil {
			t.Fatal(err)
		}
		if e.MessageID == "drop1" {
			if err := m.DoubleAck(r.ctx); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := batch.Error(); err != nil {
		t.Fatal(err)
	}
	if n := cueCountOf(t, r); n != 2 {
		t.Fatalf("cue count = %d, want 2 (plain0 and doubt1)", n)
	}
	if got := doubtsOf(r); got["maybe_consumed"] != 1 || got["roster_unread"] != 1 || got["peek_full"] != 0 || got["peek_error"] != 0 || got["cached_doubt"] != 0 || got["roster_deadline"] != 0 {
		t.Fatalf("doubts = %v, want maybe_consumed=1 and roster_unread=1 from one peek", got)
	}
}

// A notice that cannot be sent keeps the mail counted and the count unstored, but
// it is not a roster doubt.
func TestCueDoubtDoesNotCountAFailedNoticeAsARosterDoubt(t *testing.T) {
	r := newNoticeRig(t)
	g := r.supervisor(t, "operator-g3-0").global
	if err := r.gjs.DeleteStream(r.ctx, globalDirectorStream); err != nil {
		t.Fatal(err)
	}
	pubEnv(t, r.ctx, r.gjs, clusterSubject, "m1", "REQUEST", "FOR ops-supervisor-g9-0\nthe old seat's mail")
	info, err := g.cons().Info(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n := leaveOutDroppedCounting(r.ctx, tierCounts{global: info.NumPending + uint64(info.NumAckPending), g: g, ginfo: info}); n != 1 {
		t.Fatalf("cue count = %d, want 1: a notice that was not sent leaves the mail counted", n)
	}
	for _, k := range allDoubtKeys {
		if v := g.cueDoubts.snapshot()[k]; v != 0 {
			t.Fatalf("%s = %d, want 0 for a failed notice", k, v)
		}
	}
	if g.cueDrop.ok {
		t.Fatal("the count was stored after a failed notice")
	}
}

func TestCueDoubtCountsARosterDoubtOncePerLivePoll(t *testing.T) {
	r, _ := forPathRig(t)
	r.bus.global.forFilter.roster = func(context.Context) ([]map[string]any, error) {
		return nil, errors.New("roster unreadable")
	}
	publishForPair(t, r)
	if n := cueCountOf(t, r); n != 2 {
		t.Fatalf("cue count = %d, want 2", n)
	}
	if got := doubtsOf(r); got["roster_unread"] != 1 || got["roster_deadline"] != 0 {
		t.Fatalf("doubts = %v, want roster_unread=1 for one poll", got)
	}
}
