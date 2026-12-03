package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

// earlierDurableProbe says whether the seat, its explicit predecessor or an
// earlier generation of its replica has left a durable on the hub stream,
// live or departed, acked or not (director#594). Only a clean "no" lets a new
// durable start at the stream head. It lists the hub stream's consumers; a
// cluster credential may not, and then it reads the local durables every
// instance also holds (mcp_<agent>_<instance> on AGENT_INBOX). A var so tests
// can make the lookup fail.
var earlierDurableProbe = func(ctx context.Context, g *globalTier, agentID, self string) (bool, error) {
	pred := predecessorID(agentID)
	me, hasGen := parseGenID(agentID)
	mine := func(prefix, name string) bool {
		rest, ok := strings.CutPrefix(name, prefix)
		if !ok {
			return false
		}
		i := strings.LastIndexByte(rest, '_')
		// A seat's own local durables can carry a suffix after the instance, so it
		// comes off before the instance compare: none of them is an earlier one.
		if i <= 0 || i == len(rest)-1 || trimLocalSuffix(rest[i+1:]) == self {
			return false
		}
		agent := rest[:i]
		if agent == agentID || (pred != "" && agent == pred) || (hasGen && earlierGeneration(name, prefix, me)) {
			g.noteEarlier(agent, trimLocalSuffix(rest[i+1:]))
			return true
		}
		return false
	}
	g.earlier = nil
	filters := []string{g.cfg.inboxSubject()}
	lctx, lcancel := context.WithTimeout(ctx, floorListTimeout)
	found, err := g.hubHasEarlier(lctx, mine, filters)
	lcancel()
	if err == nil {
		g.earlierVia = "on the hub"
		return found, nil
	}
	g.earlierVia = "by local name only"
	nctx, ncancel := context.WithTimeout(ctx, floorListTimeout)
	defer ncancel()
	st, serr := g.local.Stream(nctx, "AGENT_INBOX")
	if serr != nil {
		return false, serr
	}
	names := st.ConsumerNames(nctx)
	hit := false
	for name := range names.Name() {
		if mine("mcp_", name) {
			hit = true // keep going: every found instance is read by name afterwards
		}
	}
	if hit {
		return true, nil
	}
	return false, names.Err()
}

// trimLocalSuffix takes one local durable suffix off the end of a durable
// name's instance part: "-role" on a role holder's second durable (durableOf),
// "-inherit" on the durable that reads a predecessor's mail (startInherit).
func trimLocalSuffix(inst string) string {
	for _, suf := range []string{"-role", "-inherit"} {
		if r, cut := strings.CutSuffix(inst, suf); cut {
			return r
		}
	}
	return inst
}

func (g *globalTier) hubHasEarlier(ctx context.Context, mine func(prefix, name string) bool, filters []string) (bool, error) {
	st, err := g.js.Stream(ctx, g.cfg.streamName())
	if err != nil {
		return false, err
	}
	lister := st.ListConsumers(ctx)
	found := false
	for info := range lister.Info() {
		if mine("mcp_global_", info.Name) && sameSubjects(filterSubjects(info.Config), filters) {
			found = true
		}
	}
	return found, lister.Err()
}

// headPoint reads the hub stream once: how many messages it holds for the
// seat's inbox subject, the stream's first retained and last sequence, both as of the same
// read, so the durable can start at last+1 and the start note describes the
// same point. ok is false when the credential cannot read the stream's state,
// so the note says UNKNOWN and never 0.
func (g *globalTier) headPoint(ctx context.Context) (n, first, last uint64, ok bool) {
	cctx, cancel := context.WithTimeout(ctx, floorListTimeout)
	defer cancel()
	st, err := g.js.Stream(cctx, g.cfg.streamName())
	if err != nil {
		return 0, 0, 0, false
	}
	subj := g.cfg.inboxSubject()
	info, err := st.Info(cctx, jetstream.WithSubjectFilter(subj))
	if err != nil {
		return 0, 0, 0, false
	}
	return info.State.Subjects[subj], info.State.FirstSeq, info.State.LastSeq, true
}

