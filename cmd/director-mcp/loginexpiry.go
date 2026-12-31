package main

import (
	"context"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync/atomic"
	"time"
)

// The director seat publishes when its login expires, so a reader on another
// host can warn ahead. DIRECTOR_LOGIN_EXPIRY_CMD names the check; it is run
// with --expiry and only a bare UTC time is ever kept. The check can take a
// minute, so it runs on its own and presence reads what it last found.
const loginExpiryCmdEnv = "DIRECTOR_LOGIN_EXPIRY_CMD"

var (
	loginExpiryEvery   = time.Hour
	loginExpiryTimeout = 90 * time.Second
	loginExpiryShape   = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$`)
)

type loginExpiry struct {
	at   atomic.Value // string; empty when the last read failed or none has ended
	stop context.CancelFunc
}

func (l *loginExpiry) value() string {
	if l == nil {
		return ""
	}
	s, _ := l.at.Load().(string)
	return s
}

func (l *loginExpiry) close() {
	if l != nil {
		l.stop()
	}
}

// realTime is true for a bare UTC time that names a date that exists.
func realTime(s string) bool {
	if !loginExpiryShape.MatchString(s) {
		return false
	}
	_, err := time.Parse(time.RFC3339, s)
	return err == nil
}

// startLoginExpiry returns nil for any seat but the director, or with no check
// named. A failed read is logged without its output and clears the value.
func startLoginExpiry(cfg *globalConfig, logf func(string, ...any)) *loginExpiry {
	cmd := os.Getenv(loginExpiryCmdEnv)
	if cmd == "" || cfg == nil || cfg.Role != roleDirector {
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	l := &loginExpiry{stop: cancel}
	go func() {
		t := time.NewTicker(loginExpiryEvery)
		defer t.Stop()
		for {
			run, done := context.WithTimeout(ctx, loginExpiryTimeout)
			c := exec.CommandContext(run, cmd, "--expiry")
			c.WaitDelay = time.Second
			out, err := c.Output()
			done()
			if got := strings.TrimSpace(string(out)); err == nil && realTime(got) {
				l.at.Store(got)
			} else if ctx.Err() == nil {
				l.at.Store("")
				logf("login expiry: the check gave no time (ran: %t); the presence row leaves it out", err == nil)
			}
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
	return l
}
