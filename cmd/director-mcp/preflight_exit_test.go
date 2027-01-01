package main

// A caller that runs --preflight before it starts a seat has to tell a bus that
// is not there (try again) from a refusal (hold). Exit 75, EX_TEMPFAIL, is the
// first and only the first. --own-login makes the check about the seat's own
// login: with none in the environment it says "login not checked", reads no
// shared file and does not connect.

import (
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
)

const exitTempfail = 75

func TestPreflightExitsTempfailWhenTheBusDoesNotAnswer(t *testing.T) {
	bin := buildShim(t, t.TempDir(), true)
	tempfail := func(t *testing.T, env []string) {
		t.Helper()
		if code, out := pfRun(t, bin, env, "--preflight"); code != exitTempfail {
			t.Errorf("unreachable bus: exit %d, want %d:\n%s", code, exitTempfail, out)
		}
	}
	hub := []string{"DIRECTOR_GLOBAL_DOMAIN=nohub", "DIRECTOR_CLUSTER=c1", "DIRECTOR_GLOBAL_ROLE=supervisor"}

	t.Run("nothing listens", func(t *testing.T) {
		tempfail(t, pfEnv(t.TempDir(), pfClosedURL(t)))
	})
	t.Run("the server accepts and says nothing", func(t *testing.T) {
		url, _ := pfListener(t)
		tempfail(t, pfEnv(t.TempDir(), url))
	})
	t.Run("the local JetStream request gets no answer in time", func(t *testing.T) {
		s := newScratchNats(t, "")
		s.start(t)
		nc, err := nats.Connect(s.url())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(nc.Close)
		if _, err := nc.Subscribe("$JS.API.>", func(*nats.Msg) {}); err != nil {
			t.Fatal(err)
		}
		if err := nc.Flush(); err != nil {
			t.Fatal(err)
		}
		tempfail(t, pfEnv(t.TempDir(), s.url()))
	})
	t.Run("the hub does not answer within the wait", func(t *testing.T) {
		url := startScratchServer(t)
		pfProvision(t, url, true, true)
		tempfail(t, pfEnv(t.TempDir(), url, append([]string{"DIRECTOR_PREFLIGHT_HUB_WAIT=2s"}, hub...)...))
	})
	t.Run("the hub does not answer and the wait is off", func(t *testing.T) {
		url := startScratchServer(t)
		pfProvision(t, url, true, true)
		tempfail(t, pfEnv(t.TempDir(), url, append([]string{"DIRECTOR_PREFLIGHT_HUB_WAIT=0"}, hub...)...))
	})
}

func TestPreflightOwnLogin(t *testing.T) {
	bin := buildShim(t, t.TempDir(), true)
	notChecked := func(t *testing.T, env []string) {
		t.Helper()
		code, out := pfRun(t, bin, env, "--preflight", "--own-login")
		if code == 0 || code == exitTempfail || !strings.Contains(out, "login not checked") {
			t.Errorf("exit %d, want a refusal that is not %d and says login not checked:\n%s", code, exitTempfail, out)
		}
		if strings.Contains(out, "shared-secret") || strings.Contains(out, "url-secret") {
			t.Errorf("a password is in the output:\n%s", out)
		}
	}

	t.Run("no login, shared file present: nothing is dialled", func(t *testing.T) {
		url, dials := pfListener(t)
		home := t.TempDir()
		pfSharedPassword(t, home, "shared-secret")
		notChecked(t, pfEnv(home, url))
		if n := dials.Load(); n != 0 {
			t.Errorf("%d connections reached the broker, want none", n)
		}
	})
	t.Run("no login and no file: no anonymous connect", func(t *testing.T) {
		url, dials := pfListener(t)
		notChecked(t, pfEnv(t.TempDir(), url))
		if n := dials.Load(); n != 0 {
			t.Errorf("%d connections reached the broker, want none", n)
		}
	})
	t.Run("a user with no password is no login", func(t *testing.T) {
		url, _ := pfListener(t)
		notChecked(t, pfEnv(t.TempDir(), url, "DIRECTOR_NATS_USER=u"))
	})
	t.Run("a login in NATS_URL would be used instead of the seat's own", func(t *testing.T) {
		url, dials := pfListener(t)
		url = strings.Replace(url, "nats://", "nats://u:url-secret@", 1)
		notChecked(t, pfEnv(t.TempDir(), url, "DIRECTOR_NATS_USER=u", "DIRECTOR_NATS_PASS=shared-secret"))
		if n := dials.Load(); n != 0 {
			t.Errorf("%d connections reached the broker, want none", n)
		}
	})
	t.Run("the seat's own password file is checked", func(t *testing.T) {
		url := pfAuthServer(t, "u", "own-secret")
		pfProvision(t, url, true, true, nats.UserInfo("u", "own-secret"))
		env := pfEnv(t.TempDir(), url, "DIRECTOR_NATS_USER=u", "DIRECTOR_NATS_PASS_FILE="+writePassFile(t, "own-secret", 0o600))
		if code, out := pfRun(t, bin, env, "--preflight", "--own-login"); code != 0 || !strings.Contains(out, "preflight: ok") {
			t.Errorf("exit %d, want 0:\n%s", code, out)
		}
	})
	t.Run("a login of its own and a dead bus exits 75, flags either way round", func(t *testing.T) {
		env := pfEnv(t.TempDir(), pfClosedURL(t), "DIRECTOR_NATS_USER=u", "DIRECTOR_NATS_PASS=own-secret")
		if code, out := pfRun(t, bin, env, "--own-login", "--preflight"); code != exitTempfail {
			t.Errorf("exit %d, want %d:\n%s", code, exitTempfail, out)
		}
	})
}

// No output carries a password that came in NATS_URL, whether the broker is
// not there or the URL does not parse.
func TestPreflightPrintsNoPasswordFromTheURL(t *testing.T) {
	bin := buildShim(t, t.TempDir(), true)
	closed := strings.TrimPrefix(pfClosedURL(t), "nats://")
	for name, url := range map[string]string{
		"nothing listens": "nats://u:url-secret@" + closed,
		"a bad port":      "nats://u:url-secret@127.0.0.1:notaport",
		"two servers":     "nats://u:url-secret@" + closed + ",nats://u:url-secret@" + closed,
	} {
		t.Run(name, func(t *testing.T) {
			_, out := pfRun(t, bin, pfEnv(t.TempDir(), url), "--preflight")
			if strings.Contains(out, "url-secret") {
				t.Errorf("the password is in the output:\n%s", out)
			}
		})
	}
}
