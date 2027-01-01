package main

// The tool catalog and dispatch. Eight tools: send_message, wait_for_message,
// inbox_summary, list_roster, set_presence, report_status, broadcast and
// audit_lookup. Two more are offered only in the mode that needs them:
// mark_handled in handled mode, and cancel_held while the presence watch is
// on (presencewatch_shim.go). Each is request/response; wait_for_message is
// the long-poll that answers the push-vs-poll question, and its max argument
// drains a backlog in one call (drain.go).

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/oklog/ulid/v2"
)

// toolCatalog describes the tools this session actually has. The global forms
// appear only when the launcher turned the global tier on, so a session with
// no hub is never told about addresses it cannot route (gcfg nil = off).
func toolCatalog(gcfg *globalConfig, cueOn bool) []toolDef {
	str := func(desc string) map[string]any { return map[string]any{"type": "string", "description": desc} }
	toDesc := "recipient address: agent://{team}/{id}, role://{team}/{role}, or broadcast://{workspace}[/{team}]"
	sendDesc := "Send a director envelope to another session or role. Returns accepted-for-delivery with a message_id; this is a send acknowledgement, not a delivery or read receipt."
	waitDesc := "Block up to timeout_seconds for the next message addressed to this session, then return it. This is a poll: the model must call it. The server cannot push a message into context on its own. One wait at a time per session: a second open wait is refused and reads nothing. With max greater than 1 it returns every waiting message up to max in one call, oldest first, and consumes them as the single form does; run inbox_summary first to see what is waiting without consuming it. A batch is listed oldest first within a tier, local before global; the list order is not a delivery priority."
	summaryDesc := "Summarize the messages waiting for this session without consuming any: counts by sender and by performative, the REQUEST, FAILURE and QUERY messages and any that set reply_by, say they hold custody, or await a reply, and the waiting sequence numbers oldest first. Acks nothing; drain in order afterwards with wait_for_message max=N."
	if cueOn {
		waitDesc = strings.Replace(waitDesc, "This is a poll: the model must call it. The server cannot push a message into context on its own.", "This server pushes: once the cue is live, a director cue notice wakes this session when mail arrives, and a wait returns at once with what is waiting instead of blocking. Call it after a cue notice, and otherwise end the turn idle. Until the cue is live it blocks as a poll.", 1)
	}
	rosterDesc := "List the sessions currently present, from the presence store. Absence means silence, not a negative report."
	if gcfg != nil {
		toDesc += ", or across hosts global://director (also written role://director) and global://{cluster}/supervisor. A global send is refused before publish when nobody is live at that address."
		sendDesc += " This session is " + gcfg.selfAddress() + " at the global tier: reply to a global message with global://director, and name a cluster (list_roster shows them) to reach its supervisor."
		// The global sentence on batch order says more, so it replaces the local one.
		waitDesc = strings.Replace(waitDesc, " A batch is listed oldest first within a tier, local before global; the list order is not a delivery priority.", "", 1)
		waitDesc += " It polls the local inbox and this session's global inbox, and the result names the tier the message came from. A batch is listed local first, then global, each tier oldest first, and its budget is split by turn between the tiers, so the list order is not a delivery priority; sequence numbers order messages within a tier only."
		summaryDesc += " Covers both the local inbox and this session's global inbox."
		rosterDesc += " Rows from both tiers are merged: a global supervisor or director row is addressed global://, and with full: true every row carries a tier column and global rows the cluster and role."
	}
	// readOnlyHint (MCP 2025-06-18 tool annotations) on every tool, so a
	// harness that lets read-only tools through plan mode lets a plan-mode cast
	// poll the bus (aae-orc-r675b). The four that read the bus are true; the
	// four that write (a send, a broadcast, a status, a presence row) are false.
	// wait_for_message and inbox_summary are true although a wait acks what it
	// returns and a cue_ack moves the cue state: what they change is this
	// seat's own inbox, and a plan-mode cast must be able to receive.
	readOnly := func(b bool) *toolAnnotations { return &toolAnnotations{ReadOnlyHint: b} }
	tools := []toolDef{
		{
			Name:        "send_message",
			Annotations: readOnly(false),
			Description: sendDesc,
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"to":           str(toDesc),
					"performative": str("one of INFORM REQUEST AGREE REFUSE FAILURE CFP PROPOSE ACCEPT-PROPOSAL REJECT-PROPOSAL CANCEL QUERY NOT-UNDERSTOOD"),
					"text":         str("the message body"),
					"refs":         map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "pointers: bd:, finding:, file:, url:, pr:"},
					"in_reply_to":  str("optional message_id being answered"),
					"reply_by":     str("optional RFC3339 deadline"),
					"wake":         str("optional: the only value is now. It makes the receiving seat treat this message as one to act on at once, and it never lowers a message. Send it on a gate, a stop or an order that must be read at once, so the raise rides on the envelope and not on the body text; a body that starts with GATE and carries no wake gets a wake_warning on the result."),
					"ask":          str("optional: the intake id (I-<n>) of the operator ask this send answers. When the send is accepted, the shim writes the relay-log entry for it (ask, recipient, text, message id). An id that is not in asks.jsonl refuses the send. One recipient only; not for broadcast addresses."),
					"kind":         str("optional, with ask: relay, ruling, build, research, question or answer. Defaults to relay when ask is set."),
					"workspace":    str("optional recipient workspace. Omit and it is resolved from the recipient's live presence; a send to a recipient with no live presence is then refused, not silently misdelivered. Set it to address a known mailbox (no live presence) verbatim; the send is then refused unless a durable consumer filters that subject with that exact filter, or cold is true. Ignored for a global:// address, whose subject carries no workspace."),
					"cold":         map[string]any{"type": "boolean", "description": "optional. With workspace set, publish even when no durable consumer filters the subject yet, for mail to a seat that has not started; the result says no consumer filters it, or that the check could not run. Without cold, a hinted send to an unfiltered subject is refused."},
				},
				"required": []string{"to", "performative", "text"},
			},
		},
		{
			Name:        "wait_for_message",
			Annotations: readOnly(true),
			Description: waitDesc,
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"timeout_seconds": map[string]any{"type": "integer", "description": "how long to wait when nothing is already waiting (default 30, max 120)"},
					"older":           map[string]any{"type": "boolean", "description": "read, oldest first, the unread mail a capped start did not deliver"},
					"full":            map[string]any{"type": "boolean", "description": "return every envelope field; ask on the first read, because a wait consumes the mail. By default a message carries only what a reader acts on. An absent tier means local. With max above 1, when messages are returned, an absent remaining means every polled inbox is at zero; a single wait never reports it."},
					"max":             map[string]any{"type": "integer", "description": "most messages to return in one call (default 1, max 50). Above 1, waiting messages return at once, oldest first. On a seat with the strict hold (DIRECTOR_CUE_STRICT=1), a call with no max returns everything waiting that fits, and remaining says what is left."},
				},
			},
		},
		{
			Name:        "inbox_summary",
			Annotations: readOnly(true),
			Description: summaryDesc,
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"limit": map[string]any{"type": "integer", "description": "most waiting messages to read per tier (default 200, max 500); totals past it still come from consumer state"},
				},
			},
		},
		{
			Name:        "list_roster",
			Annotations: readOnly(true),
			Description: rosterDesc + " By default each row is one line: address, role, state (stale when the row is not fresh), then when they apply: no-durable, durable-unknown, unread, no-cue, cue=<state> (the cue will not wake the seat), pending-age-over, age-unreported. A global row adds id= or cluster=, and ws= names another workspace; with no ws= the seat is in yours.",
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{
				"full": map[string]any{"type": "boolean", "description": "return every field of every row"},
			}},
		},
		{
			Name:        "set_presence",
			Annotations: readOnly(false),
			Description: "Record this session's presence heartbeat (state, e.g. idle or busy). Must be repeated within the presence window or the entry expires.",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{"state": str("idle | busy | away")},
				"required":   []string{"state"},
			},
		},
		{
			Name:        "report_status",
			Annotations: readOnly(false),
			Description: "Tell the sender of an ask that you are working on it, or blocked on someone. One INFORM signal in reply to the ask, so the ask ledger can show working and blocked-on instead of silence. Send it when you start work on a request and again if you stop on someone else.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"to":          str("the address of whoever sent the ask"),
					"in_reply_to": str("the message_id of the ask"),
					"status":      str("working | blocked-on"),
					"on":          str("for blocked-on only: the agent://, role:// or global:// address, or the ref (pr:, bd:, finding:), you are waiting on, as written on the ask"),
				},
				"required": []string{"to", "in_reply_to", "status"},
			},
		},
		{
			Name:        "broadcast",
			Annotations: readOnly(false),
			Description: "Send an INFORM to every seat live in the workspace or a team: one durable send per seat found in presence, excluding you. Returns recipients:N and refuses when N is 0. A seat that joins after the call is not included.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"team":      str("optional team; omit for whole workspace"),
					"text":      str("the message body"),
					"workspace": str("optional target workspace; omit to broadcast to your own"),
				},
				"required": []string{"text"},
			},
		},
		{
			Name:        "audit_lookup",
			Annotations: readOnly(true),
			Description: "Read one record of this cluster's audit log (AGENT_AUDIT) by its sequence number. Use only the number from a refusal's audit text, \"audit: recorded agent.audit seq N on cluster <name>\", never the sequence in a send result, which numbers a different stream. cluster must be this session's own cluster; a record on another cluster is read there with marvel bus audit <seq> --cluster <name>. message_id, when given, must be the record's, which binds the number to one record. A record holds the full envelope of a send, its text included, and any session on this cluster can read any record on its audit log by number. Reads only: it never publishes, acks, deletes or creates a consumer.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"cluster":    str("this session's cluster, as named in the audit text"),
					"seq":        map[string]any{"type": "integer", "description": "the audit record's sequence number, 1 or more"},
					"message_id": str("optional: the envelope's message_id; the record's Nats-Msg-Id must be it or it plus -refused"),
				},
				"required": []string{"cluster", "seq"},
			},
		},
	}
	if cueOn {
		// The self-test proof (channel-cue.md 3.3): only a model that received a
		// cue knows its nonce. Offered only to a seat that opted in.
		for i := range tools {
			if tools[i].Name == "inbox_summary" {
				tools[i].InputSchema["properties"].(map[string]any)["cue_ack"] = map[string]any{"type": "string", "description": "the nonce from a director cue notice, echoed to prove the cue reached you"}
			}
		}
	}
	return tools
}

