package main

// The P1 channel cue (sim/design/channel-cue.md, #166). With DIRECTOR_CUE=1
// the shim sends its Claude Code one notifications/claude/channel notice when
// mail arrives, carrying the sender, performative and message id in meta and
// never the body. The model then drains with wait_for_message as before, so
// FIFO order, acks and R-08 are unchanged; the cue only replaces the human
// who types "read your inbox" into the pane. Off, the shim is unchanged.
//
// The core below takes its bus, clock, nonce and output as functions so the
// design's cases run without a broker (cue_test.go).

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	cueContent      = "new message in your director inbox"
	cueAckAsk       = " (call inbox_summary with cue_ack set to the nonce in this notice)"
	cueSelfTest     = "director cue self-test: call inbox_summary with cue_ack set to the nonce in this notice"
	cueStateOff     = "off"
	cueStateUnver   = "unverified"
	cueStateLive    = "live"
	cueStateStalled = "stalled"
	cueTodayVersion = "2025-06-18"
)

type cueConfig struct {
	Enabled bool
	// Versions are the client protocol versions the cue was measured on. P0
	// measured 2025-11-25; C-0 decides whether 2025-06-18 joins.
	Versions       []string
	Poll           time.Duration
	Floor          time.Duration
	Window         time.Duration
	SelfTestWindow time.Duration
	// SelfTestRetries is how many times an unechoed self-test is sent again,
	// and SelfTestBackoff the wait before the first resend, doubling after
	// each. The first notice can go out before the harness registers the
	// channel and be lost (director#188).
	SelfTestRetries int
	SelfTestBackoff time.Duration
	// ClassAware turns on the class-aware cue (aae-orc-bykbv): act mail cues
	// at once, routine mail is held up to Window. Off is today's cue.
	ClassAware bool
	// Hold is how long the class-aware cue holds mail before one cue covers it
	// (DIRECTOR_CUE_HOLD_SECONDS). Window keeps its other jobs.
	Hold time.Duration
	// Strict narrows what wakes at once under the class-aware cue (cue_hold.go),
	// and makes a wait with no max return everything waiting. Off by default.
	Strict bool
}

func defaultCueConfig() cueConfig {
	return cueConfig{
		Versions:        []string{"2025-11-25"},
		Poll:            2 * time.Second,
		Floor:           5 * time.Second,
		Window:          300 * time.Second,
		Hold:            300 * time.Second,
		SelfTestWindow:  120 * time.Second,
		SelfTestRetries: 3,
		SelfTestBackoff: 10 * time.Second,
	}
}

// defaultPendingAgeBound is how old a live seat's oldest unread message may be
// before a reader flags it: 2 times the cue's default Window, so it agrees with
// the stalled state above and one number means one thing. It is derived from
// the Window and is not a second literal (see pendingage.go).
func defaultPendingAgeBound() time.Duration { return 2 * defaultCueConfig().Window }

// loadCueConfig reads the per-seat setting. The cue is on by default (operator
// ask I-413: "get push turned on everywhere that supports it"); DIRECTOR_CUE=1
// keeps it on, and any other set value, the empty string included, turns it
// off. A client that cannot take the cue still never gets it: the handshake
// offers it only on a measured protocol version, and push-only waits need the
// self-test echo that only a client that received a notice can give.
func loadCueConfig() cueConfig {
	cfg := defaultCueConfig()
	v, set := os.LookupEnv("DIRECTOR_CUE")
	cfg.Enabled = !set || v == "1"
	// The class-aware cue is on by default for the seat whose global role is
	// director, so that seat wakes only for mail that needs an act
	// (director#875), and off for every other seat. DIRECTOR_CUE_CLASS=1 turns
	// it on and any other set value off. Read once, at shim start.
	class, classSet := os.LookupEnv("DIRECTOR_CUE_CLASS")
	cfg.ClassAware = class == "1" || (!classSet && os.Getenv("DIRECTOR_GLOBAL_ROLE") == roleDirector)
	cfg.Hold = holdFromEnv(os.Getenv(envCueHold), cfg.Hold, log.Printf)
	strict := os.Getenv(envCueStrict)
	cfg.Strict = strict == "1"
	if strict != "" && !cfg.Strict {
		log.Printf("director-mcp: %s=%q is not \"1\", so the strict rule stays off", envCueStrict, strict)
	}
	if !cfg.ClassAware && (cfg.Strict || os.Getenv(envCueHold) != "") {
		log.Printf("director-mcp: %s and %s do nothing without the class-aware cue (DIRECTOR_CUE_CLASS=1)", envCueHold, envCueStrict)
	}
	return cfg
}

// cueMeta is what a cue may say about a message: never the body, never text
// a sender chose (INJ-A..C).
type cueMeta struct {
	Sender, Performative, MessageID string
}

type cueSource interface {
	// count is the number of messages waiting across tiers, read from
	// consumer state; nothing is fetched or acked.
	count(ctx context.Context) (uint64, error)
	// oldestMeta reads the oldest waiting message without consuming it.
	oldestMeta(ctx context.Context) (*cueMeta, error)
}

