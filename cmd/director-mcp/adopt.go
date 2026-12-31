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
	"regexp"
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
	// adoptPerBeat bounds the inboxes taken in one heartbeat.
	adoptPerBeat = 100
)

// boundedCons is the role inbox as taken over: it holds the sequences in want
// and nothing that arrives later, which the seat's own role durable delivers.
type boundedCons struct {
	jetstream.Consumer
	want map[uint64]bool
}

// Info reports as pending only the wanted messages not yet delivered.
func (c *boundedCons) Info(ctx context.Context) (*jetstream.ConsumerInfo, error) {
	info, err := c.Consumer.Info(ctx)
	if err != nil {
		return nil, err
	}
	var left uint64
	for seq := range c.want {
		if seq > info.Delivered.Stream {
			left++
		}
	}
	out := *info
	out.NumPending = min(out.NumPending, left)
	return &out, nil
}

// beyond reports that cons is bounded and seq is not part of it.
func beyond(cons jetstream.Consumer, seq uint64) bool {
	c, ok := cons.(*boundedCons)
	return ok && !c.want[seq]
}

// inheritSource is one durable on another seat's inbox, and whose it is.
type inheritSource struct {
	cons    jetstream.Consumer
	pred    string
	durable string
	want    map[uint64]bool // older mail only: the sequences still to show
}

type adoptState struct {
	mu       sync.Mutex
	on       bool // this seat was started by marvel and holds a role
	ticks    int
	n        int
	budget   int    // inherited messages still to hand over at this start
	roleUpto uint64 // role mail up to here is owed to this seat, 0 for none
	setAside int    // messages left unread above the cap
	empties  map[string]int
	done     map[string]bool
	fresh    []*inheritSource
	older    []*inheritSource
}

// busView is one reading of who is present and which durables exist.
type busView struct {
	keys    []string
	keysErr error
	infos   []*jetstream.ConsumerInfo
}

func (b *Bus) view(ctx context.Context) (busView, error) {
	var v busView
	v.keys, v.keysErr = b.kv.Keys(ctx)
	if errors.Is(v.keysErr, jetstream.ErrNoKeysFound) {
		v.keysErr = nil
	}
	st, err := b.js.Stream(ctx, "AGENT_INBOX")
	if err != nil {
		return v, err
	}
	l := st.ListConsumers(ctx)
	for info := range l.Info() {
		v.infos = append(v.infos, info)
	}
	return v, l.Err()
}

// gone reports that id has no presence row. A failed read is never gone.
func (b *Bus) gone(v busView, id string) bool {
	prefix := "presence." + b.self.Team + "." + id + "."
	return v.keysErr == nil && !slices.ContainsFunc(v.keys, func(k string) bool { return strings.HasPrefix(k, prefix) })
}

type unreadMsg struct {
	seq uint64
	at  time.Time
}

// subjectPlan is what no reader of one subject has acked. older sits below mail
// that has been read; fresh sits above all of it.
type subjectPlan struct {
	acked        bool // some reader has acked something on the subject
	older, fresh []unreadMsg
}

// covered reports that the durable read this message: it is at or below the
// ack floor and the durable started no later than it. A head start therefore
// covers nothing it skipped.
func covered(i *jetstream.ConsumerInfo, m unreadMsg) bool {
	if i.AckFloor.Consumer == 0 || m.seq > i.AckFloor.Stream {
		return false
	}
	switch i.Config.DeliverPolicy {
	case jetstream.DeliverByStartSequencePolicy:
		return m.seq >= i.Config.OptStartSeq
	case jetstream.DeliverNewPolicy:
		return !m.at.Before(i.Created)
	case jetstream.DeliverByStartTimePolicy:
		return i.Config.OptStartTime != nil && !m.at.Before(*i.Config.OptStartTime)
	}
	return true
}

