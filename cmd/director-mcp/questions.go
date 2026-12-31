package main

// The question record (docs/questions.md): an append-only JSON-lines file in
// the seat's state directory, folded on read.

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/oklog/ulid/v2"
)

const (
	questionsSchema  = 1
	questionsFile    = "questions.jsonl"
	questionsLock    = "questions.lock"
	questionsCounter = "questions.next"
	// handRegisterFile is the file kept by hand before this record. Its presence
	// stops the first number until import has read it; it is never opened here.
	handRegisterFile = "questions-interim.jsonl"
)

// qWriter says who wrote a row.
type qWriter struct {
	Agent    string `json:"agent_id"`
	Instance string `json:"instance"`
	Cluster  string `json:"cluster"`
	// Via is "cli" for a write by the subcommand, which has no shim: its
	// instance is one made for that process.
	Via string `json:"via,omitempty"`
}

type qSender struct {
	AgentID   string `json:"agent_id"`
	Role      string `json:"role,omitempty"`
	Workspace string `json:"workspace,omitempty"`
}

// qEvent is one line of the file.
type qEvent struct {
	Schema       int      `json:"schema"`
	Event        string   `json:"event"`
	At           string   `json:"at,omitempty"`
	By           *qWriter `json:"by,omitempty"`
	Op           string   `json:"op,omitempty"`
	Q            string   `json:"q,omitempty"`
	Key          string   `json:"key,omitempty"`
	Tier         string   `json:"tier,omitempty"`
	Sequence     uint64   `json:"sequence,omitempty"`
	Sender       *qSender `json:"sender,omitempty"`
	Performative string   `json:"performative,omitempty"`
	ShownClass   string   `json:"shown_class,omitempty"`
	ShownReason  string   `json:"shown_reason,omitempty"`
	Kind         string   `json:"kind,omitempty"`
	SentAt       string   `json:"sent_at,omitempty"`
	ReadAt       string   `json:"read_at,omitempty"`
	ReplyBy      string   `json:"reply_by,omitempty"`
	Line         string   `json:"line,omitempty"`
	Question     string   `json:"question,omitempty"`
	Parts        int      `json:"parts,omitempty"`
	CancelID     string   `json:"cancel_id,omitempty"`
	ReplyID      string   `json:"reply_id,omitempty"`
	Text         string   `json:"text,omitempty"`
	Options      []string `json:"options,omitempty"`
	Recommend    string   `json:"recommend,omitempty"`
	ValidUntil   string   `json:"valid_until,omitempty"`
	RaisedBy     []string `json:"raised_by,omitempty"`
	Ask          string   `json:"ask,omitempty"`
	Card         string   `json:"card,omitempty"`
	WaitsOn      string   `json:"waits_on,omitempty"`
	Project      string   `json:"project,omitempty"`
	Feature      string   `json:"feature,omitempty"`
	IfNothing    string   `json:"if_nothing,omitempty"`
	Decision     int      `json:"decision,omitempty"`
	As           string   `json:"as,omitempty"`
	Reason       string   `json:"reason,omitempty"`
	Ref          string   `json:"ref,omitempty"`
	Basis        string   `json:"basis,omitempty"`
	Source       string   `json:"source,omitempty"`
	Unchecked    bool     `json:"unchecked,omitempty"`
	Run          string   `json:"run,omitempty"`
	N            uint64   `json:"n,omitempty"`
}

// qRow is one question after the fold.
type qRow struct {
	Q       string   `json:"q,omitempty"`
	Key     string   `json:"key,omitempty"`
	State   string   `json:"state"`
	As      string   `json:"as,omitempty"`
	Text    string   `json:"text,omitempty"`
	Options []string `json:"options,omitempty"`
	// What a reader needs to take the question cold.
	Recommend  string   `json:"recommend,omitempty"`
	ValidUntil string   `json:"valid_until,omitempty"`
	ReplyBy    string   `json:"reply_by,omitempty"`
	Project    string   `json:"project,omitempty"`
	Feature    string   `json:"feature,omitempty"`
	IfNothing  string   `json:"if_nothing,omitempty"`
	Sender     *qSender `json:"sender,omitempty"`
	RaisedBy   []string `json:"raised_by,omitempty"`
	// Unchecked is an imported open question nobody has looked at since.
	Unchecked bool                       `json:"unchecked,omitempty"`
	Extra     map[string]json.RawMessage `json:"extra,omitempty"`
}

