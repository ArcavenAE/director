#!/usr/bin/env bash
# Prove `dws followup` (add, close, list) over $DIRECTOR_STATE/followups.jsonl, and the overdue section of
# `dws status-page`. All names are made up.
#
# Usage: skills/director/scripts/verify-dws-followup.sh   Exit nonzero on any miss.
set -euo pipefail
export DIRECTOR_PAGE_NAMESPACE_TEST=1 GH=/usr/bin/false DWS_TEST_CLOCK=1 DWS_NO_RERENDER=1 PYTHONDONTWRITEBYTECODE=1
export DWS_NOW=2026-11-12T12:00:00Z
unset DIRECTOR_PROFILE DIRECTOR_TZ
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
DWS="${DWS:-$here/dws}"
pass=0; fail=0
ok()  { echo "PASS $1"; pass=$((pass+1)); }
bad() { echo "FAIL $1${2:+ -- $2}"; fail=$((fail+1)); }
root="$(mktemp -d)"
trap 'rm -rf "$root"' EXIT
export HOME="$root/home"; mkdir -p "$HOME"
printf '#!/bin/sh\necho %s\n' "'{\"waiting_on_operator\":[],\"imported_not_checked\":[],\"unreadable_lines\":0}'" >"$root/director-mcp"
chmod +x "$root/director-mcp"; export DIRECTOR_MCP="$root/director-mcp"
fresh() { export DIRECTOR_STATE="$root/$1"; mkdir -p "$DIRECTOR_STATE"; F="$DIRECTOR_STATE/followups.jsonl"
  printf '%s\n' 'schema_version = 1' 'time_zone = "UTC"' >"$DIRECTOR_STATE/operating-profile.toml"; }
fu() { set +e; out="$("$DWS" followup "$@" 2>&1)"; rc=$?; set -e; }
is() { local label=$1; shift; if "$@"; then ok "$label"; else bad "$label" "rc=$rc out=${out:0:200}"; fi; }
has() { [[ "$out" == *"$1"* ]]; }
lacks() { [[ $rc -eq 0 && "$out" != *"$1"* ]]; }

fresh cmd
fu add --what "look at the queue" --owner ann --due 2026-11-10; is "add prints the first id" has F-1
fu add --what "call back" --owner bo --due 2026-11-20T12:47Z; is "a time without seconds is taken" has F-2
fu add --what "with seconds" --owner cy --due 2026-11-21T12:47:30Z; is "a time with seconds is taken" has F-3
fu add --what "with offset" --owner di --due 2026-11-22T12:47+02:00; is "a time with an offset is taken" has F-4
rec() { python3 -c 'import json,sys; r=json.loads(open(sys.argv[1]).readline()); assert (r["event"],r["id"],r["what"],r["owner"],r["due"],r["at"])==("add","F-1","look at the queue","ann","2026-11-10","2026-11-12T12:00:00Z")' "$F" 2>/dev/null; }
is "the record holds the fields" rec
before_bad="$(cat "$F" 2>/dev/null || true)"
for d in tomorrow 2026-11-31 2026-11-10T12:00; do
  fu add --what x --owner y --due "$d"
  refused() { [[ $rc -ne 0 && "$out" == *"YYYY-MM-DD"* && "$(cat "$F")" == "$before_bad" ]]; }
  is "a due that cannot be read is refused with the forms: $d" refused
done
fu close F-2 --note "done"; is "close succeeds" test "$rc" -eq 0
fu list; is "list shows an open one" has "look at the queue"; is "list leaves a closed one out" lacks "call back"
fu list --all; is "list --all shows the closed one" has "call back"
fu list --json; js() { printf '%s' "$out" | python3 -c 'import json,sys; assert [r["id"] for r in json.load(sys.stdin)]==["F-1","F-3","F-4"]' 2>/dev/null; }
is "list --json gives the open ones" js
fu close F-9; unknown() { [[ $rc -ne 0 && "$out" == *F-9* ]]; }; is "closing an unknown id is refused and named" unknown
fu close F-2; twice() { [[ $rc -ne 0 && "$out" == *F-2* ]]; }; is "closing twice is refused" twice

page() { "$DWS" status-page >"$root/page.md" 2>"$root/page.err" || true; out="$(cat "$root/page.md")"; rc=0; }
line() { grep -nxF -- "$1" "$root/page.md" | head -1 | cut -d: -f1; }
page
order() { local a b c; a="$(line '## Waiting for you')"; b="$(line '## Overdue follow-ups')"; c="$(line '## Features')"; [[ -n "$a" && -n "$b" && -n "$c" && $a -lt $b && $b -lt $c ]]; }
is "overdue follow-ups sit after the decisions, before the features" order
one() { [[ "$(grep -c 'F-1.*look at the queue' "$root/page.md")" == 1 ]]; }
is "an overdue one is on one line" one
is "one not yet due is not on the page" lacks "with offset"
fresh nothing; page
is "with no file there is no heading" lacks "Overdue follow-ups"
is "and the page is whole" has "## Features"
fresh broken; echo 'not json' >"$F"; page
is "an unreadable file is named as not read" has "not read: followups.jsonl"

# an id is never handed out twice, whatever state the line that holds it is in
reuse() { fresh "$1"; fu add --what a --owner o --due 2026-11-01; fu add --what b --owner o --due 2026-11-01; }
reuse badline; sed -i.orig '/"F-2"/s/"due":"2026-11-01"/"due":"tomorrow"/' "$F"
fu add --what c --owner o --due 2026-11-01; is "an unreadable row keeps its id" has F-3
reuse torn; printf '{"event":"add","id":"F-7","at":"2026' >>"$F"
fu add --what c --owner o --due 2026-11-01; is "a torn last line keeps its id" has F-8
two() { fresh blocks; fu add --what "first one" --owner o --due 2026-11-01; fu add --what "second one" --owner o --due 2026-11-02; page; }
two
apart() { python3 -c 'import sys; b=open(sys.argv[1]).read().split("\n\n"); assert [sum("first one" in x or "second one" in x for x in b), sum("first one" in x and "second one" in x for x in b)]==[2,0]' "$root/page.md" 2>/dev/null; }
is "each follow-up is a block of its own" apart
is "a date shows as that date on the page" has "due 01 Nov)"
fresh notutf; printf '\377\376\n' >"$F"; cp "$F" "$root/notutf.bytes"
for args in "add --what x --owner y --due 2026-11-01" "list" "close F-1"; do
  fu $args
  oneline() { [[ $rc -ne 0 && "$out" != *Traceback* && "$out" != *$'\n'* && "$out" == *followups.jsonl*"nothing written"* ]] && cmp -s "$F" "$root/notutf.bytes"; }
  is "a file that is not UTF-8 is refused in one line: ${args%% *}" oneline
done

echo "dws followup: $pass passed, $fail failed"
[[ "$fail" -eq 0 ]]