// waitingSource is the optional class-aware half of a cue source: the waiting
// messages with their tier and sequence, read without acking, and each tier's
// stream position at start (the backlog boundary). A source without it keeps
// the ordinary cue.
type waitingSource interface {
	waiting(ctx context.Context) ([]summaryItem, error)
	floors(ctx context.Context) (map[string]uint64, error)
}

// laneSource is the optional second half of a cue source: how many replies to
// open asks are waiting, and the oldest of them. A source that does not
// implement it has no lane, and the cue keeps its ordinary schedule.
type laneSource interface {
	laneOpen(ctx context.Context) (int, *laneItem)
}

type pendingCue struct {
	first   time.Time // when the cue first went out; the back-off runs from it
	meta    *cueMeta
	count   uint64
	pending uint64 // messages waiting when the cue went out
	warns   int    // cue.unanswered warnings sent for this cue
	recues  int    // re-cues sent for this cue
}

// cueBackOffLimit is how long after the first cue an unanswered cue is re-sent
// before one INFORM goes to director and the cue stops (aae-orc-u90tt, the
// operator's answer: "Back off for 24 hours, then notify
// director"). Both numbers are proposals.
const cueBackOffLimit = 24 * time.Hour

// recueOffset is when, after the first cue, the i-th re-cue is due: at W, 4W
// and 8W, then every hour. The warnings stay at W and 2W.
// laneRecueOffset is the schedule while a lane item is open: the cue does not
// back off, so the i-th re-cue is due at (i+1)W: W, 2W, 3W and on.
func laneRecueOffset(window time.Duration, i int) time.Duration {
	return time.Duration(i+1) * window
}

func recueOffset(window time.Duration, i int) time.Duration {
	switch i {
	case 0:
		return window
	case 1:
		return 4 * window
	case 2:
		return 8 * window
	}
	return 8*window + time.Duration(i-2)*time.Hour
}

type cue struct {
	mu   sync.Mutex
	cfg  cueConfig
	src  cueSource
	emit func(params map[string]any)
	warn func(ids []string, state string)
	// giveUp is the one INFORM to director when the back-off ends (24 h after
	// the first cue); nil sends none.
	giveUp func(ids []string, state string)
	now    func() time.Time
	nonce  func() string

	active        bool
	lastTickDone  time.Time    // when the watcher last finished a tick, or was switched on
	abandoned     atomic.Int32 // ticks left running past their deadline
	stallMu       sync.Mutex
	stallNoteAt   time.Time
	state, reason string
	selfNonce     string
	selfSent      int       // self-test notices sent this start
	selfNext      time.Time // when an unechoed self-test is sent again
	selfAt        time.Time
	valid         map[string]time.Time // nonces sent while unverified, with expiry
	noncesSent    uint64               // nonces real cues carried while unverified; the self-test is not counted
	provedAt      time.Time            // when an echo last made the cue live; zero until the first proof
	openWaits     int
	lastSeen      uint64
	// cuedSince is when the oldest cue still unanswered first went out. Cued
	// mail reads stalled at the old bound, however long the hold is.
	cuedSince time.Time
	lastCueAt time.Time
	fold      uint64
	rearm     bool   // the last open wait ended; cue what is still waiting
	pushOnly  uint64 // waits answered without blocking because the cue is live
	// the cue counters (aae-orc-nqler): in memory, never reset, counted from countSince
	countSince     time.Time
	nCues, nRecues uint64
	bySender       map[string]uint64
	byPerformative map[string]uint64
	byRole         map[string]uint64
	out            *pendingCue
	reconnect      bool
	outage         globalOutage
	// rearmGlobal is a rearm still owed to the global side.
	rearmGlobal bool
	// readErr is set while the watcher cannot read inbox state. It shows in
	// the reason beside, never instead of, the self-test reason.
	readErr string
	logf    func(string, ...any)
	// oldest is the age of the seat's oldest waiting message (Bus.oldestPending);
	// nil leaves presence as it was.
	oldest func() time.Duration
	// cls is the receiver classifier, built only when ClassAware is on.
	cls *classifier
	cs  *classState
	// pendingUnverified is why that age cannot be trusted for a tier right now
	// (pendingTracker.unverified); empty, or nil, when it can.
	pendingUnverified func() string
	// oldestUnacked says whether that message is ack-pending
	// (pendingTracker.oldestUnacked); nil reads as not.
	oldestUnacked func() bool
}

// stalledReason is the presence reason for a stalled cue. An empty id is left
// out. unacked names an oldest message that was delivered and not acked.
func stalledReason(id string, age time.Duration, unacked bool) string {
	if id != "" {
		id += " "
	}
	kind := "pending"
	if unacked {
		kind = "unacked"
	}
	return fmt.Sprintf("stalled: oldest %s %swaiting %ds with no wait open", kind, id, int64(age/time.Second))
}

