package main

import (
	"context"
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
	longSampleRead(t)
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
	longSampleRead(t)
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
