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
#     in said.json there; a state file it cannot read or write is named, stops the run with a nonzero exit; proposals
#     written earlier in that run may already be there
#   - a proposal lists seats under "Seats that could move back:" and "Also off their preferred login:", and names a
#     swap record as "before record: <path>"
#   - a "now resets T" line says the window BEFORE T reset; the later "reset at T" line is another reset
#   - a reset counts as proposed only once its file is written, and not while the only seats it
#     could concern are on a cluster that was not read
#   - each harness has its own default folder; naming it (~/.claude, ~/.codex) is the same as default
#   - "no events" is what marvel prints for an empty list, and is not a GAP
#   - director-tick runs it as step swap_back and passes on its PROPOSAL and GAP lines, in its output
#     or in loop-status.json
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
[ -n "$c" ] && [ -e "$FIX/hang.$c" ] && exec sleep 30
case "$1 $2" in
  "config list") cat "$FIX/config.list" ;;
  events\ *) [ -e "$FIX/events.$c.fail" ] && { { [ -s "$FIX/events.$c.fail" ] && cat "$FIX/events.$c.fail" || echo "Error: dial: refused"; } >&2; exit 1; }; cat "$FIX/events.$c" 2>/dev/null; exit 0 ;;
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
    PYTHONDONTWRITEBYTECODE=1 ${LIMITS_ENV:-} "$SWAP" "$@" >"$root/out" 2>&1 || rc=$?
  cat "$FIX/calls" >>"$root/allcalls"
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
text="$(proposal)"; back="$(section "Seats that could move back:" "$text")"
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
text="$(proposal)"; back="$(section "Seats that could move back:" "$text")"; rest="$(section "Also off their preferred login:" "$text")"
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
check "7 codex login comes from account_home" has "w1/cx-1 (cx builder): on ~/.codex-acct/delta, preferred ~/.codex-acct/gamma" "$(section "Seats that could move back:" "$text")"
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
run; text="$(proposal)"; back="$(section "Seats that could move back:" "$text")"
check "10b a default-folder reset moves only that cluster's seats" eval 'has "north w1/red-1 " "$back" && lacks "south w1/red-2" "$back"'
ev south "$(by_time default-home 2026-01-05T11:00:00Z)"
run
check "10b the other cluster's default folder gets its own proposal" eval '[[ "$(count)" == 1 ]] && has "south w1/red-2 " "$(section "Seats that could move back:" "$(proposal)")"'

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

# 13. a "now resets T" line and the later "reset at T" line are two resets, not one
swapped
ev north "account claude default - $ALPHA: five_hour window reset, now resets 2026-01-05T16:00:00Z"
run; first="$(count)"
ev north "$(by_time "$ALPHA" 2026-01-05T16:00:00Z)"
run
check "13 the reset a reading line foretold is proposed when it comes" eval '[[ "$first" == 1 && "$(count)" == 1 && $rc == 0 ]]'

# 14. a proposal that could not be written is not marked as said
swapped
ev north "$(by_time "$ALPHA" 2026-01-05T11:00:00Z)"
mkdir -p "$DIRECTOR/swap-back/proposals"; chmod 500 "$DIRECTOR/swap-back/proposals"
run; first="$(count)"; firstrc=$rc
chmod 700 "$DIRECTOR/swap-back/proposals"
run
check "14 an unwritten proposal is nonzero and is made on the next run" eval '[[ "$first" == 0 && $firstrc != 0 && "$(count)" == 1 && $rc == 0 ]]'

