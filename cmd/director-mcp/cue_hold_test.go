package main

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestHoldFromEnvRefusesABadValueInOneLine(t *testing.T) {
	const def = 300 * time.Second
	for _, tc := range []struct {
		in      string
		want    time.Duration
		refused bool
	}{
		{"", def, false}, {"3600", time.Hour, false}, {" 30 ", 30 * time.Second, false}, {"86400", 24 * time.Hour, false},
		{"29", def, true}, {"86401", def, true}, {"-5", def, true}, {"5m", def, true}, {"600.5", def, true}, {"many", def, true},
	} {
		var lines []string
		got := holdFromEnv(tc.in, def, func(f string, a ...any) { lines = append(lines, fmt.Sprintf(f, a...)) })
		if got != tc.want || (len(lines) == 1) != tc.refused || len(lines) > 1 {
			t.Errorf("%q: hold %s with %d lines, want %s, refused %v", tc.in, got, len(lines), tc.want, tc.refused)
		}
	}
}

func TestHoldAndStrictAreOffByDefault(t *testing.T) {
	t.Setenv(envCueHold, "")
	t.Setenv(envCueStrict, "")
	cfg := loadCueConfig()
	if cfg.Hold != 300*time.Second || cfg.Strict {
		t.Fatalf("hold %s strict %v, want 300s and false", cfg.Hold, cfg.Strict)
	}
	t.Setenv(envCueHold, "3600")
	t.Setenv(envCueStrict, "1")
	cfg = loadCueConfig()
	if cfg.Hold != time.Hour || !cfg.Strict || cfg.Window != 300*time.Second {
		t.Fatalf("hold %s strict %v window %s, want 1h, true and the window unchanged", cfg.Hold, cfg.Strict, cfg.Window)
	}
}

func TestStrictRuleWakesOnlyForItsFourCases(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	at := func(d time.Duration) string { return now.Add(d).Format(time.RFC3339) }
	c := &cue{cfg: cueConfig{Strict: true, Hold: time.Hour}}
	for _, tc := range []struct {
		name, perf, replyBy, wake, body string
		want                            bool
	}{
		{name: "wake now", perf: "INFORM", wake: "now", want: true},
		{name: "failure", perf: "FAILURE", want: true},
		{name: "query due inside the hold", perf: "QUERY", replyBy: at(30 * time.Minute), want: true},
		{name: "request already due", perf: "REQUEST", replyBy: at(-time.Minute), want: true},
		{name: "request due after the hold", perf: "REQUEST", replyBy: at(2 * time.Hour)},
		{name: "request with no reply_by", perf: "REQUEST"},
		{name: "query with no reply_by", perf: "QUERY"},
		{name: "inform due inside the hold", perf: "INFORM", replyBy: at(time.Minute), want: true},
		{name: "cfp past its reply_by", perf: "CFP", replyBy: at(-time.Minute), want: true},
		{name: "inform due after the hold", perf: "INFORM", replyBy: at(2 * time.Hour)},
		{name: "a gate line without wake now", perf: "INFORM", body: "MERGE RECOMMENDED director#1"},
		{name: "cancel", perf: "CANCEL"},
		{name: "unreadable reply_by fails open", perf: "INFORM", replyBy: "soon", want: true},
		{name: "unknown performative fails open", perf: "SHOUT", want: true},
	} {
		it := classEnvItem("local", 1, tc.perf, "m")
		it.Env.ReplyBy, it.Env.Wake = tc.replyBy, tc.wake
		if tc.body != "" {
			it.Env.Content.Data = tc.body
		}
		if got := c.wakesNow(classAct, it, now); got != tc.want {
			t.Errorf("%s: wakes %v, want %v", tc.name, got, tc.want)
		}
	}
	if !c.wakesNow(classRoutine, summaryItem{Tier: "local", Seq: 1}, now) {
		t.Error("a message the peek could not decode must fail open")
	}
	off := &cue{cfg: cueConfig{Hold: time.Hour}}
	if !off.wakesNow(classAct, classEnvItem("local", 1, "REQUEST", "m"), now) || off.wakesNow(classRoutine, classEnvItem("local", 1, "INFORM", "m"), now) {
		t.Error("with the strict rule off the class alone decides")
	}
}

func strictRig(t *testing.T) *classRig {
	r := newClassRig(t, true)
	r.c.cfg.Strict, r.c.cfg.Hold = true, time.Hour
	return r
}

func (r *classRig) since() int { return int(r.now.Sub(r.t0) / time.Second) }

