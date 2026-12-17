package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nats-io/nats.go/jetstream"
)

// The notice and the successor, against the real subjects: supervisors read their
// cluster's stream (global.c1.supervisor.inbox on GLOBAL_TO_c1) and the director's
// stream is GLOBAL_TO_DIRECTOR (global.director.inbox).

const clusterSubject = "global.c1.supervisor.inbox"

type noticeRig struct {
	ctx    context.Context
	url    string
	gjs    jetstream.JetStream
	gcfg   *globalConfig
	closed bool
}

func newNoticeRig(t *testing.T) *noticeRig {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	url := startScratchServer(t)
	nc, _ := provision(t, ctx, url)
	gjs, _ := jetstream.NewWithDomain(nc, "global")
	if _, err := gjs.CreateStream(ctx, jetstream.StreamConfig{Name: "GLOBAL_TO_c1", Subjects: []string{clusterSubject}}); err != nil {
		t.Fatal(err)
	}
	return &noticeRig{ctx: ctx, url: url, gjs: gjs, gcfg: &globalConfig{Domain: "global", Cluster: "c1", Role: roleSupervisor}}
}

// supervisor connects a supervisor seat with the filter on and the unresolved roster.
func (r *noticeRig) supervisor(t *testing.T, agentID string) *Bus {
	t.Helper()
	b, err := connect(r.ctx, r.url, Sender{AgentID: agentID, Workspace: "ws1", Team: "ops"}, r.gcfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.close)
	if _, err := b.globalReady(r.ctx); err != nil {
		t.Fatal(err)
	}
	b.global.forFilter = unresolvedSeat(agentID, "supervisor", unresolvedRows(), nil)
	return b
}

