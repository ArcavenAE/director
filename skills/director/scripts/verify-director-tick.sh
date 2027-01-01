#!/usr/bin/env bash
# Prove director-tick, slice 5 of sim/design/director-standing-loop.md (section 2, "The tick", and
# director's S5 rulings recorded on aae-orc-5icwm). Red first: until director-tick exists every case
# below reports MISS, and each MISS is an assertion on a missing output, not a build error.
#
# The tick is one pass. It reads and computes, and writes $DIRECTOR_STATE/loop-status.json:
#   {"schema":1,"ran_at":"<UTC>","steps":{"<step>":{"status":"ok|skipped|gap","reason":"..."}},
#    "due":{"drain":bool,"desk_read":bool,"dashboard":bool},
#    "seats":[{"id","cue","cue_reason","cue_bound"}],
#    "overdue":{"requests":[{"ask","owner","line","age_seconds","why"}],
#               "reviewed_unmerged":[{"pr","author","reviewed_at"}],
#               "intakes":[{"intake","due_at","last_relay"}],
#               "unjoined_seats":[{"seat","cluster","team","age_minutes","class"}]},
#    "unjoined_seats_no_mcp":[<the same rows>]}
# steps: desk_refresh, waiting_write, stalled_ideas, presence, ask_alarms, reviewed_unmerged, open_intakes, unjoined_seats,
# decided_not_built (and profile, only when a [loop] value
# is refused). It never types into a pane, never sends or acks on the bus, never writes the Desk, and
# never runs the dashboard writer.
#
# Run conditions: every run is env -i with a scratch HOME, a short scratch TMPDIR and a scratch
# DIRECTOR_STATE, no MARVEL_*, DIRECTOR_* (beyond DIRECTOR_STATE and DIRECTOR_PROFILE set inside
# the scratch tree) or NATS_* variable. tmux, nats, nats-server, gh, dash-writer and director-mcp on
# PATH are fakes that log every call, so a call to the live bus, a pane or GitHub is visible and none
# is made. Nothing is written outside the scratch tree. The clock is TICK_NOW, so ages are exact.
#
# Covered: decided_not_built (seed rows read into the status); status-written-and-valid-json; no-tmux-or-nats-call; dashboard-untouched; idempotent;
# each-step-gap-has-reason; due-flags-from-stamps (drain at the 30 minute default, desk_read at 24
# hours, dashboard at the 12 hour default); loop values read from [loop] (tick_interval,
# digest_max_age); positive-interval-refused; never-list; no temp file left behind.
#
# Usage: skills/director/scripts/verify-director-tick.sh   Exit nonzero on any miss.
#        DIRECTOR_TICK_BIN=<path> to test another copy.
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
TICK="${DIRECTOR_TICK_BIN:-$here/director-tick}"
PY="$(command -v python3 || true)"
[[ -n "$PY" ]] || { echo "python3 not on PATH"; exit 2; }
"$PY" -c 'import sys; sys.exit(0 if sys.version_info >= (3, 11) else 1)' || { echo "python3 3.11 or newer is needed"; exit 2; }
pydir="$(dirname "$PY")"

work="$(cd "$(mktemp -d "${TMPDIR:-/tmp}/director-tick-verify.XXXXXX")" && pwd -P)"
trap 'rm -rf "$work"' EXIT
fail=0
miss() { echo "MISS: $*"; fail=1; }
okay() { echo "ok: $*"; }

NOW=2026-11-18T12:00:00Z
bin="$work/fakebin"; mkdir -p "$bin"
calls="$work/calls.log"; : >"$calls"
for t in tmux nats nats-server gh dash-writer; do
  printf '#!/bin/sh\nprintf "%s %%s\\n" "$*" >>"$CALLS_LOG"\nexit 0\n' "$t" >"$bin/$t"
done
# gh answers an empty list, so waiting_write has nothing to ask about even if it does call it
cat >"$bin/gh" <<'EOF'
#!/bin/sh
printf 'gh %s\n' "$*" >>"$CALLS_LOG"
case "${FAKE_GH:-ok}:$1 $2" in
  fail:*) echo "gh: HTTP 502 from api.github.com" >&2; exit 1 ;;
  rate:*) echo "gh: API rate limit exceeded" >&2; exit 1 ;;
  "ok:search prs") if [ -n "${FAKE_GH_DIR:-}" ]; then cat "$FAKE_GH_DIR/search.json"; else echo "[]"; fi ;;
  "ok:pr view") if [ -n "${FAKE_GH_DIR:-}" ]; then cat "$FAKE_GH_DIR/view-$3.json"; else echo "[]"; fi ;;
  *) echo "[]" ;;
esac
EOF
cat >"$bin/director-mcp" <<'EOF'
#!/bin/sh
printf 'director-mcp %s\n' "$*" >>"$CALLS_LOG"
if [ "$1" = notify ]; then
  # keep the status file as notify saw it, so the test can tell what ran before it
  cp "$3" "$DIRECTOR_STATE/seen-by-notify.json"
  # the status as a reader finds it while the send is in flight
  if [ -f "$DIRECTOR_STATE/loop-status.json" ]; then cp "$DIRECTOR_STATE/loop-status.json" "$DIRECTOR_STATE/standing-during-send.json"; fi
  if [ "$4" != --to ]; then echo "director-mcp notify: no address configured; nothing sent" >&2; exit 1; fi
  if [ "${FAKE_NOTIFY:-ok}" = refused ]; then echo "director-mcp notify: not sent: no live presence for role://t/supervisor" >&2; exit 1; fi
  exit 0
fi
if [ "$1" = asks ]; then
  case "${FAKE_ASKS:-none}" in
    one) cat <<'JSON'
{"generated_at":"2026-11-18T12:00:00Z","partial":false,"alarms":[{"ask":"01ASK","text":"supervisor -> builder: build the thing (sent 20m ago, unacked)","age_seconds":1200}],
 "gaps":{"reader_down":[],"streams_not_read":[]},
 "rows":[{"ask":"01OTHER","owner":{"address":"agent://t/other"},"line":"not alarmed"},
         {"ask":"01ASK","owner":{"address":"agent://t/beta-2"},"line":"build the thing"}]}
JSON
    ;;
    # the ledger lists past outages first and the current one last
    down) echo '{"partial":false,"alarms":[],"rows":[],"gaps":{"reader_down":["reader down 2026-11-17T01:00:00Z to 2026-11-17T02:00:00Z","reader down 2026-11-18T11:00:00Z to now"],"streams_not_read":[]}}' ;;
    downone) echo '{"partial":false,"alarms":[{"ask":"01ASK","text":"why","age_seconds":1200}],"rows":[],"gaps":{"reader_down":["reader down 2026-11-18T11:00:00Z to now"],"streams_not_read":[]}}' ;;
    partial) echo '{"partial":true,"alarms":[],"rows":[],"gaps":{"reader_down":[],"streams_not_read":["AGENT_AUDIT: timeout","OTHER: timeout"]}}' ;;
    partialone) echo '{"partial":true,"alarms":[{"ask":"01ASK","text":"why","age_seconds":1200}],"rows":[],"gaps":{"reader_down":[],"streams_not_read":["AGENT_AUDIT: timeout"]}}' ;;
    # a clean-looking report with a nonzero exit, so only the exit status says it failed
    downpartial) echo '{"partial":true,"alarms":[],"rows":[],"gaps":{"reader_down":["reader down 2026-11-17T01:00:00Z to 2026-11-17T02:00:00Z"],"streams_not_read":["AGENT_AUDIT: timeout"]}}' ;;
    exit1) echo '{"partial":false,"alarms":[],"rows":[],"gaps":{"reader_down":[],"streams_not_read":[]}}'; echo "director-mcp asks: boom" >&2; exit 1 ;;
    badjson) echo 'not json' ;;
    # the real reader prints a connect failure to stderr and exits 0 with no output
    fail) echo "director-mcp asks: connect nats://x: refused" >&2 ;;
    *) echo '{"partial":false,"alarms":[],"rows":[],"gaps":{"reader_down":[],"streams_not_read":[]}}' ;;
  esac
  exit 0
fi
case "${FAKE_ROSTER:-ok}" in
  fail) echo "director-mcp roster: connect refused" >&2; exit 1 ;;
  badread) cat <<'JSON'
{"read_at":"yesterday","rows":[{"agent_id":"never","fresh":true,"cue":"unverified","cue_nonces_sent":4,"connected_at":"2026-11-18T11:00:00Z"}]}
JSON
  ;;
  bound) cat <<'JSON'
{"read_at":"2026-11-18T12:00:00Z","rows":[
 {"agent_id":"never","fresh":true,"cue":"unverified","cue_nonces_sent":4,"connected_at":"2026-11-18T11:00:00Z"},
 {"agent_id":"never-stalled","fresh":true,"cue":"stalled","cue_nonces_sent":0,"connected_at":"2026-11-18T11:00:00Z"},
 {"agent_id":"at-the-wait","fresh":true,"cue":"unverified","cue_nonces_sent":0,"connected_at":"2026-11-18T11:55:00Z"},
 {"agent_id":"young","fresh":true,"cue":"unverified","cue_nonces_sent":0,"connected_at":"2026-11-18T11:55:01Z"},
 {"agent_id":"proved","fresh":true,"cue":"unverified","cue_nonces_sent":1,"cue_proved_at":"2026-11-18T11:10:00Z","connected_at":"2026-11-18T11:00:00Z"},
 {"agent_id":"live","fresh":true,"cue":"live","cue_nonces_sent":0,"cue_proved_at":"2026-11-18T11:10:00Z","connected_at":"2026-11-18T11:00:00Z"},
 {"agent_id":"old-shim","fresh":true,"cue":"unverified","connected_at":"2026-11-18T11:00:00Z"},
 {"agent_id":"no-start","fresh":true,"cue":"unverified","cue_nonces_sent":0},
 {"agent_id":"future-start","fresh":true,"cue":"unverified","cue_nonces_sent":0,"connected_at":"2026-11-18T12:05:00Z"},
 {"agent_id":"stale","fresh":false,"cue":"unverified","cue_nonces_sent":0,"connected_at":"2026-11-18T11:00:00Z"},
 {"agent_id":"no-cue","fresh":true,"connected_at":"2026-11-18T11:00:00Z"},
 {"agent_id":"cue-off","fresh":true,"cue":"off","connected_at":"2026-11-18T11:00:00Z"}]}
JSON
  ;;
  *) cat <<'JSON'
{"read_at":"2026-11-18T12:00:00Z","rows":[
 {"agent_id":"alpha-1","team":"t","role":"builder","instance":"i1","fresh":true,"age_seconds":5,"cue":"live"},
 {"agent_id":"beta-2","team":"t","role":"reviewer","instance":"i2","fresh":true,"age_seconds":9,"cue":"unverified","cue_reason":"no nonce echo after self-test"}]}
JSON
  ;;
