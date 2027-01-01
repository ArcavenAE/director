package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

// notify is the director tick's reminder (aae-orc-52bji): one INFORM to a
// configured address when the overdue set in the status file it is given (the
// tick passes notify-input.json) changes, and nothing when it does not. It publishes through the audited send path under
// the seat's own identity, to a local address only, and it creates no durable,
// writes no presence and reads no mail. The receiver judges and acts.
//
// Delivery is at least once. One pass at a time holds the record's lock, and a
// pass stopped between its send and its record sends the set again. A record
// that does not parse means the current set is sent and the exit is nonzero. A
// record that cannot be read for another reason means nothing is sent and every
// pass fails until it can be read, since sending then would repeat the message
// at every pass.

const notifyUsage = "director-mcp notify --status <loop-status.json> [--to <address>]"

// notifyLastName holds, in the state directory, what the last accepted send
// listed.
const notifyLastName = "notify-last.json"

// notifyMaxLines bounds each class in the body, so a long list stays far under
// the envelope limit.
const notifyMaxLines = 40

// notifyLockName guards the reads of the status and the record, the comparison,
// the send and the record, in the state directory.
const notifyLockName = "notify-last.lock"

// notifyBeforeRecord runs between an accepted send and the record of it. It is
// nothing in production; a test holds a pass there, or stops it.
var notifyBeforeRecord = func() error { return nil }

// notifyItem is one overdue thing: its id (what makes the set), and the line the
// body shows for it. Neither carries message text.
type notifyItem struct {
	id, line string
}

// notifyClass is one class of the body: the tick step and the overdue key it
// comes from, and the heading a reader sees.
type notifyClass struct {
	key, step, overdue, heading string
	item                        func(map[string]any) (notifyItem, bool)
}

// str is a row's field on one line, so no field can add a line to the body.
func str(m map[string]any, k string) string {
	s, _ := m[k].(string)
	return strings.Join(strings.Fields(s), " ")
}

// requestKind sorts a ledger alarm by the words the ledger closes it with. The
// text starts with a summary of the request, so only what follows the last
// "(sent " is read.
func requestKind(why string) string {
	if i := strings.LastIndex(why, "(sent "); i >= 0 {
		why = why[i:]
	}
	switch {
	case strings.Contains(why, ", past sell_by "):
		return "past_reply_by"
	case strings.Contains(why, ", unacked"):
		return "no_reply"
	}
	return "silent"
}

func requestItem(kind string) func(map[string]any) (notifyItem, bool) {
	return func(m map[string]any) (notifyItem, bool) {
		ask := str(m, "ask")
		if ask == "" || requestKind(str(m, "why")) != kind {
			return notifyItem{}, false
		}
		line := ask
		if owner := str(m, "owner"); owner != "" {
			line += " owed by " + owner
		}
		return notifyItem{ask, line}, true
	}
}

func seatItem(atPrompt bool) func(map[string]any) (notifyItem, bool) {
	return func(m map[string]any) (notifyItem, bool) {
		seat, class := str(m, "seat"), str(m, "class")
		if seat == "" || (class == "at the startup prompt") != atPrompt {
			return notifyItem{}, false
		}
		line := seat
		if !atPrompt {
			line += ": " + class
		}
		return notifyItem{seat, line}, true
	}
}

func idItem(field string) func(map[string]any) (notifyItem, bool) {
	return func(m map[string]any) (notifyItem, bool) {
		id := str(m, field)
		return notifyItem{id, id}, id != ""
	}
}

var notifyClasses = []notifyClass{
	{"no_reply", "ask_alarms", "requests", "no AGREE or status reply in 15 minutes", requestItem("no_reply")},
	{"past_reply_by", "ask_alarms", "requests", "past reply_by", requestItem("past_reply_by")},
	{"silent", "ask_alarms", "requests", "no message for 72 hours", requestItem("silent")},
	{"intakes", "open_intakes", "intakes", "open intake", idItem("intake")},
	{"reviewed_unmerged", "reviewed_unmerged", "reviewed_unmerged", "reviewed-unmerged", idItem("pr")},
	{"startup_prompt", "unjoined_seats", "unjoined_seats", "at the startup prompt", seatItem(true)},
	{"unjoined", "unjoined_seats", "unjoined_seats", "unjoined for another reason", seatItem(false)},
}

type notifyStatus struct {
	Steps map[string]struct {
		Status string `json:"status"`
	} `json:"steps"`
	Overdue map[string]json.RawMessage `json:"overdue"`
}

type notifyLast struct {
	Key       string              `json:"key"`
	Classes   map[string][]string `json:"classes"`
	To        string              `json:"to"`
	MessageID string              `json:"message_id"`
	SentAt    string              `json:"sent_at"`
}

