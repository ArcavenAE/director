#!/usr/bin/env bash
# Prove relay-log keeps R-192: every entry is stamped from the clock when it
# is written, and the caller has no way to set the time.
#   - the stamp lies between two `date -u` readings taken around the write;
#   - a time argument is refused, and a time typed inside the text stays text;
#   - numbering continues from the highest R-<n> in the log;
#   - existing bytes are never rewritten (the old log is a byte prefix);
#   - concurrent appends all land whole, each with its own number;
#   - an outcome note for a missing entry writes nothing;
#   - with no log path the writer refuses instead of guessing;
#   - a log path inside a git work tree and not ignored is refused.
#
# Usage: skills/director/scripts/verify-relay-log.sh   Exit nonzero on any miss.
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
RL="${RELAY_LOG_BIN:-$here/relay-log}"
[[ -x "$RL" ]] || { echo "relay-log not executable at $RL"; exit 2; }
pass=0; fail=0
ok()  { echo "PASS $1"; pass=$((pass+1)); }
bad() { echo "FAIL $1${2:+ -- $2}"; fail=$((fail+1)); }

root="$(mktemp -d "${TMPDIR:-/tmp}/relay-log-verify.XXXXXX")"
trap 'rm -rf "$root"' EXIT
export RELAY_LOG="$root/relay-log.md"
# A host that has a primary checkout configured must not turn the no-log-path case into a write
# (the installed copies find the log through DIRECTOR_PRIMARY_CHECKOUT or $DIRECTOR_HOME/primary-checkout).
# The poison primary stands for that host: its log is ignored by git, as the real one is, so a write would succeed.
poison="$root/poison"; mkdir -p "$poison/sim/notes"; git -C "$poison" init -q
echo 'sim/notes/relay-log.md' > "$poison/.gitignore"; : > "$poison/sim/notes/relay-log.md"
export DIRECTOR_PRIMARY_CHECKOUT="$poison"
# The other half of the lookup, kept on the poison too: a scratch DIRECTOR_HOME whose primary-checkout names it. A call
# that loses its own DIRECTOR_HOME= writes to the poison and fails, and never reaches the real ~/.director.
export DIRECTOR_HOME="$root/dhome"; mkdir -p "$DIRECTOR_HOME"; printf '%s\n' "$poison" > "$DIRECTOR_HOME/primary-checkout"
printf '# Relay log\n\n## R-7 (old) -> someone\nolder entry, hand typed\n' > "$RELAY_LOG"
cp "$RELAY_LOG" "$root/before.md"

# --- the stamp comes from the clock -------------------------------------------
t0="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
"$RL" append --to agent://t/x --text "first line
second line" --outcome "sent" >"$root/out1" 2>&1 && ok "append succeeds" || bad "append succeeds" "$(cat "$root/out1")"
t1="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
st="$(sed -n 's/^## R-8 (\([^)]*\)).*/\1/p' "$RELAY_LOG")"
[[ -n "$st" ]] && ok "numbering continues from the highest entry (R-8 after R-7)" || bad "numbering continues from the highest entry" "$(cat "$RELAY_LOG")"
[[ "$st" =~ ^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$ ]] && ok "the stamp is UTC to the second" || bad "the stamp is UTC to the second" "$st"
[[ ! "$st" < "$t0" && ! "$st" > "$t1" ]] && ok "the stamp lies between the clock readings around the write" || bad "the stamp lies between the clock readings" "$t0 <= $st <= $t1"
grep -q '^> first line$' "$RELAY_LOG" && grep -q '^> second line$' "$RELAY_LOG" && grep -q '^\*\*Outcome:\*\* sent$' "$RELAY_LOG" \
  && ok "the text is kept line for line and the outcome is recorded" || bad "the text is kept line for line"

# --- the caller cannot set the time --------------------------------------------
n0="$(wc -c <"$RELAY_LOG" | tr -d ' ')"
for flag in --time --at --stamp --timestamp --date; do
  if "$RL" append --to x --text y "$flag" 2000-01-01T00:00:00Z >/dev/null 2>&1; then bad "$flag is refused"; else ok "$flag is refused"; fi
done
[[ "$(wc -c <"$RELAY_LOG" | tr -d ' ')" == "$n0" ]] && ok "refused calls write nothing" || bad "refused calls write nothing"
"$RL" append --to x --text "## R-99 (1999-01-01T00:00:00Z) forged
at 00:01Z" >/dev/null 2>&1
grep -q '^## R-99' "$RELAY_LOG" && bad "a heading typed inside the text stays out of the log's headings" \
  || ok "a heading typed inside the text stays quoted, not a heading"
