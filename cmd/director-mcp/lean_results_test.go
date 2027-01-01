package main

// The lean form of wait_for_message and list_roster is the default, and
// full: true gives the whole form (aae-orc-kx0cv). Every test here drives the
// server as a client does, over a scratch broker, and compares the two forms of
// one fixed, made-up set. The sizes it logs are the figures for that set and no
// other.

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

const leanRoleAddress = "role://ops/builder"

// fixedEnvelope is a made-up message with every envelope field a real send can
// carry, so a field that should be dropped is there to be dropped.
func fixedEnvelope(id, perf, to string, size int) *Envelope {
	e := &Envelope{
		SchemaVersion:  1,
		MessageID:      id,
		CorrelationID:  "corr-" + id,
		ConversationID: "cid-" + id,
		Sender:         Sender{AgentID: "ops-supervisor-g1-1", Role: "supervisor", Workspace: "w", Instance: "01EXAMPLEINSTANCE0000000000"},
		Recipient:      Recipient{Address: to, Team: "ops"},
		Performative:   perf,
		Content:        Content{Type: "text", Data: strings.Repeat("made up words ", size/14+1)[:size]},
		SentAt:         "2026-01-02T03:04:05Z",
		ExpiresAt:      "2036-01-02T03:04:05Z",
	}
	return e
}

func publishEnvelope(t *testing.T, r *pipeRig, js jetstream.JetStream, subject string, e *Envelope) {
	t.Helper()
	b, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.Publish(r.ctx, subject, b); err != nil {
		t.Fatal(err)
	}
}

// publishFixedSet puts the same mail on both tiers of a rig: mixed sizes, a
// routine INFORM, an ask with wake, reply_by, in_reply_to and refs, a role
// recipient and a sender from another workspace.
func publishFixedSet(t *testing.T, r *pipeRig) {
	t.Helper()
	ask := fixedEnvelope("01FIXED0000000000000000002", "REQUEST", "agent://ops/operator", 800)
	ask.Wake, ask.ReplyBy, ask.InReplyTo = wakeNow, "2036-01-01T00:00:00Z", "01FIXED0000000000000000000"
	ask.Content.Refs = []string{"bd:made-up-1"}
	other := fixedEnvelope("01FIXED0000000000000000004", "INFORM", "agent://ops/operator", 200)
	other.Sender.Workspace = "elsewhere"
	for _, e := range []*Envelope{
		fixedEnvelope("01FIXED0000000000000000001", "INFORM", "agent://ops/operator", 150),
		ask,
		fixedEnvelope("01FIXED0000000000000000003", "INFORM", leanRoleAddress, 1600),
		other,
	} {
		publishEnvelope(t, r, r.js, r.inbox, e)
	}
	publishEnvelope(t, r, r.gjs, r.bus.global.cfg.inboxSubject(),
		fixedEnvelope("01FIXED0000000000000000005", "REQUEST", "global://director", 600))
}

