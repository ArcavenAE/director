package main

// Mail a departed seat left unread (aae-orc-x2qbc). marvel starts a seat it
// names no predecessor for at the stream head, so its role mail, and the own
// mail of the seats before it, had no reader. The only live seat of a role
// now takes both, and a linked seat also takes what its predecessor inherited
// and never read. Every reader gets its own copy: nothing here takes mail
// from another seat, and nothing is deleted or expired.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

const (
	// inheritCap is how much inherited mail a seat is handed, newest kept.
	// Older mail stays unread and is read on request.
	inheritCap = 50
	// adoptTogether is how close two seats' starts are for the lower name to
	// decide which of them is the only one.
	adoptTogether = 30 * time.Second
	// adoptTicks bounds the heartbeats on which departed seats are looked for.
	adoptTicks = 10
	// adoptScanLimit bounds one walk of a subject's unread messages.
	adoptScanLimit = 5000
)

// inheritSource is one durable on another seat's inbox, and whose it is.
type inheritSource struct {
	cons    jetstream.Consumer
	pred    string
	durable string
	want    map[uint64]bool // older mail only: the sequences still to show
}

type adoptState struct {
	mu      sync.Mutex
	on      bool // this seat was started by marvel and holds a role
	ticks   int
	n       int
	empties map[string]int
	done    map[string]bool
	fresh   []*inheritSource
	older   []*inheritSource
}

// subjectPlan is what is unread on one subject, split at the cap.
type subjectPlan struct {
	acked        uint64   // the furthest any reader acked, 0 for none
	olderFrom    uint64   // where a read of the older mail starts
	older, fresh []uint64 // unread sequences
	next         uint64   // where a durable for the newest mail starts
}

func (p subjectPlan) unread() int { return len(p.older) + len(p.fresh) }

// planSubject works out what no reader of subject has acked. A durable covers
// the stretch from where it started to its ack floor. One that started past
// unread mail (a capped start) covers only that stretch, so the mail below it
// stays unread.
func planSubject(ctx context.Context, js jetstream.JetStream, subject string) (subjectPlan, error) {
	var p subjectPlan
	st, err := js.Stream(ctx, "AGENT_INBOX")
	if err != nil {
		return p, err
	}
	type span struct{ from, to uint64 }
	var spans []span
	l := st.ListConsumers(ctx)
	for info := range l.Info() {
		if _, ok := anySeatDurable(info.Name); !ok || !containsSubject(filterSubjects(info.Config), subject) || info.AckFloor.Consumer == 0 {
			continue
		}
		spans = append(spans, span{max(info.Config.OptStartSeq, 1), info.AckFloor.Stream})
	}
	if err := l.Err(); err != nil {
		return p, err
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i].from < spans[j].from })
	var reach, gap uint64
	for _, s := range spans {
		p.acked = max(p.acked, s.to)
		if gap != 0 || s.to <= reach {
			continue
		}
		next, err := unreadOn(ctx, st, subject, reach, 1)
		if err != nil {
			return p, err
		}
		if len(next) > 0 && next[0] < s.from {
			gap = s.from
			continue
		}
		reach = s.to
	}
	p.olderFrom = reach + 1
	if gap != 0 {
		below, err := unreadOn(ctx, st, subject, reach, adoptScanLimit)
		if err != nil {
			return p, err
		}
		for _, q := range below {
			if q < gap {
				p.older = append(p.older, q)
			}
		}
	}
	p.fresh, err = unreadOn(ctx, st, subject, max(reach, p.acked), adoptScanLimit)
	if err != nil {
		return p, err
	}
	if extra := len(p.fresh) - inheritCap; extra > 0 {
		p.older = append(p.older, p.fresh[:extra]...)
		p.fresh = p.fresh[extra:]
	}
	if len(p.fresh) > 0 {
		p.next = p.fresh[0]
	} else {
		info, err := st.Info(ctx)
		if err != nil {
			return p, err
		}
		p.next = info.State.LastSeq + 1
	}
	return p, nil
}

