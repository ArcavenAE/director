package main

// The unread reader (LR-3 slice S): for every seat durable on AGENT_INBOX,
// how much is waiting, how old the oldest waiting message is, and which shim
// revision the seat's live session runs. It is computed from the durables'
// ack floors and the stream's stored timestamps, so it touches no seat: it
// creates no consumer (the presence buckets are listed from stream info, not
// with kv.Keys, whose watcher is one), acks nothing and writes no presence row.
//
// Diagnostic, not a gate: it always exits 0 once it has printed a report.
//
// Slice M (sim/design/unread-slice-m.md, director#126) adds: live rows first
// with dead durables collapsed (M1), named states for a live seat whose durable
// is idle (M2), the global tier (M3), an age threshold (M4) and a role rollup
// (M5). All of it is still read-only.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// Stamped by scripts/build-director-mcp with -ldflags -X, so a recipe build
// names the commit it was built from and never the enclosing repository
// (finding-018). Empty in an ad hoc build.
var (
	version  string
	revision string
	channel  string
)

// shimRevision is the commit the binary was built from: the stamped revision
// when the recipe set it, else the binary's own vcs stamp (vcs.revision, with
// +dirty when vcs.modified is true), or "unknown" when the binary carries
// neither. It reads the build info and never guesses.
func shimRevision() string {
	if revision != "" {
		return revision
	}
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "unknown"
	}
	return revisionFrom(info.Settings)
}

func revisionFrom(settings []debug.BuildSetting) string {
	rev, dirty := "", false
	for _, s := range settings {
		switch s.Key {
		case "vcs.revision":
			rev = s.Value
		case "vcs.modified":
			dirty = s.Value == "true"
		}
	}
	if rev == "" {
		return "unknown"
	}
	if dirty {
		rev += "+dirty"
	}
	return rev
}

// versionLine is the one line --version prints: the stamped version and
// channel and the revision the binary was built from. An ad hoc build has no
// stamp and says so, so a reader never mistakes it for a release.
func versionLine() string {
	v, c := version, channel
	if v == "" {
		v = "devel"
	}
	if c == "" {
		c = "dev"
	}
	return fmt.Sprintf("director-mcp %s rev %s channel %s", v, shimRevision(), c)
}

// cliArgs is what the command line asked for. Anything not listed here is
// refused, rather than ignored and a live shim started (director#75).
type cliArgs struct {
	questionsArgs []string // questions: the verb and its arguments

	statusPath string // notify: the loop-status.json to read
	notifyTo   string // notify: the address to send to; "" is none configured

	mode        string // serve, preflight, version, unread, ask-reader, asks, marry
	json        bool
	ownLogin    bool          // preflight: check this seat's own login only
	all         bool          // unread: one row per durable, dead ones included (M1)
	global      bool          // unread: the hub streams; roster: the hub presence rows
	byRole      bool          // unread: one line per team and role (M5)
	olderThan   time.Duration // unread: mark rows older than this; 0 is unset (M4)
	durables    []string      // unread --global: durable names to read by name when the hub cannot be listed
	once        bool          // ask-reader: run one pass and exit
	interval    time.Duration // ask-reader: the pass interval; 0 means the 30s default
	file        string        // ask-reader: the JSON file it rewrites after each pass; marry: the input file
	help        bool          // asks: print the help text
	askID       string        // asks: report one message id and exit
	hubArgs     []string      // hub: the words after "hub" (hubuser.go)
	role        string        // dossier: TEAM/ROLE
	pred        string        // dossier: the predecessor's agent id
	predState   string        // dossier: the predecessor's state directory
	pointers    []string      // dossier: files the role keeps
	handoffPath string        // dossier: the handoff file the manifest declares
	handoffMark string        // dossier: the terminal marker the manifest declares
	lookState   string        // look: the state directory
	lookSeat    string        // look: the seat id whose inbox is read
	advSeat     string        // global-advance: the seat id, which must be the caller's own
	advTo       uint64        // global-advance: stop at this stream sequence; 0 is the head
}

const askReaderUsage = "director-mcp ask-reader [--once] [--file <path>] [--interval <duration up to 30s>]"

const dossierUsage = "director-mcp dossier --role TEAM/ROLE [--predecessor AGENT-INSTANCE] [--predecessor-state DIR] [--handoff-path PATH] [--handoff-marker TEXT] [--pointer PATH]... [--json]"

const lookUsage = "director-mcp look [--state DIR] [--seat AGENT-ID]"

// preflightUsage is the only help text the preflight's flags have.
const preflightUsage = "director-mcp [--preflight [--own-login]] (a preflight exits 75 when the bus or the hub cannot be reached or does not answer, a wrong hub domain name or a credential without this cluster's stream included; --own-login checks the seat's own login only, and exits 2 with \"login not checked\" when it has none)"

// isFlag reports arg as the flag name, with one dash or two.
func isFlag(arg, name string) bool { return arg == "--"+name || arg == "-"+name }

const unreadUsage = "director-mcp unread [--json] [--all] [--global] [--by-role] [--older-than <duration>] [--durable NAME]..."

