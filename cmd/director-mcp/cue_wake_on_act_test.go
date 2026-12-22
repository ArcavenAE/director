package main

import (
	"encoding/json"
	"os"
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

// Held mail with a reply_by inside the window is act once that time passes, so
// it must cue on the next poll and not at the window's end. Mail held beside it
// keeps waiting for the window.
func TestClassAwareHeldMailIsCuedWhenItsReplyByPasses(t *testing.T) {
	for _, perf := range []string{"AGREE", "INFORM"} {
		t.Run(perf, func(t *testing.T) {
			r := newClassRig(t, true)
			r.c.cls.noteSent("ASK", "REQUEST")
			const due = 60
			r.arrive("INFORM", "plain")
			r.step(time.Second)
			r.arrive(perf, "dated")
			it := r.src.items[len(r.src.items)-1]
			// A confirming AGREE answers the ask and is still held; the INFORM
			// replies to nothing, since a first reply would be act at once.
			if perf == "AGREE" {
				it.Env.InReplyTo = "ASK"
			}
			it.Env.ReplyBy = r.t0.Add(due * time.Second).Format(time.RFC3339)

			// The seat does not drain, so what stays held can still be seen.
			tickTo := func(offset int) {
				for int(r.now.Sub(r.t0)/time.Second) < offset {
					r.step(time.Second)
				}
			}
			tickTo(due)
			if n := len(r.mailCues()); n != 0 {
				t.Fatalf("held mail cued %d times before its reply_by passed", n)
			}
			tickTo(due + 2)
			cues := r.mailCues()
			if len(cues) != 1 {
				t.Fatalf("held %s with a passed reply_by: want one cue on the next poll, got %d", perf, len(cues))
			}
			if m := meta(t, cues[0]); m["message_id"] != "dated" {
				t.Fatalf("the cue names %v, want the message whose reply_by passed", m)
			}
			if _, ok := r.c.cs.held[classKey{"local", 1}]; !ok || len(r.c.cs.held) != 1 {
				t.Fatalf("held after the raise = %v, want only the undated INFORM", r.c.cs.order)
			}
		})
	}
}
