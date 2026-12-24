package main

import (
	"bytes"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// scratchSeat puts the test on an unset DIRECTOR_STATE under a scratch HOME, with
// none of the director markers, and returns the shared state root.
func scratchSeat(t *testing.T, agentID string) string {
	t.Helper()
	root := rootlessSeat(t, agentID)
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	return root
}

// rootlessSeat is scratchSeat on a host that has no state directory yet.
func rootlessSeat(t *testing.T, agentID string) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("DIRECTOR_STATE", "")
	t.Setenv("DIRECTOR_AGENT_ID", agentID)
	for _, k := range []string{"DIRECTOR_GLOBAL_ROLE", "DIRECTOR_ROLE", "DIRECTOR_HOOK_SESSION", "DIRECTOR_LAUNCH_ID", "DIRECTOR_PRESENCE_WATCH", "DIRECTOR_HANDLED"} {
		t.Setenv(k, "")
	}
	return filepath.Join(home, ".director", "state")
}

var clean = map[string]uint64{"local": 0, "global": 0}

func readOrErr(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		return "<" + err.Error() + ">"
	}
	return string(b)
}

const (
	directorStamp = "2026-01-01T00:00:00Z\n"
	directorLine  = "2026-01-01T00:00:00Z ended=batch stamp=written\n"
)

