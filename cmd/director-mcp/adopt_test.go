package main

// Mail to a seat or its role is not lost when the seat is replaced with no
// predecessor link, or when a seat ends before it reads what it inherited.
// Scratch nats-server; seat ids have marvel's <team>-<role>-g<gen>-<n> form.

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

type adoptRig struct {
	t   *testing.T
	ctx context.Context
	url string
	js  jetstream.JetStream
}

func newAdoptRig(t *testing.T) *adoptRig {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	t.Cleanup(cancel)
	url := startScratchServer(t)
	_, js := provision(t, ctx, url)
	return &adoptRig{t: t, ctx: ctx, url: url, js: js}
}

// seat connects one session and runs its heartbeat. start is DIRECTOR_START,
// which marvel sets to head on a seat it names no predecessor for.
func (r *adoptRig) seat(id, role, pred, start string) (*Bus, func()) {
	r.t.Helper()
	r.t.Setenv("DIRECTOR_START", start)
	b := lineConnect(r.t, r.ctx, r.url, id, role, pred)
	// lineConnect discards the start notes; the start lines stay.
	stop := runHeartbeat(r.t, r.ctx, b, 40*time.Millisecond)
	return b, stop
}

func (r *adoptRig) exit(b *Bus, stop func()) {
	r.t.Helper()
	stop()
	lineExit(r.t, r.ctx, b)
}

func (r *adoptRig) send(subject, prefix string, from, to int) {
	r.t.Helper()
	publishN(r.t, r.ctx, r.js, subject, prefix, from, to)
}

// collect reads for long enough that a takeover (three empty presence reads at
// 40 ms) has happened and drained.
func (r *adoptRig) collect(b *Bus) []string {
	r.t.Helper()
	var out []string
	end := time.Now().Add(2 * time.Second)
	for time.Now().Before(end) {
		res, err := b.receiveBatch(r.ctx, 200*time.Millisecond, 50)
		if err != nil {
			r.t.Fatal(err)
		}
		for _, it := range res.Items {
			out = append(out, it.Env.MessageID)
		}
	}
	sort.Strings(out)
	return out
}

func seq(prefix string, from, to int) []string {
	var out []string
	for i := from; i <= to; i++ {
		out = append(out, prefix+strconv.Itoa(i))
	}
	sort.Strings(out)
	return out
}

func wantIDs(t *testing.T, who string, got, want []string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s read %v, want %v", who, got, want)
	}
}

const (
	adoptA = "ops-supervisor-g1-0"
	adoptB = "ops-supervisor-g2-0"
	adoptC = "ops-supervisor-g3-0"
)

// predecessorReadOne leaves a role seat that read one role message and then
// ended with two more unread.
func (r *adoptRig) predecessorReadOne() {
	r.t.Helper()
	a, stop := r.seat(adoptA, "supervisor", "", "")
	r.send(lineRole("supervisor"), "role", 1, 1)
	lineReadAck(r.t, r.ctx, a, 1)
	r.send(lineRole("supervisor"), "role", 2, 3)
	r.exit(a, stop)
}

func TestSoleSeatGetsRoleMailAfterLastAck(t *testing.T) {
	r := newAdoptRig(t)
	r.predecessorReadOne()
	b, _ := r.seat(adoptB, "supervisor", "", "head")
	wantIDs(t, "the new sole seat", r.collect(b), seq("role", 2, 3))
}

// A replica added beside a live seat stays at the newest mail, and is told how
// much it skipped.
func TestAnAddedReplicaIsToldWhatItSkippedOnTheRoleInbox(t *testing.T) {
	r := newAdoptRig(t)
	r.seat("ops-builder-g1-0", "builder", "", "")
	r.send(lineRole("builder"), "role", 1, 2)
	b, _ := r.seat("ops-builder-g1-1", "builder", "", "head")
	wantIDs(t, "the added replica", r.collect(b), nil)
	if lines := strings.Join(b.startLinesCopy(), "\n"); !strings.Contains(lines, "2 earlier message(s)") {
		t.Errorf("start lines %q do not say 2 earlier messages were skipped", lines)
	}
}

func TestSoleSeatTakesDepartedOwnMail(t *testing.T) {
	r := newAdoptRig(t)
	a, stop := r.seat(adoptA, "supervisor", "", "")
	r.send(lineInbox(adoptA), "own", 1, 2)
	r.exit(a, stop)
	b, _ := r.seat(adoptB, "supervisor", "", "head")
	wantIDs(t, "the new sole seat", r.collect(b), seq("own", 1, 2))
}

// The linked successor still gets everything when an unlinked seat took the
// mail first: each reads its own copy.
func TestAnUnlinkedTakeoverLeavesTheLinkedSuccessorItsCopy(t *testing.T) {
	r := newAdoptRig(t)
	a, stop := r.seat(adoptA, "supervisor", "", "")
	r.send(lineInbox(adoptA), "own", 1, 2)
	r.exit(a, stop)
	u, ustop := r.seat(adoptB, "supervisor", "", "head")
	wantIDs(t, "the unlinked seat", r.collect(u), seq("own", 1, 2))
	ustop()
	l, _ := r.seat(adoptC, "supervisor", adoptA, "")
	got := r.collect(l)
	for _, id := range seq("own", 1, 2) {
		if !slices.Contains(got, id) {
			t.Errorf("the linked successor read %v, want %s among them", got, id)
		}
	}
}

func TestThirdSeatGetsUnreadInheritedMail(t *testing.T) {
	r := newAdoptRig(t)
	a, astop := r.seat(adoptA, "supervisor", "", "")
	r.send(lineInbox(adoptA), "own", 1, 2)
	r.exit(a, astop)
	b, bstop := r.seat(adoptB, "supervisor", adoptA, "")
	if !waitFor(5*time.Second, func() bool { return len(inheritDurables(t, r.ctx, r.js, adoptB)) > 0 }) {
		t.Fatal("setup: the second seat never inherited")
	}
	r.exit(b, bstop)
	c, _ := r.seat(adoptC, "supervisor", adoptB, "")
	wantIDs(t, "the third seat", r.collect(c), seq("own", 1, 2))
}