type qFold struct {
	Rows             []*qRow
	UnmatchedReplies int
	Unreadable       int
	// UnknownRows are rows with an event or a field this reader does not know.
	UnknownRows int
	// OtherImported are rows of a hand register in neither of its shapes.
	OtherImported int
}

func (f *qFold) row(id string) *qRow {
	for _, r := range f.Rows {
		if r.Q == id || r.Key == id {
			return r
		}
	}
	return nil
}

// parseQuestionLines reads the file. A field this reader does not know is kept
// beside the event, a field of an unexpected type is left empty, and a line that
// is not a JSON object is counted. None of them fails the read.
func parseQuestionLines(b []byte) (evs []qLine, unreadable int) {
	for _, line := range bytes.Split(b, []byte("\n")) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var all map[string]json.RawMessage
		if json.Unmarshal(line, &all) != nil || all == nil {
			unreadable++
			continue
		}
		e := qLine{raw: append(json.RawMessage(nil), line...)}
		var wrongType *json.UnmarshalTypeError
		if err := json.Unmarshal(line, &e.qEvent); err != nil && !errors.As(err, &wrongType) {
			unreadable++
			continue
		}
		for name := range all {
			if !qKnownFields[name] {
				if e.extra == nil {
					e.extra = map[string]json.RawMessage{}
				}
				e.extra[name] = all[name]
			}
		}
		evs = append(evs, e)
	}
	return evs, unreadable
}

type qLine struct {
	qEvent
	raw   json.RawMessage
	extra map[string]json.RawMessage
}

var qKnownFields = func() map[string]bool {
	out := map[string]bool{}
	t := reflect.TypeOf(qEvent{})
	for i := range t.NumField() {
		name, _, _ := strings.Cut(t.Field(i).Tag.Get("json"), ",")
		out[name] = true
	}
	return out
}()

// id is the row an event belongs to.
func (e qEvent) id() string {
	if e.Q != "" {
		return e.Q
	}
	return e.Key
}

// identity makes a repeated event count once.
func (e qLine) identity() string {
	switch e.Event {
	case "open":
		return "open " + e.Key
	case "reply", "ack":
		return e.Event + " " + e.Key + " " + e.ReplyID
	case "cancel":
		return "cancel " + e.CancelID + " " + e.ReadAt
	}
	if e.Op != "" {
		return "op " + e.Op
	}
	return string(e.raw)
}

func qTime(s string) time.Time {
	t, _ := time.Parse(time.RFC3339Nano, s)
	return t
}

// after reports whether an ack, reply or cancel happened after the last reopen.
// A reply's time is the one inside its message id; one that cannot be read does
// not count against a reopened row.
func (e qLine) after(reopened time.Time) bool {
	if reopened.IsZero() {
		return true
	}
	if e.Event == "cancel" {
		return qTime(e.ReadAt).After(reopened)
	}
	id, err := ulid.ParseStrict(e.ReplyID)
	return err == nil && ulid.Time(id.Time()).After(reopened)
}

// foldQuestions gives each row its state. The state depends on the set of events
// and not on their order in the file, except that of two different lines with
// one identity the first stands.
func foldQuestions(b []byte) *qFold {
	f := &qFold{}
	evs, unreadable := parseQuestionLines(b)
	f.Unreadable = unreadable
	seen := map[string]bool{}
	byID := map[string][]qLine{}
	var order []string
	for _, e := range evs {
		// A field this reader does not know: the row is read, the field kept on
		// its question and the row counted. To skip such a row instead, add
		// `continue` under a test of e.extra here.
		if !qKnownEvents[e.Event] || e.extra != nil {
			f.UnknownRows++
		}
		if !qKnownEvents[e.Event] || seen[e.identity()] {
			continue
		}
		seen[e.identity()] = true
		if e.Event == "import_other" {
			f.OtherImported++
			continue
		}
		id := e.id()
		if id == "" || e.Event == "baseline" {
			continue
		}
		if _, ok := byID[id]; !ok {
			order = append(order, id)
		}
		byID[id] = append(byID[id], e)
	}
	for _, id := range order {
		if r := foldRow(byID[id]); r != nil {
			f.Rows = append(f.Rows, r)
			continue
		}
		for _, e := range byID[id] {
			if e.Event == "reply" || e.Event == "ack" {
				f.UnmatchedReplies++
			}
		}
	}
	return f
}

