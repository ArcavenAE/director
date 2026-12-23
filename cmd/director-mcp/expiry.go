package main

import (
	"context"
	"fmt"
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
// position is the later of the lowest delivered stream sequence among the
// durables the seat reads and the stream's last sequence when all of them were
// last seen with nothing waiting.
// The delivered sequence alone moves only when the seat gets mail of its own,
// so a caught-up seat was warned once other seats' traffic aged out
// (director#875). Mail inside the gap is gone and cannot be counted, and the
// gap also holds other seats' mail, so the signal says "may have" and never
// gives a count. It is reported once per gap: a later, wider gap reports again.
type expiryWatch struct {
	mu       sync.Mutex
	reported uint64 // the first sequence the last report was made against
	caughtUp uint64 // the stream's last sequence when nothing was waiting; in memory only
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
	created  time.Time // when the stream was made; a new one numbers from 1
	nextList time.Time // the waiting mail is not listed for dropped mail before this
}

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
	return w.checkFrom(ctx, js, stream, w.adoptions(), cons...)
}

// checkFrom is check for a caller that read adoptions before it listed the
// durables, so one adopted after the list is not covered.
func (w *expiryWatch) checkFrom(ctx context.Context, js jetstream.JetStream, stream string, adopted uint64, cons ...jetstream.Consumer) string {
	for _, c := range cons {
		if c == nil {
			return ""
		}
	}
	if len(cons) == 0 {
		return ""
	}
	h, err := readStreamHead(ctx, js, stream)
	if err != nil {
		return ""
	}
	w.sync(h.created)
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
	if !waiting {
		w.settle(ctx, h)
	}
	note := w.noteAt(h.created, stream, h.first, delivered, h.maxAge)
	if !waiting {
		w.seen(h, delivered, adopted, false, func() (streamHead, error) { return readStreamHeadOnce(ctx, js, stream) })
	}
	return note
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

// sync forgets everything held about a stream that has been made again.
func (w *expiryWatch) sync(created time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if created.IsZero() || created.Equal(w.created) {
		return
	}
	if !w.created.IsZero() {
		w.reported, w.caughtUp, w.nextList = 0, 0, time.Time{}
		w.forgetDrops()
	}
	w.created = created
}

// adoptions is read before a look at the durables, so seen can tell that one
// was added since.
func (w *expiryWatch) adoptions() uint64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.adopted
}

// adopt takes the position back to floor when the seat takes on a predecessor's
// durable: a look made without it may have covered its mail.
func (w *expiryWatch) adopt(floor uint64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.caughtUp = min(w.caughtUp, floor)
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

// settle is for a look that found nothing waiting, so the covered mail is gone.
// The filter's answer may have changed while it waited, so every kept message is
// asked about again: all still dropped makes the coverage permanent, anything
// else takes it back and the loss is reported. h is the head the look read
// first: coverage past it came from a later look, or h is of a stream since made
// again, and either way that mail may still wait, so the next look settles it.
func (w *expiryWatch) settle(ctx context.Context, h streamHead) {
	w.mu.Lock()
	if w.dropped == 0 || w.dropped > h.last || w.stale(h.created) {
		w.mu.Unlock()
		return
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
	if w.covers != covers {
		return // changed meanwhile: the next look asks again
	}
	if still {
		w.caughtUp = max(w.caughtUp, w.dropped)
	}
	w.forgetDrops()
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
	if w.adopted != adopted || w.stale(h.created) {
		return
	}
	read := max(delivered, w.caughtUp)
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

// stale reports whether a head is of a stream that has been made again since.
// The caller holds mu.
func (w *expiryWatch) stale(created time.Time) bool {
	return !created.IsZero() && !w.created.IsZero() && !created.Equal(w.created)
}

// expiredUnread returns the note for a local poll that found nothing, or ""
// when the stream has not aged past the seat's read position, the gap was
// already reported, or either read failed.
func (b *Bus) expiredUnread(ctx context.Context) string {
	adopted := b.expiry.adoptions()
	cons := b.localConsumers()
	if ic, _ := b.inheritCons(); ic != nil {
		cons = append(cons, ic)
	}
	expiryListed()
	return b.expiry.checkFrom(ctx, b.js, "AGENT_INBOX", adopted, cons...)
}

// note is the shared comparison: the stream's first sequence against the
// seat's read position, reported once per gap. The caller's own expiryWatch
// holds the state, so each tier keeps its own.
func (w *expiryWatch) note(stream string, first, delivered uint64, maxAge time.Duration) string {
	return w.noteAt(time.Time{}, stream, first, delivered, maxAge)
}

// noteAt is note for a head of the stream made at created: one made again since
// records no report, which would silence the new stream's losses.
func (w *expiryWatch) noteAt(created time.Time, stream string, first, delivered uint64, maxAge time.Duration) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stale(created) {
		return ""
	}
	read := max(delivered, w.caughtUp, w.dropped)
	if first <= read+1 || first <= w.reported {
		return ""
	}
	w.reported = first
	return fmt.Sprintf("mail addressed to this seat may have expired unread: stream sequences %d to %d are gone from %s (its max age is %s), past sequence %d, the last this seat read or was seen caught up to. The gap also holds other seats' mail, so this is a window and not a count; a sender whose ask went unanswered should resend",
		read+1, first-1, stream, maxAge, read)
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
