package main

// Batch drain and unread summary (the turn-based inbox defect, 2026-09-24).
//
// wait_for_message used to return one message per call, so a session with a
// backlog spent one model turn per message and read fresh mail only after the
// whole backlog: about 30 roll-call replies held about 25 newer reports behind
// them for hours. Two tools answer the part the shim can answer without push:
//
//   - wait_for_message with max > 1 returns every waiting message up to max in
//     one call, oldest first. It consumes (acks) exactly as the single-message
//     form does, except in the handled mode (handled.go), where a read holds
//     the message ack-pending until mark_handled records it.
//   - inbox_summary counts what is waiting, by sender and by performative,
//     flags what needs an answer, and lists the sequence numbers. It reads
//     through a throwaway ephemeral consumer and acks nothing, so the session's
//     own durable and its FIFO cursor are untouched.
//
// Receipt without polling (a notifier or doorbell) is out of scope here: MCP
// cannot push into a session's context. That half belongs to the MCP
// modernization and the leaf fabric (director#77 section 2.7).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

const (
	// maxDrain caps one batch. An envelope may be up to 64 KiB, and a batch
	// lands whole in the caller's context, so the cap bounds the worst case
	// at a few MiB rather than a whole backlog.
	maxDrain = 50
	// summaryDefault and summaryMax bound how many waiting messages one
	// summary reads. The totals past the cap still come from consumer state.
	summaryDefault = 200
	summaryMax     = 500
)

// drained is one message returned by a batch drain. Sequence is the stream
// sequence on its tier's stream; sequences are per stream, so they order
// messages within a tier and say nothing across tiers.
type drained struct {
	Env  *Envelope `json:"message"`
	Tier string    `json:"tier"`
	Seq  uint64    `json:"sequence"`
	// AckUnconfirmed marks a message whose confirmed ack failed. The server
	// may or may not have applied it, so the message is returned rather than
	// dropped, and may be delivered once more later.
	AckUnconfirmed bool `json:"ack_unconfirmed,omitempty"`
	// InheritedFrom names the predecessor whose unread mail this is, set only on
	// a message read from the inherited durable (localinherit.go).
	InheritedFrom string `json:"inherited_from,omitempty"`
	AgeSeconds    *int64 `json:"age_seconds,omitempty"`
	// ProposedTier and Reason are the receiver classifier's answer for this
	// message, set on the batch form only (drain_tier.go).
	ProposedTier string `json:"proposed_tier,omitempty"`
	Reason       string `json:"reason,omitempty"`
	// AfterDiscard marks a message fetched by a call that also discarded an
	// unreadable one. It travels with the message if the reply is cancelled and
	// the mail is returned, so the returned batch withholds the fact line too.
	AfterDiscard bool `json:"-"`
}

// tierRank puts local before global. The two tiers share no clock the shim
// can trust (sent_at is the sender's), so a batch is grouped by tier and each
// group is in stream order.
func tierRank(t string) int {
	if t == "global" {
		return 1
	}
	return 0
}

// orderDrained sorts a batch oldest first within each tier. A single durable
// delivers in stream order already; a redelivery can arrive out of place, and
// the sort puts it back.
func orderDrained(items []drained) {
	sort.SliceStable(items, func(i, j int) bool {
		if ri, rj := tierRank(items[i].Tier), tierRank(items[j].Tier); ri != rj {
			return ri < rj
		}
		return items[i].Seq < items[j].Seq
	})
}