func parseArgs(args []string) (cliArgs, error) {
	switch {
	case len(args) == 0:
		return cliArgs{mode: "serve"}, nil
	case len(args) == 1 && (args[0] == "--preflight" || args[0] == "-preflight"):
		return cliArgs{mode: "preflight"}, nil
	case len(args) == 2 && (isFlag(args[0], "preflight") && isFlag(args[1], "own-login") ||
		isFlag(args[0], "own-login") && isFlag(args[1], "preflight")):
		return cliArgs{mode: "preflight", ownLogin: true}, nil
	case len(args) == 1 && (args[0] == "--version" || args[0] == "version"):
		return cliArgs{mode: "version"}, nil
	case args[0] == "questions":
		return cliArgs{mode: "questions", questionsArgs: args[1:]}, nil
	case args[0] == "asks":
		out := cliArgs{mode: "asks"}
		idArg := false
		for _, a := range args[1:] {
			switch a {
			case "--json":
				out.json = true
			case "--all":
				out.all = true
			case "--help", "-h":
				out.help = true
			case "--id":
				idArg = true
			default:
				if idArg {
					out.askID, idArg = a, false
					continue
				}
				return cliArgs{}, fmt.Errorf("asks: unknown argument %q (usage: %s)", a, asksUsage)
			}
		}
		if idArg {
			return cliArgs{}, fmt.Errorf("asks: --id needs a message id (usage: %s)", asksUsage)
		}
		return out, nil
	case args[0] == "notify":
		return parseNotifyArgs(args[1:])
	case args[0] == "roster":
		global := len(args) == 3 && args[1] == "--global" && args[2] == "--json"
		if !global && (len(args) != 2 || args[1] != "--json") {
			return cliArgs{}, fmt.Errorf("roster: usage: %s", rosterUsage)
		}
		return cliArgs{mode: "roster", json: true, global: global}, nil
	case args[0] == "ask-reader":
		out := cliArgs{mode: "ask-reader"}
		rest := args[1:]
		for i := 0; i < len(rest); i++ {
			a := rest[i]
			value := func() (string, error) {
				if i+1 >= len(rest) {
					return "", fmt.Errorf("ask-reader: %s needs a value (usage: %s)", a, askReaderUsage)
				}
				i++
				return rest[i], nil
			}
			switch a {
			case "--once":
				out.once = true
			case "--file":
				v, err := value()
				if err != nil {
					return cliArgs{}, err
				}
				out.file = v
			case "--interval":
				v, err := value()
				if err != nil {
					return cliArgs{}, err
				}
				d, err := time.ParseDuration(v)
				if err != nil || d <= 0 || d > askPassInterval {
					return cliArgs{}, fmt.Errorf("ask-reader: --interval %q must be a positive duration of at most %s, since a pass is due at least that often (usage: %s)", v, askPassInterval, askReaderUsage)
				}
				out.interval = d
			default:
				return cliArgs{}, fmt.Errorf("ask-reader: unknown argument %q (usage: %s)", a, askReaderUsage)
			}
		}
		return out, nil
	case args[0] == "dossier":
		return parseDossierArgs(args[1:])
	case args[0] == "marry":
		if len(args) != 3 || args[1] != "--input" {
			return cliArgs{}, fmt.Errorf("marry: usage: %s", marryUsage)
		}
		return cliArgs{mode: "marry", file: args[2]}, nil
	case args[0] == "look":
		out := cliArgs{mode: "look"}
		rest := args[1:]
		for i := 0; i < len(rest); i++ {
			a := rest[i]
			if a != "--state" && a != "--seat" {
				return cliArgs{}, fmt.Errorf("look: unknown argument %q (usage: %s)", a, lookUsage)
			}
			if i+1 >= len(rest) {
				return cliArgs{}, fmt.Errorf("look: %s needs a value (usage: %s)", a, lookUsage)
			}
			i++
			if a == "--state" {
				out.lookState = rest[i]
			} else {
				out.lookSeat = rest[i]
			}
		}
		return out, nil
	case args[0] == "global-advance":
		out := cliArgs{mode: "global-advance"}
		rest := args[1:]
		for i := 0; i < len(rest); i++ {
			a := rest[i]
			switch a {
			case "--to-head":
				out.advTo = 0
			case "--help", "-h":
				out.help = true
			case "--seat", "--to":
				if i+1 >= len(rest) {
					return cliArgs{}, fmt.Errorf("global-advance: %s needs a value (usage: %s)", a, globalAdvanceUsage)
				}
				i++
				if a == "--seat" {
					out.advSeat = rest[i]
					continue
				}
				n, err := strconv.ParseUint(rest[i], 10, 64)
				if err != nil || n == 0 {
					return cliArgs{}, fmt.Errorf("global-advance: --to %q is not a stream sequence of 1 or more (usage: %s)", rest[i], globalAdvanceUsage)
				}
				out.advTo = n
			default:
				return cliArgs{}, fmt.Errorf("global-advance: unknown argument %q (usage: %s)", a, globalAdvanceUsage)
			}
		}
		return out, nil
	case args[0] == "hub":
		return cliArgs{mode: "hub", hubArgs: args[1:]}, nil
	case args[0] == "unread":
		out := cliArgs{mode: "unread"}
		rest := args[1:]
		for i := 0; i < len(rest); i++ {
			a := rest[i]
			switch {
			case a == "--json":
				out.json = true
			case a == "--all":
				out.all = true
			case a == "--global":
				out.global = true
			case a == "--by-role":
				out.byRole = true
			case a == "--durable":
				if i+1 >= len(rest) {
					return cliArgs{}, fmt.Errorf("unread: --durable needs a durable name (usage: %s)", unreadUsage)
				}
				i++
				out.durables = append(out.durables, rest[i])
			case a == "--older-than" || strings.HasPrefix(a, "--older-than="):
				v, ok := strings.CutPrefix(a, "--older-than=")
				if !ok {
					if i+1 >= len(rest) {
						return cliArgs{}, fmt.Errorf("unread: --older-than needs a duration such as 1h (usage: %s)", unreadUsage)
					}
					i++
					v = rest[i]
				}
				d, err := time.ParseDuration(v)
				if err != nil || d <= 0 {
					return cliArgs{}, fmt.Errorf("unread: --older-than %q is not a positive duration such as 1h (usage: %s)", v, unreadUsage)
				}
				out.olderThan = d
			default:
				return cliArgs{}, fmt.Errorf("unread: unknown argument %q (usage: %s)", a, unreadUsage)
			}
		}
		if len(out.durables) > 0 && !out.global {
			return cliArgs{}, fmt.Errorf("unread: --durable names hub durables, so it needs --global; refused rather than ignored (usage: %s)", unreadUsage)
		}
		return out, nil
	}
	return cliArgs{}, fmt.Errorf("unknown arguments %q (usage: %s | %s | %s | %s | %s | %s | %s); refused rather than ignored, so a typo does not start a live shim (director#75)", strings.Join(args, " "), preflightUsage, unreadUsage, asksUsage, askReaderUsage, dossierUsage, marryUsage, rosterUsage)
}

type unreadPresence struct {
	Key   string `json:"key"`
	State string `json:"state"`
	TS    string `json:"ts"`
	Rev   string `json:"rev"`

	// The durable health the shim put in its presence record (durablehealth.go).
	// Empty on a shim older than that, which then shows no state.
	durableState   string
	rebuildsOK     int64
	rebuildsFailed int64

	// What the seat says it will be handed, and the age of it (I-1248).
	self selfReport
}

type unreadDurable struct {
	Durable          string          `json:"durable"`
	AgentID          string          `json:"agent_id"`
	Instance         string          `json:"instance"`
	Filters          []string        `json:"filters"`
	Pending          uint64          `json:"pending"`
	AckPending       int             `json:"ack_pending"`
	AckFloor         uint64          `json:"ack_floor"`
	OldestSeq        uint64          `json:"oldest_unread_seq,omitempty"`
	OldestAt         string          `json:"oldest_unread_at,omitempty"`
	OldestAgeSeconds float64         `json:"oldest_unread_age_seconds,omitempty"`
	Presence         *unreadPresence `json:"presence"`
	Note             string          `json:"note,omitempty"`

	// DurableState is rebuilt (lost and recreated) or missing (lost, and the
	// last rebuild failed, or no durable on the broker for a live seat); it is
	// empty for a seat that never lost one, and for a shim older than P6. RebuildsOK and RebuildsFailed are the shim's own counts. All three
	// come from the seat's presence record, and missing is also set here when a
	// live seat has no durable. Diagnostic only: the exit code stays 0.
	DurableState   string `json:"durable_state,omitempty"`
	RebuildsOK     int64  `json:"rebuilds_ok,omitempty"`
	RebuildsFailed int64  `json:"rebuilds_failed,omitempty"`

	// Slice M. Live is presence present. State is set on live rows only:
	// reading, behind, durable-idle or reads-outside-durable (M2).
	Live          bool            `json:"live"`
	State         string          `json:"state,omitempty"`
	Created       string          `json:"created,omitempty"`
	Delivered     uint64          `json:"delivered"`
	Team          string          `json:"team,omitempty"`
	Role          string          `json:"role,omitempty"`
	Evidence      *unreadEvidence `json:"evidence,omitempty"`
	ScanTruncated bool            `json:"scan_truncated,omitempty"`
	OverThreshold bool            `json:"over_threshold,omitempty"`
	// OverBound is set on a live row whose oldest unread message is older than
	// the pending-age bound (pendingage.go). It is the reading, not a filter, so
	// --older-than does not hide it.
	OverBound bool `json:"over_bound,omitempty"`
	// ForeignBacklog is the mail the durable holds that the seat will not be
	// handed (its raw count less its own deliverable count), set where the seat
	// publishes that count. AgeState is raw-oldest, stale or age-unreadable
	// (unread_deliverable_bound.go); SelfAgeSeconds is the seat's own age.
	ForeignBacklog  uint64   `json:"foreign_backlog,omitempty"`
	AgeState        string   `json:"age_state,omitempty"`
	SelfAgeSeconds  *float64 `json:"self_age_seconds,omitempty"`
	judgedOnSeatAge bool

	created time.Time
	// roleDurable marks a row read from a `-role` durable, which mergeRoleDurables
	// folds into its seat's own-subject row.
	roleDurable bool
	pendingIDs  map[string]bool
}

