#!/usr/bin/env bash
# Prove scripts/check-go-pin: it passes when the GO_VERSION pin of
# scripts/build-director-mcp equals the go line of cmd/director-mcp/go.mod, and
# fails, naming both values, when they differ or when either is missing. Every
# case runs on copies in a scratch directory, so the real files are only read
# by the last case, which is the check CI relies on. The scratch directory is
# left under TMPDIR for the runner or the caller to clear.
#
# Usage: scripts/verify-go-pin.sh   Exit nonzero on any miss.
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
CHECK="$here/scripts/check-go-pin"
pass=0; fail=0
ok()  { echo "PASS $1"; pass=$((pass+1)); }
bad() { echo "FAIL $1${2:+ -- $2}"; fail=$((fail+1)); }

tmp="$(mktemp -d "${TMPDIR:-/tmp}/go-pin.XXXXXX")"

# mk NAME PIN GOLINE: a build script and a go.mod in $tmp/NAME. An empty PIN or
# GOLINE leaves that line out.
mk() {
  mkdir -p "$tmp/$1"
  { echo '#!/usr/bin/env bash'; [[ -z "$2" ]] || echo "GO_VERSION=\"$2\""; echo 'TOOLCHAIN="go${GO_VERSION}"'; } >"$tmp/$1/build"
  { echo 'module example.test/m'; echo; [[ -z "$3" ]] || echo "go $3"; } >"$tmp/$1/go.mod"
}
# run NAME: the checker on that fixture; sets rc and out.
run() { set +e; out="$("$CHECK" "$tmp/$1/build" "$tmp/$1/go.mod" 2>&1)"; rc=$?; set -e; }

mk same 1.27.0 1.27.0; run same
[[ $rc -eq 0 ]] && ok "equal pin and go line pass" || bad "equal pin and go line pass" "rc=$rc $out"

mk older 1.26.5 1.27.0; run older
if [[ $rc -ne 0 && "$out" == *1.26.5* && "$out" == *1.27.0* ]]; then ok "a pin below the go line fails and names both"; else bad "a pin below the go line fails and names both" "rc=$rc out=$out"; fi

mk newer 1.28.0 1.27.0; run newer
if [[ $rc -ne 0 && "$out" == *1.28.0* && "$out" == *1.27.0* ]]; then ok "a pin above the go line fails and names both"; else bad "a pin above the go line fails and names both" "rc=$rc out=$out"; fi

mk nopin "" 1.27.0; run nopin
[[ $rc -ne 0 && "$out" == *GO_VERSION* ]] && ok "a missing GO_VERSION fails and names it" || bad "a missing GO_VERSION fails and names it" "rc=$rc out=$out"

mk nogo 1.27.0 ""; run nogo
[[ $rc -ne 0 && "$out" == *go.mod* ]] && ok "a missing go line fails and names go.mod" || bad "a missing go line fails and names go.mod" "rc=$rc out=$out"

set +e; out="$("$CHECK" "$tmp/nothere" "$tmp/same/go.mod" 2>&1)"; rc=$?; set -e
[[ $rc -ne 0 ]] && ok "an unreadable build script fails" || bad "an unreadable build script fails" "rc=$rc out=$out"

set +e; out="$("$CHECK" 2>&1)"; rc=$?; set -e
[[ $rc -eq 0 ]] && ok "the checked-in pin equals the checked-in go line" || bad "the checked-in pin equals the checked-in go line" "rc=$rc $out"

echo "$pass passed, $fail failed"
[[ $fail -eq 0 ]]