# 15. table lines: one that cannot be read is a GAP and the others still count; a missing table is a GAP
swapped
printf '  - {cluster: north, workspace: w1, team: red, role: reader\n' >>"$DIRECTOR/preferred-logins.yaml"
ev north "$(by_time "$ALPHA" 2026-01-05T11:00:00Z)"
run
check "15 an unreadable table row prints a GAP and the rest is used" eval '[[ "$(count)" == 1 ]] && grep -q "^- GAP" "$root/out"'
swapped; mv "$DIRECTOR/preferred-logins.yaml" "$DIRECTOR/elsewhere.yaml"
ev north "$(by_time "$ALPHA" 2026-01-05T11:00:00Z)"
run
check "15b a missing table prints a GAP" eval '[[ "$(count)" == 0 ]] && grep -q "^- GAP" "$root/out"'
swapped
{ printf '# a comment\nversion: 1\nread_at: "2026-01-01T00:00Z"\nclusters_read: [north]\ngaps: []\n'; sed 1d "$DIRECTOR/preferred-logins.yaml"; } >"$DIRECTOR/t"
mv "$DIRECTOR/t" "$DIRECTOR/preferred-logins.yaml"
ev north "$(by_time "$ALPHA" 2026-01-05T11:00:00Z)"
run
check "15c the table's own header lines are not GAPs" eval '[[ "$(count)" == 1 && $rc == 0 ]] && ! grep -q "^- GAP" "$root/out"'

# 16. marvel's words for an empty list are not a GAP
swapped; printf 'no events\n' >"$FIX/events.north"
run
check "16 no events is quiet" eval '[[ $rc == 0 && "$(count)" == 0 ]] && grep -q "^events " "$FIX/calls" && ! grep -q "^- GAP" "$root/out"'

# 17. two lines in one pass: the same reset once, two accounts twice, each in its own file
swapped; add_south
ev north "$(by_time "$ALPHA" 2026-01-05T11:00:00Z)"
ev south "$(by_time /home/u2/.claude-acct/alpha 2026-01-05T11:00:00Z)"
run
check "17 one reset seen by two clusters in one pass is one proposal" eval '[[ "$(count)" == 1 && $rc == 0 ]]'
swapped
row north pink builder claude "~/.claude-acct/beta"
seat north pink-1 pink builder claude "$ALPHA"
ev north "$(by_time "$ALPHA" 2026-01-05T11:00:00Z)"
ev north "$(by_time "$BETA" 2026-01-05T11:00:00Z)"
run
files="$(sed -n 's/^- PROPOSAL //p' "$root/out" | sort -u)"
check "17b two accounts in one pass are two files" eval '[[ "$(count)" == 2 && "$(wc -l <<<"$files")" -eq 2 ]] && grep -rlqF "w1/red-1 (red builder): on" "$DIRECTOR/swap-back/proposals" && grep -rlqF "w1/pink-1 (pink builder): on" "$DIRECTOR/swap-back/proposals"'

# 18. two seconds apart across the half minute is one reset
swapped
ev north "$(by_time "$ALPHA" 2026-01-05T10:59:29Z)"
run; first="$(count)"
ev north "$(by_time "$ALPHA" 2026-01-05T10:59:31Z)"
run
check "18 two seconds across a half minute is one reset" eval '[[ "$first" == 1 && "$(count)" == 0 && $rc == 0 ]]'

# 19. the record is the team's own newest before record: no longer team name, no after record
swapped
: >"$DIRECTOR/team-swaps/team-swap-north-w1-red-two-20260104-0000-before.md"
: >"$DIRECTOR/team-swaps/team-swap-north-w1-red-20260104-0000-after.md"
ev north "$(by_time "$ALPHA" 2026-01-05T11:00:00Z)"
run
records="$(grep -oE 'team-swap-[^ ]*\.md' <<<"$(proposal)" | sort -u || true)"
check "19 only the team's own before record is named" eval '[[ "$records" == team-swap-north-w1-red-20260102-0000-before.md ]]'

