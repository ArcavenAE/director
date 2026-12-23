package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// After a link-mode install the skill scripts, relay-log among them, live in
// $DIRECTOR_HOME/lib/skill-scripts/<id>/, so the three directories up from the
// script is $DIRECTOR_HOME and holds no .git (ArcavenAE/director#811). The lane then
// finds the relay log through the configured primary checkout, the same one
// scripts/verify-bin-links.sh reads: $DIRECTOR_PRIMARY_CHECKOUT, else the first line
// of $DIRECTOR_HOME/primary-checkout.

// versionedInstall builds an install home whose bin/relay-log links into a
// versioned directory that sits under no checkout, and a primary checkout with
// sim/notes. It returns the home and the primary checkout.
func versionedInstall(t *testing.T) (home, primary string) {
	t.Helper()
	home = t.TempDir()
	vdir := filepath.Join(home, "lib", "skill-scripts", "0123456789ab")
	if err := os.MkdirAll(vdir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(vdir, "relay-log"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(vdir, "relay-log"), filepath.Join(home, "bin", "relay-log")); err != nil {
		t.Fatal(err)
	}
	primary = t.TempDir()
	if err := os.Mkdir(filepath.Join(primary, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(primary, "sim", "notes"), 0o755); err != nil {
		t.Fatal(err)
	}
	return home, primary
}

func TestRelayLogFindsTheConfiguredPrimaryFromTheVersionedInstall(t *testing.T) {
	home, primary := versionedInstall(t)
	t.Setenv("DIRECTOR_HOME", home)
	t.Setenv("RELAY_LOG", "")
	t.Setenv("DIRECTOR_PRIMARY_CHECKOUT", primary)
	want := filepath.Join(primary, "sim", "notes", "relay-log.md")
	path, ok := relayLogPath()
	if !ok || path != want {
		t.Fatalf("relayLogPath = %q, %v; want %q through DIRECTOR_PRIMARY_CHECKOUT", path, ok, want)
	}
}

func TestRelayLogFindsThePrimaryNamedInTheHomeFile(t *testing.T) {
	home, primary := versionedInstall(t)
	if err := os.WriteFile(filepath.Join(home, "primary-checkout"), []byte(primary+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DIRECTOR_HOME", home)
	t.Setenv("RELAY_LOG", "")
	t.Setenv("DIRECTOR_PRIMARY_CHECKOUT", "")
	want := filepath.Join(primary, "sim", "notes", "relay-log.md")
	path, ok := relayLogPath()
	if !ok || path != want {
		t.Fatalf("relayLogPath = %q, %v; want %q through $DIRECTOR_HOME/primary-checkout", path, ok, want)
	}
}

// Guard, passes at red by design: with no primary configured the lane still reports no
// path, so the warning stays rather than a guessed log being read.
func TestNoPrimaryConfiguredStillReportsNoPath(t *testing.T) {
	home, _ := versionedInstall(t)
	t.Setenv("DIRECTOR_HOME", home)
	t.Setenv("RELAY_LOG", "")
	t.Setenv("DIRECTOR_PRIMARY_CHECKOUT", "")
	if path, ok := relayLogPath(); ok {
		t.Fatalf("relayLogPath = %q, true; want no path with no primary configured", path)
	}
}

// R1: the warning that the lane is not built names the primary checkout settings as well as RELAY_LOG.
func TestNoPathWarningNamesThePrimarySettings(t *testing.T) {
	home, _ := versionedInstall(t)
	t.Setenv("DIRECTOR_STATE", t.TempDir())
	t.Setenv("DIRECTOR_HOME", home)
	t.Setenv("RELAY_LOG", "")
	t.Setenv("DIRECTOR_PRIMARY_CHECKOUT", "")
	l := loadLane([]summaryItem{laneMsg("local", 1, "r", "INFORM", "01MSENT1")}, laneNow)
	if !strings.Contains(l.Warning, "DIRECTOR_PRIMARY_CHECKOUT") || !strings.Contains(l.Warning, "primary-checkout") {
		t.Fatalf("warning = %q, want it to name DIRECTOR_PRIMARY_CHECKOUT and primary-checkout", l.Warning)
	}
}

// RELAY_LOG still wins over the configured primary.
func TestRelayLogEnvBeatsTheConfiguredPrimary(t *testing.T) {
	home, primary := versionedInstall(t)
	other := filepath.Join(t.TempDir(), "other.md")
	t.Setenv("DIRECTOR_HOME", home)
	t.Setenv("RELAY_LOG", other)
	t.Setenv("DIRECTOR_PRIMARY_CHECKOUT", primary)
	if path, ok := relayLogPath(); !ok || path != other {
		t.Fatalf("relayLogPath = %q, %v; want the RELAY_LOG override %q", path, ok, other)
	}
}
