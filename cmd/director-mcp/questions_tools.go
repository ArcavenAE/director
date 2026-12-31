package main

// The two tools and the subcommand over the question record (questions.go). All
// of it is off unless DIRECTOR_QUESTIONS=1.

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
)

const questionsUsage = "director-mcp questions record|close|list [--json]|import <path>|repair [--to N]"

func questionsOn() bool { return os.Getenv("DIRECTOR_QUESTIONS") == "1" }

// questionStore is the store in this seat's state directory.
func questionStore(by qWriter) (*qStore, error) {
	dir, err := seatStateDir()
	if err != nil {
		return nil, err
	}
	return newQStore(dir, by), nil
}

// withQuestionTools adds the two tools when the switch is on.
func withQuestionTools(tools []toolDef, on bool) []toolDef {
	if !on {
		return tools
	}
	str := func(desc string) map[string]any { return map[string]any{"type": "string", "description": desc} }
	list := func(desc string) map[string]any {
		return map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": desc}
	}
	op := str("optional: the op of an earlier call that answered \"not confirmed\". Repeat that call with it; never retry with a new one.")
	object := func(required []string, props map[string]any) map[string]any {
		return map[string]any{"type": "object", "properties": props, "required": required}
	}
	return append(tools,
		toolDef{
			Name:        "record_question",
			Annotations: &toolAnnotations{ReadOnlyHint: false},
			Description: "Record a question you are putting to the operator, and get its Q number. Call it before you ask. With q it revises that question instead.",
			InputSchema: object([]string{"text"}, map[string]any{
				"text": str("the question"), "options": list("the answers offered"), "recommend": str("the one you recommend"),
				"valid_until": str("when the recommendation must be checked again"), "reply_by": str("when work stops without an answer"),
				"raised_by": list("message ids of the asks this question comes from"), "ask": str("intake id"), "card": str("decision card id"),
				"waits_on": str("what waits on the answer"), "q": str("the Q number to revise"), "op": op,
			}),
		},
		toolDef{
			Name:        "close_question",
			Annotations: &toolAnnotations{ReadOnlyHint: false},
			Description: "Close a recorded question with its answer, or reopen it. Give q or key, and a reason.",
			InputSchema: object([]string{"reason"}, map[string]any{
				"q": str("the Q number"), "key": str("the message id of a row opened from mail"),
				"as":     map[string]any{"type": "string", "enum": qCloseAs, "description": "how it was settled; needed unless reopen"},
				"reason": str("the answer, or why it is closed or reopened"), "ref": str("pointer to where it was settled"),
				"basis":  str("needed with as=director: what the answer given for the operator rests on"),
				"reopen": map[string]any{"type": "boolean", "description": "open it again"}, "op": op,
			}),
		})
}

// questionTool runs one of the two tools. Each commits inside its own call.
func questionTool(_ context.Context, b *Bus, name string, args json.RawMessage) (any, error) {
	cluster := os.Getenv("DIRECTOR_CLUSTER")
	if b.globalCfg != nil {
		cluster = b.globalCfg.Cluster
	}
	s, err := questionStore(qWriter{Agent: b.self.AgentID, Instance: b.instance, Cluster: cluster})
	if err != nil {
		return nil, err
	}
	var res qResult
	if name == "record_question" {
		var in recordInput
		if err := json.Unmarshal(args, &in); err != nil {
			return nil, fmt.Errorf("record_question: %w", err)
		}
		res, err = s.record(in)
	} else {
		var in closeInput
		if err := json.Unmarshal(args, &in); err != nil {
			return nil, fmt.Errorf("close_question: %w", err)
		}
		res, err = s.closeRow(in)
	}
	if err != nil {
		return nil, err
	}
	return res, nil
}

type stringList []string

func (l *stringList) String() string     { return strings.Join(*l, ",") }
func (l *stringList) Set(v string) error { *l = append(*l, v); return nil }

