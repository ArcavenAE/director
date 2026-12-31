package main

import (
	"math"
	"time"
)

// I-1248 PR 2: over-bound is judged on what the seat will be handed.
//
// A seat with the global FOR filter on holds other seats' mail on its durable
// until its next pull, and the cue sends no notice for it. The durable's raw
// oldest message is therefore not the seat's wait. The seat writes what it
// will be handed, and the age of it, in its own presence row
// (unread_deliverable_*, oldest_pending_s; unread_deliverable.go), and the
// reader judges on those wherever the row carries them:
//
//	deliverable 0              not over_bound; raw mail left is the foreign backlog
//	deliverable > 0, fresh     over_bound when the seat's own age is past the bound
//	deliverable > 0, stale     not over_bound; age_state "stale"
//	deliverable > 0, no age    not over_bound; age_state "age-unreadable", never 0
//
// A row with no unread_deliverable_* (an older shim) keeps the raw judgement,
// on both paths and whether or not its presence row is fresh: the freshness
// rule is for the rows that carry a count a stopped seat could have left at 0.
//
// A self-reported seat (the global path that reads presence rows only) has no
// foreign count. The seat writes oldest_pending_s and unread_deliverable_*,
// and no shim writes a raw count to presence, so there is nothing to subtract.

// Values of the age_state field.
const (
	ageStateRawOldest     = "raw-oldest"
	ageStateStale         = "stale"
	ageStateAgeUnreadable = "age-unreadable"
)

// selfReport is the part of a presence row that says what the seat will be
// handed. Each field is nil when the row does not carry a usable value.
type selfReport struct {
	delivLocal, delivGlobal, delivTotal *uint64
	age                                 *float64
	hold                                *float64 // the seat's hold_s, when it holds mail longer than the default
}

func countField(v any) *uint64 {
	f, ok := ageSeconds(v)
	if !ok || math.IsNaN(f) || math.IsInf(f, 0) || f < 0 {
		return nil
	}
	n := uint64(f)
	return &n
}

// readSelfReport fills the report from a decoded presence record.
func (s *selfReport) readSelfReport(rec map[string]any) {
	if h, ok := ageSeconds(rec["hold_s"]); ok {
		s.hold = &h
	}
	s.delivLocal = countField(rec["unread_deliverable_local"])
	s.delivGlobal = countField(rec["unread_deliverable_global"])
	s.delivTotal = countField(rec["unread_deliverable"])
	if v, ok := rec["oldest_pending_s"]; ok {
		if f, ok := ageSeconds(v); ok && !math.IsNaN(f) && !math.IsInf(f, 0) && f >= 0 {
			s.age = &f
		}
	}
}

// deliverableForTier is the seat's figure for one stream: the local tier for
// AGENT_INBOX, the global tier otherwise.
func (s selfReport) deliverableForTier(stream string) (uint64, bool) {
	p := s.delivGlobal
	if stream == "AGENT_INBOX" {
		p = s.delivLocal
	}
	if p == nil {
		return 0, false
	}
	return *p, true
}

// deliverableAll is the figure over both tiers, for a report that covers the
// seat as a whole (oldest_pending_s covers both).
func (s selfReport) deliverableAll() (uint64, bool) {
	if s.delivTotal != nil {
		return *s.delivTotal, true
	}
	if s.delivLocal == nil && s.delivGlobal == nil {
		return 0, false
	}
	var n uint64
	if s.delivLocal != nil {
		n += *s.delivLocal
	}
	if s.delivGlobal != nil {
		n += *s.delivGlobal
	}
	return n, true
}

// presenceFresh reports whether the row's ts is within the presence TTL of
// now. A ts that is missing or does not parse is not fresh: nothing the row
// says about its age can then be told from a seat that stopped writing.
func presenceFresh(ts string, now time.Time) bool {
	t, err := time.Parse(time.RFC3339, ts)
	if err != nil {
		return false
	}
	return now.Sub(t) <= presenceTTL
}
