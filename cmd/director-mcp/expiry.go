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
}

// streamHead is what the check needs of a stream. It is read before the
// consumer, so mail that arrives between the two reads shows as waiting and
// does not move the position past itself.
type streamHead struct {
	first, last uint64
	maxAge      time.Duration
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

func headOf(si *jetstream.StreamInfo) streamHead {
	return streamHead{first: si.State.FirstSeq, last: si.State.LastSeq, maxAge: si.Config.MaxAge}
}

// check is one tier's read on an empty poll: it reports a gap, then records
// whether the seat is caught up. A failed read says nothing.
func (w *expiryWatch) check(ctx context.Context, js jetstream.JetStream, stream string, cons jetstream.Consumer) string {
	if cons == nil {
		return ""
	}
	h, err := readStreamHead(ctx, js, stream)
	if err != nil {
		return ""
	}
	ci, err := cons.Info(ctx)
	if err != nil {
		return ""
	}
	note := w.note(stream, h.first, ci.Delivered.Stream, h.maxAge)
	w.seen(h, ci)
	return note
}

// seen moves the position to the stream's last sequence when nothing of the
// seat's waits. It does not move past a gap that has not been reported: a seat
// that sampled nothing for longer than the max age may have lost mail there.
func (w *expiryWatch) seen(h streamHead, ci *jetstream.ConsumerInfo) {
	if ci.NumPending != 0 || ci.NumAckPending != 0 {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if h.first > max(ci.Delivered.Stream, w.caughtUp)+1 && h.first > w.reported {
		return
	}
	w.caughtUp = max(w.caughtUp, h.last)
}

// expiredUnread returns the note for a local poll that found nothing, or ""
// when the stream has not aged past the seat's read position, the gap was
// already reported, or either read failed.
func (b *Bus) expiredUnread(ctx context.Context) string {
	return b.expiry.check(ctx, b.js, "AGENT_INBOX", b.cons())
}

// note is the shared comparison: the stream's first sequence against the
// seat's read position, reported once per gap. The caller's own expiryWatch
// holds the state, so each tier keeps its own.
func (w *expiryWatch) note(stream string, first, delivered uint64, maxAge time.Duration) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	read := max(delivered, w.caughtUp)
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
