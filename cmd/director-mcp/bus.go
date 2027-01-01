package main

// The NATS binding. Address resolution (agent:// role:// broadcast://) to
// subjects per the envelope doc section 2.5, publish with dedupe on
// message_id, a durable per-agent consumer for the long-poll receive, and the
// presence KV. Everything here is the transport director will own; the MCP
// layer above it is deliberately thin.

import (
	"context"
	crand "crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/oklog/ulid/v2"
)

type Bus struct {
	headPin *uint64 // the connect plan's head, so every attempt uses one
	adopt   adoptState
	// loginExpiry is the director seat's login check, nil on every other seat.
	loginExpiry *loginExpiry

	// waitMu guards waitSince, the start of the one open wait_for_message
	// (zero when none). A second wait is refused while it is set (toolWait).
	waitMu    sync.Mutex
	waitSince time.Time

	// beat is the feed to marvel, nil when off (busbeat.go). Set before the
	// heartbeat timer starts.
	beat *busBeat

	// returned is mail whose reply nobody read (a late cancel), returned first
	// by the next wait (ackafter.go).
	retMu    sync.Mutex
	returned []drained

	// violations holds the broker's recent publish permission violations (see
	// violations.go); the global tier shares it because it shares nc.
	violations *violationRing

	nc *nats.Conn
	js jetstream.JetStream
	// inboxConsumers, when set, lists the AGENT_INBOX consumers in place of the
	// broker. A test sets it to inject a list error.
	inboxConsumers func(ctx context.Context) ([]jetstream.ConsumerConfig, error)
	kv             jetstream.KeyValue
	self           Sender
	consumer       jetstream.Consumer

	// The global tier (R-86), off unless the launcher set
	// DIRECTOR_GLOBAL_DOMAIN. globalCfg is the validated configuration and is
	// immutable; global is the attached hub context, which is built lazily so
	// a hub that is down at startup degrades to local-only and loud rather
	// than taking the session with it (brief 8 section 1: the local broker
	// keeps serving, a global publish fails loud). globalWarn holds the last
	// reported attach or presence failure so a hub outage logs on the
	// transition instead of every 30 seconds.
	globalCfg *globalConfig
	globalMu  sync.Mutex
	// savedSlot is the attached tier's saved roster, so close can end its read.
	savedSlot atomic.Pointer[savedRoster]
	global    *globalTier
	// globalErr is why the last attach failed, under globalMu.
	globalErr error
	// cueHeard tells the cue a wait reached the hub; set by attachCue.
	cueHeard func(time.Time)
	// cueGlobal is the global count of the cue's last good read.
	cueGlobal  atomic.Uint64
	globalWarn string

	// instance is a per-session id minted at startup. Two sessions launched
	// with the same DIRECTOR_AGENT_ID (the operator collision, R-49) still get
	// distinct instances, so their durable consumers and presence keys do not
	// collapse into one (R-50). pid is recorded for the roster.
	instance string
	pid      int
	// pidspace names the pid space this shim runs in, written beside pid so a
	// later shim reaps only rows whose pid it can probe (reap.go).
	pidspace string

	// state is the last presence state the model set; the heartbeat re-writes
	// it on the shim's own timer (R-56), never on a model tool call.
	stateMu sync.Mutex
	state   string

	// hbBeforeWrite is a test seam: when set, the heartbeat calls it once per
	// tick after its slow work and before it writes presence, so a test can hold
	// a tick at that point. It is nil outside tests.
	hbBeforeWrite func()

	// globalFirst is which tier a call takes waiting mail from first. It
	// flips on every call, so a backlog on one tier cannot starve the other.
	turnMu      sync.Mutex
	globalFirst bool

	// resumed holds, per tier, where this instance's durable started and
	// what was waiting, reported once in the next wait_for_message result.
	resumedMu sync.Mutex
	resumed   []string
	// startLines holds one "<tier> start: ..." line per tier, kept for every
	// inbox_summary (aae-orc-lemdi), where resumed is taken once.
	startLines []string
	// expiry remembers which expired-unread gap was last reported (expiry.go).
	expiry expiryWatch
	// cueState reports the channel cue state for presence at an age of the
	// oldest waiting message (cue.presenceAt); nil when off.
	cueState func(age time.Duration, known bool, unverified string) (state, reason string, stalled bool)
	// sentCls is the cue's receiver classifier, set by attachCue when the
	// class-aware cue is on; nil otherwise.
	sentCls *classifier
	// strictDrain and holdS come from the cue's config, set by attachCue: a
	// wait with no max returns everything waiting, and the hold the presence
	// row publishes when it is longer than the default.
	strictDrain bool
	holdS       int64
	// ownCls is the drain's classifier when the cue has none (drain_tier.go).
	ownCls     *classifier
	ownClsOnce sync.Once
	// cueSampling reports whether the cue watcher samples the pending tracker;
	// nil when the cue is off.
	cueSampling func() bool
	// cueProof reports the nonces real cues sent while unverified and when an
	// echo last made the cue live; nil with the cue off.
	cueProof func() (uint64, time.Time)
	// pending is the age of the oldest waiting message, from sampled counts
	// (pending.go).
	pending pendingTracker
	// deliverable is what the seat will be handed, per tier, from the last pending read with the global FOR
	// filter attached (unread_deliverable.go); it is not set without one.
	deliverable deliverableState
	// handled is the handled-mode state (K4); nil keeps ack-on-read.
	handled *handledState
	// watch is the presence watch (presencewatch_shim.go); nil when off.
	watch *presenceWatcher
	// stall is the stall ring (stallring_shim.go); nil when off.
	stall *stallRingRunner
	// localMu guards consumer and local: a rebuild replaces the consumer
	// (localrecover.go), and the cue watcher reads it on another goroutine.
	localMu sync.Mutex
	local   localState
	// roleCons is the role-subject durable of a seat that holds a role, with its
	// own rebuild state; nil for a seat with none. roleSeqs holds the stream
	// sequences of role mail fetched and not yet acked (localrecover.go).
	roleCons  jetstream.Consumer
	roleLocal localState
	roleSeqs  map[uint64]struct{}
	// inheritedSeqs holds the stream sequences of inherited messages fetched and
	// acked later by sequence alone; an ack of one credits no counter of this
	// seat's own durables (director#684).
	inheritedSeqs map[uint64]struct{}
	// roleTurn alternates which local durable a read takes from first.
	roleTurn atomic.Uint32
	// restoreMu serializes the local durable restore: the poll and the heartbeat
	// can both find the durable gone, and only one should rebuild it (localrecover.go).
	restoreMu sync.Mutex
	// dh counts the local durable's rebuilds (durablehealth.go).
	dh durableHealth
	// inh is the lineage state: the predecessor, the trigger and the inherited
	// durable (localinherit.go).
	inh inheritState
	// catchup is the catching-up presence state (catchup.go); connectedAt is when
	// this session connected, written to the presence row.
	catchup     catchupState
	connectedAt time.Time
	// lookup is a test seam for the broker lookup of the local durable; nil in
	// production (localrecover.go lookupLocal).
	lookup func(ctx context.Context, durable string) error
	// testAfterFetch and testAfterAck are test seams in the local receive, run
	// with the call's context just after a fetch returns a message and just
	// after its ack; nil in production (concurrent_test.go).
	testAfterFetch func(ctx context.Context)
	testAfterAck   func(ctx context.Context)
}

// localConsumerInactive is the local durable's inactive threshold. The setup
// example gives the inbox a 168h max age (docs/getting-started.md; the live
// stream's own value is read at startup, inboxage.go), so a durable cleaned up
// after a longer idle window can only ever have replayed messages that already
// expired, and a live seat's durable outlasts its mail (aae-orc-t77rr). It is
// what keeps superseded instances' durables from accumulating, the same
// reasoning as globalConsumerInactive. TestLocalInactiveOutlastsInboxMaxAge
// reads the example's max age and fails if the two drift.
const localConsumerInactive = 8 * 24 * time.Hour

// dial opens the NATS connection and JetStream context, presenting the R-77
// credential the launcher supplied (if any). Shared by connect() and
// preflight() so both reach the broker the same way with the same credential.
//
//	DIRECTOR_NATS_CREDS  path to a .creds file (NKey/JWT), wins when set
//	DIRECTOR_NATS_USER   user name, with DIRECTOR_NATS_PASS_FILE or DIRECTOR_NATS_PASS, when no creds file
//
// DIRECTOR_NATS_PASS_FILE names a 0600 file with the password, re-read on every
// connect and reconnect, and wins over DIRECTOR_NATS_PASS (natspass.go).
//
// director#4 (R-77): the broker's authorization block binds a credential to
// the subjects it may use, so a process holding the ops credential cannot act
// as another team. Backward-compatible: with neither variable set the shim
// connects anonymously, so this lands without a flag day. Activation is the
// coordinated relaunch that flips the broker to require auth with every
// session presenting a credential at once; the broker is not hot-reloaded with
// auth under a live fleet.
//
// dial is the connection of the one-shot and reader subcommands and of the
// preflight. When its credential is refused and the connection closes, it says
// so on stderr and exits nonzero at once: it does not probe and it sends no
// final beat, because a command-line call must never cause a seat to be shifted
// (director ruling 01M9HX7C96). The long-lived shim connects with dialRing,
// which keeps the probe.
func dial(url string, self Sender) (*nats.Conn, jetstream.JetStream, error) {
	return dialConn(url, self, nil, false)
}

// cliRefusedExit is the exit a subcommand takes when its credential is refused
// and its connection closes. A variable so a test can see it; production never
// changes it.
var cliRefusedExit = os.Exit

// The reconnect timing and the closed-connection report are variables so a test
// can shorten the wait and capture the report; production never changes them
// (aae-orc I-870).
var (
	dialReconnectWait      = nats.DefaultReconnectWait
	dialReconnectJitter    = nats.DefaultReconnectJitter
	dialReconnectJitterTLS = nats.DefaultReconnectJitterTLS
)

// closedReportHook replaces closedReport in a test; production leaves it nil.
// It is atomic because connection goroutines read it while a test swaps it.
var closedReportHook atomic.Pointer[func(string, error)]

// closedReport says that a bus connection ended without being asked to.
func closedReport(name string, err error) {
	if f := closedReportHook.Load(); f != nil {
		(*f)(name, err)
		return
	}
	fmt.Fprintf(os.Stderr, "director-mcp: bus connection %s closed: %v\n", name, err)
}

// dialRing is dial with an error handler that records the broker's publish
// permission violations in ring (nil keeps none). The violation is delivered
// only on the async error callback; a denied JetStream publish itself returns a
// bare timeout, so bus.go and global.go read the ring to say why.
func dialRing(url string, self Sender, ring *violationRing) (*nats.Conn, jetstream.JetStream, error) {
	return dialConn(url, self, ring, true)
}

// dialConn is the one connect. shim says the process is the long-lived shim:
// only then does a refused credential start the probe (leaveOnRefusedCredential);
// otherwise it ends the process with status 1 after the closed report.
func dialConn(url string, self Sender, ring *violationRing, shim bool) (*nats.Conn, jetstream.JetStream, error) {
	opts := []nats.Option{
		nats.Name("director-mcp/" + self.AgentID),
		nats.ReconnectWait(dialReconnectWait),
		nats.ReconnectJitter(dialReconnectJitter, dialReconnectJitterTLS),
		// Never give up on a broker that went away: the nats.go default of 60
		// attempts ended the connection about two minutes into a host outage
		// and nothing dialed again (aae-orc I-870, director#768). The first
		// connect is not retried here: preflight must fail when the broker is
		// unreachable, and connect_retry.go retries the shim's startup.
		nats.MaxReconnects(-1),
		// Only the servers NATS_URL lists are dialled. A server to fail over to
		// must be listed there.
		nats.IgnoreDiscoveredServers(),
		// A connection that ends without Close having been called is said so.
		// NoCallbacksAfterClientClose keeps Close from running the handler: a
		// permission violation or a slow consumer sets the last error without
		// closing, so the last error alone cannot tell an exit the caller asked
		// for from one it did not. The guard stays for the ends the client
		// makes itself: a refused credential ends doReconnect and closes with
		// the handler on (nats.go v1.55.0, lines 3584 and 3645). A drain ends
		// in Close(), so a drain that times out is not reported.
		nats.NoCallbacksAfterClientClose(),
		nats.ClosedHandler(func(c *nats.Conn) {
			if err := c.LastError(); err != nil {
				closedReport(c.Opts.Name, err)
				if !refusedCredential(err) {
					return
				}
				if shim {
					leaveOnRefusedCredential(c)
					return
				}
				cliRefusedExit(1)
			}
		}),
	}
	if ring != nil {
		opts = append(opts, nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) { ring.note(err) }))
	}
	auth, err := natsAuthOption()
	if err != nil {
		return nil, nil, err
	}
	if auth != nil {
		opts = append(opts, auth)
	}
	if prefix := ownInboxPrefix(); prefix != "" {
		opts = append(opts, nats.CustomInboxPrefix(prefix))
	}
	nc, err := nats.Connect(url, opts...)
	if err != nil {
		return nil, nil, err
	}
	js, err := jetstream.New(nc)
	if err != nil {
		nc.Close()
		return nil, nil, err
	}
	return nc, js, nil
}

