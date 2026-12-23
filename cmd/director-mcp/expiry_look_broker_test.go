package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

// What a look does when it cannot finish, or what changes around it
// (director#880).

// failingStream refuses the fail-th stream lookup.
type failingStream struct {
	jetstream.JetStream
	calls *int
	fail  int
}

func (f failingStream) Stream(ctx context.Context, name string) (jetstream.Stream, error) {
	*f.calls++
	if *f.calls == f.fail {
		return nil, errors.New("refused")
	}
	return f.JetStream.Stream(ctx, name)
}

func TestLookThatCannotReadTheStreamAgainCoversNothing(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	bus, js := caughtUpSeat(t, ctx)
	publishOwn(t, ctx, js, "a")
	time.Sleep(pastMaxAge)
	publishOwn(t, ctx, js, "c")
	batch, err := bus.cons().Fetch(1) // read with no look
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for m := range batch.Messages() {
		if err := m.DoubleAck(ctx); err != nil {
			t.Fatal(err)
		}
		n++
	}
	if n != 1 {
		t.Fatalf("control: read %d, want 1", n)
	}
	calls := 0
	bus.expiry.check(ctx, failingStream{JetStream: bus.js, calls: &calls, fail: 2}, "AGENT_INBOX", bus.cons())
	if calls < 2 {
		t.Fatalf("control: %d stream lookups", calls)
	}
	if bus.expiredUnread(ctx) == "" {
		t.Fatal("a look that could not read the stream again covered the lost mail")
	}
}

func TestUndecidedRecheckLeavesThePosition(t *testing.T) {
	created := time.Unix(1000, 0)
	var w expiryWatch
	w.sync(created)
	w.seed(0)
	h := streamHead{first: 1, last: 2, maxAge: time.Minute, created: created}
	reread := func() (streamHead, error) { return streamHead{first: 3, last: 4, created: created}, nil }
	var recheck func(context.Context, []*Envelope) bool
	recheck = func(context.Context, []*Envelope) bool {
		// Another look, of a later head, adds coverage while this one asks.
		later := h
		later.last = 3
		before := w.covers
		w.seen(later, 0, w.adoptions(), true, func() (streamHead, error) { return later, nil },
			keptDrops{envs: map[uint64]*Envelope{2: {}}, recheck: recheck})
		if w.covers == before {
			t.Error("control: the later look added no coverage")
		}
		return true
	}
	w.seen(h, 0, w.adoptions(), true, func() (streamHead, error) { return h, nil },
		keptDrops{envs: map[uint64]*Envelope{1: {}}, recheck: recheck})
	w.look(context.Background(), streamHead{first: 3, last: 4, maxAge: time.Minute, created: created}, 4, true, reread)
	if w.pos != 0 {
		t.Fatalf("the position moved to %d past an undecided recheck", w.pos)
	}
}

// A loss not yet reported keeps its own numbers when the stream is made again.
func TestUnreportedLossIsNotJoinedToANewStream(t *testing.T) {
	old, remade := time.Unix(1000, 0), time.Unix(2000, 0)
	var w expiryWatch
	w.sync(old)
	w.mu.Lock()
	w.record(old, 500, 0)
	w.mu.Unlock()
	w.sync(remade)
	w.mu.Lock()
	w.record(remade, 3, 0)
	w.mu.Unlock()
	note := w.take("AGENT_INBOX", time.Minute)
	if !strings.Contains(note, "sequences 1 to 499 ") || !strings.Contains(note, "sequences 1 to 2 ") {
		t.Fatalf("want both windows, got %q", note)
	}
}

// stalledStream answers no stream lookup until the caller gives up.
type stalledStream struct{ jetstream.JetStream }

func (stalledStream) Stream(ctx context.Context, _ string) (jetstream.Stream, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestLookAsAPollReturnsIsBounded(t *testing.T) {
	r := foreignSeat(t)
	r.bus.global.js = stalledStream{r.bus.global.js}
	ctx, cancel := context.WithTimeout(r.ctx, 5*time.Second)
	defer cancel()
	start := time.Now()
	r.bus.lookExpiry(ctx)
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("the look held the poll for %v with the hub stalled", d)
	}
}

// A predecessor that acked nothing leaves no floor. Its mail that expires after
// this seat takes it on is still reported.
func TestMailOfAPredecessorThatAckedNothingIsReported(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	url, js := shortLocalInbox(t, ctx)
	pred := lineConnect(t, ctx, url, "pred", "", "")
	lineExit(t, ctx, pred)
	pubEnv(t, ctx, js, lineInbox("pred"), "p1", "REQUEST", "never read")
	succ := lineConnect(t, ctx, url, "succ", "", "pred")
	pubEnv(t, ctx, js, lineInbox("succ"), "m1", "INFORM", "mine")
	if e, ok := pollOnce(t, ctx, succ)["message"].(*Envelope); !ok || e == nil || e.MessageID != "m1" {
		t.Fatal("control: the seat did not read its own mail")
	}
	stop := runHeartbeat(t, ctx, succ, 40*time.Millisecond)
	if !waitFor(3*time.Second, func() bool { c, _ := succ.inheritCons(); return c != nil }) {
		t.Fatal("control: no inherited durable")
	}
	stop()
	time.Sleep(pastMaxAge)
	if succ.expiredUnread(ctx) == "" {
		t.Fatal("the predecessor's mail expired after adoption and no poll said so")
	}
}
