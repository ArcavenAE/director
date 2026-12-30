package main

import (
	"context"
	"errors"
	"testing"
	"time"
)

// The last three ways mail could age out unread with no warning (director#880).

// otherSubjectMail puts traffic on the hub stream that is not this seat's, so
// the stream's last sequence moves past the mail under test. Published after
// that mail expired, it is still in the stream at the looks that follow.
func otherSubjectMail(t *testing.T, r *pipeRig) {
	t.Helper()
	pubEnv(t, r.ctx, r.gjs, "global.director.other", "else1", "INFORM", "another subject")
}

func rowsGone(context.Context) ([]map[string]any, error) { return nil, nil }

// A dropped message can become this seat's and expire while the filter's stored
// answer is still in use. The loss is reported.
func TestDroppedMailThatExpiresBeforeTheFilterLooksAgainIsReported(t *testing.T) {
	longSampleRead(t)
	r := foreignSeat(t)
	publishDropped(t, r)
	sample(t, r)

	r.bus.global.forFilter.roster = rowsGone // the supervisor of record now gets the mail
	sample(t, r)
	time.Sleep(pastMaxAge)
	if _, ok := globalNote(t, r); !ok {
		t.Fatal("mail that became this seat's aged out and no poll said so")
	}
}

// The same, with an empty sample between the expiry and the poll: it must not
// move the position past the lost mail.
func TestEmptySampleDoesNotCoverMailThatBecameTheSeats(t *testing.T) {
	parallelExpiry(t)
	r := foreignSeat(t)
	publishDropped(t, r)
	sample(t, r)

	r.bus.global.forFilter.roster = rowsGone
	time.Sleep(pastMaxAge)
	otherSubjectMail(t, r)
	sample(t, r)
	if _, ok := globalNote(t, r); !ok {
		t.Fatal("an empty sample covered mail that became this seat's and then aged out")
	}
}

// With the roster unchanged the same steps stay silent.
func TestEmptySampleAfterDroppedMailExpiresStaysQuiet(t *testing.T) {
	parallelExpiry(t)
	r := foreignSeat(t)
	publishDropped(t, r)
	sample(t, r)

	time.Sleep(pastMaxAge)
	otherSubjectMail(t, r)
	sample(t, r)
	if note, ok := globalNote(t, r); ok {
		t.Fatalf("mail the FOR filter drops aged out and the seat was warned: %v", note)
	}
}

// Another look can find the stream made again after this one read the head a
// second time. The older position is not written over the new stream's.
func TestPositionFromAnOldStreamIsNotWrittenOverANewOne(t *testing.T) {
	old := time.Unix(1000, 0)
	remade := time.Unix(2000, 0)
	var w expiryWatch
	w.sync(old)
	h := streamHead{first: 1, last: 90, maxAge: time.Minute, created: old}
	w.seen(h, 0, w.adoptions(), false, func() (streamHead, error) {
		w.sync(remade) // another sample sees the new stream here
		return h, nil
	})
	if note := w.note("AGENT_INBOX", 5, 0, time.Minute); note == "" {
		t.Fatal("sequences 1 to 4 of the new stream are gone and the old position hid them")
	}
}

// With more dropped mail waiting than one look lists, none of it is covered.
func TestMoreDroppedMailThanALookListsIsReported(t *testing.T) {
	longSampleRead(t)
	old := cueFilterPeekMax
	cueFilterPeekMax = 2
	t.Cleanup(func() { cueFilterPeekMax = old })
	r := foreignSeat(t)
	publishDropped(t, r)
	pubEnv(t, r.ctx, r.gjs, r.bus.global.cfg.inboxSubject(), "drop2", "INFORM", "FOR alpha-supervisor\nnor this")
	sample(t, r)
	time.Sleep(pastMaxAge)
	if _, ok := globalNote(t, r); !ok {
		t.Fatal("dropped mail past what a look lists aged out and no poll said so")
	}
}

// A roster that cannot be read after the expiry leaves a doubt, which reports.
func TestUnreadableRosterAfterTheExpiryIsReported(t *testing.T) {
	parallelExpiry(t)
	r := foreignSeat(t)
	publishDropped(t, r)
	sample(t, r)

	r.bus.global.forFilter.roster = func(context.Context) ([]map[string]any, error) { return nil, errors.New("unreadable") }
	time.Sleep(pastMaxAge)
	otherSubjectMail(t, r)
	sample(t, r)
	if _, ok := globalNote(t, r); !ok {
		t.Fatal("the roster could not be read after dropped mail expired and no poll said so")
	}
}

