package main

// The FOR filter. A hub stream is shared, so a seat's global inbox can hold
// mail whose first line says it is meant for another seat ("FOR
// alpha-supervisor"). With DIRECTOR_FOR_FILTER=1 the shim acks and logs such a
// message instead of handing it to the model. The default is off.
//
// The rule drops only when it can prove the mail is for someone else: every
// token on the leading FOR lines (one or several, in a row at the top of the
// body) must resolve, through the live presence rows, to a seat that is not this
// one, and none may name this seat or its team. A sibling seat of this seat's own
// team is another seat. A predecessor of this seat (the same id with another
// generation and the same replica index, on this team) is this seat; a parallel
// replica (another index) is not. Anything
// else delivers: no FOR line, a line that does not parse, a name that rows of
// different teams answer to, a roster that cannot be read. A drop acks the
// message on the seat's durable, so a wrong drop loses mail, and every doubt goes
// to delivery for that reason.
//
// A name that matches no row at all is not a doubt about who it is for: nobody on
// the roster is known to be the one. Such a line (a descriptive line, a
// "<role>@<cluster>" no seat holds) goes to the supervisor of record only, a seat whose role is "supervisor"; every other seat
// drops it, unless it names this seat or a predecessor of this seat (director#707).
// A "<role>@<cluster>" name resolves to the live seats that hold the role on that
// cluster, and a seat answers to its own role at its own cluster, the alias the cast
// record gives it.
// The exception is a name that is a seat id (it ends in a generation, with or without a
// replica index, "ops-supervisor-g9-0" or "ops-supervisor-g9") with no row: a seat that was replaced, whose
// successor has not announced itself. That mail goes to the successor (the same id
// with another generation and the same replica index; a name with a bare generation
// matches any replica of its base), whenever it starts. No other seat keeps it,
// supervisors included. A seat that drops it, and finds no live reader for the name,
// sends a notice to global://director naming the message id, the FOR line and the
// sender, never the body (offRosterNotice), and keeps the mail when the notice cannot
// be sent. Two live
// candidates both keep it, since a duplicate is recoverable and a wrong drop is not.
// A <team>-<role> name whose team no row has, while a live seat holds the role, is a
// seat moved to another team and stays a doubt (director ruling 01M8ZQ12S5).
// A name that only a stale row answers to stays a doubt and delivers: that seat may be
// alive and busy (director ruling 01M8ZPVM57).
//
// Where the names end. The FOR text is read as a comma-separated list, split on
// commas before any word splitting. The first element is always names, so
// "FOR a b" reads two names, as it always has. A later element made only of
// names and the joiners "and", "or", "only" and a lone "/" is names, and an element that is
// exactly one token is a name, so a mistyped seat-shaped name still reaches the
// roster (and delivers, unless it ends in a generation, which drops with a notice). The first later element that holds more than one name
// between joiners ("on repo#1 at abc1234") is prose, and it ends the list along
// with everything after it. Prose therefore never spoils a line that names
// seats first, and it never turns into a name that could drop mail. The cut
// prose is still scanned for this seat's own full name (its agent id, or the id
// without the -gN-M suffix) as a whole token in any case; a hit delivers, so a
// seat named inside prose is not dropped. Role words, team names and prefixes
// do not count. A name written name@cluster counts when the name part matches
// by that rule and the cluster is this seat's cluster; name@other-cluster does
// not match, and a name with no cluster, or an empty one ("name@"), matches as
// before.
//
// A FOR line after the leading block is read for one thing only: whether it names
// this seat by its own full name, by the same rule as the cut prose, or by the id
// of another generation of the same replica, older or newer (ownLineage). A name
// with a generation and no replica number (operator-g2) matches every replica.
// For a stand-in seat the stood-in team's ids in its own role count too, live or
// gone. A match delivers (aae-orc-luhl3). A role or team name there does not
// count. A later FOR line naming anyone else
// changes nothing. Delivering on any later FOR line was rejected, because quoted
// mail carries FOR lines and would then reach every seat.

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// forRowFresh is how old a presence row may be and still prove a seat's team.
// It is AGENT_STATE's TTL (presenceTTL): an older row may belong to a seat
// that has since moved or gone, which is the stale-roster case that delivers.
const forRowFresh = presenceTTL

// forPunct is trimmed from a word before it is read as a name in prose.
const forPunct = ".,;:!?()[]\"'`"

