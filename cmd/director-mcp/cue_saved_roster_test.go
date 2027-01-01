package main

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

// A late roster read must not wake a seat for mail the last complete roster
// places on another seat. Every other doubt still counts the message.

const (
	rosterGood    int32 = iota // answers at once, every row readable
	rosterLate                 // returns an error once the caller's deadline passes
	rosterPartial              // returns no rows and no error once the deadline passes
	rosterFailed               // fails at once, before any deadline
	rosterGappy                // answers at once with one row unreadable
	rosterSlow                 // takes longer than the cue waits, then answers
	rosterOverrun              // returns every row, after the deadline has passed
)

type savedRosterRig struct {
	*pipeRig
	mode  atomic.Int32
	reads atomic.Int32 // roster reads begun
	long  atomic.Int32 // of those, the ones given more than 2 s
	short atomic.Int32 // and the rest: the cue's own
	clock atomic.Int64 // what the filter's clock has moved past forNow
}

func newSavedRosterRig(t *testing.T) *savedRosterRig {
	t.Helper()
	prev := streamReadTimeout
	streamReadTimeout = 300 * time.Millisecond
	t.Cleanup(func() { streamReadTimeout = prev })
	pr, _ := forPathRig(t)
	r := &savedRosterRig{pipeRig: pr}
	f := r.bus.global.forFilter
	f.now = func() time.Time { return forNow.Add(time.Duration(r.clock.Load())) }
	f.roster = r.bus.global.keepRoster(func(ctx context.Context) ([]map[string]any, presenceScan, error) {
		r.reads.Add(1)
		if d, ok := ctx.Deadline(); ok && time.Until(d) > 2*time.Second {
			r.long.Add(1)
		} else {
			r.short.Add(1)
		}
		switch r.mode.Load() {
		case rosterOverrun:
			<-ctx.Done()
			return forTestRows(), presenceScan{Keys: 5}, nil
		case rosterLate:
			<-ctx.Done()
			return nil, presenceScan{}, ctx.Err()
		case rosterPartial:
			<-ctx.Done()
			return nil, presenceScan{Keys: 5, Unreadable: 5}, nil
		case rosterFailed:
			return nil, presenceScan{}, errors.New("roster unreadable")
		case rosterGappy:
			return forTestRows(), presenceScan{Keys: 6, Unreadable: 1}, nil
		case rosterSlow:
			select {
			case <-time.After(600 * time.Millisecond):
			case <-ctx.Done():
				return nil, presenceScan{}, ctx.Err()
			}
		}
		return forTestRows(), presenceScan{Keys: 5}, nil
	})
	return r
}

// warm reads the roster once, to its end, as an earlier poll would have.
func (r *savedRosterRig) warm(t *testing.T) {
	t.Helper()
	if _, err := r.bus.global.forFilter.roster(r.ctx); err != nil {
		t.Fatal(err)
	}
}

func (r *savedRosterRig) send(t *testing.T, id, body string) {
	t.Helper()
	pubEnv(t, r.ctx, r.gjs, r.bus.global.cfg.inboxSubject(), id, "INFORM", body)
}

// count is the cue's count with no stored peek in the way.
func (r *savedRosterRig) count(t *testing.T) uint64 {
	t.Helper()
	forgetCuePeek(r.pipeRig)
	return cueCountOf(t, r.pipeRig)
}

func TestLateRosterLeavesOutMailTheSavedRosterPlacesElsewhere(t *testing.T) {
	for name, mode := range map[string]int32{"the read errors": rosterLate, "the read comes back partial": rosterPartial} {
		t.Run(name, func(t *testing.T) {
			r := newSavedRosterRig(t)
			r.warm(t)
			r.mode.Store(mode)
			r.send(t, "drop1", "FOR alpha-supervisor\nnot for you")
			if n := r.count(t); n != 0 {
				t.Fatalf("cue count = %d, want 0: the saved roster places the message on another seat", n)
			}
			if got := doubtsOf(r.pipeRig)["saved_roster"]; got == 0 {
				t.Fatalf("saved_roster = 0, want the decision counted in inbox_summary")
			}
			if n := r.bus.global.forDrops.Load(); n != 0 {
				t.Fatalf("the cue acked %d message(s), want none", n)
			}
		})
	}
}