func dispatchTool(ctx context.Context, bus *Bus, name string, rawArgs json.RawMessage) (any, error) {
	switch name {
	case "send_message":
		return toolSend(ctx, bus, rawArgs)
	case "wait_for_message":
		return toolWait(ctx, bus, rawArgs)
	case "inbox_summary":
		return toolSummary(ctx, bus, rawArgs)
	case "list_roster":
		return toolRoster(ctx, bus)
	case "set_presence":
		return toolPresence(ctx, bus, rawArgs)
	case "broadcast":
		return toolBroadcast(ctx, bus, rawArgs)
	case "report_status":
		return toolReportStatus(ctx, bus, rawArgs)
	case "audit_lookup":
		return toolAuditLookup(ctx, bus, rawArgs)
	case "cancel_held":
		if bus.watch == nil {
			return nil, errors.New("unknown tool: " + name) // behind the watch's flag, as main answers
		}
		return toolCancelHeld(ctx, bus, rawArgs)
	case "mark_handled":
		if bus.handled == nil {
			return nil, errors.New("unknown tool: " + name)
		}
		return toolMarkHandled(ctx, bus, rawArgs)
	}
	return nil, errors.New("unknown tool: " + name)
}

func newEnvelope(self Sender) *Envelope {
	id := ulid.Make().String()
	e := &Envelope{
		SchemaVersion:  1,
		MessageID:      id,
		ConversationID: "cid-" + id,
		Sender:         self,
		SentAt:         time.Now().UTC().Format(time.RFC3339),
	}
	e.Sender.Principal = nil // Phase 0: envelope validates with principal null
	return e
}