// pullNoWait takes up to n messages that are already waiting on a durable,
// without blocking. Each decoded message is acked before it is returned, as
// the single-message poll acks. The ack here is confirmed by the server
// (DoubleAck), not fire-and-forget: a batch hands the caller many messages at
// once, and a lost ack would redeliver one later, out of order, after the
// caller had already read past it. An undecodable message is terminated and
// counted rather than returned as an error: failing the batch after acking the
// messages before it would lose them.
//
// A confirmed ack can itself fail, or time out after the server applied it.
// The shim prefers a possible duplicate to a silent loss: the message is
// returned flagged AckUnconfirmed, the rest of the batch is still acked (so it
// does not sit ack-pending and redeliver behind newer mail), and the failure
// comes back as an error beside the items for the caller to report.
func pullNoWait(ctx context.Context, cons jetstream.Consumer, n int, tier string, h *handledState, drop func(context.Context, jetstream.Msg, *Envelope, uint64) bool) ([]drained, int, error) {
	if n <= 0 {
		return nil, 0, nil
	}
	batch, err := cons.FetchNoWait(n)
	if err != nil {
		return nil, 0, err
	}
	var out []drained
	var ackErrs []error
	discarded := 0
	for m := range batch.Messages() {
		var e Envelope
		if err := json.Unmarshal(m.Data(), &e); err != nil {
			_ = m.Term()
			discarded++
			continue
		}
		var seq uint64
		if md, err := m.Metadata(); err == nil {
			seq = md.Sequence.Stream
		}
		if drop != nil && drop(ctx, m, &e, seq) {
			continue // for a seat other than this one: acked and logged, not returned
		}
		if h != nil {
			// The handled mode (handled.go): hold the message ack-pending and
			// return it, unless it is a redelivery of one already held or
			// already in the ledger, which is not returned.
			deliver, herr := h.settle(ctx, m, tier, &e, seq)
			if herr != nil {
				ackErrs = append(ackErrs, fmt.Errorf("handled ledger, %s sequence %d: %w", tier, seq, herr))
			}
			if deliver {
				out = append(out, drained{Env: &e, Tier: tier, Seq: seq})
			}
			continue
		}
		d := drained{Env: &e, Tier: tier, Seq: seq}
		if al := ackLaterFrom(ctx); al != nil {
			al.hold(m, &e, tier, seq) // acked by callTool after the reply is written
			out = append(out, d)
			continue
		}
		if err := m.DoubleAck(ctx); err != nil {
			d.AckUnconfirmed = true
			ackErrs = append(ackErrs, fmt.Errorf("ack %s sequence %d: %w", tier, seq, err))
		}
		out = append(out, d)
	}
	if err := batch.Error(); err != nil && !errors.Is(err, jetstream.ErrNoMessages) {
		ackErrs = append(ackErrs, err)
	}
	return out, discarded, errors.Join(ackErrs...)
}

// drainAll pulls from one durable until it is empty or n messages are in
// hand. A poll can come back short (an undecodable message terminated, or a
// server batch boundary), so it loops rather than trusting one fetch.
func drainAll(pull func(int) ([]drained, int, error), n int) ([]drained, int, error) {
	var out []drained
	discarded := 0
	for len(out) < n {
		items, disc, err := pull(n - len(out))
		out = append(out, items...)
		discarded += disc
		if err != nil {
			return out, discarded, err
		}
		if len(items) == 0 && disc == 0 {
			break
		}
	}
	return out, discarded, nil
}

// drainNoWait is the global tier's pull, with the same one-time recreate the
// long poll does when the hub no longer has the durable (recover).
func (g *globalTier) drainNoWait(ctx context.Context, n int, agentID, instance string) ([]drained, int, error) {
	rebuilt := false
	pull := func(k int) ([]drained, int, error) {
		// A pull that dropped every message it fetched is not an empty queue:
		// go on to the mail behind them.
		for {
			before := g.forDrops.Load()
			out, disc, err := pullNoWait(ctx, g.drainCons(), k, "global", g.handled,
				func(ctx context.Context, m jetstream.Msg, e *Envelope, seq uint64) bool {
					g.setUnheard("") // a message dropped as another seat's still proves the pull
					return g.dropForeign(ctx, m, e, seq)
				})
			if disc > 0 {
				g.setUnheard("")
			}
			if len(out) == 0 && disc == 0 && err == nil && g.forDrops.Load() > before {
				continue
			}
			return out, disc, err
		}
	}
	out, disc, err := drainAll(func(k int) ([]drained, int, error) {
		out, disc, err := pull(k)
		if len(out) == 0 && disc == 0 && !rebuilt {
			rebuilt = true
			var ok bool
			var rerr error
			if err != nil {
				ok, rerr = g.recover(ctx, err, agentID, instance)
			} else {
				ok, rerr = g.recheck(ctx, agentID, instance)
			}
			if rerr != nil {
				return nil, 0, rerr
			}
			if ok {
				return pull(k)
			}
		}
		return out, disc, err
	}, n)
	if g.handled == nil && ackLaterFrom(ctx) == nil { // with the mode on, acks are noted when they land
		for _, it := range out {
			g.noteAcked(it.Seq)
		}
	}
	return out, disc, err
}

// joinWarn appends a second warning to a first, either of which may be empty.
func joinWarn(a, b string) string {
	switch {
	case a == "":
		return b
	case b == "":
		return a
	}
	return a + "; " + b
}

