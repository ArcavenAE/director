// A credentials file must hold a JWT and a seed before it is used to log in
// (aae-orc-54ow0). The files that work today must keep working, so these run
// against real brokers. Every seed and JWT here is made for the run.
package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
)

// signedJWT is a NATS version 2 JWT for subject, signed by issuer.
func signedJWT(t *testing.T, issuer nkeys.KeyPair, subject string, natsClaims map[string]any) string {
	t.Helper()
	iss, err := issuer.PublicKey()
	if err != nil {
		t.Fatal(err)
	}
	enc := func(v any) string {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return base64.RawURLEncoding.EncodeToString(b)
	}
	natsClaims["version"] = 2
	signed := enc(map[string]string{"typ": "JWT", "alg": "ed25519-nkey"}) + "." +
		enc(map[string]any{"iat": time.Now().Unix(), "iss": iss, "sub": subject, "name": "zz-test", "nats": natsClaims})
	sig, err := issuer.Sign([]byte(signed))
	if err != nil {
		t.Fatal(err)
	}
	return signed + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func keyPair(t *testing.T, create func() (nkeys.KeyPair, error)) (nkeys.KeyPair, string) {
	t.Helper()
	kp, err := create()
	if err != nil {
		t.Fatal(err)
	}
	pub, err := kp.PublicKey()
	if err != nil {
		t.Fatal(err)
	}
	return kp, pub
}

// startCredsBroker starts a scratch broker that admits only JWT logins and
// returns its URL with one user's JWT and seed. restart stops it and starts it
// again on the same port, calling between while it is down. another makes a
// further user of the same account.
func startCredsBroker(t *testing.T) (url, userJWT, userSeed string, restart func(between func()), another func() (string, string)) {
	t.Helper()
	bin, err := exec.LookPath("nats-server")
	if err != nil {
		t.Skip("nats-server not on PATH")
	}
	op, opPub := keyPair(t, nkeys.CreateOperator)
	acc, accPub := keyPair(t, nkeys.CreateAccount)
	user, userPub := keyPair(t, nkeys.CreateUser)
	opJWT := signedJWT(t, op, opPub, map[string]any{"type": "operator"})
	accJWT := signedJWT(t, op, accPub, map[string]any{"type": "account", "limits": map[string]any{
		"subs": -1, "data": -1, "payload": -1, "imports": -1, "exports": -1, "wildcards": true, "conn": -1, "leaf": -1,
	}})
	userClaims := func() map[string]any {
		return map[string]any{"type": "user", "pub": map[string]any{}, "sub": map[string]any{}, "subs": -1, "data": -1, "payload": -1}
	}
	userJWT = signedJWT(t, acc, userPub, userClaims())
	seed, err := user.Seed()
	if err != nil {
		t.Fatal(err)
	}
	another = func() (string, string) {
		kp, pub := keyPair(t, nkeys.CreateUser)
		s, err := kp.Seed()
		if err != nil {
			t.Fatal(err)
		}
		return signedJWT(t, acc, pub, userClaims()), string(s)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	cf := filepath.Join(t.TempDir(), "s.conf")
	conf := fmt.Sprintf("listen: 127.0.0.1:%d\noperator: %s\nresolver: MEMORY\nresolver_preload: { %s: %s }\n", port, opJWT, accPub, accJWT)
	if err := os.WriteFile(cf, []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	var cmd *exec.Cmd
	stop := func() { _ = cmd.Process.Kill(); _, _ = cmd.Process.Wait() }
	start := func() {
		cmd = exec.Command(bin, "-c", cf)
		if err := startNatsProcess(t, cmd); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 50; i++ {
			c, err := net.DialTimeout("tcp", addr, time.Second)
			if err == nil {
				c.Close()
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Fatal("scratch server did not start")
	}
	start()
	t.Cleanup(func() { stop() })
	return "nats://" + addr, userJWT, string(seed), func(between func()) {
		stop()
		between()
		start()
	}, another
}

func credsText(jwt, seed string) string {
	return "-----BEGIN NATS USER JWT-----\n" + jwt + "\n------END NATS USER JWT------\n\n" + seedBlock(seed)
}

func writeCreds(t *testing.T, dir, content string) string {
	t.Helper()
	p := filepath.Join(dir, "zz-user.creds")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// connectAsEnv connects with the login the environment names, as every command
// does.
func connectAsEnv(url string) error {
	opt, err := natsAuthOption()
	if err != nil {
		return err
	}
	opts := []nats.Option{nats.Timeout(3 * time.Second), nats.MaxReconnects(0)}
	if opt != nil {
		opts = append(opts, opt)
	}
	nc, err := nats.Connect(url, opts...)
	if err != nil {
		return err
	}
	nc.Close()
	return nil
}

func TestCredsFilesInTheirUsualShapesLogIn(t *testing.T) {
	url, jwt, seed, _, _ := startCredsBroker(t)
	plain := credsText(jwt, seed)
	around := "Notes above the blocks.\n\n" +
		strings.Replace(plain, "\n\n", "\n*** IMPORTANT: keep the seed below private ***\n\n", 1) +
		"\nNotes below the blocks.\n"
	for _, tc := range []struct {
		name      string
		content   string
		underHome bool
	}{
		{"decorated", plain, false},
		{"CRLF line endings", strings.ReplaceAll(plain, "\n", "\r\n"), false},
		{"text around the blocks", around, false},
		{"under home", plain, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clearNatsEnv(t)
			dir := t.TempDir()
			path := writeCreds(t, dir, tc.content)
			if tc.underHome {
				t.Setenv("HOME", dir)
				path = "~/" + filepath.Base(path)
			}
			t.Setenv("DIRECTOR_NATS_CREDS", path)
			if err := connectAsEnv(url); err != nil {
				t.Fatalf("the login failed: %v", err)
			}
		})
	}
}

func TestUserAndPasswordStillLogIn(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	url, _ := startLoginBroker(t, ctx)
	for _, variable := range []string{"DIRECTOR_NATS_PASS", "DIRECTOR_NATS_PASS_FILE"} {
		t.Run(variable, func(t *testing.T) {
			clearNatsEnv(t)
			value := loginPass
			if variable == "DIRECTOR_NATS_PASS_FILE" {
				value = writeLoginPassFile(t, loginPass, 0o600)
			}
			t.Setenv("DIRECTOR_NATS_USER", loginUser)
			t.Setenv(variable, value)
			if err := connectAsEnv(url); err != nil {
				t.Fatalf("the login failed: %v", err)
			}
		})
	}
}

func TestCredsFileWithoutAJWTIsRefused(t *testing.T) {
	seed := testSeed(t)
	for name, content := range map[string]string{
		"bare seed":       seed + "\n",
		"seed block only": seedBlock(seed),
		"no seed":         "not a credentials file\n",
	} {
		t.Run(name, func(t *testing.T) {
			clearNatsEnv(t)
			t.Setenv("DIRECTOR_NATS_CREDS", writeCreds(t, t.TempDir(), content))
			url, got := recordingBroker(t, func() {}, "-ERR 'Authorization Violation'")
			var logged bytes.Buffer
			old := log.Writer()
			log.SetOutput(&logged)
			defer log.SetOutput(old)
			var err error
			stderr := processStderr(t, func() { err = connectAsEnv(url) })
			if err == nil || !strings.Contains(err.Error(), "DIRECTOR_NATS_CREDS") {
				t.Errorf("the error does not name the setting: %t", err != nil)
			}
			out := stderr + logged.String() + fmt.Sprint(err)
			if strings.Contains(out, seed) || strings.Contains(out, "zz-user.creds") {
				t.Errorf("the output holds more than the setting's name")
			}
			if got() != "" {
				t.Errorf("a connection was opened")
			}
		})
	}
}

// The library reads the file again on every connect, so the check must too.
func TestCredsFileReplacedAfterStartIsRefused(t *testing.T) {
	clearNatsEnv(t)
	seed := testSeed(t)
	dir := t.TempDir()
	t.Setenv("DIRECTOR_NATS_CREDS", writeCreds(t, dir, credsText(testJWT, seed)))
	opt, err := natsAuthOption()
	if err != nil {
		t.Fatal(err)
	}
	var o nats.Options
	if err := opt(&o); err != nil {
		t.Fatal(err)
	}
	writeCreds(t, dir, seed+"\n")
	jwt, err := o.UserJWT()
	if strings.Contains(jwt, seed) {
		t.Fatalf("the next connect used the replaced file")
	}
	if err == nil || !strings.Contains(err.Error(), "DIRECTOR_NATS_CREDS") {
		t.Errorf("the next connect was not refused by name")
	}
}

// A reconnect that meets a half-replaced credentials file must not end the
// connection: it retries, and logs in once the file is good again.
func TestReconnectRecoversOnceTheCredsFileIsGoodAgain(t *testing.T) {
	url, jwt, seed, restart, another := startCredsBroker(t)
	clearNatsEnv(t)
	dir := t.TempDir()
	t.Setenv("DIRECTOR_NATS_CREDS", writeCreds(t, dir, credsText(jwt, seed)))
	opt, err := natsAuthOption()
	if err != nil {
		t.Fatal(err)
	}
	refused := make(chan struct{}, 16)
	back := make(chan struct{}, 1)
	signal := func(c chan struct{}) {
		select {
		case c <- struct{}{}:
		default:
		}
	}
	nc, err := nats.Connect(url, opt, nats.MaxReconnects(-1), nats.ReconnectWait(50*time.Millisecond), nats.ReconnectJitter(0, 0),
		nats.ReconnectErrHandler(func(_ *nats.Conn, e error) {
			if e != nil && strings.Contains(e.Error(), "DIRECTOR_NATS_CREDS") {
				signal(refused)
			}
		}),
		nats.ReconnectHandler(func(*nats.Conn) { signal(back) }))
	if err != nil {
		t.Fatal(err)
	}
	defer nc.Close()
	restart(func() { writeCreds(t, dir, seed+"\n") })
	// Three refusals in a row: the client must go on retrying, where it gives up
	// on the second identical refusal from a broker.
	for attempt := 1; attempt <= 3; attempt++ {
		select {
		case <-refused:
		case <-time.After(15 * time.Second):
			t.Fatalf("no refused reconnect number %d for the bad file (closed: %t)", attempt, nc.IsClosed())
		}
	}
	if nc.IsClosed() {
		t.Fatal("the connection closed while the file was bad")
	}
	// A different valid login: the file is read again, not remembered.
	writeCreds(t, dir, credsText(another()))
	select {
	case <-back:
	case <-time.After(15 * time.Second):
		t.Fatalf("no reconnect once the file was good (closed: %t)", nc.IsClosed())
	}
}

// With HOME unset a path under ~ cannot be resolved: it is refused by name, and
// no other file is read in its place.
func TestCredsPathUnderHomeWithNoHomeIsRefused(t *testing.T) {
	clearNatsEnv(t)
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "zz-rel"), 0o700); err != nil {
		t.Fatal(err)
	}
	writeCreds(t, filepath.Join(dir, "zz-rel"), credsText(testJWT, testSeed(t)))
	t.Chdir(dir)
	t.Setenv("HOME", "")
	t.Setenv("DIRECTOR_NATS_CREDS", "~zz-rel/zz-user.creds")
	url, got := recordingBroker(t, func() {}, "-ERR 'Authorization Violation'")
	err := connectAsEnv(url)
	if err == nil || !strings.Contains(err.Error(), "DIRECTOR_NATS_CREDS") {
		t.Errorf("the path was not refused by name")
	}
	if got() != "" {
		t.Errorf("a connection was opened")
	}
}

// The seed read for one attempt signs once; the next attempt reads again.
func TestCredsSeedSignsOneAttemptOnly(t *testing.T) {
	clearNatsEnv(t)
	t.Setenv("DIRECTOR_NATS_CREDS", writeCreds(t, t.TempDir(), credsText(testJWT, testSeed(t))))
	opt, err := natsAuthOption()
	if err != nil {
		t.Fatal(err)
	}
	var o nats.Options
	if err := opt(&o); err != nil {
		t.Fatal(err)
	}
	attempt := func() {
		t.Helper()
		if _, err := o.UserJWT(); err != nil {
			t.Fatal(err)
		}
		if _, err := o.SignatureCB([]byte("nonce")); err != nil {
			t.Fatalf("the sign after a read failed: %v", err)
		}
	}
	attempt()
	if _, err := o.SignatureCB([]byte("nonce")); !errors.Is(err, errCredsUnusable) {
		t.Errorf("a second sign without a read gave %v, want the refusal by name", err)
	}
	attempt()
}
