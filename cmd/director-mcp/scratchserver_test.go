// Every test start of nats-server goes through startNatsProcess, so that a
// server ends with the test binary that started it (aae-orc-ets0q).
package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// scratchWatcher reads the server's pid, then waits for its stdin to close,
// which happens when the test process goes away, and ends that pid. It runs in
// its own process group, so a signal sent to the test's group does not end it
// first.
const scratchWatcher = `read -r pid || exit 0; read -r _; kill -KILL "$pid" 2>/dev/null`

// startNatsProcess starts a test's nats-server so that it ends when the test
// binary does, however that happens.
func startNatsProcess(t testing.TB, cmd *exec.Cmd) error {
	t.Helper()
	_, _, err := startWatched(t, cmd)
	return err
}

// startWatched also returns the watcher and a channel that closes once the
// watcher is gone. The server holds the write end of a pipe, so the read below
// returns as soon as the server has ended, however it was stopped, and the
// watcher is killed before it can signal a pid that is no longer the server's.
func startWatched(t testing.TB, cmd *exec.Cmd) (*exec.Cmd, <-chan struct{}, error) {
	t.Helper()
	watcher := exec.Command("/bin/sh", "-c", scratchWatcher)
	watcher.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdin, err := watcher.StdinPipe()
	if err != nil {
		return nil, nil, err
	}
	alive, held, err := os.Pipe()
	if err != nil {
		return nil, nil, err
	}
	if err := watcher.Start(); err != nil {
		alive.Close()
		held.Close()
		return nil, nil, err
	}
	disarm := func() { _ = watcher.Process.Kill(); _ = watcher.Wait() }
	cmd.ExtraFiles = append(cmd.ExtraFiles, held)
	err = cmd.Start()
	held.Close()
	if err != nil {
		disarm()
		alive.Close()
		return nil, nil, err
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = io.Copy(io.Discard, alive)
		disarm()
		alive.Close()
	}()
	// Runs at the end of the test: whatever is still up is ended here.
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Errorf("the watcher of nats-server pid %d did not end", cmd.Process.Pid)
		}
	})
	if _, err := fmt.Fprintln(stdin, cmd.Process.Pid); err != nil {
		return nil, nil, fmt.Errorf("arming the watcher: %w", err)
	}
	return watcher, done, nil
}

const scratchPidFileEnv = "DIRECTOR_TEST_SCRATCH_PIDFILE"

// TestScratchServerHolderChild is the child of the test below. It starts a
// server, records its pid and waits to be ended from outside.
func TestScratchServerHolderChild(t *testing.T) {
	pidFile := os.Getenv(scratchPidFileEnv)
	if pidFile == "" {
		t.Skip("runs only as the child of TestScratchServerEndsWithTheTestBinary")
	}
	bin, err := exec.LookPath("nats-server")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "-a", "127.0.0.1", "-p", "-1")
	if err := startNatsProcess(t, cmd); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _, _ = cmd.Process.Wait() })
	if err := os.WriteFile(pidFile+".tmp", []byte(strconv.Itoa(cmd.Process.Pid)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(pidFile+".tmp", pidFile); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Minute)
}

// A test binary that hits -timeout or is killed runs no t.Cleanup. Its server
// has to end anyway.
func TestScratchServerEndsWithTheTestBinary(t *testing.T) {
	for _, tc := range []struct {
		name, timeout string
		kill          bool
	}{
		{name: "timeout", timeout: "5s"},
		{name: "killed", timeout: "60s", kill: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			pidFile := filepath.Join(dir, "server.pid")
			child := exec.Command(os.Args[0], "-test.run=^TestScratchServerHolderChild$", "-test.timeout="+tc.timeout)
			child.Env = append(os.Environ(), scratchPidFileEnv+"="+pidFile, "TMPDIR="+dir)
			var out bytes.Buffer
			child.Stdout, child.Stderr = &out, &out
			child.WaitDelay = 5 * time.Second
			if err := child.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = child.Process.Kill() })

			pid := 0
			for end := time.Now().Add(4 * time.Second); pid == 0 && time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
				b, err := os.ReadFile(pidFile)
				if err == nil {
					pid, _ = strconv.Atoi(string(b))
				}
			}
			if pid == 0 {
				_ = child.Process.Kill()
				_ = child.Wait()
				t.Fatalf("the child recorded no server pid:\n%s", out.String())
			}
			if tc.kill {
				if err := child.Process.Kill(); err != nil {
					t.Fatal(err)
				}
			}
			_ = child.Wait()
			if !tc.kill && !strings.Contains(out.String(), "test timed out") {
				t.Fatalf("the child did not end by -timeout:\n%s", out.String())
			}

			for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
				if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
					return
				}
			}
			t.Errorf("nats-server pid %d is still running 5s after its test binary ended", pid)
			// This test started that server, by way of its child, so it ends it.
			_ = syscall.Kill(pid, syscall.SIGKILL)
		})
	}
}

// A server that is stopped in the ordinary way takes its watcher with it, and
// the watcher is killed, not left to run its own kill on that pid.
func TestScratchWatcherEndsWithItsServer(t *testing.T) {
	bin, err := exec.LookPath("nats-server")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "-a", "127.0.0.1", "-p", "-1")
	watcher, done, err := startWatched(t, cmd)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
		t.Fatal("the watcher ended while its server was running")
	case <-time.After(300 * time.Millisecond):
	}
	_ = cmd.Process.Kill()
	_, _ = cmd.Process.Wait()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the watcher is still running 5s after its server ended")
	}
	if ws, ok := watcher.ProcessState.Sys().(syscall.WaitStatus); !ok || ws.Signal() != syscall.SIGKILL {
		t.Errorf("the watcher ended as %v, want killed", watcher.ProcessState)
	}
}

// A test file that builds a nats-server command starts it with the helper.
func TestEveryScratchNatsServerUsesTheHelper(t *testing.T) {
	files, err := filepath.Glob("*_test.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("no test files read: %v", err)
	}
	serverCmd := regexp.MustCompile(`bin, "-[ac]"`)
	helper := regexp.MustCompile(`(startNatsProcess|startWatched)\((t|r\.t), `)
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if n, m := len(serverCmd.FindAll(b, -1)), len(helper.FindAll(b, -1)); n > m {
			t.Errorf("%s builds %d nats-server commands and starts %d with startNatsProcess", f, n, m)
		}
	}
}
