package main

// Each client uses an inbox of its own, named for the bus user it connects as.
// The tests stand up a few lines of the NATS protocol in-process, so they need
// no nats-server.

import (
	"bufio"
	"fmt"
	"net"
	"strings"
	"testing"
)

// greetingBroker accepts connections, sends INFO and answers each PING.
func greetingBroker(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				fmt.Fprint(c, "INFO {\"server_id\":\"fake\",\"version\":\"2.11.0\",\"proto\":1,\"headers\":true,\"max_payload\":1048576}\r\n")
				for r := bufio.NewScanner(c); r.Scan(); {
					if strings.HasPrefix(r.Text(), "PING") {
						fmt.Fprint(c, "PONG\r\n")
					}
				}
			}()
		}
	}()
	return "nats://" + l.Addr().String()
}

func TestInboxIsNamedForTheBusUser(t *testing.T) {
	for _, tc := range []struct{ name, user, want string }{
		{"a team user", "teamx", "_INBOX.teamx."},
		// A role user's dot is written as ~, so the user stays one subject token.
		{"a role user", "teamx.roley", "_INBOX.teamx~roley."},
		{"the director", "director", "_INBOX.director."},
		{"no user", "", "_INBOX."},
		{"a user that is not a subject name", "team x*", "_INBOX."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			noBusCredentials(t)
			t.Setenv("DIRECTOR_NATS_USER", tc.user)
			nc, _, err := dial(greetingBroker(t), Sender{AgentID: "a"})
			if err != nil {
				t.Fatalf("dial: %v", err)
			}
			defer nc.Close()
			inbox := nc.NewInbox()
			token := inbox[strings.LastIndex(inbox, ".")+1:]
			if got := strings.TrimSuffix(inbox, token); got != tc.want {
				t.Errorf("inbox prefix = %q, want %q", got, tc.want)
			}
		})
	}
}
