package main

// The question record (docs/questions.md): an append-only JSON-lines file in
// the seat's state directory, folded on read.

import (
	"encoding/json"
	"errors"
	"os"
	"time"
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
	Decision     int      `json:"decision,omitempty"`
	As           string   `json:"as,omitempty"`
	Reason       string   `json:"reason,omitempty"`
	Ref          string   `json:"ref,omitempty"`
	Basis        string   `json:"basis,omitempty"`
	Source       string   `json:"source,omitempty"`
	Run          string   `json:"run,omitempty"`
	N            uint64   `json:"n,omitempty"`
}

// qRow is one question after the fold.
type qRow struct {
	Q        string                     `json:"q,omitempty"`
	Key      string                     `json:"key,omitempty"`
	State    string                     `json:"state"`
	As       string                     `json:"as,omitempty"`
	Kind     string                     `json:"kind,omitempty"`
	Text     string                     `json:"text,omitempty"`
	Options  []string                   `json:"options,omitempty"`
	Sender   *qSender                   `json:"sender,omitempty"`
	OpenedAt string                     `json:"opened_at,omitempty"`
	RaisedBy []string                   `json:"raised_by,omitempty"`
	Parts    int                        `json:"parts,omitempty"`
	Repeat   bool                       `json:"likely_repeat,omitempty"`
	Conflict bool                       `json:"conflicting_open,omitempty"`
	Extra    map[string]json.RawMessage `json:"extra,omitempty"`
	Unknown  []json.RawMessage          `json:"unknown_events,omitempty"`
}

type qFold struct {
	Rows             []*qRow
	UnmatchedReplies int
	Missing          []string
	Unreadable       int
	Unknown          []json.RawMessage
}

func (f *qFold) row(id string) *qRow { return nil }

func foldQuestions(b []byte) *qFold { return &qFold{} }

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

var errQStub = errors.New("not built")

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
	Op        string `json:"op,omitempty"`
	Q         string `json:"q,omitempty"`
	Key       string `json:"key,omitempty"`
	Decision  int    `json:"decision,omitempty"`
	Unmatched bool   `json:"unmatched,omitempty"`
	Added     int    `json:"added,omitempty"`
	Skipped   int    `json:"skipped,omitempty"`
	Counter   string `json:"counter,omitempty"`
	Highest   string `json:"highest,omitempty"`
}

func (s *qStore) record(in recordInput) (qResult, error)      { return qResult{}, errQStub }
func (s *qStore) closeRow(in closeInput) (qResult, error)     { return qResult{}, errQStub }
func (s *qStore) importRegister(path string) (qResult, error) { return qResult{}, errQStub }
func (s *qStore) repair(to *int) (qResult, error)             { return qResult{}, errQStub }

type qList struct {
	WaitingOperator  []*qRow  `json:"waiting_on_operator"`
	AskerNotTold     []*qRow  `json:"answered_asker_not_told"`
	WaitingHere      []*qRow  `json:"waiting_on_this_seat"`
	OpenGates        int      `json:"open_gates"`
	OpenNotices      int      `json:"open_notices"`
	UnmatchedReplies int      `json:"unmatched_replies"`
	MissingRows      []string `json:"missing_rows"`
	Unreadable       int      `json:"unreadable_lines"`
}

func listQuestions(f *qFold) qList { return qList{} }