// closedError is nil while the connection is open or reconnecting, and the one
// plain error every tool returns once it has closed. Since director#770 the
// client redials forever, so a connection closes only when the client gives up
// on its own, in practice when the broker refuses the credential; nothing then
// redials, and the seat looks alive while it cannot send or receive
// (director#768). A nil bus or connection is not closed (aae-orc I-927 A).
func (b *Bus) closedError() error {
	if b == nil || b.nc == nil || !b.nc.IsClosed() {
		return nil
	}
	return busClosedError(b.nc.LastError())
}

// busClosedError is the message for a closed connection, with the error that
// ended it. Item B (naming denial causes) reuses it.
func busClosedError(last error) error {
	why := "no error recorded"
	if last != nil {
		why = last.Error()
	}
	return fmt.Errorf("bus connection closed: %s; this seat cannot send or receive until it is restarted", why)
}

// preflight verifies the broker is reachable and provisioned before the
// harness starts: the credential connects, the AGENT_STATE presence bucket
// exists, and the AGENT_INBOX stream exists. It creates NO durable consumer,
// so a repeated preflight leaves nothing behind (unlike connect, so it does
// not feed the orphaned-consumer accumulation of R-50 and aae-orc-8mcnf).
// cast-launch runs it before exec claude and exits nonzero on failure, so an
// unprovisioned or unreachable bus crashes the pane and marvel backs off
// loudly, rather than the harness starting shimless under --strict-mcp-config
// with the session reporting running and no presence (finding-166, candidate
// R-93). The one thing it waits for is a hub that does not answer yet
// (preflight_hubwait.go).
// With the global tier configured it also verifies the hub half through the
// domain: the presence bucket and this session's own inbox stream. That is the
// same finding-166 argument one tier up. A supervisor cast with global mode on
// but no leaf link, or against a hub whose streams were never provisioned,
// would otherwise come up looking healthy and be unreachable from the director.
func preflight(ctx context.Context, url string, self Sender, gcfg *globalConfig) error {
	// The ring keeps a local permission refusal, of a publish or a subscription,
	// which must not be mistaken for a bus or hub that does not answer.
	ring := &violationRing{all: true}
	// A failure that is only want of an answer is marked unreachableError
	// (preflight_exit.go).
	since := time.Now()
	nc, js, err := dialConn(url, self, ring, false)
	if err != nil {
		unreachable := connectUnreachable(err)
		if unreachable {
			if refused := refusedBesideUnreachable(url, self); refused != nil {
				err, unreachable = refused, false
			}
		}
		err = brokerUnreachable(err, url)
		if unreachable {
			return unreachableError{err}
		}
		return err
	}
	defer nc.Close()
	mark := func(failed error, unanswered bool) error {
		if unanswered {
			return unreachableError{failed}
		}
		return failed
	}
	if _, err := js.KeyValue(ctx, "AGENT_STATE"); err != nil {
		return mark(fmt.Errorf("presence KV AGENT_STATE missing: %w (provision the broker first; the streams and KV come from the broker setup, not the shim)", err),
			requestUnanswered(err, nc, ring, since))
	}
	if _, err := js.Stream(ctx, "AGENT_INBOX"); err != nil {
		return mark(fmt.Errorf("stream AGENT_INBOX missing: %w (provision the broker first)", err),
			requestUnanswered(err, nc, ring, since))
	}
	if gcfg == nil {
		return nil
	}
	if err := preflightGlobalWaiting(ctx, nc, *gcfg, ring); err != nil {
		return mark(err, hubUnanswered(err, nc, ring, since))
	}
	return nil
}

// instanceEntropy is the entropy behind the per-session instance id. It mirrors
// the shape of ulid's own package default, a monotonic reader behind a mutex,
// with one substitution that is the whole point: the source is crypto/rand
// rather than a math/rand stream seeded from the clock.
//
// ulid.Make() uses that package default, which seeds math/rand from
// time.Now().UnixNano() at package init (oklog/ulid/v2 v2.1.2, ulid.go:135-137).
// Two processes whose init lands in the same clock tick therefore draw the SAME
// stream and, called in the same millisecond, mint the SAME id. Measured on one
// host 2026-09-21: 47 collisions in 200 simultaneous pairs.
//
// The instance is not decorative, which is why this is worth a named source.
// The global presence key is presence.<cluster>.<role>.<instance> and carries
// no agent id, so two same-cluster same-role sessions that collide collapse
// into a single roster row; and the per-session durable is
// mcp_<agentID>_<instance>, which collapses with it, so the two sessions bind
// one durable and race each other's mail. That is the R-50 loss this naming
// exists to prevent.
//
// Staggering process starts also avoids the collision, and that is a
// workaround rather than a fix: it depends on timing nobody controls. See
// ArcavenAE/director#62 and finding-026-instance-ulid-collides-on-simultaneous-start.
var instanceEntropy = &ulid.LockedMonotonicReader{
	MonotonicReader: ulid.Monotonic(crand.Reader, 0),
}

// newInstanceID mints this session's instance id. Sortable by time, like
// ulid.Make(), without sharing a seed with any other process.
func newInstanceID() string {
	return ulid.MustNew(ulid.Now(), instanceEntropy).String()
}

func connect(ctx context.Context, url string, self Sender, gcfg *globalConfig) (*Bus, error) {
	return connectPlanned(ctx, url, self, gcfg, newConnectPlan())
}

// createConsumer is how connect creates a durable. A test replaces it to make
// the broker answer with a timeout, the way a loaded host does.
var createConsumer = func(ctx context.Context, js jetstream.JetStream, stream string, cfg jetstream.ConsumerConfig) (jetstream.Consumer, error) {
	return js.CreateOrUpdateConsumer(ctx, stream, cfg)
}

// connectPlan is what stays the same across the attempts of one startup: the
// instance id, which names the durables, and the start floors, which a durable
// that already exists cannot be moved off. A retry that drew a new instance
// would leave the first attempt's durable behind as a stray seat, and one that
// read the floors again could ask an existing durable for a different start
// sequence, which the broker refuses.
type connectPlan struct {
	instance  string
	floorsSet bool
	floor     uint64
	roleFloor uint64
	localWhy  string
	roleWhy   string
	head      uint64 // where a head start begins, read once
}

func newConnectPlan() *connectPlan { return &connectPlan{instance: newInstanceID()} }

// permanentConnectError marks a failure a retry cannot cure (a bad local
// setting), so the retry loop returns it at once.
type permanentConnectError struct{ err error }

func (p *permanentConnectError) Error() string { return p.err.Error() }
func (p *permanentConnectError) Unwrap() error { return p.err }

func connectPlanned(ctx context.Context, url string, self Sender, gcfg *globalConfig, plan *connectPlan) (*Bus, error) {
	ring := &violationRing{}
	nc, js, err := dialRing(url, self, ring)
	if err != nil {
		return nil, err
	}
	kv, err := js.KeyValue(ctx, "AGENT_STATE")
	if err != nil {
		nc.Close()
		return nil, fmt.Errorf("presence KV AGENT_STATE: %w (run the broker setup first)", err)
	}
	h, herr := handledFromEnv()
	if herr != nil {
		nc.Close()
		return nil, &permanentConnectError{herr}
	}
	b := &Bus{violations: ring, nc: nc, js: js, kv: kv, self: self, instance: plan.instance, pid: os.Getpid(), pidspace: thisPidspace(), state: stateCatchingUp, connectedAt: time.Now(), globalCfg: gcfg, handled: h}
	if h != nil {
		h.streamOf = b.streamFor
		h.onAck = b.noteTierAcked
		h.startKeepalive()
	}
	// Every envelope this session sends names its instance in sender.instance,
	// so a reply is attributable to one session and not to every session of
	// the agent (unread slice M, part E1, director#126). It is not
	// sender.session: the canonical schema keeps that for the harness session
	// UUID (director#196).
	b.self.Instance = b.instance
	// Durable per-SESSION consumer. The durable name includes the per-session
	// instance, so two sessions sharing one agent id do not bind one durable
	// and race each other's mail (R-50); each gets its own copy instead of a
	// silent loss. A new instance resumes after the last message a DEPARTED
	// instance of the same seat acked, so a reconnect does not replay the
	// whole inbox. A live sibling's position is not taken: a session joining
	// a live seat gets its own full copy (R-50 as implemented), not a start
	// after mail only the sibling read. A seat with no departed durable reads
	// everything the inbox still holds, so mail sent to a cold mailbox is
	// delivered.
	//
	// A session that holds a role (DIRECTOR_ROLE) reads its role inbox on the
	// same durable, so role mail arrives through the same poll, batch and
	// summary as agent mail, and resumes by the same rule. Each holder's own
	// durable filters the role subject, so every live holder gets a copy: a
	// role send is fan-out to its holders, not a work queue
	// (docs/shim-reference.md, "Role mail").
	ownSubject := b.inboxSubject(b.self.Workspace, b.self.Team, b.self.AgentID)
	cfg := jetstream.ConsumerConfig{
		Durable:           b.durableOf(false),
		FilterSubject:     ownSubject,
		AckPolicy:         jetstream.AckExplicitPolicy,
		DeliverPolicy:     jetstream.DeliverAllPolicy,
		MaxDeliver:        -1,
		InactiveThreshold: localConsumerInactive,
	}
	if b.handled != nil {
		cfg.AckWait = b.handled.ackWait
	}
	liveLocal := func(instance string) bool {
		_, err := kv.Get(ctx, "presence."+self.Team+"."+self.AgentID+"."+instance)
		return err == nil
	}
	// The own subject resumes after this id's departed durables that read it
	// (a combined one from before the split counts), the role subject after
	// every durable of any id that reads it, live or departed. Both floors are
	// read before either durable is created, and once per startup: after the
	// first create call a durable may exist (a timed-out create can still have
	// landed), so a retry reuses what the first attempt read.
	// An explicit DIRECTOR_START replaces the floors, so they are not listed.
	spec := startFromEnv()
	if !plan.floorsSet && !spec.set() {
		var ferr error
		plan.floor, ferr = ownSubjectFloor(ctx, js, "AGENT_INBOX", "mcp_"+self.AgentID+"_", ownSubject, liveLocal)
		if ferr != nil && plan.floor == 0 {
			plan.localWhy = "listing this seat's local durables failed: " + ferr.Error()
		}
		if b.self.Role != "" {
			roleSubject := b.roleSubject(b.self.Workspace, b.self.Team, b.self.Role)
			var rerr error
			plan.roleFloor, _, rerr = roleSubjectFloor(ctx, js, "AGENT_INBOX", roleSubject)
			if rerr != nil && plan.roleFloor == 0 {
				plan.roleWhy = "listing the role subject's durables failed: " + rerr.Error()
			}
		}
		plan.floorsSet = true
	}
	floor, localWhy := plan.floor, plan.localWhy
	roleFloor, roleWhy := plan.roleFloor, plan.roleWhy
	var roleCfg jetstream.ConsumerConfig
	if b.self.Role != "" {
		roleSubject := b.roleSubject(b.self.Workspace, b.self.Team, b.self.Role)
		roleCfg = cfg
		roleCfg.Durable = b.durableOf(true)
		roleCfg.FilterSubject = roleSubject
	}
	baseCfg := cfg // a rebuild starts from this, with its own start sequence
	if floor > 0 {
		cfg.DeliverPolicy = jetstream.DeliverByStartSequencePolicy
		cfg.OptStartSeq = floor + 1
	}
	// DIRECTOR_START replaces the inherited start of a durable made now. The
	// floors above are still read once (a retry reuses them) and then ignored.
	if spec.set() {
		spec.apply(&cfg)
		floor = 0
		if spec.mode == startAfter {
			floor = spec.seq
		}
	}
	// A failed attempt closes the connection and stops the keepalive the
	// handled mode started above, so retries do not pile either up.
	giveUp := func() {
		if h != nil {
			h.stop()
		}
		nc.Close()
	}
	b.headPin = &plan.head
	if spec.mode == startHead {
		b.atHead(ctx, &cfg)
	}
	cons, err := createConsumer(ctx, js, "AGENT_INBOX", cfg)
	if err != nil {
		giveUp()
		return nil, fmt.Errorf("durable consumer: %w", err)
	}
	b.consumer = cons
	b.local = localState{cfg: baseCfg, acked: floor, checked: time.Now()}
	var headLine string
	var roleCons jetstream.Consumer
	if b.self.Role != "" {
		baseRole := roleCfg
		if roleFloor > 0 {
			roleCfg.DeliverPolicy = jetstream.DeliverByStartSequencePolicy
			roleCfg.OptStartSeq = roleFloor + 1
		}
		if spec.set() {
			spec.apply(&roleCfg)
			roleFloor = 0
			if spec.mode == startAfter {
				roleFloor = spec.seq
			}
		}
		if spec.mode == startHead {
			headLine = b.headRole(ctx, &roleCfg)
		}
		roleCons, err = createConsumer(ctx, js, "AGENT_INBOX", roleCfg)
		if err != nil {
			giveUp()
			return nil, fmt.Errorf("role durable consumer: %w", err)
		}
		b.roleCons = roleCons
		b.roleLocal = localState{cfg: baseRole, acked: roleFloor, checked: time.Now()}
	}
	if spec.set() {
		b.seedExpiry(0, 0)
	} else {
		b.seedExpiry(floor, roleFloor)
	}
	b.armInherit(ctx)
	b.adopt.on = b.self.Role != "" && (spec.mode == startHead || predecessorID(b.self.AgentID) != "")
	b.adopt.empties, b.adopt.done = map[string]int{}, map[string]bool{}
	b.adopt.budget = inheritCap
	if !spec.set() && predecessorID(b.self.AgentID) != "" {
		b.adopt.roleUpto = roleFloor // the own role durable starts after it
	}
	if spec.set() {
		b.noteStart(spec.note("local"))
		b.noteStartLine(spec.line("local"))
		if roleCons != nil {
			b.noteStart(spec.note("local role"))
			if headLine != "" {
				b.noteStartLine(headLine)
			} else {
				b.noteStartLine(spec.line("local role"))
			}
		}
	} else {
		b.noteResumed("local", floor, cons, localWhy, floorSource{})
		if roleCons != nil {
			b.noteResumed("local role", roleFloor, roleCons, roleWhy, floorSource{})
		}
	}
	b.loginExpiry = startLoginExpiry(gcfg, log.Printf)
	return b, nil
}