func seedDirectorDrain(t *testing.T, root string) {
	t.Helper()
	for name, body := range map[string]string{"last-drain": directorStamp, "drain.log": directorLine} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func wantDirectorDrainUntouched(t *testing.T, root string) {
	t.Helper()
	if got := readOrErr(t, filepath.Join(root, "last-drain")); got != directorStamp {
		t.Errorf("a seat rewrote the director's last-drain: %q, want %q", got, directorStamp)
	}
	if got := readOrErr(t, filepath.Join(root, "drain.log")); got != directorLine {
		t.Errorf("a seat appended to the director's drain.log: %q, want %q", got, directorLine)
	}
}

func TestASeatsDrainStaysOutOfTheDirectorsFiles(t *testing.T) {
	root := scratchSeat(t, "seat-a")
	seedDirectorDrain(t, root)
	now := time.Date(2026, 2, 2, 3, 4, 5, 0, time.UTC)

	beatLastDrain(clean, nil, now)

	wantDirectorDrainUntouched(t, root)
	if got, want := readOrErr(t, filepath.Join(root, "seat-a", "last-drain")), "2026-02-02T03:04:05Z\n"; got != want {
		t.Errorf("the seat's own last-drain = %q, want %q", got, want)
	}
	if got, want := readOrErr(t, filepath.Join(root, "seat-a", "drain.log")), "2026-02-02T03:04:05Z ended=batch stamp=written\n"; got != want {
		t.Errorf("the seat's own drain.log = %q, want %q", got, want)
	}
}

// A successor, or a second seat, has another agent id and leaves the first
// one's records as they were.
func TestASecondSeatNeverTouchesTheFirstOnesRecords(t *testing.T) {
	root := scratchSeat(t, "seat-g1-0")
	t.Setenv("DIRECTOR_HANDLED", "1")
	record := func(id string) {
		h, err := handledFromEnv()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.ledger.record(handledEvent{MessageID: id, Tier: "local", Disposition: "answered", Seq: 1}); err != nil {
			t.Fatal(err)
		}
	}
	beatLastDrain(clean, nil, time.Date(2026, 2, 2, 0, 0, 1, 0, time.UTC))
	record("m-first")
	first := filepath.Join(root, "seat-g1-0")
	before := map[string]string{}
	for _, name := range []string{"last-drain", "drain.log", "handled.jsonl"} {
		p := filepath.Join(first, name)
		if _, err := os.Stat(p); err != nil {
			t.Errorf("the first seat kept no %s in its own folder: %v", name, err)
		}
		before[name] = readOrErr(t, p)
	}

	t.Setenv("DIRECTOR_AGENT_ID", "seat-g2-0")
	beatLastDrain(clean, nil, time.Date(2026, 2, 2, 0, 0, 2, 0, time.UTC))
	record("m-second")

	for name, want := range before {
		if got := readOrErr(t, filepath.Join(first, name)); got != want {
			t.Errorf("the second seat changed the first one's %s: %q, want %q", name, got, want)
		}
	}
	h, err := handledFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	f, err := h.ledger.fold()
	if err != nil {
		t.Fatal(err)
	}
	if _, seen := f.ByID["m-first"]; seen {
		t.Errorf("the second seat reads the first one's handled record, so it would drop its own copy of that message")
	}
}

// A folder that cannot be written (here its name is taken by a file, which
// stops root too) costs the seat its stamp and nothing else: the beat returns,
// and it does not fall back to the director's files.
func TestAnUnwritableSeatFolderBlocksNothingAndFallsBackNowhere(t *testing.T) {
	root := scratchSeat(t, "seat-a")
	seedDirectorDrain(t, root)
	if err := os.WriteFile(filepath.Join(root, "seat-a"), []byte("in the way"), 0o600); err != nil {
		t.Fatal(err)
	}

	if beatLastDrain(clean, nil, time.Now()) {
		t.Errorf("the beat reports a written stamp with the seat's folder unwritable")
	}

	wantDirectorDrainUntouched(t, root)
}

// An agent id that is not a safe folder name writes nowhere.
func TestASeatWithAnUnsafeAgentIDWritesNoDrainFiles(t *testing.T) {
	for _, id := range []string{"", "..", "../up", "a/b", "a.b"} {
		t.Run(id, func(t *testing.T) {
			root := scratchSeat(t, id)
			seedDirectorDrain(t, root)

			if beatLastDrain(clean, nil, time.Now()) {
				t.Errorf("agent id %q: the beat reports a written stamp", id)
			}

			wantDirectorDrainUntouched(t, root)
			ents, err := os.ReadDir(root)
			if err != nil {
				t.Fatal(err)
			}
			if len(ents) != 2 {
				t.Errorf("agent id %q: the root holds %d entries, want the director's 2", id, len(ents))
			}
		})
	}
}

// Who keeps the root: the director, by its global role or by the mark one of
// its two launchers leaves (director-session, director start), and anyone with
// DIRECTOR_STATE set keeps that directory. Presence watch is a feature flag a
// seat may turn on, and nothing launches a director with DIRECTOR_ROLE alone,
// so neither one is the test.
func TestWhoseRecordsGoWhere(t *testing.T) {
	cases := []struct {
		name, key, value string
		ownFolder        bool
	}{
		{name: "a plain seat", ownFolder: true},
		{name: "a global supervisor", key: "DIRECTOR_GLOBAL_ROLE", value: "supervisor", ownFolder: true},
		{name: "a local builder role", key: "DIRECTOR_ROLE", value: "builder", ownFolder: true},
		{name: "a seat with presence watch on", key: "DIRECTOR_PRESENCE_WATCH", value: "1", ownFolder: true},
		{name: "a local director role alone", key: "DIRECTOR_ROLE", value: "director", ownFolder: true},
		{name: "global director role", key: "DIRECTOR_GLOBAL_ROLE", value: "director"},
		{name: "launched by director-session", key: "DIRECTOR_HOOK_SESSION", value: "1"},
		{name: "launched by director start", key: "DIRECTOR_LAUNCH_ID", value: "1700000000-42"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root := scratchSeat(t, "seat-a")
			if c.key != "" {
				t.Setenv(c.key, c.value)
			}
			want := root
			if c.ownFolder {
				want = filepath.Join(root, "seat-a")
			}
			if got, err := seatStateDir(); err != nil || got != want {
				t.Errorf("seatStateDir() = %q, %v; want %q", got, err, want)
			}
			set := t.TempDir()
			t.Setenv("DIRECTOR_STATE", set)
			if got, err := seatStateDir(); err != nil || got != set {
				t.Errorf("with DIRECTOR_STATE set, seatStateDir() = %q, %v; want %q", got, err, set)
			}
		})
	}
}