// batchResult is one wait_for_message call with max > 1.
type batchResult struct {
	Items      []drained
	Discarded  int // undecodable messages terminated during the drain
	LocalWarn  string
	GlobalWarn string
	Polled     polledTiers // the tiers whose inbox the call read
}

// drainWaiting takes what is already waiting, up to n, without blocking. With
// both tiers on, the budget is shared so a backlog on one cannot starve the
// other: the tier whose turn it is (takeTurn) may take up to half, rounded
// up, the other tier takes what it has up to the rest, and the first tier
// then takes any budget left over. With the global tier off, the local inbox
// gets all of it.
//
// A local failure is an error only while nothing has been consumed. Once any
// message is in hand (from this drain or an earlier step of the same call) it
// has been acked, so the failure becomes LocalWarn and the items are kept:
// failing the call would drop acked mail. The global tier already works this
// way through GlobalWarn.
func (b *Bus) drainWaiting(ctx context.Context, n int, res *batchResult) error {
	if n <= 0 {
		return nil
	}
	if b.globalCfg == nil {
		return b.drainLocal(ctx, n, res)
	}
	var g *globalTier
	global := func(k int) {
		if k <= 0 {
			return
		}
		if g == nil {
			var err error
			if g, err = b.globalReady(ctx); err != nil {
				res.GlobalWarn = err.Error()
				return
			}
		}
		gitems, gdisc, err := g.drainNoWait(ctx, k, b.self.AgentID, b.instance)
		res.Items = append(res.Items, gitems...)
		res.Discarded += gdisc
		res.Polled.read("global", len(gitems)+gdisc, err)
		if err != nil {
			res.GlobalWarn = joinWarn(res.GlobalWarn, fmt.Sprintf("global inbox drain failed: %v", err))
		}
		res.GlobalWarn = joinWarn(res.GlobalWarn, g.takeNotice())
	}
	local := func(k int) error {
		if k <= 0 {
			return nil
		}
		return b.drainLocal(ctx, k, res)
	}
	start := len(res.Items)
	taken := func() int { return len(res.Items) - start }
	first := (n + 1) / 2
	if b.takeTurn() {
		global(first)
		if err := local(n - taken()); err != nil {
			return err
		}
		global(n - taken())
		return nil
	}
	if err := local(first); err != nil {
		return err
	}
	global(n - taken())
	return local(n - taken())
}

// drainLocal takes up to n waiting local messages into res.
func (b *Bus) drainLocal(ctx context.Context, n int, res *batchResult) error {
	items, disc, err := drainAll(func(k int) ([]drained, int, error) {
		return b.pullLocalNoWait(ctx, k)
	}, n)
	res.Items = append(res.Items, items...)
	res.Discarded += disc
	res.Polled.read("local", len(items)+disc, err)
	if err != nil {
		if len(res.Items) == 0 {
			return err
		}
		res.LocalWarn = fmt.Sprintf("local inbox drain stopped early: %v", err)
	}
	b.drainInherited(ctx, n-len(items), res)
	return nil
}

// receiveBatch returns up to max messages in one call. What is already
// waiting comes back at once. When nothing is waiting it blocks exactly as the
// single-message poll does, then tops the batch up with whatever else arrived.
func (b *Bus) receiveBatch(ctx context.Context, timeout time.Duration, max int) (batchResult, error) {
	var res batchResult
	if err := b.drainWaiting(ctx, max, &res); err != nil {
		return res, err
	}
	if len(res.Items) == 0 {
		first, err := b.receiveTiered(ctx, timeout)
		if err != nil && !errors.Is(err, jetstream.ErrNoMessages) {
			return res, err
		}
		res.GlobalWarn = joinWarn(res.GlobalWarn, first.GlobalWarn)
		res.Polled.merge(first.Polled)
		if first.Env == nil {
			// The inherited durable can start while the call waits; its mail is
			// waiting now, so one more look before the call returns empty.
			b.drainInherited(ctx, max, &res)
			orderDrained(res.Items)
			return res, nil
		}
		res.Items = append(res.Items, drained{Env: first.Env, Tier: first.Tier, Seq: first.Seq})
		if err := b.drainWaiting(ctx, max-1, &res); err != nil {
			return res, err
		}
	}
	orderDrained(res.Items)
	return res, nil
}