// seedExpiry sets the local expiry position from the durables just made. A
// predecessor's floor outlives a restart where the new durable's delivered
// sequence does not, since the server moves it up to the stream's first, so
// mail that aged out in between shows against the floor. A role seat takes the
// lower floor. A DIRECTOR_START floor is passed as 0 by the caller.
func (b *Bus) seedExpiry(floor, roleFloor uint64) {
	var infos []*jetstream.ConsumerInfo
	for _, c := range b.localConsumers() {
		if info := c.CachedInfo(); info != nil {
			infos = append(infos, info)
		}
	}
	if len(infos) == 0 {
		return
	}
	pos := lowestDelivered(infos)
	// The lower of whichever floors exist.
	for _, f := range []uint64{floor, roleFloor} {
		if f > 0 {
			pos = min(pos, f)
		}
	}
	b.expiry.seed(pos)
}

// selfSubjects is what this session's durable reads: its own inbox, and its
// role inbox when it holds a role.
func (b *Bus) selfSubjects() []string {
	subs := []string{b.inboxSubject(b.self.Workspace, b.self.Team, b.self.AgentID)}
	if b.self.Role != "" {
		subs = append(subs, b.roleSubject(b.self.Workspace, b.self.Team, b.self.Role))
	}
	return subs
}

// noteResumed records where a new durable started and how much was waiting,
// for the next wait_for_message result.
func (b *Bus) noteResumed(tier string, floor uint64, cons jetstream.Consumer, why string, from floorSource) {
	var waiting uint64
	if info := cons.CachedInfo(); info != nil {
		waiting = info.NumPending
	}
	msg := resumeNote(tier, floor, waiting, why, from)
	b.resumedMu.Lock()
	b.resumed = append(b.resumed, msg)
	b.resumedMu.Unlock()
	b.noteStartLine(resumeLine(tier, floor, waiting, why, from))
}

// noteStartLine records the one-line start form of a tier, for inbox_summary and
// the startup log.
func (b *Bus) noteStartLine(line string) {
	if line == "" {
		return
	}
	b.resumedMu.Lock()
	b.startLines = append(b.startLines, line)
	b.resumedMu.Unlock()
	log.Printf("director-mcp: %s", line)
}

// startLinesCopy returns the start lines noted so far.
func (b *Bus) startLinesCopy() []string {
	b.resumedMu.Lock()
	defer b.resumedMu.Unlock()
	return append([]string(nil), b.startLines...)
}

// noteStart adds a start note that DIRECTOR_START chose.
func (b *Bus) noteStart(msg string) {
	b.resumedMu.Lock()
	b.resumed = append(b.resumed, msg)
	b.resumedMu.Unlock()
}

// noteFreshHead records that a seat with no earlier durable started at the
// stream head, and how many earlier messages it did not receive.
func (b *Bus) noteFreshHead(tier, stream string, skipped, first, head uint64, known bool) {
	msg := freshHeadNote(tier, stream, skipped, first, head, known)
	b.resumedMu.Lock()
	b.resumed = append(b.resumed, msg)
	b.resumedMu.Unlock()
	b.noteStartLine(fmt.Sprintf("%s start: head (no earlier durable for this seat; %s)", tier, skippedPhrase(skipped, known)))
}

// noteProbeGap adds to the start note of a seat that started at the head only
// because the lookup for its earlier durables errored: the gap is a possible
// missed message, so the note names the error and the count.
func (b *Bus) noteProbeGap(tier, stream string, perr error, skipped uint64, known bool) {
	msg := fmt.Sprintf("%s inbox started at the stream head because looking for this seat's earlier durables failed (%v), so mail a predecessor left unread would not reach it: %s on stream %s", tier, perr, skippedPhrase(skipped, known), stream)
	b.resumedMu.Lock()
	b.resumed = append(b.resumed, msg)
	b.resumedMu.Unlock()
	b.noteStartLine(fmt.Sprintf("%s start: head (looking for earlier durables failed (%v); %s)", tier, perr, skippedPhrase(skipped, known)))
}

// freshHeadNote is the start note for a durable created at the head. It names
// the hub stream and the sequence range the skipped mail sits in, which the
// operator's stream tools can read; audit_lookup cannot, since it reads this
// cluster's own audit stream. A count that could not be read says UNKNOWN,
// never 0.
func freshHeadNote(tier, stream string, skipped, first, head uint64, known bool) string {
	if !known {
		return fmt.Sprintf("%s inbox has no earlier durable for this seat, so it starts at the stream head: an UNKNOWN number of earlier messages on stream %s were not delivered (the credential cannot read the stream's state); read them from that stream with the operator's stream tools", tier, stream)
	}
	if head == 0 || head < first {
		return fmt.Sprintf("%s inbox has no earlier durable for this seat, so it starts at the stream head: stream %s held no earlier messages", tier, stream)
	}
	return fmt.Sprintf("%s inbox has no earlier durable for this seat, so it starts at the stream head: %d earlier message(s) on stream %s (sequences %d to %d) were not delivered; read them from that stream with the operator's stream tools", tier, skipped, stream, first, head)
}

// resumeNote is the start note for one tier: where its new durable began and
// what waits. why, when set, is the reason the seat's earlier position could
// not be read. from, when set, names where the floor came from, so a successor
// can tell mail its predecessor left unacked from its own.
func resumeNote(tier string, floor, waiting uint64, why string, from floorSource) string {
	if floor > 0 {
		who := "the seat's last ack"
		switch {
		case from.pred != "":
			who = "the last ack of its predecessor " + from.pred
		case from.own:
			who = "the last ack of this seat's own earlier durable"
		}
		return fmt.Sprintf("%s inbox resumed after stream sequence %d, %s, so mail already read is not replayed; %d message(s) waiting", tier, floor, who, waiting)
	}
	if why != "" {
		return withReplayCaution(fmt.Sprintf("%s inbox could not read the seat's earlier position (%s), so it reads everything the stream still holds, a replay and never a loss; %d message(s) waiting", tier, why, waiting))
	}
	return fmt.Sprintf("%s inbox has no earlier durable for this seat, so it reads everything the stream still holds; %d message(s) waiting", tier, waiting)
}

// resumeLine is the one-line start form of a resume: after the floor it resumed
// from, or all with the reason and the count waiting.
func resumeLine(tier string, floor, waiting uint64, why string, from floorSource) string {
	if floor > 0 {
		who := "the seat's last ack"
		switch {
		case from.pred != "":
			who = "the last ack of its predecessor " + from.pred
		case from.own:
			who = "the last ack of this seat's own earlier durable"
		}
		return fmt.Sprintf("%s start: after %d (%s; %d waiting)", tier, floor, who, waiting)
	}
	if why != "" {
		return fmt.Sprintf("%s start: all (%s; %d waiting)", tier, why, waiting)
	}
	return fmt.Sprintf("%s start: all (no earlier durable for this seat; %d waiting)", tier, waiting)
}

// replayCaution is the one line a start note carries when the start is not
// after an acked floor, so the seat may read again mail that an earlier
// instance already acted on (aae-orc-n4ghh).
const replayCaution = "mail from before this seat's start may already have been acted on by an earlier instance; check the ask ledger or the handoff before acting on one"

// withReplayCaution adds the replay line to a start note.
func withReplayCaution(note string) string { return note + "; " + replayCaution }

// takeResumed returns the pending resume notes once, then clears them. The
// replay line is said once, on the first note that carries it, so a seat whose
// tiers all replay is not told three times.
func (b *Bus) takeResumed() []string {
	b.resumedMu.Lock()
	defer b.resumedMu.Unlock()
	r := b.resumed
	b.resumed = nil
	seen := false
	for i, n := range r {
		if !strings.HasSuffix(n, "; "+replayCaution) {
			continue
		}
		if seen {
			r[i] = strings.TrimSuffix(n, "; "+replayCaution)
		}
		seen = true
	}
	return r
}

// seatAckFloor returns the highest ack floor among the seat's departed
// durables on a stream: those named with the seat's prefix AND filtered on
// exactly the seat's own subjects (its inbox, plus its role inbox when it holds
// a role), whose instance (the name after the prefix) has no live
// presence row. The subject check is what keeps "operator" from reading
// "operator-2"'s position; the name prefix alone would not. On the global tier
// every supervisor of a cluster filters on the same subject, and agent ids may
// contain '_', so the prefix mcp_global_sup_ also names sup_T1's durables. An
// instance is a ULID, which never contains '_', so a remainder that does
// belongs to another seat and is skipped. Skipping live
// instances keeps a joining session from starting after mail only its live
// sibling read. A crashed session's presence row lingers up to the bucket's
// 90s TTL, so a reconnect inside that window finds no departed floor and reads
// the whole inbox: a replay, never a loss. Zero means no departed durable, or
// none that acked anything. Best effort: an error means the caller falls back
// to delivering everything.
func seatAckFloor(ctx context.Context, js jetstream.JetStream, stream, prefix string, filters []string, live func(instance string) bool) (uint64, error) {
	st, err := js.Stream(ctx, stream)
	if err != nil {
		return 0, err
	}
	var floor uint64
	lister := st.ListConsumers(ctx)
	for info := range lister.Info() {
		if !strings.HasPrefix(info.Name, prefix) || !sameSubjects(filterSubjects(info.Config), filters) {
			continue
		}
		instance := strings.TrimPrefix(info.Name, prefix)
		if strings.Contains(instance, "_") {
			continue
		}
		if live != nil && live(instance) {
			continue
		}
		if info.AckFloor.Stream > floor {
			floor = info.AckFloor.Stream
		}
	}
	return floor, lister.Err()
}

// filterSubjects is the subject set a consumer reads, from either form of
// its filter.
func filterSubjects(cfg jetstream.ConsumerConfig) []string {
	if len(cfg.FilterSubjects) > 0 {
		return cfg.FilterSubjects
	}
	if cfg.FilterSubject != "" {
		return []string{cfg.FilterSubject}
	}
	return nil
}

// sameSubjects reports whether two subject sets are equal, in any order. A
// durable whose set differs (the seat took or dropped a role) sets no floor:
// its position says nothing about the subjects it did not read, so the new
// durable reads from the start, a replay rather than a skip.
func sameSubjects(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	seen := make(map[string]int, len(a))
	for _, s := range a {
		seen[s]++
	}
	for _, s := range b {
		if seen[s] == 0 {
			return false
		}
		seen[s]--
	}
	return true
}

// takeTurn returns which tier this call reads first, and flips it for the next.
func (b *Bus) takeTurn() (globalFirst bool) {
	b.turnMu.Lock()
	defer b.turnMu.Unlock()
	globalFirst = b.globalFirst
	b.globalFirst = !b.globalFirst
	return globalFirst
}

// validToken enforces the closed identity character class, [A-Za-z0-9_-], on
// every string that becomes a NATS subject token or a presence key segment.
// It validates and rejects; it never rewrites (director#3, R-76).
//
// The class is exactly what is safe as ONE subject token: no "." (the token
// separator), no "*" or ">" (wildcards), no whitespace. The prior sanitize()
// rewrote those characters to "_", but only in the durable consumer name and
// the presence key, not in the three subject builders below. That split let
// an id of "*" build the filter subject agent.<ws>.<team>.*.inbox and read
// every inbox on the team, and let "ops.planner" and "ops_planner" share one
// presence row while routing to two inboxes. A token that is legal everywhere
// or rejected before any subject is built removes the split.
func validToken(kind, s string) error {
	if s == "" {
		return fmt.Errorf("%s is empty; an identity is assigned at spawn, never blank (director#3, R-78)", kind)
	}
	for _, r := range s {
		ok := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') ||
			(r >= '0' && r <= '9') || r == '_' || r == '-'
		if !ok {
			return fmt.Errorf("%s %q contains %q; the identity class is [A-Za-z0-9_-] and a value is rejected, not rewritten, because a dot, star or right angle bracket would build a subject that is not yours (director#3, R-76)", kind, s, string(r))
		}
	}
	return nil
}

