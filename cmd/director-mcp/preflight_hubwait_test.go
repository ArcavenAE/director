package main

import (
	"context"
	"io"
	"os"
	"strings"
	"testing"
	"time"
)

// A preflight with the global tier on waits for a hub that is not up yet, for a
// bounded time, and says so. Anything that is not an unreachable hub is refused
// at once, as before. The variable is the bound, a Go duration; 0 is no wait.
const hubWaitVar = "DIRECTOR_PREFLIGHT_HUB_WAIT"

var hubWaitSelf = Sender{AgentID: "sup", Workspace: "w", Team: "t"}

func hubWaitCfg() *globalConfig {
	return &globalConfig{Domain: "global", Cluster: "c1", Role: "director"}
}

// preflightInBackground runs preflight with stderr captured; done carries its
// error, and said returns what it wrote, to be called after done.
func preflightInBackground(t *testing.T, ctx context.Context, url string) (done <-chan error, said func() string) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stderr
	os.Stderr = w
	t.Cleanup(func() { os.Stderr = old })
	text := make(chan string, 1)
	go func() {
		b, _ := io.ReadAll(r)
		text <- string(b)
	}()
	ch := make(chan error, 1)
	go func() {
		ch <- preflight(ctx, url, hubWaitSelf, hubWaitCfg())
	}()
	return ch, func() string {
		os.Stderr = old
		_ = w.Close()
		return <-text
	}
}

func hubRigDown(t *testing.T) *leafRig {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	r := startLeafRig(t)
	r.provision(ctx)
	r.stopHub()
	return r
}

func TestPreflightWaitsForAHubThatIsNotUpYet(t *testing.T) {
	r := hubRigDown(t)
	t.Setenv(hubWaitVar, "60s")
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	done, said := preflightInBackground(t, ctx, r.leafURL)
	select {
	case err := <-done:
		said()
		t.Fatalf("preflight returned while the hub was down, instead of waiting for it: %v", err)
	case <-time.After(3 * time.Second):
	}
	r.startHub()
	select {
	case err := <-done:
		out := said()
		if err != nil {
			t.Fatalf("preflight failed after the hub came up: %v", err)
		}
		if !strings.Contains(out, "waiting for the hub") {
			t.Fatalf("preflight did not say it was waiting for the hub; stderr: %q", out)
		}
	case <-time.After(45 * time.Second):
		said()
		t.Fatal("preflight did not return after the hub came up")
	}
}

func TestPreflightHubWaitEndsAtItsBoundAndSaysSo(t *testing.T) {
	r := hubRigDown(t)
	t.Setenv(hubWaitVar, "4s")
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	start := time.Now()
	done, said := preflightInBackground(t, ctx, r.leafURL)
	select {
	case err := <-done:
		said()
		if err == nil {
			t.Fatal("preflight passed with the hub down")
		}
		if el := time.Since(start); el < 4*time.Second {
			t.Fatalf("preflight gave up after %s, before its 4s bound: %v", el.Round(time.Millisecond), err)
		}
		if !strings.Contains(err.Error(), "waited") || !strings.Contains(err.Error(), "GLOBAL_PRESENCE") {
			t.Fatalf("the refusal does not say how long it waited and what was missing: %v", err)
		}
	case <-time.After(30 * time.Second):
		said()
		t.Fatal("preflight did not give up at its bound")
	}
}

// With the variable unset the wait is on: a preflight against a down hub is
// still waiting after a few seconds, and stops when its context ends.
func TestPreflightWaitsForTheHubByDefault(t *testing.T) {
	r := hubRigDown(t)
	t.Setenv(hubWaitVar, "")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done, said := preflightInBackground(t, ctx, r.leafURL)
	select {
	case err := <-done:
		said()
		t.Fatalf("with %s unset, preflight did not wait for the hub: %v", hubWaitVar, err)
	case <-time.After(3 * time.Second):
	}
	cancel()
	select {
	case err := <-done:
		said()
		if err == nil {
			t.Fatal("a cancelled preflight passed with the hub down")
		}
	case <-time.After(15 * time.Second):
		said()
		t.Fatal("preflight did not stop when its context ended")
	}
}

// Controls: what is wrong configuration, or not the hub, is refused at once.
// These pass before the change and must still pass after it.
func TestPreflightRefusesAtOnceWhatWaitingCannotFix(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	r := startLeafRig(t)
	r.provision(ctx)
	t.Setenv(hubWaitVar, "60s")

	quick := func(name, url string, cfg *globalConfig, want string) {
		t.Helper()
		start := time.Now()
		err := preflight(ctx, url, hubWaitSelf, cfg)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%s: want a refusal naming %q, got %v", name, want, err)
		}
		if el := time.Since(start); el > 10*time.Second {
			t.Fatalf("%s: refused only after %s", name, el.Round(time.Millisecond))
		}
	}
	// The hub answers, and this cluster's supervisor stream was never created.
	quick("unprovisioned hub stream", r.leafURL, &globalConfig{Domain: "global", Cluster: "nowhere", Role: "supervisor"}, "stream")
	quick("local broker down", "nats://127.0.0.1:1", hubWaitCfg(), "broker unreachable")
}

// A publish the local broker refuses reads as a timeout, as an unreachable hub
// does. It is a permission on this cluster, so it is not waited on.
func TestPreflightDoesNotWaitOnALocalPermissionRefusal(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	// One server serves both domains, and it checks a domain request against
	// its mapped $JS.API subject, so both forms are denied.
	info := "STREAM.INFO.KV_" + globalPresenceBucket
	admin, seat := startScratchServerPublishDeny(t, "$JS.API."+info, "$JS.global.API."+info)
	provision(t, ctx, admin)
	t.Setenv(hubWaitVar, "60s")
	start := time.Now()
	// No deadline, as the launcher runs it: each request then has its own.
	err := preflight(context.Background(), seat, hubWaitSelf, hubWaitCfg())
	if err == nil {
		t.Fatal("preflight passed although the local broker refuses the hub API")
	}
	if el := time.Since(start); el > 20*time.Second {
		t.Fatalf("a local permission refusal was waited on for %s: %v", el.Round(time.Millisecond), err)
	}
}
