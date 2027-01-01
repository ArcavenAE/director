package main

// A seat whose global side cannot be read must still hear its local mail, must
// be told once that the global side is unread, and must not spend a wait's
// budget many times over on hub calls (aae-orc-rahpc).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

type deafSeat struct {
	rig  *leafRig
	bus  *Bus
	ljs  jetstream.JetStream
	gjs  jetstream.JetStream
	c    *cue
	now  time.Time
	cues []map[string]any
}

func newDeafSeat(t *testing.T, ctx context.Context, global bool) *deafSeat {
	t.Helper()
	rig := startLeafRig(t)
	ljs, gjs := rig.provision(ctx)
	var gcfg *globalConfig
	if global {
		gcfg = &globalConfig{Domain: "global", Cluster: "c1", Role: roleDirector}
	}
	bus, err := connect(ctx, rig.leafURL, Sender{AgentID: "operator", Workspace: "aae-orc", Team: "ops"}, gcfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(bus.close)
	s := &deafSeat{rig: rig, bus: bus, ljs: ljs, gjs: gjs, now: time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)}
	cfg := defaultCueConfig()
	cfg.Enabled = true
	s.c = newCue(cfg, busCueSource{bus},
		func(p map[string]any) { s.cues = append(s.cues, p) },
		func([]string, string) {},
		func() time.Time { return s.now },
		func() string { return "nonce" },
	)
	if v, ch := s.c.handshake("2025-11-25"); v != "2025-11-25" || !ch {
		t.Fatalf("handshake: got %q channel=%v", v, ch)
	}
	s.c.initialized()
	return s
}

func (s *deafSeat) step(d time.Duration) {
	s.now = s.now.Add(d)
	s.c.tick(context.Background())
}

func (s *deafSeat) local(t *testing.T, ctx context.Context, id string) {
	t.Helper()
	pubEnv(t, ctx, s.ljs, s.bus.inboxSubject("aae-orc", "ops", "operator"), id, "REQUEST", "local mail")
}

// cuesOfKind returns the cues of one kind; "" is the ordinary mail cue.
func (s *deafSeat) cuesOfKind(kind string) []map[string]any {
	var out []map[string]any
	for _, p := range s.cues {
		m, _ := p["meta"].(map[string]any)
		k, _ := m["kind"].(string)
		if k == kind {
			out = append(out, p)
		}
	}
	return out
}

const unreadKind = "global-unread"

func TestCueLocalMailWhenTheGlobalReadFails(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	s := newDeafSeat(t, ctx, true)
	if _, err := s.bus.globalReady(ctx); err != nil {
		t.Fatal(err)
	}
	s.step(time.Second)
	s.rig.stopHub()
	s.local(t, ctx, "l1")
	s.step(time.Minute)
	if got := s.cuesOfKind(""); len(got) != 1 {
		t.Fatalf("local mail waits and the global read fails: want one mail cue, got %d (%v)", len(got), s.cues)
	}
}

func TestCueSaysOnceThatTheGlobalSideIsUnread(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	s := newDeafSeat(t, ctx, true)
	if _, err := s.bus.globalReady(ctx); err != nil {
		t.Fatal(err)
	}
	s.step(time.Second)
	want := func(n int, when string) {
		t.Helper()
		if got := s.cuesOfKind(unreadKind); len(got) != n {
			t.Fatalf("%s: want %d global-unread notice(s) in all, got %d", when, n, len(got))
		}
	}

	s.rig.stopHub()
	s.step(time.Second)
	since := s.now
	s.step(4 * time.Minute)
	want(0, "4 minutes unread")
	s.step(time.Minute)
	want(1, "5 minutes unread")
	text, _ := s.cuesOfKind(unreadKind)[0]["content"].(string)
	for _, part := range []string{since.Format(time.RFC3339), "may be waiting"} {
		if !strings.Contains(text, part) {
			t.Errorf("the notice must say %q; got %q", part, text)
		}
	}
	s.step(2 * time.Hour)
	want(1, "the same outage, 2 hours later")

	s.rig.startHub()
	s.step(time.Second) // a good read re-arms
	s.rig.stopHub()
	s.step(time.Second)
	s.step(6 * time.Minute)
	want(2, "a second outage more than an hour after the first notice")

	s.rig.startHub()
	s.step(time.Second)
	s.rig.stopHub()
	s.step(time.Second)
	s.step(6 * time.Minute)
	want(2, "a third outage inside the hour")
	s.step(time.Hour)
	want(3, "the third outage, once an hour has passed")
}

