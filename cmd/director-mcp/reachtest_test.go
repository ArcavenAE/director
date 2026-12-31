package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

const reachSender = "01BBBBBBBBBBBBBBBBBBBBBBBB"

type reachRig struct {
	ctx context.Context
	url string
	gjs jetstream.JetStream
}

func newReachRig(t *testing.T) *reachRig {
	t.Helper()
	t.Setenv("DIRECTOR_STATE", t.TempDir())
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	url := startScratchServer(t)
	nc, _ := provision(t, ctx, url)
	gjs, err := jetstream.NewWithDomain(nc, "global")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := gjs.CreateStream(ctx, jetstream.StreamConfig{Name: "GLOBAL_TO_c1", Subjects: []string{clusterSubject}}); err != nil {
		t.Fatal(err)
	}
	kv, err := gjs.KeyValue(ctx, globalPresenceBucket)
	if err != nil {
		t.Fatal(err)
	}
	sup := globalConfig{Domain: "global", Cluster: "c1", Role: roleSupervisor}
	row, _ := json.Marshal(map[string]any{"cluster": "c1", "role": roleSupervisor, "agent_id": "sup-g1",
		"instance": reachSender, "state": "live", "ts": time.Now().UTC().Format(time.RFC3339)})
	if _, err := kv.Put(ctx, sup.presenceKey(reachSender), row); err != nil {
		t.Fatal(err)
	}
	return &reachRig{ctx: ctx, url: url, gjs: gjs}
}

func (r *reachRig) seat(t *testing.T, role string) *Bus {
	t.Helper()
	b, err := connect(r.ctx, r.url, Sender{AgentID: "operator-g1", Workspace: "ws1", Team: "ops"},
		&globalConfig{Domain: "global", Cluster: "c1", Role: role})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.close)
	if _, err := b.globalReady(r.ctx); err != nil {
		t.Fatal(err)
	}
	return b
}

// send puts one message on the seat's global inbox. extra overrides envelope fields.
func (r *reachRig) send(t *testing.T, b *Bus, id, perf, instance string, extra map[string]any) {
	t.Helper()
	m := map[string]any{"schema_version": 1, "message_id": id, "performative": perf,
		"sender":    map[string]any{"agent_id": "sup-g1", "workspace": "ws1", "instance": instance},
		"recipient": map[string]any{"address": "global://director"},
		"content":   map[string]any{"type": "text", "data": "are you there"},
		"sent_at":   "2026-01-02T03:04:05Z"}
	for k, v := range extra {
		m[k] = v
	}
	body, _ := json.Marshal(m)
	if _, err := r.gjs.Publish(r.ctx, b.global.cfg.inboxSubject(), body); err != nil {
		t.Fatal(err)
	}
}

