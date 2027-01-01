package main

// The global tier (R-86, R-94, R-95; design brief 8, sim/design/global-bus-tier.md).
//
// One connection, two JetStream contexts. The shim keeps its single connection
// to the LOCAL broker and reaches the hub's stream and presence bucket by
// addressing the hub's JetStream domain over the broker's leaf link
// (jetstream.NewWithDomain, the client half of "$JS.<domain>.API.>"). There is
// no second connection and no hub credential in the session: the leaf link
// holds the cluster credential, the broker holds the leaf link, and the shim
// holds neither (brief 8 sections 1 and 4).
//
// Off by default. DIRECTOR_GLOBAL_DOMAIN unset means the shim behaves exactly
// as it did before this file existed: one local tier, no global addresses, no
// hub traffic.
//
// Everything above the connection is derivation, and the derivations are pure
// functions at the top of this file so they are testable without a broker.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// The two role words that exist at the global tier (R-94). A worker never
// holds a global address, so there is no third value and an unknown one is
// refused at start rather than defaulted.
const (
	roleSupervisor = "supervisor"
	roleDirector   = "director"
)

const (
	globalPresenceBucket = "GLOBAL_PRESENCE"
	globalDirectorStream = "GLOBAL_TO_DIRECTOR"
	globalStreamPrefix   = "GLOBAL_TO_"

	// A global durable is cleaned up after this idle window, so the window has
	// to outlast the mail the hub stream keeps: a durable removed while the
	// stream still holds its unread mail leaves a live seat with no consumer
	// and no signal (aae-orc-t77rr). The hub provisioner declares the hub
	// streams' max age (probe/nats-global-tier/hub/provision.sh, 168h), so the
	// window is 8 days, a day above that. TestGlobalInactiveOutlastsHubStreamMaxAge
	// reads the provisioner's value and fails if the two drift. Cleanup still
	// keeps dead sessions' consumers from accumulating on a shared hub (R-50).
	globalConsumerInactive = 8 * 24 * time.Hour
)

// durableCheckEvery bounds how often an empty global pull asks the hub whether
// this session's durable still exists. Across a leaf link a pull on a durable
// the hub no longer has is not answered at all, so an empty pull is the only
// symptom; checking on every one would add a CONSUMER.INFO per poll slice. A
// variable so the leaf tests can shorten it.
var durableCheckEvery = 30 * time.Second

// globalConfig is the launcher-assigned global identity. Like the local
// identity levers it is validated and rejected, never rewritten (R-76).
type globalConfig struct {
	// resume marks a head start of a role: it begins at the role's last read
	// position when one is found, whether or not that reader's row has expired.
	resume  bool
	Domain  string // the hub's JetStream domain, e.g. "global"
	Cluster string // this cluster's subject token, e.g. "mokuzai" (R-94)
	Role    string // supervisor | director
	// AckWait is the durable's ack wait; zero keeps the server default. The
	// handled mode sets it from the threshold table (handled.go).
	AckWait time.Duration
}