// addNote appends one note to the row's, and does nothing for an empty one.
func (d *unreadDurable) addNote(note string) {
	if note == "" {
		return
	}
	if d.Note != "" {
		d.Note += "; "
	}
	d.Note += note
}

// unreadEvidence is what reclassed a durable-idle row: the pending message ids
// this session answered under its own sender.instance, and its latest such send.
type unreadEvidence struct {
	InReplyTo  []string `json:"in_reply_to"`
	LatestSent string   `json:"latest_sent"`
	// Basis says what the evidence rests on: the sender wrote its own
	// sender.instance, and nothing verified it (design section 3).
	Basis string `json:"basis"`
}

// evidenceBasis is the Basis of every reads-outside-durable row. Any process
// holding the agent's bus credentials can write any sender.instance, so the
// match is the sender's own claim, not proof.
const evidenceBasis = "sender.instance is self-asserted by the sender, not verified"

// unreadRole is one line of the role rollup (M5).
type unreadRole struct {
	Team             string         `json:"team"`
	Role             string         `json:"role"`
	Holders          int            `json:"holders"`
	Pending          uint64         `json:"pending"`
	OldestAgeSeconds float64        `json:"oldest_unread_age_seconds,omitempty"`
	States           map[string]int `json:"states"`
}

type unreadReport struct {
	Stream             string          `json:"stream"`
	ReadAt             string          `json:"read_at"`
	Durables           []unreadDurable `json:"durables"`
	Warnings           []string        `json:"warnings,omitempty"`
	OlderThan          string          `json:"older_than,omitempty"`
	OverThresholdCount int             `json:"over_threshold_count,omitempty"`
	Roles              []unreadRole    `json:"roles,omitempty"`
	// Partial marks a report read by name, not by listing (aae-orc-e6otm): it
	// holds only the rows the reader could name, and its Warnings say what it
	// could not see. It is never a count of the stream's durables.
	Partial bool `json:"partial,omitempty"`
	// SelfReported marks a report that is not a read of the stream at all: it
	// holds the oldest_pending_s each seat of another cluster wrote into its own
	// presence row, which is the only cross-cluster signal a reader without the
	// hub observer has (I-467 rec 2). Seats lists those rows.
	SelfReported bool               `json:"self_reported,omitempty"`
	Seats        []selfReportedSeat `json:"self_reported_seats,omitempty"`
	// UnreadableRows counts this cluster's presence rows the fallback could not
	// use: the get failed, the value is not JSON, or it names no agent and
	// instance. They are not seats and not an age of 0.
	UnreadableRows int `json:"unreadable_rows,omitempty"`
}

// selfReportedSeat is one seat's own presence claim. A row with no
// oldest_pending_s is Reported false and carries no age: it is not reported,
// which is not the same as an age of 0.
type selfReportedSeat struct {
	AgentID        string `json:"agent_id"`
	Instance       string `json:"instance"`
	Reported       bool   `json:"reported"`
	OldestPendingS *int64 `json:"oldest_pending_s,omitempty"`
	OverBound      bool   `json:"over_bound,omitempty"`
	PresenceTS     string `json:"presence_ts,omitempty"`
	// AgeState is stale or age-unreadable. A self-reported seat has no foreign
	// count: no shim writes a raw count to its presence row, so the reader has
	// nothing to subtract the deliverable count from.
	AgeState string `json:"age_state,omitempty"`
}

// The live states (M2).
const (
	stateReading      = "reading"
	stateBehind       = "behind"
	stateDurableIdle  = "durable-idle"
	stateReadsOutside = "reads-outside-durable"
)

// unreadIdleWindow is how long a live session's durable may exist, from its
// Created, delivering nothing with mail waiting, before it is named
// durable-idle (ruling 3, default 10m). unreadScanCap bounds the reply scan:
// at most this many messages per stream per run, newest first. Variables so
// tests can shorten them.
var (
	unreadIdleWindow = 10 * time.Minute
	unreadScanCap    = 2000
)

// quietKeys lists a bucket's live keys without creating a consumer. kv.Keys
// opens a watcher, which is an ephemeral consumer on the bucket's stream, so
// it reads the stream's subject list from stream info and drops the keys whose
// latest entry is a delete or purge marker (Get reports those as not found).
// It returns no error for an empty bucket.
func quietKeys(ctx context.Context, js jetstream.JetStream, bucket string, kv jetstream.KeyValue) ([]string, error) {
	return quietKeysUnder(ctx, js, bucket, kv, "")
}

// keyRead is one key a stream-info subject filter named, with the one get made
// for it: the entry, or the error that get returned (not found for a key whose
// latest entry is a delete or purge marker).
type keyRead struct {
	key   string
	entry jetstream.KeyValueEntry
	err   error
}

// readKeysUnder names the keys that start with keyPrefix from the stream info
// of the bucket's stream, by a subject filter, so a reader that may see one
// cluster's presence asks for nothing else. It makes one get per key and
// returns each result in key order, so a caller that needs the entry does not
// get the key a second time.
func readKeysUnder(ctx context.Context, js jetstream.JetStream, bucket string, kv jetstream.KeyValue, keyPrefix string) ([]keyRead, error) {
	stream, err := js.Stream(ctx, "KV_"+bucket)
	if err != nil {
		return nil, err
	}
	prefix := "$KV." + bucket + "."
	info, err := stream.Info(ctx, jetstream.WithSubjectFilter(prefix+keyPrefix+">"))
	if err != nil {
		return nil, err
	}
	var keys []string
	for subj := range info.State.Subjects {
		keys = append(keys, strings.TrimPrefix(subj, prefix))
	}
	sort.Strings(keys)
	reads := make([]keyRead, 0, len(keys))
	for _, k := range keys {
		e, err := kv.Get(ctx, k)
		reads = append(reads, keyRead{key: k, entry: e, err: err})
	}
	return reads, nil
}

// quietKeysUnder is quietKeys limited to the keys that start with keyPrefix.
func quietKeysUnder(ctx context.Context, js jetstream.JetStream, bucket string, kv jetstream.KeyValue, keyPrefix string) ([]string, error) {
	reads, err := readKeysUnder(ctx, js, bucket, kv, keyPrefix)
	if err != nil {
		return nil, err
	}
	var keys []string
	for _, r := range reads {
		if errors.Is(r.err, jetstream.ErrKeyNotFound) {
			continue
		}
		keys = append(keys, r.key)
	}
	return keys, nil
}

