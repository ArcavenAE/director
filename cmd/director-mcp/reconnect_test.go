package main

// The shim must keep reconnecting through a host bus outage of any length, and
// must say when its connection ends without being asked to (aae-orc I-870).
//
// With the nats.go defaults the client gives up after 60 reconnect attempts, about
// two minutes at the 2 s default wait, and then holds a closed connection that
// nothing reports. These tests run against a scratch nats-server the test starts
// and stops, on a random loopback port with its own directory, never the live bus.
// They shorten the reconnect wait through dialReconnectWait so an outage of five
// times the old attempt budget takes seconds.

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
)

type scratchNats struct {
	bin  string
	port int
	dir  string
	pass string // when set, the server requires user "u" with this password
	deny string // when set (with pass), user "u" may not publish to this subject
	cmd  *exec.Cmd
}

func newScratchNats(t *testing.T, pass string) *scratchNats {
	t.Helper()
	bin, err := exec.LookPath("nats-server")
	if err != nil {
		t.Skip("nats-server not on PATH")
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	s := &scratchNats{bin: bin, port: port, dir: t.TempDir(), pass: pass}
	t.Cleanup(func() { s.stop() })
	return s
}

func (s *scratchNats) url() string { return fmt.Sprintf("nats://127.0.0.1:%d", s.port) }

// start writes the config and starts the server, then waits until it accepts a
// connection that presents the right credential.
func (s *scratchNats) start(t *testing.T) {
	t.Helper()
	body := fmt.Sprintf("listen: 127.0.0.1:%d\n", s.port)
	switch {
	case s.pass != "" && s.deny != "":
		body += fmt.Sprintf("authorization { users: [ { user: u, password: %q, permissions: { publish: { deny: [%q] } } } ] }\n", s.pass, s.deny)
	case s.pass != "":
		body += fmt.Sprintf("authorization { user: u, password: %q }\n", s.pass)
	}
	conf := filepath.Join(s.dir, "s.conf")
	if err := os.WriteFile(conf, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	s.cmd = exec.Command(s.bin, "-c", conf)
	if err := startNatsProcess(t, s.cmd); err != nil {
		t.Fatal(err)
	}
	var opts []nats.Option
	if s.pass != "" {
		opts = append(opts, nats.UserInfo("u", s.pass))
	}
	for i := 0; i < 100; i++ {
		if nc, err := nats.Connect(s.url(), opts...); err == nil {
			nc.Close()
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("scratch nats-server did not come up")
}

func (s *scratchNats) stop() {
	if s.cmd != nil && s.cmd.Process != nil {
		_ = s.cmd.Process.Kill()
		_, _ = s.cmd.Process.Wait()
		s.cmd = nil
	}
}

// noBusCredentials clears the four variables dialRing reads through natsAuthOption, so a
// run on a seat host never presents the seat's own bus credential to the scratch server.
func noBusCredentials(t *testing.T) {
	t.Helper()
	for _, name := range []string{"DIRECTOR_NATS_CREDS", "DIRECTOR_NATS_USER", "DIRECTOR_NATS_PASS_FILE", "DIRECTOR_NATS_PASS"} {
		t.Setenv(name, "")
	}
}

// shortReconnect sets a 10 ms reconnect wait with no jitter for the test, so the
// old budget of 60 attempts is under a second.
func shortReconnect(t *testing.T) {
	t.Helper()
	w, j, jt := dialReconnectWait, dialReconnectJitter, dialReconnectJitterTLS
	dialReconnectWait, dialReconnectJitter, dialReconnectJitterTLS = 10*time.Millisecond, 0, 0
	t.Cleanup(func() { dialReconnectWait, dialReconnectJitter, dialReconnectJitterTLS = w, j, jt })
}

type closedReports struct {
	mu   sync.Mutex
	got  []string
	errs []error
}

func (c *closedReports) note(name string, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.got = append(c.got, name)
	c.errs = append(c.errs, err)
}

// snapshot returns the reports for this test's own connection, so a report from
// a connection an earlier test left open is not counted.
func (c *closedReports) snapshot(agentID string) (names []string, errs []error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i, name := range c.got {
		if name == "director-mcp/"+agentID {
			names, errs = append(names, name), append(errs, c.errs[i])
		}
	}
	return names, errs
}

// captureClosedReports replaces the report for the test and restores it after.
func captureClosedReports(t *testing.T) *closedReports {
	t.Helper()
	c := &closedReports{}
	note := c.note
	old := closedReportHook.Swap(&note)
	// A refused credential starts the leave-the-process probe (refusedexit.go);
	// an in-process test must not end the test binary.
	noExit := func(int) {}
	oldExit := refusedExitHook.Swap(&noExit)
	t.Cleanup(func() {
		stopRefusedProbes() // before the real exit comes back, so no probe outlives the test
		closedReportHook.Store(old)
		refusedExitHook.Store(oldExit)
	})
	return c
}

func TestShimReconnectsAfterAnOutageLongerThanTheOldAttemptBudget(t *testing.T) {
	noBusCredentials(t)
	shortReconnect(t)
	srv := newScratchNats(t, "")
	srv.start(t)
	nc, _, err := dialRing(srv.url(), Sender{AgentID: "reconnect-outage"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(nc.Close)
	srv.stop()
	// 60 attempts at 10 ms is under a second; stay down five times as long.
	time.Sleep(5 * time.Second)
	if nc.IsClosed() {
		t.Fatalf("the connection gave up during the outage (last error: %v)", nc.LastError())
	}
	srv.start(t)
	deadline := time.Now().Add(10 * time.Second)
	for nc.Status() != nats.CONNECTED && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if nc.Status() != nats.CONNECTED {
		t.Fatalf("the shim did not reconnect after the server came back: status %v, last error %v", nc.Status(), nc.LastError())
	}
}

func TestAConnectionThatEndsUnaskedIsReported(t *testing.T) {
	shortReconnect(t)
	reports := captureClosedReports(t)
	srv := newScratchNats(t, "one")
	srv.start(t)
	pass := filepath.Join(t.TempDir(), "pass")
	if err := os.WriteFile(pass, []byte("one\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	noBusCredentials(t)
	t.Setenv("DIRECTOR_NATS_USER", "u")
	t.Setenv("DIRECTOR_NATS_PASS_FILE", pass)
	nc, _, err := dialRing(srv.url(), Sender{AgentID: "reconnect-closed"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(nc.Close)
	// The broker comes back with a different password and the password file still
	// holds the old one, so every reconnect is refused and the client ends the
	// connection on its own.
	srv.stop()
	srv.pass = "two"
	srv.start(t)
	deadline := time.Now().Add(10 * time.Second)
	for !nc.IsClosed() && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if !nc.IsClosed() {
		t.Fatalf("the connection was expected to end on the refused credential; status %v", nc.Status())
	}
	time.Sleep(500 * time.Millisecond)
	names, errs := reports.snapshot("reconnect-closed")
	if len(names) != 1 {
		t.Fatalf("an unasked close must be reported once, got %d reports: %v", len(names), names)
	}
	if names[0] != "director-mcp/reconnect-closed" || errs[0] == nil {
		t.Fatalf("the report must name the connection and carry the error: %q, %v", names[0], errs[0])
	}
}

func TestAnOrderlyCloseIsNotReported(t *testing.T) {
	noBusCredentials(t)
	shortReconnect(t)
	reports := captureClosedReports(t)
	srv := newScratchNats(t, "")
	srv.start(t)
	nc, _, err := dialRing(srv.url(), Sender{AgentID: "reconnect-orderly"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	nc.Close()
	time.Sleep(500 * time.Millisecond)
	if names, _ := reports.snapshot("reconnect-orderly"); len(names) != 0 {
		t.Fatalf("a close the caller asked for must not be reported: %v", names)
	}
}

// A permission violation sets the connection's last error without closing it, and a
// later Close() would run the ClosedHandler with that error still set. An exit the
// caller asked for must say nothing (director#770 review, Q2).
func TestAnOrderlyCloseAfterADeniedPublishIsNotReported(t *testing.T) {
	noBusCredentials(t)
	t.Setenv("DIRECTOR_NATS_USER", "u")
	t.Setenv("DIRECTOR_NATS_PASS", "pw")
	shortReconnect(t)
	reports := captureClosedReports(t)
	srv := newScratchNats(t, "pw")
	srv.deny = "denied.>"
	srv.start(t)
	nc, _, err := dialRing(srv.url(), Sender{AgentID: "reconnect-denied"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := nc.Publish("denied.subject", []byte("x")); err != nil {
		t.Fatal(err)
	}
	_ = nc.Flush()
	deadline := time.Now().Add(5 * time.Second)
	for nc.LastError() == nil && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if nc.LastError() == nil {
		t.Fatal("the broker did not deny the publish, so the case is not set up")
	}
	if nc.IsClosed() {
		t.Fatal("a permission violation must not close the connection")
	}
	nc.Close()
	time.Sleep(500 * time.Millisecond)
	if names, errs := reports.snapshot("reconnect-denied"); len(names) != 0 {
		t.Fatalf("a close the caller asked for must not be reported, got %v (%v)", names, errs)
	}
}