// remaining reports how many messages are still waiting after a drain, per
// tier, from consumer state. Best effort: a tier whose state cannot be read
// is left out rather than guessed. The messages the call itself holds for its
// reply are not waiting: they are in the reply, so they are left out of the
// count (see waitingAfter).
func (b *Bus) remaining(ctx context.Context) map[string]uint64 {
	rem, _ := b.remainingRead(ctx)
	return rem
}

// remainingRead is remaining plus the tiers it tried to read and could not. A
// tier that is not configured, or whose session is not attached, was not tried
// and is not listed. last-drain reads the list: a tier left out of the map
// because its read failed must not look like a tier with nothing waiting.
func (b *Bus) remainingRead(ctx context.Context) (out map[string]uint64, failed []string) {
	out = map[string]uint64{}
	var own map[string]uint64
	if al := ackLaterFrom(ctx); al != nil {
		own = al.heldByTier()
	}
	// Both of a role holder's durables count, and the messages this call holds
	// (in one durable or the other) come off the total, capped at what is
	// ack-pending, as waitingAfter does for one.
	var pending, ackPending uint64
	localOK := true
	for _, c := range b.localConsumers() {
		info, err := c.Info(ctx)
		if err != nil {
			localOK = false
			break
		}
		pending += info.NumPending
		ackPending += uint64(info.NumAckPending)
	}
	if localOK {
		out["local"] = pending + ackPending - min(own["local"], ackPending)
	} else {
		failed = append(failed, "local")
	}
	for _, src := range b.inheritSources() {
		if info, err := src.cons.Info(ctx); err == nil {
			out["inherited"] += waitingAfter(info, 0)
		} else {
			failed = append(failed, "inherited")
		}
	}
	if b.globalCfg != nil {
		b.globalMu.Lock()
		g := b.global
		b.globalMu.Unlock()
		if g != nil && hubSilent(ctx) {
			failed = append(failed, "global") // not asked: it would only time out
		} else if g != nil {
			if info, err := g.cons().Info(ctx); err == nil {
				// Mail the FOR filter will drop is not mail the seat will be handed, so it
				// is not remaining, as the cue's count and the pending tracker have it.
				// The hold comes off first, and a held message is not counted as a drop as
				// well, so it leaves the figure once. The drain keeps its own stored count,
				// apart from the cue's. With the filter off this is the figure it was.
				var heldSeqs map[uint64]struct{}
				if al := ackLaterFrom(ctx); al != nil {
					heldSeqs = al.heldSeqs("global")
				}
				out["global"] = leaveOutDroppedIn(ctx, tierCounts{global: waitingAfter(info, own["global"]), g: g, ginfo: info}, &g.drainDrop, heldSeqs, false)
			} else {
				failed = append(failed, "global")
			}
		}
	}
	return out, failed
}

// waitingAfter is what is still waiting on a consumer: mail not yet fetched,
// plus mail fetched and not yet acked, less the messages this call holds. In
// the default mode a wait holds what it fetched until its reply is written
// (ackafter.go), so the consumer counts those as ack-pending while the reply is
// still being built; they are returned, not waiting. Mail another call holds,
// and mail this call did not fetch, still counts. held is capped at the
// ack-pending count, so a stale hold can never push the figure below what the
// broker reports.
func waitingAfter(info *jetstream.ConsumerInfo, held uint64) uint64 {
	ackPending := uint64(info.NumAckPending)
	if held > ackPending {
		held = ackPending
	}
	return info.NumPending + ackPending - held
}

// lastDrainFile is the beat the director skill reads to see when the inbox was
// last drained: one RFC 3339 UTC line under the state directory, the same file
// and format as `standing-hook beat`.
const lastDrainFile = "last-drain"

// drainLogFile is the append-only record beside last-drain: one line per drain
// the shim stamps, "<time> ended=<batch|silence> stamp=<written|failed>". The
// hook says the beat is broken when its newest line is later than last-drain.
const drainLogFile = "drain.log"

// drainedClean reports whether a remaining map says nothing is waiting. A map
// with no tier in it is a failed read, not an empty inbox, so it is not clean.
// Every tier the shim could read must be 0.
func drainedClean(rem map[string]uint64) bool {
	if len(rem) == 0 {
		return false
	}
	for _, n := range rem {
		if n != 0 {
			return false
		}
	}
	return true
}

