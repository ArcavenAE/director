#!/usr/bin/env bash
# Prove scripts/director-tape-bus starts a local NATS server for the director
# tapes that stays on loopback, on a port of its own, and never reaches another
# bus (aae-orc-xdoce):
#   start    prints NATS_URL and TAPE_BUS_DIR, and the server answers there
#   streams  AGENT_INBOX, AGENT_AUDIT and the AGENT_STATE bucket exist as the
#            README's "Run the bus" section declares them, and a publish to an
#            inbox subject lands in AGENT_INBOX
#   scratch  the store, the log and the child's HOME are under the run's own dir
#   loopback one client listener on 127.0.0.1; no leafnode, route, websocket,
#            mqtt or monitoring listener in the server's log
#   isolated a decoy listener named by NATS_URL, with DIRECTOR_NATS_* and
#            MARVEL_SOCKET set in the caller's environment, gets no connection
#   ports    the live ports are refused, a port in use is refused, and a port
#            asked for is used
#   stop     ends the server it started by pid, and refuses a pid file that
#            names some other process, which it leaves running
#   refusals a missing tool and a non-empty --dir are refused before a server starts
#
# Throwaway nats-server processes on random loopback ports, in a scratch home.
# The hub's and the local broker's ports 3307, 4222, 4242, 6785, 7422, 7442,
# 8222 and 8242 are refused. It never reaches a live bus. Run it under a profile
# that denies those ports: the refusal cannot see a port the kernel never draws.
# The scratch directories are left behind; this script removes nothing.
#
# Usage: scripts/verify-director-tape-bus.sh   Exit nonzero on any miss.
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
script="$here/director-tape-bus"
for tool in nats-server nats python3 pgrep; do
  command -v "$tool" >/dev/null || { echo "$tool not on PATH"; exit 2; }
done

pass=0; fail=0
ok()  { echo "PASS $1"; pass=$((pass+1)); }
bad() { echo "FAIL $1${2:+ -- $2}"; fail=$((fail+1)); }

work="$(mktemp -d "${TMPDIR:-/tmp}/tape-bus-verify.XXXXXX")"
mkdir -p "$work/home" "$work/clihome"
pids=()
cleanup() { for p in "${pids[@]:-}"; do kill -TERM "$p" 2>/dev/null || true; done; }
trap cleanup EXIT
trap 'exit 124' TERM
trap 'exit 130' INT

LIVE_PORTS="3307 4222 4242 6785 7422 7442 8222 8242"

