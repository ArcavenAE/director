package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

// An empty wait must not read as silence when the shim cannot tell that the
// global inbox is empty (aae-orc-rahpc).

const (
	unheardPhrase = "does not show the global inbox is empty"
	untakenPhrase = "waiting on the global inbox and this pull received none"
)

// A hub that does not answer for the durable is said on every empty poll, also
// inside the window where it is not asked again, and no longer once it answers.
func TestEmptyWaitSaysTheHubDidNotAnswer(t *testing.T) {
	old := durableCheckEvery
	durableCheckEvery = time.Hour
	defer func() { durableCheckEvery = old }()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	bus, _ := healthyGlobalBus(t, ctx)
	countedGlobal(t, ctx, bus, errors.New("no answer from the hub"))
	poll := func() string {
		t.Helper()
		res, err := bus.receiveTiered(ctx, time.Second)
		if err != nil || res.Env != nil {
			t.Fatalf("want an empty poll, got env=%v err=%v", res.Env, err)
		}
		return res.GlobalWarn
	}

	ageGlobalCheck(bus, 2*time.Hour)
	if w := poll(); !strings.Contains(w, unheardPhrase) {
		t.Fatalf("the hub did not answer, and the empty poll must say so; warning = %q", w)
	}
	if w := poll(); !strings.Contains(w, unheardPhrase) {
		t.Errorf("inside the check window the hub is still unheard; warning = %q", w)
	}

	g, err := bus.globalReady(ctx)
	if err != nil {
		t.Fatal(err)
	}
	g.lookup = func(context.Context, string) error { return nil }
	ageGlobalCheck(bus, 2*time.Hour)
	if w := poll(); w != "" {
		t.Errorf("the hub answers again, so nothing is left to say; warning = %q", w)
	}
}

// Global mail waits and the seat may not pull it. Both wait shapes must say
// so, not answer with silence alone.
func TestEmptyWaitSaysMailWaitsThatThePullDidNotGet(t *testing.T) {
	old := durableCheckEvery
	durableCheckEvery = time.Millisecond
	defer func() { durableCheckEvery = old }()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	admin, seat := startScratchServerWithSeat(t, "CONSUMER.MSG.NEXT")
	nc, _ := provision(t, ctx, admin)
	gjs, _ := jetstream.NewWithDomain(nc, "global")
	bus, err := connect(ctx, seat, Sender{AgentID: "operator", Workspace: "aae-orc", Team: "ops"},
		&globalConfig{Domain: "global", Cluster: "kinu", Role: roleDirector})
	if err != nil {
		t.Fatal(err)
	}
	defer bus.close()
	if _, err := bus.globalReady(ctx); err != nil {
		t.Fatal(err)
	}
	pubEnv(t, ctx, gjs, "global.director.inbox", "g1", "INFORM", "while the pull is refused")

	for _, args := range []string{`{"timeout_seconds":2}`, `{"timeout_seconds":2,"max":5}`} {
		res, err := toolWait(ctx, bus, json.RawMessage(args))
		if err != nil {
			t.Fatalf("%s: %v", args, err)
		}
		out := res.(map[string]any)
		warn, _ := out["global_warning"].(string)
		if !strings.Contains(warn, untakenPhrase) {
			t.Errorf("%s: mail waits and none was pulled, and the result must say so; global_warning = %q", args, warn)
		}
	}
}

// The lean form, which is the default, keeps the warning and the note that
// goes with it on an empty wait, in both shapes. A guard: lean.go trims
// neither today.
func TestLeanEmptyWaitKeepsTheWarningAndNote(t *testing.T) {
	old := durableCheckEvery
	durableCheckEvery = time.Hour
	defer func() { durableCheckEvery = old }()
	r := newPipeRig(t, true)
	g, err := r.bus.globalReady(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	ageGlobalCheck(r.bus, 0)
	g.setUnheard("the hub did not answer, so this empty result " + unheardPhrase)

	for i, args := range []map[string]any{{"timeout_seconds": 1}, {"timeout_seconds": 1, "max": 5}} {
		text, m := leanCall(t, r, i+1, "wait_for_message", args)
		if warn, _ := m["global_warning"].(string); !strings.Contains(warn, unheardPhrase) {
			t.Errorf("%v: the lean result lost the warning: %s", args, text)
		}
		if note := m["note"]; note != emptyNote("any warning") {
			t.Errorf("%v: note = %v, want the note that goes with a warning", args, note)
		}
		if _, ok := m["count"]; ok {
			t.Errorf("%v: this is not the lean form: %s", args, text)
		}
	}
}
