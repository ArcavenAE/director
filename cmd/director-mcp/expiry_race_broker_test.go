package main

import (
	"context"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

// The caught-up position is read in two steps, the stream head and then the
// consumer. Mail that expires between the two shows as not waiting while the
// head still counts it, and must not be covered by the position (director#880).

// lateConsumer answers Info only after before has run, which puts whatever
// before does between the stream read and the consumer read.
type lateConsumer struct {
	jetstream.Consumer
	before func()
}

func (c lateConsumer) Info(ctx context.Context) (*jetstream.ConsumerInfo, error) {
	c.before()
	return c.Consumer.Info(ctx)
}

// hookConsumer runs before and after around each Info call, numbered from 1.
type hookConsumer struct {
	jetstream.Consumer
	calls         *int
	before, after func(n int)
}

func (c hookConsumer) Info(ctx context.Context) (*jetstream.ConsumerInfo, error) {
	*c.calls++
	n := *c.calls
	if c.before != nil {
		c.before(n)
	}
	info, err := c.Consumer.Info(ctx)
	if c.after != nil {
		c.after(n)
	}
	return info, err
}

func expireBetweenReads(c jetstream.Consumer) lateConsumer {
	return lateConsumer{Consumer: c, before: func() { time.Sleep(pastMaxAge) }}
}

// longSampleRead lets a sample's consumer read outlast the max age.
func longSampleRead(t *testing.T) {
	t.Helper()
	old := streamReadTimeout
	streamReadTimeout = 2 * pastMaxAge
	t.Cleanup(func() { streamReadTimeout = old })
}

// sampleWithLateLocalRead takes one inbox sample whose local consumer read
// comes after the max age has passed.
func sampleWithLateLocalRead(t *testing.T, ctx context.Context, bus *Bus) {
	t.Helper()
	own := bus.cons()
	set := func(c jetstream.Consumer) {
		bus.localMu.Lock()
		defer bus.localMu.Unlock()
		bus.consumer = c
	}
	set(expireBetweenReads(own))
	defer set(own)
	if _, err := bus.pendingTiers(ctx); err != nil {
		t.Fatal(err)
	}
}

func sampleWithLateGlobalRead(t *testing.T, ctx context.Context, bus *Bus) {
	t.Helper()
	own := bus.global.cons()
	bus.global.setConsumer(expireBetweenReads(own))
	defer bus.global.setConsumer(own)
	if _, err := bus.pendingTiers(ctx); err != nil {
		t.Fatal(err)
	}
}

func publishOwnLocal(t *testing.T, ctx context.Context, js jetstream.JetStream) {
	t.Helper()
	pubEnv(t, ctx, js, "agent.aae-orc.ops.operator.inbox", "l2", "REQUEST", "mine, never read")
}

func publishOwnGlobal(t *testing.T, ctx context.Context, js jetstream.JetStream) {
	t.Helper()
	pubEnv(t, ctx, js, "global.director.inbox", "g2", "REQUEST", "mine, never read")
}

// The loss is reported once, by the check that raced or by the next poll.
func TestOwnMailExpiringBetweenTheTwoReadsIsStillReported(t *testing.T) {
	longSampleRead(t)
	t.Run("local empty poll", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		bus, js := caughtUpSeat(t, ctx)
		publishOwnLocal(t, ctx, js)
		raced := bus.expiry.check(ctx, bus.js, "AGENT_INBOX", expireBetweenReads(bus.cons()))
		_, later := waitOut(t, ctx, bus)["expired_unread"]
		if (raced != "") == later {
			t.Fatalf("warnings: racing check %v, next poll %v, want exactly one", raced != "", later)
		}
	})
	t.Run("local sample", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		bus, js := caughtUpSeat(t, ctx)
		publishOwnLocal(t, ctx, js)
		sampleWithLateLocalRead(t, ctx, bus)
		if _, ok := waitOut(t, ctx, bus)["expired_unread"]; !ok {
			t.Fatal("own mail expired between the sample's two reads and no poll said so")
		}
	})
	t.Run("global empty poll", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		bus, gjs := caughtUpGlobalSeat(t, ctx)
		publishOwnGlobal(t, ctx, gjs)
		g := bus.global
		raced := g.expiry.check(ctx, g.js, g.cfg.streamName(), expireBetweenReads(g.cons()))
		_, later := globalWaitOut(t, ctx, bus, `{"timeout_seconds":1}`)["global_expired_unread"]
		if (raced != "") == later {
			t.Fatalf("warnings: racing check %v, next poll %v, want exactly one", raced != "", later)
		}
	})
	t.Run("global sample", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		bus, gjs := caughtUpGlobalSeat(t, ctx)
		publishOwnGlobal(t, ctx, gjs)
		sampleWithLateGlobalRead(t, ctx, bus)
		if _, ok := globalWaitOut(t, ctx, bus, `{"timeout_seconds":1}`)["global_expired_unread"]; !ok {
			t.Fatal("own global mail expired between the sample's two reads and no poll said so")
		}
	})
}

