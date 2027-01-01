package main

import (
	"context"
	"sync"
	"sync/atomic"
	"time"
)

// The FOR filter's roster read for the cue shares one short deadline with the
// peek (streamReadTimeout). When it runs past that, the message is delivered on
// a doubt, the cue wakes the seat, and the drain, which waits longer, drops the
// mail: a turn that reads nothing. So a late read lets the cue, and only the
// cue, decide from the last complete roster. That answer can only leave a
// message out of the cue. It acks nothing, sends no notice, and is not stored,
// so the next poll reads the roster again.
//
// A message is left out only when every name on its FOR lines resolves, in the
// saved roster, to another seat. A name that is new, missing, stale or shared
// between teams counts the message as before, and so does every other doubt.
// This seat's own names are matched against its own identity, which does not
// come from the roster, so a successor keeps its mail.

// savedRosterMaxAge is how old the saved roster may be and still leave mail
// out of the cue. It is the age at which a presence row stops proving a seat
// (forRowFresh), so the cue never trusts a list longer than the filter trusts
// one row of it. Mail that a newer roster would hand this seat is therefore
// announced at most this much later.
var savedRosterMaxAge = forRowFresh

// savedRosterRefreshTimeout bounds the one read made behind a late cue read.
// Without it a seat whose reads are always late for the cue would save nothing.
var savedRosterRefreshTimeout = 5 * time.Second

type savedRoster struct {
	mu         sync.Mutex
	rows       []map[string]any
	at         time.Time // when the read that gave rows began; zero: nothing saved
	refreshing atomic.Bool
}

func (s *savedRoster) put(rows []map[string]any, at time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if at.Before(s.at) {
		return // a slower, older read finishing late
	}
	s.rows, s.at = rows, at
}

func (s *savedRoster) get() ([]map[string]any, time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rows, s.at
}

// keepRoster wraps the FOR filter's roster read so a complete answer is kept
// for the cue. An answer is complete when it came back inside its deadline with
// every row readable: records returns the rows it got, and no error, when the
// deadline ends part way through.
func (g *globalTier) keepRoster(read func(context.Context) ([]map[string]any, presenceScan, error)) func(context.Context) ([]map[string]any, error) {
	return func(ctx context.Context) ([]map[string]any, error) {
		var began time.Time
		if g.forFilter != nil && g.forFilter.now != nil {
			began = g.forFilter.now()
		}
		rows, scan, err := read(ctx)
		if err == nil && ctx.Err() == nil && scan.Unreadable == 0 && !began.IsZero() {
			g.saved.put(rows, began)
		}
		return rows, err
	}
}

// cueDecide is decideOff for the cue's reads of a list of messages, over one
// roster read. saved is true when the read was late and the saved roster left
// the message out.
func (g *globalTier) cueDecide() func(ctx context.Context, e *Envelope) (drop bool, text string, doubt, off, saved bool) {
	live := g.forFilter.roster
	late := false
	roster := rosterOnce(func(ctx context.Context) ([]map[string]any, error) {
		rows, err := live(ctx)
		if ctx.Err() != nil {
			late = true
		}
		return rows, err
	})
	return func(ctx context.Context, e *Envelope) (bool, string, bool, bool, bool) {
		drop, text, doubt, off := g.forFilter.decideOff(ctx, e, roster)
		if late && (doubt || drop) {
			g.refreshRoster()
			if g.placedBySaved(ctx, e) {
				return true, text, false, false, true
			}
		}
		return drop, text, doubt, off, false
	}
}

// placedBySaved reports that the saved roster, young enough, puts every name on
// the message's FOR lines on another seat. Row freshness is judged at the time
// the roster was read.
func (g *globalTier) placedBySaved(ctx context.Context, e *Envelope) bool {
	rows, at := g.saved.get()
	f := g.forFilter
	if at.IsZero() || f.now().Sub(at) > savedRosterMaxAge {
		return false
	}
	view := &forFilter{
		agentID: f.agentID, team: f.team, role: f.role, cluster: f.cluster, standsIn: f.standsIn,
		now:    func() time.Time { return at },
		logf:   f.logf,
		note:   func(string, ...any) {},
		roster: func(context.Context) ([]map[string]any, error) { return rows, nil },
	}
	drop, _, doubt, _ := view.decideOff(ctx, e, view.roster)
	if !drop || doubt {
		return false
	}
	// decideOff also drops a name no row answers to, for a seat that is not the
	// supervisor of record. A saved roster may simply predate that name.
	for _, line := range forTexts(e.Content.Data) {
		names, _ := forList(line)
		for _, tok := range names {
			name, cluster := forSplit(tok)
			if view.seatClass(name, cluster, rows) != seatOther {
				return false
			}
		}
	}
	return true
}

// refreshRoster reads the roster once behind a late cue read, on its own longer
// deadline. One read runs at a time.
func (g *globalTier) refreshRoster() {
	if !g.saved.refreshing.CompareAndSwap(false, true) {
		return
	}
	read := g.forFilter.roster
	go func() {
		defer g.saved.refreshing.Store(false)
		ctx, cancel := context.WithTimeout(context.Background(), savedRosterRefreshTimeout)
		defer cancel()
		_, _ = read(ctx) // keepRoster saves a complete answer
	}()
}
