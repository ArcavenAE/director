package main

import (
	"context"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
)

// aae-orc-n4ghh: a seat whose start is not after an acked floor can read again
// mail that an earlier instance already acted on, and the start note says so in
// one line. A seat that resumed after a floor, or started at the head, gets no
// such line, since its start does not replay.
const replayLine = "may already have been acted on by an earlier instance"

func startNotes(t *testing.T, setup func(t *testing.T, ctx context.Context, nc *nats.Conn)) string {
	t.Helper()
	b, _, _ := startsWith(t, setup)
	return strings.Join(b.takeResumed(), "\n")
}

// The lowest-start rule (DS6c) starts at the lowest start among the live
// instances that read the hub inbox, so mail a sibling acked can come again.
func TestStartNoteWarnsOnLowestStart(t *testing.T) {
	note := startNotes(t, func(t *testing.T, ctx context.Context, nc *nats.Conn) {
		earlierInstance(t, ctx, nc, "ACKED", true, true, 0, 2)
	})
	if !strings.Contains(note, replayLine) {
		t.Errorf("a lowest-start seat's note lacks the replay line %q: %q", replayLine, note)
	}
	if n := strings.Count(note, replayLine); n != 1 {
		t.Errorf("the replay line appears %d times, want once: %q", n, note)
	}
}

// DIRECTOR_START=all reads everything the stream holds.
func TestStartNoteWarnsOnDeliverAll(t *testing.T) {
	note := startNotes(t, func(t *testing.T, ctx context.Context, nc *nats.Conn) {
		t.Setenv("DIRECTOR_START", "all")
	})
	if !strings.Contains(note, replayLine) {
		t.Errorf("a DIRECTOR_START=all seat's note lacks the replay line: %q", note)
	}
	// Local, local role and global all replay here; the line is said once.
	if n := strings.Count(note, replayLine); n != 1 {
		t.Errorf("the replay line appears %d times across the tiers, want once: %q", n, note)
	}
}

// A seat that resumed after a departed instance's floor does not replay.
func TestStartNoteQuietAfterAFloor(t *testing.T) {
	note := startNotes(t, func(t *testing.T, ctx context.Context, nc *nats.Conn) {
		earlierInstance(t, ctx, nc, "GONE", true, false, 0, 2)
	})
	if !strings.Contains(note, "resumed after stream sequence") {
		t.Fatalf("setup did not give a seat that resumed after a floor: %q", note)
	}
	if strings.Contains(note, replayLine) {
		t.Errorf("a seat that resumed after a floor got the replay line: %q", note)
	}
}

// A seat with no earlier instance starts at the head, and DIRECTOR_START=head
// does too: neither replays.
func TestStartNoteQuietAtTheHead(t *testing.T) {
	fresh := startNotes(t, func(t *testing.T, ctx context.Context, nc *nats.Conn) {})
	if strings.Contains(fresh, replayLine) {
		t.Errorf("a fresh seat got the replay line: %q", fresh)
	}
	head := startNotes(t, func(t *testing.T, ctx context.Context, nc *nats.Conn) {
		t.Setenv("DIRECTOR_START", "head")
	})
	if !strings.Contains(head, "DIRECTOR_START=head") || strings.Contains(head, replayLine) {
		t.Errorf("a DIRECTOR_START=head seat's note is wrong: %q", head)
	}
}

// The unit forms: a replaying read of an unreadable position and each replaying
// DIRECTOR_START value carry the line; a floor, a fresh start and head do not.
func TestReplayLineByNoteSource(t *testing.T) {
	if got := resumeNote("global", 0, 2, "listing failed", floorSource{}); !strings.Contains(got, replayLine) {
		t.Errorf("the unreadable-position replay lacks the line: %q", got)
	}
	if got := resumeNote("global", 8305, 2, "", floorSource{pred: "team-g1-0"}); strings.Contains(got, replayLine) {
		t.Errorf("a resumed-after-floor note has the line: %q", got)
	}
	if got := resumeNote("global", 0, 2, "", floorSource{}); strings.Contains(got, replayLine) {
		t.Errorf("a no-durable note has the line: %q", got)
	}
	for _, v := range []string{"all", "after:7", "since:2026-01-02T03:04:05Z"} {
		s, err := parseStart(v)
		if err != nil {
			t.Fatal(err)
		}
		if got := s.note("global"); !strings.Contains(got, replayLine) {
			t.Errorf("DIRECTOR_START=%s note lacks the line: %q", v, got)
		}
	}
	h, _ := parseStart("head")
	if got := h.note("local"); strings.Contains(got, replayLine) {
		t.Errorf("DIRECTOR_START=head note has the line: %q", got)
	}
}