func TestStrictHoldCuesAtItsEndAndNotBefore(t *testing.T) {
	r := strictRig(t)
	r.arrive("REQUEST", "a")
	var at []int
	r.tickTo(3700, &at)
	if len(at) != 1 || at[0] < 3600 || at[0] > 3610 {
		t.Fatalf("cues at %v, want one just after 3600", at)
	}
}

func TestAWakeCarriesAllHeldMailAndNoneIsCuedAgain(t *testing.T) {
	r := strictRig(t)
	r.arrive("REQUEST", "a")
	r.arrive("INFORM", "b")
	r.step(10 * time.Second)
	if n := len(r.mailCues()); n != 0 {
		t.Fatalf("%d cues for held mail, want none", n)
	}
	r.arrive("FAILURE", "c")
	r.step(10 * time.Second)
	cues := r.mailCues()
	if len(cues) != 1 || cues[0]["meta"].(map[string]any)["count"] != "3" {
		t.Fatalf("cues %v, want one covering all 3", cues)
	}
	if len(r.c.cs.held) != 0 {
		t.Fatalf("%d still held after the cue", len(r.c.cs.held))
	}
}

func TestARestartWithMailHeldCuesIt(t *testing.T) {
	r := strictRig(t)
	r.src.floorMap = map[string]uint64{"local": 2} // both were waiting when this shim started
	r.arrive("INFORM", "a")
	r.arrive("INFORM", "b")
	r.step(10 * time.Second)
	cues := r.mailCues()
	if len(cues) != 1 || cues[0]["meta"].(map[string]any)["count"] != "2" {
		t.Fatalf("cues %v, want one at once covering both", cues)
	}
}

func TestMailPastThePeekLimitIsNotHeld(t *testing.T) {
	r := strictRig(t)
	r.arrive("INFORM", "a")
	r.src.n = cueWaitingLimit + 3 // more waiting than the peek showed
	r.step(10 * time.Second)
	if len(r.mailCues()) != 1 {
		t.Fatal("arrivals the peek did not show must cue at once")
	}
}

func TestAReplyByThatPassesDuringTheHoldIsStillDelivered(t *testing.T) {
	r := strictRig(t)
	r.arrive("INFORM", "a")
	r.src.items[0].Env.ReplyBy = r.now.Add(10 * time.Minute).Format(time.RFC3339)
	var at []int
	r.tickTo(3700, &at)
	if len(at) != 1 || at[0] > 3610 {
		t.Fatalf("cues at %v, want one by the end of the hold", at)
	}
}

func TestAClockSetBackEndsTheHold(t *testing.T) {
	r := strictRig(t)
	r.arrive("INFORM", "a")
	r.step(10 * time.Second)
	r.step(-2 * time.Hour)
	r.step(10 * time.Second)
	if len(r.mailCues()) != 1 {
		t.Fatalf("%d cues after the clock went back, want 1", len(r.mailCues()))
	}
}

func TestALongHoldDoesNotReadAsStalled(t *testing.T) {
	cfg := defaultCueConfig()
	cfg.Hold = time.Hour
	if got := cfg.stalledAfter(); got != 10*time.Minute {
		t.Errorf("class-aware off: stalled after %s, want 10m", got)
	}
	cfg.ClassAware = true
	if got := cfg.stalledAfter(); got != 2*time.Hour {
		t.Errorf("class-aware on: stalled after %s, want 2h", got)
	}
	hold, huge := 3600.0, 1e12
	if got := boundFor(&hold, 10*time.Minute); got != 2*time.Hour {
		t.Errorf("a published hold: bound %s, want 2h", got)
	}
	if got := boundFor(&huge, 10*time.Minute); got != 48*time.Hour {
		t.Errorf("an absurd hold: bound %s, want 48h", got)
	}
	if got := boundFor(nil, 10*time.Minute); got != 10*time.Minute {
		t.Errorf("no hold published: bound %s, want the reader's own", got)
	}
	if flags := flagsOfAgeOnly(map[string]any{"oldest_pending_s": 900.0, "hold_s": 3600.0}); len(flags) != 0 {
		t.Errorf("a holding seat 900 s old is flagged %v", flags)
	}
}

