# director-mcp shim reference

The shim is a Go program in `cmd/director-mcp/`. A harness
launches one per session as an MCP stdio server; the shim connects to a NATS
broker and exposes eight tools that carry director envelopes, plus `cancel_held` and
`mark_handled`, which appear only in presence-watch and handled modes. It is the Phase
0 probe cut, kept small on purpose: it proves the transport and the receive
shape. It is not the director software.

Values below are read from the source on `main` as of 2026-09-15
(`main.go`, `tools.go`, `envelope.go`, `bus.go`, `global.go`).

## Environment

Identity, read at start. The identity values are subject tokens and must
match `[A-Za-z0-9_-]`; anything else is refused before a connection is made,
never rewritten (R-76).

| Variable | Default | Meaning |
|---|---|---|
| `DIRECTOR_AGENT_ID` | required | the session's id; the `id` in `agent://team/id` |
| `DIRECTOR_ROLE` | unset | the role this session holds, the `role` in `role://team/role`; unset holds no role and reads no role inbox. `cast-launch.sh` sets it from the manifest role |
| `DIRECTOR_TEAM` | `default` | the team |
| `DIRECTOR_WORKSPACE` | `default` | the workspace |
| `NATS_URL` | `nats://127.0.0.1:4222` | the local broker |
| `MARVEL_SESSION`, `MARVEL_TEAM`, `MARVEL_WORKSPACE` | unset | read when `DIRECTOR_AGENT_ID`, `DIRECTOR_TEAM` or `DIRECTOR_WORKSPACE` is unset, so a session marvel spawned needs no registration env of its own; outside marvel, team and workspace are then required and the shim exits without them |
| `MARVEL_SOCKET`, `MARVEL_HEARTBEAT_TOKEN`, `MARVEL_HEARTBEAT_TOKEN_FILE` | unset | the bus beat to marvel (see Startup behaviour, step 4). The feed needs `MARVEL_SOCKET`, `MARVEL_SESSION` and a token; the file named by `MARVEL_HEARTBEAT_TOKEN_FILE` wins over `MARVEL_HEARTBEAT_TOKEN` when set, and an unreadable named file gives no token, never the variable. With any of them absent the feed is off and the shim runs as before |
| `DIRECTOR_BUS_REQUIRED` | unset | set to `1` by `director-session` for the seats it launches: with no `NATS_URL` the shim exits 2 with one line instead of using the local default |

Broker credentials, all optional. Unset means an anonymous connection.

| Variable | Meaning |
|---|---|
| `DIRECTOR_NATS_USER`, `DIRECTOR_NATS_PASS` | user and password for a broker running the authorization block |
| `DIRECTOR_NATS_CREDS` | path to a `.creds` file with a JWT and a seed; checked at start and on every connect; the forward path, not wired at the Phase 0 broker |
| `MARVEL_BUS_STATE` | the directory that holds `director.pass`, the seat password the shim reads when no credential is set; default `~/.marvel/state/nats` |

The shim dials only the servers `NATS_URL` lists. A server the broker announces
is ignored, so a server to fail over to must be listed there.

With `DIRECTOR_NATS_USER` set and no creds file, the shim's replies arrive on an inbox of
its own, `_INBOX.<user>.` with any dot in the user name written as `~`, which a
grant on `_INBOX.>` covers. Otherwise it uses the client library's `_INBOX.`.
A user written inside `NATS_URL` is not read for the inbox: alone it keeps the
default, and beside `DIRECTOR_NATS_USER` it wins when connecting while the inbox
carries the variable's name, so set the user in one place. `look` takes the same
inbox.
`cmd/director-mcp/bus-calls.tsv` lists the JetStream and KV calls the shim makes
and the stream or bucket each one names. A test fails when a function's calls or
their count differ from the list. Of the stream or bucket column it checks only
a name the call spells as a constant; the rest is kept by hand.

The global tier (R-86). Off unless the first is set; with it set the other
two are required. The role is one of exactly two words.

| Variable | Meaning |
|---|---|
| `DIRECTOR_GLOBAL_DOMAIN` | the hub's JetStream domain, reached over the local broker's leaf link (for example `global`) |
| `DIRECTOR_CLUSTER` | this cluster's subject token (for example `kinu`, `mokuzai`) |
| `DIRECTOR_GLOBAL_ROLE` | `supervisor` or `director` |
| `DIRECTOR_FOR_FILTER` | optional, default off. `1` makes the shim ack and log, not deliver, a global message whose first line is `FOR <seat>` and whose every named seat provably belongs to another team. Any doubt delivers: no FOR line, an unparsed line, an unknown name, a stale presence row, an unreadable roster, a roster read cut short by its deadline. A FOR line further down the body counts only when it names this seat by its agent id, the id without the generation and replica suffix, or the id of another generation of the same replica, older or newer. A name with a generation and no replica number (`operator-g2`) matches every replica, and for a stand-in seat the stood-in team's ids in its own role count, live or gone. Such a message is delivered, and a role or team name on a later line does not count |
| `DIRECTOR_START` | optional, default `inherit` (the start rules the shim applies today). `head` starts a new durable after the stream's last message, `after:<seq>` after that stream sequence, `since:<RFC3339>` at the first message at or after that time, `all` at the first message the stream holds. Read only when a durable is created, and it never moves one that exists. It applies to the global durable and to the local own and role durables, not to the inherit durable or to a rebuild after the broker lost a durable. `after:<seq>` is a sequence in each tier's own stream. A value that does not parse is logged and read as `inherit` |
| `DIRECTOR_STANDS_IN_FOR` | optional, default unset. One team name, for a mirror seat that stands in for a swapped-out team (for example `cue` on a `cue-ent` supervisor). With it set and the FOR filter on, the seat also answers to the stood-in team's names for its own role (`<team>-<role>`, `role://<team>/<role>`, and the ids of that team's seats in that role), so mail the hub fans out for the replaced seat is delivered and not dropped. It does not subscribe to anything new: per-id local mail to the replaced seat is not read, and replies go out under this seat's own identity. A value that is not one team name, or that equals the seat's own team, is logged with its reason and ignored. Both presence rows carry `stands_in_for` while it is set. A FOR line that names a seat of the stood-in team by its id, in this seat's own role, matches this seat whether that seat's roster row is live or gone. Unset, nothing changes |
| `DIRECTOR_PREFLIGHT_HUB_WAIT` | optional, default `10m`, a Go duration. Read by `--preflight` when the global tier is on: how long it waits for a hub that does not answer before it refuses. `0` makes one attempt and refuses at once. A value that does not parse, or is negative, is reported and read as the default. A local broker that drops during the wait gets 5s to come back before the preflight refuses |

With `DIRECTOR_GLOBAL_DOMAIN` unset the global tier is off, which is correct for
a worker. A seat that holds the director role (`DIRECTOR_GLOBAL_ROLE=director`
or `DIRECTOR_ROLE=director`) or asks for the global supervisor role
(`DIRECTOR_GLOBAL_ROLE=supervisor`; `DIRECTOR_ROLE=supervisor` alone does not
count) with the tier off gets a `WARNING` on stderr at start naming what is missing and what still works: it reaches no hub, shows
local seats only, and refuses `global://` sends, while local mail is
unaffected. The shim warns and does not refuse; a worker or any other role
starts silently.

A director claim needs the launcher's mark (aae-orc-20062). A seat claims the
director identity when its agent id is `director` (from `DIRECTOR_AGENT_ID` or
`MARVEL_SESSION`), or `DIRECTOR_ROLE` or `DIRECTOR_GLOBAL_ROLE` is `director`.
Such a shim starts only when `DIRECTOR_ROLE_MARK` equals its parent pid, and
otherwise exits 2 with a line naming the claim. The launchers set it to their
own pid just before they exec the harness: `scripts/director start`,
`director-session` and `cast-launch`. So a plain harness started in a folder
whose config bakes the director identity gets no director server, rather than
registering as a second director. The check runs after `--preflight`, which
cast-launch runs before it sets the mark. The mark matches only when the
harness is the process the launcher became, which holds for Claude Code and
the native codex binary; a harness that runs its real process as a child, such
as an npm-installed codex wrapper, is not supported for a director claim. A
seat with no director claim does not need the mark.