// notifySet is what this pass knows is overdue, per class: the ids that make
// the set and the lines for the body. A step with a gap keeps what was last
// sent in each of its classes, so a gap takes nothing out of the set, unless
// this pass read the same id in another class of that step. A step that was
// read, or is switched off, holds only what this pass read. unread names the
// steps with a gap.
func notifySet(status notifyStatus, last map[string][]string) (ids map[string][]string, lines map[string][]string, unread []string, err error) {
	ids, lines = map[string][]string{}, map[string][]string{}
	read := map[string]bool{} // step and id
	for _, c := range notifyClasses {
		var rows []map[string]any
		raw, present := status.Overdue[c.overdue]
		if present {
			if err := json.Unmarshal(raw, &rows); err != nil {
				return nil, nil, nil, fmt.Errorf("overdue.%s is not a list of rows: %w", c.overdue, err)
			}
		}
		for _, row := range rows {
			if it, ok := c.item(row); ok {
				ids[c.key] = append(ids[c.key], it.id)
				lines[c.key] = append(lines[c.key], it.line)
				read[c.step+" "+it.id] = true
			}
		}
	}
	for _, c := range notifyClasses {
		if status.Steps[c.step].Status == "gap" {
			for _, id := range last[c.key] {
				if !read[c.step+" "+id] {
					ids[c.key] = append(ids[c.key], id)
					lines[c.key] = append(lines[c.key], id+" (not read this pass)")
				}
			}
			if !slices.Contains(unread, c.step) {
				unread = append(unread, c.step)
			}
		}
		slices.Sort(ids[c.key])
		ids[c.key] = slices.Compact(ids[c.key])
		slices.Sort(lines[c.key])
		lines[c.key] = slices.Compact(lines[c.key])
		if len(ids[c.key]) == 0 {
			delete(ids, c.key)
		}
	}
	return ids, lines, unread, nil
}

