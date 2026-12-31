package main

import (
	"bytes"
	crand "crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"
)

var qBase = time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)

func qAt(sec int) string { return qBase.Add(time.Duration(sec) * time.Second).Format(time.RFC3339Nano) }

func qID(sec int) string {
	return ulid.MustNew(ulid.Timestamp(qBase.Add(time.Duration(sec)*time.Second)), crand.Reader).String()
}

func qLines(evs ...qEvent) []byte {
	var b bytes.Buffer
	for _, e := range evs {
		e.Schema = 1
		line, _ := json.Marshal(e)
		b.Write(append(line, '\n'))
	}
	return b.Bytes()
}

func qState(f *qFold, id string) string {
	r := f.row(id)
	if r == nil {
		return "none"
	}
	return r.State + "/" + r.As
}

func testQStore(t *testing.T) *qStore {
	t.Helper()
	return newQStore(t.TempDir(), qWriter{Agent: "seat-a", Instance: "inst-1", Cluster: "c1"})
}

func qRead(t *testing.T, s *qStore) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(s.dir, questionsFile))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return string(b)
}

func qCounter(t *testing.T, s *qStore) string {
	t.Helper()
	b, _ := os.ReadFile(filepath.Join(s.dir, questionsCounter))
	return strings.TrimSpace(string(b))
}

func mustRecord(t *testing.T, s *qStore, text string) string {
	t.Helper()
	r, err := s.record(recordInput{Text: text})
	if err != nil {
		t.Fatalf("record %q: %v", text, err)
	}
	return r.Q
}