// Other seats' mail expiring between the reads loses this seat nothing: a seat
// already seen caught up past it is not warned.
func TestNeighboursMailExpiringBetweenTheTwoReadsStaysQuiet(t *testing.T) {
	parallelExpiry(t)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	bus, js := caughtUpSeat(t, ctx)
	otherSeatsMail(t, ctx, js)
	if _, err := bus.pendingTiers(ctx); err != nil {
		t.Fatal(err)
	}
	sampleWithLateLocalRead(t, ctx, bus)
	if note, ok := waitOut(t, ctx, bus)["expired_unread"]; ok {
		t.Fatalf("a seat that lost nothing was told mail expired unread: %v", note)
	}
}

// foreignSeat is a director seat with the FOR filter on, on a hub stream with a
// short max age.
func foreignSeat(t *testing.T) *pipeRig {
	t.Helper()
	r, _ := forPathRig(t)
	st, err := r.gjs.Stream(r.ctx, globalDirectorStream)
	if err != nil {
		t.Fatal(err)
	}
	cfg := st.CachedInfo().Config
	cfg.MaxAge, cfg.Duplicates = 4*time.Second, time.Second
	if _, err := r.gjs.UpdateStream(r.ctx, cfg); err != nil {
		t.Fatal(err)
	}
	return r
}

func publishDropped(t *testing.T, r *pipeRig) {
	t.Helper()
	pubEnv(t, r.ctx, r.gjs, r.bus.global.cfg.inboxSubject(), "drop1", "INFORM", "FOR alpha-supervisor\nnot for you")
}

func publishOwnFiltered(t *testing.T, r *pipeRig) {
	t.Helper()
	pubEnv(t, r.ctx, r.gjs, r.bus.global.cfg.inboxSubject(), "mine1", "REQUEST", "no FOR line")
}

func sample(t *testing.T, r *pipeRig) {
	t.Helper()
	if _, err := r.bus.pendingTiers(r.ctx); err != nil {
		t.Fatal(err)
	}
}

func globalNote(t *testing.T, r *pipeRig) (any, bool) {
	t.Helper()
	out := globalWaitOut(t, r.ctx, r.bus, `{"timeout_seconds":1}`)
	if e, ok := out["message"].(*Envelope); ok && e != nil {
		t.Fatalf("control: the poll returned mail: %s", e.MessageID)
	}
	note, ok := out["global_expired_unread"]
	return note, ok
}

func TestSampleWithOnlyDroppedMailWaitingCountsAsCaughtUp(t *testing.T) {
	parallelExpiry(t)
	r := foreignSeat(t)
	publishDropped(t, r)
	sample(t, r)
	time.Sleep(pastMaxAge)
	if note, ok := globalNote(t, r); ok {
		t.Fatalf("mail the FOR filter drops aged out and the seat was warned: %v", note)
	}
}

func TestSampleWithOwnMailBesideDroppedMailStillWarns(t *testing.T) {
	parallelExpiry(t)
	r := foreignSeat(t)
	publishDropped(t, r)
	publishOwnFiltered(t, r)
	sample(t, r)
	time.Sleep(pastMaxAge)
	if _, ok := globalNote(t, r); !ok {
		t.Fatal("own global mail aged out unread beside a dropped one and no poll said so")
	}
}

// The count of dropped mail is stored and reused while the waiting count and
// positions match. One dropped message expiring as one of the seat's own
// arrives matches, and must not move the position past the seat's own.
func TestStoredDropCountDoesNotCoverOwnMail(t *testing.T) {
	old := cueFilterNow
	now := time.Now()
	cueFilterNow = func() time.Time { return now }
	t.Cleanup(func() { cueFilterNow = old })
	r := foreignSeat(t)
	publishDropped(t, r)
	sample(t, r)
	time.Sleep(pastMaxAge)
	publishOwnFiltered(t, r)
	sample(t, r)
	time.Sleep(pastMaxAge)
	if _, ok := globalNote(t, r); !ok {
		t.Fatal("own global mail aged out unread and no poll said so")
	}
}