func newCue(cfg cueConfig, src cueSource, emit func(map[string]any), warn func([]string, string), now func() time.Time, nonce func() string) *cue {
	c := &cue{cfg: cfg, src: src, emit: emit, warn: warn, now: now, nonce: nonce,
		state: cueStateOff, valid: map[string]time.Time{}}
	if now != nil {
		c.countSince = now()
	}
	if cfg.ClassAware {
		c.cls, c.cs = newClassifier(), newClassState()
	}
	return c
}

func randomNonce() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// handshake answers initialize. A measured client version is echoed and the
// channel declared; any other version answers as the shim always has, and the
// cue stays off with a reason rather than dropping silently (section 3.2).
func (c *cue) handshake(clientVersion string) (version string, channel bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cfg.Enabled && slices.Contains(c.cfg.Versions, clientVersion) {
		c.active, c.state, c.reason = true, cueStateUnver, ""
		c.lastTickDone = c.now()
		return clientVersion, true
	}
	c.active, c.state = false, cueStateOff
	c.reason = fmt.Sprintf("protocol %s not verified", clientVersion)
	return cueTodayVersion, false
}

// initialized sends the startup self-test (section 3.3). Only a model that
// received the notice can know its nonce.
func (c *cue) initialized() {
	c.mu.Lock()
	if !c.active {
		c.mu.Unlock()
		return
	}
	c.selfNonce, c.selfAt = c.nonce(), c.now()
	c.selfSent, c.selfNext = 1, c.selfAt.Add(c.cfg.SelfTestBackoff)
	p := c.selfTestParams()
	c.mu.Unlock()
	c.emit(p)
}

// selfTestParams is one self-test notice. A resend carries the same nonce, so
// an echo of any copy proves the channel; callers hold mu.
func (c *cue) selfTestParams() map[string]any {
	return map[string]any{"content": cueSelfTest, "meta": map[string]any{"kind": "self-test", "nonce": c.selfNonce}}
}

// ack records an inbox_summary cue_ack. Only this start's self-test nonce
// inside its window, or a nonce a cue carried while unverified inside W,
// makes the cue live. A drain never does.
func (c *cue) ack(n string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.active || c.state == cueStateLive {
		return
	}
	now := c.now()
	if n == c.selfNonce && now.Sub(c.selfAt) <= c.cfg.SelfTestWindow {
		c.promote()
		return
	}
	if exp, ok := c.valid[n]; ok && !now.After(exp) {
		c.promote()
		return
	}
	c.reason = "wrong nonce"
}

func (c *cue) promote() {
	c.state, c.reason = cueStateLive, ""
	c.provedAt = c.now()
	c.valid = map[string]time.Time{}
}

// proof is what presence carries beside the state: how many nonces real cues
// sent while unverified, and when an echo last made the cue live (the zero
// time until then). Both are in memory, so a restart clears them.
func (c *cue) proof() (sent uint64, provedAt time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.noncesSent, c.provedAt
}

// answered is any wait_for_message or inbox_summary call: it settles the
// outstanding cue for receipt. It never changes the cue state.
func (c *cue) answered() {
	c.mu.Lock()
	// A summary reads nothing, so cuedSince stays.
	c.out = nil
	c.mu.Unlock()
}

// waitBegin and waitEnd bracket a wait_for_message. An arrival seen while a
// wait is open is delivered by that wait, so it is not cued (section 3.4).
func (c *cue) waitBegin() {
	c.mu.Lock()
	c.openWaits++
	// The wait reads the mail. waitEnd's rearm cues what it leaves, which
	// sets the time again.
	c.out, c.cuedSince = nil, time.Time{}
	c.mu.Unlock()
}

// When the last open wait ends, the next tick cues whatever is still waiting:
// an arrival seen during the wait was not cued, and the wait may not have
// delivered it (it took another message, or a second call ran beside it).
func (c *cue) waitEnd() {
	c.mu.Lock()
	if c.openWaits > 0 {
		c.openWaits--
		if c.openWaits == 0 {
			c.rearm = true
		}
	}
	c.mu.Unlock()
}

// tickDone stamps the end of a tick, whatever way it ended.
func (c *cue) tickDone() {
	c.mu.Lock()
	c.lastTickDone = c.now()
	c.mu.Unlock()
}

// tickStaleAfter is how many polls without a finished tick make the watcher
// stop counting as sampling.
const tickStaleAfter = 3

// sampling reports whether the watcher reads inbox state on every poll, which
// also samples the seat's pending tracker. An inactive cue's tick returns
// before the read, so the heartbeat samples instead. So does a cue whose tick
// has not finished for tickStaleAfter polls: the pending age is cleared only
// by a later sample, and a tick that never returns would leave the age growing
// on a seat with no mail (I-1074).
func (c *cue) sampling() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.active {
		return false
	}
	if c.cfg.Poll <= 0 || c.lastTickDone.IsZero() {
		return true
	}
	return c.now().Sub(c.lastTickDone) < tickStaleAfter*c.cfg.Poll
}

// reconnected makes the next tick treat whatever is waiting as an arrival, so
// a seat cut off by a broker reconnect is cued once.
func (c *cue) reconnected() {
	c.mu.Lock()
	c.reconnect = true
	c.mu.Unlock()
}

