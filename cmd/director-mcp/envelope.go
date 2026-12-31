package main

// Director envelope v1. Matches
// aae-orc/docs/design/director-envelope-and-adapter-events.md section 2.
// This is the probe cut: the fields the shim reads or writes, validated with
// principal null (the identity plane attaches later, aae-orc-mqwk).

import (
	"errors"
	"strconv"
	"strings"
)

// wakeNow is the one value of the envelope's wake field.
const wakeNow = "now"

type Sender struct {
	AgentID   string `json:"agent_id"`
	Role      string `json:"role,omitempty"`
	Workspace string `json:"workspace"`
	Session   string `json:"session,omitempty"`  // the harness session UUID, marvel's to set (R-71); the shim leaves it unset
	Instance  string `json:"instance,omitempty"` // the shim process's ULID, the suffix of its durable; informational, self-asserted
	Principal any    `json:"principal"`          // RESERVED, null in Phase 0
	Team      string `json:"-"`                  // in-process routing only; not an envelope field (team lives on recipient)
	StandsIn  string `json:"-"`                  // DIRECTOR_STANDS_IN_FOR after validation; in-process only (standsin.go)
}

type Recipient struct {
	// agent://{team}/{id} | role://{team}/{role} | broadcast://{ws}[/{team}]
	// | global://director | role://director | global://{cluster}/supervisor
	Address string `json:"address"`
	// Team is empty for a global address: the global tier's subjects carry a
	// cluster and a role and no team, and a supervisor's team is a local fact
	// its presence record already carries (brief 8 section 2, R-94).
	Team string `json:"team,omitempty"`
}

type Content struct {
	Type string   `json:"type"` // text | task | result | signal | pointer
	Data string   `json:"data"`
	Refs []string `json:"refs,omitempty"`
}

type Envelope struct {
	SchemaVersion  int       `json:"schema_version"`
	MessageID      string    `json:"message_id"`
	CorrelationID  string    `json:"correlation_id,omitempty"`
	ConversationID string    `json:"conversation_id,omitempty"`
	InReplyTo      string    `json:"in_reply_to,omitempty"`
	Sender         Sender    `json:"sender"`
	Recipient      Recipient `json:"recipient"`
	Performative   string    `json:"performative"`
	Content        Content   `json:"content"`
	ReplyBy        string    `json:"reply_by,omitempty"`
	// Wake is the sender's optional raise: "now" makes the receiver classify the
	// message act (classify.go). It never lowers a message, and "now" is the only
	// value (aae-orc-admvc, party record 4ptdd-director-cue-2026-11-12, T2).
	Wake      string `json:"wake,omitempty"`
	ExpiresAt string `json:"expires_at,omitempty"`
	// ReachTest asks the director's shim to answer by itself, and Automatic
	// marks an answer no seat wrote (reachtest.go).
	ReachTest bool   `json:"reach_test,omitempty"`
	Automatic bool   `json:"automatic,omitempty"`
	SentAt    string `json:"sent_at"`
	Trace     struct {
		OtelTraceparent any `json:"otel_traceparent"`
	} `json:"trace"`
}

// The v1 performative subset (envelope doc section 2.2). Kept as a set so the
// shim rejects a typo rather than putting an unroutable verb on the bus.
var performatives = map[string]bool{
	"INFORM": true, "REQUEST": true, "AGREE": true, "REFUSE": true,
	"FAILURE": true, "CFP": true, "PROPOSE": true, "ACCEPT-PROPOSAL": true,
	"REJECT-PROPOSAL": true, "CANCEL": true, "QUERY": true, "NOT-UNDERSTOOD": true,
}

const maxEnvelopeBytes = 65536 // section 2.4: 64 KiB, larger goes by pointer

func (e *Envelope) validate() error {
	if e.SchemaVersion != 1 {
		return errors.New("schema_version must be 1")
	}
	if e.MessageID == "" {
		return errors.New("message_id required")
	}
	if !performatives[e.Performative] {
		return errors.New("unknown performative: " + e.Performative)
	}
	if e.Wake != "" && e.Wake != wakeNow {
		return errors.New("wake must be " + wakeNow + " when set, got " + strconv.Quote(e.Wake))
	}
	if e.Recipient.Address == "" {
		return errors.New("recipient.address required")
	}
	// The global forms are an address-grammar addition, not a schema change:
	// schema_version stays 1 and every other field means what it did (brief 8
	// section 6). recipient.team stays optional and is empty for a global
	// address, so validation must not ask for it.
	if !strings.HasPrefix(e.Recipient.Address, "agent://") &&
		!strings.HasPrefix(e.Recipient.Address, "role://") &&
		!strings.HasPrefix(e.Recipient.Address, "broadcast://") &&
		!strings.HasPrefix(e.Recipient.Address, "global://") {
		return errors.New("recipient.address must be agent:// role:// broadcast:// or global://")
	}
	if err := e.Content.validate(); err != nil {
		return err
	}
	return nil
}

// bodyBearing is the set of content types whose whole purpose is to carry a
// body in content.data. A pointer carries refs instead; a signal is a bare
// notification and may carry neither.
var bodyBearing = map[string]bool{"text": true, "task": true, "result": true}

// validate rejects a content block that would go on the bus empty. An envelope
// accepted for delivery with no body is silent loss, the failure class the
// director layer exists to prevent, so a body-bearing type with empty data is
// refused at the send boundary and surfaces to the caller as an error rather
// than a message_id. See the empty-body regression, 2026-09-13.
func (c *Content) validate() error {
	if c.Type == "" {
		return errors.New("content.type required")
	}
	if bodyBearing[c.Type] && c.Data == "" {
		return errors.New("content.data is empty for type " + c.Type + "; a body-bearing message must not be accepted for delivery empty (silent loss)")
	}
	if c.Type == "pointer" && len(c.Refs) == 0 {
		return errors.New("content.type is pointer but content.refs is empty; a pointer message must carry at least one ref")
	}
	return nil
}
