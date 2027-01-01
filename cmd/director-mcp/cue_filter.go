package main

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

// The cue wakes a seat for mail it will read. With the FOR filter on, a global
// message the filter will drop is not mail the seat is handed, so the cue's
// count leaves it out (director#572). The count is read from consumer state and
// carries no message bodies, so the cue looks at what waits the way
// peekWaiting does for inbox_summary: an ephemeral AckNone consumer that
// starts above the durable's ack floor and is deleted afterwards. The durable's
// acks, redelivery and counts do not move, and the leaf class's grants already
// allow the sequence (cuefilter_peek_grant_test.go).
//
// The decision is the filter's own, forFilter.decideOff, the one dropForeign
// acts on, so the cue cannot count a message the filter would deliver as
// dropped. Every doubt counts the message: a peek that fails, a message that
// does not decode, a roster read that fails, an ambiguous FOR line, and a peek
// that returns its whole limit, since that peek may have stopped short of what
// waits and cannot say which listed messages are still unacked.
// One exception: when the roster read is late, the last complete roster may leave
// out a message it places on another seat (saved_roster.go).
//
// Cost on the 2 s poll: nothing is read with the filter off, or while the
// global tier has nothing unacked. While it does, one peek is made, and its
// result is reused while the durable's position (waiting count, ack floor and
// delivered sequence) is unchanged, for at most cueFilterReuse. An uncached
// peek also reads the roster once for each listed message with a well-formed FOR
// line that names no seat here, up to cueFilterPeekMax (1000) reads. A message with
// no FOR line, an ambiguous one, or one that names this seat, reads no roster.

// cueFilterPeekMax is how many waiting messages the cue's peek reads. It is above
// any inbox a seat holds in practice, so a dropped-only inbox of a few hundred
// is counted in full; past it the count falls back to the durable's own number.
// A var so a test can set the bound small.
var cueFilterPeekMax = 1000

// cueFilterReuse bounds how long one peek's result is reused for an unchanged
// durable position. The roster the filter reads can change with no change to
// the durable, so the reuse ends on its own.
const cueFilterReuse = 30 * time.Second

// cueFilterNow is the clock the peek's reuse reads. Production keeps time.Now;
// a test sets it to its own clock so it can move past a poll without waiting.
// It is a package variable, so a test that swaps it must not run in parallel.
var cueFilterNow = time.Now

type cueFilterKey struct{ waiting, ackFloor, delivered uint64 }

// cueFilterCache is the last peek's result for a durable position.
type cueFilterCache struct {
	mu    sync.Mutex
	ok    bool
	key   cueFilterKey
	at    time.Time
	drops uint64
	// reason is the branch that stored the entry: "peek_full" (a full-limit peek, a
	// doubt), "maybe_consumed" (a clean peek whose maybeConsumed lowering cancelled a
	// drop), or "" (clean). counted says the cue poll has already counted that reason
	// for this entry. Both only feed the cueDoubts counters; nothing reads them to
	// decide a count, a cue or an expiry.
	reason  string
	counted bool
}

const (
	reasonPeekFull      = "peek_full"
	reasonMaybeConsumed = "maybe_consumed"
)

func (c *cueFilterCache) get(k cueFilterKey, now time.Time) (uint64, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ok && c.key == k && now.Sub(c.at) < cueFilterReuse {
		return c.drops, true
	}
	return 0, false
}

// hit is get for the cue's counted read. It returns the entry's stored reason, and
// first is true for the one counted hit that finds the reason not yet counted: a
// later counted hit on the same entry gets first false.
func (c *cueFilterCache) hit(k cueFilterKey, now time.Time) (drops uint64, ok bool, reason string, first bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ok && c.key == k && now.Sub(c.at) < cueFilterReuse {
		first = !c.counted
		c.counted = true
		return c.drops, true, c.reason, first
	}
	return 0, false, "", false
}

// putReason is put for an answer with a reason; counted is true when the cue poll
// that stored it counted the reason itself.
func (c *cueFilterCache) putReason(k cueFilterKey, now time.Time, drops uint64, reason string, counted bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ok, c.key, c.at, c.drops, c.reason, c.counted = true, k, now, drops, reason, counted
}

func (c *cueFilterCache) put(k cueFilterKey, now time.Time, drops uint64) {
	c.putReason(k, now, drops, "", false)
}

