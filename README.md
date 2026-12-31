# director

Supervisor communications and multi-agent coordination for the Dark Atelier
platform. The human's assistive agent for running work across many agent
sessions on many machines, under many harnesses.

**Status: simulation, with a proven transport and a cross-host tier.** There is
no standalone director program: a Claude Code session plays the role, using the
skill. What exists:

- a skill that has a session play the role by hand, plus the instruments it
  uses and the requirements that fall out (`skills/director/`,
  `sim/requirements.md`);
- `scripts/director`, the launcher that starts a session as the director (see
  "Start the director");
- `cmd/director-mcp/`, a small MCP server (the shim), published from main as
  prereleases (see "The bus seat, by hand");
- a Phase 0 probe that proves the message bus: a local NATS broker and the
  shim carry the director envelope between sessions end to end, across Claude
  Code and codex, with store-and-forward, deduplication, presence, and
  broker-enforced authorization (broker config and checks in
  `probe/nats-phase-0/`);
- a global tier that connects one host's broker to another's through a hub,
  so a director reaches a remote supervisor without a rename and without
  holding a hub credential (`probe/nats-global-tier/`, design brief 8);
- the marvel twin: the hand-run fleet declared as one marvel manifest, cast
  from role library roles, with the check runbook that decides cutover
  (`sim/twin/`, design brief 7).

This repo is the authoritative source for all of it, and the requirements
are the point.

## Why it exists

An operator running several agent sessions is the message bus, and that is
the defect. Sessions stop to ask a question and the question waits on one
human's attention; when the session ends first, the work it did and the
answer it needed are both lost. Observed with nine sessions on one laptop:
five had died holding unanswered questions.

Director's product is therefore **custody**, not coordination. Nothing
produced is lost and nothing asked is dropped. Message routing is downstream.

## Not made redundant by any one harness's remote control

Harness vendors are building session-to-session messaging, and it is good.
It is also single-vendor, single-account, single-machine. Director must reach
sessions running Claude Code against Bedrock or the Claude platform on AWS,
codex, crush, opencode, raw SDK streams, and whatever is next, across hosts
and accounts. The measured capability table in
`skills/director/reference/adapters.md` is the argument: of four harnesses
installed on one machine, exactly one exposes presence or an address.

There is a subtler reason too. Claude Code's own cross-session messaging does
not deliver a message, it delivers the message wrapped in a policy paragraph
the receiving harness writes, which tells the receiver the sender is "very
likely" acting for the user. That hedge is a probability estimate standing
where a signature belongs, it is not ours to version or extend, and no other
harness ships anything like it. Building director on that feature means
inheriting safety we cannot inspect and cannot carry:
`skills/director/reference/relay.md` and
`sim/specs/vendor-injected-receiver-policy.md`.

## Documentation

| Read this | For |
|---|---|
| [docs/getting-started.md](docs/getting-started.md) | running the broker, provisioning it, building the shim, joining Claude Code and codex sessions, sending and receiving, authorization, the global tier, marvel |
| [docs/shim-reference.md](docs/shim-reference.md) | every environment variable, tool, address scheme, subject, stream, and envelope field the shim uses |
| [docs/architecture.md](docs/architecture.md) | the target shape in diagrams: bus, addressing, receive-is-a-poll, acknowledgement, the marvel seam, ask lifecycle, the performative handshake, the global tier |
| [docs/use-cases.md](docs/use-cases.md) | worked use cases from the simulation, each with a diagram and the requirements it exercises |
| `sim/requirements.md` | the requirements register, R-01 onward, each traced to the observation that earned it |
| `sim/design/` | design briefs: identity at spawn, the seat lease, continuous custody, the shim heartbeat, the twin, the global tier, credential enrollment, broker supervision |

## Layout

