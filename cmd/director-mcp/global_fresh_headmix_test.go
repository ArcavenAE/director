package main

import (
	"context"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// headStartedInstance makes a live earlier instance whose hub durable started at
// the head of a non-empty stream by the given policy and acked nothing, the way
// a seat started with DIRECTOR_START=head leaves it. It returns the ack floor the
// broker reports for it.
func headStartedInstance(t *testing.T, ctx context.Context, nc *nats.Conn, inst string, policy jetstream.DeliverPolicy, startSeq uint64) uint64 {
	t.Helper()
	js, _ := jetstream.New(nc)
	if _, err := js.CreateOrUpdateConsumer(ctx, "AGENT_INBOX", jetstream.ConsumerConfig{
		Durable: "mcp_" + earlierAgent + "_" + inst, FilterSubject: "agent.aae-orc.ops." + earlierAgent + ".inbox", AckPolicy: jetstream.AckExplicitPolicy,
	}); err != nil {
		t.Fatal(err)
	}
	gjs, _ := jetstream.NewWithDomain(nc, "global")
	cfg := jetstream.ConsumerConfig{
		Durable: "mcp_global_" + earlierAgent + "_" + inst, FilterSubject: "global.director.inbox",
		AckPolicy: jetstream.AckExplicitPolicy, DeliverPolicy: policy,
	}
	if policy == jetstream.DeliverByStartSequencePolicy {
		cfg.OptStartSeq = startSeq
	}
	cons, err := gjs.CreateOrUpdateConsumer(ctx, globalDirectorStream, cfg)
	if err != nil {
		t.Fatal(err)
	}
	info, err := cons.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	kv, err := gjs.KeyValue(ctx, globalPresenceBucket)
	if err != nil {
		t.Fatal(err)
	}
	gc := &globalConfig{Domain: "global", Cluster: "c1", Role: roleDirector}
	if _, err := kv.Put(ctx, gc.presenceKey(inst), []byte("{}")); err != nil {
		t.Fatal(err)
	}
	return info.AckFloor.Stream
}

// A live instance that acked through 2 and a live instance that started at the
// head of a five-message stream and acked nothing. Both read the hub inbox. The
// seat must start at 3, the lowest, and not at the beginning: a mix of a
// sequence start and a time start goes to the beginning, so this fails if the
// head-started durable's ack floor is not seeded at the stream's last sequence
// and it is classed by its creation time. Run for both ways a head start is made.
func TestProbeHeadStartedInstanceIsASequenceStart(t *testing.T) {
	for _, c := range []struct {
		name      string
		policy    jetstream.DeliverPolicy
		startSeq  uint64
		wantFloor uint64 // 0: not asserted
	}{
		// A start-sequence durable is a sequence start by its policy and
		// OptStartSeq whatever the ack floor reads, so only the floor is logged.
		{"by start sequence at head plus one", jetstream.DeliverByStartSequencePolicy, 6, 0},
		// A deliver-new durable is classed by its ack floor: the broker seeds it at
		// the stream's last sequence, which is what keeps it from reading as a
		// creation-time start.
		{"deliver new", jetstream.DeliverNewPolicy, 0, 5},
	} {
		t.Run(c.name, func(t *testing.T) {
			var floor uint64
			_, _, cfg := startsWith(t, func(t *testing.T, ctx context.Context, nc *nats.Conn) {
				earlierInstance(t, ctx, nc, "ACKED", true, true, 0, 2)
				floor = headStartedInstance(t, ctx, nc, "HEADSTART", c.policy, c.startSeq)
			})
			t.Logf("head-started durable ack floor as the broker reports it: %d (stream last sequence 5)", floor)
			if c.wantFloor != 0 && floor != c.wantFloor {
				t.Errorf("head-started durable ack floor is %d, want the stream's last sequence %d", floor, c.wantFloor)
			}
			wantStartSeq(t, cfg, 3)
		})
	}
}
