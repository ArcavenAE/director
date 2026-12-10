# director-mcp under freehand's MCP client

- **Date:** 2026-12-10, revised the same day after review.
- **Status:** design for review. Nothing is built. Director ruled the route on 2026-12-10 (01M9GEK1RA): route 3c, a bridge in marvel's ACP driver (section 6).
- **Author:** team arcaven, role architect, on bd aae-orc-uqigt (gap F2 of the freehand parity plan, anchor aae-orc-q4bl7).
- **Method:** read-only. director at `647601ad`, freehand-ai 0.1.5 read from its installed source. No model was run and no freehand session was started.

The fleet plans to run freehand seats, and a seat that cannot hold presence on the bus is a seat other seats cannot send to. director-mcp assumes one long-lived stdio process per seat. freehand gives its model one tool, bash, and reaches an MCP server with `freehand mcp call <server> <tool> '<json>'`. It either starts the server for each call or keeps it behind a socket that closes after 5 minutes idle. Over ACP, freehand starts and kills a supplied stdio server itself. This note settles what each mode does to presence, durables, mail and process lifetime, and records the route director chose.

## 1. Premises

Each line was read at the pin. f: is `freehand/` in the freehand-ai 0.1.5 wheel.

- director-mcp serves one client on stdin for its life (`cmd/director-mcp/main.go:265`), writes presence at start, renews it on a 30 s timer against a 90 s TTL (`main.go:316-332`, `askledger.go:22`), and deletes it on an orderly exit (`main.go:357-362`).
- Each process mints a fresh instance ULID (`bus.go:70-74`) and binds a durable named `mcp_<agent>_<instance>`, plus `-role` for a role holder (`localrecover.go:74-80`). The durable's inactive threshold is 8 days (`bus.go:172`, `:434`).
- A new instance resumes after the ack floor of the same agent's departed durables. A live sibling's position is not taken: a second live session of one agent gets its own full copy (`bus.go:410-423`, R-50).
- A successor inherits its predecessor's unread mail only after three empty presence reads in a row, 60 to 90 s at the 30 s beat (`localinherit.go:1-8`, `:55-70`).
- The cue is a `notifications/claude/channel` line on stdout. The shim declares the channel only when the client's `initialize` names a measured protocol version, `2025-11-25` at the pin (`cue.go:62`, `:250-261`, `mcp.go:299-307`, `:536-547`). A seat without a cue reads by `wait_for_message`, whose wait is at most 120 s (`tools.go:83`), with the drain tier marking routine batches (`drain_tier.go:3-6`).
- The shim sends marvel a `bus.beat` on its presence timer (`busbeat.go:1-12`).
- freehand's MCP client speaks protocol `2025-06-18` (f `mcp.py:42`). So the cue is off at the handshake for any freehand connection, whatever carries it.
- freehand's call timeout is 120 s by default (f `mcp.py:43`; `freehand mcp call --timeout`, `cli.py:1302`), and the ACP path caps it at 120 s (f `acp_mcp.py:209`).
- freehand's default MCP client starts the server for each call, passes it `os.environ` merged with the spec's `env`, and closes it after the call (f `mcp.py:12`, `:73-80`).
- With `"persistent": true`, the first call starts `freehand mcp _daemon <name>` with `start_new_session=True`. That daemon keeps one server alive behind a 0600 Unix socket and exits after 300 s with no call (f `mcp.py:44`, `:344-345`, `:437-449`). Its idle clock restarts after each request (f `mcp.py:373-424`). The idle time is a constant, and the help text says "idle timeout 5 min" (f `cli.py:1287`).
- The socket path is `$FREEHAND_HOME/mcp/<name>-<sig>.sock`, where `sig` hashes the command, args, cwd and the expanded spec env. When that path would pass 96 bytes, it falls back to `<tmp>/fh-mcp-<uid>-<sig>.sock` (f `mcp.py:279-292`).
- freehand's MCP client "asks for tools and nothing else" and answers a server's own requests "not supported" (f `mcp.py:17-18`).
- A `url` server is spoken to over streamable HTTP: one POST per message, with the spec's headers (f `mcp.py:150-200`). On the settings path, `${NAME}` in a header is expanded from the environment. On the ACP path it is not: an ACP client gives an `http` server's headers as literal name and value pairs (f `acp_mcp.py:44-58`), `validate` marks the spec `_literal` (`:81`), and `Http` takes the values as given (f `mcp.py:154-155`). The model's `freehand mcp call` sees only the broker socket, never the URL or the headers (f `acp_mcp.py:1-5`, `:120-124`, `mcp.py:478-480`). The URL must be `http` or `https` with a hostname, so freehand cannot reach a Unix socket by URL (f `acp_mcp.py:59-70`; the client is `urllib`, f `mcp.py:168`).
- Over ACP, a client supplies a spec, not a connection (f `acp_mcp.py:31-82`). For a stdio spec, `Slot.request` starts a freehand worker on the first tool call, and the worker starts the server (f `acp_mcp.py:175-220`, `:313-325`). `Slot.stop` kills the server's process group with SIGKILL (f `acp_mcp.py:164-173`). It runs on broker close, on a cancelled turn while a call is active (`Broker.cancel`, f `acp_mcp.py:297-301`), and on any failed or timed-out request (f `acp_mcp.py:214-215`).
- director-mcp has no HTTP transport at the pin (`git grep -i streamable` and `ListenAndServe` in `cmd/director-mcp` find nothing).

