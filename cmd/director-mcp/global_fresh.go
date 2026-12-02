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
		return found, nil
	}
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

// earlierKind says how an earlier instance's global durable started, in the
// order earlierStart prefers them when it finds several.
type earlierKind int

const (
	earlierAll  earlierKind = iota // deliver all, acked nothing
	earlierHead                    // no global durable, or one that began at the head
	earlierTime                    // by start time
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
		return earlierPoint{kind: earlierHead, who: who, why: "it has no global durable, so it never read the hub inbox"}, nil
	}
	if err != nil {
		return earlierPoint{}, err
	}
	info, err := cons.Info(cctx)
	if err != nil {
		return earlierPoint{}, err
	}
	if !sameSubjects(filterSubjects(info.Config), []string{g.cfg.inboxSubject()}) {
		return earlierPoint{kind: earlierHead, who: who, why: "its global durable does not read this inbox"}, nil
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
	return earlierPoint{kind: earlierHead, who: who, why: "it started at the stream head"}, nil
}

// earlierStart points cfg where the found earlier instances started: after the
// highest ack floor or start sequence among them, else at the latest start
// time, else at the head, else (all of them replayed from the beginning and
// acked nothing) at the beginning. It returns the sequence the durable resumes
// after, to seed its acks, and false when an instance's durable could not be
// read, in which case the caller keeps the replay and floorWhy says why. It
// sets startNote.
func (g *globalTier) earlierStart(ctx context.Context, agentID string, cfg *jetstream.ConsumerConfig) (uint64, bool) {
	var best *earlierPoint
	for _, e := range g.earlier {
		pt, err := g.earlierPointOf(ctx, e)
		if err != nil {
			g.floorWhy = fmt.Sprintf("reading earlier instance %s_%s's global durable failed (%v)", e.agent, e.inst, err)
			return 0, false
		}
		if best == nil || pt.kind > best.kind || (pt.kind == best.kind && (pt.seq > best.seq || pt.at.After(best.at))) {
			p := pt
			best = &p
		}
	}
	if best == nil {
		return 0, false
	}
	var floor uint64
	switch best.kind {
	case earlierSeq:
		cfg.DeliverPolicy = jetstream.DeliverByStartSequencePolicy
		cfg.OptStartSeq = best.seq
		floor = best.seq - 1
		g.startNote = fmt.Sprintf("global inbox started %s, where earlier instance %s stopped", best.why, best.who)
	case earlierTime:
		at := best.at
		cfg.DeliverPolicy = jetstream.DeliverByStartTimePolicy
		cfg.OptStartTime = &at
		g.startNote = fmt.Sprintf("global inbox started %s, where earlier instance %s started", best.why, best.who)
	case earlierHead:
		g.startAtHead(ctx, cfg)
		g.startNote = fmt.Sprintf("global inbox started at the stream head because earlier instance %s: %s (%s on stream %s)", best.who, best.why, skippedPhrase(g.skipped, g.skippedKnown), g.cfg.streamName())
	default:
		g.startNote = fmt.Sprintf("global inbox started at the beginning of the stream, as earlier instance %s did: %s", best.who, best.why)
	}
	log.Printf("director-mcp: global durable for %s: %s", agentID, g.startNote)
	return floor, true
}
