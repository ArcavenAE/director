package main

// The reach test: a seat marks a message reach_test to learn that the bus and
// the director's director-mcp work. The director's shim answers it itself and
// the director never reads it. Only the seat that holds global://director does
// this, and only for its global inbox.
//
// The answer is published before the message is acked. When it cannot be
// published the message stays ordinary mail, so nothing is lost. Answered
// message ids are appended to a file in the seat's state directory, so a
// redelivery or a restart is not answered twice. An id older than reachKeep is
// ignored. reachKeep rests on the hub streams' declared max_age of 168 hours
// (hubconf.go); a stream set to keep longer can bring a second answer.
//
// Each id is also held in memory. A refused or recorded-nowhere answer is tried
// once in a shim's life: an answer that cannot be recorded is not sent again,
// and a refused test is ordinary mail from then on. A try cut off by
// reachBudget is made again with the same answer envelope, so the hub drops a
// copy that had arrived; after reachTries cuts the test is ordinary mail.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	reachFile = "reach-answered.tsv"
	// One tick's reads, answers and acks together, and one answer's own limit.
	// It stays well inside the cue tick's deadline of two polls.
	reachBudget = 1500 * time.Millisecond
	reachTries  = 2 // cut-off tries before a test is ordinary mail
	reachKeep   = globalConsumerInactive
	reachNotice = "Automatic answer from director-mcp: the bus and director-mcp got your reach test. This does not show that a director is reading."
)

type reachResponder struct {
	b     *Bus
	mu    sync.Mutex
	tried map[string]bool // by message id: true answered, false ordinary mail
	cut   map[string]int  // tries cut off by reachBudget
	// unsent holds the answer built for a test, so a retry repeats its id.
	unsent map[string]*Envelope
	count  uint64 // answers sent since this shim started
	since  string
	last   string
}

func isReachTest(e *Envelope) bool {
	return e != nil && e.ReachTest && !e.Automatic && (e.Performative == "REQUEST" || e.Performative == "QUERY")
}

// answered reads the ids answered within reachKeep.
func (r *reachResponder) answered() (map[string]bool, string, error) {
	dir, err := seatStateDir()
	if err != nil {
		return nil, "", err
	}
	path := filepath.Join(dir, reachFile)
	body, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return nil, "", err
	}
	out := map[string]bool{}
	for _, line := range strings.Split(string(body), "\n") {
		at, id, ok := strings.Cut(line, "\t")
		sec, perr := strconv.ParseInt(at, 10, 64)
		if ok && perr == nil && time.Since(time.Unix(sec, 0)) < reachKeep {
			out[id] = true
		}
	}
	return out, path, nil
}

