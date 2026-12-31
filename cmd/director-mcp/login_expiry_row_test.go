package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// loginStub writes a stand-in for the login check. It marks that it ran, then
// does what body says.
func loginStub(t *testing.T, body string) (ran string) {
	t.Helper()
	dir := t.TempDir()
	ran = filepath.Join(dir, "ran")
	p := filepath.Join(dir, "check")
	if err := os.WriteFile(p, []byte("#!/bin/sh\necho \"$*\" >> '"+ran+"'\n"+body+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DIRECTOR_LOGIN_EXPIRY_CMD", p)
	return ran
}

// hubRow connects a director seat and returns its hub presence row once ready
// reports true, or the last row read when the wait ends.
func hubRow(t *testing.T, role string, ready func(row map[string]any) bool) map[string]any {
	t.Helper()
	r := startLeafRig(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	_, gjs := r.provision(ctx)
	b, err := connect(ctx, r.leafURL, Sender{AgentID: "director", Workspace: "ws", Team: "ops"},
		&globalConfig{Domain: "global", Cluster: "c1", Role: role})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.close)
	kv, err := gjs.KeyValue(ctx, globalPresenceBucket)
	if err != nil {
		t.Fatal(err)
	}
	var row map[string]any
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		if _, err := b.setPresence(ctx, "idle"); err != nil {
			t.Fatal(err)
		}
		e, err := kv.Get(ctx, globalPresencePrefix("c1", role)+b.instance)
		if err != nil {
			continue
		}
		row = map[string]any{}
		if err := json.Unmarshal(e.Value(), &row); err != nil {
			t.Fatal(err)
		}
		if ready(row) {
			break
		}
	}
	return row
}

func TestDirectorRowCarriesOnlyTheLoginExpiryTime(t *testing.T) {
	ran := loginStub(t, "echo 2027-01-05T10:00:00Z")
	row := hubRow(t, roleDirector, func(row map[string]any) bool { return row["login_expires_at"] != nil })
	if row["login_expires_at"] != "2027-01-05T10:00:00Z" {
		t.Errorf("director's row must carry the login expiry time, got login_expires_at=%v", row["login_expires_at"])
	}
	args, err := os.ReadFile(ran)
	if err != nil {
		t.Fatalf("the login check did not run: %v", err)
	}
	if !strings.HasPrefix(string(args), "--expiry") {
		t.Errorf("the check must be asked for the time only, got args %q", args)
	}
}

func TestSlowLoginCheckNeverDelaysPresence(t *testing.T) {
	ran := loginStub(t, "exec sleep 20")
	start := time.Now()
	row := hubRow(t, roleDirector, func(map[string]any) bool {
		_, err := os.Stat(ran)
		return err == nil
	})
	if _, err := os.Stat(ran); err != nil {
		t.Errorf("the login check did not run beside the presence renewal")
	}
	if row == nil || row["login_expires_at"] != nil {
		t.Errorf("a check still running must leave the field out, row=%v", row)
	}
	if d := time.Since(start); d > 12*time.Second {
		t.Errorf("presence waited on the login check: %v", d)
	}
}

// rowAfterCheck returns the hub row written after the login check has ended,
// with time for the publisher to have taken its answer.
func rowAfterCheck(t *testing.T, ran string) map[string]any {
	t.Helper()
	var endedAt time.Time
	row := hubRow(t, roleDirector, func(map[string]any) bool {
		if _, err := os.Stat(ran + ".ended"); err != nil {
			return false
		}
		if endedAt.IsZero() {
			endedAt = time.Now()
		}
		return time.Since(endedAt) > time.Second
	})
	if _, err := os.Stat(ran + ".ended"); err != nil {
		t.Errorf("the login check did not run to its end")
	}
	return row
}

func TestBadLoginCheckOutputIsNeverPublished(t *testing.T) {
	for name, out := range map[string]string{
		"more than a time": "someone@example.com 2027-01-05T10:00:00Z",
		"no such date":     "2027-02-30T00:00:00Z",
		"no such hour":     "2027-02-01T25:00:00Z",
	} {
		t.Run(name, func(t *testing.T) {
			ran := loginStub(t, "echo "+out+"\n: >\"$(dirname \"$0\")/ran.ended\"")
			row := rowAfterCheck(t, ran)
			b, _ := json.Marshal(row)
			if row == nil || row["login_expires_at"] != nil || strings.Contains(string(b), "@") {
				t.Errorf("anything but a real bare time must be left out, row=%s", b)
			}
		})
	}
}