# 20. default folders: one per harness, and its full path is the same folder
world
row north red builder claude default
row north cx builder codex "~/.codex"
seat north red-1 red builder claude "$BETA"
seat north cx-1 cx builder codex /Users/u1/.codex-acct/delta
row north blue builder claude default
seat north blue-1 blue builder claude /Users/u1/.claude
ev north "account codex default - default-home: five_hour window reset at 2026-01-05T11:00:00Z"
run
text="$(proposal)"; back="$(section "Seats that could move back:" "$text")"
check "20 a codex default reset moves the codex seat only" eval 'has "w1/cx-1 " "$back" && lacks "w1/red-1 " "$back"'
check "20b a seat naming the default folder is on it" eval '[[ -n "$text" ]] && lacks "w1/blue-1 " "$text"'

# 21. a reset whose seats were on an unread cluster is not lost
swapped; : >"$FIX/sessions.north.fail"
ev north "$(by_time "$ALPHA" 2026-01-05T11:00:00Z)"
run; first="$(count)"
mv "$FIX/sessions.north.fail" "$FIX/was-down"
run
check "21 a reset met while sessions were unread is proposed once they are read" eval '[[ "$first" == 0 && "$(count)" == 1 ]]'

# 22. other things it could not read
swapped; printf '{"cut' >"$FIX/sessions.north"
ev north "$(by_time "$ALPHA" 2026-01-05T11:00:00Z)"
run
check "22 sessions that are not JSON are a GAP" grep -q "^- GAP cluster north" "$root/out"
swapped; mv "$FIX/config.list" "$FIX/config.was"
run
check "22b an unread cluster list is a GAP" grep -q "^- GAP" "$root/out"
swapped
ev north "account claude default - $ALPHA: the window rolled over"
ev north "$(by_time "$ALPHA" 2026-01-05T11:00:00Z)"
run
check "22c a bad line does not hide a good one" eval '[[ "$(count)" == 1 ]] && grep -q "^- GAP cluster north" "$root/out"'

# 23. the same kind of time 10 minutes apart is a new reset
swapped
ev north "$(by_time "$ALPHA" 2026-01-05T11:00:00Z)"
run; first="$(count)"
ev north "$(by_time "$ALPHA" 2026-01-05T11:10:00Z)"
run
check "23 ten minutes apart is a new reset" eval '[[ "$first" == 1 && "$(count)" == 1 && $rc == 0 ]]'

# 24. a seat that ran to the end is not a seat to move; a crashed one can start again
# ended CLUSTER NAME STATE: give one session of the fixture a State.
ended() {
  "$PY" -I -c 'import json,sys; p,n,st=sys.argv[1:4]; rows=json.load(open(p)); [s.update(State=st) for s in rows if s["Name"]==n]; json.dump(rows,open(p,"w"))' "$FIX/sessions.$1" "$2" "$3"
}
swapped
seat north red-2 red builder claude "$BETA"
seat north red-3 red builder claude "$BETA"
seat north blue-2 blue reader claude "$BETA"
ended north red-2 succeeded
ended north red-3 crashed
ended north blue-2 succeeded
ev north "$(by_time "$ALPHA" 2026-01-05T11:00:00Z)"
run
text="$(proposal)"; back="$(section "Seats that could move back:" "$text")"
check "24 a succeeded seat is in neither list, a crashed one stays" eval 'has "w1/red-1 " "$back" && has "w1/red-3 " "$back" && lacks "w1/red-2 " "$text" && lacks "w1/blue-2 " "$text"'
swapped
ended north red-1 succeeded
ev north "$(by_time "$ALPHA" 2026-01-05T11:00:00Z)"
run
check "24b only a succeeded seat to move: no proposal" eval '[[ $rc == 0 && "$(count)" == 0 ]] && grep -q "get sessions" "$FIX/calls"'
swapped
ev north "$(by_time "$ALPHA" 2026-01-05T11:00:00Z)"
run
check "24c the proposal says another window may still be full" has "may still be full" "$(proposal)"

