package main

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
)

// A preflight with the global tier on waits for a hub that is not up yet, for a
// bounded time, and says so. A refusal that shows what is wrong (a missing
// bucket or stream, a local broker that is down, a local permission) is made at
// once, as before. A wrong domain name, and a credential without this cluster's
// stream, answer "no responders" as a down hub does, so they are waited on for
// the bound and then refused. The variable is the bound, a Go duration; 0 is no
// wait, and a value that is not a duration keeps the default and says so.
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

// The hub answers and its presence bucket was never created: that is the first
// read of the hub half, and it is refused at once.
func TestPreflightRefusesAMissingPresenceBucketAtOnce(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	r := startLeafRig(t)
	_, gjs := r.provision(ctx)
	if err := gjs.DeleteKeyValue(ctx, globalPresenceBucket); err != nil {
		t.Fatal(err)
	}
	t.Setenv(hubWaitVar, "60s")
	start := time.Now()
	err := preflight(ctx, r.leafURL, hubWaitSelf, hubWaitCfg())
	if err == nil || !strings.Contains(err.Error(), "GLOBAL_PRESENCE") {
		t.Fatalf("want a refusal naming the bucket, got %v", err)
	}
	if el := time.Since(start); el > 10*time.Second {
		t.Fatalf("a missing bucket was waited on for %s", el.Round(time.Millisecond))
	}
}

func TestPreflightZeroHubWaitRefusesAtOnce(t *testing.T) {
	r := hubRigDown(t)
	t.Setenv(hubWaitVar, "0")
	start := time.Now()
	err := preflight(context.Background(), r.leafURL, hubWaitSelf, hubWaitCfg())
	if err == nil {
		t.Fatal("preflight passed with the hub down")
	}
	if el := time.Since(start); el > 3*time.Second {
		t.Fatalf("with a zero bound preflight still waited %s: %v", el.Round(time.Millisecond), err)
	}
}

func TestPreflightUnreadableHubWaitKeepsTheDefaultAndSaysSo(t *testing.T) {
	r := hubRigDown(t)
	t.Setenv(hubWaitVar, "abc")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done, said := preflightInBackground(t, ctx, r.leafURL)
	select {
	case err := <-done:
		said()
		t.Fatalf("with an unreadable bound preflight did not wait for the hub: %v", err)
	case <-time.After(3 * time.Second):
	}
	cancel()
	select {
	case <-done:
		if out := said(); !strings.Contains(out, hubWaitVar) || !strings.Contains(out, "not a duration") {
			t.Fatalf("preflight did not say the value was unreadable; stderr: %q", out)
		}
	case <-time.After(15 * time.Second):
		said()
		t.Fatal("preflight did not stop when its context ended")
	}
}

// A wrong domain name cannot be told from a down hub, so it is waited on; the
// refusal at the bound names the domain and keeps the hint.
func TestPreflightWrongDomainIsRefusedAtTheBoundNamingIt(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	r := startLeafRig(t)
	r.provision(ctx)
	t.Setenv(hubWaitVar, "4s")
	cfg := &globalConfig{Domain: "nosuchdomain", Cluster: "c1", Role: "director"}
	start := time.Now()
	err := preflight(ctx, r.leafURL, hubWaitSelf, cfg)
	if err == nil {
		t.Fatal("preflight passed with a domain nothing serves")
	}
	if el := time.Since(start); el < 4*time.Second {
		t.Fatalf("refused after %s, before the 4s bound: %v", el.Round(time.Millisecond), err)
	}
	for _, want := range []string{"waited", `"nosuchdomain"`, "leaf link"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("the refusal does not carry %q: %v", want, err)
		}
	}
}