## 2. Per-call mode

Every `freehand mcp call director <tool>` starts director-mcp, connects, writes presence, does one tool call, deletes presence and exits.

- **Presence.** The seat is present only while a call runs. Between calls it reads as absent. A send that resolves the workspace from live presence is refused, and the roster drops the seat.
- **Durables.** Each call mints an instance, so each call creates a durable that lives 8 days after its last use. A seat that drains every two minutes leaves about 720 durables a day on AGENT_INBOX.
- **Mail.** Nothing is lost: each new durable starts after the departed durables' ack floor. Two calls that overlap are two live instances, though, and the second gets its own full copy (R-50), so a message can be read twice.
- **Cue.** None.
- **Successor.** The predecessor reads as gone between calls, so a successor can start its inheritance while the predecessor still runs.

Verdict: unusable for a seat. Presence and inheritance both read wrong.

## 3. Persistent mode

One director-mcp stays up behind freehand's socket while calls keep arriving within 300 s.

- **Presence across the idle exit.** While the daemon lives, the shim's own timer renews presence, whether or not the model calls. After 300 s with no call the daemon exits, and presence is deleted on that orderly exit. An idle seat drops off the roster and refuses sends for as long as it stays idle. That covers a long build, a model waiting on a human, and the gap between headless runs.
- **Durable naming and mail recovery across restarts.** Each daemon restart is a new instance and a new durable. Mail survives, because the new durable resumes after the departed one's floor. The cost is one durable per restart rather than one per call: tens a day, each held 8 days.
- **The socket key.** `sig` covers the spec env. Two seats share one daemon, and so one agent id, when they share the socket directory and their spec env expands to the same values. A private `FREEHAND_HOME` per seat keeps the directories apart. The `<tmp>` fallback drops the home, so there two seats with identical spec env under one uid collide. The spec must carry the seat's identity, `"env": {"DIRECTOR_AGENT_ID": "${MARVEL_SESSION}"}`, so `sig` differs per seat on either path.
- **The orphaned daemon.** The daemon is in its own session, so closing the seat's pane does not signal it. A seat that dies right after a call leaves the daemon renewing presence for about 300 s. If the daemon is then killed hard rather than idling out, the row holds for up to the 90 s TTL more. That is about 390 s, or 6.5 minutes, of a dead seat reading live. The successor's inheritance follows 60 to 90 s after the row goes, so up to about 8 minutes in the worst case.
- **The wait meets the call timeout.** An empty 120 s `wait_for_message` meets freehand's 120 s call timeout, and can come back as "no answer from the server" rather than as silence.
- **Cue.** None: the protocol mismatch closes it at the handshake.

