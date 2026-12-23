package main

import (
	"context"
	"testing"
	"time"
)

// Mail that aged out between a seat's last read and its restart is reported:
// the predecessor's ack floor and the stream's first sequence both survive.
func TestLossBeforeARestartIsReportedAtTheFirstEmptyPoll(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	url, js := shortLocalInbox(t, ctx)
	old := lineConnect(t, ctx, url, "seat", "", "")
	pubEnv(t, ctx, js, lineInbox("seat"), "l1", "INFORM", "read before the restart")
	if e, ok := pollOnce(t, ctx, old)["message"].(*Envelope); !ok || e == nil {
		t.Fatal("control: the first message was not read")
	}
	lineExit(t, ctx, old)
	pubEnv(t, ctx, js, lineInbox("seat"), "a", "REQUEST", "never read")
	time.Sleep(pastMaxAge)

	bus := lineConnect(t, ctx, url, "seat", "", "")
	info, err := bus.cons().Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("new durable: delivered %d, ack floor %d, carried floor %d", info.Delivered.Stream, info.AckFloor.Stream, bus.local.acked)
	if _, ok := pollOnce(t, ctx, bus)["expired_unread"]; !ok {
		t.Fatal("mail expired before the restart and no poll said so")
	}
}

// Guard: a restart with nothing aged out stays quiet.
func TestRestartWithNothingLostStaysQuiet(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	url, js := shortLocalInbox(t, ctx)
	old := lineConnect(t, ctx, url, "seat", "", "")
	pubEnv(t, ctx, js, lineInbox("seat"), "l1", "INFORM", "read before the restart")
	if e, ok := pollOnce(t, ctx, old)["message"].(*Envelope); !ok || e == nil {
		t.Fatal("control: the first message was not read")
	}
	lineExit(t, ctx, old)
	bus := lineConnect(t, ctx, url, "seat", "", "")
	if note, ok := pollOnce(t, ctx, bus)["expired_unread"]; ok {
		t.Fatalf("a restart with nothing lost warned: %v", note)
	}
}

// The accepted false warning after a restart comes once, not on every poll.
func TestRestartFalseWarningComesOnce(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	url, js := shortLocalInbox(t, ctx)
	old := lineConnect(t, ctx, url, "seat", "", "")
	pubEnv(t, ctx, js, lineInbox("seat"), "l1", "INFORM", "read before the restart")
	if e, ok := pollOnce(t, ctx, old)["message"].(*Envelope); !ok || e == nil {
		t.Fatal("control: the first message was not read")
	}
	lineExit(t, ctx, old)
	otherSeatsMail(t, ctx, js)
	time.Sleep(pastMaxAge)
	bus := lineConnect(t, ctx, url, "seat", "", "")
	n := 0
	count := func() {
		if _, ok := pollOnce(t, ctx, bus)["expired_unread"]; ok {
			n++
		}
	}
	count()
	count()
	count()
	otherSeatsMail(t, ctx, js)
	count()
	time.Sleep(pastMaxAge)
	count()
	if n > 1 {
		t.Fatalf("warned %d times, want at most 1", n)
	}
}

// The global tier's twin of the loss before a restart.
func TestGlobalLossBeforeARestartIsReported(t *testing.T) {
	parallelExpiry(t)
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
	self := Sender{AgentID: "ops-supervisor-g9-0", Workspace: "ws1", Team: "ops"}
	old, err := connect(r.ctx, r.url, self, r.gcfg)
	if err != nil {
		t.Fatal(err)
	}
	pubEnv(t, r.ctx, r.gjs, clusterSubject, "g0", "INFORM", "read before the restart")
	if e, ok := pollOnce(t, r.ctx, old)["message"].(*Envelope); !ok || e == nil {
		t.Fatal("control: the first message was not read")
	}
	// The departed instance's global presence goes too, or its floor is not taken.
	if err := old.global.kv.Delete(r.ctx, old.global.cfg.presenceKey(old.instance)); err != nil {
		t.Fatal(err)
	}
	lineExit(t, r.ctx, old)
	pubEnv(t, r.ctx, r.gjs, clusterSubject, "a", "REQUEST", "never read")
	time.Sleep(pastMaxAge)
	bus, err := connect(r.ctx, r.url, self, r.gcfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(bus.close)
	out := pollOnce(t, r.ctx, bus)
	if bus.global == nil || bus.global.resumedFrom == 0 {
		t.Fatalf("control: the new global durable carried no floor: %v", out)
	}
	if _, ok := out["global_expired_unread"]; !ok {
		t.Fatalf("global mail expired before the restart and no poll said so: %v", out)
	}
}

// A role seat restarts from the lower of its two floors: another holder of the
// role can have read past own mail this seat never read.
func TestRestartOfARoleSeatStartsFromTheLowerFloor(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	url, js := shortLocalInbox(t, ctx)
	old := lineConnect(t, ctx, url, "seat", "builder", "")
	pubEnv(t, ctx, js, lineInbox("seat"), "l1", "INFORM", "read before the restart")
	if e, ok := pollOnce(t, ctx, old)["message"].(*Envelope); !ok || e == nil {
		t.Fatal("control: the first message was not read")
	}
	lineExit(t, ctx, old)
	pubEnv(t, ctx, js, lineInbox("seat"), "a", "REQUEST", "never read")
	pubEnv(t, ctx, js, lineRole("builder"), "r1", "INFORM", "read by another holder")
	other := lineConnect(t, ctx, url, "other", "builder", "")
	if e, ok := pollOnce(t, ctx, other)["message"].(*Envelope); !ok || e == nil || e.MessageID != "r1" {
		t.Fatal("control: the other holder did not read the role message")
	}
	lineExit(t, ctx, other)
	time.Sleep(pastMaxAge)

	bus := lineConnect(t, ctx, url, "seat", "builder", "")
	if bus.local.acked != 1 {
		t.Fatalf("control: own floor %d, want 1", bus.local.acked)
	}
	if _, ok := pollOnce(t, ctx, bus)["expired_unread"]; !ok {
		t.Fatal("own mail below the role floor expired and no poll said so")
	}
}
