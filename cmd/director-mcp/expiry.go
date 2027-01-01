package main

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

// The inbox stream drops mail past its max age whether or not the seat has
// read it, and a poll that finds nothing says "silence, not failure"
// (aae-orc-t77rr). expiryWatch lets that poll tell "no mail" from "the stream
// aged past what this seat last read".
//
// It compares the seat's read position with the stream's first sequence. The
// position is the later of pos and the stream's last sequence when all of the
// seat's durables were last seen with nothing waiting. pos is the lowest
// delivered stream sequence among them as of the last look, and it moves only
// after that look compared it with the first sequence: a delivery made since
// cannot hide a gap before it. A gap a look finds is kept until the next poll
// reports it, with mail or without. The delivered sequence alone moves only
// when the seat gets mail of its own, so a caught-up seat was warned once other
// seats' traffic aged out (director#875). Mail inside the gap is gone and
// cannot be counted, and the gap also holds other seats' mail, so the signal
// says "may have" and never gives a count. It is reported once per gap: a
// later, wider gap reports again.
type expiryWatch struct {
	mu       sync.Mutex
	reported uint64 // the first sequence the last report was made against
	caughtUp uint64 // the stream's last sequence when nothing was waiting; in memory only
	pos      uint64 // the delivered sequence passed by the last look; in memory only
	seeded   bool   // pos has been set for this stream
	// lost holds the gaps looks found and no poll has reported. lostShut keeps
	// the next gap apart from the last, which is of a stream since made again.
	lost     []lostGap
	lostShut bool
	maxAge   time.Duration // the stream's, as of the last look, for a report
	// dropped is how far mail was covered because all that waited was mail the
	// FOR filter drops. It is kept apart from caughtUp since the filter's answer
	// can change, and then it is taken back.
	dropped uint64
	// kept is the dropped mail that dropped stands for, at most cueFilterPeekMax
	// messages, and recheck asks the filter about it again (settle). Both are in
	// memory only, so a restarted process has no record and covers nothing.
	kept     map[uint64]*Envelope
	recheck  func(context.Context, []*Envelope) bool
	covers   uint64    // counts changes to kept, so a slow recheck can tell
	adopted  uint64    // counts inherited durables taken on
	created  time.Time // when the stream was made; a new one numbers from 1, a restored one may not
	changes  uint64    // counts changes of created, so a slow look can tell
	nextList time.Time // the waiting mail is not listed for dropped mail before this
}

// lostGap is sequences from to first-1, gone past the position past.
type lostGap struct{ from, first, past uint64 }

// listRetry is how soon a listing that failed is tried again.
const listRetry = 5 * time.Second

// streamHead is what the check needs of a stream. The position is the last
// sequence of a head read before the consumer, so mail that arrives after that
// read is not covered. Mail can also expire between the two reads and then
// show as not waiting, so seen reads the head again before it moves.
type streamHead struct {
	first, last uint64
	maxAge      time.Duration
	created     time.Time
	gen         uint64 // the count sync gave this head; 0 where none was taken
}

func readStreamHead(ctx context.Context, js jetstream.JetStream, name string) (streamHead, error) {
	st, err := js.Stream(ctx, name)
	if err != nil {
		return streamHead{}, err
	}
	si, err := st.Info(ctx)
	if err != nil {
		return streamHead{}, err
	}
	return headOf(si), nil
}

// readStreamHeadOnce is the head in one STREAM.INFO: the request js.Stream
// makes is the one read.
func readStreamHeadOnce(ctx context.Context, js jetstream.JetStream, name string) (streamHead, error) {
	rctx, cancel := context.WithTimeout(ctx, streamReadTimeout)
	defer cancel()
	st, err := js.Stream(rctx, name)
	if err != nil {
		return streamHead{}, err
	}
	return headOf(st.CachedInfo()), nil
}