// unreadOn lists up to limit sequences on subject after seq.
func unreadOn(ctx context.Context, st jetstream.Stream, subject string, seq uint64, limit int) ([]uint64, error) {
	var out []uint64
	for len(out) < limit {
		m, err := st.GetMsg(ctx, seq+1, jetstream.WithGetMsgSubject(subject))
		if errors.Is(err, jetstream.ErrMsgNotFound) {
			break
		}
		if err != nil {
			return out, err
		}
		seq = m.Sequence
		out = append(out, seq)
	}
	return out, nil
}

// roleHolders is every agent id with a durable on this seat's role inbox, and
// when its first one was made.
func (b *Bus) roleHolders(ctx context.Context) (map[string]time.Time, error) {
	st, err := b.js.Stream(ctx, "AGENT_INBOX")
	if err != nil {
		return nil, err
	}
	role := b.roleSubject(b.self.Workspace, b.self.Team, b.self.Role)
	out := map[string]time.Time{}
	l := st.ListConsumers(ctx)
	for info := range l.Info() {
		inst, ok := anySeatDurable(info.Name)
		if !ok || !containsSubject(filterSubjects(info.Config), role) {
			continue
		}
		i := strings.LastIndex(info.Name, "_"+inst)
		id := strings.TrimPrefix(info.Name[:i], "mcp_")
		if at, seen := out[id]; !seen || info.Created.Before(at) {
			out[id] = info.Created
		}
	}
	return out, l.Err()
}

// soleSeat reports that no other live seat of the role comes before this one.
// A seat long established counts, and of two started together the lower name
// does. A presence read that fails counts as live.
func (b *Bus) soleSeat(ctx context.Context) bool {
	holders, err := b.roleHolders(ctx)
	if err != nil {
		return false
	}
	mine, ok := holders[b.self.AgentID]
	if !ok {
		mine = time.Now()
	}
	for id, at := range holders {
		if id == b.self.AgentID || b.predecessorPresence(ctx, id) == readGone {
			continue
		}
		if id < b.self.AgentID || mine.Sub(at) > adoptTogether {
			return false
		}
	}
	return true
}

// headRole applies to a role durable under DIRECTOR_START=head. The only live
// seat of a role that has been read before starts after the last ack instead;
// any other stays at the head. It returns the start line to show.
func (b *Bus) headRole(ctx context.Context, cfg *jetstream.ConsumerConfig) string {
	p, err := planSubject(ctx, b.js, cfg.FilterSubject)
	if err != nil {
		return fmt.Sprintf("local role start: head (DIRECTOR_START=head; the unread count could not be read: %v)", err)
	}
	if p.acked > 0 && b.soleSeat(ctx) {
		cfg.DeliverPolicy, cfg.OptStartSeq, cfg.OptStartTime = jetstream.DeliverByStartSequencePolicy, p.next, nil
		b.keepOlder(ctx, cfg.FilterSubject, "the role inbox", p)
		return fmt.Sprintf("local role start: after %d (the only live seat of the role; %d waiting)", p.next-1, len(p.fresh))
	}
	if p.unread() == 0 {
		return ""
	}
	b.tellSupervisor(ctx, fmt.Sprintf("%s started at the newest role mail: %s", b.self.AgentID, skippedPhrase(uint64(p.unread()), true)))
	return fmt.Sprintf("local role start: head (DIRECTOR_START=head; %s)", skippedPhrase(uint64(p.unread()), true))
}

// tellSupervisor sends the team's supervisor one INFORM. A supervisor tells
// itself nothing.
func (b *Bus) tellSupervisor(ctx context.Context, text string) {
	if b.self.Role == "" || b.self.Role == roleSupervisor {
		return
	}
	e := newEnvelope(b.self)
	e.Performative = "INFORM"
	e.Recipient.Address = "role://" + b.self.Team + "/" + roleSupervisor
	e.Content.Type, e.Content.Data = "text", text
	body, err := json.Marshal(e)
	if err == nil {
		_, err = b.js.Publish(ctx, b.roleSubject(b.self.Workspace, b.self.Team, roleSupervisor), body)
	}
	if err != nil {
		b.noteStart(fmt.Sprintf("the supervisor was not told (%v): %s", err, text))
	}
}