// cueDoubts counts the doubts the cue's poll met, by reason, since this shim
// started. Reads by the presence beat and by the drain are not counted, but the
// reason a beat's entry was stored for is counted once, by the first poll that hits
// it. It is a diagnostic: nothing reads it to decide a count, a cue or a cache. A
// counted hit on a stored entry moves at most one key; one peek can move
// maybe_consumed and a roster key together. saved_roster is the one key that is
// not a doubt: it counts the peeks where the saved roster left a message out.
type cueDoubts struct {
	peekError atomic.Uint64 // the peek failed, so the durable's whole number was counted
	peekFull  atomic.Uint64 // the peek returned cueFilterPeekMax or more, so the whole number was counted
	// cachedDoubt counts the cue's reads that were answered from the stored count
	// of an earlier doubt, with no peek: the answer is the doubt's, and none of the
	// three reasons above fires for it.
	cachedDoubt atomic.Uint64
	// roster_*: the peek ran and a message was delivered because the roster could not
	// place it. One count per peek: roster_deadline when the shared read deadline had
	// passed when any such doubt was taken (a slow read fails every later one),
	// roster_unread otherwise (the roster could not be read, or did not place the name).
	rosterDeadline atomic.Uint64
	rosterUnread   atomic.Uint64
	// maybeConsumed counts peeks where the durable's own number of listed-but-no-longer-counted
	// messages cancelled drops the peek had found (the lowering of uncertain drops).
	maybeConsumed atomic.Uint64
	// savedRoster counts peeks where the read was late and the saved roster left a
	// message out (saved_roster.go).
	savedRoster atomic.Uint64
}

// snapshot is the counters as inbox_summary shows them.
func (d *cueDoubts) snapshot() map[string]uint64 {
	return map[string]uint64{
		"peek_error":      d.peekError.Load(),
		"peek_full":       d.peekFull.Load(),
		"roster_deadline": d.rosterDeadline.Load(),
		"roster_unread":   d.rosterUnread.Load(),
		"maybe_consumed":  d.maybeConsumed.Load(),
		"cached_doubt":    d.cachedDoubt.Load(),
		"saved_roster":    d.savedRoster.Load(),
	}
}

// leaveOutDropped is the global tier's count with the messages the filter will
// drop taken out. It never returns more than the count it was given.
func leaveOutDropped(ctx context.Context, c tierCounts) uint64 {
	if c.g == nil {
		return c.global
	}
	return leaveOutDroppedIn(ctx, c, &c.g.cueDrop, nil, false)
}

// leaveOutDroppedCounting is leaveOutDropped for the cue's poll alone (reached from
// busCueSource.count through its own tier read, pendingTiersFor): it also counts the doubts it meets in cueDoubts. The
// presence beat reads the same slot through pendingTiers (samplePending, and
// deliverableNow) and does not count, so a figure in cueDoubts is the poll's.
func leaveOutDroppedCounting(ctx context.Context, c tierCounts) uint64 {
	if c.g == nil {
		return c.global
	}
	return leaveOutDroppedIn(ctx, c, &c.g.cueDrop, nil, true)
}

