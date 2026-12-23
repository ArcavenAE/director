#!/usr/bin/env bash
# Prove scripts/check-go-pin: it passes when the GO_VERSION pin of
# scripts/build-director-mcp is at least the go line of cmd/director-mcp/go.mod,
# compared as versions, and fails, naming the values, when the pin is below it,
# when either is missing, or when the build script has a second GO_VERSION or a
# TOOLCHAIN line other than the one derived from it. Every case runs on copies
# in a scratch directory, so the real files are only read by the last case,
# which is the check CI relies on. An exit trap removes that scratch directory,
# and only that one.
#
# Usage: scripts/verify-go-pin.sh   Exit nonzero on any miss.
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
CHECK="$here/scripts/check-go-pin"
pass=0; fail=0
ok()  { echo "PASS $1"; pass=$((pass+1)); }
bad() { echo "FAIL $1${2:+ -- $2}"; fail=$((fail+1)); }

tmp="$(mktemp -d "${TMPDIR:-/tmp}/go-pin.XXXXXX")"
trap 'rm -rf "$tmp"' EXIT

# mk NAME PIN GOLINE: a build script and a go.mod in $tmp/NAME. An empty PIN or
# GOLINE leaves that line out.
mk() {
  mkdir -p "$tmp/$1"
  { echo '#!/usr/bin/env bash'; [[ -z "$2" ]] || echo "GO_VERSION=\"$2\""; echo 'TOOLCHAIN="go${GO_VERSION}"'; } >"$tmp/$1/build"
  { echo 'module example.test/m'; echo; [[ -z "$3" ]] || echo "go $3"; } >"$tmp/$1/go.mod"
}
# run NAME: the checker on that fixture; sets rc and out.
run() { set +e; out="$("$CHECK" "$tmp/$1/build" "$tmp/$1/go.mod" 2>&1)"; rc=$?; set -e; }

# pass NAME LABEL: the checker passes on fixture NAME.
pass_case() { run "$1"; [[ $rc -eq 0 ]] && ok "$2" || bad "$2" "rc=$rc $out"; }
# fail_case NAME LABEL WORD...: the checker fails on fixture NAME and its message
# carries every WORD.
fail_case() {
  local name="$1" label="$2" w; shift 2; run "$name"
  if [[ $rc -eq 0 ]]; then bad "$label" "rc=0 out=$out"; return; fi
  for w in "$@"; do
    [[ "$out" == *"$w"* ]] || { bad "$label" "rc=$rc, message lacks '$w': $out"; return; }
  done
  ok "$label"
}
# mkb NAME GOLINE LINE...: a build script made of exactly LINEs, for shapes mk
# cannot write (a second assignment, a hand-edited TOOLCHAIN).
mkb() {
  local name="$1" goline="$2"; shift 2
  mkdir -p "$tmp/$name"
  { echo '#!/usr/bin/env bash'; printf '%s\n' "$@"; } >"$tmp/$name/build"
  { echo 'module example.test/m'; echo; echo "go $goline"; } >"$tmp/$name/go.mod"
}

# The pin must be at least the go line, compared as versions (a Go patch update
# raises the pin and not go.mod). An equal pin passes.
mk same 1.27.0 1.27.0;   pass_case same "equal pin and go line pass"
mk patch 1.27.1 1.27.0;  pass_case patch "a pin one patch above the go line passes"
mk minor 1.28.0 1.27.0;  pass_case minor "a pin one minor above the go line passes"
mk wide 1.27.10 1.27.9;  pass_case wide "patch 10 is above patch 9, so the pin passes"
mk wideb 1.27.0 1.9.0;   pass_case wideb "minor 27 is above minor 9, so the pin passes"

mk older 1.26.5 1.27.0;  fail_case older "a pin below the go line fails and names both" 1.26.5 1.27.0
mk narrow 1.27.9 1.27.10; fail_case narrow "patch 9 is below patch 10, so the pin fails and names both" 1.27.9 1.27.10
mk narrowb 1.9.0 1.27.0; fail_case narrowb "minor 9 is below minor 27, so the pin fails and names both" 1.9.0 1.27.0

# A go line with no patch part reads as patch 0 (go 1.27 is go 1.27.0).
mk gotwo 1.27.0 1.27;    pass_case gotwo "a pin of 1.27.0 meets a go line of 1.27"
mk gotwoup 1.27.1 1.27;  pass_case gotwoup "a pin of 1.27.1 meets a go line of 1.27"
mk gotwolow 1.26.9 1.27; fail_case gotwolow "a pin of 1.26.9 fails a go line of 1.27 and names both" 1.26.9 1.27

# The pin itself must be a full x.y.z: GOTOOLCHAIN=go1.27 is not a toolchain name.
mk pintwo 1.27 1.27;     fail_case pintwo "a two-part pin fails even beside an equal go line" GO_VERSION x.y.z
mk pintwoa 1.27 1.27.0;  fail_case pintwoa "a two-part pin fails against a three-part go line" GO_VERSION x.y.z

mk nopin "" 1.27.0;      fail_case nopin "a missing GO_VERSION fails and names it" GO_VERSION
mk nogo 1.27.0 "";       fail_case nogo "a missing go line fails and names go.mod" go.mod

# The checker must read what bash will run: one GO_VERSION assignment, and the
# exact TOOLCHAIN line that derives the toolchain from it.
GV='GO_VERSION="1.27.0"'; TC='TOOLCHAIN="go${GO_VERSION}"'
mkb dup 1.27.0 "$GV" "$TC" 'GO_VERSION="1.26.5"'
fail_case dup "a second GO_VERSION after the toolchain line fails and names it" GO_VERSION
mkb dupsame 1.27.0 "$GV" 'GO_VERSION="1.27.0"' "$TC"
fail_case dupsame "a second GO_VERSION with the same value fails" GO_VERSION
mkb dupindent 1.27.0 "$GV" "$TC" '  GO_VERSION="1.26.5"'
fail_case dupindent "an indented second GO_VERSION fails" GO_VERSION
mkb dupexport 1.27.0 "$GV" "$TC" 'export GO_VERSION="1.26.5"'
fail_case dupexport "an exported second GO_VERSION fails" GO_VERSION
mkb tcedit 1.27.0 "$GV" 'TOOLCHAIN="go1.26.5"'
fail_case tcedit "a hand-edited TOOLCHAIN fails and names it" TOOLCHAIN
mkb tcmissing 1.27.0 "$GV"
fail_case tcmissing "a build script with no TOOLCHAIN line fails and names it" TOOLCHAIN
mkb tctwice 1.27.0 "$GV" "$TC" 'TOOLCHAIN="go1.26.5"'
fail_case tctwice "a second TOOLCHAIN assignment fails and names it" TOOLCHAIN
mkb tcexport 1.27.0 "$GV" 'export TOOLCHAIN="go1.26.5"' "$TC"
fail_case tcexport "an exported TOOLCHAIN before the exact line fails and names it" TOOLCHAIN

set +e; out="$("$CHECK" "$tmp/nothere" "$tmp/same/go.mod" 2>&1)"; rc=$?; set -e
[[ $rc -ne 0 ]] && ok "an unreadable build script fails" || bad "an unreadable build script fails" "rc=$rc out=$out"

set +e; out="$("$CHECK" 2>&1)"; rc=$?; set -e
[[ $rc -eq 0 ]] && ok "the checked-in pin is at least the checked-in go line" || bad "the checked-in pin is at least the checked-in go line" "rc=$rc $out"

echo "$pass passed, $fail failed"
[[ $fail -eq 0 ]]
