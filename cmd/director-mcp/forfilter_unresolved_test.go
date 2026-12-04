package main

import (
	"context"
	"testing"
	"time"
)

// director#707: with the FOR filter on, a line whose names the roster cannot
// resolve is delivered to every seat that shares the address, so every one of
// them is cued for mail that only one will read. Measured on a shim with the
// merged cue fixes: 8 of 9 waking messages used such a line (a role@cluster form,
// a descriptive form, or a seat not on the roster). The rule these tests state:
//
//   - a role@cluster name resolves to the live seats that hold that role on that
//     cluster; seats of other roles drop the mail, a seat of that role keeps it,
//     and a role held by seats of more than one team stays a doubt and delivers;
//   - a line none of whose names any live seat answers to is addressed to the
//     supervisor of record only: a seat whose role is "supervisor" keeps it, any
//     other seat drops it;
//   - nothing changes for a roster read that fails, a line this seat is named on
//     or a predecessor of this seat is named on, or an ambiguous line.

// unresolvedRows is the roster the cases read: a builder and a research
// supervisor on this seat's team, supervisors of two other teams, one of which
// holds a role alone, all on cluster c1.
func unresolvedRows() []map[string]any {
	return []map[string]any{
		forRow("ops-builder-g2-0", "ops", "builder", "c1", time.Second),
		forRow("ops-planner-g1-0", "ops", "planner", "c1", time.Second),
		forRow("alpha-supervisor-g1-0", "alpha", "supervisor", "c1", time.Second),
		forRow("beta-supervisor-g1-0", "beta", "supervisor", "c1", time.Second),
		forRow("old-seat-g1-0", "old", "reviewer", "c1", 10*time.Minute),
		forRow("old-archivist-g1-0", "old", "archivist", "c1", 10*time.Minute),
	}
}

// unresolvedSeat is a seat of team ops on c1 with the given role and agent id.
func unresolvedSeat(agentID, role string, rows []map[string]any, err error) *forFilter {
	f := forTestFilter(rows, err)
	f.agentID, f.role = agentID, role
	return f
}

func TestForFilterUnresolvedLines(t *testing.T) {
	research := func(rows []map[string]any, err error) *forFilter {
		return unresolvedSeat("opsr-g4-0", "research-supervisor", rows, err)
	}
	super := func(rows []map[string]any, err error) *forFilter {
		return unresolvedSeat("operator-g3-0", "supervisor", rows, err)
	}
	cases := []struct {
		name string
		f    *forFilter
		data string
		drop bool
	}{
		// role@cluster
		{"a role held by another seat drops for a seat of another role", research(unresolvedRows(), nil), "FOR builder@c1\nplease look", true},
		{"a role held by another seat drops, with a trailing prose cut", research(unresolvedRows(), nil), "FOR planner@c1. Please look", true},
		{"this seat's own role at this cluster delivers", unresolvedSeat("ops-builder-g9-0", "builder", unresolvedRows(), nil), "FOR builder@c1", false},
		{"the cast alias, this seat's own role at this cluster, delivers", research(unresolvedRows(), nil), "FOR research-supervisor@c1", false},
		{"a role held by seats of two teams stays a doubt and delivers", research(unresolvedRows(), nil), "FOR supervisor@c1", false},
		{"a role at another cluster than the rows is unresolved, so a non-supervisor drops it", research(unresolvedRows(), nil), "FOR builder@corporate", true},
		{"a role no live seat holds is unresolved, so a non-supervisor drops it", research(unresolvedRows(), nil), "FOR courier@c1", true},
		{"a role no live seat holds delivers to the supervisor of record", super(unresolvedRows(), nil), "FOR courier@c1", false},
		// a seat not on the roster, and a descriptive line
		{"an off-roster seat drops for a non-supervisor", research(unresolvedRows(), nil), "FOR nobody-here\nplease look", true},
		{"an off-roster seat delivers to the supervisor of record", super(unresolvedRows(), nil), "FOR nobody-here\nplease look", false},
		{"a descriptive line drops for a non-supervisor", research(unresolvedRows(), nil), "FOR the supervisor of record\nplease look", true},
		{"a descriptive line delivers to the supervisor of record", super(unresolvedRows(), nil), "FOR the supervisor of record\nplease look", false},
		// A named seat whose row is stale may be alive and busy: siblings still deliver (director ruling 01M8ZPVM57).
		{"a name on a stale row stays a doubt and delivers to a non-supervisor", research(unresolvedRows(), nil), "FOR old-seat", false},
		{"a name on a stale row delivers to the supervisor of record", super(unresolvedRows(), nil), "FOR old-seat", false},
		{"a role held only by a stale row stays a doubt and delivers to a non-supervisor", research(unresolvedRows(), nil), "FOR archivist@c1", false},
		// A seat moved to a mirror team: its old <team>-<role> name matches no team of any row, but a live seat on the
		// cluster holds that role. Losing mail silently is worse than an extra wake, so it is a doubt (director 01M8ZQ12S5).
		{"a team-role name whose team no row has, with a live seat holding the role, delivers as a doubt", research(unresolvedRows(), nil), "FOR mirrorteam-builder", false},
		{"the same with a cluster suffix delivers as a doubt", research(unresolvedRows(), nil), "FOR mirrorteam-builder@c1", false},
		{"a team-role name whose role no live seat holds is still unresolved", research(unresolvedRows(), nil), "FOR mirrorteam-courier", true},
		{"a team-role name whose team has rows is not a mirror team, so it is unresolved", research(unresolvedRows(), nil), "FOR alpha-builder", true},
		// Prose in the first comma element reads as names; words no seat answers to leave the line unresolved.
		{"prose after a seat name in the first element drops for a non-supervisor", research(unresolvedRows(), nil), "FOR alpha-supervisor please look at the list", true},
		{"prose after a seat name in the first element delivers to the supervisor of record", super(unresolvedRows(), nil), "FOR alpha-supervisor please look at the list", false},
		{"another seat and an off-roster name drop for a non-supervisor", research(unresolvedRows(), nil), "FOR ops-builder and nobody-here", true},
		// unchanged
		{"a roster read that fails delivers to a non-supervisor", research(nil, context.DeadlineExceeded), "FOR nobody-here", false},
		{"a predecessor of this seat delivers to a non-supervisor", research(unresolvedRows(), nil), "FOR opsr-g3-0", false},
		{"a name of this seat delivers", research(unresolvedRows(), nil), "FOR opsr-g4-0", false},
		{"this seat among off-roster names delivers", research(unresolvedRows(), nil), "FOR nobody-here and opsr-g4-0", false},
		{"an ambiguous line delivers to a non-supervisor", research(unresolvedRows(), nil), "FOR nobody-here Hello!", false},
		{"no FOR line delivers", research(unresolvedRows(), nil), "hello there", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, _ := c.f.drops(context.Background(), &Envelope{Content: Content{Data: c.data}})
			if got != c.drop {
				t.Fatalf("%q: drop = %v, want %v", c.data, got, c.drop)
			}
		})
	}
}