var qKnownEvents = map[string]bool{"open": true, "cancel": true, "ack": true, "reply": true,
	"record": true, "revise": true, "close": true, "reopen": true, "baseline": true, "run": true, "import_other": true}

// foldRow is one row from its events, or nil when nothing opened it.
func foldRow(evs []qLine) *qRow {
	// Tool events are applied in the order they were written under the lock:
	// by decision number, then time, then op.
	sorted := slices.Clone(evs)
	slices.SortStableFunc(sorted, func(a, b qLine) int {
		return cmp.Or(cmp.Compare(a.Decision, b.Decision), qTime(a.At).Compare(qTime(b.At)), strings.Compare(a.Op, b.Op))
	})
	var r *qRow
	var current *qLine
	var reopened time.Time
	for i, e := range sorted {
		switch e.Event {
		case "open", "record":
			if r == nil {
				r = &qRow{Q: e.Q, Key: e.Key, Sender: e.Sender, Options: e.Options, RaisedBy: e.RaisedBy,
					Text: cmp.Or(e.Text, e.Question, e.Line), Unchecked: e.Unchecked, Recommend: e.Recommend,
					ValidUntil: e.ValidUntil, ReplyBy: e.ReplyBy, Project: e.Project, Feature: e.Feature, IfNothing: e.IfNothing}
			}
		case "close", "reopen":
			current = &sorted[i]
			if e.Event == "reopen" { // ascending decision, so the highest one stands
				reopened = qTime(e.At)
			}
		}
	}
	if r == nil {
		return nil
	}
	var cancelled, answered, askedBack, acked bool
	for _, e := range sorted {
		switch e.Event {
		case "close", "reopen":
			r.Unchecked = r.Unchecked && e.Source != "" // the tool's decision, not the register's
		case "revise":
			r.Unchecked = false
			r.Text = cmp.Or(e.Text, r.Text)
			r.Recommend = cmp.Or(e.Recommend, r.Recommend)
			r.ValidUntil = cmp.Or(e.ValidUntil, r.ValidUntil)
			r.ReplyBy = cmp.Or(e.ReplyBy, r.ReplyBy)
			r.Project = cmp.Or(e.Project, r.Project)
			r.Feature = cmp.Or(e.Feature, r.Feature)
			r.IfNothing = cmp.Or(e.IfNothing, r.IfNothing)
			if e.Options != nil {
				r.Options = e.Options
			}
			if e.RaisedBy != nil {
				r.RaisedBy = e.RaisedBy
			}
		case "cancel":
			asker := r.Sender != nil && e.Sender != nil && r.Sender.AgentID == e.Sender.AgentID && r.Sender.Workspace == e.Sender.Workspace
			cancelled = cancelled || (asker && e.after(reopened))
		case "reply":
			if e.after(reopened) {
				askedBack = askedBack || e.Performative == "QUERY"
				answered = answered || e.Performative != "QUERY"
			}
		case "ack":
			acked = acked || e.after(reopened)
		}
		for name, v := range e.extra {
			if r.Extra == nil {
				r.Extra = map[string]json.RawMessage{}
			}
			r.Extra[name] = v
		}
	}
	switch {
	case current != nil && current.Event == "close":
		r.State, r.As = "closed", current.As
	case cancelled:
		r.State = "withdrawn"
	case answered:
		r.State = "answered"
	case askedBack:
		r.State = "asked_back"
	case acked:
		r.State = "acknowledged"
	default:
		r.State = "open"
	}
	return r
}

type qStore struct {
	dir       string
	by        qWriter
	lockWait  time.Duration
	writeWait time.Duration
	syncFile  func(*os.File) error
	now       func() time.Time
	// beforeAppend runs between the counter write and the append; tests use it
	// to stop there.
	beforeAppend func() error
}

func newQStore(dir string, by qWriter) *qStore {
	return &qStore{dir: dir, by: by, lockWait: time.Second, writeWait: 2 * time.Second,
		syncFile: func(f *os.File) error { return f.Sync() }, now: time.Now}
}