esac
EOF
chmod +x "$bin"/*

# fresh_state <name>: a new scratch state dir, printed
# It holds a current digest.md: the tick writes a missing or old digest (slice 17), and a first run that wrote one
# would change an input of the second, so two runs at one clock would differ for a reason these cases do not test.
# The digest step is proved in verify-dws-digest.sh.
fresh_state() { local d="$work/$1"; rm -rf "$d"; mkdir -p "$d/home" "$d/tmp" "$d/state"; printf 'a current digest\n' >"$d/state/digest.md"; printf '%s' "$d"; }

# tick <case dir> [VAR=value...]: one env -i run; stdout and stderr go to <dir>/out and <dir>/err,
# the exit status to <dir>/rc, so a missing script is an assertion failure and not an abort
tick() {
  local d="$1"; shift
  local rc=0
  env -i HOME="$d/home" TMPDIR="$d/tmp" PATH="$bin:$pydir:/usr/bin:/bin" LANG=C \
    DIRECTOR_STATE="$d/state" CALLS_LOG="$calls" TICK_NOW="$NOW" "$@" \
    "$TICK" >"$d/out" 2>"$d/err" || rc=$?
  printf '%s' "$rc" >"$d/rc"
}
status() { printf '%s/state/loop-status.json' "$1"; }

# jq-free JSON probe: pyq <file> <python expr over d>; prints the value, or MISSING when unreadable
pyq() { "$PY" -I -c '
import json,sys
try:
    d=json.load(open(sys.argv[1])); print(eval(sys.argv[2]))
except Exception:
    print("MISSING")' "$1" "$2"; }

# --- control: the fakes log, so "no call" below means no call ---------------------------------------
: >"$calls"
env -i PATH="$bin:/usr/bin:/bin" CALLS_LOG="$calls" director-mcp roster --json >/dev/null
env -i PATH="$bin:/usr/bin:/bin" CALLS_LOG="$calls" tmux list-sessions
grep -q '^director-mcp roster --json$' "$calls" && grep -q '^tmux list-sessions$' "$calls" \
  && okay "control: the fakes log every call" || miss "control: a fake did not log"

# --- status-written-and-valid-json ---------------------------------------------------------------
d="$(fresh_state basic)"; : >"$calls"; tick "$d"
s="$(status "$d")"
[[ "$(cat "$d/rc" 2>/dev/null || echo none)" == 0 ]] && okay "tick exits 0" || miss "tick exits 0 (rc $(cat "$d/rc" 2>/dev/null || echo none): $(head -c 200 "$d/err" 2>/dev/null))"
[[ "$(pyq "$s" 'd["schema"]')" == 1 ]] && okay "schema is 1" || miss "status-written-and-valid-json: schema 1 in $s"
[[ "$(pyq "$s" 'd["ran_at"]')" == "$NOW" ]] && okay "ran_at is the tick clock" || miss "ran_at equals TICK_NOW"
[[ "$(pyq "$s" 'sorted(d["steps"])')" == "['ask_alarms', 'decided_not_built', 'desk_refresh', 'digest', 'notify', 'open_intakes', 'presence', 'reviewed_unmerged', 'stalled_ideas', 'swap_back', 'unjoined_seats', 'waiting_write']" ]] \
  && okay "the twelve steps are named" || miss "steps should be ask_alarms, decided_not_built, desk_refresh, digest, notify, open_intakes, presence, reviewed_unmerged, stalled_ideas, swap_back, unjoined_seats, waiting_write"
[[ "$(pyq "$s" 'all(v["status"] in ("ok","skipped","gap") for v in d["steps"].values())')" == True ]] \
  && okay "every step is ok, skipped or gap" || miss "step statuses are ok, skipped or gap"
[[ "$(pyq "$s" 'sorted(d["due"])')" == "['dashboard', 'desk_read', 'drain']" && "$(pyq "$s" 'all(isinstance(v,bool) for v in d["due"].values())')" == True ]] \
  && okay "due names drain, desk_read, dashboard as booleans" || miss "due names drain, desk_read, dashboard as booleans"
[[ "$(pyq "$s" '[(x["id"],x["cue"],x.get("cue_reason","")) for x in d["seats"]]')" == "[('alpha-1', 'live', ''), ('beta-2', 'unverified', 'no nonce echo after self-test')]" ]] \
  && okay "seats carry id, cue and cue_reason from the roster" || miss "seats carry id, cue and cue_reason from the roster"

# --- cue_bound: which seats never proved their cue (aae-orc-0tr7z) ------------------------------------------
d="$(fresh_state bound)"; tick "$d" FAKE_ROSTER=bound; s="$(status "$d")"
bound() { pyq "$s" '{x["id"]: x.get("cue_bound") for x in d["seats"]}["'"$1"'"]'; }
want_bound() { [[ "$(bound "$1")" == "$2" ]] && okay "cue_bound: $1 is $2" || miss "cue_bound: $1 should be $2, got $(bound "$1")"; }
want_bound never no
want_bound never-stalled no
want_bound at-the-wait no
want_bound young starting
want_bound proved yes
want_bound live yes
want_bound old-shim unknown
want_bound no-start unknown
want_bound future-start unknown
want_bound stale n/a
want_bound no-cue n/a
want_bound cue-off n/a
d="$(fresh_state badread)"; tick "$d" FAKE_ROSTER=badread; s="$(status "$d")"
want_bound never unknown

# --- no-tmux-or-nats-call ----------------------------------------------------------------------------
if [[ -f "$s" ]] && ! grep -Eq '^(tmux|nats|nats-server) ' "$calls" && ! grep -E '^director-mcp ' "$calls" | grep -Evqx 'director-mcp (roster --json|asks --json --all|notify --status [^ ]*/notify-input\.json( --to [^ ]+)?)' ; then
  grep -q '^director-mcp roster --json$' "$calls" && okay "no tmux or nats call; director-mcp is called only to read the roster and the asks, and to notify" \
    || miss "no-tmux-or-nats-call: presence was not read through director-mcp roster --json"
else
  miss "no-tmux-or-nats-call: a pane, bus or non-roster call was logged, or no status was written ($(tr '\n' ';' <"$calls"))"
fi

# --- notify_step_last: the tick ends by handing the finished status to director-mcp notify (aae-orc-52bji) -----------
d="$(fresh_state notify)"; : >"$calls"
printf 'schema_version = 1\n[loop]\nnotify_to = "role://t/supervisor"\n' >"$d/profile.toml"
tick "$d" DIRECTOR_PROFILE="$d/profile.toml"; s="$(status "$d")"
[[ "$(grep '^director-mcp ' "$calls" | tail -1)" == "director-mcp notify --status $d/state/notify-input.json --to role://t/supervisor" ]] \
  && okay "notify_step_last: notify is the last director-mcp call, with the profile's address" || miss "notify_step_last: the last director-mcp call should be notify with the profile's address"
[[ "$(pyq "$d/state/seen-by-notify.json" '"digest" in d["steps"] and "overdue" in d')" == True ]] \
  && okay "notify_step_last: the status notify reads holds every earlier step" || miss "notify_step_last: notify should read a status file written after every other step"
[[ "$(pyq "$s" 'd["steps"]["notify"]')" == "{'status': 'ok'}" ]] \
  && okay "notify_step_last: the step is ok" || miss "notify_step_last: there should be an ok notify step"
tick "$d" DIRECTOR_PROFILE="$d/profile.toml" FAKE_NOTIFY=refused
[[ "$(pyq "$d/state/standing-during-send.json" '"notify" in d["steps"]')" == True ]] \
  && okay "status_whole_during_send: a reader never finds a status without the notify step" || miss "status_whole_during_send: loop-status.json should not be rewritten before the send returns"
[[ "$(cat "$d/rc" 2>/dev/null || echo none)" == 0 && "$(pyq "$s" 'd["steps"]["notify"]["status"] + "|" + d["steps"]["notify"]["reason"]')" == gap\|*"no live presence"* ]] \
  && okay "notify_refused_is_gap: the refusal's words are the gap's reason" || miss "notify_refused_is_gap: a refused send should be a gap carrying the refusal, and the tick should exit 0"
d="$(fresh_state notify_none)"; tick "$d"; s="$(status "$d")"
[[ "$(pyq "$s" 'd["steps"]["notify"]["status"] + "|" + d["steps"]["notify"]["reason"]')" == gap\|*"no address configured"* ]] \
  && okay "notify_no_address_is_gap" || miss "notify_no_address_is_gap: with no [loop] notify_to the step should be a gap"

# --- dashboard-untouched --------------------------------------------------------------------------------
d="$(fresh_state dash)"; printf '{"last_run":"2026-11-18T01:00:00Z"}\n' >"$d/state/dash-writer.json"
before="$(shasum -a 256 <"$d/state/dash-writer.json")"; : >"$calls"; tick "$d"
[[ -f "$(status "$d")" ]] || miss "dashboard-untouched: no status was written"
after="$(shasum -a 256 <"$d/state/dash-writer.json")"
{ [[ "$before" == "$after" ]] && ! grep -q '^dash-writer ' "$calls" && [[ -f "$(status "$d")" ]]; } \
  && okay "dash-writer.json is byte-equal and dash-writer is never run" || miss "dashboard-untouched"

# --- idempotent -----------------------------------------------------------------------------------------
d="$(fresh_state idem)"; tick "$d"; cp "$(status "$d")" "$d/first.json" 2>/dev/null || : >"$d/first.json"
tick "$d"; cp "$(status "$d")" "$d/second.json" 2>/dev/null || : >"$d/second.json"
if [[ -s "$d/first.json" ]] && cmp -s "$d/first.json" "$d/second.json"; then okay "two runs at one clock are byte-identical"; else miss "idempotent: two runs at one clock differ or wrote nothing"; fi
tick "$d" TICK_NOW=2026-11-18T12:00:30Z
strip='json.dumps({k: v for k, v in d.items() if k != "ran_at"}, sort_keys=True)'
a="$(pyq "$d/first.json" "$strip")"; b="$(pyq "$(status "$d")" "$strip")"
{ [[ "$a" != MISSING && "$a" == "$b" ]] && [[ "$(pyq "$(status "$d")" 'd["ran_at"]')" == 2026-11-18T12:00:30Z ]]; } \
  && okay "a later run differs only in ran_at" || miss "idempotent: a later run differs in more than ran_at"

# --- each-step-gap-has-reason -----------------------------------------------------------------------------
d="$(fresh_state gaps)"; tick "$d" FAKE_ROSTER=fail; s="$(status "$d")"
[[ "$(pyq "$s" 'd["steps"]["presence"]["status"]')" == gap && "$(pyq "$s" 'len(d["steps"]["presence"]["reason"])>0')" == True && "$(pyq "$s" 'd["seats"]')" == "[]" ]] \
  && okay "a failing roster is a presence gap with a reason and no seats" || miss "each-step-gap-has-reason: presence gap with FAKE_ROSTER=fail"
[[ "$(pyq "$s" 'd["steps"]["stalled_ideas"]["status"]')" == gap && "$(pyq "$s" 'len(d["steps"]["stalled_ideas"]["reason"])>0')" == True ]] \
  && okay "no idea root named is a stalled_ideas gap with a reason, not a failed tick" || miss "each-step-gap-has-reason: stalled_ideas gap with the comment-only roots file"
[[ "$(pyq "$s" 'all(v["status"]=="ok" or len(v.get("reason",""))>0 for v in d["steps"].values())')" == True && "$(cat "$d/rc" 2>/dev/null || echo none)" == 0 ]] \
  && okay "every non-ok step carries a reason and the tick still exits 0" || miss "each-step-gap-has-reason: a non-ok step has no reason, or the tick failed"

# --- ask_alarms: the ask ledger's alarms reach the status (aae-orc-sz0vg) ------------------------------------
d="$(fresh_state asks_one)"; : >"$calls"; tick "$d" FAKE_ASKS=one; s="$(status "$d")"
[[ "$(pyq "$s" 'd["steps"]["ask_alarms"]')" == "{'status': 'ok'}" ]] \
  && okay "ask_alarms_reach_status: the step is ok" || miss "ask_alarms_reach_status: there should be an ok ask_alarms step"
[[ "$(pyq "$s" '[(r["ask"], r["owner"], r["line"], r["age_seconds"], r["why"]) for r in d["overdue"]["requests"]]')" \
  == "[('01ASK', 'agent://t/beta-2', 'build the thing', 1200, 'supervisor -> builder: build the thing (sent 20m ago, unacked)')]" ]] \
  && okay "ask_alarms_reach_status: the alarm is in overdue.requests with its ask, owner, line, age and why" \
  || miss "ask_alarms_reach_status: overdue.requests should carry the one alarm with ask, owner, line, age_seconds and why"
{ grep -qx 'director-mcp asks --json --all' "$calls" && ! grep -q 'ask-reader' "$calls"; } \
  && okay "ask_alarms_reach_status: the asks are read and the reader is not run" || miss "ask_alarms_reach_status: the step should call 'director-mcp asks --json --all' and never ask-reader"

d="$(fresh_state asks_down)"; tick "$d" FAKE_ASKS=down; s="$(status "$d")"
[[ "$(pyq "$s" 'd["steps"]["ask_alarms"]["status"] + "|" + d["steps"]["ask_alarms"]["reason"]')" == "gap|reader down 2026-11-18T11:00:00Z to now" ]] \
  && okay "ask_alarms_reader_down_is_gap: a stopped reader is a gap naming the current outage" || miss "ask_alarms_reader_down_is_gap: the gap should carry the last reader_down entry, the current outage"
