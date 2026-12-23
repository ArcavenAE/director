package main

// A shim whose bus credential the broker refuses ends its connection for good,
// and nothing dials again, so a seat whose password file was then repaired
// stays off the bus until someone restarts it by hand (ArcavenAE/director#835).
// The shim must leave the process, so a restart comes up on the repaired file,
// once the repaired file would connect. The test runs the shim's dial in a
// child process against a scratch nats-server, because the behavior under test
// is the process ending.

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const refusedChildEnv = "DIRECTOR_TEST_REFUSED_CHILD_URL"

// TestRefusedCredentialChild is the child half. Run on its own it does nothing.
func TestRefusedCredentialChild(t *testing.T) {
	url := os.Getenv(refusedChildEnv)
	if url == "" {
		t.Skip("child half of TestAShimWhoseCredentialWasRefusedLeavesOnceTheFileIsFixed")
	}
	shortReconnect(t)
	// Say each probe dial on stderr, so the parent can tell a shim that left
	// because a dial connected from one that left because a timer ran.
	realBeat := refusedBeat
	refusedBeat = func(cause string) {
		fmt.Fprintln(os.Stderr, "final-beat "+cause)
		realBeat(cause)
	}
	if b := os.Getenv("DIRECTOR_TEST_REFUSED_CHILD_BOUND"); b != "" {
		d, err := time.ParseDuration(b)
		if err != nil {
			os.Exit(4)
		}
		refusedProbePolicy = retryPolicy{first: 200 * time.Millisecond, max: 200 * time.Millisecond, total: d}
	}
	realDial := refusedDial
	refusedDial = func(servers string) error {
		err := realDial(servers)
		if err == nil {
			fmt.Fprintln(os.Stderr, "probe-dial ok")
		} else {
			fmt.Fprintln(os.Stderr, "probe-dial refused")
		}
		return err
	}
	if _, _, err := dialRing(url, Sender{AgentID: "refused-child"}, nil); err != nil {
		os.Exit(3)
	}
	time.Sleep(time.Minute) // the shim's other work; a clean exit is the shim leaving
}

// childLog is the child's stderr, read while it runs.
type childLog struct {
	mu sync.Mutex
	b  strings.Builder
}

func (c *childLog) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.b.Write(p)
}

func (c *childLog) text() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.b.String()
}

func (c *childLog) count(s string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return strings.Count(c.b.String(), s)
}

// refusedShim starts the child on a scratch broker that then comes back with a
// new password while the pass file still holds the old one, so the child's
// connection is refused and closed. It returns the child's exit channel and the
// pass file.
func refusedShim(t *testing.T, extraEnv ...string) (done chan error, pass string, log *childLog) {
	t.Helper()
	noBusCredentials(t)
	srv := newScratchNats(t, "one")
	srv.start(t)
	pass = filepath.Join(t.TempDir(), "pass")
	if err := os.WriteFile(pass, []byte("one\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestRefusedCredentialChild$", "-test.timeout=60s")
	cmd.Env = append(os.Environ(), refusedChildEnv+"="+srv.url(), "DIRECTOR_NATS_USER=u", "DIRECTOR_NATS_PASS_FILE="+pass)
	cmd.Env = append(cmd.Env, extraEnv...)
	log = &childLog{}
	cmd.Stderr = log
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done = make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	t.Cleanup(func() { _ = cmd.Process.Kill() }) // an error means it had already left
	time.Sleep(1500 * time.Millisecond)          // the child has connected
	srv.stop()
	srv.pass = "two"
	srv.start(t)
	return done, pass, log
}

func TestAShimWhoseCredentialWasRefusedLeavesOnceTheFileIsFixed(t *testing.T) {
	done, pass, log := refusedShim(t)
	time.Sleep(2 * time.Second)
	select {
	case err := <-done:
		t.Fatalf("the child left while the password file was still wrong: %v", err)
	default:
	}
	// The launcher repairs the file.
	if err := os.WriteFile(pass, []byte("two\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("the child must leave with a nonzero status so its launcher restarts it")
		}
		// It left because a dial connected, not because a timer ran.
		if log.count("probe-dial refused") == 0 || log.count("probe-dial ok") != 1 {
			t.Fatalf("the child left without probing: %d refused dials and %d accepted dials in its log", log.count("probe-dial refused"), log.count("probe-dial ok"))
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the shim stayed up with a closed bus connection after the password file was fixed")
	}
}

// The shim leaves because the file was repaired, not because a timer ran: with
// the file still wrong it stays up through a wait longer than the first probes.
func TestAShimWhoseCredentialIsStillRefusedStaysWhileTheFileIsWrong(t *testing.T) {
	done, _, log := refusedShim(t)
	select {
	case err := <-done:
		t.Fatalf("the child left with the password file still wrong: %v", err)
	case <-time.After(10 * time.Second):
	}
	// It is still probing: a wait of any length cannot tell a probe from a timer,
	// so the dials are counted too.
	if n := log.count("probe-dial refused"); n < 2 {
		t.Fatalf("the child stayed up but probed %d times in 10s, want at least 2", n)
	}
}