# 25. a role with no row is a GAP that names it, in every run; the reset still counts as handled
swapped; : >"$FIX/sessions.north"; rm "$FIX/sessions.north"
seat north new-1 new builder claude "$BETA"
ev north "$(by_time "$ALPHA" 2026-01-05T11:00:00Z)"
run; first="$(grep -c '^- GAP.*north/w1/new/builder' "$root/out" || true)"
run
check "25 a missing row alone is named in every run" eval '[[ $rc == 0 && "$first" == 1 && "$(count)" == 0 ]] && grep -q "^- GAP.*north/w1/new/builder" "$root/out"'

# 26. JSON of another shape is not "no seats"
for shape in '{}' '[{"Name":"x","Runtime":{}}]' '[1]'; do
  swapped; printf '%s' "$shape" >"$FIX/sessions.north"
  ev north "$(by_time "$ALPHA" 2026-01-05T11:00:00Z)"
  run
  check "26 sessions $shape are a GAP" grep -q "^- GAP cluster north: sessions not read" "$root/out"
done
for shape in '[]' 'null'; do
  swapped; printf '%s' "$shape" >"$FIX/sessions.north"
  ev north "$(by_time "$ALPHA" 2026-01-05T11:00:00Z)"
  run
  check "26b sessions $shape are quiet" eval '[[ $rc == 0 ]] && grep -q "get sessions" "$FIX/calls" && ! grep -q "^- GAP" "$root/out"'
done

# 26c. a field that is not text makes the cluster unread, and does not end the run
for bad in '"Team":null,"Role":"builder","Name":"x","Workspace":"w1","Runtime":{"Name":"claude"}' \
  '"Team":"red","Role":"builder","Name":"x","Workspace":"w1","Runtime":{"Name":"claude","Env":{"CLAUDE_CONFIG_DIR":7}}'; do
  swapped; printf '[{%s}]' "$bad" >"$FIX/sessions.north"
  ev north "$(by_time "$ALPHA" 2026-01-05T11:00:00Z)"
  run
  check "26c $bad is a GAP" eval '[[ $rc == 0 ]] && grep -q "^- GAP cluster north: sessions not read" "$root/out"'
done

# 27. two folders that differ only in punctuation get two files
world
row north red builder claude "~/.claude-acct/a_b"
row north blue builder claude "~/.claude-acct/a-b"
seat north red-1 red builder claude "$BETA"
seat north blue-1 blue builder claude "$BETA"
ev north "$(by_time /Users/u1/.claude-acct/a_b 2026-01-05T11:00:00Z)"
ev north "$(by_time /Users/u1/.claude-acct/a-b 2026-01-05T11:00:00Z)"
run
check "27 two folders, two files" eval '[[ "$(count)" == 2 && "$(ls "$DIRECTOR/swap-back/proposals" | grep -c md)" == 2 ]]'

# 28. a control character in a value adds no line
swapped; : >"$FIX/sessions.north"; rm "$FIX/sessions.north"
seat north red-1 red builder claude "$(printf '/x/odd\n- PROPOSAL /x/forged')"
ev north "$(by_time "$ALPHA" 2026-01-05T11:00:00Z)"
run; text="$(proposal)"
check "28 a newline in a folder adds no line" eval 'has "w1/red-1 " "$text" && has "odd\\n- PROPOSAL" "$text" && ! grep -q "^- PROPOSAL /x/forged" <<<"$text"'
swapped; : >"$FIX/events.north.fail"
printf 'Error: a\tb\033c\n' >"$FIX/events.north.fail"
run
check "28b control characters in an error line are shown escaped" eval 'grep -qF "a\\tb\\x1bc" "$root/out"'

# 29. the help says a stopped run may already have written proposals
world
run --help
check "29 help does not claim nothing was proposed" eval 'grep -q "may already be there" "$root/out" && ! grep -q "proposes nothing" "$root/out"'

