package main

// A shim whose bus credential the broker refuses ends its connection for good,
// and nothing dials again, so a seat whose password file was then repaired
// stays off the bus until someone restarts it by hand (ArcavenAE/director#835).
// The shim must leave the process, so a restart comes up on the repaired file,
// once the repaired file would connect. The test runs the shim's dial in a
// child process against a scratch nats-server, because the behavior under test
// is the process ending.

import (
	"os"
	"os/exec"
	"path/filepath"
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
	if _, _, err := dialRing(url, Sender{AgentID: "refused-child"}, nil); err != nil {
		os.Exit(3)
	}
	time.Sleep(time.Minute) // the shim's other work; a clean exit is the shim leaving
}

// refusedShim starts the child on a scratch broker that then comes back with a
// new password while the pass file still holds the old one, so the child's
// connection is refused and closed. It returns the child's exit channel and the
// pass file.
func refusedShim(t *testing.T) (done chan error, pass string) {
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
	return done, pass
}

func TestAShimWhoseCredentialWasRefusedLeavesOnceTheFileIsFixed(t *testing.T) {
	done, pass := refusedShim(t)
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
	case <-time.After(20 * time.Second):
		t.Fatal("the shim stayed up with a closed bus connection after the password file was fixed")
	}
}

// The shim leaves because the file was repaired, not because a timer ran: with
// the file still wrong it stays up through a wait longer than the first probes.
func TestAShimWhoseCredentialIsStillRefusedStaysWhileTheFileIsWrong(t *testing.T) {
	done, _ := refusedShim(t)
	select {
	case err := <-done:
		t.Fatalf("the child left with the password file still wrong: %v", err)
	case <-time.After(10 * time.Second):
	}
}
