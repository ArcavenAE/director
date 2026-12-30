package main

// The timed look (sim/design/timed-inbox-look.md). `director-mcp look` reads
// one seat's unread mail and writes three files under a state directory; it
// never consumes, acks, publishes or creates anything, and no body leaves it.
//
//	digest.txt     the text an operator reads, rewritten in full each run
//	notify.json    the urgent set (and the cleared gates), for the poster step
//	heartbeat.json the time and the counts, written every run, failed or not
//
// What it asks the broker is limited to the design's allowlist: STREAM.INFO,
// CONSUMER.NAMES, CONSUMER.INFO and a subject-filtered message get (direct get,
// or STREAM.MSG.GET on a stream without it). The get always carries a filter
// subject taken from the seat's own durable, so another seat's mail is not
// read. This version reads the local tier (AGENT_INBOX) only; the digest says
// the global tier was not read, so an empty digest cannot be taken for an empty
// inbox. The poster (look-notify, with its reminders and the cap), look-clear
// and look-check are separate steps and are not here.
//
// The look logs in as the other commands do (natsAuthOption, ownInboxPrefix),
// so a broker that requires a login can serve it. It does not use dial, which
// reconnects forever. A refused or unusable login is named in the digest's
// reader line, without the user name, the password or a path.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

type lookOpts struct {
	URL   string
	State string
	Seat  string
	Now   func() time.Time
}

const lookStream = "AGENT_INBOX"

type lookItem struct {
	Tier   string `json:"tier"`
	Stream string `json:"stream"`
	Seq    uint64 `json:"seq"`
	Class  string `json:"class"`
	ID     string `json:"id"`
	Sender string `json:"sender"`
	AgeS   int64  `json:"age_s"`
	Stage  string `json:"stage,omitempty"`

	word    string // the word a gate line starts with: GATE, Pre-GATE or WORD
	perf    string
	sellBy  string
	stored  time.Time
	urgent  bool
	cleared *lookCleared
}

type lookCleared struct {
	At     string `json:"at"`
	DeskID string `json:"desk_id"`
}

type lookRead struct {
	local    int
	items    []lookItem
	others   []string // older session durables: name, created, pending
	reader   string   // "ok" or the failure
	warnings []string
}

// gateLine matches a handshake line at line start: GATE, Pre-GATE (with an
// optional version, as in "Pre-GATE v2") and WORD. The line-start anchor keeps
// a GATE quoted mid-sentence from matching.
var gateLine = regexp.MustCompile(`(?m)^\s*(?:GATE|Pre-GATE(?:\s+v\d+)?|WORD)\b.*$`)

// gateStart matches a line that starts with GATE: the GATE branch of gateLine.
var gateStart = regexp.MustCompile(`^\s*GATE\b`)

// gateBody reports whether the first non-empty line of a body starts with GATE,
// the body a sender should send with wake: now.
func gateBody(body string) bool {
	for _, l := range strings.Split(body, "\n") {
		if strings.TrimSpace(l) != "" {
			return gateStart.MatchString(l)
		}
	}
	return false
}

var gateStage = regexp.MustCompile(`(?i)\b(draft|ready)\b`)

// lookClassify sorts one message into gate, request or other. A gate is a body
// with a line that starts with GATE, Pre-GATE or WORD (see gateLine), whatever
// the performative (these are a text convention, not verbs), and carries the
// stage word on that line. A request
// is urgent only once its reply_by has passed; one with no reply_by never is.
func lookClassify(perf, body, replyBy string, now time.Time) (class, stage string, urgent bool) {
	if line := gateLine.FindString(body); line != "" {
		if m := gateStage.FindString(line); m != "" {
			stage = strings.ToLower(m)
		}
		return "gate", stage, true
	}
	if perf == "REQUEST" {
		if t, err := time.Parse(time.RFC3339, replyBy); err == nil && t.Before(now) {
			return "request", "", true
		}
		return "request", "", false
	}
	return "other", "", false
}

