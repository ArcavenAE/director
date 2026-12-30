package main

import (
	"context"
	"testing"
)

// " / " between two names. The filter reads the slash as a name that is not
// seat-shaped, calls the line ambiguous and delivers it, so a line "FOR a / b"
// reaches every seat, whatever the roster says. A slash joins names as "and"
// does; each name must still resolve to another seat for the mail to drop.
func TestForFilterSlashJoinsNames(t *testing.T) {
	line := "FOR ops-builder-g2-0 / ops-planner-g1-0\nx"
	recv := unresolvedSeat("operator-g3-0", "supervisor", unresolvedRows(), nil)
	if drop, _, _ := recv.decide(context.Background(), &Envelope{Content: Content{Data: line}}); !drop {
		t.Error("a line naming two live other seats with a slash was delivered")
	}
	// Naming this seat on either side of the slash delivers.
	for _, l := range []string{"FOR ops-builder-g2-0 / operator-g3-0\nx", "FOR operator-g3-0 / ops-builder-g2-0\nx"} {
		if drop, _, _ := recv.decide(context.Background(), &Envelope{Content: Content{Data: l}}); drop {
			t.Errorf("%q dropped although it names this seat", l)
		}
	}
	// A slash inside a name is not a joiner.
	if drop, _, _ := recv.decide(context.Background(), &Envelope{Content: Content{Data: "FOR ops-builder-g2-0/ops-planner-g1-0\nx"}}); drop {
		t.Error("a name with a slash inside it was dropped")
	}
}