func TestQuestionsSwitchOff(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("DIRECTOR_STATE", dir)
	t.Setenv("DIRECTOR_AGENT_ID", "seat-a")
	names := func() []string {
		var out []string
		for _, d := range newPendingServer(nil, t.Logf, false, false, false, nil).tools {
			out = append(out, d.Name)
		}
		return out
	}
	t.Setenv("DIRECTOR_QUESTIONS", "")
	if n := names(); slices.Contains(n, "record_question") || slices.Contains(n, "close_question") {
		t.Errorf("switch unset: question tools offered: %v", n)
	}
	s := newPendingServer(nil, t.Logf, false, false, false, nil)
	s.attach(&Bus{self: Sender{AgentID: "seat-a"}, instance: "inst-1"})
	if _, err := s.dispatch2(t.Context(), "record_question", json.RawMessage(`{"text":"x"}`)); err == nil || !strings.Contains(err.Error(), "unknown tool") {
		t.Errorf("switch unset: record_question answered %v, want unknown tool", err)
	}
	var out, errb bytes.Buffer
	if code := runQuestionsCmd([]string{"record", "--text", "x"}, &out, &errb); code == 0 || !strings.Contains(errb.String(), "DIRECTOR_QUESTIONS") {
		t.Errorf("switch unset: subcommand code %d, stderr %q", code, errb.String())
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 0 {
		t.Errorf("switch unset: the state directory holds %v", ents)
	}

	t.Setenv("DIRECTOR_QUESTIONS", "1")
	if n := names(); !slices.Contains(n, "record_question") || !slices.Contains(n, "close_question") {
		t.Errorf("switch set: question tools missing: %v", n)
	}
	s = newPendingServer(nil, t.Logf, false, false, false, nil)
	s.attach(&Bus{self: Sender{AgentID: "seat-a"}, instance: "inst-1"})
	res, err := s.dispatch2(t.Context(), "record_question", json.RawMessage(`{"text":"which one?"}`))
	if r, _ := res.(qResult); err != nil || r.Q != "Q-1" || r.Op == "" {
		t.Fatalf("record_question = %+v, %v", res, err)
	}
	if _, err := s.dispatch2(t.Context(), "close_question", json.RawMessage(`{"q":"Q-1","as":"answered","reason":"the first"}`)); err != nil {
		t.Fatalf("close_question: %v", err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, questionsFile))
	if !strings.Contains(string(b), `"by":{"agent_id":"seat-a","instance":"inst-1","cluster":`) || !strings.HasPrefix(string(b), `{"schema":1,`) {
		t.Errorf("rows lack their writer or schema: %s", b)
	}
	out.Reset()
	if code := runQuestionsCmd([]string{"list", "--json"}, &out, &errb); code != 0 || !strings.Contains(out.String(), `"waiting_on_operator"`) {
		t.Errorf("list: code %d out %q err %q", code, out.String(), errb.String())
	}
}

func TestQuestionsEveryOrder(t *testing.T) {
	asker := &qSender{AgentID: "w1", Workspace: "ws"}
	all := []qEvent{
		{Event: "open", Key: "m1", Sender: asker, Kind: "question", Text: "t", ReadAt: qAt(1)},
		{Event: "ack", Key: "m1", ReplyID: qID(2)},
		{Event: "reply", Key: "m1", ReplyID: qID(3), Performative: "INFORM"},
		{Event: "reply", Key: "m1", ReplyID: qID(8), Performative: "QUERY"},
		{Event: "close", Key: "m1", Op: "c1", Decision: 1, As: "answered", Reason: "r", At: qAt(4)},
		{Event: "reopen", Key: "m1", Op: "o2", Decision: 2, Reason: "again", At: qAt(5)},
	}
	var perm func(a []qEvent, k int, visit func([]qEvent))
	perm = func(a []qEvent, k int, visit func([]qEvent)) {
		if k == len(a) {
			visit(a)
			return
		}
		for i := k; i < len(a); i++ {
			a[k], a[i] = a[i], a[k]
			perm(a, k+1, visit)
			a[k], a[i] = a[i], a[k]
		}
	}
	seen := map[string]bool{}
	for mask := 1; mask < 1<<len(all); mask++ {
		var sub []qEvent
		for i, e := range all {
			if mask&(1<<i) != 0 {
				sub = append(sub, e)
			}
		}
		want := qState(foldQuestions(qLines(sub...)), "m1")
		seen[want] = true
		perm(slices.Clone(sub), 0, func(p []qEvent) {
			if got := qState(foldQuestions(qLines(p...)), "m1"); got != want {
				t.Fatalf("subset %06b: order changes the state: %s and %s", mask, want, got)
			}
		})
	}
	for _, s := range []string{"none", "closed/answered", "answered/", "asked_back/", "acknowledged/", "open/"} {
		if !seen[s] {
			t.Errorf("state %q never reached: %v", s, seen)
		}
	}
	cancel := qEvent{Event: "cancel", Key: "m1", CancelID: "x1", Sender: asker, ReadAt: qAt(6)}
	for name, c := range map[string]struct {
		evs  []qEvent
		want string
	}{
		"1 unmatched":               {[]qEvent{all[2]}, "none"},
		"2 current close":           {[]qEvent{all[0], all[4], cancel}, "closed/answered"},
		"3 cancel by the asker":     {[]qEvent{all[0], cancel, all[2]}, "withdrawn/"},
		"cancel by another seat":    {[]qEvent{all[0], {Event: "cancel", Key: "m1", CancelID: "x2", Sender: &qSender{AgentID: "w2", Workspace: "ws"}, ReadAt: qAt(6)}}, "open/"},
		"4 reply beats query":       {[]qEvent{all[0], all[2], all[3]}, "answered/"},
		"5 query":                   {[]qEvent{all[0], all[3], all[1]}, "asked_back/"},
		"6 ack":                     {[]qEvent{all[0], all[1]}, "acknowledged/"},
		"7 open":                    {[]qEvent{all[0]}, "open/"},
		"old reply after reopen":    {[]qEvent{all[0], all[4], all[5], all[2], all[1]}, "open/"},
		"held reply released late":  {[]qEvent{all[0], all[4], all[5], {Event: "reply", Key: "m1", ReplyID: qID(4), Performative: "INFORM", At: qAt(9)}}, "open/"},
		"new reply after reopen":    {[]qEvent{all[0], all[4], all[5], {Event: "reply", Key: "m1", ReplyID: qID(7), Performative: "INFORM"}}, "answered/"},
		"old cancel after reopen":   {[]qEvent{all[0], all[5], {Event: "cancel", Key: "m1", CancelID: "x3", Sender: asker, ReadAt: qAt(2)}}, "open/"},
		"close before open holds":   {[]qEvent{all[4], all[0]}, "closed/answered"},
		"repeated events":           {[]qEvent{all[0], all[4], all[5], all[4], all[0], all[5]}, "open/"},
		"unknown event is harmless": {[]qEvent{all[0], {Event: "later_kind", Key: "m1"}}, "open/"},
	} {
		if got := qState(foldQuestions(qLines(c.evs...)), "m1"); got != c.want {
			t.Errorf("%s: state %s, want %s", name, got, c.want)
		}
	}
}

func TestQuestionsUnknownKept(t *testing.T) {
	in := `{"schema":2,"event":"record","op":"o1","q":"Q-4","text":"t","colour":"blue","parts":"many"}
{"schema":2,"event":"later_kind","q":"Q-4","x":1}
{"schema":1,"event":"later_kind"}
not json
`
	f := foldQuestions([]byte(in))
	r := f.row("Q-4")
	if r == nil || r.Text != "t" {
		t.Fatalf("a row with unknown fields was not read: %+v", r)
	}
	// the field is kept and its row counted, beside the two unknown events
	if string(r.Extra["colour"]) != `"blue"` || f.UnknownRows != 3 || f.Unreadable != 1 {
		t.Errorf("extra %s, unknown rows %d, unreadable %d", r.Extra, f.UnknownRows, f.Unreadable)
	}
}

func TestQuestionsNotConfirmed(t *testing.T) {
	t.Run("lock held elsewhere", func(t *testing.T) {
		s := testQStore(t)
		s.lockWait = 100 * time.Millisecond
		lf, err := os.OpenFile(filepath.Join(s.dir, questionsLock), os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		defer lf.Close()
		if err := syscall.Flock(int(lf.Fd()), syscall.LOCK_EX); err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		_, err = s.record(recordInput{Op: "op-lock", Text: "t"})
		if err == nil || !strings.Contains(err.Error(), "not confirmed") || !strings.Contains(err.Error(), "op-lock") {
			t.Errorf("err = %v, want not confirmed with the op", err)
		}
		if d := time.Since(start); d > time.Second {
			t.Errorf("took %s", d)
		}
		if qRead(t, s) != "" || qCounter(t, s) != "" {
			t.Errorf("a refused attempt wrote: %q %q", qRead(t, s), qCounter(t, s))
		}
	})
	t.Run("fsync held", func(t *testing.T) {
		s := testQStore(t)
		s.lockWait, s.writeWait = 100*time.Millisecond, 100*time.Millisecond
		release := make(chan struct{})
		var once sync.Once
		s.syncFile = func(f *os.File) error {
			if filepath.Base(f.Name()) == questionsFile {
				once.Do(func() { <-release })
			}
			return f.Sync()
		}
		for i, want := range []string{"the held attempt", "a retry while it holds the lock"} {
			if _, err := s.record(recordInput{Op: "op-held", Text: "t"}); err == nil || !strings.Contains(err.Error(), "not confirmed") || !strings.Contains(err.Error(), "op-held") {
				t.Errorf("attempt %d, %s: err = %v", i, want, err)
			}
		}
		close(release)
		s.lockWait, s.writeWait = 5*time.Second, 5*time.Second
		r, err := s.record(recordInput{Op: "op-held", Text: "t"})
		if err != nil || r.Q != "Q-1" || strings.Count(qRead(t, s), `"op":"op-held"`) != 1 {
			t.Errorf("retry = %+v, %v; file %q", r, err, qRead(t, s))
		}
	})
	t.Run("fsync fails", func(t *testing.T) {
		s := testQStore(t)
		good := s.syncFile
		s.syncFile = func(f *os.File) error {
			if filepath.Base(f.Name()) == questionsFile {
				return errors.New("disk")
			}
			return good(f)
		}
		if _, err := s.record(recordInput{Op: "op-f", Text: "t"}); err == nil || !strings.Contains(err.Error(), "not confirmed") {
			t.Errorf("err = %v", err)
		}
		if _, err := s.record(recordInput{Op: "op-f", Text: "t"}); err == nil {
			t.Error("a retry was called recorded without a sync")
		}
		s.syncFile = good
		r, err := s.record(recordInput{Op: "op-f", Text: "t"})
		if err != nil || r.Q != "Q-1" || strings.Count(qRead(t, s), "\n") != 1 {
			t.Errorf("retry = %+v, %v; file %q", r, err, qRead(t, s))
		}
		if _, err := s.record(recordInput{Op: "op-f", Text: "another"}); err == nil {
			t.Error("the same op with other text was accepted")
		}
	})
}

func TestQuestionsConcurrentIDs(t *testing.T) {
	s := testQStore(t)
	s.lockWait, s.writeWait = 20*time.Second, 20*time.Second
	var wg sync.WaitGroup
	ids := make(chan string, 20)
	for i := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := s.record(recordInput{Text: fmt.Sprint("t", i)})
			if err != nil {
				t.Error(err)
			}
			ids <- r.Q
		}()
	}
	wg.Wait()
	close(ids)
	got := map[string]bool{}
	for id := range ids {
		got[id] = true
	}
	if len(got) != 20 {
		t.Errorf("%d different ids, want 20", len(got))
	}
	if q := mustRecord(t, newQStore(s.dir, s.by), "after a restart"); q != "Q-21" {
		t.Errorf("after a restart %s, want Q-21", q)
	}
}