func (r *noticeRig) directorNotices(t *testing.T) []Envelope {
	t.Helper()
	st, err := r.gjs.Stream(r.ctx, globalDirectorStream)
	if err != nil {
		t.Fatal(err)
	}
	info, err := st.Info(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	var out []Envelope
	for seq := info.State.FirstSeq; seq != 0 && seq <= info.State.LastSeq; seq++ {
		m, err := st.GetMsg(r.ctx, seq)
		if err != nil {
			continue
		}
		var e Envelope
		if json.Unmarshal(m.Data, &e) == nil {
			out = append(out, e)
		}
	}
	return out
}

func drainCount(t *testing.T, r *noticeRig, b *Bus) []string {
	t.Helper()
	res, err := b.receiveBatch(r.ctx, 3*time.Second, 5)
	if err != nil {
		t.Fatal(err)
	}
	return ids(res.Items)
}

// A drop acks only on the dropping seat's own durable. A successor that starts
// after another supervisor dropped the mail still reads it, because its first
// read starts after its predecessor's ack floor and not after the other seat's.
func TestForFilterSuccessorStartingLaterStillReadsMailAnotherSupervisorDropped(t *testing.T) {
	r := newNoticeRig(t)
	pred := Sender{AgentID: "ops-supervisor-g9-0", Workspace: "ws1", Team: "ops"}
	succ := Sender{AgentID: "ops-supervisor-g10-0", Workspace: "ws1", Team: "ops"}

	// The predecessor reads one message and exits, leaving its durable.
	pubEnv(t, r.ctx, r.gjs, clusterSubject, "g0", "INFORM", "read by the predecessor")
	b0, err := connect(r.ctx, r.url, pred, r.gcfg)
	if err != nil {
		t.Fatal(err)
	}
	if res, err := b0.receiveTiered(r.ctx, 8*time.Second); err != nil || res.Env == nil || res.Env.MessageID != "g0" {
		t.Fatalf("predecessor first read %+v %v", res, err)
	}
	b0.close()

	// Another supervisor is live, with the filter on and the successor off the roster.
	b1 := r.supervisor(t, "operator-g3-0")
	if got := drainCount(t, r, b1); fmt.Sprint(got) != "[global:g0]" {
		t.Fatalf("the other supervisor's first read %v, want [global:g0]", got)
	}
	pubEnv(t, r.ctx, r.gjs, clusterSubject, "m1", "REQUEST", "FOR ops-supervisor-g9-0\nthe old seat's mail")
	if got := drainCount(t, r, b1); len(got) != 0 {
		t.Fatalf("the other supervisor was handed %v, want nothing", got)
	}

	// The successor starts later and reads it.
	t.Setenv("MARVEL_PREDECESSOR", "ws1/"+pred.AgentID)
	b2, err := connect(r.ctx, r.url, succ, r.gcfg)
	if err != nil {
		t.Fatal(err)
	}
	defer b2.close()
	if _, err := b2.globalReady(r.ctx); err != nil {
		t.Fatal(err)
	}
	b2.global.forFilter = unresolvedSeat(succ.AgentID, "supervisor", unresolvedRows(), nil)
	if got := drainCount(t, r, b2); fmt.Sprint(got) != "[global:m1]" {
		t.Errorf("the successor read %v, want [global:m1]", got)
	}
}

// Several supervisors drop the same message and the director's stream holds one
// notice: the notice id is a function of the message id, so the hub's duplicate
// check keeps one. The notice carries the message id, the FOR line and the sender,
// and never the body.
func TestForFilterOffRosterDropSendsOneNoticeToTheDirector(t *testing.T) {
	r := newNoticeRig(t)
	supers := []*Bus{r.supervisor(t, "operator-g3-0"), r.supervisor(t, "alpha-supervisor-g2-0"), r.supervisor(t, "beta-supervisor-g1-0")}
	pubEnv(t, r.ctx, r.gjs, clusterSubject, "m1", "REQUEST", "FOR ops-supervisor-g9-0\nSECRET-BODY-TEXT")
	for _, b := range supers {
		if got := drainCount(t, r, b); len(got) != 0 {
			t.Fatalf("a supervisor was handed %v, want nothing", got)
		}
	}
	notices := r.directorNotices(t)
	if len(notices) != 1 {
		t.Fatalf("the director's stream holds %d notices, want 1", len(notices))
	}
	n := notices[0]
	if n.MessageID != offRosterNoticeID("m1") || n.Recipient.Address != "global://director" {
		t.Errorf("notice id %q to %q", n.MessageID, n.Recipient.Address)
	}
	for _, want := range []string{"m1", "ops-supervisor-g9-0", "sender-m1"} {
		if !strings.Contains(n.Content.Data, want) {
			t.Errorf("the notice lacks %q: %s", want, n.Content.Data)
		}
	}
	if strings.Contains(n.Content.Data, "SECRET-BODY-TEXT") {
		t.Errorf("the notice carries the body: %s", n.Content.Data)
	}
}

// Mail the filter does not drop for an off-roster reason sends no notice: a line
// for a live other seat, and a line with no seat id.
func TestForFilterOtherDropsSendNoNotice(t *testing.T) {
	r := newNoticeRig(t)
	b := r.supervisor(t, "operator-g3-0")
	pubEnv(t, r.ctx, r.gjs, clusterSubject, "m1", "REQUEST", "FOR ops-builder-g2-0\nan ordinary body")
	pubEnv(t, r.ctx, r.gjs, clusterSubject, "m2", "REQUEST", "FOR nobody-here\nno seat id: the supervisor of record keeps it")
	if got := drainCount(t, r, b); fmt.Sprint(got) != "[global:m2]" {
		t.Fatalf("read %v, want [global:m2]", got)
	}
	if n := len(r.directorNotices(t)); n != 0 {
		t.Errorf("the director's stream holds %d notices, want 0", n)
	}
}

// With no way to reach the director's stream the notice fails, and the seat keeps
// the mail rather than let it reach no one.
func TestForFilterKeepsOffRosterMailWhenTheNoticeCannotBeSent(t *testing.T) {
	r := newNoticeRig(t)
	b := r.supervisor(t, "operator-g3-0")
	if err := r.gjs.DeleteStream(r.ctx, globalDirectorStream); err != nil {
		t.Fatal(err)
	}
	pubEnv(t, r.ctx, r.gjs, clusterSubject, "m1", "REQUEST", "FOR ops-supervisor-g9-0\nthe old seat's mail")
	if got := drainCount(t, r, b); fmt.Sprint(got) != "[global:m1]" {
		t.Errorf("read %v, want [global:m1]: a notice that was not sent leaves the mail here", got)
	}
}

// Characterization, not a rule change: a name only a stale row answers to stays a
// doubt and delivers, to a supervisor and to any other seat (director ruling
// 01M8ZPVM57). A live seat whose presence row is older than the freshness window
// reads this way, so mail for it reaches seats that are not it.
func TestForFilterStaleRowForTheNamedSeatStillDelivers(t *testing.T) {
	rows := append(unresolvedRows(), forRow("ops-busy-g1-0", "ops", "reviewer", "c1", 10*time.Minute))
	for _, c := range []struct{ id, role string }{{"operator-g3-0", "supervisor"}, {"opsr-g4-0", "research-supervisor"}} {
		f := unresolvedSeat(c.id, c.role, rows, nil)
		drop, _, doubt := f.decide(context.Background(), &Envelope{Content: Content{Data: "FOR ops-busy-g1-0\nx"}})
		if drop || !doubt {
			t.Errorf("%s: drop=%v doubt=%v for mail naming a seat whose row is stale, want false true", c.id, drop, doubt)
		}
	}
}

// The FOR line in the notice is capped by characters, not bytes, so a multi-byte
// character at the cap is never cut in half.
func TestOffRosterNoticeCapsTheForLineByCharacters(t *testing.T) {
	line := strings.Repeat("é", 250)
	n := offRosterNotice(&Envelope{MessageID: "m1", Sender: Sender{AgentID: "a", Workspace: "w"}}, line)
	if !utf8.ValidString(n.Content.Data) {
		t.Fatal("the notice holds invalid UTF-8")
	}
	if got := strings.Count(n.Content.Data, "é"); got != 200 {
		t.Errorf("the notice holds %d characters of the line, want 200", got)
	}
}

// A roster read that lacks the named live seat's row (a partial read) makes the
// seat id look off-roster: a supervisor drops the mail and the director gets a
// notice, which is spurious when the seat is alive. The named seat's own shim keeps
// the mail, because namesSelf runs before the roster is read.
func TestForFilterRosterMissingALiveSeatsRowDropsAndNotices(t *testing.T) {
	r := newNoticeRig(t)
	b := r.supervisor(t, "operator-g3-0")
	pubEnv(t, r.ctx, r.gjs, clusterSubject, "m1", "REQUEST", "FOR alpha-reviewer-g5-0\nan ordinary body")
	if got := drainCount(t, r, b); len(got) != 0 {
		t.Fatalf("the supervisor was handed %v, want nothing", got)
	}
	if n := len(r.directorNotices(t)); n != 1 {
		t.Errorf("the director's stream holds %d notices, want 1", n)
	}
	// The named seat reads it before any roster read, so an empty roster cannot hide it.
	f := unresolvedSeat("alpha-reviewer-g5-0", "reviewer", nil, fmt.Errorf("no roster"))
	if drop, _, _ := f.decide(context.Background(), &Envelope{Content: Content{Data: "FOR alpha-reviewer-g5-0\nx"}}); drop {
		t.Error("the named seat dropped its own mail")
	}
}

// An idle supervisor's cue pass alone sends the notice. The cue leaves out mail the
// filter will drop, so with only off-roster mail waiting and no successor live every
// supervisor's cue reads zero and nobody drains; the notice has to come from the
// cue's count. The mail stays waiting (nothing is acked), and a second pass sends
// no second notice.
func TestCuePassAloneSendsTheOffRosterNotice(t *testing.T) {
	r := newNoticeRig(t)
	b := r.supervisor(t, "operator-g3-0")
	g := b.global
	pubEnv(t, r.ctx, r.gjs, clusterSubject, "m1", "REQUEST", "FOR ops-supervisor-g9-0\nSECRET-BODY-TEXT")
	count := func() uint64 {
		info, err := g.cons().Info(r.ctx)
		if err != nil {
			t.Fatal(err)
		}
		return leaveOutDropped(r.ctx, tierCounts{global: info.NumPending + uint64(info.NumAckPending), g: g, ginfo: info})
	}
	if n := count(); n != 0 {
		t.Fatalf("the cue counts %d, want 0 for mail the filter drops", n)
	}
	notices := r.directorNotices(t)
	if len(notices) != 1 || !strings.Contains(notices[0].Content.Data, "ops-supervisor-g9-0") || strings.Contains(notices[0].Content.Data, "SECRET-BODY-TEXT") {
		t.Fatalf("the director's stream holds %d notices after the cue pass: %+v", len(notices), notices)
	}
	g.cueDrop = cueFilterCache{} // the next pass reads the waiting mail again
	if n := count(); n != 0 {
		t.Fatalf("the second pass counts %d, want 0", n)
	}
	if sent := g.noticeSent.Load(); sent != 1 {
		t.Errorf("this shim published %d notices for one message, want 1", sent)
	}
	// Nothing was acked: the successor, starting later, still finds the mail.
	if info, err := g.cons().Info(r.ctx); err != nil || info.NumPending+uint64(info.NumAckPending) != 1 {
		t.Errorf("the message is no longer waiting: %+v %v", info, err)
	}
}
