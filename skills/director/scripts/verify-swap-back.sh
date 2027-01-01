#!/usr/bin/env bash
# Prove swap-back (aae-orc-5cgtl): after marvel says an account's window reset, propose once that
# the seats which belong on that account move back to it.
#
# The contract these cases fix:
#   - swap-back reads `marvel config list`, then per cluster
#     `marvel events --kind account.window-reset -n 0 --cluster C` and
#     `marvel get sessions -o json --cluster C`. It sends nothing and changes no login.
#   - the preferred-login table is SWAP_BACK_TABLE, else $DIRECTOR_STATE/preferred-logins.yaml
#   - each proposal is a file under $DIRECTOR_STATE/swap-back/proposals/, named on stdout as
#     "- PROPOSAL <path>"; anything it could not read is a "- GAP ..." line
#   - what was proposed is kept under $DIRECTOR_STATE/swap-back/, so a reset is proposed once
#   - director-tick runs it as step swap_back
# Run conditions: env -i with a scratch HOME and DIRECTOR_STATE, marvel a fake, no network, no bus.
# Every account, cluster, team and seat here is made up.
#
# Usage: skills/director/scripts/verify-swap-back.sh   Exit nonzero on any miss.
# SWAP_BACK_BIN and DIRECTOR_TICK_BIN point the suite at another build.
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
SWAP="${SWAP_BACK_BIN:-$here/swap-back}"
TICK="${DIRECTOR_TICK_BIN:-$here/director-tick}"
PY="$(command -v python3 || true)"
[[ -n "$PY" ]] || { echo "python3 not on PATH"; exit 2; }

root="$(cd "$(mktemp -d "${TMPDIR:-/tmp}/swap-back.XXXXXX")" && pwd -P)"
trap 'chmod -R u+w "$root"; rm -rf "$root"' EXIT
pass=0; fail=0
ok()  { echo "PASS $1"; pass=$((pass+1)); }
bad() { echo "FAIL $1${2:+ -- $2}"; fail=$((fail+1)); }
# check NAME CONDITION...: PASS when the command succeeds.
check() { local name="$1"; shift; if "$@"; then ok "$name"; else bad "$name" "$(head -c 300 "$root/out" 2>/dev/null | tr '\n' '|')"; fi; }

bin="$root/bin"; mkdir -p "$bin"
cat >"$bin/marvel" <<'EOF'
#!/bin/sh
echo "$*" >>"$FIX/calls"
c=""; prev=""
for a in "$@"; do [ "$prev" = --cluster ] && c="$a"; prev="$a"; done
case "$1 $2" in
  "config list") cat "$FIX/config.list" ;;
  events\ *) [ -e "$FIX/events.$c.fail" ] && { echo "Error: dial: refused" >&2; exit 1; }; cat "$FIX/events.$c" 2>/dev/null; exit 0 ;;
  "get sessions") [ -e "$FIX/sessions.$c.fail" ] && { echo "Error: dial: refused" >&2; exit 1; }; cat "$FIX/sessions.$c" 2>/dev/null || echo '[]' ;;
  *) echo "unexpected marvel call: $*" >&2; exit 9 ;;
esac
EOF
chmod +x "$bin/marvel"

SECRET=zz-made-up-token-zz
# seat CLUSTER NAME TEAM ROLE HARNESS LOGIN: append one session. LOGIN "-" means unset.
seat() {
  "$PY" -I - "$FIX/sessions.$1" "$2" "$3" "$4" "$5" "$6" "$SECRET" <<'PY'
import json, os, sys
path, name, team, role, harness, login, secret = sys.argv[1:8]
rows = json.load(open(path)) if os.path.exists(path) else []
s = {"Workspace": "w1", "Name": name, "Team": team, "Role": role,
     "Runtime": {"Name": harness, "Env": {"MADE_UP_TOKEN": secret}}}
if login != "-":
    if harness == "claude":
        s["Runtime"]["Env"]["CLAUDE_CONFIG_DIR"] = login
    else:
        s["account_home"] = login
rows.append(s)
json.dump(rows, open(path, "w"))
PY
}
# row CLUSTER TEAM ROLE HARNESS PREFERRED: append one table row.
row() {
  printf '  - {cluster: %s, workspace: w1, team: %s, role: %s, harness: %s, observed_home: "x", preferred_home: "%s", status: proposed}  # note\n' \
    "$1" "$2" "$3" "$4" "$5" >>"$DIRECTOR/preferred-logins.yaml"
}
ev() { # CLUSTER MESSAGE: append one reset event line in marvel's text form
  [[ -s "$FIX/events.$1" ]] || printf 'TIME      SEV   KIND                  SESSION  MESSAGE\n' >"$FIX/events.$1"
  printf '10:00:00  info  account.window-reset           %s\n' "$2" >>"$FIX/events.$1"
}
ALPHA=/Users/u1/.claude-acct/alpha
BETA=/Users/u1/.claude-acct/beta
by_time() { echo "account claude default - $1: five_hour window reset at $2"; }