// hubStandIn takes the hub's API subjects on the local broker while the hub is
// down, so a test decides what a request to the hub gets back. It records when
// each request arrived.
func hubStandIn(t *testing.T, url string, answer func(nc *nats.Conn, m *nats.Msg)) (arrived func() []time.Time) {
	t.Helper()
	nc, err := nats.Connect(url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(nc.Close)
	var mu sync.Mutex
	var at []time.Time
	if _, err := nc.Subscribe("$JS.global.API.>", func(m *nats.Msg) {
		mu.Lock()
		at = append(at, time.Now())
		mu.Unlock()
		answer(nc, m)
	}); err != nil {
		t.Fatal(err)
	}
	if err := nc.Flush(); err != nil {
		t.Fatal(err)
	}
	return func() []time.Time {
		mu.Lock()
		defer mu.Unlock()
		return append([]time.Time(nil), at...)
	}
}

// A hub that takes a request and never answers must not stretch the wait past
// its bound.
func TestPreflightHubWaitBoundCoversARequestThatIsNeverAnswered(t *testing.T) {
	r := hubRigDown(t)
	arrived := hubStandIn(t, r.leafURL, func(*nats.Conn, *nats.Msg) {})
	t.Setenv(hubWaitVar, "2s")
	start := time.Now()
	err := preflight(context.Background(), r.leafURL, hubWaitSelf, hubWaitCfg())
	el := time.Since(start)
	if len(arrived()) == 0 {
		t.Fatalf("control: no request reached the silent stand-in: %v", err)
	}
	if err == nil {
		t.Fatal("preflight passed with a hub that never answers")
	}
	if el < 2*time.Second {
		t.Fatalf("with a 2s bound preflight gave up after %s: %v", el.Round(time.Millisecond), err)
	}
	// From the first request, so the local dial and checks are not counted.
	if waited := time.Since(arrived()[0]); waited > 3500*time.Millisecond {
		t.Fatalf("with a 2s bound and a silent hub, preflight returned %s after its first request: %v", waited.Round(time.Millisecond), err)
	}
	if !strings.Contains(err.Error(), "waited") {
		t.Fatalf("the refusal does not say how long it waited: %v", err)
	}
}

// The last pause ends at the bound, and no request is sent after it. With
// pauses of 1s, 2s and then what is left of 4s, requests go out at about 0s,
// 1s and 3s: never a fourth, however late a slow host sends the third.
func TestPreflightHubWaitStartsNoAttemptOnceTheBoundIsSpent(t *testing.T) {
	r := hubRigDown(t)
	arrived := hubStandIn(t, r.leafURL, func(nc *nats.Conn, m *nats.Msg) {
		none := nats.NewMsg(m.Reply)
		none.Header.Set("Status", "503")
		_ = nc.PublishMsg(none)
	})
	t.Setenv(hubWaitVar, "4s")
	err := preflight(context.Background(), r.leafURL, hubWaitSelf, hubWaitCfg())
	if err == nil {
		t.Fatal("preflight passed with no hub")
	}
	at := arrived()
	if len(at) < 2 {
		t.Fatalf("control: %d requests reached the stand-in, so nothing was retried: %v", len(at), err)
	}
	if len(at) > 3 {
		t.Fatalf("%d requests were sent, the last %s after the first: one went out once the 4s bound was spent",
			len(at), at[len(at)-1].Sub(at[0]).Round(time.Millisecond))
	}
}

// The local broker going away during the wait is not a hub that does not
// answer: it is reported at once, not waited on for the bound.
func TestPreflightReportsALocalBrokerLostDuringTheHubWait(t *testing.T) {
	r := hubRigDown(t)
	t.Setenv(hubWaitVar, "60s")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done, said := preflightInBackground(t, ctx, r.leafURL)
	select {
	case err := <-done:
		said()
		t.Fatalf("control: preflight returned before the local broker was removed: %v", err)
	case <-time.After(2 * time.Second):
	}
	if err := r.leaf.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_, _ = r.leaf.Process.Wait()
	select {
	case err := <-done:
		said()
		if err == nil || !strings.Contains(err.Error(), "local broker") {
			t.Fatalf("want a refusal naming the local broker, got %v", err)
		}
	case <-time.After(12 * time.Second):
		cancel()
		<-done
		said()
		t.Fatal("preflight kept waiting for the hub for 12s after the local broker went away")
	}
}

// A slow hub keeps the client's usual time to answer: a long bound does not
// shorten a request.
func TestPreflightGivesASlowHubTheUsualTimePerRequest(t *testing.T) {
	r := hubRigDown(t)
	arrived := hubStandIn(t, r.leafURL, func(*nats.Conn, *nats.Msg) {})
	t.Setenv(hubWaitVar, "20s")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done, said := preflightInBackground(t, ctx, r.leafURL)
	deadline := time.Now().Add(15 * time.Second)
	for len(arrived()) < 2 && time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
	}
	cancel()
	<-done
	said()
	at := arrived()
	if len(at) < 2 {
		t.Fatalf("control: only %d requests reached the silent stand-in", len(at))
	}
	if gap := at[1].Sub(at[0]); gap < 5*time.Second {
		t.Fatalf("the second request came %s after the first: a request was cut short of 5s", gap.Round(time.Millisecond))
	}
}