// sendArgs are the send_message tool arguments. in_reply_to and reply_by carry
// json tags because Go's case-insensitive field match does not bridge the
// underscore in the schema key to the CamelCase field: without the tag both
// would silently drop, and a reply would lose the in_reply_to that R-88
// receipt correlation reads (in_reply_to -> CorrelationID below). to,
// performative, text and refs bind without a tag, having no underscore.
type sendArgs struct {
	To           string
	Performative string
	Text         string
	InReplyTo    string `json:"in_reply_to"`
	ReplyBy      string `json:"reply_by"`
	Wake         string `json:"wake"`
	Workspace    string `json:"workspace"`
	Ask          string `json:"ask"`
	Kind         string `json:"kind"`
	Refs         []string
	// FailFast is the presence watch's extra argument (presencewatch_shim.go).
	// toolSend reads it from the raw arguments; it is declared here only so the
	// strict decode in buildSendEnvelope does not count it as unknown.
	FailFast bool `json:"fail_fast"`
	// Cold is read by toolSend from the raw args; it is declared here so a
	// send that carries it passes an unknown-argument check on sendArgs.
	Cold bool `json:"cold"`
}

// sendArgNames are the send_message arguments, in the order the schema lists them.
const sendArgNames = "to, performative, text, refs, in_reply_to, reply_by, wake, workspace, cold, ask, kind, fail_fast"

// sendArgsError names an unknown argument. A misspelled one used to be dropped
// silently, so the caller read "content.data is empty for type text" and went
// looking at an envelope field it never set. Other decode errors pass through.
func sendArgsError(err error) error {
	name, ok := strings.CutPrefix(err.Error(), "json: unknown field ")
	if !ok {
		return err
	}
	name = strings.Trim(name, `"`)
	switch name {
	case "content", "body", "message", "data":
		return fmt.Errorf("send_message: unknown argument %q (want text)", name)
	}
	return fmt.Errorf("send_message: unknown argument %q (valid: %s)", name, sendArgNames)
}

// buildSendEnvelope parses and validates send_message args into an envelope,
// returning the optional workspace hint separately. Split from toolSend so the
// arg binding, notably in_reply_to -> CorrelationID (R-88 receipt
// correlation), is testable without a broker.
func buildSendEnvelope(self Sender, raw json.RawMessage) (*Envelope, string, error) {
	var a sendArgs
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&a); err != nil {
		return nil, "", sendArgsError(err)
	}
	// json.Unmarshal refused data after the object; a Decoder reads one value
	// and stops, so check the rest is empty.
	if _, err := dec.Token(); err != io.EOF {
		return nil, "", errors.New("send_message: unexpected data after the arguments")
	}
	e := newEnvelope(self)
	e.Recipient.Address = a.To
	e.Performative = a.Performative
	e.Content = Content{Type: "text", Data: a.Text, Refs: a.Refs}
	e.InReplyTo = a.InReplyTo
	e.ReplyBy = a.ReplyBy
	e.Wake = a.Wake
	if a.InReplyTo != "" {
		e.CorrelationID = a.InReplyTo
	}
	if err := e.validate(); err != nil {
		// The envelope is returned with its refusal so the caller can audit it
		// as built (LR-6).
		return e, "", atStage("validate", err)
	}
	if err := checkSendAsk(a.Ask, a.Kind, a.To); err != nil {
		return e, "", atStage("validate", err)
	}
	return e, a.Workspace, nil
}