// notifyKey is the canonical key of a set: the sorted ids by class.
func notifyKey(ids map[string][]string) string {
	b, _ := json.Marshal(ids) // map keys are written sorted
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func notifyBody(cluster string, lines map[string][]string, unread []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Director tick on %s: pass on to director only what director must act on.\n", cluster)
	total := 0
	for _, c := range notifyClasses {
		total += len(lines[c.key])
		for i, line := range lines[c.key] {
			if i == notifyMaxLines {
				fmt.Fprintf(&b, "%s: and %d more\n", c.heading, len(lines[c.key])-i)
				break
			}
			fmt.Fprintf(&b, "%s: %s\n", c.heading, line)
		}
	}
	if total == 0 {
		b.WriteString("nothing is overdue now\n")
	}
	if len(unread) > 0 {
		fmt.Fprintf(&b, "not fully read this pass: %s\n", strings.Join(unread, ", "))
	}
	return strings.TrimRight(b.String(), "\n")
}

// runNotifyCmd reads the status, and sends when the set differs from the one
// last sent. Every failure is one line on errw and a nonzero exit. A failure to
// send leaves the recorded key untouched, so the next pass tries again. A
// record that does not parse is replaced once the set is sent, and that pass
// still exits nonzero.
func runNotifyCmd(ctx context.Context, url string, cli cliArgs, out, errw io.Writer) int {
	fail := func(format string, a ...any) int {
		_, _ = fmt.Fprintf(errw, "director-mcp notify: "+format+"\n", a...)
		return 1
	}
	if cli.notifyTo == "" {
		return fail("no address configured ([loop] notify_to in the operating profile); nothing sent")
	}
	// A global send attaches this run to the hub and leaves a lasting consumer
	// on the seat's inbox there, sent or refused, at every pass.
	if isGlobalAddress(cli.notifyTo) {
		return fail("a global address is not accepted; use a local agent:// or role:// address; nothing sent")
	}
	if strings.HasPrefix(cli.notifyTo, "broadcast://") {
		return fail("a broadcast address is not one recipient; nothing sent")
	}
	dir, err := stateDir()
	if err != nil {
		return fail("%v; nothing sent", err)
	}
	unlock, err := lockNotify(ctx, dir)
	if err != nil {
		return fail("%v; nothing sent", err)
	}
	defer unlock()
	// Read under the lock: a pass that waited sends what the status holds now,
	// so an older set is not sent over a newer one.
	raw, err := os.ReadFile(cli.statusPath)
	if err != nil {
		return fail("%v; nothing sent", err)
	}
	var status notifyStatus
	if err := json.Unmarshal(raw, &status); err != nil {
		return fail("%s is not a status file: %v; nothing sent", cli.statusPath, err)
	}
	lastPath := filepath.Join(dir, notifyLastName)
	var last notifyLast
	sentBefore, unreadable := false, false
	switch b, err := os.ReadFile(lastPath); {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		// Sending without knowing what was last sent would repeat the message at
		// every pass for as long as the read fails.
		return fail("%v; nothing sent", err)
	case json.Unmarshal(b, &last) != nil:
		// What was last sent is unknown, so the current set is sent, an empty one
		// too, and the exit says why.
		last, sentBefore, unreadable = notifyLast{}, true, true
	default:
		sentBefore = true
	}
	ids, lines, unread, err := notifySet(status, last.Classes)
	if err != nil {
		return fail("%v; nothing sent", err)
	}
	key := notifyKey(ids)
	if (sentBefore && key == last.Key) || (!sentBefore && len(ids) == 0) {
		_, _ = fmt.Fprintln(out, "director-mcp notify: the overdue set is unchanged; nothing sent")
		return 0
	}
	cluster := os.Getenv("DIRECTOR_CLUSTER")
	if cluster == "" {
		host, _ := os.Hostname()
		cluster, _, _ = strings.Cut(host, ".")
	}
	id, err := notifySend(ctx, url, cli.notifyTo, notifyBody(cluster, lines, unread))
	if err != nil {
		return fail("not sent: %s", strings.Join(strings.Fields(err.Error()), " "))
	}
	if err := notifyBeforeRecord(); err != nil {
		return fail("stopped after sending %s: %v", id, err)
	}
	rec := notifyLast{Key: key, Classes: ids, To: cli.notifyTo, MessageID: id, SentAt: time.Now().UTC().Format(time.RFC3339)}
	if err := writeNotifyLast(lastPath, rec); err != nil {
		return fail("sent %s, but the key was not recorded, so the next pass sends again: %v", id, err)
	}
	if unreadable {
		return fail("%s cannot be read as a record; sent the current set anew as %s", lastPath, id)
	}
	_, _ = fmt.Fprintf(out, "director-mcp notify: sent %s to %s\n", id, cli.notifyTo)
	return 0
}

// notifySend publishes one INFORM the way send_message does, audit and refusals
// included, on a connection that registers nothing.
func notifySend(ctx context.Context, url, to, body string) (string, error) {
	se, err := resolveSeatEnv()
	if err != nil {
		return "", err
	}
	if se.natsUser != "" {
		_ = os.Setenv("DIRECTOR_NATS_USER", se.natsUser)
		_ = os.Setenv("DIRECTOR_NATS_PASS", se.natsPass)
	}
	if err := validateIdentity(se.self); err != nil {
		return "", err
	}
	ring := &violationRing{}
	nc, js, err := dialConn(url, se.self, ring, false) // a CLI: it leaves on a refused credential
	if err != nil {
		return "", fmt.Errorf("connect %s: %s", brokerAddress(url), connectReason(err, url))
	}
	defer nc.Close()
	kv, err := js.KeyValue(ctx, "AGENT_STATE")
	if err != nil {
		return "", fmt.Errorf("presence KV AGENT_STATE: %w", err)
	}
	bus := &Bus{violations: ring, nc: nc, js: js, kv: kv, self: se.self, instance: newInstanceID(), pid: os.Getpid()}
	bus.self.Instance = bus.instance
	args, err := json.Marshal(map[string]any{"to": to, "performative": "INFORM", "text": body})
	if err != nil {
		return "", err
	}
	res, err := toolSend(ctx, bus, args)
	if err != nil {
		return "", err
	}
	m, _ := res.(map[string]any)
	if m["status"] != "accepted for delivery" {
		return "", fmt.Errorf("%v: %v", m["status"], m["reason"])
	}
	id, _ := m["message_id"].(string)
	return id, nil
}

// lockNotify takes the exclusive flock on the record, waiting as long as ctx
// allows.
func lockNotify(ctx context.Context, dir string) (func(), error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, notifyLockName), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN); _ = f.Close() }, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EAGAIN) {
			_ = f.Close()
			return nil, err
		}
		select {
		case <-ctx.Done():
			_ = f.Close()
			return nil, fmt.Errorf("another notify still holds %s", f.Name())
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// writeNotifyLast replaces the record by rename, so it is never read half
// written.
func writeNotifyLast(path string, rec notifyLast) error {
	b, err := json.MarshalIndent(rec, "", " ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+notifyLastName+".")
	if err != nil {
		return err
	}
	_, err = tmp.Write(append(b, '\n'))
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
	}
	return err
}

// parseNotifyArgs reads notify's two flags, each with a value.
func parseNotifyArgs(args []string) (cliArgs, error) {
	out := cliArgs{mode: "notify"}
	for i := 0; i < len(args); i += 2 {
		if i+1 >= len(args) || (args[i] != "--status" && args[i] != "--to") {
			return cliArgs{}, fmt.Errorf("notify: bad argument %q (usage: %s)", args[i], notifyUsage)
		}
		if args[i] == "--status" {
			out.statusPath = args[i+1]
		} else {
			out.notifyTo = args[i+1]
		}
	}
	if out.statusPath == "" {
		return cliArgs{}, fmt.Errorf("notify: --status is required (usage: %s)", notifyUsage)
	}
	return out, nil
}
