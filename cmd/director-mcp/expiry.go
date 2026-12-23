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
// position is the later of the durable's last delivered stream sequence and the
// stream's last sequence when the durable was last seen with nothing waiting.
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
	dropped  uint64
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
	adopted := w.adoptions()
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
	note := w.note(stream, h.first, delivered, h.maxAge)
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
		w.reported, w.caughtUp, w.dropped, w.nextList = 0, 0, 0, time.Time{}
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
		w.dropped, w.nextList = 0, time.Time{}
	}
}

// seen moves the position to h.last, the dropped-mail one when byDrops. The
// caller has found nothing of the seat's waiting after h was read. Mail that
// expired before that look shows as not waiting, so the head is read again, and
// the position does not move past a gap in it that has not been reported: that
// also covers a seat that sampled nothing for longer than the max age.
func (w *expiryWatch) seen(h streamHead, delivered, adopted uint64, byDrops bool, reread func() (streamHead, error)) {
	if !w.behind(h.last) {
		return
	}
	after, err := reread()
	if err != nil || !after.created.Equal(h.created) {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.adopted != adopted {
		return
	}
	if after.first > max(delivered, w.caughtUp, w.dropped)+1 && after.first > w.reported {
		return
	}
	if byDrops {
		w.dropped = max(w.dropped, h.last)
		return
	}
	w.caughtUp = max(w.caughtUp, h.last)
}

// expiryListed runs between the list of durables and the check over it. It does
// nothing outside tests, which use it to add a durable in that gap.
var expiryListed = func() {}

// expiredUnread returns the note for a local poll that found nothing, or ""
// when the stream has not aged past the seat's read position, the gap was
// already reported, or either read failed.
func (b *Bus) expiredUnread(ctx context.Context) string {
	cons := b.localConsumers()
	if ic, _ := b.inheritCons(); ic != nil {
		cons = append(cons, ic)
	}
	expiryListed()
	return b.expiry.check(ctx, b.js, "AGENT_INBOX", cons...)
}

// note is the shared comparison: the stream's first sequence against the
// seat's read position, reported once per gap. The caller's own expiryWatch
// holds the state, so each tier keeps its own.
func (w *expiryWatch) note(stream string, first, delivered uint64, maxAge time.Duration) string {
	w.mu.Lock()
	defer w.mu.Unlock()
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
