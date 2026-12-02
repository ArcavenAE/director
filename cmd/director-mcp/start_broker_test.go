package main

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

// DS2 (I-634): DIRECTOR_START is read when a durable is created and never moves
// an existing one. These run against a scratch broker.

func probeFails(t *testing.T) {
	t.Helper()
	prev := earlierDurableProbe
	earlierDurableProbe = func(context.Context, *globalTier, string, string) (bool, error) {
		return false, fmt.Errorf("listing hub durables failed (no responders)")
	}
	t.Cleanup(func() { earlierDurableProbe = prev })
}

// A g2 seat whose earlier-durable lookup errored keeps the replay by default
// (director's narrowing). DIRECTOR_START=head overrides it: the durable starts
// at head plus one.
func TestStartHeadOverridesDeliverAll(t *testing.T) {
	probeFails(t)
	t.Setenv("MARVEL_PREDECESSOR", "")
	t.Setenv("DIRECTOR_PREDECESSOR", "")
	t.Setenv("DIRECTOR_START", "head")
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	url := startScratchServer(t)
	nc, _ := provision(t, ctx, url)
	gjs, _ := jetstream.NewWithDomain(nc, "global")
	gcfg := &globalConfig{Domain: "global", Cluster: "c1", Role: roleDirector}
	pubEnv(t, ctx, gjs, "global.director.inbox", "g0", "INFORM", "old")
	pubEnv(t, ctx, gjs, "global.director.inbox", "g1", "INFORM", "old")
	b, err := connect(ctx, url, freshSeat("startsh-g2-0"), gcfg)
	if err != nil {
		t.Fatal(err)
	}
	defer b.close()
	attach(t, ctx, b)
	cfg := b.global.cons().CachedInfo().Config
	if cfg.DeliverPolicy != jetstream.DeliverByStartSequencePolicy || cfg.OptStartSeq != 3 {
		t.Errorf("consumer starts %v at %d, want by start sequence at 3 (head 2 plus 1)", cfg.DeliverPolicy, cfg.OptStartSeq)
	}
	note := strings.Join(b.takeResumed(), "\n")
	if !strings.Contains(note, "DIRECTOR_START") {
		t.Errorf("start note %q does not name DIRECTOR_START", note)
	}
}