// The hub is down when the seat starts, so the global tier never attaches. The
// seat has a global tier all the same.
func TestCueSaysTheGlobalSideIsUnreadWhenTheAttachFailed(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	s := newDeafSeat(t, ctx, true)
	s.rig.stopHub()
	if _, err := s.bus.globalReady(ctx); err == nil {
		t.Fatal("setup: the attach succeeded with the hub down")
	}
	s.step(time.Second)
	s.step(6 * time.Minute)
	if got := s.cuesOfKind(unreadKind); len(got) != 1 {
		t.Fatalf("want one global-unread notice, got %d", len(got))
	}
}

// A seat with no global tier is never told about one.
func TestCueSaysNothingGlobalWithoutAGlobalTier(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	s := newDeafSeat(t, ctx, false)
	s.rig.stopHub()
	s.step(time.Second)
	s.step(2 * time.Hour)
	if got := s.cuesOfKind(unreadKind); len(got) != 0 {
		t.Fatalf("no global tier, yet %d notice(s)", len(got))
	}
}

// linkProxy sits on the leaf link. While stalled it forwards nothing and
// keeps every socket open, as a link that drops packets does.
type linkProxy struct {
	mu      sync.Mutex
	cond    *sync.Cond
	stalled bool
	delay   time.Duration // added to each chunk, each way
	l       net.Listener
}

func (p *linkProxy) stall(v bool) {
	p.mu.Lock()
	p.stalled = v
	p.cond.Broadcast()
	p.mu.Unlock()
}

func (p *linkProxy) slow(d time.Duration) {
	p.mu.Lock()
	p.delay = d
	p.mu.Unlock()
}

// pipe forwards one direction, each chunk a fixed delay after it was read.
func (p *linkProxy) pipe(dst, src net.Conn) {
	type chunk struct {
		data []byte
		due  time.Time
	}
	q := make(chan chunk, 1024)
	go func() {
		defer func() { _, _ = dst.Close(), src.Close() }()
		for c := range q {
			time.Sleep(time.Until(c.due))
			p.mu.Lock()
			for p.stalled {
				p.cond.Wait()
			}
			p.mu.Unlock()
			if _, err := dst.Write(c.data); err != nil {
				break
			}
		}
		for range q { // drain, so the reader never blocks
		}
	}()
	defer close(q)
	buf := make([]byte, 32<<10)
	for {
		n, err := src.Read(buf)
		if n > 0 {
			p.mu.Lock()
			delay := p.delay
			p.mu.Unlock()
			q <- chunk{append([]byte(nil), buf[:n]...), time.Now().Add(delay)}
		}
		if err != nil {
			return
		}
	}
}

// proxiedSeat is a seat on a leaf whose link to the hub runs through a
// linkProxy. The returned JetStream publishes on the hub directly.
func proxiedSeat(t *testing.T, ctx context.Context) (*Bus, jetstream.JetStream, *linkProxy) {
	t.Helper()
	bin, err := exec.LookPath("nats-server")
	if err != nil {
		t.Skip("nats-server not on PATH")
	}
	dir := t.TempDir()
	hp, hl, lp := freePort(t), freePort(t), freePort(t)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &linkProxy{l: l}
	p.cond = sync.NewCond(&p.mu)
	t.Cleanup(func() { p.stall(false); _ = l.Close() })
	go func() {
		for {
			a, err := l.Accept()
			if err != nil {
				return
			}
			b, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", hl))
			if err != nil {
				_ = a.Close()
				continue
			}
			go p.pipe(b, a)
			go p.pipe(a, b)
		}
	}()
	rig := &leafRig{t: t, bin: bin,
		hubConf: filepath.Join(dir, "hub.conf"),
		hubURL:  fmt.Sprintf("nats://127.0.0.1:%d", hp),
		leafURL: fmt.Sprintf("nats://127.0.0.1:%d", lp)}
	leafConf := filepath.Join(dir, "leaf.conf")
	for path, body := range map[string]string{
		rig.hubConf: fmt.Sprintf("listen: 127.0.0.1:%d\njetstream { store_dir: %q, domain: global }\nleafnodes { listen: 127.0.0.1:%d }\n", hp, filepath.Join(dir, "hubjs"), hl),
		leafConf:    fmt.Sprintf("listen: 127.0.0.1:%d\njetstream { store_dir: %q, domain: leaf }\nleafnodes { remotes: [ { url: \"nats-leaf://%s\" } ] }\n", lp, filepath.Join(dir, "leafjs"), l.Addr()),
	} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	rig.hub = rig.run(rig.hubConf)
	rig.leaf = rig.run(leafConf)
	t.Cleanup(func() {
		for _, c := range []*exec.Cmd{rig.leaf, rig.hub} {
			_ = c.Process.Kill()
			_, _ = c.Process.Wait()
		}
	})
	rig.waitUp(rig.hubURL)
	rig.waitUp(rig.leafURL)
	rig.waitLink()
	rig.provision(ctx)
	bus, err := connect(ctx, rig.leafURL, Sender{AgentID: "operator", Workspace: "aae-orc", Team: "ops"},
		&globalConfig{Domain: "global", Cluster: "c1", Role: roleDirector})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(bus.close)
	if _, err := bus.globalReady(ctx); err != nil {
		t.Fatal(err)
	}
	return bus, directJS(t, rig.hubURL), p
}

