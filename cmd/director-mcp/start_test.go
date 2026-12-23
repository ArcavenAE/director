package main

import (
	"bytes"
	"log"
	"os"
	"strings"
	"testing"
	"time"
)

func TestParseStart(t *testing.T) {
	when := time.Date(2026, 11, 19, 12, 30, 0, 0, time.UTC)
	for _, c := range []struct {
		raw  string
		want startSpec
		bad  bool
	}{
		{"", startSpec{mode: startInherit}, false},
		{"inherit", startSpec{mode: startInherit}, false},
		{"head", startSpec{mode: startHead}, false},
		{"all", startSpec{mode: startAll}, false},
		{"after:42", startSpec{mode: startAfter, seq: 42}, false},
		{"after:0", startSpec{mode: startAfter, seq: 0}, false},
		{"since:2026-11-19T12:30:00Z", startSpec{mode: startSince, since: when}, false},
		{"after:", startSpec{}, true},
		{"after:-1", startSpec{}, true},
		{"after:abc", startSpec{}, true},
		{"since:yesterday", startSpec{}, true},
		{"since:", startSpec{}, true},
		{"tail", startSpec{}, true},
		{"HEAD", startSpec{}, true},
	} {
		got, err := parseStart(c.raw)
		if c.bad {
			if err == nil {
				t.Errorf("parseStart(%q) = %+v, want an error", c.raw, got)
			}
			continue
		}
		if err != nil {
			t.Errorf("parseStart(%q) error %v", c.raw, err)
			continue
		}
		if got.mode != c.want.mode || got.seq != c.want.seq || !got.since.Equal(c.want.since) {
			t.Errorf("parseStart(%q) = %+v, want mode %v seq %d since %v", c.raw, got, c.want.mode, c.want.seq, c.want.since)
		}
	}
}

func TestStartUnsetKeepsInherit(t *testing.T) {
	t.Setenv("DIRECTOR_START", "")
	if got := startFromEnv(); got.mode != startInherit {
		t.Errorf("unset DIRECTOR_START gave mode %v, want inherit", got.mode)
	}
}

func TestStartReadsTheEnvironment(t *testing.T) {
	t.Setenv("DIRECTOR_START", "after:7")
	if got := startFromEnv(); got.mode != startAfter || got.seq != 7 {
		t.Errorf("DIRECTOR_START=after:7 gave %+v, want after 7", got)
	}
}

func TestStartBadValueIsInherit(t *testing.T) {
	var logs bytes.Buffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	t.Setenv("DIRECTOR_START", "after:abc")
	if got := startFromEnv(); got.mode != startInherit {
		t.Errorf("a bad DIRECTOR_START gave mode %v, want inherit", got.mode)
	}
	if !strings.Contains(logs.String(), "DIRECTOR_START") || !strings.Contains(logs.String(), "after:abc") {
		t.Errorf("log %q does not name the bad DIRECTOR_START value", logs.String())
	}
}