// presence is the cue as other seats read it beside the presence row. A seat
// whose watcher cannot read its inbox state is never cued, so it must not read
// live there (director#173); inbox_summary keeps the state it earned and shows
// the read failure in the reason.
//
// It reads stalled while the oldest waiting message has waited at least 2W
// with no wait open and the watcher reading inbox state (director#297): the
// seat is then on the manual wake whatever the cue state says. Stalled is
// computed on each read and never stored, so it clears as soon as the mail
// leaves or a wait opens. The reason here leaves out the message id; the bus
// adds it when it writes the row (presenceView).
func (c *cue) presence() (state, reason string) {
	c.mu.Lock()
	oldest, unver, unacked := c.oldest, c.pendingUnverified, c.oldestUnacked
	c.mu.Unlock()
	var age time.Duration
	if oldest != nil {
		age = oldest()
	}
	why := ""
	if unver != nil {
		why = unver()
	}
	state, reason, stalled := c.presenceAt(age, oldest != nil, why)
	if stalled {
		reason = joinReason(stalledReason("", age, unacked != nil && unacked()), reason)
	}
	return state, reason
}

// presenceAt is presence for a given age of the oldest waiting message, with
// stalled reported apart so the caller can name the message in the reason.
// known false means no age is available, and then it is never stalled.
// unverified, when set, is why the age cannot be trusted for a tier: presence
// then reads unverified with that reason, never live and never stalled.
func (c *cue) presenceAt(age time.Duration, known bool, unverified string) (state, reason string, stalled bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	state, reason = c.state, c.reasonLocked()
	if (c.readErr != "" || unverified != "") && state == cueStateLive {
		state = cueStateUnver
	}
	reason = joinReason(reason, unverified)
	if known && unverified == "" && c.active && c.readErr == "" && c.openWaits == 0 &&
		(age >= c.cfg.stalledAfter() || c.cuedTooLong(age)) {
		state, stalled = cueStateStalled, true
	}
	return state, reason, stalled
}

// joinReason puts two reasons side by side, either of which may be empty.
func joinReason(a, b string) string {
	switch {
	case a == "":
		return b
	case b == "":
		return a
	}
	return a + "; " + b
}

func (c *cue) status() map[string]string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return map[string]string{"state": c.state, "reason": c.reasonLocked(),
		"push_only_waits": strconv.FormatUint(c.pushOnly, 10)}
}

// pushes reports whether this seat's waits are push-only: the cue is proven
// (its self-test or a cue nonce was echoed) and the watcher can read inbox
// state. A push-only wait does not block; the seat ends its turn and the next
// cue wakes it (operator ask I-413: "disable pull/poll where push works").
// Unverified, off, or a watcher that cannot read keeps the blocking wait.
func (c *cue) pushes() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.active && c.state == cueStateLive && c.readErr == ""
}

// notePushOnly counts one wait answered without blocking.
func (c *cue) notePushOnly() {
	c.mu.Lock()
	c.pushOnly++
	c.mu.Unlock()
}

// reasonLocked is the reason with the watcher read failure beside it; the
// caller holds c.mu.
func (c *cue) reasonLocked() string {
	reason := c.reason
	if c.readErr != "" {
		if reason != "" {
			reason += "; "
		}
		reason += c.readErr
	}
	return reason
}

// params builds one cue. While unverified, each cue carries a fresh nonce and
// asks for its echo, so any cue can prove the channel (section 3.3).
func (c *cue) params(m *cueMeta, count uint64, now time.Time) map[string]any {
	meta := map[string]any{"count": strconv.FormatUint(count, 10)}
	if m != nil {
		meta["sender"], meta["performative"], meta["message_id"] = m.Sender, m.Performative, m.MessageID
	}
	content := cueContent
	if c.state != cueStateLive {
		for k, exp := range c.valid {
			if now.After(exp) {
				delete(c.valid, k) // expired: it can no longer promote
			}
		}
		n := c.nonce()
		c.valid[n] = now.Add(c.cfg.Window)
		c.noncesSent++
		meta["nonce"] = n
		content += cueAckAsk
	}
	return map[string]any{"content": content, "meta": meta}
}