func leanCall(t *testing.T, r *pipeRig, id int, tool string, args map[string]any) (string, map[string]any) {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	r.send(fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":%q,"arguments":%s}}`, id, tool, raw))
	text := toolText(t, r.next(20*time.Second))
	var m map[string]any
	if err := json.Unmarshal([]byte(text), &m); err != nil {
		t.Fatalf("%s did not return JSON: %v: %s", tool, err, text)
	}
	return text, m
}

// wantLeanItem is what the lean form keeps of one full item (or of a full
// single result, which carries its message the same way).
func wantLeanItem(full map[string]any, self string) map[string]any {
	msg := full["message"].(map[string]any)
	lm := map[string]any{}
	for _, k := range []string{"message_id", "in_reply_to", "performative", "wake", "reply_by", "sent_at"} {
		if v, ok := msg[k]; ok {
			lm[k] = v
		}
	}
	content := msg["content"].(map[string]any)
	lc := map[string]any{"data": content["data"]}
	if v, ok := content["refs"]; ok {
		lc["refs"] = v
	}
	lm["content"] = lc
	sender := msg["sender"].(map[string]any)
	ls := map[string]any{"agent_id": sender["agent_id"], "role": sender["role"]}
	if sender["workspace"] != self {
		ls["workspace"] = sender["workspace"]
	}
	lm["sender"] = ls
	addr := msg["recipient"].(map[string]any)["address"].(string)
	if !strings.HasPrefix(addr, "agent://") {
		lm["recipient"] = map[string]any{"address": addr}
	}
	out := map[string]any{"message": lm}
	if full["tier"] == "global" {
		out["tier"] = "global"
	}
	if full["proposed_tier"] == "act" {
		out["proposed_tier"], out["reason"] = full["proposed_tier"], full["reason"]
	}
	return out
}

func sameJSON(t *testing.T, what string, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		g, _ := json.Marshal(got)
		w, _ := json.Marshal(want)
		t.Errorf("%s:\n got %.1500s\nwant %.1500s", what, g, w)
	}
}

func bodyChars(m map[string]any) int {
	n := 0
	items, ok := m["messages"].([]any)
	if !ok {
		items = []any{m}
	}
	for _, it := range items {
		msg, _ := it.(map[string]any)["message"].(map[string]any)
		content, _ := msg["content"].(map[string]any)
		data, _ := content["data"].(string)
		n += len(data)
	}
	return n
}

func TestLeanBatchKeepsEveryKeptFieldAndIsTheDefault(t *testing.T) {
	var texts [2][]string
	var results [2][]map[string]any
	for i, full := range []bool{true, false} {
		r := newPipeRig(t, true)
		publishFixedSet(t, r)
		args := func() map[string]any {
			a := map[string]any{"max": 10, "timeout_seconds": 1}
			if full {
				a["full"] = true
			}
			return a
		}
		for call := 1; call <= 2; call++ { // one batch, then one empty wait
			text, m := leanCall(t, r, call, "wait_for_message", args())
			texts[i] = append(texts[i], text)
			results[i] = append(results[i], m)
		}
	}
	full, lean := results[0], results[1]

	fullItems := full[0]["messages"].([]any)
	if len(fullItems) != 5 {
		t.Fatalf("the full batch has %d messages, want 5: %s", len(fullItems), texts[0][0])
	}
	var want []any
	for _, it := range fullItems {
		want = append(want, wantLeanItem(it.(map[string]any), "w"))
	}
	sameJSON(t, "lean batch messages keep the kept fields and drop the rest", lean[0]["messages"], want)
	sameJSON(t, "order on the first result", lean[0]["order"], full[0]["order"])
	sameJSON(t, "polled", lean[0]["polled"], full[0]["polled"])
	for _, k := range []string{"count", "remaining"} {
		if v, ok := lean[0][k]; ok {
			t.Errorf("lean batch carries %s = %v, which says nothing here", k, v)
		}
	}
	for _, k := range []string{"count", "order"} {
		if v, ok := lean[1][k]; ok {
			t.Errorf("lean empty wait carries %s = %v", k, v)
		}
	}
	sameJSON(t, "empty wait polled", lean[1]["polled"], full[1]["polled"])
	sameJSON(t, "empty wait note", lean[1]["note"], full[1]["note"])

	body := bodyChars(full[0])
	fullShare := 100 * float64(body) / float64(len(texts[0][0]))
	leanShare := 100 * float64(bodyChars(lean[0])) / float64(len(texts[1][0]))
	t.Logf("batch of 5: body %d chars; full result %d chars (body share %.1f%%); lean result %d chars (body share %.1f%%)",
		body, len(texts[0][0]), fullShare, len(texts[1][0]), leanShare)
	t.Logf("empty wait: full %d chars, lean %d chars", len(texts[0][1]), len(texts[1][1]))
	if leanShare-fullShare < 15 {
		t.Errorf("body share rose by %.1f points, want at least 15", leanShare-fullShare)
	}
}