func TestStartAfterSequenceAndSince(t *testing.T) {
	for _, c := range []struct {
		name, value string
		check       func(t *testing.T, cfg jetstream.ConsumerConfig)
	}{
		{"after", "after:1", func(t *testing.T, cfg jetstream.ConsumerConfig) {
			if cfg.DeliverPolicy != jetstream.DeliverByStartSequencePolicy || cfg.OptStartSeq != 2 {
				t.Errorf("consumer starts %v at %d, want by start sequence at 2", cfg.DeliverPolicy, cfg.OptStartSeq)
			}
		}},
		{"since", "since:2030-01-02T03:04:05Z", func(t *testing.T, cfg jetstream.ConsumerConfig) {
			want := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
			if cfg.DeliverPolicy != jetstream.DeliverByStartTimePolicy || cfg.OptStartTime == nil || !cfg.OptStartTime.Equal(want) {
				t.Errorf("consumer starts %v at %v, want by start time at %v", cfg.DeliverPolicy, cfg.OptStartTime, want)
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			probeFails(t)
			t.Setenv("MARVEL_PREDECESSOR", "")
			t.Setenv("DIRECTOR_PREDECESSOR", "")
			t.Setenv("DIRECTOR_START", c.value)
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			url := startScratchServer(t)
			nc, _ := provision(t, ctx, url)
			gjs, _ := jetstream.NewWithDomain(nc, "global")
			gcfg := &globalConfig{Domain: "global", Cluster: "c1", Role: roleDirector}
			pubEnv(t, ctx, gjs, "global.director.inbox", "g0", "INFORM", "old")
			pubEnv(t, ctx, gjs, "global.director.inbox", "g1", "INFORM", "old")
			b, err := connect(ctx, url, freshSeat("startas-g1-0"), gcfg)
			if err != nil {
				t.Fatal(err)
			}
			defer b.close()
			attach(t, ctx, b)
			c.check(t, b.global.cons().CachedInfo().Config)
		})
	}
}

// A fresh g1 seat starts at the head by default; all asks for the whole stream.
func TestStartAllOverridesTheHeadStart(t *testing.T) {
	useRealProbe(t)
	t.Setenv("MARVEL_PREDECESSOR", "")
	t.Setenv("DIRECTOR_PREDECESSOR", "")
	t.Setenv("DIRECTOR_START", "all")
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	url := startScratchServer(t)
	nc, _ := provision(t, ctx, url)
	gjs, _ := jetstream.NewWithDomain(nc, "global")
	gcfg := &globalConfig{Domain: "global", Cluster: "c1", Role: roleDirector}
	pubEnv(t, ctx, gjs, "global.director.inbox", "g0", "INFORM", "old")
	pubEnv(t, ctx, gjs, "global.director.inbox", "g1", "INFORM", "old")
	b, err := connect(ctx, url, freshSeat("startall-g1-0"), gcfg)
	if err != nil {
		t.Fatal(err)
	}
	defer b.close()
	attach(t, ctx, b)
	if cfg := b.global.cons().CachedInfo().Config; cfg.DeliverPolicy != jetstream.DeliverAllPolicy {
		t.Errorf("consumer starts %v, want deliver all", cfg.DeliverPolicy)
	}
	if got := readIDs(t, ctx, b); fmt.Sprint(got) != "[global:g0 global:g1]" {
		t.Errorf("read %v, want both old messages", got)
	}
}

// An existing durable is never moved by a later DIRECTOR_START.
func TestStartIgnoredForExistingDurable(t *testing.T) {
	probeFails(t)
	t.Setenv("MARVEL_PREDECESSOR", "")
	t.Setenv("DIRECTOR_PREDECESSOR", "")
	t.Setenv("DIRECTOR_START", "")
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	url := startScratchServer(t)
	nc, _ := provision(t, ctx, url)
	gjs, _ := jetstream.NewWithDomain(nc, "global")
	gcfg := &globalConfig{Domain: "global", Cluster: "c1", Role: roleDirector}
	pubEnv(t, ctx, gjs, "global.director.inbox", "g0", "INFORM", "old")
	b, err := connect(ctx, url, freshSeat("startex-g2-0"), gcfg)
	if err != nil {
		t.Fatal(err)
	}
	defer b.close()
	attach(t, ctx, b)
	if cfg := b.global.cons().CachedInfo().Config; cfg.DeliverPolicy != jetstream.DeliverAllPolicy {
		t.Fatalf("setup: consumer starts %v, want deliver all (a g2 seat with a probe error)", cfg.DeliverPolicy)
	}
	t.Setenv("DIRECTOR_START", "head")
	if err := b.global.ensureConsumer(ctx, b.self.AgentID, b.instance); err != nil {
		t.Fatal(err)
	}
	if cfg := b.global.cons().CachedInfo().Config; cfg.DeliverPolicy != jetstream.DeliverAllPolicy {
		t.Errorf("after DIRECTOR_START=head the existing durable starts %v, want it unmoved at deliver all", cfg.DeliverPolicy)
	}
}

// DIRECTOR_START=head on the local tier: mail already waiting is skipped and
// mail sent after the durable exists is delivered.
func TestLocalStartHead(t *testing.T) {
	t.Setenv("MARVEL_PREDECESSOR", "")
	t.Setenv("DIRECTOR_PREDECESSOR", "")
	t.Setenv("DIRECTOR_START", "head")
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	url := startScratchServer(t)
	_, js := provision(t, ctx, url)
	self := freshSeat("startlocal-g1-0")
	subject := "agent.ws1.ops.startlocal-g1-0.inbox"
	pubEnv(t, ctx, js, subject, "l0", "INFORM", "old")
	b, err := connect(ctx, url, self, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer b.close()
	pubEnv(t, ctx, js, subject, "l1", "INFORM", "new")
	got := fmt.Sprint(readIDs(t, ctx, b))
	if strings.Contains(got, "l0") || !strings.Contains(got, "l1") {
		t.Errorf("read %s, want only the mail sent after the durable exists", got)
	}
}
