package main

import (
	"testing"
	"time"
)

// director#707 and #731: on a supervisor address shared by several seats of one
// team, fan-out mail names the seat it is for in a FOR line. A seat with the FOR
// filter on must get no cue for mail FOR a sibling seat, and must still get one
// for its own FOR mail and for mail with no FOR line.

func TestSharedAddressNoCueForMailForASiblingSeat(t *testing.T) {
	r := newForeignCueRig(t)
	pubEnv(t, r.ctx, r.gjs, r.bus.global.cfg.inboxSubject(), "sib1", "REQUEST", "FOR ops-builder\nnot for you")
	for i := 0; i < 20; i++ {
		r.step(2 * time.Second)
	}
	if got := r.mailCues(); len(got) != 0 {
		t.Fatalf("a cue went out for mail FOR a sibling seat: %v", got)
	}
}

func TestSharedAddressStillCuesForMailForThisSeat(t *testing.T) {
	r := newForeignCueRig(t)
	pubEnv(t, r.ctx, r.gjs, r.bus.global.cfg.inboxSubject(), "mine1", "REQUEST", "FOR operator-g3-0\nfor you")
	for i := 0; i < 5; i++ {
		r.step(2 * time.Second)
	}
	if got := r.mailCues(); len(got) != 1 {
		t.Fatalf("cues for mail FOR this seat = %d, want 1: %v", len(got), got)
	}
}

func TestSharedAddressStillCuesForMailWithNoForLine(t *testing.T) {
	r := newForeignCueRig(t)
	pubEnv(t, r.ctx, r.gjs, r.bus.global.cfg.inboxSubject(), "plain1", "REQUEST", "no FOR line")
	for i := 0; i < 5; i++ {
		r.step(2 * time.Second)
	}
	if got := r.mailCues(); len(got) != 1 {
		t.Fatalf("cues for mail with no FOR line = %d, want 1: %v", len(got), got)
	}
}

// Mixed: only the mail for another seat is waiting alongside a burst, then this seat's own arrives.
func TestSharedAddressMixedBurstCuesOnceForTheSeatsOwnMail(t *testing.T) {
	r := newForeignCueRig(t)
	sub := r.bus.global.cfg.inboxSubject()
	pubEnv(t, r.ctx, r.gjs, sub, "sib1", "REQUEST", "FOR ops-builder\nnot for you")
	pubEnv(t, r.ctx, r.gjs, sub, "sib2", "INFORM", "FOR alpha-supervisor\nnot for you")
	for i := 0; i < 10; i++ {
		r.step(2 * time.Second)
	}
	if got := r.mailCues(); len(got) != 0 {
		t.Fatalf("a cue went out for two messages FOR other seats: %v", got)
	}
	pubEnv(t, r.ctx, r.gjs, sub, "mine1", "REQUEST", "FOR operator-g3-0\nfor you")
	for i := 0; i < 5; i++ {
		r.step(2 * time.Second)
	}
	if got := r.mailCues(); len(got) != 1 {
		t.Fatalf("cues after this seat's own mail arrived = %d, want 1: %v", len(got), got)
	}
}
