// Every test start of nats-server goes through startNatsProcess, so that a
// server ends with the test binary that started it (aae-orc-ets0q).
package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// startNatsProcess starts a test's nats-server.
func startNatsProcess(t testing.TB, cmd *exec.Cmd) error {
	t.Helper()
	return cmd.Start()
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