type recordInput struct {
	Op         string   `json:"op"`
	Q          string   `json:"q"`
	Text       string   `json:"text"`
	Options    []string `json:"options"`
	Recommend  string   `json:"recommend"`
	ValidUntil string   `json:"valid_until"`
	ReplyBy    string   `json:"reply_by"`
	RaisedBy   []string `json:"raised_by"`
	Ask        string   `json:"ask"`
	Card       string   `json:"card"`
	WaitsOn    string   `json:"waits_on"`
	Project    string   `json:"project"`
	Feature    string   `json:"feature"`
	IfNothing  string   `json:"if_nothing"`
}

type closeInput struct {
	Op     string `json:"op"`
	Q      string `json:"q"`
	Key    string `json:"key"`
	Reopen bool   `json:"reopen"`
	As     string `json:"as"`
	Reason string `json:"reason"`
	Ref    string `json:"ref"`
	Basis  string `json:"basis"`
}

type qResult struct {
	Op          string   `json:"op,omitempty"`
	Q           string   `json:"q,omitempty"`
	Key         string   `json:"key,omitempty"`
	Decision    int      `json:"decision,omitempty"`
	Unmatched   bool     `json:"unmatched,omitempty"`
	Added       int      `json:"added,omitempty"`
	Skipped     int      `json:"skipped,omitempty"`
	Closed      int      `json:"closed,omitempty"`
	OtherLines  []int    `json:"neither_shape_lines,omitempty"`
	ClosedAgain []string `json:"closed_more_than_once,omitempty"`
	Counter     string   `json:"counter,omitempty"`
	Highest     string   `json:"highest,omitempty"`
}

// notConfirmed is the answer when a write may or may not be on disk, or could
// not be started. The caller repeats the call with the same op.
func notConfirmed(op string, why error) error {
	if op == "" { // import and repair take no op and are safe to run again
		return fmt.Errorf("not confirmed, run the same command again: %w", why)
	}
	return fmt.Errorf("not confirmed, repeat the call with op %s: %w", op, why)
}

func (s *qStore) path(name string) string { return filepath.Join(s.dir, name) }

func (s *qStore) lock() (func(), error) {
	if err := makeStateDir(s.dir); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(s.path(questionsLock), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(s.lockWait)
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN); _ = f.Close() }, nil
		}
		busy := errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN)
		if !busy || time.Now().After(deadline) {
			_ = f.Close()
			return nil, fmt.Errorf("the lock %s is not free: %w", s.path(questionsLock), err)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// commit runs fn under the lock on its own goroutine and waits writeWait for it.
// The goroutine keeps the lock until it ends, so a stuck disk holds up this call
// for that long and no longer, and no later call writes past it.
func (s *qStore) commit(op string, fn func() (qResult, error)) (qResult, error) {
	unlock, err := s.lock()
	if err != nil {
		return qResult{}, notConfirmed(op, err)
	}
	type done struct {
		res qResult
		err error
	}
	ch := make(chan done, 1)
	go func() {
		defer unlock()
		// Until the file holds a row, the directory may be new and its entry not
		// yet on disk, whichever call made it. Under the write limit: a stuck disk
		// must not hold the call.
		if fi, err := os.Stat(s.path(questionsFile)); err != nil || fi.Size() == 0 {
			if err := s.syncDir(filepath.Dir(s.dir)); err != nil {
				ch <- done{err: err}
				return
			}
		}
		res, err := fn()
		ch <- done{res, err}
	}()
	select {
	case d := <-ch:
		var io *qIOError
		if errors.As(d.err, &io) {
			return d.res, notConfirmed(op, d.err)
		}
		return d.res, d.err
	case <-time.After(s.writeWait):
		return qResult{}, notConfirmed(op, fmt.Errorf("the write did not finish in %s", s.writeWait))
	}
}

// qIOError marks a failure after which the row may or may not be on disk.
type qIOError struct{ err error }

func (e *qIOError) Error() string { return e.err.Error() }
func (e *qIOError) Unwrap() error { return e.err }

func (s *qStore) read() ([]byte, []qLine, error) {
	b, err := os.ReadFile(s.path(questionsFile))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, nil, &qIOError{err}
	}
	evs, _ := parseQuestionLines(b)
	return b, evs, nil
}

