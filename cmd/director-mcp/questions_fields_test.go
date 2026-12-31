package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

// These tests go through the tools and the subcommand, so they read what a
// consumer of `questions list --json` reads.

func qFieldsSeat(t *testing.T) *Server {
	t.Helper()
	t.Setenv("DIRECTOR_QUESTIONS", "1")
	t.Setenv("DIRECTOR_STATE", t.TempDir())
	t.Setenv("DIRECTOR_AGENT_ID", "seat-a")
	srv := newPendingServer(nil, t.Logf, false, false, false, nil)
	srv.attach(&Bus{self: Sender{AgentID: "seat-a"}, instance: "inst-1"})
	return srv
}

func qCall(t *testing.T, srv *Server, name, args string) error {
	t.Helper()
	_, err := srv.dispatch2(t.Context(), name, json.RawMessage(args))
	return err
}

// qListed is the waiting rows of `questions list --json`, by Q number, and the
// count of rows with an unknown event or field.
func qListed(t *testing.T) (map[string]map[string]any, int) {
	t.Helper()
	var out, errb bytes.Buffer
	if code := runQuestionsCmd([]string{"list", "--json"}, &out, &errb); code != 0 {
		t.Fatalf("list: code %d %s", code, errb.String())
	}
	var got struct {
		Waiting []map[string]any `json:"waiting_on_operator"`
		Unknown int              `json:"unknown_rows"`
	}
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("list: %v in %q", err, out.String())
	}
	rows := map[string]map[string]any{}
	for _, r := range got.Waiting {
		q, _ := r["q"].(string)
		rows[q] = r
	}
	return rows, got.Unknown
}

func qWant(t *testing.T, what string, row map[string]any, want map[string]string) {
	t.Helper()
	for k, v := range want {
		if got, _ := row[k].(string); got != v {
			t.Errorf("%s: list has %s %q, want %q", what, k, got, v)
		}
	}
}

func TestQuestionsFieldsListed(t *testing.T) {
	srv := qFieldsSeat(t)
	all := map[string]string{"project": "director", "feature": "status page", "if_nothing": "the page stays blank",
		"recommend": "a", "valid_until": "2027-01-07"}
	if err := qCall(t, srv, "record_question", `{"text":"which?","project":"director","feature":"status page","if_nothing":"the page stays blank","recommend":"a","valid_until":"2027-01-07"}`); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	if code := runQuestionsCmd([]string{"record", "--text", "and?", "--project", "director", "--feature", "status page",
		"--if-nothing", "the page stays blank", "--recommend", "a", "--valid-until", "2027-01-07"}, &out, &errb); code != 0 {
		t.Errorf("record with the three flags: code %d %s", code, errb.String())
	}
	if err := qCall(t, srv, "record_question", `{"text":"bare"}`); err != nil {
		t.Fatal(err)
	}
	rows, unknown := qListed(t)
	qWant(t, "tool", rows["Q-1"], all)
	qWant(t, "subcommand", rows["Q-2"], all)
	if unknown != 0 {
		t.Errorf("rows with the new fields are counted unknown: %d", unknown)
	}
	for q, r := range rows {
		if r["text"] != "bare" {
			continue
		}
		for k := range all {
			if _, has := r[k]; has {
				t.Errorf("%s was recorded without %s and list has it", q, k)
			}
		}
	}
}

func TestQuestionsFieldsRevised(t *testing.T) {
	srv := qFieldsSeat(t)
	for _, args := range []string{
		`{"text":"which?","project":"director","feature":"status page","if_nothing":"nothing moves","recommend":"a","valid_until":"2027-01-07"}`,
		`{"q":"Q-1","text":"which one?","if_nothing":"the build waits","recommend":"b"}`,
	} {
		if err := qCall(t, srv, "record_question", args); err != nil {
			t.Fatal(err)
		}
	}
	rows, _ := qListed(t)
	qWant(t, "revise", rows["Q-1"], map[string]string{"text": "which one?", "if_nothing": "the build waits", "recommend": "b",
		"project": "director", "feature": "status page", "valid_until": "2027-01-07"})
}

func TestQuestionsFieldsPartOfAnOp(t *testing.T) {
	srv := qFieldsSeat(t)
	first := `{"op":"o-1","text":"which?","project":"director","feature":"status page","if_nothing":"nothing moves"}`
	if err := qCall(t, srv, "record_question", first); err != nil {
		t.Fatal(err)
	}
	if err := qCall(t, srv, "record_question", first); err != nil {
		t.Errorf("the same call again: %v", err)
	}
	for _, k := range []string{`"director"`, `"status page"`, `"nothing moves"`} {
		if err := qCall(t, srv, "record_question", strings.Replace(first, k, `"other"`, 1)); err == nil {
			t.Errorf("op reused with another value for %s was accepted", k)
		}
	}
}

func TestQuestionsFieldsOffered(t *testing.T) {
	for _, tool := range withQuestionTools(nil, true) {
		if tool.Name != "record_question" {
			continue
		}
		schema, err := json.Marshal(tool.InputSchema)
		if err != nil {
			t.Fatal(err)
		}
		for _, k := range []string{`"project"`, `"feature"`, `"if_nothing"`} {
			if !strings.Contains(string(schema), k) {
				t.Errorf("record_question does not offer %s", k)
			}
		}
	}
}

func TestQuestionsListGivesReplyBy(t *testing.T) {
	srv := qFieldsSeat(t)
	for _, args := range []string{`{"text":"which?","reply_by":"2027-01-02T09:00:00Z"}`, `{"text":"bare"}`} {
		if err := qCall(t, srv, "record_question", args); err != nil {
			t.Fatal(err)
		}
	}
	rows, unknown := qListed(t)
	qWant(t, "record", rows["Q-1"], map[string]string{"reply_by": "2027-01-02T09:00:00Z"})
	if _, has := rows["Q-2"]["reply_by"]; has || unknown != 0 {
		t.Errorf("Q-2 has a reply_by it was not given, or unknown rows: %d", unknown)
	}
	for _, c := range []struct{ args, want string }{
		{`{"q":"Q-1","text":"which one?"}`, "2027-01-02T09:00:00Z"},
		{`{"q":"Q-1","text":"which one?","reply_by":"2027-01-03"}`, "2027-01-03"},
	} {
		if err := qCall(t, srv, "record_question", c.args); err != nil {
			t.Fatal(err)
		}
		rows, _ = qListed(t)
		qWant(t, "revise", rows["Q-1"], map[string]string{"reply_by": c.want})
	}
}