func toolSend(ctx context.Context, bus *Bus, raw json.RawMessage) (any, error) {
	e, wsHint, err := buildSendEnvelope(bus.self, raw)
	if err != nil {
		if e == nil {
			return nil, bus.refuseArgs(ctx, raw, err)
		}
		return nil, bus.refuseEnvelope(ctx, e, "validate", err)
	}
	// A broadcast address takes the broadcast path, so both entry points reach
	// the same fan-out, refuse alike, and audit alike (director#121).
	if rest, ok := strings.CutPrefix(e.Recipient.Address, "broadcast://"); ok {
		ws, team, _ := strings.Cut(rest, "/")
		if err := validToken("broadcast workspace", ws); err != nil {
			return nil, bus.refuseEnvelope(ctx, e, "validate", err)
		}
		if team != "" {
			if err := validToken("broadcast team", team); err != nil {
				return nil, bus.refuseEnvelope(ctx, e, "validate", err)
			}
		}
		return broadcastFanout(ctx, bus, ws, team, e)
	}
	var opts struct {
		FailFast bool `json:"fail_fast"`
		Cold     bool `json:"cold"`
	}
	_ = json.Unmarshal(raw, &opts)
	if opts.FailFast {
		ctx = context.WithValue(ctx, holdFailFastKey{}, true)
	}
	if opts.Cold {
		ctx = context.WithValue(ctx, coldSendKey{}, true)
	}
	ask, kind := sendRelayFields(raw)
	if ask != "" {
		ctx = context.WithValue(ctx, holdRelayKey{}, relayFields{ask, kind})
	}
	res, err := bus.publish(ctx, e, wsHint)
	var held *heldErr
	if errors.As(err, &held) {
		out := map[string]any{
			"status":     "held, not delivered",
			"message_id": e.MessageID,
			"hold_id":    held.rec.ID,
			"to":         held.rec.To,
			"reason":     held.rec.Reason,
			"sell_by":    held.rec.SellBy.Format(time.RFC3339),
			"note":       "the presence watch is holding this send: it is not delivered. It goes out when the recipient returns and its presence row is beating, within its sell-by, and is proposed for your review after that. cancel_held withdraws it; fail_fast refuses instead",
		}
		if ask != "" {
			out["relay_entry"] = "pending: written when the send is released; a cancelled hold writes none"
		}
		return out, nil
	}
	if err != nil {
		return nil, bus.refuseEnvelope(ctx, e, "publish", err)
	}
	out := map[string]any{
		"status":     "accepted for delivery",
		"message_id": e.MessageID,
		"tier":       res.Tier,
		"note":       "accepted is not delivered or read; the recipient reports those (R-08)",
	}
	if e.Wake == "" && gateBody(e.Content.Data) {
		out["wake_warning"] = "this body starts with GATE and carries no wake field: a receiver that classifies from the envelope and does not read the body text will not raise it. Send gates with wake: now, so the raise does not depend on the body"
	}
	// What the recipient's presence row says about its cue, so a send to a seat
	// the cue will not wake is not silent (director#719).
	for k, v := range bus.recipientCueFields(ctx, e.Recipient.Address, res.Workspace) {
		out[k] = v
	}
	// The stream and sequence are the hub's (or the local broker's) own word
	// that the bytes are stored. It matters most at the global tier, where a
	// leaf-side sender is not permitted to read the director's stream back.
	if res.Stream != "" {
		out["stream"] = res.Stream
		out["sequence"] = res.Sequence
	}
	if res.Audit != "" {
		out["audit"] = res.Audit
	}
	if res.NoConsumer {
		out["cold"] = "no consumer filters this subject yet: the message is stored and stays unread until a seat's durable filters it"
	}
	if res.CheckFailed != "" {
		out["cold"] = "the check for a consumer on this subject could not run (" + res.CheckFailed + "): the message is stored, and whether anyone reads it was not established"
	}
	if ask != "" {
		// The send has left. A relay-log that cannot write is a warning on the accepted
		// result, never a failed send: refusing now would invite a duplicate.
		session := relaySession(e.Recipient.Address, res.Workspace)
		if entry, shelf, err := writeRelayEntry(ctx, ask, kind, e.Recipient.Address, e.Content.Data, e.MessageID, session); err != nil {
			out["warning"] = "accepted, but no relay-log entry was written: " + err.Error()
		} else {
			out["relay_entry"] = entry
			if session == sessionUnresolved {
				// The first reply that names this send will say which session took it.
				if rerr := rememberUnresolved(e.MessageID, ask, e.Recipient.Address); rerr != nil {
					out["session_warning"] = "the session of this send is unresolved and could not be remembered for its reply: " + rerr.Error()
				}
			}
			if shelf != "" {
				// An answer entry owes the Reply Shelf a row; the cue reaches the seat here.
				out["shelf"] = shelf
			}
		}
	}
	return out, nil
}

// waitArgs are the wait_for_message arguments after defaults and caps.
type waitArgs struct {
	TimeoutSeconds int `json:"timeout_seconds"`
	Max            int `json:"max"`
	// Older reads the mail a capped start set aside.
	Older bool `json:"older"`
	// MaxUnset records that the caller named no max.
	MaxUnset bool `json:"-"`
}

func parseWaitArgs(raw json.RawMessage) waitArgs {
	var a waitArgs
	_ = json.Unmarshal(raw, &a)
	// Presence, not value: an explicit 0 or -1 is a max, and means one.
	// A max of any type, null included, was named.
	var named map[string]json.RawMessage
	_ = json.Unmarshal(raw, &named)
	if a.TimeoutSeconds <= 0 {
		a.TimeoutSeconds = 30
	}
	if a.TimeoutSeconds > 120 {
		a.TimeoutSeconds = 120
	}
	_, maxNamed := named["max"]
	a.MaxUnset = !maxNamed
	if a.Max <= 0 {
		a.Max = 1
	}
	if a.Max > maxDrain {
		a.Max = maxDrain
	}
	return a
}