func (s *qStore) sync(name string, flag int, data []byte) error {
	f, err := os.OpenFile(s.path(name), flag, 0o600)
	if err != nil {
		return &qIOError{err}
	}
	_, werr := f.Write(data)
	if werr == nil {
		werr = s.syncFile(f)
	}
	if err := errors.Join(werr, f.Close()); err != nil {
		return &qIOError{err}
	}
	return nil
}

// syncDir syncs a directory, so a file created or renamed in it stays after a
// power loss.
func (s *qStore) syncDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return &qIOError{err}
	}
	if err := errors.Join(s.syncFile(f), f.Close()); err != nil {
		return &qIOError{err}
	}
	return nil
}

// syncExisting syncs the file before a row already in it is called recorded.
func (s *qStore) syncExisting() error {
	if err := s.sync(questionsFile, os.O_RDWR, nil); err != nil {
		return err
	}
	return s.syncDir(s.dir)
}

// append writes events after old, each on its own line, and syncs.
func (s *qStore) append(old []byte, evs ...qEvent) error {
	var out bytes.Buffer
	if len(old) > 0 && old[len(old)-1] != '\n' {
		out.WriteByte('\n') // a torn last line is left as it is
	}
	for _, e := range evs {
		e.Schema, e.By = questionsSchema, &s.by
		if e.At == "" {
			e.At = s.now().UTC().Format(time.RFC3339Nano)
		}
		line, err := json.Marshal(e)
		if err != nil {
			return err
		}
		out.Write(append(line, '\n'))
	}
	if s.beforeAppend != nil {
		if err := s.beforeAppend(); err != nil {
			return &qIOError{err}
		}
	}
	if err := s.sync(questionsFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, out.Bytes()); err != nil {
		return err
	}
	if len(old) == 0 {
		return s.syncDir(s.dir)
	}
	return nil
}

// writeCounter replaces the counter file whole.
func (s *qStore) writeCounter(n int) error {
	tmp := questionsCounter + ".tmp"
	if err := s.sync(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, []byte(strconv.Itoa(n)+"\n")); err != nil {
		return err
	}
	if err := os.Rename(s.path(tmp), s.path(questionsCounter)); err != nil {
		return &qIOError{err}
	}
	return s.syncDir(s.dir)
}

func qNumber(q string) (int, bool) {
	rest, ok := strings.CutPrefix(q, "Q-")
	n, err := strconv.Atoi(rest)
	return n, ok && err == nil && n > 0
}

// highestQ is the highest number in the record and baseline rows.
func highestQ(evs []qLine) int {
	hi := 0
	for _, e := range evs {
		if n, ok := qNumber(e.Q); ok && (e.Event == "record" || e.Event == "baseline" || e.Event == "import_other") {
			hi = max(hi, n)
		}
	}
	return hi
}

// counter reads the counter file: its number, and "missing" or what it holds
// when that is no number.
func (s *qStore) counter() (int, string) {
	b, err := os.ReadFile(s.path(questionsCounter))
	v := strings.TrimSpace(string(b))
	if err != nil || v == "" {
		return -1, "missing"
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return -1, fmt.Sprintf("malformed (%q)", v)
	}
	return n, v
}

// next is the number to mint, from the counter and the record together.
func (s *qStore) next(evs []qLine) (int, error) {
	hi := highestQ(evs)
	c, shown := s.counter()
	switch {
	case shown == "missing" && hi == 0: // no import has run and nothing is recorded
		root, err := stateDir()
		if err != nil {
			root = s.dir
		}
		for _, dir := range []string{s.dir, root} {
			if _, err := os.Stat(filepath.Join(dir, handRegisterFile)); err == nil {
				return 0, fmt.Errorf("a hand register is at %s: run `director-mcp questions import <path>` before the first question is numbered", filepath.Join(dir, handRegisterFile))
			}
		}
		return 1, nil
	case c >= 0 && c == hi:
		return hi + 1, nil
	case c >= 0 && c == hi+1:
		return c + 1, nil
	}
	return 0, fmt.Errorf("the counter is %s and the highest recorded number is %d, so no number is safe to give: run `director-mcp questions repair`", shown, hi)
}