// readUnread builds the local report. Its only calls are reads: consumer and
// stream info, stored-message gets, and presence key reads.
func readUnread(ctx context.Context, js jetstream.JetStream, now time.Time) (unreadReport, error) {
	r := unreadReport{Stream: "AGENT_INBOX", ReadAt: now.UTC().Format(time.RFC3339)}
	stream, err := js.Stream(ctx, "AGENT_INBOX")
	if err != nil {
		return r, fmt.Errorf("stream AGENT_INBOX: %w", err)
	}
	presence := map[string]unreadPresence{} // by agent id + "." + instance
	if kv, err := js.KeyValue(ctx, "AGENT_STATE"); err != nil {
		r.Warnings = append(r.Warnings, "presence bucket AGENT_STATE unreadable: "+err.Error()+"; presence below is NOT established")
	} else {
		keys, err := quietKeys(ctx, js, "AGENT_STATE", kv)
		if err != nil {
			r.Warnings = append(r.Warnings, "presence keys unreadable: "+err.Error()+"; presence below is NOT established")
		}
		for _, k := range keys {
			parts := strings.Split(k, ".") // presence.<team>.<id>.<instance>
			if len(parts) != 4 || parts[0] != "presence" {
				continue
			}
			p := unreadPresence{Key: k}
			if e, err := kv.Get(ctx, k); err == nil {
				var rec map[string]any
				if json.Unmarshal(e.Value(), &rec) == nil {
					p.State, _ = rec["state"].(string)
					p.TS, _ = rec["ts"].(string)
					p.Rev, _ = rec["rev"].(string)
					p.self.readSelfReport(rec)
					p.durableState, _ = rec["durable_state"].(string)
					if v, ok := rec["rebuilds_ok"].(float64); ok {
						p.rebuildsOK = int64(v)
					}
					if v, ok := rec["rebuilds_failed"].(float64); ok {
						p.rebuildsFailed = int64(v)
					}
				}
			}
			presence[parts[2]+"."+parts[3]] = p
		}
	}
	local := func(name string) (string, bool) {
		if !strings.HasPrefix(name, "mcp_") || strings.HasPrefix(name, "mcp_global_") {
			return "", false
		}
		return strings.TrimPrefix(name, "mcp_"), true
	}
	readDurables(ctx, stream, local, presence, true, now, &r)
	mergeRoleDurables(&r)
	addMissingDurables(presence, &r)
	classify(ctx, []jetstream.Stream{stream}, now, &r)
	sortDurables(&r)
	return r, nil
}

// durableRow is the part of a durable's row that one consumer info and the
// presence map decide: counts, filters, who holds it and whether it is live.
// The oldest unread message and the live state need more reads and are added by
// the caller that is allowed them.
func durableRow(info *jetstream.ConsumerInfo, rest string, presence map[string]unreadPresence, withRev bool) unreadDurable {
	d := unreadDurable{
		Durable:    info.Name,
		Pending:    info.NumPending + uint64(info.NumAckPending),
		AckPending: info.NumAckPending,
		AckFloor:   info.AckFloor.Stream,
		Filters:    info.Config.FilterSubjects,
		Delivered:  info.Delivered.Consumer,
		created:    info.Created,
	}
	if !info.Created.IsZero() {
		d.Created = info.Created.UTC().Format(time.RFC3339)
	}
	if len(d.Filters) == 0 && info.Config.FilterSubject != "" {
		d.Filters = []string{info.Config.FilterSubject}
	}
	// <agent>_<instance>: the instance is a ULID and carries no "_",
	// so the last "_" splits it from an agent id that may.
	if i := strings.LastIndex(rest, "_"); i > 0 {
		d.AgentID, d.Instance = rest[:i], rest[i+1:]
	} else {
		d.AgentID = rest
	}
	// A role holder's second durable, `<instance>-role`, is the same session.
	if inst, cut := strings.CutSuffix(d.Instance, "-role"); cut {
		d.Instance, d.roleDurable = inst, true
	}
	d.Team, d.Role = teamAndRole(d.AgentID, d.Filters)
	if p, ok := presence[d.AgentID+"."+d.Instance]; ok {
		pp := p
		d.Presence = &pp
		d.Live = true
		d.DurableState, d.RebuildsOK, d.RebuildsFailed = pp.durableState, pp.rebuildsOK, pp.rebuildsFailed
		if withRev && pp.Rev == "" {
			d.Note = "presence carries no rev: the seat runs a shim older than LR-3"
		}
	} else {
		d.Note = "no presence: this durable belongs to a session that is not live"
	}
	return d
}

// readDurables appends one row per durable that name accepts, with its pending
// count, ack floor, oldest unread message and presence. name returns the
// <agent>_<instance> part of an accepted durable name. withRev says whether
// presence on this tier carries a rev at all (the hub's does not).
func readDurables(ctx context.Context, stream jetstream.Stream, name func(string) (string, bool), presence map[string]unreadPresence, withRev bool, now time.Time, r *unreadReport) {
	lister := stream.ListConsumers(ctx)
	for info := range lister.Info() {
		rest, ok := name(info.Name)
		if !ok {
			continue
		}
		d := durableRow(info, rest, presence, withRev)
		brokerNow := brokerClock(info, now)
		var ageNote, idleNote string
		if d.Pending > 0 {
			// The first message the durable has not acked: after its ack floor,
			// and never before where a resumed durable started.
			start := d.AckFloor + 1
			if info.Config.OptStartSeq > start {
				start = info.Config.OptStartSeq
			}
			for _, subj := range d.Filters {
				m, err := stream.GetMsg(ctx, start, jetstream.WithGetMsgSubject(subj))
				if err != nil {
					if !errors.Is(err, jetstream.ErrMsgNotFound) {
						r.Warnings = append(r.Warnings, fmt.Sprintf("%s: oldest unread on %s unreadable: %v", d.Durable, subj, err))
					}
					continue
				}
				if d.OldestSeq == 0 || m.Sequence < d.OldestSeq {
					d.OldestSeq = m.Sequence
					d.OldestAt = m.Time.UTC().Format(time.RFC3339)
					d.OldestAgeSeconds, ageNote = ageOnBrokerClock(brokerNow, now, m.Time)
				}
			}
		}
		d.addNote(ageNote)
		if d.Live {
			d.State, idleNote = liveState(d, brokerNow, now)
			d.addNote(idleNote)
			if d.State == stateDurableIdle {
				d.pendingIDs = pendingIDs(ctx, stream, d, info.Config.OptStartSeq, r)
			}
		}
		r.Durables = append(r.Durables, d)
	}
	if err := lister.Err(); err != nil {
		r.Warnings = append(r.Warnings, "consumer listing incomplete: "+err.Error())
	}
}

// mergeRoleDurables folds each `-role` durable's row into the row of the same
// seat and instance, so a role holder is one row as it was when one durable read
// both subjects: pending and ack-pending add, the filters join, the oldest
// unread is the older of the two, and the state is the more urgent of the two
// (durable-idle over behind over reading). A role durable with no own-subject
// row beside it (the own one is gone) stays as its own row.
func mergeRoleDurables(r *unreadReport) {
	rank := func(s string) int {
		switch s {
		case stateDurableIdle:
			return 2
		case stateBehind:
			return 1
		}
		return 0
	}
	own := map[string]int{}
	for i, d := range r.Durables {
		if !d.roleDurable {
			own[d.AgentID+"."+d.Instance] = i
		}
	}
	folded := map[int]bool{}
	for j, d := range r.Durables {
		i, ok := own[d.AgentID+"."+d.Instance]
		if !d.roleDurable || !ok {
			continue
		}
		folded[j] = true
		o := &r.Durables[i]
		o.Pending += d.Pending
		o.AckPending += d.AckPending
		o.Filters = append(append([]string(nil), o.Filters...), d.Filters...)
		if d.OldestSeq != 0 && (o.OldestSeq == 0 || d.OldestSeq < o.OldestSeq) {
			o.OldestSeq, o.OldestAt, o.OldestAgeSeconds = d.OldestSeq, d.OldestAt, d.OldestAgeSeconds
		}
		if rank(d.State) > rank(o.State) {
			o.State, o.pendingIDs = d.State, d.pendingIDs
		}
		if strings.Contains(d.Note, idleReaderClockNote) && !strings.Contains(o.Note, idleReaderClockNote) {
			o.addNote(idleReaderClockNote)
		}
		o.Team, o.Role = teamAndRole(o.AgentID, o.Filters)
	}
	merged := make([]unreadDurable, 0, len(r.Durables))
	for j, d := range r.Durables {
		if !folded[j] {
			merged = append(merged, d)
		}
	}
	r.Durables = merged
}