// loadGlobalConfig reads the three environment levers. A nil config with a nil
// error is the off case: DIRECTOR_GLOBAL_DOMAIN unset means the global tier is
// not configured, which is not an error. Anything else malformed is an error
// the caller turns into a refusal at start.
func loadGlobalConfig() (*globalConfig, error) {
	domain := os.Getenv("DIRECTOR_GLOBAL_DOMAIN")
	if domain == "" {
		return nil, nil
	}
	cfg := &globalConfig{
		Domain:  domain,
		Cluster: os.Getenv("DIRECTOR_CLUSTER"),
		Role:    os.Getenv("DIRECTOR_GLOBAL_ROLE"),
	}
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

// supervisorHeld names the role in the supervisor warning; the director case keeps its own advice.
const supervisorHeld = "the global supervisor role"

// globalOffWarning is the start-up warning for a seat that holds the director
// role, or asks for the global supervisor role, with the global tier off.
// DIRECTOR_GLOBAL_DOMAIN unset is a valid off case, and the right one for a
// worker (R-94), so the shim stays silent for every other seat. For a director it is a seat whose whole job is
// cross-cluster coordination running local-only without a word: list_roster
// shows local seats only and a global:// send is refused (aae-orc-d408k). The
// role is read from either lever, since a seat can be launched with either set
// and the domain missing. A supervisor is named by DIRECTOR_GLOBAL_ROLE only: the
// local role lever never carries a global role, so DIRECTOR_ROLE=supervisor alone
// stays silent. It warns and does not refuse: whether such a seat may start
// local-only is the operator's call, not the shim's. It returns "" when the tier
// is on or the seat is neither.
func globalOffWarning(cfg *globalConfig, globalRole, role string) string {
	if cfg != nil {
		return ""
	}
	var trigger, held string
	switch {
	case globalRole == roleDirector:
		trigger, held = "DIRECTOR_GLOBAL_ROLE="+roleDirector, "the director role"
	case role == roleDirector:
		trigger, held = "DIRECTOR_ROLE="+roleDirector, "the director role"
	case globalRole == roleSupervisor:
		trigger, held = "DIRECTOR_GLOBAL_ROLE="+roleSupervisor, supervisorHeld
	default:
		return ""
	}
	set := "DIRECTOR_GLOBAL_DOMAIN, DIRECTOR_CLUSTER and DIRECTOR_GLOBAL_ROLE=" + roleDirector
	if held == supervisorHeld {
		set = "DIRECTOR_GLOBAL_DOMAIN and DIRECTOR_CLUSTER"
	}
	return "this seat holds " + held + " (" + trigger + ") but DIRECTOR_GLOBAL_DOMAIN is unset, so the global tier is off: " +
		"it reaches no hub, list_roster shows local seats only, and a global:// send is refused. " +
		"Local mail and agent:// sends to local seats still work. " +
		"To turn the tier on set " + set + " (R-86, R-94)"
}

// validate checks the three levers before any subject is built. The domain and
// the cluster both become subject tokens ("$JS.<domain>.API.>",
// "global.<cluster>.>"), so both take the identity class check; the role is a
// closed set of two words and an unrecognised one is refused with both listed,
// because a silently defaulted role would consume the wrong stream.
func (c *globalConfig) validate() error {
	if err := validToken("DIRECTOR_GLOBAL_DOMAIN", c.Domain); err != nil {
		return err
	}
	if c.Cluster == "" {
		return errors.New("DIRECTOR_CLUSTER is required when DIRECTOR_GLOBAL_DOMAIN is set; the cluster is this session's namespace at the global tier (R-94)")
	}
	if err := validToken("DIRECTOR_CLUSTER", c.Cluster); err != nil {
		return err
	}
	if c.Cluster == roleDirector {
		return fmt.Errorf("DIRECTOR_CLUSTER %q is reserved: that cluster's supervisor key would sit under the director's presence prefix and be counted as a director (R-78)", c.Cluster)
	}
	if c.Role != roleSupervisor && c.Role != roleDirector {
		return fmt.Errorf("DIRECTOR_GLOBAL_ROLE %q is not a global role; exactly two exist, %s and %s, and a worker never holds a global address (R-94)",
			c.Role, roleSupervisor, roleDirector)
	}
	return nil
}

// inboxSubject is the subject this session consumes at the global tier. The
// director reads one inbox for the whole fleet; a supervisor reads its own
// cluster's (brief 8 section 2).
func (c *globalConfig) inboxSubject() string {
	if c.Role == roleDirector {
		return "global.director.inbox"
	}
	return "global." + c.Cluster + ".supervisor.inbox"
}

// streamName is the hub stream that inbox lands in. One stream per direction
// per cluster is what lets the hub bind a leaf to its own stream by name
// (brief 8 sections 2 and 4).
func (c *globalConfig) streamName() string {
	if c.Role == roleDirector {
		return globalDirectorStream
	}
	return globalStreamPrefix + c.Cluster
}

// selfAddress is how the rest of the fleet addresses this session globally. A
// supervisor keeps its local id and gains a global address; nothing is renamed
// across tiers (R-06, R-79, R-94).
func (c *globalConfig) selfAddress() string {
	if c.Role == roleDirector {
		return "global://director"
	}
	return "global://" + c.Cluster + "/supervisor"
}

// presenceKey is this session's own key in GLOBAL_PRESENCE. It carries the
// instance, so two sessions cast under one role do not collapse into one row
// (the same R-49/R-50 reasoning as the local presence key).
func (c *globalConfig) presenceKey(instance string) string {
	return globalPresencePrefix(c.Cluster, c.Role) + instance
}

// globalPresencePrefix is the key prefix every live record for one global
// principal shares: "presence.director." for the director, and
// "presence.<cluster>.supervisor." for a cluster's supervisor (brief 8
// section 2). Reading it is the liveness half of R-92 at this tier.
func globalPresencePrefix(cluster, role string) string {
	if role == roleDirector {
		return directorPresencePrefix
	}
	return "presence." + cluster + "." + role + "."
}

// globalSubject is the subject a global address resolves to. Unlike the local
// tier there is no workspace to resolve: the address fully determines the
// subject, which is why R-92 here is the liveness half only (brief 8 section 2).
func globalSubject(cluster, role string) string {
	if role == roleDirector {
		return "global.director.inbox"
	}
	return "global." + cluster + "." + role + ".inbox"
}

// globalDurable names the per-session durable on the hub stream. It carries
// the instance for the same reason the local one does: two sessions under one
// id must not bind one durable and race each other's mail (R-50).
func globalDurable(agentID, instance string) string {
	return "mcp_global_" + agentID + "_" + instance
}

// parseGlobalAddress resolves a global:// address to the cluster and role it
// names. Two forms exist and no others (R-94):
//
//	global://director                 the one director seat, no cluster token
//	global://<cluster>/supervisor     a cluster's supervisor
//
// A worker form, a third role word, a cluster-qualified director, or a stray
// path segment is refused here rather than turned into a subject nobody reads.
// roleDirectorAddress is the one-segment address of the director (seat-id Q2,
// operator: "yes c with b underneath"). Senders name the role, not a host or a
// seat; whichever director instance is running answers, and that instance has
// an ordinary seat name in presence. It is the same address as global://director.
const roleDirectorAddress = "role://director"

// isGlobalAddress reports whether an address routes to the hub: a global://
// address, or the one-segment role://director.
func isGlobalAddress(addr string) bool {
	return strings.HasPrefix(addr, "global://") || addr == roleDirectorAddress
}

func parseGlobalAddress(addr string) (cluster, role string, err error) {
	if addr == roleDirectorAddress {
		return "", roleDirector, nil
	}
	if !strings.HasPrefix(addr, "global://") {
		return "", "", errors.New("not a global address: " + addr)
	}
	rest := strings.TrimPrefix(addr, "global://")
	if rest == "" {
		return "", "", errors.New("global address is empty; use global://director or global://{cluster}/supervisor")
	}
	head, tail, hasSlash := strings.Cut(rest, "/")
	if !hasSlash {
		if head != roleDirector {
			return "", "", fmt.Errorf("unroutable global address %q; a single-segment global address is only global://director, and a cluster needs its role (global://%s/supervisor)", addr, head)
		}
		return "", roleDirector, nil
	}
	if strings.Contains(tail, "/") {
		return "", "", fmt.Errorf("unroutable global address %q; the global forms are global://director and global://{cluster}/supervisor, nothing deeper", addr)
	}
	if err := validToken("global cluster", head); err != nil {
		return "", "", err
	}
	if head == roleDirector {
		return "", "", fmt.Errorf("unroutable global address %q; %q is reserved and names no cluster: a cluster of that name would put its supervisor's presence key under the director's prefix (R-78)", addr, roleDirector)
	}
	switch tail {
	case roleSupervisor:
		return head, roleSupervisor, nil
	case roleDirector:
		return "", "", fmt.Errorf("unroutable global address %q; the director is one seat for the fleet and is addressed as global://director, never per cluster (R-94)", addr)
	default:
		return "", "", fmt.Errorf("unroutable global address %q; %q is not a global role, exactly two exist (%s and %s) and a worker never holds a global address (R-94)",
			addr, tail, roleSupervisor, roleDirector)
	}
}

// directorPresencePrefix is the key prefix of the director's own rows.
const directorPresencePrefix = "presence.director."

// isDirectorKey reports whether a GLOBAL_PRESENCE key is a director row: one
// token after presence.director., the instance, or two once the director holds
// an ordinary seat name (seat-id Q2), the seat then the instance. A second
// token reading "supervisor" is a cluster's supervisor row
// (presence.<cluster>.supervisor.<instance>) and never a director row; the
// cluster name "director" is reserved so that reading cannot collide. The ask
// ledger and the liveness count both use this, so they cannot disagree on what
// a director row is (R-78).
func isDirectorKey(key string) bool {
	p := strings.Split(key, ".")
	if len(p) < 3 || p[0] != "presence" || p[1] != roleDirector {
		return false
	}
	return len(p) == 3 || (len(p) == 4 && p[2] != roleSupervisor)
}

// oneDirectorErr refuses a director-role send unless exactly one director is
// established live (R-78: two present instances fail loud, never pick one; the
// director role has one instance behind role://director, so refuse rather than
// fan out). An unreadable row means the count is not established.
func oneDirectorErr(addr string, live []map[string]any, scan presenceScan) error {
	if scan.Unreadable > 0 {
		return fmt.Errorf("%d director presence record(s) in %s could not be read (%d readable), so whether exactly one director is live was NOT established; this send to %s is refused rather than risk reaching two (R-78)",
			scan.Unreadable, globalPresenceBucket, len(live), addr)
	}
	if len(live) < 2 {
		return nil
	}
	var who []string
	for _, rec := range live {
		id, _ := rec["agent_id"].(string)
		inst, _ := rec["instance"].(string)
		who = append(who, fmt.Sprintf("%s (instance %s)", id, inst))
	}
	return fmt.Errorf("%d directors are live in %s: %s; every director-role send reaches each session's own durable, so this send to %s is refused rather than acted on twice (R-78)",
		len(live), globalPresenceBucket, strings.Join(who, ", "), addr)
}

// reservedClusterNames are ledger entries that are not clusters: the director's
// own row and the stand-in team the ledger uses for it.
var reservedClusterNames = map[string]bool{roleDirector: true, globalTeam: true, "": true}

// clusterOf is the cluster named by a global address, or "" when the address
// does not parse (the refusal then lists the clusters and claims none).
func clusterOf(addr string) string {
	cluster, _, err := parseGlobalAddress(addr)
	if err != nil {
		return ""
	}
	return cluster
}

// seenClusterListCap bounds the list in a refusal, so one text stays readable.
const seenClusterListCap = 20

// absentClusterClause is what is known about a cluster with no presence row.
const absentClusterClause = "there is no presence for that cluster, and the link to it may be down"

// unknownClusterClause says, for a cluster nothing is registered under, only
// what this director's ask ledger saw (cluster-address rulings O3, K6): never
// "never", always "not seen ... since the record start", and always that
// nothing was sent. Except where the record shows the cluster was seen, it says
// there is no presence and that the link may be down, because an absent cluster
// can be a moved host or a dropped link and not a wrong name (aae-orc-j5nco).
func unknownClusterClause(cluster string, seen *seenView) string {
	if seen == nil {
		return absentClusterClause
	}
	const sent = "nothing was sent"
	if seen.err != nil {
		return fmt.Sprintf("%s; the ask ledger could not be read (%v), so whether this director has seen the cluster is NOT established; `marvel config` lists the cluster names; %s", absentClusterClause, seen.err, sent)
	}
	var start, last time.Time
	known := map[string]bool{}
	for _, e := range seen.entries {
		if reservedClusterNames[e.Cluster] {
			continue
		}
		known[e.Cluster] = true
		if start.IsZero() || e.FirstSeen.Before(start) {
			start = e.FirstSeen
		}
		if e.Cluster == cluster && e.LastSeen.After(last) {
			last = e.LastSeen
		}
	}
	if seen.state != seenLedger || len(known) == 0 {
		return absentClusterClause + "; this director keeps no record of the clusters it has seen; `marvel config` lists the cluster names; " + sent
	}
	if !last.IsZero() {
		return fmt.Sprintf("this director last saw cluster %q at %s (%s ago), so the name is probably right and the cluster may be down; %s",
			cluster, last.UTC().Format(time.RFC3339), humanAge(seen.now.Sub(last)), sent)
	}
	names := make([]string, 0, len(known))
	for c := range known {
		names = append(names, c)
	}
	sort.Strings(names)
	list := strings.Join(names, ", ")
	if len(names) > seenClusterListCap {
		list = strings.Join(names[:seenClusterListCap], ", ") + fmt.Sprintf(" and %d more", len(names)-seenClusterListCap)
	}
	return fmt.Sprintf("%s; not seen by this director since %s (the start of its record); clusters seen by this director: %s; %s",
		absentClusterClause, start.UTC().Format(time.RFC3339), list, sent)
}

// readSeen reads the ask ledger's hub principals for the refusal text. It only
// reads, and a failed read is carried into the text, never hidden.
func (g *globalTier) readSeen(ctx context.Context) *seenView {
	v := &seenView{now: time.Now()}
	if g.local == nil {
		return v
	}
	v.entries, v.state, v.err = readGlobalSeen(ctx, g.local)
	return v
}

// noGlobalPresenceErr is the R-92 liveness refusal at the global tier. The
// subject here is fully determined by the address, so the only resolution
// question left is whether anyone is alive to consume it; zero live records
// refuses before publish rather than storing a message no session filters.
// noGlobalPresenceErr states the refusal and nothing beyond what the scan
// established. Every branch refuses; they differ only in what they claim.
func noGlobalPresenceErr(addr, prefix string, scan presenceScan, seen *seenView) error {
	return &presenceRefusalErr{err: noGlobalPresenceText(addr, prefix, scan, seen), unreadable: scan.Unreadable > 0}
}

// seenView is what the send path read of the ask ledger's hub principals, for
// the wrong-cluster-name refusal (R-92, O3 of the cluster-address rulings). A
// nil view means the ledger was not consulted.
type seenView struct {
	state   seenState
	entries map[string]globalEntry
	err     error
	now     time.Time
}

func noGlobalPresenceText(addr, prefix string, scan presenceScan, seen *seenView) error {
	const refused = "no session would consume this send, so it is refused rather than stored on a subject nobody reads (R-92 liveness)"
	const refusedUnestablished = "refused rather than stored on a subject nobody reads (R-92 liveness)"
	switch {
	case scan.Keys == 0:
		return fmt.Errorf("no presence record exists at all in %s: the bucket is empty, so no session of any kind has registered. %s for %s", globalPresenceBucket, refused, addr)
	case scan.TeamMatched == 0:
		return fmt.Errorf("nothing is registered under %q in %s for %s, though %d other presence key(s) exist; %s. %s", teamScope(prefix), globalPresenceBucket, addr, scan.Keys, unknownClusterClause(clusterOf(addr), seen), refused)
	case scan.Matched == 0:
		return fmt.Errorf("the cluster is live (%d key(s) under %q in %s) but nothing matches %q for %s; the role is wrong, or that seat is down. %s", scan.TeamMatched, teamScope(prefix), globalPresenceBucket, prefix, addr, refused)
	case scan.Unreadable > 0:
		// The finding-188 case: rows were there and could not be used, which
		// is what a dropped leaf or an expiring credential looks like from
		// here. Not a report that the recipient is absent.
		return fmt.Errorf("%d presence record(s) match %q in %s for %s but none could be read (%d unreadable), so whether %s is live was NOT established; this is not a report that it is absent. %s",
			scan.Matched, prefix, globalPresenceBucket, addr, scan.Unreadable, addr, refusedUnestablished)
	default:
		return fmt.Errorf("no live presence for %s in %s; %s", addr, globalPresenceBucket, refused)
	}
}

// globalTier is the attached hub context: the domain-qualified JetStream
// handle, the presence bucket, and this session's durable on its own inbox
// stream.
type globalTier struct {
	// violations is the connection's record of publish permission violations,
	// shared with the Bus (nil in a tier built without one).
	violations *violationRing

	// saved is the last complete roster read, for a cue whose read is late
	// (saved_roster.go).
	saved savedRoster

	// selfPut is the unix second of the ts in the last presence row this session
	// tried to write, which the watch's self check compares with the row it reads
	// back.
	selfPut atomic.Int64

	// dh counts the global durable's rebuilds (durablehealth.go).
	dh durableHealth

	cfg      globalConfig
	js       jetstream.JetStream
	local    jetstream.JetStream // the local tier on the same connection
	kv       jetstream.KeyValue
	consumer jetstream.Consumer

	// handled is the bus's handled-mode state, nil when the mode is off.
	handled *handledState

	// expiry holds the once-per-gap state of expiredUnread (expiry.go).
	expiry expiryWatch

	// forFilter drops mail whose FOR line names a seat other than this one; nil when
	// DIRECTOR_FOR_FILTER is not 1 (forfilter.go).
	forFilter *forFilter
	// noticed holds the ids of the messages whose off-roster notice this shim has
	// sent (forfilter.go noticeOnce); noticeSent counts the notices it published.
	noticed    noticeMemo
	noticeSent atomic.Int64

	// cueDrop is the cue count's last peek for a durable position
	// (cue_filter.go).
	cueDrop cueFilterCache
	// drainDrop is the drain's own stored count (drain.go), apart from the cue's: the
	// two key on different figures (director#733).
	drainDrop cueFilterCache
	// cueDoubts counts, for the cue's poll only (not the presence beat), each time leaveOutDroppedIn met a
	// doubt and counted mail it could not rule out (cue_filter.go).
	cueDoubts cueDoubts

	// forDrops counts messages dropForeign has dropped, so a pull that came
	// back empty only because it dropped can go on to the mail behind them.
	forDrops atomic.Int64

	// floorWhy is why the seat's earlier hub position could not be read at
	// attach, empty when it was read or there was none. Reported once with
	// resumedFrom.
	floorWhy string

	// resumedFrom is the seat ack floor the durable was created after, 0 when
	// it read from the start or bound an existing durable. Reported once by
	// the bus.
	resumedFrom uint64

	// floorFrom says whose ack floor resumedFrom is: this seat's own earlier
	// durable, or its predecessor's. Zero when there was no floor.
	floorFrom floorSource

	// freshHead is true when the durable was created at the stream head
	// because the seat has no earlier durable. skipped is how many messages
	// the stream held for the seat's inbox up to headSeq, the stream's last
	// sequence when it was read, and skippedKnown is false when the credential
	// could not read it (the durable then starts at the head by policy).
	freshHead bool
	// waiting is the mail a sole seat found here at its start (adopt.go).
	waiting      int
	earlier      []earlierInst // instances the earlier-durable probe found
	startNote    string        // set when DIRECTOR_START chose where the durable began
	startLine    string        // set with startNote: the one-line "global start: ..." form of the same start
	earlierVia   string        // how the probe matched an earlier instance: "on the hub" or "by local name only"; empty when not read
	probeErr     error         // set when the head start was taken because the earlier-durable probe errored
	skipped      uint64
	firstSeq     uint64
	headSeq      uint64
	skippedKnown bool

	// mu guards consumer (read it through cons) and the fields below. acked is the highest hub stream sequence
	// this session has acked on its durable, or the seat floor it resumed
	// after; a recreated durable resumes after it, so a loss does not replay
	// mail already read. notice is a recreate the caller has not been told
	// about yet.
	mu      sync.Mutex
	acked   uint64
	notice  string
	checked time.Time // last time the durable's existence was confirmed
	// unheard is why an empty pull does not show an empty inbox, from the last
	// time the hub was asked; "" when there is no such reason. It stays across
	// the polls between two asks, and a pulled message clears it.
	unheard string
	// silent is why the last wait could not ask the hub at all (deaf_seat.go).
	silent string

	// lookup is a test seam for the hub lookup of the durable; nil in
	// production (lookupConsumer).
	lookup func(ctx context.Context, durable string) error

	// testAfterAck is a test seam run right after the global ack, as the local
	// receive's is; nil in production.
	testAfterAck func(ctx context.Context)
}

// attachGlobal builds the second JetStream context over the SAME connection
// and binds this session's inbox durable. The hub stream and the bucket must
// already exist: provisioning is the hub operator's job, and a bare hub is the
// finding-166 failure at the global tier, so a missing one is reported as
// unprovisioned rather than created here.
func attachGlobal(ctx context.Context, nc *nats.Conn, cfg globalConfig, agentID, instance string) (*globalTier, error) {
	js, err := jetstream.NewWithDomain(nc, cfg.Domain)
	if err != nil {
		return nil, fmt.Errorf("global JetStream domain %q: %w", cfg.Domain, err)
	}
	kv, err := js.KeyValue(ctx, globalPresenceBucket)
	if err != nil {
		return nil, fmt.Errorf("global presence bucket %s in domain %q: %w (%s)", globalPresenceBucket, cfg.Domain, err, hubHint(cfg))
	}
	local, err := jetstream.New(nc)
	if err != nil {
		return nil, fmt.Errorf("local JetStream: %w", err)
	}
	g := &globalTier{cfg: cfg, js: js, local: local, kv: kv}
	if err := g.ensureConsumer(ctx, agentID, instance); err != nil {
		return nil, err
	}
	return g, nil
}

// ensureConsumer creates or rebinds this session's durable on the hub stream
// at attach. Binding an existing durable keeps its position, and the ack floor
// it reports seeds acked. A new durable resumes after the highest ack floor
// among this seat's departed durables on the stream (no live presence row for
// their instance), the same rule as the local inbox, so a reconnect does not
// replay the stream; with none, it reads everything the stream holds. The seat
// is matched by name prefix and filter subject: every supervisor of a cluster
// filters on the same role inbox, so the prefix keeps one seat's position from
// moving another's (fan-out stays per session).
func (g *globalTier) ensureConsumer(ctx context.Context, agentID, instance string) error {
	durable := globalDurable(agentID, instance)
	if cons, err := g.js.Consumer(ctx, g.cfg.streamName(), durable); err == nil {
		g.setConsumer(cons)
		if info := cons.CachedInfo(); info != nil {
			g.noteAcked(info.AckFloor.Stream)
		}
		g.mu.Lock()
		g.checked = time.Now()
		g.mu.Unlock()
		return nil
	}
	if spec := startFromEnv(); spec.set() && !(spec.mode == startHead && g.cfg.resume && g.hasPosition(ctx, agentID, instance)) {
		// An explicit start replaces every lookup: the seat was told where to
		// begin, so no floor is read and the probe does not run.
		cfg := g.consumerConfig(agentID, instance, 0)
		if spec.mode == startHead {
			g.startAtHead(ctx, &cfg)
			g.startNote = fmt.Sprintf("global inbox started at the stream head because DIRECTOR_START=head: %s on stream %s", skippedPhrase(g.skipped, g.skippedKnown), g.cfg.streamName())
			g.startLine = fmt.Sprintf("global start: head (DIRECTOR_START=head; %s)", skippedPhrase(g.skipped, g.skippedKnown))
		} else {
			spec.apply(&cfg)
			g.startNote = spec.note("global")
			g.startLine = spec.line("global")
		}
		log.Printf("director-mcp: global durable for %s: %s", agentID, g.startNote)
		var from uint64
		if spec.mode == startAfter {
			from = spec.seq // a recreate resumes after the acks, seeded here
		}
		return g.createGlobalDurable(ctx, cfg, from)
	}
	floor, why := g.seatFloor(ctx, agentID, instance)
	var from floorSource
	if floor > 0 {
		from.own = true
	}
	if pf := g.predecessorFloor(ctx, agentID, instance); pf > floor {
		floor = pf
		from = floorSource{pred: predecessorID(agentID)}
	}
	if floor == 0 {
		if gf, donor := g.generationFloor(ctx, agentID, instance); gf > 0 {
			floor = gf
			from = floorSource{pred: donorAgent(donor)}
		}
	}
	g.floorFrom = from
	g.floorWhy = why
	start := uint64(0)
	if floor > 0 {
		start = floor + 1
	}
	cfg := g.consumerConfig(agentID, instance, start)
	if floor == 0 && why == "" {
		// Every lookup that could name a position answered nothing. Before the
		// durable starts at the head, make sure no durable of this seat, its
		// predecessor or an earlier generation exists at all: one that acked
		// nothing, or a live sibling's, still leaves mail this seat should see.
		found, perr := earlierDurableProbe(ctx, g, agentID, instance)
		switch {
		case perr != nil && !firstGenerationNoPredecessor(agentID):
			g.floorWhy = fmt.Sprintf("looking for earlier durables failed (%v)", perr)
		case perr != nil:
			// Only the probe failed: every position lookup answered nothing, and
			// the seat is a first generation that names no predecessor, so there
			// is no earlier seat whose unread mail a head start could drop. A
			// replay of the whole stream is the worse trade (one seat began 1675
			// messages back), so start at the head, and say so: the log and the
			// next summary carry the probe error and the count. A later
			// generation, or an id with no generation, may be a respawn whose
			// lineage was lost, so it keeps the replay (director's narrowing).
			g.probeErr = perr
			g.startAtHead(ctx, &cfg)
			log.Printf("director-mcp: global durable for %s starts at the stream head because looking for earlier durables failed (%v): %s", agentID, perr, skippedPhrase(g.skipped, g.skippedKnown))
		case !found:
			g.startAtHead(ctx, &cfg)
		case len(g.earlier) > 0:
			// An earlier instance was found: start where it started (DS6 b).
			if f, ok := g.earlierStart(ctx, agentID, &cfg); ok {
				floor = f
			}
		}
	}
	if err := g.createGlobalDurable(ctx, cfg, floor); err != nil {
		return err
	}
	if g.cfg.resume && floor > 0 {
		g.countWaiting(ctx)
	}
	return nil
}

// createGlobalDurable creates the durable from cfg and records where it began.
func (g *globalTier) createGlobalDurable(ctx context.Context, cfg jetstream.ConsumerConfig, floor uint64) error {
	cons, err := g.js.CreateOrUpdateConsumer(ctx, g.cfg.streamName(), cfg)
	if err != nil {
		return fmt.Errorf("global durable on %s: %w (%s)", g.cfg.streamName(), err, hubHint(g.cfg))
	}
	g.setConsumer(cons)
	g.resumedFrom = floor
	g.noteAcked(floor)
	if info := cons.CachedInfo(); info != nil {
		g.noteAcked(info.AckFloor.Stream)
		// As in seedExpiry: the predecessor's floor, where there is one.
		pos := info.Delivered.Stream
		if floor > 0 {
			pos = min(pos, floor)
		}
		g.expiry.seed(pos)
	}
	g.mu.Lock()
	g.checked = time.Now()
	g.mu.Unlock()
	return nil
}

// startAtHead reads the stream head once and points cfg at it, noting on g what
// was skipped. A message published after the read is delivered, never skipped.
func (g *globalTier) startAtHead(ctx context.Context, cfg *jetstream.ConsumerConfig) {
	g.freshHead = true
	g.skipped, g.firstSeq, g.headSeq, g.skippedKnown = g.headPoint(ctx)
	afterHeadRead()
	if g.skippedKnown {
		// Start where the count stopped.
		cfg.DeliverPolicy = jetstream.DeliverByStartSequencePolicy
		cfg.OptStartSeq = g.headSeq + 1
	} else {
		cfg.DeliverPolicy = jetstream.DeliverNewPolicy
	}
}

// firstGenerationNoPredecessor reports whether the seat is generation 1 of its
// replica and names no predecessor: the only seat for which a probe error
// leaves nothing earlier that a head start could skip. A link that names the
// seat itself is a restart in place, which does have an earlier session
// (director ruling 01M7R30K4C), though predecessorID returns no link for it.
func firstGenerationNoPredecessor(agentID string) bool {
	me, ok := parseGenID(agentID)
	return ok && me.gen == 1 && predecessorName() != agentID && predecessorID(agentID) == ""
}

// skippedPhrase says how many earlier messages a head start did not deliver,
// UNKNOWN when the credential could not count them, never 0.
func skippedPhrase(n uint64, known bool) string {
	if !known {
		return "an UNKNOWN number of earlier messages were not delivered"
	}
	return fmt.Sprintf("%d earlier message(s) were not delivered", n)
}

// floorSource says where a resumed position came from, for the start note.
// The zero value is no recorded source.
type floorSource struct {
	own  bool   // the seat's own earlier durable
	pred string // the predecessor's agent id, when its floor was the higher
}

// floorListTimeout bounds each lookup seatFloor makes, so a request that gets
// no reply cannot hold up attach. A var so tests can shorten it.
var floorListTimeout = 5 * time.Second

// seatFloor is the highest ack floor among this seat's departed durables on
// the hub stream, 0 when there is none. why, when set, says the position could
// not be read, so a replay is not reported as a seat with no earlier durable.
//
// It lists the hub stream's consumers first. A cluster credential may not
// (CONSUMER.NAMES and CONSUMER.LIST are outside the leaf's allow-list and
// answer "no responders", finding-006), and the error used to be dropped, so
// every reconnect replayed the global inbox from the start (aae-orc-2ro3e). On
// that error it reads the departed instances' hub durables by name instead.
func (g *globalTier) seatFloor(ctx context.Context, agentID, self string) (uint64, string) {
	prefix := "mcp_global_" + agentID + "_"
	filters := []string{g.cfg.inboxSubject()}
	liveGlobal := func(c context.Context) func(string) bool {
		return func(inst string) bool {
			if g.cfg.resume {
				return false // a floor is a read position, live or not
			}
			_, err := g.kv.Get(c, g.cfg.presenceKey(inst))
			return err == nil
		}
	}
	lctx, lcancel := context.WithTimeout(ctx, floorListTimeout)
	floor, err := seatAckFloor(lctx, g.js, g.cfg.streamName(), prefix, filters, liveGlobal(lctx))
	lcancel()
	if err == nil {
		return floor, ""
	}
	nctx, ncancel := context.WithTimeout(ctx, floorListTimeout)
	defer ncancel()
	byName, nerr := g.floorByName(nctx, agentID, self, prefix, filters, liveGlobal(nctx))
	if byName > floor {
		floor = byName
	}
	if nerr != nil && floor == 0 {
		return 0, fmt.Sprintf("listing hub consumers failed (%v), and reading them by name failed (%v)", err, nerr)
	}
	return floor, ""
}

// predecessorFloor is the highest ack floor among the durables the explicit
// predecessor left on the hub stream, 0 when there is no link or none acked
// anything. A new generation has a new agent id, so seatFloor's prefix never
// names the predecessor's durables. The link names the seat, so the live check
// is not applied: the predecessor is usually still running when its successor
// starts, and a floor that is a little stale delivers a message twice, where
// skipping the floor would replay the whole stream. A lookup that fails
// returns 0, the replay seatFloor would have done.
func (g *globalTier) predecessorFloor(ctx context.Context, agentID, self string) uint64 {
	pred := predecessorID(agentID)
	if pred == "" {
		return 0
	}
	prefix := "mcp_global_" + pred + "_"
	filters := []string{g.cfg.inboxSubject()}
	notLive := func(string) bool { return false }
	lctx, lcancel := context.WithTimeout(ctx, floorListTimeout)
	floor, err := seatAckFloor(lctx, g.js, g.cfg.streamName(), prefix, filters, nil)
	lcancel()
	if err == nil {
		return floor
	}
	nctx, ncancel := context.WithTimeout(ctx, floorListTimeout)
	defer ncancel()
	byName, _ := g.floorByName(nctx, pred, self, prefix, filters, notLive)
	return byName
}

// floorByName finds this seat's departed instances without listing the hub:
// every instance also holds a local durable under the same instance id
// (mcp_<agent>_<instance> on AGENT_INBOX), and listing local consumers is
// allowed. For each departed instance it reads mcp_global_<agent>_<instance>
// on the hub by name, which a cluster credential may, and keeps the highest
// ack floor among those filtering the seat's own subject. A live instance is
// skipped, as in seatAckFloor: a joining session does not take its live
// sibling's position.
func (g *globalTier) floorByName(ctx context.Context, agentID, self, prefix string, filters []string, live func(string) bool) (uint64, error) {
	st, err := g.local.Stream(ctx, "AGENT_INBOX")
	if err != nil {
		return 0, err
	}
	localPrefix := "mcp_" + agentID + "_"
	var floor uint64
	names := st.ConsumerNames(ctx)
	for name := range names.Name() {
		instance, ok := strings.CutPrefix(name, localPrefix)
		if !ok || instance == "" || instance == self || strings.Contains(instance, "_") || live(instance) {
			continue
		}
		cons, err := g.js.Consumer(ctx, g.cfg.streamName(), prefix+instance)
		if errors.Is(err, jetstream.ErrConsumerNotFound) {
			continue
		}
		if err != nil {
			return floor, err
		}
		info := cons.CachedInfo()
		if info == nil || !sameSubjects(filterSubjects(info.Config), filters) {
			continue
		}
		if info.AckFloor.Stream > floor {
			floor = info.AckFloor.Stream
		}
	}
	return floor, names.Err()
}

// consumerConfig is the durable's shape. start > 0 resumes at that stream
// sequence; 0 delivers everything the stream still holds.
func (g *globalTier) consumerConfig(agentID, instance string, start uint64) jetstream.ConsumerConfig {
	cfg := jetstream.ConsumerConfig{
		Durable:           globalDurable(agentID, instance),
		FilterSubject:     g.cfg.inboxSubject(),
		AckPolicy:         jetstream.AckExplicitPolicy,
		DeliverPolicy:     jetstream.DeliverAllPolicy,
		MaxDeliver:        -1,
		InactiveThreshold: globalConsumerInactive,
		AckWait:           g.cfg.AckWait,
	}
	if start > 0 {
		cfg.DeliverPolicy = jetstream.DeliverByStartSequencePolicy
		cfg.OptStartSeq = start
	}
	return cfg
}

// cons returns the current global consumer. restore replaces it, and since
// tool calls run concurrently another call may be fetching or reading state on
// it, so every reader takes it here and not from the field, as the local tier
// does with Bus.cons.
func (g *globalTier) cons() jetstream.Consumer {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.consumer
}

func (g *globalTier) setConsumer(c jetstream.Consumer) {
	g.mu.Lock()
	g.consumer = c
	g.mu.Unlock()
}

// noteAcked records an acked hub stream sequence.
func (g *globalTier) noteAcked(seq uint64) {
	g.mu.Lock()
	if seq > g.acked {
		g.acked = seq
	}
	g.mu.Unlock()
}

// takeNotice returns a pending recreate notice once, then clears it.
func (g *globalTier) takeNotice() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	n := g.notice
	g.notice = ""
	return n
}