// beatLastDrain writes last-drain when a batch wait returns with nothing left
// waiting. It writes a temp file in the same directory and renames it over the
// target, as standing-hook does, so a reader never sees a half-written line.
// Any other return leaves the file alone, and so does a tier whose read failed. A write failure is logged and never
// fails the wait: the mail was already taken, and the manual beat still works.
func beatLastDrain(rem map[string]uint64, failed []string, now time.Time) bool {
	return beatDrained(rem, failed, now, "batch")
}

// beatDrained is beatLastDrain with the way the wait ended, "batch" or
// "silence", which the drain log records. The stamp is written first and the
// log line second, so the line carries the stamp's result
// (sim/design/director-standing-loop.md section 4).
func beatDrained(rem map[string]uint64, failed []string, now time.Time, ended string) bool {
	if len(failed) > 0 || !drainedClean(rem) {
		return false
	}
	err := writeLastDrain(now)
	if errors.Is(err, errNoStateRoot) {
		// Said once: every drain on such a host ends here.
		if noStateRootSaid.CompareAndSwap(false, true) {
			log.Printf("director-mcp: no last-drain or drain.log is kept: %v", err)
		}
		return false
	}
	result := "written"
	if err != nil {
		log.Printf("director-mcp: last-drain not written: %v", err)
		result = "failed"
	}
	if lerr := appendDrainLog(now, ended, result); lerr != nil {
		log.Printf("director-mcp: drain.log not appended: %v", lerr)
	}
	return err == nil
}

// beatSilence records a drain for a wait that returned nothing. With every tier
// at 0 and no failed read, the inbox is empty at this moment, which is what
// last-drain means; a tier that cannot be read, or mail still waiting, writes
// nothing, exactly as for a batch. The reason is logged and not stored:
// last-drain stays one stamp line, which standing-hook and its verifiers read
// (sim/design/director-standing-loop.md section 7).
func beatSilence(ctx context.Context, b *Bus, now time.Time) {
	rem, failed := b.remainingRead(ctx)
	if beatDrained(rem, failed, now, "silence") {
		log.Printf("director-mcp: last-drain written, ended: silence")
	}
}

func writeLastDrain(now time.Time) error {
	dir, err := seatStateDir()
	if err != nil {
		return err
	}
	if err := makeStateDir(dir); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".stamp.")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, werr := f.WriteString(now.UTC().Format("2006-01-02T15:04:05Z") + "\n")
	if werr == nil {
		werr = f.Sync()
	}
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		_ = os.Remove(tmp)
		return werr
	}
	if err := os.Rename(tmp, filepath.Join(dir, lastDrainFile)); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// appendDrainLog adds one line to drain.log with a single O_APPEND write. The
// file is never rewritten or rotated here.
func appendDrainLog(now time.Time, ended, stamp string) error {
	dir, err := seatStateDir()
	if err != nil {
		return err
	}
	if err := makeStateDir(dir); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(dir, drainLogFile), os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	line := now.UTC().Format("2006-01-02T15:04:05Z") + " ended=" + ended + " stamp=" + stamp + "\n"
	_, werr := f.WriteString(line)
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	return werr
}

// ---- unread summary ----

// summaryItem is one waiting message as the summary sees it. Env is nil for a
// message the shim cannot decode; it is counted, never touched.
type summaryItem struct {
	Tier string
	Seq  uint64
	Env  *Envelope
	// InheritedFrom names the predecessor whose mail this is, set on an item
	// peeked from the inherited durable so a flag on it is not read as addressed
	// to this seat.
	InheritedFrom string
}

// flagged is a waiting message that likely needs an answer.
type flagged struct {
	Tier         string   `json:"tier"`
	Sequence     uint64   `json:"sequence"`
	MessageID    string   `json:"message_id"`
	Sender       string   `json:"sender"`
	Performative string   `json:"performative"`
	Reasons      []string `json:"reasons"`
	Excerpt      string   `json:"excerpt"`
	// InheritedFrom is set when the message is a predecessor's (localinherit.go).
	InheritedFrom string `json:"inherited_from,omitempty"`
}

type inboxSummary struct {
	Total          int                 `json:"total"`
	BySender       map[string]int      `json:"by_sender"`
	ByPerformative map[string]int      `json:"by_performative"`
	Flagged        []flagged           `json:"flagged"`
	Sequences      map[string][]uint64 `json:"sequences"`
	Undecodable    int                 `json:"undecodable,omitempty"`
}

