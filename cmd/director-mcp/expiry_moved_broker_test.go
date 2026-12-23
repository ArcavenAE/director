package main

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

// A lost message is reported, whatever the seat was delivered after it
// (director#880).

func publishOwn(t *testing.T, ctx context.Context, js jetstream.JetStream, id string) {
	t.Helper()
	pubEnv(t, ctx, js, "agent.aae-orc.ops.operator.inbox", id, "INFORM", "mine")
}

func pollOnce(t *testing.T, ctx context.Context, bus *Bus) map[string]any {
	t.Helper()
	out, err := toolWait(ctx, bus, json.RawMessage(`{"timeout_seconds":1}`))
	if err != nil {
		t.Fatal(err)
	}
	return out.(map[string]any)
}

// readThenPollEmpty reads the one waiting message and returns the warning of
// either that poll or the empty one after it.
func readThenPollEmpty(t *testing.T, ctx context.Context, bus *Bus) (any, bool) {
	t.Helper()
	first := pollOnce(t, ctx, bus)
	if e, ok := first["message"].(*Envelope); !ok || e == nil {
		t.Fatalf("control: the poll returned no mail: %v", first)
	}
	next := pollOnce(t, ctx, bus)
	if e, ok := next["message"].(*Envelope); ok && e != nil {
		t.Fatalf("control: a second message: %v", next)
	}
	if note, ok := first["expired_unread"]; ok {
		return note, true
	}
	note, ok := next["expired_unread"]
	return note, ok
}

func TestLossASampleSawIsReportedAfterALaterRead(t *testing.T) {
	parallelExpiry(t)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	bus, js := caughtUpSeat(t, ctx)
	publishOwn(t, ctx, js, "a")
	time.Sleep(pastMaxAge)
	if _, err := bus.pendingTiers(ctx); err != nil {
		t.Fatal(err)
	}
	publishOwn(t, ctx, js, "c")
	if _, ok := readThenPollEmpty(t, ctx, bus); !ok {
		t.Fatal("a sample saw the loss, a later message was read, and no poll said so")
	}
}

func TestLossBeforeAnyLookIsReportedAfterALaterRead(t *testing.T) {
	parallelExpiry(t)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	bus, js := caughtUpSeat(t, ctx)
	publishOwn(t, ctx, js, "a")
	time.Sleep(pastMaxAge)
	publishOwn(t, ctx, js, "c")
	if _, ok := readThenPollEmpty(t, ctx, bus); !ok {
		t.Fatal("mail expired, later mail was read, and no poll said so")
	}
}

func TestLossWithLaterMailAlreadyWaitingIsReported(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	bus, js := caughtUpSeat(t, ctx)
	publishOwn(t, ctx, js, "a")
	time.Sleep(3 * time.Second)
	publishOwn(t, ctx, js, "c")
	time.Sleep(2 * time.Second) // past a's max age, not c's
	if _, ok := readThenPollEmpty(t, ctx, bus); !ok {
		t.Fatal("mail expired while later mail waited, and no poll said so")
	}
}

// Guard: a caught-up seat that reads new mail after others' mail aged out stays
// quiet.
func TestCaughtUpSeatReadingNewMailStaysQuiet(t *testing.T) {
	parallelExpiry(t)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	bus, js := caughtUpSeat(t, ctx)
	otherSeatsMail(t, ctx, js)
	if note, ok := pollOnce(t, ctx, bus)["expired_unread"]; ok {
		t.Fatalf("control: %v", note)
	}
	time.Sleep(pastMaxAge)
	publishOwn(t, ctx, js, "c")
	if note, ok := readThenPollEmpty(t, ctx, bus); ok {
		t.Fatalf("a caught-up seat was warned: %v", note)
	}
}

// Dropped coverage is asked about again before it hides a gap, though later
// mail waits.
func TestDroppedCoverageIsRecheckedWhileLaterMailWaits(t *testing.T) {
	parallelExpiry(t)
	r := foreignSeat(t)
	publishDroppedFor(t, r, "a", "alpha-supervisor")
	sample(t, r)
	r.bus.global.forFilter.roster = func(context.Context) ([]map[string]any, error) { return forTestRows()[1:], nil }
	time.Sleep(pastMaxAge)
	publishDroppedFor(t, r, "b", "ops-builder")
	if r.bus.global.expiredUnread(r.ctx) == "" {
		t.Fatal("the covered mail became this seat's and aged out, and the waiting mail hid it")
	}
}

// Guard: with the roster unchanged the same look stays quiet.
func TestDroppedCoverageStillDroppedStaysQuietWhileLaterMailWaits(t *testing.T) {
	parallelExpiry(t)
	r := foreignSeat(t)
	publishDroppedFor(t, r, "a", "alpha-supervisor")
	sample(t, r)
	time.Sleep(pastMaxAge)
	publishDroppedFor(t, r, "b", "ops-builder")
	if note := r.bus.global.expiredUnread(r.ctx); note != "" {
		t.Fatalf("mail the filter still drops was warned about: %v", note)
	}
}

