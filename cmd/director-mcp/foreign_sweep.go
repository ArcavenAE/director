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
// It then pulls the waiting messages and acks each through dropForeign, the
// ack and the log line the next drain would make, with the off-roster notice
// first where the message names a seat no row answers to. A message that
// arrives between the peek and the pull and is not dropped is Nak'd at once
// and left for the seat, and so is one whose notice could not be sent.

// foreignSweepSlack is how many messages past the peek's count the pull asks for,
// so mail that arrived after the peek is met and decided by dropForeign (acked if
// proven foreign, Nak'd if not) and not left unseen behind the peeked set.
const foreignSweepSlack = 16

// The sweep runs on the heartbeat ahead of the seat's own presence write, so one
// tick must not run long (director#861 review). It pulls at most foreignSweepMax
// messages and stops pulling foreignSweepBudget after the peek; what it does not
// reach is left for the next tick. Declared here and applied in the fix commit.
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
	for _, it := range items {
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
	batch, err := g.cons().FetchNoWait(len(items) + foreignSweepSlack)
	if err != nil {
		return 0, err
	}
	for m := range batch.Messages() {
		var e Envelope
		if json.Unmarshal(m.Data(), &e) != nil {
			_ = m.Nak() // left for the seat's drain
			continue
		}
		var seq uint64
		if md, merr := m.Metadata(); merr == nil {
			seq = md.Sequence.Stream
		}
		if g.dropForeign(ctx, m, &e, seq) {
			continue
		}
		_ = m.Nak() // not proven foreign now, or its notice was not sent: the seat's
	}
	if berr := batch.Error(); berr != nil && !errors.Is(berr, jetstream.ErrNoMessages) {
		return int(g.forDrops.Load() - before), berr
	}
	return int(g.forDrops.Load() - before), nil
}