// validateIdentity checks the launcher-assigned identity levers before any
// subject is built, so a malformed id fails loud at spawn (R-78) instead of
// reaching the bus.
func validateIdentity(self Sender) error {
	if err := validToken("DIRECTOR_WORKSPACE", self.Workspace); err != nil {
		return err
	}
	if err := validToken("DIRECTOR_TEAM", self.Team); err != nil {
		return err
	}
	// DIRECTOR_ROLE is optional: a session without one holds no role and
	// reads no role inbox. When set it becomes a subject token, so it is held
	// to the same class.
	if self.Role != "" {
		if err := validToken("DIRECTOR_ROLE", self.Role); err != nil {
			return err
		}
	}
	return validToken("DIRECTOR_AGENT_ID", self.AgentID)
}

// The subject builders take the workspace explicitly rather than reading
// b.self.Workspace, because a directed subject names the RECIPIENT's workspace,
// not the sender's (R-92). For the self-subscribe in connect() that workspace
// is b.self.Workspace; for a send it is the recipient's, resolved from the
// roster (or supplied verbatim by the tools' optional workspace argument).
func (b *Bus) inboxSubject(workspace, team, id string) string {
	return fmt.Sprintf("agent.%s.%s.%s.inbox", workspace, team, id)
}

func (b *Bus) roleSubject(workspace, team, role string) string {
	return fmt.Sprintf("agent.%s.%s.role.%s.inbox", workspace, team, role)
}

func (b *Bus) broadcastSubject(workspace, team string) string {
	if team == "" {
		return fmt.Sprintf("agent.%s.broadcast", workspace)
	}
	return fmt.Sprintf("agent.%s.%s.broadcast", workspace, team)
}

// resolveSubject turns a director address into a NATS subject. A directed
// subject (agent://, role://) is built from the RECIPIENT's workspace, not the
// sender's (R-92): the address carries only {team}/{id} or {team}/{role}, so
// the workspace is resolved from the recipient's live presence, or supplied
// verbatim by wsHint (the tools' optional workspace argument, for a cold
// mailbox with no live presence). A recipient no live session would consume,
// or one live in more than one workspace, is refused here before publish
// rather than sent to a subject nobody filters (R-09). wsHint is ignored for
// broadcast, whose address already carries the workspace. It also returns the
// workspace the subject was built from, so a caller reads the same one the
// send used and never resolves it a second time (director#725).
func (b *Bus) resolveSubjectWS(ctx context.Context, addr, wsHint string) (subject, workspace string, durable bool, err error) {
	switch {
	case strings.HasPrefix(addr, "agent://"):
		rest := strings.TrimPrefix(addr, "agent://")
		team, id, ok := strings.Cut(rest, "/")
		if !ok {
			return "", "", false, errors.New("agent address must be agent://{team}/{id}")
		}
		// The send target is validated too (director#3): a "." or "*" in a
		// target id would add subject tokens or a wildcard, so it is refused
		// here rather than published to a subject the sender did not name. This
		// runs before any workspace resolution, so a wildcard target is refused
		// whether or not the roster has a match.
		if err := validToken("agent team", team); err != nil {
			return "", "", false, err
		}
		if err := validToken("agent id", id); err != nil {
			return "", "", false, err
		}
		ws, err := b.subjectWorkspace(ctx, wsHint, "presence."+team+"."+id+".", addr)
		if err != nil {
			return "", "", false, err
		}
		return b.inboxSubject(ws, team, id), ws, true, nil
	case strings.HasPrefix(addr, "role://"):
		rest := strings.TrimPrefix(addr, "role://")
		team, role, ok := strings.Cut(rest, "/")
		if !ok {
			return "", "", false, errors.New("role address must be role://{team}/{role}")
		}
		if err := validToken("role team", team); err != nil {
			return "", "", false, err
		}
		if err := validToken("role", role); err != nil {
			return "", "", false, err
		}
		// A role has no id in the presence key, so the workspace is resolved
		// over the team's live members that hold the role (the presence
		// record's role field): they share one workspace, or the send is
		// ambiguous and refused. No live holder is refused like an agent with
		// no live presence. An explicit workspace addresses the role's mailbox
		// verbatim, as it does a cold agent mailbox.
		ws := wsHint
		if ws == "" {
			resolved, err := b.resolveRoleWorkspace(ctx, team, role, addr)
			if err != nil {
				return "", "", false, err
			}
			ws = resolved
		}
		if err := validToken("recipient workspace", ws); err != nil {
			return "", "", false, err
		}
		return b.roleSubject(ws, team, role), ws, true, nil
	case strings.HasPrefix(addr, "broadcast://"):
		rest := strings.TrimPrefix(addr, "broadcast://")
		ws, team, _ := strings.Cut(rest, "/") // broadcast://{ws}[/{team}]
		// The broadcast workspace comes from the address, not b.self.Workspace,
		// so a sender in one workspace can broadcast into another; the old
		// builder ignored the address's workspace, the same defect class R-92
		// fixes for directed sends.
		if err := validToken("broadcast workspace", ws); err != nil {
			return "", "", false, err
		}
		if team != "" {
			if err := validToken("broadcast team", team); err != nil {
				return "", "", false, err
			}
		}
		return b.broadcastSubject(ws, team), ws, false, nil
	}
	return "", "", false, errors.New("unroutable address: " + addr)
}

// resolveSubject is resolveSubjectWS without the workspace.
func (b *Bus) resolveSubject(ctx context.Context, addr, wsHint string) (subject string, durable bool, err error) {
	subject, _, durable, err = b.resolveSubjectWS(ctx, addr, wsHint)
	return subject, durable, err
}

// subjectWorkspace picks the workspace a directed subject is built from. An
// explicit hint (the tools' optional workspace argument) wins and is used
// verbatim, so a cold mailbox with no live presence can still be addressed;
// with no hint the workspace is resolved from the recipient's live presence
// (R-92). The chosen workspace is validated as a subject token either way, so
// neither an untrusted hint nor a roster record with a malformed workspace can
// build a stray subject.
func (b *Bus) subjectWorkspace(ctx context.Context, hint, prefix, addr string) (string, error) {
	ws := hint
	if ws == "" {
		resolved, err := b.resolveRecipientWorkspace(ctx, prefix, addr)
		if err != nil {
			return "", err
		}
		ws = resolved
	}
	if err := validToken("workspace", ws); err != nil {
		return "", err
	}
	return ws, nil
}

// resolveRecipientWorkspace reads the presence keys under prefix and returns
// the single workspace the recipient is live in. This is the R-92 fix: the
// recipient's own presence record names its inbox workspace, so a
// cross-workspace send lands where a consumer actually filters, instead of on
// a subject built from the sender's workspace that nobody reads.
func (b *Bus) resolveRecipientWorkspace(ctx context.Context, prefix, addr string) (string, error) {
	keys, err := b.kv.Keys(ctx)
	if err != nil {
		if errors.Is(err, jetstream.ErrNoKeysFound) {
			// An empty bucket is a real reading, not a failed one.
			return pickWorkspace(addr, prefix, presenceScan{})
		}
		return "", err
	}
	return pickWorkspace(addr, prefix, b.scanPresence(ctx, keys, prefix))
}

// resolveRoleWorkspace is resolveRecipientWorkspace for a role: it reads the
// team's presence rows and keeps those whose role field names the role.
func (b *Bus) resolveRoleWorkspace(ctx context.Context, team, role, addr string) (string, error) {
	prefix := "presence." + team + "."
	keys, err := b.kv.Keys(ctx)
	if err != nil && !errors.Is(err, jetstream.ErrNoKeysFound) {
		return "", err
	}
	s := presenceScan{Keys: len(keys)}
	holders := 0
	for _, k := range keys {
		if !strings.HasPrefix(k, prefix) {
			continue
		}
		s.TeamMatched++
		entry, err := b.kv.Get(ctx, k)
		if err != nil {
			s.Unreadable++
			continue
		}
		var rec map[string]any
		if json.Unmarshal(entry.Value(), &rec) != nil {
			s.Unreadable++
			continue
		}
		if r, _ := rec["role"].(string); r != role {
			continue
		}
		holders++
		s.Matched++
		ws, _ := rec["workspace"].(string)
		if ws == "" {
			s.Incomplete++
			continue
		}
		s.Workspaces = append(s.Workspaces, ws)
	}
	if holders == 0 && s.TeamMatched > 0 && s.Unreadable == 0 {
		return "", fmt.Errorf("the team is live (%d key(s) under %q) but no live session holds role %q for %s; a role is held by a session started with DIRECTOR_ROLE. No session would consume this send, so it is refused rather than sent to a subject nobody filters (R-92)", s.TeamMatched, prefix, role, addr)
	}
	if holders == 0 && s.Unreadable > 0 {
		return "", fmt.Errorf("no readable presence record under %q holds role %q for %s, and %d record(s) could not be read, so whether a holder is live was NOT established; this is not a report that none is. Refused rather than sent to a subject nobody filters (R-92)", prefix, role, addr, s.Unreadable)
	}
	return pickWorkspace(addr, prefix, s)
}

// presenceScan is what one pass over the presence bucket actually established.
//
// The counts are the whole point. The resolver used to keep only the
// workspaces it recovered, and a row it could not read left no trace at all:
// a failed Get, an unparseable value and a record with no workspace field all
// became the same empty slice, and the refusal then announced that the
// recipient had no live presence. That is a claim the resolver was in no
// position to make. It had not established absence; it had established that
// it read nothing usable, which under a dropped leaf, an expiring credential
// or a partial hub outage are very different things.
//
// So the unreadable state gets a representation and arrives by default
// (finding-188): Unreadable and Incomplete are zero only when nothing was
// skipped, and every caller that reports absence has to look past them first.
type presenceScan struct {
	// Keys is every key in the bucket, before any prefix filter.
	Keys int
	// TeamMatched is the keys under presence.<team>., derived from the
	// prefix already in hand. It separates a wrong team from a wrong id.
	TeamMatched int
	// Matched is the keys under the recipient's full prefix.
	Matched int
	// Unreadable is matched keys whose value could not be fetched or parsed.
	Unreadable int
	// Incomplete is matched keys that parsed but carried no workspace.
	Incomplete int
	// Workspaces is what was actually recovered, one per usable record.
	Workspaces []string
}

// scanPresence reads the matched rows once and records what it could not use
// alongside what it could. It performs no read the old code did not perform.
func (b *Bus) scanPresence(ctx context.Context, keys []string, prefix string) presenceScan {
	team := teamScope(prefix)
	s := presenceScan{Keys: len(keys)}
	for _, k := range keys {
		if strings.HasPrefix(k, team) {
			s.TeamMatched++
		}
		if !strings.HasPrefix(k, prefix) {
			continue
		}
		s.Matched++
		entry, err := b.kv.Get(ctx, k)
		if err != nil {
			s.Unreadable++
			continue
		}
		var rec map[string]any
		if json.Unmarshal(entry.Value(), &rec) != nil {
			s.Unreadable++
			continue
		}
		ws, _ := rec["workspace"].(string)
		if ws == "" {
			s.Incomplete++
			continue
		}
		s.Workspaces = append(s.Workspaces, ws)
	}
	return s
}

// broadcastTarget is one seat a broadcast reaches: its team and id, which with
// the broadcast's workspace name its durable inbox.
type broadcastTarget struct {
	Team, ID string
}

// broadcastRecipients resolves a broadcast's scope from live presence: every
// seat whose record names workspace ws (and team, when team is set), except
// the sender, deduped by team and id so a seat with two live sessions gets one
// send (each session's own durable still copies it, R-50). The scan keeps
// scanPresence's accounting, so a zero can say whether rows were there and
// unreadable rather than claim absence it did not establish (finding-188).
func (b *Bus) broadcastRecipients(ctx context.Context, ws, team string) ([]broadcastTarget, presenceScan, error) {
	prefix := "presence."
	if team != "" {
		prefix = "presence." + team + "."
	}
	keys, err := b.kv.Keys(ctx)
	if err != nil && !errors.Is(err, jetstream.ErrNoKeysFound) {
		return nil, presenceScan{}, err
	}
	s := presenceScan{Keys: len(keys)}
	seen := map[broadcastTarget]bool{}
	var out []broadcastTarget
	for _, k := range keys {
		if !strings.HasPrefix(k, prefix) {
			continue
		}
		s.TeamMatched++
		entry, err := b.kv.Get(ctx, k)
		if err != nil {
			s.Unreadable++
			continue
		}
		var rec map[string]any
		if json.Unmarshal(entry.Value(), &rec) != nil {
			s.Unreadable++
			continue
		}
		rws, _ := rec["workspace"].(string)
		rteam, _ := rec["team"].(string)
		id, _ := rec["agent_id"].(string)
		if rws == "" || rteam == "" || id == "" {
			s.Incomplete++
			continue
		}
		if rws != ws {
			continue
		}
		s.Matched++
		s.Workspaces = append(s.Workspaces, rws)
		if rteam == b.self.Team && id == b.self.AgentID {
			continue
		}
		if validToken("agent team", rteam) != nil || validToken("agent id", id) != nil {
			s.Incomplete++
			continue
		}
		t := broadcastTarget{Team: rteam, ID: id}
		if !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Team != out[j].Team {
			return out[i].Team < out[j].Team
		}
		return out[i].ID < out[j].ID
	})
	return out, s, nil
}