// addMissingDurables adds a row, durable_state missing, for each seat whose
// presence is live on the local broker but which has no durable on AGENT_INBOX:
// a lost durable has no consumer to list, so it would otherwise show nothing.
// It adds nothing when the consumer listing was incomplete, since a durable not
// listed is then not known to be gone. Local tier only: the hub keeps one stream
// per cluster, so a durable absent from one stream says nothing about the seat.
func addMissingDurables(presence map[string]unreadPresence, r *unreadReport) {
	for _, w := range r.Warnings {
		if strings.HasPrefix(w, "consumer listing incomplete") || strings.HasPrefix(w, "presence ") {
			return
		}
	}
	have := map[string]bool{}
	for _, d := range r.Durables {
		have[d.AgentID+"."+d.Instance] = true
	}
	for key, p := range presence {
		if have[key] {
			continue
		}
		i := strings.LastIndex(key, ".")
		if i <= 0 {
			continue
		}
		pp := p
		d := unreadDurable{
			AgentID: key[:i], Instance: key[i+1:], Presence: &pp, Live: true,
			DurableState: durableMissing, RebuildsOK: pp.rebuildsOK, RebuildsFailed: pp.rebuildsFailed,
			Note: "presence is live but the broker has no durable for this seat",
		}
		d.Team, _ = teamAndRole(d.AgentID, nil)
		r.Durables = append(r.Durables, d)
	}
}

// brokerClock is the broker's time as the consumer info reports it. A variable
// so a test that simulates passing time by advancing the reader's clock can say
// the broker agrees with it; nothing in the program reassigns it.
var brokerClock = func(info *jetstream.ConsumerInfo, _ time.Time) time.Time { return info.TimeStamp }

// ageOnBrokerClock ages a stored message as the broker's clock (the consumer
// info TimeStamp) minus the message's stored time, so a reader host with a
// skewed clock does not misreport how old the mail is. Where the server leaves
// the time zero it falls back to the reader's clock and returns a note saying
// so, for the row.
func ageOnBrokerClock(brokerNow, readerNow, stored time.Time) (float64, string) {
	if brokerNow.IsZero() {
		return readerNow.Sub(stored).Seconds(), "age uses the reader clock: the broker gave no consumer info time"
	}
	return brokerNow.Sub(stored).Seconds(), ""
}

// idleReaderClockNote is what a row says when its durable-idle window was
// timed on the reader's clock.
const idleReaderClockNote = "idle window uses the reader clock: the broker gave no consumer info time"

// liveState names a live row (M2). The anchor is the durable's Created: the
// per-session durable is made at shim start, while presence is renewed on a
// timer and says nothing about whether the seat reads (R-56). With mail
// waiting and nothing delivered since a Created older than the window, the
// row is durable-idle, the alarming default; only evidence lifts it (classify).
// Created is a broker time, so the window runs to the broker's clock, as the
// age does. Where the server leaves that zero it runs to the reader's clock and
// the returned note says so, for the row.
func liveState(d unreadDurable, brokerNow, readerNow time.Time) (string, string) {
	if d.Pending == 0 {
		return stateReading, ""
	}
	if d.Delivered != 0 || d.created.IsZero() {
		return stateBehind, ""
	}
	end, note := brokerNow, ""
	if end.IsZero() {
		end, note = readerNow, idleReaderClockNote
	}
	if end.Sub(d.created) >= unreadIdleWindow {
		return stateDurableIdle, note
	}
	return stateBehind, note
}

// pendingIDs walks the durable's filter subjects from its first unacked
// sequence to the end of the stream and returns the message ids found. The set
// comes from the floor, not from Created, so a resumed durable's older pending
// mail is in it.
func pendingIDs(ctx context.Context, stream jetstream.Stream, d unreadDurable, optStart uint64, r *unreadReport) map[string]bool {
	ids := map[string]bool{}
	start := d.AckFloor + 1
	if optStart > start {
		start = optStart
	}
	for _, subj := range d.Filters {
		seq := start
		for n := uint64(0); n <= d.Pending; n++ {
			m, err := stream.GetMsg(ctx, seq, jetstream.WithGetMsgSubject(subj))
			if err != nil {
				if !errors.Is(err, jetstream.ErrMsgNotFound) {
					r.Warnings = append(r.Warnings, fmt.Sprintf("%s: pending set on %s unreadable: %v", d.Durable, subj, err))
				}
				break
			}
			var e Envelope
			if json.Unmarshal(m.Data, &e) == nil && e.MessageID != "" {
				ids[e.MessageID] = true
			}
			seq = m.Sequence + 1
		}
	}
	return ids
}

// sentReply is one envelope a session sent that answers another message.
type sentReply struct {
	inReplyTo string
	at        time.Time
}

// replyScan is one capped, newest-first pass over a stream: the replies found,
// keyed by sender.instance, how far back it reached, and whether the cap cut it
// short.
type replyScan struct {
	byInstance map[string][]sentReply
	oldest     time.Time
	truncated  bool
}

// scanReplies reads a stream newest first, by sequence, until a message older
// than since, the start of the stream, or the cap. Read-only: GetMsg by
// sequence. A message with no sender.instance is never kept, so a sender that
// names only the agent (a shim before part E1, a sibling, a send-only process)
// can never stand as evidence for a session. sender.session is the harness
// session UUID, a different identifier, and is never read here (director#196).
func scanReplies(ctx context.Context, stream jetstream.Stream, since time.Time) (replyScan, error) {
	out := replyScan{byInstance: map[string][]sentReply{}}
	info, err := stream.Info(ctx)
	if err != nil {
		return out, err
	}
	first, last := info.State.FirstSeq, info.State.LastSeq
	n := 0
	for seq := last; seq >= first && seq > 0; seq-- {
		if n >= unreadScanCap {
			out.truncated = true
			break
		}
		n++
		m, err := stream.GetMsg(ctx, seq)
		if err != nil {
			if errors.Is(err, jetstream.ErrMsgNotFound) {
				continue // deleted or expired: a gap, not an end
			}
			return out, err
		}
		if m.Time.Before(since) {
			break
		}
		out.oldest = m.Time
		var e Envelope
		if json.Unmarshal(m.Data, &e) != nil || e.Sender.Instance == "" || e.InReplyTo == "" {
			continue
		}
		out.byInstance[e.Sender.Instance] = append(out.byInstance[e.Sender.Instance], sentReply{inReplyTo: e.InReplyTo, at: m.Time})
	}
	return out, nil
}

// classify reclasses a durable-idle row as reads-outside-durable when this
// session, since its durable's Created, sent a reply naming a message still
// pending on that durable (M2). The streams are scanned once per run, back to
// the earliest Created among the idle rows. A row whose window the capped scan
// did not reach stays durable-idle and says scan_truncated.
func classify(ctx context.Context, streams []jetstream.Stream, now time.Time, r *unreadReport) {
	var since time.Time
	for _, d := range r.Durables {
		if d.State == stateDurableIdle && (since.IsZero() || d.created.Before(since)) {
			since = d.created
		}
	}
	if since.IsZero() {
		return
	}
	var scans []replyScan
	for _, s := range streams {
		sc, err := scanReplies(ctx, s, since)
		if err != nil {
			r.Warnings = append(r.Warnings, fmt.Sprintf("reply scan of %s incomplete: %v; no idle row is reclassed from it", s.CachedInfo().Config.Name, err))
			sc.truncated = true
		}
		scans = append(scans, sc)
	}
	for i := range r.Durables {
		d := &r.Durables[i]
		if d.State != stateDurableIdle {
			continue
		}
		var matched []string
		var latest time.Time
		truncated := false
		for _, sc := range scans {
			if sc.truncated && (sc.oldest.IsZero() || !sc.oldest.Before(d.created)) {
				truncated = true
			}
			for _, rep := range sc.byInstance[d.Instance] {
				if rep.at.Before(d.created) || !d.pendingIDs[rep.inReplyTo] {
					continue
				}
				matched = append(matched, rep.inReplyTo)
				if rep.at.After(latest) {
					latest = rep.at
				}
			}
		}
		if truncated {
			d.ScanTruncated = true
			continue
		}
		if len(matched) == 0 {
			continue
		}
		sort.Strings(matched)
		matched = dedupe(matched)
		d.State = stateReadsOutside
		d.Evidence = &unreadEvidence{InReplyTo: matched, LatestSent: latest.UTC().Format(time.RFC3339), Basis: evidenceBasis}
	}
}

