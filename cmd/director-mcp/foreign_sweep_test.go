package main

import (
	"context"
	"fmt"
	"testing"
	"time"
)

// I-1248 PR 1: an idle seat acks the global mail its FOR filter proves foreign.
// Today the drop acks only inside a pull, and the cue sends no notice for mail
// the filter will drop, so a seat that ends idle never pulls it and other seats'
// mail piles up unacked on its durable (director#843).
//
// The sweep runs on the shim's heartbeat. It acts only when the peek met no
// doubt and every waiting message is proven foreign, and it acks through
// dropForeign, the ack the next drain would make. A message that arrives between
// the peek and the pull and is not proven foreign is Nak'd and left for the seat.
//
// The fixtures are the notice rig's: the seat is operator-g3-0, a supervisor of
// team ops on c1. "FOR alpha-supervisor-g1-0" names a live other seat; "FOR
// ops-supervisor-g9-0" names a seat no row answers to; "FOR operator-g3-0" and a
// line with no FOR are the seat's own.

func sweepCounts(t *testing.T, r *noticeRig, b *Bus) (waiting, floor uint64) {
	t.Helper()
	info, err := b.global.cons().Info(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	return info.NumPending + uint64(info.NumAckPending), info.AckFloor.Stream
}

func TestForeignSweepAcksMailForOtherSeatsOfAnIdleSeat(t *testing.T) {
	r := newNoticeRig(t)
	b := r.supervisor(t, "operator-g3-0")
	pubEnv(t, r.ctx, r.gjs, clusterSubject, "m1", "REQUEST", "FOR alpha-supervisor-g1-0\none")
	pubEnv(t, r.ctx, r.gjs, clusterSubject, "m2", "REQUEST", "FOR beta-supervisor-g1-0\ntwo")
	pubEnv(t, r.ctx, r.gjs, clusterSubject, "m3", "REQUEST", "FOR ops-builder-g2-0\nthree")
	if w, _ := sweepCounts(t, r, b); w != 3 {
		t.Fatalf("setup: %d waiting, want 3", w)
	}
	if n := b.sweepForeignTick(r.ctx, nil); n != 3 {
		t.Errorf("the sweep acked %d, want 3", n)
	}
	w, floor := sweepCounts(t, r, b)
	if w != 0 || floor < 3 {
		t.Errorf("after the sweep: %d waiting, ack floor %d, want 0 waiting and a floor of at least 3, with no wait_for_message made", w, floor)
	}
	if got := b.global.forDrops.Load(); got != 3 {
		t.Errorf("forDrops = %d, want 3: each ack goes through dropForeign", got)
	}
}

func TestForeignSweepLeavesAnInboxWithADeliverableMessageAlone(t *testing.T) {
	r := newNoticeRig(t)
	b := r.supervisor(t, "operator-g3-0")
	pubEnv(t, r.ctx, r.gjs, clusterSubject, "m1", "REQUEST", "FOR alpha-supervisor-g1-0\nnot mine")
	pubEnv(t, r.ctx, r.gjs, clusterSubject, "m2", "REQUEST", "FOR operator-g3-0\nmine")
	pubEnv(t, r.ctx, r.gjs, clusterSubject, "m3", "REQUEST", "no FOR line: the supervisor keeps it")
	if n := b.sweepForeignTick(r.ctx, nil); n != 0 {
		t.Errorf("the sweep acked %d with deliverable mail waiting, want 0", n)
	}
	if w, _ := sweepCounts(t, r, b); w != 3 {
		t.Errorf("%d waiting, want all 3 still there", w)
	}
}

// Mail that arrives between the peek and the pull and is not proven foreign is
// not acked and stays for the seat. The foreign mail the peek saw is acked.
func TestForeignSweepNaksMailThatArrivesAfterThePeek(t *testing.T) {
	r := newNoticeRig(t)
	b := r.supervisor(t, "operator-g3-0")
	pubEnv(t, r.ctx, r.gjs, clusterSubject, "m1", "REQUEST", "FOR alpha-supervisor-g1-0\nnot mine")
	foreignSweepAfterPeek = func() {
		pubEnv(t, r.ctx, r.gjs, clusterSubject, "d1", "REQUEST", "FOR operator-g3-0\nmine")
	}
	t.Cleanup(func() { foreignSweepAfterPeek = nil })
	if n := b.sweepForeignTick(r.ctx, nil); n != 1 {
		t.Errorf("the sweep acked %d, want 1 (only m1)", n)
	}
	foreignSweepAfterPeek = nil
	if got := drainCount(t, r, b); fmt.Sprint(got) != "[global:d1]" {
		t.Errorf("the seat read %v, want [global:d1]: the late message must reach it", got)
	}
}

// Every doubt means no sweep on that tick.
func TestForeignSweepDoesNothingOnADoubt(t *testing.T) {
	t.Run("a roster read that fails", func(t *testing.T) {
		r := newNoticeRig(t)
		b := r.supervisor(t, "operator-g3-0")
		b.global.forFilter = unresolvedSeat("operator-g3-0", "supervisor", nil, fmt.Errorf("no roster"))
		pubEnv(t, r.ctx, r.gjs, clusterSubject, "m1", "REQUEST", "FOR alpha-supervisor-g1-0\nnot mine")
		if n := b.sweepForeignTick(r.ctx, nil); n != 0 {
			t.Errorf("the sweep acked %d on a roster that could not be read, want 0", n)
		}
		if w, _ := sweepCounts(t, r, b); w != 1 {
			t.Errorf("%d waiting, want 1", w)
		}
	})
	t.Run("a peek that fills its limit", func(t *testing.T) {
		old := cueFilterPeekMax
		cueFilterPeekMax = 3
		t.Cleanup(func() { cueFilterPeekMax = old })
		r := newNoticeRig(t)
		b := r.supervisor(t, "operator-g3-0")
		for i := 1; i <= 4; i++ {
			pubEnv(t, r.ctx, r.gjs, clusterSubject, fmt.Sprintf("m%d", i), "REQUEST", "FOR alpha-supervisor-g1-0\nnot mine")
		}
		if n := b.sweepForeignTick(r.ctx, nil); n != 0 {
			t.Errorf("the sweep acked %d on a full peek, want 0", n)
		}
		if w, _ := sweepCounts(t, r, b); w != 4 {
			t.Errorf("%d waiting, want 4", w)
		}
	})
	t.Run("a message that does not decode", func(t *testing.T) {
		r := newNoticeRig(t)
		b := r.supervisor(t, "operator-g3-0")
		pubEnv(t, r.ctx, r.gjs, clusterSubject, "m1", "REQUEST", "FOR alpha-supervisor-g1-0\nnot mine")
		if _, err := r.gjs.Publish(r.ctx, clusterSubject, []byte("not json")); err != nil {
			t.Fatal(err)
		}
		if n := b.sweepForeignTick(r.ctx, nil); n != 0 {
			t.Errorf("the sweep acked %d beside an undecodable message, want 0", n)
		}
		if w, _ := sweepCounts(t, r, b); w != 2 {
			t.Errorf("%d waiting, want 2", w)
		}
	})
}

// Unchanged from director#857: mail FOR a seat id no row answers to is acked only
// after the director has been told, and is kept when the notice cannot be sent.
func TestForeignSweepKeepsTheOffRosterNoticeRule(t *testing.T) {
	t.Run("the notice goes once and the mail is acked", func(t *testing.T) {
		r := newNoticeRig(t)
		b := r.supervisor(t, "operator-g3-0")
		pubEnv(t, r.ctx, r.gjs, clusterSubject, "m1", "REQUEST", "FOR ops-supervisor-g9-0\nthe old seat's mail")
		if n := b.sweepForeignTick(r.ctx, nil); n != 1 {
			t.Errorf("the sweep acked %d, want 1", n)
		}
		notices := r.directorNotices(t)
		if len(notices) != 1 || notices[0].MessageID != offRosterNoticeID("m1") {
			t.Errorf("the director's stream holds %+v, want one notice %s", notices, offRosterNoticeID("m1"))
		}
		if w, _ := sweepCounts(t, r, b); w != 0 {
			t.Errorf("%d waiting after the sweep, want 0", w)
		}
	})
	t.Run("a notice that cannot be sent keeps the mail", func(t *testing.T) {
		r := newNoticeRig(t)
		b := r.supervisor(t, "operator-g3-0")
		if err := r.gjs.DeleteStream(r.ctx, globalDirectorStream); err != nil {
			t.Fatal(err)
		}
		pubEnv(t, r.ctx, r.gjs, clusterSubject, "m1", "REQUEST", "FOR ops-supervisor-g9-0\nthe old seat's mail")
		if n := b.sweepForeignTick(r.ctx, nil); n != 0 {
			t.Errorf("the sweep acked %d with no notice sent, want 0", n)
		}
		time.Sleep(50 * time.Millisecond)
		if got := drainCount(t, r, b); fmt.Sprint(got) != "[global:m1]" {
			t.Errorf("the seat read %v, want [global:m1]", got)
		}
	})
}

// The heartbeat runs the sweep: an idle seat with only foreign mail waiting
// ends with it acked, and no test call made the sweep.
func TestHeartbeatRunsTheForeignSweep(t *testing.T) {
	r := newNoticeRig(t)
	b := r.supervisor(t, "operator-g3-0")
	pubEnv(t, r.ctx, r.gjs, clusterSubject, "m1", "REQUEST", "FOR alpha-supervisor-g1-0\nnot mine")
	hctx, stop := context.WithCancel(r.ctx)
	done := make(chan struct{})
	go func() { b.heartbeat(hctx, 50*time.Millisecond, func(string, ...any) {}); close(done) }()
	t.Cleanup(func() { stop(); <-done })
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if w, _ := sweepCounts(t, r, b); w == 0 {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Errorf("the heartbeat left foreign mail unacked for 10 s")
}

// director#861 review, finding 1: the sweep runs ahead of the seat's own presence
// write, so a tick must not read the roster once per message and must not run
// without a bound. The roster is read once for the whole sweep, the pull stops at
// a message cap and at a deadline, and what it does not reach waits for the next
// tick.

func countRosterReads(b *Bus) *int {
	n := new(int)
	orig := b.global.forFilter.roster
	b.global.forFilter.roster = func(ctx context.Context) ([]map[string]any, error) {
		*n++
		return orig(ctx)
	}
	return n
}

func TestForeignSweepReadsTheRosterOnceForTheWholeSweep(t *testing.T) {
	r := newNoticeRig(t)
	b := r.supervisor(t, "operator-g3-0")
	for i := 1; i <= 20; i++ {
		pubEnv(t, r.ctx, r.gjs, clusterSubject, fmt.Sprintf("m%d", i), "REQUEST", "FOR alpha-supervisor-g1-0\nnot mine")
	}
	reads := countRosterReads(b)
	if n := b.sweepForeignTick(r.ctx, nil); n != 20 {
		t.Errorf("the sweep acked %d, want 20", n)
	}
	if *reads != 1 {
		t.Errorf("the roster was read %d times for a 20-message sweep, want once: the peek and every pulled message decide over the same read", *reads)
	}
}

func TestForeignSweepStopsAtItsMessageCapAndTheNextTickTakesTheRest(t *testing.T) {
	old := foreignSweepMax
	foreignSweepMax = 8
	t.Cleanup(func() { foreignSweepMax = old })
	r := newNoticeRig(t)
	b := r.supervisor(t, "operator-g3-0")
	for i := 1; i <= 12; i++ {
		pubEnv(t, r.ctx, r.gjs, clusterSubject, fmt.Sprintf("m%d", i), "REQUEST", "FOR alpha-supervisor-g1-0\nnot mine")
	}
	if n := b.sweepForeignTick(r.ctx, nil); n != 8 {
		t.Errorf("the first tick acked %d, want the cap of 8", n)
	}
	if w, _ := sweepCounts(t, r, b); w != 4 {
		t.Errorf("%d waiting after the first tick, want the 4 it did not reach", w)
	}
	if n := b.sweepForeignTick(r.ctx, nil); n != 4 {
		t.Errorf("the second tick acked %d, want the remaining 4", n)
	}
	if w, _ := sweepCounts(t, r, b); w != 0 {
		t.Errorf("%d waiting after the second tick, want 0", w)
	}
}

func TestForeignSweepStopsAtItsDeadlineAndLosesNothing(t *testing.T) {
	old := foreignSweepBudget
	foreignSweepBudget = time.Nanosecond // spent before the first message is decided
	t.Cleanup(func() { foreignSweepBudget = old })
	r := newNoticeRig(t)
	b := r.supervisor(t, "operator-g3-0")
	for i := 1; i <= 5; i++ {
		pubEnv(t, r.ctx, r.gjs, clusterSubject, fmt.Sprintf("m%d", i), "REQUEST", "FOR alpha-supervisor-g1-0\nnot mine")
	}
	if n := b.sweepForeignTick(r.ctx, nil); n != 0 {
		t.Errorf("a sweep whose deadline had passed acked %d, want 0", n)
	}
	foreignSweepBudget = old
	deadline := time.Now().Add(15 * time.Second)
	for {
		if w, _ := sweepCounts(t, r, b); w == 5 {
			break
		}
		if time.Now().After(deadline) {
			w, _ := sweepCounts(t, r, b)
			t.Fatalf("%d waiting after a sweep that ran out of time, want all 5 still there", w)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if n := b.sweepForeignTick(r.ctx, nil); n != 5 {
		t.Errorf("the next tick acked %d, want 5: what the first did not reach is left for it", n)
	}
}

// director#861 review, finding 2: the pull asks for what the peek showed, no more.
// Mail that arrives after the peek is not pulled, decided or acked on this tick,
// even when it is foreign; it waits for the next tick or the seat's drain.
func TestForeignSweepPullsOnlyWhatThePeekShowed(t *testing.T) {
	r := newNoticeRig(t)
	b := r.supervisor(t, "operator-g3-0")
	pubEnv(t, r.ctx, r.gjs, clusterSubject, "m1", "REQUEST", "FOR alpha-supervisor-g1-0\nnot mine")
	foreignSweepAfterPeek = func() {
		pubEnv(t, r.ctx, r.gjs, clusterSubject, "f1", "REQUEST", "FOR beta-supervisor-g1-0\nalso not mine, but late")
	}
	t.Cleanup(func() { foreignSweepAfterPeek = nil })
	if n := b.sweepForeignTick(r.ctx, nil); n != 1 {
		t.Errorf("the sweep acked %d, want 1 (only what the peek showed)", n)
	}
	foreignSweepAfterPeek = nil
	if w, _ := sweepCounts(t, r, b); w != 1 {
		t.Errorf("%d waiting, want the late message f1 untouched", w)
	}
	if n := b.sweepForeignTick(r.ctx, nil); n != 1 {
		t.Errorf("the next tick acked %d, want 1 (f1)", n)
	}
}

// director#861 review, round 2: the pull is bounded by the peeked set, not by its
// count. The peek lists every message above the ack floor, including one the durable
// will not hand out because it is ack-pending (a DoubleAck that did not confirm, for
// one). The pull then fills that slot with mail behind the peek, so a late foreign
// message was acked although the peek never showed it. The sweep Naks any pulled
// message whose stream sequence the peek did not list.
func TestForeignSweepNaksALateMessageThatFillsTheSlotOfAnAckPendingOne(t *testing.T) {
	r := newNoticeRig(t)
	b := r.supervisor(t, "operator-g3-0")
	pubEnv(t, r.ctx, r.gjs, clusterSubject, "m1", "REQUEST", "FOR alpha-supervisor-g1-0\nnot mine, taken and left ack-pending")
	pubEnv(t, r.ctx, r.gjs, clusterSubject, "m2", "REQUEST", "FOR beta-supervisor-g1-0\nnot mine")
	batch, err := b.global.cons().FetchNoWait(1)
	if err != nil {
		t.Fatal(err)
	}
	held := 0
	for m := range batch.Messages() {
		held++
		_ = m // delivered and never acked: ack-pending
	}
	if held != 1 {
		t.Fatalf("setup: took %d messages, want 1", held)
	}
	foreignSweepAfterPeek = func() {
		pubEnv(t, r.ctx, r.gjs, clusterSubject, "f1", "REQUEST", "FOR beta-supervisor-g1-0\nnot mine either, but late")
	}
	t.Cleanup(func() { foreignSweepAfterPeek = nil })
	if n := b.sweepForeignTick(r.ctx, nil); n != 1 {
		t.Errorf("the sweep acked %d, want 1 (m2, the only message the peek showed that it could pull)", n)
	}
	foreignSweepAfterPeek = nil
	if got := b.global.forDrops.Load(); got != 1 {
		t.Errorf("forDrops = %d, want 1: the late message f1 must not be acked on this tick", got)
	}
	if w, _ := sweepCounts(t, r, b); w != 2 {
		t.Errorf("%d waiting, want 2 (m1 ack-pending, f1 left for the next tick)", w)
	}
}