func headOf(si *jetstream.StreamInfo) streamHead {
	return streamHead{first: si.State.FirstSeq, last: si.State.LastSeq, maxAge: si.Config.MaxAge, created: si.Created}
}

// check is one tier's read on an empty poll, over every durable the seat reads
// there: it reports a gap, then records whether the seat is caught up, which is
// when nothing waits on any of them. A failed read says nothing.
func (w *expiryWatch) check(ctx context.Context, js jetstream.JetStream, stream string, cons ...jetstream.Consumer) string {
	return w.checkFrom(ctx, js, stream, w.adoptions(), true, cons...)
}

// checkFrom is check for a caller that read adoptions before it listed the
// durables, so one adopted after the list is not covered. Without report the
// look records a gap and leaves it for an empty poll.
func (w *expiryWatch) checkFrom(ctx context.Context, js jetstream.JetStream, stream string, adopted uint64, report bool, cons ...jetstream.Consumer) string {
	for _, c := range cons {
		if c == nil {
			return ""
		}
	}
	if len(cons) == 0 || js == nil {
		return ""
	}
	since := w.streamChanges()
	h, err := readStreamHead(ctx, js, stream)
	if err != nil {
		return ""
	}
	h.gen = w.sync(h.created, since)
	var infos []*jetstream.ConsumerInfo
	for _, c := range cons {
		ci, err := c.Info(ctx)
		if err != nil {
			return ""
		}
		infos = append(infos, ci)
	}
	delivered, waiting := lowestDelivered(infos), false
	for _, ci := range infos {
		waiting = waiting || ci.NumPending != 0 || ci.NumAckPending != 0
	}
	reread := func() (streamHead, error) { return readStreamHeadOnce(ctx, js, stream) }
	looked := w.look(ctx, h, delivered, adopted, waiting, reread)
	note := ""
	if report {
		note = w.take(stream, h.maxAge)
	}
	// An unfinished look has not compared the gap, so nothing is covered.
	if !waiting && looked {
		w.seen(h, delivered, adopted, false, reread)
	}
	return note
}

// look compares the position with the stream's first sequence, records a gap,
// and only then moves pos to delivered. h was read before delivered. Mail can
// expire between the two reads and a later message be delivered, so the first
// sequence is read again when delivered has moved. It answers false, with pos
// unmoved, when it could not finish.
func (w *expiryWatch) look(ctx context.Context, h streamHead, delivered, adopted uint64, waiting bool, reread func() (streamHead, error)) bool {
	w.mu.Lock()
	moved := w.seeded && delivered > w.pos
	w.mu.Unlock()
	if moved {
		after, err := reread()
		if err != nil || !after.created.Equal(h.created) {
			return false
		}
		h.first = after.first
	}
	w.mu.Lock()
	if !w.stale(h) {
		w.maxAge = h.maxAge
	}
	w.mu.Unlock()
	if !w.settle(ctx, h, waiting) {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.adopted != adopted || w.stale(h) {
		return false // the durables or the stream read are not the seat's now
	}
	w.record(h.created, h.first, delivered)
	return true
}

// seed sets the position before the first look: where a new durable starts, or
// a predecessor's floor. Only the first call for a stream counts.
func (w *expiryWatch) seed(pos uint64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.seeded {
		w.pos, w.seeded = pos, true
	}
}

// record keeps the gap before first, if any, and then moves pos to delivered.
// A head of a stream made again since records nothing: it would silence the new
// stream's losses. The caller holds mu.
func (w *expiryWatch) record(created time.Time, first, delivered uint64) {
	if w.stale(streamHead{created: created}) {
		return
	}
	if !w.seeded {
		w.pos, w.seeded = delivered, true
	}
	read := max(w.pos, w.caughtUp, w.dropped)
	if first > read+1 && first > w.reported {
		if n := len(w.lost); n > 0 && !w.lostShut {
			w.lost[n-1].first = first
		} else {
			w.lost = append(w.lost, lostGap{from: read + 1, first: first, past: read})
			w.lostShut = false
		}
		w.reported = first
	}
	w.pos = max(w.pos, delivered)
}

// lowestDelivered is the delivered sequence that is safe for every durable: a
// higher one says nothing about the subjects of the others.
func lowestDelivered(infos []*jetstream.ConsumerInfo) uint64 {
	low := infos[0].Delivered.Stream
	for _, ci := range infos[1:] {
		low = min(low, ci.Delivered.Stream)
	}
	return low
}

// streamChanges is read before a head, so sync can tell the head is from before
// a change.
func (w *expiryWatch) streamChanges() uint64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.changes
}