// restartLeaf takes the local broker away for a moment and brings it back on the
// same port with the same store.
func restartLeaf(t *testing.T, r *leafRig) {
	t.Helper()
	if err := r.leaf.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_, _ = r.leaf.Process.Wait()
	time.Sleep(500 * time.Millisecond)
	r.leaf = r.run(filepath.Join(filepath.Dir(r.hubConf), "leaf.conf"))
	r.waitUp(r.leafURL)
}

// A local broker that restarts during a pause and comes straight back is not a
// lost one: the wait goes on and passes once the hub is up.
func TestPreflightRidesOutAShortLocalRestartDuringTheHubWait(t *testing.T) {
	r := hubRigDown(t)
	t.Setenv(hubWaitVar, "60s")
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	done, said := preflightInBackground(t, ctx, r.leafURL)
	select {
	case err := <-done:
		said()
		t.Fatalf("control: preflight returned before the local broker was restarted: %v", err)
	case <-time.After(2 * time.Second):
	}
	restartLeaf(t, r)
	select {
	case err := <-done:
		said()
		t.Fatalf("preflight gave up on a local broker that had come back: %v", err)
	case <-time.After(7 * time.Second):
	}
	r.startHub()
	select {
	case err := <-done:
		said()
		if err != nil {
			t.Fatalf("preflight failed after the hub came up: %v", err)
		}
	case <-time.After(45 * time.Second):
		said()
		t.Fatal("preflight did not return after the hub came up")
	}
}

// The same when the restart happens while a request is out: the request then
// ends as an unanswered one does, and the wait goes on.
func TestPreflightRidesOutAShortLocalRestartDuringARequest(t *testing.T) {
	r := hubRigDown(t)
	arrived := hubStandIn(t, r.leafURL, func(*nats.Conn, *nats.Msg) {})
	t.Setenv(hubWaitVar, "30s")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done, said := preflightInBackground(t, ctx, r.leafURL)
	deadline := time.Now().Add(10 * time.Second)
	for len(arrived()) == 0 && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if len(arrived()) == 0 {
		cancel()
		<-done
		said()
		t.Fatal("control: no request reached the silent stand-in")
	}
	restartLeaf(t, r)
	select {
	case err := <-done:
		said()
		t.Fatalf("preflight gave up on a local broker that had come back: %v", err)
	case <-time.After(10 * time.Second):
	}
	cancel()
	<-done
	said()
}

// onAttempt sets the attempt hook for one test and returns how many attempts
// have started.
func onAttempt(t *testing.T, f func(n int, nc *nats.Conn, deadline time.Time)) (count func() int) {
	t.Helper()
	var mu sync.Mutex
	n := 0
	old := preflightAttemptHook
	preflightAttemptHook = func(nc *nats.Conn, deadline time.Time) {
		mu.Lock()
		n++
		i := n
		mu.Unlock()
		f(i, nc, deadline)
	}
	t.Cleanup(func() { preflightAttemptHook = old })
	return func() int {
		mu.Lock()
		defer mu.Unlock()
		return n
	}
}