// leaveOutDroppedIn is leaveOutDropped over a stored-count slot of the caller's
// own, and over the messages the caller holds. The cue and the drain each have a
// slot, because their counts mean different things: the cue counts what waits,
// the drain what waits after the call's own hold, and a key from one is not a
// key for the other (director#733). A held message is in the caller's reply, so
// it is never counted as a drop here: the caller takes it off once, as the hold.
// A count taken with a hold is neither read from nor stored in the slot, since
// the held set is not in the key.
func leaveOutDroppedIn(ctx context.Context, c tierCounts, slot *cueFilterCache, held map[uint64]struct{}, counted bool) uint64 {
	g := c.g
	if g == nil || g.forFilter == nil || c.global == 0 || c.ginfo == nil {
		return c.global
	}
	useSlot := len(held) == 0
	// The doubt counters are the cue poll's: counted is set by that caller alone. The
	// drain (its own slot) and the presence beat (the cue's slot, through
	// pendingTiers) do not count, so a doubt they meet never reads as the poll's. On
	// an entry the beat stored, the poll's first hit counts the stored reason and a
	// later hit on a full-limit entry counts cached_doubt. The drain's entries are in
	// its own slot, which the poll never reads.
	isCue := counted && slot == &g.cueDrop
	key := cueFilterKey{waiting: c.global, ackFloor: c.ginfo.AckFloor.Stream, delivered: c.ginfo.Delivered.Stream}
	now := cueFilterNow()
	var drops uint64
	ok := false
	if useSlot {
		if isCue {
			var reason string
			var first bool
			drops, ok, reason, first = slot.hit(key, now)
			if ok {
				// At most one key per counted hit. The first counted hit counts the reason the entry was
				// stored for (a beat's peek, or an earlier read's); a later counted hit
				// counts cached_doubt for a full-limit entry, and nothing for a clean one.
				switch {
				case first && reason == reasonPeekFull:
					g.cueDoubts.peekFull.Add(1)
				case first && reason == reasonMaybeConsumed:
					g.cueDoubts.maybeConsumed.Add(1)
				case !first && reason == reasonPeekFull:
					g.cueDoubts.cachedDoubt.Add(1)
				}
			}
		} else {
			drops, ok = slot.get(key, now)
		}
	}
	if !ok {
		pctx, cancel := context.WithTimeout(ctx, streamReadTimeout)
		defer cancel()
		items, _, maybeConsumed, err := peekWaiting(pctx, g.js, g.cons(), "global", cueFilterPeekMax)
		if err != nil {
			if isCue {
				g.cueDoubts.peekError.Add(1)
			}
			return c.global // a doubt: count it all, and read again next poll
		}
		if len(items) >= cueFilterPeekMax {
			// The peek returned its whole limit (cueFilterPeekMax, well above any
			// inbox a seat holds), so it may have stopped before the end of what
			// waits. That is a doubt, and a doubt cues: count the durable's own
			// number and cache it as no drops.
			if isCue {
				g.cueDoubts.peekFull.Add(1)
			}
			if useSlot {
				slot.putReason(key, now, 0, reasonPeekFull, isCue)
			}
			return c.global
		}
		// A message above the consumer's delivered sequence has not been handed out,
		// so it is certainly still waiting: a drop there counts for sure. Only a
		// message at or below it may have been acked above the floor, and
		// maybeConsumed, the listed messages the durable no longer counts, can only
		// be among those. Take the worst case over that uncertain set alone, so
		// the count is never too low and a dropped message that is plainly still
		// waiting is no longer cancelled by an unrelated acked one.
		var certain, uncertain uint64
		doubted := false       // a doubt of either kind below: the count is not stored
		rosterDoubted := false // a message was delivered only because the roster could not place it
		doubtedAtDeadline := false
		// One roster read for the whole list: a burst of N messages is one scan of
		// the presence rows, not N inside the one read deadline (I-685 item 8). A
		// read that fails is tried again by the next message, and once the deadline
		// has ended that try reads nothing (keepRoster).
		roster := rosterOnce(g.forFilter.roster)
		// The cue's slot, which the presence beat shares, may fall back to the
		// saved roster when the read is late; the drain's count does not.
		decide := func(ctx context.Context, e *Envelope) (bool, string, bool, bool, bool) {
			drop, text, doubt, off := g.forFilter.decideOff(ctx, e, roster)
			return drop, text, doubt, off, false
		}
		if slot == &g.cueDrop {
			decide = g.cueDecide()
		}
		usedSaved := false
		for _, it := range items {
			if it.Env == nil {
				continue // does not decode: delivered, so counted
			}
			if _, isHeld := held[it.Seq]; isHeld {
				continue // in the caller's reply: taken off once, by the caller's hold
			}
			drop, text, doubt, off, saved := decide(pctx, it.Env)
			usedSaved = usedSaved || saved
			if drop && off {
				// The cue leaves this message out, so no seat may drain it and send the
				// notice. Send it here (once per message); a notice that cannot be
				// sent leaves the mail counted, as the drain keeps it.
				if err := g.noticeOnce(pctx, it.Env, text, noticeCueBudget); err != nil {
					drop, doubted = false, true // not a roster doubt: no roster_* count
				}
			}
			if doubt {
				doubted, rosterDoubted = true, true
				if pctx.Err() != nil {
					doubtedAtDeadline = true // the shared read deadline had passed when the doubt was taken
				}
			}
			if drop {
				if it.Seq > c.ginfo.Delivered.Stream {
					certain++
				} else {
					uncertain++
				}
			}
		}
		lowered := uncertain > 0 && maybeConsumed > 0 // the lowering below cancels listed drops
		if isCue && lowered {
			g.cueDoubts.maybeConsumed.Add(1)
		}
		if uncertain > uint64(maybeConsumed) {
			uncertain -= uint64(maybeConsumed)
		} else {
			uncertain = 0
		}
		drops = certain + uncertain
		if usedSaved && isCue {
			g.cueDoubts.savedRoster.Add(1)
		}
		if rosterDoubted && isCue {
			if doubtedAtDeadline {
				g.cueDoubts.rosterDeadline.Add(1)
			} else {
				g.cueDoubts.rosterUnread.Add(1)
			}
		}
		if !doubted && useSlot {
			// A count that met a doubt is used for this poll only: the roster may
			// place the message by the next one, and the drain then drops it, so
			// keeping the count would hold the cue up for mail it will not hand
			// over (director#731).
			reason := ""
			if lowered {
				reason = reasonMaybeConsumed
			}
			at := now
			if usedSaved {
				// Kept briefly, and never past the saved roster's own age limit.
				keep := savedCountReuse
				if age, ok := g.saved.age(g.forFilter.now()); ok && savedRosterMaxAge-age < keep {
					keep = savedRosterMaxAge - age
				}
				at = now.Add(keep - cueFilterReuse)
			}
			slot.putReason(key, at, drops, reason, isCue)
		}
	}
	if drops >= c.global {
		return 0
	}
	return c.global - drops
}