// possiblyLost reports whether a pull error can mean the durable is gone. A
// pull on a durable the hub no longer has does not fail with
// ErrConsumerNotFound: the next-message request has no one to answer it, so
// the client reports no responders, and a durable deleted mid-pull reports
// consumer deleted. A down leaf link also reports no responders, so this only
// says the durable is worth checking, never that it is gone.
func possiblyLost(err error) bool {
	return errors.Is(err, jetstream.ErrConsumerNotFound) ||
		errors.Is(err, jetstream.ErrConsumerDeleted) ||
		errors.Is(err, nats.ErrNoResponders)
}

// recover checks, after a pull error that possiblyLost accepts, whether the
// hub still has this session's durable, and recreates it if not (restore). It
// returns true when the durable was recreated and the pull is worth retrying.
// Any other answer, including the hub being unreachable, returns false, and
// the caller reports the original error.
func (g *globalTier) recover(ctx context.Context, cause error, agentID, instance string) (bool, error) {
	if !possiblyLost(cause) {
		return false, nil
	}
	return g.restore(ctx, agentID, instance)
}

// recheck is recover for an empty pull. Across a leaf link a pull on a
// durable the hub no longer has goes unanswered, which looks exactly like an
// empty inbox (director#66). So an empty pull asks the hub about the durable,
// at most once per durableCheckEvery.
func (g *globalTier) recheck(ctx context.Context, agentID, instance string) (bool, error) {
	g.mu.Lock()
	due := time.Since(g.checked) >= durableCheckEvery
	g.mu.Unlock()
	if !due {
		return false, nil
	}
	return g.restore(ctx, agentID, instance)
}

