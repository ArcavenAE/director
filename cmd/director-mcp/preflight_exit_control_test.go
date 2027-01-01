package main

// Controls for the preflight's exit codes: what a caller reads today for a
// refusal, and the login a plain --preflight uses. They hold before and after
// exit 75 and --own-login, so a change that moves one of them is seen. The
// binary runs with a built environment and a scratch HOME, so no credential of
// the host reaches a scratch server.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// pfRun runs the built shim and returns its exit code and everything it wrote.
func pfRun(t *testing.T, bin string, env []string, args ...string) (int, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Env = env
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	if ctx.Err() != nil {
		t.Fatalf("the preflight did not end: %s", out.String())
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode(), out.String()
	}
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	return 0, out.String()
}

// pfEnv is a seat's environment with no login in it, under a scratch home.
func pfEnv(home, url string, extra ...string) []string {
	return append([]string{
		"PATH=/usr/bin:/bin", "HOME=" + home, "NATS_URL=" + url,
		"DIRECTOR_AGENT_ID=seat-a", "DIRECTOR_TEAM=demo", "DIRECTOR_WORKSPACE=w",
	}, extra...)
}

// pfClosedURL is a loopback address nothing listens on.
func pfClosedURL(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close()
	return "nats://" + addr
}

// pfListener accepts connections and never says anything. count is how many
// arrived.
func pfListener(t *testing.T) (url string, count *atomic.Int32) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	count = &atomic.Int32{}
	done := make(chan struct{})
	go func() {
		defer close(done)
		var held []net.Conn
		defer func() {
			for _, c := range held {
				_ = c.Close()
			}
		}()
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			count.Add(1)
			held = append(held, c)
		}
	}()
	t.Cleanup(func() { _ = l.Close(); <-done })
	return "nats://" + l.Addr().String(), count
}

// pfProvision creates the local bucket and stream the preflight reads.
func pfProvision(t *testing.T, url string, bucket, stream bool, opts ...nats.Option) {
	t.Helper()
	nc, err := nats.Connect(url, opts...)
	if err != nil {
		t.Fatal(err)
	}
	defer nc.Close()
	js, err := jetstream.New(nc)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if bucket {
		if _, err := js.CreateKeyValue(ctx, jetstream.KeyValueConfig{Bucket: "AGENT_STATE"}); err != nil {
			t.Fatal(err)
		}
	}
	if stream {
		if _, err := js.CreateStream(ctx, jetstream.StreamConfig{Name: "AGENT_INBOX", Subjects: []string{"agent.>"}}); err != nil {
			t.Fatal(err)
		}
	}
}