// waitOnce is one tool wait, with the context a real tool call has: no
// deadline.
func waitOnce(t *testing.T, bus *Bus, secs int) (id, warn string, took time.Duration) {
	t.Helper()
	start := time.Now()
	res, err := toolWait(context.Background(), bus, json.RawMessage(fmt.Sprintf(`{"timeout_seconds":%d}`, secs)))
	took = time.Since(start)
	if err != nil {
		t.Fatalf("wait: %v", err)
	}
	out := res.(map[string]any)
	warn, _ = out["global_warning"].(string)
	if e, _ := out["message"].(*Envelope); e != nil {
		id = e.MessageID
	} else if b, _ := json.Marshal(out["message"]); string(b) != "null" {
		var m struct {
			ID string `json:"message_id"`
		}
		_ = json.Unmarshal(b, &m)
		id = m.ID
	}
	return id, warn, took
}

func TestWaitKeepsItsBudgetOnAStalledLink(t *testing.T) {
	old := durableCheckEvery
	durableCheckEvery = time.Hour
	defer func() { durableCheckEvery = old }()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	bus, hjs, link := proxiedSeat(t, ctx)

	link.stall(true)
	pubEnv(t, ctx, hjs, "global.director.inbox", "g1", "INFORM", "sent while the link is stalled")
	for _, secs := range []int{1, 8} {
		id, warn, took := waitOnce(t, bus, secs)
		if id != "" {
			t.Fatalf("setup: %s came through a stalled link", id)
		}
		if limit := time.Duration(secs)*time.Second + 2*time.Second; took > limit {
			t.Errorf("a %d s wait took %s, over %s", secs, took.Round(time.Millisecond), limit)
		}
		if warn == "" {
			t.Errorf("a %d s wait could not read the global side and said nothing", secs)
		}
	}

	link.stall(false)
	for i := 0; i < 5; i++ {
		if id, _, _ := waitOnce(t, bus, 5); id == "g1" {
			return
		}
	}
	t.Fatal("the message waiting behind the stalled link was not delivered by a later wait")
}

func TestShortWaitOnAHealthyLinkGivesNoWarning(t *testing.T) {
	old := durableCheckEvery
	durableCheckEvery = time.Millisecond
	defer func() { durableCheckEvery = old }()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	bus, _, _ := proxiedSeat(t, ctx)
	for i := 0; i < 10; i++ {
		if _, warn, _ := waitOnce(t, bus, 1); warn != "" {
			t.Fatalf("wait %d: false warning on a healthy link: %q", i, warn)
		}
	}
}