n=0
# world: a fresh scratch world with one cluster "north" and its table header.
world() {
  n=$((n+1)); FIX="$root/w$n/fix"; DIRECTOR="$root/w$n/state"; H="$root/w$n/home"
  mkdir -p "$FIX" "$DIRECTOR/team-swaps" "$H"
  : >"$FIX/calls"
  printf '     NAME   ADDRESS   IDENTITY\n*    north  /x/sock   -\n' >"$FIX/config.list"
  printf 'version: 1\nroles:\n' >"$DIRECTOR/preferred-logins.yaml"
}
add_south() { printf '     south  mrvl://x  /x/key\n' >>"$FIX/config.list"; }
run() { # run swap-back; stdout and stderr in $root/out, status in rc
  rc=0
  env -i HOME="$H" PATH="$bin:/usr/bin:/bin:$(dirname "$PY")" TMPDIR="$root" FIX="$FIX" DIRECTOR_STATE="$DIRECTOR" \
    PYTHONDONTWRITEBYTECODE=1 "$SWAP" "$@" >"$root/out" 2>&1 || rc=$?
}
count() { grep -c '^- PROPOSAL ' "$root/out" || true; }
proposal() { local p; p="$(sed -n 's/^- PROPOSAL //p' "$root/out" | head -1)"; [[ -n "$p" && -f "$p" ]] && cat "$p"; return 0; }
has() { grep -qF -- "$1" <<<"$2"; }
lacks() { ! grep -qF -- "$1" <<<"$2"; }
# section TITLE TEXT: the "- " lines under the heading TITLE.
section() { awk -v t="$1" '$0==t{on=1;next} on && /^[^- ]/{on=0} on && /^- /' <<<"$2"; }

# The usual world: a recorded swap-out of team red from alpha to beta on north.
swapped() {
  world
  row north red builder claude "~/.claude-acct/alpha"
  row north blue builder claude "~/.claude-acct/beta"
  seat north red-1 red builder claude "$BETA"
  seat north blue-1 blue builder claude "$BETA"
  : >"$DIRECTOR/team-swaps/team-swap-north-w1-red-20260101-0000-before.md"
  : >"$DIRECTOR/team-swaps/team-swap-north-w1-red-20260102-0000-before.md"
  : >"$DIRECTOR/team-swaps/team-swap-north-w1-red-ent-20260103-0000-before.md"
}

# 1. no event, no proposal
swapped
run
check "1 no event: runs and reads the events" eval '[[ $rc == 0 ]] && grep -q "events --kind account.window-reset" "$FIX/calls"'
check "1 no event: no proposal" eval '[[ $rc == 0 && "$(count)" == 0 ]]'

# 2. a reset with a recorded swap-out: one proposal naming the pair and the record
swapped
ev north "$(by_time "$ALPHA" 2026-01-05T11:00:00Z)"
run
text="$(proposal)"; back="$(section "Move back:" "$text")"
check "2 one proposal" eval '[[ $rc == 0 && "$(count)" == 1 ]]'
check "2 names the seat and the pair" has "north w1/red-1 (red builder): on ~/.claude-acct/beta, preferred ~/.claude-acct/alpha" "$back"
check "2 names the newest record of that team" has "before record: $DIRECTOR/team-swaps/team-swap-north-w1-red-20260102-0000-before.md" "$text"
check "2 says a restarted daemon loses events" has "restarted" "$text"
check "2 says the login is what marvel recorded" has "marvel recorded" "$text"

# 3. the same event again, in a new process: nothing more
run
check "3 repeated event: no second proposal" eval '[[ $rc == 0 && "$(count)" == 0 && -n "$(ls "$DIRECTOR/swap-back/proposals" 2>/dev/null)" ]]'