// tick is one watcher pass: read the pending count, cue new arrivals with
// coalescing, and run the receipt window (sections 3.4 and 3.5).
func (c *cue) tick(ctx context.Context) {
	defer c.tickDone()
	c.mu.Lock()
	if !c.active {
		c.mu.Unlock()
		return
	}
	now := c.now()
	// An unechoed self-test is sent again with backoff, since the first can be
	// lost before the harness registers the channel (director#188). The window
	// runs from the latest send, and the reason waits for the last one: a
	// notice that may never have arrived is not yet a missing echo.
	var resend map[string]any
	if c.state == cueStateUnver && c.selfNonce != "" && c.selfSent <= c.cfg.SelfTestRetries && !now.Before(c.selfNext) {
		c.selfSent++
		c.selfAt, c.selfNext = now, now.Add(c.cfg.SelfTestBackoff<<(c.selfSent-1))
		resend = c.selfTestParams()
	}
	if c.state == cueStateUnver && c.reason == "" && c.selfNonce != "" && c.selfSent > c.cfg.SelfTestRetries && now.Sub(c.selfAt) > c.cfg.SelfTestWindow {
		c.reason = "no nonce echo after self-test"
	}
	c.mu.Unlock()
	if resend != nil {
		c.emit(resend) // before the inbox read, so a read failure cannot hold it back
	}

	n, err := c.src.count(ctx)
	// A global side that cannot be read does not silence the local inbox.
	var unread *globalUnreadError
	if errors.As(err, &unread) {
		err = nil
	}
	if err == nil {
		c.mu.Lock()
		notice := c.noteGlobalRead(unread, c.now())
		c.mu.Unlock()
		if notice != nil {
			c.emit(notice)
		}
	}
	// The lane is read only once a cue has been out for a window, since only the
	// re-cue schedule uses it.
	laneN, laneOldest := 0, (*laneItem)(nil)
	if ls, ok := c.src.(laneSource); ok {
		c.mu.Lock()
		due := c.out != nil && c.now().Sub(c.out.first) >= c.cfg.Window
		c.mu.Unlock()
		if due {
			laneN, laneOldest = ls.laneOpen(ctx)
		}
	}
	var cr *classRead
	if err == nil {
		cr = c.readClasses(ctx, n, c.now())
	}
	c.mu.Lock()
	if err != nil {
		// Skip the tick, so a transient error cannot read as a drop. Show it
		// on the first failure, so a permanent one (a deleted durable, a lost
		// permission) is visible rather than a seat that looks live and is
		// never cued.
		if c.readErr == "" {
			c.readErr = "watcher: cannot read inbox state: " + err.Error()
			c.logOnce("channel cue %s", c.readErr)
		}
		c.mu.Unlock()
		return
	}
	if c.readErr != "" {
		c.readErr = ""
		c.logOnce("channel cue watcher: inbox state readable again")
	}
	if c.cs != nil && n == 0 {
		c.cs.clear() // the seat read everything: nothing is held or waiting
	}
	// covered is the waiting count a reconnect puts under one cue.
	var covered uint64
	if c.reconnect {
		c.reconnect = false
		if n > 0 && c.openWaits == 0 {
			c.lastSeen = 0
			// Everything waiting is counted again, held mail included, so the
			// hold ends here, before this tick's arrivals are classified.
			if c.cs != nil {
				c.cs.clearHeld()
				covered = n
			}
		}
	}
	if c.out != nil && n < c.out.pending {
		c.out = nil // the cued messages left the durable: answered
	}
	if n == 0 {
		c.cuedSince = time.Time{}
	}
	if n < c.lastSeen {
		c.lastSeen = n
	}
	if n > c.lastSeen {
		add := n - c.lastSeen
		if cr != nil {
			add = c.applyClasses(cr, add, now)
		}
		if c.openWaits == 0 {
			c.fold += add
		}
		c.lastSeen = n
	} else if cr != nil {
		// The count did not rise, but a message may have arrived beside one the
		// seat read; an act message must still count.
		if add := c.applyClasses(cr, 0, now); c.openWaits == 0 {
			c.fold += add
		}
	}
	if covered > 0 {
		// The arrivals classified above can be more than the count, which
		// would leave the held mail counted by neither: the cue covers at
		// least the count, and nothing it covers stays held.
		c.fold = max(c.fold, covered)
		c.cs.clearHeld()
	}
	if cr != nil {
		c.fireHeld(now)
	}
	// Under the strict rule a seat that is about to be woken for any reason is
	// told of all its held mail, so none of it earns a wake of its own.
	if c.fold > 0 && (c.lastCueAt.IsZero() || now.Sub(c.lastCueAt) >= c.cfg.Floor) {
		c.takeAllHeld()
	}
	// A wait that ended while the global side is unread rearms local mail alone:
	// the kept global count may be mail the wait took. Its global half waits for
	// a good read.
	if unread != nil && c.rearm && c.openWaits == 0 {
		c.rearm, c.rearmGlobal = false, true
		c.fold = max(c.fold, unread.local)
	}
	if unread == nil && (c.rearm || c.rearmGlobal) && c.openWaits == 0 {
		c.rearm, c.rearmGlobal = false, false
		c.fold = max(c.fold, n)
		// n covers everything waiting, held mail included, so none of it is
		// cued again at its reply_by or the window's end.
		if c.cs != nil {
			c.cs.clearHeld()
		}
	}
	sendNew := c.fold > 0 && (c.lastCueAt.IsZero() || now.Sub(c.lastCueAt) >= c.cfg.Floor)
	var recue, warnOut, gaveUp *pendingCue
	recueTo := 0
	if c.out != nil {
		age := now.Sub(c.out.first)
		switch {
		case age >= cueBackOffLimit:
			gaveUp = c.out
			c.out = nil // back to the manual wake for these
		default:
			if c.out.warns < 2 && age >= time.Duration(c.out.warns+1)*c.cfg.Window {
				warnOut = c.out
				c.out.warns++
			}
			// After a gap in the ticks every overdue offset has passed:
			// catch up to the last one and send once, not one per tick.
			offset := func(i int) time.Duration { return recueOffset(c.cfg.Window, i) }
			if laneN > 0 {
				offset = func(i int) time.Duration { return laneRecueOffset(c.cfg.Window, i) }
			}
			k := c.out.recues
			for age >= offset(k) {
				k++
			}
			if k > c.out.recues {
				recue, recueTo = c.out, k
			}
		}
	}
	state := c.state
	c.mu.Unlock()

	var emits []map[string]any
	if sendNew {
		m, _ := c.src.oldestMeta(ctx)
		c.mu.Lock()
		if w := c.takeWake(); w != nil {
			m = w
		}
		p := c.params(m, c.fold, now)
		c.out = &pendingCue{first: now, meta: m, count: c.fold, pending: n}
		c.lastCueAt, c.fold = now, 0
		if c.cuedSince.IsZero() {
			c.cuedSince = now
		}
		c.countCue(m)
		c.mu.Unlock()
		emits = append(emits, p)
	}
	if warnOut != nil {
		var ids []string
		if warnOut.meta != nil {
			ids = append(ids, warnOut.meta.MessageID)
		}
		c.warn(ids, state)
	}
	if gaveUp != nil && c.giveUp != nil {
		var ids []string
		if gaveUp.meta != nil {
			ids = append(ids, gaveUp.meta.MessageID)
		}
		c.giveUp(ids, state)
	}
	if recue != nil && !sendNew {
		c.mu.Lock()
		// Under the strict rule a repeated cue covers the mail held since
		// the first one, so that mail earns no wake of its own.
		if c.cfg.Strict && c.cs != nil && len(c.cs.held) > 0 {
			recue.count += uint64(len(c.cs.held))
			recue.pending = n
			c.cs.clearHeld()
		}
		p := c.params(recue.meta, recue.count, now)
		if laneN > 0 && laneOldest != nil {
			if m, ok := p["meta"].(map[string]any); ok {
				m["lane_oldest"], m["lane_ask"], m["lane_open"] = laneOldest.MessageID, laneOldest.AskID, fmt.Sprint(laneN)
			}
		}
		recue.recues = recueTo
		c.nRecues++
		c.lastCueAt = now
		c.mu.Unlock()
		emits = append(emits, p)
	}
	for _, p := range emits {
		c.emit(p)
	}
}