// A wait that hands back local mail still says that the global side is unread.
func TestWaitWithLocalMailCarriesTheGlobalWarning(t *testing.T) {
	old := durableCheckEvery
	durableCheckEvery = time.Millisecond
	defer func() { durableCheckEvery = old }()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	s := newDeafSeat(t, ctx, true)
	if _, err := s.bus.globalReady(ctx); err != nil {
		t.Fatal(err)
	}
	s.rig.stopHub()
	if _, warn, _ := waitOnce(t, s.bus, 8); warn == "" {
		t.Fatal("setup: the empty wait with the hub down gave no warning")
	}
	for _, id := range []string{"l1", "l2"} {
		s.local(t, ctx, id)
		got, warn, _ := waitOnce(t, s.bus, 8)
		if got != id {
			t.Fatalf("setup: want %s, got %q", id, got)
		}
		if warn == "" {
			t.Errorf("%s was returned with the global side unread and no warning", id)
		}
	}
}

// directJS is a JetStream handle on the hub itself, not through the link under
// test.
func directJS(t *testing.T, url string) jetstream.JetStream {
	t.Helper()
	nc, err := nats.Connect(url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(nc.Close)
	js, err := jetstream.NewWithDomain(nc, "global")
	if err != nil {
		t.Fatal(err)
	}
	return js
}

// The hub answers and only the roster read runs past its deadline. That is not
// a failed global read, however long it lasts.
func TestCueDoesNotCallALateRosterReadUnread(t *testing.T) {
	r := newSavedRosterRig(t)
	r.warm(t)
	r.mode.Store(rosterLate)
	now := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	var cues []map[string]any
	cfg := defaultCueConfig()
	cfg.Enabled = true
	c := newCue(cfg, busCueSource{r.bus},
		func(p map[string]any) { cues = append(cues, p) },
		func([]string, string) {},
		func() time.Time { return now },
		func() string { return "nonce" },
	)
	if v, ch := c.handshake("2025-11-25"); v != "2025-11-25" || !ch {
		t.Fatalf("handshake: got %q channel=%v", v, ch)
	}
	c.initialized()
	r.send(t, "drop1", "FOR alpha-supervisor\nnot for you")
	for _, d := range []time.Duration{time.Second, 6 * time.Minute, 6 * time.Minute} {
		now = now.Add(d)
		c.tick(r.ctx)
	}
	if r.reads.Load() == 0 {
		t.Fatal("setup: no tick read the roster")
	}
	for _, p := range cues {
		if m, _ := p["meta"].(map[string]any); m["kind"] == unreadKind {
			t.Fatalf("a late roster read was reported as an unread global side: %v", p["content"])
		}
	}
}

// A live cue rewrites every wait to one second. On a hub that answers, but
// always later than that, short waits must still get the mail in the end.
func TestShortWaitsGetGlobalMailFromALateHub(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	bus, hjs, link := proxiedSeat(t, ctx)
	link.slow(700 * time.Millisecond) // a round trip of 1.4 s
	pubEnv(t, ctx, hjs, "global.director.inbox", "g1", "INFORM", "over a slow link")
	raw := pushOnlyWaitArgs(json.RawMessage(`{"timeout_seconds":60}`))
	for i := 0; i < 6; i++ {
		res, err := toolWait(context.Background(), bus, raw)
		if err != nil {
			t.Fatalf("wait %d: %v", i, err)
		}
		t.Logf("wait %d: %.120v", i, res)
		if e, _ := res.(map[string]any)["message"].(*Envelope); e != nil && e.MessageID == "g1" {
			return
		}
	}
	t.Fatal("six one-second waits and the global message never arrived")
}

// cued returns a seat with the cue attached and one global message cued.
func cuedGlobal(t *testing.T, ctx context.Context) *deafSeat {
	t.Helper()
	s := newDeafSeat(t, ctx, true)
	s.bus.attachCue(s.c)
	if _, err := s.bus.globalReady(ctx); err != nil {
		t.Fatal(err)
	}
	pubEnv(t, ctx, s.gjs, "global.director.inbox", "g1", "REQUEST", "global mail")
	s.step(time.Second)
	if got := s.cuesOfKind(""); len(got) != 1 {
		t.Fatalf("setup: want one mail cue, got %d", len(got))
	}
	return s
}

func (s *deafSeat) mailCueCount(t *testing.T, want int, when string) {
	t.Helper()
	if got := s.cuesOfKind(""); len(got) != want {
		t.Fatalf("%s: want %d mail cue(s) in all, got %d", when, want, len(got))
	}
}

func (s *deafSeat) ticks(n int) {
	for i := 0; i < n; i++ {
		s.step(10 * time.Second)
	}
}

func TestCueNotRepeatedForKeptGlobalMailAfterAWait(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	s := cuedGlobal(t, ctx)
	s.rig.stopHub()
	s.wait(t, 1)
	s.ticks(3)
	s.mailCueCount(t, 1, "hub down after a wait")
}

func TestCueNotRepeatedForMailTakenJustBeforeTheOutage(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	s := cuedGlobal(t, ctx)
	if id := s.wait(t, 2); id != "g1" {
		t.Fatalf("setup: want g1, got %q", id)
	}
	s.rig.stopHub()
	s.ticks(3)
	s.mailCueCount(t, 1, "the mail was taken and the hub is down")

	s.rig.startHub()
	pubEnv(t, ctx, s.gjs, "global.director.inbox", "g2", "REQUEST", "arrives as the hub returns")
	s.ticks(3)
	s.mailCueCount(t, 2, "the hub is back with one new message and an unchanged count")
}

// successor gives the seat an inherited source, which takes the single wait
// down the path that reads its own waiting mail first.
func successor(b *Bus) {
	b.adopt.mu.Lock()
	b.adopt.fresh = append(b.adopt.fresh, &inheritSource{cons: b.cons(), pred: "pred"})
	b.adopt.mu.Unlock()
}

func TestSuccessorsOwnMailCarriesTheGlobalWarning(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	s := newDeafSeat(t, ctx, true)
	if _, err := s.bus.globalReady(ctx); err != nil {
		t.Fatal(err)
	}
	successor(s.bus)
	s.rig.stopHub()
	for _, id := range []string{"l1", "l2"} { // one in each tier order
		s.local(t, ctx, id)
		got, warn, _ := waitOnce(t, s.bus, 8)
		if got != id {
			t.Fatalf("setup: want %s, got %q", id, got)
		}
		if warn == "" {
			t.Errorf("%s was returned with the global side unread and no warning", id)
		}
	}
}

func TestBatchWithLocalMailKeepsItsBudgetOnAStalledLink(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	bus, _, link := proxiedSeat(t, ctx)
	link.stall(true)
	pubEnv(t, ctx, bus.js, bus.inboxSubject("aae-orc", "ops", "operator"), "l1", "INFORM", "local mail")
	start := time.Now()
	res, err := toolWait(context.Background(), bus, json.RawMessage(`{"timeout_seconds":1,"max":10}`))
	took := time.Since(start)
	if err != nil {
		t.Fatal(err)
	}
	out := res.(map[string]any)
	if out["count"] != 1 {
		t.Fatalf("setup: want the local message, got %v", out["count"])
	}
	if took > 3*time.Second {
		t.Errorf("a 1 s batch wait took %s", took.Round(time.Millisecond))
	}
	if warn, _ := out["global_warning"].(string); warn == "" {
		t.Error("the global side was unread and the batch said nothing")
	}
}

// A wait that did read the hub ends the cue's outage, so a later notice never
// dates from before it.
func TestAWaitThatReadsTheHubEndsTheCuesOutage(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	s := newDeafSeat(t, ctx, true)
	s.bus.attachCue(s.c)
	if _, err := s.bus.globalReady(ctx); err != nil {
		t.Fatal(err)
	}
	s.c.mu.Lock()
	s.c.outage.since = s.now
	s.c.mu.Unlock()
	waitOnce(t, s.bus, 1)
	s.c.mu.Lock()
	since := s.c.outage.since
	s.c.mu.Unlock()
	if !since.IsZero() {
		t.Errorf("the wait read the hub and the outage still dates from %s", since)
	}
}

// wait is one tool wait bracketed as the server brackets it for the cue.
func (s *deafSeat) wait(t *testing.T, secs int) string {
	t.Helper()
	s.c.waitBegin()
	defer s.c.waitEnd()
	id, _, _ := waitOnce(t, s.bus, secs)
	return id
}

// stalledHubSeat is a seat whose global tier is attached and whose link to the
// hub then stops forwarding, so a question stays open until the test lets go or
// the request ends by itself (hubCallCap, 5 s).
func stalledHubSeat(t *testing.T, ctx context.Context) (*Bus, *globalTier, *linkProxy) {
	t.Helper()
	bus, _, link := proxiedSeat(t, ctx)
	g, err := bus.globalReady(ctx)
	if err != nil {
		t.Fatal(err)
	}
	link.stall(true)
	return bus, g, link
}

func askWithin(ctx context.Context, b *Bus, d time.Duration) error {
	_, err := b.globalReady(withHubBudget(ctx, d))
	return err
}

// questionClosed waits until no question is open, for at most 6 s.
func questionClosed(t *testing.T, g *globalTier) {
	t.Helper()
	for end := time.Now().Add(6 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		g.mu.Lock()
		open := g.hub.ask != nil
		g.mu.Unlock()
		if !open {
			return
		}
	}
	t.Fatal("setup: the hub question is still open after 6 s")
}

// answerKept reports whether an answer is kept, without using it.
func answerKept(g *globalTier) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return !g.hub.lateAt.IsZero()
}

