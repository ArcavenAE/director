#!/usr/bin/env bash
# Prove report-check warns when an item in a report names no project and feature, or uses an id with no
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
counts() { printf '%s\n' "$@" | "$BIN" --json 2>/dev/null | python3 -c 'import json,sys; d=json.load(sys.stdin); print(d["items"], d["flagged"], ",".join(sorted("%d:%s" % (w["item"], w["kind"]) for w in d["warnings"])))' 2>/dev/null || echo "no json"; }
is() { # <label> <"items flagged item:kind,..."> <report line>...
  local label="$1" want="$2" got; shift 2
  got="$(counts "$@")"
  [[ "$got" == "$want" ]] && ok "$label" || bad "$label" "want '$want' got '$got'"
}

# --- (a) project and feature ------------------------------------------------------------------------
is "a named paragraph is clean" "1 0 " 'The photo app can now upload without a connection.'
is "an alias counts, in any case" "1 0 " 'PHOTO SYNC is ready for a test.'
is "a repository name counts" "1 0 " 'kite-server now starts in under a second.'
is "a name inside another word does not count" "1 1 1:name" 'The kite-servers of the world are slow today, sadly.'
is "an unnamed paragraph with no subject above it is flagged" "2 1 1:name" 'The second review came back with three faults to fix.' '' 'The photo app is ready.'
is "an unnamed paragraph takes the subject of the one above" "3 0 " 'The photo app is ready.' '' 'The second review came back with three faults to fix.' '' 'A third pass is under way and should finish soon now.'
is "a bold label starts a new subject" "3 2 2:name,3:name" 'The photo app is ready.' '' '**Spare parts:** the order has not been placed with anyone yet.' '' 'The second review came back with three faults to fix.'
is "a new heading starts a new subject" "2 1 2:name" 'The photo app is ready.' '' '## Other things' '' 'The second review came back with three faults to fix.'
is "a name inside code marks does not name an id" "1 1 1:id" 'I-12: from now on, type `photo sync` to start the thing.'
is "a paragraph that opens with It continues the one above" "1 0 " 'The photo app is ready.' '' 'It still needs a test on a slow network before release.'
is "a heading that names the feature covers the bullets under it" "2 0 " '## Offline upload' '' '- The queue is written and reviewed.' '- The retry is still open and waits.'
is "a lead line with a colon covers its bullets when it names one" "3 0 " 'For the photo app, two things:' '' '- The queue is written and reviewed.' '- The retry is still open and waits.'
is "bullets under a lead that names nothing are judged in order" "2 1 1:name" 'Here is where things stand:' '' '- The builder found a second case to fix today.' '- Frost warnings are now sent at dusk.'
is "a short acknowledgement is not an item" "0 0 " 'Both are under way.'

# --- (b) an id with no plain name beside it ---------------------------------------------------------
is "a bare id is flagged" "1 1 1:id,1:name" 'Still waiting on you: may the team build I-12 this week?'
is "an id with its name in brackets after it is clean" "1 0 " 'I-12 (offline upload for the photo app): the design is written.'
is "an id in brackets after words is clean" "1 0 " 'The new retry queue is merged (acme/kite-server#4).'
is "a feature name in the same sentence names the id" "1 0 " 'The offline upload design is in review as kite-server#9.'
is "a repository name alone does not name an id" "1 1 1:id" 'Only kite-server#7 is left of that work for now.'
is "a ticket id and a message id are ids" "1 1 1:id,1:id" 'For frost warnings, see the answer. Then look at acme-orc-a1b2c and 01ABCDEFGHJKMNPQRSTVWXYZ00 too.'
is "a heading that names the feature covers an id line" "1 0 " '## Offline upload' '' 'May work start on the queue this week?' '(I-12, I-13)'

# --- warns, never blocks ----------------------------------------------------------------------------
check 'The second review came back with three faults to fix, see I-9.'
[[ $rc -eq 0 && "$out" == *"item 1"*"no project and feature"* && "$out" == *"item 1"*"I-9"*"no plain name"* ]] && ok "warnings are one line each and the exit is 0" || bad "warnings and exit" "rc=$rc $out"
printf 'The photo app is ready.\n' >"$root/report.md"
set +e; out="$("$BIN" "$root/report.md" 2>&1)"; rc=$?; set -e
[[ $rc -eq 0 && "$out" == "report-check: 1 item, 0 flagged" ]] && ok "a file argument is read" || bad "file argument" "rc=$rc $out"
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
python3 -c 'import json,sys; d=[json.loads(l) for l in open(sys.argv[1])]; assert len(d)==1 and sorted(d[0])==["flagged","items","time"] and d[0]["items"]==1 and d[0]["flagged"]==1' "$log" 2>/dev/null && ! grep -q secretword "$log" && ok "the hook logs one line of counts and no reply text" || bad "hook log" "$(cat "$log" 2>/dev/null)"
hook '{"hook_event_name":"Stop","last_assistant_message":"The photo app is ready."}'
[[ $rc -eq 0 && -z "$out" && "$(wc -l <"$log" | tr -d ' ')" == 2 ]] && ok "a clean reply prints nothing and is counted" || bad "clean reply" "rc=$rc $out"
hook 'not json'
[[ $rc -eq 0 && "$out" == *"systemMessage"*"not read:"* ]] && ok "input that is not JSON is said and does not block" || bad "bad input" "rc=$rc $out"

echo "passed $pass, failed $fail"
[[ "$fail" == 0 ]]