// dropAndReturn drops the connection and waits for it to be back, so the
// attempt that follows runs on a healthy one with the notice still queued.
func dropAndReturn(t *testing.T, nc *nats.Conn) {
	t.Helper()
	before := nc.Stats().Reconnects
	if err := nc.ForceReconnect(); err != nil {
		t.Errorf("control: force reconnect: %v", err)
		return
	}
	until := time.Now().Add(10 * time.Second)
	for nc.Stats().Reconnects == before || !nc.IsConnected() {
		if time.Now().After(until) {
			t.Error("control: the connection did not come back")
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// A drop that has already healed does not turn a missing bucket into something
// to try again: the hub said it is not there.
func TestPreflightRefusesAMissingBucketAfterARecoveredDrop(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	r := startLeafRig(t)
	_, gjs := r.provision(ctx)
	if err := gjs.DeleteKeyValue(ctx, globalPresenceBucket); err != nil {
		t.Fatal(err)
	}
	t.Setenv(hubWaitVar, "60s")
	attempts := onAttempt(t, func(n int, nc *nats.Conn, _ time.Time) {
		if n == 1 {
			dropAndReturn(t, nc)
		}
	})
	err := preflight(ctx, r.leafURL, hubWaitSelf, hubWaitCfg())
	if err == nil || !strings.Contains(err.Error(), "GLOBAL_PRESENCE") {
		t.Fatalf("want a refusal naming the bucket, got %v", err)
	}
	if got := attempts(); got != 1 {
		t.Fatalf("a missing bucket was tried %d times after a recovered drop: %v", got, err)
	}
}

// The same for a publish the local broker refused.
func TestPreflightRefusesALocalPermissionRefusalAfterARecoveredDrop(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	info := "STREAM.INFO.KV_" + globalPresenceBucket
	admin, seat := startScratchServerPublishDeny(t, "$JS.API."+info, "$JS.global.API."+info)
	provision(t, ctx, admin)
	t.Setenv(hubWaitVar, "60s")
	attempts := onAttempt(t, func(n int, nc *nats.Conn, _ time.Time) {
		if n == 1 {
			dropAndReturn(t, nc)
		}
	})
	err := preflight(context.Background(), seat, hubWaitSelf, hubWaitCfg())
	if err == nil {
		t.Fatal("preflight passed although the local broker refuses the hub API")
	}
	if got := attempts(); got != 1 {
		t.Fatalf("a refused publish was tried %d times after a recovered drop: %v", got, err)
	}
}

// No attempt starts at or after the bound, however close to it the last one is.
func TestPreflightHubWaitAttemptsAllStartInsideTheBound(t *testing.T) {
	r := hubRigDown(t)
	t.Setenv(hubWaitVar, "4s")
	var late []time.Duration
	attempts := onAttempt(t, func(_ int, _ *nats.Conn, deadline time.Time) {
		if d := time.Since(deadline); d >= 0 {
			late = append(late, d)
		}
	})
	err := preflight(context.Background(), r.leafURL, hubWaitSelf, hubWaitCfg())
	if err == nil {
		t.Fatal("preflight passed with no hub")
	}
	if got := attempts(); got < 2 {
		t.Fatalf("control: %d attempts, so nothing was retried: %v", got, err)
	}
	if len(late) > 0 {
		t.Fatalf("attempts started %v after the 4s bound: %v", late, err)
	}
}

// The grace for a lost local connection ends at the bound, not after it.
func TestPreflightLocalGraceStopsAtTheBound(t *testing.T) {
	r := hubRigDown(t)
	t.Setenv(hubWaitVar, "4s")
	var mu sync.Mutex
	var bound time.Time
	onAttempt(t, func(_ int, _ *nats.Conn, deadline time.Time) {
		mu.Lock()
		bound = deadline
		mu.Unlock()
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done, said := preflightInBackground(t, ctx, r.leafURL)
	select {
	case err := <-done:
		said()
		t.Fatalf("control: preflight returned before the local broker was removed: %v", err)
	case <-time.After(2 * time.Second):
	}
	if err := r.leaf.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_, _ = r.leaf.Process.Wait()
	select {
	case err := <-done:
		said()
		mu.Lock()
		over := time.Since(bound)
		mu.Unlock()
		if err == nil || !strings.Contains(err.Error(), "local broker") {
			t.Fatalf("want a refusal naming the local broker, got %v", err)
		}
		if over > 1500*time.Millisecond {
			t.Fatalf("preflight returned %s after its 4s bound: %v", over.Round(time.Millisecond), err)
		}
	case <-time.After(20 * time.Second):
		cancel()
		<-done
		said()
		t.Fatal("preflight did not return after the local broker went away")
	}
}