// The wait gives up first and the answer comes after: it is kept, for one wait.
func TestLateHubAnswerIsKeptForOneWait(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	bus, g, link := stalledHubSeat(t, ctx)
	if err := askWithin(ctx, bus, time.Second); err == nil {
		t.Fatal("setup: the wait heard a hub behind a stalled link")
	}
	link.stall(false)
	questionClosed(t, g)
	if _, ok := g.takeLate(); !ok {
		t.Fatal("the late answer was not kept")
	}
	if _, ok := g.takeLate(); ok {
		t.Error("the late answer was handed out twice")
	}
}

// doneWatch is a context that reports the first look at its Done channel.
type doneWatch struct {
	context.Context
	once    sync.Once
	waiting chan struct{}
}

func (d *doneWatch) Done() <-chan struct{} {
	d.once.Do(func() { close(d.waiting) })
	return d.Context.Done()
}

// A wait that joins an abandoned question and hears the answer has used it.
func TestHubAnswerTakenByAJoiningWaitIsNotKept(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	bus, g, link := stalledHubSeat(t, ctx)
	if err := askWithin(ctx, bus, time.Second); err == nil {
		t.Fatal("setup: the wait heard a hub behind a stalled link")
	}
	g.mu.Lock()
	first := g.hub.ask
	g.mu.Unlock()
	if first == nil {
		t.Fatal("setup: the first wait left no question open")
	}
	watch := &doneWatch{Context: ctx, waiting: make(chan struct{})}
	wctx := withHubBudget(watch, 5*time.Second)
	second := make(chan error, 1)
	go func() {
		_, err := bus.globalReady(wctx)
		second <- err
	}()
	// A wait looks at its context's Done only once it holds a question.
	select {
	case <-watch.waiting:
	case <-ctx.Done():
		t.Fatal("setup: the second wait never waited on a question")
	}
	g.mu.Lock()
	same := g.hub.ask == first
	g.mu.Unlock()
	if !same {
		t.Fatal("setup: the second wait is not on the first wait's question")
	}
	link.stall(false)
	if err := <-second; err != nil {
		t.Fatalf("setup: the joining wait: %v", err)
	}
	if _, ok := g.takeLate(); ok {
		t.Error("the joining wait used the answer and it is still kept for another")
	}
}

