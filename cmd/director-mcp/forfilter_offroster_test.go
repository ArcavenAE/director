package main

import (
	"context"
	"fmt"
	"testing"
	"time"
)

// Mail FOR a seat that was replaced and is off the roster. Its successor has
// not announced itself yet (for instance it waits at a start-up prompt), so no
// row answers to the old id. The rule these tests state:
//
//   - the successor, the same id with another generation and the same replica
//     index, keeps the mail; a parallel replica does not;
//   - no other seat keeps it, supervisors included, because a name that is a
//     seat id is not a line "nobody can place";
//   - a seat that drops it with no live reader for the name sends the director a
//     notice (message id, FOR line, sender, never the body) and keeps the mail if
//     that fails; a live reader's own filter delivers it, and no notice goes;
//   - with two live candidates both keep it, and a roster read that fails
//     delivers, as before;
//   - a line with no seat id in it (a descriptive line, a role@cluster no seat
//     holds) still goes to the supervisor of record, as before.

func TestForFilterOffRosterSeatIDGoesToItsSuccessorOnly(t *testing.T) {
	const old = "FOR ops-supervisor-g9-0\nplease look"
	seat := func(agentID, role string) *forFilter {
		return unresolvedSeat(agentID, role, unresolvedRows(), nil)
	}
	cases := []struct {
		name string
		f    *forFilter
		data string
		drop bool
	}{
		{"a supervisor that is not the successor drops it", seat("operator-g3-0", "supervisor"), old, true},
		{"a supervisor of another team drops it", seat("alpha-supervisor-g2-0", "supervisor"), old, true},
		{"a seat of another role drops it", seat("opsr-g4-0", "research-supervisor"), old, true},
		{"the successor keeps it", seat("ops-supervisor-g10-0", "supervisor"), old, false},
		{"a later generation of the same replica keeps it", seat("ops-supervisor-g12-0", "supervisor"), old, false},
		{"a parallel replica drops it", seat("ops-supervisor-g10-1", "supervisor"), old, true},
		{"the seat id written with this cluster still goes to the successor only", seat("operator-g3-0", "supervisor"), "FOR ops-supervisor-g9-0@c1\nplease look", true},
		{"a seat id on a line with another unplaced name drops for a supervisor", seat("operator-g3-0", "supervisor"), "FOR ops-supervisor-g9-0, courier@c1\nplease look", true},
		{"a line with no seat id still goes to the supervisor of record", seat("operator-g3-0", "supervisor"), "FOR nobody-here\nplease look", false},
		{"a role@cluster no seat holds still goes to the supervisor of record", seat("operator-g3-0", "supervisor"), "FOR courier@c1\nplease look", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			drop, _, _ := c.f.decide(context.Background(), &Envelope{Content: Content{Data: c.data}})
			if drop != c.drop {
				t.Errorf("drop = %v, want %v for %q", drop, c.drop, c.data)
			}
		})
	}
}

// Two live candidates for one off-roster id: both keep the mail. A duplicate is
// recoverable and a wrong drop is not (the filter's own rule: every doubt goes
// to delivery).
func TestForFilterOffRosterSeatIDWithTwoLiveCandidatesKeepsItOnBoth(t *testing.T) {
	rows := append(unresolvedRows(),
		forRow("ops-supervisor-g10-0", "ops", "supervisor", "c1", time.Second),
		forRow("ops-supervisor-g11-0", "ops", "supervisor", "c1", time.Second),
	)
	for _, id := range []string{"ops-supervisor-g10-0", "ops-supervisor-g11-0"} {
		f := unresolvedSeat(id, "supervisor", rows, nil)
		if drop, _, _ := f.decide(context.Background(), &Envelope{Content: Content{Data: "FOR ops-supervisor-g9-0\nx"}}); drop {
			t.Errorf("%s dropped mail for its predecessor's id", id)
		}
	}
	other := unresolvedSeat("operator-g3-0", "supervisor", rows, nil)
	if drop, _, _ := other.decide(context.Background(), &Envelope{Content: Content{Data: "FOR ops-supervisor-g9-0\nx"}}); !drop {
		t.Error("a supervisor that is neither candidate kept the mail")
	}
}

func TestForFilterOffRosterSeatIDDeliversWhenTheRosterCannotBeRead(t *testing.T) {
	f := unresolvedSeat("operator-g3-0", "supervisor", nil, fmt.Errorf("no roster"))
	if drop, _, _ := f.decide(context.Background(), &Envelope{Content: Content{Data: "FOR ops-supervisor-g9-0\nx"}}); drop {
		t.Error("dropped with no roster")
	}
}

