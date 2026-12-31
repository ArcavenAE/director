#!/usr/bin/env bash
# Prove report-check warns when an item section of a report names no project and feature, or an id has no
# plain name beside it; that it never blocks; and that a source it cannot read is said. All names are
# made up. Scratch HOME and DIRECTOR_STATE only.
#
# Usage: skills/director/scripts/verify-report-check.sh   Exit nonzero on any miss.
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
BIN="${REPORT_CHECK_BIN:-$here/report-check}"
pass=0; fail=0
ok()  { echo "PASS $1"; pass=$((pass+1)); }
bad() { echo "FAIL $1${2:+ -- $2}"; fail=$((fail+1)); }

root="$(mktemp -d)"
trap 'rm -rf "$root"' EXIT
export HOME="$root/home" DIRECTOR_STATE="$root/state" PYTHONDONTWRITEBYTECODE=1
mkdir -p "$HOME" "$DIRECTOR_STATE"
printf '%s\n' '[[feature]]' 'project = "photo app"' 'name = "offline upload"' 'also = ["photo sync"]' \
  '[[feature]]' 'project = "garden log"' 'name = "frost warnings"' >"$DIRECTOR_STATE/features.toml"
printf 'kite-server\n' >"$DIRECTOR_STATE/repo-names.txt"

out=""; rc=0
check() { # <report line>...: run on the report, set out and rc
  set +e; out="$(printf '%s\n' "$@" | "$BIN" 2>&1)"; rc=$?; set -e
}
counts() { printf '%s\n' "$@" | "$BIN" --json 2>/dev/null | python3 -c 'import json,sys; d=json.load(sys.stdin); print(d["sections"], d["flagged"], ",".join(sorted("%d:%s" % (w["section"], w["kind"]) for w in d["warnings"])))' 2>/dev/null || echo "no json"; }
is() { # <label> <"sections flagged section:kind,..."> <report line>...
  local label="$1" want="$2" got; shift 2
  got="$(counts "$@")"
  [[ "$got" == "$want" ]] && ok "$label" || bad "$label" "want '$want' got '$got'"
}

# --- (a) a section names a project or feature somewhere in it ---------------------------------------
is "a named reply is clean" "1 0 " 'The photo app can now upload without a connection.'
is "an alias counts, in any case" "1 0 " 'PHOTO SYNC is ready for a test.'
is "a repository name counts" "1 0 " 'kite-server now starts in under a second.'
is "a name inside another word does not count" "1 1 1:name" 'The kite-servers of the world are slow today, sadly.'
is "a reply with no heading is one section" "1 0 " 'The second review came back with three faults to fix.' '' '**Spare parts:** the order is not placed yet.' '' '- The photo app queue is written.'
is "a reply with no heading and no name is flagged once" "1 1 1:name" 'The second review came back with three faults to fix.' '' '- **Spare parts:** the order has not been placed yet.'
is "a # line starts a section" "2 1 2:name" 'The photo app is ready.' '' '## Other things' '' 'The second review came back with three faults to fix.'
is "a bold line that stands alone starts a section" "2 1 2:name" 'The photo app is ready.' '' '**Other things**' '' 'The second review came back with three faults to fix.'
is "a bold label before a sentence starts nothing" "1 0 " 'The photo app is ready.' '' '**Cost:** nine more days of work, at a guess, from here.'
is "a name in the heading covers the section" "1 0 " '## Offline upload' '' '- The queue is written and reviewed.' '- The retry is still open and waits.'
is "a name anywhere in the section covers its heading" "1 0 " '## Where it stands' '' 'Nothing is new since the morning report on this.' '' 'The offline upload queue is written.'
is "two headings in a row make one section" "1 0 " '# Today' '## Offline upload' '' 'The queue is written and reviewed.'
is "a short acknowledgement alone is not a section" "0 0 " 'Both are under way.'