// logOnce logs a watcher transition; callers hold mu and call it only when
// the transition happens, so it cannot repeat per tick.
func (c *cue) logOnce(format string, a ...any) {
	if c.logf != nil {
		c.logf(format, a...)
	}
}

// run polls on the configured interval until ctx ends.
func (c *cue) run(ctx context.Context) {
	t := time.NewTicker(c.cfg.Poll)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			c.runTick(ctx)
		}
	}
}

const (
	// tickDeadlinePolls is how many polls one tick may run before the watcher
	// leaves it behind and polls again.
	tickDeadlinePolls = 2
	// tickMaxAbandoned bounds the ticks left running at once, so a call that
	// never returns costs a few goroutines and not one per poll.
	tickMaxAbandoned = 3
	// tickNoteEvery rate limits the log line for a tick that outlived its deadline.
	tickNoteEvery = time.Minute
)

// runTick runs one tick under a deadline of tickDeadlinePolls polls. A tick that
// is still running after it is logged and left behind, and the next poll starts
// a fresh one: a call inside a tick that never returns (a read that ignores its
// context) used to stop sampling and cues for good with nothing in any log
// (I-1074). An abandoned tick that returns later only updates the watcher's
// state, as a slow tick would.
func (c *cue) runTick(ctx context.Context) {
	if c.abandoned.Load() >= tickMaxAbandoned {
		c.noteStall("cue tick: %d ticks are still blocked, not starting another", c.abandoned.Load())
		return
	}
	limit := tickDeadlinePolls * c.cfg.Poll
	tctx, cancel := context.WithTimeout(ctx, limit)
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.tick(tctx)
	}()
	select {
	case <-done:
		cancel()
		return
	case <-tctx.Done():
	}
	select {
	case <-done:
		cancel()
		return
	default:
	}
	if ctx.Err() != nil {
		cancel()
		return
	}
	c.abandoned.Add(1)
	c.noteStall("cue tick: still running after %s, polling again; %d tick(s) blocked", limit, c.abandoned.Load())
	go func() {
		<-done
		cancel()
		c.abandoned.Add(-1)
	}()
}

// noteStall logs a stalled tick, at most once per tickNoteEvery.
func (c *cue) noteStall(format string, a ...any) {
	if c.logf == nil {
		return
	}
	c.stallMu.Lock()
	due := c.stallNoteAt.IsZero() || time.Since(c.stallNoteAt) >= tickNoteEvery
	if due {
		c.stallNoteAt = time.Now()
	}
	c.stallMu.Unlock()
	if due {
		c.logf(format, a...)
	}
}