func (s *qStore) record(in recordInput) (qResult, error) {
	if strings.TrimSpace(in.Text) == "" {
		return qResult{}, errors.New("text is required")
	}
	op := cmp.Or(in.Op, ulid.Make().String())
	return s.commit(op, func() (qResult, error) {
		old, evs, err := s.read()
		if err != nil {
			return qResult{}, err
		}
		for _, e := range evs {
			if e.Op != op {
				continue
			}
			same := e.Text == in.Text && slices.Equal(e.Options, in.Options) && slices.Equal(e.RaisedBy, in.RaisedBy) &&
				e.Recommend == in.Recommend && e.ValidUntil == in.ValidUntil && e.ReplyBy == in.ReplyBy &&
				e.Ask == in.Ask && e.Card == in.Card && e.WaitsOn == in.WaitsOn &&
				e.Project == in.Project && e.Feature == in.Feature && e.IfNothing == in.IfNothing
			if !same || (in.Q == "" && e.Event != "record") || (in.Q != "" && (e.Event != "revise" || in.Q != e.Q)) {
				return qResult{}, fmt.Errorf("op %s is already used by another write", op)
			}
			return qResult{Op: op, Q: e.Q}, s.syncExisting()
		}
		ev := qEvent{Event: "record", Op: op, Text: in.Text, Options: in.Options, Recommend: in.Recommend, ValidUntil: in.ValidUntil,
			ReplyBy: in.ReplyBy, RaisedBy: in.RaisedBy, Ask: in.Ask, Card: in.Card, WaitsOn: in.WaitsOn,
			Project: in.Project, Feature: in.Feature, IfNothing: in.IfNothing}
		if in.Q != "" {
			if foldQuestions(old).row(in.Q) == nil {
				return qResult{}, fmt.Errorf("%s is not recorded here", in.Q)
			}
			ev.Event, ev.Q = "revise", in.Q
		} else {
			n, err := s.next(evs)
			if err != nil {
				return qResult{}, err
			}
			if err := s.writeCounter(n); err != nil {
				return qResult{}, err
			}
			ev.Q = "Q-" + strconv.Itoa(n)
		}
		return qResult{Op: op, Q: ev.Q}, s.append(old, ev)
	})
}

var qCloseAs = []string{"answered", "director", "withdrawn", "superseded", "not-a-question"}

func (s *qStore) closeRow(in closeInput) (qResult, error) {
	switch {
	case (in.Q == "") == (in.Key == ""):
		return qResult{}, errors.New("give exactly one of q and key")
	case strings.TrimSpace(in.Reason) == "":
		return qResult{}, errors.New("reason is required")
	case !in.Reopen && !slices.Contains(qCloseAs, in.As):
		return qResult{}, fmt.Errorf("as must be one of %s", strings.Join(qCloseAs, ", "))
	case !in.Reopen && in.As == "director" && strings.TrimSpace(in.Basis) == "":
		return qResult{}, errors.New("as director needs a basis")
	}
	op := cmp.Or(in.Op, ulid.Make().String())
	ev := qEvent{Event: "close", Op: op, Q: in.Q, Key: in.Key, As: in.As, Reason: in.Reason, Ref: in.Ref, Basis: in.Basis}
	if in.Reopen {
		ev.Event, ev.As, ev.Basis = "reopen", "", ""
	}
	return s.commit(op, func() (qResult, error) {
		old, evs, err := s.read()
		if err != nil {
			return qResult{}, err
		}
		res := qResult{Op: op, Q: in.Q, Key: in.Key}
		for _, e := range evs {
			if e.Op != op {
				continue
			}
			if e.Event != ev.Event || e.id() != ev.id() || e.As != ev.As || e.Reason != ev.Reason || e.Ref != ev.Ref || e.Basis != ev.Basis {
				return qResult{}, fmt.Errorf("op %s is already used by another write", op)
			}
			res.Decision = e.Decision
			return res, s.syncExisting()
		}
		known := foldQuestions(old).row(ev.id()) != nil
		if !known && in.Q != "" {
			return qResult{}, fmt.Errorf("%s is not recorded here", in.Q)
		}
		res.Unmatched = !known
		for _, e := range evs {
			if (e.Event == "close" || e.Event == "reopen") && e.id() == ev.id() {
				ev.Decision = max(ev.Decision, e.Decision)
			}
		}
		ev.Decision++
		res.Decision = ev.Decision
		return res, s.append(old, ev)
	})
}

