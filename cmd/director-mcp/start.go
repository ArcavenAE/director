package main

import (
	"fmt"
	"log"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

// DIRECTOR_START (I-634, DS2) is an explicit start for a durable this session
// creates. It is one of:
//
//	inherit        today's rules (the default; also what an unset value means)
//	head           start after the stream's last message when the durable is made
//	after:<seq>    start after that stream sequence
//	since:<time>   start at the first message at or after an RFC3339 time
//	all            deliver everything the stream still holds
//
// It is read only when a durable is created and never moves an existing one: a
// durable that already exists keeps its position. It applies to the global
// durable and to the local own and role durables, not to the inherit durable
// (localinherit.go) and not to a rebuild after the broker lost a durable, which
// resumes after the session's own acks. A value that does not parse is logged
// and treated as inherit. after:<seq> names a sequence in the stream of each
// tier it is applied to, and the two tiers number their streams separately.

type startMode int

const (
	startInherit startMode = iota
	startHead
	startAfter
	startSince
	startAll
)

type startSpec struct {
	mode  startMode
	seq   uint64
	since time.Time
	raw   string
}

// parseStart reads one DIRECTOR_START value. The empty string is inherit.
func parseStart(raw string) (startSpec, error) {
	switch raw {
	case "", "inherit":
		return startSpec{mode: startInherit, raw: raw}, nil
	case "head":
		return startSpec{mode: startHead, raw: raw}, nil
	case "all":
		return startSpec{mode: startAll, raw: raw}, nil
	}
	if v, ok := strings.CutPrefix(raw, "after:"); ok {
		n, err := strconv.ParseUint(v, 10, 64)
		if err != nil {
			return startSpec{}, fmt.Errorf("after: wants a stream sequence (a whole number), got %q", v)
		}
		return startSpec{mode: startAfter, seq: n, raw: raw}, nil
	}
	if v, ok := strings.CutPrefix(raw, "since:"); ok {
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			return startSpec{}, fmt.Errorf("since: wants an RFC3339 time, got %q", v)
		}
		return startSpec{mode: startSince, since: t, raw: raw}, nil
	}
	return startSpec{}, fmt.Errorf("want inherit, head, after:<seq>, since:<RFC3339> or all, got %q", raw)
}

// startFromEnv reads DIRECTOR_START. A value that does not parse is logged and
// read as inherit.
func startFromEnv() startSpec {
	raw := os.Getenv("DIRECTOR_START")
	s, err := parseStart(raw)
	if err != nil {
		log.Printf("director-mcp: DIRECTOR_START=%q ignored, treated as inherit: %v", raw, err)
		return startSpec{mode: startInherit, raw: raw}
	}
	return s
}

// set reports whether the value overrides the inherited start.
func (s startSpec) set() bool { return s.mode != startInherit }

// apply points cfg at the requested start. On the global tier head is handled
// by startAtHead, which reads the stream head and starts after it; apply is not
// used for it there. On the local tier apply sets DeliverNew for startHead.
func (s startSpec) apply(cfg *jetstream.ConsumerConfig) {
	cfg.OptStartSeq = 0
	cfg.OptStartTime = nil
	switch s.mode {
	case startAfter:
		cfg.DeliverPolicy = jetstream.DeliverByStartSequencePolicy
		cfg.OptStartSeq = s.seq + 1
	case startSince:
		cfg.DeliverPolicy = jetstream.DeliverByStartTimePolicy
		t := s.since
		cfg.OptStartTime = &t
	case startAll:
		cfg.DeliverPolicy = jetstream.DeliverAllPolicy
	case startHead:
		cfg.DeliverPolicy = jetstream.DeliverNewPolicy
	}
}

// note is the start note for a tier whose durable the setting started.
func (s startSpec) note(tier string) string {
	n := fmt.Sprintf("%s inbox started where DIRECTOR_START=%s said, not where the seat's earlier durables would have put it", tier, s.raw)
	if s.mode == startAll || s.mode == startAfter || s.mode == startSince {
		return withReplayCaution(n)
	}
	return n
}

// line is the one-line start form for a tier whose durable the setting started:
// "<tier> start: head | after <seq> | since <time> | all (DIRECTOR_START=<raw>)".
func (s startSpec) line(tier string) string {
	kind := "all"
	switch s.mode {
	case startHead:
		kind = "head"
	case startAfter:
		kind = fmt.Sprintf("after %d", s.seq)
	case startSince:
		kind = "since " + s.since.UTC().Format(time.RFC3339)
	}
	return fmt.Sprintf("%s start: %s (DIRECTOR_START=%s)", tier, kind, s.raw)
}