// openWait takes the session's one wait slot. A wait acks what it reads, so a
// second open wait would consume mail whose reply nobody may read; the second
// is refused before any fetch. The release is deferred, so a timeout, a message
// and a cancel all free the slot.
func (b *Bus) openWait() (release func(), since time.Time, ok bool) {
	b.waitMu.Lock()
	defer b.waitMu.Unlock()
	if !b.waitSince.IsZero() {
		return nil, b.waitSince, false
	}
	b.waitSince = time.Now()
	return func() {
		b.waitMu.Lock()
		b.waitSince = time.Time{}
		b.waitMu.Unlock()
	}, b.waitSince, true
}

// waitIsOpen reports whether a wait holds the slot, for the cue bracket.
func (b *Bus) waitIsOpen() bool {
	b.waitMu.Lock()
	defer b.waitMu.Unlock()
	return !b.waitSince.IsZero()
}

// polledTiers records which tiers' inboxes a wait read, for the result's
// polled field: without it a silent result from a seat with the global tier off
// reads the same as one whose global inbox was watched and empty (director#52).
// A tier is listed once a read of it returned a message or came back empty
// without an error. It is not proof the hub answered: across a leaf link an
// unanswered pull also comes back empty (director#66).
type polledTiers struct{ local, global bool }

// note lists tier.
func (p *polledTiers) note(tier string) {
	switch tier {
	case "local":
		p.local = true
	case "global":
		p.global = true
	}
}

// read lists tier if a read of it got n messages (undecodable ones counted) or
// ended with no error but an empty window.
func (p *polledTiers) read(tier string, n int, err error) {
	if n > 0 || err == nil || errors.Is(err, jetstream.ErrNoMessages) {
		p.note(tier)
	}
}

func (p *polledTiers) merge(o polledTiers) {
	p.local = p.local || o.local
	p.global = p.global || o.global
}

// list is the polled field: local before global, and empty rather than null.
func (p polledTiers) list() []string {
	out := []string{}
	if p.local {
		out = append(out, "local")
	}
	if p.global {
		out = append(out, "global")
	}
	return out
}

// emptyNote is the note on a wait that returned nothing. Beside a global
// warning it must not call the result silence.
func emptyNote(globalWarn string) string {
	if globalWarn != "" {
		return "no message within the window; not a clean silence, see global_warning"
	}
	return "no message within the window; this is silence, not failure"
}

func toolWait(ctx context.Context, bus *Bus, raw json.RawMessage) (result any, err error) {
	release, since, ok := bus.openWait()
	if !ok {
		return nil, fmt.Errorf("another wait_for_message is already open in this session (since %s); nothing was read. Wait for its result, then call again.", since.UTC().Format(time.RFC3339))
	}
	defer release()
	bus.noteWaited()
	// A catch-up counts the global inbox, so not when the hub did not answer;
	// the heartbeat evaluates it again.
	defer func() {
		if !hubSilent(ctx) {
			bus.evalCatchup(ctx)
		}
	}()
	// After the reads below, so a gap before mail they delivered is recorded.
	defer func() {
		bus.lookExpiry(ctx)
		if err == nil {
			bus.addRecordedLoss(ctx, result)
		}
	}()
	ctx = context.WithValue(ctx, lookedByCaller{}, true)
	a := parseWaitArgs(raw)
	if a.Older {
		return bus.readOlder(ctx, max(a.Max, 1))
	}
	// Every hub step below spends this one allowance (deaf_seat.go).
	ctx = withHubBudget(ctx, time.Duration(a.TimeoutSeconds)*time.Second)
	// Under the strict rule held mail must not stay behind: a wait that names
	// no max returns everything waiting, in the batch shape.
	everything := a.MaxUnset && bus.strictDrain
	if everything {
		a.Max = maxDrain
	}
	// Mail whose reply nobody read (a late cancel) comes back first.
	if items := bus.takeReturned(a.Max); len(items) > 0 {
		if al := ackLaterFrom(ctx); al != nil {
			al.carry(items)
		}
		return returnedResult(ctx, bus, a, items), nil
	}
	if everything {
		return toolWaitAll(ctx, bus, a)
	}
	if a.Max > 1 {
		return toolWaitBatch(ctx, bus, a)
	}
	var (
		res       pollResult
		inherited string
		localWarn string
	)
	// A successor looks at its own waiting mail, then at the predecessor's, before
	// it blocks: with a long timeout the inherited mail is handed over at once,
	// one message per call, and not one per timeout.
	if len(bus.inheritSources()) > 0 {
		// Ask the hub first, as receiveTiered does: mail found here ends the call.
		bus.globalMu.Lock()
		attached := bus.global != nil
		bus.globalMu.Unlock()
		var unheard string
		if attached {
			if _, gerr := bus.globalReady(ctx); gerr != nil {
				unheard = gerr.Error()
			}
		}
		if w := bus.ownWaiting(ctx, &res); w != nil {
			res.Env, res.Tier, res.Seq = w.Env, w.Tier, w.Seq
			if !strings.Contains(res.GlobalWarn, unheard) {
				res.GlobalWarn = joinWarn(res.GlobalWarn, unheard)
			}
			res.GlobalWarn = bus.addHubNotes(res.GlobalWarn, true)
		} else if it, warn := bus.inheritedOne(ctx); it != nil {
			res.Env, res.Tier, res.Seq, inherited = it.Env, it.Tier, it.Seq, it.InheritedFrom
		} else {
			localWarn = warn
		}
	}
	if res.Env == nil {
		warn, polled := res.GlobalWarn, res.Polled
		res, err = bus.receiveTiered(ctx, time.Duration(a.TimeoutSeconds)*time.Second)
		res.GlobalWarn = joinWarn(warn, res.GlobalWarn)
		res.Polled.merge(polled)
		if err != nil && !errors.Is(err, jetstream.ErrNoMessages) {
			return nil, err
		}
		// Inherited mail that arrived while the poll blocked.
		if res.Env == nil {
			if it, warn := bus.inheritedOne(ctx); it != nil {
				res.Env, res.Tier, res.Seq, inherited = it.Env, it.Tier, it.Seq, it.InheritedFrom
			} else {
				localWarn = joinWarn(localWarn, warn)
			}
		}
	}
	resolveRelaySession(ctx, res.Env)
	out := map[string]any{"message": res.Env}
	if inherited != "" {
		out["inherited_from"] = inherited
		if age := sentAge(res.Env); age != nil {
			out["age_seconds"] = *age
		}
	}
	if localWarn != "" {
		out["local_warning"] = localWarn
	}
	if res.Env == nil {
		out["note"] = emptyNote(res.GlobalWarn)
		if e := bus.expiredUnread(ctx); e != "" {
			out["expired_unread"] = e
		}
		if e := bus.globalExpiredUnread(ctx); e != "" {
			out["global_expired_unread"] = e
		}
		if !hubSilent(ctx) {
			beatSilence(ctx, bus, time.Now())
		}
	} else {
		out["tier"] = res.Tier
		// Inherited mail is read outside res; its tier was read all the same.
		res.Polled.note(res.Tier)
		bus.addHeld(out, []drained{{Env: res.Env, Tier: res.Tier, Seq: res.Seq}})
		if bus.handled != nil {
			// The full form carries the sequence; mark_handled takes the
			// message_id and tier.
			out["sequence"] = res.Seq
			out["handled_note"] = "not acked: record it with mark_handled (the message_id and tier above)"
		}
	}
	out["polled"] = res.Polled.list()
	// A global-tier failure is reported beside the answer rather than instead
	// of it: the local tier keeps working through a hub outage, so the poll
	// does too, and the caller still hears that the hub did not answer.
	if res.GlobalWarn != "" {
		out["global_warning"] = res.GlobalWarn
	}
	if r := bus.takeResumed(); len(r) > 0 {
		out["resumed"] = r
	}
	if n := bus.presenceNotices(); len(n) > 0 {
		out["presence_notice"] = n
	}
	return out, nil
}