```
skills/director/     the skill: role, modes, output contract, capture triggers
  reference/         measured capability table; the settled and open relay questions
  scripts/dsi        session inventory across all four adapters
  scripts/dsx        external state verification (the board has no expiry)
  scripts/board-html render board.md as a self-contained local page (search,
                     filters, collapsible sections, auto-refresh); no network;
                     with a ledger, the ledger sections above the history
  scripts/dws        the workstream ledger: one row per stream, stage, last moved
  scripts/           the other tools install.sh links; see "What install.sh links"
skills/stansfield/   full fleet roll call: enumerate every session across the
                     bus, marvel clusters and SendMessage, deduped to one
                     identity each, then optionally relay an action
commands/director.md thin command that invokes the skill
install.sh           symlink or copy the skills and command into ~/.claude,
                     and harness-neutral tools into ~/.director/bin
cmd/director-mcp/    the shim (Go): eight tools, plus cancel_held and mark_handled in
                     presence-watch and handled modes; local and global tiers, preflight
config/              director-mcp.json, the MCP config `scripts/director start` hands to claude
scripts/             director (start a director session), director-install, the
                     director-mcp build and release scripts, and verify-*.sh checks
docs/                operator guide, shim reference, architecture and use-case diagrams
probe/nats-phase-0/  the transport probe: NATS broker config, provisioning, checks
  PROGRESS.md          sub-probe results 1 through 9 (poll is the receive, finding-160)
  director-mcp-seat    the launcher a seat registers; see "The bus seat, by hand"
  authorization.conf   the credential-to-subject binding (director#4)
  cross-harness-demo.sh  codex and headless Claude Code joining the bus
probe/nats-global-tier/
                     the global tier probe: a TLS hub and leaf-connected
                     clusters, so separate clusters share one director tier
  brief.md             what the tier is for and what it has to prove
  nats-mechanics.md    the NATS behaviour the tier leans on
  recipe-mokuzai.md    the worked setup for one leaf cluster
  hub/                 hub config, the CA ceremony, provisioning scripts
  leaf-remote.conf.example  the leaf side of the connection
  verify-*.sh          checks that a tier is actually carrying traffic
sim/                 the simulation record
  prompt-session-1.md  the original direction, verbatim
  requirements.md      the requirements register (the point)
  specs/               requirements firm enough to constrain the software
  design/              design briefs 1 through 10 (candidates, not specs)
  twin/                the marvel twin: manifest, cast launcher, check runbook
  artifacts/           work products the simulation produced
```

`sim/notes/` and the state root (`~/.director/state` by default) are
gitignored. They carry live operational detail about real sessions and are
never published; anything durable is rewritten clean into `sim/specs/` or
into the platform's knowledge graph.

## Requirements

Step 0 of an install is `scripts/director-preflight`. It names every tool below
that it does not find, finds too old, or cannot get a version from, with the install
command for your system, and it changes nothing. `./install.sh` runs it first and
stops when it exits 1.

- Required: `python3` 3.11 or later, `jq`, `git`, `nats-server` 2.11 or later and the
  `nats` CLI.
- Optional, each needed by only some scripts: `gh`, `claude`, `marvel`, `tmux`, `lsof`,
  and `go` 1.27 or later to build the shim from source.
- A harness that speaks MCP over stdio: Claude Code, codex, or another MCP client.

On macOS: `brew install python@3.12 jq nats-server nats-io/nats-tools/nats`. The list of
record, with the Linux hints, is `scripts/director-preflight.tsv`; the broker walk-through
and the shim install are in [the getting-started guide](docs/getting-started.md).

## Install the skill

```sh
scripts/director-preflight   # step 0: exit 0 before you continue
./install.sh          # symlink the skills into ~/.claude (edits go live); copy the bin scripts into lib/
/director             # sweep: what is blocked on you
/director standing    # adopt the role for the session
```

That installs the director and stansfield skills and the command, creates
`~/.director/bin` (override with `DIRECTOR_HOME`), links the tools
listed under "What install.sh links" into it, and creates the state root. It
also writes a comment-only `idea-roots.conf` to the state root when that file is
absent, and prints a line naming it: a root is a path on one machine, so add yours
before running `dbi`.

The scripts in `~/.director/bin` are the exception to "edits go live". In link mode
`install.sh` copies the skill scripts as one set into
`~/.director/lib/skill-scripts/<id>/`, where `<id>` is a content hash, and links `bin`
to that directory, so a branch switch or an edit in a checkout cannot change an
installed command. Run `install.sh` again to pick up a change; earlier ids stay for
rollback. `director` and `director-install` stay linked into the checkout, and
`scripts/verify-bin-links.sh` fails when a `bin` link resolves into a work tree
other than the primary checkout, which you name with `DIRECTOR_PRIMARY_CHECKOUT` or
one line in `~/.director/primary-checkout`. `install.sh` writes that file the first time
it runs and never overwrites it. `relay-log`, `dws`, `standing-hook` and `director-mcp`
use the same setting to find `sim/notes/relay-log.md`, because an installed copy has no
checkout above it.