func dedupe(sorted []string) []string {
	out := sorted[:0]
	for i, s := range sorted {
		if i == 0 || s != sorted[i-1] {
			out = append(out, s)
		}
	}
	return out
}

// instanceSuffix is the replica suffix a cast adds to an agent id (-g9-9).
var instanceSuffix = regexp.MustCompile(`-g\d+-\d+$`)

// teamAndRole reads a row's team and role from its filter subjects: the team
// from agent.<ws>.<team>.<id>.inbox (or global.<cluster>.<role>.inbox, where
// the cluster stands in for the team), the role from a role.<role>.inbox
// filter. A durable with no role filter takes its role from the agent id, the
// replica suffix and a leading "<team>-" removed (M5).
// The unread view has the exposure the ask ledger closes in rollupKey: a local
// team named "global", or a cluster named like a local team, shares a key with
// the global party. It is left as it is here; the ledger is the one that rolls
// parties up across tiers.
func teamAndRole(agent string, filters []string) (team, role string) {
	for _, f := range filters {
		p := strings.Split(f, ".")
		switch {
		case len(p) == 6 && p[0] == "agent" && p[3] == "role":
			team, role = p[2], p[4]
		case len(p) == 5 && p[0] == "agent" && team == "":
			team = p[2]
		case len(p) == 4 && p[0] == "global":
			team, role = p[1], p[2]
		case len(p) == 3 && p[0] == "global" && p[1] == roleDirector:
			team, role = globalTeam, roleDirector
		}
	}
	if role == "" {
		role = strings.TrimPrefix(instanceSuffix.ReplaceAllString(agent, ""), team+"-")
	}
	return team, role
}

// sortDurables puts oldest unread first; durables with nothing waiting after,
// by name.
func sortDurables(r *unreadReport) {
	sort.SliceStable(r.Durables, func(i, j int) bool {
		a, b := r.Durables[i], r.Durables[j]
		if (a.OldestSeq != 0) != (b.OldestSeq != 0) {
			return a.OldestSeq != 0
		}
		if a.OldestSeq != b.OldestSeq {
			return a.OldestSeq < b.OldestSeq
		}
		return a.Durable < b.Durable
	})
}

// holdsUnreadMail selects the live rows whose oldest unread message counts
// toward an age check: a live row in behind or durable-idle with mail waiting.
// applyThreshold and applyBound both select through it, so a change to what
// counts is made once. Reads-outside-durable rows are never selected, since
// their pending mail was answered and is not unread mail. State is set only on
// a live row, and OldestSeq only when mail is pending (which a reading row is
// not), so the live check is stated for the reader and does not change which
// rows pass.
func holdsUnreadMail(row *unreadDurable) bool {
	return row.Live && (row.State == stateBehind || row.State == stateDurableIdle) &&
		row.OldestSeq != 0
}

// applyThreshold marks each behind or durable-idle row whose oldest unread
// message is older than d (M4). reads-outside-durable rows are never counted.
// It changes the report only; the exit code stays 0 (ADR-007).
func applyThreshold(r *unreadReport, d time.Duration) {
	if d <= 0 {
		return
	}
	r.OlderThan = d.String()
	r.OverThresholdCount = 0
	for i := range r.Durables {
		row := &r.Durables[i]
		row.OverThreshold = holdsUnreadMail(row) && row.OldestAgeSeconds > d.Seconds()
		if row.OverThreshold {
			r.OverThresholdCount++
		}
	}
}

// applyBound marks each live row whose oldest unread message is older than the
// pending-age bound. Unlike applyThreshold it runs whatever
// --older-than says, and reads-outside-durable rows are never marked, since
// their pending mail was answered and is not unread mail. It changes the report
// only; the exit code stays 0 (ADR-007, R-113).
//
// Where the seat's presence row carries unread_deliverable_*, the row is judged
// on that count and the seat's own age (unread_deliverable_bound.go), and the
// durable's raw age is only a raw-oldest note. A row without them keeps the raw
// judgement.
func applyBound(r *unreadReport, bound time.Duration) {
	now, nowErr := time.Parse(time.RFC3339, r.ReadAt)
	for i := range r.Durables {
		row := &r.Durables[i]
		row.OverBound, row.ForeignBacklog, row.AgeState, row.SelfAgeSeconds, row.judgedOnSeatAge = false, 0, "", nil, false
		if !holdsUnreadMail(row) {
			continue
		}
		var self selfReport
		if row.Presence != nil {
			self = row.Presence.self
		}
		d, ok := self.deliverableForTier(r.Stream)
		if !ok {
			row.OverBound = row.OldestAgeSeconds > boundFor(self.hold, bound).Seconds()
			continue
		}
		row.judgedOnSeatAge = true
		if nowErr != nil || !presenceFresh(row.Presence.TS, now) {
			// A stale row's count is not trusted either: its seat may have
			// stopped writing with a 0, and mail for it may have arrived since.
			row.AgeState = ageStateStale
			continue
		}
		if row.Pending > d {
			row.ForeignBacklog = row.Pending - d
		}
		if d == 0 {
			if row.OldestAgeSeconds > boundFor(self.hold, bound).Seconds() {
				row.AgeState = ageStateRawOldest
			}
			continue
		}
		row.SelfAgeSeconds = self.age
		if self.age == nil {
			row.AgeState = ageStateAgeUnreadable
			continue
		}
		row.OverBound = *self.age > boundFor(self.hold, bound).Seconds()
	}
}

// rollupRoles groups live rows by team and role (M5). The oldest age counts
// holders in behind or durable-idle only: a role reads its mail if anyone in
// it does, and the reader does not judge which instance should have.
func rollupRoles(r *unreadReport) {
	byKey := map[string]*unreadRole{}
	var order []string
	for _, d := range r.Durables {
		if !d.Live {
			continue
		}
		k := d.Team + "/" + d.Role
		role, ok := byKey[k]
		if !ok {
			role = &unreadRole{Team: d.Team, Role: d.Role, States: map[string]int{}}
			byKey[k] = role
			order = append(order, k)
		}
		role.Holders++
		role.Pending += d.Pending
		role.States[d.State]++
		if (d.State == stateBehind || d.State == stateDurableIdle) && d.OldestAgeSeconds > role.OldestAgeSeconds {
			role.OldestAgeSeconds = d.OldestAgeSeconds
		}
	}
	sort.Strings(order)
	r.Roles = nil
	for _, k := range order {
		r.Roles = append(r.Roles, *byKey[k])
	}
}

// unreadOpts is how a report is printed.
type unreadOpts struct {
	JSON   bool
	All    bool
	ByRole bool
}

func ageText(seconds float64) string {
	return time.Duration(seconds * float64(time.Second)).Round(time.Second).String()
}