Verdict: workable for one test seat, with presence gaps while idle and a dead seat reading live for up to about 6.5 minutes.

## 4. Routes

1. **Persistent mode with seat-unique env.** No director change. The adapter seeds the spec with `persistent: true` and the seat's identity in `env`. The seat text (F7, aae-orc-kyttn) tells the seat to drain at least every four minutes while it works, with a wait of at most 100 s. Costs: section 3.
2. **A bash-callable director CLI.** A per-call client with the same identity problem as section 2, unless director gains a stateless client mode. That mode would bind one durable per agent without an instance and write no presence, which breaks R-50's one-durable-per-session rule and moves presence to someone else. Not chosen.
3. **A seat-lifetime director-mcp held outside freehand.**
   - **(3a) A stdio server supplied over ACP.** Ruled out by review finding F1. freehand, not the driver, starts the server, on the first tool call. It kills it with SIGKILL on close, on a cancelled turn and on any failed or timed-out request (section 1). director-mcp then never reaches its orderly deregister, presence holds for up to the 90 s TTL after each kill, and the next call is a new instance and a new durable. The driver cannot hold a stdio server on this path.
   - **(3b) An HTTP transport for director-mcp.** Considered and held. director-mcp would gain streamable HTTP, and the driver would hand freehand its `url`. Its case was reuse by other non-stdio harnesses, which no current need asks for.
   - **(3c) A bridge in marvel's driver.** Chosen (section 6). The driver holds one stdio director-mcp for the seat's life and serves it to freehand at a loopback `url` with a per-seat token.

## 5. Route 3c, what it needs and what it changes