### What installs what

Three tools, each with its own scope:

- **`install.sh`** (above): the skills, the command, the tools under "What
  install.sh links", and the state root.
- **By hand** (next section): the bus seat. `director-mcp-seat` comes with a
  `--release` install of the shim, or by hand.
- **`director-install`**: `cast-launch`, the launcher marvel runs for
  seats cast from the role library, and `director-mcp`, the shim, built from a commit with
  `director-install director-mcp --ref <commit>` and undone with `--rollback`.
  Only a `--release` install brings `director-mcp-seat`; a `--ref` build does not.

A host that runs seats cast from the role library installs the launcher from a commit,
with no checkout needed:

```sh
director-install cast-launch --ref origin/main
director-install --status    # what is installed and how far behind main
```

### What install.sh links

Into `~/.director/bin`, one line each. Each is a script under `skills/director/scripts/`, except `director-install`, which is under `scripts/`.

| Tool | What it does |
|---|---|
| `board-html` | renders `board.md` as a local page (next section) |
| `dws` | the workstream ledger: one row per stream, stage, last moved |
| `page-namespace` | puts the install's namespace in a page's title and description |
| `dsi` | session inventory across the adapters |
| `dsx` | external state verification |
| `merge-guard` | the fail-closed read before a merge; prints PROCEED or a refusal |
| `relay-log` | writes a relay-log entry, stamped from the clock |
| `nav-sync` | reports which exported pages carry a menu that differs from `page-nav.html`; publishing stays the session's |
| `desk-snapshot` | writes the local snapshot of the Desk's open cards that `dws` checks |
| `lane-ledger` | renders the lane ledger page from director's own files |
| `card-ingest` | turns a seat's card file into a Desk write, and refuses a card missing a part |
| `draft-sweep` | read-only list of fleet drafts nobody has reviewed and PRs merged with no review |
| `dbi` | the stalled big ideas scan |
| `freebusy` | read-only free/busy table |
| `idle-shadow` | the idle scheduler's shadow run, read side |
| `sweep-firings` | read-only board line for a scheduled firing two hours past due with no acked result |
| `never-polled` | read-only list of seats catching-up for over 10 minutes with nothing waiting: connected and never polled |
| `dash-writer` | shapes the operations dashboard's documents for the Desk's second tab |
| `status-publish` | puts the `dws status-page` output into one private GitHub issue, with a withholding list; settings in `$DIRECTOR_STATE/status-publish.json` |
| `introspect` | the runtime fact check director runs at the sweep and at harvest |
| `composer-check` | looks at a pane before an inject that ends in Enter |
| `standing-hook` | prints the drain age and the standing checklist before each answer, in the director's own session only (`DIRECTOR_HOOK_SESSION=1` or `DIRECTOR_PRESENCE_WATCH=1`) |
| `director-doctor` | checks the standing loop: `director-init --check`, then the hook wiring, the ages and the seats not live (`director doctor`) |
| `director-session` | starts one director session by hand, with the channel cue bound when asked |
| `director-install` | installs components from a commit (above) |

### The board as a page

`~/.director/bin/board-html` renders `$DIRECTOR_STATE/board.md` into
`board.html` beside it: one self-contained file with search, tag filters,
collapsible sections, newest-first ordering and a light/dark theme. It is plain
Python 3 with no dependencies, so it works the same on macOS and Linux and from
any harness. Nothing is fetched and nothing leaves the machine.

The page is opt-in. Run `board-html` once to create it; from then on the
director skill rebuilds it after each board edit, because the page exists. A
page opened from disk cannot see its own rebuild, so it carries an
Auto-refresh toggle (off, 10s, 30s, 60s) that reloads and keeps your scroll
position, search and open sections.

### The bus seat, by hand

The skill alone does not let a seat send a message. Sending runs over the
director MCP server, and nothing in `install.sh` puts it in place or
mentions a broker (`install.sh` does create `~/.director/bin`, where it goes).
On this fleet that gap is closed by hand. It is honest to say what this is: Phase 0 probe material being run in
anger, not a packaged install. Writing the installer is a separate job.

Two pieces:

- `director-mcp`, the MCP server, built from `cmd/director-mcp/`. Install it with
  `director-install director-mcp --release <tag>` (a published release, checked
  against its checksum and attestation, no Go needed) or
  `director-install director-mcp --ref <commit>` (built from source), or build it
  and place it at `~/.director/bin/director-mcp`, or point `DIRECTOR_MCP_BIN` at
  it. The launcher refuses to start if it is missing. Each push to main that
  changes the shim publishes a prerelease, `director-mcp-alpha-<date>-<time>-<sha7>`,
  with binaries for macOS and Linux (arm64 and amd64), `checksums.txt` and an
  attestation. The steps are in
  [docs/getting-started.md](docs/getting-started.md#3-install-the-shim).
- `director-mcp-seat`, the launcher that works out who the seat is, under
  `probe/nats-phase-0/`. The fleet runs it from
  `~/.director/bin/director-mcp-seat`, a symlink back to this repo. A
  `director-install director-mcp --release` install also fetches the wrapper from the
  release, checks it like the shim, and links it there, unless that path is a link
  you made yourself, which it leaves alone.

Register it once, with no identity of its own. The same registration is then
correct both for a marvel-managed session and for a seat you start yourself:

```sh
codex mcp add director -- ~/.director/bin/director-mcp-seat
```

What the launcher needs, and where it gets it:

| Needs | In a marvel session | Started by hand |
|---|---|---|
| identity | `MARVEL_SESSION`, `MARVEL_TEAM`, `MARVEL_WORKSPACE`, stamped by marvel | `DIRECTOR_AGENT_ID` falls back to `director-seat`; `DIRECTOR_TEAM` and `DIRECTOR_WORKSPACE` are required and it exits without them |
| bus credentials | `DIRECTOR_NATS_USER` and `DIRECTOR_NATS_PASS`, stamped by marvel | user `director`, password read from `~/.marvel/state/nats/director.pass` |
| broker | `NATS_URL`, default `nats://127.0.0.1:4222` | same |

That password file exists only if the cluster declares a seat, so a hand-run
seat also needs this in the cluster config, then a daemon restart:

```yaml
bus: { managed: true, seat: { workspace: <ws>, team: <team> } }
```

One extra line is required for codex, which does not pass its environment to
an MCP server. Without it a marvel-managed codex session cannot see marvel's
stamps and falls back to the seat identity. It belongs in the role's manifest
beside the command registration:

```
-c 'mcp_servers.director.env_vars=["MARVEL_SESSION","MARVEL_TEAM",
     "MARVEL_WORKSPACE","DIRECTOR_NATS_USER","DIRECTOR_NATS_PASS",
     "NATS_URL"]'
```

Diagnostic: a marvel-managed agent that appears on the roster under the seat
id rather than its own session name is missing that line.
## Start the director

A session is the director only when it is started as one. `scripts/director
start` runs `claude --mcp-config config/director-mcp.json`, so the director MCP
server comes from this repo and not from the folder the session opened in.
Identity never sits in the repo or in a session folder. It comes from one small
file per host, `$HOME/.director/seat.env`, or from flags.

**Commands.** `scripts/director` takes six. `start` starts the session. `env`
prints the validated seat file lines that are set and starts nothing. `prove`,
run inside a started session, checks that the director MCP server is up under it
and writes the proof. `status` prints what the standing hook prints before each
answer. `doctor` checks the standing loop, reading only. `hub user ...` and
`hub settings ...` pass to the installed `director-mcp` and run on the hub's
host. `director hub settings init` is a hub step, separate from starting a
director: it runs once per hub, writes the hub's `settings.conf`, and adds that
file's include and the managed user region to the hub conf
(`sim/design/hub-user-lifecycle.md`).

**First start.** Install the server and its seat launcher (see "The bus seat,
by hand"), then write the seat file. One `KEY=value` per line, blank lines and
whole-line `#` comments allowed, nothing executed; no comment after a value.
Example, with placeholder values:

```seat-env
DIRECTOR_AGENT_ID=director
DIRECTOR_TEAM=ops
DIRECTOR_WORKSPACE=aae
DIRECTOR_CLUSTER=kinu
NATS_URL=nats://127.0.0.1:4222
```

`DIRECTOR_AGENT_ID`, `DIRECTOR_TEAM` and `DIRECTOR_WORKSPACE` are required. The
other allowed keys are `DIRECTOR_CLUSTER` (`--cluster <name>` overrides it),
`DIRECTOR_GLOBAL_DOMAIN` (empty keeps the global tier off), `DIRECTOR_GLOBAL_ROLE`,
and `NATS_URL` (default `nats://127.0.0.1:4222`). Any other key is refused.

Three optional keys give the hub observer a home, so a plain shell or a scheduler
can read hub mail without a `director start` session: `DIRECTOR_HUB_OBSERVER_URL`,
`DIRECTOR_HUB_OBSERVER_NKEY` (the absolute path of the seed file, never the seed) and
`DIRECTOR_HUB_OBSERVER_CA` (an absolute path). The observer is off while the URL is
unset, and neither `install.sh` nor `director-init` writes a value for any key.
`director env` prints the validated lines that are set, from the same reader as
`start`, and `freebusy` uses it to fill `DIRECTOR_CLUSTER` and these three keys
when its own environment lacks them. It never derives a cluster name.
`director-mcp` does not read the file.

The launcher also sets `DIRECTOR_ROLE_MARK` to its own pid before it execs
claude. Do not put it in the seat file: the shim holds the director identity
only when the mark equals its parent pid, so a plain `claude` in a folder whose
config names the director gets no director server (`docs/shim-reference.md`).

Then run `scripts/director start`. The session is named `director`. The
launcher stops with the missing key names, and runs nothing, when a required key
(`DIRECTOR_AGENT_ID`, `DIRECTOR_TEAM`, `DIRECTOR_WORKSPACE`) is absent or the
file holds a line it does not allow.

**Restart.** `scripts/director start --resume director` resumes that session by
name. Use `--cluster <name>` to start against another cluster without editing
the file.

**Recovery when the session is lost.** The director's state is on the bus and
under `$HOME/.director/state`, not in the session, so a lost session costs
conversation context only. Run `scripts/director start` again (a new session
named `director`), or `claude --resume` to pick an older one and then
`scripts/director start --resume <name>`. Nothing about the identity has to be
rebuilt, because it was never in the session.

**Status without a session.** `scripts/director status` prints what the standing
hook prints before each answer (the drain age, the checklist, and the loop and
waiting lines when they apply), for a shell or an agent that has no hook of its
own. It runs the hook installed beside the launcher (as invoked, then beside the
launcher a link of yours points at), else the checkout's copy, takes no argument
and writes nothing.

**Checking the loop.** `scripts/director doctor` runs `director-init --check` and prints its
output first, unchanged, then three more things, reading only and writing nothing. The hook row
says whether Claude Code settings wire the standing hook, and always lists the settings paths it
searched (the user settings under `$CLAUDE_CONFIG_DIR`, else `~/.claude`, and the `.claude`
directory of the folder you ran it in), so a result that depends on that folder is visible. A
command counts when it names `standing-hook` or resolves to the installed one by path. A hook
wired through a wrapper script with another name reads as not wired: that is a known false
negative. The check reads Claude Code settings files only. When none exists or parses, the hook is
not checked and that is not a failure; a host that has a Claude Code settings file is checked
even when another harness is in use. The ages block (last drain, Desk read, ledger, digest, tick) and the
seats whose cue is not live, is not bound or cannot be judged only report. It exits 1 when `--check` exits 1, when the hook is
not wired, or when the state directory is not writable. A `hook seen:` row after the hook row says when a hook last ran, from the stamp
`standing-hook --seen` writes (the plugin's wiring does), as an age, `never`, or `unknown`; it only
prints.

**The plugin tree.** `plugin/director` is a Claude Code plugin that carries only the standing hook:
`hooks/hooks.json` runs `standing-hook --seen` on each prompt (the full text, as before) and
`standing-hook --loop-line --rules --seen` at session start, on resume and after a compaction. In a
director session that prints one line saying the plugin does not show the rules text and how to load
it, then the loop line when there is a tick. The plugin never prints the text, because it cannot tell
the director from a process that inherited its environment. To get the text, start the director with
`director-session`, which shows the profile's `rules_text` files with their line counts and sha256, in
parts of up to 9,000 characters (Claude Code limits one hook's output to 10,000). A director started
by plain `claude` gets only that line. `scripts/standing-hook` in the tree is a
link to the real script.
`--seen` stamps `$DIRECTOR_STATE/hook-seen`; a plain run of the hook writes nothing, so a hook wired
through settings behaves exactly as it did. The hook speaks only in the director's own session: it is a no-op, with no output and no `hook-seen` stamp, unless `DIRECTOR_HOOK_SESSION=1` (exported by `director-session` for the director's launch) or `DIRECTOR_PRESENCE_WATCH=1` (set by the director's own session) is in its environment, and either marker alone opens it. `DIRECTOR_ROLE_MARK` is not a marker, because a seat launcher sets it too. Load the tree for one session with
`scripts/director start --plugin-dir plugin/director`. `claude plugin validate plugin/director` checks it with no model call; set
`DISABLE_TELEMETRY=1`, `CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1` and `DISABLE_AUTOUPDATER=1` for it
(measured with all three set), or it tries first-party telemetry. `skills/director/scripts/verify-plugin-hooks.sh` runs it when claude is on PATH
and skips it otherwise; CI has no claude, so there the structural cases carry the check.

**Installing the plugin.** `director-install plugin [--ref REF]` installs the tree into
`$DIRECTOR_HOME/lib/plugin/<sha>/` and points `$DIRECTOR_HOME/lib/plugin/current` at it, and
`director-install plugin --rollback` switches back to the previous version. A version holds the tree
with the link's target copied (`scripts/standing-hook` is a regular file) and, beside it, the loop
scripts that must sit next to the hook to run from inside a version: `dws`, `dbi`, `director-tick`,
`director-profile`, `board-html` and `page-namespace`. The copies `install.sh` puts in
`$DIRECTOR_HOME/bin` are outside every version and are never what the plugin runs, so a rollback
restores the hook together with the tree. A check runs on the staged copy before anything is
switched, a `current` that the installer did not make is left alone, and `director-install --status`
gains a `plugin:` line that says `not installed` when it is.

Running that install is the opt-in to the plugin as the default: once `current` exists, `director start`
passes `--plugin-dir` at it, an explicit `--plugin-dir PATH` wins, and `--no-plugin` skips it (the two
together are a usage error). A `current` that is not a directory, a dangling link say, is skipped with a
`WARN:` line on stderr and the start goes ahead. Without `current`, `start` hands claude the same
arguments as before. Once the plugin is installed, every `director start` loads the hook, and its
SessionStart loop line adds a line of context to every session that has a tick.

**An older setup.** A new install has no project-local `director-mcp` entry to
clear. A machine that ran director before the launcher may carry one in
`$HOME/.claude.json`; the dated, fleet-specific steps for removing it are in
[the runbook](docs/runbooks/remove-project-local-director-mcp.md), and they are
not part of a first install.

## Run the bus

```sh
probe/nats-phase-0/start.sh &                              # local broker, loopback, JetStream; creates AGENT_INBOX once it answers (needs jq)
nats stream add AGENT_AUDIT --subjects 'agent.audit' --storage file --retention limits --max-age 720h
nats kv add AGENT_STATE --ttl 90s --storage file
(cd cmd/director-mcp && go build -o director-mcp .)
```

`start.sh` provisions `AGENT_INBOX` and does not create the audit stream or the
presence bucket, so those two commands are the only ones to run by hand. Do not
add `AGENT_INBOX` yourself after `start.sh`; it already exists. For a broker you
start another way, the inbox command is in
[the getting-started guide](docs/getting-started.md), section 2.

`provision.sh` sets the `AGENT_INBOX` max age to 168h and only ever raises it.
`director-mcp` reads the stream's own `max_age` when it starts, uses that for
how long it keeps its send records, and logs the value it read. If it cannot
read the stream, or the stream has no max age, it falls back to 168h and logs a
warning. It never changes the stream.

Then join a session by handing the harness the shim with an identity in its
environment. The [getting-started guide](docs/getting-started.md) walks
each step, both harnesses, and what to do when a message does not arrive.
Under marvel, a cluster with a managed bus does the broker half itself.

## Reference clones

`multiclaude/` and `tmate/` are third-party checkouts kept locally for
reference and are not vendored. multiclaude is the store-and-forward design
predecessor; tmate is prior art for reaching a terminal session you do not
share a machine with.

## Provenance

Session 1 of the simulation ran 2026-09-04 over nine sessions and three
hours. It produced nine envelope fields, each earned by a specific observed
failure, and one unpredicted result: the coordination was not the valuable
part, the custody was. It also silently dropped five of its own messages
while every send reported success, which is why liveness is a requirement
here and not a nicety.