// planSubject reads what is unread on subject up to upto (0 for no limit). This
// session's own durables are not readers for the purpose.
func (b *Bus) planSubject(ctx context.Context, v busView, subject string, upto uint64) (subjectPlan, error) {
	var p subjectPlan
	st, err := b.js.Stream(ctx, "AGENT_INBOX")
	if err != nil {
		return p, err
	}
	var readers []*jetstream.ConsumerInfo
	var from, top uint64
	for _, i := range v.infos {
		if _, ok := anySeatDurable(i.Name); !ok || strings.HasPrefix(i.Name, "mcp_"+b.self.AgentID+"_"+b.instance) || !containsSubject(filterSubjects(i.Config), subject) {
			continue
		}
		readers = append(readers, i)
		if i.AckFloor.Consumer == 0 {
			continue
		}
		p.acked = true
		// Everything at or below a floor that started at the beginning is read.
		all := i.Config.DeliverPolicy == jetstream.DeliverAllPolicy ||
			(i.Config.DeliverPolicy == jetstream.DeliverByStartSequencePolicy && i.Config.OptStartSeq <= 1)
		if all {
			from = max(from, i.AckFloor.Stream)
		}
	}
	top = from
	var unread []unreadMsg
	for seq, n := from, 0; n < adoptScanLimit; n++ {
		raw, err := st.GetMsg(ctx, seq+1, jetstream.WithGetMsgSubject(subject))
		if errors.Is(err, jetstream.ErrMsgNotFound) {
			break
		}
		if err != nil {
			return p, err
		}
		seq = raw.Sequence
		if upto != 0 && seq > upto {
			break
		}
		m := unreadMsg{seq: seq, at: raw.Time}
		if slices.ContainsFunc(readers, func(i *jetstream.ConsumerInfo) bool { return covered(i, m) }) {
			top = seq
			continue
		}
		unread = append(unread, m)
	}
	for _, m := range unread {
		if m.seq < top {
			p.older = append(p.older, m)
		} else {
			p.fresh = append(p.fresh, m)
		}
	}
	return p, nil
}