[[ "$(pyq "$s" '"requests" in d.get("overdue", {})')" == False && -f "$s" && "$(pyq "$s" '"ask_alarms" in d["steps"]')" == True ]] \
  && okay "ask_alarms_reader_down_is_gap: a stopped reader with no alarms is not reported as an empty list" || miss "ask_alarms_reader_down_is_gap: with the reader down and no alarms, overdue.requests should be absent"

d="$(fresh_state asks_fail)"; tick "$d" FAKE_ASKS=fail; s="$(status "$d")"
[[ "$(pyq "$s" 'd["steps"]["ask_alarms"]["status"] + "|" + d["steps"]["ask_alarms"]["reason"]')" == "gap|director-mcp asks: connect nats://x: refused" ]] \
  && okay "ask_alarms_failure_is_gap: no output is a gap carrying the first error line" || miss "ask_alarms_failure_is_gap: an asks run with no output should be a gap carrying its first stderr line"

absent() { [[ "$(pyq "$(status "$1")" '"requests" in d.get("overdue", {})')" == False ]]; }
step() { pyq "$(status "$1")" 'd["steps"]["ask_alarms"]["status"] + "|" + d["steps"]["ask_alarms"].get("reason", "")'; }
absent "$work/asks_fail" && okay "ask_alarms_failure_is_gap: no list is written" || miss "ask_alarms_failure_is_gap: overdue.requests should be absent"

d="$(fresh_state asks_partial)"; tick "$d" FAKE_ASKS=partial
[[ "$(step "$d")" == "gap|AGENT_AUDIT: timeout" ]] && absent "$d" \
  && okay "ask_alarms_partial_is_gap: an unread stream is a gap, not an empty list" || miss "ask_alarms_partial_is_gap: a partial report should be a gap carrying the first streams_not_read entry and no empty list"

for case_ in "downone|reader down 2026-11-18T11:00:00Z to now" "partialone|AGENT_AUDIT: timeout"; do
  fake="${case_%%|*}"; d="$(fresh_state "asks_$fake")"; tick "$d" FAKE_ASKS="$fake"
  [[ "$(step "$d")" == "gap|${case_#*|}" && "$(pyq "$(status "$d")" '[r["ask"] for r in d["overdue"]["requests"]]')" == "['01ASK']" ]] \
    && okay "ask_alarms_gap_keeps_alarms: $fake is a gap that still carries its alarm" || miss "ask_alarms_gap_keeps_alarms: $fake should be a gap with the alarm carried"
done

for fake in exit1 badjson; do
  d="$(fresh_state "asks_$fake")"; tick "$d" FAKE_ASKS="$fake"
  [[ "$(step "$d")" == gap\|?* ]] && absent "$d" \
    && okay "ask_alarms_bad_run_is_gap: $fake is a gap with no list" || miss "ask_alarms_bad_run_is_gap: $fake should be a gap with a reason and no list"
done

d="$(fresh_state asks_clean)"; tick "$d"
[[ "$(step "$d")" == "ok|" && "$(pyq "$(status "$d")" 'd["overdue"]["requests"]')" == "[]" ]] \
  && okay "ask_alarms_clean_read_is_empty_list: nothing overdue is an empty list, unlike cannot tell" || miss "ask_alarms_clean_read_is_empty_list: a clean read with no alarms should write overdue.requests = []"

d="$(fresh_state asks_downpartial)"; tick "$d" FAKE_ASKS=downpartial
[[ "$(step "$d")" == "gap|reader down 2026-11-17T01:00:00Z to 2026-11-17T02:00:00Z; AGENT_AUDIT: timeout" ]] && absent "$d" \
  && okay "ask_alarms_outage_and_unread_both_named: a finished outage does not hide an unread stream" || miss "ask_alarms_outage_and_unread_both_named: the reason should carry the outage and the unread stream"

d="$(fresh_state asks_nobin)"; tick "$d" PATH="$pydir:/usr/bin:/bin"; s="$(status "$d")"
[[ "$(pyq "$s" 'd["steps"]["ask_alarms"]["status"]')" == gap && "$(pyq "$s" '"requests" in d.get("overdue", {})')" == False ]] \
  && okay "ask_alarms_missing_binary_is_gap: no director-mcp is a gap" || miss "ask_alarms_missing_binary_is_gap: with no director-mcp on PATH the step should be a gap"

# --- reviewed_unmerged: passed review, still not merged (aae-orc-qdxp9) ---------------------------------------
# NOW is 2026-11-18T12:00Z, so 2026-11-17T11:00Z is 25 hours old. One fixture, nine PRs:
#   1 by op, a bot COMMENT at head 25h old: listed        2 by bot, only bot's own COMMENT: listed only when bot is a
#   3 latest review at head asks for changes              reviewer identity
#   4 review 23h old    5 draft    6 review at an older head    7 repo outside watch_repos
#   8 reviewed 30h ago and again 1h ago    9 author not watched
ghd="$work/ghfix"; mkdir -p "$ghd"
"$PY" -I -c '
import json,sys
out=sys.argv[1]
def rv(who,state="COMMENTED",at="2026-11-17T11:00:00Z",oid="head"):
    return {"author":{"login":who},"state":state,"submittedAt":at,"commit":{"oid":oid}}
prs={1:("acme/app","op",False,[rv("bot")]),
     2:("acme/app","bot",False,[rv("bot")]),
     3:("acme/app","op",False,[rv("bot",at="2026-11-16T11:00:00Z"),rv("bot","CHANGES_REQUESTED")]),
     4:("acme/app","op",False,[rv("bot",at="2026-11-17T13:00:00Z")]),
     5:("acme/app","op",True,[rv("bot")]),
     6:("acme/app","op",False,[rv("bot",oid="older")]),
     7:("other/app","op",False,[rv("bot")]),
     8:("acme/app","op",False,[rv("bot",at="2026-11-17T06:00:00Z"),rv("bot",at="2026-11-18T11:00:00Z")]),
     9:("acme/app","stranger",False,[rv("bot")])}
json.dump([{"number":n,"repository":{"nameWithOwner":r}} for n,(r,a,d,v) in prs.items()],open(out+"/search.json","w"))
for n,(r,a,d,v) in prs.items():
    json.dump({"state":"OPEN","isDraft":d,"author":{"login":a},"headRefOid":"head","reviews":v},open(out+"/view-%d.json"%n,"w"))
' "$ghd"
watch() { printf 'schema_version = 1\n[loop]\nwatch_authors = ["op", "bot"]\nwatch_repos = ["acme/*"]\n%s\n' "${2:-}" >"$1/profile.toml"; }
listed() { pyq "$(status "$1")" '[r["pr"] for r in d["overdue"]["reviewed_unmerged"]]'; }

d="$(fresh_state ru_non_author)"; watch "$d"; tick "$d" DIRECTOR_PROFILE="$d/profile.toml" FAKE_GH_DIR="$ghd"; s="$(status "$d")"
[[ "$(listed "$d")" == "['acme/app#1']" ]] \
  && okay "reviewed_unmerged_lists_comment_only_pass: only the COMMENT-only pass by a non-author is listed" \
  || miss "reviewed_unmerged_lists_comment_only_pass: overdue.reviewed_unmerged should list acme/app#1 alone"
[[ "$(pyq "$s" '(d["overdue"]["reviewed_unmerged"][0]["author"], d["overdue"]["reviewed_unmerged"][0]["reviewed_at"])')" == "('op', '2026-11-17T11:00:00Z')" ]] \
  && okay "reviewed_unmerged_lists_comment_only_pass: the row carries its author and review time" || miss "reviewed_unmerged_lists_comment_only_pass: the row should carry author and reviewed_at"
[[ "$(pyq "$s" 'd["steps"]["reviewed_unmerged"]["status"]')" == ok ]] \
  && okay "reviewed_unmerged_lists_comment_only_pass: the step is ok" || miss "reviewed_unmerged_lists_comment_only_pass: the step should be ok"

d="$(fresh_state ru_self)"; watch "$d" 'reviewer_identities = ["bot"]'; tick "$d" DIRECTOR_PROFILE="$d/profile.toml" FAKE_GH_DIR="$ghd"
[[ "$(listed "$d")" == "['acme/app#1', 'acme/app#2']" ]] \
  && okay "reviewed_unmerged_counts_listed_self_review: a listed identity counts on its own PR" \
  || miss "reviewed_unmerged_counts_listed_self_review: with bot a reviewer identity, acme/app#1 and #2 should be listed"

for keys in 'watch_repos = ["acme/*"]' 'watch_authors = ["op"]'; do
  d="$(fresh_state ru_nokey)"; printf 'schema_version = 1\n[loop]\n%s\n' "$keys" >"$d/profile.toml"
  : >"$calls"; tick "$d" DIRECTOR_PROFILE="$d/profile.toml" FAKE_GH_DIR="$ghd"; s="$(status "$d")"
  { [[ "$(pyq "$s" 'd["steps"]["reviewed_unmerged"]["status"]')" == skipped && "$(pyq "$s" '"watch_" in d["steps"]["reviewed_unmerged"]["reason"]')" == True \
    && "$(pyq "$s" '"reviewed_unmerged" in d.get("overdue", {})')" == False ]] && ! grep -q '^gh search' "$calls"; } \
    && okay "reviewed_unmerged_skips_without_keys: only '$keys' is a skipped step that says why" || miss "reviewed_unmerged_skips_without_keys: only '$keys' should skip the step, naming the key"
done

d="$(fresh_state ru_gap)"; watch "$d"; tick "$d" DIRECTOR_PROFILE="$d/profile.toml" FAKE_GH=fail; s="$(status "$d")"
{ [[ "$(pyq "$s" 'd["steps"]["reviewed_unmerged"]["status"]')" == gap && "$(pyq "$s" '"HTTP 502" in d["steps"]["reviewed_unmerged"]["reason"]')" == True \
  && "$(pyq "$s" '"reviewed_unmerged" in d.get("overdue", {})')" == False ]]; } \
  && okay "reviewed_unmerged_gh_failure_is_gap: a failing gh is a gap and not an empty list" || miss "reviewed_unmerged_gh_failure_is_gap: a failing gh should be a gap with its error line and no list"

# A PATH that holds what the tick and its fakes run, and no gh and no marvel, wherever the host keeps its own.
nogh="$work/nogh"; mkdir -p "$nogh"
ln -s "$("$PY" -c 'import sys; print(sys.executable)')" "$nogh/python3"
ln -s "$bin/director-mcp" "$nogh/director-mcp"
for t in cat cp; do ln -s "$(command -v "$t")" "$nogh/$t"; done
d="$(fresh_state ru_nobin)"; watch "$d"; tick "$d" DIRECTOR_PROFILE="$d/profile.toml" PATH="$nogh"; s="$(status "$d")"
[[ "$(pyq "$s" 'd["steps"]["reviewed_unmerged"]["status"] + "|" + d["steps"]["reviewed_unmerged"]["reason"]')" == "gap|gh is not on PATH" ]] \
  && okay "reviewed_unmerged_missing_gh_is_gap: no gh is a gap" || miss "reviewed_unmerged_missing_gh_is_gap: with no gh on PATH the step should be a gap"
d="$(fresh_state us_nobin)"; tick "$d" PATH="$nogh"; s="$(status "$d")"
[[ "$(pyq "$s" 'd["steps"]["unjoined_seats"]["status"] + "|" + d["steps"]["unjoined_seats"]["reason"]')" == "gap|marvel is not on PATH" ]] \
  && okay "unjoined_seats_missing_marvel_is_gap: no marvel is a gap" || miss "unjoined_seats_missing_marvel_is_gap: with no marvel on PATH the step should be a gap"

