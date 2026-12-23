package main

import (
	"encoding/json"
	"os"
	"strconv"
	"testing"
	"time"
)

// The director seat wakes only for mail that needs an act (director#875 item 1):
// the class-aware cue is on for it, and an AGREE that only confirms waits.

func TestClassAwareCueDefaultsOnForTheGlobalDirectorSeat(t *testing.T) {
	cases := []struct {
		name, globalRole, role, class string // class "" leaves DIRECTOR_CUE_CLASS unset
		want                          bool
	}{
		{"global director, unset", "director", "", "", true},
		{"global director, turned off", "director", "", "0", false},
		{"global director, turned on", "director", "", "1", true},
		{"global supervisor, unset", "supervisor", "", "", false},
		{"global supervisor, turned on", "supervisor", "", "1", true},
		{"local director role only", "", "director", "", false},
		{"no role", "", "", "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("DIRECTOR_GLOBAL_ROLE", c.globalRole)
			t.Setenv("DIRECTOR_ROLE", c.role)
			t.Setenv("DIRECTOR_CUE_CLASS", c.class)
			if c.class == "" {
				os.Unsetenv("DIRECTOR_CUE_CLASS")
			}
			if got := loadCueConfig().ClassAware; got != c.want {
				t.Fatalf("ClassAware = %v, want %v", got, c.want)
			}
		})
	}
}

func TestClassifyConfirmingAgreeIsRoutine(t *testing.T) {
	future := classifyNow.Add(time.Hour).Format(time.RFC3339)
	past := classifyNow.Add(-time.Minute).Format(time.RFC3339)
	cases := []struct {
		name, sent, inReplyTo, body, replyBy string // sent "" records nothing
		want                                 msgClass
	}{
		{"first reply to a REQUEST", "REQUEST", "ASK", "reviewing at this head", "", classRoutine},
		{"first reply to a QUERY", "QUERY", "ASK", "ok", "", classRoutine},
		{"reply to an id never recorded", "", "ASK", "ok", "", classRoutine},
		{"reply with a future reply_by", "REQUEST", "ASK", "ok", future, classRoutine},
		{"body has a GATE line", "REQUEST", "ASK", "moved\nGATE ArcavenAE/director#9 @def draft", "", classAct},
		{"body has a WORD line", "REQUEST", "ASK", "WORD ArcavenAE/director#9@def", "", classAct},
		{"reply_by already passed", "REQUEST", "ASK", "ok", past, classAct},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cls := newClassifier()
			if c.sent != "" {
				cls.noteSent("ASK", c.sent)
			}
			got := cls.classify("local", 1, classifyEnvReply(t, "AGREE", c.body, c.replyBy, c.inReplyTo), classifyNow)
			if got != c.want {
				t.Fatalf("classify = %q, want %q", got, c.want)
			}
		})
	}
}

func TestClassifyAgreeThatAsksToWakeNowIsAct(t *testing.T) {
	cls := newClassifier()
	cls.noteSent("ASK", "REQUEST")
	wake, err := json.Marshal(Envelope{SchemaVersion: 1, MessageID: "01WAKE", Performative: "AGREE",
		InReplyTo: "ASK", Wake: wakeNow, Content: Content{Type: "text", Data: "head moved"}})
	if err != nil {
		t.Fatal(err)
	}
	// The quiet AGREE is routine and leaves the ask open.
	if got := cls.classify("local", 1, classifyEnvReply(t, "AGREE", "ok", "", "ASK"), classifyNow); got != classRoutine {
		t.Errorf("AGREE without wake is %q, want routine", got)
	}
	// The sender's raise to the same ask still wakes.
	if got := cls.classify("local", 2, wake, classifyNow); got != classAct {
		t.Errorf("AGREE with wake now is %q, want act", got)
	}
}

// A confirming AGREE is not the answer, so the answer after it is still the
// first reply to the ask and wakes the seat.
func TestClassifyConfirmingAgreeLeavesTheAskOpen(t *testing.T) {
	cls := newClassifier()
	cls.noteSent("ASK", "REQUEST")
	cls.classify("local", 1, classifyEnvReply(t, "AGREE", "reviewing at this head", "", "ASK"), classifyNow)
	got := cls.classify("local", 2, classifyEnvReply(t, "INFORM", "pass at this head", "", "ASK"), classifyNow)
	if got != classAct {
		t.Fatalf("the answer after a confirming AGREE is %q, want act", got)
	}
}