var (
	forLine   = regexp.MustCompile(`(?i)^FOR[ \t]+(.+)$`)
	forEnd    = regexp.MustCompile(`[.;:](\s|$)`)
	forSeat   = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*(@[a-z0-9-]+)?$`)
	forRole   = regexp.MustCompile(`^role://[a-z0-9-]+/[a-z0-9-]+$`)
	forGenSfx = regexp.MustCompile(`-g[0-9]+-[0-9]+$`)
	// forTicket is an intake id as written in prose ("I-578"), in any case. A
	// lowercase one is seat-shaped, so it is named here instead of left to forSeat.
	forTicket = regexp.MustCompile(`(?i)^i-[0-9]+$`)
	// forGenOnly matches the generation of an id and keeps its replica index,
	// so a successor (g2-1 for g1-1) matches and a parallel replica (g1-1 for
	// g1-0) does not.
	forGenOnly = regexp.MustCompile(`-g[0-9]+(-[0-9]+)$`)
	// forGenAny is forGenOnly with the replica index optional: a seat id may end in
	// a bare generation ("ops-supervisor-g78"). Its key is the id without the
	// generation and with the replica index when there is one.
	forGenAny = regexp.MustCompile(`-g[0-9]+(-[0-9]+)?$`)
)

// forFilter holds this seat's identity and the roster read. roster is a seam;
// production uses the global presence rows that list_roster reads.
type forFilter struct {
	agentID string
	team    string
	role    string
	cluster string
	// standsIn is the team this seat stands in for (standsin.go); empty when unset.
	standsIn string
	roster   func(ctx context.Context) ([]map[string]any, error)
	now      func() time.Time
	logf     func(format string, args ...any)
	first    sync.Once
	// note receives the one first-decision line; nil means the standard log.
	// It is separate from logf so a test that counts drop lines still sees one.
	note func(format string, args ...any)
}

// newForFilter builds the filter for one session: its identity from self, the
// cluster from the global config, and the roster read it is handed. bus.go
// builds the production filter here, so a test can build the same one.
//
// The role is the session's own (DIRECTOR_ROLE), which is what its presence row
// carries. The global role is only the address class, and every research
// supervisor holds it as "supervisor", so using it would make a research seat
// answer to <team>-supervisor, the team supervisor's own alias. A session with
// no local role falls back to the global role, as before.
func newForFilter(self Sender, gcfg globalConfig, roster func(ctx context.Context) ([]map[string]any, error)) *forFilter {
	role := self.Role
	if role == "" {
		role = gcfg.Role
	}
	return &forFilter{agentID: self.AgentID, team: self.Team, role: role, standsIn: self.StandsIn, cluster: gcfg.Cluster, now: time.Now, logf: log.Printf, roster: roster}
}

// forFilterStatus is the one line printed when the global tier attaches, so a
// seat whose filter is on but drops nothing can be told from one where it is
// off. It carries the team the filter compares against and never the value of
// DIRECTOR_FOR_FILTER.
func forFilterStatus(env, team, cluster, role string) string {
	switch env {
	case "1":
		return "director-mcp: for-filter on, team=" + team + " cluster=" + cluster + " role=" + role
	case "":
		return "director-mcp: for-filter off"
	}
	return "director-mcp: for-filter off (DIRECTOR_FOR_FILTER is set but not 1)"
}

// forTexts returns the text after FOR on each leading FOR line of data. Blank
// lines before the first FOR line are skipped; the list ends at the first line
// that is not a FOR line, blank lines included (a later FOR line is read only by
// laterForNamesSelf). The match is anchored and ignores case. Each line's text ends
// at the first ".", ";" or ":" that is followed by whitespace or the end of the
// line, so prose after the names is not read as names, while a role:// name and
// a dotted seat name stay whole. No FOR line gives nil.
func forTexts(data string) []string {
	var out []string
	for _, line := range strings.Split(data, "\n") {
		line = strings.TrimRight(line, "\r")
		if len(out) == 0 && strings.TrimSpace(line) == "" {
			continue
		}
		m := forLine.FindStringSubmatch(line)
		if m == nil {
			break
		}
		text := m[1]
		if loc := forEnd.FindStringIndex(text); loc != nil {
			text = text[:loc[0]]
		}
		out = append(out, text)
	}
	return out
}

// forTokens reads the FOR text as a comma-separated list and returns its names.
// See forList.
func forTokens(text string) []string {
	names, _ := forList(text)
	return names
}

