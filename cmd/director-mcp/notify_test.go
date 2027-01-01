package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// The tick's reminder: one INFORM when the overdue set changes, none when it
// does not, and a refused send leaves the old key so the next pass tries again
// (aae-orc-52bji).

// notifySeat sets the environment a marvel scheduled role runs in: a session
// name, a team and a workspace, and no role.
func notifySeat(t *testing.T) (stateDir string) {
	t.Helper()
	for _, k := range []string{"DIRECTOR_AGENT_ID", "DIRECTOR_TEAM", "DIRECTOR_WORKSPACE", "DIRECTOR_ROLE",
		"DIRECTOR_NATS_CREDS", "DIRECTOR_NATS_USER", "DIRECTOR_NATS_PASS", "DIRECTOR_NATS_PASS_FILE",
		"DIRECTOR_GLOBAL_DOMAIN", "DIRECTOR_GLOBAL_ROLE"} {
		t.Setenv(k, "")
	}
	t.Setenv("MARVEL_SESSION", "ops-tick-g1-0")
	t.Setenv("MARVEL_TEAM", "ops")
	t.Setenv("MARVEL_WORKSPACE", "w")
	t.Setenv("MARVEL_BUS_STATE", t.TempDir())
	t.Setenv("DIRECTOR_CLUSTER", "alpha")
	dir := t.TempDir()
	t.Setenv("DIRECTOR_STATE", dir)
	return dir
}

// holder writes a live presence row, so a send to it resolves.
func holder(t *testing.T, ctx context.Context, js jetstream.JetStream, team, id, role string) {
	t.Helper()
	kv, err := js.KeyValue(ctx, "AGENT_STATE")
	if err != nil {
		t.Fatal(err)
	}
	rec, _ := json.Marshal(map[string]any{"agent_id": id, "team": team, "workspace": "w", "role": role,
		"ts": time.Now().UTC().Format(time.RFC3339)})
	if _, err := kv.Put(ctx, "presence."+team+"."+id+".i1", rec); err != nil {
		t.Fatal(err)
	}
}

// inboxBodies is every envelope stored on one inbox subject, oldest first.
func inboxBodies(t *testing.T, ctx context.Context, js jetstream.JetStream, subject string) []Envelope {
	t.Helper()
	stream, err := js.Stream(ctx, "AGENT_INBOX")
	if err != nil {
		t.Fatal(err)
	}
	info, err := stream.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var out []Envelope
	for seq := info.State.FirstSeq; seq <= info.State.LastSeq && seq > 0; seq++ {
		msg, err := stream.GetMsg(ctx, seq)
		if err != nil || msg.Subject != subject {
			continue
		}
		var e Envelope
		if err := json.Unmarshal(msg.Data, &e); err != nil {
			t.Fatal(err)
		}
		out = append(out, e)
	}
	return out
}

// status writes a loop-status.json with the given steps and overdue classes.
func status(t *testing.T, dir string, steps, overdue map[string]any) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{"schema": 1, "ran_at": "2026-11-18T12:00:00Z", "steps": steps, "overdue": overdue})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "loop-status.json")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

var allStepsOK = map[string]any{
	"ask_alarms":        map[string]any{"status": "ok"},
	"reviewed_unmerged": map[string]any{"status": "ok"},
	"open_intakes":      map[string]any{"status": "ok"},
	"unjoined_seats":    map[string]any{"status": "ok"},
}

func intake(ids ...string) []any {
	var out []any
	for _, id := range ids {
		out = append(out, map[string]any{"intake": id, "due_at": "2026-11-17T12:00:00Z", "last_relay": "none"})
	}
	return out
}

func notify(t *testing.T, url, path, to string) (int, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var out, errw bytes.Buffer
	code := runNotifyCmd(ctx, url, cliArgs{mode: "notify", statusPath: path, notifyTo: to}, &out, &errw)
	return code, errw.String()
}

func lastSent(t *testing.T, dir string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "notify-last.json"))
	if err != nil {
		return ""
	}
	return string(b)
}