func TestQuestionsCounterTable(t *testing.T) {
	// two recorded rows, then the counter is set to each case
	for _, c := range []struct {
		name, counter, want string
	}{
		{"equal", "2", "Q-3"},
		{"ahead by one", "3", "Q-4"},
		{"ahead by more", "4", ""},
		{"behind", "1", ""},
		{"malformed", "two", ""},
		{"missing", "-", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := testQStore(t)
			mustRecord(t, s, "a")
			mustRecord(t, s, "b")
			p := filepath.Join(s.dir, questionsCounter)
			val := c.counter
			if val == "-" {
				// an empty counter reads as missing without deleting it
				val = ""
			}
			if err := os.WriteFile(p, []byte(val), 0o600); err != nil {
				t.Fatal(err)
			}
			r, err := s.record(recordInput{Text: "c"})
			if c.want != "" {
				if err != nil || r.Q != c.want {
					t.Fatalf("= %+v, %v; want %s", r, err, c.want)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "questions repair") {
				t.Fatalf("err = %v, want a refusal naming questions repair", err)
			}
			before := qRead(t, s)
			if rep, err := s.repair(nil); err != nil || rep.Highest != "2" || qRead(t, s) != before {
				t.Errorf("repair with no number: %+v, %v", rep, err)
			}
			low := 1
			if _, err := s.repair(&low); err == nil {
				t.Error("repair accepted a number below a readable value")
			}
			n := 7
			if _, err := s.repair(&n); err != nil {
				t.Fatalf("repair --to 7: %v", err)
			}
			if q := mustRecord(t, s, "c"); q != "Q-8" {
				t.Errorf("after repair %s, want Q-8", q)
			}
		})
	}
	t.Run("crash between the counter and the append", func(t *testing.T) {
		s := testQStore(t)
		s.beforeAppend = func() error { return errors.New("stopped") }
		if _, err := s.record(recordInput{Text: "a"}); err == nil {
			t.Fatal("no error")
		}
		if qCounter(t, s) != "1" || qRead(t, s) != "" {
			t.Fatalf("counter %q file %q", qCounter(t, s), qRead(t, s))
		}
		s.beforeAppend = nil
		if q := mustRecord(t, s, "a"); q != "Q-2" {
			t.Errorf("%s, want Q-2", q)
		}
	})
	t.Run("hand register waits for import", func(t *testing.T) {
		s := testQStore(t)
		if err := os.WriteFile(filepath.Join(s.dir, handRegisterFile), []byte("x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := s.record(recordInput{Text: "a"}); err == nil || !strings.Contains(err.Error(), "import") {
			t.Errorf("err = %v, want a refusal naming import", err)
		}
	})
}

func TestQuestionsImport(t *testing.T) {
	s := testQStore(t)
	hand := filepath.Join(s.dir, handRegisterFile)
	write := func(lines ...string) {
		t.Helper()
		if err := os.WriteFile(hand, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	lines := []string{
		`{"q_id":"Q-3","opened_at":"2030-01-01T00:00:00Z","text":"older shape","note":"kept"}`,
		`{"event":"opened","id":"Q-4","at":"2030-01-01T00:00:00Z","ref":"a","text":"was answered"}`,
		`{"event":"closed","id":"Q-4","at":"2030-01-02T00:00:00Z","ref":"r-1","text":"yes"}`,
		`{"event":"opened","id":"Q-6","at":"2030-01-01T00:00:00Z","text":"still open"}`,
		`{"kind":"note","about":"x"}`,
		`{"event":"moved","id":"Q-20"}`,
	}
	write(lines[0], "oops", lines[1])
	if _, err := s.importRegister(hand); err == nil || !strings.Contains(err.Error(), "line 2") || qRead(t, s) != "" {
		t.Fatalf("unreadable line: %v; file %q", err, qRead(t, s))
	}
	write(lines...)
	s.beforeAppend = func() error { return errors.New("stopped") }
	if _, err := s.importRegister(hand); err == nil {
		t.Fatal("no error from a stopped import")
	}
	s.beforeAppend = nil
	r, err := s.importRegister(hand)
	if err != nil || r.Added != 3 || r.Closed != 1 || !slices.Equal(r.OtherLines, []int{5, 6}) || qCounter(t, s) != "20" {
		t.Fatalf("import = %+v, %v; counter %q", r, err, qCounter(t, s))
	}
	f := foldQuestions([]byte(qRead(t, s)))
	if qState(f, "Q-3") != "open/" || qState(f, "Q-4") != "closed/answered" || qState(f, "Q-6") != "open/" || f.OtherImported != 2 || f.UnknownRows != 0 {
		t.Errorf("states: %s", qRead(t, s))
	}
	for _, want := range []string{`"at":"2030-01-02T00:00:00Z"`, `"ref":"r-1"`, `"reason":"yes"`, `\"note\":\"kept\"`, `\"about\":\"x\"`} {
		if !strings.Contains(qRead(t, s), want) {
			t.Errorf("%s is not in the record: %s", want, qRead(t, s))
		}
	}
	l := listQuestions(f)
	if len(l.WaitingOperator) != 0 || len(l.ImportedUnchecked) != 2 || l.OtherImported != 2 {
		t.Errorf("imported rows are not listed apart: %+v", l)
	}
	if _, err := s.record(recordInput{Q: "Q-3", Text: "older shape, checked"}); err != nil {
		t.Fatal(err)
	}
	if l := listQuestions(foldQuestions([]byte(qRead(t, s)))); len(l.WaitingOperator) != 1 || len(l.ImportedUnchecked) != 1 {
		t.Errorf("a revised row is still unchecked: %+v", l)
	}
	before := qRead(t, s)
	if r, err := s.importRegister(hand); err != nil || r.Added != 0 || r.Closed != 0 || r.Skipped != 3 || qRead(t, s) != before {
		t.Errorf("second run = %+v, %v", r, err)
	}
	write(append(lines, `{"event":"closed","id":"Q-6","at":"2030-01-03T00:00:00Z","ref":"r-2","text":"no"}`)...)
	if r, err := s.importRegister(hand); err != nil || r.Closed != 1 || qState(foldQuestions([]byte(qRead(t, s))), "Q-6") != "closed/answered" {
		t.Errorf("a later close = %+v, %v", r, err)
	}
	if q := mustRecord(t, s, "next"); q != "Q-21" {
		t.Errorf("next %s, want Q-21", q)
	}
	before = qRead(t, s)
	write(`{"q_id":"Q-4","text":"changed"}`)
	if _, err := s.importRegister(hand); err == nil || qRead(t, s) != before {
		t.Errorf("a conflicting id was accepted: %v", err)
	}
}

func TestQuestionsClose(t *testing.T) {
	s := testQStore(t)
	q := mustRecord(t, s, "a")
	for name, in := range map[string]closeInput{
		"no reason":              {Q: q, As: "answered"},
		"no as":                  {Q: q, Reason: "r"},
		"unknown as":             {Q: q, As: "done", Reason: "r"},
		"director with no basis": {Q: q, As: "director", Reason: "r"},
		"both q and key":         {Q: q, Key: "m", As: "answered", Reason: "r"},
		"a q never recorded":     {Q: "Q-99", As: "answered", Reason: "r"},
		"reopen with no reason":  {Q: q, Reopen: true},
	} {
		if _, err := s.closeRow(in); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	first, err := s.closeRow(closeInput{Op: "c-1", Q: q, As: "director", Reason: "r", Basis: "b"})
	again, err2 := s.closeRow(closeInput{Op: "c-1", Q: q, As: "director", Reason: "r", Basis: "b"})
	if err != nil || err2 != nil || first.Decision != 1 || again.Decision != 1 || strings.Count(qRead(t, s), `"op":"c-1"`) != 1 {
		t.Fatalf("close %+v %v, repeat %+v %v", first, err, again, err2)
	}
	re, err := s.closeRow(closeInput{Q: q, Reopen: true, Reason: "more"})
	if err != nil || re.Decision != 2 || qState(foldQuestions([]byte(qRead(t, s))), q) != "open/" {
		t.Errorf("reopen %+v %v", re, err)
	}
	if r, err := s.closeRow(closeInput{Key: "m-later", As: "answered", Reason: "r"}); err != nil || !r.Unmatched {
		t.Errorf("close before open = %+v, %v", r, err)
	}
	if _, err := s.record(recordInput{Q: q, Text: "a, revised"}); err != nil {
		t.Fatal(err)
	}
	if got := foldQuestions([]byte(qRead(t, s))).row(q); got == nil || got.Text != "a, revised" {
		t.Errorf("revise: %+v", got)
	}
}

func TestQuestionsList(t *testing.T) {
	got := listQuestions(foldQuestions(qLines(
		qEvent{Event: "record", Op: "a", Q: "Q-1", Text: "open one"},
		qEvent{Event: "record", Op: "b", Q: "Q-2", Text: "answered one"},
		qEvent{Event: "close", Op: "c", Q: "Q-2", Decision: 1, As: "answered", Reason: "r"},
		qEvent{Event: "reply", Key: "zz", ReplyID: qID(9)},
	)))
	if len(got.WaitingOperator) != 1 || got.WaitingOperator[0].Q != "Q-1" || got.UnmatchedReplies != 1 {
		t.Errorf("list: %+v", got)
	}
}

func TestQuestionsSubcommand(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("DIRECTOR_QUESTIONS", "1")
	t.Setenv("DIRECTOR_STATE", dir)
	t.Setenv("DIRECTOR_AGENT_ID", "seat-a")
	hand := filepath.Join(dir, "hand.jsonl")
	if err := os.WriteFile(hand, []byte(`{"q_id":4,"text":"from before"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		args []string
		code int
		out  string
	}{
		{[]string{"import", hand}, 0, `"added":1`},
		{[]string{"record", "--text", "which?", "--option", "a", "--option", "b"}, 0, `"q":"Q-5"`},
		{[]string{"close", "--q", "Q-5", "--as", "answered", "--reason", "a"}, 0, `"decision":1`},
		{[]string{"repair"}, 0, `"highest":"5"`},
		{[]string{"repair", "--to", "9"}, 0, `"counter":"9"`},
		{[]string{"list"}, 0, `Q-4 (open) "from before"`},
		{[]string{"close", "--q", "Q-5"}, 1, ""},
		{[]string{"import"}, 2, ""},
		{[]string{"merge"}, 2, ""},
	} {
		var out, errb bytes.Buffer
		if code := runQuestionsCmd(c.args, &out, &errb); code != c.code || !strings.Contains(out.String(), c.out) {
			t.Errorf("%v: code %d out %q err %q", c.args, code, out.String(), errb.String())
		}
	}
}

func TestQuestionsWriterOnEveryToolRow(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("DIRECTOR_QUESTIONS", "1")
	t.Setenv("DIRECTOR_STATE", dir)
	t.Setenv("DIRECTOR_AGENT_ID", "seat-a")
	srv := newPendingServer(nil, t.Logf, false, false, false, nil)
	srv.attach(&Bus{self: Sender{AgentID: "seat-a"}, instance: "inst-1"})
	// a "by" typed by the caller is not read
	for _, c := range [][2]string{
		{"record_question", `{"text":"a","by":{"agent_id":"typed"}}`},
		{"record_question", `{"q":"Q-1","text":"b"}`},
		{"close_question", `{"q":"Q-1","as":"answered","reason":"r"}`},
		{"close_question", `{"q":"Q-1","reopen":true,"reason":"r"}`},
	} {
		if _, err := srv.dispatch2(t.Context(), c[0], json.RawMessage(c[1])); err != nil {
			t.Fatalf("%s %s: %v", c[0], c[1], err)
		}
	}
	var out, errb bytes.Buffer
	if code := runQuestionsCmd([]string{"repair", "--to", "3"}, &out, &errb); code != 0 {
		t.Fatalf("repair: %d %s", code, errb.String())
	}
	b, _ := os.ReadFile(filepath.Join(dir, questionsFile))
	var events []string
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var row struct {
			Event string            `json:"event"`
			By    map[string]string `json:"by"`
		}
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			t.Fatal(err)
		}
		events = append(events, row.Event)
		wantVia := ""
		if row.Event == "baseline" {
			wantVia = "cli"
		}
		if row.By["agent_id"] != "seat-a" || row.By["instance"] == "" || row.By["via"] != wantVia {
			t.Errorf("%s row: by = %v, want agent seat-a, an instance and via %q", row.Event, row.By, wantVia)
		}
	}
	if want := []string{"record", "revise", "close", "reopen", "baseline"}; !slices.Equal(events, want) {
		t.Errorf("rows %v, want %v", events, want)
	}
}

func TestQuestionsUnknownEventCounted(t *testing.T) {
	s := testQStore(t)
	in := `{"schema":1,"event":"record","op":"o1","q":"Q-1","text":"t"}
{"schema":1,"event":"claim","q":"Q-1"}
{"schema":1,"event":"release","q":"Q-1"}
{"schema":2,"event":"later_kind","key":"m"}
not json
`
	if err := os.WriteFile(filepath.Join(s.dir, questionsFile), []byte(in), 0o600); err != nil {
		t.Fatal(err)
	}
	f := foldQuestions([]byte(in))
	l := listQuestions(f)
	if f.UnknownRows != 3 || l.UnknownRows != 3 || l.Unreadable != 1 || l.UnmatchedReplies != 0 || qState(f, "Q-1") != "open/" {
		t.Errorf("unknown %d/%d, unreadable %d, state %s", f.UnknownRows, l.UnknownRows, l.Unreadable, qState(f, "Q-1"))
	}
}

func qImport(t *testing.T, s *qStore, lines ...string) (qResult, error) {
	t.Helper()
	p := filepath.Join(s.dir, "hand.jsonl")
	if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return s.importRegister(p)
}

func TestQuestionsImportClosedRows(t *testing.T) {
	closed := func(at, text string) string {
		return `{"event":"closed","id":"Q-1","at":"` + at + `","ref":"r","text":"` + text + `"}`
	}
	t.Run("a closed row alone cannot close another question", func(t *testing.T) {
		s := testQStore(t)
		mustRecord(t, s, "mine")
		if _, err := qImport(t, s, closed("2030-01-01T00:00:00Z", "theirs")); err == nil || strings.Contains(qRead(t, s), `"event":"close"`) {
			t.Errorf("imported over another question: %v", err)
		}
	})
	t.Run("two closed rows are both kept and reported", func(t *testing.T) {
		s := testQStore(t)
		a, b := closed("2030-01-02T02:00:00+02:00", "first"), closed("2030-01-03T00:00:00Z", "second")
		r, err := qImport(t, s, a, b)
		if err != nil || r.Closed != 2 || !slices.Equal(r.ClosedAgain, []string{"Q-1"}) {
			t.Fatalf("import = %+v, %v", r, err)
		}
		file := qRead(t, s)
		for _, want := range []string{`"reason":"first"`, `"reason":"second"`, `"at":"2030-01-02T00:00:00Z"`} {
			if !strings.Contains(file, want) {
				t.Errorf("%s missing: %s", want, file)
			}
		}
		if r, err := qImport(t, s, a, b); err != nil || r.Closed != 0 || qRead(t, s) != file {
			t.Errorf("repeat = %+v, %v", r, err)
		}
		if r, err := qImport(t, s, a, b, closed("2030-01-04T00:00:00Z", "third")); err != nil || r.Closed != 1 || !strings.Contains(qRead(t, s), `"decision":3`) {
			t.Errorf("a later closed row = %+v, %v", r, err)
		}
	})
	t.Run("a register with no numbered row lets numbering start", func(t *testing.T) {
		for _, line := range []string{`{"kind":"note"}`, ""} {
			s := testQStore(t)
			p := filepath.Join(s.dir, handRegisterFile)
			if err := os.WriteFile(p, []byte(line+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := s.importRegister(p); err != nil {
				t.Fatalf("%q: %v", line, err)
			}
			if r, err := s.record(recordInput{Text: "a"}); err != nil || r.Q != "Q-1" {
				t.Errorf("%q: record = %+v, %v", line, r, err)
			}
		}
	})
	t.Run("a reopened import is not unchecked again", func(t *testing.T) {
		s := testQStore(t)
		if _, err := qImport(t, s, `{"q_id":"Q-2","text":"t"}`); err != nil {
			t.Fatal(err)
		}
		for _, in := range []closeInput{{Q: "Q-2", As: "answered", Reason: "r"}, {Q: "Q-2", Reopen: true, Reason: "again"}} {
			if _, err := s.closeRow(in); err != nil {
				t.Fatal(err)
			}
		}
		if l := listQuestions(foldQuestions([]byte(qRead(t, s)))); len(l.WaitingOperator) != 1 || len(l.ImportedUnchecked) != 0 {
			t.Errorf("list: %+v", l)
		}
	})
}

func TestQuestionsDurable(t *testing.T) {
	s := testQStore(t)
	var synced []string
	s.syncFile = func(f *os.File) error {
		name := filepath.Base(f.Name())
		switch f.Name() {
		case s.dir:
			name = "dir"
		case filepath.Dir(s.dir):
			name = "parent"
		}
		synced = append(synced, name)
		return f.Sync()
	}
	mustRecord(t, s, "a")
	// the parent is synced only while the file holds no row
	want := []string{"parent", questionsCounter + ".tmp", "dir", questionsFile, "dir"}
	if !slices.Equal(synced, want) {
		t.Errorf("first record synced %v, want %v", synced, want)
	}
	synced = nil
	mustRecord(t, s, "b")
	if slices.Contains(synced, "parent") {
		t.Errorf("a later record synced the parent: %v", synced)
	}
}

func TestQuestionsFoldOrder(t *testing.T) {
	open := qEvent{Event: "open", Key: "m", Sender: &qSender{AgentID: "w"}}
	cl := func(n, at int) qEvent {
		return qEvent{Event: "close", Op: fmt.Sprint("c", n), Key: "m", Decision: n, As: "answered", At: qAt(at)}
	}
	re := func(n, at int) qEvent {
		return qEvent{Event: "reopen", Op: fmt.Sprint("r", n), Key: "m", Decision: n, At: qAt(at)}
	}
	// the clock is set back between two reopens: the later decision gives the cut-off
	f := foldQuestions(qLines(open, cl(1, 1), re(2, 10), cl(3, 11), re(4, 5), qEvent{Event: "reply", Key: "m", ReplyID: qID(7), Performative: "INFORM"}))
	if got := qState(f, "m"); got != "answered/" {
		t.Errorf("reopen cut-off: %s", got)
	}
	cancel := func(at int) qEvent {
		return qEvent{Event: "cancel", Key: "m", CancelID: "x", Sender: &qSender{AgentID: "w"}, ReadAt: qAt(at)}
	}
	for _, evs := range [][]qEvent{{open, cl(1, 3), re(2, 5), cancel(2), cancel(6)}, {open, cl(1, 3), re(2, 5), cancel(6), cancel(2)}} {
		if got := qState(foldQuestions(qLines(evs...)), "m"); got != "withdrawn/" {
			t.Errorf("one cancel id read twice: %s", got)
		}
	}
	if f := foldQuestions([]byte("null\n[1]\n")); f.Unreadable != 2 || f.UnknownRows != 0 {
		t.Errorf("lines that are no object: %d unreadable, %d unknown", f.Unreadable, f.UnknownRows)
	}
}

func TestQuestionsRepeats(t *testing.T) {
	s := testQStore(t)
	in := recordInput{Op: "o", Text: "t", Options: []string{"a"}, Ask: "i"}
	if _, err := s.record(in); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*recordInput){
		"options": func(r *recordInput) { r.Options = []string{"b"} }, "ask": func(r *recordInput) { r.Ask = "" },
		"recommend": func(r *recordInput) { r.Recommend = "a" }, "raised_by": func(r *recordInput) { r.RaisedBy = []string{"m"} },
	} {
		c := in
		change(&c)
		if _, err := s.record(c); err == nil {
			t.Errorf("same op with other %s was accepted", name)
		}
	}
	if _, err := s.record(recordInput{Op: "v", Q: "Q-1", Text: "u"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.record(recordInput{Op: "v", Text: "u"}); err == nil {
		t.Error("a revise op repeated without its q was accepted")
	}
	cl := closeInput{Op: "c", Q: "Q-1", As: "director", Reason: "r", Ref: "x", Basis: "b"}
	if _, err := s.closeRow(cl); err != nil {
		t.Fatal(err)
	}
	for _, c := range []closeInput{{Op: "c", Q: "Q-1", As: "director", Reason: "r", Ref: "y", Basis: "b"}, {Op: "c", Q: "Q-1", As: "director", Reason: "r", Ref: "x", Basis: "z"}} {
		if _, err := s.closeRow(c); err == nil {
			t.Errorf("same op with other ref or basis was accepted: %+v", c)
		}
	}
	n := 9
	for range 2 {
		if _, err := s.repair(&n); err != nil {
			t.Fatal(err)
		}
	}
	if got := strings.Count(qRead(t, s), `"event":"baseline"`); got != 1 {
		t.Errorf("%d baseline rows after a repeated repair", got)
	}
	s.syncFile = func(*os.File) error { return errors.New("disk") }
	_, ierr := qImport(t, s, `{"q_id":"Q-20","text":"t"}`)
	n = 30
	_, rerr := s.repair(&n)
	for _, err := range []error{ierr, rerr} {
		if err == nil || !strings.Contains(err.Error(), "run the same command again") || strings.Contains(err.Error(), "with op") {
			t.Errorf("import or repair not confirmed: %v", err)
		}
	}
}

func TestQuestionsLaterImportOrder(t *testing.T) {
	s := testQStore(t)
	closed := func(text string) string { return `{"event":"closed","id":"Q-1","text":"` + text + `"}` }
	if _, err := qImport(t, s, closed("b")); err != nil {
		t.Fatal(err)
	}
	r, err := qImport(t, s, closed("a"), closed("b"))
	if err != nil || r.Closed != 0 || !slices.Equal(r.ClosedAgain, []string{"Q-1"}) || strings.Contains(qRead(t, s), `"reason":"a"`) {
		t.Errorf("an older line above the imported one: %+v, %v; %s", r, err, qRead(t, s))
	}
}

func TestQuestionsNewDirSyncBounded(t *testing.T) {
	root := t.TempDir()
	s := newQStore(filepath.Join(root, "seat"), qWriter{Agent: "a"})
	s.writeWait = 100 * time.Millisecond
	release, done := make(chan struct{}), make(chan error, 1)
	s.syncFile = func(f *os.File) error {
		if f.Name() == root {
			<-release
		}
		return f.Sync()
	}
	go func() {
		_, err := s.record(recordInput{Op: "o", Text: "t"})
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "not confirmed") {
			t.Errorf("err = %v", err)
		}
		close(release)
	case <-time.After(3 * time.Second):
		t.Error("a stuck sync of the parent holds the write with no limit")
		close(release)
		<-done
	}
	// wait for the first write to drop the lock before the folder is removed
	s.lockWait, s.writeWait = 5*time.Second, 5*time.Second
	if _, err := s.record(recordInput{Op: "o", Text: "t"}); err != nil {
		t.Errorf("retry: %v", err)
	}
}

func TestQuestionsNewDirSyncRetried(t *testing.T) {
	root := t.TempDir()
	s := newQStore(filepath.Join(root, "seat"), qWriter{Agent: "a"})
	s.syncFile = func(f *os.File) error {
		if f.Name() == root {
			return errors.New("disk")
		}
		return f.Sync()
	}
	for _, attempt := range []string{"first", "repeat"} {
		if _, err := s.record(recordInput{Op: "o", Text: "t"}); err == nil || !strings.Contains(err.Error(), "not confirmed") {
			t.Errorf("%s: recorded though the parent was never synced: %v", attempt, err)
		}
	}
}
