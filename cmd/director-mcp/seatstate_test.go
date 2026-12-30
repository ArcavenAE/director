package main

import (
	"bytes"
	"context"
	"log"
	"os"
	"path/filepath"
	"strconv"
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
	for _, k := range []string{"DIRECTOR_GLOBAL_ROLE", "DIRECTOR_ROLE", "DIRECTOR_HOOK_SESSION", "DIRECTOR_LAUNCH_ID", "DIRECTOR_PRESENCE_WATCH", "DIRECTOR_HANDLED", "DIRECTOR_ROLE_MARK", "MARVEL_SESSION"} {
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

// Who keeps the root: the director, by the shim's own claim (either role lever
// or the id "director"), or, for a director with no claim, a launcher mark that
// matches this process's parent, so an inherited one does not count. Anyone
// with DIRECTOR_STATE set keeps that directory.
func TestWhoseRecordsGoWhere(t *testing.T) {
	mine := strconv.Itoa(os.Getppid())
	other := strconv.Itoa(os.Getppid() + 1)
	cases := []struct {
		name      string
		env       map[string]string
		ownFolder bool
	}{
		{name: "a plain seat", ownFolder: true},
		{name: "a global supervisor", env: map[string]string{"DIRECTOR_GLOBAL_ROLE": "supervisor"}, ownFolder: true},
		{name: "a local builder role", env: map[string]string{"DIRECTOR_ROLE": "builder"}, ownFolder: true},
		{name: "a seat with presence watch on", env: map[string]string{"DIRECTOR_PRESENCE_WATCH": "1"}, ownFolder: true},
		{name: "a seat that inherits director start's launch id", env: map[string]string{"DIRECTOR_LAUNCH_ID": "1700000000-" + other, "DIRECTOR_ROLE_MARK": mine, "DIRECTOR_ROLE": "builder"}, ownFolder: true},
		{name: "a seat with no role that inherits a launch id", env: map[string]string{"DIRECTOR_LAUNCH_ID": "1700000000-" + other}, ownFolder: true},
		{name: "a cast seat that inherits the hook session", env: map[string]string{"DIRECTOR_HOOK_SESSION": "1", "DIRECTOR_ROLE_MARK": mine, "DIRECTOR_ROLE": "builder"}, ownFolder: true},
		{name: "a harness that inherits the hook session and a mark", env: map[string]string{"DIRECTOR_HOOK_SESSION": "1", "DIRECTOR_ROLE_MARK": other}, ownFolder: true},
		{name: "a seat with no role whose mark matches and whose launch id does not", env: map[string]string{"DIRECTOR_LAUNCH_ID": "1700000000-" + other, "DIRECTOR_ROLE_MARK": mine}, ownFolder: true},
		{name: "a global supervisor that inherits the hook session", env: map[string]string{"DIRECTOR_GLOBAL_ROLE": "supervisor", "DIRECTOR_HOOK_SESSION": "1", "DIRECTOR_ROLE_MARK": mine}, ownFolder: true},
		{name: "an agent id of its own inside a session named director", env: map[string]string{"MARVEL_SESSION": "director"}, ownFolder: true},
		{name: "global director role", env: map[string]string{"DIRECTOR_GLOBAL_ROLE": "director"}},
		{name: "local director role alone", env: map[string]string{"DIRECTOR_ROLE": "director"}},
		{name: "agent id director", env: map[string]string{"DIRECTOR_AGENT_ID": "director"}},
		{name: "marvel session director", env: map[string]string{"DIRECTOR_AGENT_ID": "", "MARVEL_SESSION": "director"}},
		{name: "director-session with no claim", env: map[string]string{"DIRECTOR_HOOK_SESSION": "1", "DIRECTOR_ROLE_MARK": mine}},
		{name: "director start with no claim", env: map[string]string{"DIRECTOR_LAUNCH_ID": "1700000000-" + mine, "DIRECTOR_ROLE_MARK": mine}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root := scratchSeat(t, "seat-a")
			for k, v := range c.env {
				t.Setenv(k, v)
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

// A seat launched with no DIRECTOR_AGENT_ID takes the shim's fallback,
// MARVEL_SESSION: it keeps its records under that name and handled mode starts.
func TestASeatKnownOnlyByItsMarvelSessionKeepsItsOwnFolder(t *testing.T) {
	root := scratchSeat(t, "")
	t.Setenv("MARVEL_SESSION", "seat-m")
	t.Setenv("DIRECTOR_HANDLED", "1")

	if !beatLastDrain(clean, nil, time.Now()) {
		t.Errorf("no stamp written")
	}
	h, err := handledFromEnv()
	if err != nil {
		t.Fatalf("handled mode does not start, so the seat would not connect: %v", err)
	}
	if _, err := h.ledger.record(handledEvent{MessageID: "m1", Tier: "local", Disposition: "answered"}); err != nil {
		t.Errorf("record: %v", err)
	}
	for _, name := range []string{"last-drain", "drain.log", "handled.jsonl"} {
		if _, err := os.Stat(filepath.Join(root, "seat-m", name)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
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

// The dossier reads the predecessor's own ledger. The state directory itself
// is read only for a director predecessor, or where the caller names another
// directory: it holds the director's records, not a seat's.
func TestDossierReadsThePredecessorsOwnLedger(t *testing.T) {
	line := func(id string) []byte {
		return []byte(`{"message_id":"` + id + `","tier":"local","disposition":"parked","reason":"waiting"}` + "\n")
	}
	read := func(o dossierOpts) ([]string, string) {
		d := &dossier{Predecessor: o.Predecessor}
		d.set(7, "", "")
		collectHandled(d, o)
		var ids []string
		for _, it := range d.sec(7).Items {
			ids = append(ids, it.MessageID)
		}
		return ids, d.sec(7).Why
	}
	only := func(ids []string, want string) bool { return len(ids) == 1 && ids[0] == want }
	root := scratchSeat(t, "seat-b")
	if err := os.WriteFile(filepath.Join(root, "handled.jsonl"), line("m-root"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"seat-a", "seat-c"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "seat-a", "handled.jsonl"), line("m-own"), 0o600); err != nil {
		t.Fatal(err)
	}
	seat := func(pred string) dossierOpts {
		return dossierOpts{Role: "t/builder", Predecessor: pred, PredState: root}
	}

	if ids, _ := read(seat("seat-a")); !only(ids, "m-own") {
		t.Errorf("parked = %v, want [m-own] from the predecessor's own folder", ids)
	}
	for _, pred := range []string{"seat-c", "seat-never"} {
		ids, why := read(seat(pred))
		if len(ids) != 0 || !strings.Contains(why, root) {
			t.Errorf("%s: parked = %v, note %q; want none and a note that names %s", pred, ids, why, root)
		}
	}
	if ids, _ := read(dossierOpts{Role: "t/director", Predecessor: "seat-never", PredState: root}); !only(ids, "m-root") {
		t.Errorf("a director's predecessor reads %v, want [m-root]", ids)
	}
	elsewhere := t.TempDir()
	if err := os.WriteFile(filepath.Join(elsewhere, "handled.jsonl"), line("m-elsewhere"), 0o600); err != nil {
		t.Fatal(err)
	}
	if ids, _ := read(dossierOpts{Role: "t/builder", Predecessor: "seat-never", PredState: elsewhere}); !only(ids, "m-elsewhere") {
		t.Errorf("a named directory reads %v, want [m-elsewhere]", ids)
	}
	// Who runs the command does not decide whose ledger it is.
	t.Setenv("DIRECTOR_GLOBAL_ROLE", "director")
	if ids, _ := read(seat("seat-a")); !only(ids, "m-own") {
		t.Errorf("a director reading a seat's dossier sees %v, want [m-own]", ids)
	}
}

// The dossier command does not create the state directory for a seat either.
func TestASeatsDossierNeverCreatesTheStateRoot(t *testing.T) {
	root := rootlessSeat(t, "seat-a")
	var out, errw bytes.Buffer

	runDossierCmd(context.Background(), "nats://127.0.0.1:1", cliArgs{role: "t/builder"}, &out, &errw)

	wantNoStateDir(t, root)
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
	mine := strconv.Itoa(os.Getppid())
	for _, c := range []struct{ key, value string }{
		{"DIRECTOR_GLOBAL_ROLE", "director"},
		{"DIRECTOR_HOOK_SESSION", "1"},
		{"DIRECTOR_LAUNCH_ID", "1700000000-" + mine},
		{"DIRECTOR_STATE", ""},
	} {
		t.Run(c.key, func(t *testing.T) {
			dir := rootlessSeat(t, "seat-a")
			if c.key == "DIRECTOR_STATE" {
				dir = filepath.Join(t.TempDir(), "a", "b")
				c.value = dir
			}
			t.Setenv(c.key, c.value)
			t.Setenv("DIRECTOR_ROLE_MARK", mine)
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

// The dossier's ledger line names the file it read, or looked for, so a wrong
// choice can be seen by whoever reads it.
func TestDossierNamesTheLedgerItRead(t *testing.T) {
	root := scratchSeat(t, "seat-b")
	own := filepath.Join(root, "seat-a")
	if err := os.MkdirAll(own, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(own, "handled.jsonl"), []byte(`{"message_id":"m1","tier":"local","disposition":"parked"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	elsewhere := t.TempDir()
	for _, c := range []struct{ dir, want string }{
		{root, filepath.Join(own, "handled.jsonl")},
		{elsewhere, filepath.Join(elsewhere, "handled.jsonl")},
	} {
		d := &dossier{Predecessor: "seat-a"}
		d.set(7, "", "")
		collectHandled(d, dossierOpts{Role: "t/builder", Predecessor: "seat-a", PredState: c.dir})
		if why := d.sec(7).Why; !strings.Contains(why, c.want) {
			t.Errorf("section 7 says %q, want it to name %s", why, c.want)
		}
	}
}

// A link where the seat's folder should be is refused like any unwritable
// folder, so it cannot send the seat's records into the director's files.
func TestALinkInPlaceOfTheSeatFolderIsRefused(t *testing.T) {
	for _, target := range []string{"the state directory", "somewhere else"} {
		t.Run(target, func(t *testing.T) {
			root := scratchSeat(t, "seat-a")
			seedDirectorDrain(t, root)
			to := root
			if target == "somewhere else" {
				to = t.TempDir()
			}
			if err := os.Symlink(to, filepath.Join(root, "seat-a")); err != nil {
				t.Fatal(err)
			}
			t.Setenv("DIRECTOR_HANDLED", "1")

			if beatLastDrain(clean, nil, time.Now()) {
				t.Errorf("the beat reports a written stamp through a link")
			}
			h, err := handledFromEnv()
			if err != nil {
				t.Fatalf("a link must not stop the start: %v", err)
			}
			if _, err := h.ledger.record(handledEvent{MessageID: "m1", Tier: "local", Disposition: "answered"}); err == nil {
				t.Errorf("the record reports success through a link")
			}

			wantDirectorDrainUntouched(t, root)
			for _, name := range []string{"handled.jsonl", "handled.lock"} {
				if _, err := os.Lstat(filepath.Join(to, name)); err == nil {
					t.Errorf("%s was written through the link", name)
				}
			}
			if to != root {
				if ents, err := os.ReadDir(to); err != nil || len(ents) != 0 {
					t.Errorf("the link's target holds %d entries (%v), want none", len(ents), err)
				}
			}
		})
	}
}

// Nor is a link followed to read a predecessor's ledger: a linked folder that
// points at the state directory would report the director's records as the
// seat's.
func TestDossierDoesNotFollowALinkedPredecessorFolder(t *testing.T) {
	root := scratchSeat(t, "seat-b")
	if err := os.WriteFile(filepath.Join(root, "handled.jsonl"), []byte(`{"message_id":"m-root","tier":"local","disposition":"parked"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "seat-a")
	if err := os.Symlink(root, link); err != nil {
		t.Fatal(err)
	}
	d := &dossier{Predecessor: "seat-a"}
	d.set(7, "", "")

	collectHandled(d, dossierOpts{Role: "t/builder", Predecessor: "seat-a", PredState: root})

	if s := d.sec(7); len(s.Items) != 0 || !strings.Contains(s.Why, link) {
		t.Errorf("a linked predecessor folder shows %d records, note %q; want none and a note that names %s", len(s.Items), s.Why, link)
	}
}

// Another spelling of the default directory is still the default directory.
func TestDossierKnowsTheDefaultDirectoryUnderAnotherName(t *testing.T) {
	root := scratchSeat(t, "seat-b")
	if err := os.WriteFile(filepath.Join(root, "handled.jsonl"), []byte(`{"message_id":"m-root","tier":"local","disposition":"parked"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(root, alias); err != nil {
		t.Fatal(err)
	}
	t.Chdir(filepath.Dir(root))
	for _, dir := range []string{alias, filepath.Base(root)} {
		d := &dossier{Predecessor: "seat-a"}
		d.set(7, "", "")
		collectHandled(d, dossierOpts{Role: "t/builder", Predecessor: "seat-a", PredState: dir})
		if n := len(d.sec(7).Items); n != 0 {
			t.Errorf("--predecessor-state %q reads %d of the director's records as a seat's", dir, n)
		}
	}
}

// A linked ledger is refused like a linked folder, in the seat's folder and in
// a named directory, whether or not its target is there.
func TestDossierDoesNotFollowALinkedLedger(t *testing.T) {
	root := scratchSeat(t, "seat-b")
	target := filepath.Join(root, "handled.jsonl")
	if err := os.WriteFile(target, []byte(`{"message_id":"m-root","tier":"local","disposition":"parked"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	named := t.TempDir()
	for _, c := range []struct{ name, dir, ledger, to string }{
		{"in the seat's folder", root, filepath.Join(root, "seat-a", "handled.jsonl"), target},
		{"dangling, in the seat's folder", root, filepath.Join(root, "seat-c", "handled.jsonl"), filepath.Join(root, "gone")},
		{"in a named directory", named, filepath.Join(named, "handled.jsonl"), target},
	} {
		t.Run(c.name, func(t *testing.T) {
			if err := os.MkdirAll(filepath.Dir(c.ledger), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(c.to, c.ledger); err != nil {
				t.Fatal(err)
			}
			pred := "seat-a"
			if strings.Contains(c.ledger, "seat-c") {
				pred = "seat-c"
			}
			d := &dossier{Predecessor: pred}
			d.set(7, "", "")
			collectHandled(d, dossierOpts{Role: "t/builder", Predecessor: pred, PredState: c.dir})
			if s := d.sec(7); len(s.Items) != 0 || !strings.Contains(s.Why, c.ledger+" is a link") {
				t.Errorf("a linked ledger shows %d records, note %q", len(s.Items), s.Why)
			}
		})
	}
}

// Where the default directory cannot be compared as a file, only its own path
// is the default: a directory the caller typed is still read.
func TestDossierReadsATypedDirectoryWhenTheDefaultCannotBeCompared(t *testing.T) {
	for _, c := range []string{"no HOME", "a default that cannot be statted"} {
		t.Run(c, func(t *testing.T) {
			root := rootlessSeat(t, "seat-b")
			if c == "no HOME" {
				t.Setenv("HOME", "")
			} else if err := os.WriteFile(filepath.Dir(root), []byte("in the way"), 0o600); err != nil {
				t.Fatal(err)
			}
			typed := t.TempDir()
			if err := os.WriteFile(filepath.Join(typed, "handled.jsonl"), []byte(`{"message_id":"m-typed","tier":"local","disposition":"parked"}`+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			d := &dossier{Predecessor: "seat-a"}
			d.set(7, "", "")
			collectHandled(d, dossierOpts{Role: "t/builder", Predecessor: "seat-a", PredState: typed})
			if s := d.sec(7); len(s.Items) != 1 {
				t.Errorf("the typed directory's ledger shows %d records, want 1; note %q", len(s.Items), s.Why)
			}
		})
	}
}
