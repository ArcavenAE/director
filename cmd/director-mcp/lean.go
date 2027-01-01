package main

// The lean form of wait_for_message and list_roster (aae-orc-kx0cv). It is the
// default, and full: true on either tool gives the whole form. It is applied to
// the finished result on its way out, so nothing that reads, acks or returns
// mail sees it.

import (
	"bytes"
	"encoding/json"
	"slices"
	"sort"
	"strings"
	"time"
)

// wantsFull reports whether the call asked for the whole form.
func wantsFull(args json.RawMessage) bool {
	var a struct {
		Full bool `json:"full"`
	}
	return json.Unmarshal(args, &a) == nil && a.Full
}

// leanResult is the result of a call in the form the caller gets. A tool with no
// lean form, a call with full: true and a result that does not survive the round
// trip are returned as they are.
func (s *Server) leanResult(name string, args json.RawMessage, res any) any {
	if (name != "wait_for_message" && name != "list_roster") || wantsFull(args) {
		return res
	}
	b := s.cur()
	raw, err := json.Marshal(res)
	if b == nil || err != nil {
		return res
	}
	var m map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if dec.Decode(&m) != nil || m == nil {
		return res
	}
	if name == "list_roster" {
		leanRoster(m, b.self.Workspace, time.Now())
		return m
	}
	l := leanWait{self: b.self.Workspace, own: "agent://" + b.self.Team + "/" + b.self.AgentID, handled: b.handled != nil}
	l.result(m)
	return m
}

type leanWait struct {
	self string // the reader's workspace
	own  string // the reader's own agent:// address
	// handled keeps tier on every item: mark_handled takes it.
	handled bool
}

func (l leanWait) result(m map[string]any) {
	if items, ok := m["messages"].([]any); ok {
		for _, it := range items {
			if item, ok := it.(map[string]any); ok {
				l.item(item)
			}
		}
		delete(m, "count")
		// The same on every batch, so the tool description says it instead.
		delete(m, "order")
	} else if _, ok := m["message"]; ok {
		l.item(m)
	}
	if nothingRemains(m) {
		delete(m, "remaining")
	}
}

// item trims one message and what travels beside it. A single result carries
// these beside its other keys, so only the keys named here are touched.
func (l leanWait) item(m map[string]any) {
	delete(m, "sequence")
	if m["tier"] == "local" && !l.handled {
		delete(m, "tier")
	}
	// A routine proposal asks nothing of the reader; any other one stays.
	if p, ok := m["proposed_tier"]; ok && (p == string(classRoutine) || p == "") {
		delete(m, "proposed_tier")
		delete(m, "reason")
	}
	if env, ok := m["message"].(map[string]any); ok {
		m["message"] = l.envelope(env)
	}
}

// pick copies the named keys that are present.
func pick(from map[string]any, keys ...string) map[string]any {
	to := map[string]any{}
	for _, k := range keys {
		if v, ok := from[k]; ok {
			to[k] = v
		}
	}
	return to
}

func (l leanWait) envelope(env map[string]any) map[string]any {
	out := pick(env, "message_id", "in_reply_to", "performative", "wake", "reply_by", "sent_at")
	if c, ok := env["content"].(map[string]any); ok {
		content := pick(c, "data", "refs")
		if t, ok := c["type"]; ok && t != "text" {
			content["type"] = t
		}
		out["content"] = content
	}
	if s, ok := env["sender"].(map[string]any); ok {
		sender := pick(s, "agent_id", "role", "workspace")
		if sender["workspace"] == l.self {
			delete(sender, "workspace")
		}
		out["sender"] = sender
	}
	// A seat's own address says nothing to that seat. Any other one says which
	// inbox the message came to: a role, broadcast or global one, or a
	// predecessor's on inherited mail.
	if r, ok := env["recipient"].(map[string]any); ok {
		if addr, _ := r["address"].(string); addr != "" && addr != l.own {
			out["recipient"] = map[string]any{"address": addr}
		}
	}
	return out
}

// nothingRemains is true only when every inbox this call polled reports zero. A
// tier left out of remaining could not be read, and that is not zero. Returned
// mail polls no inbox, so there is nothing to check its counts against.
func nothingRemains(m map[string]any) bool {
	rem, ok := m["remaining"].(map[string]any)
	if !ok || len(rem) == 0 {
		return false
	}
	for _, n := range rem {
		if n != json.Number("0") {
			return false
		}
	}
	polled, _ := m["polled"].([]any)
	return len(polled) > 0 && !slices.ContainsFunc(polled, func(tier any) bool {
		name, _ := tier.(string)
		_, read := rem[name]
		return !read
	})
}

// leanRoster turns each row into one line: address, role, state, and a word for
// each thing that would stop a message from being read.
func leanRoster(m map[string]any, self string, now time.Time) {
	rows, ok := m["present"].([]any)
	if !ok {
		return
	}
	lines := make([]string, 0, len(rows))
	for _, v := range rows {
		if row, ok := v.(map[string]any); ok {
			lines = append(lines, rosterLine(row, self, now))
		}
	}
	sort.Strings(lines)
	m["present"] = lines
}

func rosterLine(row map[string]any, self string, now time.Time) string {
	str := func(k string) string { s, _ := row[k].(string); return s }
	id, team, role := str("agent_id"), str("team"), str("role")
	if role == "" {
		role = strings.TrimPrefix(instanceSuffix.ReplaceAllString(id, ""), team+"-")
	}
	addr := "agent://" + team + "/" + id
	var words []string
	if str("tier") == "global" {
		switch cluster := str("cluster"); {
		case role == roleDirector:
			addr, words = "global://director", []string{"id=" + id}
		case role == roleSupervisor && cluster != "":
			addr, words = "global://"+cluster+"/supervisor", []string{"id=" + id}
		case cluster != "":
			words = []string{"cluster=" + cluster}
		}
	}
	// A row that is not fresh never carries its state word.
	state := str("state")
	ts, err := time.Parse(time.RFC3339, str("ts"))
	if age := now.Sub(ts); err != nil || age > presenceTTL || age < -presenceTTL {
		state = "stale"
	} else if state == "" {
		state = "unknown"
	}
	line := []string{addr, role, state}
	switch str("durable") {
	case "missing":
		line = append(line, "no-durable")
	case "unknown":
		line = append(line, "durable-unknown")
	}
	if n, ok := row["unread"].(json.Number); ok && n != "0" {
		line = append(line, "unread")
	}
	// A seat the cue will not wake, or whose mail is not being read, says so.
	if cue := str("cue"); cueStatesThatDoNotWake[cue] {
		line = append(line, "cue="+cue)
	}
	flags, _ := row["flags"].([]any)
	for _, f := range flags {
		switch f {
		case flagNoCue, flagPendingAgeOver:
			line = append(line, f.(string))
		case flagPendingAgeUnreported:
			line = append(line, "age-unreported")
		}
	}
	if ws := str("workspace"); ws != "" && ws != self {
		line = append(line, "ws="+ws)
	}
	return strings.Join(append(line, words...), " ")
}
