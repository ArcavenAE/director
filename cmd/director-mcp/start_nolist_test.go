package main

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nats-io/nats.go"
	"time"
)

// listingCount connects a seat that holds a role and returns how many consumer
// listings of the local AGENT_INBOX stream the broker saw during connect.
func listingCount(t *testing.T, name string) int64 {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	url := startScratchServer(t)
	nc, _ := provision(t, ctx, url)
	var n atomic.Int64
	sub, err := nc.Subscribe("$JS.API.CONSUMER.>", func(m *nats.Msg) {
		if strings.HasPrefix(m.Subject, "$JS.API.CONSUMER.LIST.AGENT_INBOX") || strings.HasPrefix(m.Subject, "$JS.API.CONSUMER.NAMES.AGENT_INBOX") {
			n.Add(1)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Unsubscribe()
	if err := nc.Flush(); err != nil {
		t.Fatal(err)
	}
	self := freshSeat(name)
	self.Role = "supervisor"
	b, err := connect(ctx, url, self, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer b.close()
	if err := nc.Flush(); err != nil {
		t.Fatal(err)
	}
	return n.Load()
}

// Guard: with the setting unset the local floors are read, so the counter sees
// the listings.
func TestLocalFloorListingsRunWhenStartIsUnset(t *testing.T) {
	t.Setenv("DIRECTOR_START", "")
	t.Setenv("MARVEL_PREDECESSOR", "")
	t.Setenv("DIRECTOR_PREDECESSOR", "")
	if got := listingCount(t, "nolist-unset-g1-0"); got == 0 {
		t.Errorf("no consumer listing seen with DIRECTOR_START unset; the counter is blind")
	}
}

// DIRECTOR_START replaces the floors, so the local tier does not list the
// stream's durables to find them (the setting ignored the result anyway).
// head is the exception: a role seat started there lists them to see whether
// it is the only live seat of its role and how much it skips (adopt.go).
func TestLocalStartSetSkipsTheFloorListings(t *testing.T) {
	for _, v := range []string{"all", "after:3", "since:2030-01-02T03:04:05Z"} {
		t.Run(v, func(t *testing.T) {
			t.Setenv("DIRECTOR_START", v)
			t.Setenv("MARVEL_PREDECESSOR", "")
			t.Setenv("DIRECTOR_PREDECESSOR", "")
			if got := listingCount(t, "nolist-set-g1-0"); got != 0 {
				t.Errorf("DIRECTOR_START=%s: %d consumer listing(s) of AGENT_INBOX, want 0", v, got)
			}
		})
	}
}
