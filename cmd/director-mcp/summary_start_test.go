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

// aae-orc-lemdi (DS1): the first inbox_summary carries one line per tier saying
// where the seat started and which durable decided it:
//
//	<tier> start: head (<why>) | after <seq> (<source>) | since <time> (<source>) | all (<why>)
//
// and, on the global tier, whether an earlier instance was matched on the hub or
// only by local name.

// summaryStart returns the "start" lines of the bus's first inbox_summary.
func summaryStart(t *testing.T, ctx context.Context, b *Bus) string {
	t.Helper()
	out, err := toolSummary(ctx, b, json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	lines, _ := out.(map[string]any)["start"].([]string)
	return strings.Join(lines, "\n")
}

// hubSeat connects the seat on a server where its credential can list the hub
// stream, with five old global messages and the instances made by setup.
func hubSeat(t *testing.T, setup func(t *testing.T, ctx context.Context, nc *nats.Conn)) (*Bus, context.Context) {
	t.Helper()
	useRealProbe(t)
	t.Setenv("DIRECTOR_PREDECESSOR", "")
	t.Setenv("MARVEL_PREDECESSOR", "")
	t.Setenv("DIRECTOR_START", "")
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	url := startScratchServer(t)
	nc, _ := provision(t, ctx, url)
	gjs, _ := jetstream.NewWithDomain(nc, "global")
	for i := 0; i < 5; i++ {
		pubEnv(t, ctx, gjs, "global.director.inbox", "m"+string(rune('a'+i)), "INFORM", "old")
	}
	setup(t, ctx, nc)
	self := Sender{AgentID: earlierAgent, Workspace: "aae-orc", Team: "ops", Role: "supervisor"}
	gcfg := &globalConfig{Domain: "global", Cluster: "c1", Role: roleDirector}
	b, err := connect(ctx, url, self, gcfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.close)
	if _, err := b.globalReady(ctx); err != nil {
		t.Fatal(err)
	}
	return b, ctx
}

// An earlier instance found on the hub durable list names itself and says so,
// and the note never says there was no earlier durable.
func TestSummaryNamesProbeFoundDurableOnTheHub(t *testing.T) {
	b, ctx := hubSeat(t, func(t *testing.T, ctx context.Context, nc *nats.Conn) {
		earlierInstance(t, ctx, nc, "OLD", true, true, 0, 2)
	})
	got := summaryStart(t, ctx, b)
	for _, want := range []string{"global start: after 2", earlierAgent + "_OLD", "matched on the hub"} {
		if !strings.Contains(got, want) {
			t.Errorf("the global start line lacks %q: %q", want, got)
		}
	}
	// The local tiers have no earlier durable here and say so; only the global
	// line, where the probe found one, must not.
	for _, line := range strings.Split(got, "\n") {
		if strings.HasPrefix(line, "global start:") && strings.Contains(line, "no earlier durable") {
			t.Errorf("the global start line says no earlier durable where one was found: %q", line)
		}
	}
}

// With the hub list unreadable, the instance is found by local durable name
// only, and the line says that instead.
func TestSummaryNamesAnInstanceMatchedByLocalNameOnly(t *testing.T) {
	b, ctx, _ := startsWith(t, func(t *testing.T, ctx context.Context, nc *nats.Conn) {
		earlierInstance(t, ctx, nc, "OLD", true, true, 0, 2)
	})
	got := summaryStart(t, ctx, b)
	if !strings.Contains(got, "global start: after 2") || !strings.Contains(got, earlierAgent+"_OLD") || !strings.Contains(got, "matched by local name only") {
		t.Errorf("the global start line does not name the instance and its local-name match: %q", got)
	}
}

// Lookups for earlier durables failing keeps the replay, and the line says all,
// why, and how many messages wait.
func TestSummaryNamesGlobalStartAll(t *testing.T) {
	probeFails(t)
	t.Setenv("MARVEL_PREDECESSOR", "")
	t.Setenv("DIRECTOR_PREDECESSOR", "")
	t.Setenv("DIRECTOR_START", "")
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	url := startScratchServer(t)
	nc, _ := provision(t, ctx, url)
	gjs, _ := jetstream.NewWithDomain(nc, "global")
	pubEnv(t, ctx, gjs, "global.director.inbox", "g0", "INFORM", "old")
	pubEnv(t, ctx, gjs, "global.director.inbox", "g1", "INFORM", "old")
	gcfg := &globalConfig{Domain: "global", Cluster: "c1", Role: roleDirector}
	b, err := connect(ctx, url, freshSeat("startsum-g2-0"), gcfg)
	if err != nil {
		t.Fatal(err)
	}
	defer b.close()
	attach(t, ctx, b)
	got := summaryStart(t, ctx, b)
	for _, want := range []string{"global start: all (", "listing hub durables failed", "2 waiting"} {
		if !strings.Contains(got, want) {
			t.Errorf("the global start line lacks %q: %q", want, got)
		}
	}
}

// Guard: a seat with no earlier instance starts at the head and the line says
// head, with the count it skipped.
func TestSummaryNamesGlobalStartHead(t *testing.T) {
	b, ctx := hubSeat(t, func(t *testing.T, ctx context.Context, nc *nats.Conn) {})
	got := summaryStart(t, ctx, b)
	if !strings.Contains(got, "global start: head (") || !strings.Contains(got, "5 earlier message(s)") {
		t.Errorf("the global start line for a fresh seat is wrong: %q", got)
	}
}

// The local tier says it too: DIRECTOR_START=all names the setting.
func TestSummaryNamesLocalStart(t *testing.T) {
	b, ctx, _ := startsWith(t, func(t *testing.T, ctx context.Context, nc *nats.Conn) {
		t.Setenv("DIRECTOR_START", "all")
	})
	got := summaryStart(t, ctx, b)
	if !strings.Contains(got, "local start: all (DIRECTOR_START=all)") {
		t.Errorf("the local start line lacks the DIRECTOR_START=all start: %q", got)
	}
}