# 3b. a reset a second later across a minute boundary is the same reset; five hours later is not
swapped
ev north "$(by_time "$ALPHA" 2026-01-05T10:59:59Z)"
run; first="$(count)"
: >"$FIX/events.north"; ev north "$(by_time "$ALPHA" 2026-01-05T11:00:00Z)"
run
check "3b one second across a minute is one reset" eval '[[ "$first" == 1 && "$(count)" == 0 && $rc == 0 ]]'
: >"$FIX/events.north"; ev north "$(by_time "$ALPHA" 2026-01-05T16:00:00Z)"
run
check "3b the next window's reset is a new one" eval '[[ "$(count)" == 1 ]]'

# 3c. the other two message forms are read
swapped
ev north "account claude default - $ALPHA: seven_day window reset, now resets 2026-01-12T11:00:00Z"
run
check "3c reading form proposes" eval '[[ "$(count)" == 1 ]]'
swapped
ev north "account made-up (claude default - $ALPHA): weekly window reset at 2026-01-05T11:00:00Z by its declared schedule"
run
check "3c schedule form proposes" eval '[[ "$(count)" == 1 ]]'

# 4 and 5. a seat moved in place with no record; a seat already on its preferred login
world
row north green builder claude "~/.claude-acct/alpha"
row north green reader claude "~/.claude-acct/alpha"
row north blue builder claude "~/.claude-acct/beta"
row north grey builder claude "~/.claude-acct/alpha"
seat north green-1 green builder claude "$BETA"
seat north green-2 green reader claude "$ALPHA"
seat north blue-1 blue builder claude -
seat north grey-1 grey builder claude -
ev north "$(by_time "$ALPHA" 2026-01-05T11:00:00Z)"
run
text="$(proposal)"; back="$(section "Move back:" "$text")"; rest="$(section "Also off their preferred login:" "$text")"
check "4 moved-in-place seat listed with current and preferred" has "w1/green-1 (green builder): on ~/.claude-acct/beta, preferred ~/.claude-acct/alpha" "$back"
check "4 an unset login reads as default" has "w1/grey-1 (grey builder): on default, preferred ~/.claude-acct/alpha" "$back"
check "4 a seat belonging elsewhere is in the second list only" eval 'has "w1/blue-1 " "$rest" && lacks "w1/blue-1 " "$back"'
check "5 a seat on its preferred login is not listed" eval '[[ -n "$text" ]] && lacks "w1/green-2" "$text"'
world
row north green reader claude "~/.claude-acct/alpha"
seat north green-2 green reader claude "$ALPHA"
ev north "$(by_time "$ALPHA" 2026-01-05T11:00:00Z)"
run
check "5b every seat preferred: runs, no proposal" eval '[[ $rc == 0 && "$(count)" == 0 ]] && grep -q "get sessions" "$FIX/calls"'

# 6. an unreadable cluster is a GAP and its seats are claimed neither way
swapped; add_south
row south red builder claude "~/.claude-acct/alpha"
: >"$FIX/sessions.south.fail"
ev north "$(by_time "$ALPHA" 2026-01-05T11:00:00Z)"
run
text="$(proposal)"
check "6 unread sessions print a GAP" eval '[[ $rc == 0 ]] && grep -q "^- GAP cluster south" "$root/out"'
check "6 the proposal carries the GAP and no seat of that cluster" eval 'has "GAP cluster south" "$text" && lacks "south w1/" "$text"'
swapped; add_south
: >"$FIX/events.south.fail"
run
check "6b unread events print a GAP" eval '[[ $rc == 0 ]] && grep -q "^- GAP cluster south" "$root/out"'

# 6c. a reset line in none of the three forms is a GAP, never skipped in silence
swapped
ev north "account claude default - $ALPHA: the window rolled over"
run
check "6c unknown reset line prints a GAP naming the cluster" eval '[[ $rc == 0 && "$(count)" == 0 ]] && grep -q "^- GAP cluster north" "$root/out"'

# 7. codex reads account_home; a role without a row is named as such
world
row north cx builder codex "~/.codex-acct/gamma"
seat north cx-1 cx builder codex /Users/u1/.codex-acct/delta
seat north new-1 new builder claude "$BETA"
ev north "account codex default - /Users/u1/.codex-acct/gamma: five_hour window reset at 2026-01-05T11:00:00Z"
run
text="$(proposal)"
check "7 codex login comes from account_home" has "w1/cx-1 (cx builder): on ~/.codex-acct/delta, preferred ~/.codex-acct/gamma" "$(section "Move back:" "$text")"
check "7 a role with no row is named" has "w1/new-1 (new builder): no preferred login recorded" "$text"