# --- (b) an id with no plain name beside it ---------------------------------------------------------
is "a bare id is flagged" "1 1 1:id,1:name" 'Still waiting on you: may the team build I-12 this week?'
is "an id with its name in brackets after it is clean" "1 0 " 'I-12 (offline upload for the photo app): the design is written.'
is "an id in brackets after words is clean" "1 0 " 'The new retry queue is merged (acme/kite-server#4).'
is "a feature name in the same sentence names the id" "1 0 " 'The offline upload design is in review as kite-server#9.'
is "a repository name alone does not name an id" "1 1 1:id" 'Only kite-server#7 is left of that work for now.'
is "a ticket id and a message id are ids" "1 1 1:id,1:id" 'For frost warnings, see the answer. Then look at acme-orc-a1b2c and 01ABCDEFGHJKMNPQRSTVWXYZ00 too.'
is "a heading that names the feature covers an id line" "1 0 " '## Offline upload' '' 'May work start on the queue this week?' '(I-12, I-13)'

# --- ids placed last, under a heading, as the message form asks --------------------------------------
is "ids on a line of their own at the end of a headed section are clean" "1 1 1:name" '## Other things' '' 'May work start on the queue this week?' '' '(I-12, I-13)'
is "a Refs line at the end of a headed section is clean" "1 1 1:name" '## Other things' '' 'May work start on the queue this week?' '' 'Refs: I-12, acme/other-repo#4'
is "a closing bracket of ids at the end of a headed section is clean" "1 1 1:name" '## Other things' '' 'May work start on the queue this week? (I-12)'
is "the same line with no heading is flagged" "1 1 1:id,1:name" 'May work start on the queue this week?' '' '(I-12)'
is "an id line in the middle of a section is flagged" "1 1 1:id,1:name" '## Other things' '' 'Refs: I-12' '' 'May work start on the queue this week?'
is "a bare id in a sentence at the end is still flagged" "1 1 1:id,1:name" '## Other things' '' 'May work start on the queue for I-12'

# --- warns, never blocks ----------------------------------------------------------------------------
check 'The second review came back with three faults to fix, see I-9.'
[[ $rc -eq 0 && "$out" == *"section 1"*"no project and feature"* && "$out" == *"section 1"*"I-9"*"no plain name"* ]] && ok "warnings are one line each and the exit is 0" || bad "warnings and exit" "rc=$rc $out"
printf 'The photo app is ready.\n' >"$root/report.md"
set +e; out="$("$BIN" "$root/report.md" 2>&1)"; rc=$?; set -e
[[ $rc -eq 0 && "$out" == "report-check: 1 section, 0 flagged" ]] && ok "a file argument is read" || bad "file argument" "rc=$rc $out"
set +e; out="$("$BIN" "$root/none.md" 2>&1)"; rc=$?; set -e
[[ $rc -ne 0 && "$out" == *"not read:"*"none.md"* ]] && ok "a report that cannot be read is said and exits nonzero" || bad "unreadable report" "rc=$rc $out"

# --- sources ----------------------------------------------------------------------------------------
mv "$DIRECTOR_STATE/features.toml" "$root/f"; mv "$DIRECTOR_STATE/repo-names.txt" "$root/r"
check 'Something is ready now, see I-9.'
[[ $rc -eq 0 && "$out" == *"project and feature names were not checked"* && "$out" == *"I-9"*"no plain name"* && "$out" != *"no project and feature named"* ]] && ok "with no name list only ids are checked, and that is said" || bad "no lists" "rc=$rc $out"
printf 'not = = toml\n' >"$DIRECTOR_STATE/features.toml"
check 'Something is ready now.'
[[ $rc -eq 0 && "$out" == *"not read: $DIRECTOR_STATE/features.toml"* ]] && ok "a features file that cannot be read is said" || bad "broken features" "rc=$rc $out"
mv "$root/f" "$DIRECTOR_STATE/features.toml"; mv "$root/r" "$DIRECTOR_STATE/repo-names.txt"

