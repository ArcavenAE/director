package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// The look logs in the way the other commands do (aae-orc-61zer). On a broker
// that requires a login, a look that connects anonymously reads nothing, so the
// scheduled look could never run there. The login user here may publish the
// design's allowlist and no more, and may subscribe to its own reply inbox and
// no other, as a managed bus user may.

const (
	loginUser = "zz-lookuser"
	loginPass = "pw-zz-s3cret"
)

// noLoginEnv clears every credential variable, so a test reads only what it sets.
func noLoginEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{"DIRECTOR_NATS_CREDS", "DIRECTOR_NATS_USER", "DIRECTOR_NATS_PASS", "DIRECTOR_NATS_PASS_FILE"} {
		t.Setenv(k, "")
	}
}

// startLoginBroker starts a broker that requires a login, holding two unread
// messages for the seat "director", and returns a URL with no user in it and an
// admin JetStream handle.
func startLoginBroker(t *testing.T, ctx context.Context) (string, jetstream.JetStream) {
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
	dir := t.TempDir()
	quoted := make([]string, len(lookAllowlist))
	for i, s := range lookAllowlist {
		quoted[i] = fmt.Sprintf("%q", s)
	}
	conf := fmt.Sprintf(`listen: 127.0.0.1:%d
jetstream { store_dir: %q }
authorization {
  users = [
    {user: "admin", password: "adm", permissions: {publish: ">", subscribe: ">"}}
    {user: %q, password: %q, permissions: {publish: {allow: [%s]}, subscribe: {allow: ["_INBOX.%s.>"]}}}
  ]
}
`, port, filepath.Join(dir, "js"), loginUser, loginPass, strings.Join(quoted, ", "), loginUser)
	cf := filepath.Join(dir, "s.conf")
	if err := os.WriteFile(cf, []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "-c", cf)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _, _ = cmd.Process.Wait() })
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	var nc *nats.Conn
	for i := 0; i < 50; i++ {
		if nc, err = nats.Connect("nats://admin:adm@"+addr, nats.Timeout(time.Second)); err == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("scratch server did not start: %v", err)
	}
	t.Cleanup(nc.Close)
	js, err := jetstream.New(nc)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.CreateStream(ctx, jetstream.StreamConfig{Name: "AGENT_INBOX", Subjects: []string{"agent.*.*.*.inbox"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := js.CreateOrUpdateConsumer(ctx, "AGENT_INBOX", jetstream.ConsumerConfig{
		Durable: "mcp_director_i1", FilterSubjects: []string{lookSubject}, AckPolicy: jetstream.AckExplicitPolicy,
	}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"a", "b"} {
		b, _ := json.Marshal(testEnv(id, "sup", "INFORM", "GATE x#1 draft"))
		if _, err := js.Publish(ctx, lookSubject, b); err != nil {
			t.Fatal(err)
		}
	}
	return "nats://" + addr, js
}

// lookAt runs one look and returns the exit code, the digest and stderr.
func lookAt(t *testing.T, ctx context.Context, url string) (int, string, string) {
	t.Helper()
	state := filepath.Join(t.TempDir(), "look")
	var out, errb strings.Builder
	code := runLook(ctx, lookOpts{URL: url, State: state, Seat: "director", Now: time.Now}, &out, &errb)
	d, err := os.ReadFile(filepath.Join(state, "digest.txt"))
	if err != nil {
		t.Fatalf("the look wrote no digest: %v (%s)", err, errb.String())
	}
	return code, string(d), errb.String()
}

func readerLine(digest string) string {
	for _, l := range strings.Split(digest, "\n") {
		if strings.HasPrefix(l, "reader: ") {
			return l
		}
	}
	return ""
}

func writeLoginPassFile(t *testing.T, pass string, mode os.FileMode) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "zz-pass-file")
	if err := os.WriteFile(p, []byte(pass+"\n"), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLookLogsInAndStillOnlyReads(t *testing.T) {
	for _, from := range []string{"DIRECTOR_NATS_PASS", "DIRECTOR_NATS_PASS_FILE"} {
		t.Run(from, func(t *testing.T) {
			noLoginEnv(t)
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			url, js := startLoginBroker(t, ctx)
			t.Setenv("DIRECTOR_NATS_USER", loginUser)
			if from == "DIRECTOR_NATS_PASS" {
				t.Setenv(from, loginPass)
			} else {
				t.Setenv(from, writeLoginPassFile(t, loginPass, 0o600))
			}
			before := brokerState(t, ctx, js)
			code, d, errb := lookAt(t, ctx, url)
			if code != 0 || !strings.Contains(d, "waiting: local 2") {
				t.Fatalf("a look with the right login must read the seat's two messages: exit %d, digest %q, stderr %q", code, d, errb)
			}
			if after := brokerState(t, ctx, js); after != before {
				t.Fatalf("the look moved broker state:\nbefore:\n%s\nafter:\n%s", before, after)
			}
			// The control: the same comparison does see one message consumed.
			consumeOne(t, ctx, js)
			if after := brokerState(t, ctx, js); after == before {
				t.Fatalf("the broker-state check cannot see a consumed message:\n%s", after)
			}
		})
	}
}

// consumeOne takes and acks one message on the seat's durable, which the look
// must never do.
func consumeOne(t *testing.T, ctx context.Context, js jetstream.JetStream) {
	t.Helper()
	c, err := js.Consumer(ctx, "AGENT_INBOX", "mcp_director_i1")
	if err != nil {
		t.Fatal(err)
	}
	m, err := c.Next(jetstream.FetchMaxWait(5 * time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if err := m.DoubleAck(ctx); err != nil {
		t.Fatal(err)
	}
}

// A refused login is named as one, and nothing about the login reaches the
// digest or stderr.
func TestLookSaysTheLoginWasRefusedAndNamesNoSecret(t *testing.T) {
	cases := []struct {
		name, user, pass, want string
		passFileMode           os.FileMode
	}{
		{name: "wrong password", user: loginUser, pass: "pw-zz-wrong", want: "the broker refused the login"},
		{name: "no login", want: "the broker refused the login"},
		{name: "loose password file", user: loginUser, pass: loginPass, passFileMode: 0o644, want: "the login is not usable"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			noLoginEnv(t)
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			url, _ := startLoginBroker(t, ctx)
			t.Setenv("DIRECTOR_NATS_USER", c.user)
			file := ""
			if c.passFileMode != 0 {
				file = writeLoginPassFile(t, c.pass, c.passFileMode)
				t.Setenv("DIRECTOR_NATS_PASS_FILE", file)
			} else {
				t.Setenv("DIRECTOR_NATS_PASS", c.pass)
			}
			code, d, errb := lookAt(t, ctx, url)
			line := readerLine(d)
			if code != 1 || !strings.Contains(line, c.want) {
				t.Fatalf("exit %d, reader line %q; want exit 1 and %q", code, line, c.want)
			}
			for _, secret := range []string{loginUser, c.pass, file} {
				if secret != "" && strings.Contains(d+errb, secret) {
					t.Errorf("the output carries %q: digest %q, stderr %q", secret, d, errb)
				}
			}
		})
	}
}

// A credentials file that cannot be read is an unusable login, and its path
// stays out of the output.
func TestLookKeepsAMissingCredentialsPathOutOfTheDigest(t *testing.T) {
	noLoginEnv(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	url, _ := startLoginBroker(t, ctx)
	creds := filepath.Join(t.TempDir(), "zz-missing.creds")
	t.Setenv("DIRECTOR_NATS_CREDS", creds)
	code, d, errb := lookAt(t, ctx, url)
	line := readerLine(d)
	if code != 1 || !strings.Contains(line, "the login is not usable") {
		t.Fatalf("exit %d, reader line %q; want exit 1 and an unusable login", code, line)
	}
	if strings.Contains(d+errb, "zz-missing") {
		t.Errorf("the output carries the path: digest %q, stderr %q", d, errb)
	}
}

// A login that may not hear its replies gets none, and the digest says so. Here
// the user is in the URL, so the look keeps the client's default inbox, which
// this broker user may not subscribe to.
func TestLookSaysWhenNoReplyComes(t *testing.T) {
	noLoginEnv(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	url, _ := startLoginBroker(t, ctx)
	short, stop := context.WithTimeout(ctx, 3*time.Second)
	defer stop()
	url = strings.Replace(url, "nats://", "nats://"+loginUser+":"+loginPass+"@", 1)
	code, d, errb := lookAt(t, short, url)
	line := readerLine(d)
	if code != 1 || !strings.Contains(line, "no reply from the broker") {
		t.Fatalf("exit %d, reader line %q; want exit 1 and no reply named", code, line)
	}
	if strings.Contains(d+errb, loginPass) {
		t.Errorf("the output carries the password: digest %q, stderr %q", d, errb)
	}
}

// An unreachable broker is not a refused login.
func TestLookTellsAnUnreachableBrokerFromARefusedLogin(t *testing.T) {
	noLoginEnv(t)
	t.Setenv("DIRECTOR_NATS_USER", loginUser)
	t.Setenv("DIRECTOR_NATS_PASS", loginPass)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	url := "nats://" + l.Addr().String()
	l.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	code, d, errb := lookAt(t, ctx, url)
	line := readerLine(d)
	if code != 1 || !strings.Contains(line, "cannot connect to the broker") || strings.Contains(line, "refused the login") {
		t.Fatalf("exit %d, reader line %q; want exit 1 and an unreachable broker", code, line)
	}
	if strings.Contains(d+errb, loginPass) || strings.Contains(d+errb, loginUser) {
		t.Errorf("the output carries the login: digest %q, stderr %q", d, errb)
	}
}