// adoptDurable makes this seat's own durable on another inbox.
func (b *Bus) adoptDurable(ctx context.Context, kind, subject string, start uint64) (jetstream.Consumer, string, error) {
	b.adopt.mu.Lock()
	b.adopt.n++
	name := fmt.Sprintf("mcp_%s_%s-%s%d", b.self.AgentID, b.instance, kind, b.adopt.n)
	b.adopt.mu.Unlock()
	cfg := jetstream.ConsumerConfig{
		Durable:           name,
		FilterSubject:     subject,
		AckPolicy:         jetstream.AckExplicitPolicy,
		DeliverPolicy:     jetstream.DeliverByStartSequencePolicy,
		OptStartSeq:       max(start, 1),
		MaxDeliver:        -1,
		InactiveThreshold: localConsumerInactive,
	}
	if b.handled != nil {
		cfg.AckWait = b.handled.ackWait
	}
	cons, err := b.js.CreateOrUpdateConsumer(ctx, "AGENT_INBOX", cfg)
	return cons, name, err
}

// keepOlder holds the mail above the cap unread, and says it is there.
func (b *Bus) keepOlder(ctx context.Context, subject, from string, p subjectPlan) {
	if len(p.older) == 0 {
		return
	}
	cons, name, err := b.adoptDurable(ctx, "o", subject, p.olderFrom)
	msg := fmt.Sprintf("%d older unread message(s) from %s were not delivered; read them with wait_for_message older=true", len(p.older), from)
	if err != nil {
		msg = fmt.Sprintf("%d older unread message(s) from %s were not delivered, and could not be set aside: %v", len(p.older), from, err)
	} else {
		want := map[uint64]bool{}
		for _, q := range p.older {
			want[q] = true
		}
		b.adopt.mu.Lock()
		b.adopt.older = append(b.adopt.older, &inheritSource{cons: cons, pred: from, durable: name, want: want})
		b.adopt.mu.Unlock()
	}
	b.noteStart(msg)
	b.noteStartLine(msg)
	b.tellSupervisor(ctx, b.self.AgentID+": "+msg)
}

// takeSubject sets up this seat's read of one departed seat's inbox.
func (b *Bus) takeSubject(ctx context.Context, subject, from string) error {
	p, err := planSubject(ctx, b.js, subject)
	if err != nil {
		return err
	}
	if len(p.fresh) > 0 {
		cons, name, err := b.adoptDurable(ctx, "a", subject, p.next)
		if err != nil {
			return err
		}
		b.adopt.mu.Lock()
		b.adopt.fresh = append(b.adopt.fresh, &inheritSource{cons: cons, pred: from, durable: name})
		b.adopt.mu.Unlock()
		msg := fmt.Sprintf("took over %d unread message(s) from departed seat %s, marked inherited_from. Check for replies before acting on them: delivery is at least once", len(p.fresh), from)
		b.noteStart(msg)
		b.noteStartLine(msg)
	}
	b.keepOlder(ctx, subject, from, p)
	return nil
}

// candidates are the inboxes this seat should read for seats that left: every
// departed holder of its role when it is the only live one, and what its
// predecessor had inherited.
func (b *Bus) candidates(ctx context.Context) map[string]string {
	out := map[string]string{}
	pred := predecessorID(b.self.AgentID)
	if b.soleSeat(ctx) {
		if holders, err := b.roleHolders(ctx); err == nil {
			for id := range holders {
				if id != b.self.AgentID && id != pred {
					out[b.inboxSubject(b.self.Workspace, b.self.Team, id)] = id
				}
			}
		}
	}
	if pred == "" {
		return out
	}
	st, err := b.js.Stream(ctx, "AGENT_INBOX")
	if err != nil {
		return out
	}
	mine := "agent." + b.self.Workspace + "." + b.self.Team + "."
	l := st.ListConsumers(ctx)
	for info := range l.Info() {
		if _, ok := seatDurableInstance(info.Name, "mcp_"+pred+"_"); !ok {
			continue
		}
		for _, s := range filterSubjects(info.Config) {
			id, ok := strings.CutPrefix(s, mine)
			id, inbox := strings.CutSuffix(id, ".inbox")
			if ok && inbox && !strings.Contains(id, ".") && id != pred && id != b.self.AgentID {
				out[s] = id
			}
		}
	}
	return out
}

