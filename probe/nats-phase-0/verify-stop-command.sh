#!/usr/bin/env bash
# Prove the two stop blocks on docs/getting-started.md, taken from the page
# itself. The first shows the process and the reader decides; the second stops it.
#   A. the first prints a broker that start.sh started, the second stops it, and
#      the PID file stays behind;
#   B. a stale file naming a second nats-server with another --pid: the first
#      prints nothing;
#   C. no file, or an empty one: it prints nothing, and it holds no kill;
#   D. a relative DIRECTOR_PHASE0_HOME: it prints nothing.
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

python3 -I - "$here/../../docs/getting-started.md" "$work/look.sh" "$work/kill.sh" <<'PY'
import re, sys
blocks = re.findall(r"```sh\n(.*?)```", open(sys.argv[1]).read(), re.S)
look = [b for b in blocks if "nats-server.pid" in b]
stop = [b for b in blocks if b.strip() == 'kill "$pid"']
assert len(look) == 1 and "DIRECTOR_PHASE0_HOME" in look[0], "expected one look block"
assert len(stop) == 1, "expected one stop block"
open(sys.argv[2], "w").write(look[0])
open(sys.argv[3], "w").write(stop[0])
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
# page HOME_DIR CWD BLOCK...: run the page's blocks in one shell; stdout in
# $work/page.out.
page() {
  local dir="$1" cwd="$2" script="" b; shift 2
  for b in "$@"; do script+="$(cat "$work/$b.sh")"$'\n'; done
  (cd "$cwd" && env HOME="$work" DIRECTOR_PHASE0_HOME="$dir" bash -c "$script") >"$work/page.out" 2>"$work/page.err" || true
}
# quiet LABEL: the last page run printed nothing.
quiet() { [[ ! -s "$work/page.out" ]] && ok "$1" || bad "$1" "$(cat "$work/page.out")"; }

a="$work/a"; start_broker "$a"; first=$BROKER
page "$a" "$work" look
grep -q "^ *$first .*nats-server.*--pid $a/nats-server.pid" "$work/page.out" && ok "A the first block prints the broker" || bad "A the first block prints the broker" "$(cat "$work/page.out" "$work/page.err")"
page "$a" "$work" look kill
running "$first" && bad "A the second block stops it" "$(cat "$work/page.err")" || ok "A the second block stops it"
[[ -s "$a/nats-server.pid" ]] && ok "A the PID file stays behind" || bad "A the PID file stays behind"

start_broker "$work/b"; other=$BROKER
echo "$other" > "$a/nats-server.pid"
page "$a" "$work" look
quiet "B nothing is printed for another broker"

mkdir -p "$work/c"
page "$work/c" "$work" look
quiet "C nothing is printed with no file"
: > "$work/c/nats-server.pid"
page "$work/c" "$work" look
quiet "C nothing is printed with an empty file"
grep -qw kill "$work/look.sh" && bad "C the first block holds no kill" || ok "C the first block holds no kill"

mkdir -p "$work/rel"; start_broker home "$work/rel"
page home "$work/rel" look
quiet "D nothing is printed for a relative home"

echo "passed $pass, failed $fail"
[[ $fail -eq 0 ]]
