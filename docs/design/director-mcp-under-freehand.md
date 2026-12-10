# director-mcp under freehand's MCP client

- **Date:** 2026-12-10
- **Status:** design for review. Nothing is built. Director names the route; this note recommends one (section 5).
- **Author:** team arcaven, role architect, on bd aae-orc-uqigt (gap F2 of the freehand parity plan, anchor aae-orc-q4bl7).
- **Method:** read-only. director at `647601ad`, freehand-ai 0.1.5 read from its installed source. No model was run and no freehand session was started.

The fleet plans to run freehand seats, and a seat that cannot hold presence on the bus is a seat other seats cannot send to. director-mcp assumes one long-lived stdio process per seat. freehand gives its model one tool, bash, and reaches an MCP server with `freehand mcp call <server> <tool> '<json>'`, either by starting the server for each call or by keeping it behind a socket that closes after 5 minutes idle. This note settles what each mode does to presence, durables, mail and process lifetime, and recommends a route.

## 1. Premises

Each line was read at the pin. f: is `freehand/` in the freehand-ai 0.1.5 wheel.

- director-mcp serves one client on stdin for its life (`cmd/director-mcp/main.go:265`), writes presence at start, renews it on a 30 s timer against a 90 s TTL (`main.go:316-332`, `askledger.go:22`), and deletes it on an orderly exit (`main.go:352-357`).
- Each process mints a fresh instance ULID (`bus.go:70-74`) and binds a durable named `mcp_<agent>_<instance>`, plus `-role` for a role holder (`localrecover.go:74-80`). The durable's inactive threshold is 8 days (`bus.go:172`, `:434`).
- A new instance resumes after the ack floor of the same agent's departed durables. A live sibling's position is not taken: a second live session of one agent gets its own full copy (`bus.go:410-423`, R-50).
- A successor inherits its predecessor's unread mail only after three empty presence reads in a row, 60 to 90 s at the 30 s beat (`localinherit.go:1-8`, `:55-70`).
- The cue is a `notifications/claude/channel` line on stdout, gated by the client's handshake (`mcp.go:299-307`, `:536-547`). A seat without a cue reads by `wait_for_message`, with the drain tier marking routine batches (`drain_tier.go:3-6`).
- The shim sends marvel a `bus.beat` on its presence timer (`busbeat.go:1-12`).
- freehand's default MCP client starts the server for each call, passes it `os.environ` merged with the spec's `env`, and closes it after the call (f `mcp.py:12`, `:73-80`).
- With `"persistent": true` the first call starts `freehand mcp _daemon <name>` with `start_new_session=True`. That daemon keeps one server alive behind a 0600 Unix socket and exits after 300 s with no call (f `mcp.py:44`, `:344-345`, `:437-449`). The idle time is a constant; the help text says "idle timeout 5 min" (f `cli.py:1287`).
- The socket path is `$FREEHAND_HOME/mcp/<name>-<sig>.sock`, where `sig` hashes the command, args, cwd and expanded spec env. When that path would pass 96 bytes it falls back to `<tmp>/fh-mcp-<uid>-<sig>.sock` (f `mcp.py:279-292`).
- freehand's MCP client "asks for tools and nothing else" and answers a server's own requests "not supported" (f `mcp.py:17-18`). It never reads a notification between calls, because there is no open stream between calls.
- freehand's ACP agent accepts MCP servers supplied by the ACP client, kept private and bound to the client connection's lifetime (f `acp_mcp.py:1-5`, `acp.py:321`).
- director-mcp has no HTTP transport at the pin (`git grep -i streamable` and `ListenAndServe` in `cmd/director-mcp` find nothing).

## 2. Per-call mode

Every `freehand mcp call director <tool>` starts director-mcp, connects, writes presence, does one tool call, deletes presence and exits.

- **Presence.** The seat is present only while a call runs. Between calls it reads as absent. A send that resolves the workspace from live presence is refused, and the roster drops the seat.
- **Durables.** Each call mints an instance, so each call creates a durable that lives 8 days after its last use. A seat that drains every two minutes leaves about 720 durables a day on AGENT_INBOX.
- **Mail.** Nothing is lost: each new durable starts after the departed durables' ack floor. Two calls that overlap are two live instances, though, and the second gets its own full copy (R-50), so a message can be read twice.
- **Cue.** None. A `wait_for_message` call blocks up to 120 s and then the process exits.
- **Successor.** The predecessor reads as gone between calls, so a successor can start its inheritance while the predecessor still runs.

