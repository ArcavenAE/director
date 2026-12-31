package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type globalRosterDoc struct {
	Rows []struct {
		Principal string `json:"principal"`
		Instance  string `json:"instance"`
		Cue       string `json:"cue"`
		Fresh     bool   `json:"fresh"`
	} `json:"rows"`
	Warnings []string `json:"warnings"`
}

func runGlobalRoster(t *testing.T, url string) (string, string, int) {
	t.Helper()
	cli, err := parseArgs([]string{"roster", "--global", "--json"})
	if err != nil {
		t.Fatalf("roster --global --json must be accepted, got: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var out, errb bytes.Buffer
	code := runRosterCmd(ctx, url, cli, &out, &errb)
	return out.String(), errb.String(), code
}

// roster --global lists the hub's presence rows, so a host that director does
// not run on can read director's cue state.
func TestRosterGlobalListsDirectorRowWithItsCue(t *testing.T) {
	t.Setenv("DIRECTOR_GLOBAL_DOMAIN", "global")
	r := startLeafRig(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, gjs := r.provision(ctx)
	kv, err := gjs.KeyValue(ctx, globalPresenceBucket)
	if err != nil {
		t.Fatal(err)
	}

	// No row at all is a successful read of an empty list, never an error.
	out, errs, code := runGlobalRoster(t, r.leafURL)
	if code != 0 {
		t.Fatalf("an empty bucket must read as exit 0, got %d: %s", code, errs)
	}
	var empty globalRosterDoc
	if err := json.Unmarshal([]byte(out), &empty); err != nil || empty.Rows == nil || len(empty.Rows) != 0 {
		t.Fatalf("an empty bucket must give an empty rows list, got %q (%v)", out, err)
	}

	ts := time.Now().UTC().Format(time.RFC3339)
	put := func(key, val string) {
		if _, err := kv.Put(ctx, key, []byte(val)); err != nil {
			t.Fatal(err)
		}
	}
	put("presence.director.01AAA", `{"agent_id":"director","instance":"01AAA","cue":"stalled","ts":"`+ts+`"}`)
	put("presence.other.supervisor.01BBB", `{"agent_id":"sup","instance":"01BBB","cue":"live","ts":"`+ts+`"}`)
	put("presence.director.01CCC", `not json`)

	out, errs, code = runGlobalRoster(t, r.leafURL)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	var got globalRosterDoc
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("not JSON: %v: %q", err, out)
	}
	seen := map[string]string{}
	for _, row := range got.Rows {
		seen[row.Instance] = row.Principal + " " + row.Cue
		if row.Instance == "01AAA" && !row.Fresh {
			t.Errorf("director's new row must read fresh")
		}
		if row.Instance == "01CCC" && row.Fresh {
			t.Errorf("an unreadable row must not read fresh")
		}
	}
	want := map[string]string{"01AAA": "director stalled", "01BBB": "other/supervisor live", "01CCC": "director "}
	for k, v := range want {
		if seen[k] != v {
			t.Errorf("row %s = %q, want %q", k, seen[k], v)
		}
	}
	if len(got.Warnings) != 1 {
		t.Errorf("the unreadable row must be warned about once, got %v", got.Warnings)
	}
}

// A hub that cannot be read is an error with nothing on stdout, so a reader
// never takes it for "director has no row".
func TestRosterGlobalHubDownIsNotAnEmptyRoster(t *testing.T) {
	t.Setenv("DIRECTOR_GLOBAL_DOMAIN", "global")
	r := startLeafRig(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	r.provision(ctx)
	r.stopHub()

	out, errs, code := runGlobalRoster(t, r.leafURL)
	if code != 1 {
		t.Errorf("hub down with the local broker up must exit 1, got %d", code)
	}
	if out != "" {
		t.Errorf("hub down must print nothing on stdout, got %q", out)
	}
	if !strings.Contains(errs, globalPresenceBucket) {
		t.Errorf("the error must name what could not be read, got %q", errs)
	}
}

// A fault on the reader's own host must not look like a hub that cannot be
// read: a local connect that fails for any reason has its own exit status.
func TestRosterGlobalLocalConnectFailureHasItsOwnExit(t *testing.T) {
	t.Setenv("DIRECTOR_GLOBAL_DOMAIN", "global")
	hung, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = hung.Close() })
	hungURL := "nats://" + hung.Addr().String()

	t.Run("a local broker that never answers", func(t *testing.T) {
		if _, errs, code := runGlobalRoster(t, hungURL); code != rosterExitNoBroker {
			t.Errorf("a fault on the reader's own host was reported like a hub that cannot be read: exit %d, want %d: %s", code, rosterExitNoBroker, errs)
		}
	})
	t.Run("no readable password file", func(t *testing.T) {
		r := startLeafRig(t)
		t.Setenv("DIRECTOR_NATS_USER", "someone")
		t.Setenv("DIRECTOR_NATS_PASS_FILE", filepath.Join(t.TempDir(), "absent"))
		if _, errs, code := runGlobalRoster(t, r.leafURL); code != rosterExitNoBroker {
			t.Errorf("a fault on the reader's own host was reported like a hub that cannot be read: exit %d, want %d: %s", code, rosterExitNoBroker, errs)
		}
	})
}
