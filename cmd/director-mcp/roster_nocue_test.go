package main

import (
	"slices"
	"strings"
	"testing"
)

// I-1074 (4)(c): a seat cast with DIRECTOR_CUE=0 publishes no cue field, so the
// roster could not tell a live seat that will never be woken from one that has
// nothing to wake. The row is flagged "no-cue" when the seat is interactive and
// carries no cue field.
//
// How interactive is told from headless and scheduled roles: the presence row
// carries polled_at once the seat has called wait_for_message, which an
// interactive session does and a completion-semantics or scheduled run does
// not (ADR-010). A row with no cue field and no polled_at is left alone. A seat
// that is cue-less and has never polled is not told apart by this rule; it is
// the case where the row alone cannot say, and the roster says nothing.

func TestRosterFlagsALiveInteractiveSeatWithNoCueField(t *testing.T) {
	row := map[string]any{"agent_id": "a-supervisor-g1-0", "oldest_pending_s": float64(0), "polled_at": "2026-12-04T01:00:00Z"}
	flags := flagsOfAge(row)
	if !slices.Contains(flags, "no-cue") {
		t.Fatalf("flags = %v for an interactive seat with no cue field, want no-cue", flags)
	}
	if note, _ := row["cue_note"].(string); !strings.Contains(note, "DIRECTOR_CUE") {
		t.Errorf("cue_note = %q, want it to name DIRECTOR_CUE", note)
	}
}

func TestRosterDoesNotFlagASeatThatHasACueField(t *testing.T) {
	for _, cue := range []string{"live", "unverified", "stalled"} {
		row := map[string]any{"oldest_pending_s": float64(0), "polled_at": "2026-12-04T01:00:00Z", "cue": cue}
		if flags := flagsOfAge(row); slices.Contains(flags, "no-cue") {
			t.Errorf("cue %q: flags = %v, want no no-cue flag", cue, flags)
		}
	}
}

func TestRosterDoesNotFlagAHeadlessOrScheduledSeat(t *testing.T) {
	row := map[string]any{"agent_id": "a-daily-sweep-g1-0", "oldest_pending_s": float64(0)}
	if flags := flagsOfAge(row); slices.Contains(flags, "no-cue") {
		t.Errorf("flags = %v for a row with no cue field and no polled_at, want no no-cue flag", flags)
	}
}