What the bridge does (marvel work, in the ACP driver):
- **One upstream session for the seat's life.** The driver starts director-mcp over stdio when the seat starts, as its MCP client, and stops it with a signal when the seat ends. director-mcp keeps one instance, one durable pair and one presence row from launch to an orderly deregister (`main.go:357-362`).
- **Long downstream sessions.** On the ACP path the slot's worker holds one `mcp.Client` for the slot's life (f `acp_mcp.py:313-325`). It sends `initialize` once and keeps the `Mcp-Session-Id` the bridge returns for every later call (f `mcp.py:164-171`, `:222-230`). A fresh `initialize` comes only after `Slot.stop`: on close, a cancelled turn or a failed request. The bridge must accept a downstream session that lives for many calls, and a new `initialize` after any slot restart. It answers each downstream `initialize` itself and forwards each tool call upstream as it comes. director-mcp runs each `tools/call` on its own goroutine (`mcp.go:203-206`, `:213-241`), so no tool waits behind an open `wait_for_message`. Only waits are one at a time, because director-mcp refuses a second open wait at once (`tools.go:432-448`, `:500-503`; aae-orc-jnxus, `onewait_test.go:10`). Concurrency stops at freehand, though: `Slot.request` refuses a second call on the same server while one is open, with "This session MCP server is busy." (f `acp_mcp.py:175-178`). So while a seat's wait is open, its other director calls are refused for the wait's length. The seat text (F7, aae-orc-kyttn) says so: keep waits short while other director work is pending. (A `url` server on the settings path gets a new session per call, f `mcp.py:476-483`, but route 3c does not use that path.)
- **The bind and the token.** Loopback TCP only, because freehand's URL must be `http` or `https` with a hostname (f `acp_mcp.py:59-70`). The token is per seat and checked on every request in constant time. The driver mints it and puts it in the `headers` list of the `mcpServers` entry it sends over ACP, as a literal value. It never enters freehand's environment, so no shell the model runs can read it, and it is never on argv. A request without it is refused before anything is forwarded.
- **The wait cap.** The bridge clamps `wait_for_message`'s `timeout_seconds` to 100 s, below freehand's 120 s call timeout, so an empty wait returns as silence.
- **An abandoned wait.** A cancelled turn during a forwarded `wait_for_message` kills the slot's worker (f `acp_mcp.py:297-301`, `:164-173`), and the downstream connection closes. Left alone, the upstream wait would stay open for up to 100 s, and the seat's next wait would be refused, because only one wait may be open. That refusal is a tool result with `isError` (`mcp.go:401-411`), which freehand does not raise on: it raises only on a JSON-RPC `error` (f `mcp.py:252-254`). So the refusal does not run `Slot.stop`, but it reaches the seat as a failed wait. A next wait that queued past freehand's 120 s timeout would run `Slot.stop` (f `acp_mcp.py:214-215`). The bridge does not hold results. It cancels the upstream call, using director-mcp's own cancel path:
  - **Trigger.** The bridge sees the downstream gone before it has written the response: the downstream connection closes, or the write fails. It then sends `notifications/cancelled` naming the upstream request id at once.
  - **What director-mcp does.** A wait acks only after its reply is written, and a call cancelled before then gives its mail back with a Nak (`ackafter.go:1-10`). A cancel that crosses a reply already written puts that reply's mail on an in-process returned queue within the `late_cancel_window` threshold (`ackafter.go:12-17`, `:27`, `mcp.go:483`). The next wait returns that mail first (`tools.go:509-515`). The cancel also ends the call, which frees the wait slot (`tools.go:432-435`, `mcp.go:244-262`).
  - **The marker.** Mail served again from the returned queue is marked by director-mcp's own fields: `returned` (a count) and `returned_note` (`tools.go:603-610`, `:737`). A test asserts those. The bridge adds no marker of its own.
  - **The bridge's rule.** After it sends the cancel, the bridge drops any reply that still arrives for that id, because director-mcp's returned queue now owns that mail. A call cancelled before its reply gets no response (`mcp.go:390-399`), so the bridge has no end-of-call signal to wait on. It forwards the next downstream wait at once. On the refusal "another wait_for_message is already open" (`tools.go:501-503`), which reads nothing, it retries until 5 s have passed, then answers the downstream wait as silence. Each later wait repeats the same rule, so the downstream call never runs into freehand's 120 s timeout (5 s plus a wait clamped to 100 s is at most 105 s).
  - **No bridge file.** The bridge keeps no copy, so there is no held file. Two residuals remain.
    - **director-mcp's documented one.** A process that dies holding returned mail loses it from the bus, and its log names each message id for recovery by hand (`ackafter.go:15-17`). Under 3c that is the seat's own director-mcp, stopped in order at seat end.
    - **A reply written to a worker that is already gone.** Writing the response can succeed into the socket buffer of a downstream that has just been killed. director-mcp has then acked the mail, and the bridge believes it delivered. The late-cancel path covers it only if the bridge cancels within `late_cancel_window`, 30 s by default (`handled.go:83`, `mcp.go:279-283`). A downstream connection close is no signal here: freehand's HTTP client opens one connection per message and closes it after each reply (f `mcp.py:168-171`). The trigger is a slot restart instead. The slot sends one call at a time and its worker reads each reply before it sends the next request (f `acp_mcp.py:177-178`, `:313-325`), so only the last response written on a session can be unread, and only when that response was a wait reply. If a fresh downstream `initialize` arrives within 30 s after the previous session's last response, and that response was a wait reply, the bridge sends a late cancel naming that one upstream call; earlier replies on the session were read and are never cancelled. director-mcp then returns the mail to the next wait, marked `returned`. If the worker had in fact read that reply, the cost is the same mail served twice, never a loss. That trade holds only if the seat reads returned mail: director-mcp marks it "it is not new mail" (`tools.go:603`, `:737`), but under this trigger it may never have reached the model. So the seat text (F7, aae-orc-kyttn) treats returned mail as possibly unseen and reads it like new mail. The restart is lazy: the fresh `initialize` arrives only with the seat's next director call (f `acp_mcp.py:164-166`, `:186-190`, `:314-315`). A seat that makes no director call within 30 s of the kill, an idle seat for one, falls in the case that is not covered: a restart later than 30 s. For that case the bridge logs, for every wait reply it writes, the downstream session id and each message id, so the gap is recoverable by hand like director-mcp's own.
  - **Scope.** Only `wait_for_message` consumes mail, so only it needs this. A `send_message` whose reply is lost to a cancel still gets the cancel, but its send may already have gone out, and nothing is lost. The risk is a duplicate if the seat sends again. That stays with the seat: the seat text (F7, aae-orc-kyttn) tells a seat that lost a send's reply to a cancel to check before sending again.
  - **Unrun.** This was read from source. F4 (aae-orc-v2xqv) confirms it with a stub client, in four cases: cancel before the reply; cancel crossing the reply; the next wait retried on the already-open refusal and answered as silence after 5 s; and a slot restart within 30 s after the session's last response was a wait reply, which returns the mail marked `returned`, while an earlier wait reply on that session is not cancelled.