// sync forgets what is held about a stream that has been made again, except a
// loss not yet reported, which keeps its own numbers. It returns the count the
// head belongs to, which a later write checks: one stream replaced and then
// restored keeps its old creation time.
func (w *expiryWatch) sync(created time.Time, since ...uint64) uint64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	if created.IsZero() {
		return 0
	}
	// A head read before the last change is a slow look's and is left alone,
	// with a count that no write accepts. An older time alone is not: a stream
	// restored from a backup keeps its own.
	for _, s := range since {
		if s != w.changes {
			return ^uint64(0)
		}
	}
	if created.Equal(w.created) {
		return w.changes
	}
	w.changes++
	if !w.created.IsZero() {
		w.reported, w.caughtUp, w.nextList = 0, 0, time.Time{}
		// Nothing of the new stream has been passed. One restored from a backup
		// may not number from 1.
		w.pos, w.seeded = 0, true
		w.lostShut = true
		w.forgetDrops()
	}
	w.created = created
	return w.changes
}

// adoptions is read before a look at the durables, so seen can tell that one
// was added since.
func (w *expiryWatch) adoptions() uint64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.adopted
}

// adopt takes the position back to floor when the seat takes on a predecessor's
// durable: a look made without it may have covered its mail. from, where given,
// is how far back pos goes. It is one step, so no look lands between its parts.
func (w *expiryWatch) adopt(floor uint64, from ...uint64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.caughtUp = min(w.caughtUp, floor)
	for _, p := range from {
		w.pos = min(w.pos, p)
	}
	w.adopted++
}

// behind reports whether the position is short of last.
func (w *expiryWatch) behind(last uint64) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return last > max(w.caughtUp, w.dropped)
}

// mayList reports whether the waiting mail may be listed again for dropped
// mail, at most once per cueFilterReuse: a listing makes a consumer. A failed
// listing shortens the wait (listFailed), and taking coverage back ends it
// (uncover), so the next look can list at once.
func (w *expiryWatch) mayList(now time.Time) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if now.Before(w.nextList) {
		return false
	}
	w.nextList = now.Add(cueFilterReuse)
	return true
}

// listFailed lets a listing that could not decide be tried again sooner.
func (w *expiryWatch) listFailed(now time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.nextList = now.Add(listRetry)
}

// uncover takes back what dropped mail covered, once something counts as
// waiting, and lets the next look list again.
func (w *expiryWatch) uncover() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.dropped != 0 {
		w.forgetDrops()
		w.nextList = time.Time{}
	}
}

// forgetDrops takes back the dropped coverage and its record. The caller holds mu.
func (w *expiryWatch) forgetDrops() {
	w.dropped, w.kept = 0, nil
	w.covers++
}

