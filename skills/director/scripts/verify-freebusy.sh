#!/usr/bin/env bash
# Prove freebusy (idle-scheduler B3): the read-only free/busy table that runs in
# sweep step 3, after dbi. Each case builds a scratch home and a scratch
# DIRECTOR_STATE, puts stubs for marvel and director-mcp first on PATH, and runs the
# script under `env -i` with no MARVEL_SOCKET or MARVEL_HOME. No real cluster is reached:
# the marvel stub answers `config list` and `get ... --cluster NAME` from fixtures and logs
# every call and the MARVEL_* variables it saw. ssh, bd and gh stubs record any call; the
# script must make none.
#
# Usage: skills/director/scripts/verify-freebusy.sh   Exit nonzero on any miss.
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
FB="${FB:-$here/freebusy}"
BASHES="${BASHES:-/bin/bash bash}"
pass=0; fail=0
ok()  { echo "PASS $1"; pass=$((pass+1)); }
bad() { echo "FAIL $1${2:+ -- $2}"; fail=$((fail+1)); }

root="$(mktemp -d "${TMPDIR:-/tmp}/fb.XXXXXX")"
root="$(cd "$root" && pwd -P)"
bgpids=()
cleanup() {
  local p
  for p in ${bgpids[@]+"${bgpids[@]}"}; do
    if kill -0 "$p" 2>/dev/null; then kill "$p" 2>/dev/null || true; fi
  done
  rm -rf "$root"
}
trap cleanup EXIT

mkdir -p "$root/bin" "$root/fix" "$root/home"
FIX="$root/fix"

# --- stubs ------------------------------------------------------------------
cat >"$root/bin/marvel" <<'S'
#!/usr/bin/env bash
echo "$*" >>"$FB_FIX/marvel.log"
echo "MARVEL_SOCKET=${MARVEL_SOCKET-unset} MARVEL_HOME=${MARVEL_HOME-unset}" >>"$FB_FIX/marvel.env"
usage17() { local i; for i in $(seq 1 17); do echo "usage line $i" >&2; done; }
for a in "$@"; do
  case "$a" in --socket|--socket=*) echo "stub marvel: --socket is forbidden" >&2; exit 2 ;; esac
done
if [[ "$1 $2" == "config list" ]]; then
  if [[ -e "$FB_FIX/config.listslow" ]]; then echo "$$" >>"$FB_FIX/slow.pids"; sleep "$(cat "$FB_FIX/config.listslow")"; fi
  if [[ -e "$FB_FIX/config.listfail" ]]; then echo "Error: cannot read the cluster config" >&2; echo "second stderr line" >&2; usage17; exit 1; fi
  cat "$FB_FIX/config.list"; exit 0
fi
h=""; prev=""
for a in "$@"; do
  if [[ "$prev" == --cluster ]]; then h="$a"; fi
  prev="$a"
done
if [[ "$1" == version && -z "$h" ]]; then cat "$FB_FIX/client.version" 2>/dev/null || echo "marvel unknown (alpha)"; exit 0; fi
[[ -n "$h" ]] || { echo "stub marvel: no --cluster in: $*" >&2; exit 2; }
if [[ -e "$FB_FIX/$h.down" ]]; then echo "Error: dial mrvl://$h: connection refused" >&2; usage17; exit 1; fi
if [[ -e "$FB_FIX/$h.slow" && ! -e "$FB_FIX/$h.slept" ]]; then
  echo "$$" >>"$FB_FIX/slow.pids"
  sleep "$(cat "$FB_FIX/$h.slow")"
fi
if [[ "$1 $2" == "get sessions" ]]; then
  if [[ "$*" == *last-turn* && -e "$FB_FIX/$h.noturn" ]]; then echo 'Error: unknown column "last-turn"' >&2; exit 1; fi
  if [[ "$*" == *last-turn* ]]; then
    if [[ -e "$FB_FIX/$h.sessions.turn" ]]; then cat "$FB_FIX/$h.sessions.turn"; exit 0; fi
    echo 'Error: unknown column "last-turn"' >&2; exit 1
  fi
  cat "$FB_FIX/$h.sessions"; exit 0
fi
if [[ "$1" == version ]]; then
  if [[ -e "$FB_FIX/$h.version" ]]; then cat "$FB_FIX/$h.version"; exit 0; fi
  echo "Error: no daemon build" >&2; exit 1
fi
if [[ "$1" == capture ]]; then
  f="$FB_FIX/cap/${2#*/}"
  if [[ -e "$f.fail" ]]; then echo "Error: cannot capture" >&2; exit 1; fi
  if [[ -e "$f.sleep" ]]; then sleep "$(cat "$f.sleep")"; fi
  if [[ -e "$f" ]]; then cat "$f"; else echo "some output"; fi
  exit 0
fi
if [[ "$1 $2" == "get teams" ]]; then
  if [[ -e "$FB_FIX/$h.teamsfail" ]]; then echo 'Error: daemon busy' >&2; exit 1; fi
  cat "$FB_FIX/$h.teams"; exit 0
fi
echo "stub marvel: unexpected $*" >&2; exit 2
S
cat >"$root/bin/director-mcp" <<'S'
#!/usr/bin/env bash
echo "$*" >>"$FB_FIX/mcp.log"
if [[ "$*" == "unread --json --older-than 300s" ]]; then
  if [[ -e "$FB_FIX/unread.down" ]]; then echo "director-mcp unread: connect nats://127.0.0.1:1: nats: no servers available for connection" >&2; exit 0; fi
  if [[ -e "$FB_FIX/unread.fail" ]]; then echo "director-mcp: unknown mode unread" >&2; exit 2; fi
  if [[ -e "$FB_FIX/unread.junk" ]]; then echo "not json at all"; exit 0; fi
  cat "$FB_FIX/unread.json"; exit 0
fi
if [[ "$*" == "roster --json" ]]; then
  if [[ -e "$FB_FIX/roster.fail" ]]; then echo "director-mcp roster: connect nats://127.0.0.1:1: no servers" >&2; exit 1; fi
  if [[ -e "$FB_FIX/roster.hang" ]]; then sleep "$(cat "$FB_FIX/roster.hang")"; fi
  cat "$FB_FIX/roster.json"; exit 0
fi
if [[ "$*" == "unread --json" ]]; then
  if [[ -e "$FB_FIX/unread.plain.fail" ]]; then echo "director-mcp unread: connect failed" >&2; exit 1; fi
  cat "$FB_FIX/unread.plain.json"; exit 0
fi
if [[ "$*" == "unread --json --global" ]]; then
  { echo "DIRECTOR_CLUSTER=${DIRECTOR_CLUSTER-unset}"
    echo "DIRECTOR_HUB_OBSERVER_URL=${DIRECTOR_HUB_OBSERVER_URL-unset}"
    echo "DIRECTOR_HUB_OBSERVER_NKEY=${DIRECTOR_HUB_OBSERVER_NKEY-unset}"
    echo "DIRECTOR_HUB_OBSERVER_CA=${DIRECTOR_HUB_OBSERVER_CA-unset}"
    echo "NATS_URL=${NATS_URL-unset}"
    echo "DIRECTOR_AGENT_ID=${DIRECTOR_AGENT_ID-unset}"; } >>"$FB_FIX/mcp.env"
  if [[ -e "$FB_FIX/global.fail" ]]; then if [[ -s "$FB_FIX/global.fail" ]]; then cat "$FB_FIX/global.fail" >&2; else echo "director-mcp unread: hub unreachable" >&2; fi; exit 1; fi
  if [[ -e "$FB_FIX/global.json" ]]; then cat "$FB_FIX/global.json"; else echo '{"reports":[]}'; fi
  exit 0
fi
if [[ "$*" != "asks --json" ]]; then echo "stub director-mcp: unexpected $*" >&2; exit 2; fi
if [[ -e "$FB_FIX/asks.old" ]]; then echo "director-mcp: unknown mode asks" >&2; exit 2; fi
cat "$FB_FIX/asks.json"
S
for t in bd gh ssh; do
  cat >"$root/bin/$t" <<'S'
#!/usr/bin/env bash
echo "$(basename "$0") $*" >>"$FB_FIX/forbidden.log"
exit 1
S
done
chmod +x "$root/bin/"*