const supInbox = "agent.w.ops.role.supervisor.inbox"

func TestNotifySendsOnceOnChangedSet(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	url := startScratchServer(t)
	_, js := provision(t, ctx, url)
	holder(t, ctx, js, "ops", "ops-supervisor-g1-0", "supervisor")
	dir := notifySeat(t)

	// The same items a pass later: every time and age has moved, and the
	// ledger words its alarm anew. Nothing in the set changed.
	pass := func(ranAt string, age int, ago string) string {
		b, err := json.Marshal(map[string]any{"schema": 1, "ran_at": ranAt, "steps": allStepsOK, "overdue": map[string]any{
			"intakes": intake("I-1"),
			"requests": []any{map[string]any{"ask": "01OLD", "owner": "agent://ops/b", "age_seconds": age,
				"line": "x", "why": "lead -> builder: x (sent " + ago + " ago, unacked)"}},
			"unjoined_seats": []any{map[string]any{"seat": "w/ops-late-g1-0", "cluster": "alpha", "team": "ops",
				"age_minutes": age / 60, "class": "at the startup prompt"}},
		}})
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, "loop-status.json")
		if err := os.WriteFile(path, b, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	for i, path := range []func() string{
		func() string { return pass("2026-11-18T12:00:00Z", 1200, "20m") },
		func() string { return pass("2026-11-18T12:30:00Z", 3000, "50m") },
	} {
		if code, errs := notify(t, url, path(), "role://ops/supervisor"); code != 0 {
			t.Fatalf("pass %d: exit %d, stderr %q", i+1, code, errs)
		}
	}
	got := inboxBodies(t, ctx, js, supInbox)
	if len(got) != 1 {
		t.Fatalf("two passes over the same items sent %d messages, want 1", len(got))
	}
	if got[0].Performative != "INFORM" || got[0].Sender.AgentID != "ops-tick-g1-0" {
		t.Fatalf("sent %s from %q, want an INFORM from the role's session", got[0].Performative, got[0].Sender.AgentID)
	}

	path := status(t, dir, allStepsOK, map[string]any{
		"intakes": intake("I-1"),
		"requests": []any{map[string]any{"ask": "01ASK", "owner": "agent://ops/b", "age_seconds": 1200,
			"line": "SECRET BODY TEXT", "why": "lead -> builder: SECRET BODY TEXT (sent 20m ago, unacked)"}},
		"reviewed_unmerged": []any{map[string]any{"pr": "o/r#7", "author": "a", "reviewed_at": "2026-11-16T00:00:00Z"}},
		"unjoined_seats": []any{map[string]any{"seat": "w/ops-builder-g1-0", "cluster": "alpha", "team": "ops",
			"age_minutes": 30, "class": "at the startup prompt"}},
	})
	if code, errs := notify(t, url, path, "role://ops/supervisor"); code != 0 {
		t.Fatalf("changed set: exit %d, stderr %q", code, errs)
	}
	got = inboxBodies(t, ctx, js, supInbox)
	if len(got) != 2 {
		t.Fatalf("a changed set left %d messages, want a second one", len(got))
	}
	body := got[1].Content.Data
	if strings.Contains(body, "not fully read") {
		t.Errorf("every step was read, yet the body says otherwise:\n%s", body)
	}
	for _, want := range []string{"I-1", "01ASK", "o/r#7", "w/ops-builder-g1-0",
		"no AGREE or status reply in 15 minutes", "open intake", "reviewed-unmerged", "at the startup prompt"} {
		if !strings.Contains(body, want) {
			t.Errorf("the body lacks %q:\n%s", want, body)
		}
	}
	const first = "Director tick on alpha: pass on to director only what director must act on."
	if got, _, _ := strings.Cut(body, "\n"); got != first {
		t.Errorf("first line %q, want %q", got, first)
	}
	if strings.Contains(body, "SECRET") {
		t.Errorf("the body carries message text:\n%s", body)
	}
}

func TestNotifyRefusedSendKeepsOldKey(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	url := startScratchServer(t)
	_, js := provision(t, ctx, url)
	holder(t, ctx, js, "ops", "ops-supervisor-g1-0", "supervisor")
	dir := notifySeat(t)

	path := status(t, dir, allStepsOK, map[string]any{"intakes": intake("I-1")})
	if code, errs := notify(t, url, path, "role://ops/supervisor"); code != 0 {
		t.Fatalf("first send: exit %d, stderr %q", code, errs)
	}
	before := lastSent(t, dir)
	if before == "" {
		t.Fatal("an accepted send recorded no key")
	}
	path = status(t, dir, allStepsOK, map[string]any{"intakes": intake("I-1", "I-2")})
	code, errs := notify(t, url, path, "agent://ops/nobody")
	if code == 0 || !strings.Contains(errs, "it is refused rather than sent") {
		t.Fatalf("a refused send: exit %d, stderr %q, want a failure in the refusal's words", code, errs)
	}
	if after := lastSent(t, dir); after != before {
		t.Fatalf("a refused send changed the recorded key:\n%s\n%s", before, after)
	}
	if code, errs := notify(t, url, path, "role://ops/supervisor"); code != 0 {
		t.Fatalf("the next pass: exit %d, stderr %q", code, errs)
	}
	if n := len(inboxBodies(t, ctx, js, supInbox)); n != 2 {
		t.Fatalf("after the refusal the next pass left %d messages, want 2", n)
	}
}

func TestNotifyWithNoAddressSendsNothing(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	url := startScratchServer(t)
	_, js := provision(t, ctx, url)
	dir := notifySeat(t)
	path := status(t, dir, allStepsOK, map[string]any{"intakes": intake("I-1")})
	code, errs := notify(t, url, path, "")
	if code == 0 || !strings.Contains(errs, "no address configured") {
		t.Fatalf("exit %d, stderr %q, want a failure saying no address is configured", code, errs)
	}
	if lastSent(t, dir) != "" {
		t.Fatal("nothing was sent, yet a key was recorded")
	}
	if n := len(inboxBodies(t, ctx, js, supInbox)); n != 0 {
		t.Fatalf("%d messages with no address", n)
	}
}

// A step that could not be read takes nothing out of the set, so a gap that
// comes and goes does not send a message each way.
func TestNotifyUnreadClassKeepsItsItems(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	url := startScratchServer(t)
	_, js := provision(t, ctx, url)
	holder(t, ctx, js, "ops", "ops-supervisor-g1-0", "supervisor")
	dir := notifySeat(t)
	full := map[string]any{"intakes": intake("I-1")}
	gap := map[string]any{"open_intakes": map[string]any{"status": "gap", "reason": "unread"}}
	for i, path := range []func() string{
		func() string { return status(t, dir, allStepsOK, full) },
		func() string { return status(t, dir, gap, map[string]any{}) },
		func() string { return status(t, dir, allStepsOK, full) },
	} {
		if code, errs := notify(t, url, path(), "role://ops/supervisor"); code != 0 {
			t.Fatalf("pass %d: exit %d, stderr %q", i+1, code, errs)
		}
	}
	if n := len(inboxBodies(t, ctx, js, supInbox)); n != 1 {
		t.Fatalf("a gap between two equal passes left %d messages, want 1", n)
	}
	// A new item beside a step with a gap: the message says which step.
	withGap := status(t, dir, gap, map[string]any{"reviewed_unmerged": []any{map[string]any{"pr": "o/r#1"}}})
	if code, errs := notify(t, url, withGap, "role://ops/supervisor"); code != 0 {
		t.Fatalf("gap with news: exit %d, stderr %q", code, errs)
	}
	if got := inboxBodies(t, ctx, js, supInbox); len(got) != 2 || !strings.Contains(got[1].Content.Data, "not fully read this pass: open_intakes") {
		t.Fatalf("a message beside a gap should name the step: %d messages", len(got))
	}
	// Read and empty is a change: the items are gone.
	if code, errs := notify(t, url, status(t, dir, allStepsOK, map[string]any{"intakes": []any{}, "reviewed_unmerged": []any{}}), "role://ops/supervisor"); code != 0 {
		t.Fatalf("cleared: exit %d, stderr %q", code, errs)
	}
	got := inboxBodies(t, ctx, js, supInbox)
	if len(got) != 3 || !strings.Contains(got[2].Content.Data, "nothing is overdue") {
		t.Fatalf("a cleared set left %d messages, want a third saying nothing is overdue", len(got))
	}
}

// startTeamUserServer is a broker whose seat user holds only what marvel grants
// a team user (marvel internal/bus/declared.go): its own subtree, the audit
// subject and the JetStream plumbing.
func startTeamUserServer(t *testing.T) (adminURL, teamURL string) {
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
	_ = l.Close()
	dir := t.TempDir()
	body := fmt.Sprintf(`listen: 127.0.0.1:%d
jetstream { store_dir: %q, domain: global }
authorization {
  users = [
    {user: admin, password: admin}
    {user: ops, password: ops, permissions: {
      publish: {allow: ["agent.w.ops.>", "agent.audit", "$JS.API.>", "$JS.ACK.>", "$KV.AGENT_STATE.>", "_INBOX.>"]}
      subscribe: {allow: ["agent.w.ops.>", "agent.w.broadcast", "$KV.AGENT_STATE.>", "_INBOX.>"]}
    }}
  ]
}
`, port, filepath.Join(dir, "js"))
	conf := filepath.Join(dir, "s.conf")
	if err := os.WriteFile(conf, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "-c", conf)
	if err := startNatsProcess(t, cmd); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _, _ = cmd.Process.Wait() })
	adminURL = fmt.Sprintf("nats://admin:admin@127.0.0.1:%d", port)
	teamURL = fmt.Sprintf("nats://ops:ops@127.0.0.1:%d", port)
	for range 50 {
		if nc, err := nats.Connect(adminURL); err == nil {
			nc.Close()
			return adminURL, teamURL
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("scratch nats-server did not come up")
	return "", ""
}

// A tick role declared in a team reaches that team's supervisor under the
// team user's own grant, and another team's address is refused and recorded as
// not sent.
func TestNotifyUnderATeamUsersGrant(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	admin, team := startTeamUserServer(t)
	_, js := provision(t, ctx, admin)
	holder(t, ctx, js, "ops", "ops-supervisor-g1-0", "supervisor")
	holder(t, ctx, js, "other", "other-supervisor-g1-0", "supervisor")
	dir := notifySeat(t)
	path := status(t, dir, allStepsOK, map[string]any{"intakes": intake("I-1")})

	code, errs := notify(t, team, path, "role://other/supervisor")
	if code == 0 || !strings.Contains(strings.ToLower(errs), "permission") {
		t.Fatalf("another team's inbox: exit %d, stderr %q, want the broker's permissions refusal", code, errs)
	}
	if lastSent(t, dir) != "" {
		t.Fatal("a refused send recorded a key")
	}
	if code, errs := notify(t, team, path, "role://ops/supervisor"); code != 0 {
		t.Fatalf("own team's supervisor: exit %d, stderr %q", code, errs)
	}
	if n := len(inboxBodies(t, ctx, js, supInbox)); n != 1 {
		t.Fatalf("own team's supervisor got %d messages, want 1", n)
	}
}

// A global address would leave a lasting consumer on the seat's hub inbox every
// run, sent or refused, so notify refuses it before it connects.
func TestNotifyRefusesAGlobalAddress(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	url := startScratchServer(t)
	nc, js := provision(t, ctx, url)
	gjs, err := jetstream.NewWithDomain(nc, "global")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := gjs.CreateStream(ctx, jetstream.StreamConfig{Name: globalStreamPrefix + "alpha", Subjects: []string{"global.alpha.>"}}); err != nil {
		t.Fatal(err)
	}
	dir := notifySeat(t)
	t.Setenv("DIRECTOR_GLOBAL_DOMAIN", "global")
	t.Setenv("DIRECTOR_GLOBAL_ROLE", "supervisor")
	path := status(t, dir, allStepsOK, map[string]any{"intakes": intake("I-1")})
	consumers := func() (n int) {
		for _, name := range []string{"AGENT_INBOX", globalDirectorStream, globalStreamPrefix + "alpha"} {
			s, err := js.Stream(ctx, name)
			if err != nil {
				t.Fatal(err)
			}
			n += s.CachedInfo().State.Consumers
		}
		return n
	}
	for _, to := range []string{"global://director", "global://alpha/supervisor", "role://director"} {
		code, errs := notify(t, url, path, to)
		if code == 0 || !strings.Contains(errs, "a global address is not accepted") {
			t.Errorf("%s: exit %d, stderr %q, want the global refusal", to, code, errs)
		}
	}
	if n := consumers(); n != 0 {
		t.Errorf("refused global addresses left %d consumers", n)
	}
	// before any connection: nothing listens here
	if _, errs := notify(t, "nats://127.0.0.1:1", path, "global://director"); !strings.Contains(errs, "a global address is not accepted") {
		t.Errorf("with no broker, stderr %q, want the global refusal", errs)
	}
}

// An item that changes class while its step has a gap stands in one class only.
func TestNotifyAnItemChangingClassInAGapStandsOnce(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	url := startScratchServer(t)
	_, js := provision(t, ctx, url)
	holder(t, ctx, js, "ops", "ops-supervisor-g1-0", "supervisor")
	dir := notifySeat(t)
	rows := func(why, class string) map[string]any {
		return map[string]any{
			"requests":       []any{map[string]any{"ask": "01ASK", "why": "a -> b: x (sent 20m ago, " + why + ")"}},
			"unjoined_seats": []any{map[string]any{"seat": "w/ops-b-g1-0", "class": class}},
		}
	}
	gaps := map[string]any{
		"ask_alarms": map[string]any{"status": "gap"}, "unjoined_seats": map[string]any{"status": "gap"},
		"open_intakes": map[string]any{"status": "ok"}, "reviewed_unmerged": map[string]any{"status": "ok"},
	}
	moved := rows("unacked, past sell_by 2026-11-18T11:00:00Z, set by a", "no roster row")
	for i, pass := range []struct{ steps, overdue map[string]any }{
		{allStepsOK, rows("unacked", "at the startup prompt")},
		{gaps, moved},
		{allStepsOK, moved},
	} {
		if code, errs := notify(t, url, status(t, dir, pass.steps, pass.overdue), "role://ops/supervisor"); code != 0 {
			t.Fatalf("pass %d: exit %d, stderr %q", i+1, code, errs)
		}
	}
	got := inboxBodies(t, ctx, js, supInbox)
	if len(got) != 2 {
		t.Fatalf("three passes sent %d messages, want 2", len(got))
	}
	if body := got[1].Content.Data; strings.Contains(body, "(not read this pass)") {
		t.Errorf("an item read this pass is listed as not read:\n%s", body)
	}
}

// One attempt at a time: a second pass waits for the first to record.
func TestNotifyTwoAtOnceSendOnce(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	url := startScratchServer(t)
	_, js := provision(t, ctx, url)
	holder(t, ctx, js, "ops", "ops-supervisor-g1-0", "supervisor")
	dir := notifySeat(t)
	path := status(t, dir, allStepsOK, map[string]any{"intakes": intake("I-1")})

	held, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	prev := notifyBeforeRecord
	t.Cleanup(func() { notifyBeforeRecord = prev })
	notifyBeforeRecord = func() error {
		once.Do(func() { close(held); <-release })
		return nil
	}
	run := func() chan int {
		done := make(chan int, 1)
		go func() {
			var out, errw bytes.Buffer
			done <- runNotifyCmd(ctx, url, cliArgs{mode: "notify", statusPath: path, notifyTo: "role://ops/supervisor"}, &out, &errw)
		}()
		return done
	}
	first := run()
	<-held
	second := run()
	var code2 int
	finished := false
	select {
	case code2 = <-second:
		finished = true
	case <-time.After(3 * time.Second):
	}
	close(release)
	code1 := <-first
	if !finished {
		code2 = <-second
	}
	if code1 != 0 || code2 != 0 {
		t.Fatalf("exits %d and %d", code1, code2)
	}
	if n := len(inboxBodies(t, ctx, js, supInbox)); n != 1 {
		t.Fatalf("two passes at once sent %d messages, want 1", n)
	}
}

// The status file changes while passes wait on the record. Each must send what
// the file holds once it has the lock, not what it held before the wait.
func TestNotifyTwoAtOnceWithDifferentSetsSendsTheNewer(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	url := startScratchServer(t)
	_, js := provision(t, ctx, url)
	holder(t, ctx, js, "ops", "ops-supervisor-g1-0", "supervisor")
	dir := notifySeat(t)
	unlock, err := lockNotify(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	var release sync.Once
	t.Cleanup(func() { release.Do(unlock) })
	run := func(path string) chan int {
		done := make(chan int, 1)
		go func() {
			var out, errw bytes.Buffer
			done <- runNotifyCmd(ctx, url, cliArgs{mode: "notify", statusPath: path, notifyTo: "role://ops/supervisor"}, &out, &errw)
		}()
		return done
	}
	first := run(status(t, dir, allStepsOK, map[string]any{"intakes": intake("I-1")}))
	time.Sleep(time.Second) // let the first pass reach the lock
	second := run(status(t, dir, allStepsOK, map[string]any{"intakes": intake("I-1", "I-2")}))
	time.Sleep(time.Second)
	release.Do(unlock)
	if code1, code2 := <-first, <-second; code1 != 0 || code2 != 0 {
		t.Fatalf("exits %d and %d", code1, code2)
	}
	got := inboxBodies(t, ctx, js, supInbox)
	if len(got) != 1 {
		t.Fatalf("two waiting passes sent %d messages, want 1 with the newer set", len(got))
	}
	if !strings.Contains(got[0].Content.Data, "I-2") {
		t.Errorf("the message lacks the newer item:\n%s", got[0].Content.Data)
	}
}

// The promise is at least once: a pass stopped between its send and its record
// sends again.
func TestNotifyStoppedBeforeTheRecordSendsAgain(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	url := startScratchServer(t)
	_, js := provision(t, ctx, url)
	holder(t, ctx, js, "ops", "ops-supervisor-g1-0", "supervisor")
	dir := notifySeat(t)
	path := status(t, dir, allStepsOK, map[string]any{"intakes": intake("I-1")})
	prev := notifyBeforeRecord
	t.Cleanup(func() { notifyBeforeRecord = prev })
	notifyBeforeRecord = func() error { return errors.New("stopped") }
	if code, _ := notify(t, url, path, "role://ops/supervisor"); code == 0 {
		t.Fatal("a stopped pass exited 0")
	}
	notifyBeforeRecord = prev
	if code, errs := notify(t, url, path, "role://ops/supervisor"); code != 0 {
		t.Fatalf("next pass: exit %d, stderr %q", code, errs)
	}
	if n := len(inboxBodies(t, ctx, js, supInbox)); n != 2 {
		t.Fatalf("sent %d messages, want 2", n)
	}
}

// A step switched off keeps nothing in the set.
func TestNotifyASkippedStepDropsItsItems(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	url := startScratchServer(t)
	_, js := provision(t, ctx, url)
	holder(t, ctx, js, "ops", "ops-supervisor-g1-0", "supervisor")
	dir := notifySeat(t)
	off := map[string]any{"open_intakes": map[string]any{"status": "skipped", "reason": "off"}}
	for i, path := range []func() string{
		func() string { return status(t, dir, allStepsOK, map[string]any{"intakes": intake("I-1")}) },
		func() string { return status(t, dir, off, map[string]any{}) },
	} {
		if code, errs := notify(t, url, path(), "role://ops/supervisor"); code != 0 {
			t.Fatalf("pass %d: exit %d, stderr %q", i+1, code, errs)
		}
	}
	got := inboxBodies(t, ctx, js, supInbox)
	if len(got) != 2 || strings.Contains(got[1].Content.Data, "I-1") {
		t.Fatalf("a switched-off step should drop its ids: %d messages", len(got))
	}
}

// A record that does not parse is said on the exit, which the tick shows, and
// the current set is sent anew, an empty one too.
func TestNotifyAnUnreadableRecordIsReported(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	url := startScratchServer(t)
	_, js := provision(t, ctx, url)
	holder(t, ctx, js, "ops", "ops-supervisor-g1-0", "supervisor")
	dir := notifySeat(t)
	if err := os.WriteFile(filepath.Join(dir, "notify-last.json"), []byte("{torn"), 0o600); err != nil {
		t.Fatal(err)
	}
	path := status(t, dir, allStepsOK, map[string]any{"intakes": []any{}})
	code, errs := notify(t, url, path, "role://ops/supervisor")
	if code == 0 || !strings.Contains(errs, "cannot be read") {
		t.Fatalf("exit %d, stderr %q, want a failure naming the record", code, errs)
	}
	if code, errs := notify(t, url, path, "role://ops/supervisor"); code != 0 {
		t.Fatalf("next pass: exit %d, stderr %q", code, errs)
	}
	if n := len(inboxBodies(t, ctx, js, supInbox)); n != 1 {
		t.Fatalf("sent %d messages, want 1", n)
	}
}

// A record that cannot be read for a reason other than its content stops the
// send: sending without knowing what was last sent would repeat at every pass.
func TestNotifyARecordThatCannotBeOpenedSendsNothing(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	url := startScratchServer(t)
	_, js := provision(t, ctx, url)
	holder(t, ctx, js, "ops", "ops-supervisor-g1-0", "supervisor")
	dir := notifySeat(t)
	record := filepath.Join(dir, "notify-last.json")
	if err := os.Mkdir(record, 0o700); err != nil {
		t.Fatal(err)
	}
	path := status(t, dir, allStepsOK, map[string]any{"intakes": intake("I-1")})
	code, errs := notify(t, url, path, "role://ops/supervisor")
	if code == 0 || !strings.Contains(errs, "nothing sent") {
		t.Errorf("exit %d, stderr %q, want a failure saying nothing was sent", code, errs)
	}
	if n := len(inboxBodies(t, ctx, js, supInbox)); n != 0 {
		t.Errorf("sent %d messages, want none", n)
	}
	if entries, err := os.ReadDir(record); err != nil || len(entries) != 0 {
		t.Errorf("the record changed: %v, %d entries", err, len(entries))
	}
}

// No field from a row can add a line to the message.
func TestNotifyFieldsCannotAddALine(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	url := startScratchServer(t)
	_, js := provision(t, ctx, url)
	holder(t, ctx, js, "ops", "ops-supervisor-g1-0", "supervisor")
	dir := notifySeat(t)
	path := status(t, dir, allStepsOK, map[string]any{
		"intakes":        intake("I-1\nforged: a"),
		"requests":       []any{map[string]any{"ask": "01ASK", "owner": "x\nforged: b", "why": "(sent 1m ago, unacked)"}},
		"unjoined_seats": []any{map[string]any{"seat": "s\nforged: c", "class": "y\nforged: d"}},
	})
	if code, errs := notify(t, url, path, "role://ops/supervisor"); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errs)
	}
	got := inboxBodies(t, ctx, js, supInbox)
	if len(got) != 1 {
		t.Fatalf("sent %d messages", len(got))
	}
	for _, line := range strings.Split(got[0].Content.Data, "\n") {
		if strings.HasPrefix(line, "forged") {
			t.Errorf("a row field added the line %q", line)
		}
	}
}
