#!/usr/bin/env bash
# Prove the stop command on docs/getting-started.md, taken from the page itself:
#   A. it stops a broker that start.sh started, and the PID file stays behind;
#   B. a stale file naming a second nats-server with another --pid: that one
#      survives;
#   C. no file, or an empty one: kill is never reached;
#   D. a relative DIRECTOR_PHASE0_HOME: nothing is stopped.
# Control: a command that matches by process name alone does kill B's broker, so
# B is a case that can fail.
#
# Throwaway brokers on random loopback ports, in a scratch HOME. It needs
# nats-server and a ps that can run; it is meant for CI.
#
# Usage: probe/nats-phase-0/verify-stop-command.sh   Exit nonzero on any miss.
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
for tool in nats-server python3 ps; do
  command -v "$tool" >/dev/null || { echo "$tool not on PATH"; exit 2; }
done

pass=0; fail=0
ok()  { echo "PASS $1"; pass=$((pass+1)); }
bad() { echo "FAIL $1${2:+ -- $2}"; fail=$((fail+1)); }

work="$(mktemp -d "${TMPDIR:-/tmp}/stop-command.XXXXXX")"; pids=()
cleanup() { for p in "${pids[@]:-}"; do kill -TERM "$p" 2>/dev/null || true; done; rm -rf "$work"; }
trap cleanup EXIT

python3 -I - "$here/../../docs/getting-started.md" "$work/snippet.sh" <<'PY'
import re, sys
blocks = [b for b in re.findall(r"```sh\n(.*?)```", open(sys.argv[1]).read(), re.S) if "nats-server.pid" in b]
assert len(blocks) == 1 and "DIRECTOR_PHASE0_HOME" in blocks[0], "expected one stop snippet"
open(sys.argv[2], "w").write(blocks[0])
PY

newport() {
  python3 -I -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1])'
}
# start_broker HOME_DIR [cwd]: start.sh in the background; BROKER is its pid.
BROKER=""
start_broker() {
  local dir="$1" cwd="${2:-$work}" port
  port="$(newport)"
  case "$port" in 4222|4242|7422|7442|8222) echo "refusing port $port"; exit 2;; esac
  mkdir -p "$work/conf"
  printf 'listen: 127.0.0.1:%s\njetstream { store_dir: $DIRECTOR_PHASE0_STORE }\n' "$port" > "$work/conf/$port.conf"
  (cd "$cwd" && exec env HOME="$work" DIRECTOR_PHASE0_HOME="$dir" DIRECTOR_PHASE0_PROVISION=/usr/bin/true \
    DIRECTOR_PHASE0_CONF="$work/conf/$port.conf" bash "$here/start.sh") >"$work/$port.out" 2>&1 &
  BROKER=$!; pids+=("$BROKER")
  local _
  for _ in $(seq 1 50); do
    (exec 3<>"/dev/tcp/127.0.0.1/$port") 2>/dev/null && return 0
    sleep 0.2
  done
  echo "broker did not come up: $(cat "$work/$port.out")"; exit 2
}
# running PID: true while it has not exited (a finished child is reaped by wait).
running() { local _; for _ in $(seq 1 25); do kill -0 "$1" 2>/dev/null || return 1; sleep 0.2; done; return 0; }
# stop HOME_DIR [cwd] [prelude]: run the page's snippet; output in $work/stop.out.
stop() {
  (cd "${2:-$work}" && env HOME="$work" DIRECTOR_PHASE0_HOME="$1" bash -c "${3:-} $(cat "$work/snippet.sh")") >"$work/stop.out" 2>&1 || true
}

a="$work/a"; start_broker "$a"; first=$BROKER
stop "$a"
running "$first" && bad "A the snippet stops the broker" "$(cat "$work/stop.out")" || ok "A the snippet stops the broker"
[[ -s "$a/nats-server.pid" ]] && ok "A the PID file stays behind" || bad "A the PID file stays behind"

start_broker "$work/b"; other=$BROKER
echo "$other" > "$a/nats-server.pid"
stop "$a"
running "$other" && ok "B another broker survives a stale file" || bad "B another broker survives a stale file"

tell='kill() { echo reached-kill; };'
rm -f "$work/c/nats-server.pid"; mkdir -p "$work/c"
stop "$work/c" "$work" "$tell"
grep -q reached-kill "$work/stop.out" && bad "C no file never reaches kill" || ok "C no file never reaches kill"
: > "$work/c/nats-server.pid"
stop "$work/c" "$work" "$tell"
grep -q reached-kill "$work/stop.out" && bad "C an empty file never reaches kill" || ok "C an empty file never reaches kill"

mkdir -p "$work/rel"; start_broker home "$work/rel"; rel=$BROKER
stop home "$work/rel"
running "$rel" && ok "D a relative home stops nothing" || bad "D a relative home stops nothing"

pid="$other"
ps -o comm= -p "$pid" | grep -q nats-server && kill "$pid"
running "$other" && bad "control: a name match alone kills the other broker" || ok "control: a name match alone kills the other broker"

echo "passed $pass, failed $fail"
[[ $fail -eq 0 ]]
