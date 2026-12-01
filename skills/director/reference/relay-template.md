# Relay template

A relay is a message director sends on someone's behalf or about someone's
ruling. Most misses in a relay are slips under rush: a claimed authority, a
misattributed sender, text sent to the wrong owner. Filling this template
before the send is the check inside the answer. It carries meaning, not
wording: nothing here limits how the message is phrased.

Fill every field. A field that cannot be filled is a reason not to send yet.

```
To:         <the address, and the seat or file that owns the matter>
From:       <who the receiver should think this comes from: director, or the
             human named, and only if the human said it in this conversation>
Authority:  <the ruling or instruction this rests on, quoted, with who gave it
             and when. "None, this is a question" is a valid entry.>
Ask:        <one line: the result to reach and why, its end state, and what
             the receiver may not decide>
Operator decision: <card file path, or none>
Context:    <the facts the receiver needs that it cannot get from the message
             alone, each with its source>
Lands in:   <where this text ends up (a pane, a file, a public thread) and who
             owns that place. Public destination: ids only, no private
             content.>
Reply by:   <a date or an event, or "no reply needed">
Log:        <the relay-log entry: `${DIRECTOR_HOME:-$HOME/.director}/bin/relay-log append --to <to> --text-file ...`>
```

A relay that asks the operator to decide and carries no card goes back to the seat. A card is a file that
`card-ingest parse` accepts; `card-ingest template` prints one to start from. Log the relay with
`relay-log append --card <path|none>` so the standing hook can count a question that has none.

A change to an order already sent goes as a REQUEST with `in_reply_to` set to
that order, names the order it changes as "FRAGO to <message id>", and sends
only what changed.

An order that follows a WARNO carries the line `WARNO <id>`.

## The three questions behind it

1. Authority: does this touch a standing ruling, or claim authority? Quote the
   ruling. If you cannot quote it, the message is a question, not an
   instruction, and says so.
2. Attribution: who said it, in which message? A paraphrase of a seat's report
   is not the human's word.
3. Destination: where does the text land, and does that file or seat own it? A
   message into another seat's pane or branch is a request to its owner.

Before an inject that ends in Enter, run `<checkout>/skills/director/scripts/composer-check` (see
SKILL.md, "Standing checklist").

## What this does NOT ask

- It does not forbid interpretation. Carrying meaning is the job (see
  `relay.md`); the template only makes the authority and the destination
  explicit.
- It is not a form the receiver must return. It is for the sender's own use
  before sending.

## WARNO: the warning order form

A WARNO goes as a bus INFORM in the shape below. Its first line and fields are
fixed, because receivers key on them; the wording inside each field stays free.
Mission may read "to be determined", and every other field is filled before the
notice goes. The WARNO is the message body, and the relay fields above are still
the sender's check on it.

```
WARNO <short id>: <one line>
Situation:          <why now, in one or two lines (for example an account at its
                    weekly limit, an ask about to land)>
Mission:            <what is coming and, where known, its end state. May read
                    "to be determined".>
Execution:          <initial intent; tasks to start now (reads, spikes, drafts): reads
                    start on receipt, and a spike or draft that changes state needs
                    its own grant; boundary and files; timeline, including when the
                    OPORD is expected>
Sustainment:        <resources to free or move, each as a proposal naming the grant
                    it needs>
Command and signal: <issuer, who acts, reply address, and "valid until <date>; <role>
                    re-checks then">
```

A WARNO is changed the way an order is, by a FRAGO to its message id.
It is withdrawn by a message that names its id.

When to send one, and what it may and may not do, are in SKILL.md, "Warning
orders (WARNO)".