// handQuestion is one question of the hand register, over all its rows.
type handQuestion struct {
	q, text, source string
	closedRows      []handClose
}

type handClose struct{ at, ref, answer, source string }

type handOther struct {
	line      int
	q, source string
}

// utcTime gives a register's time in UTC; one that is not RFC 3339 is kept as
// written.
func utcTime(at string) string {
	if t, err := time.Parse(time.RFC3339Nano, at); err == nil {
		return t.UTC().Format(time.RFC3339Nano)
	}
	return at
}

// handRows reads the hand register: one JSON object a line, in either of two
// shapes: {q_id, opened_at, text} or {event: opened|closed, id, at, ref, text}.
// A line that is not JSON stops the read, since it could hold the highest id; an
// object in neither shape is returned apart.
func handRows(path string) (questions []*handQuestion, others []handOther, err error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	byQ := map[string]*handQuestion{}
	number := func(raw json.RawMessage) string {
		q := strings.Trim(string(raw), `"`)
		if _, err := strconv.Atoi(q); err == nil {
			q = "Q-" + q
		}
		if _, ok := qNumber(q); !ok {
			return ""
		}
		return q
	}
	for i, line := range strings.Split(string(b), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var row struct {
			QID   json.RawMessage `json:"q_id"`
			ID    json.RawMessage `json:"id"`
			Event string          `json:"event"`
			At    string          `json:"at"`
			Ref   string          `json:"ref"`
			Text  string          `json:"text"`
		}
		var wrongType *json.UnmarshalTypeError
		if err := json.Unmarshal([]byte(line), &row); err != nil && !errors.As(err, &wrongType) {
			return nil, nil, fmt.Errorf("%s line %d cannot be read: %w", path, i+1, err)
		}
		var q string
		closing := false
		switch {
		case row.Event == "" && number(row.QID) != "":
			q = number(row.QID)
		case (row.Event == "opened" || row.Event == "closed") && number(row.ID) != "":
			q, closing = number(row.ID), row.Event == "closed"
		default:
			others = append(others, handOther{line: i + 1, q: cmp.Or(number(row.QID), number(row.ID)), source: line})
			continue
		}
		h := byQ[q]
		if h == nil {
			h = &handQuestion{q: q}
			byQ[q] = h
			questions = append(questions, h)
		}
		if closing {
			h.closedRows = append(h.closedRows, handClose{row.At, row.Ref, row.Text, line})
			continue
		}
		if h.text != "" && row.Text != "" && h.text != row.Text {
			return nil, nil, fmt.Errorf("%s line %d: %s has two texts", path, i+1, q)
		}
		h.text, h.source = cmp.Or(h.text, row.Text), cmp.Or(h.source, line)
	}
	return questions, others, nil
}

