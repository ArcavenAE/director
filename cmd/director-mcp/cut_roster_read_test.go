package main

import (
	"context"
	"testing"
	"time"
)

// A roster read whose deadline passes part way through returns the rows it got
// and no error. The FOR filter must take it as a failed read: a name missing
// from part of a roster is not a name missing from the roster, and an ack on
// that answer loses the message for good.

// cutRead is a roster read that runs to the end of its deadline and hands back
// only the rows it had by then, as records() does.
func cutRead(rows []map[string]any) func(context.Context) ([]map[string]any, presenceScan, error) {
	return func(ctx context.Context) ([]map[string]any, presenceScan, error) {
		<-ctx.Done()
		return rows, presenceScan{Keys: len(rows) + 1, Matched: len(rows) + 1, Unreadable: 1}, nil
	}
}

// cutFilter is the filter of a seat of team ops on c1 whose roster reads are cut
// short, before the row of the seat the mail is for.
func cutFilter(g *globalTier, agentID, role string) *forFilter {
	return &forFilter{
		agentID: agentID, team: "ops", role: role, cluster: "c1",
		now:    func() time.Time { return forNow },
		logf:   func(string, ...any) {},
		roster: g.keepRoster(cutRead(forTestRows()[2:3])),
	}
}

func TestForeignSweepKeepsMailWhenTheRosterReadIsCutShort(t *testing.T) {
	r := newNoticeRig(t)
	b := r.supervisor(t, "operator-g3-0")
	b.global.forFilter = cutFilter(b.global, "operator-g3-0", "supervisor")
	pubEnv(t, r.ctx, r.gjs, clusterSubject, "m1", "REQUEST", "FOR alpha-supervisor-g1-0\nsomeone else's, if the roster could say so")
	if n := b.sweepForeignTick(r.ctx, nil); n != 0 {
		t.Errorf("the sweep acked %d on a roster read that was cut short, want 0", n)
	}
	if w, _ := sweepCounts(t, r, b); w != 1 {
		t.Errorf("%d waiting, want 1: the mail is kept", w)
	}
	if got := r.directorNotices(t); len(got) != 0 {
		t.Errorf("%d off-roster notices sent on part of a roster, want 0", len(got))
	}
}

func TestForFilterTakesACutShortRosterReadAsADoubt(t *testing.T) {
	g := &globalTier{}
	f := cutFilter(g, "operator-g2-0", "builder")
	g.forFilter = f
	e := &Envelope{Content: Content{Data: "FOR alpha-lead\nplease look"}}
	for name, make := range map[string]func() (context.Context, context.CancelFunc){
		"the deadline passes": func() (context.Context, context.CancelFunc) {
			return context.WithTimeout(context.Background(), 20*time.Millisecond)
		},
		"the caller gives up": func() (context.Context, context.CancelFunc) {
			ctx, cancel := context.WithCancel(context.Background())
			time.AfterFunc(20*time.Millisecond, cancel)
			return ctx, cancel
		},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := make()
			defer cancel()
			drop, _, doubt, off := f.decideOff(ctx, e, f.roster)
			if drop || !doubt || off {
				t.Errorf("drop=%v doubt=%v off=%v, want the message delivered on a doubt", drop, doubt, off)
			}
		})
	}
}

// A list of messages is decided over one roster read. When that read is cut
// short it is not kept, and the messages behind it must not each start another
// read on the context that has already ended.
func TestForFilterReadsOnceForAListAfterACutShortRead(t *testing.T) {
	g := &globalTier{}
	f := cutFilter(g, "operator-g2-0", "builder")
	var reads int
	inner := cutRead(forTestRows()[2:3])
	f.roster = g.keepRoster(func(ctx context.Context) ([]map[string]any, presenceScan, error) {
		reads++
		return inner(ctx)
	})
	g.forFilter = f
	e := &Envelope{Content: Content{Data: "FOR alpha-lead\nplease look"}}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	roster := rosterOnce(f.roster)
	for i := range 4 {
		if drop, _, doubt, _ := f.decideOff(ctx, e, roster); drop || !doubt {
			t.Errorf("message %d: drop=%v doubt=%v, want it delivered on a doubt", i, drop, doubt)
		}
	}
	if reads != 1 {
		t.Errorf("%d roster reads for the list, want 1", reads)
	}
}