Verdict: unusable for a seat. Presence and inheritance both read wrong.

## 3. Persistent mode

One director-mcp stays up behind freehand's socket while calls keep arriving within 300 s.

- **Presence across the idle exit.** While the daemon lives, the shim's own timer renews presence, whether or not the model calls. After 300 s with no call the daemon exits, and presence is deleted on that orderly exit. An idle seat (a long build, a model waiting on a human, the gap between headless runs) drops off the roster and refuses sends, as in section 2, but only while it is idle.
- **Durable naming and mail recovery across restarts.** Each daemon restart is a new instance and a new durable. Mail survives: the new durable resumes after the departed one's floor. The cost is one durable per restart rather than one per call, so tens a day, each held 8 days.
- **The socket key.** `sig` covers the spec env. Two seats share one daemon, and so one agent id, when they share the socket directory and their spec env expands to the same values. A private `FREEHAND_HOME` per seat keeps the directories apart. The `<tmp>` fallback drops the home, so two seats with identical spec env under one uid collide there. The spec must carry the seat's identity, for example `"env": {"DIRECTOR_AGENT_ID": "${MARVEL_SESSION}"}`, so `sig` differs per seat whatever the path.
- **The orphaned daemon.** The daemon is in its own session, so closing the seat's pane does not signal it. It keeps renewing presence for up to 300 s after its seat is gone, plus the 90 s TTL if it is killed hard. For that time a dead seat reads live, and its successor's inheritance waits behind it (three empty reads after the daemon ends). If the seat runs under a sandbox profile, the daemon inherits the same limits.
- **Cue.** None. The daemon's stdout goes to freehand's socket client, which reads replies only.

Verdict: workable for one test seat, with presence gaps while idle and a lag of up to about 6.5 minutes at seat exit.

## 4. Routes

1. **Persistent mode with seat-unique env.** No director change. The adapter seeds the spec with `persistent: true` and the seat's identity in `env`; the seat text (F7, aae-orc-kyttn) tells the seat to drain at least every four minutes while it works. Costs: section 3.
2. **A bash-callable director CLI.** A per-call client with the same identity problem as section 2, unless director gains a stateless client mode that binds one durable per agent without an instance and writes no presence. That breaks R-50's one-durable-per-session rule and moves presence to someone else. Not recommended.
3. **A seat-lifetime director-mcp held outside freehand.** One director-mcp runs for exactly the seat's life, started and stopped with the seat, and freehand reaches it as a server it does not own. Two ways to reach it:
   - **(3a) Over ACP.** marvel's ACP driver holds director-mcp and supplies it to freehand as an ACP-provided MCP server (f `acp_mcp.py`). The driver also reads the cue, which it can turn into a `session/prompt`, so this route gives a push wake as well (gap F10, aae-orc-r7bwd). It waits on the ACP seat shape (aae-orc-g0ij3), and on a decision for how a non-Claude holder opts into the cue handshake.
   - **(3b) Over HTTP.** director-mcp gains a loopback or Unix-socket streamable HTTP transport, gated by a per-seat token, and freehand's `url` spec reaches it. This is a director change with its own security review, and it brings no push wake.

## 5. Recommendation

Route 3a is the target. It is the only route where presence tracks the seat's real life, no durables pile up, the orphan goes away with the seat, and the cue has a consumer. Route 1 is the interim, for one headless test seat before the ACP driver exists, with its costs stated on the seat's ticket.

Route 2 is rejected, and route 3b is held unless director wants freehand seats ahead of the ACP driver.

Before route 1 runs, two checks are owed. Neither calls a model: both use a stub MCP client against a scratch bus.

- **Presence drop.** Start the daemon, idle it for 301 s, and confirm presence drops.
- **Orphan lag.** Close the pane, and measure how long presence holds and when a successor's inheritance starts.

Open for director:
- **The route.** Which route, or the interim and then the target.
- **The cue holder.** Whether a non-Claude cue holder (marvel's ACP driver) may take the cue handshake, and how it says so.

This recommendation is valid until 2026-12-17; the architect seat re-checks it then, because freehand is alpha and its MCP client may change.
