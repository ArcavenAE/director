package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nats-io/nats.go"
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

// One notice per message that has no live reader. A live reader is a fresh row whose
// seat keeps the message by the lineage rule; a stale row, or no row, is no reader.
func TestForFilterNoticeOnlyForMailWithNoLiveReader(t *testing.T) {
	base := unresolvedRows()
	cases := []struct {
		name   string
		extra  []map[string]any
		line   string
		notice bool
	}{
		{"successor live: no notice", []map[string]any{forRow("ops-supervisor-g10-0", "ops", "supervisor", "c1", time.Second)}, "FOR ops-supervisor-g9-0", false},
		{"bare generation with replica 0 live: no notice", []map[string]any{forRow("ops-supervisor-g78-0", "ops", "supervisor", "c1", time.Second)}, "FOR ops-supervisor-g78", false},
		{"lineage row stale: notice", []map[string]any{forRow("ops-supervisor-g10-0", "ops", "supervisor", "c1", 10*time.Minute)}, "FOR ops-supervisor-g9-0", true},
		{"no lineage row: notice", nil, "FOR ops-supervisor-g9-0", true},
		{"a parallel replica live is no reader: notice", []map[string]any{forRow("ops-supervisor-g10-1", "ops", "supervisor", "c1", time.Second)}, "FOR ops-supervisor-g9-0", true},
		{"one name read and one not: notice", []map[string]any{forRow("ops-supervisor-g10-0", "ops", "supervisor", "c1", time.Second)}, "FOR ops-supervisor-g9-0 and gamma-planner-g4-0", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := unresolvedSeat("operator-g3-0", "supervisor", append(append([]map[string]any{}, base...), c.extra...), nil)
			roster := func(context.Context) ([]map[string]any, error) { return f.roster(context.Background()) }
			drop, _, _, off := f.decideOff(context.Background(), &Envelope{Content: Content{Data: c.line + "\nx"}}, roster)
			if !drop {
				t.Fatalf("the mail was kept by an unrelated supervisor")
			}
			if off != c.notice {
				t.Errorf("notice = %v, want %v", off, c.notice)
			}
		})
	}
}

// A seat that stands in for a team keeps a seat id of that team's seats in its own
// role, with no roster row at all (the stand-in rule of standsin.go, which the
// off-roster drop must not undo).
func TestForFilterStandInKeepsAnOffRosterSeatIDOfTheStoodInTeam(t *testing.T) {
	f := standInFilter("cue", nil)
	// Any replica index of the stood-in team's seat id is the stand-in's to read: the
	// live-row rule has no replica condition, so this rule has none either.
	for _, line := range []string{"FOR cue-supervisor-g9-0", "FOR cue-supervisor-g9", "FOR cue-supervisor-g9-1", "FOR cue-supervisor-g9-7"} {
		if forDrop(t, f, line) {
			t.Errorf("%q was dropped by the stand-in", line)
		}
	}
	for _, line := range []string{"FOR cue-builder-g9-0", "FOR other-supervisor-g9-0"} {
		if !forDrop(t, f, line) {
			t.Errorf("%q was kept by the stand-in", line)
		}
	}
}

// The ids a shim has sent a notice for are bounded: past the limit the oldest goes,
// which costs one repeat notice with the same id and bytes, never a missed one.
func TestNoticeMemoIsBounded(t *testing.T) {
	m := noticeMemo{max: 3}
	for _, id := range []string{"a", "b", "c", "d"} {
		m.add(id)
	}
	if m.has("a") || !m.has("b") || !m.has("d") || len(m.seen) != 3 || len(m.order) != 3 {
		t.Errorf("memo holds %v (order %v), want b c d", m.seen, m.order)
	}
	m.add("d")
	if len(m.order) != 3 {
		t.Errorf("a repeated id grew the memo: %v", m.order)
	}
}

// stallJS is a JetStream whose publish never acknowledges: it returns only when its
// context ends, as a bus that is too slow to answer does.
type stallJS struct {
	jetstream.JetStream
	calls atomic.Int32
}

