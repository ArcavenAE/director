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
)

type savedRosterRig struct {
	*pipeRig
	mode  atomic.Int32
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
		switch r.mode.Load() {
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

// warm reads the roster once, completely, as an earlier poll would have.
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
	for _, tc := range []struct {
		name, body, role string
		warm             int32 // the read mode while the roster is saved; -1 saves nothing
		then             int32
	}{
		{"nothing saved", "FOR alpha-supervisor", "", -1, rosterLate},
		{"only an incomplete read so far", "FOR alpha-supervisor", "", rosterGappy, rosterLate},
		{"a successor not on the saved roster", "FOR alpha-supervisor-g2-0", "operator", rosterGood, rosterLate},
		{"a name missing from the saved roster", "FOR ghost-builder", "operator", rosterGood, rosterLate},
		{"one known name and one new one", "FOR alpha-supervisor, ghost-builder", "operator", rosterGood, rosterLate},
		{"a seat whose row was already stale", "FOR old-supervisor", "operator", rosterGood, rosterLate},
		{"a successor of this seat", "FOR operator-g9-0", "", rosterGood, rosterLate},
		{"the read fails without being late", "FOR alpha-supervisor", "", rosterGood, rosterFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSavedRosterRig(t)
			if tc.role != "" {
				r.bus.global.forFilter.role = tc.role
			}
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
	_, at := g.saved.get()
	if at.IsZero() {
		t.Fatal("a complete read through the bus's filter saved nothing")
	}
	g.saved.put(nil, at.Add(-time.Second))
	if _, got := g.saved.get(); !got.Equal(at) {
		t.Fatalf("an older read replaced the newer one: %v, want %v", got, at)
	}
}