# --- fixtures ---------------------------------------------------------------
NOW=1792541100
HDR='WORKSPACE  TEAM  ROLE  AGENT NAME  LAST-ACTIVE  ACTIVE%  STATE  HEALTH'
sess() { # sess FILE LINES...
  local f="$FIX/$1"; shift
  { echo "$HDR"; printf '%s\n' "$@"; } >"$f"
}
teams() { # teams FILE LINES...
  local f="$FIX/$1"; shift
  { echo 'WORKSPACE  TEAM  ROLE  REPLICAS  RUNTIME'; printf '%s\n' "$@"; } >"$f"
}
fixtures() {
  rm -f "$FIX"/config.list* "$FIX"/*.exclude "$FIX"/marvel.env "$FIX"/forbidden.log "$FIX"/*.slept "$FIX"/*.teamsfail "$FIX"/*.down "$FIX"/*.slow "$FIX"/*.noturn "$FIX"/*.turn "$FIX"/asks.old "$FIX"/*.log "$FIX/slow.pids" "$FIX"/*.version "$FIX"/marvel.rb "$FIX"/unread.* "$FIX"/global.*; rm -rf "$FIX/cap"; mkdir -p "$FIX/cap"
  sess alpha.sessions \
    'wsa crew builder crew-builder-1 6s* 100%* running healthy' \
    'wsa crew builder crew-builder-2 4m 0% running healthy' \
    'wsa crew architect crew-architect-1 9m 0% running healthy'
  teams alpha.teams \
    'wsa crew builder 2 agent' \
    'wsa crew architect 1 agent'
  sess beta.sessions \
    'wsb desk builder desk-builder-1 3s 60% limited healthy' \
    'wsb desk reviewer desk-reviewer-1 20m 0% running healthy'
  teams beta.teams \
    'wsb desk builder 1 agent' \
    'wsb desk reviewer 1 agent' \
    'wsb desk spare 0 agent'
  sess gamma.sessions \
    'wsc ops supervisor ops-supervisor-1 1m 12% running healthy' \
    'wsc ops envoy ops-envoy-1 - - running healthy'
  teams gamma.teams \
    'wsc ops supervisor 1 agent' \
    'wsc ops envoy 1 agent'
  printf '%s\n' 'NAME  ADDRESS  IDENTITY' '* alpha  mrvl://alpha.invalid:7600  /keys/a' 'beta  mrvl://beta.invalid:7600  /keys/b' 'gamma  mrvl://gamma.invalid:7600  /keys/c' >"$FIX/config.list"
  printf '%s\n' \
    "{\"generated_at\":\"2026-10-21T00:00:00Z\",\"partial\":false,\"rollup_by_owner\":[{\"key\":\"crew/architect\",\"open\":0,\"unacked\":0,\"blocked\":0,\"oldest_open_seconds\":0}],\"rollup_by_asker\":[],\"gaps\":{\"streams_not_read\":[],\"reader_down\":[]}}" \
    >"$FIX/asks.json"
  # versions, one build everywhere; the tap formula and the presence roster the session writes
  echo 'marvel 0.1.0-alpha.1 (alpha)' >"$FIX/client.version"
  local c
  for c in alpha beta gamma; do
    printf '%s\n' 'marvel 0.1.0-alpha.1 (alpha)' 'daemon  0.1.0-alpha.1 (alpha) commit abc123 pid 11 started 2026-10-20T00:00:00Z' >"$FIX/$c.version"
  done
  printf '%s\n' 'class Marvel < Formula' '  version "0.1.0-alpha.1"' 'end' >"$FIX/marvel.rb"
  unread '[]'
  : >"$FIX/devch-failed.log"
  rm -f "$FIX"/roster.*; echo '{"read_at":"2026-10-21T00:05:00Z","rows":[]}' >"$FIX/roster.json"
}
unread() { # unread ROWS: the durables director-mcp unread reports; each row is {agent_id, state, age, over}
  jq -n -c --argjson r "$1" '{stream: "AGENT_INBOX", read_at: "2026-10-21T00:05:00Z", older_than: "5m0s",
    durables: ($r | map({durable: ("mcp_" + .agent_id + "_01X"), agent_id: .agent_id, instance: "01X", live: true, state: .state,
      oldest_unread_seq: 5, oldest_unread_age_seconds: .age, over_threshold: .over}))}' >"$FIX/unread.json"
}

# Run the script the way a sweep does: scrubbed environment, scratch home and
# state, no MARVEL_SOCKET, the stubs first on PATH. Prints stdout; stderr to
# $root/err; exit code to $root/rc.
state="$root/state"
run() { # run [VAR=value ...]
  local b="${FB_BASH:-/bin/bash}"
  set +e
  env -i HOME="$root/home" PATH="$root/bin:/usr/bin:/bin:/opt/homebrew/bin" LANG=C TMPDIR="$root" \
    DIRECTOR_STATE="$state" FB_FIX="$FIX" FREEBUSY_TEST_CLOCK=1 FREEBUSY_NOW="$NOW" \
    FREEBUSY_TAP_FORMULA="$FIX/marvel.rb" \
    FREEBUSY_DEVCH_FAILED="$FIX/devch-failed.log" \
    FREEBUSY_ASKS_MAX_AGE=900 FREEBUSY_CALL_TIMEOUT=4 "$@" "$b" "$FB" 2>"$root/err"
  echo $? >"$root/rc"
  set -e
}
conf3() { :; }  # the three clusters come from the fixture config list
new_state() { rm -rf "$state"; mkdir -p "$state"; }
jqf() { jq "$@" 2>/dev/null || true; }
count() { grep -c -- "$1" <<<"$2" || true; }
mode_of() { stat -c %a "$1" 2>/dev/null || stat -f %Lp "$1"; }
seat() { jq -r --arg n "$2" 'select(.name==$n) | .state' "$state/freebusy/$1.jsonl" 2>/dev/null || true; }

# --- cases ------------------------------------------------------------------
case_all_read() {
  fixtures; new_state; conf3
  out="$(run FREEBUSY_DIRECTOR_MCP="$root/bin/director-mcp")"
  [[ "$(cat "$root/rc")" == 0 ]] && ok "1  exits 0" || bad "1  exits 0" "$(cat "$root/rc")"
  grep -q 'clusters: 3 of 3 read' <<<"$out" && ok "1  count line says 3 of 3 read" || bad "1  count line" "$out"
  [[ "$(seat seats crew-builder-1)" == busy ]] && ok "1  active seat reads busy" || bad "1  active seat" "$(seat seats crew-builder-1)"
  [[ "$(seat seats crew-builder-2)" == free ]] && ok "1  idle seat reads free" || bad "1  idle seat" "$(seat seats crew-builder-2)"
  [[ "$(seat seats ops-envoy-1)" == unknown ]] && ok "1  seat with no activity reading is unknown, not free" || bad "1  unknown seat" "$(seat seats ops-envoy-1)"
  [[ "$(seat seats desk-builder-1)" == waiting ]] && ok "1  rate-limited seat reads waiting" || bad "1  limited seat" "$(seat seats desk-builder-1)"
}

case_parked() {
  fixtures; new_state; conf3
  run FREEBUSY_DIRECTOR_MCP="$root/bin/director-mcp" >/dev/null
  local n
  n="$(jqf -r 'select(.role=="spare") | .state' "$state/freebusy/seats.jsonl")"
  [[ "$n" == waiting ]] && ok "3  parked role (replicas 0) reads waiting" || bad "3  parked" "$n"
  n="$(jqf -r 'select(.role=="spare") | .reason' "$state/freebusy/seats.jsonl")"
  [[ "$n" == parked ]] && ok "3  parked seat carries its reason" || bad "3  parked reason" "$n"
}

case_cluster_down() {
  fixtures; new_state; conf3
  run FREEBUSY_DIRECTOR_MCP="$root/bin/director-mcp" >/dev/null
  touch "$FIX/gamma.down"
  out="$(run FREEBUSY_DIRECTOR_MCP="$root/bin/director-mcp")"
  grep -q 'clusters: 2 of 3 read' <<<"$out" && ok "2  one cluster down prints 2 of 3 read" || bad "2  count" "$out"
  grep -q 'GAP cluster gamma' <<<"$out" && ok "2  the unread cluster is named" || bad "2  gap named" "$out"
  grep -q 'dial mrvl://gamma: connection refused' <<<"$out" && ! grep -q 'usage line' <<<"$out" && ok "2  the GAP carries the first stderr line only, none of the usage block" || bad "2  first line only" "$out"
  [[ "$(grep -c 'GAP cluster gamma' <<<"$out")" == 1 ]] && ok "2  one GAP line for the unread cluster" || bad "2  one line" "$out"
  [[ "$(seat seats ops-supervisor-1)" == unknown ]] && ok "2  its seats read unknown" || bad "2  seat unknown" "$(seat seats ops-supervisor-1)"
  [[ "$(seat seats crew-builder-2)" == free ]] && ok "2  readable clusters unchanged" || bad "2  alpha seat" "$(seat seats crew-builder-2)"
  # a cluster whose teams read fails after its sessions read is not read
  rm -f "$FIX/gamma.down"; touch "$FIX/gamma.teamsfail"
  out="$(run FREEBUSY_DIRECTOR_MCP="$root/bin/director-mcp")"
  grep -q 'clusters: 2 of 3 read' <<<"$out" && ok "2  a failed teams read leaves the cluster unread" || bad "2  teams fail" "$out"
  rm -f "$FIX/gamma.teamsfail"; touch "$FIX/gamma.down"
  run FREEBUSY_DIRECTOR_MCP="$root/bin/director-mcp" >/dev/null
  [[ "$(jqf -r 'select(.lane=="ops/supervisor") | .state' "$state/freebusy/lanes.jsonl")" == unknown ]] \
    && ok "2  its lane reads unknown" || bad "2  lane unknown"
  # first run with a cluster down and no history: no row and no zero count for it
  new_state
  out="$(run FREEBUSY_DIRECTOR_MCP="$root/bin/director-mcp")"
  grep -q 'GAP cluster gamma' <<<"$out" && ok "2  no history: GAP, not a zero" || bad "2  no history" "$out"
  grep -q 'not listed: gamma' <<<"$out" && ok "2  no history: count line says which cluster is not listed" || bad "2  not listed" "$out"
  [[ -z "$(jqf -r 'select(.cluster=="gamma")|.name' "$state/freebusy/seats.jsonl")" ]] && ok "2  no invented gamma rows" || bad "2  invented rows"
}

case_asks() {
  fixtures; new_state; conf3
  local base=(FREEBUSY_DIRECTOR_MCP="$root/bin/director-mcp")
  # queued asks, idle panes
  printf '%s\n' "{\"generated_at\":\"2026-10-21T00:00:00Z\",\"partial\":false,\"rollup_by_owner\":[{\"key\":\"crew/architect\",\"open\":2,\"unacked\":1,\"blocked\":0,\"oldest_open_seconds\":300}],\"rollup_by_asker\":[],\"gaps\":{}}" >"$FIX/asks.json"
  out="$(run "${base[@]}")"
  [[ "$(seat seats crew-architect-1)" == free ]] && ok "5  the architect pane reads free" || bad "5  pane" "$(seat seats crew-architect-1)"
  [[ "$(jqf -r 'select(.lane=="crew/architect") | .state' "$state/freebusy/lanes.jsonl")" == busy ]] \
    && ok "5  a lane with queued asks reads busy while its panes read idle" || bad "5  lane busy" "$(cat "$state/freebusy/lanes.jsonl")"
  ! grep -q 'GAP asks' <<<"$out" && ok "4  good asks read prints no GAP asks" || bad "4  clean" "$out"
  # a director-mcp too old to know the asks subcommand
  touch "$FIX/asks.old"
  out="$(run "${base[@]}")"
  grep -q 'GAP asks' <<<"$out" && ok "4  stale director-mcp prints GAP asks" || bad "4  stale" "$out"
  grep -q 'director-mcp exited 2' <<<"$out" && ok "4  and names its exit status" || bad "4  exit named" "$out"
  [[ "$(jqf -r 'select(.lane=="crew/architect") | .asks_open' "$state/freebusy/lanes.jsonl")" == GAP ]] \
    && ok "4  the lane's ask cells read GAP, not 0" || bad "4  asks cell" "$(cat "$state/freebusy/lanes.jsonl")"
  [[ "$(jqf -r 'select(.lane=="crew/architect") | .state' "$state/freebusy/lanes.jsonl")" == unknown ]] \
    && ok "4  an idle lane with no ask reading is unknown, not free" || bad "4  lane unknown"
  rm -f "$FIX/asks.old"
  # a missing binary
  out="$(run FREEBUSY_DIRECTOR_MCP="$root/nope")"
  grep -q 'GAP asks' <<<"$out" && ok "4  missing director-mcp prints GAP asks" || bad "4  missing" "$out"
  # a partial ledger, an old ledger, and output that is not JSON
  printf '%s\n' "{\"generated_at\":\"2026-10-21T00:00:00Z\",\"partial\":true,\"rollup_by_owner\":[]}" >"$FIX/asks.json"
  out="$(run "${base[@]}")"; grep -q 'GAP asks' <<<"$out" && ok "4  partial ledger prints GAP asks" || bad "4  partial" "$out"
  printf '%s\n' "{\"generated_at\":\"2026-10-20T00:00:00Z\",\"partial\":false,\"rollup_by_owner\":[]}" >"$FIX/asks.json"
  out="$(run "${base[@]}")"; grep -q 'GAP asks' <<<"$out" && ok "4  an old ledger prints GAP asks" || bad "4  old" "$out"
  echo 'not json' >"$FIX/asks.json"
  out="$(run "${base[@]}")"; grep -q 'GAP asks' <<<"$out" && ok "4  unparseable output prints GAP asks" || bad "4  junk" "$out"
}

case_modes() {
  fixtures; new_state; conf3
  run FREEBUSY_DIRECTOR_MCP="$root/bin/director-mcp" >/dev/null
  local d="$state/freebusy" f
  [[ "$(mode_of "$d")" == 700 ]] && ok "6  directory is mode 700" || bad "6  dir mode" "$(mode_of "$d")"
  for f in seats.jsonl lanes.jsonl flow.jsonl health.jsonl; do
    [[ -f "$d/$f" && "$(mode_of "$d/$f")" == 600 ]] && ok "6  $f is mode 600" || bad "6  $f mode" "$(mode_of "$d/$f" 2>&1)"
  done
  [[ -z "$(find "$d" -mindepth 1 ! -name seats.jsonl ! -name lanes.jsonl ! -name flow.jsonl ! -name health.jsonl)" ]] \
    && ok "6  nothing else is left in the directory (lock and temp files gone)" || bad "6  leftovers" "$(ls -A "$d")"
  git -C "$state" rev-parse --is-inside-work-tree >/dev/null 2>&1 \
    && bad "6  scratch state is inside a checkout" || ok "6  scratch state is outside any checkout"
  # a state directory inside a checkout is refused before anything is written
  rm -rf "$root/repo"; mkdir -p "$root/repo/state"; git -C "$root/repo" init -q
  out="$(run DIRECTOR_STATE="$root/repo/state" FREEBUSY_DIRECTOR_MCP="$root/bin/director-mcp")"
  grep -q 'not run: .*inside a checkout' <<<"$out" && ok "6  a state directory inside a checkout is refused" || bad "6  checkout" "$out"
  [[ ! -e "$root/repo/state/freebusy" ]] && ok "6  and nothing was written there" || bad "6  wrote in checkout"
  # an existing directory with loose modes is tightened
  chmod 755 "$d" 2>/dev/null || true; chmod 644 "$d/seats.jsonl" 2>/dev/null || true
  run FREEBUSY_DIRECTOR_MCP="$root/bin/director-mcp" >/dev/null
  [[ "$(mode_of "$d")" == 700 && "$(mode_of "$d/seats.jsonl")" == 600 ]] && ok "6  loose modes are tightened on the next run" || bad "6  tighten"
}

case_no_writes() {
  fixtures; new_state; conf3
  run FREEBUSY_DIRECTOR_MCP="$root/bin/director-mcp" >/dev/null
  [[ ! -e "$FIX/forbidden.log" ]] && ok "7  no bd, gh or ssh call was made" || bad "7  forbidden call" "$(cat "$FIX/forbidden.log")"
  if grep -qvE '^(config list$|version$|version --cluster (alpha|beta|gamma)$|capture [a-z0-9]+/[A-Za-z0-9._-]+ --cluster (alpha|beta|gamma) -e$|get (sessions|teams) --cluster (alpha|beta|gamma)( |$))' "$FIX/marvel.log"; then bad "7  marvel used for more than config list, version, capture -e and get --cluster" "$(cat "$FIX/marvel.log")"; else ok "7  marvel was only asked config list, version, capture -e and get --cluster NAME"; fi
  [[ "$(grep -c '^get ' "$FIX/marvel.log")" == "$(grep -c '^get .*--cluster ' "$FIX/marvel.log")" ]] && ok "7  every get names its cluster" || bad "7  a get without --cluster"
  grep -q -- '--socket' "$FIX/marvel.log" && bad "7  a call carried --socket" || ok "7  no call carries --socket"
  [[ "$(sort -u "$FIX/marvel.env")" == "MARVEL_SOCKET=unset MARVEL_HOME=unset" ]] && ok "7  marvel saw no MARVEL_SOCKET or MARVEL_HOME that the script set" || bad "7  marvel env" "$(sort -u "$FIX/marvel.env")"
  [[ "$(sort -u "$FIX/mcp.log")" == "$(printf '%s\n' 'asks --json' 'roster --json' 'unread --json --global' 'unread --json --older-than 300s')" ]] && ok "7  director-mcp was only asked for asks --json, roster --json, unread --json --global and unread --json --older-than 300s" || bad "7  mcp" "$(cat "$FIX/mcp.log")"
  if grep -vE '^[[:space:]]*#' "$FB" | grep -qE 'MARVEL_SOCKET|MARVEL_HOME|--socket'; then bad "7  the script text sets or names MARVEL_SOCKET, MARVEL_HOME or --socket"; else ok "7  the script text never sets MARVEL_SOCKET, MARVEL_HOME or --socket"; fi
  # the script text: no bus send, inject, bd write or gh call (comments excluded)
  local code hits
  code="$(grep -vE '^[[:space:]]*#' "$FB" || true)"
  hits="$(grep -nE 'send_message|broadcast|nats |inject|\bbd\b|\bgh\b|marvel (inject|work|scale|kill|delete|shift)|git (push|commit)' <<<"$code" || true)"
  [[ -z "$hits" ]] && ok "7  grep finds no bus send, inject, bd write or gh call" || bad "7  grep" "$hits"
}

case_concurrent() {
  fixtures; new_state; conf3
  echo 3 >"$FIX/alpha.slow"
  ( env -i HOME="$root/home" PATH="$root/bin:/usr/bin:/bin:/opt/homebrew/bin" LANG=C TMPDIR="$root" DIRECTOR_STATE="$state" \
      FB_FIX="$FIX" FREEBUSY_TEST_CLOCK=1 FREEBUSY_NOW="$NOW" FREEBUSY_CALL_TIMEOUT=10 \
      FREEBUSY_DIRECTOR_MCP="$root/bin/director-mcp" /bin/bash "$FB" >"$root/first.out" 2>&1 ) &
  local p=$!; bgpids+=("$p")
  local i=0
  while [[ ! -s "$FIX/slow.pids" && $i -lt 50 ]]; do
    sleep 0.1
    i=$((i+1))
  done
  out="$(run FREEBUSY_DIRECTOR_MCP="$root/bin/director-mcp")"
  grep -q 'not run: sweep in progress' <<<"$out" && ok "8  a second concurrent run prints not run: sweep in progress" || bad "8  concurrent" "$out"
  [[ "$(cat "$root/rc")" == 0 ]] && ok "8  and exits 0" || bad "8  rc" "$(cat "$root/rc")"
  wait "$p" || true
  grep -q 'clusters: 3 of 3 read' "$root/first.out" && ok "8  the first run finished normally" || bad "8  first run" "$(cat "$root/first.out")"
  [[ "$(wc -l <"$state/freebusy/flow.jsonl" 2>/dev/null | tr -d ' ')" == 1 ]] && ok "8  the refused run wrote no flow line" || bad "8  flow lines"
  rm -f "$FIX/alpha.slow"
  out="$(run FREEBUSY_DIRECTOR_MCP="$root/bin/director-mcp")"
  grep -q 'clusters: 3 of 3 read' <<<"$out" && ok "8  the lock is released after a run" || bad "8  lock released" "$out"
  # a lock left by a dead process is taken over
  mkdir -p "$state/freebusy/.lock"; echo 999999 >"$state/freebusy/.lock/pid"
  out="$(run FREEBUSY_DIRECTOR_MCP="$root/bin/director-mcp")"
  grep -q 'clusters: 3 of 3 read' <<<"$out" && ok "8  a lock whose process is gone is taken over" || bad "8  stale lock" "$out"
}

case_hung_read() {
  fixtures; new_state; conf3
  echo 30 >"$FIX/beta.slow"
  local t0 t1
  t0=$(date +%s)
  out="$(run FREEBUSY_CALL_TIMEOUT=2 FREEBUSY_DIRECTOR_MCP="$root/bin/director-mcp")"
  t1=$(date +%s)
  grep -q 'clusters: 2 of 3 read' <<<"$out" && ok "9  a hung read reads as unread" || bad "9  hung" "$out"
  [[ $((t1-t0)) -lt 15 ]] && ok "9  the run is bounded by the call timeout" || bad "9  bound" "$((t1-t0))s"
  local pid alive=0
  while read -r pid; do
    if kill -0 "$pid" 2>/dev/null; then alive=1; fi
  done < <(cat "$FIX/slow.pids" 2>/dev/null || true)
  [[ "$alive" == 0 ]] && ok "9  the hung call's process is gone" || bad "9  process left behind"
  rm -f "$FIX/beta.slow"
}

case_flow_and_turn() {
  fixtures; new_state; conf3
  local base=(FREEBUSY_DIRECTOR_MCP="$root/bin/director-mcp")
  run "${base[@]}" >/dev/null
  local first; first="$(head -1 "$state/freebusy/flow.jsonl" 2>/dev/null || true)"
  run "${base[@]}" >/dev/null
  [[ "$(wc -l <"$state/freebusy/flow.jsonl" 2>/dev/null | tr -d ' ')" == 2 ]] && ok "10 flow.jsonl gains one line per run" || bad "10 flow count"
  [[ "$(head -1 "$state/freebusy/flow.jsonl" 2>/dev/null || true)" == "$first" ]] && ok "10 earlier flow lines are never rewritten" || bad "10 flow rewritten"
  jq -e '.at and (.clusters_read|type=="number") and .seats' <<<"$first" >/dev/null && ok "10 the flow line carries time, clusters read and seat counts" || bad "10 flow fields" "$first"
  # LAST-TURN: where installed it is carried; where it is not, the read falls back
  [[ "$(jqf -r 'select(.name=="crew-builder-2")|.last_turn' "$state/freebusy/seats.jsonl")" == null ]] && ok "11 no LAST-TURN column: last_turn is null, not 0" || bad "11 null turn"
  { echo 'WORKSPACE  TEAM  ROLE  AGENT NAME  LAST-ACTIVE  ACTIVE%  LAST-TURN  STATE  HEALTH'; echo 'wsa crew builder crew-builder-2 4m 0% 7m running healthy'; } >"$FIX/alpha.sessions.turn"
  run "${base[@]}" >/dev/null
  [[ "$(jqf -r 'select(.name=="crew-builder-2")|.last_turn' "$state/freebusy/seats.jsonl")" == 7m ]] && ok "11 LAST-TURN is carried where installed" || bad "11 turn carried"
  [[ "$(seat seats crew-builder-2)" == free ]] && ok "11 and the state after the LAST-TURN cell is still read as state" || bad "11 state after turn" "$(seat seats crew-builder-2)"
  touch "$FIX/alpha.noturn"
  out="$(run "${base[@]}")"
  grep -q 'clusters: 3 of 3 read' <<<"$out" && ok "11 a marvel without the column still reads" || bad "11 fallback" "$out"
}

case_conf() {
  fixtures; new_state
  touch "$FIX/config.listfail"
  out="$(run FREEBUSY_DIRECTOR_MCP="$root/bin/director-mcp")"
  grep -q 'GAP clusters: marvel config list failed (Error: cannot read the cluster config)' <<<"$out" && ok "12 a failing config list prints the clusters GAP with its first stderr line" || bad "12 list fails" "$out"
  ! grep -qE 'second stderr line|usage line' <<<"$out" && ok "12 and none of the rest of its stderr" || bad "12 stderr" "$out"
  [[ "$(cat "$root/rc")" == 0 ]] && ok "12 and exits 0" || bad "12 rc"
  # the exclude file's trailing comment or blank line must not end the run early
  fixtures; new_state
  printf '%s\n' 'beta' '' '# trailing comment' >"$state/freebusy-clusters.exclude"
  out="$(run FREEBUSY_DIRECTOR_MCP="$root/bin/director-mcp")"
  grep -q 'clusters: 2 of 2 read' <<<"$out" && ok "12 a trailing comment line in the exclude file does not end the run" || bad "12 trailing comment" "$out"
  # the current-cluster marker is not a name
  fixtures; new_state
  run FREEBUSY_DIRECTOR_MCP="$root/bin/director-mcp" >/dev/null
  { grep -q -- '--cluster alpha ' "$FIX/marvel.log" && ! grep -qE -- "--cluster \*" "$FIX/marvel.log"; } && ok "12 the * marker beside the current cluster is not read as a name" || bad "12 marker" "$(head -3 "$FIX/marvel.log")"
  [[ "$(grep -c '^get sessions' "$FIX/marvel.log")" -ge 3 ]] && ok "12 and every listed cluster is read" || bad "12 three clusters"
}

case_discovery() {
  fixtures; new_state
  # exclude: a listed name is skipped with its NOTE, an unknown name gives its NOTE
  printf '%s\n' '# the alias' 'beta' 'nope' >"$state/freebusy-clusters.exclude"
  out="$(run FREEBUSY_DIRECTOR_MCP="$root/bin/director-mcp")"
  grep -q 'NOTE cluster beta: excluded' <<<"$out" && ok "17 an excluded cluster is skipped with its NOTE" || bad "17 excluded" "$out"
  grep -q 'NOTE exclude: nope is not a configured cluster' <<<"$out" && ok "17 an unknown excluded name gives its NOTE" || bad "17 unknown" "$out"
  grep -q 'clusters: 2 of 2 read' <<<"$out" && ok "17 the count is over the clusters not excluded" || bad "17 count" "$out"
  grep -q -- '--cluster beta ' "$FIX/marvel.log" && bad "17 the excluded cluster was read" || ok "17 the excluded cluster was never read"
  # every configured cluster excluded
  fixtures; new_state
  printf '%s\n' alpha beta gamma >"$state/freebusy-clusters.exclude"
  out="$(run FREEBUSY_DIRECTOR_MCP="$root/bin/director-mcp")"
  grep -q 'GAP clusters: every configured cluster is excluded' <<<"$out" && ok "17 all clusters excluded prints a GAP, not an empty count" || bad "17 all excluded" "$out"
  # the old list is retired: a NOTE, and its names are not read
  fixtures; new_state
  printf '%s\n' 'zeta zeta' >"$state/freebusy-clusters.conf"
  out="$(run FREEBUSY_DIRECTOR_MCP="$root/bin/director-mcp")"
  grep -q 'NOTE clusters: freebusy-clusters.conf is no longer read' <<<"$out" && ok "17 an old freebusy-clusters.conf prints a NOTE" || bad "17 retired" "$out"
  grep -q 'zeta' "$FIX/marvel.log" && bad "17 a name from the old list was read" || ok "17 and its names are not read"
  # no old list, no exclude file: no NOTE
  fixtures; new_state
  out="$(run FREEBUSY_DIRECTOR_MCP="$root/bin/director-mcp")"
  ! grep -q 'NOTE' <<<"$out" && ok "17 with neither file there is no NOTE" || bad "17 stray note" "$out"
  # positive control: one reachable cluster reads 1 of 1
  fixtures; new_state
  printf '%s\n' 'NAME  ADDRESS  IDENTITY' 'alpha  mrvl://alpha.invalid:7600  /keys/a' >"$FIX/config.list"
  out="$(run FREEBUSY_DIRECTOR_MCP="$root/bin/director-mcp")"
  grep -q 'clusters: 1 of 1 read' <<<"$out" && ok "17 positive control: one reachable cluster reads 1 of 1" || bad "17 control" "$out"
  # daemon down answers at once: one GAP line, and no wait for the bound
  fixtures; new_state
  touch "$FIX/gamma.down"
  local t0 t1; t0=$(date +%s)
  out="$(run FREEBUSY_CALL_TIMEOUT=20 FREEBUSY_DIRECTOR_MCP="$root/bin/director-mcp")"; t1=$(date +%s)
  { grep -q 'clusters: 2 of 3 read' <<<"$out" && [[ $((t1-t0)) -lt 10 ]]; } && ok "17 a daemon that is down is read as unread at once" || bad "17 down" "$((t1-t0))s $out"
  # a hang after connect: bounded, named
  fixtures; new_state
  echo 30 >"$FIX/beta.slow"
  out="$(run FREEBUSY_CALL_TIMEOUT=2 FREEBUSY_DIRECTOR_MCP="$root/bin/director-mcp")"
  grep -q 'GAP cluster beta: not read (no answer within 2s)' <<<"$out" && ok "17 a hang after connect prints no answer within the bound" || bad "17 hang" "$out"
  # the config list itself hangs
  fixtures; new_state
  echo 30 >"$FIX/config.listslow"
  out="$(run FREEBUSY_CALL_TIMEOUT=2 FREEBUSY_DIRECTOR_MCP="$root/bin/director-mcp")"
  grep -q 'GAP clusters: marvel config list failed (no answer within 2s)' <<<"$out" && ok "17 a config list that hangs is bounded by the call timeout" || bad "17 list hang" "$out"
}

case_formats() {
  fixtures; new_state; conf3
  # marvel's own cell forms: HEALTH suffixes and STATE suffixes add words to a row
  printf '%s\n' \
    'wsa crew qa crew-qa-1 2m 0% running healthy (stalled)' \
    'wsa crew qa crew-qa-2 5m 0% running healthy (parked: waiting for a person)' \
    'wsa crew qa crew-qa-3 1m 30% running unhealthy (logged-out)' \
    'wsa crew qa crew-qa-4 - - failed (crash) unhealthy' \
    'wsa crew job crew-job-1 - - succeeded (exit 0) healthy' >>"$FIX/alpha.sessions"
  run FREEBUSY_DIRECTOR_MCP="$root/bin/director-mcp" >/dev/null
  [[ "$(seat seats desk-builder-1)" == waiting ]] && ok "13 limited is read from STATE" || bad "13 limited" "$(seat seats desk-builder-1)"
  [[ "$(seat seats crew-qa-1)" == free ]] && ok "13 a (stalled) suffix does not hide the reading" || bad "13 stalled" "$(seat seats crew-qa-1)"
  [[ "$(jqf -r 'select(.name=="crew-qa-1")|.last_active' "$state/freebusy/seats.jsonl")" == 2m ]] && ok "13 last_active holds the cell, not the suffix" || bad "13 stalled last_active"
  [[ "$(seat seats crew-qa-2)" == waiting ]] && ok "13 a (parked: reason) seat reads waiting" || bad "13 parked" "$(seat seats crew-qa-2)"
  [[ "$(jqf -r 'select(.name=="crew-qa-2")|.last_active' "$state/freebusy/seats.jsonl")" == 5m ]] && ok "13 and last_active is still the cell" || bad "13 parked last_active"
  [[ "$(seat seats crew-qa-3)" == busy ]] && ok "13 a (logged-out) suffix does not shift the fields" || bad "13 logged-out" "$(seat seats crew-qa-3)"
  [[ "$(seat seats crew-qa-4)" == unknown ]] && ok "13 a failed (tag) STATE reads unknown" || bad "13 failed" "$(seat seats crew-qa-4)"
  [[ "$(seat seats crew-job-1)" == unknown ]] && ok "13 a succeeded (exit n) STATE reads unknown" || bad "13 succeeded" "$(seat seats crew-job-1)"
  [[ -z "$(jqf -r 'select((.last_active // "") | startswith("("))|.name' "$state/freebusy/seats.jsonl")" ]] && ok "13 no seat stores a suffix word as last_active" || bad "13 suffix stored"
  grep -q 'state,health' "$FIX/marvel.log" && ok "13 the read ends its columns with state,health" || bad "13 columns" "$(head -2 "$FIX/marvel.log" | tail -1)"
  grep -q "rate" "$FIX/marvel.log" && bad "13 the read asks for the RATE column" || ok "13 the read does not use the RATE column"
}

case_lock_age() {
  local v
  for v in nopid emptypid junkpid; do
    fixtures; new_state; conf3
    mkdir -p "$state/freebusy"; chmod 700 "$state/freebusy"; mkdir "$state/freebusy/.lock"
    case "$v" in
      emptypid) : >"$state/freebusy/.lock/pid" ;;
      junkpid) echo abc >"$state/freebusy/.lock/pid" ;;
    esac
    out="$(run FREEBUSY_DIRECTOR_MCP="$root/bin/director-mcp")"
    grep -q 'not run: sweep in progress' <<<"$out" && ok "14 $v: a young lock reads as a run in progress" || bad "14 $v young" "$out"
    touch -t 202001010000 "$state/freebusy/.lock"
    out="$(run FREEBUSY_DIRECTOR_MCP="$root/bin/director-mcp")"
    grep -q 'clusters: 3 of 3 read' <<<"$out" && ok "14 $v: an old lock is taken over" || bad "14 $v old" "$out"
  done
}

case_empty_list() {
  fixtures; new_state
  printf '%s\n' 'NAME  ADDRESS  IDENTITY' >"$FIX/config.list"
  out="$(run FREEBUSY_DIRECTOR_MCP="$root/bin/director-mcp")"
  grep -q 'GAP clusters: marvel config list names no cluster' <<<"$out" && ok "15 an empty config list prints GAP clusters naming its source" || bad "15 empty list" "$out"
}

age_lock() { # age_lock DIR MINUTES: set a lock's mtime that far back (the lock is recreated if a run took it over)
  mkdir -p "$1"; chmod 700 "$(dirname "$1")"
  python3 -c 'import os, sys, time; t = time.time() - float(sys.argv[2]) * 60; os.utime(sys.argv[1], (t, t))' "$1" "$2"
}

case_lock_min() {
  local bad
  for bad in abc 1.5 -5 0 ""; do
    fixtures; new_state; conf3
    mkdir -p "$state/freebusy"; chmod 700 "$state/freebusy"; mkdir "$state/freebusy/.lock"
    out="$(run FREEBUSY_LOCK_STALE_MIN="$bad" FREEBUSY_DIRECTOR_MCP="$root/bin/director-mcp")"
    grep -q 'GAP lock-stale' <<<"$out" && ok "16 [$bad]: a bad FREEBUSY_LOCK_STALE_MIN prints a GAP" || bad "16 [$bad] gap" "$out"
    grep -q 'not run: sweep in progress' <<<"$out" && ok "16 [$bad]: and the default holds a young lock" || bad "16 [$bad] young" "$out"
    age_lock "$state/freebusy/.lock" 1
    out="$(run FREEBUSY_LOCK_STALE_MIN="$bad" FREEBUSY_DIRECTOR_MCP="$root/bin/director-mcp")"
    grep -q 'not run: sweep in progress' <<<"$out" && ok "16 [$bad]: the default of 2 minutes holds a 1 minute old lock" || bad "16 [$bad] one minute" "$out"
    age_lock "$state/freebusy/.lock" 10
    out="$(run FREEBUSY_LOCK_STALE_MIN="$bad" FREEBUSY_DIRECTOR_MCP="$root/bin/director-mcp")"
    grep -q 'clusters: 3 of 3 read' <<<"$out" && ok "16 [$bad]: and the default takes an old lock over" || bad "16 [$bad] old" "$out"
  done
  # a good value is used and prints no GAP
  fixtures; new_state; conf3
  mkdir -p "$state/freebusy"; chmod 700 "$state/freebusy"; mkdir "$state/freebusy/.lock"; age_lock "$state/freebusy/.lock" 5
  out="$(run FREEBUSY_LOCK_STALE_MIN=10 FREEBUSY_DIRECTOR_MCP="$root/bin/director-mcp")"
  { grep -q 'not run: sweep in progress' <<<"$out" && ! grep -q 'GAP lock-stale' <<<"$out"; } && ok "16 10 minutes: a 5 minute old lock is still held, no GAP" || bad "16 10 minutes" "$out"
  out="$(run FREEBUSY_LOCK_STALE_MIN=1 FREEBUSY_DIRECTOR_MCP="$root/bin/director-mcp")"
  { grep -q 'clusters: 3 of 3 read' <<<"$out" && ! grep -q 'GAP lock-stale' <<<"$out"; } && ok "16 1 minute: a 5 minute old lock is taken over, no GAP" || bad "16 1 minute" "$out"
}

# --- fleet health (aae-orc-g974y, sim/design/fleet-health.md) ---------------------------------
at_now="$(jq -nr --argjson t "$NOW" '$t | todate')"
hrows() { jq -c "select(.kind==\"$1\")" "$state/freebusy/health.jsonl" 2>/dev/null || true; }
hval() { jq -r "select(.kind==\"$1\" and ($2)) | $3" "$state/freebusy/health.jsonl" 2>/dev/null || true; }
E=$'\033'
RULE="$(for _ in $(seq 1 20); do printf '\xe2\x94\x80'; done)"
DRAWN="${E}[39m${E}[38;5;244m${RULE}"
MARK=$'\xe2\x9d\xaf'
TOOL=$'\xe2\x8e\xbf'
expired_pane() { printf '%s\n' 'earlier output' "  ${TOOL}  Login expired $(printf '\xc2\xb7') Please run /login"; }
quoted_pane() { printf '%s\n' "  ${TOOL}  Login expired $(printf '\xc2\xb7') Please run /login" 'the reply went on for a while' "$DRAWN" "${MARK} " "$DRAWN" '  status line'; }
consent_pane() { printf '%s\n' 'WARNING: Loading development channels' '' ' 1. I am using this for local development' ' 2. Exit'; }
menu_pane() { printf '%s\n' "$DRAWN" "${MARK} " "$DRAWN" 'Teach auto mode about your environment?' ' 1. Yes' ' 2. Not now'; }
quiet_seats() { # a cluster of quiet running seats: NAME...
  local n
  : >"$FIX/alpha.sessions.extra"
  for n in "$@"; do echo "wsa crew qa $n 9m 0% running healthy" >>"$FIX/alpha.sessions.extra"; done
  cat "$FIX/alpha.sessions.extra" >>"$FIX/alpha.sessions"
}

case_health() {
  local base=(FREEBUSY_DIRECTOR_MCP="$root/bin/director-mcp") out v
  fixtures; new_state; conf3
  # a seat the watchdog marked, read from the HEALTH column with no capture taken for it
  printf '%s\n' \
    'wsa crew qa crew-qa-3 1m 30% running unhealthy (logged-out)' \
    'wsa crew qa crew-qa-2 5m 0% running healthy (parked: trust)' >>"$FIX/alpha.sessions"
  out="$(run "${base[@]}")"
  [[ "$(cat "$root/rc")" == 0 ]] && ok "H1 exits 0" || bad "H1 exits 0"
  [[ "$(hval seat '.seat=="crew-qa-3"' .class)" == auth-expired ]] && ok "H1 a (logged-out) HEALTH reads auth-expired" || bad "H1 logged-out" "$(hrows seat)"
  [[ "$(hval seat '.seat=="crew-qa-3"' .source)" == marvel ]] && ok "H1 and its source is marvel" || bad "H1 source"
  [[ "$(hval seat '.seat=="crew-qa-2"' .class)" == other-dialog && "$(hval seat '.seat=="crew-qa-2"' .reason)" == trust ]] && ok "H1 a (parked: trust) HEALTH reads other-dialog with its reason" || bad "H1 parked" "$(hrows seat)"
  ! grep -q 'capture wsa/crew-qa-3\|capture wsa/crew-qa-2' "$FIX/marvel.log" && ok "H1 no capture is taken for a seat marvel already classified" || bad "H1 capture taken"
  [[ "$(hval seat '.seat=="crew-qa-3"' .since)" == "$at_now" ]] && ok "H1 since is the first sweep that saw it" || bad "H1 since" "$(hrows seat)"
  local later=$((NOW + 600))
  out="$(run "${base[@]}" FREEBUSY_NOW="$later")"
  [[ "$(hval seat '.seat=="crew-qa-3"' .since)" == "$at_now" ]] && ok "H1 a later sweep keeps the first since" || bad "H1 since kept" "$(hrows seat)"
  [[ "$(jq -s 'map(select(.kind=="seat" and .seat=="crew-qa-3")) | length' "$state/freebusy/health.jsonl")" == 1 ]] && ok "H1 health.jsonl is replaced each run, one row per seat" || bad "H1 replaced"
  [[ "$(mode_of "$state/freebusy/health.jsonl")" == 600 ]] && ok "H1 health.jsonl is mode 600" || bad "H1 mode" "$(mode_of "$state/freebusy/health.jsonl")"

  # capture fallback: expired screen, the same text quoted in a transcript, consent dialog, auto-mode menu
  fixtures; new_state; conf3
  quiet_seats q-expired q-quoted q-consent q-menu q-clean
  expired_pane >"$FIX/cap/q-expired"; quoted_pane >"$FIX/cap/q-quoted"; consent_pane >"$FIX/cap/q-consent"; menu_pane >"$FIX/cap/q-menu"
  out="$(run "${base[@]}")"
  [[ "$(hval seat '.seat=="q-expired"' .class)" == auth-expired && "$(hval seat '.seat=="q-expired"' .source)" == capture ]] && ok "H2 an expired-login capture reads auth-expired" || bad "H2 expired" "$(hrows seat)"
  [[ -z "$(hval seat '.seat=="q-quoted"' .class)" ]] && ok "H2 the same text quoted above the composer reads nothing" || bad "H2 quoted" "$(hrows seat)"
  [[ "$(hval seat '.seat=="q-consent"' .class)" == consent-dialog ]] && ok "H2 a consent-dialog capture reads consent-dialog" || bad "H2 consent" "$(hrows seat)"
  [[ "$(hval seat '.seat=="q-menu"' .class)" == automode-menu ]] && ok "H2 an auto-mode menu capture reads automode-menu through composer-check" || bad "H2 menu" "$(hrows seat)"
  [[ -z "$(hval seat '.seat=="q-clean"' .class)" ]] && ok "H2 an ordinary pane reads nothing" || bad "H2 clean" "$(hrows seat)"
  grep -q 'capture wsa/q-expired --cluster alpha -e' "$FIX/marvel.log" && ok "H2 a capture is taken with -e and --cluster" || bad "H2 capture call" "$(grep capture "$FIX/marvel.log" | head -3)"
  ! grep -q 'capture wsa/crew-builder-1' "$FIX/marvel.log" && ok "H2 a seat that is not quiet is not captured" || bad "H2 busy captured"
  ! grep -qE -- '--repaint|--composer' "$FIX/marvel.log" && ok "H2 no call carries --repaint or --composer, which resize the pane" || bad "H2 resize flag"
  [[ ! -e "$FIX/forbidden.log" ]] && ok "H2 no bd, gh or ssh call" || bad "H2 forbidden"

  # nothing captured is stored: a pane holding a secret-shaped string
  fixtures; new_state; conf3
  quiet_seats q-secret
  { echo 'token sk-ABCDEF0123456789ABCDEF0123456789 here'; expired_pane; } >"$FIX/cap/q-secret"
  out="$(run "${base[@]}")"
  [[ "$(hval seat '.seat=="q-secret"' .class)" == auth-expired ]] && ok "H3 the secret-bearing pane is still classified" || bad "H3 classified" "$(hrows seat)"
  if grep -rq 'sk-ABCDEF' "$state" 2>/dev/null || grep -q 'sk-ABCDEF' "$root/err" || grep -q 'sk-ABCDEF' <<<"$out"; then bad "H3 captured text reached a file or the output"; else ok "H3 no captured text reaches the state files or the output"; fi
  [[ -z "$(jq -r 'keys[]' "$state/freebusy/health.jsonl" | sort -u | grep -vxE 'at|kind|cluster|workspace|seat|class|reason|since|source|state|last_reached|first_failed|host|version|oldest_pending_s|count|key|why' || true)" ]] && ok "H3 every health field is on the allowed list" || bad "H3 fields" "$(jq -r 'keys[]' "$state/freebusy/health.jsonl" | sort -u | tr '\n' ' ')"

  # capture cap: 2 with 3 eligible gives the third a GAP
  fixtures; new_state; conf3
  sess alpha.sessions 'wsa crew qa q-busy 1s 80% running healthy'
  sess beta.sessions 'wsb desk builder desk-builder-1 3s 60% running healthy'
  sess gamma.sessions 'wsc ops supervisor ops-supervisor-1 1m 12% running healthy'
  quiet_seats q-a q-b q-c
  expired_pane >"$FIX/cap/q-a"; expired_pane >"$FIX/cap/q-b"; expired_pane >"$FIX/cap/q-c"
  out="$(run "${base[@]}" FREEBUSY_CAPTURE_MAX=2)"
  [[ "$(grep -c '^capture ' "$FIX/marvel.log" || true)" == 2 ]] && ok "H4 a cap of 2 takes two captures" || bad "H4 two captures" "$(grep capture "$FIX/marvel.log" | tr "\n" ";")"
  grep -q 'GAP health: capture cap' <<<"$out" && ok "H4 the rest print GAP: capture cap" || bad "H4 gap" "$out"
  [[ "$(hval gap 'true' .count)" == 1 ]] && ok "H4 the gap row counts the one seat not captured" || bad "H4 gap row" "$(hrows gap)"

  # capture cap, two clusters: each gets its own share, and an unused share passes on
  fixtures; new_state; conf3
  sess alpha.sessions 'wsa crew qa q-busy 1s 80% running healthy'
  sess beta.sessions 'wsb desk builder desk-builder-1 3s 60% running healthy'
  quiet_seats a-1 a-2 a-3 a-4 a-5 a-6
  printf '%s\n' 'wsb crew qa b-1 9m 0% running healthy' 'wsb crew qa b-2 9m 0% running healthy' 'wsb crew qa b-3 9m 0% running healthy' 'wsb crew qa b-4 9m 0% running healthy' 'wsb crew qa b-5 9m 0% running healthy' 'wsb crew qa b-6 9m 0% running healthy' >>"$FIX/beta.sessions"
  out="$(run "${base[@]}" FREEBUSY_CAPTURE_MAX=5)"
  [[ "$(grep -c '^capture wsa/.* --cluster alpha' "$FIX/marvel.log" || true)" == 2 && "$(grep -c '^capture wsb/.* --cluster beta' "$FIX/marvel.log" || true)" == 2 ]] && ok "H4b a cap of 5 over two clusters of 6 and one of 1 takes 2, 2 and 1" || bad "H4b shares" "$(grep capture "$FIX/marvel.log" | tr "\n" ";")"
  grep -q 'GAP health: capture cap, 8 seat(s).*alpha 4, beta 4' <<<"$out" && ok "H4b the GAP names both clusters and their counts" || bad "H4b gap" "$out"
  [[ "$(jq -s -r '[.[] | select(.kind=="gap") | .cluster] | sort | join(",")' "$state/freebusy/health.jsonl")" == alpha,beta ]] && ok "H4b the gap rows carry the cluster" || bad "H4b rows" "$(hrows gap)"
  fixtures; new_state; conf3
  sess alpha.sessions 'wsa crew qa q-busy 1s 80% running healthy'
  sess beta.sessions 'wsb desk builder desk-builder-1 3s 60% running healthy'
  quiet_seats a-1 a-2 a-3 a-4 a-5 a-6
  printf '%s\n' 'wsb crew qa b-1 9m 0% running healthy' >>"$FIX/beta.sessions"
  out="$(run "${base[@]}" FREEBUSY_CAPTURE_MAX=5)"
  [[ "$(grep -c '^capture wsa/.* --cluster alpha' "$FIX/marvel.log" || true)" == 3 && "$(grep -c '^capture wsb/.* --cluster beta' "$FIX/marvel.log" || true)" == 1 ]] && ok "H4b the share beta leaves unused passes to alpha" || bad "H4b pass-on" "$(grep capture "$FIX/marvel.log" | tr "\n" ";")"
  grep -q 'alpha 3)' <<<"$out" && ! grep -q 'beta [0-9]' <<<"$out" && ok "H4b only the short cluster is named" || bad "H4b named" "$out"
  fixtures; new_state; conf3
  quiet_seats $(seq -f 'a-%g' 1 45)
  out="$(run "${base[@]}")"
  grep -q '^capture wsa/a-45 ' "$FIX/marvel.log" && ! grep -q 'capture cap' <<<"$out" && ok "H4b the default cap captures all 45 quiet seats of one cluster, above the old 40" || bad "H4b default" "$out"

  # the timeout is the bound: a capture that outlasts it is a GAP naming the cluster
  fixtures; new_state; conf3
  quiet_seats t-1 t-2 t-3
  echo 5 >"$FIX/cap/t-1.sleep"
  out="$(run "${base[@]}" FREEBUSY_CAPTURE_TIMEOUT=1)"
  grep -q 'GAP health: 3 seat(s) not captured within 1s (cut short: alpha 3)' <<<"$out" && ok "H4c a capture cut short by the timeout prints a GAP naming the cluster" || bad "H4c timeout gap" "$out"

  # a failed capture is a GAP, never a clean seat
  fixtures; new_state; conf3
  quiet_seats q-x
  touch "$FIX/cap/q-x.fail"
  out="$(run "${base[@]}")"
  grep -q 'GAP health: 1 capture' <<<"$out" && ok "H5 a capture that fails prints a GAP" || bad "H5 gap" "$out"
  [[ -z "$(hval seat '.seat=="q-x"' .class)" ]] && ok "H5 and gives the seat no class" || bad "H5 class"

  # reach: a cluster that cannot be read keeps its first-failed time
  fixtures; new_state; conf3
  run "${base[@]}" >/dev/null
  [[ "$(hval cluster '.cluster=="gamma"' .state)" == reached ]] && ok "H6 a read cluster is reached" || bad "H6 reached" "$(hrows cluster)"
  touch "$FIX/gamma.down"
  run "${base[@]}" FREEBUSY_NOW=$((NOW + 100)) >/dev/null
  local t1; t1="$(jq -nr --argjson t $((NOW + 100)) '$t | todate')"
  [[ "$(hval cluster '.cluster=="gamma"' .state)" == not_reached && "$(hval cluster '.cluster=="gamma"' .first_failed)" == "$t1" ]] && ok "H6 an unread cluster is not_reached with its first failed time" || bad "H6 not reached" "$(hrows cluster)"
  [[ "$(hval cluster '.cluster=="gamma"' .last_reached)" == "$at_now" ]] && ok "H6 and the last time it was reached" || bad "H6 last reached" "$(hrows cluster)"
  run "${base[@]}" FREEBUSY_NOW=$((NOW + 200)) >/dev/null
  [[ "$(hval cluster '.cluster=="gamma"' .first_failed)" == "$t1" ]] && ok "H6 a second failed run keeps the first failed time" || bad "H6 kept" "$(hrows cluster)"
  rm -f "$FIX/gamma.down"
  run "${base[@]}" FREEBUSY_NOW=$((NOW + 300)) >/dev/null
  [[ "$(hval cluster '.cluster=="gamma"' .state)" == reached && "$(hval cluster '.cluster=="gamma"' '.first_failed // "none"')" == none ]] && ok "H6 the first good run clears it" || bad "H6 cleared" "$(hrows cluster)"

  # mail: one episode per stretch over the 300 s receipt window, from director-mcp unread
  fixtures; new_state; conf3
  unread '[{"agent_id":"crew-builder-1","state":"behind","age":301,"over":true},{"agent_id":"crew-builder-2","state":"reading","age":900,"over":false}]'
  run "${base[@]}" >/dev/null
  local eps="$state/freebusy/health-episodes.jsonl" i
  [[ "$(wc -l <"$eps" | tr -d ' ')" == 1 && "$(jq -r .event "$eps")" == open && "$(jq -r .key "$eps")" == crew-builder-1 ]] && ok "H7 a live seat's first over_threshold row opens one episode, and a row not over threshold opens none" || bad "H7 open" "$(cat "$eps" 2>&1)"
  for i in 1 2 3; do
    unread '[{"agent_id":"crew-builder-1","state":"behind","age":900,"over":true}]'
    run "${base[@]}" FREEBUSY_NOW=$((NOW + i * 60)) >/dev/null
  done
  [[ "$(wc -l <"$eps" | tr -d ' ')" == 1 ]] && ok "H7 three more sweeps over the window append nothing" || bad "H7 no append" "$(cat "$eps")"
  [[ "$(hval mail 'true' .seat)" == crew-builder-1 && "$(hval mail 'true' .since)" == "$at_now" ]] && ok "H7 the open episode is in health.jsonl with its opening time" || bad "H7 mail row" "$(hrows mail)"
  grep -q '^unread --json --older-than 300s$' "$FIX/mcp.log" && ok "H7 the reader is called with --json --older-than 300s" || bad "H7 args" "$(cat "$FIX/mcp.log")"
  unread '[{"agent_id":"crew-builder-1","state":"reading","age":10,"over":false}]'
  run "${base[@]}" FREEBUSY_NOW=$((NOW + 400)) >/dev/null
  [[ "$(wc -l <"$eps" | tr -d ' ')" == 2 && "$(tail -n 1 "$eps" | jq -r .event)" == close ]] && ok "H7 the first sweep without the over_threshold row appends the close" || bad "H7 close" "$(cat "$eps")"
  [[ -z "$(hrows mail)" ]] && ok "H7 and the closed episode is not in health.jsonl" || bad "H7 mail closed"
  # a reader that cannot answer closes nothing and says so
  unread '[{"agent_id":"crew-builder-1","state":"behind","age":500,"over":true}]'
  run "${base[@]}" FREEBUSY_NOW=$((NOW + 500)) >/dev/null
  local v
  for v in down fail junk; do
    touch "$FIX/unread.$v"
    out="$(run "${base[@]}" FREEBUSY_NOW=$((NOW + 600)))"
    grep -q 'GAP mail:' <<<"$out" && ok "H7 [$v] prints GAP mail" || bad "H7 [$v] gap" "$out"
    [[ "$(wc -l <"$eps" | tr -d ' ')" == 3 ]] && ok "H7 [$v] the open episode is left open, not closed on a reading it could not take" || bad "H7 [$v] left open" "$(cat "$eps")"
    rm -f "$FIX/unread.$v"
  done
  out="$(run FREEBUSY_DIRECTOR_MCP="$root/nowhere/director-mcp" FREEBUSY_NOW=$((NOW + 600)))"
  grep -q 'GAP mail: director-mcp not found' <<<"$out" && ok "H7 a missing binary prints GAP mail" || bad "H7 missing" "$out"

  # versions: the client, each daemon, and the tap's formula, from local reads only
  fixtures; new_state; conf3
  out="$(run "${base[@]}")"
  [[ "$(hval version '.host=="client"' .version)" == 0.1.0-alpha.1 && "$(hval version '.host=="alpha"' .version)" == 0.1.0-alpha.1 && "$(hval version '.host=="tap"' .version)" == 0.1.0-alpha.1 ]] && ok "V1 the client, a daemon and the tap formula versions are recorded" || bad "V1 versions" "$(hrows version)"
  echo 'marvel 0.1.0-alpha.1 (alpha)
daemon  0.1.0-alpha.2 (alpha) commit def456 pid 11 started 2026-10-20T00:00:00Z' >"$FIX/beta.version"
  run "${base[@]}" >/dev/null
  [[ "$(hval version '.host=="beta"' .version)" == 0.1.0-alpha.2 ]] && ok "V1 a daemon on another build shows its own version" || bad "V1 drift" "$(hrows version)"
  rm -f "$FIX/marvel.rb"
  out="$(run "${base[@]}")"
  grep -q 'GAP version: tap formula' <<<"$out" && ok "V1 an unreadable tap formula prints a GAP" || bad "V1 tap gap" "$out"
  [[ -z "$(hval version '.host=="tap"' .version)" ]] && ok "V1 and records no tap version" || bad "V1 tap row"
  rm -f "$FIX/gamma.version"
  out="$(run "${base[@]}")"
  grep -q 'GAP version: cluster gamma' <<<"$out" && ok "V1 a cluster whose daemon build cannot be read prints a GAP" || bad "V1 daemon gap" "$out"
}

case_over_bound() {
  fixtures; new_state; conf3
  local base=(FREEBUSY_DIRECTOR_MCP="$root/bin/director-mcp")
  out="$(run "${base[@]}")"
  ! grep -q 'OVER-BOUND' <<<"$out" && ok "B1 no over-bound line when no durable is over the bound" || bad "B1 quiet" "$out"
  jq -n -c '{durables: [{agent_id: "crew-builder-1", live: true, over_bound: true, oldest_unread_age_seconds: 700.4}, {agent_id: "crew-architect-1", live: true, oldest_unread_age_seconds: 50}]}' >"$FIX/unread.json"
  echo '{"reports":[{"cluster":"hub","durables":[{"agent_id":"ops-supervisor-1","over_bound":true,"oldest_unread_age_seconds":900}]}]}' >"$FIX/global.json"
  out="$(run "${base[@]}")"
  grep -q -- '- OVER-BOUND local crew-builder-1 700s' <<<"$out" && ok "B2 a local seat over the bound is named with its age" || bad "B2 local" "$out"
  grep -q -- '- OVER-BOUND global ops-supervisor-1 900s' <<<"$out" && ok "B2 a global seat over the bound is named with its age" || bad "B2 global" "$out"
  ! grep -q 'OVER-BOUND local crew-architect-1' <<<"$out" && ok "B2 a seat under the bound is not named" || bad "B2 under" "$out"
  [[ "$(cat "$root/rc")" == 0 ]] && ok "B2 the exit status is unchanged" || bad "B2 rc" "$(cat "$root/rc")"
  touch "$FIX/global.fail"
  out="$(run "${base[@]}")"
  grep -q 'GAP mail: director-mcp unread --global exited 1' <<<"$out" && ok "B3 a failed global read prints a GAP" || bad "B3 gap" "$out"
  grep -q -- '- OVER-BOUND local crew-builder-1 700s' <<<"$out" && ok "B3 and the local rows stay" || bad "B3 local kept" "$out"
  [[ "$(cat "$root/rc")" == 0 ]] && ok "B3 the exit status is unchanged" || bad "B3 rc" "$(cat "$root/rc")"

  # I-1248: mail held for other seats, a stale row and a row with no age each print on
  # their own line, never as over-bound and never as an age of 0
  rm -f "$FIX/global.fail"
  jq -n -c '{durables: [{agent_id: "crew-builder-1", live: true, age_state: "raw-oldest", foreign_backlog: 6, oldest_unread_age_seconds: 751.2}]}' >"$FIX/unread.json"
  echo '{"reports":[{"stream":"GLOBAL_TO_kinu","durables":[{"agent_id":"ops-supervisor-1","age_state":"raw-oldest","foreign_backlog":174,"oldest_unread_age_seconds":59212.9}]},{"stream":"GLOBAL_TO_other","partial":true,"self_reported":true,"self_reported_seats":[{"agent_id":"ops-supervisor-2","reported":true,"oldest_pending_s":900,"age_state":"stale"},{"agent_id":"ops-supervisor-3","reported":false,"age_state":"age-unreadable"}]}]}' >"$FIX/global.json"
  out="$(run "${base[@]}")"
  grep -qF -- '- RAW-OLDEST local crew-builder-1 751s foreign=6' <<<"$out" && ok "B4 local mail held for other seats prints as raw-oldest with its count" || bad "B4 local" "$out"
  grep -qF -- '- RAW-OLDEST global ops-supervisor-1 59212s foreign=174' <<<"$out" && ok "B4 global mail held for other seats prints as raw-oldest with its count" || bad "B4 global" "$out"
  grep -qF -- '- STALE global-self-reported ops-supervisor-2' <<<"$out" && ok "B4 a stale self-reported row prints as stale" || bad "B4 stale" "$out"
  grep -qF -- '- AGE-UNREADABLE global-self-reported ops-supervisor-3' <<<"$out" && ok "B4 a row with no usable age prints as age-unreadable" || bad "B4 unreadable" "$out"
  ! grep -q -- '- OVER-BOUND' <<<"$out" && ok "B4 and none of them is over-bound" || bad "B4 over-bound" "$out"
  ! grep -E -- '(STALE|AGE-UNREADABLE) .* [0-9]+s' <<<"$out" >/dev/null && ok "B4 a stale or unreadable row carries no age, so none reads as 0" || bad "B4 age 0" "$out"

  # an over-bound row judged on the seat's own age prints that age; a row judged raw prints the raw age
  jq -n -c '{durables: [{agent_id: "crew-builder-1", live: true, over_bound: true, self_age_seconds: 700.4, age_state: "", oldest_unread_age_seconds: 3600.2}, {agent_id: "crew-builder-2", live: true, over_bound: true, oldest_unread_age_seconds: 640.9}]}' >"$FIX/unread.json"
  echo '{"reports":[{"stream":"GLOBAL_TO_kinu","durables":[{"agent_id":"ops-supervisor-1","over_bound":true,"self_age_seconds":700.4,"oldest_unread_age_seconds":59212.9}]}]}' >"$FIX/global.json"
  out="$(run "${base[@]}")"
  grep -qF -- '- OVER-BOUND local crew-builder-1 700s' <<<"$out" && ok "B5 a local row judged on the seat's age prints that age, not the raw durable age" || bad "B5 local self age" "$out"
  grep -qF -- '- OVER-BOUND local crew-builder-2 640s' <<<"$out" && ok "B5 a local row judged raw still prints the raw age" || bad "B5 local raw age" "$out"
  grep -qF -- '- OVER-BOUND global ops-supervisor-1 700s' <<<"$out" && ok "B5 a global row judged on the seat's age prints that age, not the raw durable age" || bad "B5 global self age" "$out"
}

# I-467: the tap formula path may come from a one-line instance file, and the global
# mail GAP names the hub's error as written, with no run-on text.
case_i467() {
  fixtures; new_state; conf3
  local base=(FREEBUSY_DIRECTOR_MCP="$root/bin/director-mcp") e
  # F1: no env, no instance file: a GAP that names the instance file
  out="$(run "${base[@]}" FREEBUSY_TAP_FORMULA=)"
  grep -q 'GAP version: tap formula' <<<"$out" && grep -q 'freebusy-tap-formula' <<<"$out" && ok "F1 no env and no instance file prints a GAP that names the file" || bad "F1 gap" "$out"
  # F2: the instance file supplies the path
  new_state; printf '%s\n' "$FIX/marvel.rb" >"$state/freebusy-tap-formula"
  out="$(run "${base[@]}" FREEBUSY_TAP_FORMULA=)"
  [[ "$(hval version '.host=="tap"' .version)" == 0.1.0-alpha.1 ]] && ok "F2 the instance file supplies the tap formula path" || bad "F2 tap row" "$(hrows version)"
  ! grep -q 'GAP version: tap formula' <<<"$out" && ok "F2 and no tap GAP is printed" || bad "F2 gap" "$out"
  # F3: the env wins over the instance file
  new_state; printf '%s\n' "$FIX/nowhere.rb" >"$state/freebusy-tap-formula"
  out="$(run "${base[@]}")"
  [[ "$(hval version '.host=="tap"' .version)" == 0.1.0-alpha.1 ]] && ok "F3 the env path wins over the instance file" || bad "F3 env wins" "$(hrows version)"
  # F4: the instance file names an unreadable path: a GAP, no tap row, no network or brew call
  new_state; printf '%s\n' "$FIX/nowhere.rb" >"$state/freebusy-tap-formula"
  out="$(run "${base[@]}" FREEBUSY_TAP_FORMULA=)"
  grep -q 'GAP version: tap formula' <<<"$out" && [[ -z "$(hval version '.host=="tap"' .version)" ]] && ok "F4 an unreadable instance-file path is a GAP with no tap row" || bad "F4" "$out"
  [[ ! -e "$FIX/forbidden.log" ]] && ok "F4 no brew, gh, ssh or bd call was made" || bad "F4 calls" "$(cat "$FIX/forbidden.log")"

  # G1: the hub's error reads as written, then the stderr part is separated or absent
  new_state; fixtures
  e='global unread not read: hub in domain "global" answers named reads, but this credential may not list streams (the leaf allow-list omits the list verbs, finding-006), so unread --global needs an admin credential: nats: no responders available for request'
  jq -n -c --arg e "$e" '{error: $e, reports: []}' >"$FIX/global.json"
  out="$(run "${base[@]}")"
  grep -q 'GAP mail: director-mcp unread --global' <<<"$out" && ok "G1 a hub error prints the global GAP" || bad "G1 gap" "$out"
  ! grep -qE '[A-Za-z]no output|[a-z]\) *no output' <<<"$out" && ! grep -qE 'leaf ano output|omits the listno' <<<"$out" && ok "G1 the error is not run into the stderr text" || bad "G1 garble" "$out"
  grep -qF 'the leaf allow-list omits the list verbs, finding-006)' <<<"$out" && ok "G1 the error is not cut mid-clause" || bad "G1 cut" "$out"
  grep -qF 'no responders available for request' <<<"$out" && ok "G1 the error's reason reaches the line" || bad "G1 reason" "$out"
  ! grep -q 'no output' <<<"$out" && ok "G1 no placeholder is printed when stderr was empty" || bad "G1 placeholder" "$out"

  # M1: both reads good: each measure is named, local open episodes and global over-bound seats
  new_state; fixtures
  out="$(run "${base[@]}")"
  grep -qF 'mail: local 0 open, global 0 over-bound' <<<"$out" && ok "M1 both reads good name each measure" || bad "M1 labels" "$out"
  # M2: the global read fails: the count says so and names the scope it read
  touch "$FIX/global.fail"
  out="$(run "${base[@]}")"
  grep -qF 'mail: local 0 open, global not read' <<<"$out" && ok "M2 a failed global read prints local 0, global not read" || bad "M2 count" "$out"
  ! grep -qE ' [0-9]+ mail' <<<"$out" && ok "M2 and no bare 0 mail stands beside the GAP" || bad "M2 bare" "$out"
  # M3: the hub answers with an error object: the same
  rm -f "$FIX/global.fail"; jq -n -c '{error: "no responders", reports: []}' >"$FIX/global.json"
  out="$(run "${base[@]}")"
  grep -qF 'mail: local 0 open, global not read' <<<"$out" && ok "M3 a hub error reads as global not read" || bad "M3 count" "$out"
  # M4: the local read fails: neither tier is counted as 0
  rm -f "$FIX/global.json"; touch "$FIX/unread.fail"
  out="$(run "${base[@]}")"
  grep -qF 'mail: local not read, global 0 over-bound' <<<"$out" && ok "M4 a failed local read prints local not read beside the global count it did read" || bad "M4 count" "$out"
  ! grep -qE ' [0-9]+ mail' <<<"$out" && ok "M4 and no bare 0 mail stands beside the GAP" || bad "M4 bare" "$out"
  rm -f "$FIX/unread.fail"; echo '{"reports":[{"cluster":"hub","durables":[{"agent_id":"ops-supervisor-1","over_bound":true,"oldest_unread_age_seconds":900}]}]}' >"$FIX/global.json"
  out="$(run "${base[@]}")"
  grep -qF 'global 1 over-bound' <<<"$out" && ok "M5 a good global read names the over-bound count as such" || bad "M5 global count" "$out"
  rm -f "$FIX/global.json"; touch "$FIX/unread.fail"
  # a long stderr in an exit-status GAP is kept whole, not cut at 120 bytes
  printf '%s\n' "hub says: $(printf 'word%.0s ' $(seq 1 40))END-OF-REASON" >"$FIX/global.fail"
  out="$(run "${base[@]}")"
  grep -qF 'END-OF-REASON)' <<<"$out" && ok "M6 a long global stderr in the GAP is not cut at 120 bytes" || bad "M6 long global" "$out"
  rm -f "$FIX/global.fail"; touch "$FIX/unread.fail"; touch "$FIX/global.fail"
  out="$(run "${base[@]}")"
  grep -qF 'mail: local not read, global not read' <<<"$out" && ok "M4 with both reads failed neither tier is counted" || bad "M4 both" "$out"

  # S: the global read fell back to presence ages other clusters' seats wrote for themselves
  rm -f "$FIX/global.fail" "$FIX/unread.fail"
  echo '{"reports":[{"stream":"GLOBAL_TO_mokuzai","partial":true,"durables":[{"agent_id":"mok-sup","pending":3}]},{"stream":"GLOBAL_TO_other","partial":true,"self_reported":true,"self_reported_seats":[{"agent_id":"ops-supervisor-1","reported":true,"oldest_pending_s":900,"over_bound":true},{"agent_id":"ops-supervisor-2","reported":true,"oldest_pending_s":20},{"agent_id":"ops-supervisor-3","reported":false}]}]}' >"$FIX/global.json"
  out="$(run "${base[@]}")"
  grep -qF -- '- OVER-BOUND global-self-reported ops-supervisor-1 900s' <<<"$out" && ok "S1 a self-reported seat over the bound is named as self-reported, with its age" || bad "S1 line" "$out"
  ! grep -q -- '- OVER-BOUND global ops-supervisor' <<<"$out" && ok "S1 and is not named as a stream read" || bad "S1 plain line" "$out"
  ! grep -qF 'ops-supervisor-2 ' <<<"$(grep OVER-BOUND <<<"$out")" && ok "S1 a self-reported seat under the bound is not named" || bad "S1 under" "$out"
  grep -qF 'global self-reported 1 over-bound, 1 not reported' <<<"$out" && ok "S1 the count says self-reported, with the unreported seat counted apart" || bad "S1 count" "$out"
  ! grep -qF 'global 0 over-bound' <<<"$out" && ok "S1 and no stream-read zero stands for the cluster that was not read" || bad "S1 zero" "$out"
  [[ "$(cat "$root/rc")" == 0 ]] && ok "S1 the exit status is unchanged" || bad "S1 rc" "$(cat "$root/rc")"
  # S2: nothing but the caller's own partial read: global is not read
  echo '{"reports":[{"stream":"GLOBAL_TO_mokuzai","partial":true,"durables":[{"agent_id":"mok-sup","pending":3}]}]}' >"$FIX/global.json"
  out="$(run "${base[@]}")"
  grep -qF 'global not read' <<<"$out" && ok "S2 a partial own-cluster read alone prints global not read" || bad "S2 count" "$out"
  # S3: a full read of one stream beside a self-reported one: both are counted, apart
  echo '{"reports":[{"stream":"GLOBAL_TO_kinu","durables":[{"agent_id":"kinu-sup","over_bound":true,"oldest_unread_age_seconds":800}]},{"stream":"GLOBAL_TO_other","partial":true,"self_reported":true,"self_reported_seats":[{"agent_id":"ops-supervisor-1","reported":true,"oldest_pending_s":900,"over_bound":true}]}]}' >"$FIX/global.json"
  out="$(run "${base[@]}")"
  grep -qF 'global 1 over-bound, self-reported 1 over-bound' <<<"$out" && ok "S3 a full read and a self-reported one are counted apart" || bad "S3 count" "$out"
  grep -qF -- '- OVER-BOUND global kinu-sup 800s' <<<"$out" && ok "S3 the full read's seat keeps its plain line" || bad "S3 plain line" "$out"
  # S4: a cluster whose presence rows all failed to read: a seatless self-reported report is not read, and the rows are counted
  echo '{"reports":[{"stream":"GLOBAL_TO_mokuzai","partial":true,"durables":[{"agent_id":"mok-sup","pending":3}]},{"stream":"GLOBAL_TO_other","partial":true,"self_reported":true,"unreadable_rows":2}]}' >"$FIX/global.json"
  out="$(run "${base[@]}")"
  grep -qF 'global not read, 2 rows unreadable' <<<"$out" && ok "S4 a seatless self-reported report reads as not read, with its unreadable rows counted" || bad "S4 count" "$out"
  ! grep -qF 'self-reported 0 over-bound' <<<"$out" && ok "S4 and is not a quiet zero" || bad "S4 zero" "$out"
  # S5: some seats read and some rows did not: the unreadable rows ride on the self-reported part
  echo '{"reports":[{"stream":"GLOBAL_TO_other","partial":true,"self_reported":true,"self_reported_seats":[{"agent_id":"ops-supervisor-1","reported":true,"oldest_pending_s":900,"over_bound":true}],"unreadable_rows":1}]}' >"$FIX/global.json"
  out="$(run "${base[@]}")"
  grep -qF 'global self-reported 1 over-bound, 1 row unreadable' <<<"$out" && ok "S5 seats and unreadable rows are both named" || bad "S5 count" "$out"
  # S6: a full read beside a seatless unreadable cluster keeps its count and names the rows
  echo '{"reports":[{"stream":"GLOBAL_TO_kinu","durables":[{"agent_id":"kinu-sup","over_bound":true,"oldest_unread_age_seconds":800}]},{"stream":"GLOBAL_TO_other","partial":true,"self_reported":true,"unreadable_rows":3}]}' >"$FIX/global.json"
  out="$(run "${base[@]}")"
  grep -qF 'global 1 over-bound, 3 rows unreadable' <<<"$out" && ok "S6 a full read keeps its count and the unreadable rows are named" || bad "S6 count" "$out"

  # C: DIRECTOR_CLUSTER. freebusy passes it through when the caller set it, never invents one, and says in a GAP when the
  # read came back self-reported only because it is unset.
  nocl='"warnings":["DIRECTOR_CLUSTER is unset, so no stream was read by name; every cluster, this one included, is self-reported"]'
  echo '{"reports":[{"stream":"GLOBAL_TO_other","partial":true,"self_reported":true,'"$nocl"',"self_reported_seats":[{"agent_id":"ops-supervisor-1","reported":true,"oldest_pending_s":30}]}]}' >"$FIX/global.json"
  rm -f "$FIX/mcp.env"
  out="$(run "${base[@]}" DIRECTOR_CLUSTER=kinu)"
  grep -qx 'DIRECTOR_CLUSTER=kinu' "$FIX/mcp.env" && ok "C1 a DIRECTOR_CLUSTER the caller set reaches the global read" || bad "C1 pass-through" "$(cat "$FIX/mcp.env" 2>&1)"
  ! grep -q 'GAP mail: DIRECTOR_CLUSTER' <<<"$out" && ok "C1 and no unset GAP is printed when it is set" || bad "C1 gap" "$out"
  rm -f "$FIX/mcp.env"
  # a seat that runs this verifier has DIRECTOR_CLUSTER set; run is env -i, so the script must still see it unset
  export DIRECTOR_CLUSTER=inherited-from-the-verifier-seat
  out="$(run "${base[@]}")"
  unset DIRECTOR_CLUSTER
  grep -qx 'DIRECTOR_CLUSTER=unset' "$FIX/mcp.env" && ok "C2 an unset DIRECTOR_CLUSTER stays unset (no default is invented)" || bad "C2 no default" "$(cat "$FIX/mcp.env" 2>&1)"
  grep -q 'GAP mail: DIRECTOR_CLUSTER is unset' <<<"$out" && ok "C2 a read that came back self-reported for want of it prints a GAP that names the variable" || bad "C2 gap" "$out"
  grep -q 'GAP mail: DIRECTOR_CLUSTER is unset.*set it' <<<"$out" && ok "C2 and says to set it to read this cluster's stream by name" || bad "C2 advice" "$out"
  # C3: unset, but the read did not come back for that reason (a full read): no GAP
  echo '{"reports":[{"stream":"GLOBAL_TO_kinu","durables":[{"agent_id":"kinu-sup","pending":1}]}]}' >"$FIX/global.json"
  out="$(run "${base[@]}")"
  ! grep -q 'GAP mail: DIRECTOR_CLUSTER' <<<"$out" && ok "C3 no unset GAP when the read does not carry the unset warning" || bad "C3 gap" "$out"

  # D (I-476): the operator's seat.env is a home for DIRECTOR_CLUSTER and the three observer settings, read through
  # `director env` and only for keys the caller's own environment lacks. Nothing is derived, and nothing else in the file
  # (the broker url, the agent id) reaches the mail read.
  dh="$root/home/.director"; mkdir -p "$dh/bin"
  cp "$here/../../../scripts/director" "$dh/bin/director"; chmod +x "$dh/bin/director"
  echo '{"reports":[{"stream":"GLOBAL_TO_other","partial":true,"self_reported":true,'"$nocl"',"self_reported_seats":[{"agent_id":"ops-supervisor-1","reported":true,"oldest_pending_s":30}]}]}' >"$FIX/global.json"
  printf '%s\n' 'DIRECTOR_AGENT_ID=seat-file-director' 'DIRECTOR_CLUSTER=kinu' 'NATS_URL=nats://127.0.0.1:4999' \
    'DIRECTOR_HUB_OBSERVER_URL=tls://hub.example.invalid:4222' "DIRECTOR_HUB_OBSERVER_NKEY=$root/observer.nk" "DIRECTOR_HUB_OBSERVER_CA=$root/hub-ca.pem" >"$dh/seat.env"
  rm -f "$FIX/mcp.env"
  out="$(run "${base[@]}")"
  grep -qx 'DIRECTOR_CLUSTER=kinu' "$FIX/mcp.env" && grep -qx 'DIRECTOR_HUB_OBSERVER_URL=tls://hub.example.invalid:4222' "$FIX/mcp.env" \
    && grep -qx "DIRECTOR_HUB_OBSERVER_NKEY=$root/observer.nk" "$FIX/mcp.env" && grep -qx "DIRECTOR_HUB_OBSERVER_CA=$root/hub-ca.pem" "$FIX/mcp.env" \
    && ok "D1 the cluster and the three observer settings in seat.env reach the global read" || bad "D1 seat.env values" "$(cat "$FIX/mcp.env" 2>&1)"
  ! grep -q 'GAP mail: DIRECTOR_CLUSTER' <<<"$out" && ok "D1 and the unset GAP is not printed once the file supplies the cluster" || bad "D1 gap" "$out"
  grep -qx 'NATS_URL=unset' "$FIX/mcp.env" && grep -qx 'DIRECTOR_AGENT_ID=unset' "$FIX/mcp.env" \
    && ok "D1 nothing else in seat.env (the broker url, the agent id) reaches the read" || bad "D1 only four keys" "$(cat "$FIX/mcp.env" 2>&1)"
  rm -f "$FIX/mcp.env"
  out="$(run "${base[@]}" DIRECTOR_CLUSTER=other DIRECTOR_HUB_OBSERVER_URL=tls://caller.example.invalid:4222)"
  grep -qx 'DIRECTOR_CLUSTER=other' "$FIX/mcp.env" && grep -qx 'DIRECTOR_HUB_OBSERVER_URL=tls://caller.example.invalid:4222' "$FIX/mcp.env" \
    && grep -qx "DIRECTOR_HUB_OBSERVER_NKEY=$root/observer.nk" "$FIX/mcp.env" \
    && ok "D2 the caller's environment beats the file, key by key, and the file fills the rest" || bad "D2 precedence" "$(cat "$FIX/mcp.env" 2>&1)"
  # D3: no seat.env at all: nothing is invented, and the unset GAP is the one C2 prints
  rm -f "$dh/seat.env" "$FIX/mcp.env"
  out="$(run "${base[@]}")"
  grep -qx 'DIRECTOR_CLUSTER=unset' "$FIX/mcp.env" && grep -qx 'DIRECTOR_HUB_OBSERVER_URL=unset' "$FIX/mcp.env" \
    && grep -q 'GAP mail: DIRECTOR_CLUSTER is unset' <<<"$out" && ! grep -q 'seat.env' <<<"$out" \
    && ok "D3 with no seat.env nothing is set, the unset GAP stands, and no seat.env GAP is printed" || bad "D3 no file" "$(cat "$FIX/mcp.env" 2>&1) | $out"
  # D4: a bad line is a GAP naming the file, nothing from the file is used, and the mail line still prints
  printf '%s\n' 'DIRECTOR_CLUSTER=kinu' 'LD_PRELOAD=/nowhere' >"$dh/seat.env"
  rm -f "$FIX/mcp.env"
  out="$(run "${base[@]}")"
  grep -q "GAP mail: director env could not read $dh/seat.env" <<<"$out" && grep -qx 'DIRECTOR_CLUSTER=unset' "$FIX/mcp.env" \
    && grep -qF 'mail: local' <<<"$out" \
    && ok "D4 a bad seat.env line is a GAP naming the file, uses nothing from it, and the run still prints its mail line" || bad "D4 bad file" "$(cat "$FIX/mcp.env" 2>&1) | $out"
  # D5: no installed director: nothing to read, no GAP (a host that never installed it is not a failed read)
  printf '%s\n' 'DIRECTOR_CLUSTER=kinu' >"$dh/seat.env"; rm -f "$dh/bin/director" "$FIX/mcp.env"
  out="$(run "${base[@]}")"
  grep -qx 'DIRECTOR_CLUSTER=unset' "$FIX/mcp.env" && ! grep -q 'seat.env' <<<"$out" \
    && ok "D5 with no installed director there is nothing to read and no seat.env GAP" || bad "D5 no director" "$(cat "$FIX/mcp.env" 2>&1) | $out"
  rm -f "$dh/seat.env"
}


# E1: no marvel on PATH. The seats come from director's roster (presence rows), their
# states from presence age and pending unread, the lanes from the asks rollup, and the
# summary says source: roster. A seat with old presence, or any seat when unread cannot
# be read, is unknown and never free.
case_no_marvel() {
  fixtures; new_state; conf3
  local nb="$root/bin-nomarvel" base
  rm -rf "$nb"; mkdir -p "$nb"
  for t in director-mcp bd gh ssh; do ln -s "$root/bin/$t" "$nb/$t"; done
  base=(FREEBUSY_DIRECTOR_MCP="$root/bin/director-mcp")
  jq -n -c '{read_at: "2026-10-21T00:05:00Z", rows: [
    {agent_id: "crew-builder-1", team: "crew", role: "builder", instance: "01A", age_seconds: 12, fresh: true},
    {agent_id: "crew-builder-2", team: "crew", role: "builder", instance: "01B", age_seconds: 20, fresh: true},
    {agent_id: "ops-envoy-1", team: "ops", role: "envoy", instance: "01C", age_seconds: 600, fresh: false},
    {agent_id: "crew-builder-3", team: "crew", role: "builder", instance: "01D", age_seconds: 5, fresh: true}],
    warnings: ["presence.ops.ops-envoy-1.01C: the presence record is not JSON, so it is not fresh"]}' >"$FIX/roster.json"
  jq -n -c '{durables: [{agent_id: "crew-builder-1", instance: "01A", live: true, pending: 3}, {agent_id: "crew-builder-2", instance: "01B", live: true, pending: 0}]}' >"$FIX/unread.plain.json"
  out="$(run PATH="$nb:/usr/bin:/bin" "${base[@]}")"
  [[ "$(cat "$root/rc")" == 0 ]] && ok "E1 exits 0 with no marvel on PATH" || bad "E1 rc" "$(cat "$root/rc")"
  grep -q 'source: roster' <<<"$out" && ok "E1 the summary says source: roster" || bad "E1 summary" "$out"
  [[ "$(seat seats crew-builder-1)" == busy ]] && ok "E1 a seat with unread mail waiting reads busy" || bad "E1 busy" "$(seat seats crew-builder-1)"
  [[ "$(seat seats crew-builder-2)" == free ]] && ok "E1 a fresh seat with nothing waiting reads free" || bad "E1 free" "$(seat seats crew-builder-2)"
  [[ "$(seat seats crew-builder-3)" == unknown ]] && ok "E1 a fresh seat with no unread row is unknown, never free" || bad "E1 no unread row" "$(seat seats crew-builder-3)"
  grep -q 'GAP roster: presence.ops.ops-envoy-1.01C' <<<"$out" && ok "E1 a roster warning is printed as a GAP" || bad "E1 roster warning" "$out"
  [[ "$(seat seats ops-envoy-1)" == unknown ]] && ok "E1 a seat with old presence is unknown, never free" || bad "E1 old" "$(seat seats ops-envoy-1)"
  [[ "$(jq -r 'select(.name=="crew-builder-2") | .source' "$state/freebusy/seats.jsonl")" == roster ]] && ok "E1 every roster row says source: roster" || bad "E1 row source" "$(cat "$state/freebusy/seats.jsonl")"
  grep -q 'duty cells absent' <<<"$out" && ok "E1 the count line says the duty cells are absent" || bad "E1 duty note" "$out"
  ! grep -q 'GAP clusters: marvel' <<<"$out" && ok "E1 no marvel GAP is printed for the cluster read it does not make" || bad "E1 gap noise" "$out"
  [[ "$(jq -r 'select(.lane=="crew/builder") | .seats.busy' "$state/freebusy/lanes.jsonl")" == 1 ]] && ok "E1 the lanes are built from the roster rows" || bad "E1 lanes" "$(cat "$state/freebusy/lanes.jsonl")"
  [[ ! -e "$FIX/forbidden.log" && ! -s "$FIX/marvel.log" ]] && ok "E1 nothing but director-mcp was called" || bad "E1 calls" "$(cat "$FIX/forbidden.log" 2>&1)"
  # unread unreadable: nothing reads free
  touch "$FIX/unread.plain.fail"
  out="$(run PATH="$nb:/usr/bin:/bin" "${base[@]}")"; rm -f "$FIX/unread.plain.fail"
  [[ "$(seat seats crew-builder-2)" == unknown ]] && grep -q 'GAP roster: .*unread' <<<"$out" && ok "E1 with unread unreadable a fresh seat is unknown, with a GAP" || bad "E1 unread gap" "$(seat seats crew-builder-2) $out"
  # roster unreadable: no seat is invented, and it is a GAP
  touch "$FIX/roster.fail"
  out="$(run PATH="$nb:/usr/bin:/bin" "${base[@]}")"; rm -f "$FIX/roster.fail"
  grep -q 'GAP roster: director-mcp roster' <<<"$out" && [[ "$(wc -l <"$state/freebusy/seats.jsonl" | tr -d ' ')" == 0 ]] && ok "E1 an unreadable roster is a GAP and lists no seat" || bad "E1 roster gap" "$out"
}

# --- devch give-ups (director#859): the launcher's devch-failed.log, read on this host only ---
dv_line() { printf '%s seat=%s exit=%s %s\n' "$1" "$2" "$3" "${4:-the dialog was still showing}"; }
dv_presence() { # dv_presence AGENT TS: the seat's presence row in the unread read freebusy already makes
  jq -c --arg a "$1" --arg t "$2" '.durables |= map(if .agent_id == $a then .presence = {key: ("presence." + $a), state: "live", ts: $t, rev: "1"} else . end)' \
    "$FIX/unread.json" >"$FIX/unread.json.new" && mv "$FIX/unread.json.new" "$FIX/unread.json"
}
dv_class() { hval seat ".seat==\"$1\"" .class; }
case_devch() {
  local base=(FREEBUSY_DIRECTOR_MCP="$root/bin/director-mcp") out sha T1=2026-10-20T23:50:00Z T2=2026-10-20T23:55:00Z T3=2026-10-21T00:00:00Z T4=2026-10-21T00:03:00Z
  local R3="exit 3 at 2026-10-21T000000Z"
  local row='[{"agent_id":"crew-builder-2","state":"live","age":0,"over":false}]'
  # D1 a give-up line and no presence row at all: held, class devch-give-up, source devch-log
  fixtures; new_state; conf3; unread "$row"
  dv_line "$T3" crew-builder-2 3 >"$FIX/devch-failed.log"
  sha="$(shasum -a 256 "$FIX/devch-failed.log" | cut -d' ' -f1)"
  out="$(run "${base[@]}")"
  [[ "$(cat "$root/rc")" == 0 ]] && ok "D1 exits 0" || bad "D1 exits 0"
  [[ "$(dv_class crew-builder-2)" == devch-give-up ]] && ok "D1 a give-up with no later presence reads held at the dev-channels prompt" || bad "D1 held" "$(hrows seat)"
  [[ "$(hval seat '.seat=="crew-builder-2"' .source)" == devch-log && "$(hval seat '.seat=="crew-builder-2"' .reason)" == "$R3" ]] && ok "D1 its source is devch-log and its reason names the exit and the time of the give-up line" || bad "D1 source" "$(hrows seat)"
  grep -q '1 blocked' <<<"$out" && ok "D1 the count line counts it as blocked" || bad "D1 count" "$out"
  grep -q 'devch.*this host' <<<"$out" && ok "D1 the output says the file is read on this host only" || bad "D1 scope note" "$out"
  [[ "$(shasum -a 256 "$FIX/devch-failed.log" | cut -d' ' -f1)" == "$sha" ]] && ok "D1 the log is left as it was" || bad "D1 log changed"
  ! grep -q -v -E '^(unread --json( --older-than 300s| --global)?|asks --json|roster --json)$' "$FIX/mcp.log" && ok "D1 no bus read beyond the ones freebusy already makes" || bad "D1 new bus read" "$(cat "$FIX/mcp.log")"
  # D2 a presence row newer than the line: not held; an older one: still held
  dv_presence crew-builder-2 "$T4"
  out="$(run "${base[@]}")"
  [[ -z "$(dv_class crew-builder-2)" ]] && ok "D2 a fresh presence row newer than the give-up clears it" || bad "D2 cleared" "$(hrows seat)"
  unread "$row"; dv_presence crew-builder-2 "$T2"
  out="$(run "${base[@]}")"
  [[ "$(dv_class crew-builder-2)" == devch-give-up ]] && ok "D2 a presence row older than the give-up does not clear it" || bad "D2 older presence" "$(hrows seat)"
  # D3 two lines for one seat: the latest by time decides, whatever the file order
  unread "$row"; dv_presence crew-builder-2 "$T2"
  { dv_line "$T3" crew-builder-2 3; dv_line "$T1" crew-builder-2 2; } >"$FIX/devch-failed.log"
  out="$(run "${base[@]}")"
  [[ "$(dv_class crew-builder-2)" == devch-give-up && "$(hval seat '.seat=="crew-builder-2"' .reason)" == "$R3" ]] && ok "D3 the later line decides when it is first in the file" || bad "D3 order" "$(hrows seat)"
  unread "$row"; dv_presence crew-builder-2 "$T4"
  { dv_line "$T1" crew-builder-2 2; dv_line "$T3" crew-builder-2 3; } >"$FIX/devch-failed.log"
  out="$(run "${base[@]}")"
  [[ -z "$(dv_class crew-builder-2)" ]] && ok "D3 presence newer than the latest line clears the seat" || bad "D3 cleared" "$(hrows seat)"
  unread "$row"; dv_presence crew-builder-2 "$T2"
  { dv_line "$T1" crew-builder-2 2; dv_line "$T3" crew-builder-2 3; } >"$FIX/devch-failed.log"
  out="$(run "${base[@]}")"
  [[ "$(dv_class crew-builder-2)" == devch-give-up && "$(hval seat '.seat=="crew-builder-2"' .reason)" == "$R3" ]] && ok "D3 the later line decides when it is last in the file" || bad "D3 later last" "$(hrows seat)"
  # D4 a missing file is a GAP, never none held
  rm -f "$FIX/devch-failed.log"; unread "$row"
  out="$(run "${base[@]}")"
  grep -q 'GAP devch: .*not readable' <<<"$out" && ok "D4 a missing log is a GAP" || bad "D4 gap" "$out"
  [[ -z "$(dv_class crew-builder-2)" ]] && ok "D4 and no seat is listed held from it" || bad "D4 held" "$(hrows seat)"
  # D5 a malformed line is skipped and counted, and the good line beside it still counts
  { echo 'not a log line'; dv_line "$T3" crew-builder-2 4; echo "2026-10-21T00:00:00Z seat=crew-builder-2 exit=x broken"; } >"$FIX/devch-failed.log"
  out="$(run "${base[@]}")"
  grep -q 'devch: 2 malformed lines skipped' <<<"$out" && ok "D5 malformed lines are skipped and counted" || bad "D5 count" "$out"
  [[ "$(dv_class crew-builder-2)" == devch-give-up ]] && ok "D5 the good line still counts" || bad "D5 good line" "$(hrows seat)"
  # D6 a seat named only in another cluster's rows, or in none, is not judged from this host's file
  { dv_line "$T3" ops-supervisor-1 1; dv_line "$T3" desk-reviewer-1 1; dv_line "$T3" no-such-seat 1; } >"$FIX/devch-failed.log"
  out="$(run "${base[@]}")"
  [[ -z "$(hrows seat)" ]] && ok "D6 a seat of another cluster, or of none, is not judged held" || bad "D6 judged" "$(hrows seat)"
  # D7 an empty file holds nobody and is no GAP
  : >"$FIX/devch-failed.log"
  out="$(run "${base[@]}")"
  [[ -z "$(hrows seat)" ]] && ! grep -q 'GAP devch' <<<"$out" && ok "D7 an empty log is neither a hold nor a GAP" || bad "D7 empty" "$out"
  # D8 presence unreadable while a give-up awaits judging: a GAP, and nothing is called held
  dv_line "$T3" crew-builder-2 3 >"$FIX/devch-failed.log"; touch "$FIX/unread.fail"
  out="$(run "${base[@]}")"; rm -f "$FIX/unread.fail"
  grep -q 'GAP devch: .*presence' <<<"$out" && [[ -z "$(dv_class crew-builder-2)" ]] && ok "D8 with presence unread the give-up is a GAP, not a hold" || bad "D8 presence gap" "$out"
  # D11 a timestamp of the right shape that is no time (month 99, or Feb 30) is a malformed line, never a hold
  fixtures; new_state; conf3; unread "$row"
  { dv_line 2026-99-99T99:99:99Z crew-builder-2 3; } >"$FIX/devch-failed.log"
  out="$(run "${base[@]}")"
  [[ -z "$(dv_class crew-builder-2)" ]] && ! grep -q 'GAP devch' <<<"$out" && grep -q 'devch: 1 malformed line skipped' <<<"$out" && ok "D11 an impossible timestamp is a malformed line, not a hold" || bad "D11 impossible" "$out | $(hrows seat)"
  { dv_line "$T1" crew-builder-2 2; dv_line 2026-02-30T00:00:00Z crew-builder-2 3; } >"$FIX/devch-failed.log"
  out="$(run "${base[@]}")"
  [[ "$(dv_class crew-builder-2)" == devch-give-up && "$(hval seat '.seat=="crew-builder-2"' .reason)" == "exit 2 at 2026-10-20T235000Z" ]] && grep -q 'devch: 1 malformed line skipped' <<<"$out" && ok "D11 a Feb 30 line is skipped and the valid line beside it decides" || bad "D11 feb30" "$out | $(hrows seat)"
  # D12 a log that exists but cannot be read is a GAP, never none held (made unreadable on the scratch copy)
  dv_line "$T3" crew-builder-2 3 >"$FIX/devch-failed.log"; chmod 000 "$FIX/devch-failed.log"
  if [[ -r "$FIX/devch-failed.log" ]]; then
    echo "SKIP D12 the file is still readable after chmod 000 (running as root?)"
  else
    out="$(run "${base[@]}")"
    grep -q 'GAP devch: .*not readable' <<<"$out" && [[ -z "$(dv_class crew-builder-2)" ]] && ok "D12 an unreadable log is a GAP and lists no seat" || bad "D12 unreadable" "$out | $(hrows seat)"
  fi
  chmod 600 "$FIX/devch-failed.log"
  # D13 presence that exits 0 with nothing on stdout (the bus down) is a GAP, never none held; and a read that cannot be compared is a GAP
  touch "$FIX/unread.down"
  out="$(run "${base[@]}")"; rm -f "$FIX/unread.down"
  grep -q 'GAP devch: the presence rows were not read' <<<"$out" && [[ -z "$(dv_class crew-builder-2)" ]] && ok "D13 presence empty with exit 0 is a GAP, not a hold and not a clear" || bad "D13 down" "$out | $(hrows seat)"
  jq -c '.durables |= map(if .agent_id == "crew-builder-2" then .presence = "not an object" else . end)' "$FIX/unread.json" >"$FIX/unread.json.new" && mv "$FIX/unread.json.new" "$FIX/unread.json"
  out="$(run "${base[@]}")"
  grep -q 'GAP devch: .*could not be compared' <<<"$out" && [[ -z "$(dv_class crew-builder-2)" ]] && ok "D13 a presence read that cannot be compared is a GAP, never a hold" || bad "D13 compare" "$out | $(hrows seat)"
  # D14 only the seat's own presence clears it: a newer row on another seat, or on a seat whose name starts with it, does not
  local row2='[{"agent_id":"crew-builder-2","state":"live","age":0,"over":false},{"agent_id":"crew-builder-20","state":"live","age":0,"over":false},{"agent_id":"crew-builder-1","state":"live","age":0,"over":false}]'
  unread "$row2"; dv_presence crew-builder-20 "$T4"; dv_presence crew-builder-1 "$T4"
  dv_line "$T3" crew-builder-2 3 >"$FIX/devch-failed.log"
  out="$(run "${base[@]}")"
  [[ "$(dv_class crew-builder-2)" == devch-give-up ]] && ok "D14 newer presence on crew-builder-20 and crew-builder-1 does not clear crew-builder-2" || bad "D14 other seat" "$(hrows seat)"
  dv_presence crew-builder-2 "$T4"
  out="$(run "${base[@]}")"
  [[ -z "$(dv_class crew-builder-2)" ]] && ok "D14 its own newer presence clears it" || bad "D14 own" "$(hrows seat)"
  # D9 the seat must be running on this host's cluster
  fixtures; new_state; conf3
  sess alpha.sessions 'wsa crew builder crew-builder-2 4m 0% stopped healthy'
  dv_line "$T3" crew-builder-2 3 >"$FIX/devch-failed.log"
  out="$(run "${base[@]}")"
  [[ -z "$(dv_class crew-builder-2)" ]] && ok "D9 a seat that is not running is not held" || bad "D9 stopped" "$(hrows seat)"
  # D10 no marvel: the log is not judged, and the output says so
  fixtures; new_state; conf3
  dv_line "$T3" crew-builder-2 3 >"$FIX/devch-failed.log"
  jq -n -c '{read_at: "2026-10-21T00:05:00Z", rows: [{agent_id: "crew-builder-2", team: "crew", role: "builder", instance: "01B", age_seconds: 20, fresh: true}]}' >"$FIX/roster.json"
  jq -n -c '{durables: [{agent_id: "crew-builder-2", instance: "01B", live: true, pending: 0}]}' >"$FIX/unread.plain.json"
  local nb="$root/bin-nomarvel-dv"
  rm -rf "$nb"; mkdir -p "$nb"
  for t in director-mcp bd gh ssh; do ln -s "$root/bin/$t" "$nb/$t"; done
  out="$(run PATH="$nb:/usr/bin:/bin" "${base[@]}")"
  grep -q 'devch: .*not read without marvel' <<<"$out" && [[ -z "$(dv_class crew-builder-2)" ]] && ok "D10 with no marvel the log is not judged, and the output says so" || bad "D10 roster mode" "$out"
}

# aae-orc-0tr7z: a seat whose cue never proved is named "cue not bound". Ages are read_at minus
# connected_at, both the roster's own times. A young seat is not named, an unjudgeable one is named apart.
cue_rows() {
  jq -n -c '{read_at: "2026-10-21T00:05:00Z", rows: [
    {agent_id: "never", fresh: true, cue: "unverified", cue_nonces_sent: 3, connected_at: "2026-10-20T23:05:00Z"},
    {agent_id: "at-the-wait", fresh: true, cue: "unverified", cue_nonces_sent: 0, connected_at: "2026-10-21T00:00:00Z"},
    {agent_id: "no-start", fresh: true, cue: "unverified", cue_nonces_sent: 0},
    {agent_id: "future-start", fresh: true, cue: "unverified", cue_nonces_sent: 0, connected_at: "2026-10-21T00:10:00Z"},
    {agent_id: "cue-off", fresh: true, cue: "off", cue_nonces_sent: 0, connected_at: "2026-10-20T23:05:00Z"},
    {agent_id: "young", fresh: true, cue: "unverified", cue_nonces_sent: 0, connected_at: "2026-10-21T00:00:01Z"},
    {agent_id: "proved", fresh: true, cue: "unverified", cue_nonces_sent: 1, cue_proved_at: "2026-10-20T23:10:00Z", connected_at: "2026-10-20T23:05:00Z"},
    {agent_id: "live", fresh: true, cue: "live", cue_nonces_sent: 0, cue_proved_at: "2026-10-20T23:10:00Z", connected_at: "2026-10-20T23:05:00Z"},
    {agent_id: "old-shim", fresh: true, cue: "unverified", connected_at: "2026-10-20T23:05:00Z"},
    {agent_id: "stale", fresh: false, cue: "unverified", cue_nonces_sent: 0, connected_at: "2026-10-20T23:05:00Z"},
    {agent_id: "no-cue", fresh: true, connected_at: "2026-10-20T23:05:00Z"}]}' >"$FIX/roster.json"
}
cue_lines() { grep '^- cue not ' <<<"$1" | LC_ALL=C sort || true; }
case_cue_bound() {
  local want
  want="$(printf '%s\n' '- cue not bound: at-the-wait, connected 300s ago' '- cue not bound: never, connected 3600s ago' \
    '- cue not judged: future-start (no usable start time)' '- cue not judged: no-start (no usable start time)' \
    '- cue not judged: old-shim (its shim publishes no proof fields)')"
  fixtures; new_state; conf3; cue_rows
  out="$(run)"
  [[ "$(cue_lines "$out")" == "$want" ]] && ok "C1 the never-proved seat is named, the unjudged one apart, no other" || bad "C1 cue lines" "$(cue_lines "$out")"
  [[ "$(cat "$root/rc")" == 0 ]] && ok "C1 a diagnostic: exit 0" || bad "C1 rc" "$(cat "$root/rc")"
  fixtures; new_state; conf3; touch "$FIX/roster.fail"
  out="$(run)"; rm -f "$FIX/roster.fail"
  grep -q '^- GAP cue: director-mcp roster' <<<"$out" && [[ -z "$(cue_lines "$out")" ]] && ok "C2 an unread roster is a GAP and names no seat" || bad "C2 cue gap" "$out"
  fixtures; new_state; conf3; cue_rows
  local nb="$root/bin-nomarvel-cue"
  rm -rf "$nb"; mkdir -p "$nb"
  for t in director-mcp bd gh ssh; do ln -s "$root/bin/$t" "$nb/$t"; done
  jq -n -c '{durables: []}' >"$FIX/unread.plain.json"
  out="$(run PATH="$nb:/usr/bin:/bin" FREEBUSY_DIRECTOR_MCP="$root/bin/director-mcp")"
  [[ "$(cue_lines "$out")" == "$want" ]] && ok "C3 the same lines with no marvel on PATH" || bad "C3 cue lines" "$out"
  fixtures; new_state; conf3; echo 'not json' >"$FIX/roster.json"
  out="$(run)"
  grep -q '^- GAP cue: director-mcp roster was not read' <<<"$out" && [[ -z "$(cue_lines "$out")" ]] && ok "C4 a roster that prints no JSON is a GAP and names no seat" || bad "C4 cue gap" "$out"
  fixtures; new_state; conf3
  out="$(run FREEBUSY_DIRECTOR_MCP="$root/nope")"
  grep -q '^- GAP cue: director-mcp not found' <<<"$out" && [[ -z "$(cue_lines "$out")" ]] && ok "C5 a missing director-mcp is a GAP and names no seat" || bad "C5 cue gap" "$out"
  fixtures; new_state; conf3; cue_rows
  jq -c '.read_at = "yesterday"' "$FIX/roster.json" >"$FIX/roster.tmp" && mv "$FIX/roster.tmp" "$FIX/roster.json"
  out="$(run)"
  grep -qx -- '- cue not judged: never (no usable start time)' <<<"$out" && ! grep -q '^- cue not bound' <<<"$out" && ok "C6 an unreadable read_at judges no seat unbound" || bad "C6 read_at" "$(cue_lines "$out")"
  fixtures; new_state; conf3; echo 20 >"$FIX/roster.hang"
  out="$(run FREEBUSY_CALL_TIMEOUT=2)"
  grep -q '^- GAP cue: director-mcp roster gave no answer within 2s' <<<"$out" && [[ -z "$(cue_lines "$out")" ]] && ok "C7 a hanging roster call is a GAP within the call timeout" || bad "C7 cue hang" "$out"
}

for FB_BASH in $BASHES; do
  export FB_BASH
  echo "== $FB_BASH =="
  if ! "$FB_BASH" -n "$FB"; then bad "0  bash -n ($FB_BASH)"; else ok "0  bash -n passes ($FB_BASH)"; fi
  case_all_read; case_parked; case_cluster_down; case_asks; case_modes
  case_no_writes; case_health; case_concurrent; case_hung_read; case_flow_and_turn; case_conf; case_formats; case_lock_age; case_empty_list; case_discovery; case_lock_min; case_over_bound; case_i467; case_no_marvel; case_devch; case_cue_bound
done

echo "$pass passed, $fail failed"
[[ "$fail" -eq 0 ]]