// forList reads the FOR text as a comma-separated list and returns its names
// and the prose that ended the list. The first element is always names. A later
// element is names when, with the joiners "and", "or", "only" and a lone "/" removed, each
// run of words between joiners is one token; otherwise it is prose, and it ends
// the list along with everything after it. A lone ticket id (forTicket, "I-578"
// in any case) after a comma ("FOR a-supervisor, I-578:") is prose too, so it is
// never a name that would spoil the line (aae-orc-c93bj). The names read before
// the ticket id in the same element are kept. Any other lone token is a name,
// and one that is not seat-shaped leaves the line ambiguous, which delivers. Trailing . ; : are trimmed from each
// name. Seat names hold no spaces, so splitting on whitespace never cuts a name.
// The prose words come back whole, for the this-seat scan in drops.
func forList(text string) (names, prose []string) {
	els := strings.Split(text, ",")
	for i, el := range els {
		var got []string
		run, isProse := 0, false
		for _, f := range strings.Fields(el) {
			f = strings.TrimRight(f, ".;:")
			if f == "" {
				continue
			}
			if f == "and" || f == "or" || f == "only" || f == "/" {
				run = 0
				continue
			}
			run++
			if i > 0 && run > 1 {
				isProse = true
				break
			}
			if i > 0 && forTicket.MatchString(f) {
				names = append(names, got...)
				isProse = true
				break
			}
			got = append(got, f)
		}
		if isProse {
			for _, rest := range els[i:] {
				prose = append(prose, strings.Fields(rest)...)
			}
			break
		}
		names = append(names, got...)
	}
	return names, prose
}

// forProseNamesSelf reports whether the cut prose holds this seat's own full
// name as a whole token, in any case: its agent id, or the id without the -gN-M
// suffix. Role words, team names and prefixes do not count, so ordinary prose
// about other seats does not deliver everywhere. A token written name@cluster
// counts when the cluster is this seat's cluster; name@other-cluster does not.
func (f *forFilter) forProseNamesSelf(prose []string) bool {
	own := []string{f.agentID, forGenSfx.ReplaceAllString(f.agentID, "")}
	for _, w := range prose {
		w = strings.Trim(w, forPunct)
		if i := strings.LastIndex(w, "@"); i >= 0 {
			if c := w[i+1:]; c != "" && c != f.cluster {
				continue // name@other-cluster is not this seat
			}
			w = w[:i]
		}
		for _, n := range own {
			if n != "" && strings.EqualFold(w, n) {
				return true
			}
		}
	}
	return false
}

// laterForNamesSelf reports whether a FOR line after the first leading ones names
// this seat by its own full name, or by an id ownLineage accepts: another
// generation of the same replica, older or newer; a generation with no replica
// number, at any replica; and for a stand-in seat the stood-in team's ids in its
// own role, live or gone. leading is the number of lines forTexts read, which are
// the first FOR lines of data and are judged by the names rule.
func (f *forFilter) laterForNamesSelf(data string, leading int) bool {
	sep := func(r rune) bool { return r == ',' || unicode.IsSpace(r) }
	for _, line := range strings.Split(data, "\n") {
		m := forLine.FindStringSubmatch(strings.TrimRight(line, "\r"))
		if m == nil {
			continue
		}
		if leading > 0 {
			leading--
			continue
		}
		words := strings.FieldsFunc(m[1], sep)
		if f.forProseNamesSelf(words) {
			return true
		}
		for _, w := range words {
			name, cluster := forSplit(strings.Trim(w, forPunct))
			if (cluster == "" || cluster == f.cluster) && f.ownLineage(name) {
				return true
			}
		}
	}
	return false
}

// forSplit separates a token's name from its @cluster suffix. A role:// token
// carries no suffix.
func forSplit(tok string) (name, cluster string) {
	if forRole.MatchString(tok) {
		return tok, ""
	}
	if i := strings.LastIndex(tok, "@"); i >= 0 {
		return tok[:i], tok[i+1:]
	}
	return tok, ""
}

// forNames are the names one seat answers to: its agent id, the id without
// the -gN-M suffix, <team>-<role> and role://<team>/<role>.
func forNames(agentID, team, role string) []string {
	names := []string{agentID, forGenSfx.ReplaceAllString(agentID, "")}
	if team != "" && role != "" {
		names = append(names, team+"-"+role, "role://"+team+"/"+role)
	}
	return names
}

func forHas(names []string, name string) bool {
	for _, n := range names {
		if n == name {
			return true
		}
	}
	return false
}

// namesSelf reports whether a token names this seat or its team.
func (f *forFilter) namesSelf(name, cluster string) bool {
	if cluster != "" && cluster != f.cluster {
		return false
	}
	if f.standsIn != "" && f.role != "" && (name == f.standsIn+"-"+f.role || name == "role://"+f.standsIn+"/"+f.role) {
		return true // the stood-in team's name for this seat's own role (standsin.go)
	}
	// The cast alias: the spawner tells a seat to answer to "<its role>@<its cluster>",
	// so a role written with this seat's own cluster names this seat (director#707). A
	// bare role, written with no cluster, names it too: a seat of that role keeps the mail
	// even when its own row is not on the roster (director#823 review).
	if f.role != "" && name == f.role {
		return true
	}
	return name == f.team || forHas(forNames(f.agentID, f.team, f.role), name)
}