func TestClassAwareConfirmingAgreeWaitsAndTheAnswerCues(t *testing.T) {
	r := newClassRig(t, true)
	r.c.cls.noteSent("ASK", "REQUEST")
	reply := func(perf, id string) {
		r.seq++
		it := classEnvItem("local", r.seq, perf, id)
		it.Env.InReplyTo = "ASK"
		r.src.items = append(r.src.items, it)
		r.src.n = uint64(len(r.src.items))
		r.src.oldest = metaOf(r.src.items[0].Env)
	}
	var at []int
	reply("AGREE", "agree1")
	r.tickTo(60, &at)
	if len(at) != 0 {
		t.Fatalf("a confirming AGREE cued at %v, want it held", at)
	}
	reply("INFORM", "verdict1")
	r.tickTo(60+int(r.c.cfg.Floor/time.Second), &at)
	cues := r.mailCues()
	if len(cues) != 1 {
		t.Fatalf("want one cue for the answer within Floor, got %d at %v", len(cues), at)
	}
	if m := meta(t, cues[0]); m["message_id"] != "verdict1" {
		t.Fatalf("the cue names %v, want the answer verdict1", m)
	}
}

// datedRig is a class rig whose seat does not drain, so what stays held can
// still be seen. dated adds held mail whose reply_by is due seconds after t0.
func datedRig(t *testing.T) (r *classRig, dated func(perf, id string, due int), tickTo func(int)) {
	t.Helper()
	r = newClassRig(t, true)
	r.c.cls.noteSent("ASK", "REQUEST")
	dated = func(perf, id string, due int) {
		r.arrive(perf, id)
		it := r.src.items[len(r.src.items)-1]
		// A confirming AGREE answers the ask and is still held; the INFORM
		// replies to nothing, since a first reply would be act at once.
		if perf == "AGREE" {
			it.Env.InReplyTo = "ASK"
		}
		it.Env.ReplyBy = r.t0.Add(time.Duration(due) * time.Second).Format(time.RFC3339)
	}
	tickTo = func(offset int) {
		for int(r.now.Sub(r.t0)/time.Second) < offset {
			r.step(time.Second)
		}
	}
	return r, dated, tickTo
}

// wantNamedCues checks that the mail cues so far name ids in order, each
// counting one message.
func wantNamedCues(t *testing.T, r *classRig, when string, ids ...string) {
	t.Helper()
	cues := r.mailCues()
	if len(cues) != len(ids) {
		t.Fatalf("%s: %d cues, want %d %v", when, len(cues), len(ids), ids)
	}
	for i, id := range ids {
		if m := meta(t, cues[i]); m["message_id"] != id || m["count"] != "1" {
			t.Fatalf("%s: cue %d is %v, want %s with count 1", when, i, m, id)
		}
	}
}

// Held mail with a reply_by inside the window is act once that time passes, so
// it is cued on the next poll, once. Mail held beside it keeps waiting for the
// window.
func TestClassAwareHeldMailIsCuedWhenItsReplyByPasses(t *testing.T) {
	for _, perf := range []string{"AGREE", "INFORM"} {
		t.Run(perf, func(t *testing.T) {
			r, dated, tickTo := datedRig(t)
			r.arrive("INFORM", "plain")
			r.step(time.Second)
			dated(perf, "dated", 60)

			tickTo(60)
			wantNamedCues(t, r, "at reply_by")
			tickTo(61)
			wantNamedCues(t, r, "next poll", "dated")
			tickTo(300)
			wantNamedCues(t, r, "before the window ends", "dated")
			tickTo(301)
			wantNamedCues(t, r, "window end", "dated", "plain")
			tickTo(320)
			wantNamedCues(t, r, "after the window", "dated", "plain")
		})
	}
}

func TestClassAwareRaisedMailHeldFirstLeavesTheRestForTheWindow(t *testing.T) {
	r, dated, tickTo := datedRig(t)
	dated("AGREE", "dated", 60)
	r.step(time.Second)
	r.arrive("INFORM", "plain")

	tickTo(61)
	wantNamedCues(t, r, "next poll", "dated")
	tickTo(300)
	wantNamedCues(t, r, "before the window ends", "dated")
	tickTo(301)
	wantNamedCues(t, r, "window end", "dated", "plain")
}

// With nothing left held after a raise, the next routine message gets a full
// window of its own.
func TestClassAwareMailHeldAfterARaiseGetsItsOwnWindow(t *testing.T) {
	r, dated, tickTo := datedRig(t)
	dated("AGREE", "dated", 60)
	tickTo(61)
	wantNamedCues(t, r, "next poll", "dated")
	r.c.answered()
	tickTo(199)
	r.arrive("INFORM", "later")
	tickTo(499)
	wantNamedCues(t, r, "inside the new window", "dated")
	tickTo(500)
	wantNamedCues(t, r, "new window end", "dated", "later")
}

