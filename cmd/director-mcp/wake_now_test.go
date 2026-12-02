package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// The optional envelope field wake: now (aae-orc-admvc; party record
// _bmad-output/party-mode/4ptdd-director-cue-2026-11-12/final.md, T2). A sender
// sets it to raise a message to act. It never lowers one, no other value is
// accepted, and a body that starts with GATE and carries no wake field draws a
// warning in the send result.

var wakeSelf = Sender{AgentID: "sup", Team: "t", Workspace: "w"}

func wakeSend(t *testing.T, args map[string]any) (*Envelope, error) {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	e, _, err := buildSendEnvelope(wakeSelf, raw)
	return e, err
}

func TestWakeNowRoundTrips(t *testing.T) {
	e, err := wakeSend(t, map[string]any{"to": "agent://t/a", "performative": "INFORM", "text": "order", "wake": "now"})
	if err != nil {
		t.Fatalf("send_message with wake now was refused: %v", err)
	}
	b, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	var wire map[string]any
	if err := json.Unmarshal(b, &wire); err != nil {
		t.Fatal(err)
	}
	if wire["wake"] != "now" {
		t.Errorf("envelope on the wire has wake = %v, want now: %s", wire["wake"], b)
	}
	var back Envelope
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if err := back.validate(); err != nil {
		t.Errorf("the envelope read back does not validate: %v", err)
	}
	plain, err := wakeSend(t, map[string]any{"to": "agent://t/a", "performative": "INFORM", "text": "status"})
	if err != nil {
		t.Fatal(err)
	}
	pb, _ := json.Marshal(plain)
	var pwire map[string]any
	_ = json.Unmarshal(pb, &pwire)
	if _, ok := pwire["wake"]; ok {
		t.Errorf("an envelope sent without wake carries a wake key: %s", pb)
	}
	again, _ := json.Marshal(&back)
	var wire2 map[string]any
	_ = json.Unmarshal(again, &wire2)
	if wire2["wake"] != "now" {
		t.Errorf("after one decode and encode wake = %v, want now: %s", wire2["wake"], again)
	}
}

func TestWakeValuesOtherThanNowAreRejected(t *testing.T) {
	for _, v := range []string{"later", "NOW", "Now", "never", "routine", "act", " now", "now "} {
		_, err := wakeSend(t, map[string]any{"to": "agent://t/a", "performative": "INFORM", "text": "x", "wake": v})
		if err == nil {
			t.Errorf("send_message accepted wake %q", v)
			continue
		}
		if !strings.Contains(err.Error(), "wake") {
			t.Errorf("the refusal of wake %q does not name the field: %v", v, err)
		}
	}
	// An explicit empty wake reads as absent: it is accepted and puts no key on the wire.
	if e, err := wakeSend(t, map[string]any{"to": "agent://t/a", "performative": "INFORM", "text": "x", "wake": ""}); err != nil {
		t.Errorf("an explicit empty wake was refused: %v", err)
	} else if b, _ := json.Marshal(e); strings.Contains(string(b), `"wake"`) {
		t.Errorf("an explicit empty wake reached the wire: %s", b)
	}
	for _, v := range []string{"later", "NOW"} {
		raw := `{"schema_version":1,"message_id":"01X","performative":"INFORM","recipient":{"address":"agent://t/a"},"content":{"type":"text","data":"x"},"wake":"` + v + `"}`
		var e Envelope
		if err := json.Unmarshal([]byte(raw), &e); err != nil {
			t.Fatal(err)
		}
		if err := e.validate(); err == nil {
			t.Errorf("an envelope with wake %q validates", v)
		}
	}
}