// setUnheard records, or with "" clears, why an empty pull proves nothing.
func (g *globalTier) setUnheard(why string) {
	g.mu.Lock()
	g.unheard = why
	g.mu.Unlock()
}

func (g *globalTier) unheardNote() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.unheard
}

// untakenNote is for mail the hub counts as waiting right after a pull that got
// none. A message that arrived in between reads the same, so it says to wait
// again first.
func untakenNote(pending uint64) string {
	if pending == 0 {
		return ""
	}
	return fmt.Sprintf("%d message(s) waiting on the global inbox and this pull received none; wait again, and if it repeats, pulls are not reaching the hub or are refused, or this seat holds too many unacked messages", pending)
}

// lookupConsumer is the hub lookup of this session's durable. pending is what
// the hub counts as not yet delivered to it.
func (g *globalTier) lookupConsumer(ctx context.Context, durable string) (pending uint64, err error) {
	if g.lookup != nil {
		return 0, g.lookup(ctx, durable)
	}
	c, err := g.js.Consumer(ctx, g.cfg.streamName(), durable)
	if err != nil {
		return 0, err
	}
	return c.CachedInfo().NumPending, nil
}

// restore asks the hub whether this session's durable exists. When the hub
// answers that it does not, the durable is recreated to resume after the last
// acked sequence and a notice is queued for the caller, so the loss is
// reported rather than absorbed (R-107). It returns true only when it
// recreated the durable. A hub that cannot be asked, or that counts mail the
// pull did not get, is recorded for the empty result to say (setUnheard).
func (g *globalTier) restore(ctx context.Context, agentID, instance string) (bool, error) {
	durable := globalDurable(agentID, instance)
	// The window starts when the hub is asked, whatever it answers: a hub that
	// cannot answer is not asked again on every empty poll (as in #328 for the
	// local tier). Only a not-found rebuilds.
	g.mu.Lock()
	g.checked = time.Now()
	g.mu.Unlock()
	lctx := ctx
	if h := hubBudgetFrom(ctx); h != nil {
		var cancel context.CancelFunc
		lctx, cancel = h.callContext(ctx)
		defer cancel()
	}
	pending, err := g.lookupConsumer(lctx, durable)
	if err == nil {
		g.setUnheard(untakenNote(pending))
		return false, nil
	}
	if !errors.Is(err, jetstream.ErrConsumerNotFound) {
		if ctx.Err() == nil { // a cancelled call says nothing about the hub
			g.setUnheard(fmt.Sprintf("the hub did not answer about this session's global durable (%v), so this empty result does not show the global inbox is empty: %s", err, hubHint(g.cfg)))
		}
		return false, nil
	}
	// The recreate resumes after this session's own acks, seeded at attach
	// with the seat floor it started from. It never takes the seat floor
	// again: a sibling that ran alongside this session and has since departed
	// may have read further, and resuming after it would skip mail this
	// session never saw.
	g.mu.Lock()
	start := g.acked + 1
	resumed := g.acked > 0
	g.mu.Unlock()
	if !resumed {
		start = 0
	}
	cons, err := g.js.CreateOrUpdateConsumer(ctx, g.cfg.streamName(), g.consumerConfig(agentID, instance, start))
	if err != nil {
		ferr := fmt.Errorf("the hub has lost this session's global durable %s and recreating it failed: %w (%s)", durable, err, hubHint(g.cfg))
		g.dh.rebuildFailed(ferr)
		if ctx.Err() == nil {
			g.setUnheard(fmt.Sprintf("%v, so this empty result does not show the global inbox is empty", ferr))
		}
		return false, ferr
	}
	g.dh.rebuilt()
	g.setConsumer(cons)
	g.setUnheard("")
	msg := fmt.Sprintf("the hub had lost this session's global durable %s; it was recreated", durable)
	if resumed {
		msg += fmt.Sprintf(" to resume after stream sequence %d, so mail already read does not replay and mail sent while it was missing is delivered", start-1)
	} else {
		msg += " from the start of the stream, because this session had acked nothing on it and attached with no seat floor"
	}
	g.mu.Lock()
	g.notice = msg
	g.checked = time.Now()
	g.mu.Unlock()
	return true, nil
}