// A cancelled wait gives the question up, so its answer is kept.
func TestHubAnswerOfACancelledWaitIsKept(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	bus, g, link := stalledHubSeat(t, ctx)
	wctx, stop := context.WithCancel(ctx)
	time.AfterFunc(100*time.Millisecond, stop)
	if err := askWithin(wctx, bus, 5*time.Second); !errors.Is(err, context.Canceled) {
		t.Fatalf("setup: want a cancelled wait, got %v", err)
	}
	link.stall(false)
	questionClosed(t, g)
	if _, ok := g.takeLate(); !ok {
		t.Error("the answer to a cancelled wait's question was lost")
	}
}

// A cancelled wait that finds the answer already in keeps it with the time it
// came in, not the time of the cancelling.
func TestCancelledWaitDoesNotMakeAnOldAnswerYoung(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	s := newDeafSeat(t, ctx, true)
	g, err := s.bus.globalReady(ctx)
	if err != nil {
		t.Fatal(err)
	}
	a := &hubAsk{done: make(chan struct{}), at: time.Now().Add(-10 * time.Second)}
	close(a.done)
	if answered, err := g.settle(a, false); !answered || err != nil {
		t.Fatalf("setup: answered=%v err=%v", answered, err)
	}
	if at, ok := g.takeLate(); ok {
		t.Errorf("an answer 10 s old was used, dated %s", at)
	}
}

