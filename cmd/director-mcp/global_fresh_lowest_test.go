package main

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// DS6c (I-634, director ruling 01M8W9BYWC): when the probe finds several earlier
// instances, the new durable starts at the LOWEST start among those that read
// the hub inbox, and at the head only when none did. A seat may then re-read mail
// another instance acked (a duplicate); it never loses mail an instance left
// unread. These tests reuse earlierInstance (global_fresh_earlier_test.go).

// startsWith connects the role-holding seat on a server where the hub stream
// cannot be listed, with five old global messages and the instances made by
// setup, and returns the bus and its global durable's config.
func startsWith(t *testing.T, setup func(t *testing.T, ctx context.Context, nc *nats.Conn)) (*Bus, context.Context, jetstream.ConsumerConfig) {
	t.Helper()
	useRealProbe(t)
	shortFloorList(t)
	t.Setenv("DIRECTOR_PREDECESSOR", "")
	t.Setenv("MARVEL_PREDECESSOR", "")
	t.Setenv("DIRECTOR_START", "")
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	admin, seat := startScratchServerWithSeat(t)
	nc, _ := provision(t, ctx, admin)
	gjs, _ := jetstream.NewWithDomain(nc, "global")
	for i := 0; i < 5; i++ {
		pubEnv(t, ctx, gjs, "global.director.inbox", "m"+string(rune('a'+i)), "INFORM", "old")
	}
	setup(t, ctx, nc)
	self := Sender{AgentID: earlierAgent, Workspace: "aae-orc", Team: "ops", Role: "supervisor"}
	gcfg := &globalConfig{Domain: "global", Cluster: "c1", Role: roleDirector}
	b, err := connect(ctx, seat, self, gcfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.close)
	g, err := b.globalReady(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return b, ctx, g.cons().CachedInfo().Config
}

func wantDeliverAll(t *testing.T, cfg jetstream.ConsumerConfig) {
	t.Helper()
	if cfg.DeliverPolicy != jetstream.DeliverAllPolicy {
		t.Errorf("consumer starts %v at %d, want deliver all (the beginning)", cfg.DeliverPolicy, cfg.OptStartSeq)
	}
}

// One found instance never read the hub inbox (no hub durable) and another,
// departed, started at the beginning and acked nothing. The unread mail of the
// second is not lost: the seat starts at the beginning, not at the head.
func TestProbeHeadInstanceDoesNotBeatAnAllInstance(t *testing.T) {
	_, _, cfg := startsWith(t, func(t *testing.T, ctx context.Context, nc *nats.Conn) {
		earlierInstance(t, ctx, nc, "NEVER", false, false, 0, 0)
		earlierInstance(t, ctx, nc, "FROMALL", true, false, 0, 0)
	})
	wantDeliverAll(t, cfg)
}

// A live instance acked through sequence 2 and a departed one started at the
// beginning and acked nothing: the second's unread 1 and 2 are not lost.
func TestProbeSeqInstanceDoesNotBeatAnAllInstance(t *testing.T) {
	_, _, cfg := startsWith(t, func(t *testing.T, ctx context.Context, nc *nats.Conn) {
		earlierInstance(t, ctx, nc, "ACKED", true, true, 0, 2)
		earlierInstance(t, ctx, nc, "FROMALL", true, false, 0, 0)
	})
	wantDeliverAll(t, cfg)
}

// Two live instances: one acked through 2 (start 3), one started at 4 and acked
// nothing. The lowest start is 3, so the one that stopped at 3 loses nothing.
func TestProbeLowestSeqStartWins(t *testing.T) {
	_, _, cfg := startsWith(t, func(t *testing.T, ctx context.Context, nc *nats.Conn) {
		earlierInstance(t, ctx, nc, "ACKED", true, true, 0, 2)
		earlierInstance(t, ctx, nc, "LATER", true, true, 4, 0)
	})
	wantStartSeq(t, cfg, 3)
}

// Guard: when no found instance read the hub inbox, the start is the head.
func TestProbeNoReaderStartsAtHead(t *testing.T) {
	_, _, cfg := startsWith(t, func(t *testing.T, ctx context.Context, nc *nats.Conn) {
		earlierInstance(t, ctx, nc, "NEVER", false, false, 0, 0)
		earlierInstance(t, ctx, nc, "NEVER2", false, true, 0, 0)
	})
	wantStartSeq(t, cfg, 6)
}

// What the seat does with mail a sibling already acked: it is delivered again,
// by message id, as a duplicate. Nothing on this path dedupes a non-handled seat
// on message id or ask id; only DIRECTOR_HANDLED=1 holds a ledger that drops a
// handled message on a redelivery. This pins the duplicate, so the lowest-start
// rule's cost is a tested fact, not a claim.
func TestProbeLowestStartRedeliversMailASiblingAcked(t *testing.T) {
	b, ctx, cfg := startsWith(t, func(t *testing.T, ctx context.Context, nc *nats.Conn) {
		earlierInstance(t, ctx, nc, "ACKED", true, true, 0, 2) // acked ma and mb
		earlierInstance(t, ctx, nc, "FROMALL", true, false, 0, 0)
	})
	wantDeliverAll(t, cfg)
	got := fmt.Sprint(readIDsN(t, ctx, b, 5))
	if want := "[global:ma global:mb global:mc global:md global:me]"; got != want {
		t.Errorf("read %s, want %s: the two a sibling acked come again, as duplicates", got, want)
	}
}

// readIDsN reads up to n messages.
func readIDsN(t *testing.T, ctx context.Context, b *Bus, n int) []string {
	t.Helper()
	res, err := b.receiveBatch(ctx, 3*time.Second, n)
	if err != nil {
		t.Fatal(err)
	}
	return ids(res.Items)
}
