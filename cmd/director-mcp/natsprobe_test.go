package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A nats-server on PATH that never answers, as a version manager's shim waiting
// on a prompt does, must not hold the command (aae-orc-96m7v). The stub does not
// exec, so its child keeps the output pipe open after the shell is killed. The
// sleep is short enough that nothing outlives a failed run for long.
func TestNatsServerProbeGivesUpOnAServerThatNeverAnswers(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "nats-server"), []byte("#!/bin/sh\nsleep 30 &\necho $! > \"$(dirname \"$0\")/child.pid\"\nwait\n"), 0o755); err != nil {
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
		// The shim's child must not outlive the bound.
		b, rerr := os.ReadFile(filepath.Join(dir, "child.pid"))
		if rerr != nil {
			t.Fatal(rerr)
		}
		pid, rerr := strconv.Atoi(strings.TrimSpace(string(b)))
		if rerr != nil {
			t.Fatal(rerr)
		}
		for end := time.Now().Add(2 * time.Second); syscall.Kill(pid, 0) == nil; time.Sleep(20 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("the shim's child %d is still running after natsServer returned", pid)
			}
		}
	case <-time.After(20 * time.Second):
		t.Fatal("natsServer is still waiting after 20 s on a nats-server --version that never answers")
	}
}
