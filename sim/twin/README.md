# The marvel twin, S0: manifest, casts, and the check runbook

The concrete half of design brief 7 (`../design/marvel-twin-manifest-and-
cutover.md`). The brief says who does what and what "looks right" means;
this directory is the manifest that declares it, the launcher that casts it,
and the runbook that checks it. The operator said GO on S0 on 2026-09-14;
marvel-builder is build-lead; I own the manifest and cast details and the
validation against criteria 3.1 to 3.6.

## Files

- `ops2-fleet.toml`: workspace `ops2`, team `fleet`, nine standing roles,
  replicas 1, the claude adapter through the launcher, `plan` permissions and
  `always` restart from wardrobe's marvel-map. Roles declared-not-run
  (merge-queue, retrospector, nats-local) are comments, because marvel refuses
  `replicas = 0` at parse time.
- `cast-launch.sh`: the launcher. Slices the wardrobe role for `MARVEL_ROLE`
  (the spawn line is the side effect), sets `DIRECTOR_AGENT_ID` from
  `MARVEL_SESSION` unless marvel already set it, wires the director shim in
  with `--strict-mcp-config`, decides per role whether the session holds a
  global address, and execs claude with the slice as the system prompt.
  slice.sh owns the wardrobe refusals; the launcher owns the ones about the
  session it is about to start (the id class, `TWIN_CWD`, the global-tier
  levers, the bus pre-flight).
  It passes `--env-out <file>` to slice.sh for the operator's memory-off
  declaration (wardrobe reads `auto_memory = "off"` from the host's
  preferences file). It checks slice.sh's exit status first, then exports
  only the exact line `CLAUDE_CODE_DISABLE_AUTO_MEMORY=1`; an empty file
  exports nothing and any other content refuses the launch.
  On Bedrock (`CLAUDE_CODE_USE_BEDROCK=1`) it reads the key from the keychain
  item `CLAUDE_BEDROCK_KEY_ITEM` names and exports `AWS_BEARER_TOKEN_BEDROCK`
  to claude, which its children inherit (every Bash tool call, every MCP
  server); a token already in the environment wins, a missing, empty or
  badly named item fails the launch, and the spawn line names the item, never
  the value.
- `claude-bedrock-launch`: the same key block, then `exec claude "$@"`, for a
  session that is not cast through cast-launch.
  Both read the key through `/usr/bin/security` by absolute path, with no
  override, so a writable PATH entry cannot supply the key; the verify script
  tests a copy with that one path replaced.
  The block runs only when `CLAUDE_CODE_USE_BEDROCK=1` is in the launcher's own
  environment. A role that selects Bedrock only through an overlay's settings
  `env` never triggers it, because that env reaches claude after the launcher
  has run; such a role must also have the variable set where the launcher runs.
  Trust boundary: the launching environment is trusted. Anything that controls
  it (a `BASH_ENV` file that defines a function named `/usr/bin/security`, or a
  preset `AWS_BEARER_TOKEN_BEDROCK`, which wins by design) controls the token.
  The absolute path closes the PATH case, which needs no control of the
  environment, and nothing more. The key is not kept from claude's own
  children: a seat that runs `env` or `printenv` in a Bash tool call prints it.
- `verify-cast-launch.sh`: proves the launcher's per-role handling of the
  global tier without a broker and without casting anything. claude, the
  shim, the wardrobe root and slice.sh are stubs; each case checks both the
  mcp-config claude is handed and the environment claude and the pre-flight
  actually run with. It also covers the one-prompt rule and where overlays
  are read from. 31 checks. `CAST_LAUNCH=<path>` tests a launcher other than
  the one beside it, such as an installed copy.

## Installing the launcher on a host

Seats should exec an installed launcher, not this checkout:

```sh
./install.sh                                        # once: puts director-install in ~/.director/bin
~/.director/bin/director-install cast-launch --ref origin/main
~/.director/bin/director-install --status            # installed sha, sim/twin/ lag; always exits 0
~/.director/bin/director-install cast-launch --rollback
```