// Shared reads stay at the root for a seat: ask= is checked against the root's
// asks.jsonl, and the root's thresholds.json still applies. A pin: it holds on
// main too.
func TestASeatStillReadsTheSharedRoot(t *testing.T) {
	root := scratchSeat(t, "seat-a")
	for name, body := range map[string]string{
		"asks.jsonl":      `{"ask_id":"I-7"}` + "\n",
		"thresholds.json": `{"handled_ack_wait":"7m"}`,
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := checkSendAsk("I-7", "relay", "agent://team/other"); err != nil {
		t.Errorf("a seat's ask= recorded at the root is refused: %v", err)
	}
	if err := checkSendAsk("I-8", "relay", "agent://team/other"); err == nil {
		t.Errorf("an unrecorded ask= is accepted")
	}
	t.Setenv("DIRECTOR_HANDLED", "1")
	h, err := handledFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if h.ackWait != 7*time.Minute {
		t.Errorf("ack wait = %v, want the root table's 7m", h.ackWait)
	}
}

// The dossier reads the predecessor's ledger from its own folder.
func TestDossierReadsThePredecessorsOwnLedger(t *testing.T) {
	line := func(id string) []byte {
		return []byte(`{"message_id":"` + id + `","tier":"local","disposition":"parked","reason":"waiting"}` + "\n")
	}
	parked := func(o dossierOpts) []string {
		d := &dossier{Predecessor: o.Predecessor}
		d.set(7, "", "")
		collectHandled(d, o)
		var ids []string
		for _, it := range d.sec(7).Items {
			ids = append(ids, it.MessageID)
		}
		return ids
	}
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "handled.jsonl"), line("m-root"), 0o600); err != nil {
		t.Fatal(err)
	}
	scratchSeat(t, "seat-b") // the successor is a seat, not the director
	o := dossierOpts{Predecessor: "seat-a", PredState: root}
	// A predecessor with no folder of its own, the director among them, is read at the root.
	if got := parked(o); len(got) != 1 || got[0] != "m-root" {
		t.Errorf("with no folder for the predecessor, parked = %v, want [m-root]", got)
	}
	if err := os.MkdirAll(filepath.Join(root, "seat-a"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "seat-a", "handled.jsonl"), line("m-own"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := parked(o); len(got) != 1 || got[0] != "m-own" {
		t.Errorf("parked = %v, want [m-own] from the predecessor's own folder", got)
	}
	// A seat predecessor with a folder and no ledger kept none: the director's
	// records are not its.
	if err := os.MkdirAll(filepath.Join(root, "seat-c"), 0o700); err != nil {
		t.Fatal(err)
	}
	if got := parked(dossierOpts{Predecessor: "seat-c", PredState: root}); len(got) != 0 {
		t.Errorf("a predecessor with a folder and no ledger shows %v, want nothing", got)
	}
	// The director's records stay at the root even where its name has a folder,
	// for a handoff say.
	t.Setenv("DIRECTOR_GLOBAL_ROLE", "director")
	if got := parked(dossierOpts{Predecessor: "seat-c", PredState: root}); len(got) != 1 || got[0] != "m-root" {
		t.Errorf("a director successor reads %v, want [m-root]", got)
	}
}

// A predecessor name that is not a safe folder name is never joined to the path.
// A pin: it holds on main too.
func TestDossierNeverJoinsAnUnsafePredecessorName(t *testing.T) {
	scratchSeat(t, "seat-b")
	base := t.TempDir()
	root := filepath.Join(base, "state")
	for _, dir := range []string{root, filepath.Join(base, "x")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(base, "x", "handled.jsonl"), []byte(`{"message_id":"m-outside","tier":"local","disposition":"parked"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	d := &dossier{Predecessor: "../x"}
	d.set(7, "", "")
	collectHandled(d, dossierOpts{Predecessor: "../x", PredState: root})
	if n := len(d.sec(7).Items); n != 0 {
		t.Errorf("an unsafe predecessor name read %d records from outside the state directory", n)
	}
}

// The handled ledger has no fallback to the root: an unsafe agent id refuses the
// mode, and an unwritable folder fails the record.
func TestTheHandledLedgerNeverFallsBackToTheRoot(t *testing.T) {
	for _, id := range []string{"", "..", "a/b"} {
		t.Run("unsafe id "+id, func(t *testing.T) {
			scratchSeat(t, id)
			t.Setenv("DIRECTOR_HANDLED", "1")
			if h, err := handledFromEnv(); err == nil {
				t.Errorf("agent id %q: handled mode starts with ledger %s", id, h.ledger.path)
			}
		})
	}
	t.Run("unwritable folder", func(t *testing.T) {
		root := scratchSeat(t, "seat-a")
		t.Setenv("DIRECTOR_HANDLED", "1")
		if err := os.WriteFile(filepath.Join(root, "seat-a"), []byte("in the way"), 0o600); err != nil {
			t.Fatal(err)
		}
		h, err := handledFromEnv()
		if err != nil {
			t.Fatalf("an unwritable folder must not stop the start: %v", err)
		}
		if _, err := h.ledger.record(handledEvent{MessageID: "m1", Tier: "local", Disposition: "answered"}); err == nil {
			t.Errorf("the record reports success with the seat's folder unwritable")
		}
		if _, err := os.Stat(filepath.Join(root, "handled.jsonl")); err == nil {
			t.Errorf("the record landed in the director's ledger")
		}
	})
}

// wantNoStateDir fails when anything was made at root or at its parent.
func wantNoStateDir(t *testing.T, root string) {
	t.Helper()
	if _, err := os.Lstat(filepath.Dir(root)); !os.IsNotExist(err) {
		t.Errorf("a seat made %s (stat: %v) on a host that had none", filepath.Dir(root), err)
	}
}

func TestASeatsDrainNeverCreatesTheStateRoot(t *testing.T) {
	root := rootlessSeat(t, "seat-a")
	noStateRootSaid.Store(false)
	var logged bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(prev) })

	for range 3 {
		if beatLastDrain(clean, nil, time.Now()) {
			t.Errorf("the beat reports a written stamp with no state directory")
		}
	}

	wantNoStateDir(t, root)
	if n := strings.Count(logged.String(), "\n"); n != 1 || !strings.Contains(logged.String(), root) {
		t.Errorf("three drains logged %d lines, want one that names %s: %q", n, root, logged.String())
	}
}

func TestHandledModeIsRefusedForASeatWithNoStateRoot(t *testing.T) {
	root := rootlessSeat(t, "seat-a")
	t.Setenv("DIRECTOR_HANDLED", "1")

	_, err := handledFromEnv()

	if err == nil || !strings.Contains(err.Error(), "DIRECTOR_STATE") || !strings.Contains(err.Error(), root) {
		t.Errorf("handledFromEnv = %v, want a refusal that names %s and DIRECTOR_STATE", err, root)
	}
	wantNoStateDir(t, root)
}

// The root itself is what a seat does not make, even where its parent is there.
func TestASeatDoesNotMakeStateUnderAnExistingDirectorHome(t *testing.T) {
	root := rootlessSeat(t, "seat-a")
	if err := os.MkdirAll(filepath.Dir(root), 0o700); err != nil {
		t.Fatal(err)
	}

	if beatLastDrain(clean, nil, time.Now()) {
		t.Errorf("the beat reports a written stamp with no state directory")
	}
	t.Setenv("DIRECTOR_HANDLED", "1")
	if _, err := handledFromEnv(); err == nil {
		t.Errorf("handled mode starts with no state directory")
	}

	if _, err := os.Lstat(root); !os.IsNotExist(err) {
		t.Errorf("a seat made %s (stat: %v)", root, err)
	}
}

// A root that goes away after the start is not made again, by the drain or by
// the ledger: the seat's folder is made one level deep and no further.
func TestASeatDoesNotRemakeARootThatWentAway(t *testing.T) {
	root := scratchSeat(t, "seat-a")
	t.Setenv("DIRECTOR_HANDLED", "1")
	h, err := handledFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Dir(root), filepath.Dir(root)+"-moved"); err != nil {
		t.Fatal(err)
	}

	if beatLastDrain(clean, nil, time.Now()) {
		t.Errorf("the beat reports a written stamp with the state directory gone")
	}
	if _, err := h.ledger.record(handledEvent{MessageID: "m1", Tier: "local", Disposition: "answered"}); err == nil {
		t.Errorf("the record reports success with the state directory gone")
	}

	wantNoStateDir(t, root)
}

// The director, and anyone with DIRECTOR_STATE set, still make their state
// directory. A pin: it holds on main too.
func TestTheDirectorAndASetStateDirStillMakeTheirDirectory(t *testing.T) {
	for _, c := range []struct{ key, value string }{
		{"DIRECTOR_GLOBAL_ROLE", "director"},
		{"DIRECTOR_HOOK_SESSION", "1"},
		{"DIRECTOR_LAUNCH_ID", "1700000000-42"},
		{"DIRECTOR_STATE", ""},
	} {
		t.Run(c.key, func(t *testing.T) {
			dir := rootlessSeat(t, "seat-a")
			if c.key == "DIRECTOR_STATE" {
				dir = filepath.Join(t.TempDir(), "a", "b")
				c.value = dir
			}
			t.Setenv(c.key, c.value)
			t.Setenv("DIRECTOR_HANDLED", "1")
			if !beatLastDrain(clean, nil, time.Now()) {
				t.Errorf("no stamp written into a directory that had to be made")
			}
			h, err := handledFromEnv()
			if err != nil {
				t.Fatal(err)
			}
			if _, err := h.ledger.record(handledEvent{MessageID: "m1", Tier: "local", Disposition: "answered"}); err != nil {
				t.Errorf("record: %v", err)
			}
			for _, name := range []string{"last-drain", "drain.log", "handled.jsonl"} {
				if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
					t.Errorf("%s: %v", name, err)
				}
			}
		})
	}
}
