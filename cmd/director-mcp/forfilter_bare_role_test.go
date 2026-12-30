package main

import (
	"context"
	"testing"
	"time"
)

// director#823 review F1: a bare role name ("FOR builder", no cluster) is
// seat-shaped, so the line is not ambiguous, and it resolves the way
// "<role>@<cluster>" does, through the rows' role column on any cluster:
//
//   - the seat that holds the role keeps the mail, even when its own row is
//     missing, because its own role names it;
//   - a role held by seats of one other team drops at every other seat;
//   - a role held by seats of more than one team is a doubt and delivers;
//   - a role held only by a stale row is a doubt and delivers;
//   - a role no live seat holds goes to the supervisor of record only.
//
// At main a bare role name was a doubt and delivered. Dropping it at a seat that
// holds the role loses mail silently (director ruling 01M8ZQ12S5).

// bareRoleRows are the rows of unresolvedRows plus a builder of team alpha, so the
// builder role is held by two teams, and a lone beta courier on another cluster.
func bareRoleRows() []map[string]any {
	return append(unresolvedRows(),
		forRow("alpha-builder-g1-0", "alpha", "builder", "c1", time.Second),
		forRow("beta-courier-g1-0", "beta", "courier", "c2", time.Second),
	)
}

func TestForFilterBareRoleNames(t *testing.T) {
	seat := func(agentID, role string, rows []map[string]any, err error) *forFilter {
		return unresolvedSeat(agentID, role, rows, err)
	}
	cases := []struct {
		name string
		f    *forFilter
		data string
		drop bool
	}{
		{"a builder seat keeps a line for builder", seat("ops-builder-g9-0", "builder", bareRoleRows(), nil), "FOR builder\nplease look", false},
		{"a builder seat keeps it when its own row is missing and a sibling replica holds the role", seat("ops-builder-g9-1", "builder", bareRoleRows(), nil), "FOR builder", false},
		{"a courier seat keeps a line for courier when no row of any kind holds the role", seat("ops-courier-g1-0", "courier", bareRoleRows()[:6], nil), "FOR courier", false},
		{"a planner seat keeps a line for planner", seat("ops-planner-g5-0", "planner", bareRoleRows(), nil), "FOR planner", false},
		{"a role held by two teams delivers as a doubt to a seat of another role", seat("opsr-g4-0", "research-supervisor", bareRoleRows(), nil), "FOR builder", false},
		{"a role held by one other team drops at a seat of another role", seat("opsr-g4-0", "research-supervisor", bareRoleRows(), nil), "FOR planner", true},
		{"a role held on another cluster by one other team drops", seat("opsr-g4-0", "research-supervisor", bareRoleRows(), nil), "FOR courier", true},
		{"a role held only by a stale row delivers as a doubt", seat("opsr-g4-0", "research-supervisor", bareRoleRows(), nil), "FOR archivist", false},
		{"a role no live seat holds drops at a non-supervisor", seat("opsr-g4-0", "research-supervisor", bareRoleRows(), nil), "FOR gardener", true},
		{"a role no live seat holds delivers to the supervisor of record", seat("operator-g3-0", "supervisor", bareRoleRows(), nil), "FOR gardener", false},
		{"a roster read that fails delivers", seat("opsr-g4-0", "research-supervisor", nil, context.DeadlineExceeded), "FOR planner", false},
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

// The cue, through the real watcher: a builder seat on the shared address is cued
// for "FOR builder", and a seat of another role that would drop it is not.
func TestCueReachesABuilderSeatForABareRoleName(t *testing.T) {
	if n := cueQuietForLine(t, "ops-builder-g9-0", "builder", "FOR planner"); n != 0 {
		t.Errorf("a builder got %d cue(s) for a line for planner, want 0", n)
	}
	if n := cueQuietForLine(t, "ops-builder-g9-0", "builder", "FOR builder"); n != 1 {
		t.Errorf("a builder got %d cue(s) for a line for builder, want 1", n)
	}
}

// Where no row of any kind holds the role (this seat's own row is missing and no
// sibling holds it), the seat's own role is the only thing that names it.
func TestCueReachesASeatForItsOwnBareRoleWithNoRowHoldingIt(t *testing.T) {
	if n := cueQuietForLine(t, "ops-courier-g1-0", "courier", "FOR courier"); n != 1 {
		t.Errorf("a courier with no row holding its role got %d cue(s) for a line for courier, want 1", n)
	}
}