// A predecessor's durable taken on after the check listed its durables is not
// covered by that check.
func TestDurableAdoptedAfterTheListIsNotCovered(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	url, js := shortLocalInbox(t, ctx)
	pred := lineConnect(t, ctx, url, "pred", "", "")
	lineExit(t, ctx, pred)
	pubEnv(t, ctx, js, lineInbox("pred"), "p1", "REQUEST", "left unread by the predecessor")
	succ := lineConnect(t, ctx, url, "succ", "", "pred")

	old := expiryListed
	t.Cleanup(func() { expiryListed = old })
	expiryListed = func() {
		expiryListed = old
		stop := runHeartbeat(t, ctx, succ, 40*time.Millisecond)
		defer stop()
		if !waitFor(3*time.Second, func() bool { c, _ := succ.inheritCons(); return c != nil }) {
			t.Fatal("control: no inherited durable")
		}
	}
	if n := warningsAround(ctx, succ); n != 1 {
		t.Fatalf("mail of a durable adopted after the list aged out unread: %d warnings, want 1", n)
	}
}

func publishDroppedFor(t *testing.T, r *pipeRig, id, name string) {
	t.Helper()
	pubEnv(t, r.ctx, r.gjs, r.bus.global.cfg.inboxSubject(), id, "INFORM", "FOR "+name+"\nnot for you")
}

// One dropped message expiring as another's does not settle the later ones.
func TestLaterDroppedMailThatBecomesTheSeatsIsReported(t *testing.T) {
	longSampleRead(t)
	r := foreignSeat(t)
	publishDroppedFor(t, r, "older", "alpha-supervisor")
	time.Sleep(3 * time.Second)
	publishDroppedFor(t, r, "later", "alpha-supervisor")
	sample(t, r) // lists and covers both

	time.Sleep(2 * time.Second) // the older one has expired, the later one waits
	sample(t, r)
	r.bus.global.forFilter.roster = rowsGone
	time.Sleep(3 * time.Second)
	sample(t, r)
	if _, ok := globalNote(t, r); !ok {
		t.Fatal("the later dropped message became this seat's, aged out, and no poll said so")
	}
}

// Every covered message is asked about again, not only the last one.
func TestOlderDroppedMailThatBecomesTheSeatsIsReported(t *testing.T) {
	parallelExpiry(t)
	r := foreignSeat(t)
	publishDroppedFor(t, r, "older", "alpha-supervisor")
	publishDroppedFor(t, r, "later", "ops-builder")
	sample(t, r)

	// Only the row the older message names goes.
	r.bus.global.forFilter.roster = func(context.Context) ([]map[string]any, error) { return forTestRows()[1:], nil }
	time.Sleep(pastMaxAge)
	sample(t, r)
	if _, ok := globalNote(t, r); !ok {
		t.Fatal("the older dropped message became this seat's, aged out, and no poll said so")
	}
}

// A check that began on a stream since made again does not record its report,
// which would silence the new stream's losses.
func TestReportFromAnOldStreamDoesNotSilenceANewOne(t *testing.T) {
	parallelExpiry(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	bus, js := caughtUpSeat(t, ctx)
	publishOwnLocal(t, ctx, js)
	otherSeatsMail(t, ctx, js)
	time.Sleep(pastMaxAge)
	n := 0
	remade := time.Now().Add(time.Hour)
	bus.expiry.check(ctx, bus.js, "AGENT_INBOX", hookConsumer{Consumer: bus.cons(), calls: &n, before: func(int) { bus.expiry.sync(remade) }})
	if n != 1 {
		t.Fatalf("control: the durable was read %d times, want 1", n)
	}
	if bus.expiry.note("AGENT_INBOX", 3, 0, time.Minute) == "" {
		t.Fatal("the old stream's report silenced the new stream's gap")
	}
}

// Another look can cover mail past the head this one read, while that mail still
// waits. This look does not make that coverage permanent.
func TestOlderLookDoesNotSettleLaterCoverage(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	bus, js := caughtUpSeat(t, ctx)
	n := 0
	var later streamHead
	bus.expiry.check(ctx, bus.js, "AGENT_INBOX", hookConsumer{Consumer: bus.cons(), calls: &n, after: func(int) {
		// Mail lands after this check read the head, and another look lists it
		// as dropped and covers it.
		otherSeatsMail(t, ctx, js)
		h, err := readStreamHead(ctx, bus.js, "AGENT_INBOX")
		if err != nil {
			t.Fatal(err)
		}
		later = h
		bus.expiry.seen(h, 0, bus.expiry.adoptions(), true, func() (streamHead, error) { return h, nil }, keptDrops{
			envs:    map[uint64]*Envelope{h.last: {}},
			recheck: func(context.Context, []*Envelope) bool { return true },
		})
		if bus.expiry.dropped != h.last {
			t.Fatalf("control: covered to %d, want %d", bus.expiry.dropped, h.last)
		}
	}})
	if n != 1 {
		t.Fatalf("control: the durable was read %d times, want 1", n)
	}
	if bus.expiry.caughtUp >= later.last || bus.expiry.dropped != later.last {
		t.Fatalf("an older look settled later coverage: caughtUp %d, dropped %d, coverage to %d", bus.expiry.caughtUp, bus.expiry.dropped, later.last)
	}
}