// A just-started seat may read the roster before anything is on it. Every name
// is then unresolved, and the old rule handed a supervisor the mail as the
// supervisor of record, whoever it named. A seat id names a seat, so it drops
// for everyone but its successor, with a roster that is empty too.
func TestForFilterEmptyRosterDoesNotMakeASupervisorKeepMailForAnotherSeatID(t *testing.T) {
	f := unresolvedSeat("operator-g3-0", "supervisor", []map[string]any{}, nil)
	drop, _, _ := f.decide(context.Background(), &Envelope{Content: Content{Data: "FOR ops-builder-g2-0\nx"}})
	if !drop {
		t.Error("a supervisor with an empty roster kept mail for another seat id")
	}
	// Its own successor mail is still its own.
	own := unresolvedSeat("ops-supervisor-g10-0", "supervisor", []map[string]any{}, nil)
	if drop, _, _ := own.decide(context.Background(), &Envelope{Content: Content{Data: "FOR ops-supervisor-g9-0\nx"}}); drop {
		t.Error("a successor with an empty roster dropped its predecessor's mail")
	}
}

// The receiving seat's own row is not needed to judge mail for a live other
// seat: the addressee's row decides. A seat that has just started and has no row
// of its own yet still drops it.
func TestForFilterReceiverOffRosterDropsMailForALiveOtherSeat(t *testing.T) {
	for _, role := range []string{"supervisor", "research-supervisor", "builder"} {
		f := unresolvedSeat("ops-newseat-g1-0", role, unresolvedRows(), nil)
		drop, _, doubt := f.decide(context.Background(), &Envelope{Content: Content{Data: "FOR ops-builder-g2-0\nx"}})
		if !drop || doubt {
			t.Errorf("%s off the roster: drop=%v doubt=%v for mail naming a live other seat, want true false", role, drop, doubt)
		}
	}
}

// A name matches a seat only whole. A prefix or a substring of a live seat's id
// is no seat, so it is read as an unplaced line and goes to the supervisor of
// record (rules out a prefix or substring match as the cause of a leak).
func TestForFilterNameMatchesWholeIDsOnly(t *testing.T) {
	for _, line := range []string{"FOR ops-buil", "FOR ps-builder", "FOR ops-builder-g2-0x", "FOR ops-planner-"} {
		sup := unresolvedSeat("operator-g3-0", "supervisor", unresolvedRows(), nil)
		if drop, _, _ := sup.decide(context.Background(), &Envelope{Content: Content{Data: line + "\nx"}}); drop {
			t.Errorf("%q resolved to a live seat for the supervisor of record", line)
		}
	}
}

// A seat id that ends in a bare generation, with no replica index
// ("ops-supervisor-g78"), is a seat id too. It matches any replica of its base,
// so a real successor "ops-supervisor-g80-0" or "ops-supervisor-g80-1" keeps it
// (seat ids carry a replica index in practice). Seats of another base drop it.
func TestForFilterOffRosterBareGenerationIDGoesToAnyReplicaOfItsBase(t *testing.T) {
	data := "FOR ops-supervisor-g78\nx"
	for _, c := range []struct {
		id, role string
		drop     bool
	}{
		{"operator-g3-0", "supervisor", true},
		{"alpha-supervisor-g2-0", "supervisor", true},
		{"ops-supervisor-g80-0", "supervisor", false},
		{"ops-supervisor-g80-1", "supervisor", false},
		{"ops-supervisor-g80", "supervisor", false},
		{"ops-builder-g79-0", "builder", true},
	} {
		f := unresolvedSeat(c.id, c.role, unresolvedRows(), nil)
		if drop, _, _ := f.decide(context.Background(), &Envelope{Content: Content{Data: data}}); drop != c.drop {
			t.Errorf("%s: drop = %v, want %v", c.id, drop, c.drop)
		}
	}
	// A name with a replica index still matches only that replica.
	f := unresolvedSeat("ops-supervisor-g80-1", "supervisor", unresolvedRows(), nil)
	if drop, _, _ := f.decide(context.Background(), &Envelope{Content: Content{Data: "FOR ops-supervisor-g78-0\nx"}}); !drop {
		t.Error("replica 1 kept mail for replica 0")
	}
}

// The part of #851 this change closes: a supervisor with the filter on received
// mail naming another seat whose row was absent ("target rows absent, seat role
// supervisor: drop=false doubt=true"). A seat id with no row now drops for it.
// The prose-after-a-seat-id part of #851 ("FOR <seat> director#844: ...") is not
// touched here.
func TestForFilterIssue851AbsentRowPartDropsForASupervisor(t *testing.T) {
	for _, line := range []string{"FOR gamma-supervisor-g6-0", "FOR delta-supervisor-g34-0", "FOR gamma-supervisor-g55-0"} {
		f := unresolvedSeat("operator-g3-0", "supervisor", unresolvedRows(), nil)
		if drop, _, _ := f.decide(context.Background(), &Envelope{Content: Content{Data: line + "\nx"}}); !drop {
			t.Errorf("%q was kept by a supervisor", line)
		}
	}
}