// answerPerformatives are the verbs that ask the reader for something.
var answerPerformatives = map[string]bool{"REQUEST": true, "FAILURE": true, "QUERY": true}

// custodyRE and awaitsRE are deliberately plain: they catch the phrasings the
// fleet actually uses ("holding for director instructions", "I hold custody of
// the findings") and err toward flagging. A false flag costs one read; a
// missed one is the defect this tool exists for.
var (
	custodyRE = regexp.MustCompile(`(?i)\bcustody\b`)
	awaitsRE  = regexp.MustCompile(`(?i)\b(await(s|ing)?|waiting (on|for)|holding for|blocked on|need(s)? (your|a) (reply|answer|decision|go-ahead))\b[^.\n]{0,40}\b(reply|replies|response|answer|instructions?|decision|go-ahead|director|you|operator)\b`)
)

func senderLabel(e *Envelope) string {
	id := e.Sender.AgentID
	if id == "" {
		id = "(unknown)"
	}
	if e.Sender.Workspace != "" {
		return id + "@" + e.Sender.Workspace
	}
	return id
}

func excerpt(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "..."
}

// flagReasons says why a message likely needs an answer, or nothing.
func flagReasons(e *Envelope) []string {
	var why []string
	if answerPerformatives[e.Performative] {
		why = append(why, "performative "+e.Performative)
	}
	if e.ReplyBy != "" {
		why = append(why, "reply_by "+e.ReplyBy)
	}
	if custodyRE.MatchString(e.Content.Data) {
		why = append(why, "holds custody")
	}
	if awaitsRE.MatchString(e.Content.Data) {
		why = append(why, "awaits a reply")
	}
	return why
}

// summarize is the pure half of inbox_summary: counts, flags, and sequences
// from the waiting messages. Sequences come out oldest first per tier.
func summarize(items []summaryItem) inboxSummary {
	s := inboxSummary{
		BySender:       map[string]int{},
		ByPerformative: map[string]int{},
		Flagged:        []flagged{},
		Sequences:      map[string][]uint64{},
	}
	sort.SliceStable(items, func(i, j int) bool {
		if ri, rj := tierRank(items[i].Tier), tierRank(items[j].Tier); ri != rj {
			return ri < rj
		}
		return items[i].Seq < items[j].Seq
	})
	for _, it := range items {
		s.Total++
		s.Sequences[it.Tier] = append(s.Sequences[it.Tier], it.Seq)
		if it.Env == nil {
			s.Undecodable++
			continue
		}
		s.BySender[senderLabel(it.Env)]++
		s.ByPerformative[it.Env.Performative]++
		if why := flagReasons(it.Env); len(why) > 0 {
			s.Flagged = append(s.Flagged, flagged{
				Tier: it.Tier, Sequence: it.Seq, MessageID: it.Env.MessageID,
				Sender: senderLabel(it.Env), Performative: it.Env.Performative,
				Reasons: why, Excerpt: excerpt(it.Env.Content.Data, 160),
				InheritedFrom: it.InheritedFrom,
			})
		}
	}
	return s
}

