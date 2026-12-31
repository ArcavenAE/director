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
fresh notutf; printf '\377\376\n' >"$F"
fu add --what x --owner y --due 2026-11-01; is "a line that is not UTF-8 does not stop add" has F-1
fu list; is "nor list, which counts it" has "1 unreadable line"


# review round: nothing accepted is lost, and a bad row costs only itself
hook() { set +e; out="$(DIRECTOR_HOOK_SESSION=1 STANDING_HOOK_MCP=/nonexistent "$here/standing-hook" 2>&1)"; rc=$?; set -e; }
ls_=$'\342\200\250' ps_=$'\342\200\251' nel=$'\302\205'
fresh seps
fu add --what "one${ls_}two${ps_}three" --owner "a${nel}b" --due 2026-01-01
fu close F-9; fu add --what other --owner o --due 2026-01-01
fu close F-2 --note "n${ls_}m"; fu list
is "text with line separators is listed" has F-1
is "and a close note with one still closes" lacks F-2
hook; is "and it comes due" has "follow-ups overdue: 1"
is "with nothing unreadable" lacks "follow-ups: UNKNOWN"
fu close F-1; is "and it can be closed" test "$rc" -eq 0
fresh cut; fu add --what kept --owner o --due 2026-01-01; printf '{"event":"add","id":"F-2","what":"\303' >>"$F"
hook; is "a line torn inside a character leaves the rest showing" has "follow-ups overdue: 1"
fu add --what after --owner o --due 2026-01-01; is "and add works" has F-3
fresh edge; fu add --what x --owner o --due "0001-01-01T00:00:00+01:00"; refusedx() { [[ $rc -ne 0 && "$out" != *Traceback* && ! -s "$F" ]]; }
is "a due that cannot be shown is refused at add" refusedx
fu add --what good --owner o --due 2026-01-01
printf '{"event":"add","id":"F-8","at":"x","what":"w","owner":"o","due":"0001-01-01T00:00:00+01:00"}\n{"event":"add","id":"F-9","at":"x","what":"\\ud800","owner":"o","due":"2026-01-01"}\n' >>"$F"
hook; bad2() { [[ $rc -eq 0 && "$out" == *"follow-ups: UNKNOWN (2 unreadable"* && "$out" == *"follow-ups overdue: 1"* && "$out" == *"waiting:"* ]]; }
is "a bad row costs only itself in the hook, and is counted" bad2
page; is "and the page is still made" has "## Features"
fresh zone; printf '%s\n' 'schema_version = 1' 'time_zone = "Mars/Olympus"' >"$DIRECTOR_STATE/operating-profile.toml"
fu add --what tonight --owner o --due 2026-11-12
out="$(TZ=Etc/GMT-5 DWS_NOW=2026-11-12T23:30:00Z "$DWS" status-page 2>/dev/null)"; rc=0
is "with no readable zone a date ends in UTC, as the times show" lacks tonight
fresh esc; printf '{"event":"add","id":"F\\u002d9","at":"x","what":"w","owner":"o","due":"2026-01-01"}\n' >"$F"
fu add --what y --owner o --due 2026-01-01; is "an id written with an escape counts" has F-10
fresh word; fu add --what "read PDF-2026 and IF-9$(printf '9%.0s' $(seq 6000))" --owner o --due 2026-01-01
fu add --what y --owner o --due 2026-01-01; is "a word ending in F-n is no id" has F-2
fresh ctl; printf '{"event":"add","id":"F-1","at":"x","what":"a\\u001b[31mred","owner":"%s\\u0007","due":"2026-01-01"}\n' "$(printf 'o%.0s' $(seq 200))" >"$F"
hook; clean() { [[ "$out" == *"F-1 ("* && "$out" != *$'\033'* && "$out" != *$'\007'* && "$out" != *"$(printf 'o%.0s' $(seq 41))"* ]]; }
is "the hook prints no control character and limits the owner" clean
fresh locked; : >"$F"
python3 -I -c 'import fcntl,sys,time; f=open(sys.argv[1],"a"); fcntl.flock(f,fcntl.LOCK_EX); time.sleep(12)' "$F.lock" & holder=$!
sleep 1; began=$SECONDS; fu add --what x --owner o --due 2026-01-01
gaveup() { [[ $rc -ne 0 && "$out" == *"nothing written"* && "$out" != *Traceback* && $((SECONDS - began)) -le 8 ]]; }
is "a held lock is given up on with a message" gaveup
kill "$holder" 2>/dev/null || true; wait "$holder" 2>/dev/null || true
fresh ro; : >"$F"; chmod 400 "$F"; fu add --what x --owner o --due 2026-01-01
nowrite() { [[ $rc -ne 0 && "$out" == *"nothing written"* && "$out" != *Traceback* ]]; }
is "a failed write is a message" nowrite
chmod 600 "$F"