// earlierInst is one earlier instance of the seat, its predecessor or an
// earlier generation that the probe found, by agent id and instance.
type earlierInst struct{ agent, inst string }

// noteEarlier records a found instance once, so the start can be read from its
// global durable. A role or inherit durable of the same instance is the same
// instance.
func (g *globalTier) noteEarlier(agent, inst string) {
	e := earlierInst{agent, inst}
	for _, have := range g.earlier {
		if have == e {
			return
		}
	}
	g.earlier = append(g.earlier, e)
}

// earlierKind says how an earlier instance's global durable started.
type earlierKind int

const (
	earlierNone earlierKind = iota // never read the hub inbox: no hub durable, or one on another subject
	earlierAll                     // deliver all, acked nothing: it read from the beginning
	earlierTime                    // by start time, or from its creation with nothing acked
	earlierSeq                     // by start sequence, or after its ack floor
)

type earlierPoint struct {
	kind earlierKind
	seq  uint64
	at   time.Time
	who  string
	why  string
}

// earlierPointOf reads one found instance's global durable by name, which a
// cluster credential may do where it cannot list the stream. A durable that does
// not exist, or does not filter the seat's hub inbox, means the instance never
// read the hub inbox: it starts at the head.
func (g *globalTier) earlierPointOf(ctx context.Context, e earlierInst) (earlierPoint, error) {
	who := e.agent + "_" + e.inst
	cctx, cancel := context.WithTimeout(ctx, floorListTimeout)
	defer cancel()
	cons, err := g.js.Consumer(cctx, g.cfg.streamName(), globalDurable(e.agent, e.inst))
	if errors.Is(err, jetstream.ErrConsumerNotFound) {
		return earlierPoint{kind: earlierNone, who: who, why: "it has no global durable, so it never read the hub inbox"}, nil
	}
	if err != nil {
		return earlierPoint{}, err
	}
	info, err := cons.Info(cctx)
	if err != nil {
		return earlierPoint{}, err
	}
	if !sameSubjects(filterSubjects(info.Config), []string{g.cfg.inboxSubject()}) {
		return earlierPoint{kind: earlierNone, who: who, why: "its global durable does not read this inbox"}, nil
	}
	switch {
	case info.AckFloor.Stream > 0:
		return earlierPoint{kind: earlierSeq, seq: info.AckFloor.Stream + 1, who: who, why: fmt.Sprintf("after its ack floor %d", info.AckFloor.Stream)}, nil
	case info.Config.DeliverPolicy == jetstream.DeliverByStartSequencePolicy:
		return earlierPoint{kind: earlierSeq, seq: info.Config.OptStartSeq, who: who, why: fmt.Sprintf("at its own start sequence %d, because it acked nothing", info.Config.OptStartSeq)}, nil
	case info.Config.DeliverPolicy == jetstream.DeliverByStartTimePolicy && info.Config.OptStartTime != nil:
		return earlierPoint{kind: earlierTime, at: *info.Config.OptStartTime, who: who, why: fmt.Sprintf("at its own start time %s, because it acked nothing", info.Config.OptStartTime.UTC().Format(time.RFC3339))}, nil
	case info.Config.DeliverPolicy == jetstream.DeliverAllPolicy:
		return earlierPoint{kind: earlierAll, who: who, why: "it started at the beginning of the stream and acked nothing"}, nil
	}
	// Started at the head (policy new or last) and acked nothing: it read from its
	// creation on, so its start is the time it was created.
	return earlierPoint{kind: earlierTime, at: info.Created, who: who, why: fmt.Sprintf("at the time it was created, %s, because it started at the stream head and acked nothing", info.Created.UTC().Format(time.RFC3339))}, nil
}