// The same lines, through the cue's real watcher: a seat that will drop the mail
// is not cued for it, and the supervisor of record still is.
func cueQuietForLine(t *testing.T, agentID, role, line string) int {
	t.Helper()
	r := newForeignCueRig(t)
	f := r.bus.global.forFilter
	f.agentID, f.role = agentID, role
	f.roster = func(context.Context) ([]map[string]any, error) { return unresolvedRows(), nil }
	pubEnv(t, r.ctx, r.gjs, r.bus.global.cfg.inboxSubject(), "m1", "REQUEST", line+"\nplease look")
	for i := 0; i < 30; i++ {
		r.step(2 * time.Second)
	}
	return len(r.mailCues())
}

func TestCueQuietForUnresolvedLineOnASharedAddress(t *testing.T) {
	for _, line := range []string{"FOR builder@c1", "FOR courier@c1", "FOR nobody-here", "FOR the supervisor of record"} {
		if n := cueQuietForLine(t, "opsr-g4-0", "research-supervisor", line); n != 0 {
			t.Errorf("%q: a research supervisor on the shared address got %d cue(s), want 0", line, n)
		}
	}
}

// The spawner writes "FOR <role>@<cluster>" into a seat's cast record as a name the seat
// answers to, so a seat is cued for its own role at its own cluster.
func TestCueStillReachesASeatForAMirrorTeamName(t *testing.T) {
	if n := cueQuietForLine(t, "opsr-g4-0", "research-supervisor", "FOR mirrorteam-builder"); n != 1 {
		t.Errorf("a research supervisor got %d cue(s) for a team-role name of a mirror team, want 1", n)
	}
}

func TestCueStillReachesASeatForItsOwnRoleAlias(t *testing.T) {
	if n := cueQuietForLine(t, "opsr-g4-0", "research-supervisor", "FOR research-supervisor@c1"); n != 1 {
		t.Errorf("a research supervisor got %d cue(s) for its own role alias, want 1", n)
	}
}

func TestCueStillReachesTheSupervisorOfRecordForAnUnresolvedLine(t *testing.T) {
	for _, line := range []string{"FOR courier@c1", "FOR nobody-here", "FOR the supervisor of record"} {
		if n := cueQuietForLine(t, "operator-g3-0", "supervisor", line); n != 1 {
			t.Errorf("%q: the supervisor of record got %d cue(s), want 1", line, n)
		}
	}
}
