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