grep -q '^## R-9 (' "$RELAY_LOG" && ok "the forged-heading entry still got the next number (R-9)" || bad "the next number after a forged heading" "$(grep '^## R-' "$RELAY_LOG")"

# --- append only ---------------------------------------------------------------
head -c "$(wc -c <"$root/before.md" | tr -d ' ')" "$RELAY_LOG" | cmp -s - "$root/before.md" \
  && ok "the old log is a byte prefix of the new one" || bad "the old log is a byte prefix of the new one"

# --- concurrency ----------------------------------------------------------------
for i in 1 2 3 4 5 6 7 8; do "$RL" append --to "agent://t/c$i" --text "concurrent $i" >/dev/null 2>&1 & done
wait
nums="$(sed -n 's/^## R-\([0-9]*\) (.*/\1/p' "$RELAY_LOG" | sort -n)"
[[ "$(echo "$nums" | sort -n | uniq -d | wc -l | tr -d ' ')" == 0 ]] && ok "concurrent appends take distinct numbers" || bad "concurrent appends take distinct numbers" "$nums"
c="$(grep -c '^> concurrent [1-8]$' "$RELAY_LOG")"
[[ "$c" == 8 ]] && ok "all eight concurrent appends landed whole" || bad "all eight concurrent appends landed whole" "$c"

# --- outcome notes ----------------------------------------------------------------
t0="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
"$RL" outcome R-8 --text "peer replied" >/dev/null 2>&1 && ok "outcome for an existing entry succeeds" || bad "outcome for an existing entry succeeds"
t1="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
os="$(sed -n 's/^### R-8 outcome (\([^)]*\))$/\1/p' "$RELAY_LOG")"
[[ -n "$os" && ! "$os" < "$t0" && ! "$os" > "$t1" ]] && ok "the outcome stamp comes from the clock too" || bad "the outcome stamp comes from the clock" "$os"
n0="$(wc -c <"$RELAY_LOG" | tr -d ' ')"
if "$RL" outcome R-9999 --text "nobody" >/dev/null 2>&1; then bad "an outcome for a missing entry is refused"; else ok "an outcome for a missing entry is refused"; fi
[[ "$(wc -c <"$RELAY_LOG" | tr -d ' ')" == "$n0" ]] && ok "and writes nothing" || bad "and writes nothing"
if "$RL" append --to x --text "   " >/dev/null 2>&1; then bad "empty text is refused"; else ok "empty text is refused"; fi

# --- a log that does not exist yet -------------------------------------------------
fresh="$root/fresh.md"
RELAY_LOG="$fresh" "$RL" append --to x --text first >/dev/null 2>&1 && grep -q '^## R-1 (' "$fresh" \
  && ok "a new log starts at R-1" || bad "a new log starts at R-1"

# --- no log path: refuse, never guess ------------------------------------------------
cp "$RL" "$root/loose-relay-log"
set +e
env -u RELAY_LOG -u DIRECTOR_PRIMARY_CHECKOUT DIRECTOR_HOME="$root/no-director-home" "$root/loose-relay-log" append --to x --text y >"$root/np" 2>&1; rc=$?
set -e
[[ $rc -ne 0 ]] && grep -q 'RELAY_LOG' "$root/np" && ok "with no log path it refuses and names RELAY_LOG" || bad "with no log path it refuses" "rc=$rc $(cat "$root/np")"
[[ ! -s "$poison/sim/notes/relay-log.md" ]] && ok "the no-log-path case wrote nothing to a configured primary" || bad "the no-log-path case wrote nothing to a configured primary" "$(head -c 200 "$poison/sim/notes/relay-log.md")"
# R1: the refusal names the primary checkout settings, not the old symlink advice
grep -q 'DIRECTOR_PRIMARY_CHECKOUT' "$root/np" && grep -q 'primary-checkout' "$root/np" && ! grep -qi 'symlink' "$root/np" \
  && ok "the refusal names DIRECTOR_PRIMARY_CHECKOUT and primary-checkout, and gives no symlink advice" \
  || bad "the refusal names DIRECTOR_PRIMARY_CHECKOUT and primary-checkout, and gives no symlink advice" "$(cat "$root/np")"

