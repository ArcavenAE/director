package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
)

// A port out of range is a wrong setting: waiting does not mend it.
func TestPreflightBadPortIsNotUnreachable(t *testing.T) {
	bin := buildShim(t, t.TempDir(), true)
	pfWant(t, bin, 1, "preflight", pfEnv(t.TempDir(), "nats://127.0.0.1:99999"), "--preflight")
}

// A password holding a comma is split into two "servers", and neither half may
// be printed, whatever the first half happens to parse as.
func TestPreflightPrintsNoPartOfASplitLogin(t *testing.T) {
	bin := buildShim(t, t.TempDir(), true)
	dead := strings.TrimPrefix(pfClosedURL(t), "nats://")
	for name, tc := range map[string]struct {
		url    string
		secret []string
	}{
		"letters before the comma": {"nats://u:zqhead,zqtail@" + dead, []string{"zqhead", "zqtail"}},
		"digits before the comma":  {"nats://u:48213,zqtail@" + dead, []string{"48213", "zqtail"}},
		"an at sign and a comma":   {"nats://u:zqhead@zqmid,zqtail@" + dead, []string{"zqhead", "zqmid", "zqtail"}},
		"digits before a slash":    {"nats://u:48213/zqtail@" + dead, []string{"48213", "zqtail"}},
	} {
		t.Run(name, func(t *testing.T) {
			_, out := pfRun(t, bin, pfEnv(t.TempDir(), tc.url), "--preflight")
			for _, part := range tc.secret {
				if strings.Contains(out, part) {
					t.Errorf("part of the password (%s) is in the output:\n%s", part, out)
				}
			}
		})
	}
}

// The control: an address that can be read safely is still named.
func TestPreflightStillNamesAReadableAddress(t *testing.T) {
	bin := buildShim(t, t.TempDir(), true)
	dead := strings.TrimPrefix(pfClosedURL(t), "nats://")
	for name, url := range map[string]string{
		"one server with a login": "nats://u:url-secret@" + dead,
		"two servers, no login":   "nats://" + dead + ",nats://" + dead,
		"no scheme":               dead,
	} {
		t.Run(name, func(t *testing.T) {
			_, out := pfRun(t, bin, pfEnv(t.TempDir(), url), "--preflight")
			if !strings.Contains(out, dead) || strings.Contains(out, "url-secret") {
				t.Errorf("want the address and no login:\n%s", out)
			}
		})
	}
}

// pfNoInbox is a scratch server whose "seat" login may publish anything and may
// not subscribe to its reply inbox.
func pfNoInbox(t *testing.T) (adminURL, seatURL string) {
	t.Helper()
	bin, err := exec.LookPath("nats-server")
	if err != nil {
		t.Skip("nats-server not on PATH")
	}
	addr := strings.TrimPrefix(pfClosedURL(t), "nats://")
	dir := t.TempDir()
	conf := filepath.Join(dir, "s.conf")
	body := fmt.Sprintf(`listen: %s
jetstream { store_dir: %q }
authorization {
  users = [
    {user: admin, password: admin}
    {user: seat, password: seat, permissions: {publish: {allow: [">"]}, subscribe: {allow: [">"], deny: ["_INBOX.>"]}}}
  ]
}
`, addr, filepath.Join(dir, "js"))
	if err := os.WriteFile(conf, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "-c", conf)
	if err := startNatsProcess(t, cmd); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _, _ = cmd.Process.Wait() })
	adminURL = "nats://admin:admin@" + addr
	for i := 0; i < 100; i++ {
		if nc, err := nats.Connect(adminURL); err == nil {
			nc.Close()
			return adminURL, "nats://seat:seat@" + addr
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("scratch nats-server did not come up")
	return "", ""
}

// A denied subscription leaves a request unanswered, and is a refusal.
func TestPreflightDeniedInboxIsNotUnreachable(t *testing.T) {
	bin := buildShim(t, t.TempDir(), true)
	admin, seat := pfNoInbox(t)
	pfProvision(t, admin, true, true)
	pfWant(t, bin, 1, "preflight", pfEnv(t.TempDir(), seat), "--preflight")
}

// Go ends a URL's authority at "/", "?" or "#", so a password holding one can
// parse as a user and a host, and the rest of it names the error.
func TestPreflightPrintsNoPartOfALoginCutByADelimiter(t *testing.T) {
	bin := buildShim(t, t.TempDir(), true)
	dead := strings.TrimPrefix(pfClosedURL(t), "nats://")
	for name, sep := range map[string]string{"slash": "/", "query": "?", "fragment": "#"} {
		t.Run(name, func(t *testing.T) {
			_, out := pfRun(t, bin, pfEnv(t.TempDir(), "nats://u:p@zqhost"+sep+"zqtail@"+dead), "--preflight")
			for _, part := range []string{"zqhost", "zqtail"} {
				if strings.Contains(out, part) {
					t.Errorf("part of the password (%s) is in the output:\n%s", part, out)
				}
			}
		})
	}
}

// An "@" in a path or a query may be the end of a login that was cut there, so
// such an address is held back even when it carries no login. The controls are
// the addresses with no scheme and with an IPv6 host, which are still named.
func TestUnreadableServersHoldsAnAtSignInAPathOrQuery(t *testing.T) {
	for name, tc := range map[string]struct {
		url  string
		held bool
		addr string // what an accepted row's message still names
	}{
		"at sign in a path":            {"nats://zqhost:4222/zq@tail", true, ""},
		"at sign in a query":           {"nats://zqhost:4222?zq=a@tail", true, ""},
		"at sign in a path, no scheme": {"zqhost:4222/zq@tail", true, ""},
		"at sign in a path, IPv6":      {"nats://[::1]:4222/zq@tail", true, ""},
		"no scheme":                    {"zqhost:4222", false, "zqhost:4222"},
		"no scheme with a login":       {"u:url-secret@zqhost:4222", false, "zqhost:4222"},
		"IPv6":                         {"nats://[::1]:4222", false, "[::1]:4222"},
		"IPv6 with a login":            {"nats://u:url-secret@[::1]:4222", false, "[::1]:4222"},
		"IPv6 with a login, no scheme": {"u:url-secret@[::1]:4222", false, "[::1]:4222"},
		"escaped at sign in a path":    {"nats://u:url-secret@zqhost:4222/a%40b", false, "zqhost:4222"},
	} {
		t.Run(name, func(t *testing.T) {
			if got := unreadableServers(tc.url); got != tc.held {
				t.Fatalf("unreadableServers(%q) = %v, want %v", tc.url, got, tc.held)
			}
			msg := brokerUnreachable(errors.New("no answer"), tc.url).Error()
			if strings.Contains(msg, "url-secret") || (tc.held && strings.Contains(msg, "tail")) {
				t.Errorf("the message carries what it must not: %s", msg)
			}
			if !strings.Contains(msg, tc.addr) {
				t.Errorf("the message does not name %s: %s", tc.addr, msg)
			}
		})
	}
}