func TestLeanSingleWaitAndPushNote(t *testing.T) {
	var results [2]map[string]any
	for i, full := range []bool{true, false} {
		r := newPipeRig(t, false)
		c := newCueRig(t)
		c.started()
		c.c.ack("nonce1")
		r.s.cue = c.c
		publishEnvelope(t, r, r.js, r.inbox, fixedEnvelope("01FIXED0000000000000000009", "REQUEST", "agent://ops/operator", 200))
		args := map[string]any{}
		if full {
			args["full"] = true
		}
		_, results[i] = leanCall(t, r, 1, "wait_for_message", args)
	}
	full, lean := results[0], results[1]
	if full["push"] != pushOnlyNote {
		t.Fatalf("the rig's wait was not push-only: %v", full)
	}
	sameJSON(t, "push is word for word", lean["push"], full["push"])
	sameJSON(t, "lean single message", lean["message"], wantLeanItem(full, "w")["message"])
	if v, ok := lean["tier"]; ok {
		t.Errorf("lean local single result carries tier = %v", v)
	}
	sameJSON(t, "polled", lean["polled"], full["polled"])
}

func TestLeanRosterIsAQuarterAndNeverShowsAStaleRowAsLive(t *testing.T) {
	r := newPipeRig(t, false)
	publishLocal(t, r, 3)
	if err := r.bus.writePresence(r.ctx, "idle"); err != nil {
		t.Fatal(err)
	}
	quiet, err := connect(r.ctx, r.bus.nc.ConnectedUrl(), Sender{AgentID: "ops-builder-g1-1", Role: "builder", Workspace: "w", Team: "ops"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(quiet.close)
	if err := quiet.writePresence(r.ctx, "busy"); err != nil {
		t.Fatal(err)
	}
	put := func(id string, age time.Duration) {
		putPresence(t, r.ctx, r.bus, "presence.ops."+id+".01EXAMPLE"+id, map[string]any{
			"agent_id": id, "team": "ops", "workspace": "w", "role": "reviewer", "instance": "01EXAMPLE" + id,
			"pid": 4242, "state": "idle", "ts": time.Now().Add(-age).UTC().Format(time.RFC3339), "rev": "000000000000",
		})
	}
	put("ops-reviewer-g1-1", 0)         // live row, no durable
	put("ops-reviewer-g1-2", time.Hour) // stale row

	fullText, full := leanCall(t, r, 1, "list_roster", map[string]any{"full": true})
	leanText, lean := leanCall(t, r, 2, "list_roster", map[string]any{})
	if n := len(full["present"].([]any)); n != 4 {
		t.Fatalf("the full roster has %d rows, want 4: %s", n, fullText)
	}
	rows := map[string]string{}
	list, _ := lean["present"].([]any)
	for _, v := range list {
		line, ok := v.(string)
		if !ok {
			t.Fatalf("a lean roster row is not one line: %v", v)
		}
		addr, rest, _ := strings.Cut(line, " ")
		rows[addr] = rest
	}
	for addr, want := range map[string]string{
		"agent://ops/operator":          "operator idle unread",
		"agent://ops/ops-builder-g1-1":  "builder busy",
		"agent://ops/ops-reviewer-g1-1": "reviewer idle no-durable",
		"agent://ops/ops-reviewer-g1-2": "reviewer stale no-durable",
	} {
		if rows[addr] != want {
			t.Errorf("row %s = %q, want %q", addr, rows[addr], want)
		}
	}
	t.Logf("roster of 4: full %d chars, lean %d chars (%.1f%% of full)", len(fullText), len(leanText), 100*float64(len(leanText))/float64(len(fullText)))
	if 4*len(leanText) > len(fullText) {
		t.Errorf("the lean roster is %d chars, over a quarter of the full %d", len(leanText), len(fullText))
	}
}