// hubHint is the one sentence worth saying whenever a hub operation fails: a
// leaf that is down and a credential that refuses the subject look identical
// from here (both are "no responders", by design, because the hub pushes the
// permission set down so the leaf refuses locally at once).
func hubHint(cfg globalConfig) string {
	return fmt.Sprintf("the hub is reached through the local broker's leaf link in domain %q; a down link and a credential that does not grant this cluster's stream both surface as no responders, and a publish the local broker refuses for lack of permission surfaces as a timeout", cfg.Domain)
}

// localRefusalPhrase says a publish was refused by the broker the shim is
// connected to, which is a permission on this cluster, not the hub or the link.
const localRefusalPhrase = "permission denied by the local broker"

// receive is the global long-poll. Two things differ from the local one, and
// both are consequences of the hub stream being SHARED: the shim is not the
// only publisher into it, and its durable can be cleaned up under a live
// session.
//
// A message this shim cannot decode is terminated and the poll carries on
// within the same budget, returning the count rather than the error. On the
// local inbox an undecodable message is a defect worth surfacing at once; on a
// hub stream that operators and scripts also publish into, one raw line would
// otherwise consume a whole poll and hide the envelope behind it. The count
// still reaches the caller, so discarding stays visible.
//
// A durable the hub no longer has (globalConsumerInactive, an operator
// removing it, or a loss whose cause is not visible from here) is recreated
// once through recover and the fetch retried, so the session does not spend
// the rest of its life reporting no responders.
func (g *globalTier) receive(ctx context.Context, timeout time.Duration, agentID, instance string) (env *Envelope, seq uint64, discarded int, err error) {
	deadline := time.Now().Add(timeout)
	rebuilt := false
	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return nil, 0, discarded, nil
		}
		e, s, poison, err := g.fetchOne(ctx, remaining)
		// A message fetchOne returns is already acked (or held), so it goes to
		// the caller even when the call was cancelled meanwhile; the context
		// ends only an empty or failed pull, as in the local receive.
		if e != nil {
			return e, s, discarded, nil
		}
		if ctx.Err() != nil {
			return nil, 0, discarded, ctx.Err()
		}
		switch {
		case err != nil && !rebuilt:
			rebuilt = true
			ok, rerr := g.recover(ctx, err, agentID, instance)
			if rerr != nil {
				return nil, 0, discarded, rerr
			}
			if !ok {
				return nil, 0, discarded, err
			}
		case err != nil:
			return nil, 0, discarded, err
		case poison:
			discarded++
		case e == nil && !rebuilt:
			// An empty pull. Across a leaf link it is also what a lost
			// durable looks like, so ask (rate-limited) before believing it.
			ok, rerr := g.recheck(ctx, agentID, instance)
			if rerr != nil {
				return nil, 0, discarded, rerr
			}
			if !ok {
				return nil, 0, discarded, nil
			}
			rebuilt = true
		default:
			return e, s, discarded, nil
		}
	}
}