// returnedResult answers a wait from the returned queue, in the shape the
// wait would have used.
func returnedResult(ctx context.Context, bus *Bus, a waitArgs, items []drained) map[string]any {
	for _, it := range items {
		resolveRelaySession(ctx, it.Env)
	}
	note := "returned: the reply that first carried this mail was cancelled after it was written; it is not new mail"
	if a.Max > 1 {
		rem, failed := bus.remainingRead(ctx)
		beatLastDrain(rem, failed, time.Now())
		out := map[string]any{
			"messages": items, "count": len(items), "order": batchOrderNote,
			"returned": len(items), "returned_note": note, "remaining": rem,
			"polled": polledTiers{}.list(), // no inbox is read for returned mail
		}
		discarded := 0
		for _, it := range items {
			if it.AfterDiscard {
				discarded++
			}
		}
		if line := bus.tierDrain(items, discarded); line != "" {
			out["fact_line"] = line
		}
		bus.addHeld(out, items)
		return out
	}
	out := map[string]any{
		"message": items[0].Env, "tier": items[0].Tier,
		"returned": true, "returned_note": note,
		"polled": polledTiers{}.list(),
	}
	if items[0].InheritedFrom != "" {
		out["inherited_from"] = items[0].InheritedFrom
	}
	return out
}

// toolWaitBatch is wait_for_message with max > 1. The single form keeps its
// result shape exactly, so existing callers see no change.
func toolWaitBatch(ctx context.Context, bus *Bus, a waitArgs) (any, error) {
	res, err := bus.receiveBatch(ctx, time.Duration(a.TimeoutSeconds)*time.Second, a.Max)
	if err != nil {
		return nil, err
	}
	return batchResultOf(ctx, bus, res)
}

// batchResultOf shapes what a batch drain returned.
func batchResultOf(ctx context.Context, bus *Bus, res batchResult) (any, error) {
	items := res.Items
	if items == nil {
		items = []drained{}
	}
	for _, it := range items {
		resolveRelaySession(ctx, it.Env)
		res.Polled.note(it.Tier)
	}
	if al := ackLaterFrom(ctx); al != nil && res.Discarded > 0 {
		al.noteDiscarded(res.Discarded)
	}
	line := bus.tierDrain(items, res.Discarded)
	out := map[string]any{
		"messages": items,
		"count":    len(items),
		"order":    batchOrderNote,
		"polled":   res.Polled.list(),
	}
	if line != "" {
		out["fact_line"] = line
	}
	bus.addHeld(out, items)
	if len(items) == 0 {
		out["note"] = emptyNote(res.GlobalWarn)
		if e := bus.expiredUnread(ctx); e != "" {
			out["expired_unread"] = e
		}
		if e := bus.globalExpiredUnread(ctx); e != "" {
			out["global_expired_unread"] = e
		}
		if !hubSilent(ctx) {
			beatSilence(ctx, bus, time.Now())
		}
	} else {
		rem, failed := bus.remainingRead(ctx)
		out["remaining"] = rem
		beatLastDrain(rem, failed, time.Now())
	}
	if res.Discarded > 0 {
		out["discarded"] = res.Discarded
		out["discarded_note"] = "undecodable messages were terminated and skipped so the rest of the batch could return"
	}
	if res.LocalWarn != "" {
		out["local_warning"] = res.LocalWarn
	}
	for _, it := range items {
		if it.AckUnconfirmed {
			out["ack_note"] = "a message marked ack_unconfirmed may be delivered once more later; it is returned rather than risk losing it"
			break
		}
	}
	if res.GlobalWarn != "" {
		out["global_warning"] = res.GlobalWarn
	}
	if r := bus.takeResumed(); len(r) > 0 {
		out["resumed"] = r
	}
	if n := bus.presenceNotices(); len(n) > 0 {
		out["presence_notice"] = n
	}
	return out, nil
}

