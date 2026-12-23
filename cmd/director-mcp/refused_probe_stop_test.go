package main

// A probe started by one test must not call the exit from a later one. CI ran
// the whole package past the probe's 5 minute bound; a probe left running by
// TestTheClosedResultNamesTheRefusalThatEndedTheConnection then called the real
// os.Exit(1) inside another test, and the run ended with the probe's stderr line,
// FAIL and no failing test named (ArcavenAE/director#837, round 2).

import (
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// startRefusedProbe ends a connection on a refused credential, as
// TestAConnectionThatEndsUnaskedIsReported does, with a probe that never
// connects and a bound of one second, under captureClosedReports.
func startRefusedProbe(t *testing.T) {
	t.Helper()
	shortReconnect(t)
	captureClosedReports(t)
	oldDial, oldPol := refusedDial, refusedProbePolicy
	refusedDial = func(string) error { return os.ErrPermission }
	refusedProbePolicy = retryPolicy{first: 100 * time.Millisecond, max: 100 * time.Millisecond, total: time.Second}
	_, _ = oldDial, oldPol // not restored: stands for the real bound passing while a later test runs
	srv := newScratchNats(t, "one")
	srv.start(t)
	pass := filepath.Join(t.TempDir(), "pass")
	if err := os.WriteFile(pass, []byte("one\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	noBusCredentials(t)
	t.Setenv("DIRECTOR_NATS_USER", "u")
	t.Setenv("DIRECTOR_NATS_PASS_FILE", pass)
	nc, _, err := dialRing(srv.url(), Sender{AgentID: "probe-stop"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(nc.Close)
	srv.stop()
	srv.pass = "two"
	srv.start(t)
	deadline := time.Now().Add(10 * time.Second)
	for !nc.IsClosed() && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if !nc.IsClosed() {
		t.Fatal("the connection did not end on the refused credential")
	}
}

func TestAProbeDoesNotOutliveTheTestThatStartedIt(t *testing.T) {
	oldDial, oldPol, oldExit := refusedDial, refusedProbePolicy, refusedExitHook.Load()
	t.Cleanup(func() {
		refusedDial, refusedProbePolicy = oldDial, oldPol
		refusedExitHook.Store(oldExit)
	})
	// The subtest ends with its cleanup, which gives the real exit back. The bound
	// is left short on purpose: it stands for the real 5 minutes passing while a
	// later test runs.
	t.Run("starts a probe", startRefusedProbe)
	var exited atomic.Bool
	note := func(int) { exited.Store(true) }
	refusedExitHook.Store(&note)
	time.Sleep(3 * time.Second)
	if exited.Load() {
		t.Fatal("a probe left running by an earlier test called the exit")
	}
}