// pfSharedPassword writes the cluster's shared seat password under home.
func pfSharedPassword(t *testing.T, home, pass string) {
	t.Helper()
	dir := filepath.Join(home, ".marvel", "state", "nats")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "director.pass"), []byte(pass+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// pfAuthServer is a scratch JetStream server that asks for user u and pass.
func pfAuthServer(t *testing.T, user, pass string) string {
	t.Helper()
	bin, err := exec.LookPath("nats-server")
	if err != nil {
		t.Skip("nats-server not on PATH")
	}
	url := pfClosedURL(t)
	dir := t.TempDir()
	conf := filepath.Join(dir, "s.conf")
	body := fmt.Sprintf("listen: %s\njetstream { store_dir: %q }\nauthorization { user: %q, password: %q }\n",
		strings.TrimPrefix(url, "nats://"), filepath.Join(dir, "js"), user, pass)
	if err := os.WriteFile(conf, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "-c", conf)
	if err := startNatsProcess(t, cmd); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _, _ = cmd.Process.Wait() })
	for i := 0; i < 100; i++ {
		if nc, err := nats.Connect(url, nats.UserInfo(user, pass)); err == nil {
			nc.Close()
			return url
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("scratch nats-server did not come up")
	return ""
}

func TestPreflightExitControls(t *testing.T) {
	bin := buildShim(t, t.TempDir(), true)
	want := func(t *testing.T, code int, out string, wantCode int, says string) {
		t.Helper()
		if code != wantCode || !strings.Contains(out, says) {
			t.Errorf("exit %d, want %d with %q:\n%s", code, wantCode, says, out)
		}
	}

	t.Run("a refused credential exits 1", func(t *testing.T) {
		url := pfAuthServer(t, "u", "right-one")
		code, out := pfRun(t, bin, pfEnv(t.TempDir(), url, "DIRECTOR_NATS_USER=u", "DIRECTOR_NATS_PASS=wrong-secret"), "--preflight")
		want(t, code, out, 1, "Authorization")
		if strings.Contains(out, "wrong-secret") {
			t.Errorf("the password is in the output:\n%s", out)
		}
	})
	t.Run("a refused credential on one of two servers exits 1 when the other is down", func(t *testing.T) {
		url := pfAuthServer(t, "u", "right-one")
		for _, list := range []string{url + "," + pfClosedURL(t), pfClosedURL(t) + "," + url} {
			code, out := pfRun(t, bin, pfEnv(t.TempDir(), list, "DIRECTOR_NATS_USER=u", "DIRECTOR_NATS_PASS=wrong-secret"), "--preflight")
			want(t, code, out, 1, "preflight")
		}
	})
	t.Run("a missing bucket exits 1", func(t *testing.T) {
		url := startScratchServer(t)
		pfProvision(t, url, false, true)
		code, out := pfRun(t, bin, pfEnv(t.TempDir(), url), "--preflight")
		want(t, code, out, 1, "AGENT_STATE missing")
	})
	t.Run("a missing stream exits 1", func(t *testing.T) {
		url := startScratchServer(t)
		pfProvision(t, url, true, false)
		code, out := pfRun(t, bin, pfEnv(t.TempDir(), url), "--preflight")
		want(t, code, out, 1, "AGENT_INBOX missing")
	})
	t.Run("a missing hub bucket exits 1", func(t *testing.T) {
		url := startScratchServer(t)
		pfProvision(t, url, true, true)
		code, out := pfRun(t, bin, pfEnv(t.TempDir(), url, "DIRECTOR_GLOBAL_DOMAIN=global", "DIRECTOR_CLUSTER=c1", "DIRECTOR_GLOBAL_ROLE=supervisor", "DIRECTOR_PREFLIGHT_HUB_WAIT=1s"), "--preflight")
		want(t, code, out, 1, "GLOBAL_PRESENCE")
	})
	t.Run("a request the broker refuses for permission exits 1", func(t *testing.T) {
		_, seat := startScratchServerPublishDeny(t, "$JS.API.>")
		code, out := pfRun(t, bin, pfEnv(t.TempDir(), seat), "--preflight")
		want(t, code, out, 1, "preflight")
	})
	t.Run("a bad identity exits 2", func(t *testing.T) {
		code, out := pfRun(t, bin, pfEnv(t.TempDir(), pfClosedURL(t), "DIRECTOR_AGENT_ID=bad.id"), "--preflight")
		want(t, code, out, 2, "director-mcp:")
	})
	t.Run("a plain preflight still logs in with the shared seat password", func(t *testing.T) {
		url := pfAuthServer(t, "director", "shared-secret")
		pfProvision(t, url, true, true, nats.UserInfo("director", "shared-secret"))
		home := t.TempDir()
		pfSharedPassword(t, home, "shared-secret")
		code, out := pfRun(t, bin, pfEnv(home, url), "--preflight")
		want(t, code, out, 0, "preflight: ok")
		if strings.Contains(out, "shared-secret") {
			t.Errorf("the password is in the output:\n%s", out)
		}
	})
	t.Run("a plain preflight with no login still connects anonymously", func(t *testing.T) {
		url := startScratchServer(t)
		pfProvision(t, url, true, true)
		code, out := pfRun(t, bin, pfEnv(t.TempDir(), url), "--preflight")
		want(t, code, out, 0, "connecting anonymously")
	})
}