// ownLineage reports whether a name is this seat's own id or that of another
// generation of the same replica, older or newer: the same id with another
// generation and, when both name one, the same replica index (a bare generation
// names any replica of its base). A seat that stands in for a team also owns the
// seat ids of that team's seats in its own role, at any replica. Mail for a seat
// that has shifted reaches its successor even when the old row is gone.
func (f *forFilter) ownLineage(name string) bool {
	nb, ni, ok1 := forGenSplit(name)
	sb, si, ok2 := forGenSplit(f.agentID)
	if !ok1 || !ok2 {
		return false
	}
	// A stand-in seat answers for the team it stands in for, in its own role: the
	// base "<stood-in team>-<role>" is its to read (standsin.go).
	if nb != sb {
		// The stood-in team's seat ids in this seat's own role are this seat's to read at
		// any replica index: the live-row rule has no replica condition either.
		return f.standsIn != "" && f.role != "" && nb == f.standsIn+"-"+f.role
	}
	// A name with no replica index (a bare generation) names the seat of that base
	// at any replica; two replica indexes must agree.
	return ni == "" || si == "" || ni == si
}

// forGenSplit separates a seat id into its base (the id without the generation
// and replica suffix) and its replica index ("-0", or "" for a bare generation).
func forGenSplit(id string) (base, idx string, ok bool) {
	m := forGenAny.FindStringSubmatchIndex(id)
	if m == nil {
		return "", "", false
	}
	if m[2] >= 0 {
		idx = id[m[2]:m[3]]
	}
	return id[:m[0]], idx, true
}

// otherSeat reports whether a token resolves, through fresh presence rows on
// the cluster it names (any cluster when it names none, as a remote seat's name
// is written without one in the fan-out), only to seats that are not this seat. It is seat-granular: a sibling seat of this seat's
// own team is another seat. Two kinds of row are this seat and deliver: its own
// row, and a predecessor's, a row of this team whose id differs only by its
// generation, with the same replica index, so mail for a seat reaches its successor during a shift. A name
// that rows of different teams answer to is a doubt and delivers, as does a
// name no fresh row answers to.
func (f *forFilter) otherSeat(name, cluster string, rows []map[string]any) bool {
	return f.seatClass(name, cluster, rows) == seatOther
}

// seatKind is what the presence rows say a FOR name resolves to.
type seatKind int

const (
	seatOther   seatKind = iota // every fresh row that answers to the name is another seat
	seatSelf                    // a row answers that is this seat, its predecessor or a seat it stands in for
	seatUnknown                 // rows of different teams answer to the name: a doubt a later read may clear
	seatNone                    // no fresh row answers to the name at all: the name is unresolved
)

// seatClass is otherSeat's answer in four parts, so a caller can tell a seat proven
// to be another from one proven to be this seat, from rows of different teams
// that answer to one name (a doubt a later roster read may clear, director#731),
// and from a name no fresh row answers to at all (seatNone).
//
// A name written with a cluster ("<role>@<cluster>") that no row answers to as an
// agent id or a team-role name is read as a role: the fresh rows of that cluster
// whose role it is. They all belong to one team and none is this seat: another
// seat. One is this seat: this seat. Rows of more than one team: a doubt.
func (f *forFilter) seatClass(name, cluster string, rows []map[string]any) seatKind {
	own := forGenOnly.ReplaceAllString(f.agentID, "$1")
	found, stale, team0 := false, false, ""
	for _, r := range rows {
		team, _ := r["team"].(string)
		agent, _ := r["agent_id"].(string)
		role, _ := r["role"].(string)
		rc, _ := r["cluster"].(string)
		if team == "" || agent == "" || (cluster != "" && rc != cluster) {
			continue
		}
		if !forHas(forNames(agent, team, role), name) {
			continue
		}
		if !f.fresh(r) {
			stale = true // a seat by that name that may still be alive: not "matches nothing"
			continue
		}
		if agent == f.agentID || (team == f.team && forGenOnly.ReplaceAllString(agent, "$1") == own) {
			return seatSelf
		}
		// A seat of the team this one stands in for, in this seat's own role, is
		// this seat's to answer (standsin.go).
		if f.standsIn != "" && team == f.standsIn && role == f.role {
			return seatSelf
		}
		if found && team != team0 {
			return seatUnknown
		}
		found, team0 = true, team
	}
	if found {
		return seatOther
	}
	if stale {
		return seatUnknown
	}
	if f.mirrorTeamName(name, cluster, rows) {
		return seatUnknown
	}
	return f.roleClass(name, cluster, rows)
}

