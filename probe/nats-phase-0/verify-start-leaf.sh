#!/usr/bin/env bash
# Prove start.sh works where the gitignored leaf-kinu.conf does not exist, and
# leaves a host that has one alone:
#   A. no file: start.sh creates it empty, mode 0600, and says there is no hub link;
#   B. an empty file from an earlier start: the line is printed again;
#   C. a file with content: same bytes, same mode, no line;
#   D. a symlink to a missing file: nothing is written through it;
#   E. nats-server accepts the checked-in config after A (a config check only);
#   F. DIRECTOR_PHASE0_CONF set: nothing is created and no line is printed;
#   G. something put there after start.sh looks and before it creates the file (a
#      file, a link, a link to /dev/null, a directory, a FIFO) is left alone, the
#      start stops in time, and no temporary file is left.
# A real device node needs root, so one put there directly is not tested.
# start.sh runs from a scratch copy of this directory, against a stand-in
# nats-server, so no broker starts.
#
# Usage: probe/nats-phase-0/verify-start-leaf.sh   Exit nonzero on any miss.
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
real_server="$(command -v nats-server)" || { echo "nats-server not on PATH"; exit 2; }

pass=0; fail=0
ok()  { echo "PASS $1"; pass=$((pass+1)); }
bad() { echo "FAIL $1${2:+ -- $2}"; fail=$((fail+1)); }

work="$(mktemp -d "${TMPDIR:-/tmp}/start-leaf.XXXXXX")"
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/bin"
printf '#!/bin/sh\nexit 0\n' > "$work/bin/nats-server"
chmod +x "$work/bin/nats-server"

said='no hub link'
mode() { ls -l "$1" | cut -c1-10; }
# copy NAME: a scratch copy of the checked-in files, without any leaf file.
copy() {
  d="$work/$1"; mkdir -p "$d"
  cp "$here/start.sh" "$here/nats-server.conf" "$d/"
  leaf="$d/leaf-kinu.conf"
}
# run PATH_PREFIX [args...]: run the copy's start.sh; output in $d/out, status in rc.
run() {
  local first="$1"; shift
  rc=0
  env -i HOME="$d" PATH="$first:/usr/bin:/bin" DIRECTOR_PHASE0_PROVISION=/usr/bin/true \
    bash "$d/start.sh" "$@" >"$d/out" 2>&1 || rc=$?
}

copy fresh
run "$work/bin"
[[ $rc -eq 0 ]] && ok "A start exits 0" || bad "A start exits 0" "exit $rc"
[[ -f "$leaf" && ! -s "$leaf" ]] && ok "A an empty leaf file is created" || bad "A an empty leaf file is created" "missing or not empty"
[[ -f "$leaf" && "$(mode "$leaf")" == "-rw-------" ]] && ok "A the file is mode 0600" || bad "A the file is mode 0600"
[[ -z "$(compgen -G "$leaf.*")" ]] && ok "A no temporary file is left" || bad "A no temporary file is left"
grep -q "$said" "$d/out" && ok "A start says there is no hub link" || bad "A start says there is no hub link" "output: $(cat "$d/out")"

run "$work/bin"
grep -q "$said" "$d/out" && ok "B a later start says it again" || bad "B a later start says it again" "output: $(cat "$d/out")"

copy linked
printf '# a leaf remote\nleafnodes {}\n' > "$leaf"; chmod 640 "$leaf"; cp "$leaf" "$d/before"
run "$work/bin"
cmp -s "$leaf" "$d/before" && ok "C the file keeps its bytes" || bad "C the file keeps its bytes"
[[ "$(mode "$leaf")" == "-rw-r-----" ]] && ok "C the file keeps its mode" || bad "C the file keeps its mode" "$(mode "$leaf")"
grep -q "$said" "$d/out" && bad "C no line with a leaf configured" || ok "C no line with a leaf configured"