func (s *stallJS) PublishMsg(ctx context.Context, _ *nats.Msg, _ ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
	if ctx.Err() == nil {
		s.calls.Add(1) // counts the publishes that had time left and so had to wait
	}
	<-ctx.Done()
	return nil, ctx.Err()
}

// The cue's poll reads under 500 ms. Its count sends the notice under noticeCueBudget:
// with a publish that never acknowledges, the count returns inside that budget (well
// under the 500 ms read context that would cap a longer one) and leaves the message
// counted as waiting, so the poll is neither held nor loses the cue.
func TestCueNoticeDoesNotHoldThePoll(t *testing.T) {
	r := newNoticeRig(t)
	b := r.supervisor(t, "operator-g3-0")
	g := b.global
	stall := &stallJS{JetStream: g.js}
	g.js = stall
	pubEnv(t, r.ctx, r.gjs, clusterSubject, "m2", "REQUEST", "FOR ops-supervisor-g9-0\nx")
	info, err := g.cons().Info(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	n := leaveOutDropped(r.ctx, tierCounts{global: 1, g: g, ginfo: info})
	took := time.Since(start)
	if n != 1 {
		t.Errorf("the cue counts %d, want 1: a notice not sent leaves the message counted", n)
	}
	if stall.calls.Load() != 1 {
		t.Errorf("%d publishes, want 1", stall.calls.Load())
	}
	// noticeCueBudget is 150 ms, the read context 500 ms: a count that took the drain's
	// budget, or none, would end at the 500 ms context or run long.
	if took > 400*time.Millisecond {
		t.Errorf("the count took %v with a stalled publish, want about 150 ms (noticeCueBudget)", took)
	}
}

// A list that hides off-roster mail sends its notices under one deadline. On a bus
// that is slow to acknowledge, thirty off-roster messages cost the list one budget,
// not thirty, and the messages whose notice was not sent stay in the list.
func TestListNoticesShareOneDeadlineOnASlowBus(t *testing.T) {
	r := newNoticeRig(t)
	b := r.supervisor(t, "operator-g3-0")
	g := b.global
	stall := &stallJS{JetStream: g.js}
	g.js = stall
	var items []summaryItem
	for i := 0; i < 30; i++ {
		e := testEnv(fmt.Sprintf("m%d", i), "sender-m", "REQUEST", "FOR ops-supervisor-g9-0\nx")
		items = append(items, summaryItem{Tier: "global", Seq: uint64(i + 1), Env: e})
	}
	start := time.Now()
	kept, left := g.leaveOutForeign(r.ctx, items)
	took := time.Since(start)
	if len(kept) != 30 || left != 0 {
		t.Errorf("kept %d, left out %d, want 30 and 0: mail whose notice was not sent stays listed", len(kept), left)
	}
	if took > 400*time.Millisecond {
		t.Errorf("the list took %v for 30 messages, want about one budget (150 ms)", took)
	}
	if stall.calls.Load() != 1 {
		t.Errorf("%d publishes waited, want 1 (the one deadline ends the rest at once)", stall.calls.Load())
	}
}

// A list that hides off-roster mail (inbox_summary and the class-aware cue) sends the
// notice too, so no path that leaves the mail out leaves the director untold.
func TestListThatHidesOffRosterMailSendsTheNotice(t *testing.T) {
	r := newNoticeRig(t)
	b := r.supervisor(t, "operator-g3-0")
	g := b.global
	e := testEnv("m1", "sender-m1", "REQUEST", "FOR ops-supervisor-g9-0\nx")
	kept, left := g.leaveOutForeign(r.ctx, []summaryItem{{Tier: "global", Seq: 1, Env: e}})
	if len(kept) != 0 || left != 1 {
		t.Fatalf("kept %d, left out %d, want 0 and 1", len(kept), left)
	}
	if n := len(r.directorNotices(t)); n != 1 {
		t.Errorf("the director's stream holds %d notices, want 1", n)
	}
}