// goneSeatDrop covers one message naming a seat that has a live row, then takes
// the row away and lets the message age out.
func goneSeatDrop(t *testing.T) (*noticeRig, *Bus) {
	t.Helper()
	r := newNoticeRig(t)
	st, err := r.gjs.Stream(r.ctx, "GLOBAL_TO_c1")
	if err != nil {
		t.Fatal(err)
	}
	cfg := st.CachedInfo().Config
	cfg.MaxAge, cfg.Duplicates = 4*time.Second, time.Second
	if _, err := r.gjs.UpdateStream(r.ctx, cfg); err != nil {
		t.Fatal(err)
	}
	b := r.supervisor(t, "operator-g3-0")
	rows := append(unresolvedRows(), forRow("ops-supervisor-g9-0", "ops", "supervisor", "c1", time.Second))
	b.global.forFilter = unresolvedSeat("operator-g3-0", "supervisor", rows, nil)
	pubEnv(t, r.ctx, r.gjs, clusterSubject, "m1", "REQUEST", "FOR ops-supervisor-g9-0\nits own mail")
	if _, err := b.pendingTiers(r.ctx); err != nil {
		t.Fatal(err)
	}
	if n := len(r.directorNotices(t)); n != 0 {
		t.Fatalf("control: %d notices while the named seat is live", n)
	}
	b.global.forFilter = unresolvedSeat("operator-g3-0", "supervisor", unresolvedRows(), nil)
	return r, b
}

func TestRecheckSendsTheNoticeForASeatThatIsGone(t *testing.T) {
	parallelExpiry(t)
	r, b := goneSeatDrop(t)
	time.Sleep(pastMaxAge)
	if _, err := b.pendingTiers(r.ctx); err != nil {
		t.Fatal(err)
	}
	if n := len(r.directorNotices(t)); n != 1 {
		t.Fatalf("mail for a seat that is gone aged out: %d notices, want 1", n)
	}
}

func TestRecheckThatCannotSendTheNoticeReports(t *testing.T) {
	parallelExpiry(t)
	r, b := goneSeatDrop(t)
	if err := r.gjs.DeleteStream(r.ctx, globalDirectorStream); err != nil {
		t.Fatal(err)
	}
	time.Sleep(pastMaxAge)
	if b.global.expiredUnread(r.ctx) == "" {
		t.Fatal("the notice for a gone seat could not be sent and no poll said so")
	}
}

// readTwoThenAgeOut reads two messages with read, lets them age out, and fails
// if the next empty poll reports them as lost.
func readTwoThenAgeOut(t *testing.T, ctx context.Context, bus *Bus, note string, pub func(string), read func()) {
	t.Helper()
	pub("c")
	pub("d")
	read()
	time.Sleep(pastMaxAge)
	if got, ok := pollOnce(t, ctx, bus)[note]; ok {
		t.Fatalf("mail that was read was reported lost: %v", got)
	}
}

func pollTwoMail(t *testing.T, ctx context.Context, bus *Bus) {
	t.Helper()
	for i := 0; i < 2; i++ {
		out := pollOnce(t, ctx, bus)
		if e, ok := out["message"].(*Envelope); !ok || e == nil {
			t.Fatalf("control: the poll returned no mail: %v", out)
		}
	}
}

// Guard: mail the seat read and that then aged out is not reported.
func TestReadMailThatAgesOutStaysQuiet(t *testing.T) {
	parallelExpiry(t)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	bus, js := caughtUpSeat(t, ctx)
	pollOnce(t, ctx, bus)
	readTwoThenAgeOut(t, ctx, bus, "expired_unread",
		func(id string) { publishOwn(t, ctx, js, id) },
		func() { pollTwoMail(t, ctx, bus) })
}

// Guard: the same, read in one batch.
func TestBatchReadMailThatAgesOutStaysQuiet(t *testing.T) {
	parallelExpiry(t)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	bus, js := caughtUpSeat(t, ctx)
	pollOnce(t, ctx, bus)
	readTwoThenAgeOut(t, ctx, bus, "expired_unread",
		func(id string) { publishOwn(t, ctx, js, id) },
		func() {
			out, err := toolWait(ctx, bus, json.RawMessage(`{"timeout_seconds":1,"max":10}`))
			if err != nil {
				t.Fatal(err)
			}
			if n := out.(map[string]any)["count"]; n != 2 {
				t.Fatalf("control: count %v, want 2", n)
			}
		})
}

// Guard: the same on the global tier.
func TestGlobalReadMailThatAgesOutStaysQuiet(t *testing.T) {
	parallelExpiry(t)
	r := foreignSeat(t)
	pub := func(id string) {
		pubEnv(t, r.ctx, r.gjs, r.bus.global.cfg.inboxSubject(), id, "INFORM", "plain mail")
	}
	pub("l")
	pollOnce(t, r.ctx, r.bus)
	pollOnce(t, r.ctx, r.bus)
	readTwoThenAgeOut(t, r.ctx, r.bus, "global_expired_unread", pub, func() { pollTwoMail(t, r.ctx, r.bus) })
}

// The same with a sample before the later message is read.
func TestLossWithLaterMailWaitingAndASampleIsReported(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	bus, js := caughtUpSeat(t, ctx)
	publishOwn(t, ctx, js, "a")
	time.Sleep(3 * time.Second)
	publishOwn(t, ctx, js, "c")
	time.Sleep(2 * time.Second) // past a's max age, not c's
	if _, err := bus.pendingTiers(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok := readThenPollEmpty(t, ctx, bus); !ok {
		t.Fatal("mail expired while later mail waited, a sample ran, and no poll said so")
	}
}