# 8. nothing else from a seat's environment is kept
check "8 no other env value in output or state" eval '[[ -n "$text" ]] && ! grep -rqF "$SECRET" "$root/out" "$DIRECTOR"'

# 10. one named folder is one account across clusters; the default folder is one per cluster
swapped; add_south
ev north "$(by_time "$ALPHA" 2026-01-05T11:00:00Z)"
run; first="$(count)"
ev south "$(by_time /home/u2/.claude-acct/alpha 2026-01-05T11:00:00Z)"
run
check "10 same named folder on another cluster, later pass: no second proposal" eval '[[ "$first" == 1 && "$(count)" == 0 && $rc == 0 ]]'
world; add_south
row north red builder claude default
row south red builder claude default
seat north red-1 red builder claude "$BETA"
seat south red-2 red builder claude "$BETA"
ev north "$(by_time default-home 2026-01-05T11:00:00Z)"
run; text="$(proposal)"; back="$(section "Move back:" "$text")"
check "10b a default-folder reset moves only that cluster's seats" eval 'has "north w1/red-1 " "$back" && lacks "south w1/red-2" "$back"'
ev south "$(by_time default-home 2026-01-05T11:00:00Z)"
run
check "10b the other cluster's default folder gets its own proposal" eval '[[ "$(count)" == 1 ]] && has "south w1/red-2 " "$(section "Move back:" "$(proposal)")"'

# 11. a state file that cannot be read or written: say so, exit nonzero, propose nothing
swapped
ev north "$(by_time "$ALPHA" 2026-01-05T11:00:00Z)"
mkdir -p "$DIRECTOR/swap-back"; printf 'not json' >"$DIRECTOR/swap-back/said.json"
run
check "11 unreadable state: nonzero, says so, no proposal" eval '[[ $rc != 0 && "$(count)" == 0 ]] && grep -qF said.json "$root/out"'
swapped
ev north "$(by_time "$ALPHA" 2026-01-05T11:00:00Z)"
mkdir -p "$DIRECTOR/swap-back"; chmod 500 "$DIRECTOR/swap-back"
run
check "11 unwritable state: nonzero, says so, no proposal" eval '[[ $rc != 0 && "$(count)" == 0 ]] && grep -qF said.json "$root/out"'

# 12. the help says what a proposal cannot know
world
run --help
check "12 help names both limits" eval '[[ $rc == 0 ]] && grep -q restarted "$root/out" && grep -q "marvel recorded" "$root/out"'

# 9. director-tick runs the step, and a failing step is a gap
tick() { # STUB_BODY: run a copy of director-tick beside a stub swap-back
  world; mkdir -p "$root/w$n/tick"
  cp "$TICK" "$root/w$n/tick/director-tick"
  printf '#!/bin/sh\necho ran >>"%s/ran"\n%s\n' "$root/w$n" "$1" >"$root/w$n/tick/swap-back"
  chmod +x "$root/w$n/tick/swap-back"
  env -i HOME="$H" PATH="/usr/bin:/bin:$(dirname "$PY")" TMPDIR="$root" DIRECTOR_STATE="$DIRECTOR" \
    PYTHONDONTWRITEBYTECODE=1 "$root/w$n/tick/director-tick" >"$root/out" 2>&1 || true
  status="$("$PY" -I -c 'import json,sys; print(json.load(open(sys.argv[1]))["steps"].get("swap_back",{}).get("status","absent"))' "$DIRECTOR/loop-status.json" 2>/dev/null || echo unread)"
}
tick "exit 0"
check "9 director-tick runs swap-back" eval '[[ -e "$root/w$n/ran" && "$status" == ok ]]'
tick "echo broken >&2; exit 3"
check "9 a failing swap-back is a gap" eval '[[ "$status" == gap ]]'
check "9 install.sh installs swap-back" grep -q 'scripts/swap-back"' "$here/../../../install.sh"
check "9 the sweep mode names swap-back" grep -q 'bin/swap-back' "$here/../SKILL.md"

echo "swap-back: $pass passed, $fail failed"
[[ "$fail" == 0 ]]
