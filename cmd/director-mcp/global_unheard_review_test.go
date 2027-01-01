package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// A seat with a role inbox and the shortest wait, in both shapes, still hears
// that mail waits; and the note beside that warning does not call it silence.
func TestRoleSeatShortWaitSaysMailWaits(t *testing.T) {
	old := durableCheckEvery
	durableCheckEvery = time.Millisecond
	defer func() { durableCheckEvery = old }()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	admin, seat := startScratchServerWithSeat(t, "CONSUMER.MSG.NEXT")
	nc, _ := provision(t, ctx, admin)
	gjs, _ := jetstream.NewWithDomain(nc, "global")
	bus, err := connect(ctx, seat, Sender{AgentID: "operator", Workspace: "aae-orc", Team: "ops", Role: "builder"},
		&globalConfig{Domain: "global", Cluster: "kinu", Role: roleDirector})
	if err != nil {
		t.Fatal(err)
	}
	defer bus.close()
	if bus.consOf(true) == nil {
		t.Fatal("setup: the seat has no role inbox")
	}
	if _, err := bus.globalReady(ctx); err != nil {
		t.Fatal(err)
	}
	pubEnv(t, ctx, gjs, "global.director.inbox", "g1", "INFORM", "while the pull is refused")

	for _, args := range []string{`{"timeout_seconds":1}`, `{"timeout_seconds":1,"max":5}`} {
		res, err := toolWait(ctx, bus, json.RawMessage(args))
		if err != nil {
			t.Fatalf("%s: %v", args, err)
		}
		out := res.(map[string]any)
		warn, _ := out["global_warning"].(string)
		if !strings.Contains(warn, untakenPhrase) {
			t.Errorf("%s: a role seat's short wait must say mail waits; global_warning = %q", args, warn)
		}
		if note, _ := out["note"].(string); strings.Contains(note, "silence, not failure") {
			t.Errorf("%s: the note calls it silence beside a warning; note = %q", args, note)
		}
	}
}

// Mail that is pulled and dropped as another seat's proves pulls work, on the
// long poll and on the no-wait drain.
func TestPulledAndDroppedMailClearsTheNote(t *testing.T) {
	old := durableCheckEvery
	durableCheckEvery = time.Hour
	defer func() { durableCheckEvery = old }()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	bus, gjs := healthyGlobalBus(t, ctx)
	g, err := bus.globalReady(ctx)
	if err != nil {
		t.Fatal(err)
	}
	rows := []map[string]any{forRow("alpha-research-supervisor-g1-0", "alpha", "research-supervisor", "kinu", time.Second)}
	f := forTestFilter(rows, nil)
	f.agentID, f.team, f.role, f.cluster = "alpha-supervisor-g1-0", "alpha", "supervisor", "kinu"
	g.forFilter = f
	ageGlobalCheck(bus, 0)

	for i, pull := range map[string]func() error{
		"long poll": func() error {
			env, _, _, err := g.receive(ctx, time.Second, "operator", bus.instance)
			if env != nil {
				t.Fatalf("setup: the message was returned, not dropped")
			}
			return err
		},
		"drain": func() error {
			out, _, err := g.drainNoWait(ctx, 1, "operator", bus.instance)
			if len(out) != 0 {
				t.Fatalf("setup: the message was returned, not dropped")
			}
			return err
		},
	} {
		before := g.forDrops.Load()
		g.setUnheard("stale: " + untakenPhrase)
		pubEnv(t, ctx, gjs, "global.director.inbox", "drop-"+i, "INFORM", "FOR alpha-research-supervisor-g1-0\nplease look")
		if err := pull(); err != nil {
			t.Fatalf("%s: %v", i, err)
		}
		if g.forDrops.Load() == before {
			t.Fatalf("setup: %s dropped nothing", i)
		}
		if w := g.unheardNote(); w != "" {
			t.Errorf("%s: a message was pulled, so the note must clear; note = %q", i, w)
		}
	}
}

// A durable the hub reports gone and that cannot be recreated is not silence.
func TestFailedRecreateIsSaid(t *testing.T) {
	old := durableCheckEvery
	durableCheckEvery = time.Hour
	defer func() { durableCheckEvery = old }()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	admin, seat := startScratchServerWithSeat(t, "CONSUMER.CREATE", "CONSUMER.DURABLE.CREATE")
	provision(t, ctx, admin)
	bus, err := connect(ctx, admin, Sender{AgentID: "operator", Workspace: "aae-orc", Team: "ops"},
		&globalConfig{Domain: "global", Cluster: "kinu", Role: roleDirector})
	if err != nil {
		t.Fatal(err)
	}
	defer bus.close()
	g, err := bus.globalReady(ctx)
	if err != nil {
		t.Fatal(err)
	}
	snc, err := nats.Connect(seat)
	if err != nil {
		t.Fatal(err)
	}
	defer snc.Close()
	// The pulls keep their working consumer. Only the lookup says gone, and the
	// recreate is refused.
	g.js, _ = jetstream.NewWithDomain(snc, "global")
	g.lookup = func(context.Context, string) error { return jetstream.ErrConsumerNotFound }
	ageGlobalCheck(bus, 2*time.Hour)

	for i := 1; i <= 2; i++ {
		res, err := toolWait(ctx, bus, json.RawMessage(`{"timeout_seconds":1}`))
		if err != nil {
			t.Fatal(err)
		}
		warn, _ := res.(map[string]any)["global_warning"].(string)
		if !strings.Contains(warn, unheardPhrase) {
			t.Errorf("wait %d: the durable could not be recreated, and the result must say so; global_warning = %q", i, warn)
		}
	}
}