copy dangling
ln -s "$work/elsewhere" "$leaf"
run "$work/bin"
[[ ! -e "$work/elsewhere" && -L "$leaf" ]] && ok "D a dangling link is not written through" || bad "D a dangling link is not written through"

copy checked
run "$work/bin"
# The real server is run outside env -i, so a version manager's shim still works.
erc=0
eout="$(DIRECTOR_PHASE0_STORE="$d/store" "$real_server" -t -c "$d/nats-server.conf" 2>&1)" || erc=$?
[[ $erc -eq 0 ]] && ok "E nats-server accepts the config on a fresh checkout" || bad "E nats-server accepts the config on a fresh checkout" "exit $erc: $eout"

copy own-config
printf 'port: -1\n' > "$work/own.conf"
rc=0
env -i HOME="$d" PATH="$work/bin:/usr/bin:/bin" DIRECTOR_PHASE0_PROVISION=/usr/bin/true \
  DIRECTOR_PHASE0_CONF="$work/own.conf" bash "$d/start.sh" >"$work/own.out" 2>&1 || rc=$?
[[ $rc -eq 0 ]] && ok "F a host with its own config starts" || bad "F a host with its own config starts" "exit $rc"
[[ ! -e "$leaf" && ! -L "$leaf" ]] && ok "F nothing is created beside start.sh" || bad "F nothing is created beside start.sh"
grep -q "$said" "$work/own.out" && bad "F no line with its own config" "output: $(cat "$work/own.out")" || ok "F no line with its own config"

# Stand-ins for the steps between the check and the create: bash reads BASH_ENV,
# so these run inside start.sh. The first one reached installs the thing.
# late KIND PUT: PUT is the shell that installs it at $leaf.
late() {
  copy "late-$1"
  printf 'credential\n' > "$d/installed"
  printf 'put() { [[ -e "$leaf" || -L "$leaf" ]] || { %s; }; }\n' "$2" > "$d/env.sh"
  printf 'ln() { put; command ln "$@"; }\numask() { put; builtin umask "$@"; }\n' >> "$d/env.sh"
  rc=0
  # perl's alarm ends a start that blocks, for one on a FIFO.
  env -i HOME="$d" d="$d" leaf="$leaf" BASH_ENV="$d/env.sh" PATH="$work/bin:/usr/bin:/bin" \
    DIRECTOR_PHASE0_PROVISION=/usr/bin/true \
    /usr/bin/perl -e 'alarm shift; exec @ARGV' 10 bash "$d/start.sh" >"$d/out" 2>&1 || rc=$?
  [[ $rc -ne 0 && $rc -ne 142 ]] && ok "G the start stops on a late $1" || bad "G the start stops on a late $1" "exit $rc: $(cat "$d/out")"
  [[ -z "$(compgen -G "$leaf.*")" ]] && ok "G no temporary file after a late $1" || bad "G no temporary file after a late $1"
}
late file 'cp "$d/installed" "$leaf"'
cmp -s "$leaf" "$d/installed" && ok "G a file installed late keeps the bytes" || bad "G a file installed late keeps the bytes"
late link 'cp "$d/installed" "$d/target"; command ln -s "$d/target" "$leaf"'
cmp -s "$leaf" "$d/installed" && ok "G a link installed late keeps the bytes" || bad "G a link installed late keeps the bytes"
late device-link 'command ln -s /dev/null "$leaf"'
[[ -L "$leaf" ]] && ok "G the link to /dev/null is left" || bad "G the link to /dev/null is left"
late directory 'mkdir "$leaf"'
[[ -d "$leaf" && -z "$(ls -A "$leaf")" ]] && ok "G nothing is put inside a late directory" || bad "G nothing is put inside a late directory"
late fifo 'mkfifo "$leaf"'
[[ -p "$leaf" ]] && ok "G the FIFO is left" || bad "G the FIFO is left"

echo "passed $pass, failed $fail"
[[ $fail -eq 0 ]]
