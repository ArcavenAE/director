#!/usr/bin/env bash
# Prove verify-cast-launch.sh's summary counts what it prints (director#649).
# A case that calls ok() or bad() inside a subshell, such as the right side of a
# pipeline, prints its line and updates a copy of the counters, so the summary
# misses it. Three runs of the verifier, each about three minutes:
#   A. a clean run. Against its own log: the PASS lines equal the summary's
#      passed count, and the FAIL lines equal its failed count.
#      A clean run also exits 0 and prints no FAIL line.
#   B. a run where a case fails, in the verifier and in the nested runs it starts.
#      The test runs a copy of this directory, verifier included, whose
#      dismiss-devch helper reports the wrong exit status for the "option 2
#      reworded" screen, so that devch case, run in a pipeline, fails without any
#      edit to the verifier, and so do the two nested runs, which copy that helper.
#      The verifier must print a FAIL line for it, count it in the summary, exit
#      nonzero, and keep the nested runs' own log lines from starting a PASS or
#      FAIL line of its log: its PASS and FAIL lines still equal its summary.
#   C. a run that loses its tally. The copy's helper, for the same screen, points
#      the verifier's tally file at /dev/null (every later count is lost, and
#      grep reads an empty file as zero). The verifier must fail with a message
#      naming the tally and exit nonzero, never print a summary and exit 0.
# Usage: sim/twin/verify-cast-launch-count.sh     Exit nonzero on any miss.
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
verifier="$here/verify-cast-launch.sh"
# The copies in B and C carry a stub in place of the helper; the case that classifies the real captured
# dialog reads the real helper from here.
export DISMISS_DEVCH_SOURCE="$here/dismiss-devch"
[[ -f "$verifier" ]] || { echo "verify-cast-launch.sh not found at $verifier"; exit 2; }

fail=0
ok()  { echo "PASS $1"; }
bad() { echo "FAIL $1${2:+ -- $2}"; fail=$((fail+1)); }

scratch="$(mktemp -d "${TMPDIR:-/tmp}/cast-launch-count.XXXXXX")"
trap 'rm -rf "$scratch"' EXIT

# run_verifier LOG LAUNCH [VERIFIER]: runs the verifier (or the copy VERIFIER names),
# leaves its exit status in vrc.
run_verifier() {
  vrc=0
  local v="${3:-$verifier}"
  if [[ -n "$2" ]]; then
    CAST_LAUNCH="$2" bash "$v" > "$1" 2>&1 || vrc=$?
  else
    bash "$v" > "$1" 2>&1 || vrc=$?
  fi
}

# summary_of LOG: sets spass and sfail from the 'N passed, M failed' line.
summary_of() {
  local line
  line="$(grep -E '^[0-9]+ passed, [0-9]+ failed$' "$1" | tail -1 || true)"
  spass=""; sfail=""
  [[ -n "$line" ]] || return 1
  spass="${line%% passed*}"
  sfail="${line#*, }"; sfail="${sfail%% failed*}"
}

# --- A. a clean run ------------------------------------------------------------
logA="$scratch/clean.log"
run_verifier "$logA" ""
if summary_of "$logA"; then
  lp="$(grep -c '^PASS' "$logA" || true)"
  lf="$(grep -c '^FAIL' "$logA" || true)"
  if [[ "$lp" == "$spass" ]]; then
    ok "clean run: PASS lines equal the summary's passed count ($lp)"
  else
    bad "clean run: PASS lines equal the summary's passed count" "$lp PASS lines, summary says $spass passed"
  fi
  if [[ "$lf" == "$sfail" ]]; then
    ok "clean run: FAIL lines equal the summary's failed count ($lf)"
  else
    bad "clean run: FAIL lines equal the summary's failed count" "$lf FAIL lines, summary says $sfail failed"
  fi
else
  bad "clean run: the verifier printed a summary" "no 'N passed, M failed' line; exit $vrc; last line: $(tail -1 "$logA")"
fi
if (( vrc == 0 )) && ! grep -q '^FAIL' "$logA"; then
  ok "clean run: the verifier exited 0 and printed no FAIL line"
else
  bad "clean run: the verifier exited 0 and printed no FAIL line" "exit $vrc; first FAIL line: $(grep -m1 '^FAIL' "$logA" | cut -c1-200)"
fi

