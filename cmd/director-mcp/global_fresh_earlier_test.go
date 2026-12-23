package main

import (
	"context"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// DS6 (b), I-634: when the earlier-durable probe finds another instance of the
// seat, the new durable starts where that instance started (after its ack
// floor, or at its own start if it acked nothing). An instance with no global
// durable never read the hub inbox, so the start is the head. A local-name
// match alone never forces a full replay. The tests call the real probe.

const earlierAgent = "alpha-supervisor-g1-0"

// earlierInstance makes a departed instance of earlierAgent: its local durable
// always, and its global durable when global is true. A live instance also has
// a presence row on the hub, which keeps the seat-floor lookup from counting it
// as departed, so only the earlier-durable probe sees it. The global durable starts
// at startSeq (0 for deliver all) and acks ackN of the messages it is sent.
func earlierInstance(t *testing.T, ctx context.Context, nc *nats.Conn, inst string, global, live bool, startSeq uint64, ackN int) {
	t.Helper()
	js, _ := jetstream.New(nc)
	if _, err := js.CreateOrUpdateConsumer(ctx, "AGENT_INBOX", jetstream.ConsumerConfig{
		Durable: "mcp_" + earlierAgent + "_" + inst, FilterSubject: "agent.aae-orc.ops." + earlierAgent + ".inbox", AckPolicy: jetstream.AckExplicitPolicy,
	}); err != nil {
		t.Fatal(err)
	}
	if !global {
		return
	}
	gjs, _ := jetstream.NewWithDomain(nc, "global")
	cfg := jetstream.ConsumerConfig{
		Durable: "mcp_global_" + earlierAgent + "_" + inst, FilterSubject: "global.director.inbox", AckPolicy: jetstream.AckExplicitPolicy,
	}
	if startSeq > 0 {
		cfg.DeliverPolicy = jetstream.DeliverByStartSequencePolicy
		cfg.OptStartSeq = startSeq
	}
	cons, err := gjs.CreateOrUpdateConsumer(ctx, globalDirectorStream, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if live {
		kv, err := gjs.KeyValue(ctx, globalPresenceBucket)
		if err != nil {
			t.Fatal(err)
		}
		gc := &globalConfig{Domain: "global", Cluster: "c1", Role: roleDirector}
		if _, err := kv.Put(ctx, gc.presenceKey(inst), []byte("{}")); err != nil {
			t.Fatal(err)
		}
	}
	if ackN == 0 {
		return
	}
	batch, err := cons.Fetch(ackN, jetstream.FetchMaxWait(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	for m := range batch.Messages() {
		if err := m.DoubleAck(ctx); err != nil {
			t.Fatal(err)
		}
	}
}

// startsAt connects the role-holding seat on a server where the hub stream
// cannot be listed (seatUser) or can (admin), with n old global messages, and
// returns the consumer config its global durable got.
func startsAt(t *testing.T, listable bool, n int, setup func(t *testing.T, ctx context.Context, nc *nats.Conn)) jetstream.ConsumerConfig {
	t.Helper()
	useRealProbe(t)
	shortFloorList(t)
	t.Setenv("DIRECTOR_PREDECESSOR", "")
	t.Setenv("MARVEL_PREDECESSOR", "")
	t.Setenv("DIRECTOR_START", "")
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	var admin, seat string
	if listable {
		admin = startScratchServer(t)
		seat = admin
	} else {
		admin, seat = startScratchServerWithSeat(t)
	}
	nc, _ := provision(t, ctx, admin)
	gjs, _ := jetstream.NewWithDomain(nc, "global")
	for i := 0; i < n; i++ {
		pubEnv(t, ctx, gjs, "global.director.inbox", "m"+string(rune('a'+i)), "INFORM", "old")
	}
	if setup != nil {
		setup(t, ctx, nc)
	}
	self := Sender{AgentID: earlierAgent, Workspace: "aae-orc", Team: "ops", Role: "supervisor"}
	gcfg := &globalConfig{Domain: "global", Cluster: "c1", Role: roleDirector}
	b, err := connect(ctx, seat, self, gcfg)
	if err != nil {
		t.Fatal(err)
	}
	defer b.close()
	g, err := b.globalReady(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return g.cons().CachedInfo().Config
}

func wantStartSeq(t *testing.T, cfg jetstream.ConsumerConfig, want uint64) {
	t.Helper()
	if cfg.DeliverPolicy != jetstream.DeliverByStartSequencePolicy || cfg.OptStartSeq != want {
		t.Errorf("consumer starts %v at %d, want by start sequence at %d", cfg.DeliverPolicy, cfg.OptStartSeq, want)
	}
}

// A departed instance whose local name is all the probe can see, and that has
// no global durable, never read the hub inbox: head plus one, not a replay.
func TestProbeLocalNameOnlyStartsAtHead(t *testing.T) {
	cfg := startsAt(t, false, 5, func(t *testing.T, ctx context.Context, nc *nats.Conn) {
		earlierInstance(t, ctx, nc, "OLD", false, false, 0, 0)
	})
	wantStartSeq(t, cfg, 6)
}

// A live earlier instance whose global durable started at sequence 3 and acked
// nothing: the new durable starts at 3, where that instance started.
func TestProbeEarlierUnackedStartsAtItsStart(t *testing.T) {
	cfg := startsAt(t, false, 5, func(t *testing.T, ctx context.Context, nc *nats.Conn) {
		earlierInstance(t, ctx, nc, "OLD", true, true, 3, 0)
	})
	wantStartSeq(t, cfg, 3)
}

// Guard: an earlier instance that acked through sequence 2 resumes after it.
func TestProbeEarlierAckedResumesAfterFloor(t *testing.T) {
	cfg := startsAt(t, false, 5, func(t *testing.T, ctx context.Context, nc *nats.Conn) {
		earlierInstance(t, ctx, nc, "OLD", true, false, 0, 2)
	})
	wantStartSeq(t, cfg, 3)
}

// Guard: where the hub can be listed, the seat's own -role durable is ignored
// and the first durable starts at head plus one.
func TestProbeHubPathOwnRoleIgnored(t *testing.T) {
	cfg := startsAt(t, true, 5, nil)
	wantStartSeq(t, cfg, 6)
}