func wakeWire(t *testing.T, perf, body, wake, replyBy string) []byte {
	t.Helper()
	m := map[string]any{
		"schema_version": 1, "message_id": "01TESTMSG", "performative": perf,
		"recipient": map[string]any{"address": "agent://cue/x"},
		"content":   map[string]any{"type": "text", "data": body},
	}
	if wake != "" {
		m["wake"] = wake
	}
	if replyBy != "" {
		m["reply_by"] = replyBy
	}
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestWakeNowRaisesARoutineMessageToAct(t *testing.T) {
	for _, perf := range []string{"INFORM", "AGREE", "ACCEPT-PROPOSAL", "REJECT-PROPOSAL"} {
		if got := newClassifier().classify("local", 1, wakeWire(t, perf, "status: working", "", ""), classifyNow); got != classRoutine {
			t.Fatalf("control: a %s with no wake is %s, want routine", perf, got)
		}
		if got := newClassifier().classify("local", 1, wakeWire(t, perf, "status: working", "now", ""), classifyNow); got != classAct {
			t.Errorf("a %s with wake now is %s, want act", perf, got)
		}
		// The reason the receiving seat reads is the wake, not an ask that does not exist.
		if got, why := newClassifier().classifyWhy("local", 1, wakeWire(t, perf, "status: working", "now", ""), classifyNow); got != classAct || why != "wake now" {
			t.Errorf("a %s with wake now and no open ask is %s with reason %q, want act with reason \"wake now\"", perf, got, why)
		}
	}
}

func TestWakeNeverLowersAMessage(t *testing.T) {
	future := classifyNow.Add(time.Hour).Format(time.RFC3339)
	past := classifyNow.Add(-time.Minute).Format(time.RFC3339)
	cases := []struct {
		name                      string
		perf, body, wake, replyBy string
		want                      msgClass
	}{
		{"REQUEST with wake now", "REQUEST", "do it", "now", "", classAct},
		{"CANCEL with wake now", "CANCEL", "stop", "now", "", classAct},
		{"body GATE line with wake now", "INFORM", "GATE a/b#1 @abc draft", "now", "", classAct},
		{"passed reply_by with wake now", "INFORM", "fyi", "now", past, classAct},
		{"REQUEST with a wake value that is not now stays act", "REQUEST", "do it", "later", "", classAct},
		{"CANCEL with a wake value that is not now stays act", "CANCEL", "stop", "never", "", classAct},
		{"body GATE line with a wake value that is not now stays act", "INFORM", "GATE a/b#1 @abc draft", "later", "", classAct},
		{"plain INFORM with a wake value that is not now stays routine", "INFORM", "status", "later", "", classRoutine},
		{"plain INFORM with a future reply_by and no wake is routine", "INFORM", "status", "", future, classRoutine},
		{"plain INFORM with a future reply_by and wake now is act", "INFORM", "status", "now", future, classAct},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := newClassifier().classify("local", 1, wakeWire(t, c.perf, c.body, c.wake, c.replyBy), classifyNow)
			if got != c.want {
				t.Errorf("class = %s, want %s", got, c.want)
			}
		})
	}
}

func TestSendToolListsTheWakeArgument(t *testing.T) {
	for _, tool := range toolCatalog(nil, false) {
		if tool.Name != "send_message" {
			continue
		}
		props, _ := tool.InputSchema["properties"].(map[string]any)
		if _, ok := props["wake"]; !ok {
			t.Errorf("send_message lists no wake argument: %v", props)
		}
		return
	}
	t.Fatal("no send_message tool")
}

func TestSendWarnsOnAGateBodyThatCarriesNoWake(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	url := startScratchServer(t)
	_, _ = provision(t, ctx, url)
	sender := liveSeatNoCleanup(t, ctx, url, Sender{AgentID: "sup", Workspace: "w", Team: "t"})
	liveSeatNoCleanup(t, ctx, url, Sender{AgentID: "a", Workspace: "w", Team: "t"})

	send := func(args map[string]any) map[string]any {
		t.Helper()
		raw, _ := json.Marshal(args)
		res, err := toolSend(ctx, sender, raw)
		if err != nil {
			t.Fatalf("send %v: %v", args, err)
		}
		return res.(map[string]any)
	}
	base := func(text string, wake string) map[string]any {
		m := map[string]any{"to": "agent://t/a", "performative": "INFORM", "text": text}
		if wake != "" {
			m["wake"] = wake
		}
		return m
	}

	out := send(base("GATE ArcavenAE/director#9 @abc draft", ""))
	if out["status"] != "accepted for delivery" {
		t.Errorf("a GATE body without wake was not sent: %v", out["status"])
	}
	w, _ := out["wake_warning"].(string)
	if !strings.Contains(w, "wake") {
		t.Errorf("wake_warning = %q, want a warning that names wake", w)
	}

	if out := send(base("GATE ArcavenAE/director#9 @abc draft", "now")); out["wake_warning"] != nil {
		t.Errorf("a GATE body that carries wake now still warns: %v", out["wake_warning"])
	}
	if out := send(base("status: working", "")); out["wake_warning"] != nil {
		t.Errorf("a plain body warns: %v", out["wake_warning"])
	}
	// The warning follows the GATE branch of gateLine (look.go), on the first
	// non-empty line: a leading space still warns; Pre-GATE, WORD and GATEWAY do not.
	for body, want := range map[string]bool{
		"  GATE x":               true,
		"\n\nGATE x":             true,
		"GATE":                   true,
		"GATEWAY x":              false,
		"Pre-GATE v2 x":          false,
		"WORD x":                 false,
		"done; the GATE follows": false,
		"done.\nGATE x":          false,
	} {
		out := send(base(body, ""))
		if got := out["wake_warning"] != nil; got != want {
			t.Errorf("body %q: warns = %v, want %v", body, got, want)
		}
	}
}
