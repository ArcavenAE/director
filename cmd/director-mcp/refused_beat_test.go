package main

// ArcavenAE/director#835 and marvel#1730: before a shim leaves on a refused
// credential it sends marvel one final bus.beat marked refused, with a fixed
// cause. Marvel reads that record, with a stale beat, to restart the seat
// through a handoff shift. These tests run against a fake marvel on a unix
// socket; nothing dials a real daemon.

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

// The refused beat's bytes are pinned the way the plain beat's are: the same
// three fields in the same order, then refused and cause.
func TestTheRefusedBeatMatchesThePinnedFixture(t *testing.T) {
	want, err := os.ReadFile("testdata/bus-beat-refused-request.json")
	if err != nil {
		t.Fatal(err)
	}
	f := newFakeMarvel(t)
	_, logf := newBeatLog()
	env := map[string]string{marvelSocketEnv: f.sock, marvelSessionEnv: "fixture-session", heartbeatTokenEnv: "fixture-token"}
	newBusBeat(envOf(env), logf).sendRefused(context.Background())
	if f.count() != 1 {
		t.Fatalf("requests = %d, want 1 final beat", f.count())
	}
	if f.raw[0] != string(want) {
		t.Fatalf("the refused beat is not byte-equal to the fixture:\n got %s\nwant %s", f.raw[0], want)
	}
}

// End to end through the shim's probe: the child leaves because the repaired
// file connects, and marvel has received exactly one final beat by then, keyed
// workspace/name, marked refused, with the fixed cause and no credential or
// server text.
func TestALeavingShimSendsOneFinalRefusedBeatBeforeItExits(t *testing.T) {
	f := newFakeMarvel(t)
	done, pass, _ := refusedShim(t,
		marvelSocketEnv+"="+f.sock, marvelSessionEnv+"=seat-1", "MARVEL_WORKSPACE=ws",
		heartbeatTokenEnv+"=tok-SECRET-123")
	time.Sleep(2 * time.Second)
	if err := os.WriteFile(pass, []byte("two\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("the child must leave with a nonzero status")
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the child did not leave after the password file was fixed")
	}
	if f.count() != 1 {
		t.Fatalf("beats received by the time the child had left = %d, want exactly 1", f.count())
	}
	var req struct {
		Params struct {
			SessionKey string `json:"session_key"`
			Refused    bool   `json:"refused"`
			Cause      string `json:"cause"`
		} `json:"params"`
	}
	if err := json.Unmarshal([]byte(f.raw[0]), &req); err != nil {
		t.Fatal(err)
	}
	if req.Params.SessionKey != "ws/seat-1" || !req.Params.Refused || req.Params.Cause != "credential-refused" {
		t.Fatalf("beat = %s, want session_key ws/seat-1, refused true, cause credential-refused", f.raw[0])
	}
	if low := strings.ToLower(f.raw[0]); strings.Contains(low, "violation") || strings.Contains(low, "authorization") {
		t.Fatalf("the beat carries server text: %s", f.raw[0])
	}
}