// teamScope narrows a presence prefix to its team segment, presence.<team>.
// A presence key is presence.<team>.<id>.<instance>, so an agent address
// yields presence.<team>.<id>. and a role address yields presence.<team>.
// already. Derived from the prefix in hand; it reads nothing.
func teamScope(prefix string) string {
	parts := strings.SplitAfter(prefix, ".")
	if len(parts) < 3 {
		return prefix
	}
	return parts[0] + parts[1]
}

// pickWorkspace collapses the workspaces of a recipient's live presence records
// to the one that names its subject. Zero is a refusal (no live consumer), two
// or more is a refusal (ambiguous, and it lists them), both loud before publish
// (R-09); exactly one resolves. Split from the KV read so it is unit-testable
// without a broker.
//
// The refusal at zero is correct and stays. What changed is that it now says
// only what the scan established, and the four zero cases no longer share one
// sentence: an empty bucket, a team nothing matches, a team that is live
// without this seat, and rows that were there and could not be read are four
// different things to be told at 3am.
func pickWorkspace(addr, prefix string, scan presenceScan) (string, error) {
	seen := map[string]bool{}
	for _, ws := range scan.Workspaces {
		seen[ws] = true
	}
	switch len(seen) {
	case 1:
		for ws := range seen {
			return ws, nil
		}
	case 0:
		return "", noPresenceErr(addr, prefix, scan)
	}
	list := make([]string, 0, len(seen))
	for ws := range seen {
		list = append(list, ws)
	}
	sort.Strings(list)
	return "", fmt.Errorf("recipient %s is live in more than one workspace (%s); pass an explicit workspace to disambiguate rather than guess (R-92)", addr, strings.Join(list, ", "))
}

// noPresenceErr states the refusal and nothing beyond what the scan
// established. Every branch refuses; they differ only in what they claim.
func noPresenceErr(addr, prefix string, scan presenceScan) error {
	// The established cases keep the original claim, because in each of them
	// it is true and was shown. The unreadable case does not get it: "no
	// session would consume this send" is precisely what was not established.
	const refused = "no session would consume this send, so it is refused rather than sent to a subject nobody filters (R-92)"
	const refusedUnestablished = "refused rather than sent to a subject nobody filters (R-92)"
	switch {
	case scan.Keys == 0:
		return fmt.Errorf("no presence record exists at all: the presence bucket is empty, so no session of any kind has registered. %s for %s", refused, addr)
	case scan.TeamMatched == 0:
		return fmt.Errorf("nothing is registered under %q for %s, though %d other presence key(s) exist; the team name is likely wrong. %s", teamScope(prefix), addr, scan.Keys, refused)
	case scan.Matched == 0:
		return fmt.Errorf("the team is live (%d key(s) under %q) but nothing matches %q for %s; the recipient id is wrong, or that seat is down. %s", scan.TeamMatched, teamScope(prefix), prefix, addr, refused)
	case scan.Unreadable > 0 || scan.Incomplete > 0:
		// The finding-188 case. This is NOT a statement that the recipient is
		// absent: rows were there and could not be used, which is what a
		// dropped leaf or an expiring credential looks like from here.
		return fmt.Errorf("%d presence record(s) match %q for %s but none could be used (%d unreadable, %d missing a workspace), so whether %s is live was NOT established; this is not a report that it is absent. %s",
			scan.Matched, prefix, addr, scan.Unreadable, scan.Incomplete, addr, refusedUnestablished)
	default:
		return fmt.Errorf("no live presence for %s; %s", addr, refused)
	}
}

// sendResult is what a send is able to say about itself: which tier carried
// it, and, when the transport gave one, the stream and sequence the message
// was stored under. It remains "accepted for delivery" and nothing more
// (R-08); a stream sequence is the transport's word that the bytes are
// stored, not the recipient's word that they were read.
type sendResult struct {
	Tier string
	// Workspace is the workspace the subject was built from (empty at the
	// global tier). The recipient's cue is read from that workspace's row.
	Workspace string
	Stream    string
	Sequence  uint64
	// NoConsumer is set on a cold send (cold: true) whose subject no durable
	// consumer on AGENT_INBOX filters: the bytes are stored, and nobody reads
	// them until a seat's durable comes to filter that subject.
	NoConsumer bool
	// CheckFailed is set on a cold send whose consumer list could not be read:
	// whether a consumer filters the subject was not established, so the result
	// must not say that none does.
	CheckFailed string
	// Audit is empty when the audit copy was recorded, and reads "not recorded:
	// <error>" when it was not, after one retry. The send is accepted either way:
	// the inbox has it, and a failed send is retried by the caller, so the
	// recipient would get it twice (#248).
	Audit string
}

// hintedVerdict decides a hinted send from what the consumer lookup returned. A
// refusal is returned as an error; otherwise noConsumer says a cold send went
// to an unfiltered subject, and notChecked carries the lookup error of a cold
// send whose answer was not established.
func hintedVerdict(subject, addr string, filtered bool, ferr error, cold bool) (refusal error, noConsumer bool, notChecked string) {
	switch {
	case ferr != nil && !cold:
		return atStage("resolve", fmt.Errorf("whether a consumer filters %s was NOT established (%v), so %s is refused rather than sent to a subject nobody may read; send with cold: true to publish it anyway", subject, ferr, addr)), false, ""
	case ferr != nil:
		return nil, false, ferr.Error()
	case !filtered && !cold:
		return atStage("resolve", fmt.Errorf("no consumer filters %s, so %s is refused rather than sent to a subject nobody reads; check the workspace, team and id, or send with cold: true to hold it for a seat that has not started", subject, addr)), false, ""
	case !filtered:
		return nil, true, ""
	}
	return nil, false, ""
}

// coldSendKey marks a send with cold: true, which publishes a hinted send to a
// subject no consumer filters yet (mail for a seat that has not started).
type coldSendKey struct{}

// inboxConsumerConfigs lists the consumers on AGENT_INBOX. Bus.inboxConsumers,
// when set, replaces it so a test can inject a list error.
func (b *Bus) inboxConsumerConfigs(ctx context.Context) ([]jetstream.ConsumerConfig, error) {
	if b.inboxConsumers != nil {
		return b.inboxConsumers(ctx)
	}
	st, err := b.js.Stream(ctx, "AGENT_INBOX")
	if err != nil {
		return nil, err
	}
	var cfgs []jetstream.ConsumerConfig
	lister := st.ListConsumers(ctx)
	for info := range lister.Info() {
		cfgs = append(cfgs, info.Config)
	}
	if err := lister.Err(); err != nil {
		return nil, err
	}
	return cfgs, nil
}

// subjectFiltered reports whether a durable consumer on AGENT_INBOX filters
// the subject with that exact filter. An error means the answer was not
// established, which the caller refuses on, as R-92 does for an unreadable
// presence scan.
func (b *Bus) subjectFiltered(ctx context.Context, subject string) (bool, error) {
	cfgs, err := b.inboxConsumerConfigs(ctx)
	if err != nil {
		return false, err
	}
	for _, cfg := range cfgs {
		if readsSubject(cfg, subject) {
			return true, nil
		}
	}
	return false, nil
}

// publish sends the envelope to its recipient subject and mirrors it to the
// audit stream. Dedupe rides on Nats-Msg-Id = message_id (R-13, verified at
// transport in sub-probe 2). Returns "accepted for delivery" semantics only:
// this is a send acknowledgement, never a delivery or read one (R-08). wsHint
// is the tools' optional workspace argument, passed through to resolveSubject
// for a cold mailbox; empty means resolve the recipient's workspace from the
// roster. A resolution refusal (R-92) returns here before any subject is built,
// so nothing lands on the inbox and the mirror below does not run; the caller
// records the refusal on the audit stream instead (auditRefusal, LR-6). Each
// refusal is tagged with its stage (atStage) for that record.
//
// A global:// address routes to the hub instead (R-86). The workspace hint has
// no meaning there: a global subject carries no workspace token, so the
// address alone determines it and R-92 reduces to the liveness half.
func (b *Bus) publish(ctx context.Context, e *Envelope, wsHint string) (*sendResult, error) {
	res, err := b.publishSend(ctx, e, wsHint)
	if err == nil {
		b.noteSent(e)
	}
	return res, err
}

// noteSent tells the receiver classifier about an accepted send, so the first
// reply to an ask is act. With the class-aware cue off the drain's own classifier takes it.
func (b *Bus) noteSent(e *Envelope) {
	b.classifier().noteSent(e.MessageID, e.Performative)
}

func (b *Bus) publishSend(ctx context.Context, e *Envelope, wsHint string) (*sendResult, error) {
	body, err := json.Marshal(e)
	if err != nil {
		return nil, atStage("validate", err)
	}
	if len(body) > maxEnvelopeBytes {
		return nil, atStage("size", fmt.Errorf("envelope %d bytes exceeds 64 KiB; use content.refs pointers", len(body)))
	}
	if isGlobalAddress(e.Recipient.Address) {
		return b.publishGlobal(ctx, e, body)
	}
	subject, ws, durable, err := b.resolveSubjectWS(ctx, e.Recipient.Address, wsHint)
	if err != nil {
		return nil, atStage("resolve", err)
	}
	res := &sendResult{Tier: "local", Workspace: ws}
	// A hinted agent:// or role:// send skips the roster, so nothing has shown
	// that anyone reads its subject. Refuse it unless a durable consumer filters
	// the subject with that exact filter, or the sender said cold: true (mail for a seat that has not
	// started). A refusal here is audited like any other resolve-stage one.
	if wsHint != "" && durable && !strings.HasPrefix(e.Recipient.Address, "broadcast://") {
		filtered, ferr := b.subjectFiltered(ctx, subject)
		cold, _ := ctx.Value(coldSendKey{}).(bool)
		refusal, noConsumer, notChecked := hintedVerdict(subject, e.Recipient.Address, filtered, ferr, cold)
		if refusal != nil {
			return nil, refusal
		}
		res.NoConsumer, res.CheckFailed = noConsumer, notChecked
	}
	msg := &nats.Msg{Subject: subject, Data: body, Header: nats.Header{}}
	msg.Header.Set(jetstream.MsgIDHeader, e.MessageID)
	if durable {
		start := time.Now()
		ack, err := b.js.PublishMsg(ctx, msg)
		if err != nil {
			err = b.violations.explain(subject, start, err)
			return nil, atStage("publish", fmt.Errorf("publish to %s: %w", subject, err))
		}
		res.Stream, res.Sequence = ack.Stream, ack.Sequence
	} else {
		// broadcast is core NATS, no durable queue (section 2.5)
		if err := b.nc.PublishMsg(msg); err != nil {
			return nil, atStage("publish", err)
		}
	}
	res.Audit = b.auditMirrorStored(ctx, e, body, res.Stream, subject, res.Sequence)
	return res, nil
}

// publishGlobal carries one envelope over the hub. The audit mirror stays on
// the LOCAL audit stream: the sending session's own record of what it sent is
// a local concern, and the hub carries the director channel only (brief 8
// section 2).
func (b *Bus) publishGlobal(ctx context.Context, e *Envelope, body []byte) (*sendResult, error) {
	res, err := b.publishGlobalOnce(ctx, e, body)
	if err != nil {
		err = b.namedRefusal(e, err)
		if held := b.holdRefused(ctx, e, err); held != nil {
			return nil, held
		}
	}
	return res, err
}

// publishGlobalOnce is the global send without the hold: the path a release
// takes, so a release meets the same presence checks and audit mirror as a send.
func (b *Bus) publishGlobalOnce(ctx context.Context, e *Envelope, body []byte) (*sendResult, error) {
	g, err := b.globalReady(ctx)
	if err != nil {
		return nil, atStage("global", err)
	}
	ack, err := g.publish(ctx, e, body)
	if err != nil {
		return nil, atStage("global", err)
	}
	// The hub's own word on where the bytes went: the stream and sequence come
	// from its publish ack, the subject from the address the send used.
	// The address parsed in g.publish above, so the error cannot be set here.
	cluster, role, _ := parseGlobalAddress(e.Recipient.Address)
	audit := b.auditMirrorStored(ctx, e, body, ack.Stream, globalSubject(cluster, role), ack.Sequence)
	return &sendResult{Tier: "global", Stream: ack.Stream, Sequence: ack.Sequence, Audit: audit}, nil
}