# no dbi, then no roster-gap, beside the tick
for case_ in "dbi|stalled_ideas" "roster-gap|unjoined_seats"; do
  tool="${case_%%|*}"; name="${case_#*|}"; d="$(fresh_state "no_$tool")"; mkdir -p "$d/beside"
  for f in "$here"/*; do case "$(basename "$f")" in director-tick|"$tool") ;; *) ln -s "$f" "$d/beside/" ;; esac; done
  cp "$TICK" "$d/beside/director-tick"; saved="$TICK"; TICK="$d/beside/director-tick"; tick "$d"; TICK="$saved"; s="$(status "$d")"
  [[ "$(pyq "$s" "d['steps']['$name']['status'] + '|' + d['steps']['$name']['reason']")" == "gap|$tool is not installed beside director-tick" ]] \
    && okay "missing_tool_is_gap: no $tool makes $name a gap" || miss "missing_tool_is_gap: with no $tool beside the tick, $name should be a gap"
done

# --- open_intakes: asks with no close event a day after their last relay (aae-orc-dppgo) ----------------------
# NOW is 2026-11-18T12:00Z and intakes_since is 2026-11-10. I-1 relayed twice, last 25h old: listed. I-2 last relay
# 23h old: not. I-3 closed: not. I-4 received before the cutoff: triage file only. I-5 never relayed, received
# days ago: listed, due a day after receipt.
intakes() { # <case dir> [profile loop line]
  local d="$1"
  printf 'schema_version = 1\n[loop]\n%s\n' "${2-intakes_since = \"2026-11-10T00:00:00Z\"}" >"$d/profile.toml"
  printf '{"ask_id":"I-%s","received_at":"%s","text":"ask","source":"operator"}\n' \
    4 2026-11-01T08:00:00Z 1 2026-11-12T08:00:00Z 2 2026-11-12T09:00:00Z 3 2026-11-12T10:00:00Z 5 2026-11-13T07:00:00Z >"$d/state/asks.jsonl"
  printf '{"event":"close","ask_id":"I-3","closed_at":"2026-11-13T00:00:00Z","as":"answered"}\n' >>"$d/state/asks.jsonl"
  printf '## R-%s (%s) -> someone\n**Intake:** %s\n**Text, verbatim:**\nx\n\n' \
    1 2026-11-12T08:30:00Z I-1 2 2026-11-17T11:00:00Z I-1 3 2026-11-17T13:00:00Z I-2 4 2026-11-17T01:00:00Z I-3 >"$d/relay.md"
}
itick() { local d="$1"; shift; tick "$d" DIRECTOR_PROFILE="$d/profile.toml" RELAY_LOG="$d/relay.md" PYTHONDONTWRITEBYTECODE=1 "$@"; }

d="$(fresh_state oi_basic)"; intakes "$d"
before="$(cat "$d/state/asks.jsonl" "$d/relay.md" | shasum -a 256)"; itick "$d"; s="$(status "$d")"
[[ "$(pyq "$s" '[(r["intake"], r["due_at"], r["last_relay"]) for r in d["overdue"]["intakes"]]')" \
  == "[('I-1', '2026-11-18T11:00:00Z', 'R-2'), ('I-5', '2026-11-14T07:00:00Z', 'none')]" ]] \
  && okay "open_intakes_after_last_relay: the intakes a day past their last relay or receipt are listed" \
  || miss "open_intakes_after_last_relay: overdue.intakes should list I-1 (due from R-2) and I-5 (due from receipt) alone"
[[ "$(pyq "$s" 'd["steps"]["open_intakes"]["status"]')" == ok ]] \
  && okay "open_intakes_after_last_relay: the step is ok" || miss "open_intakes_after_last_relay: the step should be ok"
[[ "$(pyq "$d/state/intakes-triage.json" '[r["intake"] for r in d["intakes"]]')" == "['I-4']" ]] \
  && okay "open_intakes_triage: the intake before the cutoff is in the triage file" || miss "open_intakes_triage: intakes-triage.json should hold I-4 alone"
[[ "$(cat "$d/state/asks.jsonl" "$d/relay.md" | shasum -a 256)" == "$before" && -f "$d/state/intakes-triage.json" ]] \
  && okay "open_intakes_reads_only: asks.jsonl and the relay log are unchanged" || miss "open_intakes_reads_only: the step should write the triage file and leave asks.jsonl and the relay log alone"
printf '{"intakes_since":"2026-11-10T00:00:00Z","intakes":[{"intake":"I-4"}],"kept":"SENTINEL"}\n' >"$d/state/intakes-triage.json"; seeded="$(shasum -a 256 <"$d/state/intakes-triage.json")"; itick "$d"
[[ "$(shasum -a 256 <"$d/state/intakes-triage.json")" == "$seeded" && "$(pyq "$(status "$d")" 'd["steps"]["open_intakes"]["status"]')" == ok ]] \
  && okay "open_intakes_triage: the triage file is written once" || miss "open_intakes_triage: a second pass should leave an existing triage file alone"

ost() { pyq "$(status "$1")" 'd["steps"]["open_intakes"]["status"] + "|" + d["steps"]["open_intakes"].get("reason", "")'; }
due_ids() { pyq "$(status "$1")" '[r["intake"] for r in d["overdue"]["intakes"]]'; }

d="$(fresh_state oi_cardrow)"; intakes "$d"
printf '{"intake":{"c1":"I-5"}}\n' >"$d/state/desk-snapshot.json"
env -i HOME="$d/home" TMPDIR="$d/tmp" PATH="$pydir:/usr/bin:/bin" DIRECTOR_STATE="$d/state" PYTHONDONTWRITEBYTECODE=1 "$here/dws" open row-a --title t --link intake:I-1 >/dev/null
itick "$d"
[[ "$(due_ids "$d")" == "['I-1', 'I-5']" && -s "$d/state/workstreams.jsonl" ]] \
  && okay "open_intakes_card_or_row_does_not_excuse: an ask with a row or a card is still listed" || miss "open_intakes_card_or_row_does_not_excuse: I-1 has a row and I-5 a card; both should be listed"

d="$(fresh_state oi_noasks)"; intakes "$d"; : >"$d/state/asks.jsonl.moved"; mv "$d/state/asks.jsonl" "$d/state/asks.jsonl.moved"; itick "$d"
[[ "$(ost "$d")" == gap\|*asks.jsonl* && "$(pyq "$(status "$d")" '"intakes" in d.get("overdue", {})')" == False && ! -e "$d/state/intakes-triage.json" ]] \
  && okay "open_intakes_missing_asks_is_gap: no asks.jsonl is not zero open asks" || miss "open_intakes_missing_asks_is_gap: a missing asks.jsonl should be a gap with no list and no triage file"

d="$(fresh_state oi_torn)"; intakes "$d"; printf '{"ask_id":"I-9","received_at":\n' >>"$d/state/asks.jsonl"; itick "$d"
[[ "$(ost "$d")" == gap\|*unreadable* && "$(due_ids "$d")" == "['I-1', 'I-5']" && ! -e "$d/state/intakes-triage.json" ]] \
  && okay "open_intakes_damaged_line_is_gap: a skipped line is a gap that keeps the rows" || miss "open_intakes_damaged_line_is_gap: a damaged asks.jsonl line should be a gap with the rows kept and no triage file"

d="$(fresh_state oi_moved)"; intakes "$d"; itick "$d"
printf 'schema_version = 1\n[loop]\nintakes_since = "2026-11-12T08:30:00Z"\n' >"$d/profile.toml"; itick "$d"
[[ "$(ost "$d")" == gap\|*I-1* ]] \
  && okay "open_intakes_since_moved_later_is_gap: an ask that left both lists is named" || miss "open_intakes_since_moved_later_is_gap: I-1 is now before intakes_since and not in the triage file; the step should name it"

d="$(fresh_state oi_badtriage)"; intakes "$d"; printf 'not json\n' >"$d/state/intakes-triage.json"; itick "$d"
[[ "$(ost "$d")" == gap\|*intakes-triage.json* && "$(due_ids "$d")" == "['I-1', 'I-5']" ]] \
  && okay "open_intakes_unreadable_triage_is_gap" || miss "open_intakes_unreadable_triage_is_gap: a triage file that cannot be read should be a gap with the rows kept"

d="$(fresh_state oi_badtime)"; intakes "$d"; printf '{"ask_id":"I-7","received_at":"yesterday","text":"x","source":"operator"}\n' >>"$d/state/asks.jsonl"; itick "$d"
[[ "$(ost "$d")" == gap\|*I-7* && "$(due_ids "$d")" == "['I-1', 'I-5']" ]] \
  && okay "open_intakes_bad_received_at_is_gap" || miss "open_intakes_bad_received_at_is_gap: an unreadable received_at should be a gap naming the ask"

# the triage file cannot be written: a copy of the tick that names a file in a directory that is not there
d="$(fresh_state oi_nowrite)"; intakes "$d"; mkdir -p "$d/beside"
for f in "$here"/*; do [[ "$(basename "$f")" == director-tick ]] || ln -s "$f" "$d/beside/"; done
"$PY" -I -c 'import sys; s=open(sys.argv[1]).read(); a="TRIAGE_NAME = \"intakes-triage.json\""; assert a in s; open(sys.argv[2],"w").write(s.replace(a,"TRIAGE_NAME = \"absent/intakes-triage.json\""))' "$TICK" "$d/beside/director-tick"
chmod +x "$d/beside/director-tick"; saved="$TICK"; TICK="$d/beside/director-tick"; itick "$d"; TICK="$saved"
[[ "$(ost "$d")" == gap\|*"not written"* && "$(due_ids "$d")" == "['I-1', 'I-5']" ]] \
  && okay "open_intakes_unwritable_triage_is_gap" || miss "open_intakes_unwritable_triage_is_gap: a failed triage write should be a gap with the rows kept"

# no dws beside the tick: a copy of the tick among every other tool
d="$(fresh_state oi_nodws)"; intakes "$d"; mkdir -p "$d/beside"
for f in "$here"/*; do case "$(basename "$f")" in director-tick|dws) ;; *) ln -s "$f" "$d/beside/" ;; esac; done
cp "$TICK" "$d/beside/director-tick"; saved="$TICK"; TICK="$d/beside/director-tick"; itick "$d"; TICK="$saved"; s="$(status "$d")"
[[ "$(ost "$d")" == gap\|*"dws is not installed"* \
  && "$(pyq "$s" 'd["steps"]["desk_refresh"]["status"] + "|" + d["steps"]["waiting_write"]["status"]')" == "gap|gap" ]] \
  && okay "missing_dws_is_gap: the steps that need it are gaps" || miss "missing_dws_is_gap: with no dws beside the tick, open_intakes, desk_refresh and waiting_write should be gaps"

d="$(fresh_state oi_nokey)"; intakes "$d" 'tick_interval = 30'; itick "$d"; s="$(status "$d")"
[[ "$(pyq "$s" 'd["steps"]["open_intakes"]["status"]')" == skipped && "$(pyq "$s" '"intakes_since" in d["steps"]["open_intakes"]["reason"]')" == True \
  && ! -e "$d/state/intakes-triage.json" ]] \
  && okay "open_intakes_skips_without_since: no intakes_since is a skipped step that says why" || miss "open_intakes_skips_without_since: with no intakes_since the step should be skipped, naming the key"

d="$(fresh_state oi_badsince)"; intakes "$d" 'intakes_since = "last tuesday"'; itick "$d"; s="$(status "$d")"
[[ "$(pyq "$s" 'd["steps"]["profile"]["status"] + "|" + d["steps"]["open_intakes"]["status"]')" == "gap|skipped" ]] \
  && okay "open_intakes_bad_since_is_profile_gap" || miss "open_intakes_bad_since_is_profile_gap: a value that is not a UTC time should be a profile gap and skip the step"

d="$(fresh_state oi_norelay)"; intakes "$d"; itick "$d" RELAY_LOG="$d/absent.md"; s="$(status "$d")"
[[ "$(pyq "$s" 'd["steps"]["open_intakes"]["status"] + "|" + str("intakes" in d.get("overdue", {}))')" == "gap|False" \
  && ! -e "$d/state/intakes-triage.json" ]] \
  && okay "open_intakes_no_relay_log_is_gap: an unread relay log lists nothing" || miss "open_intakes_no_relay_log_is_gap: an unreadable relay log should be a gap with no list and no triage file"

# --- unjoined_seats: seats marvel runs that never reached the roster (aae-orc-q031q) --------------------------
# NOW is 2026-11-18T12:00Z and roster_since is 2026-11-15. alpha-1 is on the roster. held-old sits at the startup
# prompt, created before the cut: listed. lost-old (before the cut) and lost-new (after) have no row and an idle
# pane: only lost-new is listed. nomcp-new goes to unjoined_seats_no_mcp. quoted-new shows the prompt text in a
# transcript above an idle composer: a plain missed join.
mbin="$work/marvelbin"; mkdir -p "$mbin" "$work/panes"
cat >"$mbin/marvel" <<'EOF'
#!/bin/sh
printf 'marvel %s\n' "$*" >>"$CALLS_LOG"
case "$*" in
  *--all-clusters*) echo "marvel: --all-clusters is refused inside a session" >&2; exit 1 ;;
  "get sessions -o json") [ "${FAKE_MARVEL:-ok}" = fail ] && { echo "marvel: daemon not reachable" >&2; exit 1; }; cat "$MARVEL_FIXTURE" ;;
  capture\ *) f="$FAKE_PANES/${2##*/}"; [ -f "$f" ] || { echo "marvel: no pane" >&2; exit 1; }; cat "$f" ;;
  *) exit 1 ;;