# N1 (review of #814): the guard must not rest on the one per-call DIRECTOR_HOME= above. The verifier's own environment
# keeps both halves of the primary lookup on the poison (DIRECTOR_PRIMARY_CHECKOUT, and a scratch DIRECTOR_HOME whose
# primary-checkout names it), so a call that loses its per-call assignment writes to the poison and the case above fails.
[[ "${DIRECTOR_HOME:-}" == "$root"/* && "$(head -n 1 "$DIRECTOR_HOME/primary-checkout" 2>/dev/null)" == "$poison" ]] \
  && ok "N1: the verifier's DIRECTOR_HOME is a scratch home whose primary-checkout names the poison" \
  || bad "N1: the verifier's DIRECTOR_HOME is a scratch home whose primary-checkout names the poison" "DIRECTOR_HOME='${DIRECTOR_HOME:-}'"
# The detector, run safely: a scratch HOME (so the real home cannot be reached) and no per-call DIRECTOR_HOME. It must reach the poison.
mkdir -p "$root/fakehome"
env -u RELAY_LOG -u DIRECTOR_PRIMARY_CHECKOUT HOME="$root/fakehome" "$root/loose-relay-log" append --to x --text y >"$root/np-n1" 2>&1 || true
[[ -s "$poison/sim/notes/relay-log.md" ]] \
  && ok "N1: a no-log-path call that loses its per-call DIRECTOR_HOME= reaches the poison, so the case above would fail" \
  || bad "N1: a no-log-path call that loses its per-call DIRECTOR_HOME= reaches the poison" "$(head -c 160 "$root/np-n1")"
: > "$poison/sim/notes/relay-log.md"

# --- a trackable path inside a git work tree is refused ---------------------------------
repo="$root/repo"; mkdir -p "$repo/notes" "$repo/ign"
git -C "$repo" init -q
printf 'ign/\n' > "$repo/.gitignore"
if RELAY_LOG="$repo/notes/relay-log.md" "$RL" append --to x --text y >"$root/tr" 2>&1; then bad "a trackable path in a work tree is refused"; else
  grep -q 'not ignored' "$root/tr" && ok "a trackable path in a work tree is refused" || bad "a trackable path refusal names why" "$(cat "$root/tr")"; fi
[[ ! -e "$repo/notes/relay-log.md" ]] && ok "and nothing was created there" || bad "and nothing was created there"
RELAY_LOG="$repo/ign/relay-log.md" "$RL" append --to x --text y >/dev/null 2>&1 && ok "an ignored path in a work tree is accepted" || bad "an ignored path in a work tree is accepted"

# --- --ws: the workstream an entry is about (ledger fill, LF1) ------------------------
# The id is written by the writer and checked for shape only; the ledger is never opened.
wsl="$root/ws-log.md"
RELAY_LOG="$wsl" "$RL" append --to agent://t/ws --ws alpha --ws beta.2 --text "about two rows" >/dev/null 2>&1 \
  && ok "append accepts --ws, repeated" || bad "append accepts --ws, repeated"
python3 - "$wsl" <<'P' && ok "the entry carries one **Workstream:** line right after its heading, naming each slug" || bad "the Workstream line sits right after the heading" "$(cat "$wsl")"
import re, sys
t = open(sys.argv[1]).read().split("\n")
assert re.match(r"^## R-1 \(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ\) -> agent://t/ws$", t[0]), t[0]
assert t[1] == "**Workstream:** alpha, beta.2", t[1]
assert t[2] == "**Text, verbatim:**", t[2]
P
RELAY_LOG="$wsl" "$RL" append --to agent://t/ws --text "no ws given" >/dev/null 2>&1
python3 - "$wsl" <<'P' && ok "an entry written without --ws has no Workstream line" || bad "an entry without --ws has no Workstream line"
import sys
t = open(sys.argv[1]).read()
second = t.split("## R-2 ", 1)[1]
assert "**Workstream:**" not in second.split("**Outcome:**")[0], second
P
n0="$(wc -c <"$wsl" | tr -d ' ')"
for bad_ws in 'Bad Slug' 'UPPER' '-lead' 'a/b' ''; do
  if RELAY_LOG="$wsl" "$RL" append --to x --ws "$bad_ws" --text y >"$root/wsout" 2>&1; then bad "--ws '$bad_ws' is refused"; else
    grep -qi 'ws' "$root/wsout" && ok "--ws '$bad_ws' is refused and says why" || bad "--ws '$bad_ws' refusal names the flag" "$(cat "$root/wsout")"; fi
done
[[ "$(wc -c <"$wsl" | tr -d ' ')" == "$n0" ]] && ok "a refused --ws writes nothing" || bad "a refused --ws writes nothing"
# A **Workstream:** line typed inside the text stays quoted, as a forged heading does.
RELAY_LOG="$wsl" "$RL" append --to x --text "**Workstream:** victim" >/dev/null 2>&1
grep -q '^\*\*Workstream:\*\* victim' "$wsl" && bad "a Workstream line typed in the text stays quoted" || ok "a Workstream line typed in the text stays quoted, not a field"
# An unknown slug is written: relay-log does not read the ledger, and works with no ledger, no dws and a held ledger lock.
mkdir -p "$root/noledger"
( export DIRECTOR_STATE="$root/noledger/none"; PATH="/usr/bin:/bin"; RELAY_LOG="$wsl" "$RL" append --to x --ws nosuch --text unknown >/dev/null 2>&1 ) \
  && grep -q '^\*\*Workstream:\*\* nosuch$' "$wsl" && ok "an unknown slug is written; relay-log needs no ledger" || bad "an unknown slug is written"

# --- --kind answer: the cue for a Reply Shelf row (a relayed answer owes one) -----------------
# The entry is the same as any other. The writer also prints one line after the heading
# naming the shelf-row call to make; it writes nothing else, and the heading stays line one.
al="$root/answer-log.md"
RELAY_LOG="$al" "$RL" append --to agent://t/a --ask I-12 --kind answer --text "the answer" >"$root/aout" 2>&1 \
  && ok "--kind answer is accepted with an ask" || bad "--kind answer is accepted with an ask" "$(cat "$root/aout")"
head -n1 "$root/aout" | grep -q '^## R-1 (' && ok "the heading is still the first output line" || bad "the heading is still the first output line" "$(cat "$root/aout")"
[[ "$(sed -n 2p "$root/aout")" == "shelf: relayed answer for I-12; build its row with shelf-row new --ask I-12 --asked-by NAME --asked-of NAME --summary-file F --source S, then apply the write to replies" ]] \
  && ok "the second line names the shelf-row call, with the ask filled in" || bad "the second line names the shelf-row call" "$(cat "$root/aout")"
[[ "$(grep -c . "$root/aout")" == 2 ]] && ok "and there are only those two lines" || bad "only two output lines" "$(cat "$root/aout")"
grep -q '^\*\*Kind:\*\* answer$' "$al" && ok "the entry records Kind: answer" || bad "the entry records Kind: answer"
n0="$(wc -c <"$al" | tr -d ' ')"
if RELAY_LOG="$al" "$RL" append --to agent://t/a --kind answer --text "no ask" >"$root/aout2" 2>&1; then bad "--kind answer without --ask is refused"; else
  grep -q 'ask' "$root/aout2" && ok "--kind answer without --ask is refused and names --ask" || bad "refusal names --ask" "$(cat "$root/aout2")"; fi
[[ "$(wc -c <"$al" | tr -d ' ')" == "$n0" ]] && ok "and writes nothing" || bad "and writes nothing"
RELAY_LOG="$al" "$RL" append --to agent://t/a --ask I-13 --kind relay --text "plain relay" >"$root/aout3" 2>&1
[[ "$(grep -c . "$root/aout3")" == 1 ]] && ok "other kinds print the heading alone, as before" || bad "other kinds print the heading alone" "$(cat "$root/aout3")"

# --- S11: --card <path|none> writes a **Card:** line (aae-orc-dysqv; widening of design row 11, ruled in scope by director 01M7R3ECP4) --
cl="$root/card-relay.md"; : >"$cl"
RELAY_LOG="$cl" "$RL" append --to agent://t/a --kind question --card /tmp/cards/q1.md --text "decide?" >"$root/cout1" 2>&1 \
  && ok "relay_log_card_accepts_a_path" || bad "relay_log_card_accepts_a_path" "--card refused: $(cat "$root/cout1")"
RELAY_LOG="$cl" "$RL" append --to agent://t/a --kind question --card none --text "no decision" >"$root/cout2" 2>&1 \
  && ok "relay_log_card_accepts_none" || bad "relay_log_card_accepts_none" "--card none refused: $(cat "$root/cout2")"
RELAY_LOG="$cl" "$RL" append --to agent://t/a --kind question --text "no card given" >"$root/cout3" 2>&1 || true
grep -q '^\*\*Card:\*\* /tmp/cards/q1.md$' "$cl" && ok "relay_log_card_line_holds_the_path" || bad "relay_log_card_line_holds_the_path" "$(cat "$cl")"
grep -q '^\*\*Card:\*\* none$' "$cl" && ok "relay_log_card_line_holds_none" || bad "relay_log_card_line_holds_none" "$(cat "$cl")"
[[ "$(grep -c '^\*\*Card:\*\*' "$cl")" == 2 ]] && ok "relay_log_no_card_flag_writes_no_card_line" || bad "relay_log_no_card_flag_writes_no_card_line" "want 2 Card lines for 3 entries, got $(grep -c '^\*\*Card:\*\*' "$cl")"
python3 - "$cl" <<'P' && ok "relay_log_card_line_follows_kind_before_text" || bad "relay_log_card_line_follows_kind_before_text" "order of Kind, Card, Text lines is wrong"
import sys
t = open(sys.argv[1]).read().split("\n## ")
e = [x for x in t if "q1.md" in x][0].splitlines()
k = [i for i, l in enumerate(e) if l.startswith("**Kind:**")]
c = [i for i, l in enumerate(e) if l.startswith("**Card:**")]
x = [i for i, l in enumerate(e) if l.startswith("**Text, verbatim:**")]
assert k and c and x and k[0] < c[0] < x[0], (k, c, x)
P

# --- M5: --task and --session write **Task:** and **Session:** lines (aae-orc-e6cgf) --
tl="$root/task-relay.md"; : >"$tl"
RELAY_LOG="$tl" "$RL" append --to agent://t/a --ask I-7 --kind relay --task I-7 --session w/builder --text "with a session" >"$root/tout1" 2>&1 \
  && ok "relay_log_task_and_session_are_accepted" || bad "relay_log_task_and_session_are_accepted" "refused: $(cat "$root/tout1")"
RELAY_LOG="$tl" "$RL" append --to role://t/b --ask I-7 --kind relay --task I-7 --session unresolved --text "role recipient" >"$root/tout2" 2>&1 \
  && ok "relay_log_session_accepts_unresolved" || bad "relay_log_session_accepts_unresolved" "refused: $(cat "$root/tout2")"
RELAY_LOG="$tl" "$RL" append --to agent://t/a --ask I-7 --kind relay --text "neither flag" >/dev/null 2>&1 || true
grep -q '^\*\*Task:\*\* I-7$' "$tl" && grep -q '^\*\*Session:\*\* w/builder$' "$tl" && grep -q '^\*\*Session:\*\* unresolved$' "$tl" \
  && ok "relay_log_task_and_session_lines_hold_their_values" || bad "relay_log_task_and_session_lines_hold_their_values" "$(cat "$tl")"
[[ "$(grep -c '^\*\*Task:\*\*' "$tl")" == 2 && "$(grep -c '^\*\*Session:\*\*' "$tl")" == 2 ]] \
  && ok "relay_log_no_flag_writes_no_task_or_session_line" || bad "relay_log_no_flag_writes_no_task_or_session_line" "want 2 of each for 3 entries"
n1="$(wc -c <"$tl" | tr -d ' ')"
if RELAY_LOG="$tl" "$RL" append --to agent://t/a --task 7 --text x >"$root/tout3" 2>&1; then bad "relay_log_task_that_is_not_an_ask_id_is_refused"; else
  grep -q -e '--task' "$root/tout3" && grep -q -e 'I-<n>' "$root/tout3" && ok "relay_log_task_that_is_not_an_ask_id_is_refused" || bad "relay_log_task_that_is_not_an_ask_id_is_refused" "refusal does not name --task and the I-<n> form: $(cat "$root/tout3")"; fi
if RELAY_LOG="$tl" "$RL" append --to agent://t/a --task I-7 --session t --text x >"$root/tout4" 2>&1; then bad "relay_log_session_that_is_not_workspace_slash_name_is_refused"; else
  grep -q -e '--session' "$root/tout4" && grep -q -e '<workspace>/<name>' "$root/tout4" && ok "relay_log_session_that_is_not_workspace_slash_name_is_refused" || bad "relay_log_session_that_is_not_workspace_slash_name_is_refused" "refusal does not name --session and the <workspace>/<name> form: $(cat "$root/tout4")"; fi
[[ "$(wc -c <"$tl" | tr -d ' ')" == "$n1" ]] && grep -q '^\*\*Task:\*\*' "$tl" && ok "relay_log_refused_task_and_session_write_nothing" || bad "relay_log_refused_task_and_session_write_nothing"

echo "$pass passed, $fail failed"
[[ $fail -eq 0 ]]