// peekWaiting reads the messages waiting on a durable without consuming them.
// It takes the durable's filter and ack floor from its state, then reads the
// stream from just past the floor through a throwaway ephemeral pull consumer
// (no acks, memory storage, deleted afterwards). The durable itself is only
// inspected, so its FIFO cursor and its ack-pending set do not move. An
// ordered consumer is not used: its no-wait fetch starts over on every call,
// so a paging loop reads the same messages again.
//
// It reads to the end of the stream (bounded by limit), not to the durable's
// count of what is waiting. The waiting set is not always a prefix of the
// stream above the floor: a message acked out of order above the floor is
// consumed, and stopping at the count would list it and leave out the newest
// waiting mail. Reading to the end lists every waiting message; any excess
// over the count is reported as maybeConsumed, because the durable does not
// expose which listed messages those are.
func peekWaiting(ctx context.Context, js jetstream.JetStream, cons jetstream.Consumer, tier string, limit int) (items []summaryItem, expected uint64, maybeConsumed int, err error) {
	info, err := cons.Info(ctx)
	if err != nil {
		return nil, 0, 0, err
	}
	expected = info.NumPending + uint64(info.NumAckPending)
	if expected == 0 {
		return nil, 0, 0, nil
	}
	filters := info.Config.FilterSubjects
	if info.Config.FilterSubject != "" {
		filters = []string{info.Config.FilterSubject}
	}
	cfg := jetstream.ConsumerConfig{
		Name:              "peek_" + newInstanceID(),
		DeliverPolicy:     jetstream.DeliverByStartSequencePolicy,
		OptStartSeq:       info.AckFloor.Stream + 1,
		AckPolicy:         jetstream.AckNonePolicy,
		MemoryStorage:     true,
		InactiveThreshold: 30 * time.Second,
	}
	if len(filters) == 1 {
		cfg.FilterSubject = filters[0]
	} else {
		cfg.FilterSubjects = filters
	}
	oc, err := js.CreateConsumer(ctx, info.Stream, cfg)
	if err != nil {
		return nil, expected, 0, err
	}
	defer func() {
		dctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = js.DeleteConsumer(dctx, info.Stream, cfg.Name)
		cancel()
	}()
	// A bounded source lists none of what is past its end.
	defer func() { items = slices.DeleteFunc(items, func(i summaryItem) bool { return beyond(cons, i.Seq) }) }()
	var last uint64
	for len(items) < limit {
		batch, err := oc.FetchNoWait(limit - len(items))
		if err != nil {
			return items, expected, 0, err
		}
		added := 0
		for m := range batch.Messages() {
			var seq uint64
			if md, err := m.Metadata(); err == nil {
				seq = md.Sequence.Stream
			}
			if seq != 0 && seq <= last {
				continue // a repeat, never a new waiting message
			}
			last = seq
			var e Envelope
			it := summaryItem{Tier: tier, Seq: seq}
			if json.Unmarshal(m.Data(), &e) == nil {
				it.Env = &e
			}
			items = append(items, it)
			added++
		}
		if err := batch.Error(); err != nil && !errors.Is(err, jetstream.ErrNoMessages) {
			return items, expected, 0, err
		}
		if added == 0 {
			break // the end of the stream, or only repeats
		}
	}
	if uint64(len(items)) > expected {
		maybeConsumed = len(items) - int(expected)
	}
	return items, expected, maybeConsumed, nil
}

// summaryResult is inbox_summary's answer before shaping into JSON.
type summaryResult struct {
	Summary inboxSummary
	// Lane is the replies to open asks, listed ahead of the rest (lane.go).
	Lane     inboxLane
	Expected map[string]uint64
	Read     map[string]int
	// MaybeConsumed counts, per tier, listed messages beyond the durable's
	// own count of what is waiting: messages acked out of order above the
	// ack floor, which the summary cannot tell apart from waiting ones.
	MaybeConsumed map[string]int
	GlobalWarn    string
	// LocalWarn is a warning about the local side that does not fail the call: the
	// inherited source could not be read.
	LocalWarn string
	// ReadUnhandled lists delivered messages not yet in the handled ledger.
	ReadUnhandled []unhandledRow
	// Rejected are the ledger's rejected lines: envelopes the handled mode
	// could not key or trusted no further, reported and Termed.
	Rejected []handledEvent
}

// peekLocal peeks the local tier's waiting mail without acking: the own
// subject's durable and, for a role holder, the role subject's, as one source.
// A durable the broker no longer has is rebuilt once and read again
// (director#269). The items come back oldest first and cut to limit; the
// expected and maybe-consumed counts are not cut.
func (b *Bus) peekLocal(ctx context.Context, limit int) (items []summaryItem, expected uint64, maybe int, err error) {
	for _, role := range []bool{false, true} {
		c := b.consOf(role)
		if c == nil {
			continue
		}
		it, exp, may, perr := peekWaiting(ctx, b.js, c, "local", limit)
		if perr != nil {
			if ok, rerr := b.recoverLocalOn(ctx, role, perr); rerr != nil {
				perr = rerr
			} else if ok {
				it, exp, may, perr = peekWaiting(ctx, b.js, b.consOf(role), "local", limit)
			}
		}
		if perr != nil {
			return nil, 0, 0, perr
		}
		items = append(items, it...)
		expected += exp
		maybe += may
	}
	if b.consOf(true) != nil {
		sort.SliceStable(items, func(i, j int) bool { return items[i].Seq < items[j].Seq })
		if limit > 0 && len(items) > limit {
			items = items[:limit]
		}
	}
	return items, expected, maybe, nil
}