# --- the Stop hook ----------------------------------------------------------------------------------
hook() { set +e; out="$(printf '%s' "$1" | "$BIN" --stop-hook 2>&1)"; rc=$?; set -e; }
log="$DIRECTOR_STATE/report-check.jsonl"
hook '{"hook_event_name":"Stop","stop_hook_active":false,"last_assistant_message":"The second review came back with secretword faults, see I-9."}'
[[ $rc -eq 0 ]] && python3 -c 'import json,sys; d=json.loads(sys.argv[1]); assert list(d)==["systemMessage"] and "I-9" in d["systemMessage"]' "$out" 2>/dev/null && ok "the hook shows the warning as a systemMessage and nothing that blocks" || bad "hook warning" "rc=$rc $out"
python3 -c 'import json,sys; d=[json.loads(l) for l in open(sys.argv[1])]; assert len(d)==1 and sorted(d[0])==["flagged","names_checked","sections","time"] and d[0]["names_checked"] is True and d[0]["sections"]==1 and d[0]["flagged"]==1' "$log" 2>/dev/null && ! grep -q secretword "$log" && ok "the hook logs one line of counts and no reply text" || bad "hook log" "$(cat "$log" 2>/dev/null)"
hook '{"hook_event_name":"Stop","last_assistant_message":"The photo app is ready."}'
[[ $rc -eq 0 && -z "$out" && "$(wc -l <"$log" | tr -d ' ')" == 2 ]] && ok "a clean reply prints nothing and is counted" || bad "clean reply" "rc=$rc $out"
hook 'not json'
[[ $rc -eq 0 && "$out" == *"systemMessage"*"not read:"* ]] && ok "input that is not JSON is said and does not block" || bad "bad input" "rc=$rc $out"

# --- with no name list, a logged 0 says the names were not looked at ----------------------------------
mv "$DIRECTOR_STATE/features.toml" "$root/f"; mv "$DIRECTOR_STATE/repo-names.txt" "$root/r"
hook '{"hook_event_name":"Stop","last_assistant_message":"Something is ready now."}'
python3 -c 'import json,sys; d=json.loads(open(sys.argv[1]).readlines()[-1]); assert d.get("names_checked") is False and d["flagged"]==0' "$log" 2>/dev/null && [[ $rc -eq 0 ]] && ok "the hook logs that names were not checked" || bad "hook log with no lists says names were not checked" "rc=$rc $(tail -n 1 "$log")"
mv "$root/f" "$DIRECTOR_STATE/features.toml"; mv "$root/r" "$DIRECTOR_STATE/repo-names.txt"

# --- a usage error exits 1: a Stop hook reads exit 2 as "do not stop" --------------------------------
for flags in '--stop-hook --json' '--stop-hok'; do
  # shellcheck disable=SC2086 # the flags are meant to split
  set +e; out="$("$BIN" $flags </dev/null 2>&1)"; rc=$?; set -e
  [[ $rc -eq 1 && "$out" == *"usage:"* ]] && ok "a usage error exits 1, never 2 ($flags)" || bad "a usage error exits 1, never 2 ($flags)" "rc=$rc $out"
done

# --- also must be a list ------------------------------------------------------------------------------
mkdir -p "$root/also"
printf '%s\n' '[[feature]]' 'project = "photo app"' 'name = "offline upload"' 'also = "photo sync"' >"$root/also/features.toml"
out="$(printf 'Plan c is the one that I would take for this work.\n' | DIRECTOR_STATE="$root/also" "$BIN" 2>&1)"
[[ "$out" == *"no project and feature named"* ]] && ok "also as one string is not read as single letters" || bad "also as one string is not read as single letters" "$out"
named="$(printf 'The offline upload queue is written.\n' | DIRECTOR_STATE="$root/also" "$BIN" 2>&1)"
[[ "$out" == *"not read:"*"also"*"not a list"* && "$named" == *"1 section, 0 flagged"* ]] && ok "also that is not a list is said, and the row's name is still read" || bad "also that is not a list is said, and the row's name is still read" "$out / $named"

echo "passed $pass, failed $fail"
[[ "$fail" == 0 ]]