// A wait that ends without delivering held mail cues it once. That cue covers
// the message, so it is not cued again when its reply_by passes or when the
// window it was held in ends. Mail arriving afterwards is held as usual.
func TestClassAwareHeldMailCuedAfterAWaitIsNotCuedAgain(t *testing.T) {
	cases := []struct {
		name string
		due  int // reply_by of the message the wait leaves behind; 0 for none
	}{
		{"with a reply_by", 60},
		{"without a reply_by", 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r, dated, tickTo := datedRig(t)
			r.arrive("INFORM", "delivered")
			if c.due > 0 {
				dated("INFORM", "left", c.due)
			} else {
				r.arrive("INFORM", "left")
			}
			tickTo(10)
			wantNamedCues(t, r, "both held")

			r.c.waitBegin()
			r.src.items = r.src.items[1:]
			r.src.n = uint64(len(r.src.items))
			r.src.oldest = metaOf(r.src.items[0].Env)
			tickTo(12)
			r.c.waitEnd()
			tickTo(13)
			wantNamedCues(t, r, "after the wait", "left")
			r.c.answered() // the seat saw the cue and has not read the mail

			tickTo(320)
			wantNamedCues(t, r, "past reply_by and the old window", "left")

			r.arrive("INFORM", "later")
			tickTo(620)
			wantNamedCues(t, r, "inside the new window", "left")
			tickTo(621)
			wantNamedCues(t, r, "new window end", "left", "later")
		})
	}
}

// The cue after a broker reconnect covers everything waiting, held mail
// included, so none of it is cued again.
func TestClassAwareHeldMailCuedAfterAReconnectIsNotCuedAgain(t *testing.T) {
	r, dated, tickTo := datedRig(t)
	r.arrive("INFORM", "plain")
	dated("INFORM", "dated", 60)
	tickTo(10)
	wantNamedCues(t, r, "both held")

	r.c.reconnected()
	tickTo(11)
	wantOneCueForBoth := func(when string) {
		t.Helper()
		cues := r.mailCues()
		if len(cues) != 1 {
			t.Fatalf("%s: %d cues, want 1", when, len(cues))
		}
		if m := meta(t, cues[0]); m["count"] != "2" {
			t.Fatalf("%s: cue is %v, want count 2", when, m)
		}
	}
	wantOneCueForBoth("after the reconnect")
	r.c.answered() // the seat saw the cue and has not read the mail

	tickTo(320)
	wantOneCueForBoth("past reply_by and the old window")

	r.arrive("INFORM", "later")
	tickTo(620)
	wantOneCueForBoth("inside the new window")
	tickTo(621)
	cues := r.mailCues()
	if len(cues) != 2 {
		t.Fatalf("new window end: %d cues, want 2", len(cues))
	}
	if m := meta(t, cues[1]); m["message_id"] != "later" || m["count"] != "1" {
		t.Fatalf("new window end: cue is %v, want later with count 1", m)
	}
}

// A reply_by that passes while the broker is away is seen on the same poll as
// the reconnect. The message is counted once.
func TestClassAwareReconnectAndRaiseOnOnePollCountsOnce(t *testing.T) {
	r, dated, tickTo := datedRig(t)
	dated("INFORM", "dated", 60)
	tickTo(10)
	wantNamedCues(t, r, "held")

	r.now = r.t0.Add(70 * time.Second) // no poll while the broker is away
	r.c.reconnected()
	r.step(0)
	wantNamedCues(t, r, "after the reconnect", "dated")
	r.c.answered()
	tickTo(400)
	wantNamedCues(t, r, "past the old window", "dated")
}

// A wait open across a reply_by that ends without delivering the message
// leaves one cue for it.
func TestClassAwareReplyByPassingUnderAnOpenWaitCuesOnce(t *testing.T) {
	r, dated, tickTo := datedRig(t)
	dated("INFORM", "dated", 60)
	tickTo(10)
	r.c.waitBegin()
	tickTo(70)
	wantNamedCues(t, r, "while the wait is open")
	r.c.waitEnd()
	tickTo(71)
	wantNamedCues(t, r, "after the wait", "dated")
	r.c.answered()
	tickTo(400)
	wantNamedCues(t, r, "past the old window", "dated")
}

// cueTotals is how many mail cues went out, what their counts add to, and the
// message the first one names.
func cueTotals(t *testing.T, r *classRig) (cues, total int, first string) {
	t.Helper()
	for i, c := range r.mailCues() {
		m := meta(t, c)
		n, _ := strconv.Atoi(m["count"].(string))
		total += n
		if i == 0 {
			first, _ = m["message_id"].(string)
		}
		cues++
	}
	return
}