// mirrorTeamName reports whether a name reads as <team>-<role> where no row has that
// team and a fresh row on the cluster (any cluster when none is named) holds that
// role: a seat moved to another team, written with its old team name. Dropping that
// mail would lose it silently, so the caller treats it as a doubt (director#707,
// director ruling 01M8ZQ12S5).
func (f *forFilter) mirrorTeamName(name, cluster string, rows []map[string]any) bool {
	for _, r := range rows {
		role, _ := r["role"].(string)
		rc, _ := r["cluster"].(string)
		if role == "" || !f.fresh(r) || (cluster != "" && rc != cluster) || !strings.HasSuffix(name, "-"+role) {
			continue
		}
		team := strings.TrimSuffix(name, "-"+role)
		if team == "" {
			continue
		}
		known := false
		for _, o := range rows {
			if ot, _ := o["team"].(string); ot == team {
				known = true
				break
			}
		}
		if !known {
			return true
		}
	}
	return false
}

// roleClass resolves "<role>@<cluster>" through the rows' role column, for a name
// no row answered to as an id or a team-role (director#707). A bare role, written
// with no cluster, reads the rows of every cluster (director#823 review).
func (f *forFilter) roleClass(role, cluster string, rows []map[string]any) seatKind {
	found, stale, team0 := false, false, ""
	for _, r := range rows {
		team, _ := r["team"].(string)
		agent, _ := r["agent_id"].(string)
		rrole, _ := r["role"].(string)
		rc, _ := r["cluster"].(string)
		if team == "" || agent == "" || (cluster != "" && rc != cluster) || rrole != role {
			continue
		}
		if !f.fresh(r) {
			stale = true // a seat in that role that may still be alive
			continue
		}
		if agent == f.agentID || (team == f.team && f.ownLineage(agent)) {
			return seatSelf
		}
		if found && team != team0 {
			return seatUnknown
		}
		found, team0 = true, team
	}
	if found {
		return seatOther
	}
	if stale {
		return seatUnknown
	}
	return seatNone
}

// fresh reports whether a presence row was written within forRowFresh. A row
// with no readable ts is not fresh.
func (f *forFilter) fresh(r map[string]any) bool {
	s, _ := r["ts"].(string)
	ts, err := time.Parse(time.RFC3339, s)
	return err == nil && f.now().Sub(ts) <= forRowFresh
}

// drops decides one envelope. It returns true and the FOR text only when
// every token on the leading FOR lines resolves to a seat other than this one.
func (f *forFilter) drops(ctx context.Context, e *Envelope) (bool, string) {
	drop, text, _ := f.decide(ctx, e)
	return drop, text
}

// decide is drops with a third answer: doubt is true when the message is
// delivered only because the roster could not prove it is for another seat (the
// read failed, or no fresh row names the seat, or rows of different teams do).
// A later read may prove it, so a caller that keeps a count must not keep one
// that met a doubt (director#731). A message delivered for a settled reason (no
// FOR line, an ambiguous line, a name that is this seat's own, a seat proven to
// be this one) is not a doubt.
func (f *forFilter) decide(ctx context.Context, e *Envelope) (drop bool, text string, doubt bool) {
	return f.decideWith(ctx, e, f.roster)
}

// decideWith is decide over a roster read the caller supplies, so a caller that
// decides many messages at once can read the roster once for all of them.
func (f *forFilter) decideWith(ctx context.Context, e *Envelope, roster func(context.Context) ([]map[string]any, error)) (drop bool, text string, doubt bool) {
	drop, text, doubt, _ = f.decideOff(ctx, e, roster)
	return drop, text, doubt
}