// settle asks the filter again about every kept message: the answer may have
// changed while it waited. Anything but all still dropped takes the coverage
// back, so the loss is reported. All still dropped makes it permanent only when
// nothing waits and it ends within h, the head the look read first: coverage
// past it came from a later look, or h is of a stream since made again, and
// either way that mail may still wait. While mail waits, the filter is asked
// only when the coverage is what hides a gap. It answers false when the coverage
// changed while it asked, so nothing is decided.
func (w *expiryWatch) settle(ctx context.Context, h streamHead, waiting bool) bool {
	w.mu.Lock()
	hides := h.first > max(w.pos, w.caughtUp)+1
	if w.dropped == 0 || w.stale(h) || (waiting && !hides) {
		w.mu.Unlock()
		return true
	}
	covers, recheck := w.covers, w.recheck
	envs := make([]*Envelope, 0, len(w.kept))
	for _, e := range w.kept {
		envs = append(envs, e)
	}
	w.mu.Unlock()
	still := recheck != nil && recheck(ctx, envs)
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.covers != covers || w.stale(h) {
		return false // changed meanwhile: the next look asks again
	}
	if still {
		if waiting || w.dropped > h.last {
			return true
		}
		w.caughtUp = max(w.caughtUp, w.dropped)
	}
	w.forgetDrops()
	return true
}