func TestMailASuccessorReadIsNotInheritedAgain(t *testing.T) {
	r := newAdoptRig(t)
	a, astop := r.seat(adoptA, "supervisor", "", "")
	r.send(lineInbox(adoptA), "own", 1, 3)
	r.exit(a, astop)
	b, bstop := r.seat(adoptB, "supervisor", adoptA, "")
	if !waitFor(5*time.Second, func() bool { return len(inheritDurables(t, r.ctx, r.js, adoptB)) > 0 }) {
		t.Fatal("setup: the second seat never inherited")
	}
	lineReadAck(t, r.ctx, b, 2)
	r.exit(b, bstop)
	c, _ := r.seat(adoptC, "supervisor", adoptB, "")
	wantIDs(t, "the third seat", r.collect(c), seq("own", 3, 3))
}

func TestHeadStartShowsCountToSeatAndSupervisor(t *testing.T) {
	r := newAdoptRig(t)
	r.seat("ops-builder-g1-0", "builder", "", "")
	r.send(lineRole("builder"), "role", 1, 3)
	b, _ := r.seat("ops-builder-g1-1", "builder", "", "head")
	if lines := strings.Join(b.startLinesCopy(), "\n"); !strings.Contains(lines, "3 earlier message(s)") {
		t.Errorf("start lines %q do not show the skipped count", lines)
	}
	st, err := r.js.Stream(r.ctx, "AGENT_INBOX")
	if err != nil {
		t.Fatal(err)
	}
	var told string
	if !waitFor(3*time.Second, func() bool {
		m, err := st.GetLastMsgForSubject(r.ctx, lineRole("supervisor"))
		if err != nil {
			return false
		}
		told = string(m.Data)
		return true
	}) {
		t.Fatal("the supervisor's role inbox got nothing about the skipped mail")
	}
	if !strings.Contains(told, "3 earlier message(s)") {
		t.Errorf("the supervisor was told %s, want the count 3", told)
	}
}