// importRegister takes the hand register into the record. It keeps the ids; a
// question with a closed row arrives closed and every other arrives open and
// unchecked. It refuses an id held with other text. Running it again adds only
// what is missing.
func (s *qStore) importRegister(path string) (qResult, error) {
	return s.commit("", func() (qResult, error) {
		questions, others, err := handRows(path)
		if err != nil {
			return qResult{}, err
		}
		old, evs, err := s.read()
		if err != nil {
			return qResult{}, err
		}
		texts := map[string][]string{}
		decided, kept := map[string]bool{}, map[string]bool{}
		closes, last := map[string]bool{}, map[string]int{}
		for _, e := range evs {
			switch e.Event {
			case "record", "revise":
				texts[e.Q] = append(texts[e.Q], e.Text)
			case "close", "reopen":
				// A decision made with the tools stands over the register's.
				decided[e.Q] = decided[e.Q] || e.Source == ""
				closes[e.Source] = true
				last[e.Q] = max(last[e.Q], e.Decision)
			case "import_other":
				kept[e.Source] = true
			}
		}
		var add []qEvent
		var res qResult
		top := 0
		for _, h := range questions {
			n, _ := qNumber(h.q)
			top = max(top, n)
			have, there := texts[h.q]
			switch {
			case !there:
				add = append(add, qEvent{Event: "record", Op: ulid.Make().String(), Q: h.q, Text: h.text, Source: h.source, Unchecked: len(h.closedRows) == 0})
				res.Added++
			case slices.Contains(have, h.text):
				res.Skipped++
			default:
				return qResult{}, fmt.Errorf("%s is already recorded with other text; nothing imported", h.q)
			}
			if len(h.closedRows) > 1 {
				res.ClosedAgain = append(res.ClosedAgain, h.q)
			}
			// Only rows after the last one already taken, in the register's order:
			// what is imported keeps its order whatever the register does later (a
			// line added above, lines swapped, an exact copy of an older line).
			from := 0
			for i, c := range h.closedRows {
				if closes[c.source] {
					from = i + 1
				}
			}
			for _, c := range h.closedRows[from:] {
				if decided[h.q] || closes[c.source] {
					continue
				}
				closes[c.source] = true
				last[h.q]++
				add = append(add, qEvent{Event: "close", Op: ulid.Make().String(), Q: h.q, Decision: last[h.q], As: "answered", At: utcTime(c.at),
					Reason: cmp.Or(c.answer, "closed in the imported register"), Ref: c.ref, Source: c.source})
				res.Closed++
			}
		}
		for _, o := range others {
			n, _ := qNumber(o.q)
			top = max(top, n)
			res.OtherLines = append(res.OtherLines, o.line)
			if !kept[o.source] {
				kept[o.source] = true
				add = append(add, qEvent{Event: "import_other", Op: ulid.Make().String(), Q: o.q, Source: o.source})
			}
		}
		if c, _ := s.counter(); c < top { // a missing counter reads -1, so it is written even at 0
			if err := s.writeCounter(top); err != nil {
				return qResult{}, err
			}
		}
		return res, s.append(old, add...)
	})
}

// repair with no number reports the counter and the highest recorded number.
// With one it sets both to it, accepting the gap.
func (s *qStore) repair(to *int) (qResult, error) {
	if to == nil {
		_, evs, err := s.read()
		if err != nil {
			return qResult{}, err
		}
		_, shown := s.counter()
		return qResult{Counter: shown, Highest: strconv.Itoa(highestQ(evs))}, nil
	}
	op := ulid.Make().String()
	return s.commit("", func() (qResult, error) {
		old, evs, err := s.read()
		if err != nil {
			return qResult{}, err
		}
		c, _ := s.counter()
		if low := max(c, highestQ(evs)); *to < low || *to < 1 {
			return qResult{}, fmt.Errorf("--to %d is below %d, a number already given", *to, max(low, 1))
		}
		if err := s.writeCounter(*to); err != nil {
			return qResult{}, err
		}
		n := strconv.Itoa(*to)
		for _, e := range evs {
			if c == *to && e.Event == "baseline" && e.Q == "Q-"+n {
				return qResult{Counter: n, Highest: n}, s.syncExisting() // a repeat
			}
		}
		return qResult{Op: op, Counter: n, Highest: n}, s.append(old, qEvent{Event: "baseline", Op: op, Q: "Q-" + n, Reason: "repair"})
	})
}

type qList struct {
	WaitingOperator   []*qRow `json:"waiting_on_operator"`
	ImportedUnchecked []*qRow `json:"imported_not_checked"`
	UnmatchedReplies  int     `json:"unmatched_replies"`
	Unreadable        int     `json:"unreadable_lines"`
	UnknownRows       int     `json:"unknown_rows"`
	OtherImported     int     `json:"imported_other_rows"`
}

// listQuestions gives the open questions, the imported ones apart, and what
// could not be read as a question.
func listQuestions(f *qFold) qList {
	out := qList{UnmatchedReplies: f.UnmatchedReplies, Unreadable: f.Unreadable, UnknownRows: f.UnknownRows, OtherImported: f.OtherImported}
	for _, r := range f.Rows {
		switch {
		case r.Q == "" || r.State == "closed" || r.State == "answered" || r.State == "withdrawn":
		case r.Unchecked:
			out.ImportedUnchecked = append(out.ImportedUnchecked, r)
		default:
			out.WaitingOperator = append(out.WaitingOperator, r)
		}
	}
	return out
}
