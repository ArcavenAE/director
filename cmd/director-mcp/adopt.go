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
	// adoptStepLimit bounds one heartbeat's takeover work, under presenceTTL
	// less one beat.
	adoptStepLimit = 20 * time.Second
	// adoptCallLimit bounds one broker call, so one that hangs does not use
	// the step.
	adoptCallLimit = 5 * time.Second
	// adoptPerBeat bounds the inboxes taken in one heartbeat.
	adoptPerBeat = 100
)

// boundedCons is a source that owes a fixed set of sequences. Anything else on
// its subject belongs to another reader.
type boundedCons struct {
	jetstream.Consumer
	js   jetstream.JetStream
	last uint64          // the highest sequence owed
	all  map[uint64]bool // every sequence owed
	mu   sync.Mutex
	gone map[uint64]bool // of those, read and acked
}

func newBoundedCons(cons jetstream.Consumer, js jetstream.JetStream, msgs []unreadMsg) *boundedCons {
	c := &boundedCons{Consumer: cons, js: js, all: map[uint64]bool{}, gone: map[uint64]bool{}}
	for _, m := range msgs {
		c.all[m.seq] = true
		c.last = max(c.last, m.seq)
	}
	return c
}

func (c *boundedCons) done(seq uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.all[seq] {
		c.gone[seq] = true
	}
}

// unread is the owed sequences not yet acked. A sequence below first has
// expired out of the stream.
func (c *boundedCons) unread(first uint64) []uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []uint64
	for seq := range c.all {
		if !c.gone[seq] && seq >= first {
			out = append(out, seq)
		}
	}
	return out
}

func (c *boundedCons) firstSeq(ctx context.Context) (uint64, error) {
	st, err := c.js.Stream(ctx, "AGENT_INBOX")
	if err != nil {
		return 0, err
	}
	info, err := st.Info(ctx)
	if err != nil {
		return 0, err
	}
	return info.State.FirstSeq, nil
}

// Info counts only what is owed and unread, whatever else the durable holds.
func (c *boundedCons) Info(ctx context.Context) (*jetstream.ConsumerInfo, error) {
	info, err := c.Consumer.Info(ctx)
	if err != nil {
		return nil, err
	}
	first, err := c.firstSeq(ctx)
	if err != nil {
		return nil, err
	}
	out := *info
	out.NumPending, out.NumAckPending = 0, 0
	for _, seq := range c.unread(first) {
		if seq > info.Delivered.Stream {
			out.NumPending++
		} else {
			out.NumAckPending++
		}
	}
	return &out, nil
}

// drop keeps a pull to what cons owes. A message between two owed ones was
// read by another seat, so it is acked here. One past the end is put off and
// left unacked, so this durable never counts as having read it.
func drop(cons jetstream.Consumer, next func(context.Context, jetstream.Msg, *Envelope, uint64) bool) func(context.Context, jetstream.Msg, *Envelope, uint64) bool {
	c, ok := cons.(*boundedCons)
	if !ok {
		return next
	}
	return func(ctx context.Context, m jetstream.Msg, e *Envelope, seq uint64) bool {
		switch {
		case seq > c.last:
			_ = m.NakWithDelay(localConsumerInactive)
		case !c.all[seq]:
			_ = m.Ack()
		default:
			return next(ctx, m, e, seq)
		}
		return true
	}
}

// beyond reports that cons is bounded and does not owe seq.
func beyond(cons jetstream.Consumer, seq uint64) bool {
	c, ok := cons.(*boundedCons)
	return ok && !c.all[seq]
}

// noteBoundedAcked takes an acked sequence out of what the sources owe.
func (b *Bus) noteBoundedAcked(seq uint64) {
	b.adopt.mu.Lock()
	sources := append(slices.Clone(b.adopt.fresh), b.adopt.older...)
	b.adopt.mu.Unlock()
	for _, s := range sources {
		if c, ok := s.cons.(*boundedCons); ok {
			c.done(seq)
		}
	}
}

// inheritSource is one durable on another seat's inbox, and whose it is.
type inheritSource struct {
	cons    jetstream.Consumer
	pred    string
	durable string
}