# the 12-digit limit, and a write that fails after it began
fresh big; fu add --what "see F-999999999999" --owner o --due 2026-01-01 >/dev/null; printf '{"event":"add","id":"F-999999999999","at":"x","what":"w","owner":"o","due":"2026-01-01"}\n' >"$F"; cp "$F" "$root/big.bytes"
full() { [[ $rc -ne 0 && "$out" != *Traceback* && "$out" == *"nothing written"* ]] && cmp -s "$F" "$root/big.bytes"; }
for n in first second; do fu add --what x --owner o --due 2026-01-01; is "past twelve digits the $n add is refused" full; done
fresh over; printf 'note F-9999999999999\n' >"$F"
fu add --what x --owner o --due 2026-01-01; is "a longer number is skipped whole" has F-1
fu add --what x --owner o --due 2026-01-01; is "and no id is given twice" has F-2
nosync() { set +e; out="$(python3 -c 'import os,runpy,sys
def fail(fd): raise OSError(28, "No space left on device")
os.fsync=fail; sys.argv=sys.argv[1:]; runpy.run_path(sys.argv[0], run_name="__main__")' "$DWS" followup "$@" 2>&1)"; rc=$?; set -e; }
maybe() { [[ $rc -ne 0 && "$out" != *Traceback* && "$out" != *"nothing written"* && "$out" == *"$1 may have been written; check with dws followup list"* ]]; }
fresh sync; nosync add --what x --owner o --due 2026-01-01; is "a failed flush after add says it may be written" maybe F-1
nosync close F-1; is "and so does one after close" maybe F-1

nounlock() { set +e; out="$(python3 -c 'import fcntl,os,runpy,sys
real=fcntl.flock
def flock(fd, op):
    if op == fcntl.LOCK_UN: raise OSError(5, "Input/output error")
    return real(fd, op)
fcntl.flock=flock; sys.argv=sys.argv[1:]; runpy.run_path(sys.argv[0], run_name="__main__")' "$DWS" followup "$@" 2>&1)"; rc=$?; set -e; }
fresh unlock; nounlock add --what x --owner o --due 2026-01-01
written() { maybe F-1 && grep -q '"id":"F-1"' "$F"; }
is "a failed unlock after the row says it may be written" written
fresh way; printf 'note F-999999999999\n' >"$F"; fu add --what x --owner o --due 2026-01-01
is "the limit refusal names the way out" has "change it there by hand"

# the phone alert line and an overdue follow-up on one page
fresh both; printf '\n[phone_alert]\ncluster = "east"\nteam = "home/night"\nrole = "pager"\n' >>"$DIRECTOR_STATE/operating-profile.toml"
mkdir -p "$root/bin"; printf '#!/bin/sh\necho no >&2; exit 1\n' >"$root/bin/marvel"; chmod +x "$root/bin/marvel"
fu add --what "ring back" --owner ann --due 2026-11-01
PATH="$root/bin:$PATH" page
together() { local a b c; a="$(line 'Phone alert: not known')"; b="$(line '## Waiting for you')"; c="$(line '## Overdue follow-ups')"; [[ -n "$a" && -n "$b" && -n "$c" && $a -lt $b && $b -lt $c ]]; }
is "the alert line and an overdue follow-up both show, in that order" together

echo "dws followup: $pass passed, $fail failed"
[[ "$fail" -eq 0 ]]