The handled mode (K4, director#278). Off unless `DIRECTOR_HANDLED=1`, and
per process, so it is set for director's own seat and no other seat's drain
changes.

| Variable | Meaning |
|---|---|
| `DIRECTOR_HANDLED` | `1` turns the handled mode on; anything else leaves ack-on-read as it is |
| `DIRECTOR_STATE` | the state directory, default `~/.director/state`. When set, everything below is in it. When unset, the director keeps its records at the default, and every other seat writes `last-drain`, `drain.log`, `handled.jsonl` and its lock under `~/.director/state/<id>/`, where the id is `DIRECTOR_AGENT_ID`, else `MARVEL_SESSION`; shared files such as `asks.jsonl` and `thresholds.json` are read from the default. Such a seat never creates the default directory: on a host without it, no `last-drain` or `drain.log` is kept (one log line says so) and `DIRECTOR_HANDLED=1` is refused at start. The director is the process with `DIRECTOR_GLOBAL_ROLE=director`, `DIRECTOR_ROLE=director` or the agent id `director`; or, holding none of those, the launcher's own mark: `DIRECTOR_ROLE_MARK` equal to the shim's parent pid, with either a `DIRECTOR_LAUNCH_ID` ending in that pid (`director start`) or `DIRECTOR_HOOK_SESSION=1` and no role (`director-session`). Known limit: two directors with none of those three read as a seat, one started behind a `CLAUDE_BIN` wrapper that does not `exec` (its parent pid is not the mark), and one started by `director-session` on the caller's own config that sets another `DIRECTOR_ROLE`. For either, set `DIRECTOR_STATE`; for the second, `DIRECTOR_GLOBAL_ROLE=director` also works (behind the wrapper the shim would refuse that claim) |

The channel cue (#166). On when `DIRECTOR_CUE` is unset and off for any value other than `1`, per process. The launcher sets it to `1` when it binds the channel and `0` when it does not, so the two agree.

| Variable | Meaning |
|---|---|
| `DIRECTOR_CUE` | `1` makes the shim send its Claude Code a `notifications/claude/channel` notice when mail arrives (arrivals close together fold into one), so an idle seat is woken; an unset variable does too, and any other value turns it off. It needs `--dangerously-load-development-channels server:director` on the `claude` command line, and that flag brings a one-time startup prompt that needs a person (`docs/getting-started.md`, section 4). A seat without the cue reads mail only when it polls |
| `DIRECTOR_CUE_CLASS` | the class-aware cue: mail that needs an act is cued at once, and routine mail is held up to the cue window (300 s), so a seat that reads it first gets no cue for it. On when unset for the seat whose `DIRECTOR_GLOBAL_ROLE` is `director`, off when unset for every other seat; `1` turns it on and any other value, `0` included, turns it off. An `AGREE` counts as routine unless its body has a `GATE`, `Pre-GATE` or `WORD` line, it sets `wake: now`, or its `reply_by` has passed or cannot be read; such a routine `AGREE` does not use up the ask, so the answer after it is still cued at once. Held mail whose `reply_by` passes is cued on the next poll, not at the window's end. The drain's `proposed_tier` reads the same rule on every seat, cue or no cue |
| `DIRECTOR_CUE_HOLD_SECONDS` | how long the class-aware cue holds mail before one cue covers it. A whole number of seconds from 30 to 86400; default 300. Anything else is logged in one line and the default applies. A longer hold is published in the presence row as `hold_s`, and readers flag such a row at twice that; a reader older than this field still flags it at its own bound. |
| `DIRECTOR_CUE_STRICT` | `1` narrows what is cued at once under the class-aware cue to `wake: now`, a `FAILURE`, a message of any kind whose `reply_by` falls within the hold, and anything unreadable. Any cue then covers all held mail, and `wait_for_message` with no `max` returns everything waiting that fits, in the batch shape, with `remaining`. A startup reach test should set `wake: now`. Off by default. |

For the director's session, `director-session` can set these from your operating profile
(top-level keys): `cue_hold_seconds` (30 to 86400) for `DIRECTOR_CUE_HOLD_SECONDS`, `cue_strict`
(`true` or `false`) for `DIRECTOR_CUE_STRICT`, `questions` (`true` or `false`) for
`DIRECTOR_QUESTIONS`, and `compact_window` (100000 to 1000000 tokens) for how full the context
gets before Claude Code compacts it. A variable already set in the shell wins (except one equal to what the last director
launch set, which only a shell inside that Claude process holds, and which is dropped), and a
value outside these limits stops the launch. A `CLAUDE_CODE_AUTO_COMPACT_WINDOW` already in the
shell is not such a variable: `compact_window` replaces it, and the launcher says so.
`cue_hold_seconds` and `cue_strict` work only with the class-aware cue on.

The presence watch. Off unless `DIRECTOR_PRESENCE_WATCH` is `1` and the seat holds the
global director role; with it on the shim offers `cancel_held` and holds some global
sends instead of refusing them (see `cancel_held` below). Anything else leaves the shim
unchanged.

The `dossier` subcommand (`director-mcp dossier`) reads two more variables:

| Variable | Meaning |
|---|---|
| `DIRECTOR_DWS` | the `dws` binary it runs for the inherited ledger rows; default `dws` on the `PATH` |
| `MARVEL_PREDECESSOR` | the predecessor session, used when `--predecessor` is not given; a value that is not a plain token is ignored and the source reads `unknown` |

Under marvel, `DIRECTOR_AGENT_ID`, `NATS_URL`, `DIRECTOR_NATS_USER`, and
`DIRECTOR_NATS_PASS` are stamped into the session environment by the
daemon; a launcher supplies the rest.

## Command line

| Invocation | Behaviour |
|---|---|
| `director-mcp` | serve MCP on stdin and stdout, log to stderr |
| `director-mcp --preflight` | connect, verify the broker is provisioned (and the hub through the domain when global mode is on), print `preflight: ok`, exit. Creates no consumer, writes no presence. |
| `director-mcp unread [--json] [--all] [--global] [--by-role] [--older-than <dur>]` | read-only report of unread mail per seat durable on `AGENT_INBOX`, or on the hub with `--global` (see below). Needs only `NATS_URL`; no identity. Creates no consumer, acks nothing, writes no presence. Always exits 0. |
| `director-mcp ask-reader [--once] [--file <path>] [--interval <dur up to 30s>]` | the ask ledger's reader (`sim/design/ask-ledger.md`, part A1): a pass at least every 30s over `AGENT_AUDIT`, read by sequence. Creates no consumer. Writes only the `ASK_LEDGER` bucket and a JSON file it rewrites atomically (default `~/.director/ask-ledger.json`, or `DIRECTOR_ASK_LEDGER_FILE`). Runs under director's own user and names every stream it could not read. |
| `director-mcp asks [--json] [--all] [--id <message_id>] [--help]` | on-demand read of the ledger's store: alarms, blocked-on chains, rollups per owner and asker role, gaps. `--id` answers for one message instead: whether its owner replied, and, for a local send the ledger recorded, a `delivery` read live from the inbox stream: `read` (a durable reader of the exact subject acked it), `not_yet_read`, `expired_unread` (the inbox dropped it before any such reader acked it), `no_reader`, or `unknown` with the error. `delivery` is the receiver's ack, not a reply; in handled mode (`DIRECTOR_HANDLED=1`) a seat acks only at `mark_handled`, so mail it received and has not marked handled is not yet acked. Only a REQUEST opens a row, and global and broadcast sends are not recorded. The reader also marks an open REQUEST past 15 minutes that the inbox dropped unread, once, in the alarms. Runs no pass of its own. Always exits 0. |

**Rollup keys.** Each row of `rollup_by_owner` and `rollup_by_asker` in the
ask ledger's JSON carries a `key`. The forms, which a consumer may rely on:

| Key | Meaning |
|---|---|
| `<team>/<role>` | a local party, for example `ops/builder` |
| `global:<cluster>/<role>` | a party reached by a `global://` address, for example `global:cluster-b/supervisor`; the director has no cluster and rolls up as `global:global/director` |
| `unresolved` | the team or role could not be resolved |
| `unresolved: ambiguous` | the id table holds more than one team and role for the same agent id |
| `<team>/unresolved: no role declared` | the seat has a team and declares no role |

The `global:` prefix keeps a global party apart from a local one with the same
team and role. It is set from the party's address, and an asker row carries no
address, so only owner keys carry it today.

Any other argument is refused with exit 2, rather than ignored and a live
shim started (director#75).

Exit codes: 2 for a configuration refusal (missing or malformed identity,
bad global levers, unknown arguments), 1 for a failed connection or
preflight.

### `unread`

For every durable named `mcp_<agent>_<instance>` on `AGENT_INBOX`, one line,
oldest unread first:

- `pending`: messages not yet acked (`NumPending` plus `NumAckPending`),
  with the ack floor;
- the oldest unread message: the first stored message on any of the
  durable's filter subjects after its ack floor (and never before a resumed
  durable's start), with its sequence, stored time and age;
- the live session's presence `state`, `ts` and `rev`, or `no presence`
  when no row matches. A durable with no presence is mail waiting for a
  session that is not live.

`--json` prints the same as `{stream, read_at, durables: [...],
warnings}`. A presence bucket or consumer listing it could not read is a
warning, and the presence it did not read is not reported as absent.

Slice M (`sim/design/unread-slice-m.md`):

- **Live rows first.** The default view lists each address's live rows,
  then one line for its dead durables: `dead durables: N, pending P in
  total, oldest A (--all to list)`. `--all` lists every durable; `--json`
  always carries every durable with `live` set.
- **Named states for live rows.** `reading` (nothing pending), `behind`
  (pending, the durable has delivered), `durable-idle` (pending, and nothing
  delivered since the durable's `Created`, at least 10 minutes ago), and
  `reads-outside-durable` (a `durable-idle` row whose session, under its own
  `sender.instance`, answered a message still pending on it; not unread
  mail). The reply scan reads at most 2,000 messages per stream per run,
  newest first; a row whose window it did not reach stays `durable-idle`
  with `scan_truncated`. The match rests on the sender's own claim: any process holding the agent's bus credentials can write any `sender.instance`, so the evidence carries a `basis` saying it is self-asserted and not verified, and the text views say so too. A sender with no `sender.instance` never counts; `sender.session` is the harness session UUID and is never read for this.
- **`--older-than <dur>`** marks `behind` and `durable-idle` rows older than
  the threshold (`!` in text, `over_threshold` in JSON) and counts them.
  Exit stays 0.
- **`over_bound`** (JSON) and an `over the N s pending-age bound` line (text)
  mark a live durable whose oldest unread message has waited longer than the
  pending-age bound, with no flag needed. The bound is twice the cue window
  (600 s); `DIRECTOR_PENDING_AGE_BOUND` (a Go duration) overrides it, and an
  unparsable or non-positive value is reported on stderr and ignored. A
  durable that only reads outside its own subjects is not marked. Exit stays 0.
- **`--global`** reads every `mcp_global_` durable on each `GLOBAL_TO_*`
  stream through the hub's domain (`DIRECTOR_GLOBAL_DOMAIN`, default
  `global`), with presence from `GLOBAL_PRESENCE`, one section per stream.
  With no hub reachable it prints the reason and exits 0. `--json` prints
  `{domain, reports: [...], error}`.
- **`--by-role`** prints one line per team and role: holders, total
  pending, the oldest age among `behind` and `durable-idle` holders, and the
  count in each state. The role comes from a `role.<role>.inbox` filter, or
  else from the agent id with its replica suffix and team prefix removed.

### `look`

`director-mcp look [--state DIR] [--seat AGENT-ID]` is a timed look at one seat's
unread mail. It reads and never acts: it consumes, acks, publishes and creates
nothing, and no message body leaves it. `--state` defaults to `~/.director/look`
and `--seat` to `DIRECTOR_AGENT_ID`, else `MARVEL_SESSION`; `NATS_URL` names the
broker. It logs in as the other commands do, from `DIRECTOR_NATS_CREDS`, or
`DIRECTOR_NATS_USER` with `DIRECTOR_NATS_PASS_FILE` or `DIRECTOR_NATS_PASS`, and
takes the same reply inbox. With none set it sends no login unless `NATS_URL`
itself carries one; a user or password in the URL also wins over the ones from
the environment. It dials only the servers `NATS_URL` names, not one a broker announces, and does
not reconnect. The login goes to whatever `NATS_URL` names, so check that
destination before scheduling a look, and use TLS where the network is not
trusted: a password sent over a plain connection can be read on the way. A
credentials file sends its JWT and a signed challenge; a file with no JWT, or
with the seed where the JWT belongs, is refused before anything is sent. A
password set with no user name is refused too. The reader
line tells a refused login, an unusable one and an unreachable broker apart, and
repeats no error text from the server or the client library. The only broker
requests it sends are `STREAM.INFO`, `CONSUMER.NAMES`,
`CONSUMER.INFO` and a message get carrying the seat's own filter subject, so
another seat's mail is not read.

It reads the local tier's current durable for the seat (the newest by `Created`;
older sessions get one line each) and writes, mode 0600, under the state
directory: `digest.txt` (the text an operator reads), `notify.json` (the urgent
gates and requests, and the gates listed in `cleared.json`, apart) and
`heartbeat.json` (written every run, failed or not). A gate is a body with a line
that starts with `GATE`; a request is urgent only once its `reply_by` has
passed. A reader that fails writes a `reader:` failure line and exits 1, never a
zero count. This version does not read the global tier and says so in the digest.
The poster with its reminders, `look-clear` and `look-check` are separate steps,
and the job is not scheduled by this command.

## Startup behaviour

1. Validate identity and global levers; refuse on failure.
2. Connect to `NATS_URL`; create or bind the durable inbox consumer
   `mcp_<id>_<instance>` on `AGENT_INBOX`, filtered to this session's inbox
   subject. `<instance>` is a ULID minted per process, so two shims with one
   id hold two durables and each receives its own copy (R-50). A new
   instance starts after the highest ack floor among the seat's departed
   durables (same name prefix and same filter subjects, and no live presence
   row for that instance), so a reconnect does not replay the inbox. A live
   sibling's position is not taken: a session joining a live seat reads the
   inbox from the start, its own copy. With no departed durable the inbox is
   read from the start, so mail sent to a cold mailbox with `cold: true` is delivered. A
   crashed session's presence row can linger up to the bucket's 90s TTL; a
   reconnect inside that window replays rather than skips. The
   durable carries an 8 day inactive threshold, above the inbox's 168h max
   age, so a superseded instance's durable is cleaned up rather than left
   behind and a live seat's durable outlasts its mail.
3. Before the first presence write, remove the row a dead shim of this seat
   left behind. Each presence row carries `pidspace`, the host name plus the
   boot session (darwin) or the boot id and the pid namespace link (linux). The
   boot id tells two hosts apart and the link tells a container from its host,
   because a container shares its host's boot id; neither alone covers both. A
   row of the same agent
   id and another instance is deleted only when its `pidspace` equals this
   shim's, its pid is an integer from 2 to 2^31-1, `kill(pid, 0)` answers
   `ESRCH`, and the delete is conditional on the revision just read. The host
   name alone is not enough, because two pid spaces under one host name would
   each read the other's live pid as gone. A shim whose own `pidspace` cannot
   be read reaps nothing, and a row with an empty or missing `pidspace` is
   never reaped. Every other row falls to the 90s TTL. Each removal logs the
   instance, pid and revision. The global presence row follows the same rule.
   Then write presence as `idle`; warn on stderr if another instance of the
   same id is present (R-49).
4. Start the heartbeat: presence renewed every 30 seconds on the shim's own
   timer, independent of the model (R-56). The same tick carries the global
   presence row and re-attaches a hub that was down at start. When
   `MARVEL_SOCKET`, `MARVEL_SESSION` and a heartbeat token are all present, the
   same tick also sends marvel one `bus.beat` request on that unix socket (2
   second limit), and only when that tick's local presence write succeeded; one
   more goes right after the first presence write at start. The beat means
   "this shim reached the bus and its presence bucket within the last tick",
   so a seat with a dead bus stops beating while its statusline does not. The
   request is `{"method":"bus.beat","params":{"session_key":...,"session_token":...,"source":"director-shim"}}`
   (pinned by `cmd/director-mcp/testdata/bus-beat-request.json`). The `session_key`
   is sent as `workspace/name` (director#836), and as the bare name when
   `MARVEL_WORKSPACE` is not set. With a key
   absent the feed is off and one log line names the absent keys, never a
   value. A marvel that answers `unknown method` turns it off for the life of
   the process, with one log line. Any other failure is logged on the
   transition only and retried on the next tick; a daemon still adopting
   (`starting`) is retried silently. The token never reaches a log.
   When the broker refuses the shim's credential, the connection ends and the
   shim probes with a bare dial, re-reading the password file each try, for up to
   5 minutes, then exits with status 1 (director#835, director#837). Just before
   it exits it sends one final `bus.beat` with `"refused":true` and a `cause`
   from two fixed codes, never an error's text: `credential-repaired` when a
   probe dial was accepted, so the repaired file would connect, and
   `credential-refused` when the 5 minute bound ended with the credential still
   refused (pinned by `cmd/director-mcp/testdata/bus-beat-refused-request.json`,
   which carries the second). A plain beat carries neither field. A final beat
   that cannot be sent is logged in one line, and the shim still exits 1.
   Only the long-lived shim does this. A one-shot or reader subcommand
   (`ask-reader`, `asks`, `unread`, `roster`, `dossier`, `global-advance`) and
   `--preflight` whose connection closes on a refused credential print the
   error on stderr and exit 1 at once, with no probe and no final beat, so a
   command-line call can never cause a seat to be shifted.
5. Log `connected to <url> as agent://<team>/<id> instance <ulid> in
   workspace <ws>`, then serve.

### Mail a departed seat left unread

A seat started with `DIRECTOR_START=head` stays at the newest role mail while another seat of its role is live, or when nobody has read the role inbox yet; it shows how many messages it skipped and tells the team's supervisor when that is not zero. The only live seat of a role that has been read starts after the last acked message instead, on the role inbox and, for a supervisor, on the global one.

The only live seat of a role (of two started together, the lower name) also reads the own inbox of each seat that held the role and has been gone for three presence reads. A killed seat's presence row lasts 90 s, so a head start asks again who is live on each of its first ten heartbeats before it takes the role mail. On the global inbox a head start begins at the role's last read position whenever one is found, whether or not another seat is live. A linked successor also follows what its predecessor inherited and did not read. Each reader has its own durable, so a linked successor still gets everything, and delivery is at least once. Inherited items carry `inherited_from` and `age_seconds`; check for a reply before acting on one.

At most 50 inherited messages are handed over for one start, newest by the time the broker stored them, across the role inbox and every departed seat's inbox. The rest, and unread mail older than mail already read, stay unread: one total is shown, and `wait_for_message` with `older: true` reads them. The role mail owed to an only seat arrives this way, marked inherited, after three heartbeats. The linked inheritance of a shift has no cap. Role mail a predecessor took over and did not read counts as inherited under the 50, and a linked successor reads it. The takeover of role mail ends where the seat's own role durable starts, so later role mail comes once. The global inbox has no limit: all that waits there is delivered, and its count is shown when the global tier first attaches. That count, up to 50, comes out of the 50 for local mail. At most the first 5,000 messages of one inbox are looked at, and `older: true` does not reach what lies past them.

A durable made by a head start records the position it began at, so what it skipped is not counted as read.

## The eight tools

Eight tools, plus `cancel_held` and `mark_handled`, which appear only in
presence-watch and handled modes (their sections come last). Every tool is request and response. `wait_for_message` is the long poll
that stands in for a push the transport cannot make.

### `send_message`

| Argument | Required | Meaning |
|---|---|---|
| `to` | yes | `agent://{team}/{id}`, `role://{team}/{role}`, `broadcast://{workspace}[/{team}]`, and with global mode on, `global://director` or `global://{cluster}/supervisor` |
| `performative` | yes | one of the twelve verbs below |
| `text` | yes | the body; a body-bearing message is refused empty (R-87) |
| `refs` | no | pointers: `bd:`, `finding:`, `file:`, `url:`, `pr:` |
| `in_reply_to` | no | the `message_id` being answered; also sets `correlation_id` so receipts correlate (R-88) |
| `reply_by` | no | RFC 3339 deadline |
| `workspace` | no | the recipient's workspace. Omit and it is resolved from the recipient's live presence; with no live presence the send is refused rather than misdelivered (R-92). Set it to address a known mailbox verbatim; the send is then refused unless a durable consumer on `AGENT_INBOX` filters that subject with that exact filter (an unfiltered or wildcard consumer, and an ephemeral one, do not count), or `cold` is true. Ignored for `global://` and `broadcast://`, whose address carries its own scope. |
| `cold` | no | with `workspace` set, publish even when no consumer filters the subject yet, for mail to a seat that has not started. The result then carries a `cold` note saying no consumer filters it, and the message stays unread until a seat's durable does. If the consumer list cannot be read, the result says the check could not run, with the error, and does not claim that no consumer filters the subject. Without `cold`, a hinted send to an unfiltered subject, or one whose consumer list cannot be read, is refused before publish (a tool error, audited like any resolve-stage refusal), so a typo in the workspace, team or id is caught. |
| `ask` | no | the intake id (`I-<n>`) of the operator ask this send answers. When the send is accepted, the shim runs `relay-log append` for it, so the relay entry exists without a second step. A malformed id, an id not in `$DIRECTOR_STATE/asks.jsonl`, or a `broadcast://` address refuses the send before publish. |
| `kind` | no | with `ask`: `relay`, `ruling`, `build`, `research`, `question` or `answer`, passed to the entry. Defaults to `relay` when `ask` is set; refused without `ask`. |

A `broadcast://` address takes the same path as the `broadcast` tool (see
below): one durable send per live seat in scope, the broadcast result shape,
and a refusal before publish when no one is live. The caller's performative,
`refs`, `in_reply_to` and `reply_by` ride on every copy.

Result:

```json
{
  "status": "accepted for delivery",
  "message_id": "01M2K9Q2Q3WTRB0D6FRWAS0R0J",
  "tier": "local",
  "stream": "AGENT_INBOX",
  "sequence": 4127,
  "note": "accepted is not delivered or read; the recipient reports those (R-08)"
}
```

With `ask`, an accepted result adds `"relay_entry": "R-<n>"`, the entry
`relay-log` wrote (text verbatim, the recipient, the ask and kind, and the
message id on the Outcome line). The send has already left by then, so a
`relay-log` that cannot run (not at `${DIRECTOR_HOME:-$HOME/.director}/bin/relay-log`,
no log path, a timeout) adds `"warning": "accepted, but no relay-log entry was
written: <reason>"` instead; the result stays accepted. With `kind: answer` the
result also carries `"shelf": "shelf: ..."`, the cue line `relay-log` prints for an
answer entry (the `shelf-row new` call to make for the Reply Shelf row); a held
answer send gives the same line in the presence notice when it is released. A send that the presence
watch holds is not accepted, so it writes no entry then: the held result says
`"relay_entry": "pending: ..."`, the hold keeps `ask` and `kind`, and the entry is
written when the send is released (a presence notice says so, or says the write
failed). A cancelled hold writes none. A send without `ask` is unchanged.

`stream` and `sequence` are the broker's own word that the bytes are
stored. A global send is refused before publish when nobody is live at the
address, so nothing is stored on the hub.

A refused send, local or global, returns the refusal as a tool error with
the audit outcome appended: `...; audit: recorded agent.audit seq N on
cluster <name>` where `DIRECTOR_CLUSTER` is a valid token, `...; audit:
recorded agent.audit seq N` where it is not, or `...; audit: not recorded:
<err>` when the audit stream could not take it. The pattern `audit: recorded
agent\.audit seq (\d+)` matches both recorded forms; `audit_lookup` reads the
record by that number.
The refusal is returned either way; the audit never turns a refusal into a
success. See "Refusal records" below.

### `wait_for_message`

| Argument | Default | Meaning |
|---|---|---|
| `timeout_seconds` | 30 (max 120) | how long to block when nothing is already waiting |
| `max` | 1 (max 50) | most messages to return in one call |
| `full` | false | return every envelope field |

By default the result is lean. A message carries `message_id`, `performative`,
`sent_at`, `content.data`, `sender.agent_id` and `sender.role`; `content.refs`,
`in_reply_to`, `wake` and `reply_by` when set; `content.type` when it is not
`text`; `sender.workspace` when it differs from the reader's; and
`recipient.address` when it is not the reader's own, which includes a
predecessor's on inherited mail.

Beside it, an absent `tier` means local (handled mode always names it), and
`sequence`, `count` and `order` are left out. With `max` above 1, when messages
are returned, an absent `remaining` means every polled inbox is at zero; a
single wait never reports it. In a batch, an absent `proposed_tier` means
routine or not classified; a single wait never carries it. The other keys are the
same in both forms. Ask for `full: true` on the first read: a wait consumes the
mail, so a second call does not return it.

A batch is listed oldest first within a tier, local before global; the list order
is not a delivery priority.

One wait at a time per session; a second open wait is refused and reads nothing.

Result with a message:

```json
{ "message": { "...the envelope..." }, "tier": "local", "polled": ["local"] }
```

Result without one:

```json
{ "message": null, "note": "no message within the window; this is silence, not failure", "polled": ["local", "global"] }
```

Every result, single or batch, carries `polled`: the tiers whose inbox this call
read, local before global. A silent result without `global` in it did not watch
the global inbox: global mode is off, or no read of it succeeded, and
`global_warning`, when present, says why. A single-form hit can list one tier
only, because that call stops at the first message. Returned mail (below) lists
none. A listed tier means a read of it returned mail or came back empty without
an error, not that the hub answered: across a leaf link an unanswered pull also
looks empty. So after an empty global pull the shim asks the hub about the
session's durable, at most once per 30 seconds. When the hub does not answer,
cannot recreate a lost durable, or counts mail waiting that the pull did not
get, `global_warning` says so, and `note` reads "no message within the window;
not a clean silence, see global_warning".

A wait also asks the hub about the durable before it pulls, once, inside the
wait's own time (at least 1 s, at most 5 s). A hub that does not answer is not
pulled from, so nothing there is acked or dropped, and the result carries
`global_warning`, whether or not it returns local mail. An answer that comes
after the wait gave up is kept for 5 s, and a wait that starts in that time
pulls without asking again. On a hub that takes over 0.5 s to answer, a drain
waits up to about 6 s for its reply instead of the no-wait pull's 1 s, so such a
wait can run past its own time. A link that dies in the middle of a wait, or just
after a kept answer, can add up to about 6 s for each pull, and several can
follow. If the link dies within 5 s of a kept answer, or in the middle of a
wait, that wait can also end with no message and no `global_warning`; the next
wait asks again.

With the channel cue on, a global side that cannot be read does not stop the cue
for local mail. After 5 minutes of failed global reads the cue sends one notice
with `meta.kind` `global-unread` and the time the reads began failing. It says
that global mail may be waiting, not that it is. The next notice needs a good
read first and is never less than an hour after the last. A seat with a wait
open gets no notice until the wait ends, and a seat with no global tier gets
none.

An empty poll also carries `expired_unread` when the local inbox stream has aged
past this seat's position: mail for the seat inside that gap may have expired
unread, so the quiet is not proof of no mail. A seat can read the local inbox
through several durables (its own subject's, its role's and, for a while, a
predecessor's). The position is the later of two points: the lowest
last-delivered sequence among them as of the shim's last look, and the end of
the stream when all of them were last seen with nothing waiting. The shim looks
on empty polls, as a poll returns (bounded at 500 ms a tier), and on its inbox
samples (the cue watcher's, or the heartbeat's). A look compares the position
with the stream before it moves it, so mail delivered later cannot hide an
earlier loss: a gap a look finds is kept, and the next poll reports it, with
mail or without, whatever has been read since. A caught-up seat is not warned
when only other seats' mail ages out. The window is a range of stream sequences
and not a count, because the gap also holds other seats' mail, and it is
reported once per gap. The position is taken back when a predecessor's durable
is taken on, and starts again when the stream has been deleted and made again. A
sender whose ask went unanswered resends.

Limits. The position and a recorded loss are kept in memory. After a restart the
shim compares the stream with its predecessor's last acked sequence (the lower
one of a role seat's), so a loss is still not reported when a later message had
been delivered and acked past it, or when no predecessor position survives (none
was ever acked, its durable is gone after 8 days, or `DIRECTOR_START` replaced
it). The same comparison warns once after a restart although nothing was lost
when the seat's last own mail is older than the stream's max age and only
others' mail came since. After a crash, or while the old session still runs, a
seat restarted before the old presence row lapses carries no floor, so mail that
expired before the restart is not reported. A seat with a role can be warned
although it lost nothing, since an idle durable has delivered nothing; that
repeats only while the seat is never seen with nothing waiting on any durable,
as with mail left unmarked for days in handled mode. If the inheritance of a
predecessor's mail runs out while late mail for it still waits, the next sample
can cover it. A stream deleted and restored with no other stream seen in between
keeps its creation time, so nothing resets, and a restore to a shorter range can
hide losses until it passes the old position. Where another stream was seen in
between, the restored one can give one false warning. Mail handed back after a
cancelled wait counts as read, so if it expires before the next poll nothing says
so. A recorded loss is forgotten once a reply carries it, so it is lost when that
reply is never read, as on a cancel that crosses the reply.

With global mode on, an empty poll also carries `global_expired_unread` when
the hub stream this seat reads (`GLOBAL_TO_<cluster>`, or `GLOBAL_TO_DIRECTOR`
for the director) has aged past the seat's position there. It reads
the same way: a window of stream sequences, not a count, reported once per
gap, with the stream's max age in the text. It uses only the seat's own
consumer info and the stream's info, so it needs no consumer listing, and a
read that fails adds nothing. With the FOR filter on, an inbox sample where
all the waiting global mail is mail the filter drops also counts as caught up.
Deciding that lists the waiting mail, at most once every 30 s, or 5 s after a
listing that could not decide. The filter is asked again, with a fresh roster,
about every dropped message that coverage stands for, once nothing waits and
whenever the coverage is what hides a gap. Coverage becomes permanent only once
nothing waits and all are still dropped; otherwise, or if the roster cannot be
read, the loss is reported. A message naming a seat that has since left the
roster sends the director the notice then, and is reported when it cannot be
sent. The record holds at most 1000 messages, nothing past it counts as covered,
and it is kept in memory, so a restarted process covers none of it. The cost is
that a seat can be warned about mail that was never its own, when the roster
changes or cannot be read after the mail expired and before that look. With the
cue running that is about one 2 s poll; a seat that samples nothing looks only at
its next poll, which can be hours later. A roster row that goes and returns
between two looks is not seen, so mail that expired while it was gone is not
reported. Coverage is also taken back when anything counts as waiting; after it
is taken back the next sample may list at once, for example each time the seat's
own mail arrives and is read while dropped mail waits. Mail kept for the seat
because its failure notice could not be sent counts as waiting. The sender's side
of a global send is not covered.

With global mode on, the poll first takes a message already waiting, from
the tier whose turn it is and then the other, flipping the turn every call,
so a backlog on one tier cannot starve the other. With nothing waiting it
alternates between the local inbox and this session's global inbox in slices
and names the tier. A hub that does not answer adds
`global_warning` beside the result rather than failing the poll; the local
tier keeps working through a hub outage. A raw line on the shared global
stream that is not an envelope is terminated and counted, not surfaced; on
the local inbox an undecodable message is surfaced at once.

**Batch drain (`max` above 1).** Every message already waiting comes back in
one call, up to `max`, oldest first within each tier. With both tiers on,
the budget is shared so a backlog on one cannot starve the other: the tier
whose turn it is takes up to half (rounded up), the other takes up to the
rest, and the first takes any budget left over. The result lists the local
items in stream order, then the global ones. Sequence numbers are per
stream, so they order messages within a tier only. When nothing is waiting the call blocks
as the single form does, then tops the batch up with anything else that
arrived. Messages are consumed exactly as the single form consumes them,
with the ack confirmed by the server before the batch returns, so a lost ack
cannot redeliver a message after the caller has read past it. An
undecodable message on either tier is terminated and counted in
`discarded` so the rest of the batch still returns. The single form keeps
its result shape.

**Failures partway through a batch.** Once any message has been acked in a
call, a later local failure (a failed fetch, a failed top-up after the
blocking wait) no longer fails the call: the messages already in hand come
back, and the failure is reported in `local_warning`. The call is an error
only when nothing was consumed. A confirmed ack that itself fails, or times
out after the server applied it, returns the message anyway marked
`ack_unconfirmed`, and the rest of that batch is still acked. The shim
prefers a possible duplicate to a silent loss: such a message may be
delivered once more later.

```json
{
  "messages": [ { "message": { "...": "..." }, "tier": "local", "sequence": 431 } ],
  "count": 1,
  "order": "listed local first, then global; each tier oldest first; the budget is split by turn between the tiers, so the list order is not a delivery priority",
  "remaining": { "local": 0, "global": 0 }
}
```

**When the ack happens.** Without `DIRECTOR_HANDLED=1`, the shim holds what a
wait fetched and acks it only after the reply has been written to the client.
If the write fails, nothing is acked: the messages are Nak'd, the failure is
logged, and the broker redelivers them. A call cancelled before the write gets
no reply and its messages are Nak'd the same way, so the broker redelivers them
to the next wait. A cancel that reaches the call after that check but before
the write is not a Nak: the reply is written and acked, and the shim keeps an
in-process copy for the returned queue below.

A `notifications/cancelled` can also arrive after the reply was written, when
the client sent it before reading the reply. The shim keeps that call's
envelopes for the `late_cancel_window` row of the threshold table (30 seconds
unless `thresholds.json` sets it), and a cancel naming the call puts them on an
in-process returned queue. The next wait returns them first, marked `returned`,
and `inbox_summary` shows a `returned` count. Each move is logged with its
`message_id`. A shim that exits while it holds returned mail loses that mail
from the bus; the log names it. A cancel past the window changes nothing and is
logged while the call's entry is still held. The entries are pruned when the
next answered call is recorded, so a cancel that arrives after its entry was
pruned returns silently, without a log line.

There is no peek mode on this tool. A fetch without an ack leaves the
message pending on the session's durable, where it is redelivered after the
ack wait and holds up the FIFO cursor. Looking without consuming is
`inbox_summary`, which reads through a separate consumer.

The summary is a point-in-time read. Nothing locks it against a
`wait_for_message` running on the same session at the same moment, so a
drain can race it; `partial` and `maybe_consumed` say when the numbers do
not line up.

### `inbox_summary`

| Argument | Default | Meaning |
|---|---|---|
| `limit` | 200 (max 500) | most waiting messages to read per tier |

Summarizes what is waiting for this session on both tiers and acks nothing.
It reads each durable's filter and ack floor, then reads the stream from
just past the floor through a throwaway ephemeral pull consumer (memory
storage, no acks, deleted afterwards), so the durable's cursor does not move
and a repeat call returns the same answer. It reads to the end of the stream
(up to `limit`), not to the durable's count of what is waiting: the waiting
set is not always a prefix of the stream above the floor, and stopping at the
count would miss the newest mail.

The answer carries a `lane` field ahead of `summary`: the waiting replies to open
operator asks, tier then sequence, each with its `ask_id`. A message joins an ask
by `in_reply_to` only, when that id is a message director sent under the ask (the
relay log's `Outcome: sent; message <id>` beside its `Intake: I-<n>`; the log is
`RELAY_LOG`, else the checkout's `sim/notes/relay-log.md` when
`$DIRECTOR_HOME/bin/relay-log` is a symlink into a checkout, as `relay-log` finds it). A reply that sets no `in_reply_to` cannot join, and nothing joins by
sender. An ask leaves the lane when `dws ask-close` records it; the reply leaves
when it is acked or drained. `lane.backlog` counts the open asks received before
the relay link existed (2026-11-09T03:40:49Z) and gives the age of the oldest in
seconds. When neither resolves, or the log cannot be read, `lane.warning` says so
and the lane is empty by that reason, not by finding nothing.

A session with a global tier also gets a `for_filter` field: `state` is `on`, `off`
or `set but not 1` (the `DIRECTOR_FOR_FILTER` rule above), and `dropped` counts the
messages the filter has acked and withheld since this session attached the global
tier. The count moves when a pull drops mail, never when `inbox_summary` runs, which
reads without pulling and so still lists FOR-other mail that no pull has reached.
The field never carries the variable's value.

A session with a global tier also gets `cue_counts.doubts`: how often the cue's own
poll met a doubt while subtracting the FOR filter's drops from the global count.
It is a diagnostic, and nothing reads it to decide a count, a cue or a cache. The
counts live in memory since the shim started, and the field is absent with no
global tier. The presence beat's and the drain's reads are not counted, except
that the reason a beat's count was stored for is counted once, by the first poll
that reads it. A read of a stored count moves at most one key; one peek can move
`maybe_consumed`, `saved_roster` and a roster key together. It always carries seven keys:

| Key | Counts |
|---|---|
| `peek_error` | a peek that failed, so the durable's whole number was counted |
| `peek_full` | a peek that returned its whole limit, so the whole number was counted |
| `roster_deadline` | a peek that delivered a message the roster could not place, after the shared read deadline had passed |
| `roster_unread` | the same before the deadline: the roster could not be read, or did not place the name |
| `maybe_consumed` | a peek where listed messages the durable no longer counts cancelled drops |
| `cached_doubt` | a later read of a stored full-limit count, answered with no peek |
| `saved_roster` | a peek where the roster read was late and the saved roster left a message out |

A failed off-roster notice keeps its message counted and moves no key.

When the roster read behind the cue runs past its deadline, the cue decides from
the last complete roster the shim read, if that read began no more than 90 s
ago (the age at which a presence row stops proving a seat). It leaves a message
out only when every name on its FOR lines is another seat in that roster. A new,
missing, stale or shared name still wakes the seat, as does a read that fails
without being late. The 90 s are wall time. They limit how long the saved
roster is trusted, not how late mail can be: mail that a newer roster would hand
this seat can be announced 90 s later, plus the wait for the next successful
sample (one is tried every 2 s). The same count feeds the seat's
presence row (`unread_deliverable_global`), its pending age and the heartbeat,
so they change with the cue. The drain, `inbox_summary` and the heartbeat sweep
always read the roster live. A count decided this way is reused for up to 5 s
while nothing arrives or leaves. Behind a late cue read, and not while a saved
roster is under 30 s old, one read with a 5 s deadline runs so that it keeps up. A
presence row that cannot be read means no read counts as complete, so nothing new
is saved while it stays.

```json
{
  "summary": {
    "total": 31,
    "by_sender": { "seat-a@example-orc": 12, "director@example-orc": 1 },
    "by_performative": { "INFORM": 28, "REQUEST": 2, "QUERY": 1 },
    "flagged": [
      { "tier": "local", "sequence": 433, "message_id": "01M3...", "sender": "seat-b@example-orc",
        "performative": "INFORM", "reasons": ["awaits a reply"],
        "excerpt": "New seat up, holding for director instructions." }
    ],
    "sequences": { "local": [431, 432, 433], "global": [7] }
  },
  "waiting": { "local": 30, "global": 1 },
  "read": { "local": 30, "global": 1 },
  "for_filter": { "state": "on", "dropped": 0 },
  "note": "nothing was acked; drain in order with wait_for_message max=N"
}
```

A message is flagged when its performative is REQUEST, FAILURE or QUERY,
when it sets `reply_by`, or when its text says it holds custody or awaits a
reply or instructions. The text match errs toward flagging. `waiting` is the
durable's own count; `partial` appears when fewer were read than that
(the limit, or a drain racing the read). `maybe_consumed` appears when more
were read than that: some messages above the ack floor were acked out of
order (a lost fire-and-forget ack on the single form, or an unconfirmed ack
in a batch), and the durable does not expose which, so the counts, flags and
sequences may include them. An undecodable message is counted in
`undecodable` and listed in `sequences`.

### `list_roster`

| Argument | Default | Meaning |
|---|---|---|
| `full` | false | return every field of every row |

By default each row is one line: address, role, state, then a word for each of
these that applies. A row that is not fresh reads `stale` in place of its state.

| Word | Meaning |
|---|---|
| `no-durable` | mail sent to the seat has no reader |
| `durable-unknown` | the durable could not be looked up |
| `unread` | mail is waiting |
| `no-cue` | the seat polls and publishes no cue, so a message will not wake it |
| `cue=<state>` | the cue is in a state that will not wake the seat |
| `pending-age-over` | the oldest waiting message is over the age bound |
| `age-unreported` | the row does not report that age |
| `id=<agent>` | on a global supervisor or director row, the seat behind the address |
| `cluster=<name>` | on any other global row, its cluster |
| `ws=<name>` | another workspace; with no `ws=` the row is in the reader's own |

These words apply to local and global rows alike. On a row that reads
`durable-unknown`, a missing `unread` proves nothing, because no count was read.
A global row of another cluster reads that way when the credential may not read
that cluster's consumers.

```json
{ "count": 2, "present": [
  "agent://ops/operator operator busy",
  "agent://ops/ops-builder-g1-1 builder stale no-durable" ] }
```

Result with `full: true`:

```json
{
  "count": 2,
  "present": [
    { "agent_id": "operator", "instance": "01M2JJ8R...", "pid": 42657,
      "state": "busy", "team": "ops", "workspace": "example-orc", "ts": "2026-09-15T19:50:00Z" }
  ]
}
```

Rows come from the presence bucket. Absence means silence, not a negative
report: a session whose shim died leaves no row. With global mode on, rows
from both tiers are merged with a `tier` column, and global rows carry
`cluster` and `role`.

Each local row also says what its session's durable on `AGENT_INBOX` shows:
`durable` is `present`, `missing` or `unknown`, `unread` is the durable's
undelivered count (`NumPending`) when it is present, `ack_pending` is the count
of mail the session fetched and has not acked, and `flags` lists what is wrong or could not be
established. `no-durable` means the broker answered that the session has no
durable, so mail sent to it has no reader. `durable-unchecked` means the lookup
failed or timed out, or the row names no instance, which is unknown and not
missing. `pending-age-unreported` means the row carries no `oldest_pending_s`,
as from a shim older than that field. `pending-age-over` means the age is over
the same bound as `over_bound` above, and the row's `pending_age_note` says how
long the oldest unread message has waited. Global rows carry the same fields: the
durable is looked up on the hub stream of the row's cluster (`GLOBAL_TO_<cluster>`,
or `GLOBAL_TO_DIRECTOR` for a director). A cluster credential that may not read
another cluster's consumers, or a leaf link that does not answer, gives
`unknown` and `durable-unchecked`, never `missing`.

### `set_presence`

| Argument | Default | Meaning |
|---|---|---|
| `state` | `idle` | `idle`, `busy`, or `away` |

Result: `{ "status": "presence recorded", "state": "busy" }`. The state is
the last value the model set; the timestamp is renewed by the shim's timer
regardless.

### `report_status`

| Argument | Required | Meaning |
|---|---|---|
| `to` | yes | the address of whoever sent the ask |
| `in_reply_to` | yes | the `message_id` of the ask |
| `status` | yes | `working` or `blocked-on` |
| `on` | for `blocked-on` | the `agent://`, `role://` or `global://` address, or the ref (`pr:`, `bd:`, `finding:`), you are waiting on; refused with `working` |

Sends one INFORM with `content.type` `signal` in reply to the ask, with data
`working` or `blocked-on <on>`. The ask reader reads it and moves the ask's
row to working or blocked, and a chain of `blocked-on` addresses that loops
back prints as a cycle. Use it when you start on a request and again when you
stop on someone else; without it the row stays at sent or acked and reads as
silence. The result has the same shape as `send_message`, and accepted is
still not read (R-08).

### `broadcast`

| Argument | Required | Meaning |
|---|---|---|
| `text` | yes | the body |
| `team` | no | a team; omit for the whole workspace |
| `workspace` | no | a target workspace; omit for your own |

Fans an INFORM out as one durable `agent://{team}/{id}` send per seat live
in scope: every presence record naming the workspace (and the team, when
given), excluding the sender, deduplicated by team and id. Each send has its
own `message_id` and audit record; all share one `conversation_id`. A seat
that joins after the call is not included, since the scope is read once.

When no seat other than the sender is live in scope, the broadcast is refused
before any publish (R-92), and the refusal says whether presence rows were
there but unreadable rather than claim absence it did not establish.
Result:

```json
{ "status": "accepted for delivery", "recipients": 2,
  "conversation_id": "cid-...", "sent": ["...", "..."], "failed": [],
  "skipped_unreadable": 0,
  "note": "accepted is not delivered or read; each recipient reports those (R-08)" }
```

`failed` lists `{ "to", "error", "audit" }` for any per-recipient publish
that failed, each audited as its own refused send; the others still went.
When every per-recipient publish fails, nothing was accepted, so the
broadcast is refused with an error naming each seat, its error and its audit
record, rather than reported as accepted with an empty `sent`. Before director#121 a broadcast published core NATS to
a subject no stream captured and no session subscribed, and reported
`"broadcast sent"` for a message that reached no one.

### `audit_lookup`

Reads one record of this cluster's audit log, `AGENT_AUDIT`, by its
sequence number. It reads only: it never publishes, acks, deletes or
creates a consumer, and writes no file.

```
audit_lookup { "cluster": "<name>", "seq": <integer>, "message_id": "<optional>" }
```

| Argument | Required | Meaning |
|---|---|---|
| `cluster` | yes | this session's own cluster, its `DIRECTOR_CLUSTER`, as named in the audit text |
| `seq` | yes | the record's sequence number, a whole number of 1 or more |
| `message_id` | no | the envelope's `message_id`; the record's `Nats-Msg-Id` must be it, or it plus `-refused` |

Use only the number from a refusal's audit text (`audit: recorded
agent.audit seq N on cluster <name>`, under `send_message` above), never the
`sequence` in a send result, which numbers a different stream.

Two bindings tie the number to a record. `cluster` binds it to a log: it
must equal this session's `DIRECTOR_CLUSTER`, and a session whose variable is
unset, or not a valid token, refuses every lookup. A record on another
cluster is read there with `marvel bus audit <seq> --cluster <name>`.
`message_id`, when given, binds it to one record. Without it the only
binding is the cluster name, which each session declares about itself.

Reach: a record holds the full envelope of a send, its text included, and
any session on the cluster can read any record on that cluster's audit log
by number. It reads the local tier only; there is no global audit stream.

Result, one record as stored:

| Field | From |
|---|---|
| `cluster` | this session's `DIRECTOR_CLUSTER`, the value the call was bound to |
| `stream_created` | `AGENT_AUDIT`'s creation time, so a replaced log reads as a different log |
| `seq`, `time` | the stream's sequence and timestamp |
| `subject` | the message subject, `agent.audit` |
| `outcome` | `refused` when `Director-Outcome` says so, else `sent` |
| `stage`, `refusal` | the `Director-Stage` and `Director-Refusal` headers, present only on a refusal |
| `msg_id` | `Nats-Msg-Id` |
| `envelope` | the stored body parsed as an envelope; when it does not parse, `raw` holds it as a string instead |

Every argument is checked before the broker is asked. Refusals and misses,
each returned as the tool's error text:

| Case | Text |
|---|---|
| `seq` missing, not a whole number, or below 1 | `audit_lookup: seq must be a whole number of 1 or more` |
| `DIRECTOR_CLUSTER` unset, or not a valid token | `audit_lookup: this session names no usable cluster (DIRECTOR_CLUSTER is unset or not a valid token), so a number cannot be tied to a log` |
| `cluster` missing | `audit_lookup: cluster is required; this session is on cluster <own>, so pass cluster <own> to read its log` |
| `cluster` not this session's | `audit_lookup: this session is on cluster <own>, not <given>; read it with marvel bus audit <seq> --cluster <given>` |
| no stream | `audit_lookup: cluster <c> has no AGENT_AUDIT stream` |
| the stream is empty | `audit_lookup: AGENT_AUDIT on <c> holds no records` |
| N below the first sequence | `audit_lookup: seq N on <c> has aged out; the stream holds F to L` |
| N past the last sequence | `audit_lookup: seq N on <c> is past the last record, L; check the number came from an audit line for this cluster` |
| N inside F to L with no message | `audit_lookup: seq N on <c> was deleted or purged; the stream holds F to L with gaps` |
| `message_id` given and not the record's | `audit_lookup: seq N on <c> holds a different message` |
| the broker refuses the read | `audit_lookup: the broker refused the read: <its error, verbatim>` |
| no answer in 10 s | `audit_lookup: no answer from the broker in 10s` |

"Aged out" also covers records purged from the front of the stream, which
the broker cannot tell apart. A broker refusal is reported as it came back
and is not retried.

### `cancel_held` (presence watch only)

Withdraws a send the presence watch is holding, optionally naming the later
send that replaces it. A cancelled send is never released. The tool is
offered only when the presence watch is on (`DIRECTOR_PRESENCE_WATCH=1`);
with the watch off it is not in the catalog, and a call to it is answered
`unknown tool: cancel_held`. It is not read-only (`readOnlyHint` false).

With the watch on, a send to a global address is held rather than refused
when presence refuses it (the recipient has no live presence) or when the
presence read itself fails (the hub did not answer), unless the send passed
`fail_fast`. Any other failure is refused as before. That send's result
carries `status` `held, not delivered`, its `message_id`, a `hold_id`, `to`,
`reason`, `sell_by` and a `note`. The hold id is the envelope's
`message_id`.

| Argument | Required | Meaning |
|---|---|---|
| `id` | yes | the hold id the `send_message` result gave |
| `replacement` | no | the hold id of the later send that supersedes this one |

Only a send whose current state is `held` or `proposed` can be cancelled.
The cancel is recorded as a new line in the held store with state
`cancelled`, and `superseded_by` set to the replacement when one is named.

Result:

```json
{
  "status": "cancelled",
  "id": "01M2K9Q2Q3WTRB0D6FRWAS0R0J",
  "superseded_by": "",
  "note": "it will not be sent"
}
```

`superseded_by` is the `replacement` argument as given, or empty.

Refusals, each returned as the tool's error text:

| Case | Text |
|---|---|
| the session has no held store (the watch is on but its store is not open) | `cancel_held: the presence watch is off for this session (DIRECTOR_PRESENCE_WATCH is not 1), so nothing is held` |
| `id` missing, empty, or the arguments do not parse | `cancel_held: give the id of the held send` |
| no record has that id | `cancel_held: no held send has the id <id>` |
| the record is not `held` or `proposed` | `cancel_held: <id> is <state>, and only a held or proposed send can be cancelled` |
| `replacement` names no record in the held store, or the held store cannot be read while looking it up | `cancel_held: the replacement <replacement> is not a held send` |

An error reading the held store while looking up `id`, or writing the
cancel record, is returned as it came. The lookup of `replacement` returns
the replacement text above for a read error too, so that text does not by
itself mean the record is absent. The `replacement` check finds a record by
id in any state; it does not require that send to be `held`.

### `mark_handled` (handled mode only)

| Argument | Required | Meaning |
|---|---|---|
| `message_id` | yes | the envelope's `message_id`, as `wait_for_message` returned it |
| `tier` | yes | `local` or `global`, as `wait_for_message` named it |
| `disposition` | yes | `handled`, `forwarded` or `parked` |
| `forward_id` | for `forwarded` | the message id of the forward |
| `reason` | for `parked` | one line on why it waits |

Offered only with `DIRECTOR_HANDLED=1`. With the mode on, `wait_for_message`
and the batch drain deliver without acking, so each message stays pending on
the seat's durable until it is recorded here. The record is appended to
`handled.jsonl`, fsynced, and only then is the message acked. A failed append
or fsync never acks: the tool returns the error and the message stays pending.
Every disposition acks, `parked` included; a parked message stays visible
through the ledger.

The ledger is append-only and folded on read by `message_id`, last event wins,
with one flock around fold, check and append (the shape of `dws`). Each line
also records the tier, stream and sequence, for the reader, and a hash of the
stored data bytes. The sequence is not the key, because a stream that is
deleted, recreated or restored restarts its sequences. There is no cursor.

A crash between the write and the ack leaves the message pending; it is
redelivered, the drain finds the `message_id` in the ledger, acks it and does
not return it, so it is recorded once. While the session is live the shim
sends `InProgress` on each delivered, unrecorded message before its ack wait
runs out, so long handling does not cause a redelivery. A redelivery of a
message the session already holds is not returned again.

An envelope the mode cannot key or trust is rejected, never held: one with no
`message_id`, and one whose `message_id` is already in the ledger with
different stored bytes (a reuse by a sender outside the shim). The drain writes
a `rejected` line keyed by tier, stream and sequence, and Terms the message, as
the receive path does for undecodable mail. A held message would redeliver
without bound, since `MaxDeliver` is -1. The original's record stands.

`mark_handled` records only a message this session holds, delivered here and
not yet recorded. For any other id it returns an error naming the id and writes
nothing, so a stale or copied id cannot make a message vanish unread when it
arrives. After a shim restart the redelivery comes back to the new session,
which then holds it and can mark it.

Rejected lines key by tier, stream and sequence. After a stream reset a second
rejection at a position already in the ledger writes nothing new and is still
Termed; it shows in the shim's log, not in `inbox_summary`.

`inbox_summary` gains two sections in this mode: `read_unhandled`, messages
delivered and not yet recorded, oldest first with their age (not counted in
`summary` as waiting), and `rejected`, the rejected lines with their reason. An
unread message is still counted in `summary`.

The ack wait for the mode is the `handled_ack_wait` row of the threshold
table, 30 minutes unless `thresholds.json` in the state directory sets it
(for example `{"handled_ack_wait": "45m"}`). A value that is not a positive
duration, or a key the table does not have, stops the shim at start. The
`late_cancel_window` row is the one soft row here: a bad value keeps the 30
second default and is logged. So if other readers later add rows to this file, every handled shim built before those rows will refuse to start until it is upgraded.

## Addresses and subjects

| Address | Subject | Guarantee |
|---|---|---|
| `agent://{team}/{id}` | `agent.{ws}.{team}.{id}.inbox` | durable, at least once, deduplicated on `message_id` within a 2 minute window (R-13) |
| `role://{team}/{role}` | `agent.{ws}.{team}.role.{role}.inbox` | durable, read by every live holder of the role (fan-out); refused before publish when no live session holds it |
| `broadcast://{ws}[/{team}]` | the `agent://` inbox subject of each seat live in scope | fan-out to live presence as durable directed sends; refused when no one is live |
| `global://director` | `global.director.inbox` in stream `GLOBAL_TO_DIRECTOR` | durable at the hub; refused before publish when no director is live |
| `global://{cluster}/supervisor` | `global.{cluster}.supervisor.inbox` in stream `GLOBAL_TO_{cluster}` | durable at the hub; refused when no supervisor of that cluster is live |

`{ws}` for a local address is the recipient's workspace, resolved from
live presence unless the `workspace` argument names it (R-92). A global
address carries no workspace; `recipient.team` is empty for it.

### Role mail

A session started with `DIRECTOR_ROLE` holds that role. Its one durable
reads both its own inbox and its role inbox, so role mail arrives through
the same `wait_for_message`, batch and `inbox_summary` as agent mail, and
its presence record carries `role`.

**Resume.** Role mail resumes by the inbox rule above: a reconnect starts
after the departed durables' ack floor, so role mail already read is not
replayed. A departed durable counts only when it read exactly the same
subjects. A seat that took or dropped a role since reads from the start
instead, because the old position says nothing about the subjects it did
not read: a replay, never a skip.

**Every live holder gets a copy.** Each holder's durable filters the role
subject, so a role send is fan-out to the holders, not a work queue that
hands each message to one of them. Why: every address in the shim today is
read by per-session durables (R-50 as implemented), and a role send most
often carries something each holder must see (a GATE for the director, a
status ask to a team's supervisor). A work queue would need a claim step the
envelope does not carry and would hide which holder took the message. A
send meant for one replica addresses it by `agent://`. When ruled R-50
(one durable per address, 2026-09-24) is implemented, a role address gets a
single shared durable and this choice is revisited.

**Refusal.** With no explicit workspace, a role send resolves over the
team's live presence rows whose `role` names the role. None is a refusal
before publish, as for an agent with no live presence; rows that could not
be read are reported as not established, never as absence. An explicit
workspace addresses the role's mailbox verbatim, as it does a cold agent
mailbox, and is refused before publish unless a durable consumer filters the
role subject with that exact filter or the send carries `cold: true`.

## Streams and buckets

Local broker:

| Object | Subjects | Shape |
|---|---|---|
| `AGENT_INBOX` | `agent.*.*.*.inbox`, `agent.*.*.role.*.inbox` | file storage, limits retention, 168h max age, 64 KiB max message, 2m dedupe window |
| `AGENT_AUDIT` | `agent.audit` | file, append-only, 30 days; every sent envelope is mirrored here, and every refused one is recorded here with `Director-Outcome: refused` |
| `AGENT_STATE` (KV) | `presence.<team>.<id>.<instance>` | 90s TTL on the bucket; a heartbeat rewrite resets the key's age |

### Refusal records

A send or broadcast that is refused leaves one record on `agent.audit`, so
"did X try to reach Y" has an answer after the sender's context is gone.

| Header | Value |
|---|---|
| `Director-Outcome` | `refused` (a sent envelope's mirror carries no such header) |
| `Director-Stage` | `parse`, `validate`, `resolve`, `size`, `publish`, or `global` |
| `Director-Refusal` | the refusal text, whitespace collapsed, capped at 1 KiB |
| `Nats-Msg-Id` | `<message_id>-refused`, so a later successful send of the same envelope is not deduplicated against the refusal |

The body is the envelope exactly as built. When the arguments did not parse
into an envelope (`Director-Stage: parse`), the body is
`{"sender": {...}, "raw_arguments": "..."}`, the arguments capped at 64 KiB,
and the message id is a fresh one. Readers split refusals from sends by the
`Director-Outcome` header; the subject is the same.

Global hub (domain `global`):

| Object | Subjects or keys |
|---|---|
| `GLOBAL_TO_DIRECTOR` | `global.director.inbox`, `global.director.escalation` |
| `GLOBAL_TO_<cluster>` | `global.<cluster>.supervisor.inbox`, `global.<cluster>.escalation`; one stream per cluster so the hub can bind a leaf to its own stream by name |
| `GLOBAL_PRESENCE` (KV) | `presence.<cluster>.<role>.<instance>`, `presence.director.<instance>` |

A global durable is `mcp_global_<id>_<instance>` with an inactive threshold
of 8 days, longer than the hub streams' 7 day max age (168h in the hub
provisioner), so cleanup can only ever discard a durable whose replay had
already expired. Every new durable gets this threshold, including one a
recovery recreates. A seat whose shim started before this value changed keeps
the threshold its durable was created with until its shim restarts or the
operator step tracked outside this change raises it.

A new global durable resumes the way the local one does: after the highest
ack floor among the seat's departed `mcp_global_<id>_` durables (filtered on
the same inbox subject, no live hub presence row for the instance). A seat
with no durable at all on the stream (its own, its predecessor's or an earlier
generation's, live or departed, acked or not) starts at the stream head, and
its start note says how many earlier messages were not delivered, or UNKNOWN
when the credential cannot count them. The global tier differs from the local one here: a live sibling's position
is not taken on the local tier, but a global seat that finds an earlier
instance, live or departed, starts where the instances that read the hub inbox
started. It reads each found instance's hub durable by name and starts at the
lowest start among them: after an instance's ack floor, or at its own start if
it acked nothing, and at the beginning of the stream if any of them started
there. An instance with no hub durable never read the hub inbox and is not
counted; when none of the found instances read it, the seat starts at the head,
and the start note says so. The seat may read again mail another instance
already acked, a duplicate that a non-handled seat receives again by message id
(only `DIRECTOR_HANDLED=1` keeps a ledger that drops a handled message on a
redelivery), and it never skips mail an instance left unread. Sequence starts
and time starts cannot be ordered against each other without reading the
stream, so a mix of the two starts at the beginning. When the lookups for earlier durables
fail, the seat reads from the start of the stream, so no unread mail is lost.
A start that replays (this rule, a read that fell back to the start of the stream, or `DIRECTOR_START` of `all`, `after:<seq>` or `since:<RFC3339>`) says in its start note that mail from before the seat's start may already have been acted on by an earlier instance, and to check the ask ledger or the handoff before acting on one. The line is said once per result: a global tier that attaches on a later result (the hub was down at the first wait) says it again there. A start after an acked floor, at the head, or for a seat with no earlier durable carries no such line.
To find them it lists the hub stream's consumers first. A cluster credential
may not list them (`CONSUMER.NAMES` and `CONSUMER.LIST` answer "no
responders"), so on that error it takes the seat's instance ids from its
local durables (`mcp_<id>_<instance>` on `AGENT_INBOX`, which every instance
holds under the same instance id) and reads each departed instance's hub
durable by name, which the credential may (aae-orc-2ro3e). Each lookup is
bounded at 5 s, so a request with no reply cannot hold up attach.
Every supervisor of a cluster filters on the same role inbox, so the name
is what keeps one seat's position from moving another's. Agent ids may
contain `_`, so the prefix `mcp_global_sup_` also matches `sup_T1`'s
durables; a name counts for the seat only when the rest of it is an instance
id (a ULID, which never contains `_`). Each session still receives every
message (fan-out, not a work queue).

`director-mcp global-advance [--seat AGENT-ID] [--to-head | --to SEQ]` moves
the caller's own global durable forward for a seat that started before the
head-start rule and still holds a backlog (director#596). It runs from the
seat's own environment: `--seat`, if given, must equal `DIRECTOR_AGENT_ID` (or
`MARVEL_SESSION`), and it takes no other credential. That is a check against the id the environment names, not an access control: whoever can run the command with that environment can run it. It acks through the
durable's undelivered messages, up to the stream head read at the start or to
`SEQ`, so the ack floor moves; it deletes, renames and creates nothing,
touches no other consumer and no message, and refuses while the durable has
unacked deliveries or waiting pulls, so run it while the seat is idle. It
prints the stream, the floor and the pending count before and after, and the
sequence range skipped; a head it cannot read prints UNKNOWN. A run that fails
partway leaves the messages it had pulled and not acked to return to the seat. With `--to SEQ`, messages it pulled past `SEQ` are returned the same way and counted in the printout; until the seat next reads them, they show as unacked deliveries, and a second run is refused with a message that names this case. `--help` prints the usage and exits 0 without connecting.

The first `wait_for_message` result after a start (or after the global tier
attaches) carries `resumed`: one line per tier saying where the durable
started and how many messages were waiting. It is reported once. When the
seat's earlier position could not be read, the line says so and why, so a
replay is not reported as a seat with no earlier durable.

Every `inbox_summary` result carries `start`, one line per tier, kept for the
life of the session and written to the startup log as well. The forms are
`<tier> start: head (<why>)`, `<tier> start: after <seq> (<source>)`,
`<tier> start: since <time> (<source>)` and `<tier> start: all (<why>)`; a
replaying start also says how many messages are waiting, and a head start how
many earlier messages it skipped. The source of a global start decided by an
earlier instance names the instance and says whether the probe matched it on
the hub durable list or by local durable name only (when the hub list could not
be read). The local tier runs no earlier-durable probe, so its lines have no
such match. A `DIRECTOR_START` start names the setting.

When the hub no longer has a session's global durable, a pull does not say
"consumer not found". On a single server it fails with no responders, the
same answer a down leaf link gives; across a leaf link, the production shape,
it is not answered at all and looks exactly like an empty inbox
(director#66). So the shim asks the hub whether the durable exists after a
pull, batch or summary fails that way, and after an empty pull at most once
every 30 seconds. If the hub answers that it does not, the shim recreates it
to resume after the last stream sequence this session acked, seeded with the
seat floor it attached from (so read mail does not replay and mail sent
meanwhile is delivered). It does not take the seat floor again: a sibling
that ran alongside this session may have read further, and taking its
position would skip mail this session never saw, retries, and reports
the recreate once in `global_warning`. If the hub cannot be asked, nothing is
recreated and the original error, if any, is the warning.

## Envelope v1

The wire format is the director envelope from the envelope design, section 2,
which is not published in this repository,
validated in the shim with `sender.principal` null (the identity plane
attaches it later). The JSON Schema marvel generates its Go types from is
the same contract (`schema.arcaven.com`).

```json
{
  "schema_version": 1,
  "message_id": "01JZWIRE0001TESTMSGREQUEST01",
  "correlation_id": "task:aae-orc-spbc",
  "conversation_id": "cid-01JZWIRE0001TESTMSGREQUEST01",
  "in_reply_to": null,
  "sender": { "agent_id": "reviewer-a", "role": "reviewer", "workspace": "example-orc",
              "session": "uuid-abc", "principal": null },
  "recipient": { "address": "agent://ops/operator", "team": "ops" },
  "performative": "REQUEST",
  "content": { "type": "text", "data": "please review PR #12", "refs": ["bd:aae-orc-spbc"] },
  "reply_by": null,
  "expires_at": null,
  "sent_at": "2026-09-10T23:37:00Z",
  "trace": { "otel_traceparent": null }
}
```

| Field | Notes |
|---|---|
| `schema_version` | must be 1 |
| `message_id` | ULID, minted by the shim; also the broker's `Nats-Msg-Id` for deduplication |
| `correlation_id` | free text; set to `in_reply_to` when replying so receipts correlate (R-88) |
| `conversation_id` | `cid-<message_id>` on a new conversation |
| `in_reply_to` | the message being answered |
| `sender` | `agent_id`, `workspace`, optional `role` and `session`; `principal` reserved and null |
| `recipient` | `address` (required, one of the five schemes) and `team` (empty for global) |
| `performative` | one of the twelve verbs |
| `content` | `type`, `data`, optional `refs` |
| `reply_by`, `expires_at` | RFC 3339, optional |
| `sent_at` | RFC 3339, UTC |
| `trace.otel_traceparent` | reserved |

The envelope is capped at 64 KiB; anything larger travels as a `pointer`.

### Performatives

A FIPA-ACL subset. The verb is the state of a commitment, not a message
type.

| Verb | Use |
|---|---|
| `REQUEST` | ask the recipient to do something; answered by AGREE or REFUSE |
| `AGREE` | the recipient will do it |
| `REFUSE` | the recipient will not |
| `FAILURE` | agreed, then could not (distinct from a refusal and from partial compliance, R-24, R-25) |
| `INFORM` | a result, a status, a notice; also the verb of the `broadcast` tool |
| `QUERY` | ask for information |
| `CFP` | call for proposals |
| `PROPOSE`, `ACCEPT-PROPOSAL`, `REJECT-PROPOSAL` | the negotiation triple |
| `CANCEL` | withdraw a request |
| `NOT-UNDERSTOOD` | protocol rejection. A role address with no holder is not answered with this verb: the send is refused before publish and the sender gets a tool error |

### Content types

| Type | Body rule |
|---|---|
| `text`, `task`, `result` | body-bearing: `data` must be non-empty or the send is refused at the emit boundary (R-87) |
| `signal` | a bare notification; may carry neither data nor refs |
| `pointer` | must carry at least one ref; the body is elsewhere |

## Presence record

```json
{ "agent_id": "fleet-envoy-g1-0", "instance": "01M2GQ1KMEDB39RAPCGA8CK5HM", "pid": 92392,
  "state": "idle", "team": "fleet", "workspace": "ops2", "ts": "2026-09-15T19:50:00Z",
  "rev": "5c5faa3...+dirty" }
```

(The example `rev` 5c5faa3 was re-signed as 07a2681; map in tag resign-2026-09-27.)

A session holding a role adds `role` (for example `"role": "reviewer"`).

`rev` is the shim revision, read from the binary's own build info:
`vcs.revision`, with `+dirty` when `vcs.modified` is true, and `"unknown"`
for a binary built without VCS stamping (`-buildvcs=false`, or outside a
repository). A row with no `rev` comes from a shim older than LR-3.

A global row may also carry `lost_after`, a duration string such as `"45m"`:
the cluster's own bound for the cluster-gone alert (how long it may be absent
before director's presence watch raises `lost`). The shim writes it only when
`DIRECTOR_PRESENCE_LOST_AFTER` is set in its environment, and omits it
otherwise; director reads it as an optional field and uses its own
`presence_lost_after` row (default 30 minutes) when it is absent. A value that
is not a positive duration is ignored, and one above director's
`presence_lost_after_max` (default 24 hours) is clamped to it. Where one cluster
has several supervisor rows, the value on the last row read for that cluster
decides, and the rows are read in key order.

Global rows add `cluster` and `role`, and a `tier` column in the merged
roster. The record carries the harness's own view of nothing: `state` is
the last value the model set, `ts` is the shim's timer. A record whose pid
no longer answers `kill -0` is a shim that died inside the TTL.

## What the shim does not do

- It does not push. There is no path from the bus into a running model's
  context except the model's own `wait_for_message`.
- It does not attach a principal or sign anything. `sender.principal` is
  null; a name on an inbound message is display text, never an
  authorization input (R-82).
- It does not hold a hub credential. In global mode the leaf link holds the
  cluster credential and the broker holds the leaf link.
- It does not rename. An id is validated and used as given, or refused.

## The question record

Off unless `DIRECTOR_QUESTIONS=1`, read once at start. For a director started by
`director-session`, the operating profile can set it (`questions = true`). It adds the
`record_question` and `close_question` tools and the `director-mcp questions`
subcommand. The file, its rows and the commands are in
[questions.md](questions.md).