// The position is the stream's last sequence from before the consumer read, so
// own mail that arrives after that read is not covered by it.
func TestOwnMailArrivingAfterTheConsumerReadStillWarns(t *testing.T) {
	parallelExpiry(t)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	bus, js := caughtUpSeat(t, ctx)
	own, calls := bus.cons(), 0
	set := func(c jetstream.Consumer) {
		bus.localMu.Lock()
		defer bus.localMu.Unlock()
		bus.consumer = c
	}
	set(hookConsumer{Consumer: own, calls: &calls, after: func(n int) {
		if n == 1 {
			publishOwnLocal(t, ctx, js)
		}
	}})
	_, err := bus.pendingTiers(ctx)
	set(own)
	if err != nil {
		t.Fatal(err)
	}
	if calls == 0 {
		t.Fatal("control: the sample did not read the consumer")
	}
	time.Sleep(pastMaxAge)
	if _, ok := waitOut(t, ctx, bus)["expired_unread"]; !ok {
		t.Fatal("own mail that arrived after the consumer read aged out and no poll said so")
	}
}

// Mail the filter would drop, but whose notice cannot be sent, is kept for the
// seat, so it counts as waiting and its loss is reported.
func TestDroppedMailWithAFailedNoticeStillWarns(t *testing.T) {
	parallelExpiry(t)
	r := newNoticeRig(t)
	b := r.supervisor(t, "operator-g3-0")
	st, err := r.gjs.Stream(r.ctx, "GLOBAL_TO_c1")
	if err != nil {
		t.Fatal(err)
	}
	cfg := st.CachedInfo().Config
	cfg.MaxAge, cfg.Duplicates = 4*time.Second, time.Second
	if _, err := r.gjs.UpdateStream(r.ctx, cfg); err != nil {
		t.Fatal(err)
	}
	// With no stream for the director's inbox, the notice cannot be published.
	if err := r.gjs.DeleteStream(r.ctx, globalDirectorStream); err != nil {
		t.Fatal(err)
	}
	pubEnv(t, r.ctx, r.gjs, clusterSubject, "m1", "REQUEST", "FOR ops-supervisor-g9-0\nthe old seat's mail")
	c, err := b.pendingTiers(r.ctx)
	if err != nil || c.global != 1 {
		t.Fatalf("control: global %d %v, want 1 waiting", c.global, err)
	}
	time.Sleep(pastMaxAge)
	out := globalWaitOut(t, r.ctx, b, `{"timeout_seconds":1}`)
	if _, ok := out["global_expired_unread"]; !ok {
		t.Fatalf("mail kept for the seat by a failed notice aged out and no poll said so: %v", out)
	}
}

// A dropped message that lands between the consumer read and the filter's look
// at what waits must not make the seat's own waiting mail look dropped too.
func TestLaterDroppedMailDoesNotCoverOwnMail(t *testing.T) {
	parallelExpiry(t)
	r := foreignSeat(t)
	publishDropped(t, r)
	publishOwnFiltered(t, r)
	const half = 2500 * time.Millisecond // drop2 outlives the seat's own mail by this
	own, calls := r.bus.global.cons(), 0
	r.bus.global.setConsumer(hookConsumer{Consumer: own, calls: &calls, before: func(n int) {
		if n == 2 {
			time.Sleep(half)
			pubEnv(t, r.ctx, r.gjs, r.bus.global.cfg.inboxSubject(), "drop2", "INFORM", "FOR alpha-supervisor\nnot for you")
		}
	}})
	sample(t, r)
	r.bus.global.setConsumer(own)
	time.Sleep(half)
	c, err := r.bus.pendingTiers(r.ctx)
	if err != nil || c.global != 1 {
		t.Fatalf("control: %d waiting %v, want only the later dropped one", c.global, err)
	}
	time.Sleep(pastMaxAge)
	if _, ok := globalNote(t, r); !ok {
		t.Fatal("own global mail aged out between two dropped ones and no poll said so")
	}
}
