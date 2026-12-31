package main

// Mail to a seat or its role is not lost when the seat is replaced with no
// predecessor link, or when a seat ends before it reads what it inherited.
// Scratch nats-server; seat ids have marvel's <team>-<role>-g<gen>-<n> form.

import (
	"context"
	"encoding/json"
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
func TestNewTeamAndScaleUpStayAtHead(t *testing.T) {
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
func TestScanDoesNotReduceLinkedSuccessor(t *testing.T) {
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
	if !strings.Contains(string(raw), `"age_seconds":`) {
		t.Errorf("inherited item %s carries no age_seconds", raw)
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