// earlierStart points cfg at the LOWEST start among the found earlier instances
// that read the hub inbox, and at the head only when none did (DS6c, director
// ruling 01M8W9BYWC). Mail an instance left unread is then never skipped; the
// price is that the seat may read again mail another instance already acked,
// a duplicate and never a loss. Among starts that read the inbox: any that began
// at the beginning means the beginning; otherwise the lowest sequence; otherwise
// the earliest time. Sequences and times cannot be ordered against each other
// without reading the stream, so a mix of the two also starts at the beginning.
// It returns the sequence the durable resumes after, to seed its acks, and false
// when an instance's durable could not be read, in which case the caller keeps
// the replay and floorWhy says why. It sets startNote.
func (g *globalTier) earlierStart(ctx context.Context, agentID string, cfg *jetstream.ConsumerConfig) (uint64, bool) {
	var lowSeq, lowTime, none, all *earlierPoint
	for _, e := range g.earlier {
		pt, err := g.earlierPointOf(ctx, e)
		if err != nil {
			g.floorWhy = fmt.Sprintf("reading earlier instance %s_%s's global durable failed (%v)", e.agent, e.inst, err)
			return 0, false
		}
		p := pt
		switch pt.kind {
		case earlierNone:
			none = &p
		case earlierAll:
			all = &p
		case earlierSeq:
			if lowSeq == nil || pt.seq < lowSeq.seq {
				lowSeq = &p
			}
		case earlierTime:
			if lowTime == nil || pt.at.Before(lowTime.at) {
				lowTime = &p
			}
		}
	}
	var floor uint64
	switch {
	case all != nil:
		g.startNote = withReplayCaution(fmt.Sprintf("global inbox started at the beginning of the stream, as earlier instance %s did: %s", all.who, all.why))
		g.startLine = fmt.Sprintf("global start: all (%s)", g.earlierSource(all))
	case lowSeq != nil && lowTime != nil:
		g.startNote = withReplayCaution(fmt.Sprintf("global inbox started at the beginning of the stream, because earlier instances %s (a sequence start) and %s (a time start) cannot be ordered against each other", lowSeq.who, lowTime.who))
		g.startLine = fmt.Sprintf("global start: all (earlier instances %s (a sequence start) and %s (a time start) cannot be ordered against each other%s)", lowSeq.who, lowTime.who, g.viaSuffix())
	case lowSeq != nil:
		cfg.DeliverPolicy = jetstream.DeliverByStartSequencePolicy
		cfg.OptStartSeq = lowSeq.seq
		floor = lowSeq.seq - 1
		g.startLine = fmt.Sprintf("global start: after %d (%s)", floor, g.earlierSource(lowSeq))
		g.startNote = withReplayCaution(fmt.Sprintf("global inbox started %s, where earlier instance %s stopped, the lowest start among the instances that read the hub inbox", lowSeq.why, lowSeq.who))
	case lowTime != nil:
		at := lowTime.at
		cfg.DeliverPolicy = jetstream.DeliverByStartTimePolicy
		cfg.OptStartTime = &at
		g.startLine = fmt.Sprintf("global start: since %s (%s)", at.UTC().Format(time.RFC3339), g.earlierSource(lowTime))
		g.startNote = withReplayCaution(fmt.Sprintf("global inbox started %s, where earlier instance %s started, the earliest start among the instances that read the hub inbox", lowTime.why, lowTime.who))
	case none != nil:
		g.startAtHead(ctx, cfg)
		g.startLine = fmt.Sprintf("global start: head (no earlier instance read the hub inbox: %s: %s; %s)", none.who, none.why, skippedPhrase(g.skipped, g.skippedKnown))
		g.startNote = fmt.Sprintf("global inbox started at the stream head because no earlier instance read the hub inbox (%s: %s; %s on stream %s)", none.who, none.why, skippedPhrase(g.skipped, g.skippedKnown), g.cfg.streamName())
	default:
		return 0, false
	}
	log.Printf("director-mcp: global durable for %s: %s", agentID, g.startNote)
	return floor, true
}

// viaSuffix says how the probe matched the earlier instances, for a start line:
// ", matched on the hub" or ", matched by local name only". Empty when the probe
// did not record it (a stubbed probe).
func (g *globalTier) viaSuffix() string {
	if g.earlierVia == "" {
		return ""
	}
	return ", matched " + g.earlierVia
}

// earlierSource is the source part of a start line: the earlier instance that
// decided the start, how it was matched, and why its start is where it is.
func (g *globalTier) earlierSource(p *earlierPoint) string {
	return fmt.Sprintf("earlier instance %s%s: %s", p.who, g.viaSuffix(), p.why)
}