# have: the script under test exists and is executable.
have() { [[ -x "$script" ]]; }
# tb ARGS...: run the script in a clean environment with a scratch HOME.
tb() { env -i PATH="$PATH" HOME="$work/home" TMPDIR="$work" bash "$script" "$@"; }
# tbenv VAR=value ... -- ARGS...: the same, with extra variables.
tbenv() {
  local extra=()
  while [[ "$1" != "--" ]]; do extra+=("$1"); shift; done
  shift
  env -i PATH="$PATH" HOME="$work/home" TMPDIR="$work" ${extra[@]+"${extra[@]}"} bash "$script" "$@"
}
field() { sed -n "s/^$1=//p" "$2" | head -n 1; }
# N URL ARGS...: the nats CLI, in a home of its own so that a context it writes
# cannot be mistaken for one the script wrote. It dials loopback only and never a
# live port, whatever URL a script printed: anything else is refused here.
N() {
  local url="$1" port
  port="${url##*:}"
  if [[ ! "$url" =~ ^nats://127\.0\.0\.1:[0-9]+$ ]]; then
    echo "refusing to dial '$url': not a loopback nats URL" >&2; return 97
  fi
  for p in $LIVE_PORTS; do
    if [[ "$port" == "$p" ]]; then echo "refusing to dial the live port $p" >&2; return 97; fi
  done
  env -i PATH="$PATH" HOME="$work/clihome" nats -s "$url" "${@:2}"
}
# adopt OUTPUT: a start that was refused should print nothing, but one that
# wrongly succeeded has left a server running; end it with the others.
adopt() {
  local d
  d="$(printf '%s\n' "$1" | sed -n 's/^TAPE_BUS_DIR=//p' | head -n 1)"
  if [[ -n "$d" && -f "$d/pid" ]]; then pids+=("$(cat "$d/pid")"); fi
  return 0
}
# servers: how many nats-server processes run now, for any user of this host.
servers() { { pgrep -x nats-server || true; } | wc -l | tr -d ' '; }
# child_home PID: the HOME the process was started with.
child_home() {
  if [[ -r "/proc/$1/environ" ]]; then
    tr '\0' '\n' <"/proc/$1/environ" | sed -n 's/^HOME=//p' | head -n 1
  else
    ps eww -p "$1" 2>/dev/null | tr ' ' '\n' | sed -n 's/^HOME=//p' | head -n 1
  fi
}

# start_bus NAME [env...]: start, keeping its output in $work/NAME.out; sets URL, DIR, PID.
URL=""; DIR=""; PID=""
start_bus() {
  local name="$1"; shift
  URL=""; DIR=""; PID=""
  tbenv "$@" -- start >"$work/$name.out" 2>"$work/$name.err" || return 1
  URL="$(field NATS_URL "$work/$name.out")"
  DIR="$(field TAPE_BUS_DIR "$work/$name.out")"
  [[ -n "$DIR" && -f "$DIR/pid" ]] && PID="$(cat "$DIR/pid")"
  [[ -n "$PID" ]] && pids+=("$PID")
  return 0
}
alive() { kill -0 "$1" 2>/dev/null; }

# A listener that counts connections: a stand-in for a live bus.
decoy_start() {
  cat >"$work/decoy.py" <<'PY'
import signal, socket, sys
signal.alarm(600)
s = socket.socket()
s.bind(("127.0.0.1", 0))
s.listen(16)
open(sys.argv[1], "w").write(str(s.getsockname()[1]))
while True:
    c, _ = s.accept()
    open(sys.argv[2], "a").write("hit\n")
    c.close()
PY
  : >"$work/decoy.hits"
  python3 -I "$work/decoy.py" "$work/decoy.port" "$work/decoy.hits" &
  pids+=($!)
  local i
  for i in $(seq 1 50); do [[ -s "$work/decoy.port" ]] && break; sleep 0.1; done
  decoy_port="$(cat "$work/decoy.port")"
}
decoy_hits() { wc -l <"$work/decoy.hits" | tr -d ' '; }

# ---------------------------------------------------------------- start
case_start() {
  local name="start prints NATS_URL and TAPE_BUS_DIR, and the server answers there"
  have || { bad "$name" "scripts/director-tape-bus is missing"; return; }
  if ! start_bus main; then bad "$name" "start exited nonzero: $(cat "$work/main.err")"; return; fi
  local port="${URL##*:}"
  [[ "$URL" =~ ^nats://127\.0\.0\.1:[0-9]+$ ]] || { bad "$name" "NATS_URL was '$URL'"; URL=""; return; }
  [[ -d "$DIR" ]] || { bad "$name" "TAPE_BUS_DIR '$DIR' is not a directory"; URL=""; return; }
  for p in $LIVE_PORTS; do [[ "$port" != "$p" ]] || { bad "$name" "drew the live port $p"; URL=""; return; }; done
  N "$URL" server check connection >/dev/null 2>&1 || { bad "$name" "no answer at $URL"; URL=""; return; }
  ok "$name"
}

# ---------------------------------------------------------------- streams
case_streams() {
  local name="the streams and the bucket are provisioned as the README declares"
  have && [[ -n "$URL" ]] || { bad "$name" "no running bus to read"; return; }
  local inbox audit state
  inbox="$(N "$URL" stream info AGENT_INBOX --json 2>/dev/null || true)"
  audit="$(N "$URL" stream info AGENT_AUDIT --json 2>/dev/null || true)"
  state="$(N "$URL" stream info KV_AGENT_STATE --json 2>/dev/null || true)"
  [[ -n "$inbox" ]] || { bad "$name" "AGENT_INBOX is missing"; return; }
  [[ -n "$audit" ]] || { bad "$name" "AGENT_AUDIT is missing"; return; }
  [[ -n "$state" ]] || { bad "$name" "the AGENT_STATE bucket is missing"; return; }
  local got
  got="$(printf '%s' "$inbox" | python3 -I -c 'import json,sys; c=json.load(sys.stdin)["config"]; print(",".join(sorted(c["subjects"])), c["storage"], c["max_age"])')" || got=ERR
  [[ "$got" == "agent.*.*.*.inbox,agent.*.*.role.*.inbox file 604800000000000" ]] || { bad "$name" "AGENT_INBOX is '$got'"; return; }
  got="$(printf '%s' "$audit" | python3 -I -c 'import json,sys; c=json.load(sys.stdin)["config"]; print(",".join(c["subjects"]), c["storage"])')" || got=ERR
  [[ "$got" == "agent.audit file" ]] || { bad "$name" "AGENT_AUDIT is '$got'"; return; }
  got="$(printf '%s' "$state" | python3 -I -c 'import json,sys; c=json.load(sys.stdin)["config"]; print(c["max_age"], c["storage"])')" || got=ERR
  [[ "$got" == "90000000000 file" ]] || { bad "$name" "AGENT_STATE is '$got'"; return; }
  ok "$name"
}

case_publish() {
  local name="a publish to an inbox subject lands in AGENT_INBOX"
  have && [[ -n "$URL" ]] || { bad "$name" "no running bus to read"; return; }
  N "$URL" pub agent.tape.crew.supervisor.inbox hello >/dev/null 2>&1 || { bad "$name" "the publish failed"; return; }
  local n
  n="$(N "$URL" stream info AGENT_INBOX --json 2>/dev/null | python3 -I -c 'import json,sys; print(json.load(sys.stdin)["state"]["messages"])' 2>/dev/null || echo 0)"
  [[ "$n" == "1" ]] || { bad "$name" "AGENT_INBOX holds $n messages"; return; }
  ok "$name"
}

# ---------------------------------------------------------------- scratch
case_scratch() {
  local name="the store, the log and the child's HOME are under the run's own directory"
  have && [[ -n "$DIR" ]] || { bad "$name" "no running bus to read"; return; }
  local conf="$DIR/nats-server.conf"
  [[ -f "$conf" ]] || { bad "$name" "no $conf"; return; }
  grep -q "store_dir.*$DIR" "$conf" || { bad "$name" "store_dir is not under $DIR: $(grep store_dir "$conf" || true)"; return; }
  [[ -d "$DIR/store" ]] || { bad "$name" "no store directory under $DIR"; return; }
  [[ -s "$DIR/server.log" ]] || { bad "$name" "no server log under $DIR"; return; }
  [[ -d "$work/home/.config/nats" ]] && { bad "$name" "something wrote a nats context under the caller's HOME"; return; }
  local child_home_dir
  child_home_dir="$(child_home "$PID")"
  [[ -n "$child_home_dir" ]] || { bad "$name" "could not read the HOME of server pid $PID"; return; }
  [[ "$child_home_dir" == "$DIR"/* ]] || { bad "$name" "the server's HOME is '$child_home_dir', not under $DIR"; return; }
  ok "$name"
}

# ---------------------------------------------------------------- loopback
case_loopback() {
  local name="one client listener on 127.0.0.1 and no leafnode, route, websocket, mqtt or monitor listener"
  have && [[ -n "$DIR" ]] || { bad "$name" "no running bus to read"; return; }
  local log="$DIR/server.log" port="${URL##*:}"
  grep -q "Listening for client connections on 127.0.0.1:$port" "$log" || { bad "$name" "no loopback client listener line for $port"; return; }
  [[ "$(grep -c 'Listening for client connections' "$log")" == "1" ]] || { bad "$name" "more than one client listener"; return; }
  if grep -qiE 'leafnode|Listening for route|websocket|mqtt|http monitor|Starting http' "$log"; then
    bad "$name" "the log names another listener: $(grep -iE 'leafnode|Listening for route|websocket|mqtt|http monitor|Starting http' "$log" | head -n 1)"; return
  fi
  grep -qE '^(leafnodes|cluster|websocket|mqtt|http|https|http_port|accounts|authorization)\b' "$DIR/nats-server.conf" && { bad "$name" "the config sets another listener or auth"; return; }
  ok "$name"
}

# ---------------------------------------------------------------- isolated
case_isolated() {
  local name="a decoy named by NATS_URL gets no connection while another bus's variables are set"
  have || { bad "$name" "scripts/director-tape-bus is missing"; return; }
  decoy_start
  local before; before="$(decoy_hits)"
  if ! start_bus iso NATS_URL="nats://127.0.0.1:$decoy_port" DIRECTOR_NATS_USER=live DIRECTOR_NATS_PASS=live \
      DIRECTOR_NATS_CREDS="$work/none.creds" MARVEL_SOCKET="$work/none.sock" NATS_CONTEXT=live; then
    bad "$name" "start exited nonzero: $(cat "$work/iso.err")"; return
  fi
  [[ "$URL" != *":$decoy_port" ]] || { bad "$name" "the bus took the decoy's port"; return; }
  N "$URL" server check connection >/dev/null 2>&1 || { bad "$name" "no answer at $URL"; return; }
  sleep 1
  [[ "$(decoy_hits)" == "$before" ]] || { bad "$name" "the decoy took $(( $(decoy_hits) - before )) connection(s)"; return; }
  ok "$name"
}

# ---------------------------------------------------------------- ports
case_ports() {
  local name="the live ports are refused, a port in use is refused, a port asked for is used"
  have || { bad "$name" "scripts/director-tape-bus is missing"; return; }
  local p out
  for p in $LIVE_PORTS; do
    if out="$(tbenv DIRECTOR_TAPE_BUS_PORT="$p" -- start 2>&1)"; then adopt "$out"; bad "$name" "start accepted the live port $p"; return; fi
    printf '%s' "$out" | grep -qE "(^|[^0-9])$p([^0-9]|$)" || { bad "$name" "the refusal of $p does not name it: $out"; return; }
  done
  [[ -s "$work/decoy.port" ]] || decoy_start
  local before; before="$(decoy_hits)"
  if out="$(tbenv DIRECTOR_TAPE_BUS_PORT="$decoy_port" -- start 2>&1)"; then adopt "$out"; bad "$name" "start accepted a port in use"; return; fi
  printf '%s' "$out" | grep -qE "(^|[^0-9])$decoy_port([^0-9]|$)" || { bad "$name" "the in-use refusal does not name the port: $out"; return; }
  [[ "$(decoy_hits)" == "$before" ]] || { bad "$name" "the in-use check connected to the port"; return; }
  local free
  free="$(python3 -I -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1])')"
  start_bus asked DIRECTOR_TAPE_BUS_PORT="$free" || { bad "$name" "start refused a free port: $(cat "$work/asked.err")"; return; }
  [[ "$URL" == "nats://127.0.0.1:$free" ]] || { bad "$name" "the URL was '$URL', not port $free"; return; }
  ok "$name"
}

# ---------------------------------------------------------------- stop
case_stop() {
  local name="stop ends the server it started, by pid"
  have || { bad "$name" "scripts/director-tape-bus is missing"; return; }
  start_bus stopme || { bad "$name" "start exited nonzero: $(cat "$work/stopme.err")"; return; }
  local url="$URL" dir="$DIR" pid="$PID"
  alive "$pid" || { bad "$name" "the server is not running before stop"; return; }
  tb status "$dir" >"$work/status.out" 2>&1 || { bad "$name" "status of a running bus exited nonzero: $(cat "$work/status.out")"; return; }
  grep -q "$url" "$work/status.out" || { bad "$name" "status does not print the URL: $(cat "$work/status.out")"; return; }
  tb stop "$dir" >"$work/stop.out" 2>&1 || { bad "$name" "stop exited nonzero: $(cat "$work/stop.out")"; return; }
  sleep 0.5
  alive "$pid" && { bad "$name" "pid $pid still runs after stop"; return; }
  N "$url" server check connection >/dev/null 2>&1 && { bad "$name" "$url still answers after stop"; return; }
  [[ -d "$dir" ]] || { bad "$name" "stop removed the directory"; return; }
  tb stop "$dir" >/dev/null 2>&1 || { bad "$name" "a second stop exited nonzero"; return; }
  ok "$name"
}

case_stop_refuses() {
  local name="stop refuses a pid file that names another process, and leaves it running"
  have || { bad "$name" "scripts/director-tape-bus is missing"; return; }
  start_bus liar || { bad "$name" "start exited nonzero: $(cat "$work/liar.err")"; return; }
  local dir="$DIR" real="$PID"
  sleep 300 &
  local other=$!
  pids+=("$other")
  printf '%s\n' "$other" >"$dir/pid"
  if tb stop "$dir" >"$work/liar.stop" 2>&1; then bad "$name" "stop accepted a pid that is not its server"; return; fi
  alive "$other" || { bad "$name" "stop killed pid $other, which is not its server"; return; }
  printf '%s\n' "$real" >"$dir/pid"
  tb stop "$dir" >/dev/null 2>&1 || { bad "$name" "stop of the real pid failed afterwards"; return; }
  # Wait for the server to be gone, so the process count in case_refusals does not
  # change while it runs.
  local i
  for i in $(seq 1 50); do alive "$real" || break; sleep 0.1; done
  alive "$real" && { bad "$name" "pid $real still runs five seconds after stop"; return; }
  ok "$name"
}

# ---------------------------------------------------------------- refusals
case_refusals() {
  local name="a missing nats-server and a non-empty --dir are refused before a server starts"
  have || { bad "$name" "scripts/director-tape-bus is missing"; return; }
  local out rc=0
  out="$(env -i PATH=/usr/bin:/bin HOME="$work/home" TMPDIR="$work" bash "$script" start 2>&1)" || rc=$?
  [[ "$rc" == "2" ]] || { bad "$name" "without nats-server on PATH start exited $rc, not 2"; return; }
  [[ "$out" == *nats-server* ]] || { bad "$name" "the refusal does not name nats-server: $out"; return; }
  mkdir -p "$work/full"; : >"$work/full/keep"
  local before after
  before="$(servers)"
  if out="$(tb start --dir "$work/full" 2>&1)"; then adopt "$out"; bad "$name" "start accepted a non-empty --dir"; return; fi
  after="$(servers)"
  [[ ! -e "$work/full/pid" ]] || { bad "$name" "start wrote into the non-empty directory"; return; }
  [[ "$after" == "$before" ]] || { bad "$name" "a nats-server started anyway: $before before, $after after"; return; }
  ok "$name"
}

case_start
case_streams
case_publish
case_scratch
case_loopback
case_isolated
case_ports
case_stop
case_stop_refuses
case_refusals

echo "scratch directory left behind: $work"
echo "$pass passed, $fail failed"
[[ "$fail" == "0" ]]
