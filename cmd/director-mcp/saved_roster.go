package main

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"
)

// The FOR filter's roster read for the cue shares one short deadline with the
// peek (streamReadTimeout). When it runs past that, the message is delivered on
// a doubt, the cue wakes the seat, and the drain, which waits longer, drops the
// mail: a turn that reads nothing. So a late read lets the cue's count decide
// from the last complete roster. That answer can only leave a message out. The
// count it changes is the cue's, and the same count feeds the seat's presence
// row (unread_deliverable_global), its pending age and the heartbeat. It acks
// nothing and sends no notice, and it is kept for savedCountReuse at most.
//
// A cut-short read is a failed read (keepRoster), so on its own it is a doubt.
//
// A message is left out only when every name on its FOR lines resolves, in the
// saved roster, to another seat. A name that is new, missing, stale or shared
// between teams counts the message as before, and so does every other doubt.
// This seat's own names are matched against its own identity, which does not
// come from the roster, so a successor keeps its mail.

// savedRosterMaxAge is how old the saved roster may be and still be trusted to
// leave mail out of the cue. It is the age at which a presence row stops proving a seat
// (forRowFresh), so the cue never trusts a list longer than the filter trusts
// one row of it. It limits the trust, not the delay: mail that a newer roster
// would hand this seat can be announced this much later, plus the wait for the
// next successful sample (one is tried every 2 s).
var savedRosterMaxAge = forRowFresh

// savedRosterRefreshAfter is the age under which the saved roster is not read
// again behind a late cue read, so a slow hub is not asked on every poll.
var savedRosterRefreshAfter = 30 * time.Second

// savedCountReuse bounds how long a count decided by the saved roster is reused
// for an unchanged durable position. New mail changes the position, so it is
// counted at once.
var savedCountReuse = 5 * time.Second

// savedRosterRefreshTimeout bounds the one read made behind a late cue read.
// Without it a seat whose reads are always late for the cue would save nothing.
var savedRosterRefreshTimeout = 5 * time.Second

type savedRoster struct {
	mu         sync.Mutex
	rows       []map[string]any
	at         time.Time // when the read that gave rows began; zero: nothing saved
	refreshing atomic.Bool
	life       context.Context // ends when the bus closes; made on first use
	end        context.CancelFunc
}

// lifetime is the parent of the reads this slot starts.
func (s *savedRoster) lifetime() context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.life == nil {
		s.life, s.end = context.WithCancel(context.Background())
	}
	return s.life
}

// stop ends a read in flight and any later one.
func (s *savedRoster) stop() {
	s.lifetime()
	s.end()
}

// age is how long ago, on the filter's clock, the saved roster was read. It is
// wall time: the monotonic clock stops while a Mac sleeps. ok is false with
// nothing saved, and for a roster read after the time the clock now gives.
func (s *savedRoster) age(now time.Time) (time.Duration, bool) {
	_, at := s.get()
	if at.IsZero() {
		return 0, false
	}
	d := now.Round(0).Sub(at.Round(0))
	return d, d >= 0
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

// keepRoster wraps the FOR filter's roster read. A read whose context ended
// before it returned is a failed read: records returns the rows it got, and no
// error, when the deadline ends part way through, and a name missing from part
// of a roster must not get a message acked. With the context already ended it
// answers so without reading, so the rest of a list costs no further reads. A
// complete answer, with every row readable, is kept for the cue.
func (g *globalTier) keepRoster(read func(context.Context) ([]map[string]any, presenceScan, error)) func(context.Context) ([]map[string]any, error) {
	return func(ctx context.Context) ([]map[string]any, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var began time.Time
		if g.forFilter != nil && g.forFilter.now != nil {
			began = g.forFilter.now()
		}
		rows, scan, err := read(ctx)
		if err == nil {
			err = ctx.Err()
		}
		if err != nil {
			return nil, err
		}
		if scan.Unreadable == 0 && !began.IsZero() {
			g.saved.put(rows, began)
		}
		return rows, nil
	}
}

// cueDecide is decideOff for the cue's reads of a list of messages, over one
// roster read. saved is true when the read was late and the saved roster left
// the message out.
func (g *globalTier) cueDecide() func(ctx context.Context, e *Envelope) (drop bool, text string, doubt, off, saved bool) {
	live := g.forFilter.roster
	late := false
	cut := false // the read did not run to its end: late, or the caller gave up
	roster := rosterOnce(func(ctx context.Context) ([]map[string]any, error) {
		rows, err := live(ctx)
		if ctx.Err() != nil {
			cut = true
			late = late || errors.Is(ctx.Err(), context.DeadlineExceeded)
		}
		return rows, err
	})
	return func(ctx context.Context, e *Envelope) (bool, string, bool, bool, bool) {
		drop, text, doubt, off := g.forFilter.decideOff(ctx, e, roster)
		if !cut || !(doubt || drop) {
			return drop, text, doubt, off, false
		}
		if late {
			if age, ok := g.saved.age(g.forFilter.now()); !ok || age >= savedRosterRefreshAfter {
				g.refreshRoster()
			}
			if g.placedBySaved(ctx, e) {
				return true, text, false, false, true
			}
		}
		return false, text, true, false, false
	}
}

// placedBySaved reports that the saved roster, young enough, puts every name on
// the message's FOR lines on another seat. Row freshness is judged at the time
// the roster was read.
func (g *globalTier) placedBySaved(ctx context.Context, e *Envelope) bool {
	rows, at := g.saved.get()
	f := g.forFilter
	if age, ok := g.saved.age(f.now()); !ok || age > savedRosterMaxAge {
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
	parent := g.saved.lifetime()
	go func() {
		defer g.saved.refreshing.Store(false)
		ctx, cancel := context.WithTimeout(parent, savedRosterRefreshTimeout)
		defer cancel()
		_, _ = read(ctx) // keepRoster saves a complete answer
	}()
}