// wantCovered checks the totals; cues 0 or first "" leaves that one unchecked.
func wantCovered(t *testing.T, r *classRig, when string, cues, total int, first string) {
	t.Helper()
	gc, gt, gf := cueTotals(t, r)
	if (cues > 0 && gc != cues) || gt != total || (first != "" && gf != first) {
		t.Fatalf("%s: %d cues covering %d, first %q; want %d covering %d, first %q", when, gc, gt, gf, cues, total, first)
	}
}

// twoHeld is a dated rig holding two routine messages, one with a reply_by.
func twoHeld(t *testing.T) (*classRig, func(int)) {
	r, dated, to := datedRig(t)
	r.arrive("INFORM", "plain")
	dated("INFORM", "dated", 60)
	to(10)
	return r, to
}

// takeFirst is a wait that delivers only the oldest waiting message.
func takeFirst(r *classRig) {
	r.src.items = r.src.items[1:]
	r.src.n = uint64(len(r.src.items))
	r.src.oldest = metaOf(r.src.items[0].Env)
}

func TestClassAwareRoutineMailOnTheReconnectPollIsCovered(t *testing.T) {
	r, to := twoHeld(t)
	r.c.reconnected()
	r.arrive("INFORM", "new")
	to(11)
	r.c.answered()
	to(320)
	wantCovered(t, r, "every message covered once", 0, 3, "")
}

func TestClassAwareActMailOnTheReconnectPollIsNamed(t *testing.T) {
	r, to := twoHeld(t)
	r.c.reconnected()
	r.arrive("REQUEST", "act")
	to(11)
	wantCovered(t, r, "next poll", 1, 3, "act")
	r.c.answered()
	to(320)
	wantCovered(t, r, "later", 1, 3, "act")
}

func TestClassAwareActMailOnTheRearmPollIsNamed(t *testing.T) {
	r, to := twoHeld(t)
	r.c.waitBegin()
	takeFirst(r)
	to(12)
	r.c.waitEnd()
	r.arrive("REQUEST", "act")
	to(13)
	wantCovered(t, r, "next poll", 1, 2, "act")
	r.c.answered()
	to(320)
	wantCovered(t, r, "later", 1, 2, "act")
}

// On a reconnect poll the look at what waits can show one message more than
// the count did. The held mail the count covers must still be cued.
func TestClassAwareHeldMailKeepsItsCueWhenTheReconnectPollShowsMore(t *testing.T) {
	r, _, tickTo := datedRig(t)
	r.arrive("INFORM", "held")
	tickTo(10)
	wantNamedCues(t, r, "held")

	r.c.reconnected()
	r.seq++
	r.src.items = append(r.src.items, classEnvItem("local", r.seq, "INFORM", "extra"))
	tickTo(11) // the count is still 1
	// The extra message is gone by the next poll.
	r.src.items = r.src.items[:1]
	tickTo(20)
	wantNamedCues(t, r, "after the reconnect", "held")
	r.c.answered()
	tickTo(400)
	wantNamedCues(t, r, "past the old window", "held")
}

// reconnectShowingMore holds one routine message, then reconnects on a poll
// where the look at what waits shows a second one that the count leaves out.
func reconnectShowingMore(t *testing.T) (*classRig, func(int)) {
	t.Helper()
	r, _, tickTo := datedRig(t)
	r.arrive("INFORM", "held")
	tickTo(10)
	r.c.reconnected()
	r.seq++
	r.src.items = append(r.src.items, classEnvItem("local", r.seq, "INFORM", "extra"))
	tickTo(11)
	return r, tickTo
}

func TestClassAwareExtraMailIsCuedWhenTheCountCatchesUp(t *testing.T) {
	r, tickTo := reconnectShowingMore(t)
	r.src.n = 2
	tickTo(20)
	r.c.answered()
	tickTo(400)
	wantCovered(t, r, "each covered once", 2, 2, "held")
}

func TestClassAwareExtraMailIsCuedAfterAWaitTakesTheHeldOne(t *testing.T) {
	r, tickTo := reconnectShowingMore(t)
	r.c.waitBegin()
	takeFirst(r)
	tickTo(13)
	r.c.waitEnd()
	tickTo(20)
	r.c.answered()
	tickTo(400)
	if cues, _, _ := cueTotals(t, r); cues != 2 {
		t.Fatalf("%d cues, want 2: the held one and the one left by the wait", cues)
	}
}