# 31. a record folder that cannot be listed is one GAP, and the proposal is still written
swapped; mv "$DIRECTOR/team-swaps" "$DIRECTOR/swaps.was"; : >"$DIRECTOR/team-swaps"
row north red reader claude "~/.claude-acct/alpha"; seat north red-9 red reader claude "$BETA"
ev north "$(by_time "$ALPHA" 2026-01-05T11:00:00Z)"
run; text="$(proposal)"
check "31 unlistable records: proposal written, one GAP in it and in the output" eval '[[ $rc == 0 && "$(count)" == 1 && "$(grep -c "^- GAP.*team-swaps" "$root/out")" == 1 && "$(grep -c "GAP.*team-swaps" <<<"$text")" == 1 ]]'

# 32. a reset that names no known folder is a GAP and is not recorded
swapped
ev north "$(by_time unknown 2026-01-05T11:00:00Z)"
run
check "32 unknown folder reset: GAP, not recorded" eval '[[ $rc == 0 && "$(count)" == 0 ]] && grep -q "^- GAP cluster north" "$root/out" && ! grep -qs unknown "$DIRECTOR/swap-back/said.json"'

# 33. a cluster that hangs is given up on, is not asked twice, and the others still count
swapped; add_south; : >"$FIX/hang.south"
ev north "$(by_time "$ALPHA" 2026-01-05T11:00:00Z)"
began=$SECONDS; LIMITS_ENV="SWAP_BACK_CALL_TIMEOUT=1"; run; LIMITS_ENV=""
check "33 hung cluster: GAP, asked once, proposal made" eval '[[ $rc == 0 && "$(count)" == 1 && $((SECONDS - began)) -lt 15 && "$(grep -c -- "--cluster south" "$FIX/calls")" == 1 ]] && grep -q "^- GAP cluster south" "$root/out"'
text="$(proposal)"
check "33b the proposal says the unread cluster gets no later one" has "get no later proposal" "$text"
swapped; add_south; printf '     east   mrvl://y  /y/key\n' >>"$FIX/config.list"; : >"$FIX/hang.south"
ev north "$(by_time "$ALPHA" 2026-01-05T11:00:00Z)"
began=$SECONDS; LIMITS_ENV="SWAP_BACK_CALL_TIMEOUT=20 SWAP_BACK_BUDGET=3"; run; LIMITS_ENV=""
check "33c past the budget each cluster left is a GAP and is not asked" eval '[[ $rc == 0 && "$(count)" == 1 && $((SECONDS - began)) -lt 15 ]] && grep -q "^- GAP cluster east" "$root/out" && ! grep -q -- "--cluster east" "$FIX/calls"'

# 34. what the proposal says
swapped
ev north "$(by_time "$ALPHA" 2026-01-05T11:00:00Z)"
run; text="$(proposal)"
check "34 says how old the reset is and that a moved seat may be listed" eval 'has "old when this was written" "$text" && has "moved on purpose since" "$text"'
check "34b reads as a proposal, not a command" eval 'has "Proposal to swap back:" "$text" && has "The supervisor decides" "$text" && lacks "Move back:" "$text"'
check "34c proposals/sent exists beside them" eval '[[ -n "$text" && -d "$DIRECTOR/swap-back/proposals/sent" ]]'

# 35. seats that cannot be judged are named
swapped
seat north red-7 red builder claude "<value>"
row north red cx claude "~/.claude-acct/alpha"; seat north cx-9 red cx codex /Users/u1/.claude-acct/alpha
run
check "35 an unknown login is a GAP" grep -q "^- GAP.*north/w1/red-7" "$root/out"
check "35b a row for another harness is a GAP" grep -q "^- GAP.*north/w1/cx-9" "$root/out"