// seen moves the position to h.last, the dropped-mail one when byDrops, which
// takes the listed messages in kept. Without byDrops the dropped coverage does
// not count, since it is not permanent. The
// caller has found nothing of the seat's waiting after h was read. Mail that
// expired before that look shows as not waiting, so the head is read again, and
// the position does not move past a gap in it that has not been reported: that
// also covers a seat that sampled nothing for longer than the max age.
func (w *expiryWatch) seen(h streamHead, delivered, adopted uint64, byDrops bool, reread func() (streamHead, error), kept ...keptDrops) {
	if !w.behind(h.last) {
		return
	}
	after, err := reread()
	if err != nil || !after.created.Equal(h.created) {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.adopted != adopted || w.stale(h) {
		return
	}
	read := max(delivered, w.pos, w.caughtUp)
	if byDrops {
		read = max(read, w.dropped)
	}
	if after.first > read+1 && after.first > w.reported {
		return
	}
	if byDrops {
		w.cover(h.last, kept)
		return
	}
	w.caughtUp = max(w.caughtUp, h.last)
}

// expiryListed runs between the list of durables and the check over it. It does
// nothing outside tests, which use it to add a durable in that gap.
var expiryListed = func() {}

// keptDrops is what a listing found the filter drops, and how to ask again.
type keptDrops struct {
	envs    map[uint64]*Envelope
	recheck func(context.Context, []*Envelope) bool
}

// cover records listed drops and covers them up to last. A record that would
// pass cueFilterPeekMax is not extended: nothing past it counts as covered. The
// caller holds mu.
func (w *expiryWatch) cover(last uint64, kept []keptDrops) {
	for _, k := range kept {
		n := len(w.kept)
		for seq := range k.envs {
			if _, ok := w.kept[seq]; !ok {
				n++
			}
		}
		if n > cueFilterPeekMax {
			return
		}
		if w.kept == nil {
			w.kept = map[uint64]*Envelope{}
		}
		for seq, e := range k.envs {
			w.kept[seq] = e
		}
		w.recheck = k.recheck
		w.dropped = max(w.dropped, last)
		w.covers++
	}
}

// stale reports whether a head is of a stream that has been made again since,
// by its creation time or by the count taken when it was read. The caller holds
// mu.
func (w *expiryWatch) stale(h streamHead) bool {
	if h.gen != 0 && h.gen != w.changes {
		return true
	}
	return !h.created.IsZero() && !w.created.IsZero() && !h.created.Equal(w.created)
}

// expiredUnread returns the note for a local poll that found nothing, or ""
// when the stream has not aged past the seat's read position, the gap was
// already reported, or either read failed.
func (b *Bus) expiredUnread(ctx context.Context) string {
	return b.localExpiry(ctx, true)
}

// lookExpiry looks at both tiers as a poll returns, so a gap before the mail it
// delivered is recorded while it can still be seen.
func (b *Bus) lookExpiry(ctx context.Context) {
	// Mail may already be in hand, so each tier's reads are bounded.
	lctx, lcancel := context.WithTimeout(ctx, streamReadTimeout)
	defer lcancel()
	b.localExpiry(lctx, false)
	// An unattached global tier delivered nothing, and attaching could stall.
	b.globalMu.Lock()
	g := b.global
	b.globalMu.Unlock()
	if g == nil || hubSilent(ctx) {
		return
	}
	gctx, gcancel := context.WithTimeout(ctx, streamReadTimeout)
	defer gcancel()
	g.expiry.checkFrom(gctx, g.js, g.cfg.streamName(), g.expiry.adoptions(), false, g.cons())
}

// lookedByCaller marks a context whose caller looks as it returns, so a read
// under it does not look a second time.
type lookedByCaller struct{}

func (b *Bus) localExpiry(ctx context.Context, report bool) string {
	adopted := b.expiry.adoptions()
	cons := b.localConsumers()
	for _, src := range b.inheritSources() {
		cons = append(cons, src.cons)
	}
	expiryListed()
	return b.expiry.checkFrom(ctx, b.js, "AGENT_INBOX", adopted, report, cons...)
}

// note records the gap before first against the position and returns the
// report, once per gap. The caller's own expiryWatch holds the state, so each
// tier keeps its own.
func (w *expiryWatch) note(stream string, first, delivered uint64, maxAge time.Duration) string {
	w.mu.Lock()
	w.record(time.Time{}, first, delivered)
	w.mu.Unlock()
	return w.take(stream, maxAge)
}

// held is take for a poll that has no stream head of its own.
func (w *expiryWatch) held(stream string) string {
	w.mu.Lock()
	maxAge := w.maxAge
	w.mu.Unlock()
	return w.take(stream, maxAge)
}

// addRecordedLoss puts a loss already on record into a poll's result, with mail
// or without. It reads nothing. A cancelled call's result may be discarded, so
// the record is left for the next poll.
func (b *Bus) addRecordedLoss(ctx context.Context, out any) {
	m, ok := out.(map[string]any)
	if !ok || ctx.Err() != nil {
		return
	}
	add := func(key, note string) {
		if note == "" {
			return
		}
		if had, ok := m[key].(string); ok {
			note = had + "; " + note
		}
		m[key] = note
	}
	add("expired_unread", b.expiry.held("AGENT_INBOX"))
	b.globalMu.Lock()
	g := b.global
	b.globalMu.Unlock()
	if g != nil {
		add("global_expired_unread", g.expiry.held(g.cfg.streamName()))
	}
}

// take returns the report of the recorded gaps and forgets them, "" when there
// are none.
func (w *expiryWatch) take(stream string, maxAge time.Duration) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	var notes []string
	for _, g := range w.lost {
		notes = append(notes, fmt.Sprintf("mail addressed to this seat may have expired unread: stream sequences %d to %d are gone from %s (its max age is %s), past sequence %d, the last this seat read or was seen caught up to. The gap also holds other seats' mail, so this is a window and not a count; a sender whose ask went unanswered should resend",
			g.from, g.first-1, stream, maxAge, g.past))
	}
	w.lost = nil
	return strings.Join(notes, "; ")
}

// expiredUnread is the global tier's check, the same comparison against the
// seat's hub durable and the hub stream it reads. It uses only the seat's own
// consumer info and the stream's info: a cluster credential cannot list
// consumers (finding-006), and a failed read says nothing.
func (g *globalTier) expiredUnread(ctx context.Context) string {
	return g.expiry.check(ctx, g.js, g.cfg.streamName(), g.cons())
}

// globalExpiredUnread is the note for a poll that found nothing on the global
// tier. It is "" when the tier is off or the attach fails; with the tier on it
// attaches on first use through globalReady, the same attach the poll makes.
func (b *Bus) globalExpiredUnread(ctx context.Context) string {
	if b.globalCfg == nil {
		return ""
	}
	g, err := b.globalReady(ctx)
	if err != nil {
		return ""
	}
	return g.expiredUnread(ctx)
}