// fetchOne pulls at most one message. poison reports a message that was
// terminated because it could not be decoded; a nil envelope with poison false
// is the clean empty of a spent wait.
//
// With the handled mode on the message is held ack-pending, not acked, and a
// redelivery of one already held or already in the ledger is not returned (the
// fetch goes on for the rest of the budget).
//
// A cancelled ctx ends the fetch, and a message fetched after the cancel is
// Nak'd so it is redelivered, as in the local receive.
func (g *globalTier) fetchOne(ctx context.Context, timeout time.Duration) (env *Envelope, seq uint64, poison bool, err error) {
	deadline := time.Now().Add(timeout)
	fctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	for {
		msgs, err := fetchBy(fctx, g.cons(), deadline)
		if err = fetchErr(ctx, err); err != nil {
			return nil, 0, false, err
		}
		if msgs == nil {
			return nil, 0, false, nil // the fetch context's deadline: a clean empty
		}
		skipped := false
		for m := range msgs.Messages() {
			g.setUnheard("") // whatever becomes of it, the pull worked
			if ctx.Err() != nil {
				_ = m.Nak()
				return nil, 0, false, ctx.Err()
			}
			var e Envelope
			if err := json.Unmarshal(m.Data(), &e); err != nil {
				_ = m.Term() // do not redeliver a thing we cannot parse
				return nil, 0, true, nil
			}
			if md, err := m.Metadata(); err == nil {
				seq = md.Sequence.Stream
			}
			if g.dropForeign(ctx, m, &e, seq) {
				skipped = true
				continue
			}
			if g.handled == nil {
				if al := ackLaterFrom(ctx); al != nil {
					al.hold(m, &e, "global", seq)
					if g.testAfterAck != nil {
						g.testAfterAck(ctx)
					}
					return &e, seq, false, nil
				}
				_ = m.Ack()
				g.noteAcked(seq)
				if g.testAfterAck != nil {
					g.testAfterAck(ctx)
				}
				return &e, seq, false, nil
			}
			deliver, herr := g.handled.settle(context.Background(), m, "global", &e, seq)
			if herr != nil {
				log.Printf("director-mcp: handled ledger: %v", herr)
			}
			if deliver {
				return &e, seq, false, nil
			}
			skipped = true
		}
		if ctx.Err() != nil {
			dropCancelledPull(g.js.Conn())
		}
		if err := fetchErr(ctx, msgs.Error()); err != nil {
			return nil, 0, false, err
		}
		if !skipped || time.Until(deadline) <= 0 {
			return nil, 0, false, nil
		}
	}
}