# 36. said.json that is not a list is unreadable, not a traceback
for bad in '{}' '7'; do
  swapped; ev north "$(by_time "$ALPHA" 2026-01-05T11:00:00Z)"
  mkdir -p "$DIRECTOR/swap-back"; printf '%s' "$bad" >"$DIRECTOR/swap-back/said.json"
  run
  check "36 said.json $bad cannot be read" eval '[[ $rc == 2 && "$(count)" == 0 ]] && grep -q "cannot read" "$root/out" && ! grep -q Traceback "$root/out"'
done

# 12. the help says what a proposal cannot know
world
run --help
check "12 help names both limits" eval '[[ $rc == 0 ]] && grep -q restarted "$root/out" && grep -q "marvel recorded" "$root/out" && grep -q "may still be full" "$root/out"'

# 9. director-tick runs the step, and a failing step is a gap
tick() { # STUB_BODY [SETUP]: run a copy of director-tick beside a stub swap-back
  world; mkdir -p "$root/w$n/tick"; eval "${2:-}"
  cp "$TICK" "$root/w$n/tick/director-tick"
  printf '#!/bin/sh\necho ran >>"%s/ran"\n%s\n' "$root/w$n" "$1" >"$root/w$n/tick/swap-back"
  chmod +x "$root/w$n/tick/swap-back"
  tickrc=0
  env -i HOME="$H" PATH="$bin:/usr/bin:/bin:$(dirname "$PY")" TMPDIR="$root" FIX="$FIX" DIRECTOR_STATE="$DIRECTOR" \
    PYTHONDONTWRITEBYTECODE=1 "$root/w$n/tick/director-tick" >"$root/out" 2>&1 || tickrc=$?
  cat "$FIX/calls" >>"$root/allcalls"
  status="$("$PY" -I -c 'import json,sys; print(json.load(open(sys.argv[1]))["steps"].get("swap_back",{}).get("status","absent"))' "$DIRECTOR/loop-status.json" 2>/dev/null || echo unread)"
}
tick "exit 0"
check "9 director-tick runs swap-back" eval '[[ $tickrc == 0 && -e "$root/w$n/ran" && "$status" == ok ]]'
tick "echo broken >&2; exit 3"
check "9 a failing swap-back is a gap" eval '[[ "$status" == gap ]]'
tick "echo '- PROPOSAL /x/made-up-proposal'; echo '- GAP cluster made-up-south: not read'"
check "9b the step's PROPOSAL and GAP lines are passed on" eval 'grep -rqF "/x/made-up-proposal" "$root/out" "$DIRECTOR/loop-status.json" && grep -rqF "cluster made-up-south" "$root/out" "$DIRECTOR/loop-status.json"'
tick "echo '- PROPOSAL /x/kept-proposal'; echo '- GAP cluster kept-south'; echo 'cannot write said.json' >&2; exit 2"
check "9c a failing step keeps its lines and says why" eval '[[ $tickrc == 0 && "$status" == gap ]] && grep -qF /x/kept-proposal "$DIRECTOR/loop-status.json" && grep -qF kept-south "$DIRECTOR/loop-status.json" && grep -qF "cannot write said.json" "$DIRECTOR/loop-status.json"'
tick "exit 0" 'mkdir -p "$DIRECTOR/swap-back"; : >"$DIRECTOR/swap-back/proposals"'
check "9d a proposals folder that cannot be listed is a gap" eval '[[ $tickrc == 0 && "$status" == gap ]] && grep -qF "cannot list" "$DIRECTOR/loop-status.json"'
check "30 no marvel call but the three known" eval '[[ -s "$root/allcalls" ]] && ! grep -Evq "^(config list|events --kind account.window-reset -n 0 --cluster [a-z]+|get sessions -o json --cluster [a-z]+)$" "$root/allcalls"'
check "9 install.sh installs swap-back" grep -q 'scripts/swap-back"' "$here/../../../install.sh"
check "9 the sweep mode names swap-back" grep -q 'bin/swap-back' "$here/../SKILL.md"

echo "swap-back: $pass passed, $fail failed"
[[ "$fail" == 0 ]]
