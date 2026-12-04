#!/usr/bin/env bash
# Prove the development-channels cases in verify-cast-launch.sh measure the launcher and its
# helper, not how fast the host starts processes (director#809).
#
# Those cases assert wall-clock margins of a few seconds around a real python3 helper and a fake
# tmux. On a host where every process start is several times slower than on the machine the
# margins were set on, a correct launcher failed some of them, a different set on each run. The
# verifier now measures one helper round trip on the host it runs on and scales every margin by how
# many times slower that is than the reference, so the same launcher passes on both.
#
# Checks, each run with VERIFY_ONLY=devch (only block D-1, about half a minute):
#   1. a normal host: every case passes and the margin scale is 1;
#   2. a slowed host (VERIFY_FORK_DELAY makes python3, the fake tmux and the composer-check stub
#      each wait first): every case still passes;
#   3. the slowed host reports a scale above 1, so the pass in 2 comes from the scaling.
#
# Usage: sim/twin/verify-slow-start.sh            default delay 2 s
#        SLOW_DELAY=3 sim/twin/verify-slow-start.sh
# The scratch directory sits under TMPDIR and is left in place. Not run by CI, like the cases it
# drives. Exit nonzero on any miss.
set -uo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
delay="${SLOW_DELAY:-2}"
work="$(mktemp -d "${TMPDIR:-/tmp}/slow-start.XXXXXX")" && [[ -d "$work" ]] || { echo "no scratch dir" >&2; exit 2; }
pass=0; fail=0
ok()  { pass=$((pass+1)); echo "PASS $1"; }
bad() { fail=$((fail+1)); echo "FAIL $1${2:+ -- $2}"; }

run() { # label, then extra env assignments; leaves the output in $work/<label>.log and rc in $rc
  local label="$1"; shift
  rc=0
  env TMPDIR="$work" VERIFY_ONLY=devch "$@" "$here/verify-cast-launch.sh" > "$work/$label.log" 2>&1 || rc=$?
}
scale_of() { sed -n 's/^NOTE devch margin scale: \([0-9][0-9]*\).*/\1/p' "$work/$1.log" | head -1; }

run normal
if [[ "$rc" == 0 ]] && grep -q ' 0 failed$' "$work/normal.log"; then
  ok "normal host: every devch case passes"
else
  bad "normal host: every devch case passes" "rc=$rc $(grep '^FAIL' "$work/normal.log" | head -3 | cut -c1-200)"
fi
[[ "$(scale_of normal)" == 1 ]] \
  && ok "normal host: the margin scale is 1" \
  || bad "normal host: the margin scale is 1" "scale=[$(scale_of normal)]"

run slow VERIFY_FORK_DELAY="$delay"
if [[ "$rc" == 0 ]] && grep -q ' 0 failed$' "$work/slow.log"; then
  ok "slowed host (each process start waits ${delay}s): every devch case passes"
else
  bad "slowed host (each process start waits ${delay}s): every devch case passes" \
      "rc=$rc $(grep '^FAIL' "$work/slow.log" | head -4 | cut -c1-200)"
fi
s="$(scale_of slow)"
[[ -n "$s" && "$s" -gt 1 ]] 2>/dev/null \
  && ok "slowed host: the margin scale is above 1 ($s)" \
  || bad "slowed host: the margin scale is above 1" "scale=[$s]"

# A slow helper must not loosen the timing cases: the helper under test waits 6 s before it
# starts, on a normal host, and the cases that bound its wall-clock time must catch it. The
# margin scale comes from a reference that does not run the helper, so it stays 1.
run helperslow VERIFY_HELPER_DELAY=6
if [[ "$rc" != 0 ]] && grep -q '^FAIL devch: the wait is bounded' "$work/helperslow.log" \
   && grep -q '^FAIL devch: option 1 reworded' "$work/helperslow.log"; then
  ok "a helper that waits 6 s on a normal host fails the bounded-wait case and a stop-at-once case"
else
  bad "a helper that waits 6 s on a normal host fails the bounded-wait case and a stop-at-once case" \
      "rc=$rc $(grep -c '^FAIL' "$work/helperslow.log") FAIL lines"
fi
[[ "$(scale_of helperslow)" == 1 ]] \
  && ok "a slow helper does not raise the margin scale" \
  || bad "a slow helper does not raise the margin scale" "scale=[$(scale_of helperslow)]"