// writePresence puts this session's record into the hub bucket. It carries the
// cluster and the global role alongside the local identity, so both tiers name
// the same session and a reader can get from a global address back to the
// local id without a rename (R-06, R-79, R-94).
func (g *globalTier) writePresence(ctx context.Context, self Sender, instance string, pid int, state string) error {
	return g.writePresenceWith(ctx, self, instance, pid, state, nil)
}

// writePresenceWith is writePresence with the bus's view added to the record
// (presenceView.fields): the age of the oldest waiting message, and the cue
// state when the cue is on. nil adds nothing.
func (g *globalTier) writePresenceWith(ctx context.Context, self Sender, instance string, pid int, state string, extra func(map[string]any)) error {
	rec := map[string]any{
		"cluster":   g.cfg.Cluster,
		"role":      g.cfg.Role,
		"agent_id":  self.AgentID,
		"workspace": self.Workspace,
		"team":      self.Team,
		"instance":  instance,
		"pid":       pid,
		"state":     state,
		"ts":        time.Now().UTC().Format(time.RFC3339),
	}
	// The cluster's cluster-gone bound, stamped by whatever launched this seat
	// (cashp design section 5). Absent when nothing stamped it; the watch then
	// uses its own row.
	if v := os.Getenv("DIRECTOR_PRESENCE_LOST_AFTER"); v != "" {
		rec["lost_after"] = v
	}
	if self.StandsIn != "" {
		rec["stands_in_for"] = self.StandsIn
	}
	if extra != nil {
		extra(rec)
	}
	body, _ := json.Marshal(rec)
	// The ts is recorded before the Put, whether or not it succeeds: the watch
	// compares the row it reads back with the last write ATTEMPTED, so a tick whose
	// Put failed does not let the previous tick's row read as current.
	if ts, perr := time.Parse(time.RFC3339, rec["ts"].(string)); perr == nil {
		g.selfPut.Store(ts.Unix())
	}
	_, err := g.kv.Put(ctx, g.cfg.presenceKey(instance), body)
	return err
}