// auditMirror puts a copy on the append-only local stream (section 2.3). A
// missing audit stream must not fail a send that the recipient's inbox already
// accepted, so the outcome is returned for the caller to report, never raised:
// "" when recorded, "not recorded: <error>" when the retry failed too.
func (b *Bus) auditMirror(ctx context.Context, e *Envelope, body []byte) string {
	return b.auditMirrorStored(ctx, e, body, "", "", 0)
}

// auditMirrorStored is auditMirror for a send a stream stored, local or hub: it
// adds where, as Director-Inbox-Stream, Director-Inbox-Subject and
// Director-Inbox-Seq, so the ask reader can later tell a sender whether the
// message was read or expired unread (aae-orc-t77rr). Subject empty or seq
// zero leaves all three headers off: Director-Inbox-Stream is written only with
// the subject and sequence, never alone.
//
// A failed publish is tried once more, for at most auditRetryBudget. Both
// attempts carry the same Nats-Msg-Id, so a first attempt that landed and lost
// its ack stores once.
func (b *Bus) auditMirrorStored(ctx context.Context, e *Envelope, body []byte, stream, subject string, seq uint64) string {
	amsg := &nats.Msg{Subject: "agent.audit", Data: body, Header: nats.Header{}}
	amsg.Header.Set(jetstream.MsgIDHeader, e.MessageID)
	if subject != "" && seq > 0 {
		if stream != "" {
			amsg.Header.Set("Director-Inbox-Stream", stream)
		}
		amsg.Header.Set("Director-Inbox-Subject", subject)
		amsg.Header.Set("Director-Inbox-Seq", strconv.FormatUint(seq, 10))
	}
	if _, err := b.js.PublishMsg(ctx, amsg); err == nil {
		return ""
	}
	rctx, cancel := context.WithTimeout(ctx, auditRetryBudget)
	defer cancel()
	if _, err := b.js.PublishMsg(rctx, amsg); err != nil {
		return "not recorded: " + err.Error()
	}
	return ""
}

// auditRetryBudget caps the retry of a failed audit publish. A first attempt
// can already have waited the client's whole publish timeout (a stream that
// exists but does not answer), and a second wait of that length would double
// what a send costs in that state. A missing stream fails in about half a
// second and fits.
const auditRetryBudget = time.Second

// refusalMaxBytes caps the Director-Refusal header. The full text is in the
// tool result; the header is for a reader filtering the audit stream.
const refusalMaxBytes = 1024

// stagedErr is a send refusal tagged with where in the send it happened
// (parse, validate, resolve, size, publish, global), so the audit record can
// say so without parsing the error text. The text itself is unchanged.
type stagedErr struct {
	stage string
	err   error
}

func (s *stagedErr) Error() string { return s.err.Error() }
func (s *stagedErr) Unwrap() error { return s.err }

func atStage(stage string, err error) error {
	var se *stagedErr
	if errors.As(err, &se) {
		return err
	}
	return &stagedErr{stage: stage, err: err}
}

// refusalStage reads the stage off a refusal, or fallback when none was tagged.
func refusalStage(err error, fallback string) string {
	var se *stagedErr
	if errors.As(err, &se) {
		return se.stage
	}
	return fallback
}

// auditRefusal puts a refused send on the local audit stream (LR-6), so a
// refusal leaves a record a supervisor or a compacted sender can read, not
// only a tool result. body is the envelope exactly as built, or, when the
// arguments did not parse into one, a record of the raw arguments and the
// sender. The subject stays agent.audit; readers split refusals by the
// Director-Outcome header. The Nats-Msg-Id carries a -refused suffix so a
// later successful send of the same envelope is not deduplicated against it.
//
// It reports its own outcome as a read of the publish ack, and never changes
// the refusal: the caller returns the refusal either way.
func (b *Bus) auditRefusal(ctx context.Context, msgID, stage string, body []byte, refusal error) string {
	reason := strings.Join(strings.Fields(refusal.Error()), " ")
	if len(reason) > refusalMaxBytes {
		reason = reason[:refusalMaxBytes]
	}
	amsg := &nats.Msg{Subject: "agent.audit", Data: body, Header: nats.Header{}}
	amsg.Header.Set(jetstream.MsgIDHeader, msgID+"-refused")
	amsg.Header.Set("Director-Outcome", "refused")
	amsg.Header.Set("Director-Stage", stage)
	amsg.Header.Set("Director-Refusal", reason)
	ack, err := b.js.PublishMsg(ctx, amsg)
	if err != nil {
		return "not recorded: " + err.Error()
	}
	// The cluster binds the number to one log (audit-lookup.md section 3); a
	// sequence alone names a different record on every cluster.
	if c := sessionCluster(); c != "" {
		return fmt.Sprintf("recorded agent.audit seq %d on cluster %s", ack.Sequence, c)
	}
	return fmt.Sprintf("recorded agent.audit seq %d", ack.Sequence)
}

// refuse returns a send refusal with the audit outcome appended, so the tool
// result carries both. The refusal text leads and is unchanged.
func (b *Bus) refuse(ctx context.Context, msgID, stage string, body []byte, refusal error) error {
	return fmt.Errorf("%w; audit: %s", refusal, b.auditRefusal(ctx, msgID, stage, body, refusal))
}

// refuseEnvelope audits a refusal for an envelope that was built.
func (b *Bus) refuseEnvelope(ctx context.Context, e *Envelope, fallback string, refusal error) error {
	body, err := json.Marshal(e)
	if err != nil {
		return refusal
	}
	return b.refuse(ctx, e.MessageID, refusalStage(refusal, fallback), body, refusal)
}

// refuseArgs audits a refusal that happened before any envelope existed: the
// raw arguments, capped at the envelope limit, beside the sender block.
func (b *Bus) refuseArgs(ctx context.Context, raw json.RawMessage, refusal error) error {
	if len(raw) > maxEnvelopeBytes {
		raw = raw[:maxEnvelopeBytes]
	}
	sender := b.self
	sender.Principal = nil
	body, err := json.Marshal(map[string]any{"sender": sender, "raw_arguments": string(raw)})
	if err != nil {
		return refusal
	}
	return b.refuse(ctx, ulid.Make().String(), "parse", body, refusal)
}

// receive is the long-poll. It pulls the next message for this agent from its
// durable consumer, waiting up to timeout, and acks it. This is the shape the
// probe set out to measure: the agent CALLS to receive, because MCP cannot
// push into the model's context (see PROGRESS.md sub-probe 3).
//
// With the handled mode on it does not ack (handled.go): the message is held
// ack-pending until mark_handled. A redelivery of a message already held, or
// already in the ledger, is not returned, so the poll goes on for the rest of
// its budget.
//
// A cancelled ctx ends the fetch at once. A message fetched after the cancel
// is Nak'd, so it is redelivered rather than lost; one already acked is
// returned, and its caller answers with it.
func (b *Bus) receiveOn(ctx context.Context, role bool, timeout time.Duration) (*Envelope, uint64, error) {
	deadline := time.Now().Add(timeout)
	fctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	rebuilt := false
	for {
		msgs, err := fetchBy(fctx, b.consOf(role), deadline)
		if err = fetchErr(ctx, err); err != nil && ctx.Err() != nil {
			return nil, 0, err
		}
		if err != nil {
			// A durable the broker no longer has is rebuilt once and the fetch
			// retried (director#269).
			if !rebuilt {
				rebuilt = true
				if ok, rerr := b.recoverLocalOn(ctx, role, err); rerr != nil {
					return nil, 0, rerr
				} else if ok {
					continue
				}
			}
			return nil, 0, err
		}
		if msgs == nil {
			return nil, 0, nil // the fetch context's deadline: a clean empty
		}
		skipped := false
		for m := range msgs.Messages() {
			if b.testAfterFetch != nil {
				b.testAfterFetch(ctx)
			}
			if ctx.Err() != nil {
				_ = m.Nak()
				return nil, 0, ctx.Err()
			}
			var e Envelope
			if err := json.Unmarshal(m.Data(), &e); err != nil {
				_ = m.Term() // poison message: do not redeliver a thing we cannot parse
				return nil, 0, fmt.Errorf("undecodable message on inbox: %w", err)
			}
			var seq uint64
			if md, err := m.Metadata(); err == nil {
				seq = md.Sequence.Stream
			}
			if role && (b.handled != nil || ackLaterFrom(ctx) != nil) {
				b.noteRoleDelivered(seq) // acked later by sequence alone
			}
			if b.handled == nil {
				if al := ackLaterFrom(ctx); al != nil {
					// Held, not acked: callTool acks after the reply is written.
					al.hold(m, &e, "local", seq)
					if b.testAfterAck != nil {
						b.testAfterAck(ctx)
					}
					return &e, seq, nil
				}
				_ = m.Ack()
				b.noteAckedOn(role, seq)
				if b.testAfterAck != nil {
					b.testAfterAck(ctx)
				}
				return &e, seq, nil
			}
			deliver, herr := b.handled.settle(ctx, m, "local", &e, seq)
			if herr != nil {
				log.Printf("director-mcp: handled ledger: %v", herr)
			}
			if deliver {
				return &e, seq, nil
			}
			skipped = true
		}
		if ctx.Err() != nil {
			dropCancelledPull(b.nc)
		}
		if err := fetchErr(ctx, msgs.Error()); err != nil {
			if ctx.Err() != nil {
				return nil, 0, err
			}
			if !rebuilt {
				rebuilt = true
				if ok, rerr := b.recoverLocalOn(ctx, role, err); rerr != nil {
					return nil, 0, rerr
				} else if ok {
					continue
				}
			}
			return nil, 0, err
		}
		if !skipped || time.Until(deadline) <= 0 {
			// Timed out with no message. An empty poll on a durable the broker no
			// longer has looks the same, so it asks, at most once per
			// durableCheckEvery.
			if !skipped && !rebuilt {
				rebuilt = true
				if ok, rerr := b.recheckLocalOn(ctx, role); rerr != nil {
					return nil, 0, rerr
				} else if ok && time.Until(deadline) > 0 {
					continue
				}
			}
			return nil, 0, nil // a clean empty, not an error
		}
	}
}

// receive is the long poll over this session's local durables. A seat with no
// role has one, and this is the single fetch above. A role holder has two (own
// subject and role subject), and the poll is cut into slices: each slice fetches
// from the own durable for up to tierPollSlice, then takes a no-wait pull from
// the role durable, and which of the two goes first alternates between calls.
// Role mail therefore waits at most one slice behind an empty own poll. That is
// a stated limit of reading two durables in one call.
func (b *Bus) receive(ctx context.Context, timeout time.Duration) (*Envelope, uint64, error) {
	if b.consOf(true) == nil {
		return b.receiveOn(ctx, false, timeout)
	}
	deadline := time.Now().Add(timeout)
	if b.roleTurn.Add(1)%2 == 0 {
		if e, seq, err := b.receiveOn(ctx, true, 0); e != nil || err != nil {
			return e, seq, err
		}
	}
	for {
		slice := time.Until(deadline)
		if slice > tierPollSlice {
			slice = tierPollSlice
		}
		if slice < 0 {
			slice = 0
		}
		if e, seq, err := b.receiveOn(ctx, false, slice); e != nil || err != nil {
			return e, seq, err
		}
		if e, seq, err := b.receiveOn(ctx, true, 0); e != nil || err != nil {
			return e, seq, err
		}
		if time.Until(deadline) <= 0 {
			return nil, 0, nil
		}
	}
}

// dropCancelledPull shortens the window in which a cancelled pull can still take
// a message: it waits until the local server has seen the pull's unsubscribe,
// which the client only buffers (aae-orc-72nq4). It does not close the window.
// On either tier, a message the server hands to the pull before it processes the
// unsubscribe is dropped by the client with no ack or nak and comes again only
// after AckWait, and a flush that fails or times out leaves the same gap. On the
// global tier the unsubscribe must also reach the hub.
func dropCancelledPull(nc *nats.Conn) {
	_ = nc.FlushTimeout(time.Second) // a down link has no pull left to protect
}

// ctxFetchFloor is the shortest budget a fetch runs under its context. A
// shorter one, down to the 1 ms that lets a zero budget still read, uses a
// plain max wait, because FetchContext refuses a deadline already past.
const ctxFetchFloor = 100 * time.Millisecond

// fetchBy pulls at most one message from c before deadline. fctx carries that
// deadline and the call's cancel, so a cancel ends the pull at once.
func fetchBy(fctx context.Context, c jetstream.Consumer, deadline time.Time) (jetstream.MessageBatch, error) {
	left := time.Until(deadline)
	if left < ctxFetchFloor {
		if left <= 0 {
			left = time.Millisecond // always one fetch, so a zero budget still reads
		}
		return c.Fetch(1, jetstream.FetchMaxWait(left))
	}
	return c.Fetch(1, jetstream.FetchContext(fctx))
}

// fetchErr sorts a fetch error. A cancelled call reports its own ctx error.
// The fetch context's own deadline passing is a clean empty, the same as a
// max wait running out, not a fault to recover from.
func fetchErr(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return nil
	}
	return err
}

