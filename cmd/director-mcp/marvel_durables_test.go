package main

import (
	"context"
	"encoding/json"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// marvel reads a seat's mail state by consumer name, filter subject and
// presence key. It cannot see a rename made here, so this test fails first.

// marvelInstanceShape is instanceShape in ArcavenAE/marvel
// internal/mail/seatmail.go at 1417439b98d7d3d3a7e3daf911a93d4699f4227f: what
// may follow "mcp_<id>_" in a seat's consumer name.
var marvelInstanceShape = regexp.MustCompile(`^[0-9A-HJKMNP-TV-Z]{26}(-role|-inherit|-[ao][0-9]+)?$`)

const marvelMustFollow = "marvel reads these: change marvel's internal/mail/testdata/director_durables.json " +
	"and the matcher in internal/mail/seatmail.go together with this one"

func TestConsumerNamesMarvelReads(t *testing.T) {
	raw, err := os.ReadFile("testdata/marvel_director_durables.json")
	if err != nil {
		t.Fatal(err)
	}
	var want struct {
		Name     string `json:"name"`
		Durables []struct {
			Suffix string `json:"suffix"`
			Filter string `json:"filter"`
		} `json:"durables"`
	}
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	if len(want.Durables) != 2 {
		t.Fatalf("the copy of marvel's file lists %d consumers, want the own and role two", len(want.Durables))
	}

	r := newAdoptRig(t)
	const id, role, pred = adoptB, "supervisor", adoptA
	b := lineConnect(t, r.ctx, r.url, id, role, "")

	// Make the three take-over consumers through the code that names them: one
	// fresh and one older message of a departed inbox, then the inherit one.
	r.send(lineInbox(pred), "own", 1, 2)
	b.adopt.budget, b.adopt.done = inheritCap, map[string]bool{}
	now := time.Now()
	b.take(r.ctx, []dueInbox{{subject: lineInbox(pred), from: pred, plan: subjectPlan{
		older: []unreadMsg{{seq: 1, at: now}},
		fresh: []unreadMsg{{seq: 2, at: now}},
	}}}, t.Logf)
	if err := b.startInherit(r.ctx, pred); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(r.ctx, 10*time.Second)
	defer cancel()
	stream, err := r.js.Stream(ctx, "AGENT_INBOX")
	if err != nil {
		t.Fatal(err)
	}
	filters := map[string][]string{} // consumer name to its filter subjects
	lister := stream.ListConsumers(ctx)
	for info := range lister.Info() {
		if strings.HasPrefix(info.Name, "mcp_"+id+"_") {
			filters[info.Name] = filterSubjects(info.Config)
		}
	}
	if err := lister.Err(); err != nil {
		t.Fatal(err)
	}

	fill := strings.NewReplacer("{id}", id, "{instance}", b.instance,
		"{workspace}", lineWS, "{team}", lineTeam, "{role}", role)
	for _, d := range want.Durables {
		name := fill.Replace(want.Name) + d.Suffix
		got, ok := filters[name]
		if !ok {
			t.Errorf("no consumer %s; the seat has %v. %s", name, filters, marvelMustFollow)
			continue
		}
		if f := []string{fill.Replace(d.Filter)}; !slices.Equal(got, f) {
			t.Errorf("consumer %s filters %v, want %v. %s", name, got, f, marvelMustFollow)
		}
	}

	for name := range filters {
		if !marvelInstanceShape.MatchString(strings.TrimPrefix(name, "mcp_"+id+"_")) {
			t.Errorf("marvel's matcher refuses the consumer name %s. %s", name, marvelMustFollow)
		}
	}
	for _, suffix := range []string{`-a[0-9]+`, `-o[0-9]+`, `-inherit`} {
		re := regexp.MustCompile("^mcp_" + id + "_" + b.instance + suffix + "$")
		if !slices.ContainsFunc(mapKeys(filters), re.MatchString) {
			t.Errorf("no take-over consumer ending %s; the seat has %v. %s", suffix, filters, marvelMustFollow)
		}
	}

	// marvel calls a consumer live when presence.<team>.<id>.<instance> exists
	// for the instance in its name.
	key := "presence." + lineTeam + "." + id + "." + b.instance
	if _, err := b.kv.Get(ctx, key); err != nil {
		t.Errorf("no presence key %s: %v. marvel reads presence.<team>.<id>.<instance> "+
			"(internal/mail/jetstream/presence.go); change it together with this one", key, err)
	}
}

func mapKeys(m map[string][]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
