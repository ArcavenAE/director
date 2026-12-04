package main

import (
	"bufio"
	"io"
	"strings"
	"testing"
	"time"
)

// I-1074: notifyCue wrote the channel line under outMu on the caller's
// goroutine, which is the cue's tick. A client that stopped reading the pipe
// blocked the write, so the tick never finished: no sampling, no later cue.
// The notice now goes through a short queue and its own writer, so the tick
// returns whether or not the client reads.

// blockedServer has an output pipe nobody reads, so a write past the pipe's
// and the buffer's capacity blocks.
func blockedServer(t *testing.T) (*Server, *syncLog, func()) {
	t.Helper()
	pr, pw := io.Pipe()
	log := &syncLog{}
	s := &Server{out: bufio.NewWriterSize(pw, 16), log: log.logf}
	return s, log, func() { _ = pr.Close(); _ = pw.Close() }
}

func TestNotifyCueReturnsWhileTheClientDoesNotRead(t *testing.T) {
	s, _, stop := blockedServer(t)
	defer stop()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 5; i++ {
			s.notifyCue(map[string]any{"content": strings.Repeat("x", 64), "meta": map[string]any{"n": i}})
		}
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("notifyCue was still blocked after 2 s with a client that does not read the pipe, want it to return")
	}
}

// A full queue drops the notice and says so, once, rather than blocking.
func TestNotifyCueLogsADroppedNoticeWhenTheWriterIsStuck(t *testing.T) {
	s, log, stop := blockedServer(t)
	defer stop()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 200; i++ {
			s.notifyCue(map[string]any{"content": strings.Repeat("x", 64)})
		}
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("notifyCue blocked on a full queue")
	}
	if !strings.Contains(log.text(), "cue notice dropped") {
		t.Fatalf("no drop note in the log: %q", log.text())
	}
}

// Control: with a reader, every notice arrives, in order.
func TestNotifyCueDeliversInOrderToAReadingClient(t *testing.T) {
	pr, pw := io.Pipe()
	defer pr.Close()
	s := &Server{out: bufio.NewWriter(pw), log: func(string, ...any) {}}
	lines := make(chan string, 16)
	go func() {
		sc := bufio.NewScanner(pr)
		for sc.Scan() {
			lines <- sc.Text()
		}
		close(lines)
	}()
	for _, w := range []string{"one", "two", "three"} {
		s.notifyCue(map[string]any{"content": w})
	}
	for _, w := range []string{"one", "two", "three"} {
		select {
		case l := <-lines:
			if !strings.Contains(l, `"`+w+`"`) {
				t.Fatalf("got %q, want the %q notice next", l, w)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("no line for %q within 2 s", w)
		}
	}
}