func TestBrokerStrictWaitWithNoMaxReturnsEverything(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	t.Setenv("DIRECTOR_STATE", t.TempDir())
	t.Setenv("RELAY_LOG", filepath.Join(t.TempDir(), "none.md"))
	url := startScratchServer(t)
	_, js := provision(t, ctx, url)
	bus, err := connect(ctx, url, Sender{AgentID: "operator", Workspace: "aae-orc", Team: "ops"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer bus.close()
	mine := "agent.aae-orc.ops.operator.inbox"
	send := func(prefix string, n int, body string) {
		for i := range n {
			pubEnv(t, ctx, js, mine, fmt.Sprintf("%s%d", prefix, i), "INFORM", body)
		}
	}
	send("a", 3, "status: x")

	// Off, a wait with no max keeps returning one message in the single shape.
	m := drainJSON(t, ctx, bus, `{"timeout_seconds":2}`)
	if m["message"] == nil || m["messages"] != nil {
		t.Fatalf("strict off: want the single shape, got %v", m)
	}

	bus.strictDrain = true
	bus.classifier().noteHeld(classKey{"local", 2}, time.Now().Add(-time.Minute))
	m = drainJSON(t, ctx, bus, `{"timeout_seconds":2}`)
	if got := len(drainMessages(t, m)); got != 2 {
		t.Fatalf("strict: %d messages, want both that were left", got)
	}
	if m["held"] != float64(1) || m["oldest_held_s"].(float64) < 59 {
		t.Errorf("held %v oldest_held_s %v, want 1 and about 60", m["held"], m["oldest_held_s"])
	}

	// Large mail stops at the size budget and says what is left.
	send("b", 8, strings.Repeat("x", 20000))
	m = drainJSON(t, ctx, bus, `{"timeout_seconds":2}`)
	got := len(drainMessages(t, m))
	if got < 1 || got > 4 {
		t.Fatalf("large mail: %d messages in one result, want the size budget to stop it", got)
	}
	if left := m["remaining"].(map[string]any)["local"]; left != float64(8-got) {
		t.Errorf("remaining %v, want %d", left, 8-got)
	}
}

// Mail that was cued at once is judged by the old bound, not by the hold.
func TestACuedMessageReadsStalledAtTheOldBoundUnderALongHold(t *testing.T) {
	r := strictRig(t)
	r.arrive("INFORM", "held")
	r.step(11 * time.Minute)
	if _, _, stalled := r.c.presenceAt(11*time.Minute, true, ""); stalled {
		t.Fatal("held mail 11 minutes old reads stalled under a one hour hold")
	}
	r.arrive("FAILURE", "f")
	r.step(10 * time.Second)
	r.step(11 * time.Minute)
	if state, _, stalled := r.c.presenceAt(11*time.Minute, true, ""); !stalled {
		t.Errorf("a FAILURE cued 11 minutes ago and unread reads %s, want stalled", state)
	}
}

// A repeated cue covers the mail held since the first one.
func TestARepeatedCueCoversMailHeldSince(t *testing.T) {
	r := strictRig(t)
	r.arrive("FAILURE", "f")
	r.step(10 * time.Second)
	r.arrive("INFORM", "later")
	r.step(10 * time.Second)
	r.step(5 * time.Minute)
	cues := r.mailCues()
	if len(cues) != 2 || cues[1]["meta"].(map[string]any)["count"] != "2" {
		t.Errorf("cues %v, want a second one covering 2", cues)
	}
	if n := len(r.c.cs.held); n != 0 {
		t.Errorf("%d still held after the repeated cue", n)
	}
}

func TestAnExplicitMaxIsNotNoMax(t *testing.T) {
	for raw, unset := range map[string]bool{`{}`: true, `{"max":0}`: false, `{"max":-1}`: false, `{"max":3}`: false, `{"max":null}`: false, `{"max":"1"}`: false, `{"max":1.5}`: false} {
		if got := parseWaitArgs([]byte(raw)).MaxUnset; got != unset {
			t.Errorf("%s: no max %v, want %v", raw, got, unset)
		}
	}
}

// drop removes the oldest n waiting messages, as a read or an expiry does.
func (r *classRig) drop(n int) {
	r.src.items = r.src.items[n:]
	r.src.n = uint64(len(r.src.items))
}

func (r *classRig) stalled(age time.Duration) bool {
	_, _, s := r.c.presenceAt(age, true, "")
	return s
}

func TestHeldMailAfterAReadDoesNotReadStalled(t *testing.T) {
	r := strictRig(t)
	r.arrive("FAILURE", "f")
	r.step(10 * time.Second)
	r.c.waitBegin()
	r.drop(1)
	r.c.waitEnd()
	// The tick after the wait sees nothing left; the routine mail comes later.
	r.step(time.Second)
	r.arrive("INFORM", "held")
	r.step(10 * time.Second)
	r.step(11 * time.Minute)
	if r.stalled(11 * time.Minute) {
		t.Error("held mail on a seat that read its cued mail reads stalled")
	}
}

func TestASummaryDoesNotHideUnreadCuedMail(t *testing.T) {
	r := strictRig(t)
	r.arrive("FAILURE", "f")
	r.step(10 * time.Second)
	r.c.answered()
	r.step(11 * time.Minute)
	if !r.stalled(11 * time.Minute) {
		t.Error("a FAILURE only summarized, 11 minutes on, does not read stalled")
	}
}

func TestPartOfTheCuedMailLeavingKeepsTheRestAging(t *testing.T) {
	r := strictRig(t)
	r.arrive("FAILURE", "a")
	r.arrive("FAILURE", "b")
	r.step(10 * time.Second)
	r.drop(1)
	r.step(11 * time.Minute)
	if !r.stalled(11 * time.Minute) {
		t.Error("the cued message still waiting does not read stalled")
	}
	// Once the oldest waiting is younger than the cue, the cued mail has gone.
	if r.stalled(10*time.Minute + time.Second) {
		t.Error("mail newer than the cue reads stalled at the cued bound")
	}
}

func TestAWaitThatTakesOneOfSeveralCuedMessagesDoesNotHideTheRest(t *testing.T) {
	r := strictRig(t)
	r.arrive("FAILURE", "a")
	r.arrive("FAILURE", "b")
	r.step(10 * time.Second)
	r.c.waitBegin()
	r.drop(1)
	r.c.waitEnd()
	r.step(30 * time.Second)
	r.step(11 * time.Minute)
	if !r.stalled(12 * time.Minute) {
		t.Error("the message the wait left does not read stalled")
	}
}

// realHoldRig is a director seat's cue at the numbers it runs with: class-aware
// and strict, a 1800 s hold, and the self-test answered.
func realHoldRig(t *testing.T) *classRig {
	r := newClassRig(t, true)
	r.c.cfg.Strict, r.c.cfg.Hold = true, 1800*time.Second
	r.c.ack("nonce1")
	return r
}

func (r *classRig) reads(t *testing.T, age time.Duration, want, when string) {
	t.Helper()
	if state, reason, _ := r.c.presenceAt(age, true, ""); state != want {
		t.Errorf("%s: reads %s (%s), want %s", when, state, reason, want)
	}
}

func TestRealHoldMailNotYetCuedReadsStalledOnlyAtTwiceTheHold(t *testing.T) {
	r := realHoldRig(t)
	r.arrive("INFORM", "held")
	r.step(10 * time.Second)
	if n := len(r.mailCues()); n != 0 {
		t.Fatalf("%d cues for held mail, want none", n)
	}
	r.reads(t, 31*time.Minute, cueStateLive, "held mail 31 minutes old")
	r.reads(t, 59*time.Minute, cueStateLive, "held mail 59 minutes old")
	r.reads(t, 60*time.Minute, cueStateStalled, "held mail 60 minutes old")
}

func TestRealHoldMailCuedAtTheHoldsEndAndUnreadReadsStalledTenMinutesLater(t *testing.T) {
	r := realHoldRig(t)
	r.arrive("INFORM", "held")
	cuedAt := 0
	tickTo := func(seconds int) {
		for r.since() < seconds {
			r.step(10 * time.Second)
			if cuedAt == 0 && len(r.mailCues()) > 0 {
				cuedAt = r.since()
			}
		}
	}
	tickTo(39 * 60)
	if cuedAt < 30*60 || cuedAt > 30*60+10 {
		t.Fatalf("first cue at %d s, want the hold's end at 1800 s", cuedAt)
	}
	r.reads(t, 39*time.Minute, cueStateLive, "cued mail 39 minutes from arrival")
	tickTo(41 * 60)
	r.reads(t, 41*time.Minute, cueStateStalled, "cued mail 41 minutes from arrival")
}

func TestRealHoldIdleSeatWithNoMailReadsLiveForADay(t *testing.T) {
	r := realHoldRig(t)
	for minute := 1; minute <= 24*60; minute++ {
		r.step(time.Minute)
		if state, reason, _ := r.c.presenceAt(0, true, ""); state != cueStateLive {
			t.Fatalf("idle at minute %d: reads %s (%s), want live", minute, state, reason)
		}
	}
	if n := len(r.mailCues()); n != 0 {
		t.Errorf("%d mail cues with no mail", n)
	}
}