func printUnread(w io.Writer, r unreadReport, o unreadOpts) {
	if o.JSON {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		_ = enc.Encode(r)
		return
	}
	if r.SelfReported {
		printSelfReportedUnread(w, r)
		return
	}
	if r.Partial {
		printPartialUnread(w, r)
		return
	}
	_, _ = fmt.Fprintf(w, "%s unread, read %s\n", r.Stream, r.ReadAt)
	switch {
	case o.ByRole:
		for _, role := range r.Roles {
			var states []string
			for _, s := range []string{stateReading, stateBehind, stateDurableIdle, stateReadsOutside} {
				if n := role.States[s]; n > 0 {
					states = append(states, fmt.Sprintf("%s %d", s, n))
				}
			}
			oldest := "no age"
			if role.OldestAgeSeconds > 0 {
				oldest = "oldest " + ageText(role.OldestAgeSeconds)
			}
			_, _ = fmt.Fprintf(w, "%s/%s  holders %d  pending %d  %s  (%s)\n", role.Team, role.Role, role.Holders, role.Pending, oldest, strings.Join(states, ", "))
		}
	case o.All:
		for _, d := range r.Durables {
			printRow(w, d)
		}
	default:
		printCollapsed(w, r)
	}
	printTrailer(w, r)
	for _, warn := range r.Warnings {
		_, _ = fmt.Fprintf(w, "WARNING: %s\n", warn)
	}
}

// printCollapsed is the default view (M1): per address, its live rows, then
// one summary line for its dead durables. Nothing is hidden: the count and
// pending total stay on the summary, and --all or --json list every row.
func printCollapsed(w io.Writer, r unreadReport) {
	type group struct {
		live           []unreadDurable
		dead           int
		deadPending    uint64
		deadOldestSecs float64
	}
	groups := map[string]*group{}
	var order []string
	for _, d := range r.Durables {
		g, ok := groups[d.AgentID]
		if !ok {
			g = &group{}
			groups[d.AgentID] = g
			order = append(order, d.AgentID)
		}
		if d.Live {
			g.live = append(g.live, d)
			continue
		}
		g.dead++
		g.deadPending += d.Pending
		if d.OldestAgeSeconds > g.deadOldestSecs {
			g.deadOldestSecs = d.OldestAgeSeconds
		}
	}
	for _, a := range order {
		g := groups[a]
		if len(g.live) == 0 {
			_, _ = fmt.Fprintf(w, "%s  no live session\n", a)
		}
		for _, d := range g.live {
			printRow(w, d)
		}
		if g.dead > 0 {
			oldest := ""
			if g.deadOldestSecs > 0 {
				oldest = ", oldest " + ageText(g.deadOldestSecs)
			}
			_, _ = fmt.Fprintf(w, "  dead durables: %d, pending %d in total%s (--all to list)\n", g.dead, g.deadPending, oldest)
		}
	}
}

func printRow(w io.Writer, d unreadDurable) {
	mark := ""
	if d.OverThreshold {
		mark = "! "
	}
	if d.OverBound {
		defer func() {
			// A row judged on the seat's own age says so and prints that age: the raw
			// durable age beside it may be mail held for other seats.
			if d.judgedOnSeatAge && d.SelfAgeSeconds != nil {
				_, _ = fmt.Fprintf(w, "    over the %d s pending-age bound: %s, the seat's own age is %d s\n", int64(pendingAgeBound.Seconds()), d.Durable, int64(*d.SelfAgeSeconds))
				return
			}
			_, _ = fmt.Fprintf(w, "    over the %d s pending-age bound: %s\n", int64(pendingAgeBound.Seconds()), d.Durable)
		}()
	}
	state := d.State
	if !d.Live {
		state = "not live"
	}
	age := "no age"
	if d.OldestSeq != 0 {
		label := "oldest"
		if d.judgedOnSeatAge {
			label = "raw-oldest"
		}
		age = fmt.Sprintf("%s %s (seq %d, %s)", label, ageText(d.OldestAgeSeconds), d.OldestSeq, d.OldestAt)
	}
	if d.ForeignBacklog > 0 {
		age += fmt.Sprintf(", foreign %d", d.ForeignBacklog)
	}
	if d.AgeState == ageStateStale || d.AgeState == ageStateAgeUnreadable {
		age += ", " + d.AgeState
	}
	rev := ""
	if d.Presence != nil {
		r := d.Presence.Rev
		if r == "" {
			r = "(none)"
		}
		rev = fmt.Sprintf("  %s at %s rev %s", d.Presence.State, d.Presence.TS, r)
	}
	switch d.State {
	case stateReadsOutside:
		latest := d.Evidence.LatestSent
		_, _ = fmt.Fprintf(w, "%s%s  %s  pending %d (answered %d of them, latest %s; not unread mail; instance self-asserted, not verified)%s\n", mark, d.Durable, state, d.Pending, len(d.Evidence.InReplyTo), latest, rev)
	case stateDurableIdle:
		trunc := ""
		if d.ScanTruncated {
			trunc = "; reply scan truncated"
		}
		_, _ = fmt.Fprintf(w, "%s%s  %s  pending %d  %s  (this seat reads elsewhere, or not at all%s)%s\n", mark, d.Durable, state, d.Pending, age, trunc, rev)
	default:
		_, _ = fmt.Fprintf(w, "%s%s  %s  pending %d ack_pending %d floor %d  %s%s\n", mark, d.Durable, state, d.Pending, d.AckPending, d.AckFloor, age, rev)
	}
}

// printTrailer lists the two idle classes under their own headings, and the
// threshold count when one was asked for (M2, M4).
func printTrailer(w io.Writer, r unreadReport) {
	var idle, outside []string
	behind, idleOver := 0, 0
	for _, d := range r.Durables {
		switch d.State {
		case stateDurableIdle:
			idle = append(idle, d.Durable)
			if d.OverThreshold {
				idleOver++
			}
		case stateReadsOutside:
			outside = append(outside, fmt.Sprintf("%s (answered %s)", d.Durable, strings.Join(d.Evidence.InReplyTo, " ")))
		case stateBehind:
			if d.OverThreshold {
				behind++
			}
		}
	}
	if len(idle) > 0 {
		_, _ = fmt.Fprintf(w, "durable-idle, reads elsewhere or not at all: %s\n", strings.Join(idle, ", "))
	}
	if len(outside) > 0 {
		_, _ = fmt.Fprintf(w, "reads-outside-durable, not unread mail (instance self-asserted, not verified): %s\n", strings.Join(outside, ", "))
	}
	if r.OlderThan != "" {
		_, _ = fmt.Fprintf(w, "over threshold %s: %d (behind %d, durable-idle %d)\n", r.OlderThan, r.OverThresholdCount, behind, idleOver)
	}
}

// hubAnswered reports whether err is the hub's own reply to a named read, such
// as 404 stream not found. A reply is proof the hub is reachable, so it counts the
// same as success when telling a list-verb gap from a down hub.
func hubAnswered(err error) bool {
	var apiErr *jetstream.APIError
	if errors.As(err, &apiErr) {
		return true
	}
	var jsErr jetstream.JetStreamError
	return errors.As(err, &jsErr) && jsErr.APIError() != nil
}