// gateWord is the word the first gate line of a body starts with, or "".
func gateWord(body string) string {
	if f := strings.Fields(gateLine.FindString(body)); len(f) > 0 {
		return f[0]
	}
	return ""
}

func writeLookFile(dir, name string, data []byte) error {
	f, err := os.CreateTemp(dir, ".look.")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	_, werr := f.Write(data)
	if werr == nil {
		werr = f.Sync()
	}
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		os.Remove(tmp)
		return werr
	}
	if err := os.Rename(tmp, filepath.Join(dir, name)); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

func lookAge(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	h, m := int(d.Hours()), int(d.Minutes())%60
	if h > 0 {
		return fmt.Sprintf("%dh%02dm", h, m)
	}
	return fmt.Sprintf("%dm", m)
}

// readCleared reads cleared.json. A file that does not parse never silences a
// gate: it is a warning and the map is empty.
func readCleared(dir string) (map[string]lookCleared, string) {
	data, err := os.ReadFile(filepath.Join(dir, "cleared.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, ""
	}
	if err != nil {
		return nil, "cleared.json unreadable (" + err.Error() + "): every gate stays on its schedule"
	}
	m := map[string]lookCleared{}
	if json.Unmarshal(data, &m) != nil {
		return nil, "cleared.json does not parse: every gate stays on its schedule"
	}
	return m, ""
}

// The reader lines for a failed look. They are fixed text: an error from the
// client library, the server or the credential files can carry a path, a URL,
// the bus user's name or whatever the server chose to send.
const (
	lookLoginRefused  = "the broker refused the login"
	lookLoginUnusable = "the login is not usable: check DIRECTOR_NATS_CREDS (a readable credentials file with a JWT and a seed), or DIRECTOR_NATS_USER and DIRECTOR_NATS_PASS_FILE (a regular file with no group or other permission bits)"
	lookNoReply       = "no reply from the broker before the time limit (the login may not be allowed to send the request or to hear the reply)"
	lookNoConnect     = "cannot connect to the broker: "
)

// lookPasswordWithoutUser reports a password setting with no user name to go
// with it, which would otherwise connect with no login.
func lookPasswordWithoutUser() bool {
	return os.Getenv("DIRECTOR_NATS_CREDS") == "" && os.Getenv("DIRECTOR_NATS_USER") == "" &&
		(os.Getenv("DIRECTOR_NATS_PASS") != "" || os.Getenv("DIRECTOR_NATS_PASS_FILE") != "")
}

// lookConnect opens the look's one connection. A failure comes back as the
// reader line to write. The connection has its own error handler and its own
// password-file report, because the library's default handler and
// natsAuthOption write to the process's stderr.
func lookConnect(rawURL string) (*nats.Conn, string) {
	passFileFailed := false
	opts := []nats.Option{
		nats.Timeout(5 * time.Second), nats.NoReconnect(),
		// Only the servers NATS_URL names: one the broker announces is never
		// offered the login.
		nats.IgnoreDiscoveredServers(),
		nats.ErrorHandler(func(*nats.Conn, *nats.Subscription, error) {
			fmt.Fprintln(os.Stderr, "director-mcp look: the broker reported an error on the connection")
		}),
	}
	if lookPasswordWithoutUser() {
		return nil, lookLoginUnusable
	}
	var auth nats.Option
	if creds := os.Getenv("DIRECTOR_NATS_CREDS"); creds != "" {
		// Read once: the file is not opened again while connecting.
		jwt, seed, ok := readCreds(creds)
		if !ok {
			return nil, lookLoginUnusable
		}
		auth = nats.UserJWTAndSeed(jwt, seed)
	} else {
		var err error
		if auth, err = natsAuthOptionReport(func(error) { passFileFailed = true }); err != nil {
			return nil, lookLoginUnusable
		}
	}
	if auth != nil {
		opts = append(opts, auth)
	}
	if prefix := ownInboxPrefix(); prefix != "" {
		opts = append(opts, nats.CustomInboxPrefix(prefix))
	}
	nc, err := nats.Connect(rawURL, opts...)
	switch {
	case passFileFailed:
		if nc != nil {
			nc.Close()
		}
		return nil, lookLoginUnusable
	case err == nil:
		return nc, ""
	default:
		return nil, lookConnectFailure(err)
	}
}

// lookConnectFailure puts a connect error in one of a fixed set of lines.
func lookConnectFailure(err error) string {
	var badURL *url.Error
	var badFile *fs.PathError
	var netErr net.Error
	switch {
	case refusedCredential(err):
		return lookLoginRefused
	// A credentials file that stopped being readable or usable after the check.
	case errors.As(err, &badFile), strings.HasPrefix(err.Error(), "error signing nonce"):
		return lookLoginUnusable
	// Before net.Error, which *url.Error also satisfies.
	case errors.As(err, &badURL):
		return lookNoConnect + "the broker URL does not parse"
	case errors.Is(err, nats.ErrTLS), errors.Is(err, nats.ErrSecureConnRequired), errors.Is(err, nats.ErrSecureConnWanted):
		return lookNoConnect + "TLS failed"
	case errors.Is(err, nats.ErrNoServers), errors.Is(err, nats.ErrTimeout), errors.As(err, &netErr):
		return lookNoConnect + "unreachable"
	default:
		return lookNoConnect + "other error (" + errorType(err) + ")"
	}
}

// errorType names the innermost error's type, never its message.
func errorType(err error) string {
	for next := errors.Unwrap(err); next != nil; next = errors.Unwrap(err) {
		err = next
	}
	return fmt.Sprintf("%T", err)
}

// lookTimedOut reports a request that got no reply in time.
func lookTimedOut(err error) bool {
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, nats.ErrTimeout)
}

