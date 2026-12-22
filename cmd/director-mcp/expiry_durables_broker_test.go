package main

import (
	"context"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

// A seat reads the local inbox through several durables: its own subject's, its
// role's and, for a while, its predecessor's. The caught-up position must not
// cover mail that waits on any of them (director#880).

// shortLocalInbox is a scratch bus whose inbox stream has a 4 s max age.
func shortLocalInbox(t *testing.T, ctx context.Context) (string, jetstream.JetStream) {
	t.Helper()
	url := startScratchServer(t)
	_, js := provision(t, ctx, url)
	st, err := js.Stream(ctx, "AGENT_INBOX")
	if err != nil {
		t.Fatal(err)
	}
	cfg := st.CachedInfo().Config
	cfg.MaxAge, cfg.Duplicates = 4*time.Second, time.Second
	if _, err := js.UpdateStream(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	return url, js
}

// warningsAround runs the empty-poll check while the mail waits and again once
// it has aged out, and counts the warnings. The check is called directly: a
// poll would hand the mail over, and the case is mail that lands after the
// poll's last look at the local inbox.
func warningsAround(ctx context.Context, bus *Bus) int {
	n := 0
	if bus.expiredUnread(ctx) != "" {
		n++
	}
	time.Sleep(pastMaxAge)
	if bus.expiredUnread(ctx) != "" {
		n++
	}
	return n
}

func TestRoleMailWaitingAtAnEmptyPollIsStillReported(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	url, js := shortLocalInbox(t, ctx)
	bus := lineConnect(t, ctx, url, "seat", "builder", "")
	pubEnv(t, ctx, js, lineRole("builder"), "r1", "REQUEST", "role mail, never read")
	if n := warningsAround(ctx, bus); n != 1 {
		t.Fatalf("role mail aged out unread: %d warnings, want 1", n)
	}
}

func TestInheritedMailWaitingAtAnEmptyPollIsStillReported(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	url, js := shortLocalInbox(t, ctx)
	pred := lineConnect(t, ctx, url, "pred", "", "")
	lineExit(t, ctx, pred)
	pubEnv(t, ctx, js, lineInbox("pred"), "p1", "REQUEST", "left unread by the predecessor")
	succ := lineConnect(t, ctx, url, "succ", "", "pred")
	stop := runHeartbeat(t, ctx, succ, 40*time.Millisecond)
	if !waitFor(3*time.Second, func() bool { c, _ := succ.inheritCons(); return c != nil }) {
		t.Fatal("control: no inherited durable")
	}
	// The inheritance runs out at the stream's max age; keep that, and the
	// samples taken after it, out of this case.
	stop()
	if n := warningsAround(ctx, succ); n != 1 {
		t.Fatalf("inherited mail aged out unread: %d warnings, want 1", n)
	}
}

// readRoleMail reads and acks the one message on the seat's role durable.
func readRoleMail(t *testing.T, ctx context.Context, bus *Bus) {
	t.Helper()
	readOne(t, ctx, bus.consOf(true))
}

// readOne reads and acks the one message a durable holds.
func readOne(t *testing.T, ctx context.Context, cons jetstream.Consumer) {
	t.Helper()
	batch, err := cons.Fetch(1, jetstream.FetchMaxWait(3*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	read := 0
	for m := range batch.Messages() {
		if err := m.DoubleAck(ctx); err != nil {
			t.Fatal(err)
		}
		read++
	}
	if read != 1 {
		t.Fatalf("control: read %d messages, want 1", read)
	}
}

// The seat has read later role mail and not its own earlier mail. A position
// taken from the highest delivered sequence would cover the unread one.
func TestLaterRoleReadDoesNotHideOlderOwnMail(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	url, js := shortLocalInbox(t, ctx)
	bus := lineConnect(t, ctx, url, "seat", "builder", "")
	pubEnv(t, ctx, js, lineInbox("seat"), "o1", "REQUEST", "own mail, never read")
	pubEnv(t, ctx, js, lineRole("builder"), "r1", "INFORM", "role mail, read")
	readRoleMail(t, ctx, bus)
	if n := warningsAround(ctx, bus); n != 1 {
		t.Fatalf("own mail aged out behind a read role message: %d warnings, want 1", n)
	}
}

// The same hazard on the sample path: the sample after both have aged out finds
// nothing waiting and must not move past the unread one.
func TestSampleAfterALaterRoleReadDoesNotHideOlderOwnMail(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	url, js := shortLocalInbox(t, ctx)
	bus := lineConnect(t, ctx, url, "seat", "builder", "")
	pubEnv(t, ctx, js, lineInbox("seat"), "o1", "REQUEST", "own mail, never read")
	pubEnv(t, ctx, js, lineRole("builder"), "r1", "INFORM", "role mail, read")
	readRoleMail(t, ctx, bus)
	time.Sleep(pastMaxAge)
	if _, err := bus.pendingTiers(ctx); err != nil {
		t.Fatal(err)
	}
	if bus.expiredUnread(ctx) == "" {
		t.Fatal("own mail aged out behind a read role message and no poll said so")
	}
}

// The mirror: later own mail read while older role mail waits (director#882).
func TestLaterOwnReadDoesNotHideOlderRoleMail(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	url, js := shortLocalInbox(t, ctx)
	bus := lineConnect(t, ctx, url, "seat", "builder", "")
	pubEnv(t, ctx, js, lineRole("builder"), "r1", "REQUEST", "role mail, never read")
	pubEnv(t, ctx, js, lineInbox("seat"), "o1", "INFORM", "own mail, read")
	readOne(t, ctx, bus.cons())
	if n := warningsAround(ctx, bus); n != 1 {
		t.Fatalf("role mail aged out behind a read own message: %d warnings, want 1", n)
	}
}

func TestCaughtUpRoleSeatStaysQuietWhenNeighboursMailAgesOut(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	url, js := shortLocalInbox(t, ctx)
	bus := lineConnect(t, ctx, url, "seat", "builder", "")
	otherSeatsMail(t, ctx, js)
	if n := warningsAround(ctx, bus); n != 0 {
		t.Fatalf("a caught-up seat with a role got %d warnings, want none", n)
	}
}