// noteTierAcked tells the global tier an ack landed, so its acked floor
// follows acks made by mark_handled and not only reads.
func (b *Bus) noteTierAcked(tier string, seq uint64) {
	if tier == "local" {
		b.noteLocalAcked(seq)
		b.noteBoundedAcked(seq)
		return
	}
	if tier != "global" {
		return
	}
	b.globalMu.Lock()
	g := b.global
	b.globalMu.Unlock()
	if g != nil {
		g.noteAcked(seq)
	}
}

// globalReady returns the attached hub context, attaching it on first use and
// after a failed attempt. Attaching lazily is what lets a session start while
// the hub is down: the local tier comes up, the global one reports its refusal
// per call, and the next heartbeat or tool call picks the hub up when it is
// back, with no restart (brief 8 section 1, and the brief's success signal 4).
func (b *Bus) globalReady(ctx context.Context) (*globalTier, error) {
	g, err := b.globalAttached(ctx)
	if err != nil {
		return nil, err
	}
	// A wait asks whether the hub answers before it pulls (deaf_seat.go).
	if h := hubBudgetFrom(ctx); h != nil {
		heard, err := h.check(ctx, g, globalDurable(b.self.AgentID, b.instance))
		if err != nil {
			return nil, err
		}
		if !heard.IsZero() && b.cueHeard != nil {
			b.cueHeard(heard)
		}
	}
	return g, nil
}

// globalAttached returns the hub context, attaching it on first use.
func (b *Bus) globalAttached(ctx context.Context) (*globalTier, error) {
	if b.globalCfg == nil {
		return nil, errors.New("the global tier is off for this session: DIRECTOR_GLOBAL_DOMAIN is unset, so it holds no global address and reaches no hub (R-86)")
	}
	b.globalMu.Lock()
	defer b.globalMu.Unlock()
	if b.global != nil {
		return b.global, nil
	}
	gcfg := *b.globalCfg
	gcfg.resume = b.self.Role != "" && startFromEnv().mode == startHead
	if b.handled != nil {
		gcfg.AckWait = b.handled.ackWait
	}
	g, err := attachGlobal(ctx, b.nc, gcfg, b.self.AgentID, b.instance)
	if err != nil {
		if ctx.Err() == nil {
			b.globalErr = err // the cue reads this: a tier that never attached is unread
		}
		return nil, err
	}
	b.globalErr = nil
	g.handled = b.handled
	g.violations = b.violations
	log.Print(forFilterStatus(os.Getenv("DIRECTOR_FOR_FILTER"), b.self.Team, gcfg.Cluster, gcfg.Role))
	if os.Getenv("DIRECTOR_FOR_FILTER") == "1" {
		g.forFilter = newForFilter(b.self, gcfg, g.keepRoster(func(ctx context.Context) ([]map[string]any, presenceScan, error) {
			return g.records(ctx, "")
		}))
		b.savedSlot.Store(&g.saved)
	}
	b.global = g
	b.adopt.mu.Lock()
	b.adopt.budget -= min(g.waiting, inheritCap)
	b.adopt.mu.Unlock()
	if g.waiting > 0 {
		msg := fmt.Sprintf("%d message(s) waiting on the global inbox; all are delivered", g.waiting)
		b.noteStart(msg)
		b.noteStartLine(msg)
	}
	if g.startNote != "" {
		b.noteStart(g.startNote)
		b.noteStartLine(g.startLine)
	} else if g.freshHead {
		if g.probeErr != nil {
			// The usual note says the seat has no earlier durable, which is not
			// known here; the gap note says what was and was not checked.
			b.noteProbeGap("global", g.cfg.streamName(), g.probeErr, g.skipped, g.skippedKnown)
		} else {
			b.noteFreshHead("global", g.cfg.streamName(), g.skipped, g.firstSeq, g.headSeq, g.skippedKnown)
		}
	} else {
		b.noteResumed("global", g.resumedFrom, g.cons(), g.floorWhy, g.floorFrom)
	}
	return g, nil
}

// tierPollSlice is how long one tier is polled before the other gets a turn.
// The alternative, splitting the caller's budget in half, makes a message on
// the second tier wait out the first tier's whole share; slicing bounds the
// added latency on either tier at roughly one slice while keeping the count of
// pull requests low (a JetStream fetch is a server-side long poll, not a spin).
const tierPollSlice = 5 * time.Second

// pollResult is one wait_for_message outcome: the envelope if one arrived, the
// tier it came from, and any global-tier trouble worth telling the caller
// about. A global failure is a warning, not an error: the local tier keeps
// working through a hub outage and the poll must keep working with it.
type pollResult struct {
	Env        *Envelope
	Tier       string
	Seq        uint64 // stream sequence on the tier's stream; orders a batch
	GlobalWarn string
	Polled     polledTiers // the tiers whose inbox the call read
}

// receiveTiered polls local first, then global, in slices until the budget is
// spent. With the global tier off it is exactly the old single-tier poll.
func (b *Bus) receiveTiered(ctx context.Context, timeout time.Duration) (pollResult, error) {
	// Also here, for a caller that reads without toolWait.
	if ctx.Value(lookedByCaller{}) == nil {
		defer b.lookExpiry(ctx)
	}
	if b.globalCfg == nil {
		e, seq, err := b.receive(ctx, timeout)
		var polled polledTiers
		polled.read("local", envCount(e), err)
		if err != nil {
			return pollResult{Polled: polled}, err
		}
		return pollResult{Env: e, Tier: tierOf(e, "local"), Seq: seq, Polled: polled}, nil
	}
	// notices collects durable recreates across slices. GlobalWarn is reset
	// each slice so a recovered hub stops being reported, but a recreate is
	// reported once and must survive to the result.
	var res pollResult
	var notices string
	done := func() pollResult {
		res.GlobalWarn = joinWarn(res.GlobalWarn, notices)
		// Said once, here, whichever read asked the hub: a return with no
		// message that the shim cannot vouch for is not silence.
		res.GlobalWarn = b.addHubNotes(res.GlobalWarn, res.Env != nil)
		return res
	}
	// A wait's time starts here, so a hub that is slow to answer spends the
	// wait's budget and does not add to it.
	deadline := time.Now().Add(timeout)
	if h := hubBudgetFrom(ctx); h != nil {
		deadline = h.deadline
		// Ask now, so a wait that returns local mail says what it could not see.
		b.globalMu.Lock()
		attached := b.global != nil
		b.globalMu.Unlock()
		if attached {
			if _, err := b.globalReady(ctx); err != nil {
				res.GlobalWarn = err.Error()
			}
		}
	}
	// Mail already waiting is taken in alternating tier order first, so a
	// backlog on one tier cannot starve the other (the loop below always
	// tries local first and would return a local message every call).
	if w := b.takeWaiting(ctx, &res, &notices); w != nil {
		res.Env, res.Tier, res.Seq = w.Env, w.Tier, w.Seq
		return done(), nil
	}
	for {
		if ctx.Err() != nil {
			return done(), ctx.Err()
		}
		slice, ok := sliceLeft(deadline)
		if !ok {
			return done(), nil
		}
		e, seq, err := b.receive(ctx, slice)
		res.Polled.read("local", envCount(e), err)
		if err != nil && !errors.Is(err, jetstream.ErrNoMessages) {
			return done(), err
		}
		if e != nil {
			res.Env, res.Tier, res.Seq = e, "local", seq
			return done(), nil
		}
		slice, ok = sliceLeft(deadline)
		if !ok {
			return done(), nil
		}
		g, err := b.globalReady(ctx)
		if err != nil {
			// The hub is unreachable or refuses. Say so, keep polling local
			// for the rest of the budget rather than failing the whole call.
			res.GlobalWarn = err.Error()
			if _, ok := sliceLeft(deadline); !ok {
				return done(), nil
			}
			continue
		}
		e, gseq, discarded, err := g.receive(ctx, slice, b.self.AgentID, b.instance)
		notices = joinWarn(notices, g.takeNotice())
		res.Polled.read("global", envCount(e)+discarded, err)
		if err != nil && !errors.Is(err, jetstream.ErrNoMessages) {
			res.GlobalWarn = fmt.Sprintf("global inbox poll failed: %v", err)
			continue
		}
		res.GlobalWarn = ""
		if discarded > 0 {
			res.GlobalWarn = fmt.Sprintf("discarded %d undecodable message(s) on the global inbox; the hub stream is shared and not everything on it is a director envelope", discarded)
		}
		if e != nil {
			res.Env, res.Tier, res.Seq = e, "global", gseq
			return done(), nil
		}
	}
}

// takeWaiting takes one message that is already waiting, without blocking,
// from the tier whose turn it is and then the other. A global failure is
// recorded as a warning; the blocking poll that follows reports it again if
// it persists. A durable recreate goes to notices, which outlive the slice.
func (b *Bus) takeWaiting(ctx context.Context, res *pollResult, notices *string) *drained {
	order := []string{"local", "global"}
	if b.takeTurn() {
		order = []string{"global", "local"}
	}
	for _, tier := range order {
		var (
			items     []drained
			discarded int
			err       error
		)
		if tier == "local" {
			items, discarded, err = b.pullLocalNoWait(ctx, 1)
		} else {
			g, gerr := b.globalReady(ctx)
			if gerr != nil {
				res.GlobalWarn = gerr.Error()
				continue
			}
			items, discarded, err = g.drainNoWait(ctx, 1, b.self.AgentID, b.instance)
			*notices = joinWarn(*notices, g.takeNotice())
		}
		res.Polled.read(tier, len(items)+discarded, err)
		if len(items) > 0 {
			return &items[0]
		}
	}
	return nil
}

// sliceLeft returns the next poll slice and whether any budget remains.
func sliceLeft(deadline time.Time) (time.Duration, bool) {
	remaining := time.Until(deadline)
	if remaining <= 0 {
		return 0, false
	}
	if remaining < tierPollSlice {
		return remaining, true
	}
	return tierPollSlice, true
}

// envCount is the number of messages a single-message receive returned.
func envCount(e *Envelope) int {
	if e == nil {
		return 0
	}
	return 1
}

func tierOf(e *Envelope, tier string) string {
	if e == nil {
		return ""
	}
	return tier
}

// setPresence writes this agent's heartbeat into the presence KV. The bucket
// TTL expires the key if no heartbeat lands within the window, so absence is
// silence, not a message (section 2.1: presence is a transport concern).
//
// With the global tier on it writes both rows. The local write is the one that
// can fail the call: a hub that is down must not stop a session recording
// presence on its own broker, so the global failure comes back as a warning
// for the caller to see rather than an error that hides the local success.
func (b *Bus) setPresence(ctx context.Context, state string) (globalWarn string, err error) {
	if b.holdRequestedState(state) {
		state = stateCatchingUp
	}
	view := b.presenceView(ctx)
	// The state and the local row change together under stateMu, so a heartbeat
	// tick cannot write an older state after this call returns (director#866).
	b.stateMu.Lock()
	b.state = state
	err = b.writePresenceView(ctx, state, view)
	b.stateMu.Unlock()
	if err != nil {
		return "", err
	}
	return b.writeGlobalPresenceView(ctx, state, view), nil
}

// announce writes the first presence row at connect and, when it landed, sends
// the first bus beat so the grace before the first beat ends at once.
func (b *Bus) announce(ctx context.Context) (globalWarn string, err error) {
	globalWarn, err = b.setPresence(ctx, stateCatchingUp)
	if err == nil {
		b.beat.send(ctx)
	}
	return globalWarn, err
}

// writeGlobalPresence puts this session's row in GLOBAL_PRESENCE, returning a
// warning string rather than an error because every caller wants to carry on
// without it. Off (no domain configured) returns an empty warning: nothing is
// wrong, there is simply no global row to write.
func (b *Bus) writeGlobalPresence(ctx context.Context, state string) string {
	return b.writeGlobalPresenceView(ctx, state, b.presenceView(ctx))
}

func (b *Bus) writeGlobalPresenceView(ctx context.Context, state string, view presenceView) string {
	if b.globalCfg == nil {
		return ""
	}
	g, err := b.globalReady(ctx)
	if err != nil {
		return err.Error()
	}
	if err := g.writePresenceWith(ctx, b.self, b.instance, b.pid, state, func(rec map[string]any) {
		view.fields(rec)
		rec["pidspace"] = b.pidspace
		if at := b.loginExpiry.value(); at != "" {
			rec["login_expires_at"] = at
		}
	}); err != nil {
		return fmt.Sprintf("global presence write failed: %v", err)
	}
	return ""
}

// attachCue publishes the cue's presence view beside this seat's presence row.
// It is the one place the row's cue state is wired, so a test can cover it.
func (b *Bus) attachCue(c *cue) {
	c.mu.Lock()
	c.oldest, c.pendingUnverified = b.oldestPending, b.pending.unverified
	c.oldestUnacked = func() bool { return b.pending.oldestUnacked(time.Now()) }
	c.mu.Unlock()
	b.cueState, b.cueSampling = c.presenceAt, c.sampling
	b.cueProof = c.proof
	b.cueHeard = c.hubHeard
	b.sentCls = c.cls
	b.strictDrain = c.cfg.ClassAware && c.cfg.Strict
	if c.cfg.ClassAware && c.cfg.Hold > defaultCueConfig().Hold {
		b.holdS = int64(c.cfg.Hold / time.Second)
	}
}