func toolSummary(ctx context.Context, bus *Bus, raw json.RawMessage) (any, error) {
	var a struct {
		Limit int `json:"limit"`
	}
	_ = json.Unmarshal(raw, &a)
	if a.Limit <= 0 {
		a.Limit = summaryDefault
	}
	if a.Limit > summaryMax {
		a.Limit = summaryMax
	}
	res, err := bus.summarizeInbox(ctx, a.Limit)
	if err != nil {
		return nil, err
	}
	out := map[string]any{
		"lane":    res.Lane,
		"summary": res.Summary,
		"waiting": res.Expected,
		"read":    res.Read,
		"note":    "nothing was acked; drain in order with wait_for_message max=N",
	}
	if ff := bus.forFilterSummary(); ff != nil {
		out["for_filter"] = ff
	}
	for tier, exp := range res.Expected {
		if uint64(res.Read[tier]) < exp {
			out["partial"] = "fewer messages were read than the consumer reports waiting (limit reached, or read raced a drain); the counts cover what was read"
		}
	}
	if len(res.MaybeConsumed) > 0 {
		out["maybe_consumed"] = res.MaybeConsumed
		out["maybe_consumed_note"] = "more messages were listed than the consumer reports waiting: some above the ack floor were already consumed out of order, and the summary cannot tell which, so counts and flags may include them"
	}
	if n := bus.returnedCount(); n > 0 {
		out["returned"] = n
		out["returned_note"] = "mail whose first reply was cancelled after it was written; the next wait_for_message returns it first, and it is not counted in the summary above"
	}
	if res.GlobalWarn != "" {
		out["global_warning"] = res.GlobalWarn
	}
	if res.LocalWarn != "" {
		out["local_warning"] = res.LocalWarn
	}
	if n := bus.presenceNotices(); len(n) > 0 {
		out["presence_notice"] = n
	}
	// A durable the broker lost and the summary rebuilt is reported here as it
	// is in wait_for_message, so the loss is not absorbed (director#269).
	if r := bus.takeResumed(); len(r) > 0 {
		out["resumed"] = r
	}
	if st := bus.startLinesCopy(); len(st) > 0 {
		out["start"] = st
	}
	if bus.handled != nil {
		rows := res.ReadUnhandled
		if rows == nil {
			rows = []unhandledRow{}
		}
		out["read_unhandled"] = rows
		out["read_unhandled_note"] = "delivered to this session and not yet recorded with mark_handled; not counted in the summary above"
		if len(res.Rejected) > 0 {
			out["rejected"] = res.Rejected
			out["rejected_note"] = "envelopes the handled mode could not key or trusted no further (no message_id, or a message_id reused with different bytes); each was recorded and Termed, never returned"
		}
	}
	return out, nil
}

func toolRoster(ctx context.Context, bus *Bus) (any, error) {
	rows, globalWarn, err := bus.rosterMerged(ctx)
	if err != nil {
		return nil, err
	}
	out := map[string]any{"present": rows, "count": len(rows)}
	if globalWarn != "" {
		out["global_warning"] = globalWarn
	}
	return out, nil
}

func toolPresence(ctx context.Context, bus *Bus, raw json.RawMessage) (any, error) {
	var a struct {
		State string `json:"state"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}
	if a.State == "" {
		a.State = "idle"
	}
	held := bus.catchingUp() && a.State != stateCatchingUp
	globalWarn, err := bus.setPresence(ctx, a.State)
	if err != nil {
		return nil, err
	}
	out := map[string]any{"status": "presence recorded", "state": a.State}
	if held {
		// The request is recorded and applies when the catch-up ends: say why the
		// state did not change and how many messages are waiting.
		out["state"] = stateCatchingUp
		out["requested"] = a.State
		if n, ok := bus.waitingNow(ctx); ok {
			out["waiting"] = n
		}
		out["note"] = "presence stays catching-up until every source is drained and wait_for_message has been called once since connect; your request is recorded and applies then"
	}
	if globalWarn != "" {
		out["global_warning"] = globalWarn
	}
	return out, nil
}

func toolBroadcast(ctx context.Context, bus *Bus, raw json.RawMessage) (any, error) {
	var a struct {
		Team, Text string
		Workspace  string `json:"workspace"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, bus.refuseArgs(ctx, raw, err)
	}
	ws := a.Workspace
	if ws == "" {
		ws = bus.self.Workspace
	}
	// The envelope as the caller addressed it, so a refusal of the whole
	// broadcast is audited with what was asked for (LR-6).
	asked := newEnvelope(bus.self)
	if a.Team == "" {
		asked.Recipient.Address = "broadcast://" + ws
	} else {
		asked.Recipient.Address = "broadcast://" + ws + "/" + a.Team
	}
	asked.Recipient.Team = a.Team
	asked.Performative = "INFORM"
	asked.Content = Content{Type: "text", Data: a.Text}
	if err := validToken("broadcast workspace", ws); err != nil {
		return nil, bus.refuseEnvelope(ctx, asked, "validate", err)
	}
	if a.Team != "" {
		if err := validToken("broadcast team", a.Team); err != nil {
			return nil, bus.refuseEnvelope(ctx, asked, "validate", err)
		}
	}
	return broadcastFanout(ctx, bus, ws, a.Team, asked)
}

