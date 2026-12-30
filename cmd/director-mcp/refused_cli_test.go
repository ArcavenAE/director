package main

// ArcavenAE/director#837, director ruling 01M9HX7C96: the probe and the final
// beat run only in the long-lived shim. A one-shot or reader subcommand
// (ask-reader, asks, unread, roster, dossier, global-advance) whose bus
// connection is closed on a refused credential fails fast: the error goes to
// stderr, the process exits nonzero, and it makes no probe dial and sends no
// bus.beat, so a CLI call can never cause a shift. These tests run the
// subcommand's dial in a child process against a scratch nats-server whose
// password changes under it, the way refused_exit_test.go does for the shim.

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	refusedCliURLEnv = "DIRECTOR_TEST_REFUSED_CLI_URL"
	refusedCliCmdEnv = "DIRECTOR_TEST_REFUSED_CLI_CMD"
)

// TestRefusedCliChild is the child half. Run on its own it does nothing.
func TestRefusedCliChild(t *testing.T) {
	url := os.Getenv(refusedCliURLEnv)
	if url == "" {
		t.Skip("child half of the refused-credential CLI tests")
	}
	shortReconnect(t)
	// Say each probe dial and each final beat on stderr, so the parent can tell
	// a process that left at once from one that probed first.
	realBeat := refusedBeat
	refusedBeat = func(cause string) {
		os.Stderr.WriteString("final-beat " + cause + "\n")
		realBeat(cause)
	}
	realDial := refusedDial
	refusedDial = func(servers string) error {
		err := realDial(servers)
		if err == nil {
			os.Stderr.WriteString("probe-dial ok\n")
		} else {
			os.Stderr.WriteString("probe-dial refused\n")
		}
		return err
	}
	switch os.Getenv(refusedCliCmdEnv) {
	case "dial":
		// The dial every one-shot subcommand and the preflight share.
		if _, _, err := dial(url, Sender{AgentID: "refused-cli-child"}); err != nil {
			os.Exit(3)
		}
		time.Sleep(time.Minute) // the subcommand's work; a prompt exit is the fix
	case "ask-reader":
		file := filepath.Join(os.TempDir(), "refused-cli-ask-ledger.json")
		os.Exit(runAskReaderCmd(t.Context(), url, cliArgs{mode: "ask-reader", file: file, interval: time.Second}, "", os.Stderr))
	default:
		os.Exit(4)
	}
}

// refusedCli starts the child on a scratch broker that then comes back with a
// new password while the pass file still holds the old one, as refusedShim does.
func refusedCli(t *testing.T, cmdName string, extraEnv ...string) (done chan error, log *childLog) {
	t.Helper()
	noBusCredentials(t)
	srv := newScratchNats(t, "one")
	srv.start(t)
	pass := filepath.Join(t.TempDir(), "pass")
	if err := os.WriteFile(pass, []byte("one\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestRefusedCliChild$", "-test.timeout=60s")
	cmd.Env = append(os.Environ(), refusedCliURLEnv+"="+srv.url(), refusedCliCmdEnv+"="+cmdName,
		"DIRECTOR_NATS_USER=u", "DIRECTOR_NATS_PASS_FILE="+pass)
	cmd.Env = append(cmd.Env, extraEnv...)
	log = &childLog{}
	cmd.Stderr = log
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done = make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	time.Sleep(1500 * time.Millisecond) // the child has connected
	srv.stop()
	srv.pass = "two"
	srv.start(t)
	return done, log
}

func TestASubcommandWhoseCredentialWasRefusedFailsFastAndSendsNoBeat(t *testing.T) {
	for _, name := range []string{"dial", "ask-reader"} {
		t.Run(name, func(t *testing.T) {
			f := newFakeMarvel(t)
			done, log := refusedCli(t, name,
				marvelSocketEnv+"="+f.sock, marvelSessionEnv+"=seat-1", "MARVEL_WORKSPACE=ws",
				heartbeatTokenEnv+"=tok-SECRET-123")
			select {
			case err := <-done:
				if err == nil {
					t.Fatalf("the %s child left with status 0 on a refused credential; its log:\n%s", name, log.text())
				}
			case <-time.After(10 * time.Second):
				t.Fatalf("the %s child was still running 10s after its credential was refused; its log:\n%s", name, log.text())
			}
			text := log.text()
			if log.count("bus connection") == 0 {
				t.Fatalf("the error did not reach stderr; the child's log:\n%s", text)
			}
			if n := log.count("probe-dial"); n != 0 {
				t.Fatalf("a subcommand probed: %d probe dials in its log:\n%s", n, text)
			}
			if n := log.count("final-beat"); n != 0 {
				t.Fatalf("a subcommand sent a final beat: %d in its log:\n%s", n, text)
			}
			if f.count() != 0 {
				t.Fatalf("a subcommand sent %d bus.beat requests to marvel: %v", f.count(), f.raw)
			}
		})
	}
}

// Only the long-lived shim connects with dialRing, which keeps the probe and the
// final beat. Every other caller, the preflight and each subcommand, connects with
// dial, which exits at once on a refused credential. The test reads the source:
// the one function that calls dialRing is connectPlanned.
func TestOnlyTheShimsConnectUsesTheProbingDial(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	callers := map[string]bool{}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Body == nil || fn.Name.Name == "dialRing" {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				if c, ok := n.(*ast.CallExpr); ok {
					if id, ok := c.Fun.(*ast.Ident); ok && id.Name == "dialRing" {
						callers[fn.Name.Name] = true
					}
				}
				return true
			})
		}
	}
	if len(callers) != 1 || !callers["connectPlanned"] {
		t.Fatalf("functions that call dialRing = %v, want only connectPlanned (the preflight and the subcommands use dial)", callers)
	}
}
