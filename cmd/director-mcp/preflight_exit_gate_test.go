package main

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
)

func pfWant(t *testing.T, bin string, want int, says string, env []string, args ...string) string {
	t.Helper()
	code, out := pfRun(t, bin, env, args...)
	if code != want || !strings.Contains(out, says) {
		t.Errorf("exit %d, want %d with %q:\n%s", code, want, says, out)
	}
	return out
}

// pfHangup accepts a connection and closes it before the handshake.
func pfHangup(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	return "nats://" + l.Addr().String()
}

// pfNoJetStream is a scratch server without JetStream.
func pfNoJetStream(t *testing.T) string {
	t.Helper()
	bin, err := exec.LookPath("nats-server")
	if err != nil {
		t.Skip("nats-server not on PATH")
	}
	url := pfClosedURL(t)
	conf := filepath.Join(t.TempDir(), "s.conf")
	if err := os.WriteFile(conf, []byte("listen: "+strings.TrimPrefix(url, "nats://")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "-c", conf)
	if err := startNatsProcess(t, cmd); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _, _ = cmd.Process.Wait() })
	for i := 0; i < 100; i++ {
		if nc, err := nats.Connect(url); err == nil {
			nc.Close()
			return url
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("scratch nats-server did not come up")
	return ""
}

func TestPreflightExitGateUnreachableOrRefused(t *testing.T) {
	bin := buildShim(t, t.TempDir(), true)
	wrong := []string{"DIRECTOR_NATS_USER=u", "DIRECTOR_NATS_PASS=wrong-secret"}

	t.Run("a refusal beside a silent or hanging-up server exits 1", func(t *testing.T) {
		url := pfAuthServer(t, "u", "right-one")
		silent, _ := pfListener(t)
		for _, other := range []string{silent, pfHangup(t)} {
			for _, list := range []string{url + "," + other, other + "," + url} {
				pfWant(t, bin, 1, "preflight", pfEnv(t.TempDir(), list, wrong...), "--preflight")
			}
		}
	})
	t.Run("several dead servers exit 75", func(t *testing.T) {
		pfWant(t, bin, exitTempfail, "preflight", pfEnv(t.TempDir(), pfClosedURL(t)+","+pfClosedURL(t)), "--preflight")
	})
	t.Run("a connection lost in the handshake exits 75", func(t *testing.T) {
		pfWant(t, bin, exitTempfail, "preflight", pfEnv(t.TempDir(), pfHangup(t)), "--preflight")
	})
	t.Run("JetStream not enabled exits 1", func(t *testing.T) {
		pfWant(t, bin, 1, "preflight", pfEnv(t.TempDir(), pfNoJetStream(t)), "--preflight")
	})
	t.Run("a stream lookup refused for permission exits 1", func(t *testing.T) {
		admin, seat := startScratchServerPublishDeny(t, "$JS.API.STREAM.INFO.AGENT_INBOX")
		pfProvision(t, admin, true, true)
		pfWant(t, bin, 1, "AGENT_INBOX", pfEnv(t.TempDir(), seat), "--preflight")
	})
	for _, wait := range []string{"0", "8s"} {
		t.Run("a hub lookup refused for permission exits 1, wait "+wait, func(t *testing.T) {
			admin, seat := startScratchServerPublishDeny(t, "$JS.nohub.API.>")
			pfProvision(t, admin, true, true)
			pfWant(t, bin, 1, "GLOBAL_PRESENCE", pfEnv(t.TempDir(), seat, "DIRECTOR_GLOBAL_DOMAIN=nohub", "DIRECTOR_CLUSTER=c1",
				"DIRECTOR_GLOBAL_ROLE=supervisor", "DIRECTOR_PREFLIGHT_HUB_WAIT="+wait), "--preflight")
		})
	}
}

func TestPreflightOwnLoginGate(t *testing.T) {
	bin := buildShim(t, t.TempDir(), true)
	own := []string{"--preflight", "--own-login"}

	for name, env := range map[string][]string{
		"no login":      nil,
		"user only":     {"DIRECTOR_NATS_USER=u"},
		"password only": {"DIRECTOR_NATS_PASS=own-secret"},
	} {
		t.Run(name+", shared file present: exit 2 and no dial", func(t *testing.T) {
			url, dials := pfListener(t)
			home := t.TempDir()
			pfSharedPassword(t, home, "shared-secret")
			pfWant(t, bin, 2, "login not checked", pfEnv(home, url, env...), own...)
			if n := dials.Load(); n != 0 {
				t.Errorf("%d connections reached the broker, want none", n)
			}
		})
	}
	t.Run("a refused login of its own does not fall back to the shared one", func(t *testing.T) {
		url := pfAuthServer(t, "director", "shared-secret")
		pfProvision(t, url, true, true, nats.UserInfo("director", "shared-secret"))
		home := t.TempDir()
		pfSharedPassword(t, home, "shared-secret")
		pfWant(t, bin, 1, "preflight", pfEnv(home, url, "DIRECTOR_NATS_USER=u", "DIRECTOR_NATS_PASS=own-secret"), own...)
	})
	t.Run("a creds file is a login of its own", func(t *testing.T) {
		out := pfWant(t, bin, 1, "preflight", pfEnv(t.TempDir(), pfNoJetStream(t), "DIRECTOR_NATS_CREDS="+filepath.Join(t.TempDir(), "none.creds")), own...)
		if strings.Contains(out, "login not checked") {
			t.Errorf("a creds file was not taken as a login:\n%s", out)
		}
	})
}

func TestPreflightPrintsNoLoginGate(t *testing.T) {
	bin := buildShim(t, t.TempDir(), true)
	dead := strings.TrimPrefix(pfClosedURL(t), "nats://")
	refusing := strings.TrimPrefix(pfAuthServer(t, "u", "right-one"), "nats://")
	for name, url := range map[string]string{
		"a token":         "nats://url-secret@" + dead,
		"a refused login": "nats://u:url-secret@" + refusing,
		"a later server":  fmt.Sprintf("nats://%s,nats://u:url-secret@%s", dead, dead),
	} {
		t.Run(name, func(t *testing.T) {
			if _, out := pfRun(t, bin, pfEnv(t.TempDir(), url), "--preflight"); strings.Contains(out, "url-secret") {
				t.Errorf("the login is in the output:\n%s", out)
			}
		})
	}
}