// lookFailure is the text for a failed read, on the same terms as a failed
// connect.
func lookFailure(err error) string {
	var api *jetstream.APIError
	switch {
	case lookTimedOut(err):
		return lookNoReply
	case errors.Is(err, nats.ErrNoResponders), errors.Is(err, jetstream.ErrNoStreamResponse):
		return "nothing on the broker answered the request"
	case errors.As(err, &api):
		return fmt.Sprintf("the broker returned error code %d", api.ErrorCode)
	default:
		return "failed (" + errorType(err) + ")"
	}
}

// lookFetch is the read-only part: the seat's current durable, its unread set.
func lookFetch(ctx context.Context, o lookOpts, now time.Time) lookRead {
	r := lookRead{}
	nc, failure := lookConnect(o.URL)
	if failure != "" {
		r.reader = failure
		return r
	}
	defer nc.Close()
	js, err := jetstream.New(nc)
	if err != nil {
		r.reader = "jetstream: " + lookFailure(err)
		return r
	}
	stream, err := js.Stream(ctx, lookStream)
	if err != nil {
		r.reader = "stream " + lookStream + ": " + lookFailure(err)
		return r
	}
	prefix := "mcp_" + o.Seat + "_"
	type kept struct {
		name    string
		created time.Time
		info    *jetstream.ConsumerInfo
	}
	var keeps []kept
	names := stream.ConsumerNames(ctx)
	for name := range names.Name() {
		if !strings.HasPrefix(name, prefix) {
			continue
		}
		c, err := stream.Consumer(ctx, name)
		if err != nil {
			if lookTimedOut(err) {
				r.reader = "opening a consumer: " + lookNoReply
				return r
			}
			continue // gone between the listing and the read
		}
		info, err := c.Info(ctx)
		if err != nil {
			if lookTimedOut(err) {
				r.reader = "reading a consumer: " + lookNoReply
				return r
			}
			continue
		}
		keeps = append(keeps, kept{name: name, created: info.Created, info: info})
	}
	if err := names.Err(); err != nil {
		r.reader = "listing consumers: " + lookFailure(err)
		return r
	}
	if len(keeps) == 0 {
		r.reader = "no durable for seat " + o.Seat + " on " + lookStream + ": the inbox cannot be read, which is not an empty inbox"
		return r
	}
	sort.SliceStable(keeps, func(i, j int) bool { return keeps[i].created.After(keeps[j].created) })
	cur := keeps[0]
	for _, k := range keeps[1:] {
		r.others = append(r.others, fmt.Sprintf("%s created %s, pending %d", k.name, k.created.UTC().Format(time.RFC3339), k.info.NumPending+uint64(k.info.NumAckPending)))
	}
	pending := cur.info.NumPending + uint64(cur.info.NumAckPending)
	r.local = int(pending)
	filters := cur.info.Config.FilterSubjects
	if cur.info.Config.FilterSubject != "" {
		filters = []string{cur.info.Config.FilterSubject}
	}
	seen := map[uint64]bool{}
	for _, subj := range filters {
		seq := cur.info.AckFloor.Stream + 1
		for n := uint64(0); n <= pending && n < uint64(unreadScanCap); n++ {
			m, err := stream.GetMsg(ctx, seq, jetstream.WithGetMsgSubject(subj))
			if err != nil {
				if !errors.Is(err, jetstream.ErrMsgNotFound) {
					r.reader = "reading the inbox: " + lookFailure(err)
				}
				break
			}
			seq = m.Sequence + 1
			if seen[m.Sequence] {
				continue
			}
			seen[m.Sequence] = true
			var e Envelope
			if json.Unmarshal(m.Data, &e) != nil || e.MessageID == "" {
				continue
			}
			class, stage, urgent := lookClassify(e.Performative, e.Content.Data, e.ReplyBy, now)
			r.items = append(r.items, lookItem{
				Tier: "local", Stream: lookStream, Seq: m.Sequence, Class: class, ID: e.MessageID,
				Sender: senderLabel(&e), AgeS: int64(now.Sub(m.Time).Seconds()), Stage: stage,
				word: gateWord(e.Content.Data), perf: e.Performative, sellBy: e.ReplyBy, stored: m.Time, urgent: urgent,
			})
		}
	}
	sort.SliceStable(r.items, func(i, j int) bool { return r.items[i].Seq < r.items[j].Seq })
	if r.reader == "" {
		r.reader = "ok"
	}
	return r
}