esac
EOF
chmod +x "$mbin/marvel"
"$PY" -I -c '
import json,sys
def s(name,created): return {"Name":name,"Workspace":"w","Team":"t","State":"running","CreatedAt":created,"Runtime":{"Name":"claude","Command":"claude"}}
json.dump([s("alpha-1","2026-11-18T01:00:00Z"),s("held-old","2026-11-10T12:00:00Z"),s("lost-old","2026-11-10T12:00:00Z"),
 s("lost-new","2026-11-18T09:00:00Z"),s("nomcp-new","2026-11-18T09:00:00Z"),s("quoted-new","2026-11-18T09:00:00Z")],open(sys.argv[1],"w"))' "$work/marvel-sessions.json"
prompt='  Channels: server:director

  > 1. I am using this for local development
    2. Exit

  enter to confirm · esc to cancel'
printf '  WARNING: Loading development channels\n\n%s\n\n' "$prompt" >"$work/panes/held-old"
printf 'an idle prompt\n> \n' >"$work/panes/lost-old"; cp "$work/panes/lost-old" "$work/panes/lost-new"
printf 'Error: no MCP server configured with that name\n> \n' >"$work/panes/nomcp-new"
printf '%s\n\nthat was the screen\n> \n' "$prompt" >"$work/panes/quoted-new"
useat() { # <case dir> [profile loop line] [VAR=value...]
  local d="$1"; printf 'schema_version = 1\n[loop]\n%s\n' "${2-roster_since = \"2026-11-15T00:00:00Z\"}" >"$d/profile.toml"; shift; [[ $# -gt 0 ]] && shift
  tick "$d" PATH="$mbin:$bin:$pydir:/usr/bin:/bin" DIRECTOR_PROFILE="$d/profile.toml" MARVEL_FIXTURE="$work/marvel-sessions.json" FAKE_PANES="$work/panes" PYTHONDONTWRITEBYTECODE=1 "$@"
}
seats() { pyq "$(status "$1")" '[(r["seat"], r["class"]) for r in d["overdue"]["unjoined_seats"]]'; }

d="$(fresh_state us_basic)"; : >"$calls"; useat "$d"; s="$(status "$d")"
[[ "$(pyq "$s" '[(r["seat"], r["team"], r["class"], r["age_minutes"]) for r in d["overdue"]["unjoined_seats"] if r["seat"] == "held-old"]')" \
  == "[('held-old', 't', 'at the startup prompt', 11520)]" ]] \
  && okay "unjoined_seats_prompt_any_age: a seat at the prompt created before the cutoff is listed" || miss "unjoined_seats_prompt_any_age: held-old should be listed as at the startup prompt"
[[ "$(seats "$d")" == "[('held-old', 'at the startup prompt'), ('lost-new', 'no roster row'), ('quoted-new', 'no roster row')]" ]] \
  && okay "unjoined_seats_after_cutoff_only: of the rowless seats only those created after the cutoff are listed" \
  || miss "unjoined_seats_after_cutoff_only: overdue.unjoined_seats should be held-old, lost-new and quoted-new (a quoted prompt is not the prompt)"
[[ "$(pyq "$s" '[r["seat"] for r in d["unjoined_seats_no_mcp"]]')" == "['nomcp-new']" ]] \
  && okay "unjoined_seats_no_mcp_is_not_overdue: the no-MCP seat is in the status and not in overdue" || miss "unjoined_seats_no_mcp_is_not_overdue: nomcp-new should be under unjoined_seats_no_mcp only"
{ grep -q '^marvel get sessions -o json$' "$calls" && ! grep -q 'all-clusters' "$calls" && [[ "$(pyq "$s" 'd["steps"]["unjoined_seats"]["status"]')" == ok ]] \
  && ! grep -E '^marvel ' "$calls" | grep -Evq '^marvel (get sessions -o json|capture [^ ]+)$'; } \
  && okay "unjoined_seats_never_all_clusters: rows come from the local list, and marvel is only read" || miss "unjoined_seats_never_all_clusters: the step should list the local cluster only and call get sessions and capture alone"

d="$(fresh_state us_nosince)"; useat "$d" 'tick_interval = 30'; s="$(status "$d")"
[[ "$(seats "$d")" == "[('held-old', 'at the startup prompt')]" && "$(pyq "$s" '"roster_since" in d["steps"]["unjoined_seats"].get("reason", "")')" == True ]] \
  && okay "unjoined_seats_without_since: only the startup-prompt rows are kept, and the step says so" || miss "unjoined_seats_without_since: with no roster_since only held-old should be kept and the step should name the key"

[[ "$(pyq "$s" '"4 other seat(s) not listed" in d["steps"]["unjoined_seats"].get("reason", "")')" == True ]] \
  && okay "unjoined_seats_without_since_counts_dropped: the note says how many seats were left out" || miss "unjoined_seats_without_since_counts_dropped: with no roster_since the note should count the 4 seats left out"

d="$(fresh_state us_gap)"; useat "$d" 'tick_interval = 30' FAKE_MARVEL=fail; s="$(status "$d")"
[[ "$(pyq "$s" 'd["steps"]["unjoined_seats"]["status"] + "|" + str("unjoined_seats" in d.get("overdue", {}))')" == "gap|False" \
  && "$(pyq "$s" '"daemon not reachable" in d["steps"]["unjoined_seats"]["reason"]')" == True ]] \
  && okay "unjoined_seats_gap_is_not_zero: a failing marvel is a gap and no list" || miss "unjoined_seats_gap_is_not_zero: a failing marvel should be a gap with its error line and no list"
d="$(fresh_state us_gap2)"; useat "$d" 'tick_interval = 30' FAKE_ROSTER=fail; s="$(status "$d")"
[[ "$(pyq "$s" 'd["steps"]["unjoined_seats"]["status"] + "|" + str("unjoined_seats" in d.get("overdue", {}))')" == "gap|False" ]] \
  && okay "unjoined_seats_gap_is_not_zero: an unreadable roster is a gap, not every seat missing" || miss "unjoined_seats_gap_is_not_zero: a failing roster should be a gap with no list"

# --- reviewed_unmerged: review findings ------------------------------------------------------------------------
#   11 changes requested, then a COMMENT by the same reviewer   12 two reviewers, one asks for changes
#   13 the only review is dismissed                            14 the only review is pending
#   15 changes requested, then approved by the same reviewer: listed
ghd2="$work/ghfix2"; mkdir -p "$ghd2"
"$PY" -I -c '
import json,sys
out=sys.argv[1]
def rv(who,state="COMMENTED",at="2026-11-17T11:00:00Z"):
    return {"author":{"login":who},"state":state,"submittedAt":at,"commit":{"oid":"head"}}
early="2026-11-16T11:00:00Z"
prs={11:[rv("bot","CHANGES_REQUESTED",early),rv("bot")],
     12:[rv("bot"),rv("other","CHANGES_REQUESTED",early)],
     13:[rv("bot","DISMISSED")],
     14:[rv("bot","PENDING",None)],
     15:[rv("bot","CHANGES_REQUESTED",early),rv("bot","APPROVED")]}
json.dump([{"number":n,"repository":{"nameWithOwner":"acme/app"}} for n in prs],open(out+"/search.json","w"))
for n,v in prs.items():
    json.dump({"state":"OPEN","isDraft":False,"author":{"login":"op"},"headRefOid":"head","reviews":v},open(out+"/view-%d.json"%n,"w"))
' "$ghd2"
rstep() { pyq "$(status "$1")" 'd["steps"]["reviewed_unmerged"]["status"]'; }
nolist() { [[ "$(pyq "$(status "$1")" '"reviewed_unmerged" in d.get("overdue", {})')" == False ]]; }
d="$(fresh_state ru_states)"; watch "$d"; tick "$d" DIRECTOR_PROFILE="$d/profile.toml" FAKE_GH_DIR="$ghd2"
[[ "$(pyq "$(status "$d")" '"acme/app#11" in [r["pr"] for r in d["overdue"]["reviewed_unmerged"]]')" == False ]] \
  && okay "reviewed_unmerged_comment_keeps_change_request: a later COMMENT does not clear a change request" || miss "reviewed_unmerged_comment_keeps_change_request: acme/app#11 still has a change request and should not be listed"
[[ "$(listed "$d")" == "['acme/app#15']" ]] \
  && okay "reviewed_unmerged_review_states: only an approval clears a change request; dismissed, pending and a second blocker are not waiting" || miss "reviewed_unmerged_review_states: only acme/app#15 should be listed"

# valid JSON of the wrong shape is a gap, and the tick still writes its status
shape() { # <name> <search.json> [view-1.json]
  local g="$work/shape-$1" d; mkdir -p "$g"; printf '%s' "$2" >"$g/search.json"; printf '%s' "${3:-}" >"$g/view-1.json"
  d="$(fresh_state "ru_shape_$1")"; watch "$d"; tick "$d" DIRECTOR_PROFILE="$d/profile.toml" FAKE_GH_DIR="$g"
  [[ "$(cat "$d/rc" 2>/dev/null || echo none)" == 0 && "$(rstep "$d")" == gap && "$(pyq "$(status "$d")" 'len(d["steps"]["reviewed_unmerged"]["reason"])>0')" == True ]] && nolist "$d" \
    && okay "reviewed_unmerged_wrong_shape_is_gap: $1" || miss "reviewed_unmerged_wrong_shape_is_gap: $1 should be a gap with a reason, no list, and a written status"
}
hit='[{"number":1,"repository":{"nameWithOwner":"acme/app"}}]'
pr() { printf '{"state":"OPEN","isDraft":false,"author":{"login":"op"},"headRefOid":"head","reviews":%s}' "$1"; }
shape search_object '{"items":[]}'
shape search_null 'null'
shape search_hit '[{"number":1}]'
shape view_list "$hit" '[]'
shape view_reviews "$hit" "$(pr '"x"')"
shape review_no_time "$hit" "$(pr '[{"author":{"login":"bot"},"state":"COMMENTED","commit":{"oid":"head"}}]')"

d="$(fresh_state ru_rate)"; watch "$d"; : >"$calls"; tick "$d" DIRECTOR_PROFILE="$d/profile.toml" FAKE_GH=rate
[[ "$(rstep "$d")" == gap && "$(grep -c '^gh search prs' "$calls")" == 1 ]] \
  && okay "reviewed_unmerged_stops_on_rate_limit: one failed call ends the step" || miss "reviewed_unmerged_stops_on_rate_limit: a rate limit should end the step after one gh search"

gp="$work/ghpartial"; mkdir -p "$gp"; cp "$ghd/view-1.json" "$gp/view-1.json"
printf '[{"number":1,"repository":{"nameWithOwner":"acme/app"}},{"number":99,"repository":{"nameWithOwner":"acme/app"}}]' >"$gp/search.json"
d="$(fresh_state ru_partial)"; watch "$d"; tick "$d" DIRECTOR_PROFILE="$d/profile.toml" FAKE_GH_DIR="$gp"
[[ "$(rstep "$d")" == gap && "$(listed "$d")" == "['acme/app#1']" ]] \
  && okay "reviewed_unmerged_partial_keeps_rows: a failed read keeps the rows found" || miss "reviewed_unmerged_partial_keeps_rows: a gap should still carry acme/app#1"

gf="$work/ghfull"; mkdir -p "$gf"; cp "$ghd/view-1.json" "$gf/view-1.json"
"$PY" -I -c 'import json,sys; json.dump([{"number":1,"repository":{"nameWithOwner":"acme/app"}}]*200,open(sys.argv[1],"w"))' "$gf/search.json"
d="$(fresh_state ru_full)"; watch "$d"; tick "$d" DIRECTOR_PROFILE="$d/profile.toml" FAKE_GH_DIR="$gf"
[[ "$(rstep "$d")" == gap && "$(listed "$d")" == "['acme/app#1']" ]] \
  && okay "reviewed_unmerged_full_search_is_gap: 200 results is a gap that keeps its rows" || miss "reviewed_unmerged_full_search_is_gap: 200 search results should be a gap with the rows kept"

# --- unjoined_seats: review findings ---------------------------------------------------------------------------
# blind-old has no pane to capture and was created before roster_since, so it cannot be judged: the step is a gap.
"$PY" -I -c '
import json,sys
def s(name,created): return {"Name":name,"Workspace":"w","Team":"t","State":"running","CreatedAt":created,"Runtime":{"Name":"claude","Command":"claude"}}
old="2026-11-10T12:00:00Z"
json.dump([s("alpha-1","2026-11-18T01:00:00Z"),s("held-old",old),s("blind-old",old)],open(sys.argv[1],"w"))' "$work/marvel-blind.json"
ust() { pyq "$(status "$1")" 'd["steps"]["unjoined_seats"]["status"] + "|" + d["steps"]["unjoined_seats"].get("reason", "")'; }

d="$(fresh_state us_blind)"; useat "$d" 'roster_since = "2026-11-15T00:00:00Z"' MARVEL_FIXTURE="$work/marvel-blind.json"
[[ "$(ust "$d")" == gap\|*"1 seat(s) with an unreadable pane"* && "$(seats "$d")" == "[('held-old', 'at the startup prompt')]" ]] \
  && okay "unjoined_seats_unreadable_pane_is_gap: an old seat that cannot be read is counted in a gap" || miss "unjoined_seats_unreadable_pane_is_gap: with roster_since set, a dropped unreadable seat should make a gap that keeps held-old"
d="$(fresh_state us_blind2)"; useat "$d" 'tick_interval = 30' MARVEL_FIXTURE="$work/marvel-blind.json"
[[ "$(ust "$d")" == gap\|*"1 seat(s) with an unreadable pane"* ]] \
  && okay "unjoined_seats_unreadable_pane_is_gap: and with no roster_since" || miss "unjoined_seats_unreadable_pane_is_gap: with no roster_since the step should also be a gap"

# the pane reader missing beside the tick: every pane is unread
d="$(fresh_state us_noreader)"; mkdir -p "$d/beside"
for f in "$here"/*; do case "$(basename "$f")" in director-tick|roster-gap-pane) ;; *) ln -s "$f" "$d/beside/" ;; esac; done
cp "$TICK" "$d/beside/director-tick"; saved="$TICK"; TICK="$d/beside/director-tick"; useat "$d"; TICK="$saved"
[[ "$(ust "$d")" == gap\|*"unreadable pane"* ]] \
  && okay "unjoined_seats_missing_reader_is_gap" || miss "unjoined_seats_missing_reader_is_gap: with no pane reader the dropped seats should make a gap"

d="$(fresh_state us_cut)"; : >"$calls"; useat "$d"
[[ "$(ust "$d")" == ok\|*"1 seat(s) created before roster_since not listed"* ]] \
  && okay "unjoined_seats_cutoff_is_counted: a readable seat dropped by the cutoff is counted in the reason" || miss "unjoined_seats_cutoff_is_counted: the reason should count lost-old"
grep -qx 'marvel capture w/held-old' "$calls" \
  && okay "unjoined_seats_capture_uses_session_key" || miss "unjoined_seats_capture_uses_session_key: capture should be called with workspace/name"

# roster-gap's own output, from a fake beside the tick: a GAP line, and a seat line the tick cannot parse
fakegap() { # <case> <lines>
  local d; d="$(fresh_state "$1")"; mkdir -p "$d/beside"
  for f in "$here"/*; do case "$(basename "$f")" in director-tick|roster-gap) ;; *) ln -s "$f" "$d/beside/" ;; esac; done
  cp "$TICK" "$d/beside/director-tick"; printf '#!/bin/sh\ncat <<'"'"'OUT'"'"'\n%s\nOUT\n' "$2" >"$d/beside/roster-gap"; chmod +x "$d/beside/roster-gap"
  local saved="$TICK"; TICK="$d/beside/director-tick"; useat "$d"; TICK="$saved"; printf '%s' "$d"
}
d="$(fakegap us_gapline 'roster-gap: GAP cluster gamma (no_answer_in_time)
roster-gap: checked 0 claude seat(s) past 10 min, 0 without a roster row, 1 cluster gap(s)')"
[[ "$(ust "$d")" == gap\|*"GAP cluster gamma"* ]] \
  && okay "unjoined_seats_gap_line_is_gap" || miss "unjoined_seats_gap_line_is_gap: a roster-gap GAP line should be a gap"
d="$(fakegap us_unparsed 'roster-gap: c/held-old team t running 200 min, at the startup prompt
roster-gap: a line in a new shape
roster-gap: checked 2 claude seat(s) past 10 min, 2 without a roster row, 0 cluster gap(s)')"
[[ "$(ust "$d")" == gap\|*"1 of 2"* && "$(seats "$d")" == "[('held-old', 'at the startup prompt')]" ]] \
  && okay "unjoined_seats_unparsed_line_is_gap: a seat line that cannot be read is not dropped in silence" || miss "unjoined_seats_unparsed_line_is_gap: 1 parsed of 2 without a row should be a gap that keeps the row read"

# --- open_intakes: a relay log read only in part, and a triage file from an incomplete pass ---------------------------
relayadd() { printf '## R-9 (%s) -> someone\n%s**Text, verbatim:**\nx\n\n' "$2" "$3" >>"$1/relay.md"; }
nointakes() { [[ "$(pyq "$(status "$1")" '"intakes" in d.get("overdue", {})')" == False && ! -e "$1/state/intakes-triage.json" ]]; }
for c in "heading:yesterday" "stamp:2026-99-99T00:00:00Z"; do
  d="$(fresh_state "oi_partial_${c%%:*}")"; intakes "$d"; relayadd "$d" "${c#*:}" $'**Intake:** I-5\n'; itick "$d"
  [[ "$(ost "$d")" == gap\|*"R-9"* ]] && nointakes "$d" \
    && okay "open_intakes_partial_relay_is_gap: ${c%%:*}" || miss "open_intakes_partial_relay_is_gap: ${c%%:*}: a relay entry with an intake that cannot be read should be a gap naming it, with no list and no triage file"
done
d="$(fresh_state oi_legacy)"; intakes "$d"; relayadd "$d" yesterday ''; itick "$d"
[[ "$(ost "$d")" == "ok|" && "$(due_ids "$d")" == "['I-1', 'I-5']" ]] \
  && okay "open_intakes_old_heading_without_intake_is_ok" || miss "open_intakes_old_heading_without_intake_is_ok: an unreadable heading that carries no intake should not stop the step"

d="$(fresh_state oi_recover)"; intakes "$d"; cp "$d/state/asks.jsonl" "$d/good.jsonl"
printf '{"ask_id":"I-6","received_at":"yesterday","text":"x","source":"operator"}\n' >>"$d/state/asks.jsonl"; itick "$d"
first="$(ost "$d")"; [[ -e "$d/state/intakes-triage.json" ]] && wrote=yes || wrote=no
cp "$d/good.jsonl" "$d/state/asks.jsonl"; printf '{"ask_id":"I-6","received_at":"2026-11-02T08:00:00Z","text":"x","source":"operator"}\n' >>"$d/state/asks.jsonl"; itick "$d"
[[ "$first" == gap\|* && $wrote == no && "$(ost "$d")" == "ok|" && "$(pyq "$d/state/intakes-triage.json" '[r["intake"] for r in d["intakes"]]')" == "['I-4', 'I-6']" ]] \
  && okay "open_intakes_triage_waits_for_a_complete_pass" || miss "open_intakes_triage_waits_for_a_complete_pass: an incomplete pass should write no triage file, and the next complete one should hold I-4 and I-6 (wrote=$wrote)"

# --- reviewed_unmerged: a change request made before a push still stands -----------------------------------------
#   16 changes requested at an older head, then a COMMENT at the head    17 the same, then approved at the head
ghd3="$work/ghfix3"; mkdir -p "$ghd3"
"$PY" -I -c '
import json,sys
out=sys.argv[1]
def rv(state,at,oid): return {"author":{"login":"bot"},"state":state,"submittedAt":at,"commit":{"oid":oid}}
cr=rv("CHANGES_REQUESTED","2026-11-16T11:00:00Z","old")
prs={16:[cr,rv("COMMENTED","2026-11-17T11:00:00Z","head")],17:[cr,rv("APPROVED","2026-11-17T11:00:00Z","head")]}
json.dump([{"number":n,"repository":{"nameWithOwner":"acme/app"}} for n in prs],open(out+"/search.json","w"))
for n,v in prs.items():
    json.dump({"state":"OPEN","isDraft":False,"author":{"login":"op"},"headRefOid":"head","reviews":v},open(out+"/view-%d.json"%n,"w"))
' "$ghd3"
d="$(fresh_state ru_oldhead)"; watch "$d"; tick "$d" DIRECTOR_PROFILE="$d/profile.toml" FAKE_GH_DIR="$ghd3"
[[ "$(listed "$d")" == "['acme/app#17']" ]] \
  && okay "reviewed_unmerged_old_head_change_request_stands: a push does not clear a change request, an approval does" || miss "reviewed_unmerged_old_head_change_request_stands: only acme/app#17 should be listed"

# --- open_intakes: an empty asks.jsonl is not zero open asks ----------------------------------------------------
d="$(fresh_state oi_empty)"; intakes "$d"; : >"$d/state/asks.jsonl"; itick "$d"
[[ "$(ost "$d")" == gap\|*asks.jsonl* && "$(pyq "$(status "$d")" '"intakes" in d.get("overdue", {})')" == False && ! -e "$d/state/intakes-triage.json" ]] \
  && okay "open_intakes_empty_asks_is_gap" || miss "open_intakes_empty_asks_is_gap: an empty asks.jsonl should be a gap with no list and no triage file"

# --- open_intakes: a damaged Intake line, and an ask row with an unknown event -----------------------------------
d="$(fresh_state oi_badfield)"; intakes "$d"; relayadd "$d" 2026-11-17T12:00:00Z $'**Intake:** I-5 \n'; itick "$d"
[[ "$(ost "$d")" == gap\|*"R-9"* ]] && nointakes "$d" \
  && okay "open_intakes_damaged_intake_line_is_gap" || miss "open_intakes_damaged_intake_line_is_gap: an Intake line with a trailing space should be a gap naming R-9"
d="$(fresh_state oi_event)"; intakes "$d"; printf '{"event":"reopen","ask_id":"I-8","received_at":"2026-11-12T08:00:00Z","text":"x","source":"operator"}\n' >>"$d/state/asks.jsonl"; itick "$d"
[[ "$(ost "$d")" == gap\|*unreadable* && ! -e "$d/state/intakes-triage.json" ]] \
  && okay "open_intakes_unknown_event_is_gap" || miss "open_intakes_unknown_event_is_gap: a row with an unknown event should be a gap with no triage file"

d="$(fresh_state oi_closekind)"; intakes "$d"; printf '{"event":"close","ask_id":"I-1","closed_at":"2026-11-13T00:00:00Z","as":"whatever"}\n' >>"$d/state/asks.jsonl"; itick "$d"
[[ "$(ost "$d")" == "ok|" && "$(due_ids "$d")" == "['I-1', 'I-5']" ]] \
  && okay "open_intakes_unknown_close_kind_keeps_the_ask" || miss "open_intakes_unknown_close_kind_keeps_the_ask: a close of an unknown kind leaves the ask open and listed; it is not a damaged line"
# done and noted are close kinds dws reads as closed, so such a row is not a damaged one even with a received_at
for k in done noted; do
  d="$(fresh_state oi_legacy_$k)"; intakes "$d"; printf '{"event":"close","ask_id":"I-1","closed_at":"2026-11-13T00:00:00Z","received_at":"2026-11-12T08:00:00Z","as":"%s"}\n' "$k" >>"$d/state/asks.jsonl"; itick "$d"
  [[ "$(ost "$d")" == ok\|* && "$(pyq "$(status "$d")" '[r["intake"] for r in d["overdue"]["intakes"]]')" == "['I-5']" ]] \
    && okay "open_intakes_legacy_close_with_received_at: $k closes the ask and is not a damaged line" || miss "open_intakes_legacy_close_with_received_at: a $k row with a received_at should close I-1 with no gap"
done
d="$(fresh_state oi_askclose)"; intakes "$d"; printf '{"event":"close","ask_id":"I-8","received_at":"2026-11-12T08:00:00Z","text":"x","source":"operator"}\n' >>"$d/state/asks.jsonl"; itick "$d"
[[ "$(ost "$d")" == gap\|*unreadable* ]] \
  && okay "open_intakes_ask_row_with_a_close_event_is_gap" || miss "open_intakes_ask_row_with_a_close_event_is_gap: an ask row that no reader takes should be a gap"

d="$(fresh_state oi_blank)"; intakes "$d"; printf '\n  \n' >"$d/state/asks.jsonl"; itick "$d"
[[ "$(ost "$d")" == gap\|*asks.jsonl* && ! -e "$d/state/intakes-triage.json" ]] \
  && okay "open_intakes_blank_lines_asks_is_gap" || miss "open_intakes_blank_lines_asks_is_gap: a file of blank lines should be a gap, as an empty one is"

d="$(fakegap us_nocount 'roster-gap: c/held-old team t running 200 min, at the startup prompt
roster-gap: a line in a new shape
roster-gap: checked 2 claude seat(s) past 10 min, two without a roster row, 0 cluster gap(s)')"
[[ "$(ust "$d")" == gap\|*"count"* && "$(seats "$d")" == "[('held-old', 'at the startup prompt')]" ]] \
  && okay "unjoined_seats_unreadable_count_is_gap" || miss "unjoined_seats_unreadable_count_is_gap: a checked line with no readable count should be a gap that keeps the row read"

# --- due-flags-from-stamps ------------------------------------------------------------------------------------
due() { pyq "$(status "$1")" "d[\"due\"][\"$2\"]"; }
d="$(fresh_state due0)"; tick "$d"
{ [[ "$(due "$d" drain)" == True && "$(due "$d" desk_read)" == True && "$(due "$d" dashboard)" == True ]]; } \
  && okay "with no stamp, all three are due" || miss "due-flags-from-stamps: no stamps should make all three due"
d="$(fresh_state due1)"
printf '2026-11-18T11:45:00Z\n' >"$d/state/last-drain"
: >"$d/state/desk-reads.jsonl"; TZ=UTC touch -t 202611171300 "$d/state/desk-reads.jsonl"
printf '{"last_run":"2026-11-18T01:00:00Z"}\n' >"$d/state/dash-writer.json"
tick "$d"
{ [[ "$(due "$d" drain)" == False && "$(due "$d" desk_read)" == False && "$(due "$d" dashboard)" == False ]]; } \
  && okay "drain 15m, desk_read 23h and dashboard 11h old are not due" || miss "due-flags-from-stamps: fresh stamps should be not due"
d="$(fresh_state due2)"
printf '2026-11-18T11:15:00Z\n' >"$d/state/last-drain"
: >"$d/state/desk-reads.jsonl"; TZ=UTC touch -t 202611171100 "$d/state/desk-reads.jsonl"
printf '{"last_run":"2026-11-17T23:00:00Z"}\n' >"$d/state/dash-writer.json"
tick "$d"
{ [[ "$(due "$d" drain)" == True && "$(due "$d" desk_read)" == True && "$(due "$d" dashboard)" == True ]]; } \
  && okay "drain 45m (default 30m), desk_read 25h (24h) and dashboard 13h (12h) are due" || miss "due-flags-from-stamps: stale stamps should be due at the 30m, 24h and 12h bounds"

# --- loop values read from [loop] -----------------------------------------------------------------------------
profile() { printf 'schema_version = 1\n[loop]\n%s\n' "$2" >"$1/profile.toml"; }
d="$(fresh_state prof)"
profile "$d" $'tick_interval = 10\ndigest_max_age = 48'
printf '2026-11-18T11:45:00Z\n' >"$d/state/last-drain"
printf '{"last_run":"2026-11-17T23:00:00Z"}\n' >"$d/state/dash-writer.json"
tick "$d" DIRECTOR_PROFILE="$d/profile.toml"
{ [[ "$(due "$d" drain)" == True && "$(due "$d" dashboard)" == False ]]; } \
  && okay "tick_interval = 10 makes a 15m stamp due, digest_max_age = 48 keeps a 13h one fresh" || miss "loop values: tick_interval and digest_max_age are not read from [loop]"

# --- positive-interval-refused --------------------------------------------------------------------------------
for bad in "tick_interval = 0" "tick_interval = -5" "digest_max_age = 0"; do
  d="$(fresh_state "neg")"; profile "$d" "$bad"
  printf '2026-11-18T11:45:00Z\n' >"$d/state/last-drain"
  tick "$d" DIRECTOR_PROFILE="$d/profile.toml"; s="$(status "$d")"
  { [[ "$(pyq "$s" 'd["steps"]["profile"]["status"]')" == gap ]] && [[ "$(pyq "$s" '"loop." in d["steps"]["profile"]["reason"]')" == True ]] \
    && [[ "$(due "$d" drain)" == False ]] && [[ "$(cat "$d/rc" 2>/dev/null || echo none)" == 0 ]]; } \
    && okay "'$bad' is a profile gap naming loop.<key>; the default bound still applies" || miss "positive-interval-refused: '$bad'"
done

# --- never-list ----------------------------------------------------------------------------------------------------
d="$(fresh_state never)"; printf '2026-11-18T11:00:00Z\n' >"$d/state/last-drain"
before="$(cat "$d/state/last-drain")"; : >"$calls"; tick "$d"
absent=1
for f in desk-snapshot.json desk-reads.jsonl dash-writer.json desk; do [[ -e "$d/state/$f" ]] && absent=0; done
{ [[ -f "$(status "$d")" ]] && [[ "$absent" == 1 ]] && [[ "$(cat "$d/state/last-drain")" == "$before" ]] \
  && ! grep -Eq '^(tmux|nats|nats-server|dash-writer) ' "$calls" && ! grep -E '^gh ' "$calls" | grep -Eq '(pr (merge|comment|review|create)|issue|api .*(-X|--method))'; } \
  && okay "no Desk file, no last-drain write, no pane, bus, dashboard or GitHub write" || miss "never-list: the tick wrote the Desk or last-drain, or called a pane, bus, dashboard or a GitHub write"

# --- no temp file left behind ---------------------------------------------------------------------------------------
left="$(find "$d/state" -name '.loop-status*' -o -name 'loop-status.json.*' 2>/dev/null | head -1)"
{ [[ -f "$(status "$d")" ]] && [[ -z "$left" ]]; } && okay "the status is renamed into place; no temp file remains" || miss "temp file: status missing or a temp file remains ($left)"

# --- decided_not_built: the seed file's rows, read into the status (aae-orc I-652, director's call) ----------------
# $DIRECTOR_STATE/desk/decided-not-built.seed.jsonl is director's file. The step reads it and writes nothing to it.
# Absent file: the step is skipped with a reason and the status has no "decided_not_built" key. Readable file:
# step ok and "decided_not_built": {"count": N, "rows": [<row objects in file order>]}. A blank line is ignored.
# A line that is not a JSON object with a non-empty string "card" makes the step a gap whose reason names the
# 1-based line number, one "line <n>: <why>" entry per bad line; the valid lines are still counted and carried, and the tick still exits 0.
# "card" is the only required key. "ruled_at" and "forward" (a bd:, pr: or finding: edge) are optional and carried
# verbatim; a row without them is not a gap (director, 2026-11-25).
seed() { mkdir -p "$1/state/desk"; printf '%s' "$2" >"$1/state/desk/decided-not-built.seed.jsonl"; }
seedpath() { printf '%s/state/desk/decided-not-built.seed.jsonl' "$1"; }
seedfile() { printf '%s/state/desk/decided-not-built.seed.jsonl' "$1"; }
sig() { "$PY" -I -c 'import os,sys,hashlib
p=sys.argv[1]; st=os.stat(p); print(st.st_ino, st.st_size, st.st_mtime_ns, oct(st.st_mode), hashlib.sha256(open(p,"rb").read()).hexdigest())' "$1" 2>/dev/null || echo UNREADABLE; }
dnb() { pyq "$(status "$1")" "$2"; }
FIX2=$'{"card":"ops2-desk-store","ruled_at":"2026-10-10","forward":"pr:ArcavenAE/director#699"}\n{"card":"flow1027-1","note":"timer"}\n'

d="$(fresh_state dnb_absent)"; mkdir -p "$d/state/desk"; tick "$d"; s="$(status "$d")"
{ [[ "$(pyq "$s" 'd["steps"]["decided_not_built"]["status"]')" == skipped && "$(pyq "$s" 'len(d["steps"]["decided_not_built"]["reason"])>0')" == True \
  && "$(pyq "$s" '"decided_not_built" in d')" == False ]]; } \
  && okay "decided_not_built: no seed file is a skipped step with a reason and no top-level key" || miss "decided_not_built: absent seed file should be skipped with a reason and no top-level key"
[[ ! -e "$(seedpath "$d")" ]] && okay "decided_not_built: the tick does not create an absent seed" || miss "decided_not_built: the tick created the seed file"

d="$(fresh_state dnb_two)"; seed "$d" "$FIX2"; tick "$d"; s="$(status "$d")"
[[ "$(pyq "$s" 'd["steps"]["decided_not_built"]')" == "{'status': 'ok'}" ]] \
  && okay "decided_not_built: a 2-row seed is an ok step" || miss "decided_not_built: a 2-row seed should be an ok step"
[[ "$(pyq "$s" 'd["decided_not_built"]["count"]')" == 2 ]] \
  && okay "decided_not_built: count is 2" || miss "decided_not_built: count should be 2"
[[ "$(pyq "$s" '[r["card"] for r in d["decided_not_built"]["rows"]]')" == "['ops2-desk-store', 'flow1027-1']" ]] \
  && okay "decided_not_built: rows keep file order" || miss "decided_not_built: rows should keep file order"
[[ "$(pyq "$s" 'd["decided_not_built"]["rows"][0]["ruled_at"] + d["decided_not_built"]["rows"][0]["forward"] + d["decided_not_built"]["rows"][1]["note"]')" == "2026-10-10pr:ArcavenAE/director#699timer" ]] \
  && okay "decided_not_built: optional ruled_at and forward, and other keys, ride along verbatim" || miss "decided_not_built: other row keys should be carried verbatim"

d="$(fresh_state dnb_blank)"; seed "$d" $'\n{"card":"a"}\n   \n{"card":"b"}\n\n'; tick "$d"; s="$(status "$d")"
{ [[ "$(pyq "$s" 'd["steps"]["decided_not_built"]["status"]')" == ok && "$(pyq "$s" 'd["decided_not_built"]["count"]')" == 2 ]]; } \
  && okay "decided_not_built: blank lines are ignored" || miss "decided_not_built: blank lines should be ignored"

d="$(fresh_state dnb_empty)"; seed "$d" ""; tick "$d"; s="$(status "$d")"
{ [[ "$(pyq "$s" 'd["steps"]["decided_not_built"]["status"]')" == ok && "$(pyq "$s" 'd["decided_not_built"]')" == "{'count': 0, 'rows': []}" ]]; } \
  && okay "decided_not_built: an empty seed is ok with count 0" || miss "decided_not_built: an empty seed should be ok with count 0 and no rows"

# bad lines: line 2 is not JSON, line 3 is JSON without a card, line 4 is an array, line 5 has an empty card
d="$(fresh_state dnb_bad)"
seed "$d" $'{"card":"good1"}\nnot json at all\n{"note":"no card"}\n["card"]\n{"card":""}\n{"card":"good2"}\n'
bsig="$(sig "$(seedfile "$d")")"
tick "$d"; s="$(status "$d")"
[[ "$(sig "$(seedfile "$d")")" == "$bsig" ]] && okay "decided_not_built: a seed with bad lines is not repaired (bytes, inode, mtime kept)" || miss "decided_not_built: the tick rewrote a seed that has bad lines"
{ [[ "$(pyq "$s" 'd["steps"]["decided_not_built"]["status"]')" == gap && "$(cat "$d/rc" 2>/dev/null || echo none)" == 0 ]]; } \
  && okay "decided_not_built: bad lines make a gap and the tick still exits 0" || miss "decided_not_built: bad lines should make a gap with exit 0"
{ [[ "$(pyq "$s" 'all(__import__("re").search(r"\bline %d\b" % n, d["steps"]["decided_not_built"]["reason"]) for n in (2,3,4,5))')" == True \
  && "$(pyq "$s" 'any(__import__("re").search(r"\bline %d\b" % n, d["steps"]["decided_not_built"]["reason"]) for n in (1,6))')" == False ]]; } \
  && okay "decided_not_built: the gap names line 2, 3, 4 and 5 as whole tokens and not the good lines 1 and 6" || miss "decided_not_built: the gap reason should hold the tokens line 2 to line 5 and neither line 1 nor line 6"
[[ "$(pyq "$s" '[d["decided_not_built"]["count"], [r["card"] for r in d["decided_not_built"]["rows"]]]')" == "[2, ['good1', 'good2']]" ]] \
  && okay "decided_not_built: the valid lines are still counted and carried" || miss "decided_not_built: valid lines should still be counted and carried"

# a line that does not decode as UTF-8 is a bad line: a gap naming line 2, and only line 1 is carried
d="$(fresh_state dnb_byte)"; mkdir -p "$d/state/desk"; printf '{"card":"a"}\n{"card":"\377"}\n' >"$d/state/desk/decided-not-built.seed.jsonl"
tick "$d"; s="$(status "$d")"
{ [[ "$(cat "$d/rc" 2>/dev/null || echo none)" == 0 && "$(pyq "$s" 'd["steps"]["decided_not_built"]["status"]')" == gap \
  && "$(pyq "$s" '__import__("re").search(r"\bline 2\b", d["steps"]["decided_not_built"]["reason"]) is not None')" == True \
  && "$(pyq "$s" '[d["decided_not_built"]["count"], [r["card"] for r in d["decided_not_built"]["rows"]]]')" == "[1, ['a']]" ]]; } \
  && okay "decided_not_built: an undecodable line is a gap naming line 2, and only the good row is carried" || miss "decided_not_built: an invalid byte should be a gap naming line 2 with count 1 and rows ['a'] (rc $(cat "$d/rc" 2>/dev/null || echo none))"

# a bad line after a blank line is numbered by its place in the file, blank lines counted
d="$(fresh_state dnb_blankbad)"; seed "$d" $'{"card":"a"}\n\nnot json\n{"card":"b"}\n'
bsig="$(sig "$(seedfile "$d")")"
tick "$d"; s="$(status "$d")"
[[ "$(sig "$(seedfile "$d")")" == "$bsig" ]] && okay "decided_not_built: a seed with a blank and a bad line is not repaired" || miss "decided_not_built: the tick rewrote a seed with a blank and a bad line"
{ [[ "$(pyq "$s" 'd["steps"]["decided_not_built"]["status"]')" == gap \
  && "$(pyq "$s" '__import__("re").search(r"\bline 3\b", d["steps"]["decided_not_built"]["reason"]) is not None and __import__("re").search(r"\bline 2\b", d["steps"]["decided_not_built"]["reason"]) is None')" == True \
  && "$(pyq "$s" 'd["decided_not_built"]["count"]')" == 2 ]]; } \
  && okay "decided_not_built: a bad line after a blank line is numbered by its place in the file (line 3)" || miss "decided_not_built: a bad line after a blank line should be line 3, with line 2 not named and count 2"

# idempotent; and the seed is never written: it is made read-only before the tick, and its inode, size,
# mtime and mode must be what they were after two ticks as well as its bytes
# seed_untouched <dir> <sig before>: the seed has the same signature, the status read it ok with 2 rows, and desk/ holds only it
seed_untouched() {
  [[ "$(sig "$(seedfile "$1")")" == "$2" && "$2" != UNREADABLE ]] \
    && [[ "$(pyq "$(status "$1")" 'd["steps"]["decided_not_built"]["status"]')" == ok && "$(pyq "$(status "$1")" 'd["decided_not_built"]["count"]')" == 2 ]] \
    && [[ "$(find "$1/state/desk" -type f | wc -l | tr -d ' ')" == 1 ]]
}
d="$(fresh_state dnb_idem)"; seed "$d" "$FIX2"; chmod a-w "$(seedfile "$d")"; before="$(sig "$(seedfile "$d")")"
tick "$d"; cp "$(status "$d")" "$d/first.json" 2>/dev/null || : >"$d/first.json"; tick "$d"
{ [[ -s "$d/first.json" ]] && cmp -s "$d/first.json" "$(status "$d")" && grep -q decided_not_built "$d/first.json"; } \
  && okay "decided_not_built: two runs at one clock are byte-identical" || miss "decided_not_built: two runs at one clock differ, or the step is absent"
seed_untouched "$d" "$before" && okay "decided_not_built: a read-only seed keeps its inode, size, mtime, mode and bytes across two ticks, and nothing else lands in desk/" \
  || miss "decided_not_built: the tick changed the seed (inode, size, mtime, mode or bytes), failed to read it, or wrote into desk/"
{ ! grep -Eq '^(tmux|nats|nats-server|dash-writer) ' "$calls" && grep -q decided_not_built "$d/first.json"; } \
  && okay "decided_not_built: the step calls no pane, bus or dashboard" || miss "decided_not_built: a pane, bus or dashboard call was logged, or the step is absent"

# the same check on a WRITABLE seed, which is what a real host has: a write that swallows its own error survives a
# read-only seed, and is caught here by the mtime and inode
d="$(fresh_state dnb_writable)"; seed "$d" "$FIX2"; wsig="$(sig "$(seedfile "$d")")"
tick "$d"; tick "$d"
seed_untouched "$d" "$wsig" && okay "decided_not_built: a writable seed also keeps its inode, size, mtime and bytes across two ticks" \
  || miss "decided_not_built: the tick changed a writable seed, or failed to read it"

# mutants: a copy of the tick with one fault each must be caught by the checks above. Each mutant is made by one
# exact text replacement; if the replacement text is not in the tick, the mutant is a miss, not a pass.
mutant_tick() { # <name> <old> <new>: prints the path of the mutated copy, or nothing
  local out="$work/mutant-$1"; mkdir -p "$out"
  "$PY" -I -c '
import sys
src=open(sys.argv[1]).read()
if src.count(sys.argv[2]) != 1: sys.exit(1)
open(sys.argv[4],"w").write(src.replace(sys.argv[2], sys.argv[3]))' "$TICK" "$2" "$3" "$out/director-tick" && chmod +x "$out/director-tick" && printf '%s' "$out/director-tick"
}
READ_OLD='        with open(path, "rb") as f:
            raw = f.read()'
mutants_caught() { # <name> <old> <new> <check: seed|blank>
  local m saved="$TICK"; m="$(mutant_tick "$1" "$2" "$3")" || m=""
  if [[ -z "$m" ]]; then miss "mutant $1: the text to mutate is not in the tick"; return; fi
  if [[ "$4" == seed || "$4" == seedw ]]; then
    local md; md="$(fresh_state "mut_$1")"; seed "$md" "$FIX2"; [[ "$4" == seed ]] && chmod a-w "$(seedfile "$md")"; local mb; mb="$(sig "$(seedfile "$md")")"
    TICK="$m"; tick "$md"; TICK="$saved"
    if seed_untouched "$md" "$mb"; then miss "mutant $1 survives: the seed checks did not catch it"; else okay "mutant $1 is caught by the seed checks"; fi
  elif [[ "$4" == bad ]]; then
    local md; md="$(fresh_state "mut_$1")"; seed "$md" $'{"card":"a"}\nnot json\n{"card":"b"}\n'; local mb; mb="$(sig "$(seedfile "$md")")"
    TICK="$m"; tick "$md"; TICK="$saved"
    if [[ "$(sig "$(seedfile "$md")")" == "$mb" ]]; then miss "mutant $1 survives: the bad-line seed checks did not catch it"; else okay "mutant $1 is caught by the bad-line seed check"; fi
  elif [[ "$4" == absent ]]; then
    local md; md="$(fresh_state "mut_$1")"; mkdir -p "$md/state/desk"
    TICK="$m"; tick "$md"; TICK="$saved"
    if [[ -e "$(seedpath "$md")" ]]; then okay "mutant $1 is caught by the absent-seed check"; else miss "mutant $1 survives: the absent seed was not created"; fi
  else
    local md; md="$(fresh_state "mut_$1")"; seed "$md" $'{"card":"a"}\n\nnot json\n{"card":"b"}\n'
    TICK="$m"; tick "$md"; TICK="$saved"
    if [[ "$(pyq "$(status "$md")" '__import__("re").search(r"\bline 3\b", d["steps"]["decided_not_built"]["reason"]) is not None')" == True ]]; then miss "mutant $1 survives: the blank-line case did not catch it"; else okay "mutant $1 is caught by the blank-line case"; fi
  fi
}
mutants_caught rewrite "$READ_OLD" "$READ_OLD
        open(path, \"wb\").write(raw)" seed
mutants_caught append "$READ_OLD" "$READ_OLD
        open(path, \"ab\").close()" seed
mutants_caught touch "$READ_OLD" "$READ_OLD
        os.utime(path, (1, 1))" seed
mutants_caught swallowedwrite "$READ_OLD" "$READ_OLD
        try:
            open(path, \"wb\").write(raw)
        except OSError:
            pass" seedw
mutants_caught repair '    if bad:
        steps["decided_not_built"]' '    if bad:
        open(path, "wb").write(b"")
        steps["decided_not_built"]' bad
mutants_caught create '    except FileNotFoundError:
        steps["decided_not_built"]' '    except FileNotFoundError:
        open(path, "w").close()
        steps["decided_not_built"]' absent
mutants_caught blanknumbering 'enumerate(raw.split(b"\n"), 1)' 'enumerate([c for c in raw.split(b"\n") if c.strip()], 1)' blank

# --- a step that prints an invalid byte is still a step -----------------------------------------------------------
# dws and dbi run from beside the tick, so a copy of the tick sits beside fakes that write a byte that is not
# UTF-8 to stdout and stderr, once failing (exit 1) and once succeeding (exit 0). The tick must still exit 0,
# write the status, and show the step as ok, or as a gap with a reason.
for mode in 1 0; do
  d="$(fresh_state "badbyte$mode")"; mkdir -p "$d/beside"; cp "$TICK" "$d/beside/director-tick" 2>/dev/null || :
  for t in dws dbi; do
    printf '#!/bin/sh\nprintf "\\377 bad out\\n"\nprintf "\\377 bad err\\n" >&2\nexit %s\n' "$mode" >"$d/beside/$t"
  done
  chmod +x "$d/beside"/* 2>/dev/null || :
  rc=0; env -i HOME="$d/home" TMPDIR="$d/tmp" PATH="$bin:$pydir:/usr/bin:/bin" LANG=C DIRECTOR_STATE="$d/state" CALLS_LOG="$calls" TICK_NOW="$NOW" \
    "$d/beside/director-tick" >"$d/out" 2>"$d/err" || rc=$?
  s="$(status "$d")"
  { [[ "$rc" == 0 ]] && [[ "$(pyq "$s" 'all(v["status"]=="ok" or (v["status"] in ("gap","skipped") and len(v["reason"])>0) for k,v in d["steps"].items() if k in ("decided_not_built","digest","reviewed_unmerged","open_intakes","unjoined_seats","swap_back")) and all(v["status"]=="ok" or (v["status"]=="gap" and len(v["reason"])>0) for k,v in d["steps"].items() if k not in ("decided_not_built","digest","reviewed_unmerged","open_intakes","unjoined_seats","swap_back"))')" == True ]] \
    && [[ "$(pyq "$s" 'd["steps"]["desk_refresh"]["status"] in ("ok","gap")')" == True ]]; } \
    && okay "invalid output bytes from dws and dbi (exit $mode) leave the tick at exit 0 with a status" \
    || miss "invalid-byte: a step printing a non-UTF-8 byte (exit $mode) failed the tick or left no status (rc $rc: $(head -c 160 "$d/err" 2>/dev/null))"
done

((fail == 0)) && { echo "ok: director-tick verified"; exit 0; }
echo "director-tick: $fail group(s) missed"; exit 1
