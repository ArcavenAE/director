package main

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

// A loss on record is told to a seat whose polls return mail, once
// (director#880).

func TestARecordedLossIsReportedByAPollThatReturnsMail(t *testing.T) {
	parallelExpiry(t)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	bus, js := caughtUpSeat(t, ctx)
	publishOwn(t, ctx, js, "a")
	time.Sleep(pastMaxAge)
	sample(t, &pipeRig{ctx: ctx, bus: bus}) // records the loss
	publishOwn(t, ctx, js, "c")
	if _, ok := pollOnce(t, ctx, bus)["expired_unread"]; !ok {
		t.Fatal("the poll returned mail and did not report the recorded loss")
	}
	if note, ok := pollOnce(t, ctx, bus)["expired_unread"]; ok {
		t.Fatalf("reported twice: %v", note)
	}
}

func TestARecordedLossIsReportedByABatchThatReturnsMail(t *testing.T) {
	parallelExpiry(t)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	bus, js := caughtUpSeat(t, ctx)
	publishOwn(t, ctx, js, "a")
	time.Sleep(pastMaxAge)
	publishOwn(t, ctx, js, "c")
	out, err := toolWait(ctx, bus, json.RawMessage(`{"timeout_seconds":1,"max":10}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := out.(map[string]any)["expired_unread"]; !ok {
		t.Fatalf("the batch returned mail and did not report the loss: %v", out)
	}
}

func TestARecordedGlobalLossIsReportedByAPollThatReturnsMail(t *testing.T) {
	parallelExpiry(t)
	r := foreignSeat(t)
	pub := func(id string) {
		pubEnv(t, r.ctx, r.gjs, r.bus.global.cfg.inboxSubject(), id, "INFORM", "plain mail")
	}
	pub("l")
	pollOnce(t, r.ctx, r.bus)
	pollOnce(t, r.ctx, r.bus)
	pub("a")
	time.Sleep(pastMaxAge)
	pub("c")
	if out := pollOnce(t, r.ctx, r.bus); out["global_expired_unread"] == nil {
		t.Fatalf("the poll returned mail and did not report the global loss: %v", out)
	}
}

// A seat with no floor of its own takes the role's.
func TestRestartWithOnlyARoleFloorReports(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	url, js := shortLocalInbox(t, ctx)
	other := lineConnect(t, ctx, url, "other", "builder", "")
	pubEnv(t, ctx, js, lineRole("builder"), "r0", "INFORM", "read by another holder")
	if e, ok := pollOnce(t, ctx, other)["message"].(*Envelope); !ok || e == nil {
		t.Fatal("control: the role message was not read")
	}
	lineExit(t, ctx, other)
	pubEnv(t, ctx, js, lineRole("builder"), "r1", "REQUEST", "never read")
	time.Sleep(pastMaxAge)
	bus := lineConnect(t, ctx, url, "seat", "builder", "")
	if bus.local.acked != 0 || bus.roleLocal.acked == 0 {
		t.Fatalf("control: own floor %d, role floor %d", bus.local.acked, bus.roleLocal.acked)
	}
	if _, ok := pollOnce(t, ctx, bus)["expired_unread"]; !ok {
		t.Fatal("role mail expired before the start and no poll said so")
	}
}
