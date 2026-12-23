package main

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

// The inbox stream holds every seat's mail, and a filtered durable's delivered
// position only moves when the seat gets mail of its own. A seat that is caught
// up and simply has none must not be told mail expired unread once other seats'
// traffic ages out past that position (director#875 item 4).

// caughtUpSeat is a seat on a stream with a short max age that has read its one
// message, at stream sequence 1.
func caughtUpSeat(t *testing.T, ctx context.Context) (*Bus, jetstream.JetStream) {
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
	self := Sender{AgentID: "operator", Workspace: "aae-orc", Team: "ops"}
	bus, err := connect(ctx, url, self, &globalConfig{Domain: "global", Cluster: "c1", Role: roleDirector})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(bus.close)
	pubEnv(t, ctx, js, "agent.aae-orc.ops.operator.inbox", "l1", "INFORM", "mine, and read")
	if _, err := toolWait(ctx, bus, json.RawMessage(`{"timeout_seconds":2}`)); err != nil {
		t.Fatal(err)
	}
	return bus, js
}

func otherSeatsMail(t *testing.T, ctx context.Context, js jetstream.JetStream) {
	t.Helper()
	for _, id := range []string{"x1", "x2", "x3"} {
		pubEnv(t, ctx, js, "agent.aae-orc.ops.someone-else.inbox", id, "INFORM", "someone else's mail")
	}
}

const pastMaxAge = 6 * time.Second // the streams here have a 4 s max age

func TestEmptyPollStaysQuietWhenACaughtUpSeatsNeighboursMailAgesOut(t *testing.T) {
	parallelExpiry(t)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	bus, js := caughtUpSeat(t, ctx)

	// The seat polls while the other seats' mail is in the stream, finds
	// nothing of its own, and so is caught up past that mail.
	otherSeatsMail(t, ctx, js)
	out := waitOut(t, ctx, bus)
	if out["message"] != (*Envelope)(nil) {
		t.Fatalf("the control poll returned mail: %v", out)
	}
	time.Sleep(pastMaxAge)

	out = waitOut(t, ctx, bus)
	if note, ok := out["expired_unread"]; ok {
		t.Fatalf("a caught-up seat that lost nothing was told mail expired unread: %v", note)
	}

	// The warning still fires for mail that did age out unread.
	pubEnv(t, ctx, js, "agent.aae-orc.ops.operator.inbox", "l2", "REQUEST", "mine, never read")
	time.Sleep(pastMaxAge)
	out = waitOut(t, ctx, bus)
	if _, ok := out["expired_unread"]; !ok {
		t.Fatalf("mail for this seat aged out unread and the poll did not say so: %v", out)
	}
}

// A seat woken by the cue may make no empty poll for days: it drains mail when
// there is some. The inbox sample the cue watcher takes is what shows it is
// caught up.
func TestInboxSampleShowsASeatCaughtUpWithoutAnEmptyPoll(t *testing.T) {
	parallelExpiry(t)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	bus, js := caughtUpSeat(t, ctx)

	otherSeatsMail(t, ctx, js)
	c, err := bus.pendingTiers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if c.local != 0 {
		t.Fatalf("control: the seat has %d waiting, want 0", c.local)
	}
	time.Sleep(pastMaxAge)

	out := waitOut(t, ctx, bus)
	if note, ok := out["expired_unread"]; ok {
		t.Fatalf("a seat sampled as caught up was told mail expired unread: %v", note)
	}
}

// A sample taken while the seat's own mail waits does not show it caught up: if
// that mail then ages out unread, the poll must still say so.
func TestInboxSampleWithOwnMailWaitingStillWarnsWhenItAgesOut(t *testing.T) {
	parallelExpiry(t)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	bus, js := caughtUpSeat(t, ctx)

	pubEnv(t, ctx, js, "agent.aae-orc.ops.operator.inbox", "l2", "REQUEST", "mine, never read")
	c, err := bus.pendingTiers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if c.local != 1 {
		t.Fatalf("control: the seat has %d waiting, want 1", c.local)
	}
	time.Sleep(pastMaxAge)

	out := waitOut(t, ctx, bus)
	if _, ok := out["expired_unread"]; !ok {
		t.Fatalf("mail for this seat aged out unread and the poll did not say so: %v", out)
	}
}