// deletePresence removes this session's row from GLOBAL_PRESENCE on an orderly
// exit (BEAT-C, sim/design/shim-timer-heartbeat.md). It mirrors writePresence;
// a failure here, or a crash that never reaches it, falls to the bucket TTL,
// which vacates a dead holder without cooperation.
func (g *globalTier) deletePresence(ctx context.Context, instance string) error {
	return g.kv.Delete(ctx, g.cfg.presenceKey(instance))
}

// records reads GLOBAL_PRESENCE and returns every record whose key starts with
// prefix. An empty prefix reads the whole bucket (the roster); a principal's
// prefix reads its live records (the liveness check).
// records returns the matched presence records and, alongside them, what the
// pass could not use. The second return is the same fix as the local tier's:
// a row that could not be fetched or parsed used to vanish, and its absence
// was then reported as the recipient's absence (finding-188). A caller that
// reports absence has to look at the scan first.
func (g *globalTier) records(ctx context.Context, prefix string) ([]map[string]any, presenceScan, error) {
	keys, err := g.kv.Keys(ctx)
	if err != nil {
		if errors.Is(err, jetstream.ErrNoKeysFound) {
			return nil, presenceScan{}, nil
		}
		return nil, presenceScan{}, err
	}
	team := teamScope(prefix)
	scan := presenceScan{Keys: len(keys)}
	var out []map[string]any
	for _, k := range keys {
		if prefix != "" && strings.HasPrefix(k, team) {
			scan.TeamMatched++
		}
		if prefix != "" && !strings.HasPrefix(k, prefix) {
			continue
		}
		if prefix == directorPresencePrefix && !isDirectorKey(k) {
			continue // under the director prefix but not a director row
		}
		scan.Matched++
		entry, err := g.kv.Get(ctx, k)
		if err != nil {
			scan.Unreadable++
			continue
		}
		var rec map[string]any
		if json.Unmarshal(entry.Value(), &rec) != nil {
			scan.Unreadable++
			continue
		}
		out = append(out, rec)
	}
	return out, scan, nil
}

// publish sends one envelope to a global address. The liveness check runs
// first, so a refusal costs nothing and stores nothing; the publish then goes
// through the domain-qualified context with Nats-Msg-Id for dedupe, exactly as
// the local tier does (R-13). The returned PubAck is the hub's own word that
// the message is stored, and the tools surface its stream and sequence,
// because a leaf-side sender cannot read the director's stream back to check.
func (g *globalTier) publish(ctx context.Context, e *Envelope, body []byte) (*jetstream.PubAck, error) {
	cluster, role, err := parseGlobalAddress(e.Recipient.Address)
	if err != nil {
		return nil, err
	}
	prefix := globalPresencePrefix(cluster, role)
	live, scan, err := g.records(ctx, prefix)
	if err != nil {
		return nil, &presenceReadErr{fmt.Errorf("reading %s: %w (%s)", globalPresenceBucket, err, hubHint(g.cfg))}
	}
	if len(live) == 0 {
		var seen *seenView
		if scan.Keys > 0 && scan.TeamMatched == 0 {
			seen = g.readSeen(ctx)
		}
		return nil, noGlobalPresenceErr(e.Recipient.Address, prefix, scan, seen)
	}
	if role == roleDirector {
		if err := oneDirectorErr(e.Recipient.Address, live, scan); err != nil {
			return nil, err
		}
	}
	msg := &nats.Msg{Subject: globalSubject(cluster, role), Data: body, Header: nats.Header{}}
	msg.Header.Set(jetstream.MsgIDHeader, e.MessageID)
	start := time.Now()
	ack, err := g.js.PublishMsg(ctx, msg)
	if err != nil {
		// A publish the local broker refused is said so, and carries no hint
		// about the link: the hint would send the diagnosis to the hub
		// (director#157, aae-orc I-927 B).
		if _, ok := g.violations.since(msg.Subject, start); ok {
			return nil, fmt.Errorf("global publish to %s (%s) failed: %s: %w", e.Recipient.Address, msg.Subject, localRefusalPhrase, g.violations.explain(msg.Subject, start, err))
		}
		// No responders and a timeout are the two shapes a refused or
		// unreachable hub takes, and both are a tool error: the send is not
		// queued, not retried, and must not read as accepted (brief 8
		// sections 1 and 4.1).
		return nil, fmt.Errorf("global publish to %s (%s) failed: %w (%s)", e.Recipient.Address, msg.Subject, err, hubHint(g.cfg))
	}
	return ack, nil
}

// preflightGlobal verifies the hub half before the harness starts: the domain
// answers, the bucket exists, and this session's own inbox stream exists. It
// creates NO consumer, so a repeated preflight leaves nothing on the hub.
func preflightGlobal(ctx context.Context, nc *nats.Conn, cfg globalConfig) error {
	js, err := jetstream.NewWithDomain(nc, cfg.Domain)
	if err != nil {
		return fmt.Errorf("global JetStream domain %q: %w", cfg.Domain, err)
	}
	// Each read has its own time, and never more than what ctx has left.
	kvCtx, kvDone := context.WithTimeout(ctx, preflightHubRequestMax)
	defer kvDone()
	if _, err := js.KeyValue(kvCtx, globalPresenceBucket); err != nil {
		return fmt.Errorf("presence bucket %s missing in domain %q: %w (%s)", globalPresenceBucket, cfg.Domain, err, hubHint(cfg))
	}
	streamCtx, streamDone := context.WithTimeout(ctx, preflightHubRequestMax)
	defer streamDone()
	if _, err := js.Stream(streamCtx, cfg.streamName()); err != nil {
		return fmt.Errorf("stream %s missing in domain %q: %w (%s)", cfg.streamName(), cfg.Domain, err, hubHint(cfg))
	}
	return nil
}

// afterHeadRead runs between the seat's read of the stream head and the
// creation of its durable. A var so a test can publish in that window.
var afterHeadRead = func() {}

// hasPosition reports that the role's last read position can be found, so the
// only live seat of it starts there and not at the head.
func (g *globalTier) hasPosition(ctx context.Context, agentID, instance string) bool {
	if f, _ := g.seatFloor(ctx, agentID, instance); f > 0 {
		return true
	}
	if g.predecessorFloor(ctx, agentID, instance) > 0 {
		return true
	}
	f, _ := g.generationFloor(ctx, agentID, instance)
	return f > 0
}

// countWaiting reads how much global mail waits at the start. Nothing is
// limited or skipped on this tier.
func (g *globalTier) countWaiting(ctx context.Context) {
	info, err := g.cons().Info(ctx)
	if err != nil {
		g.startNote = fmt.Sprintf("global inbox: the waiting count could not be read (%v)", err)
		return
	}
	g.waiting = int(info.NumPending) + info.NumAckPending
}