// A kept answer that is older than the cue's last failed read says nothing
// about the outage that read saw.
func TestKeptHubAnswerDoesNotEndALaterOutage(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	bus, g, link := stalledHubSeat(t, ctx)
	now := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	cfg := defaultCueConfig()
	cfg.Enabled = true
	c := newCue(cfg, busCueSource{bus}, func(map[string]any) {}, func([]string, string) {},
		func() time.Time { return now }, func() string { return "nonce" })
	bus.attachCue(c)
	if err := askWithin(ctx, bus, time.Second); err == nil {
		t.Fatal("setup: the wait heard a hub behind a stalled link")
	}
	link.stall(false)
	questionClosed(t, g)
	time.Sleep(10 * time.Millisecond)
	c.mu.Lock()
	c.noteGlobalRead(&globalUnreadError{err: errors.New("the read failed")}, now)
	c.mu.Unlock()
	if err := askWithin(ctx, bus, time.Second); err != nil {
		t.Fatalf("setup: the wait did not use the kept answer: %v", err)
	}
	c.mu.Lock()
	since := c.outage.since
	c.mu.Unlock()
	if !since.Equal(now) {
		t.Errorf("an answer from before the failed read moved the outage's start to %s", since)
	}
}

// The answer is in before the wait gives up, and the wait sees it is done for
// and the answer at once. Either it takes the answer or the answer is kept.
func TestHubAnswerThatLandsAsAWaitGivesUpIsNotLost(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	s := newDeafSeat(t, ctx, true)
	g, err := s.bus.globalReady(ctx)
	if err != nil {
		t.Fatal(err)
	}
	gone, stop := context.WithCancel(ctx)
	stop()
	lost := 0
	for i := 0; i < 100; i++ {
		a := &hubAsk{done: make(chan struct{}), at: time.Now()}
		close(a.done)
		g.mu.Lock()
		g.hub.ask = a
		g.mu.Unlock()
		err := askWithin(gone, s.bus, 5*time.Second)
		g.mu.Lock()
		g.hub.ask = nil
		g.mu.Unlock()
		if _, kept := g.takeLate(); err != nil && !kept {
			lost++
		}
	}
	if lost > 0 {
		t.Errorf("%d of 100 answers were neither taken nor kept", lost)
	}
}

// A kept answer says nothing about the link seconds later.
func TestOldLateHubAnswerDoesNotStandForTheHub(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	bus, g, link := stalledHubSeat(t, ctx)
	wait := json.RawMessage(`{"timeout_seconds":1}`)
	if _, err := toolWait(context.Background(), bus, wait); err != nil {
		t.Fatal(err)
	}
	link.stall(false)
	questionClosed(t, g)
	if !answerKept(g) {
		t.Fatal("setup: no answer was kept")
	}
	link.stall(true)
	time.Sleep(6 * time.Second)
	res, err := toolWait(context.Background(), bus, wait)
	if err != nil {
		t.Fatal(err)
	}
	if warn, _ := res.(map[string]any)["global_warning"].(string); warn == "" {
		t.Errorf("the link is dead and the wait said nothing: %v", res)
	}
}

// Only a fresh answer from the hub ends the cue's outage. A later step of the
// same wait has heard nothing new.
func TestALaterStepOfAWaitDoesNotEndTheCuesOutage(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	s := newDeafSeat(t, ctx, true)
	s.bus.attachCue(s.c)
	if _, err := s.bus.globalReady(ctx); err != nil {
		t.Fatal(err)
	}
	wctx := withHubBudget(ctx, 5*time.Second)
	if _, err := s.bus.globalReady(wctx); err != nil {
		t.Fatal(err)
	}
	s.c.mu.Lock()
	s.c.outage.since = s.now
	s.c.mu.Unlock()
	if _, err := s.bus.globalReady(wctx); err != nil {
		t.Fatal(err)
	}
	s.c.mu.Lock()
	since := s.c.outage.since
	s.c.mu.Unlock()
	if !since.Equal(s.now) {
		t.Errorf("a step that asked the hub nothing moved the outage's start to %s", since)
	}
}