// answer reports whether e is a reach test that has its answer, sending it
// first if need be. False leaves the message as ordinary mail.
func (r *reachResponder) answer(ctx context.Context, g *globalTier, e *Envelope) bool {
	if r == nil || !isReachTest(e) {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if ok, seen := r.tried[e.MessageID]; seen {
		return ok
	}
	if r.tried == nil {
		r.tried = map[string]bool{}
	}
	done, path, err := r.answered()
	if err != nil {
		r.tried[e.MessageID] = false
		log.Printf("director-mcp: reach test %s kept: %v", e.MessageID, err)
		return false
	}
	if done[e.MessageID] {
		r.tried[e.MessageID] = true
		return true
	}
	// A context that had already ended says nothing about the test.
	if ctx.Err() != nil {
		return false
	}
	actx, stop := context.WithTimeout(ctx, reachBudget)
	defer stop()
	err = r.send(actx, g, e)
	switch {
	case err == nil || actx.Err() == nil:
		r.tried[e.MessageID] = err == nil
		delete(r.unsent, e.MessageID)
	case errors.Is(actx.Err(), context.DeadlineExceeded):
		if r.cut == nil {
			r.cut = map[string]int{}
		}
		if r.cut[e.MessageID]++; r.cut[e.MessageID] >= reachTries {
			r.tried[e.MessageID] = false
			delete(r.unsent, e.MessageID)
		}
	}
	if err != nil {
		log.Printf("director-mcp: reach test %s kept: %v", e.MessageID, err)
		return false
	}
	r.count++
	r.last = senderLabel(e)
	if r.since == "" {
		r.since = time.Now().UTC().Format(time.RFC3339)
	}
	log.Printf("director-mcp: reach test %s from %s answered", e.MessageID, r.last)
	if err := appendReach(path, e.MessageID); err != nil {
		log.Printf("director-mcp: reach test %s answered but not recorded: %v", e.MessageID, err)
	}
	return true
}

func appendReach(path, id string) error {
	if err := makeStateDir(filepath.Dir(path)); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, werr := fmt.Fprintf(f, "%d\t%s\n", time.Now().Unix(), id)
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	return werr
}

// send publishes the answer to the global address the sender's presence row
// names. The envelope carries no cluster, so the row is found by instance.
func (r *reachResponder) send(ctx context.Context, g *globalTier, e *Envelope) error {
	a := r.unsent[e.MessageID]
	if a == nil {
		var err error
		if a, err = r.build(ctx, g, e); err != nil {
			return err
		}
		if r.unsent == nil {
			r.unsent = map[string]*Envelope{}
		}
		r.unsent[e.MessageID] = a
	}
	body, err := json.Marshal(a)
	if err != nil {
		return err
	}
	// Not publish: a cut-off try must not be held for a later release.
	_, err = r.b.publishGlobalOnce(ctx, a, body)
	return err
}

func (r *reachResponder) build(ctx context.Context, g *globalTier, e *Envelope) (*Envelope, error) {
	rows, _, err := g.records(ctx, "")
	if err != nil {
		return nil, err
	}
	to := ""
	for _, row := range rows {
		inst, _ := row["instance"].(string)
		cluster, _ := row["cluster"].(string)
		role, _ := row["role"].(string)
		if inst != "" && inst == e.Sender.Instance && cluster != "" && role == roleSupervisor {
			to = "global://" + cluster + "/" + roleSupervisor
			break
		}
	}
	if to == "" {
		return nil, fmt.Errorf("no global presence row for the sender %s", senderLabel(e))
	}
	a := newEnvelope(r.b.self)
	a.Recipient.Address = to
	a.Performative = "INFORM"
	a.Automatic = true
	a.InReplyTo = e.MessageID
	a.CorrelationID = e.MessageID
	if e.ConversationID != "" {
		a.ConversationID = e.ConversationID
	}
	a.Content = Content{Type: "text", Data: fmt.Sprintf("FOR %s\n%s sent_at %s, answered_at %s.",
		e.Sender.AgentID, reachNotice, e.SentAt, a.SentAt)}
	return a, nil
}

// tick answers the marked messages waiting on the global inbox, then acks the
// ones with no ordinary mail ahead of them. It returns the sequences of the
// answered ones listed after ordinary mail, for the cue's count. The list also
// holds messages already acked above the ack floor, so the caller takes off
// only those its own consumer sample shows as never delivered.
func (r *reachResponder) tick(ctx context.Context, g *globalTier) []uint64 {
	if r == nil {
		return nil
	}
	// The cue waits on this, so the peek is bounded as its own tier read is,
	// and the whole pass by reachBudget.
	ctx, stop := context.WithTimeout(ctx, reachBudget)
	defer stop()
	pctx, cancel := context.WithTimeout(ctx, streamReadTimeout)
	defer cancel()
	items, _, _, err := peekWaiting(pctx, g.js, g.cons(), "global", cueFilterPeekMax)
	if err != nil {
		return nil
	}
	head := map[uint64]bool{} // the leading run of answered tests
	var behind []uint64
	ordinary := false
	for _, it := range items {
		switch {
		case !r.answer(ctx, g, it.Env):
			ordinary = true
		case ordinary:
			behind = append(behind, it.Seq)
		default:
			head[it.Seq] = true
		}
	}
	if len(head) == 0 {
		return behind
	}
	batch, err := g.cons().FetchNoWait(len(head))
	if err != nil {
		return behind
	}
	for m := range batch.Messages() {
		md, merr := m.Metadata()
		if merr != nil || !head[md.Sequence.Stream] {
			_ = m.Nak()
			continue
		}
		if err := m.DoubleAck(ctx); err == nil {
			g.noteAcked(md.Sequence.Stream)
		}
	}
	return behind
}

// reachTick runs tick on the global tier of the seat that answers.
func (b *Bus) reachTick(ctx context.Context) []uint64 {
	if b.globalCfg == nil || b.globalCfg.Role != roleDirector {
		return nil
	}
	g, err := b.globalReady(ctx)
	if err != nil {
		return nil
	}
	return g.reach.tick(ctx, g)
}

// summary is the reach_tests_answered field of inbox_summary.
func (b *Bus) reachSummary() map[string]any {
	b.globalMu.Lock()
	g := b.global
	b.globalMu.Unlock()
	if g == nil || g.reach == nil {
		return nil
	}
	g.reach.mu.Lock()
	defer g.reach.mu.Unlock()
	return map[string]any{"count": g.reach.count, "since": g.reach.since, "last_sender": g.reach.last}
}

// leaveOutReach drops from a listing the tests already answered.
func (g *globalTier) leaveOutReach(items []summaryItem) ([]summaryItem, int) {
	if g.reach == nil {
		return items, 0
	}
	g.reach.mu.Lock()
	done, _, err := g.reach.answered()
	if err != nil {
		done = map[string]bool{}
	}
	for id, ok := range g.reach.tried {
		done[id] = done[id] || ok
	}
	g.reach.mu.Unlock()
	kept := make([]summaryItem, 0, len(items))
	for _, it := range items {
		if !isReachTest(it.Env) || !done[it.Env.MessageID] {
			kept = append(kept, it)
		}
	}
	return kept, len(items) - len(kept)
}

// reachArg refuses a mark on anything but a REQUEST or a QUERY.
func reachArg(raw json.RawMessage, performative string) (bool, error) {
	var a struct {
		ReachTest bool `json:"reach_test"`
	}
	_ = json.Unmarshal(raw, &a)
	if a.ReachTest && performative != "REQUEST" && performative != "QUERY" {
		return false, fmt.Errorf("reach_test is for a REQUEST or a QUERY, not %s", performative)
	}
	return a.ReachTest, nil
}