// The age limit, from both sides.
func TestSavedRosterAgeLimit(t *testing.T) {
	for _, tc := range []struct {
		name string
		age  time.Duration
		want uint64
	}{
		{"at the limit", savedRosterMaxAge, 0},
		{"past the limit", savedRosterMaxAge + time.Second, 1},
		{"read after the clock now says", -time.Second, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSavedRosterRig(t)
			r.warm(t)
			r.clock.Store(int64(tc.age))
			r.mode.Store(rosterLate)
			r.send(t, "drop1", "FOR alpha-supervisor\nnot for you")
			if n := r.count(t); n != tc.want {
				t.Fatalf("cue count with a roster %s old = %d, want %d", tc.age, n, tc.want)
			}
		})
	}
}

// Whatever the saved roster cannot place on another seat still wakes this one.
func TestSavedRosterStillWakesOnDoubt(t *testing.T) {
	type doubtCase struct {
		name, body, role, standsIn string
		warm                       int32 // the read mode while the roster is saved; -1 saves nothing
		then                       int32
	}
	var cases []doubtCase
	for _, c := range []doubtCase{
		{"nothing saved", "FOR alpha-supervisor", "", "", -1, rosterLate},
		{"nothing saved, another role", "FOR alpha-supervisor", "operator", "", -1, rosterLate},
		{"only an incomplete read so far", "FOR alpha-supervisor", "", "", rosterGappy, rosterLate},
		{"a successor not on the saved roster", "FOR alpha-supervisor-g2-0", "operator", "", rosterGood, rosterLate},
		{"a name missing from the saved roster", "FOR ghost-builder", "operator", "", rosterGood, rosterLate},
		{"one known name and one new one", "FOR alpha-supervisor, ghost-builder", "operator", "", rosterGood, rosterLate},
		{"a seat whose row was already stale", "FOR old-supervisor", "operator", "", rosterGood, rosterLate},
		{"a successor of this seat", "FOR operator-g9-0", "", "", rosterGood, rosterLate},
		{"the row of a seat this one stands in for", "FOR alpha-supervisor-g1-0", "", "alpha", rosterGood, rosterLate},
		{"the read fails without being late", "FOR alpha-supervisor", "", "", rosterGood, rosterFailed},
	} {
		cases = append(cases, c)
		if c.then == rosterLate { // a late read may also come back partial, with no error
			c.name, c.then = c.name+", partial", rosterPartial
			cases = append(cases, c)
		}
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newSavedRosterRig(t)
			if tc.role != "" {
				r.bus.global.forFilter.role = tc.role
			}
			r.bus.global.forFilter.standsIn = tc.standsIn
			if tc.warm >= 0 {
				r.mode.Store(tc.warm)
				r.warm(t)
			}
			r.mode.Store(tc.then)
			r.send(t, "m1", tc.body+"\nplease look")
			if n := r.count(t); n != 1 {
				t.Fatalf("cue count = %d, want 1: the seat must still be woken", n)
			}
		})
	}
}