- **The cue.** The driver is director-mcp's MCP client, so cue lines arrive on the stdout it reads. The driver turns each into a `session/prompt` to the seat (F10, aae-orc-r7bwd). The nonce self-test stays end to end: the prompt carries the nonce, and the cue is live only when the model calls `inbox_summary` with `cue_ack`.

What director needs: no new transport. director-mcp runs as it does under Claude Code.

Open fact, for F4 (aae-orc-v2xqv) to measure: the protocol version the driver presents in its `initialize`. director-mcp declares the cue only for a measured version, `2025-11-25` at the pin (`cue.go:62`). If the driver presents that version, the cue is declared to the driver; whether the cue and its self-test then behave as measured for Claude Code is what F4 measures. freehand's own `2025-06-18` never reaches director-mcp on this route.

How 3c changes the known costs:
- **Durables.** One director-mcp per seat life means one instance and one durable pair per seat, as for a Claude seat. Under 3c a durable is left behind only when the seat itself is replaced.
- **Orphan.** None from freehand. The process belongs to the driver, which stops it in order at seat end.
- **Socket key.** Not relevant. freehand starts no server for a `url` spec.

The interim: the bridge lives in the ACP driver, which is not built (it waits on the ACP seat shape, aae-orc-g0ij3). Until it exists, persistent mode stays the interim for one test seat. The bridge makes the interim moot once a freehand seat runs under the driver.

## 6. Ruling

Director ruled on 2026-12-10 (01M9GEK1RA), relayed by the supervisor, after review 6284536302:
- **Chosen: 3c.** A bridge in marvel's ACP driver holds one stdio director-mcp for the seat's life and serves it to freehand as a loopback `url` with a per-seat token. Director's reasons: the driver reads the cue lines and the seat deregisters in order at its end, while the case for 3b, a reusable transport, was speculative, and SOUL section 7 says to build what is needed.
- **Director gets no HTTP transport.** 3b is recorded as considered and held.
- **3a is ruled out** by review finding F1: `Slot.stop` kills the server with SIGKILL on close, cancel and failure, and the driver cannot hold a stdio server.
- **The wait cap.** 100 s is kept (review finding F2).
- **Open fact.** The protocol version the driver presents goes to F4 (aae-orc-v2xqv) to measure.
- **The interim.** Persistent mode with `DIRECTOR_AGENT_ID=${MARVEL_SESSION}` stays for one test seat until the bridge exists. Its 8-day durable per restart is a known cost of the interim only.

Two earlier rulings the same day are superseded: 01M9GCQKB6, which chose 3a on a mechanism the first draft described wrongly, and 01M9GEG03B, which chose 3b.

This recommendation is valid until 2026-12-17; the architect seat re-checks it then, because freehand is alpha and its MCP client may change.
