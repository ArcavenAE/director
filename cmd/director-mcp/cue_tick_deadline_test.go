package main

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// I-1074: cue.run called tick on the parent context with no deadline. A call
// inside a tick that never came back (a read that ignores its context) stopped
// the watcher for good: no sampling, no cue, and nothing in any log. A tick now
// gets a deadline, and a tick that outlives it is written to the log and left
// behind so the next poll runs.

// stuckSource blocks in count until released, and does not look at its context.
type stuckSource struct {
	calls   atomic.Int64
	release chan struct{}
	n       uint64
}

func (s *stuckSource) count(context.Context) (uint64, error) {
	if s.calls.Add(1) == 1 {
		<-s.release
	}
	return s.n, nil
}

func (s *stuckSource) oldestMeta(context.Context) (*cueMeta, error) { return nil, nil }

type syncLog struct {
	mu    sync.Mutex
	lines []string
}

func (l *syncLog) logf(format string, a ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, strings.TrimSpace(fmt.Sprintf(format, a...)))
}

func (l *syncLog) text() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.lines, "\n")
}

func newStuckCue(t *testing.T) (*cue, *stuckSource, *syncLog) {
	t.Helper()
	src := &stuckSource{release: make(chan struct{})}
	t.Cleanup(func() {
		select {
		case <-src.release:
		default:
			close(src.release)
		}
	})
	cfg := defaultCueConfig()
	cfg.Enabled = true
	cfg.Poll = 20 * time.Millisecond
	c := newCue(cfg, src, func(map[string]any) {}, func([]string, string) {}, time.Now, func() string { return "nonce" })
	if _, ch := c.handshake("2025-11-25"); !ch {
		t.Fatal("handshake did not declare the channel")
	}
	log := &syncLog{}
	c.logf = log.logf
	return c, src, log
}

// A tick blocked on a held call must not stop the next poll.
func TestCueRunPollsAgainWhileATickIsBlocked(t *testing.T) {
	c, src, _ := newStuckCue(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go c.run(ctx)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && src.calls.Load() < 2 {
		time.Sleep(20 * time.Millisecond)
	}
	if n := src.calls.Load(); n < 2 {
		t.Fatalf("count was called %d time(s) in 2 s with the first call held, want the watcher to poll again", n)
	}
}

// The stall is written down once, naming the tick, so the next stall is not silent.
func TestCueRunLogsATickThatOutlivesItsDeadline(t *testing.T) {
	c, src, log := newStuckCue(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go c.run(ctx)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && !strings.Contains(log.text(), "cue tick") {
		time.Sleep(20 * time.Millisecond)
	}
	if !strings.Contains(log.text(), "cue tick") {
		t.Fatalf("no log line naming the stalled cue tick after 2 s; log = %q", log.text())
	}
	if n := strings.Count(log.text(), "cue tick"); n > 3 {
		t.Errorf("%d stall lines for one blocked call, want the note to be rate limited", n)
	}
	_ = src
}

// Control: a tick that finishes is not noted.
func TestCueRunStaysQuietWhenTicksFinish(t *testing.T) {
	c, src, log := newStuckCue(t)
	close(src.release)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go c.run(ctx)
	time.Sleep(400 * time.Millisecond)
	if src.calls.Load() < 3 {
		t.Fatalf("count was called %d time(s) in 400 ms, want the watcher to keep polling", src.calls.Load())
	}
	if strings.Contains(log.text(), "cue tick") {
		t.Errorf("stall note for ticks that finish: %q", log.text())
	}
}

// allStuckSource blocks every count call until released, ignoring its context.
type allStuckSource struct {
	calls   atomic.Int64
	release chan struct{}
}

func (s *allStuckSource) count(context.Context) (uint64, error) {
	s.calls.Add(1)
	<-s.release
	return 0, nil
}

func (s *allStuckSource) oldestMeta(context.Context) (*cueMeta, error) { return nil, nil }

// The bound on ticks left behind: when every call blocks, the watcher starts
// tickMaxAbandoned ticks and then no more, however many polls pass, and says so.
func TestCueRunStartsNoMoreThanTheBoundOfBlockedTicks(t *testing.T) {
	src := &allStuckSource{release: make(chan struct{})}
	t.Cleanup(func() { close(src.release) })
	cfg := defaultCueConfig()
	cfg.Enabled = true
	cfg.Poll = 20 * time.Millisecond
	c := newCue(cfg, src, func(map[string]any) {}, func([]string, string) {}, time.Now, func() string { return "nonce" })
	if _, ch := c.handshake("2025-11-25"); !ch {
		t.Fatal("handshake did not declare the channel")
	}
	log := &syncLog{}
	c.logf = log.logf
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go c.run(ctx)

	time.Sleep(1500 * time.Millisecond)
	if n := src.calls.Load(); n != 3 {
		t.Fatalf("count was called %d time(s) with every call blocked over 1.5 s, want exactly 3 (the bound of abandoned ticks)", n)
	}
	if !strings.Contains(log.text(), "cue tick") {
		t.Errorf("no stall line in the log: %q", log.text())
	}
}
