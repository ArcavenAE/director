package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

// What the caught-up position was built on can change under it: the FOR
// filter's answer, a listing that failed, and the stream itself (director#880).

// A dropped message can become this seat's when the roster changes. It is then
// no longer covered, and its loss is reported.
func TestMailTheFilterStopsDroppingIsNoLongerCovered(t *testing.T) {
	longSampleRead(t)
	old := cueFilterNow
	now := time.Now()
	cueFilterNow = func() time.Time { return now }
	t.Cleanup(func() { cueFilterNow = old })
	r := foreignSeat(t)
	publishDropped(t, r)
	sample(t, r)

	// The named role's row goes, so the supervisor of record is handed the mail.
	r.bus.global.forFilter.roster = func(context.Context) ([]map[string]any, error) { return nil, nil }
	sample(t, r) // the stored count of dropped mail is still the old one
	now = now.Add(cueFilterReuse + time.Second)
	c, err := r.bus.pendingTiers(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n := leaveOutDropped(r.ctx, c); n != 1 {
		t.Fatalf("control: %d deliverable after the roster change, want 1", n)
	}
	time.Sleep(pastMaxAge)
	out := globalWaitOut(t, r.ctx, r.bus, `{"timeout_seconds":1}`)
	if _, ok := out["global_expired_unread"]; !ok {
		t.Fatalf("mail that became this seat's aged out and no poll said so: %v", out)
	}
}

// failingListings refuses consumer creation when fail says so, and counts the
// attempts. The filter's look and the listing each make one consumer.
type failingListings struct {
	jetstream.JetStream
	attempts *int
	fail     func(n int) bool
}

func (f failingListings) CreateConsumer(ctx context.Context, stream string, cfg jetstream.ConsumerConfig) (jetstream.Consumer, error) {
	*f.attempts++
	if f.fail(*f.attempts) {
		return nil, errors.New("refused")
	}
	return f.JetStream.CreateConsumer(ctx, stream, cfg)
}

// A listing that fails is tried again within seconds and not after 30, and not
// on the very next 2 s poll.
func TestFailedListingIsTriedAgainSoonButNotEveryPoll(t *testing.T) {
	parallelExpiry(t)
	r, _ := forPathRig(t)
	st, err := r.gjs.Stream(r.ctx, globalDirectorStream)
	if err != nil {
		t.Fatal(err)
	}
	cfg := st.CachedInfo().Config
	cfg.MaxAge, cfg.Duplicates = 12*time.Second, time.Second
	if _, err := r.gjs.UpdateStream(r.ctx, cfg); err != nil {
		t.Fatal(err)
	}
	publishDropped(t, r)
	attempts, failing := 0, true
	real := r.bus.global.js
	r.bus.global.js = failingListings{JetStream: real, attempts: &attempts, fail: func(n int) bool { return failing && n > 1 }}
	defer func() { r.bus.global.js = real }()

	sample(t, r)
	first := attempts
	if first != 2 {
		t.Fatalf("control: %d consumers made, want the filter's look and the failed listing", first)
	}
	time.Sleep(2 * time.Second)
	sample(t, r)
	if attempts != first {
		t.Fatalf("listed again on the next poll after a failure: %d consumers, had %d", attempts, first)
	}
	time.Sleep(6 * time.Second)
	failing = false
	sample(t, r)
	if attempts == first {
		t.Fatal("8 s after a failed listing it had not been tried again")
	}
	time.Sleep(6 * time.Second) // past the max age
	if note, ok := globalNote(t, r); ok {
		t.Fatalf("mail the FOR filter drops aged out and the seat was warned: %v", note)
	}
}

// A stream deleted and created again numbers from 1, so a position and a report
// made against the old one say nothing about it.
func TestRecreatedStreamStartsThePositionAgain(t *testing.T) {
	parallelExpiry(t)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	bus, js := caughtUpSeat(t, ctx)
	publishOwnLocal(t, ctx, js)
	time.Sleep(pastMaxAge)
	if bus.expiredUnread(ctx) == "" {
		t.Fatal("control: no report on the old stream")
	}
	otherSeatsMail(t, ctx, js)
	if note := bus.expiredUnread(ctx); note != "" {
		t.Fatalf("control: %v", note)
	}

	st, err := js.Stream(ctx, "AGENT_INBOX")
	if err != nil {
		t.Fatal(err)
	}
	cfg := st.CachedInfo().Config
	if err := js.DeleteStream(ctx, "AGENT_INBOX"); err != nil {
		t.Fatal(err)
	}
	if _, err := js.CreateStream(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	cons, err := js.CreateConsumer(ctx, "AGENT_INBOX", jetstream.ConsumerConfig{
		Durable: "after", FilterSubject: "agent.aae-orc.ops.operator.inbox", AckPolicy: jetstream.AckExplicitPolicy,
	})
	if err != nil {
		t.Fatal(err)
	}
	publishOwnLocal(t, ctx, js)
	time.Sleep(pastMaxAge)
	if bus.expiry.check(ctx, bus.js, "AGENT_INBOX", cons) == "" {
		t.Fatal("own mail aged out of the new stream and no check said so")
	}
}
