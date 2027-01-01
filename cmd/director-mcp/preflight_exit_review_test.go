package main

import (
	"strings"
	"testing"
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
