package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A nats-server on PATH that never answers, as a version manager's shim waiting
// on a prompt does, must not hold the command (aae-orc-96m7v). The stub does not
// exec, so its child keeps the output pipe open after the shell is killed. The
// sleep is short enough that nothing outlives a failed run for long.
func TestNatsServerProbeGivesUpOnAServerThatNeverAnswers(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "nats-server"), []byte("#!/bin/sh\nsleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":/usr/bin:/bin")
	done := make(chan error, 1)
	go func() {
		_, _, err := natsServer()
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("natsServer accepted a nats-server that printed no version")
		}
	case <-time.After(20 * time.Second):
		t.Fatal("natsServer is still waiting after 20 s on a nats-server --version that never answers")
	}
}
