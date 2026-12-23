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