// leaveOutForeign returns the listed global messages without the ones the filter
// will drop, and how many it left out. Every list of the global tier's waiting
// mail that a seat reads (inbox_summary, the class-aware cue) goes through it,
// so none shows or wakes for mail the next drain drops. With the filter off, or
// for a message that does not decode, nothing is left out. The decision is
// forFilter.decideOff, the one dropForeign and the cue's count act on.
func (g *globalTier) leaveOutForeign(ctx context.Context, items []summaryItem) ([]summaryItem, int) {
	if g == nil || g.forFilter == nil {
		return items, 0
	}
	return g.leaveOut(ctx, items, func(ctx context.Context, e *Envelope) (bool, string, bool, bool, bool) {
		drop, text, doubt, off := g.forFilter.decideOff(ctx, e, g.forFilter.roster)
		return drop, text, doubt, off, false
	})
}

// leaveOutForeignForCue is leaveOutForeign for a list that wakes or describes a
// wake, which may fall back to the saved roster (saved_roster.go).
func (g *globalTier) leaveOutForeignForCue(ctx context.Context, items []summaryItem) ([]summaryItem, int) {
	if g == nil || g.forFilter == nil {
		return items, 0
	}
	return g.leaveOut(ctx, items, g.cueDecide())
}

func (g *globalTier) leaveOut(ctx context.Context, items []summaryItem, decide func(context.Context, *Envelope) (bool, string, bool, bool, bool)) ([]summaryItem, int) {
	kept := make([]summaryItem, 0, len(items))
	// One deadline for every notice the list sends. A bus that is slow to acknowledge
	// a publish costs the list noticeCueBudget once, not once per off-roster message:
	// when it runs out, the later messages stay in the list (the memo has not seen them
	// either), which is safe, and the cue's tick keeps its own deadline.
	nctx, cancel := context.WithTimeout(ctx, noticeCueBudget)
	defer cancel()
	for _, it := range items {
		if it.Env != nil {
			if drop, text, _, off, _ := decide(ctx, it.Env); drop {
				// A list that hides off-roster mail sends the notice too, so no path
				// that leaves the mail out leaves the director untold.
				if !off || g.noticeOnce(nctx, it.Env, text, noticeCueBudget) == nil {
					continue
				}
			}
		}
		kept = append(kept, it)
	}
	return kept, len(items) - len(kept)
}

// onlyDroppedWaits reports that every waiting global message at or below last is
// one the FOR filter drops, by listing them. sure is false when it could not
// decide: an unreadable or short list, or a notice that cannot be sent, which
// keeps the message for the seat. Unacked mail and a message that does not
// decode are the seat's. When only, kept is what was listed.
func (g *globalTier) onlyDroppedWaits(ctx context.Context, ci *jetstream.ConsumerInfo, last uint64) (kept keptDrops, only, sure bool) {
	if g.forFilter == nil || ci.NumAckPending != 0 {
		return kept, false, true
	}
	kept = keptDrops{envs: map[uint64]*Envelope{}, recheck: g.stillDropped}
	pctx, cancel := context.WithTimeout(ctx, streamReadTimeout)
	defer cancel()
	items, _, _, err := peekWaiting(pctx, g.js, g.cons(), "global", cueFilterPeekMax)
	if err != nil || len(items) >= cueFilterPeekMax || uint64(len(items)) < ci.NumPending {
		return kept, false, false
	}
	roster := rosterOnce(g.forFilter.roster)
	for _, it := range items {
		if it.Seq > last {
			continue // arrived after the head was read: not covered anyway
		}
		if it.Env == nil {
			return kept, false, true
		}
		drop, text, doubt, off := g.forFilter.decideOff(pctx, it.Env, roster)
		if !drop {
			return kept, false, !doubt
		}
		if off && g.noticeOnce(pctx, it.Env, text, noticeCueBudget) != nil {
			return kept, false, false
		}
		kept.envs[it.Seq] = it.Env
	}
	return kept, true, true
}

// stillDropped reports that the filter still drops every one of envs, on a fresh
// read of the roster. A doubt delivers, so it answers false.
func (g *globalTier) stillDropped(ctx context.Context, envs []*Envelope) bool {
	if g.forFilter == nil {
		return false
	}
	pctx, cancel := context.WithTimeout(ctx, streamReadTimeout)
	defer cancel()
	roster := rosterOnce(g.forFilter.roster)
	for _, e := range envs {
		drop, text, _, off := g.forFilter.decideOff(pctx, e, roster)
		if !drop || (off && g.noticeOnce(pctx, e, text, noticeCueBudget) != nil) {
			return false
		}
	}
	return true
}