// holders is every agent id with a durable on this seat's role inbox, and when
// its first one was made.
func (b *Bus) holders(v busView) map[string]time.Time {
	role := b.roleSubject(b.self.Workspace, b.self.Team, b.self.Role)
	out := map[string]time.Time{}
	for _, info := range v.infos {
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
	return out
}

// soleIn reports that no other live seat of the role comes before this one.
// A seat long established counts, and of two started together the lower name
// does. A presence read that failed counts as live.
func (b *Bus) soleIn(v busView) bool {
	holders := b.holders(v)
	mine, ok := holders[b.self.AgentID]
	if !ok {
		mine = time.Now()
	}
	for id, at := range holders {
		if id == b.self.AgentID || b.gone(v, id) {
			continue
		}
		if id < b.self.AgentID || mine.Sub(at) > adoptTogether {
			return false
		}
	}
	return true
}

// atHead writes the stream position a head start begins at into the durable's
// config, so a later reader can tell what it skipped. A position that cannot be
// read leaves DeliverNew, which covered reads by the durable's creation time.
func (b *Bus) atHead(ctx context.Context, cfg *jetstream.ConsumerConfig) {
	st, err := b.js.Stream(ctx, "AGENT_INBOX")
	if err != nil {
		return
	}
	info, err := st.Info(ctx)
	if err != nil {
		return
	}
	cfg.DeliverPolicy, cfg.OptStartSeq, cfg.OptStartTime = jetstream.DeliverByStartSequencePolicy, info.State.LastSeq+1, nil
}

// headRole applies to a role durable under DIRECTOR_START=head, which starts at
// the head. The only live seat of a role that has been read is owed the mail
// since the last ack, and takes it as inherited mail on the heartbeat; any
// other is told what it skipped. It returns the start line to show.
func (b *Bus) headRole(ctx context.Context, cfg *jetstream.ConsumerConfig) string {
	b.atHead(ctx, cfg)
	v, err := b.view(ctx)
	var p subjectPlan
	if err == nil {
		p, err = b.planSubject(ctx, v, cfg.FilterSubject, 0)
	}
	if err != nil {
		return fmt.Sprintf("local role start: head (DIRECTOR_START=head; the unread count could not be read: %v)", err)
	}
	// A killed seat's presence row outlives it, so who is live is asked again on
	// each heartbeat; only what is owed is fixed here.
	if p.acked && cfg.OptStartSeq > 1 {
		b.adopt.roleUpto = cfg.OptStartSeq - 1
		if b.soleIn(v) {
			return "local role start: head (DIRECTOR_START=head); the only live seat of the role, so mail since the last ack follows as inherited"
		}
	}
	n := uint64(len(p.older) + len(p.fresh))
	if n == 0 {
		return ""
	}
	b.tellSupervisor(ctx, fmt.Sprintf("%s started at the newest role mail: %s", b.self.AgentID, skippedPhrase(n, true)))
	return fmt.Sprintf("local role start: head (DIRECTOR_START=head; %s)", skippedPhrase(n, true))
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

// dueInbox is one inbox to take at this beat.
type dueInbox struct {
	subject, from string
	plan          subjectPlan
}

func (b *Bus) source(ctx context.Context, kind, subject, from string, msgs []unreadMsg) error {
	cons, name, err := b.adoptDurable(ctx, kind, subject, msgs[0].seq)
	if err != nil {
		return err
	}
	src := &inheritSource{cons: cons, pred: from, durable: name}
	b.adopt.mu.Lock()
	defer b.adopt.mu.Unlock()
	if kind == "a" {
		if subject == b.roleSubject(b.self.Workspace, b.self.Team, b.self.Role) {
			want := map[uint64]bool{}
			for _, m := range msgs {
				want[m.seq] = true
			}
			src.cons = &boundedCons{cons, want}
		}
		b.adopt.fresh = append(b.adopt.fresh, src)
		return nil
	}
	src.want = map[uint64]bool{}
	for _, m := range msgs {
		src.want[m.seq] = true
	}
	b.adopt.older = append(b.adopt.older, src)
	return nil
}

// take hands over at most what is left of this start's cap, newest first across
// all the inboxes due, and sets the rest aside unread with one total.
func (b *Bus) take(ctx context.Context, due []dueInbox, logf func(string, ...any)) {
	var all []unreadMsg
	for _, d := range due {
		all = append(all, d.plan.fresh...)
	}
	sort.Slice(all, func(i, j int) bool { return all[i].at.After(all[j].at) })
	b.adopt.mu.Lock()
	n := min(len(all), max(b.adopt.budget, 0))
	b.adopt.budget -= n
	b.adopt.mu.Unlock()
	handed := map[uint64]bool{}
	for _, m := range all[:n] {
		handed[m.seq] = true
	}
	took, aside, inboxes := 0, 0, 0
	for _, d := range due {
		older := slices.Clone(d.plan.older)
		var fresh []unreadMsg
		for _, m := range d.plan.fresh {
			if handed[m.seq] {
				fresh = append(fresh, m)
			} else {
				older = append(older, m)
			}
		}
		var err error
		if len(fresh) > 0 {
			if err = b.source(ctx, "a", d.subject, d.from, fresh); err == nil {
				took += len(fresh)
			}
		}
		if err == nil && len(older) > 0 {
			err = b.source(ctx, "o", d.subject, d.from, older)
			aside, inboxes = aside+len(older), inboxes+1
		}
		if err != nil {
			if logf != nil {
				logf("adopt: reading %s's mail failed: %v", d.from, err)
			}
			continue
		}
		b.adopt.mu.Lock()
		b.adopt.done[d.subject] = true
		b.adopt.mu.Unlock()
	}
	b.adopt.mu.Lock()
	b.adopt.budget += n - took // a durable that was not made spends nothing
	b.adopt.mu.Unlock()
	if took > 0 {
		b.noteStart(fmt.Sprintf("took over %d unread message(s), marked inherited_from. Check for replies before acting on them: delivery is at least once", took))
	}
	if aside > 0 {
		b.adopt.setAside += aside
		msg := fmt.Sprintf("%d older unread message(s) from %d inbox(es) were not delivered; read them with wait_for_message older=true", aside, inboxes)
		b.noteStart(msg)
		b.noteStartLine(msg)
		b.tellSupervisor(ctx, b.self.AgentID+": "+msg)
	}
}

// takenOver is the first role sequence the predecessor's inherited durables
// started at, 0 when it took nothing over from the role inbox.
func (b *Bus) takenOver(v busView) uint64 {
	pred := predecessorID(b.self.AgentID)
	if pred == "" {
		return 0
	}
	role := b.roleSubject(b.self.Workspace, b.self.Team, b.self.Role)
	var first uint64
	for _, i := range v.infos {
		if _, ok := seatDurableInstance(i.Name, "mcp_"+pred+"_"); !ok || !inheritedName.MatchString(i.Name) || !containsSubject(filterSubjects(i.Config), role) {
			continue
		}
		if s := i.Config.OptStartSeq; first == 0 || s < first {
			first = s
		}
	}
	return first
}

// inheritedName matches a durable adoptDurable made.
var inheritedName = regexp.MustCompile(`-[ao][0-9]+$`)

// candidates are the inboxes this seat should read for seats that left: every
// holder of its role when it is the only live one, and what its predecessor had
// inherited.
func (b *Bus) candidates(v busView) map[string]string {
	out := map[string]string{}
	pred := predecessorID(b.self.AgentID)
	if b.soleIn(v) {
		for id := range b.holders(v) {
			if id != b.self.AgentID && id != pred {
				out[b.inboxSubject(b.self.Workspace, b.self.Team, id)] = id
			}
		}
	}
	if pred == "" {
		return out
	}
	mine := "agent." + b.self.Workspace + "." + b.self.Team + "."
	for _, info := range v.infos {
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

// adoptTick runs on the heartbeat, after the presence write. It reads the
// presence keys and lists the consumers once. A seat counts as departed after
// the same run of empty reads that starts a linked inheritance. A source whose
// seat is live again is dropped.
func (b *Bus) adoptTick(ctx context.Context, logf func(string, ...any)) {
	b.adopt.mu.Lock()
	on, ticks := b.adopt.on, b.adopt.ticks
	b.adopt.ticks++
	sources := append(slices.Clone(b.adopt.fresh), b.adopt.older...)
	b.adopt.mu.Unlock()
	if !on || (ticks >= adoptTicks && len(sources) == 0) {
		return
	}
	v, err := b.view(ctx)
	if err != nil {
		if logf != nil {
			logf("adopt: reading the bus failed: %v", err)
		}
		return
	}
	for _, s := range sources {
		if _, ok := s.cons.(*boundedCons); ok {
			// Drained: stop reading it. The durable stays, as the record of what was read.
			if info, err := s.cons.Info(ctx); err == nil && info.NumPending == 0 && info.NumAckPending == 0 {
				b.adopt.mu.Lock()
				b.adopt.fresh = slices.DeleteFunc(b.adopt.fresh, func(o *inheritSource) bool { return o == s })
				b.adopt.mu.Unlock()
				continue
			}
		}
		if !b.gone(v, s.pred) {
			b.dropSource(ctx, s)
		}
	}
	if ticks >= adoptTicks {
		return
	}
	var due []dueInbox
	add := func(subject, from string, upto uint64) {
		p, err := b.planSubject(ctx, v, subject, upto)
		if err != nil {
			if logf != nil {
				logf("adopt: reading %s's mail failed: %v", from, err)
			}
			return
		}
		due = append(due, dueInbox{subject, from, p})
	}
	// A linked successor is owed what its predecessor took over from the role
	// inbox, up to where its own role durable starts.
	lower := b.takenOver(v)
	// The role inbox is due on the beat the departed seats' inboxes are.
	role := b.roleSubject(b.self.Workspace, b.self.Team, b.self.Role)
	// A linked successor is owed it whoever else is live.
	if b.adopt.roleUpto > 0 && !b.adopt.done[role] && ticks+1 >= lineageEmptyReads &&
		(predecessorID(b.self.AgentID) != "" || b.soleIn(v)) {
		add(role, "the role inbox", b.adopt.roleUpto)
		if lower > 0 && len(due) > 0 {
			// Mail below what the predecessor read on its own durable is owed
			// too, so none of it counts as older. The cap still applies.
			p := &due[len(due)-1].plan
			p.fresh = slices.DeleteFunc(append(p.older, p.fresh...), func(m unreadMsg) bool { return m.seq < lower })
			p.older = nil
		}
	}
	for subject, id := range b.candidates(v) {
		if !b.gone(v, id) {
			b.adopt.empties[subject] = 0
			continue
		}
		b.adopt.empties[subject]++
		if !b.adopt.done[subject] && b.adopt.empties[subject] >= lineageEmptyReads && len(due) < adoptPerBeat {
			add(subject, id, 0)
		}
	}
	if len(due) > 0 {
		b.take(ctx, due, logf)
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