// presenceView is what both presence rows carry beside the identity: the age
// of the oldest waiting message, and the cue state when the cue is on. It is
// built once per beat, so a stalled seat's oldest message is peeked once per
// beat and never under the cue lock.
type presenceView struct {
	oldestS   int64
	holdS     int64
	cueOn     bool
	nonces    uint64
	provedAt  time.Time
	cue       string
	cueReason string
	durable   durableSummary
	// deliverable is what the seat will be handed (unread_deliverable.go); nil when no FOR filter is attached.
	deliverable *deliverableCounts
	// connectedAt is when the session connected; waiting is the count across its
	// sources, set only while it is catching up (catchup.go).
	connectedAt string
	polledAt    string
	waiting     *uint64
}

func (b *Bus) presenceView(ctx context.Context) presenceView {
	age, tier := b.pending.oldest(time.Now())
	v := presenceView{oldestS: int64(age / time.Second), holdS: b.holdS, durable: b.durableSummary(), connectedAt: b.connectedAtText(), polledAt: b.polledAtText()}
	v.deliverable = b.deliverableNow(ctx)
	if b.catchingUp() {
		// waitingNow is bounded by streamReadTimeout, so a silent consumer cannot
		// stall the row. It reads consumer state and marks no tracker sample: the
		// first sample is the heartbeat's or the cue's.
		if n, ok := b.waitingNow(ctx); ok {
			v.waiting = &n
		}
	}
	if b.cueState == nil {
		return v
	}
	v.cueOn = true
	if b.cueProof != nil {
		v.nonces, v.provedAt = b.cueProof()
	}
	var stalled bool
	v.cue, v.cueReason, stalled = b.cueState(age, true, b.pending.unverified())
	if stalled {
		id := ""
		if m, err := (busCueSource{b}).oldestMetaOn(ctx, tier); err == nil && m != nil {
			id = m.MessageID
		}
		v.cueReason = joinReason(stalledReason(id, age, b.pending.oldestUnacked(time.Now())), v.cueReason)
	}
	if v.durable.Reason != "" {
		v.cueReason = joinReason(v.cueReason, v.durable.Reason)
	}
	return v
}

// durableSummary folds the local tier's rebuild health with the global one's,
// when this seat has the global tier up.
func (b *Bus) durableSummary() durableSummary {
	parts := []durableSummary{b.dh.summary("local")}
	b.globalMu.Lock()
	g := b.global
	b.globalMu.Unlock()
	if g != nil {
		parts = append(parts, g.dh.summary("global"))
	}
	return mergeDurable(parts...)
}

// fields puts the view into a presence record.
func (v presenceView) fields(rec map[string]any) {
	rec["oldest_pending_s"] = v.oldestS
	if v.holdS > 0 {
		rec["hold_s"] = v.holdS
	}
	v.deliverable.fields(rec)
	rec["connected_at"] = v.connectedAt
	if v.polledAt != "" {
		rec["polled_at"] = v.polledAt
	}
	if v.waiting != nil {
		rec["waiting"] = *v.waiting
	}
	// Only once a durable has been lost: a healthy seat's row is unchanged, and a
	// reader treats the fields' absence as present (or a shim older than P6).
	if v.durable.State != "" && v.durable.State != durablePresent {
		rec["durable_state"] = v.durable.State
		rec["rebuilds_ok"] = v.durable.OK
		rec["rebuilds_failed"] = v.durable.Failed
	}
	if v.durable.Reason != "" {
		// Carried whether or not the cue is on; with the cue on it is also in cue_reason.
		rec["durable_reason"] = v.durable.Reason
	}
	if v.cueOn {
		rec["cue"] = v.cue
		rec["cue_nonces_sent"] = v.nonces
		if !v.provedAt.IsZero() {
			rec["cue_proved_at"] = v.provedAt.UTC().Format(time.RFC3339)
		}
		if v.cueReason != "" {
			rec["cue_reason"] = v.cueReason
		}
	}
}

// writePresence puts the presence record under a per-session key
// (presence.<team>.<id>.<instance>), so N concurrent sessions under one id show
// as N roster entries instead of last-writer-wins collapsing them to one.
func (b *Bus) writePresence(ctx context.Context, state string) error {
	return b.writePresenceView(ctx, state, b.presenceView(ctx))
}

func (b *Bus) writePresenceView(ctx context.Context, state string, view presenceView) error {
	rec := map[string]any{
		"agent_id":  b.self.AgentID,
		"team":      b.self.Team,
		"workspace": b.self.Workspace,
		"instance":  b.instance,
		"pid":       b.pid,
		"pidspace":  b.pidspace,
		"state":     state,
		"ts":        time.Now().UTC().Format(time.RFC3339),
		// The shim revision this session runs, from the binary's own build
		// info, so a seat on a stale shim can be told apart (LR-3).
		"rev": shimRevision(),
	}
	if b.self.Role != "" {
		rec["role"] = b.self.Role
	}
	if b.self.StandsIn != "" {
		rec["stands_in_for"] = b.self.StandsIn
	}
	// The age of the oldest waiting message on every row, and the P1 cue
	// state beside presence (channel-cue.md 3.3) only on a seat that opted in,
	// so director can list seats whose cue is not live or that are stalled.
	view.fields(rec)
	body, _ := json.Marshal(rec)
	key := "presence." + b.self.Team + "." + b.self.AgentID + "." + b.instance
	_, err := b.kv.Put(ctx, key, body)
	return err
}

// heartbeat renews presence on the shim's own timer, never on a model tool
// call (R-56). A model turn can run for minutes; if renewal rode the model's
// poll, a long turn would let the presence key expire while the session is
// alive, which is exactly what an empty roster beside a live shim showed.
//
// The same tick carries the global row when the global tier is on, so one
// timer keeps both presences alive and the hub bucket's TTL measures the same
// liveness the local one does. It also makes the tick the re-attach path: a
// hub that was down at startup is picked up within one beat, with no restart.
// Failures log on the transition, not every beat, so an outage is loud once
// and quiet thereafter.
func (b *Bus) heartbeat(ctx context.Context, every time.Duration, logf func(string, ...any)) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			// A seat that has stopped polling still asks the broker whether its
			// local durable exists, at the poll path's own rate (director#269).
			b.inheritTick(ctx, logf)
			b.evalCatchup(ctx)
			if _, rerr := b.recheckLocal(ctx); rerr != nil && logf != nil {
				logf("local durable: %v", rerr)
			}
			if b.consOf(true) != nil {
				if _, rerr := b.recheckLocalOn(ctx, true); rerr != nil && logf != nil {
					logf("local role durable: %v", rerr)
				}
			}
			// The cue watcher samples the pending counts every poll; without
			// it the beat does, so every row's age is at most a beat stale.
			if b.cueSampling == nil || !b.cueSampling() {
				b.samplePending(ctx)
			}
			// Mail the FOR filter proves foreign is acked here, so an idle seat
			// that never pulls does not hold it (director#843).
			b.sweepForeignTick(ctx, logf)
			if h := b.hbBeforeWrite; h != nil {
				h()
			}
			view := b.presenceView(ctx)
			// The state is read at the write, under the lock set_presence holds
			// while it records a state and writes its row. A state read at the top
			// of the tick, before the slow work above, could be older than a
			// set_presence that landed during it and would overwrite it
			// (director#866).
			b.stateMu.Lock()
			s := b.state
			err := b.writePresenceView(ctx, s, view)
			b.stateMu.Unlock()
			// The bus beat to marvel rides this tick, and only a tick whose
			// local presence Put succeeded sends it (aae-orc-z63a4).
			if err == nil {
				b.beat.send(ctx)
			}
			b.reportGlobalWarn(b.writeGlobalPresenceView(ctx, s, view), logf)
			// After the write: taking departed seats' mail must not age the row.
			b.adoptTick(ctx, logf)
			b.watchTick(ctx)
			b.stallTick(ctx)
		}
	}
}

// deregister deletes this session's presence rows on an orderly exit (BEAT-C,
// sim/design/shim-timer-heartbeat.md). Presence membership is not a liveness
// signal (R-93), so the graceful path removes the key at once rather than
// leaving a live-looking row until the TTL lapses; a crash that skips this path
// falls to that TTL. Best-effort by design: every failure is logged and none is
// fatal, because a shim that cannot delete its own key is still exiting. Local
// presence always; the global row too when the global tier is on. There is no
// lease to release here: the party pulled the seat lease back to the architect,
// so deregister acts on presence only.
func (b *Bus) deregister(ctx context.Context, logf func(string, ...any)) {
	key := "presence." + b.self.Team + "." + b.self.AgentID + "." + b.instance
	if err := b.kv.Delete(ctx, key); err != nil && logf != nil {
		logf("deregister: local presence delete failed, falls to TTL: %v", err)
	}
	if b.globalCfg == nil {
		return
	}
	g, err := b.globalReady(ctx)
	if err != nil {
		if logf != nil {
			logf("deregister: global tier not ready, global presence falls to TTL: %v", err)
		}
		return
	}
	if err := g.deletePresence(ctx, b.instance); err != nil && logf != nil {
		logf("deregister: global presence delete failed, falls to TTL: %v", err)
	}
}

// reportGlobalWarn logs a change in the global tier's health: the first
// failure, a different failure, and the recovery. Repeats stay silent.
func (b *Bus) reportGlobalWarn(warn string, logf func(string, ...any)) {
	b.globalMu.Lock()
	prev := b.globalWarn
	b.globalWarn = warn
	b.globalMu.Unlock()
	if warn == prev || logf == nil {
		return
	}
	if warn == "" {
		logf("global tier recovered: presence is writing to %s again", globalPresenceBucket)
		return
	}
	logf("WARNING: global tier unavailable, local tier unaffected: %s", warn)
}

// checkCollision looks for another live session already present under this same
// team and agent id but a different instance. It returns a human-readable
// warning when it finds one, so an accidental duplicate id (R-49) is loud
// rather than silent. It does not refuse; the probe observes rather than blocks.
func (b *Bus) checkCollision(ctx context.Context) string {
	keys, err := b.kv.Keys(ctx)
	if err != nil {
		return ""
	}
	prefix := "presence." + b.self.Team + "." + b.self.AgentID + "."
	for _, k := range keys {
		if !strings.HasPrefix(k, prefix) {
			continue
		}
		entry, err := b.kv.Get(ctx, k)
		if err != nil {
			continue
		}
		var rec map[string]any
		if json.Unmarshal(entry.Value(), &rec) != nil {
			continue
		}
		if inst, _ := rec["instance"].(string); inst != "" && inst != b.instance {
			return fmt.Sprintf("another session is live under agent://%s/%s (instance %v, pid %v); addresses collide, assign a distinct id at spawn (R-49)",
				b.self.Team, b.self.AgentID, rec["instance"], rec["pid"])
		}
	}
	return ""
}

// rosterMerged reads both presence stores and returns one list with a tier
// column. The global rows are the fleet's other clusters, which is the whole
// point of listing them here: a director picks the cluster to address from
// this list. A hub that will not answer degrades to the local rows plus a
// warning, never an empty roster and never an error.
func (b *Bus) rosterMerged(ctx context.Context) (rows []map[string]any, globalWarn string, err error) {
	local, err := b.roster(ctx)
	if err != nil {
		return nil, "", err
	}
	// One deadline covers both tiers' durable lookups, so the whole call, and not
	// each tier, is bounded (rosterLookupDeadline).
	lctx, stop := context.WithTimeout(ctx, rosterLookupDeadline)
	defer stop()
	b.flagLocalRows(lctx, local)
	for _, r := range local {
		r["tier"] = "local"
		rows = append(rows, r)
	}
	if b.globalCfg == nil {
		return rows, "", nil
	}
	g, gerr := b.globalReady(ctx)
	if gerr != nil {
		return rows, gerr.Error(), nil
	}
	global, _, gerr := g.records(ctx, "")
	if gerr != nil {
		return rows, fmt.Sprintf("global roster read failed: %v", gerr), nil
	}
	g.flagGlobalRows(lctx, global)
	for _, r := range global {
		r["tier"] = "global"
		rows = append(rows, r)
	}
	return rows, "", nil
}

// roster reads the presence KV and returns every live entry.
func (b *Bus) roster(ctx context.Context) ([]map[string]any, error) {
	keys, err := b.kv.Keys(ctx)
	if err != nil {
		if errors.Is(err, jetstream.ErrNoKeysFound) {
			return nil, nil
		}
		return nil, err
	}
	var out []map[string]any
	for _, k := range keys {
		entry, err := b.kv.Get(ctx, k)
		if err != nil {
			continue
		}
		var rec map[string]any
		if json.Unmarshal(entry.Value(), &rec) == nil {
			out = append(out, rec)
		}
	}
	return out, nil
}

func (b *Bus) close() {
	b.loginExpiry.close()
	if s := b.savedSlot.Load(); s != nil {
		s.stop() // no lock: globalMu is held for as long as a hub attach takes
	}
	if b.handled != nil {
		b.handled.stop()
	}
	if b.nc != nil {
		b.nc.Drain()
	}
}