type adoptState struct {
	mu       sync.Mutex
	on       bool // this seat was started by marvel and holds a role
	ticks    int
	n        int
	budget   int    // inherited messages still to hand over at this start
	roleUpto uint64 // role mail up to here is owed to this seat, 0 for none
	roleAsk  uint64 // roleUpto to be, while whether the role was read is unknown
	// scans and plans keep what one beat finished for the next.
	scans    map[scanKey]*subjectScan
	plans    map[string]subjectPlan
	setAside int // messages left unread above the cap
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
	kctx, kcancel := callCtx(ctx)
	v.keys, v.keysErr = b.kv.Keys(kctx)
	if errors.Is(v.keysErr, jetstream.ErrNoKeysFound) {
		v.keysErr = nil
	}
	// The client library ends a listing quietly when its time is up, with part
	// of the keys or none, so that is a failed read too.
	if err := kctx.Err(); err != nil {
		v.keysErr = err
	}
	kcancel()
	sctx, scancel := callCtx(ctx)
	defer scancel()
	st, err := b.js.Stream(sctx, "AGENT_INBOX")
	if err != nil {
		return v, err
	}
	lctx, lcancel := callCtx(ctx)
	defer lcancel()
	l := st.ListConsumers(lctx)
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
	cut          bool // the scan stopped at adoptScanLimit
}

type scanKey struct {
	subject string
	upto    uint64
}

// subjectScan is how far the walk of one subject has got.
type subjectScan struct {
	seq  uint64
	seen []unreadMsg
	cut  bool
}

func callCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, adoptCallLimit)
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
	sctx, scancel := callCtx(ctx)
	defer scancel()
	st, err := b.js.Stream(sctx, "AGENT_INBOX")
	if err != nil {
		return p, err
	}
	var readers []*jetstream.ConsumerInfo
	var from uint64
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
	key := scanKey{subject, upto}
	b.adopt.mu.Lock()
	if b.adopt.scans == nil {
		b.adopt.scans = map[scanKey]*subjectScan{}
	}
	sc := b.adopt.scans[key]
	if sc == nil {
		sc = &subjectScan{seq: from}
		b.adopt.scans[key] = sc
	}
	b.adopt.mu.Unlock()
	for {
		gctx, gcancel := callCtx(ctx)
		raw, err := st.GetMsg(gctx, sc.seq+1, jetstream.WithGetMsgSubject(subject))
		gcancel()
		if errors.Is(err, jetstream.ErrMsgNotFound) {
			break
		}
		if err != nil {
			return p, err // the walk resumes here
		}
		if upto != 0 && raw.Sequence > upto {
			break
		}
		if len(sc.seen) == adoptScanLimit {
			sc.cut = true
			break
		}
		sc.seq = raw.Sequence
		sc.seen = append(sc.seen, unreadMsg{seq: raw.Sequence, at: raw.Time})
	}
	b.adopt.mu.Lock()
	delete(b.adopt.scans, key)
	b.adopt.mu.Unlock()
	p.cut = sc.cut
	top := from
	var unread []unreadMsg
	for _, m := range sc.seen {
		if slices.ContainsFunc(readers, func(i *jetstream.ConsumerInfo) bool { return covered(i, m) }) {
			top = m.seq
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
	// A retried connect asks for the position it asked for before: a create
	// that landed cannot be moved.
	if b.headPin != nil && *b.headPin != 0 {
		cfg.DeliverPolicy, cfg.OptStartSeq, cfg.OptStartTime = jetstream.DeliverByStartSequencePolicy, *b.headPin, nil
		return
	}
	st, err := b.js.Stream(ctx, "AGENT_INBOX")
	if err != nil {
		return
	}
	info, err := st.Info(ctx)
	if err != nil {
		return
	}
	cfg.DeliverPolicy, cfg.OptStartSeq, cfg.OptStartTime = jetstream.DeliverByStartSequencePolicy, info.State.LastSeq+1, nil
	if b.headPin != nil {
		*b.headPin = cfg.OptStartSeq
	}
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
		if cfg.OptStartSeq > 1 {
			b.adopt.roleAsk = cfg.OptStartSeq - 1
		}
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
	cctx, cancel := callCtx(ctx)
	defer cancel()
	cons, err := b.js.CreateOrUpdateConsumer(cctx, "AGENT_INBOX", cfg)
	return cons, name, err
}

// dueInbox is one inbox to take at this beat.
type dueInbox struct {
	subject, from string
	plan          subjectPlan
}

// source makes the durable for msgs. Nothing reads it until publish.
func (b *Bus) source(ctx context.Context, kind, subject, from string, msgs []unreadMsg) (*inheritSource, error) {
	cons, name, err := b.adoptDurable(ctx, kind, subject, msgs[0].seq)
	if err != nil {
		return nil, err
	}
	src := &inheritSource{cons: cons, pred: from, durable: name}
	if kind == "o" || subject == b.roleSubject(b.self.Workspace, b.self.Team, b.self.Role) {
		src.cons = newBoundedCons(cons, b.js, msgs)
	}
	return src, nil
}

// publishSources makes what take set up readable, both of a subject at once.
func (b *Bus) publishSources(fresh, older *inheritSource) {
	b.adopt.mu.Lock()
	defer b.adopt.mu.Unlock()
	if fresh != nil {
		b.adopt.fresh = append(b.adopt.fresh, fresh)
	}
	if older != nil {
		b.adopt.older = append(b.adopt.older, older)
	}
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
		var made, rest *inheritSource
		if len(fresh) > 0 {
			made, err = b.source(ctx, "a", d.subject, d.from, fresh)
		}
		if err == nil && len(older) > 0 {
			rest, err = b.source(ctx, "o", d.subject, d.from, older)
		}
		if err != nil {
			// The next beat takes the subject again, so nothing may stay of this
			// one. The step's time may be what ran out.
			if made != nil {
				dctx, cancel := context.WithTimeout(context.Background(), adoptCallLimit)
				b.dropSource(dctx, made)
				cancel()
			}
			if logf != nil {
				logf("adopt: reading %s's mail failed: %v", d.from, err)
			}
			continue
		}
		b.publishSources(made, rest)
		took += len(fresh)
		if len(older) > 0 {
			aside, inboxes = aside+len(older), inboxes+1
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
	// The next presence write waits on this step, so the whole of it has one limit.
	ctx, cancel := context.WithTimeout(ctx, adoptStepLimit)
	defer cancel()
	b.adopt.mu.Lock()
	on, ticks := b.adopt.on, b.adopt.ticks
	b.adopt.ticks++
	sources := append(slices.Clone(b.adopt.fresh), b.adopt.older...)
	b.adopt.mu.Unlock()
	if !on || (ticks >= adoptTicks && len(sources) == 0) {
		return
	}
	last := ticks == adoptTicks-1
	v, err := b.view(ctx)
	if err == nil {
		// Without presence nobody can be told apart from a seat that is back.
		err = v.keysErr
	}
	if err != nil {
		if logf != nil {
			logf("adopt: reading the bus failed: %v", err)
		}
		if last {
			b.noteNotTaken([]string{"any inbox, since presence or the durables could not be read"})
		}
		return
	}
	for _, s := range sources {
		if _, ok := s.cons.(*boundedCons); ok {
			// Drained: stop reading it. The durable stays, as the record of what was read.
			ictx, icancel := callCtx(ctx)
			info, err := s.cons.Info(ictx)
			icancel()
			if err == nil && info.NumPending == 0 && info.NumAckPending == 0 {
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
	// The last beat has no later one, so planning leaves the take half of the
	// time that is left.
	pctx := ctx
	if end, ok := ctx.Deadline(); ok && last {
		var pcancel context.CancelFunc
		pctx, pcancel = context.WithTimeout(ctx, time.Until(end)/2)
		defer pcancel()
	}
	role := b.roleSubject(b.self.Workspace, b.self.Team, b.self.Role)
	if b.adopt.roleAsk > 0 {
		if p, err := b.planSubject(pctx, v, role, b.adopt.roleAsk); err == nil {
			if p.acked {
				b.adopt.roleUpto = b.adopt.roleAsk
			}
			b.adopt.roleAsk = 0
		}
	}
	var due []dueInbox
	var unplanned []string
	add := func(subject, from string, upto uint64) bool {
		p, kept := b.adopt.plans[subject]
		if !kept {
			var err error
			if p, err = b.planSubject(pctx, v, subject, upto); err != nil {
				if logf != nil {
					logf("adopt: reading %s's mail failed: %v", from, err)
				}
				unplanned = append(unplanned, from)
				return false
			}
			if b.adopt.plans == nil {
				b.adopt.plans = map[string]subjectPlan{}
			}
			b.adopt.plans[subject] = p
			if p.cut {
				msg := fmt.Sprintf("only the first %d message(s) on %s were looked at; the rest stay unread, and older: true does not reach them", adoptScanLimit, from)
				b.noteStart(msg)
				b.noteStartLine(msg)
			}
		}
		due = append(due, dueInbox{subject, from, p})
		return true
	}
	// A linked successor is owed what its predecessor took over from the role
	// inbox, up to where its own role durable starts.
	lower := b.takenOver(v)
	// The role inbox is due on the beat the departed seats' inboxes are.
	// A linked successor is owed it whoever else is live.
	if b.adopt.roleUpto > 0 && !b.adopt.done[role] && ticks+1 >= lineageEmptyReads &&
		(predecessorID(b.self.AgentID) != "" || b.soleIn(v)) {
		if add(role, "the role inbox", b.adopt.roleUpto) && lower > 0 {
			// Mail below what the predecessor read on its own durable is owed
			// too, so none of it counts as older. The cap still applies.
			p := &due[len(due)-1].plan
			p.fresh = slices.DeleteFunc(slices.Concat(p.older, p.fresh), func(m unreadMsg) bool { return m.seq < lower })
			p.older = nil
		}
	} else {
		delete(b.adopt.plans, role) // a live seat of the role may be reading it
	}
	for subject, id := range b.candidates(v) {
		if !b.gone(v, id) {
			b.adopt.empties[subject] = 0
			delete(b.adopt.plans, subject) // it has been reading since
			continue
		}
		b.adopt.empties[subject]++
		if !b.adopt.done[subject] && b.adopt.empties[subject] >= lineageEmptyReads {
			if len(due) < adoptPerBeat {
				add(subject, id, 0)
			} else if last {
				unplanned = append(unplanned, id)
			}
		}
	}
	// The cap is shared newest first, so nothing is taken until every inbox due
	// is planned, or there is no later beat.
	if len(due) > 0 && (len(unplanned) == 0 || last) {
		b.take(ctx, due, logf)
	}
	if last {
		for _, d := range due {
			if !b.adopt.done[d.subject] {
				unplanned = append(unplanned, d.from)
			}
		}
		if b.adopt.roleAsk > 0 {
			unplanned = append(unplanned, "the role inbox")
		}
		b.noteNotTaken(unplanned)
	}
}

// noteNotTaken says what the takeover ended without.
func (b *Bus) noteNotTaken(from []string) {
	if len(from) == 0 {
		return
	}
	msg := "the takeover ended without the mail of: " + strings.Join(from, ", ") + "; it stays unread"
	b.noteStart(msg)
	b.noteStartLine(msg)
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
	al := ackLaterFrom(ctx)
	var first uint64
	var failed bool
	for _, s := range sources {
		c, ok := s.cons.(*boundedCons)
		if !ok {
			continue
		}
		if first == 0 {
			var err error
			if first, err = c.firstSeq(ctx); err != nil {
				return nil, err
			}
		}
		got := 0
		for !failed && len(items) < n && got < len(c.unread(first)) {
			dropped := 0
			next := drop(c, func(_ context.Context, _ jetstream.Msg, _ *Envelope, seq uint64) bool {
				b.noteInheritedDelivered(seq)
				return false
			})
			batch, _, err := pullNoWait(ctx, c, min(n-len(items), len(c.unread(first))), "local", b.handled,
				func(ctx context.Context, m jetstream.Msg, e *Envelope, seq uint64) bool {
					d := next(ctx, m, e, seq)
					if d {
						dropped++
					}
					return d
				})
			// A batch that came with an error is still held and will be acked, so
			// it goes in the reply like any other.
			for _, it := range batch {
				// Held or unhandled mail is gone at its ack, not here.
				if b.handled == nil && al == nil && !it.AckUnconfirmed {
					c.done(it.Seq)
				} else {
					got++
				}
				it.InheritedFrom, it.AgeSeconds = s.pred, sentAge(it.Env)
				items = append(items, it)
			}
			if err != nil {
				if len(items) == 0 {
					return nil, err
				}
				failed = true // the other sources are only counted
			}
			if len(batch) == 0 && dropped == 0 {
				break
			}
		}
		left += max(len(c.unread(first))-got, 0)
	}
	return map[string]any{"messages": items, "count": len(items), "remaining_older": left}, nil
}