// decideOff is decideWith with a fourth answer: off is true when the message drops
// because it names a seat id that has no roster row, the case that sends a notice.
func (f *forFilter) decideOff(ctx context.Context, e *Envelope, roster func(context.Context) ([]map[string]any, error)) (drop bool, text string, doubt, off bool) {
	texts := forTexts(e.Content.Data)
	if len(texts) == 0 {
		return false, "", false, false
	}
	var toks, prose []string
	for _, tx := range texts {
		n, p := forList(tx)
		toks = append(toks, n...)
		prose = append(prose, p...)
	}
	text = strings.Join(texts, ", ")
	if len(toks) == 0 {
		return false, "", false, false
	}
	for _, t := range toks {
		if !forSeat.MatchString(t) && !forRole.MatchString(t) {
			return false, "", false, false // ambiguous: one bad token spoils the line
		}
	}
	for _, t := range toks {
		name, cluster := forSplit(t)
		if f.namesSelf(name, cluster) {
			return false, "", false, false
		}
	}
	if f.forProseNamesSelf(prose) {
		return false, "", false, false // this seat is named in the prose: deliver
	}
	if f.laterForNamesSelf(e.Content.Data, len(texts)) {
		return false, "", false, false // a later FOR line names this seat: deliver
	}
	rows, err := roster(ctx)
	if err != nil {
		return false, "", true, false
	}
	f.first.Do(func() {
		note := f.note
		if note == nil {
			note = log.Printf
		}
		note("director-mcp: for-filter first decision read %d roster rows (roster rows are the global presence rows)", len(rows))
	})
	unresolved, roleDoubt, offRosterSeat := false, false, false
	var offNames []string // the seat ids on the line that no row answers to
	for _, t := range toks {
		name, cluster := forSplit(t)
		switch f.seatClass(name, cluster, rows) {
		case seatSelf:
			return false, "", false, false
		case seatUnknown:
			if cluster == "" && holdsRole(name, rows) {
				// A bare word that is also a role is a doubt only while every other
				// token on the line resolves: "FOR the supervisor of record" holds the
				// word "supervisor" and three words no seat answers to, and is prose.
				roleDoubt = true
				continue
			}
			return false, "", true, false
		case seatNone:
			if f.ownLineage(name) {
				return false, "", false, false // a predecessor of this seat whose row is gone: its successor reads the mail
			}
			unresolved = true
			if forGenAny.MatchString(name) {
				offRosterSeat = true
				offNames = append(offNames, name)
			}
		}
	}
	if unresolved && offRosterSeat {
		// A name that is a seat id (a generation, with or without a replica index) with no
		// row: a seat that was replaced and whose successor is not on the roster
		// yet. Its successor, matched above by ownLineage, keeps the mail, and no
		// other seat does, supervisors included: the supervisor of record is the
		// reader of a line nobody can place, not of a line that names a seat. The
		// caller (dropForeign) sends the director a notice on this answer before it
		// acks, and keeps the mail when the notice cannot be sent. The notice is for
		// mail with no live reader: when a fresh row answers to the name by the
		// lineage rule, that seat's own filter delivers it, and no notice goes.
		return true, text, false, !f.liveLineageReader(offNames, rows)
	}
	if unresolved {
		// No live seat answers to at least one name on the line, so nobody on the
		// roster is known to be the one it is for. It goes to the supervisor of
		// record, a seat whose role is "supervisor", and every other seat drops it
		// (director#707). It is still a doubt for the supervisor, as before: a later
		// roster read may place the name.
		if f.role == supervisorOfRecordRole {
			return false, "", true, false
		}
	} else if roleDoubt {
		return false, "", true, false
	}
	return true, text, false, false
}

// liveLineageReader reports whether every one of the names has a reader that is
// alive: a fresh presence row whose seat would keep the mail by the lineage rule (the
// same base, the same replica index when both name one). That seat's own filter
// delivers the message, so no notice is needed for it. A stale row does not count, nor
// a row of a seat the filter would drop the message for; one name with no live reader
// is enough for the notice.
func (f *forFilter) liveLineageReader(names []string, rows []map[string]any) bool {
	for _, n := range names {
		live := false
		for _, r := range rows {
			agent, _ := r["agent_id"].(string)
			role, _ := r["role"].(string)
			if agent == "" || !f.fresh(r) {
				continue
			}
			if (&forFilter{agentID: agent, role: role}).ownLineage(n) {
				live = true
				break
			}
		}
		if !live {
			return false
		}
	}
	return true
}

// holdsRole reports whether any row has this role.
func holdsRole(role string, rows []map[string]any) bool {
	for _, r := range rows {
		if rr, _ := r["role"].(string); rr == role {
			return true
		}
	}
	return false
}

// supervisorOfRecordRole is the role of the seat that keeps a line no live seat
// answers to. It is the role the cast record gives a team's supervisor.
const supervisorOfRecordRole = "supervisor"

// foreign is the one decision whether the filter drops a message: false with
// the filter off, otherwise drops(), with every doubt going to delivery. It
// acks and counts nothing. dropForeign acts on it by acking, and the cue's
// count (cue_filter.go) leaves out what it reports true, so the two cannot
// drift (director#572).
func (g *globalTier) foreign(ctx context.Context, e *Envelope) (bool, string) {
	drop, text, _ := g.foreignDoubt(ctx, e)
	return drop, text
}

