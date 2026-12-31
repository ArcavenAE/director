package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/nats-io/nkeys"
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
    {user: "zz-lookdeaf", password: "zz-deafpass", permissions: {publish: {allow: [%s]}, subscribe: {allow: ["_INBOX.someone-else.>"]}}}
  ]
}
`, port, filepath.Join(dir, "js"), loginUser, loginPass, strings.Join(quoted, ", "), loginUser, strings.Join(quoted, ", "))
	cf := filepath.Join(dir, "s.conf")
	if err := os.WriteFile(cf, []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "-c", cf)
	if err := startNatsProcess(t, cmd); err != nil {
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

// processStderr runs f and returns what reached the process's own stderr, which
// the client library and its callbacks write to past runLook's writer. The wait
// gives the library's asynchronous error callback time to run.
func processStderr(t *testing.T, f func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stderr
	os.Stderr = w
	defer func() { os.Stderr = old }()
	got := make(chan string, 1)
	go func() {
		b, _ := io.ReadAll(r)
		got <- string(b)
	}()
	f()
	time.Sleep(500 * time.Millisecond)
	w.Close()
	s := <-got
	r.Close()
	return s
}

// fakeBroker accepts one connection, runs onAccept before it sends INFO, and
// answers the client's CONNECT with the given error line.
func fakeBroker(t *testing.T, onAccept func(), serverErr string) string {
	t.Helper()
	url, _ := recordingBroker(t, onAccept, "-ERR '"+serverErr+"'")
	return url
}

// recordingBroker is a fake broker that answers the CONNECT with reply and
// keeps every line the client sent. got is empty when nothing connected.
func recordingBroker(t *testing.T, onAccept func(), reply string) (url string, got func() string) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	var mu sync.Mutex
	var seen strings.Builder
	go func() {
		c, err := l.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		mu.Lock()
		seen.WriteString("(connected)\n")
		mu.Unlock()
		onAccept()
		_ = c.SetDeadline(time.Now().Add(10 * time.Second))
		fmt.Fprint(c, `INFO {"server_id":"fake","version":"2.14.0","proto":1,"headers":true,"max_payload":1048576,"nonce":"abc"}`+"\r\n")
		in := bufio.NewScanner(c)
		for in.Scan() {
			mu.Lock()
			seen.WriteString(in.Text() + "\n")
			mu.Unlock()
			if strings.TrimSpace(in.Text()) == "PING" {
				fmt.Fprint(c, reply+"\r\n")
			}
		}
	}()
	return "nats://" + l.Addr().String(), func() string {
		mu.Lock()
		defer mu.Unlock()
		return seen.String()
	}
}

// testJWT has the shape of a JWT and signs nothing.
const testJWT = "eyJ0eXAiOiJKV1QifQ.eyJzdWIiOiJ6eiJ9.c2lnbmF0dXJl"

// testSeed is a user seed made for this run.
func testSeed(t *testing.T) string {
	t.Helper()
	kp, err := nkeys.CreateUser()
	if err != nil {
		t.Fatal(err)
	}
	seed, err := kp.Seed()
	if err != nil {
		t.Fatal(err)
	}
	return string(seed)
}

func seedBlock(seed string) string {
	return "-----BEGIN USER NKEY SEED-----\n" + seed + "\n------END USER NKEY SEED------\n"
}

// A credentials file with a seed and no JWT is refused before anything is sent.
func TestLookSendsNoSeedFromACredentialsFileWithoutAJWT(t *testing.T) {
	seed := testSeed(t)
	for name, content := range map[string]string{
		"bare seed":       seed + "\n",
		"seed block only": seedBlock(seed),
	} {
		t.Run(name, func(t *testing.T) {
			noLoginEnv(t)
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			url, got := recordingBroker(t, func() {}, "-ERR 'Authorization Violation'")
			creds := filepath.Join(t.TempDir(), "zz-seed-only.creds")
			if err := os.WriteFile(creds, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("DIRECTOR_NATS_CREDS", creds)
			var code int
			var d, errb string
			stderr := processStderr(t, func() { code, d, errb = lookAt(t, ctx, url) })
			if line := readerLine(d); code != 1 || !strings.Contains(line, "the login is not usable") {
				t.Errorf("exit %d, reader line %q; want exit 1 and an unusable login", code, line)
			}
			if out := d + errb + stderr; strings.Contains(out, seed) || strings.Contains(out, "zz-seed-only") {
				t.Errorf("the output carries the seed or the path")
			}
			if sent := got(); strings.Contains(sent, seed) {
				t.Errorf("the seed reached the broker")
			} else if sent != "" {
				t.Errorf("the look connected: %q", sent)
			}
		})
	}
}

// An ordinary credentials file, a JWT and a seed, still logs in: the JWT is
// sent and the seed is not. A path under ~ works as it does for the library.
func TestLookLogsInWithACredentialsFile(t *testing.T) {
	seed := testSeed(t)
	content := "-----BEGIN NATS USER JWT-----\n" + testJWT + "\n------END NATS USER JWT------\n\n" + seedBlock(seed)
	around := "Notes above the blocks.\n\n" + strings.Replace(content, "\n\n", "\n*** keep the seed below private ***\n\n", 1) + "\nNotes below the blocks.\n"
	for _, tc := range []struct {
		name      string
		content   string
		underHome bool
	}{
		{"full path", content, false},
		{"under home", content, true},
		{"CRLF line endings", strings.ReplaceAll(content, "\n", "\r\n"), false},
		{"text around the blocks", around, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			noLoginEnv(t)
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			url, got := recordingBroker(t, func() {}, "-ERR 'Authorization Violation'")
			dir := t.TempDir()
			path := filepath.Join(dir, "zz-user.creds")
			if err := os.WriteFile(path, []byte(tc.content), 0o600); err != nil {
				t.Fatal(err)
			}
			if tc.underHome {
				t.Setenv("HOME", dir)
				path = "~/zz-user.creds"
			}
			t.Setenv("DIRECTOR_NATS_CREDS", path)
			_, d, _ := lookAt(t, ctx, url)
			if line := readerLine(d); !strings.Contains(line, "the broker refused the login") {
				t.Errorf("reader line %q; want the login to reach the broker", line)
			}
			if sent := got(); !strings.Contains(sent, testJWT) || strings.Contains(sent, seed) {
				t.Errorf("want the JWT sent and the seed not sent, got %q", sent)
			}
		})
	}
}

// The login is made with what was checked: a credentials file replaced after
// the check, while the look is connecting, sends nothing of the new file.
func TestLookConnectsWithTheCredentialsItChecked(t *testing.T) {
	noLoginEnv(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	seed, later := testSeed(t), testSeed(t)
	path := filepath.Join(t.TempDir(), "zz-user.creds")
	content := "-----BEGIN NATS USER JWT-----\n" + testJWT + "\n------END NATS USER JWT------\n\n" + seedBlock(seed)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	url, got := recordingBroker(t, func() { _ = os.WriteFile(path, []byte(later+"\n"), 0o600) }, "-ERR 'Authorization Violation'")
	t.Setenv("DIRECTOR_NATS_CREDS", path)
	_, d, _ := lookAt(t, ctx, url)
	sent := got()
	if strings.Contains(sent, later) || strings.Contains(sent, seed) {
		t.Fatalf("a seed reached the broker")
	}
	if !strings.Contains(sent, testJWT) {
		t.Errorf("the checked JWT was not sent: %q", sent)
	}
	if line := readerLine(d); !strings.Contains(line, "the broker refused the login") {
		t.Errorf("reader line %q; want the login to reach the broker", line)
	}
}

// A password with no user name is an unusable login, not an anonymous one.
func TestLookRefusesAPasswordWithoutAUser(t *testing.T) {
	for _, variable := range []string{"DIRECTOR_NATS_PASS", "DIRECTOR_NATS_PASS_FILE"} {
		t.Run(variable, func(t *testing.T) {
			noLoginEnv(t)
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			short, stop := context.WithTimeout(ctx, 3*time.Second)
			defer stop()
			url, got := recordingBroker(t, func() {}, "PONG")
			value := loginPass
			if variable == "DIRECTOR_NATS_PASS_FILE" {
				value = writeLoginPassFile(t, loginPass, 0o600)
			}
			t.Setenv(variable, value)
			code, d, _ := lookAt(t, short, url)
			if line := readerLine(d); code != 1 || !strings.Contains(line, "the login is not usable") {
				t.Errorf("exit %d, reader line %q; want exit 1 and an unusable login", code, line)
			}
			if sent := got(); sent != "" {
				t.Errorf("the look connected: %q", sent)
			}
		})
	}
}

// A broker that accepts the empty password sent after a failed second read
// does not make the login usable.
func TestLookRefusesAConnectionMadeAfterThePasswordFileFailed(t *testing.T) {
	noLoginEnv(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	short, stop := context.WithTimeout(ctx, 3*time.Second)
	defer stop()
	p := writeLoginPassFile(t, loginPass, 0o600)
	url, _ := recordingBroker(t, func() { _ = os.Chmod(p, 0o644) }, "PONG")
	t.Setenv("DIRECTOR_NATS_USER", loginUser)
	t.Setenv("DIRECTOR_NATS_PASS_FILE", p)
	code, d, _ := lookAt(t, short, url)
	if line := readerLine(d); code != 1 || !strings.Contains(line, "the login is not usable") {
		t.Errorf("exit %d, reader line %q; want exit 1 and an unusable login", code, line)
	}
}

// A credentials file that opens but holds no seed is an unusable login, and so
// is a directory named as one. The library's error for the first names the file.
func TestLookKeepsAMalformedCredentialsPathOutOfTheDigest(t *testing.T) {
	for name, make := range map[string]func(path string) error{
		"no seed":   func(p string) error { return os.WriteFile(p, []byte("not a credentials file\n"), 0o600) },
		"directory": func(p string) error { return os.Mkdir(p, 0o700) },
	} {
		t.Run(name, func(t *testing.T) {
			noLoginEnv(t)
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			url, _ := startLoginBroker(t, ctx)
			creds := filepath.Join(t.TempDir(), "zz-malformed.creds")
			if err := make(creds); err != nil {
				t.Fatal(err)
			}
			t.Setenv("DIRECTOR_NATS_CREDS", creds)
			var code int
			var d, errb string
			stderr := processStderr(t, func() { code, d, errb = lookAt(t, ctx, url) })
			if line := readerLine(d); code != 1 || !strings.Contains(line, "the login is not usable") {
				t.Errorf("exit %d, reader line %q; want exit 1 and an unusable login", code, line)
			}
			if out := d + errb + stderr; strings.Contains(out, "zz-malformed") {
				t.Errorf("the output carries the path: %q", out)
			}
		})
	}
}

// A refused subscription is reported by the library's default error handler,
// with the reply subject, which carries the bus user's name.
func TestLookKeepsTheUserNameOutOfAPermissionError(t *testing.T) {
	noLoginEnv(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	url, _ := startLoginBroker(t, ctx)
	t.Setenv("DIRECTOR_NATS_USER", "zz-lookdeaf")
	t.Setenv("DIRECTOR_NATS_PASS", "zz-deafpass")
	short, stop := context.WithTimeout(ctx, 3*time.Second)
	defer stop()
	var code int
	var d, errb string
	stderr := processStderr(t, func() { code, d, errb = lookAt(t, short, url) })
	if line := readerLine(d); code != 1 || !strings.Contains(line, "no reply from the broker") {
		t.Errorf("exit %d, reader line %q; want exit 1 and no reply named", code, line)
	}
	if out := d + errb + stderr; strings.Contains(out, "zz-lookdeaf") || strings.Contains(out, "zz-deafpass") {
		t.Errorf("the output names the user or the password: %q", out)
	}
}

// The password file passes the first check and fails the read made while
// connecting.
func TestLookKeepsThePasswordFilePathOutWhenItsSecondReadFails(t *testing.T) {
	noLoginEnv(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	p := writeLoginPassFile(t, loginPass, 0o600)
	url := fakeBroker(t, func() { _ = os.Chmod(p, 0o644) }, "Authorization Violation")
	t.Setenv("DIRECTOR_NATS_USER", loginUser)
	t.Setenv("DIRECTOR_NATS_PASS_FILE", p)
	var code int
	var d, errb string
	stderr := processStderr(t, func() { code, d, errb = lookAt(t, ctx, url) })
	if line := readerLine(d); code != 1 || !strings.Contains(line, "the login is not usable") {
		t.Errorf("exit %d, reader line %q; want exit 1 and an unusable login", code, line)
	}
	if out := d + errb + stderr; strings.Contains(out, "zz-pass-file") || strings.Contains(out, loginUser) {
		t.Errorf("the output carries the path or the user: %q", out)
	}
}

// The server's own error text does not reach the digest.
func TestLookDoesNotRepeatTheServersErrorText(t *testing.T) {
	noLoginEnv(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	url := fakeBroker(t, func() {}, "zz-server-text")
	var code int
	var d, errb string
	stderr := processStderr(t, func() { code, d, errb = lookAt(t, ctx, url) })
	if line := readerLine(d); code != 1 || !strings.Contains(line, "cannot connect to the broker") {
		t.Errorf("exit %d, reader line %q; want exit 1 and a connect failure", code, line)
	}
	if out := d + errb + stderr; strings.Contains(out, "zz-server-text") {
		t.Errorf("the output repeats the server's text: %q", out)
	}
}

// A dropped connection ends the look: neither the server it had nor one the
// broker announced is dialled again, so the login is not sent a second time.
func TestLookDoesNotReconnectToAnAnnouncedServer(t *testing.T) {
	noLoginEnv(t)
	listen := func() net.Listener {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { l.Close() })
		return l
	}
	first, second := listen(), listen()
	var onFirst, onSecond atomic.Int32
	go func() {
		for {
			c, err := second.Accept()
			if err != nil {
				return
			}
			onSecond.Add(1)
			c.Close()
		}
	}()
	dropped := make(chan struct{}, 1)
	go func() {
		c, err := first.Accept()
		if err != nil {
			return
		}
		onFirst.Add(1)
		// A redial of this server is counted and closed.
		go func() {
			for {
				again, err := first.Accept()
				if err != nil {
					return
				}
				onFirst.Add(1)
				again.Close()
			}
		}()
		defer c.Close()
		_ = c.SetDeadline(time.Now().Add(10 * time.Second))
		fmt.Fprintf(c, `INFO {"server_id":"fake","version":"2.14.0","proto":1,"headers":true,"max_payload":1048576,"connect_urls":[%q]}`+"\r\n", second.Addr().String())
		in := bufio.NewScanner(c)
		established := false
		for in.Scan() {
			switch line := strings.TrimSpace(in.Text()); {
			case line == "PING" && !established:
				established = true
				fmt.Fprint(c, "PONG\r\n")
			case established && strings.Contains(line, "STREAM.INFO"):
				dropped <- struct{}{} // the look's first request: drop it here
				return
			}
		}
	}()
	// The client waits 2 s plus up to 100 ms of jitter before it redials. The
	// look's time limit and the window below are both longer than that.
	const window = 5 * time.Second
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	code, d, _ := lookAt(t, ctx, "nats://"+first.Addr().String())
	select {
	case <-dropped:
	default:
		t.Fatalf("the look never got as far as its first request: %q", readerLine(d))
	}
	// Watched for the whole window even when the look has already returned.
	time.Sleep(window)
	if n := onFirst.Load(); n != 1 {
		t.Errorf("%d connections to the first server, want 1", n)
	}
	if n := onSecond.Load(); n != 0 {
		t.Errorf("%d connections to the announced server, want 0", n)
	}
	if code != 1 {
		t.Errorf("exit %d, reader line %q; want exit 1", code, readerLine(d))
	}
}

// With HOME unset a path under ~ cannot be resolved, as for the library, and
// no other file is read in its place.
func TestLookRefusesAHomePathWithNoHome(t *testing.T) {
	noLoginEnv(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	url, got := recordingBroker(t, func() {}, "-ERR 'Authorization Violation'")
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "zz-rel"), 0o700); err != nil {
		t.Fatal(err)
	}
	content := "-----BEGIN NATS USER JWT-----\n" + testJWT + "\n------END NATS USER JWT------\n\n" + seedBlock(testSeed(t))
	if err := os.WriteFile(filepath.Join(dir, "zz-rel", "user.creds"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	t.Setenv("HOME", "")
	t.Setenv("DIRECTOR_NATS_CREDS", "~zz-rel/user.creds")
	code, d, _ := lookAt(t, ctx, url)
	if line := readerLine(d); code != 1 || !strings.Contains(line, "the login is not usable") {
		t.Errorf("exit %d, reader line %q; want exit 1 and an unusable login", code, line)
	}
	if got() != "" {
		t.Error("the look connected with a file from somewhere else")
	}
}

// A broker that announces a second server and then refuses the login: the
// second server is not dialled, so it is never offered the login.
func TestLookDoesNotOfferTheLoginToAnAnnouncedServer(t *testing.T) {
	content := "-----BEGIN NATS USER JWT-----\n" + testJWT + "\n------END NATS USER JWT------\n\n" + seedBlock(testSeed(t))
	for name, login := range map[string]func(t *testing.T){
		"password": func(t *testing.T) {
			t.Setenv("DIRECTOR_NATS_USER", loginUser)
			t.Setenv("DIRECTOR_NATS_PASS", loginPass)
		},
		"credentials file": func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "zz-user.creds")
			if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("DIRECTOR_NATS_CREDS", p)
		},
	} {
		t.Run(name, func(t *testing.T) {
			noLoginEnv(t)
			login(t)
			listen := func() net.Listener {
				l, err := net.Listen("tcp", "127.0.0.1:0")
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { l.Close() })
				return l
			}
			first, second := listen(), listen()
			dialled := make(chan struct{}, 1)
			go func() {
				c, err := second.Accept()
				if err != nil {
					return
				}
				c.Close()
				dialled <- struct{}{}
			}()
			go func() {
				c, err := first.Accept()
				if err != nil {
					return
				}
				defer c.Close()
				_ = c.SetDeadline(time.Now().Add(10 * time.Second))
				fmt.Fprintf(c, `INFO {"server_id":"fake","version":"2.14.0","proto":1,"headers":true,"max_payload":1048576,"nonce":"abc","connect_urls":[%q]}`+"\r\n", second.Addr().String())
				in := bufio.NewScanner(c)
				for in.Scan() {
					if strings.TrimSpace(in.Text()) == "PING" {
						fmt.Fprint(c, "-ERR 'Authorization Violation'\r\n")
					}
				}
			}()
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			code, d, _ := lookAt(t, ctx, "nats://"+first.Addr().String())
			select {
			case <-dialled:
				t.Error("the look connected to the announced server")
			case <-time.After(500 * time.Millisecond):
			}
			if code != 1 {
				t.Errorf("exit %d, reader line %q; want exit 1", code, readerLine(d))
			}
		})
	}
}