// A read that is always late for the cue still refreshes the saved roster, on
// its own longer deadline.
func TestLateRosterIsRefreshedBehindTheCue(t *testing.T) {
	r := newSavedRosterRig(t)
	r.mode.Store(rosterSlow)
	r.send(t, "drop1", "FOR alpha-supervisor\nnot for you")
	if n := r.count(t); n != 1 {
		t.Fatalf("cue count with nothing saved = %d, want 1", n)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if r.count(t) == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("cue count stayed at 1: nothing refreshed the saved roster")
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// The cue's description of the oldest message follows the same rule as its
// count; the list a seat reads in inbox_summary does not change.
func TestSavedRosterAppliesToTheCueListOnly(t *testing.T) {
	r := newSavedRosterRig(t)
	r.warm(t)
	r.mode.Store(rosterLate)
	r.send(t, "drop1", "FOR alpha-supervisor\nnot for you")
	r.send(t, "plain1", "no FOR line")

	ctx, cancel := context.WithTimeout(r.ctx, time.Second)
	defer cancel()
	m, err := busCueSource{r.bus}.oldestMeta(ctx)
	if err != nil || m == nil || m.MessageID != "plain1" {
		t.Fatalf("cue names %+v (err %v), want plain1", m, err)
	}

	sctx, scancel := context.WithTimeout(r.ctx, time.Second)
	defer scancel()
	items, _, _, err := peekWaiting(sctx, r.bus.global.js, r.bus.global.cons(), "global", cueFilterPeekMax)
	if err != nil {
		t.Fatal(err)
	}
	if kept, left := r.bus.global.leaveOutForeign(sctx, items); left != 0 || len(kept) != 2 {
		t.Fatalf("inbox list left out %d of 2, want the doubt to keep both", left)
	}
}

// The filter the bus builds keeps what it reads, and a finished read that is
// slower than a newer one does not replace it.
func TestTheBusKeepsTheRosterItsFilterReads(t *testing.T) {
	t.Setenv("DIRECTOR_FOR_FILTER", "1")
	r := newPipeRig(t, true)
	g := r.bus.global
	if _, err := g.forFilter.roster(r.ctx); err != nil {
		t.Fatal(err)
	}
	if r.bus.savedSlot.Load() != &g.saved {
		t.Fatal("close has no way to end a read this tier starts")
	}
	_, at := g.saved.get()
	if at.IsZero() {
		t.Fatal("a complete read through the bus's filter saved nothing")
	}
	g.saved.put(nil, at.Add(-time.Second))
	if _, got := g.saved.get(); !got.Equal(at) {
		t.Fatalf("an older read replaced the newer one: %v, want %v", got, at)
	}
}

func TestARosterReadThatEndsLateIsNotSaved(t *testing.T) {
	r := newSavedRosterRig(t)
	r.mode.Store(rosterOverrun)
	ctx, cancel := context.WithTimeout(r.ctx, 50*time.Millisecond)
	defer cancel()
	if _, err := r.bus.global.forFilter.roster(ctx); err == nil {
		t.Fatal("a read that ran past its deadline answered as a complete one")
	}
	if _, at := r.bus.global.saved.get(); !at.IsZero() {
		t.Fatal("a read that ran past its deadline was saved")
	}
}

// A count the saved roster decided is reused briefly, and mail that arrives is
// counted at once.
func TestSavedRosterCountIsReusedBriefly(t *testing.T) {
	r := newSavedRosterRig(t)
	clock := time.Now()
	setCueFilterClock(t, func() time.Time { return clock })
	r.warm(t)
	r.mode.Store(rosterLate)
	r.send(t, "drop1", "FOR alpha-supervisor\nnot for you")
	if n := r.count(t); n != 0 {
		t.Fatalf("cue count = %d, want 0", n)
	}
	reads := r.reads.Load()
	clock = clock.Add(savedCountReuse - time.Second)
	if n := cueCountOf(t, r.pipeRig); n != 0 || r.reads.Load() != reads {
		t.Fatalf("cue count = %d after %d more read(s), want the stored 0", n, r.reads.Load()-reads)
	}
	clock = clock.Add(2 * time.Second)
	if n := cueCountOf(t, r.pipeRig); n != 0 || r.reads.Load() == reads {
		t.Fatalf("cue count = %d with no new read, want the roster asked again", n)
	}
	r.send(t, "plain1", "no FOR line")
	if n := cueCountOf(t, r.pipeRig); n != 1 {
		t.Fatalf("cue count = %d with new mail for this seat, want 1 at once", n)
	}
}

// A count is never reused past the age limit of the roster that decided it.
func TestSavedRosterCountReuseStopsAtTheAgeLimit(t *testing.T) {
	r := newSavedRosterRig(t)
	clock := time.Now()
	setCueFilterClock(t, func() time.Time { return clock })
	r.warm(t)
	r.mode.Store(rosterLate)
	r.send(t, "drop1", "FOR alpha-supervisor\nnot for you")
	r.clock.Store(int64(savedRosterMaxAge - time.Second))
	if n := r.count(t); n != 0 {
		t.Fatalf("cue count = %d, want 0", n)
	}
	reads := r.short.Load()
	clock = clock.Add(2 * time.Second) // past the 1 s left, inside savedCountReuse
	cueCountOf(t, r.pipeRig)
	if r.short.Load() == reads {
		t.Fatal("the count was reused after the roster that decided it passed the age limit")
	}
	r.bus.global.saved.stop()
}

func TestCloseEndsTheSavedRosterReads(t *testing.T) {
	var saved savedRoster
	life := saved.lifetime()
	b := &Bus{}
	b.savedSlot.Store(&saved)
	b.close()
	if life.Err() == nil {
		t.Fatal("close left the saved roster's reads running")
	}
}

// The oldest-message reason, the class list and the presence row follow the
// cue's count.
func TestSavedRosterFeedsEveryCuePath(t *testing.T) {
	r := newSavedRosterRig(t)
	r.warm(t)
	r.mode.Store(rosterLate)
	r.send(t, "drop1", "FOR alpha-supervisor\nnot for you")
	r.send(t, "plain1", "no FOR line")
	within := func() context.Context {
		ctx, cancel := context.WithTimeout(r.ctx, time.Second)
		t.Cleanup(cancel)
		return ctx
	}
	if m, err := (busCueSource{r.bus}).oldestMetaOn(within(), "global"); err != nil || m == nil || m.MessageID != "plain1" {
		t.Errorf("oldestMetaOn names %+v (err %v), want plain1", m, err)
	}
	items, err := busCueSource{r.bus}.waiting(within())
	if err != nil || len(items) != 1 || items[0].Env == nil || items[0].Env.MessageID != "plain1" {
		t.Errorf("class list holds %d item(s) (err %v), want plain1 alone", len(items), err)
	}
	forgetCuePeek(r.pipeRig)
	if got := r.bus.deliverableNow(within()); got == nil || got.global != 1 {
		t.Errorf("presence figure = %+v, want 1 global message", got)
	}
}

func TestSavedRosterRefreshIsBounded(t *testing.T) {
	settled := func(t *testing.T, ok func() bool, what string) {
		t.Helper()
		for end := time.Now().Add(2 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatal(what)
			}
		}
	}
	t.Run("not while the saved roster is young", func(t *testing.T) {
		r := newSavedRosterRig(t)
		r.warm(t)
		r.mode.Store(rosterLate)
		r.send(t, "drop1", "FOR alpha-supervisor\nnot for you")
		r.clock.Store(int64(savedRosterRefreshAfter - time.Second))
		before := r.long.Load() // warm's own
		r.count(t)
		if n := r.long.Load() - before; n != 0 || r.bus.global.saved.refreshing.Load() {
			t.Fatalf("%d read(s) behind the cue with a young saved roster, want none", n)
		}
		r.clock.Store(int64(savedRosterRefreshAfter))
		r.count(t)
		settled(t, func() bool { return r.long.Load()-before == 1 }, "no read behind the cue once the saved roster was old enough")
		r.bus.global.saved.stop()
	})
	t.Run("one at a time, and ended by stop", func(t *testing.T) {
		r := newSavedRosterRig(t)
		r.mode.Store(rosterLate)
		g := r.bus.global
		g.refreshRoster()
		g.refreshRoster()
		settled(t, func() bool { return r.reads.Load() == 1 }, "no read began")
		g.saved.stop()
		settled(t, func() bool { return !g.saved.refreshing.Load() }, "stop did not end the read")
		if n := r.reads.Load(); n != 1 {
			t.Fatalf("%d reads, want 1", n)
		}
	})
	t.Run("a caller that gave up is not a late read", func(t *testing.T) {
		r := newSavedRosterRig(t)
		r.warm(t)
		r.mode.Store(rosterPartial)
		ctx, cancel := context.WithCancel(r.ctx)
		cancel()
		e := &Envelope{}
		e.Content.Data = "FOR alpha-supervisor\nnot for you"
		drop, _, doubt, _, saved := r.bus.global.cueDecide()(ctx, e)
		if drop || saved || !doubt {
			t.Fatalf("drop=%v doubt=%v saved=%v, want a plain doubt", drop, doubt, saved)
		}
	})
}