// runQuestionsCmd is `director-mcp questions ...`. It needs no bus. Its rows go
// where this environment's seat keeps them, so run it with the seat's identity
// variables.
func runQuestionsCmd(args []string, stdout, stderr io.Writer) int {
	fail := func(code int, err error) int {
		fmt.Fprintf(stderr, "director-mcp: questions: %v\n", err)
		return code
	}
	if !questionsOn() {
		return fail(2, errors.New("off: set DIRECTOR_QUESTIONS=1"))
	}
	if len(args) == 0 {
		return fail(2, errors.New("usage: "+questionsUsage))
	}
	verb, rest := args[0], args[1:]
	fs := flag.NewFlagSet("questions "+verb, flag.ContinueOnError)
	fs.SetOutput(stderr)
	var rec recordInput
	var cl closeInput
	var asJSON bool
	to := -1
	switch verb {
	case "record":
		fs.StringVar(&rec.Text, "text", "", "the question")
		fs.Var((*stringList)(&rec.Options), "option", "an answer offered (repeat)")
		fs.Var((*stringList)(&rec.RaisedBy), "raised-by", "a message id it comes from (repeat)")
		for name, p := range map[string]*string{"recommend": &rec.Recommend, "valid-until": &rec.ValidUntil, "reply-by": &rec.ReplyBy,
			"ask": &rec.Ask, "card": &rec.Card, "waits-on": &rec.WaitsOn, "q": &rec.Q, "op": &rec.Op} {
			fs.StringVar(p, name, "", name)
		}
	case "close":
		fs.BoolVar(&cl.Reopen, "reopen", false, "open it again")
		for name, p := range map[string]*string{"q": &cl.Q, "key": &cl.Key, "as": &cl.As, "reason": &cl.Reason,
			"ref": &cl.Ref, "basis": &cl.Basis, "op": &cl.Op} {
			fs.StringVar(p, name, "", name)
		}
	case "list":
		fs.BoolVar(&asJSON, "json", false, "JSON output")
	case "repair":
		fs.IntVar(&to, "to", -1, "set the counter and the record to this number")
	case "import":
	default:
		return fail(2, errors.New("usage: "+questionsUsage))
	}
	if err := fs.Parse(rest); err != nil {
		return 2
	}
	want := 0
	if verb == "import" {
		want = 1
	}
	if fs.NArg() != want {
		return fail(2, errors.New("usage: "+questionsUsage))
	}
	writes := verb == "record" || verb == "close" || verb == "import" || (verb == "repair" && to >= 0)
	by := qWriter{Agent: seatAgentID(), Instance: newInstanceID(), Cluster: os.Getenv("DIRECTOR_CLUSTER"), Via: "cli"}
	if writes && by.Agent == "" {
		return fail(2, errors.New("no DIRECTOR_AGENT_ID and no MARVEL_SESSION, so a row would not say who wrote it"))
	}
	s, err := questionStore(by)
	if err != nil {
		return fail(2, err)
	}
	var res qResult
	switch verb {
	case "record":
		res, err = s.record(rec)
	case "close":
		res, err = s.closeRow(cl)
	case "import":
		res, err = s.importRegister(fs.Arg(0))
	case "repair":
		if to >= 0 {
			res, err = s.repair(&to)
		} else {
			res, err = s.repair(nil)
		}
	case "list":
		b, _, rerr := s.read()
		if rerr != nil {
			return fail(1, rerr)
		}
		printQuestions(stdout, listQuestions(foldQuestions(b)), asJSON)
		return 0
	}
	if err != nil {
		return fail(1, err)
	}
	blob, _ := json.Marshal(res)
	fmt.Fprintln(stdout, string(blob))
	return 0
}

func printQuestions(w io.Writer, l qList, asJSON bool) {
	if asJSON {
		blob, _ := json.MarshalIndent(l, "", "  ")
		fmt.Fprintln(w, string(blob))
		return
	}
	section := func(title string, rows []*qRow) {
		fmt.Fprintf(w, "%s: %d\n", title, len(rows))
		for _, r := range rows {
			note := ""
			if r.Parts > 1 {
				note += fmt.Sprintf(" [%d parts]", r.Parts)
			}
			if r.Repeat {
				note += " [likely repeat]"
			}
			if r.Conflict {
				note += " [id reused with other text]"
			}
			from := ""
			if r.Sender != nil {
				from = " from " + r.Sender.AgentID
			}
			fmt.Fprintf(w, "  %s%s (%s)%s %q%s\n", r.Q, r.Key, r.State, from, r.Text, note)
		}
	}
	section("Waiting on the operator", l.WaitingOperator)
	section("Answered, asker not told", l.AskerNotTold)
	section("Waiting on this seat", l.WaitingHere)
	fmt.Fprintf(w, "Open gates: %d\nOpen notices: %d\nUnmatched replies: %d\nUnreadable lines: %d\nRows of an unknown event: %d\nMissing rows: %s\n",
		l.OpenGates, l.OpenNotices, l.UnmatchedReplies, l.Unreadable, l.UnknownRows, strings.Join(l.MissingRows, "; "))
}