// adoptTick runs on the heartbeat. A seat counts as departed after the same
// run of empty presence reads that starts a linked inheritance. A source
// whose seat is live again is dropped.
func (b *Bus) adoptTick(ctx context.Context, logf func(string, ...any)) {
	b.adopt.mu.Lock()
	on, ticks := b.adopt.on, b.adopt.ticks
	b.adopt.ticks++
	sources := append(slices.Clone(b.adopt.fresh), b.adopt.older...)
	b.adopt.mu.Unlock()
	if !on {
		return
	}
	for _, s := range sources {
		if b.predecessorPresence(ctx, s.pred) == readLive {
			b.dropSource(ctx, s)
		}
	}
	if ticks >= adoptTicks {
		return
	}
	for subject, id := range b.candidates(ctx) {
		b.adopt.mu.Lock()
		done := b.adopt.done[subject]
		if b.predecessorPresence(ctx, id) == readGone {
			b.adopt.empties[subject]++
		} else {
			b.adopt.empties[subject] = 0
		}
		due := !done && b.adopt.empties[subject] >= lineageEmptyReads
		b.adopt.mu.Unlock()
		if !due {
			continue
		}
		if err := b.takeSubject(ctx, subject, id); err != nil {
			if logf != nil {
				logf("adopt: reading %s's mail failed: %v", id, err)
			}
			continue
		}
		b.adopt.mu.Lock()
		b.adopt.done[subject] = true
		b.adopt.mu.Unlock()
	}
}

func (b *Bus) dropSource(ctx context.Context, s *inheritSource) {
	same := func(o *inheritSource) bool { return o == s }
	b.adopt.mu.Lock()
	b.adopt.fresh = slices.DeleteFunc(b.adopt.fresh, same)
	b.adopt.older = slices.DeleteFunc(b.adopt.older, same)
	b.adopt.mu.Unlock()
	_ = b.js.DeleteConsumer(ctx, "AGENT_INBOX", s.durable)
}

// inheritSources is every durable whose mail is handed over as inherited.
func (b *Bus) inheritSources() []inheritSource {
	var out []inheritSource
	if cons, pred := b.inheritCons(); cons != nil {
		out = append(out, inheritSource{cons: cons, pred: pred})
	}
	b.adopt.mu.Lock()
	defer b.adopt.mu.Unlock()
	for _, s := range b.adopt.fresh {
		out = append(out, *s)
	}
	return out
}

// ageSeconds is how long ago a message was sent, nil when it does not say.
func sentAge(e *Envelope) *int64 {
	if e == nil {
		return nil
	}
	t, err := time.Parse(time.RFC3339, e.SentAt)
	if err != nil {
		return nil
	}
	s := int64(time.Since(t) / time.Second)
	return &s
}

// readOlder hands over up to n of the messages a capped start left unread,
// oldest first, and says how many are left.
func (b *Bus) readOlder(ctx context.Context, n int) (map[string]any, error) {
	b.adopt.mu.Lock()
	sources := slices.Clone(b.adopt.older)
	b.adopt.mu.Unlock()
	items, left := []drained{}, 0
	for _, s := range sources {
		for len(items) < n && len(s.want) > 0 {
			got, _, err := pullNoWait(ctx, s.cons, min(n-len(items), len(s.want)), "local", b.handled, func(_ context.Context, _ jetstream.Msg, _ *Envelope, seq uint64) bool {
				b.noteInheritedDelivered(seq)
				return false
			})
			if err != nil {
				return nil, err
			}
			if len(got) == 0 {
				break
			}
			for _, it := range got {
				// A sequence not wanted was read by an earlier seat.
				if !s.want[it.Seq] {
					continue
				}
				delete(s.want, it.Seq)
				it.InheritedFrom, it.AgeSeconds = s.pred, sentAge(it.Env)
				items = append(items, it)
			}
		}
		left += len(s.want)
	}
	return map[string]any{"messages": items, "count": len(items), "remaining_older": left}, nil
}
