package main

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// I-1248 PR 2: the unread reader judges over-bound on what the seat will be
// handed, not on the raw durable. A seat with the global FOR filter on holds
// other seats' mail on its durable until its next pull, and its own presence
// row says nothing deliverable waits. The reader used to age that raw mail and
// call the seat over-bound.
//
// The rules, judged wherever the presence row carries unread_deliverable_*:
//
//	deliverable 0, raw mail waiting   not over_bound; age_state "raw-oldest" when the raw age is past the bound
//	deliverable > 0, self age fresh   over_bound when the seat's own age is past the bound
//	deliverable > 0, row stale        not over_bound; age_state "stale"
//	deliverable > 0, no usable age    not over_bound; age_state "age-unreadable", never an age of 0
//
// The tests read the reports through their JSON form, so "age_state",
// "foreign_backlog" and "self_age_seconds" are part of the contract.

// setLocalPresence merges fields into one seat's local presence row; a nil
// value removes the field (the shim writes oldest_pending_s: 0 by default).
func setLocalPresence(t *testing.T, ctx context.Context, b *Bus, key string, fields map[string]any) {
	t.Helper()
	e, err := b.kv.Get(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	var rec map[string]any
	if err := json.Unmarshal(e.Value(), &rec); err != nil {
		t.Fatal(err)
	}
	for k, v := range fields {
		if v == nil {
			delete(rec, k) // a nil value removes the field
			continue
		}
		rec[k] = v
	}
	out, _ := json.Marshal(rec)
	if _, err := b.kv.Put(ctx, key, out); err != nil {
		t.Fatal(err)
	}
}

func durableJSON(t *testing.T, r unreadReport, instance string) map[string]any {
	t.Helper()
	rows, _ := reportJSON(t, r)["durables"].([]any)
	for _, raw := range rows {
		if m, ok := raw.(map[string]any); ok && m["instance"] == instance {
			return m
		}
	}
	t.Fatalf("no durable for instance %s in %v", instance, rows)
	return nil
}

func TestUnreadJudgesOverBoundOnTheDeliverableCount(t *testing.T) {
	simulateAgreeingBrokerClock(t)
	setBound(t, 10*time.Minute)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	url := startScratchServer(t)
	_, js := provision(t, ctx, url)
	names := []string{"foreign", "over", "stale", "noage", "deadzero"}
	seats := map[string]*Bus{}
	for _, n := range names {
		seats[n] = liveSeat(t, ctx, url, Sender{AgentID: n, Workspace: "w", Team: "t"})
		pubEnv(t, ctx, js, "agent.w.t."+n+".inbox", n+"1", "INFORM", "one")
	}
	later := time.Now().Add(time.Hour)
	fresh := later.UTC().Format(time.RFC3339)
	old := later.Add(-10 * time.Minute).UTC().Format(time.RFC3339)
	set := func(n string, fields map[string]any) {
		setLocalPresence(t, ctx, seats[n], "presence.t."+n+"."+seats[n].instance, fields)
	}
	set("foreign", map[string]any{"ts": fresh, "unread_deliverable_local": 0, "oldest_pending_s": 0})
	set("over", map[string]any{"ts": fresh, "unread_deliverable_local": 1, "oldest_pending_s": 700})
	set("stale", map[string]any{"ts": old, "unread_deliverable_local": 1, "oldest_pending_s": 700})
	set("noage", map[string]any{"ts": fresh, "unread_deliverable_local": 1, "oldest_pending_s": nil})
	// the shim died after writing a 0; mail for the seat arrived since
	set("deadzero", map[string]any{"ts": old, "unread_deliverable_local": 0, "oldest_pending_s": 0})

	r := mustRead(t, ctx, js, later)
	applyBound(&r, pendingAgeBound)

	t.Run("a durable whose only waiting mail is for other seats is not over-bound", func(t *testing.T) {
		d := durableJSON(t, r, seats["foreign"].instance)
		if d["over_bound"] == true {
			t.Errorf("foreign-only backlog read as over_bound: %v", d)
		}
		if d["age_state"] != "raw-oldest" {
			t.Errorf("age_state = %v, want raw-oldest (the raw age is past the bound and is not the seat's)", d["age_state"])
		}
		if d["foreign_backlog"] != float64(1) {
			t.Errorf("foreign_backlog = %v, want 1 (the durable's own count of mail the seat will not be handed)", d["foreign_backlog"])
		}
	})
	t.Run("a deliverable message past the bound is over-bound", func(t *testing.T) {
		d := durableJSON(t, r, seats["over"].instance)
		if d["over_bound"] != true {
			t.Errorf("a deliverable message 700 s old under a 600 s bound is not over_bound: %v", d)
		}
		if _, set := d["age_state"]; set {
			t.Errorf("a judged row carries age_state %v, want none", d["age_state"])
		}
		if d["self_age_seconds"] != float64(700) {
			t.Errorf("self_age_seconds = %v, want 700 (the age the row was judged on)", d["self_age_seconds"])
		}
	})
	t.Run("the text form names the age the row was judged on, not the raw durable age", func(t *testing.T) {
		var out bytes.Buffer
		printUnread(&out, r, unreadOpts{})
		want := "the seat's own age is 700 s"
		if !strings.Contains(out.String(), want) {
			t.Errorf("the over-bound line does not say %q:\n%s", want, out.String())
		}
	})
	t.Run("a stale row reads stale", func(t *testing.T) {
		d := durableJSON(t, r, seats["stale"].instance)
		if d["over_bound"] == true {
			t.Errorf("a stale row read as over_bound: %v", d)
		}
		if d["age_state"] != "stale" {
			t.Errorf("age_state = %v, want stale", d["age_state"])
		}
	})
	t.Run("a stale row's deliverable count of 0 is not trusted", func(t *testing.T) {
		d := durableJSON(t, r, seats["deadzero"].instance)
		if d["age_state"] != "stale" {
			t.Errorf("age_state = %v, want stale (not raw-oldest: the 0 is from a row that stopped being written)", d["age_state"])
		}
		if v, set := d["foreign_backlog"]; set {
			t.Errorf("foreign_backlog = %v on a stale row, want it absent: the count is not trusted", v)
		}
		if d["over_bound"] == true {
			t.Errorf("a stale row read as over_bound: %v", d)
		}
	})
	t.Run("a row with no usable age reads age-unreadable, never 0", func(t *testing.T) {
		d := durableJSON(t, r, seats["noage"].instance)
		if d["over_bound"] == true {
			t.Errorf("a row with no age read as over_bound: %v", d)
		}
		if d["age_state"] != "age-unreadable" {
			t.Errorf("age_state = %v, want age-unreadable", d["age_state"])
		}
		if v, set := d["self_age_seconds"]; set {
			t.Errorf("self_age_seconds = %v on a row with no age, want it absent and not 0", v)
		}
	})
}

func TestSelfReportedSeatsAreJudgedOnTheDeliverableCountAndAFreshAge(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	adminURL, leafURL := startLeafLikeServer(t, false)
	seedPartialHub(t, ctx, adminURL)
	t.Setenv("DIRECTOR_CLUSTER", "mokuzai")
	old := time.Now().Add(-10 * time.Minute).UTC().Format(time.RFC3339)
	putHubPresence(t, ctx, adminURL, "other", "s-over", "i1", map[string]any{"unread_deliverable_global": 2, "oldest_pending_s": 900})
	putHubPresence(t, ctx, adminURL, "other", "s-foreign", "i2", map[string]any{"unread_deliverable_global": 0, "oldest_pending_s": 900})
	// no shim writes a raw count to presence; a row that carries one anyway does not make the reader claim a foreign count
	putHubPresence(t, ctx, adminURL, "other", "s-rawfield", "i6", map[string]any{"unread_raw": 6, "unread_deliverable_global": 0, "oldest_pending_s": 900})
	// an older shim: no unread_deliverable_*, a row that stopped being written. It keeps the raw judgement.
	putHubPresence(t, ctx, adminURL, "other", "s-legacystale", "i7", map[string]any{"ts": old, "oldest_pending_s": 900})
	putHubPresence(t, ctx, adminURL, "other", "s-stale", "i3", map[string]any{"ts": old, "unread_deliverable_global": 1, "oldest_pending_s": 900})
	putHubPresence(t, ctx, adminURL, "other", "s-noage", "i4", map[string]any{"unread_deliverable_global": 1})
	putHubPresence(t, ctx, adminURL, "other", "s-deadzero", "i5", map[string]any{"ts": old, "unread_deliverable_global": 0, "oldest_pending_s": 0})

	reports, err := readUnreadGlobal(ctx, dialLeaf(t, leafURL), "global", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	m, _ := selfReportedReport(t, reports, "GLOBAL_TO_other")
	by := map[string]map[string]any{}
	for _, s := range seatsOf(t, m) {
		by[s["agent_id"].(string)] = s
	}
	t.Run("a deliverable message past the bound is over-bound", func(t *testing.T) {
		if s := by["s-over"]; s["over_bound"] != true {
			t.Errorf("deliverable 2, fresh age 900 s: %v, want over_bound", s)
		}
	})
	t.Run("nothing deliverable is not over-bound", func(t *testing.T) {
		s := by["s-foreign"]
		if s["over_bound"] == true {
			t.Errorf("deliverable 0 read as over_bound: %v", s)
		}
	})
	t.Run("the self-reported path claims no foreign count, because no shim publishes a raw count", func(t *testing.T) {
		for _, n := range []string{"s-foreign", "s-rawfield"} {
			if v, set := by[n]["foreign_backlog"]; set {
				t.Errorf("%s: foreign_backlog = %v, want it absent on a self-reported seat", n, v)
			}
		}
	})
	t.Run("an older shim's row that is stale keeps the raw judgement", func(t *testing.T) {
		s := by["s-legacystale"]
		if s["over_bound"] != true {
			t.Errorf("a row with no unread_deliverable_* and age 900 s under a 600 s bound is not over_bound: %v", s)
		}
		if v, set := s["age_state"]; set {
			t.Errorf("age_state = %v on a legacy row, want none (the stale rule is for rows that carry unread_deliverable_*)", v)
		}
	})
	t.Run("a stale row reads stale", func(t *testing.T) {
		s := by["s-stale"]
		if s["over_bound"] == true {
			t.Errorf("a stale row read as over_bound: %v", s)
		}
		if s["age_state"] != "stale" {
			t.Errorf("age_state = %v, want stale", s["age_state"])
		}
	})
	t.Run("a stale row's deliverable count of 0 is not trusted", func(t *testing.T) {
		s := by["s-deadzero"]
		if s["age_state"] != "stale" {
			t.Errorf("age_state = %v, want stale", s["age_state"])
		}
		if v, set := s["foreign_backlog"]; set {
			t.Errorf("foreign_backlog = %v on a stale row, want it absent", v)
		}
	})
	t.Run("a row with no usable age reads age-unreadable, never 0", func(t *testing.T) {
		s := by["s-noage"]
		if s["age_state"] != "age-unreadable" {
			t.Errorf("age_state = %v, want age-unreadable", s["age_state"])
		}
		if v, set := s["oldest_pending_s"]; set {
			t.Errorf("oldest_pending_s = %v on a row with no age, want it absent and not 0", v)
		}
	})
}