// broadcastFanout is the one path to a broadcast, from the broadcast tool and
// from send_message to a broadcast:// address alike (director#121). It
// resolves the scope from live presence, refuses at zero before any publish,
// and otherwise sends the template's performative, content and reply fields
// to each seat as its own durable agent:// message. A broadcast is a fan-out
// of durable directed sends; it used to publish core NATS to a subject no
// stream captures and answer "broadcast sent" to a message that reached no
// one. Every refusal is audited (LR-6): a refusal of the whole broadcast with
// tmpl, the envelope as the caller addressed it, and each refused copy with
// its own envelope.
func broadcastFanout(ctx context.Context, bus *Bus, ws, team string, tmpl *Envelope) (any, error) {
	targets, scan, err := bus.broadcastRecipients(ctx, ws, team)
	if err != nil {
		return nil, bus.refuseEnvelope(ctx, tmpl, "resolve", err)
	}
	if len(targets) == 0 {
		return nil, bus.refuseEnvelope(ctx, tmpl, "resolve", noBroadcastRecipientsErr(ws, team, scan))
	}
	// One conversation for the whole fan-out; one message id per recipient, so
	// each inbox dedupes and each audit record stands alone.
	conv := tmpl.ConversationID
	sent := []string{}
	failed := []map[string]string{}
	for _, t := range targets {
		e := newEnvelope(bus.self)
		e.ConversationID = conv
		e.CorrelationID = tmpl.CorrelationID
		e.InReplyTo = tmpl.InReplyTo
		e.ReplyBy = tmpl.ReplyBy
		e.Recipient.Address = "agent://" + t.Team + "/" + t.ID
		e.Performative = tmpl.Performative
		e.Content = tmpl.Content
		if err := e.validate(); err != nil {
			return nil, bus.refuseEnvelope(ctx, e, "validate", err)
		}
		if _, err := bus.publish(ctx, e, ws); err != nil {
			// One recipient refused is not the broadcast refused: the others
			// still go. The refused copy is audited like any refused send.
			body, _ := json.Marshal(e)
			failed = append(failed, map[string]string{
				"to":    e.Recipient.Address,
				"error": err.Error(),
				"audit": bus.auditRefusal(ctx, e.MessageID, refusalStage(err, "publish"), body, err),
			})
			continue
		}
		sent = append(sent, e.MessageID)
	}
	// Nothing was accepted for delivery when every copy failed, so the
	// broadcast is a refusal, not a success with an empty sent list. Each
	// copy's own refusal is already audited above; the error names them all.
	if len(sent) == 0 {
		return nil, allFailedErr(ws, team, failed)
	}
	return map[string]any{
		"status":             "accepted for delivery",
		"recipients":         len(targets),
		"conversation_id":    conv,
		"sent":               sent,
		"failed":             failed,
		"skipped_unreadable": scan.Unreadable,
		"note":               "accepted is not delivered or read; each recipient reports those (R-08)",
	}, nil
}

// allFailedErr refuses a broadcast whose every per-seat send failed. Live
// seats were found, so the refusal is not a claim that no one is live; it
// names each seat, its error, and where its refused copy was recorded.
func allFailedErr(ws, team string, failed []map[string]string) error {
	scope := fmt.Sprintf("workspace %q", ws)
	if team != "" {
		scope = fmt.Sprintf("workspace %q team %q", ws, team)
	}
	parts := make([]string, 0, len(failed))
	for _, f := range failed {
		parts = append(parts, fmt.Sprintf("%s: %s (audit: %s)", f["to"], f["error"], f["audit"]))
	}
	return fmt.Errorf("broadcast to %s reached no one: 0 of %d per-seat sends were accepted, so nothing was sent and the broadcast is refused rather than reported as accepted (R-92). %s", scope, len(failed), strings.Join(parts, "; "))
}

// noBroadcastRecipientsErr refuses a broadcast no live seat would receive,
// before any publish, and says only what the scan established (finding-188).
func noBroadcastRecipientsErr(ws, team string, scan presenceScan) error {
	scope := fmt.Sprintf("workspace %q", ws)
	if team != "" {
		scope = fmt.Sprintf("workspace %q team %q", ws, team)
	}
	if scan.Unreadable > 0 || scan.Incomplete > 0 {
		return fmt.Errorf("no usable live presence in %s other than the sender, and %d record(s) could not be used (%d unreadable, %d incomplete), so whether anyone is live was NOT established; this is not a report that no one is. Broadcast refused before publish rather than sent to no one (R-92)", scope, scan.Unreadable+scan.Incomplete, scan.Unreadable, scan.Incomplete)
	}
	return fmt.Errorf("no live presence in %s other than the sender (%d presence key(s) read, %d in scope); no session would receive this broadcast, so it is refused before publish (R-92)", scope, scan.Keys, scan.Matched)
}

// batchOrderNote says what a batch result's order means. The list is grouped
// local first, then global; the budget is split by turn (drain.go), so the
// order of the list is not a priority (director#260).
const batchOrderNote = "listed local first, then global; each tier oldest first; the budget is split by turn between the tiers, so the list order is not a delivery priority"