// foreignDoubt is foreign with the filter's doubt (forFilter.decide): true when
// the message is delivered only because the roster could not place it. The drain
// treats it as deliver, as before; the cue's count uses it to avoid keeping a
// count that a later roster read may change.
func (g *globalTier) foreignDoubt(ctx context.Context, e *Envelope) (drop bool, text string, doubt bool) {
	return g.foreignDoubtWith(ctx, e, nil)
}

// foreignDoubtWith is foreignDoubt over a roster read the caller supplies (nil
// keeps the filter's own read, once per message).
func (g *globalTier) foreignDoubtWith(ctx context.Context, e *Envelope, roster func(context.Context) ([]map[string]any, error)) (drop bool, text string, doubt bool) {
	if g.forFilter == nil {
		return false, "", false
	}
	if roster == nil {
		roster = g.forFilter.roster
	}
	return g.forFilter.decideWith(ctx, e, roster)
}

// rosterOnce wraps a roster read so a caller that decides a list of messages
// reads it once, on the first message that needs it, and every later message
// uses that answer. Only a read that succeeded is kept: after an error the next
// message reads again, as it did before, so a transient failure costs the
// messages whose own read failed and not the whole list. A burst of N waiting
// messages is then one scan of the presence rows and not N, inside the one read
// deadline the count has (I-685 item 8). A read cut short by that deadline is a
// failed one, and the filter's read (keepRoster) does not start another on a
// context that has ended.
func rosterOnce(read func(context.Context) ([]map[string]any, error)) func(context.Context) ([]map[string]any, error) {
	var (
		done bool
		rows []map[string]any
	)
	return func(ctx context.Context) ([]map[string]any, error) {
		if done {
			return rows, nil
		}
		r, err := read(ctx)
		if err != nil {
			return nil, err
		}
		rows, done = r, true
		return rows, nil
	}
}

// dropForeign is the one place a received message meets the filter. Every path
// that takes mail off the global durable calls it before it hands the message
// on: the blocking fetch (fetchOne) and the no-wait pull behind takeWaiting and
// receiveBatch (pullNoWait). A third receive path must call it too.
//
// It reports true when the message was for another seat; the message is
// then acked (confirmed) and logged with its id, and the caller does not return
// it. With the filter off it reports false and does nothing. A failed ack still
// reports true, so a message proven foreign is never delivered; the broker
// redelivers it and it is dropped again.
func (g *globalTier) dropForeign(ctx context.Context, m jetstream.Msg, e *Envelope, seq uint64) bool {
	if g.forFilter == nil {
		return false
	}
	return g.dropForeignWith(ctx, m, e, seq, g.forFilter.roster)
}

// dropForeignWith is dropForeign deciding over the roster read the caller gives
// it. A caller that decides a list of messages passes one rosterOnce for all of
// them, so the list costs one presence scan and not one per message.
func (g *globalTier) dropForeignWith(ctx context.Context, m jetstream.Msg, e *Envelope, seq uint64, roster func(context.Context) ([]map[string]any, error)) bool {
	if g.forFilter == nil {
		return false
	}
	drop, text, _, off := g.forFilter.decideOff(ctx, e, roster)
	if !drop {
		return false
	}
	if off {
		// Mail that names a seat id no roster row answers to may reach no one, so
		// the director is told once before this seat lets go of it. A notice that
		// cannot be sent leaves the mail with this seat, as every doubt does.
		if err := g.noticeOnce(ctx, e, text, noticeDrainBudget); err != nil {
			g.forFilter.logf("director-mcp: global %s FOR %s kept: the off-roster notice to the director was not sent: %v", e.MessageID, text, err)
			return false
		}
	}
	if err := m.DoubleAck(ctx); err != nil {
		g.forFilter.logf("director-mcp: global ack %s FOR %s not confirmed: %v", e.MessageID, text, err)
		return true
	}
	g.noteAcked(seq)
	g.forDrops.Add(1)
	g.forFilter.logf("director-mcp: global ack %s FOR %s", e.MessageID, text)
	return true
}

// forFilterSummary is the for_filter field of inbox_summary: the filter's state
// and how many messages it has dropped since this session attached the global
// tier. It reads a counter and the environment's shape, never a value, and
// acks nothing. A session with no global tier has no such field.
func (b *Bus) forFilterSummary() map[string]any {
	if b.globalCfg == nil {
		return nil
	}
	b.globalMu.Lock()
	g := b.global
	b.globalMu.Unlock()
	env := os.Getenv("DIRECTOR_FOR_FILTER")
	state := "off"
	var dropped int64
	switch {
	case g != nil && g.forFilter != nil, g == nil && env == "1":
		state = "on"
	case env != "" && env != "1":
		state = "set but not 1"
	}
	if g != nil {
		dropped = g.forDrops.Load()
	}
	return map[string]any{"state": state, "dropped": dropped}
}