// hubListError words the failure of the stream-list request. A cluster
// credential reaches the hub through a leaf whose allow-list answers named reads
// and leaves the list verbs without a responder (finding-006), so "no
// responders" on that request does not mean the hub is down. It asks for one
// named stream (the presence bucket's) to tell the two apart: if that answers,
// the hub is reachable and this credential may not list; if not, the hub is
// reported unreachable as before.
func hubListError(domain string, err error, listMissing bool) error {
	if listMissing {
		return fmt.Errorf("hub in domain %q answers named reads, but this credential may not list streams (the leaf allow-list omits the list verbs, finding-006), so unread --global needs an admin credential: %w", domain, err)
	}
	return fmt.Errorf("hub in domain %q not reachable: %w", domain, err)
}

// listVerbMissing reports whether the stream-list request failed with no
// responders while the hub answers a named read: the hub is up and this
// credential reaches it through a leaf that does not carry the list verbs.
func listVerbMissing(ctx context.Context, gjs jetstream.JetStream, err error) bool {
	if !errors.Is(err, nats.ErrNoResponders) {
		return false
	}
	pctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	_, nerr := gjs.Stream(pctx, "KV_"+globalPresenceBucket)
	return nerr == nil || hubAnswered(nerr)
}

// readUnreadGlobal builds one report per hub stream (GLOBAL_TO_*), through the
// hub's JetStream domain over the leaf, with presence from GLOBAL_PRESENCE
// (M3). It reuses the local rules unchanged; the reply scan covers every hub
// stream, since a supervisor's answer to director lands on GLOBAL_TO_DIRECTOR,
// not on the stream its own durable reads.
func readUnreadGlobal(ctx context.Context, nc *nats.Conn, domain string, now time.Time) ([]unreadReport, error) {
	return readUnreadGlobalWith(ctx, nc, domain, now, nil)
}

// readUnreadGlobalWith is readUnreadGlobal with the durable names an operator
// gave by --durable, which the partial read uses when the leaf will not name
// the presence instances.
func readUnreadGlobalWith(ctx context.Context, nc *nats.Conn, domain string, now time.Time, durables []string) ([]unreadReport, error) {
	gjs, err := jetstream.NewWithDomain(nc, domain)
	if err != nil {
		return nil, fmt.Errorf("global JetStream domain %q: %w", domain, err)
	}
	return readUnreadGlobalJS(ctx, gjs, domain, now, durables, true)
}

// readUnreadGlobalJS is the global read over a JetStream handle. leaf is true for
// the handle that reaches the hub through the local broker's leaf, where a list
// that finds no responder falls to the partial read by name; the observer's
// handle (observer.go) is a direct connection that may list, so a failed list
// there is its own error and the caller falls back.
func readUnreadGlobalJS(ctx context.Context, gjs jetstream.JetStream, domain string, now time.Time, durables []string, leaf bool) ([]unreadReport, error) {
	var names []string
	lister := gjs.StreamNames(ctx)
	for n := range lister.Name() {
		if strings.HasPrefix(n, globalStreamPrefix) {
			names = append(names, n)
		}
	}
	if err := lister.Err(); err != nil {
		if !leaf {
			return nil, fmt.Errorf("listing the hub's streams: %w", err)
		}
		missing := listVerbMissing(ctx, gjs, err) // one probe, so a down hub costs 3 s, not 6
		if cluster := sessionCluster(); cluster != "" && missing {
			return readUnreadGlobalPartial(ctx, gjs, cluster, durables, now)
		}
		if missing {
			// no cluster named (a script's shell does not carry the session's
			// DIRECTOR_CLUSTER): no stream can be read by name, but the presence
			// fallback needs no cluster
			if reports := readUnreadGlobalPresenceOnly(ctx, gjs, now); len(reports) > 0 {
				return reports, nil
			}
		}
		return nil, hubListError(domain, err, missing)
	}
	sort.Strings(names)
	presence := map[string]unreadPresence{}
	var presenceWarn string
	if kv, err := gjs.KeyValue(ctx, globalPresenceBucket); err != nil {
		presenceWarn = "presence bucket " + globalPresenceBucket + " unreadable: " + err.Error() + "; presence below is NOT established"
	} else {
		keys, err := quietKeys(ctx, gjs, globalPresenceBucket, kv)
		if err != nil {
			presenceWarn = "presence keys unreadable: " + err.Error() + "; presence below is NOT established"
		}
		for _, k := range keys {
			e, err := kv.Get(ctx, k)
			if err != nil {
				continue
			}
			var rec map[string]any
			if json.Unmarshal(e.Value(), &rec) != nil {
				continue
			}
			agent, _ := rec["agent_id"].(string)
			inst, _ := rec["instance"].(string)
			if agent == "" || inst == "" {
				continue
			}
			p := unreadPresence{Key: k}
			p.State, _ = rec["state"].(string)
			p.TS, _ = rec["ts"].(string)
			p.self.readSelfReport(rec)
			presence[agent+"."+inst] = p
		}
	}
	var streams []jetstream.Stream
	for _, n := range names {
		s, err := gjs.Stream(ctx, n)
		if err != nil {
			return nil, fmt.Errorf("hub stream %s: %w", n, err)
		}
		streams = append(streams, s)
	}
	hub := func(name string) (string, bool) {
		return strings.CutPrefix(name, "mcp_global_")
	}
	var out []unreadReport
	for i, s := range streams {
		r := unreadReport{Stream: names[i], ReadAt: now.UTC().Format(time.RFC3339)}
		if presenceWarn != "" {
			r.Warnings = append(r.Warnings, presenceWarn)
		}
		readDurables(ctx, s, hub, presence, false, now, &r)
		classify(ctx, streams, now, &r)
		sortDurables(&r)
		out = append(out, r)
	}
	return out, nil
}

// globalUnread is the --global --json shape: one report per hub stream, or the
// reason the hub was not read.
type globalUnread struct {
	Domain  string         `json:"domain"`
	Reports []unreadReport `json:"reports"`
	Error   string         `json:"error,omitempty"`
}

// runUnreadCmd connects, reads and exits. It uses dial, not connect: connect
// creates the session's durable, which is the one thing a reader must not do.
// A failure to reach the broker or the hub is reported and still exits 0
// (diagnostic). domain is the hub's JetStream domain for --global.
func runUnreadCmd(ctx context.Context, url string, cli cliArgs, domain string, out, errw io.Writer) int {
	nc, js, err := dial(url, Sender{AgentID: "unread-reader"})
	if err != nil {
		_, _ = fmt.Fprintf(errw, "director-mcp unread: connect %s: %v\n", url, err)
		return 0
	}
	defer nc.Close()
	opts := unreadOpts{JSON: cli.json, All: cli.all, ByRole: cli.byRole}
	finish := func(r *unreadReport) {
		if r.Partial {
			return // a partial read has no totals to threshold or roll up
		}
		applyThreshold(r, cli.olderThan)
		applyBound(r, pendingAgeBound)
		if cli.byRole {
			rollupRoles(r)
		}
	}
	if cli.global {
		g := globalUnread{Domain: domain}
		reports, err := readUnreadGlobalObserved(ctx, nc, domain, time.Now(), cli.durables)
		if err != nil {
			g.Error = err.Error()
		}
		for i := range reports {
			finish(&reports[i])
		}
		g.Reports = reports
		if cli.json {
			enc := json.NewEncoder(out)
			enc.SetIndent("", "  ")
			_ = enc.Encode(g)
			return 0
		}
		if g.Error != "" {
			_, _ = fmt.Fprintf(out, "global unread not read: %s\n", g.Error)
			return 0
		}
		for _, r := range reports {
			printUnread(out, r, opts)
		}
		return 0
	}
	r, err := readUnread(ctx, js, time.Now())
	if err != nil {
		_, _ = fmt.Fprintf(errw, "director-mcp unread: %v\n", err)
		return 0
	}
	finish(&r)
	printUnread(out, r, opts)
	return 0
}