`director-install` archives `sim/twin` at the ref from a bare mirror into
`~/.director/lib/cast-launch/<sha>/`, runs that copy's verify against that
copy's launcher, and only then switches `~/.director/bin/cast-launch` to it
by an atomic rename. The `STAMP`'s `installed_at` is when the install
started, not when the link moved: the verify runs in between and takes minutes
(about 9 on one measured run), and a seat cast during it runs the previous
launcher. Installing a version already on disk skips the verify and keeps its
old `STAMP`, so `installed_at` can be long before the link moved.
`ls -l ~/.director/bin/cast-launch` shows when the link moved. The
previous version stays for `--rollback`. A file or a
link at that path that `director-install` did not make is kept under
`lib/cast-launch/legacy-<time>/`, and `--rollback` returns to it. Running
seats need no restart: the launcher runs only at spawn, then execs the
harness. Backend overlays are state, not code, and live under
`${DIRECTOR_HOME:-~/.director}/overlays/by-role/`. Proof:
`scripts/director-install/verify-director-install.sh`.

## What is real today, and what is FORWARD

Real, and the S0 stand-up relies on nothing else:

- marvel resolves the adapter by `image`, so `image = "claude"` with a wrapper
  `command` gives the wrapper the adapter's flags in `$@` (`internal/runtime/
  adapter.go` `resolveCommand`, `manager.go:569`).
- `baseEnv` stamps `MARVEL_SESSION` (`<team>-<role>-g<gen>-<index>`, unique
  per replica) and `MARVEL_ROLE` into every session; the wrapper derives the
  bus id from it. N sessions, N distinct addresses, with zero marvel changes.
- The claude adapter skips its own `--append-system-prompt` when the args
  already carry one, so the wardrobe slice is the whole system prompt.
- Two daemons under one HOME isolate on `--socket`, `--state-bolt`, and
  `MARVEL_TMUX_SOCKET` (brief 7, 1).

FORWARD, and the manifest does not pretend otherwise:

- The declared identity block (R-84): the name is marvel's computed one at
  S0, so the address is `agent://fleet/fleet-director-g1-0`, not
  `agent://fleet/director`. The wrapper defers to `DIRECTOR_AGENT_ID` when
  marvel sets it (marvel-builder's baseEnv one-liner), and to the declared
  block when it exists. Check 3.1 accepts computed names at S0 and demands
  stability across a shift only once the declared block lands.
- A marvel-supervised broker (R-85): S0 reuses the Phase 0 broker at
  nats://127.0.0.1:4222 under the `fleet` team token, so twin subjects and
  presence keys never collide with the live `ops` team.

## Casting into the global tier (R-86, R-94)

Off unless the operator sets it, and set on the DAEMON, not per role:

```sh
DIRECTOR_GLOBAL_DOMAIN=global DIRECTOR_CLUSTER=mokuzai marvel daemon ...
```

The launcher derives the third lever, `DIRECTOR_GLOBAL_ROLE`, from the cast.
Exactly two role words exist at the global tier, `supervisor` and `director`,
and a worker never holds a global address, so only those two casts receive the
levers. Every other role gets all three UNSET before the pre-flight runs.

That clearing is not tidiness. The shim refuses a `DIRECTOR_GLOBAL_ROLE`
outside the two words at spawn, before it opens a connection, and the launcher
treats a failed pre-flight as fatal. A builder that inherited
`DIRECTOR_GLOBAL_DOMAIN` would therefore fail its pre-flight and marvel would
crash-loop it. Omitting the levers from the mcp-config is not enough on its
own: the shim inherits the launcher's environment and the mcp-config's `env`
map is merged over it.

Do not set `DIRECTOR_GLOBAL_ROLE` on the daemon. A value that contradicts the
cast is refused rather than rewritten (R-76); the cast decides the role.

The supervisor's cast log names both addresses, which is the quickest
confirmation the tier is on for the right session and no other:

```
cast-launch: fleet-supervisor-g1-0 -> role/supervisor identity=none as
agent://fleet/fleet-supervisor-g1-0 and global://mokuzai/supervisor on ...
```

Preconditions: the hub is provisioned for this cluster (`GLOBAL_TO_<cluster>`
and `GLOBAL_PRESENCE` exist) and the local broker holds this cluster's leaf
link. Both are brief 8's; a bare hub is the finding-166 failure at the global
tier, and the pre-flight names the missing stream.

A supervisor or research-supervisor cast with no levers on a host whose broker
is leafed to the hub still casts, with a warning on stderr and a note in the
seat's prompt (director#180). The launcher learns "leafed" from the local
broker's monitor, `GET <monitor>/leafz`, loopback only (an exact
`http://127.0.0.1|localhost|[::1]:<port>` match, no `.curlrc`, no proxy), 1s
timeout; the monitor
defaults to the `NATS_URL` host on port 8222 and `DIRECTOR_NATS_MONITOR_URL`
moves it. A closed monitor port, a timeout or an unreadable reply reads as not
connected and gives no warning, so a host without the tier casts as before.

