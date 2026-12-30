package main

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

// The foreign sweep (I-1248, director#843).
//
// The FOR filter acks mail for another seat, but only inside a pull
// (dropForeign, from fetchOne and pullNoWait). The cue leaves that mail out of
// its count on purpose (cue_filter.go), so an idle seat is never woken for it,
// never pulls, and the mail stays unacked on its durable without limit.
//
// The sweep is the shim's own pull of that mail, on the heartbeat. It acts only
// when it can prove the whole waiting set foreign:
//
//   - the peek (the cue's own, peekWaiting) read without error, returned fewer
//     than cueFilterPeekMax messages, and every message decodes;
//   - decideOff says drop for every one of them. A message the filter would
//     deliver, or would deliver for want of a roster, is a doubt, and a doubt
//     means no sweep on that tick.
//
// It then pulls what the peek showed, no more, and acks each message through
// dropForeign, the ack and the log line the next drain would make, with the
// off-roster notice first where the message names a seat no row answers to.
// Every message is decided over the one roster read the peek used. A message
// that is not dropped on the pull, or whose notice could not be sent, is Nak'd
// at once and left for the seat. The pull is bounded by the peeked set, not by
// its count: the peek lists every message above the ack floor, including one the
// durable will not hand out (ack-pending after a DoubleAck that did not confirm,
// or acked above an unmoved floor), and the pull fills that slot with whatever
// is next. A pulled message whose stream sequence the peek did not list is
// Nak'd without a decision. Mail that arrives after the peek is therefore not
// acked on this tick: it waits for the next tick or the seat's drain.
//
// The sweep runs on the heartbeat ahead of the seat's own presence write, so one
// tick is bounded (director#861 review): it pulls at most foreignSweepMax
// messages, and it stops deciding foreignSweepBudget after the peek. Whatever it
// does not reach is Nak'd and left for the next tick. The one roster read
// (a presence scan) is made in the peek loop, before any pull, when decideOff
// reaches a message that names only other seats. So a tick pays that scan
// whether or not it pulls: a tick that finds foreign mail ahead of mail for the
// seat pays it and pulls nothing. A tick that does pull adds at most
// foreignSweepMax acks, inside the budget.
var (
	foreignSweepMax    = 100
	foreignSweepBudget = 5 * time.Second
)

// foreignSweepAfterPeek is a test seam: it runs between the sweep's peek and its
// pull, where mail can arrive that the peek did not see.
var foreignSweepAfterPeek func()

// sweepForeignTick acks the global mail the FOR filter proves foreign, so an
// idle seat does not hold other seats' mail unacked. It returns how many
// messages it acked. It does nothing with the global tier or the filter off.
func (b *Bus) sweepForeignTick(ctx context.Context, logf func(string, ...any)) int {
	if b.globalCfg == nil {
		return 0
	}
	b.globalMu.Lock()
	g := b.global
	b.globalMu.Unlock()
	n, err := g.sweepForeign(ctx)
	if err != nil && logf != nil && ctx.Err() == nil {
		logf("foreign sweep: %v", err)
	}
	return n
}

func (g *globalTier) sweepForeign(ctx context.Context) (int, error) {
	if g == nil || g.forFilter == nil {
		return 0, nil
	}
	pctx, cancel := context.WithTimeout(ctx, streamReadTimeout)
	defer cancel()
	items, _, _, err := peekWaiting(pctx, g.js, g.cons(), "global", cueFilterPeekMax)
	if err != nil || len(items) == 0 || len(items) >= cueFilterPeekMax {
		return 0, err // a doubt, or nothing waiting
	}
	roster := rosterOnce(g.forFilter.roster)
	peeked := make(map[uint64]bool, len(items))
	for _, it := range items {
		if it.Seq == 0 {
			return 0, nil // a message whose stream sequence is unknown cannot be matched to the pull
		}
		peeked[it.Seq] = true
		if it.Env == nil {
			return 0, nil // does not decode: the seat's drain terminates it
		}
		if drop, _, _, _ := g.forFilter.decideOff(pctx, it.Env, roster); !drop {
			return 0, nil // deliverable, or delivered only for want of a roster
		}
	}
	if foreignSweepAfterPeek != nil {
		foreignSweepAfterPeek()
	}
	before := g.forDrops.Load()
	want := len(items)
	if want > foreignSweepMax {
		want = foreignSweepMax
	}
	batch, err := g.cons().FetchNoWait(want)
	if err != nil {
		return 0, err
	}
	sctx, scancel := context.WithTimeout(ctx, foreignSweepBudget)
	defer scancel()
	for m := range batch.Messages() {
		if sctx.Err() != nil {
			_ = m.Nak() // out of time: left for the next tick
			continue
		}
		var seq uint64
		if md, merr := m.Metadata(); merr == nil {
			seq = md.Sequence.Stream
		}
		if !peeked[seq] {
			_ = m.Nak() // not in the peek: a late message that took the slot of one the durable would not hand out
			continue
		}
		var e Envelope
		if json.Unmarshal(m.Data(), &e) != nil {
			_ = m.Nak() // left for the seat's drain
			continue
		}
		if g.dropForeignWith(sctx, m, &e, seq, roster) {
			continue
		}
		_ = m.Nak() // not proven foreign now, or its notice was not sent: the seat's
	}
	if berr := batch.Error(); berr != nil && !errors.Is(berr, jetstream.ErrNoMessages) {
		return int(g.forDrops.Load() - before), berr
	}
	return int(g.forDrops.Load() - before), nil
}
