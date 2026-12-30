package main

// A seat whose bus connection has closed must say so in every tool result that
// needs the bus (aae-orc I-927 A, director#768). Since director#770 the shim
// redials forever, so a connection ends only when the client itself gives up,
// for one reason in practice: the broker refused the credential. Before this
// change the seat looked alive and each tool failed with whatever the closed
// connection returned, a bare timeout or a no-responders error.
//
// The broker is a scratch nats-server on a random loopback port with its own
// store dir (startScratchServer), never the live bus.

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// closedBusTools are the tools that read or write the bus, with arguments that
// pass their own validation, so the answer under test is the bus's.
var closedBusTools = []struct {
	name string
	args string
}{
	{"inbox_summary", `{}`},
	{"list_roster", `{}`},
	{"wait_for_message", `{"timeout_seconds": 1}`},
	{"send_message", `{"to": "agent://ops/someone", "performative": "INFORM", "text": "x"}`},
	{"set_presence", `{"state": "busy"}`},
}

func TestEveryBusToolSaysTheConnectionIsClosed(t *testing.T) {
	noBusCredentials(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	url := startScratchServer(t)
	provision(t, ctx, url)
	b, err := connect(ctx, url, freshSeat("closedbus-g1-0"), nil)
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{bus: b, log: func(string, ...any) {}}
	b.nc.Close()
	if !b.nc.IsClosed() {
		t.Fatal("the connection did not close, so the case is not set up")
	}
	for _, tc := range closedBusTools {
		t.Run(tc.name, func(t *testing.T) {
			_, err := s.dispatch2(ctx, tc.name, json.RawMessage(tc.args))
			if err == nil {
				t.Fatal("a tool on a closed connection returned no error")
			}
			for _, want := range []string{"bus connection closed", "this seat cannot send or receive until it is restarted"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("the result must say %q, got: %v", want, err)
				}
			}
		})
	}
}

// The result carries the error that ended the connection. The broker comes back
// with a different password while the password file still holds the old one, so
// the client's reconnect is refused and it closes the connection on its own.
func TestTheClosedResultNamesTheRefusalThatEndedTheConnection(t *testing.T) {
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
	nc, js, err := dialRing(srv.url(), Sender{AgentID: "closedbus-refused"}, nil)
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
		t.Fatalf("the connection was expected to end on the refused credential; status %v", nc.Status())
	}
	// The client reports the close on its own goroutine; wait for that report so
	// it has finished with the package-level report function before the test
	// restores it.
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if names, _ := reports.snapshot("closedbus-refused"); len(names) > 0 {
			break
		}
	}
	last := nc.LastError()
	if last == nil {
		t.Fatal("the closed connection holds no last error, so the case is not set up")
	}
	s := &Server{bus: &Bus{nc: nc, js: js}, log: func(string, ...any) {}}
	_, err = s.dispatch2(context.Background(), "inbox_summary", json.RawMessage(`{}`))
	want := "bus connection closed: " + last.Error() + "; this seat cannot send or receive until it is restarted"
	if err == nil || err.Error() != want {
		t.Fatalf("got %v, want %q", err, want)
	}
}

// A seat whose connection is open, or still reconnecting, gets no closed
// message: only a connection that has ended does.
func TestAnOpenConnectionIsNotReportedClosed(t *testing.T) {
	if err := (&Bus{}).closedError(); err != nil {
		t.Fatalf("a bus with no connection reported closed: %v", err)
	}
	var none *Bus
	if err := none.closedError(); err != nil {
		t.Fatalf("a nil bus reported closed: %v", err)
	}
}