// The hub stream also carries subjects the seat's durable does not filter, so
// the global tier has the same false warning.
func TestEmptyGlobalPollStaysQuietWhenACaughtUpSeatsNeighboursMailAgesOut(t *testing.T) {
	parallelExpiry(t)
	shortFloorList(t)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	admin, seat := startScratchServerWithSeat(t)
	nc, _ := provision(t, ctx, admin)
	gjs, _ := jetstream.NewWithDomain(nc, "global")
	st, err := gjs.Stream(ctx, globalDirectorStream)
	if err != nil {
		t.Fatal(err)
	}
	cfg := st.CachedInfo().Config
	cfg.MaxAge, cfg.Duplicates = 4*time.Second, time.Second
	if _, err := gjs.UpdateStream(ctx, cfg); err != nil {
		t.Fatal(err)
	}

	pubEnv(t, ctx, gjs, "global.director.inbox", "g1", "INFORM", "mine, and read")
	bus, err := connect(ctx, seat, resumeSelf, &globalConfig{Domain: "global", Cluster: "c1", Role: roleDirector})
	if err != nil {
		t.Fatal(err)
	}
	defer bus.close()
	if r, err := bus.receiveTiered(ctx, 8*time.Second); err != nil || r.Env == nil || r.Env.MessageID != "g1" {
		t.Fatalf("first read %+v %v", r, err)
	}

	for _, id := range []string{"x1", "x2", "x3"} {
		pubEnv(t, ctx, gjs, "global.director.other", id, "INFORM", "not for this durable")
	}
	out := globalWaitOut(t, ctx, bus, `{"timeout_seconds":1}`)
	if out["message"] != (*Envelope)(nil) {
		t.Fatalf("the control poll returned mail: %v", out)
	}
	time.Sleep(pastMaxAge)

	out = globalWaitOut(t, ctx, bus, `{"timeout_seconds":1}`)
	if note, ok := out["global_expired_unread"]; ok {
		t.Fatalf("a caught-up seat that lost nothing was told global mail expired unread: %v", note)
	}
}

// caughtUpGlobalSeat is a director seat on a hub stream with a short max age
// that has read its one global message.
func caughtUpGlobalSeat(t *testing.T, ctx context.Context) (*Bus, jetstream.JetStream) {
	t.Helper()
	shortFloorList(t)
	admin, seat := startScratchServerWithSeat(t)
	nc, _ := provision(t, ctx, admin)
	gjs, _ := jetstream.NewWithDomain(nc, "global")
	st, err := gjs.Stream(ctx, globalDirectorStream)
	if err != nil {
		t.Fatal(err)
	}
	cfg := st.CachedInfo().Config
	cfg.MaxAge, cfg.Duplicates = 4*time.Second, time.Second
	if _, err := gjs.UpdateStream(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	pubEnv(t, ctx, gjs, "global.director.inbox", "g1", "INFORM", "mine, and read")
	bus, err := connect(ctx, seat, resumeSelf, &globalConfig{Domain: "global", Cluster: "c1", Role: roleDirector})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(bus.close)
	if r, err := bus.receiveTiered(ctx, 8*time.Second); err != nil || r.Env == nil || r.Env.MessageID != "g1" {
		t.Fatalf("first read %+v %v", r, err)
	}
	return bus, gjs
}

func TestGlobalSampleWithOwnMailWaitingStillWarnsWhenItAgesOut(t *testing.T) {
	parallelExpiry(t)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	bus, gjs := caughtUpGlobalSeat(t, ctx)

	pubEnv(t, ctx, gjs, "global.director.inbox", "g2", "REQUEST", "mine, never read")
	c, err := bus.pendingTiers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if c.global != 1 {
		t.Fatalf("control: %d waiting on the global tier, want 1", c.global)
	}
	time.Sleep(pastMaxAge)

	out := globalWaitOut(t, ctx, bus, `{"timeout_seconds":1}`)
	if _, ok := out["global_expired_unread"]; !ok {
		t.Fatalf("global mail for this seat aged out unread and the poll did not say so: %v", out)
	}
}

func TestGlobalInboxSampleShowsASeatCaughtUpWithoutAnEmptyPoll(t *testing.T) {
	parallelExpiry(t)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	bus, gjs := caughtUpGlobalSeat(t, ctx)

	for _, id := range []string{"x1", "x2", "x3"} {
		pubEnv(t, ctx, gjs, "global.director.other", id, "INFORM", "not for this durable")
	}
	c, err := bus.pendingTiers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if c.global != 0 || c.g == nil {
		t.Fatalf("control: global %d attached %v, want 0 and attached", c.global, c.g != nil)
	}
	time.Sleep(pastMaxAge)

	out := globalWaitOut(t, ctx, bus, `{"timeout_seconds":1}`)
	if note, ok := out["global_expired_unread"]; ok {
		t.Fatalf("a seat sampled as caught up was told global mail expired unread: %v", note)
	}
}