// offRosterNoticeID is the notice's message id for one original message. It is the
// same on every seat, so the hub's duplicate check on the director's stream keeps
// one notice when several supervisors drop the same message.
func offRosterNoticeID(id string) string { return "for-filter-offroster-" + id }

// offRosterNotice is the notice for a message dropped because its FOR line names a
// seat id with no roster row: the message id, the FOR line and the sender, never the
// body. Every field is a function of the original message, so each seat that drops
// it builds the same bytes (the director's handled ledger, where it runs, then reads
// a repeat as a redelivery and not as a reuse of the id).
func offRosterNotice(e *Envelope, forText string) *Envelope {
	if r := []rune(forText); len(r) > 200 {
		forText = string(r[:200]) // by runes, so a multi-byte character is never cut
	}
	n := &Envelope{
		SchemaVersion: 1,
		MessageID:     offRosterNoticeID(e.MessageID),
		Sender:        Sender{AgentID: "for-filter"},
		Recipient:     Recipient{Address: "global://" + roleDirector},
		Performative:  "INFORM",
		Content: Content{Type: "text", Data: fmt.Sprintf(
			"FOR-filter notice: message %s from %s (workspace %s) opens with the FOR line %q, which names a seat id with no roster row. Supervisors drop it unless they are that seat's successor; it is possible that no seat has read it.",
			e.MessageID, e.Sender.AgentID, e.Sender.Workspace, forText)},
		SentAt: e.SentAt,
	}
	return n
}

// noticeOffRoster publishes the notice to the director's stream. It does not check
// that a director is live: the stream holds the notice until one reads it.
func (g *globalTier) noticeOffRoster(ctx context.Context, e *Envelope, forText string, budget time.Duration) error {
	n := offRosterNotice(e, forText)
	body, err := json.Marshal(n)
	if err != nil {
		return err
	}
	msg := &nats.Msg{Subject: globalSubject("", roleDirector), Data: body, Header: nats.Header{}}
	msg.Header.Set(jetstream.MsgIDHeader, n.MessageID)
	pctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	_, err = g.js.PublishMsg(pctx, msg)
	return err
}

// noticeMemo holds the message ids a shim has sent a notice for, bounded: when it is
// full the oldest id goes. A forgotten id costs one more notice with the same id and
// bytes, so the bound only trades memory for a possible repeat.
type noticeMemo struct {
	mu    sync.Mutex
	seen  map[string]struct{}
	order []string
	max   int // zero means noticeMemoMax
}

const noticeMemoMax = 4096

func (m *noticeMemo) has(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.seen[id]
	return ok
}

func (m *noticeMemo) add(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.seen == nil {
		m.seen = map[string]struct{}{}
	}
	if _, ok := m.seen[id]; ok {
		return
	}
	limit := m.max
	if limit <= 0 {
		limit = noticeMemoMax
	}
	for len(m.order) >= limit {
		delete(m.seen, m.order[0])
		m.order = m.order[1:]
	}
	m.seen[id] = struct{}{}
	m.order = append(m.order, id)
}

// Publish budgets for the notice. The cue's poll reads under streamReadTimeout
// (500 ms) and skips a tick after two long polls, so a notice sent from it gets a
// short budget and the message counts as waiting when it is not met; the drain, which
// can afford more, gets two seconds.
const (
	noticeCueBudget   = 150 * time.Millisecond
	noticeDrainBudget = 2 * time.Second
)

// noticeOnce sends the notice for a message unless this shim has already sent it.
// The cue pass sends it as well as the drop, so the director hears of off-roster
// mail even when every supervisor's cue reads zero and nobody drains. The cue polls
// again and again over the same waiting message, and the hub's duplicate check
// covers only its window, so the shim keeps the ids it has sent (bounded, see
// noticeMemo). A restart loses them and sends one more notice with the same id and
// bytes, and so does every other shim that drops the same message.
func (g *globalTier) noticeOnce(ctx context.Context, e *Envelope, forText string, budget time.Duration) error {
	if g.noticed.has(e.MessageID) {
		return nil
	}
	if err := g.noticeOffRoster(ctx, e, forText, budget); err != nil {
		return err
	}
	g.noticeSent.Add(1)
	g.noticed.add(e.MessageID)
	return nil
}