// cueAckArg reads the optional cue_ack argument of inbox_summary.
func cueAckArg(raw json.RawMessage) string {
	var a struct {
		CueAck string `json:"cue_ack"`
	}
	_ = json.Unmarshal(raw, &a)
	return a.CueAck
}

// busCueSource reads arrival from consumer state and the oldest waiting
// message by sequence, through the same paths inbox_summary uses.
type busCueSource struct{ b *Bus }

// count fails when the local state cannot be read, so the watcher skips that
// tick. When only the global side cannot be read it returns a
// globalUnreadError with the local count plus the last good global one, so
// local mail is still cued and the global count is not read as a drop. A hub
// never attached is left out unless an attach failed. The same read marks the
// seat's pending tracker, so with the cue on the age is sampled every poll.
func (s busCueSource) count(ctx context.Context) (uint64, error) {
	// The tier read counts: it peeks first, so it is the read that meets the doubts. After a
	// clean or full-limit peek it stores the slot, and the read below hits that entry and
	// counts nothing. After a peek error or a roster doubt nothing is stored, so the read
	// below peeks again, uncounted.
	c, err := s.b.pendingTiersFor(ctx, true)
	var unread *globalUnreadError
	if errors.As(err, &unread) {
		// The last good global count stands, so mail already cued is not read
		// as answered and then cued again when the hub returns.
		unread.local = c.local
		return c.local + s.b.cueGlobal.Load(), unread
	}
	if err != nil {
		return 0, err
	}
	if s.b.globalCfg != nil {
		s.b.globalMu.Lock()
		attached, attachErr := s.b.global != nil, s.b.globalErr
		s.b.globalMu.Unlock()
		if !attached && attachErr != nil {
			return c.local, &globalUnreadError{err: attachErr, local: c.local}
		}
	}
	global := leaveOutDropped(ctx, c)
	s.b.cueGlobal.Store(global)
	return c.local + global, nil
}

func (s busCueSource) oldestMeta(ctx context.Context) (*cueMeta, error) {
	items, _, _, err := s.b.peekLocalSources(ctx, 1)
	if err == nil && len(items) > 0 && items[0].Env != nil {
		return metaOf(items[0].Env), nil
	}
	if s.b.globalCfg != nil {
		if g, gerr := s.b.globalReady(ctx); gerr == nil {
			// The oldest message is the oldest one the seat will be handed: mail the
			// FOR filter will drop is not described, as the count leaves it out.
			gitems, _, _, gerr := peekWaiting(ctx, g.js, g.cons(), "global", cueFilterPeekMax)
			if gerr == nil {
				gitems, _ = g.leaveOutForeignForCue(ctx, gitems)
			}
			if gerr == nil && len(gitems) > 0 && gitems[0].Env != nil {
				return metaOf(gitems[0].Env), nil
			}
		}
	}
	return nil, err
}

// laneOpen builds the lane from what is waiting, as inbox_summary does, and
// returns its size and its oldest item. It reads and acks nothing.
func (s busCueSource) laneOpen(ctx context.Context) (int, *laneItem) {
	items, _, _, err := peekWaiting(ctx, s.b.js, s.b.cons(), "local", summaryDefault) // own subject only: the lane lists replies to this seat's own asks, which land there
	if err != nil {
		return 0, nil
	}
	if s.b.globalCfg != nil {
		if g, gerr := s.b.globalReady(ctx); gerr == nil {
			if gitems, _, _, gerr := peekWaiting(ctx, g.js, g.cons(), "global", summaryDefault); gerr == nil {
				items = append(items, gitems...)
			}
		}
	}
	l := loadLane(items, time.Now())
	if len(l.Items) == 0 {
		return 0, nil
	}
	return len(l.Items), &l.Items[0]
}

// oldestMetaOn reads the oldest waiting message on one tier, the one the
// pending tracker found oldest, and falls back to oldestMeta when that tier
// has nothing to show or is not the global one.
func (s busCueSource) oldestMetaOn(ctx context.Context, tier string) (*cueMeta, error) {
	if tier == "global" && s.b.globalCfg != nil {
		if g, err := s.b.globalReady(ctx); err == nil {
			// A peek wide enough to step over mail the FOR filter will drop, as
			// oldestMeta does: the oldest message in the durable may be one the seat
			// will never be handed, and the reason must not name it.
			items, _, _, err := peekWaiting(ctx, g.js, g.cons(), "global", cueFilterPeekMax)
			if err == nil {
				items, _ = g.leaveOutForeignForCue(ctx, items)
				if len(items) > 0 && items[0].Env != nil {
					return metaOf(items[0].Env), nil
				}
			}
		}
	}
	return s.oldestMeta(ctx)
}

func metaOf(e *Envelope) *cueMeta {
	return &cueMeta{Sender: senderLabel(e), Performative: e.Performative, MessageID: e.MessageID}
}