# Past the cap the host is too slow to judge: it says so, fails, and runs no timing case, so
# the margins are never stretched to fit it. Each process start waits 3 s, so the reference
# round trip is about 9 s, above the cap of 8.
run tooslow VERIFY_FORK_DELAY=3
if [[ "$rc" != 0 ]] && grep -q 'host too slow to judge' "$work/tooslow.log" && ! grep -q '^PASS devch:' "$work/tooslow.log" \
   && grep -q 'block D-1 (the devch cases) was not run' "$work/tooslow.log"; then
  ok "a host past the cap fails loudly with 'host too slow to judge' and runs no timing case"
else
  bad "a host past the cap fails loudly with 'host too slow to judge' and runs no timing case" \
      "rc=$rc $(grep -c '^PASS devch:' "$work/tooslow.log") PASS lines"
fi

# A host at margin scale 3 (each process start waits 0.75 s, a reference round trip of about 2.8 s):
# every case passes, the near-deadline case included. Its late capture is the fake tmux, whose own
# start waits first, so the dialog must be timed from the helper's clock and not from the stub's
# start, or the process start eats the slack before the deadline and the helper gives up.
run slow3 VERIFY_FORK_DELAY=0.75
s3="$(scale_of slow3)"
if [[ "$rc" == 0 ]] && grep -q ' 0 failed$' "$work/slow3.log" && [[ -n "$s3" && "$s3" -ge 3 ]] 2>/dev/null; then
  ok "a scale 3 host (each process start waits 0.75 s): every devch case passes, the near-deadline case included"
else
  bad "a scale 3 host (each process start waits 0.75 s): every devch case passes, the near-deadline case included" \
      "rc=$rc scale=[$s3] $(grep '^FAIL' "$work/slow3.log" | head -3 | cut -c1-200)"
fi

# Load that arrives after the reference round trip was timed (director#809, corporate 2026-12-03:
# reference 0.114 s, scale 1, then the hung-press case took 12 s against an allowance of 12 s).
# The helper starts 2 s late, which the reference does not include, so the scale stays 1. The
# press case must still pass: the helper kills the press at its own 10 s limit and the case's
# bound must not sit within a couple of seconds of that limit.
run presslate VERIFY_HELPER_DELAY=2
[[ "$(scale_of presslate)" == 1 ]] \
  && ok "a helper that starts 2 s late leaves the margin scale at 1" \
  || bad "a helper that starts 2 s late leaves the margin scale at 1" "scale=[$(scale_of presslate)]"
if grep -q '^PASS devch: a hung send-keys' "$work/presslate.log" && ! grep -q '^FAIL devch: a hung send-keys' "$work/presslate.log"; then
  ok "a helper that starts 2 s late still passes the hung-press case"
else
  bad "a helper that starts 2 s late still passes the hung-press case" \
      "$(grep 'devch: a hung send-keys' "$work/presslate.log" | head -2 | cut -c1-220)"
fi

# The hung-press case must still catch a real hang: a helper whose press limit is 25 s instead of
# 10 s (the fake press sleeps 30 s) ends rc 4 after 25 s with a message naming 25 s, and both the
# elapsed bound and the message check must fail it.
mut="$work/mutant"; mkdir -p "$mut" && cp -R "$here/." "$mut/" || { echo "no mutant copy" >&2; exit 2; }
sed 's/^CALL_TIMEOUT = 10\.0$/CALL_TIMEOUT = 25.0/' "$here/dismiss-devch" > "$mut/dismiss-devch"; chmod +x "$mut/dismiss-devch"
cmp -s "$here/dismiss-devch" "$mut/dismiss-devch" && { echo "mutation did not apply" >&2; exit 2; }
run mutant CAST_LAUNCH="$mut/cast-launch.sh"
if [[ "$rc" != 0 ]] && grep -q '^FAIL devch: a hung send-keys' "$work/mutant.log" \
   && grep -q '^FAIL devch: hung send-keys message' "$work/mutant.log"; then
  ok "a helper whose press limit is 25 s fails the hung-press case on elapsed time and on its message"
else
  bad "a helper whose press limit is 25 s fails the hung-press case on elapsed time and on its message" \
      "rc=$rc $(grep 'hung send-keys' "$work/mutant.log" | head -2 | cut -c1-200)"
fi

echo "$pass passed, $fail failed (logs in $work)"
[[ $fail -eq 0 ]]