func runLook(ctx context.Context, o lookOpts, stdout, stderr io.Writer) int {
	if o.Now == nil {
		o.Now = time.Now
	}
	now := o.Now().UTC()
	if err := os.MkdirAll(o.State, 0o700); err != nil {
		fmt.Fprintf(stderr, "look: state directory: %v\n", err)
		return 2
	}
	_ = os.Chmod(o.State, 0o700)
	cleared, warn := readCleared(o.State)
	r := lookFetch(ctx, o, now)
	if warn != "" {
		r.warnings = append(r.warnings, warn)
	}
	failed := r.reader != "ok"

	var urgent, clearedOut []lookItem
	other, requests := 0, 0
	for _, it := range r.items {
		key := fmt.Sprintf("%s/%s/%d", it.Tier, it.Stream, it.Seq)
		if c, ok := cleared[key]; ok && it.Class == "gate" {
			cc := c
			it.cleared = &cc
			clearedOut = append(clearedOut, it)
			continue
		}
		switch {
		case it.urgent:
			urgent = append(urgent, it)
		case it.Class == "request":
			requests++
		default:
			other++
		}
	}

	var d strings.Builder
	fmt.Fprintf(&d, "as of %s (last look)\n", now.Format(time.RFC3339))
	if failed {
		fmt.Fprintf(&d, "waiting: not read\n")
	} else {
		oldest := ""
		if len(r.items) > 0 {
			o := r.items[0].stored
			for _, it := range r.items {
				if it.stored.Before(o) {
					o = it.stored
				}
			}
			oldest = "; oldest " + lookAge(now.Sub(o))
		}
		fmt.Fprintf(&d, "waiting: local %d, global not read%s\n", r.local, oldest)
	}
	for _, it := range urgent {
		label := "GATE"
		if it.word != "" {
			label = it.word
		}
		extra := ""
		if it.Class == "request" {
			label, extra = "REQUEST", "  past sell-by, re-check"
		} else if it.Stage != "" {
			extra = "  stage " + it.Stage
		}
		fmt.Fprintf(&d, "%-9s %s  from %s  age %s%s\n", label, it.ID, it.Sender, lookAge(time.Duration(it.AgeS)*time.Second), extra)
	}
	for _, it := range clearedOut {
		fmt.Fprintf(&d, "cleared   %s  from %s  age %s  desk %s at %s\n", it.ID, it.Sender, lookAge(time.Duration(it.AgeS)*time.Second), it.cleared.DeskID, it.cleared.At)
	}
	if requests > 0 {
		fmt.Fprintf(&d, "request   %d (not past sell-by)\n", requests)
	}
	if other > 0 {
		fmt.Fprintf(&d, "other     %d\n", other)
	}
	for _, o := range r.others {
		fmt.Fprintf(&d, "older session: %s\n", o)
	}
	for _, w := range r.warnings {
		fmt.Fprintf(&d, "warning: %s\n", w)
	}
	fmt.Fprintf(&d, "reader: %s\n", r.reader)

	hb := map[string]any{"at": now.Format(time.RFC3339), "global": "not read", "reader": r.reader}
	if failed {
		hb["local"] = nil
	} else {
		hb["local"] = r.local
	}
	hbJSON, _ := json.MarshalIndent(hb, "", "  ")

	werr := writeLookFile(o.State, "digest.txt", []byte(d.String()))
	if werr == nil {
		werr = writeLookFile(o.State, "heartbeat.json", append(hbJSON, '\n'))
	}
	if werr == nil && !failed {
		n := map[string]any{"as_of": now.Format(time.RFC3339), "urgent": nonNilItems(urgent), "cleared": nonNilCleared(clearedOut), "reader": r.reader}
		if len(r.warnings) > 0 {
			n["warnings"] = r.warnings
		}
		nj, _ := json.MarshalIndent(n, "", "  ")
		werr = writeLookFile(o.State, "notify.json", append(nj, '\n'))
	}
	if werr != nil {
		fmt.Fprintf(stderr, "look: writing state: %v\n", werr)
		return 2
	}
	if failed {
		fmt.Fprintf(stderr, "look: %s\n", r.reader)
		return 1
	}
	fmt.Fprintf(stdout, "look: local %d, urgent %d, cleared %d\n", r.local, len(urgent), len(clearedOut))
	return 0
}