# --- B. a run where one case fails ----------------------------------------------
# The copy holds the launcher and helper the verifier tests. Its helper runs the
# real one and, for the screen whose option 2 reads "Quit", reports exit 0 where
# the case expects 2.
twin="$scratch/twin"
mkdir -p "$twin"
cp -R "$here/." "$twin/"
# The stub names the real helper by absolute path, because the verifier copies the
# helper file alone into other directories, and it must still work there.
{
  printf '#!/usr/bin/env bash\n'
  printf '# Test copy: the real helper, run in place of this process for every screen but\n'
  printf '# one. The "option 2 reworded" screen runs it as a child and exits 0.\n'
  printf 'real=%q\n' "$here/dismiss-devch"
  cat <<'STUB'
if [[ -n "${FAKE:-}" ]] && grep -q '2\. Quit' "$FAKE/before" 2>/dev/null; then
  "$real" "$@" || true
  exit 0
fi
exec "$real" "$@"
STUB
} > "$twin/dismiss-devch"
chmod +x "$twin/dismiss-devch"

logB="$scratch/failing.log"
run_verifier "$logB" "$twin/cast-launch.sh" "$twin/verify-cast-launch.sh"
if grep -q '^FAIL devch: option 2 reworded' "$logB"; then
  ok "failing run: the verifier printed a FAIL line for the case that was made to fail"
else
  bad "failing run: the verifier printed a FAIL line for the case that was made to fail" "no 'FAIL devch: option 2 reworded' line, so the test could not make the case fail; exit $vrc"
fi
if summary_of "$logB"; then
  lf="$(grep -c '^FAIL' "$logB" || true)"
  if [[ "$lf" == "$sfail" ]]; then
    ok "failing run: FAIL lines equal the summary's failed count ($lf)"
  else
    bad "failing run: FAIL lines equal the summary's failed count" "$lf FAIL lines, summary says $sfail failed"
  fi
else
  bad "failing run: the verifier printed a summary" "no 'N passed, M failed' line; exit $vrc; last line: $(tail -1 "$logB")"
fi
if summary_of "$logB"; then
  lp="$(grep -c '^PASS' "$logB" || true)"
  if [[ "$lp" == "$spass" ]]; then
    ok "failing run: PASS lines equal the summary's passed count ($lp)"
  else
    bad "failing run: PASS lines equal the summary's passed count" "$lp PASS lines, summary says $spass passed (a nested run's log lines can start a PASS line)"
  fi
fi
lf="$(grep -c '^FAIL' "$logB" || true)"
if (( lf > 0 && vrc == 0 )); then
  bad "failing run: the verifier exits nonzero when it prints a FAIL line" "$lf FAIL lines and exit 0"
else
  ok "failing run: the verifier's exit status agrees with its FAIL lines (exit $vrc, $lf FAIL lines)"
fi

# --- C. a run that loses its tally ------------------------------------------------
# HOME is the harness root in the devch cases, so the stub can reach the tally.
twinC="$scratch/twinC"
mkdir -p "$twinC"
cp -R "$here/." "$twinC/"
{
  printf '#!/usr/bin/env bash\n'
  printf '# Test copy: the real helper, except that the "option 2 reworded" screen also\n'
  printf '# points the verifier tally at /dev/null (HOME is the harness root there).\n'
  printf 'real=%q\n' "$here/dismiss-devch"
  cat <<'STUB'
if [[ -n "${FAKE:-}" ]] && grep -q '2\. Quit' "$FAKE/before" 2>/dev/null; then
  rc=0
  "$real" "$@" || rc=$?
  rm -f "$HOME/tally"
  ln -s /dev/null "$HOME/tally"
  exit "$rc"
fi
exec "$real" "$@"
STUB
} > "$twinC/dismiss-devch"
chmod +x "$twinC/dismiss-devch"

logC="$scratch/lost-tally.log"
run_verifier "$logC" "$twinC/cast-launch.sh"
if (( vrc == 0 )); then
  bad "lost tally: the verifier exits nonzero" "exit 0; last line: $(tail -1 "$logC")"
else
  ok "lost tally: the verifier exits nonzero (exit $vrc)"
fi
if grep -qi 'tally' "$logC"; then
  ok "lost tally: the verifier prints a message naming the tally"
else
  bad "lost tally: the verifier prints a message naming the tally" "no line mentions the tally; last line: $(tail -1 "$logC")"
fi

