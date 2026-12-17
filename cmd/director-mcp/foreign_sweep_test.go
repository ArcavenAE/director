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