func nonNilItems(in []lookItem) []lookItem {
	if in == nil {
		return []lookItem{}
	}
	return in
}

type lookClearedItem struct {
	lookItem
	DeskID    string `json:"desk_id"`
	ClearedAt string `json:"cleared_at"`
}

func nonNilCleared(in []lookItem) []lookClearedItem {
	out := []lookClearedItem{}
	for _, it := range in {
		out = append(out, lookClearedItem{lookItem: it, DeskID: it.cleared.DeskID, ClearedAt: it.cleared.At})
	}
	return out
}

// runLookMain resolves the look's defaults: the state directory is
// ~/.director/look, the seat is DIRECTOR_AGENT_ID, else MARVEL_SESSION.
func runLookMain(cli cliArgs) int {
	state := cli.lookState
	if state == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			fmt.Fprintf(os.Stderr, "look: no --state and no home directory: %v\n", err)
			return 2
		}
		state = filepath.Join(home, ".director", "look")
	}
	seat := cli.lookSeat
	if seat == "" {
		seat = os.Getenv("DIRECTOR_AGENT_ID")
	}
	if seat == "" {
		seat = os.Getenv("MARVEL_SESSION")
	}
	if seat == "" {
		fmt.Fprintf(os.Stderr, "look: no --seat, no DIRECTOR_AGENT_ID and no MARVEL_SESSION (usage: %s)\n", lookUsage)
		return 2
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return runLook(ctx, lookOpts{URL: env("NATS_URL", "nats://127.0.0.1:4222"), State: state, Seat: seat}, os.Stdout, os.Stderr)
}