func (r *reachRig) answers(t *testing.T) []map[string]any {
	t.Helper()
	st, err := r.gjs.Stream(r.ctx, "GLOBAL_TO_c1")
	if err != nil {
		t.Fatal(err)
	}
	info, err := st.Info(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	var out []map[string]any
	for seq := info.State.FirstSeq; seq != 0 && seq <= info.State.LastSeq; seq++ {
		m, err := st.GetMsg(r.ctx, seq)
		if err != nil {
			continue
		}
		var e map[string]any
		if err := json.Unmarshal(m.Data, &e); err != nil {
			t.Fatal(err)
		}
		out = append(out, e)
	}
	return out
}

func (r *reachRig) read(t *testing.T, b *Bus) string {
	t.Helper()
	e, _, _, err := b.global.receive(r.ctx, time.Second, b.self.AgentID, b.instance)
	if err != nil {
		t.Fatal(err)
	}
	if e == nil {
		return ""
	}
	return e.MessageID
}

func tick(t *testing.T, r *reachRig, b *Bus) uint64 {
	t.Helper()
	n, err := (busCueSource{b}).count(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

var marked = map[string]any{"reach_test": true}

func TestAReachTestIsAnsweredOnTheCueTickAndNeverDelivered(t *testing.T) {
	r := newReachRig(t)
	b := r.seat(t, roleDirector)
	r.send(t, b, "t1", "REQUEST", reachSender, marked)
	if n := tick(t, r, b); n != 0 {
		t.Errorf("the tick counts %d waiting, want 0", n)
	}
	tick(t, r, b)
	got := r.answers(t)
	if len(got) != 1 {
		t.Fatalf("%d answers, want 1", len(got))
	}
	a := got[0]
	if a["automatic"] != true || a["in_reply_to"] != "t1" || a["performative"] != "INFORM" {
		t.Errorf("answer = %v, want an automatic INFORM in reply to t1", a)
	}
	text, _ := a["content"].(map[string]any)["data"].(string)
	for _, want := range []string{"FOR sup-g1\n", "not show that a director is reading", "sent_at 2026-01-02T03:04:05Z", "answered_at "} {
		if !strings.Contains(text, want) {
			t.Errorf("answer text %q lacks %q", text, want)
		}
	}
	if id := r.read(t, b); id != "" {
		t.Errorf("the director was handed %q, want nothing", id)
	}
}

func TestAWaitBeforeTheTickAnswersTheReachTest(t *testing.T) {
	r := newReachRig(t)
	b := r.seat(t, roleDirector)
	r.send(t, b, "t1", "QUERY", reachSender, marked)
	if id := r.read(t, b); id != "" {
		t.Errorf("the director was handed %q, want nothing", id)
	}
	if n := len(r.answers(t)); n != 1 {
		t.Errorf("%d answers, want 1", n)
	}
}

func TestAReachTestBehindOrdinaryMailIsAnsweredOnceAndNotCounted(t *testing.T) {
	r := newReachRig(t)
	b := r.seat(t, roleDirector)
	r.send(t, b, "m1", "REQUEST", reachSender, nil)
	r.send(t, b, "t1", "REQUEST", reachSender, marked)
	if n := tick(t, r, b); n != 1 {
		t.Errorf("the tick counts %d waiting, want 1", n)
	}
	// The same test stored a second time is answered once.
	r.send(t, b, "t1", "REQUEST", reachSender, marked)
	if n := tick(t, r, b); n != 1 {
		t.Errorf("after the second copy the tick counts %d waiting, want 1", n)
	}
	if n := len(r.answers(t)); n != 1 {
		t.Errorf("%d answers, want 1", n)
	}
	if first, second := r.read(t, b), r.read(t, b); first != "m1" || second != "" {
		t.Errorf("the director read %q then %q, want m1 then nothing", first, second)
	}
}

// A guard: it passes without the feature.
func TestAReachTestThatCannotBeAnsweredIsOrdinaryMail(t *testing.T) {
	r := newReachRig(t)
	b := r.seat(t, roleDirector)
	r.send(t, b, "t1", "REQUEST", "01CCCCCCCCCCCCCCCCCCCCCCCC", marked)
	if n := tick(t, r, b); n != 1 {
		t.Errorf("the tick counts %d waiting, want 1", n)
	}
	if id := r.read(t, b); id != "t1" {
		t.Errorf("read %q, want t1", id)
	}
}

// A guard: it passes without the feature.
func TestOnlyAMarkedRequestOrQueryToTheDirectorIsAnswered(t *testing.T) {
	r := newReachRig(t)
	b := r.seat(t, roleDirector)
	for id, c := range map[string]struct {
		perf  string
		extra map[string]any
	}{
		"unmarked":  {"REQUEST", nil},
		"inform":    {"INFORM", marked},
		"automatic": {"REQUEST", map[string]any{"reach_test": true, "automatic": true}},
	} {
		r.send(t, b, id, c.perf, reachSender, c.extra)
		tick(t, r, b)
		if got := r.read(t, b); got != id {
			t.Errorf("read %q, want %q", got, id)
		}
	}
	sup := r.seat(t, roleSupervisor)
	body, _ := json.Marshal(map[string]any{"schema_version": 1, "message_id": "s1", "performative": "REQUEST",
		"reach_test": true, "sender": map[string]any{"agent_id": "sup-g1", "instance": reachSender},
		"content": map[string]any{"type": "text", "data": "x"}})
	if _, err := r.gjs.Publish(r.ctx, clusterSubject, body); err != nil {
		t.Fatal(err)
	}
	if got := r.read(t, sup); got != "s1" {
		t.Errorf("a supervisor read %q, want s1", got)
	}
}

func TestSendMessageMarksOnlyARequestOrQuery(t *testing.T) {
	self := Sender{AgentID: "a", Workspace: "w", Team: "t"}
	e, _, err := buildSendEnvelope(self, json.RawMessage(`{"to":"global://director","performative":"QUERY","text":"x","reach_test":true}`))
	if err != nil {
		t.Fatal(err)
	}
	if body, _ := json.Marshal(e); !strings.Contains(string(body), `"reach_test":true`) {
		t.Errorf("the envelope carries no mark: %s", body)
	}
	if _, _, err := buildSendEnvelope(self, json.RawMessage(`{"to":"global://director","performative":"INFORM","text":"x","reach_test":true}`)); err == nil {
		t.Error("a marked INFORM was accepted, want a refusal")
	}
}

func TestAnAnswerThatCannotBeRecordedIsSentOnce(t *testing.T) {
	r := newReachRig(t)
	b := r.seat(t, roleDirector)
	if err := os.WriteFile(filepath.Join(os.Getenv("DIRECTOR_STATE"), "reach-answered.tsv"), nil, 0o400); err != nil {
		t.Fatal(err)
	}
	r.send(t, b, "m1", "REQUEST", reachSender, nil)
	r.send(t, b, "t1", "REQUEST", reachSender, marked)
	var n uint64
	for range 4 {
		n = tick(t, r, b)
	}
	if got := len(r.answers(t)); got != 1 {
		t.Errorf("%d answers after four ticks, want 1", got)
	}
	if n != 1 {
		t.Errorf("the tick counts %d waiting, want 1", n)
	}
}

func TestAReachTestIsTriedOnceAndThenIsOrdinaryMail(t *testing.T) {
	const late = "01CCCCCCCCCCCCCCCCCCCCCCCC"
	r := newReachRig(t)
	b := r.seat(t, roleDirector)
	r.send(t, b, "t1", "REQUEST", late, marked)
	tick(t, r, b)
	// The sender's row appears after the first try, so a second try would answer.
	kv, err := r.gjs.KeyValue(r.ctx, globalPresenceBucket)
	if err != nil {
		t.Fatal(err)
	}
	sup := globalConfig{Domain: "global", Cluster: "c1", Role: roleSupervisor}
	row, _ := json.Marshal(map[string]any{"cluster": "c1", "role": roleSupervisor, "agent_id": "sup-g2",
		"instance": late, "state": "live", "ts": time.Now().UTC().Format(time.RFC3339)})
	if _, err := kv.Put(r.ctx, sup.presenceKey(late), row); err != nil {
		t.Fatal(err)
	}
	tick(t, r, b)
	tick(t, r, b)
	if got := len(r.answers(t)); got != 0 {
		t.Errorf("%d answers, want 0: the one try had failed", got)
	}
	if id := r.read(t, b); id != "t1" {
		t.Errorf("read %q, want t1 as ordinary mail", id)
	}
}

// One message held unacked keeps the ack floor low, so the tests drained after
// it are still listed above the floor and must not be taken off a second time.
func TestOrdinaryMailRaisesTheCountPastDrainedTests(t *testing.T) {
	r := newReachRig(t)
	b := r.seat(t, roleDirector)
	r.send(t, b, "m1", "REQUEST", reachSender, nil)
	held, err := b.global.cons().FetchNoWait(1)
	if err != nil {
		t.Fatal(err)
	}
	for range held.Messages() {
	}
	r.send(t, b, "t1", "REQUEST", reachSender, marked)
	r.send(t, b, "t2", "REQUEST", reachSender, marked)
	if id := r.read(t, b); id != "" {
		t.Fatalf("read %q, want the tests answered and skipped", id)
	}
	before := tick(t, r, b)
	r.send(t, b, "m3", "REQUEST", reachSender, nil)
	if after := tick(t, r, b); before != 1 || after != 2 {
		t.Errorf("the count went %d to %d, want 1 to 2", before, after)
	}
}

// A guard: an ack and an arrival between two polls, nothing held.
func TestTheCountAfterAnAckAndAnArrivalKeepsTheNewMail(t *testing.T) {
	r := newReachRig(t)
	b := r.seat(t, roleDirector)
	r.send(t, b, "m1", "REQUEST", reachSender, nil)
	r.send(t, b, "t1", "REQUEST", reachSender, marked)
	tick(t, r, b)
	if first, second := r.read(t, b), r.read(t, b); first != "m1" || second != "" {
		t.Fatalf("read %q then %q, want m1 then nothing", first, second)
	}
	r.send(t, b, "m2", "REQUEST", reachSender, nil)
	if n := tick(t, r, b); n != 1 {
		t.Errorf("the tick counts %d waiting, want 1", n)
	}
}

func TestAReachTestMetAfterTheDeadlineIsTriedAgain(t *testing.T) {
	r := newReachRig(t)
	b := r.seat(t, roleDirector)
	r.send(t, b, "t1", "REQUEST", reachSender, marked)
	ended, cancel := context.WithCancel(r.ctx)
	cancel()
	b.global.reach.answer(ended, b.global, &Envelope{MessageID: "t1", ReachTest: true, Performative: "REQUEST",
		Sender: Sender{AgentID: "sup-g1", Instance: reachSender}})
	tick(t, r, b)
	if n := len(r.answers(t)); n != 1 {
		t.Errorf("%d answers, want 1", n)
	}
}

func TestAnsweredReachTestsAreNotReportedAsFilterDrops(t *testing.T) {
	r := newReachRig(t)
	b := r.seat(t, roleDirector)
	r.send(t, b, "t1", "REQUEST", reachSender, marked)
	r.read(t, b)
	if got := b.forFilterSummary()["dropped"]; got != int64(0) {
		t.Errorf("for_filter dropped = %v, want 0", got)
	}
}

// With the FOR filter on, a marked test for another seat must be taken off the
// count once, not as a filter drop and again as an answered test.
func TestAForeignReachTestBehindMailIsTakenOffTheCountOnce(t *testing.T) {
	t.Setenv("DIRECTOR_FOR_FILTER", "1")
	r := newReachRig(t)
	b := r.seat(t, roleDirector)
	foreign := map[string]any{"type": "text", "data": "FOR alpha-supervisor-g1-0\nping"}
	// The filter needs a live seat of that name to call the text another's.
	kv, err := r.gjs.KeyValue(r.ctx, globalPresenceBucket)
	if err != nil {
		t.Fatal(err)
	}
	other := globalConfig{Domain: "global", Cluster: "c1", Role: roleSupervisor}
	row, _ := json.Marshal(map[string]any{"cluster": "c1", "role": roleSupervisor, "agent_id": "alpha-supervisor-g1-0",
		"team": "alpha", "instance": "01DDDDDDDDDDDDDDDDDDDDDDDD", "state": "live", "ts": time.Now().UTC().Format(time.RFC3339)})
	if _, err := kv.Put(r.ctx, other.presenceKey("01DDDDDDDDDDDDDDDDDDDDDDDD"), row); err != nil {
		t.Fatal(err)
	}
	// The control: unmarked, this text is another seat's and is not counted.
	r.send(t, b, "u1", "REQUEST", reachSender, map[string]any{"content": foreign})
	if n := tick(t, r, b); n != 0 {
		t.Fatalf("control: the tick counts %d for another seat's text, want 0", n)
	}
	r.send(t, b, "m1", "REQUEST", reachSender, nil)
	r.send(t, b, "t1", "REQUEST", reachSender, map[string]any{"reach_test": true, "content": foreign})
	if n := tick(t, r, b); n != 1 {
		t.Errorf("the tick counts %d with one ordinary message waiting, want 1", n)
	}
}

// stuckKV is a presence bucket whose read never returns before its context ends,
// so an answer blocks there until the reach pass gives up.
type stuckKV struct{ jetstream.KeyValue }

func (stuckKV) Keys(ctx context.Context, _ ...jetstream.WatchOpt) ([]string, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

// cueCount is one count under the cue tick's own deadline.
func cueCount(r *reachRig, b *Bus) (uint64, error) {
	ctx, cancel := context.WithTimeout(r.ctx, 4*time.Second) // two polls of 2s
	defer cancel()
	return (busCueSource{b}).count(ctx)
}

func TestASlowAnswerDoesNotHoldBackTheCueForOtherMail(t *testing.T) {
	r := newReachRig(t)
	b := r.seat(t, roleDirector)
	b.global.kv = stuckKV{b.global.kv}
	r.send(t, b, "t1", "REQUEST", reachSender, marked)
	r.send(t, b, "m1", "REQUEST", reachSender, nil)
	if n, err := cueCount(r, b); err != nil || n != 2 {
		t.Errorf("the tick counts %d (%v), want 2 and no error", n, err)
	}
}

func TestAReachTestCutOffTwiceIsOrdinaryMail(t *testing.T) {
	r := newReachRig(t)
	b := r.seat(t, roleDirector)
	real := b.global.kv
	b.global.kv = stuckKV{real}
	r.send(t, b, "t1", "REQUEST", reachSender, marked)
	_, _ = cueCount(r, b)
	_, _ = cueCount(r, b)
	b.global.kv = real
	if n, err := cueCount(r, b); err != nil || n != 1 {
		t.Errorf("the tick counts %d (%v), want 1", n, err)
	}
	if got := len(r.answers(t)); got != 0 {
		t.Errorf("%d answers, want 0: both tries were cut off", got)
	}
	if id := r.read(t, b); id != "t1" {
		t.Errorf("read %q, want t1 as ordinary mail", id)
	}
}

// lateAck publishes and then loses the ack until the context ends.
type lateAck struct{ jetstream.JetStream }

func (l lateAck) PublishMsg(ctx context.Context, m *nats.Msg, opts ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
	if _, err := l.JetStream.PublishMsg(ctx, m, opts...); err != nil {
		return nil, err
	}
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestAnAnswerCutOffAfterItArrivedIsNotSentTwice(t *testing.T) {
	r := newReachRig(t)
	b := r.seat(t, roleDirector)
	real := b.global.js
	b.global.js = lateAck{real}
	r.send(t, b, "t1", "REQUEST", reachSender, marked)
	_, _ = cueCount(r, b)
	b.global.js = real
	_, _ = cueCount(r, b)
	if got := len(r.answers(t)); got != 1 {
		t.Errorf("%d answers, want 1", got)
	}
	if id := r.read(t, b); id != "" {
		t.Errorf("read %q, want t1 answered and skipped", id)
	}
}