# --- D. a skipped case fails the run unless VERIFY_ALLOW_SKIP=1 (director#858 review M1) ------
# VERIFY_NO_TMUX=1 makes the real-tmux cases skip, as on a host with no tmux. D-1 and D-2 run the
# devch-only exit (VERIFY_ONLY=devch); D-3 runs the full suite, which CI runs and which leaves
# through the summary at the end of verify-cast-launch.sh (review M4).
logD="$scratch/skip.log"; vrc=0
VERIFY_ONLY=devch VERIFY_NO_TMUX=1 bash "$verifier" > "$logD" 2>&1 || vrc=$?
if grep -q '^SKIP devch: real tmux cases' "$logD" && (( vrc != 0 )) && grep -q 'VERIFY_ALLOW_SKIP=1' "$logD"; then
  ok "skip: a skipped case fails the devch-only run and says how to opt in (exit $vrc)"
else
  bad "skip: a skipped case fails the run" "exit $vrc; skip line: $(grep -c '^SKIP' "$logD" || true); last line: $(tail -1 "$logD")"
fi
logD2="$scratch/skip-allowed.log"; vrc=0
VERIFY_ONLY=devch VERIFY_NO_TMUX=1 VERIFY_ALLOW_SKIP=1 bash "$verifier" > "$logD2" 2>&1 || vrc=$?
if grep -q '^SKIP devch: real tmux cases' "$logD2" && (( vrc == 0 )); then
  ok "skip: with VERIFY_ALLOW_SKIP=1 the same skip is allowed (exit 0)"
else
  bad "skip: VERIFY_ALLOW_SKIP=1 allows a skip" "exit $vrc; last line: $(tail -1 "$logD2")"
fi
# skip_run_ok LOG RC: the full run's skip rule holds. The run printed the SKIP line and the skip count,
# named the opt-in, exited nonzero, and counted no failed case, so the skip rule is the only route to
# that exit status (director#858 round 4, M5): with another case failing, the nonzero exit alone proves
# nothing about the skip rule.
skip_run_ok() {
  grep -q '^SKIP devch: real tmux cases' "$1" && grep -qE '^[0-9]+ case\(s\) skipped' "$1" && (( $2 != 0 )) \
    && grep -q 'VERIFY_ALLOW_SKIP=1' "$1" && summary_of "$1" && [[ "$sfail" == 0 ]]
}
logD3="$scratch/skip-full.log"; vrc=0
VERIFY_NO_TMUX=1 bash "$verifier" > "$logD3" 2>&1 || vrc=$?
if skip_run_ok "$logD3" "$vrc"; then
  ok "skip: a skipped case fails the full run, with no failed case, and says how to opt in (exit $vrc)"
else
  bad "skip: a skipped case fails the full run" "exit $vrc; skip lines: $(grep -c '^SKIP' "$logD3" || true); summary: $(grep -E '^[0-9]+ passed, ' "$logD3" | tail -1); last line: $(tail -1 "$logD3")"
fi
# Controls, on scratch copies of the twin (as in B and C), so the check keeps running every time. D-3a: the
# copy's summary has lost its skip exit; the full run must then read as not honouring the skip rule.
# D-3b: the same copy with one case forced to fail, whose nonzero exit would hide the missing skip exit.
for variant in noexit noexitfail; do
  twinD="$scratch/twinD-$variant"; mkdir -p "$twinD"; cp -R "$here/." "$twinD/"
  python3 -I -c 'import sys
p=sys.argv[1]+"/verify-cast-launch.sh"; s=open(p).read()
old="""  [[ "${VERIFY_ALLOW_SKIP:-}" == 1 ]] || { echo "verify-cast-launch: a skipped case fails the run unless VERIFY_ALLOW_SKIP=1 is set" >&2; exit 1; }"""
assert s.count(old)==1
new=old.replace("; exit 1; }","; }")
assert new!=old
s=s.replace(old,new)
if sys.argv[2]=="noexitfail":
    a="# The summary fails closed"
    assert s.count(a)==1
    s=s.replace(a,"bad \"forced failure for the control\"\n"+a)
open(p,"w").write(s)' "$twinD" "$variant"
  logDm="$scratch/skip-full-$variant.log"; vrc=0
  VERIFY_NO_TMUX=1 bash "$twinD/verify-cast-launch.sh" > "$logDm" 2>&1 || vrc=$?
  if grep -q '^SKIP devch: real tmux cases' "$logDm" && ! skip_run_ok "$logDm" "$vrc"; then
    ok "skip: control ($variant): a verifier whose summary has lost the skip exit does not satisfy the skip check (exit $vrc)"
  else
    bad "skip: control ($variant)" "exit $vrc; summary: $(grep -E '^[0-9]+ passed, ' "$logDm" | tail -1)"
  fi
done

if (( fail > 0 )); then
  echo "$fail failed"
  exit 1
fi
echo "all passed"