// olderIDs reads the mail a capped start left behind, through the wait tool.
func (r *adoptRig) olderIDs(b *Bus) []string {
	r.t.Helper()
	out, err := toolWait(r.ctx, b, json.RawMessage(`{"timeout_seconds":1,"max":50,"older":true}`))
	if err != nil {
		r.t.Fatal(err)
	}
	raw, err := json.Marshal(out)
	if err != nil {
		r.t.Fatal(err)
	}
	var res struct {
		Messages []struct {
			Message Envelope `json:"message"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		r.t.Fatal(err)
	}
	var ids []string
	for _, m := range res.Messages {
		ids = append(ids, m.Message.MessageID)
	}
	sort.Strings(ids)
	return ids
}

// capped leaves 60 unread on a departed seat's inbox.
func (r *adoptRig) capped() {
	r.t.Helper()
	a, stop := r.seat(adoptA, "supervisor", "", "")
	r.send(lineInbox(adoptA), "own", 101, 160)
	r.exit(a, stop)
}

func TestCapKeeps50AndLeavesOlderUnread(t *testing.T) {
	r := newAdoptRig(t)
	r.capped()
	b, _ := r.seat(adoptB, "supervisor", "", "head")
	wantIDs(t, "the capped seat", r.collect(b), seq("own", 111, 160))
	if notes := strings.Join(b.startLinesCopy(), "\n"); !strings.Contains(notes, "10 older") {
		t.Errorf("start lines %q do not show 10 older messages", notes)
	}
	wantIDs(t, "the older read", r.olderIDs(b), seq("own", 101, 110))
}

func TestSeatAfterCappedStartSeesOnlyTheOlderCount(t *testing.T) {
	r := newAdoptRig(t)
	r.capped()
	b, bstop := r.seat(adoptB, "supervisor", "", "head")
	wantIDs(t, "the capped seat", r.collect(b), seq("own", 111, 160))
	r.exit(b, bstop)
	c, _ := r.seat(adoptC, "supervisor", "", "head")
	wantIDs(t, "the next seat", r.collect(c), nil)
	if notes := strings.Join(c.startLinesCopy(), "\n"); !strings.Contains(notes, "10 older") {
		t.Errorf("start lines %q do not show 10 older messages", notes)
	}
	wantIDs(t, "the next seat's older read", r.olderIDs(c), seq("own", 101, 110))
}

func TestInheritedMailCarriesAge(t *testing.T) {
	r := newAdoptRig(t)
	a, astop := r.seat(adoptA, "supervisor", "", "")
	e := testEnv("own1", "sender-own1", "INFORM", "sent an hour ago")
	e.SentAt = time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	body, _ := json.Marshal(e)
	if _, err := r.js.Publish(r.ctx, lineInbox(adoptA), body); err != nil {
		t.Fatal(err)
	}
	r.exit(a, astop)
	b, _ := r.seat(adoptB, "supervisor", adoptA, "")
	if !waitFor(5*time.Second, func() bool { return len(inheritDurables(t, r.ctx, r.js, adoptB)) > 0 }) {
		t.Fatal("setup: the successor never inherited")
	}
	res, err := b.receiveBatch(r.ctx, 2*time.Second, 5)
	if err != nil || len(res.Items) != 1 {
		t.Fatalf("setup: read %d items, %v", len(res.Items), err)
	}
	raw, _ := json.Marshal(res.Items[0])
	if got := res.Items[0]; got.Env.SentAt == "" || got.AgeSeconds == nil || *got.AgeSeconds < 3500 {
		t.Errorf("inherited item %s does not carry the age of a message sent an hour ago", raw)
	}
}

func TestSoleSupervisorGetsGlobalMailAfterLastAck(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	url := startScratchServer(t)
	nc, _ := provision(t, ctx, url)
	gjs, _ := jetstream.NewWithDomain(nc, "global")
	if _, err := gjs.CreateStream(ctx, jetstream.StreamConfig{Name: "GLOBAL_TO_c1", Subjects: []string{"global.c1.>"}}); err != nil {
		t.Fatal(err)
	}
	gcfg := &globalConfig{Domain: "global", Cluster: "c1", Role: roleSupervisor}
	seat := func(id, start string) *Bus {
		t.Setenv("DIRECTOR_START", start)
		t.Setenv("MARVEL_PREDECESSOR", "")
		b, err := connect(ctx, url, Sender{AgentID: id, Role: "supervisor", Workspace: lineWS, Team: lineTeam}, gcfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(b.close)
		return b
	}
	pubEnv(t, ctx, gjs, "global.c1.supervisor.inbox", "g0", "INFORM", "read by the predecessor")
	a := seat(adoptA, "")
	if r, err := a.receiveTiered(ctx, 8*time.Second); err != nil || r.Env == nil {
		t.Fatalf("setup read: %+v %v", r, err)
	}
	a.close()
	pubEnv(t, ctx, gjs, "global.c1.supervisor.inbox", "g1", "INFORM", "while nobody held the seat")
	res, err := seat(adoptB, "head").receiveBatch(ctx, 3*time.Second, 5)
	if err != nil {
		t.Fatal(err)
	}
	if got := ids(res.Items); !slices.Equal(got, []string{"global:g1"}) {
		t.Errorf("the new sole supervisor read %v, want [global:g1]", got)
	}
}

// One start hands over 50 in all, whatever number of inboxes hold mail.
func TestOneStartHandsOver50InAll(t *testing.T) {
	r := newAdoptRig(t)
	for i := 1; i <= 4; i++ {
		id := "ops-supervisor-g" + strconv.Itoa(i) + "-0"
		a, stop := r.seat(id, "supervisor", "", "")
		r.send(lineInbox(id), "m"+strconv.Itoa(i)+"-", 101, 120)
		r.exit(a, stop)
	}
	b, _ := r.seat("ops-supervisor-g9-0", "supervisor", "", "head")
	if got := r.collect(b); len(got) != 50 {
		t.Errorf("handed over %d, want 50 in all", len(got))
	}
	if got := r.olderIDs(b); len(got) != 30 {
		t.Errorf("the older read gave %d, want the other 30", len(got))
	}
}

// A seat that started at the head did not read what it skipped.
func TestAHeadStartDoesNotCountAsReadingWhatItSkipped(t *testing.T) {
	r := newAdoptRig(t)
	a, astop := r.seat("ops-builder-g1-0", "builder", "", "")
	r.send(lineRole("builder"), "role", 1, 2)
	b, bstop := r.seat("ops-builder-g1-1", "builder", "", "head")
	r.send(lineRole("builder"), "role", 3, 3)
	lineReadAck(t, r.ctx, b, 1)
	r.exit(b, bstop)
	r.exit(a, astop)
	c, _ := r.seat("ops-builder-g2-0", "builder", "", "head")
	got := append(r.collect(c), r.olderIDs(c)...)
	sort.Strings(got)
	wantIDs(t, "the next only seat", got, seq("role", 1, 2))
}

// Role mail that arrives after the takeover belongs to the seat's own role
// durable alone.
func TestLaterRoleMailComesOnceAfterATakeover(t *testing.T) {
	r := newAdoptRig(t)
	r.predecessorReadOne()
	b, _ := r.seat(adoptB, "supervisor", "", "head")
	wantIDs(t, "the takeover", r.collect(b), seq("role", 2, 3))
	r.send(lineRole("supervisor"), "role", 4, 4)
	if n, err := b.pendingByTier(r.ctx); err != nil || n != 1 {
		t.Errorf("waiting is %d (%v) after one later message, want 1", n, err)
	}
	wantIDs(t, "the later read", r.collect(b), seq("role", 4, 4))
}

// takeoverThenEnd has one seat leave role mail unread, a second take it over
// without reading it, read one newer role message and end.
func (r *adoptRig) takeoverThenEnd(from, to int) {
	r.t.Helper()
	a, stop := r.seat(adoptA, "supervisor", "", "")
	r.send(lineRole("supervisor"), "role", 100, 100)
	lineReadAck(r.t, r.ctx, a, 1)
	r.send(lineRole("supervisor"), "role", from, to)
	r.exit(a, stop)
	b, bstop := r.seat(adoptB, "supervisor", "", "head")
	r.send(lineRole("supervisor"), "new", 1, 1)
	lineReadAck(r.t, r.ctx, b, 1)
	for end := time.Now().Add(5 * time.Second); len(b.inheritSources()) == 0; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			r.t.Fatal("setup: the second seat took nothing over")
		}
	}
	r.exit(b, bstop)
}

func TestLinkedSuccessorGetsRoleMailItsPredecessorTookOverUnread(t *testing.T) {
	r := newAdoptRig(t)
	r.takeoverThenEnd(101, 103)
	c, _ := r.seat(adoptC, "supervisor", adoptB, "")
	wantIDs(t, "the linked successor", r.collect(c), seq("role", 101, 103))
}

func TestLinkedSuccessorReadsRoleMailItsPredecessorSetAside(t *testing.T) {
	r := newAdoptRig(t)
	r.takeoverThenEnd(101, 160)
	c, _ := r.seat(adoptC, "supervisor", adoptB, "")
	got := append(r.collect(c), r.olderIDs(c)...)
	sort.Strings(got)
	wantIDs(t, "the linked successor", got, seq("role", 101, 160))
}

// The global inbox has no limit, and its start says how much is waiting.
func TestASoleSupervisorGetsAllWaitingGlobalMailAndItsCount(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	url := startScratchServer(t)
	nc, _ := provision(t, ctx, url)
	gjs, _ := jetstream.NewWithDomain(nc, "global")
	if _, err := gjs.CreateStream(ctx, jetstream.StreamConfig{Name: "GLOBAL_TO_c1", Subjects: []string{"global.c1.>"}}); err != nil {
		t.Fatal(err)
	}
	gcfg := &globalConfig{Domain: "global", Cluster: "c1", Role: roleSupervisor}
	seat := func(id, start string) *Bus {
		t.Setenv("DIRECTOR_START", start)
		t.Setenv("MARVEL_PREDECESSOR", "")
		b, err := connect(ctx, url, Sender{AgentID: id, Role: "supervisor", Workspace: lineWS, Team: lineTeam}, gcfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(b.close)
		return b
	}
	pubEnv(t, ctx, gjs, "global.c1.supervisor.inbox", "g0", "INFORM", "read by the predecessor")
	a := seat(adoptA, "")
	if r, err := a.receiveTiered(ctx, 8*time.Second); err != nil || r.Env == nil {
		t.Fatalf("setup read: %+v %v", r, err)
	}
	a.close()
	for i := 1; i <= 60; i++ {
		pubEnv(t, ctx, gjs, "global.c1.supervisor.inbox", "g"+strconv.Itoa(i), "INFORM", "while nobody held the seat")
	}
	b := seat(adoptB, "head")
	got := 0
	for end := time.Now().Add(5 * time.Second); got < 60 && time.Now().Before(end); {
		res, err := b.receiveBatch(ctx, time.Second, 50)
		if err != nil {
			t.Fatal(err)
		}
		got += len(res.Items)
	}
	if got != 60 {
		t.Errorf("the new sole supervisor read %d global messages, want all 60", got)
	}
	// The global tier attaches on first use, and says then what was waiting.
	if notes := strings.Join(b.startLinesCopy(), "\n"); !strings.Contains(notes, "60 message(s) waiting on the global inbox") {
		t.Errorf("start lines %q do not show 60 waiting global messages", notes)
	}
}

// A durable that cannot be made takes nothing out of the 50.
func TestAFailedTakeoverSpendsNothing(t *testing.T) {
	r := newAdoptRig(t)
	b := lineConnect(t, r.ctx, r.url, adoptB, "supervisor", "")
	b.adopt.done = map[string]bool{}
	b.adopt.budget = inheritCap
	b.take(r.ctx, []dueInbox{{subject: "no such subject", from: adoptA, plan: subjectPlan{fresh: []unreadMsg{{seq: 1}}}}}, nil)
	if b.adopt.budget != inheritCap {
		t.Errorf("the budget is %d after a takeover that failed, want %d", b.adopt.budget, inheritCap)
	}
}

// A killed seat leaves its presence row until the TTL. Its replacement takes the
// role mail when the row goes, not only if it was gone at connect.
func TestRoleMailOfAKilledSeatIsTakenWhenItsRowGoes(t *testing.T) {
	r := newAdoptRig(t)
	a, stop := r.seat(adoptA, "supervisor", "", "")
	r.send(lineRole("supervisor"), "role", 1, 1)
	lineReadAck(t, r.ctx, a, 1)
	r.send(lineRole("supervisor"), "role", 2, 3)
	stop()
	a.close()
	b, _ := r.seat(adoptB, "supervisor", "", "head")
	if err := b.kv.Delete(r.ctx, "presence."+lineTeam+"."+adoptA+"."+a.instance); err != nil {
		t.Fatal(err)
	}
	wantIDs(t, "the replacement", r.collect(b), seq("role", 2, 3))
}

func TestGlobalMailOfAKilledSeatReachesItsReplacement(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	url := startScratchServer(t)
	nc, _ := provision(t, ctx, url)
	gjs, _ := jetstream.NewWithDomain(nc, "global")
	if _, err := gjs.CreateStream(ctx, jetstream.StreamConfig{Name: "GLOBAL_TO_c1", Subjects: []string{"global.c1.>"}}); err != nil {
		t.Fatal(err)
	}
	gcfg := &globalConfig{Domain: "global", Cluster: "c1", Role: roleSupervisor}
	seat := func(id, start string) *Bus {
		t.Setenv("DIRECTOR_START", start)
		t.Setenv("MARVEL_PREDECESSOR", "")
		b, err := connect(ctx, url, Sender{AgentID: id, Role: "supervisor", Workspace: lineWS, Team: lineTeam}, gcfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(b.close)
		return b
	}
	pubEnv(t, ctx, gjs, "global.c1.supervisor.inbox", "g0", "INFORM", "read by the predecessor")
	a := seat(adoptA, "")
	if r, err := a.receiveTiered(ctx, 8*time.Second); err != nil || r.Env == nil {
		t.Fatalf("setup read: %+v %v", r, err)
	}
	// Killed: both presence rows stay.
	g := a.global
	if _, err := a.kv.Put(ctx, "presence."+lineTeam+"."+adoptA+"."+a.instance, []byte("{}")); err != nil {
		t.Fatal(err)
	}
	if _, err := g.kv.Put(ctx, g.cfg.presenceKey(a.instance), []byte("{}")); err != nil {
		t.Fatal(err)
	}
	a.close()
	pubEnv(t, ctx, gjs, "global.c1.supervisor.inbox", "g1", "INFORM", "while nobody held the seat")
	res, err := seat(adoptB, "head").receiveBatch(ctx, 3*time.Second, 5)
	if err != nil {
		t.Fatal(err)
	}
	if got := ids(res.Items); !slices.Equal(got, []string{"global:g1"}) {
		t.Errorf("the replacement read %v, want [global:g1]", got)
	}
}

// call runs one receive as a tool call does, with the ack held for the reply,
// which is then written or cancelled.
func (r *adoptRig) call(b *Bus, n int, written bool) []string {
	r.t.Helper()
	ctx, al := withAckLater(r.ctx)
	res, err := b.receiveBatch(ctx, 2*time.Second, n)
	if err != nil {
		r.t.Fatal(err)
	}
	var out []string
	for _, it := range res.Items {
		out = append(out, it.Env.MessageID)
	}
	if written {
		al.ack(b, r.t.Logf)
	} else {
		al.nak()
		out = nil
	}
	return out
}

func (r *adoptRig) waitTakeover(b *Bus) {
	r.t.Helper()
	if !waitFor(5*time.Second, func() bool { return len(b.inheritSources()) > 0 }) {
		r.t.Fatal("setup: nothing was taken over")
	}
}

func TestMailALinkedSeatReadIsNotHandedOutAgain(t *testing.T) {
	r := newAdoptRig(t)
	a, astop := r.seat(adoptA, "supervisor", "", "")
	r.send(lineInbox(adoptA), "own", 1, 2)
	r.exit(a, astop)
	b, bstop := r.seat(adoptB, "supervisor", adoptA, "")
	wantIDs(t, "the linked seat", r.collect(b), seq("own", 1, 2))
	r.exit(b, bstop)
	c, _ := r.seat(adoptC, "supervisor", "", "head")
	wantIDs(t, "the next only seat", r.collect(c), nil)
}

func TestACancelledOlderReadLosesNothing(t *testing.T) {
	r := newAdoptRig(t)
	r.capped()
	b, _ := r.seat(adoptB, "supervisor", "", "head")
	wantIDs(t, "the capped seat", r.collect(b), seq("own", 111, 160))
	ctx, al := withAckLater(r.ctx)
	if _, err := toolWait(ctx, b, json.RawMessage(`{"timeout_seconds":1,"max":50,"older":true}`)); err != nil {
		t.Fatal(err)
	}
	al.nak()
	wantIDs(t, "the read after the cancel", r.olderIDs(b), seq("own", 101, 110))
}

func TestARetriedConnectKeepsItsHead(t *testing.T) {
	r := newAdoptRig(t)
	t.Setenv("DIRECTOR_STATE", t.TempDir())
	t.Setenv("DIRECTOR_START", "head")
	self := Sender{AgentID: adoptA, Role: "supervisor", Workspace: lineWS, Team: lineTeam}
	plan := newConnectPlan()
	first, err := connectPlanned(r.ctx, r.url, self, nil, plan)
	if err != nil {
		t.Fatal(err)
	}
	first.close()
	r.send(lineInbox(adoptA), "own", 1, 1)
	again, err := connectPlanned(r.ctx, r.url, self, nil, plan)
	if err != nil {
		t.Fatalf("the retry was refused: %v", err)
	}
	again.close()
}

// A wanted message expires and a later one waits past the end of what is owed.
func TestAnExpiredOwedMessageDoesNotPullALaterOne(t *testing.T) {
	r := newAdoptRig(t)
	a, astop := r.seat(adoptA, "supervisor", "", "")
	r.send(lineRole("supervisor"), "role", 100, 100)
	lineReadAck(t, r.ctx, a, 1)
	r.send(lineRole("supervisor"), "role", 1, 2)
	r.exit(a, astop)
	b, _ := r.seat(adoptB, "supervisor", "", "head")
	r.waitTakeover(b)
	st, err := r.js.Stream(r.ctx, "AGENT_INBOX")
	if err != nil {
		t.Fatal(err)
	}
	info, err := st.Info(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Purge(r.ctx, jetstream.WithPurgeSequence(info.State.LastSeq)); err != nil {
		t.Fatal(err)
	}
	r.send(lineRole("supervisor"), "role", 3, 3)
	wantIDs(t, "the sole seat", r.collect(b), seq("role", 2, 3))
	if !waitFor(5*time.Second, func() bool { return len(b.inheritSources()) == 0 }) {
		t.Errorf("the role source was never finished")
	}
}

// hookJS stands between the bus and the broker's JetStream calls.
type hookJS struct {
	jetstream.JetStream
	stream func(context.Context) error
	create func() error
}

func (h hookJS) Stream(ctx context.Context, name string) (jetstream.Stream, error) {
	if h.stream != nil {
		if err := h.stream(ctx); err != nil {
			return nil, err
		}
	}
	return h.JetStream.Stream(ctx, name)
}

func (h hookJS) CreateOrUpdateConsumer(ctx context.Context, stream string, cfg jetstream.ConsumerConfig) (jetstream.Consumer, error) {
	if h.create != nil {
		if err := h.create(); err != nil {
			return nil, err
		}
	}
	return h.JetStream.CreateOrUpdateConsumer(ctx, stream, cfg)
}

// bare is a connected supervisor seat with no heartbeat, ready to take over.
func (r *adoptRig) bare(id string) *Bus {
	r.t.Helper()
	b := lineConnect(r.t, r.ctx, r.url, id, "supervisor", "")
	b.adopt.on, b.adopt.budget = true, inheritCap
	b.adopt.empties, b.adopt.done = map[string]int{}, map[string]bool{}
	return b
}

func TestTheTakeoverStepHasOneDeadline(t *testing.T) {
	r := newAdoptRig(t)
	b := r.bare(adoptB)
	bounded := false
	b.js = hookJS{JetStream: b.js, stream: func(ctx context.Context) error {
		_, bounded = ctx.Deadline()
		return nil
	}}
	b.adoptTick(context.Background(), nil)
	if !bounded {
		t.Errorf("the takeover step calls the broker with no deadline of its own")
	}
}

func TestAScanThatStopsShortSaysSo(t *testing.T) {
	r := newAdoptRig(t)
	a, astop := r.seat(adoptA, "supervisor", "", "")
	r.send(lineInbox(adoptA), "own", 1, adoptScanLimit+1)
	r.exit(a, astop)
	b, _ := r.seat(adoptB, "supervisor", "", "head")
	var lines string
	if !waitFor(60*time.Second, func() bool {
		lines = strings.Join(b.startLinesCopy(), "\n")
		return strings.Contains(lines, "were looked at") && strings.Contains(lines, "older: true does not reach")
	}) {
		t.Errorf("start lines %q do not say the scan stopped at %d", lines, adoptScanLimit)
	}
}

func TestAHalfMadeTakeoverIsUndone(t *testing.T) {
	r := newAdoptRig(t)
	b := r.bare(adoptB)
	made := 0
	b.js = hookJS{JetStream: b.js, create: func() error {
		if made++; made == 2 {
			return errors.New("refused")
		}
		return nil
	}}
	b.take(r.ctx, []dueInbox{{subject: lineInbox(adoptA), from: adoptA,
		plan: subjectPlan{fresh: []unreadMsg{{seq: 2}}, older: []unreadMsg{{seq: 1}}}}}, nil)
	if n := len(b.inheritSources()); n != 0 {
		t.Errorf("%d source(s) stay from a takeover that failed, so the next beat hands the mail over again", n)
	}
}

func TestAFailedReadAtConnectIsAskedAgain(t *testing.T) {
	r := newAdoptRig(t)
	r.predecessorReadOne()
	b := r.bare(adoptB)
	real, calls := b.js, 0
	b.js = hookJS{JetStream: real, stream: func(context.Context) error {
		if calls++; calls > 1 {
			return errors.New("no answer")
		}
		return nil
	}}
	cfg := jetstream.ConsumerConfig{FilterSubject: lineRole("supervisor")}
	b.headRole(r.ctx, &cfg)
	b.js = real
	for i := 0; i < 4; i++ {
		b.adoptTick(r.ctx, nil)
	}
	if len(b.inheritSources()) == 0 {
		t.Errorf("no heartbeat asked again, so the role mail is never taken")
	}
}

// A seat reads some mail and is replaced: across both, every message once.
func TestAReplacedSeatAndItsSuccessorReadEverythingOnce(t *testing.T) {
	r := newAdoptRig(t)
	a, astop := r.seat(adoptA, "supervisor", "", "")
	r.send(lineRole("supervisor"), "role", 100, 100)
	lineReadAck(t, r.ctx, a, 1)
	r.send(lineRole("supervisor"), "role", 1, 3)
	r.send(lineInbox(adoptA), "own", 1, 4)
	r.exit(a, astop)

	b, bstop := r.seat(adoptB, "supervisor", "", "head")
	r.waitTakeover(b)
	time.Sleep(200 * time.Millisecond) // both inboxes are due on one beat or the next
	got := r.call(b, 2, true)
	got = append(got, r.call(b, 3, false)...) // cancelled
	got = append(got, r.call(b, 2, true)...)
	r.exit(b, bstop)

	c, _ := r.seat(adoptC, "supervisor", adoptB, "")
	got = append(got, r.collect(c)...)
	got = append(got, r.olderIDs(c)...)
	sort.Strings(got)
	want := append(seq("role", 1, 3), seq("own", 1, 4)...)
	sort.Strings(want)
	wantIDs(t, "both seats together", got, want)
}

// Owed mail with a gap in it, where another seat read the message between.
func TestAGapInTheOwedRoleMailDoesNotLeaveTheSourceOpen(t *testing.T) {
	r := newAdoptRig(t)
	b := r.bare(adoptB)
	var seqs []uint64
	for _, id := range []string{"role1", "role2", "role3"} {
		body, _ := json.Marshal(testEnv(id, "sender-"+id, "INFORM", id))
		ack, err := r.js.Publish(r.ctx, lineRole("supervisor"), body)
		if err != nil {
			t.Fatal(err)
		}
		seqs = append(seqs, ack.Sequence)
	}
	b.take(r.ctx, []dueInbox{{subject: lineRole("supervisor"), from: "the role inbox",
		plan: subjectPlan{fresh: []unreadMsg{{seq: seqs[0]}, {seq: seqs[2]}}}}}, nil)
	var res batchResult
	b.drainInherited(r.ctx, 10, &res)
	var got []string
	for _, it := range res.Items {
		got = append(got, it.Env.MessageID)
	}
	wantIDs(t, "the takeover", got, []string{"role1", "role3"})
	info, err := b.inheritSources()[0].cons.Info(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if left := info.NumPending + uint64(info.NumAckPending); left != 0 {
		t.Errorf("%d message(s) still waiting on the role source after all it owed was read", left)
	}
}

// errBatchCons delivers its messages and then reports the fetch as failed.
type errBatchCons struct{ jetstream.Consumer }

type errBatch struct{ jetstream.MessageBatch }

func (errBatch) Error() error { return errors.New("the fetch failed") }

func (c errBatchCons) FetchNoWait(n int) (jetstream.MessageBatch, error) {
	b, err := c.Consumer.FetchNoWait(n)
	return errBatch{b}, err
}

// tookOwn makes a bare seat that owes own inbox mail of a departed seat.
func (r *adoptRig) tookOwn(b *Bus, older bool, ids ...string) {
	r.t.Helper()
	var msgs []unreadMsg
	for _, id := range ids {
		body, _ := json.Marshal(testEnv(id, "sender-"+id, "INFORM", id))
		ack, err := r.js.Publish(r.ctx, lineInbox(adoptA), body)
		if err != nil {
			r.t.Fatal(err)
		}
		msgs = append(msgs, unreadMsg{seq: ack.Sequence})
	}
	plan := subjectPlan{fresh: msgs}
	if older {
		plan = subjectPlan{older: msgs}
	}
	b.take(r.ctx, []dueInbox{{subject: lineInbox(adoptA), from: adoptA, plan: plan}}, nil)
}

func TestAFetchWithMessagesAndAnErrorReturnsThem(t *testing.T) {
	r := newAdoptRig(t)
	b := r.bare(adoptB)
	r.tookOwn(b, true, "own1", "own2")
	c := b.adopt.older[0].cons.(*boundedCons)
	c.Consumer = errBatchCons{c.Consumer}
	wantIDs(t, "the older read", r.olderIDs(b), []string{"own1", "own2"})
}

func TestHandledModeOwesTakenMailUntilItIsMarked(t *testing.T) {
	r := newAdoptRig(t)
	t.Setenv("DIRECTOR_STATE", t.TempDir())
	t.Setenv("DIRECTOR_HANDLED", "1")
	b, err := connect(r.ctx, r.url, Sender{AgentID: adoptB, Role: "supervisor", Workspace: lineWS, Team: lineTeam}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.close)
	b.adopt.budget, b.adopt.done = inheritCap, map[string]bool{}
	left := func(c jetstream.Consumer) uint64 {
		info, err := c.Info(r.ctx)
		if err != nil {
			t.Fatal(err)
		}
		return info.NumPending + uint64(info.NumAckPending)
	}
	r.tookOwn(b, false, "own1")
	var res batchResult
	b.drainInherited(r.ctx, 10, &res)
	if len(res.Items) != 1 {
		t.Fatalf("setup: read %d", len(res.Items))
	}
	if n := left(b.inheritSources()[0].cons); n != 1 {
		t.Errorf("%d owed after delivery with no mark, want 1", n)
	}
	r.tookOwn(b, true, "own2")
	wantIDs(t, "the older read", r.olderIDs(b), []string{"own2"})
	if n := left(b.adopt.older[0].cons); n != 1 {
		t.Errorf("%d older owed after delivery with no mark, want 1", n)
	}
}

// slowStream fails or delays the walk of one subject.
type slowStream struct {
	jetstream.Stream
	get func(context.Context) error
}

func (s slowStream) GetMsg(ctx context.Context, seq uint64, opts ...jetstream.GetMsgOpt) (*jetstream.RawStreamMsg, error) {
	if err := s.get(ctx); err != nil {
		return nil, err
	}
	return s.Stream.GetMsg(ctx, seq, opts...)
}

type slowJS struct {
	jetstream.JetStream
	get func(context.Context) error
}

func (j slowJS) Stream(ctx context.Context, name string) (jetstream.Stream, error) {
	st, err := j.JetStream.Stream(ctx, name)
	return slowStream{st, j.get}, err
}

// departed leaves a seat that ended with n unread on its own inbox.
func (r *adoptRig) departed(n int) {
	r.t.Helper()
	a, stop := r.seat(adoptA, "supervisor", "", "")
	r.send(lineInbox(adoptA), "own", 1, n)
	r.exit(a, stop)
}

func TestASlowScanFinishesOverSeveralBeats(t *testing.T) {
	r := newAdoptRig(t)
	r.departed(20)
	b := r.bare(adoptB)
	b.js = slowJS{b.js, func(ctx context.Context) error {
		select {
		case <-time.After(30 * time.Millisecond):
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}}
	// Each beat has time for about half of the walk.
	for i := 0; i < adoptTicks-1 && len(b.inheritSources()) == 0; i++ {
		ctx, cancel := context.WithTimeout(r.ctx, 350*time.Millisecond)
		b.adoptTick(ctx, nil)
		cancel()
	}
	if len(b.inheritSources()) == 0 {
		t.Errorf("no beat kept what it had walked, so the mail is never taken")
	}
}

func TestATakeoverThatEndsUndoneSaysSo(t *testing.T) {
	r := newAdoptRig(t)
	r.departed(1)
	b := r.bare(adoptB)
	b.js = slowJS{b.js, func(context.Context) error { return errors.New("no answer") }}
	for i := 0; i < adoptTicks; i++ {
		b.adoptTick(r.ctx, nil)
	}
	if lines := strings.Join(b.startLinesCopy(), "\n"); !strings.Contains(lines, "the takeover ended without") {
		t.Errorf("start lines %q do not say what was not taken over", lines)
	}
}

func TestAWaitDuringAHalfMadeTakeoverSeesNoneOfIt(t *testing.T) {
	r := newAdoptRig(t)
	b := r.bare(adoptB)
	made, seen := 0, 0
	b.js = hookJS{JetStream: b.js, create: func() error {
		if made++; made == 2 {
			seen = len(b.inheritSources())
		}
		return nil
	}}
	b.take(r.ctx, []dueInbox{{subject: lineInbox(adoptA), from: adoptA,
		plan: subjectPlan{fresh: []unreadMsg{{seq: 2}}, older: []unreadMsg{{seq: 1}}}}}, nil)
	if seen != 0 {
		t.Errorf("a wait during the takeover reads %d source(s) that may yet be undone", seen)
	}
}

func TestAHalfMadeTakeoverIsDeletedAfterTheStepsTimeIsOver(t *testing.T) {
	r := newAdoptRig(t)
	b := r.bare(adoptB)
	ctx, cancel := context.WithCancel(r.ctx)
	made := 0
	b.js = hookJS{JetStream: b.js, create: func() error {
		if made++; made == 2 {
			cancel()
			return context.DeadlineExceeded
		}
		return nil
	}}
	b.take(ctx, []dueInbox{{subject: lineInbox(adoptA), from: adoptA,
		plan: subjectPlan{fresh: []unreadMsg{{seq: 2}}, older: []unreadMsg{{seq: 1}}}}}, nil)
	st, err := r.js.Stream(r.ctx, "AGENT_INBOX")
	if err != nil {
		t.Fatal(err)
	}
	for name := range st.ConsumerNames(r.ctx).Name() {
		if inheritedName.MatchString(name) {
			t.Errorf("the durable %s was left behind", name)
		}
	}
}

// subjectStream hangs the walk of one subject until the caller's time is up.
type subjectStream struct {
	jetstream.Stream
	get func(context.Context, string) error
}

func (s subjectStream) GetMsg(ctx context.Context, seq uint64, opts ...jetstream.GetMsgOpt) (*jetstream.RawStreamMsg, error) {
	raw, err := s.Stream.GetMsg(ctx, seq, opts...)
	if err == nil {
		if herr := s.get(ctx, raw.Subject); herr != nil {
			return nil, herr
		}
	}
	return raw, err
}

type subjectJS struct {
	jetstream.JetStream
	get func(context.Context, string) error
}

func (j subjectJS) Stream(ctx context.Context, name string) (jetstream.Stream, error) {
	st, err := j.JetStream.Stream(ctx, name)
	return subjectStream{st, j.get}, err
}

func TestASlowInboxDoesNotTakeTheLastBeatsTimeFromTheRest(t *testing.T) {
	r := newAdoptRig(t)
	slow, sstop := r.seat(adoptA, "supervisor", "", "")
	fast, fstop := r.seat(adoptC, "supervisor", "", "")
	r.send(lineInbox(adoptA), "slow", 1, 1)
	r.send(lineInbox(adoptC), "fast", 1, 1)
	r.exit(slow, sstop)
	r.exit(fast, fstop)
	b := r.bare(adoptB)
	hang := false
	b.js = subjectJS{b.js, func(ctx context.Context, subject string) error {
		if subject != lineInbox(adoptA) {
			return nil
		}
		if hang {
			<-ctx.Done()
		}
		return errors.New("no answer")
	}}
	for i := 0; i < adoptTicks; i++ {
		// The first beats fail at once, so the other inbox is planned.
		hang = i >= lineageEmptyReads
		ctx, cancel := context.WithTimeout(r.ctx, 600*time.Millisecond)
		b.adoptTick(ctx, nil)
		cancel()
	}
	var res batchResult
	b.drainInherited(r.ctx, 10, &res)
	var got []string
	for _, it := range res.Items {
		got = append(got, it.Env.MessageID)
	}
	wantIDs(t, "the takeover", got, []string{"fast1"})
	lines := strings.Join(b.startLinesCopy(), "\n")
	if !strings.Contains(lines, "without the mail of: "+adoptA+";") {
		t.Errorf("start lines %q do not name the slow inbox alone", lines)
	}
}

// Another live seat of the role may read role mail, so a kept role plan is stale.
func TestTheKeptRolePlanIsDroppedBesideALiveSeat(t *testing.T) {
	r := newAdoptRig(t)
	r.seat(adoptA, "supervisor", "", "")
	b := r.bare(adoptB)
	role := lineRole("supervisor")
	b.adopt.roleUpto, b.adopt.ticks = 5, lineageEmptyReads
	b.adopt.plans = map[string]subjectPlan{role: {}}
	b.adoptTick(r.ctx, nil)
	if _, kept := b.adopt.plans[role]; kept {
		t.Errorf("the role plan is kept while another seat of the role is live")
	}
}

// keysKV answers the presence listing as the test says.
type keysKV struct {
	jetstream.KeyValue
	keys func(context.Context) ([]string, error)
}

func (k keysKV) Keys(ctx context.Context, _ ...jetstream.WatchOpt) ([]string, error) {
	return k.keys(ctx)
}

func failedKeys(context.Context) ([]string, error) { return nil, errors.New("no answer") }

func TestAFailedPresenceReadDropsNoOpenSource(t *testing.T) {
	r := newAdoptRig(t)
	r.departed(1)
	b := r.bare(adoptB)
	for i := 0; i <= lineageEmptyReads; i++ {
		b.adoptTick(r.ctx, nil)
	}
	if len(b.inheritSources()) != 1 {
		t.Fatalf("setup: %d sources", len(b.inheritSources()))
	}
	b.kv = keysKV{b.kv, failedKeys}
	b.adoptTick(r.ctx, nil)
	var res batchResult
	b.drainInherited(r.ctx, 10, &res)
	if len(res.Items) != 1 {
		t.Errorf("read %d after a failed presence read, want the 1 taken over", len(res.Items))
	}
}

func TestAPresenceReadThatTimesOutTakesNothingFromALiveSeat(t *testing.T) {
	r := newAdoptRig(t)
	r.seat(adoptA, "supervisor", "", "")
	r.send(lineInbox(adoptA), "own", 1, 1)
	b := r.bare(adoptB)
	// As the client library does when the call's time ends: no keys, no
	// error worth the name.
	b.kv = keysKV{b.kv, func(ctx context.Context) ([]string, error) {
		<-ctx.Done()
		return nil, jetstream.ErrNoKeysFound
	}}
	for i := 0; i <= lineageEmptyReads; i++ {
		b.adoptTick(r.ctx, nil)
	}
	if n := len(b.inheritSources()); n != 0 {
		t.Errorf("%d source(s) taken from a live seat", n)
	}
}

func TestAFailedPresenceReadOnTheLastBeatSaysSo(t *testing.T) {
	r := newAdoptRig(t)
	r.departed(1)
	b := r.bare(adoptB)
	b.adopt.ticks = adoptTicks - 1
	b.kv = keysKV{b.kv, failedKeys}
	b.adoptTick(r.ctx, nil)
	if lines := strings.Join(b.startLinesCopy(), "\n"); !strings.Contains(lines, "the takeover ended without") {
		t.Errorf("start lines %q do not say the takeover ended", lines)
	}
}