// peekLocalSources is peekLocal plus the inherited durable, for the cue's reads:
// the oldest waiting message and the waiting list cover inherited mail as the
// count does. Read-only; a failed inherited peek is left out and the own and role
// reads stand.
func (b *Bus) peekLocalSources(ctx context.Context, limit int) ([]summaryItem, uint64, int, error) {
	items, exp, maybe, err := b.peekLocal(ctx, limit)
	if err != nil {
		return nil, 0, 0, err
	}
	for _, src := range b.inheritSources() {
		if iitems, iexp, imaybe, ierr := peekWaiting(ctx, b.js, src.cons, "local", limit); ierr == nil {
			for i := range iitems {
				iitems[i].InheritedFrom = src.pred
			}
			items = append(items, iitems...)
			exp += iexp
			maybe += imaybe
		}
	}
	sort.SliceStable(items, func(i, j int) bool { return items[i].Seq < items[j].Seq })
	if limit > 0 && len(items) > limit {
		items = items[:limit]
	}
	return items, exp, maybe, nil
}

// summarizeInbox reads what is waiting on both tiers and summarizes it. It
// acks nothing.
func (b *Bus) summarizeInbox(ctx context.Context, limit int) (summaryResult, error) {
	res := summaryResult{Expected: map[string]uint64{}, Read: map[string]int{}, MaybeConsumed: map[string]int{}}
	items, exp, maybe, err := b.peekLocal(ctx, limit)
	if err != nil {
		return res, fmt.Errorf("local inbox summary: %w", err)
	}
	res.Expected["local"], res.Read["local"] = exp, len(items)
	if maybe > 0 {
		res.MaybeConsumed["local"] = maybe
	}
	all := items
	for _, src := range b.inheritSources() {
		// Inherited durables are one more source after local, counted under
		// their own name.
		iitems, iexp, imaybe, ierr := peekWaiting(ctx, b.js, src.cons, "local", limit)
		if ierr != nil {
			res.LocalWarn = fmt.Sprintf("inherited inbox summary failed: %v", ierr)
			continue
		}
		res.Expected["inherited"] += iexp
		res.Read["inherited"] += len(iitems)
		if imaybe > 0 {
			res.MaybeConsumed["inherited"] += imaybe
		}
		for i := range iitems {
			iitems[i].InheritedFrom = src.pred
		}
		all = append(all, iitems...)
	}
	if b.globalCfg != nil {
		g, gerr := b.globalReady(ctx)
		if gerr != nil {
			res.GlobalWarn = gerr.Error()
		} else {
			gitems, gexp, gmaybe, gerr := peekWaiting(ctx, g.js, g.cons(), "global", limit)
			if gerr != nil {
				ok, rerr := g.recover(ctx, gerr, b.self.AgentID, b.instance)
				if rerr != nil {
					gerr = rerr
				} else if ok {
					gitems, gexp, gmaybe, gerr = peekWaiting(ctx, g.js, g.cons(), "global", limit)
				}
			}
			if gerr != nil {
				res.GlobalWarn = fmt.Sprintf("global inbox summary failed: %v", gerr)
			}
			res.GlobalWarn = joinWarn(res.GlobalWarn, g.takeNotice())
			// Leave out what the filter will drop on the next drain. Count
			// the worst case against the messages the durable no longer
			// counts first (acked above the floor), as the cue's count does.
			gitems, left := g.leaveOutForeign(ctx, gitems)
			if m := min(left, gmaybe); m > 0 {
				gmaybe -= m
				left -= m
			}
			gexp -= min(uint64(left), gexp)
			res.Expected["global"], res.Read["global"] = gexp, len(gitems)
			if gmaybe > 0 {
				res.MaybeConsumed["global"] = gmaybe
			}
			all = append(all, gitems...)
		}
	}
	if b.handled != nil {
		// Delivered and unrecorded messages are the session's own to finish.
		// They get their own section and are not counted as waiting.
		res.ReadUnhandled = b.handled.unhandled()
		res.Rejected = b.handled.rejected()
		held := map[string]bool{}
		for _, r := range res.ReadUnhandled {
			held[fmt.Sprintf("%s/%d", r.Tier, r.Seq)] = true
		}
		unread := all[:0:0]
		for _, it := range all {
			if !held[fmt.Sprintf("%s/%d", it.Tier, it.Seq)] {
				unread = append(unread, it)
			}
		}
		all = unread
	}
	res.Lane = loadLane(all, time.Now())
	res.Summary = summarize(all)
	return res, nil
}