// warnUnanswered is the fail-loud half of R-89 for a cue (section 3.5): a
// warning, never a death or loss report. It always logs, and with the global
// tier on it also tells director.
func warnUnanswered(ctx context.Context, bus *Bus, logf func(string, ...any), ids []string, state string) {
	tellDirector(ctx, bus, logf, "cue.unanswered", fmt.Sprintf("cue.unanswered: seat %s, messages %v still waiting after the receipt window, cue %s", bus.self.AgentID, ids, state))
}

// informGaveUp is the one INFORM that ends the cue's back-off: 24 hours after
// the first cue the messages are still waiting, and the shim stops cueing them.
func informGaveUp(ctx context.Context, bus *Bus, logf func(string, ...any), ids []string, state string) {
	tellDirector(ctx, bus, logf, "cue.gave_up", fmt.Sprintf("cue.gave_up: seat %s, messages %v still waiting %s after the first cue, cue %s; no further cue for these", bus.self.AgentID, ids, cueBackOffLimit, state))
}

func tellDirector(ctx context.Context, bus *Bus, logf func(string, ...any), kind, text string) {
	logf("WARNING %s", text)
	if bus.globalCfg == nil {
		return
	}
	// The director seat owns global://director. A warning sent there lands in its own
	// inbox, counts as one more waiting message, and the next receipt window reports it
	// again (#626). The log line above is the report.
	if bus.globalCfg.selfAddress() == "global://director" {
		return
	}
	raw, _ := json.Marshal(map[string]any{"to": "global://director", "performative": "INFORM", "text": text})
	env, ws, err := buildSendEnvelope(bus.self, raw)
	if err == nil {
		_, err = bus.publish(ctx, env, ws)
	}
	if err != nil {
		logf("%s not delivered to director: %v", kind, err)
	}
}

// cueCounts is what the cue has sent since this shim started: the before-and-after
// baseline for the coalescing work (aae-orc-nqler). Kept in memory; nothing is persisted
// and nothing resets, so Since says when the count began.
type cueCounts struct {
	Since          string            `json:"since"`
	Cues           uint64            `json:"cues"`
	Recues         uint64            `json:"recues"`
	BySender       map[string]uint64 `json:"by_sender"`
	ByPerformative map[string]uint64 `json:"by_performative"`
	ByRole         map[string]uint64 `json:"by_role"`
	// Doubts is how often the cue's poll (busCueSource.count) met each doubt reason in
	// the FOR-filter subtraction (cue_filter.go). The presence beat's reads are not
	// counted; a poll's first hit on an entry the beat stored counts the stored reason,
	// and later hits on a full-limit entry count cached_doubt. Empty with no global tier.
	Doubts map[string]uint64 `json:"doubts,omitempty"`
}

func (c *cue) counts() cueCounts {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := cueCounts{Since: c.countSince.UTC().Format(time.RFC3339), Cues: c.nCues, Recues: c.nRecues,
		BySender: map[string]uint64{}, ByPerformative: map[string]uint64{}, ByRole: map[string]uint64{}}
	for k, v := range c.bySender {
		out.BySender[k] = v
	}
	for k, v := range c.byPerformative {
		out.ByPerformative[k] = v
	}
	for k, v := range c.byRole {
		out.ByRole[k] = v
	}
	return out
}

// seatGeneration is the -gN-M suffix a marvel seat id carries, which a shift changes.
var seatGeneration = regexp.MustCompile(`-g[0-9]+-[0-9]+$`)

// roleOf keys a sender label by its role: the generation before the @ is stripped and the
// workspace kept, so a shift does not split one role across keys. A label with no generation
// keys as itself.
func roleOf(sender string) string {
	id, ws, hasWS := strings.Cut(sender, "@")
	id = seatGeneration.ReplaceAllString(id, "")
	if hasWS {
		return id + "@" + ws
	}
	return id
}

// countCue records one mail cue by the sender and performative of the message it names. A cue
// with no message to name counts under "unknown" in every map, so each map sums to cues. The
// caller holds mu. A self-test notice and a re-cue are not counted here.
func (c *cue) countCue(m *cueMeta) {
	c.nCues++
	if c.bySender == nil {
		c.bySender, c.byPerformative, c.byRole = map[string]uint64{}, map[string]uint64{}, map[string]uint64{}
	}
	sender, perf, role := "unknown", "unknown", "unknown"
	if m != nil {
		sender, perf, role = m.Sender, m.Performative, roleOf(m.Sender)
	}
	c.bySender[sender]++
	c.byPerformative[perf]++
	c.byRole[role]++
}

// cuedSlack allows for the age and the cue time being read on two clocks.
const cuedSlack = 30 * time.Second

// cuedTooLong reports mail that was cued and left unread past twice the
// window. The caller holds mu.
func (c *cue) cuedTooLong(age time.Duration) bool {
	bound := 2 * c.cfg.Window
	if c.cuedSince.IsZero() {
		return false
	}
	// Mail the cue covered is at least as old as the cue. When the oldest
	// waiting message is younger, the covered mail has gone.
	since := c.now().Sub(c.cuedSince)
	return since >= bound && age+cuedSlack >= since
}