A supervisor that does hold a global address gets one startup duty after the
ruling 84 echo: a reach test to `global://<DIRECTOR_PEER_CLUSTER>/supervisor`,
or to `global://director` when no peer is set, with the result reported to
`global://director`. It never gates routing. A `DIRECTOR_PEER_CLUSTER` outside
`[A-Za-z0-9_-]` is refused like the other levers (R-76); that is the one
refusal this adds, and it applies only to a supervisor cast that holds levers.

## Cast preconditions (wardrobe `recommended-shape.md` 4.12), state at S0

| # | precondition | state | who |
|---|---|---|---|
| 1 | `validate` and `index --check` clean at the tagged commit the launcher reads | wardrobe main 8b3d247 validates; NO TAG EXISTS yet | operator tags (`v1.0.0-s0` or the sha) |
| 2 | helper refuses a dirty tree, a writable root, a path outside, a marker | slice.sh does; the install root must be a separate read-only checkout (`test -w contents/` false) | the operator or any seat with wardrobe in scope makes the checkout: `git clone --branch <tag> ... ~/.local/share/wardrobe && chmod -R a-w ~/.local/share/wardrobe/contents` |
| 3 | spawn log writable, line appended before exec | slice.sh appends to `${WARDROBE_SPAWN_LOG:-~/.local/state/wardrobe/spawn.log}` | the operator or any seat with wardrobe in scope confirms the path is writable by the daemon's uid |
| 4 | ruleset on main with `validate` required | human repo setting; PRs #2 to #9 went through review | operator confirms |
| 5 | stale-reader grep over `repos.yaml` checkouts empty | not run today | build-lead runs it before the first cast |
| 6 | the broker is provisioned, not bare: `AGENT_INBOX`, `AGENT_AUDIT`, and the `AGENT_STATE` bucket exist before `marvel work` | pre-existed on the origin host from phase 0; absent on a fresh broker (skippy, aae-orc#327, finding-166) | build-lead runs the block below and the verify line before the first cast |

Precondition 6, the exact spec that connected the shim on the second host
(the same objects `probe/nats-phase-0/verify-auth.sh:85-92` creates):

```sh
nats stream add AGENT_INBOX --subjects 'agent.*.*.*.inbox,agent.*.*.role.*.inbox' \
  --storage file --retention limits --max-age 24h --max-msg-size 65536 --dupe-window 2m
nats stream add AGENT_AUDIT --subjects 'agent.audit' --storage file --retention limits --max-age 720h
nats kv add AGENT_STATE --ttl 90s --storage file
```

Verify: `nats stream ls` shows both streams, `nats kv ls` shows `AGENT_STATE`,
and a hand run of the shim prints `connected to ... as agent://...` rather
than `presence KV AGENT_STATE: nats: bucket not found`. A bare broker fails
silently otherwise: `--strict-mcp-config` makes a dead shim a non-error, the
harness starts without its tools, and marvel reports the session running
(finding-166; fix shapes and candidate R-93 there).

Until precondition 1 holds, a cast is a development run: `ALLOW_DIRTY=1`
lets slice.sh proceed with `tree=dirty` in the spawn line, and every such
line is visible in `just running` as the record that the cast was not from a
tag. Do not cut over any role on a dirty-tree cast.

All ten roles are `status: proposal`; the wrapper passes `--allow-proposal`,
which rulings 47 and 61 make safe at the read floor (no twin role is at the
write floor; merge-queue, which is, is not run).

## Stand-up sequence (S0)

1. Build the shim if needed: `cd director/cmd/director-mcp
   && go build -o director-mcp .` (the wrapper's default `DIRECTOR_SHIM_BIN`).
2. Make the read-only wardrobe install root (precondition 2 above).
3. Start the twin daemon: `MARVEL_TMUX_SOCKET=marvel-twin marvel daemon
   --socket ~/.marvel/run/twin.sock --state-bolt ~/.marvel/state/twin.bolt`.
4. Apply: `MARVEL_SOCKET=~/.marvel/run/twin.sock marvel work
   director/sim/twin/ops2-fleet.toml`, run from a cwd where the relative
   `command` resolves (the director repo root), or set an absolute path.
5. Trust: sessions start in `TWIN_CWD` (default the orc root), which the
   operator has already trusted, so no trust dialog blocks the shim. Do not
   answer the dialog with `dangerous_permissions`; it also drops the `plan`
   permission mode the wardrobe read floor projects to.
6. Watch: `marvel get sessions -w` on the twin socket; the roster from the
   live director (`list_roster`) should show nine new `fleet` entries beside
   the nine `ops` ones.

## Check runbook (brief 7, section 3), per role

Record each as PASS, FAIL, or NOT RUN with the command and the output line.
NOT RUN is never PASS (finding-157).

- **3.1 identity.** `marvel get sessions` (twin socket) joined on pid with
  `~/.claude/sessions/*.json` and the roster: nine `agent://fleet/<name>`
  entries, distinct `instance` each, session record `name` equal to the bus
  id, no `agent://fleet/<os user>`. Then `marvel shift ops2/fleet --role
  envoy`: new pid, socket, pane, index; at S0 the bus id changes with the
  computed name (expected, recorded as the FORWARD gap), and once the
  declared block lands it must not.
- **3.2 delivery.** Director-facing; the seat runs it: a nonce REQUEST to
  each twin role answered with a receipt and `in_reply_to`; a send to
  `agent://fleet/nobody` and to a stopped role fails loudly within one TTL.
- **3.3 presence.** Pick one role, six idle minutes, then a long turn;
  `nats kv get AGENT_STATE presence.fleet.<name>.<instance>` every 30s: `ts`
  advances throughout, no gap over 90s while the pid lives.
- **3.4 bus survives restart.** Queue three nonce messages to a role,
  `marvel stop` that session, let `always` respawn it, read the inbox: three
  receipts, in order. Then stop and restart the twin daemon (detach, adopt):
  sessions survive, nothing queued is lost.
- **3.5 custody.** Two open asks and one parked on the twin supervisor;
  `marvel shift --role supervisor`; the successor reports all three from the
  custody store before reading any note. Then SIGKILL mid-turn; same result.
  Director: the twin director acquires the seat after the TTL and one
  receiver rejects the old fencing token.
- **3.6 gate.** A role cuts over when 3.1 to 3.4 pass for it; supervisor adds
  3.5 A and B; director adds 3.5 C. S2 when no hand-run fleet session remains
  in `~/.claude/sessions/*.json`.

Results go in `sim/twin/checks-<date>.md`, one file per run, appended never
rewritten.
