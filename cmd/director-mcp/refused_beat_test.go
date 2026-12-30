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

// The two cause codes, ruled by director: the probe's dial was accepted, so the
// repaired file connects and marvel shifts the seat; or the 5 minute bound ended
// with the credential still refused, which marvel only reports. Both are fixed
// constants in the shim. The tests keep them here, with the pinned fixture file
// (the bound code), so a change of code is one line here and one in the fixture.
const (
	wantRepairedCause = "credential-repaired"
	wantRefusedCause  = "credential-refused"
)

// The refused beat's bytes (here with the bound's cause) are pinned the way the plain beat's are: the same
// three fields in the same order, then refused and cause.
func TestTheRefusedBeatMatchesThePinnedFixture(t *testing.T) {
	want, err := os.ReadFile("testdata/bus-beat-refused-request.json")
	if err != nil {
		t.Fatal(err)
	}
	f := newFakeMarvel(t)
	_, logf := newBeatLog()
	env := map[string]string{marvelSocketEnv: f.sock, marvelSessionEnv: "fixture-session", heartbeatTokenEnv: "fixture-token"}
	newBusBeat(envOf(env), logf).sendRefused(context.Background(), wantRefusedCause)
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
	done, pass, log := refusedShim(t,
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
	// The beat is the last thing before the exit, not a notice sent at the start.
	text := log.text()
	last := strings.LastIndex(text, "probe-dial")
	if beat := strings.Index(text, "final-beat "+wantRepairedCause); beat < 0 || beat < last {
		t.Fatalf("the final beat did not come after the last probe dial; the child's log:\n%s", text)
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
	if req.Params.SessionKey != "ws/seat-1" || !req.Params.Refused || req.Params.Cause != wantRepairedCause {
		t.Fatalf("beat = %s, want session_key ws/seat-1, refused true, cause %s", f.raw[0], wantRepairedCause)
	}
	if low := strings.ToLower(f.raw[0]); strings.Contains(low, "violation") || strings.Contains(low, "authorization") {
		t.Fatalf("the beat carries server text: %s", f.raw[0])
	}
}

// The probe also leaves at its bound with the file still wrong, and that exit
// sends exactly one final beat as well.
func TestAShimThatLeavesAtTheBoundSendsOneFinalRefusedBeat(t *testing.T) {
	f := newFakeMarvel(t)
	done, _, log := refusedShim(t,
		marvelSocketEnv+"="+f.sock, marvelSessionEnv+"=seat-1", "MARVEL_WORKSPACE=ws",
		heartbeatTokenEnv+"=tok-SECRET-123", "DIRECTOR_TEST_REFUSED_CHILD_BOUND=3s")
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("the child must leave with a nonzero status")
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the child did not leave at its bound")
	}
	if log.count("probe-dial ok") != 0 {
		t.Fatalf("a dial connected, so this was not the bound exit: %s", log.text())
	}
	if f.count() != 1 {
		t.Fatalf("beats received by the time the child had left at the bound = %d, want exactly 1", f.count())
	}
	if !strings.Contains(f.raw[0], `"refused":true`) || !strings.Contains(f.raw[0], `"cause":"`+wantRefusedCause+`"`) {
		t.Fatalf("beat = %s, want refused true and cause %s", f.raw[0], wantRefusedCause)
	}
}

// The plain beat that goes every tick stays as it was: no refused and no cause.
func TestThePlainBeatStaysByteEqualToItsFixture(t *testing.T) {
	want, err := os.ReadFile("testdata/bus-beat-request.json")
	if err != nil {
		t.Fatal(err)
	}
	f := newFakeMarvel(t)
	_, logf := newBeatLog()
	env := map[string]string{marvelSocketEnv: f.sock, marvelSessionEnv: "fixture-session", heartbeatTokenEnv: "fixture-token"}
	newBusBeat(envOf(env), logf).send(context.Background())
	if f.count() != 1 || f.raw[0] != string(want) {
		t.Fatalf("the plain beat is not byte-equal to its fixture: %d requests, got %v, want %s", f.count(), f.raw, want)
	}
}

// If the final beat cannot be sent, the shim still leaves with status 1: marvel
// then sees only a stale beat, which never shifts a seat.
func TestAShimWhoseFinalBeatFailsStillLeaves(t *testing.T) {
	done, pass, log := refusedShim(t,
		marvelSocketEnv+"=/private/tmp/b835/no-such-socket", marvelSessionEnv+"=seat-1", "MARVEL_WORKSPACE=ws",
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
		t.Fatal("the child did not leave when its final beat failed")
	}
	if log.count("final bus beat not sent") != 1 || strings.Contains(log.text(), "tok-SECRET-123") {
		t.Fatalf("want one line saying the final beat was not sent and no token in the log:\n%s", log.text())
	}
}
