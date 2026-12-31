#!/usr/bin/env bash
# Prove that every time director shows the operator is local, with the zone written, while stored and
# bus values stay UTC:
#   - the zone is the operating profile's time_zone; with no setting or no profile, the host's own;
#   - each time is converted by the zone's rules for its own date, on both sides of a clock change;
#   - standing-hook's first line is the local clock, "now HH:MM ZONE", before the drain age;
#   - board-html's "Generated" stamp and dws digest's "generated" and "read" stamps render local;
#   - a zone that is set and not usable, or a profile that cannot be read, shows UTC and says why;
#   - a python3 older than 3.11 reads the setting through a newer one, or shows UTC and says why;
#   - the ledger and the heartbeat keep their UTC stamps;
#   - DIRECTOR_TZ is a test-only override: honored only with DWS_TEST_CLOCK=1;
#   - skills/director/SKILL.md says it under Relaying.
# 2026-11-12T19:44:00Z is 20:44 CET in Europe/Paris; 2026-07-04T19:44:00Z is 21:44 CEST.
#
# Usage: skills/director/scripts/verify-local-times.sh   Exit nonzero on any miss.
set -euo pipefail
export DIRECTOR_HOOK_SESSION=1  # the hook speaks only in the director session (standing-hook guard)

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
H="${STANDING_HOOK_BIN:-$here/standing-hook}"
BOARD_HTML="${BOARD_HTML:-$here/board-html}"
DWS="${DWS:-$here/dws}"
SKILL="$here/../SKILL.md"
pass=0; fail=0
ok()  { echo "PASS $1"; pass=$((pass+1)); }
bad() { echo "FAIL $1${2:+ -- $2}"; fail=$((fail+1)); }

root="$(mktemp -d)"
trap 'rm -rf "$root"' EXIT
export DIRECTOR_PAGE_NAMESPACE_TEST=1 GH=/usr/bin/false PYTHONDONTWRITEBYTECODE=1 DWS_NO_RERENDER=1
export DIRECTOR_STATE="$root/state"; mkdir -p "$DIRECTOR_STATE"
export HOME="$root/home"; mkdir -p "$HOME"
export TZ=Asia/Tokyo   # the host clock's zone, which is not the profile's: the profile must win
unset DIRECTOR_PROFILE DIRECTOR_TZ
profile="$DIRECTOR_STATE/operating-profile.toml"
setzone() { printf '%s\n' 'schema_version = 1' "$@" >"$profile"; }
setzone 'time_zone = "Europe/Paris"'
hookline() { DWS_TEST_CLOCK=1 DWS_NOW="$1" "$H" | sed -n 1p; }

WIN=2026-11-12T19:44:00Z; SUM=2026-07-04T19:44:00Z
WIN_L="2026-11-12 20:44 CET"; SUM_L="2026-07-04 21:44 CEST"

# --- the standing hook ---------------------------------------------------------------------------
for c in "$WIN|now 20:44 CET" "$SUM|now 21:44 CEST"; do
  at="${c%%|*}"; want="${c#*|}"
  first="$(DWS_TEST_CLOCK=1 DWS_NOW="$at" "$H" | sed -n 1p)"
  [[ "$first" == "$want" ]] && ok "standing-hook's first line at $at is '$want'" || bad "standing-hook first line at $at" "$first"
done
second="$(DWS_TEST_CLOCK=1 DWS_NOW="$WIN" "$H" | sed -n 2p)"
[[ "$second" == "drain age:"* ]] && ok "the drain age follows the clock line" || bad "the drain age follows the clock line" "$second"
"$H" beat
grep -Eq '^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9:]{8}Z$' "$DIRECTOR_STATE/last-drain" && ok "the heartbeat file stays UTC" || bad "the heartbeat file stays UTC" "$(cat "$DIRECTOR_STATE/last-drain")"
real="$(env -u DWS_TEST_CLOCK -u DWS_NOW "$H" | sed -n 1p)"
[[ "$real" =~ ^now\ [0-9]{2}:[0-9]{2}\ (CET|CEST)$ ]] && ok "the real clock line is the profile's zone" || bad "the real clock line is the profile's zone" "$real"

# --- the test-only override ------------------------------------------------------------------------
first="$(DWS_TEST_CLOCK=1 DWS_NOW="$WIN" DIRECTOR_TZ=Asia/Kolkata "$H" | sed -n 1p)"
[[ "$first" == "now 01:14 IST" ]] && ok "DIRECTOR_TZ moves the zone under DWS_TEST_CLOCK=1" || bad "DIRECTOR_TZ under the test clock" "$first"
first="$(env -u DWS_TEST_CLOCK -u DWS_NOW DIRECTOR_TZ=Asia/Tokyo "$H" | sed -n 1p)"
[[ "$first" =~ \ (CET|CEST)$ ]] && ok "DIRECTOR_TZ is ignored without DWS_TEST_CLOCK=1" || bad "DIRECTOR_TZ ignored outside tests" "$first"

# --- board-html ------------------------------------------------------------------------------------
printf '# director board\n\n## Uncaptured\n' >"$DIRECTOR_STATE/board.md"
for c in "$WIN|$WIN_L" "$SUM|$SUM_L"; do
  at="${c%%|*}"; want="${c#*|}"
  DWS_TEST_CLOCK=1 DWS_NOW="$at" "$BOARD_HTML" >/dev/null 2>&1 || bad "board-html runs at $at"
  grep -q "Generated $want from " "$DIRECTOR_STATE/board.html" && ok "board-html says 'Generated $want'" || bad "board-html generated stamp at $at" "$(grep -o 'Generated [^<]*' "$DIRECTOR_STATE/board.html" | head -1)"
done

# --- dws digest ------------------------------------------------------------------------------------
export DWS_TEST_CLOCK=1
for c in "$WIN|$WIN_L" "$SUM|$SUM_L"; do
  at="${c%%|*}"; want="${c#*|}"
  rm -f "$DIRECTOR_STATE/workstreams.jsonl"
  DWS_NOW="$at" "$DWS" open lt --title "a row" >/dev/null
  DWS_NOW="$at" "$DWS" digest >"$root/digest.out" 2>"$root/digest.err" || bad "digest runs at $at" "$(cat "$root/digest.err")"
  head -1 "$root/digest.out" | grep -q "^# Digest, generated $want by dws digest" && ok "digest header at $at is local" || bad "digest header at $at" "$(head -1 "$root/digest.out")"
  grep -q "^sources: .*ledger read $want" "$root/digest.out" && ok "digest 'read' stamp at $at is local" || bad "digest read stamp at $at" "$(grep '^sources' "$root/digest.out")"
  grep -q "\"${at}\"" "$DIRECTOR_STATE/workstreams.jsonl" && ! grep -Eq 'CET|CEST' "$DIRECTOR_STATE/workstreams.jsonl" && ok "the ledger keeps UTC at $at" || bad "the ledger keeps UTC at $at" "$(head -c 300 "$DIRECTOR_STATE/workstreams.jsonl")"
  cmp -s "$root/digest.out" "$DIRECTOR_STATE/digest.md" && ok "digest.md equals stdout at $at" || bad "digest.md equals stdout at $at"
done

# --- the setting: the three scripts, one line each ---------------------------------------------------
# shows <label> <stamp> <hook's "HH:MM ZONE"> <the others' "date HH:MM ZONE"> [env...]
shows() {
  local label="$1" at="$2" hw="$3" want="$4"; shift 4
  local got
  got="$(env "$@" DWS_TEST_CLOCK=1 DWS_NOW="$at" "$H" | sed -n 1p)" || got="exit $?"
  [[ "$got" == "now $hw" ]] && ok "$label: standing-hook" || bad "$label: standing-hook" "$got"
  env "$@" DWS_TEST_CLOCK=1 DWS_NOW="$at" "$BOARD_HTML" >/dev/null 2>&1 || bad "$label: board-html runs"
  grep -qF "Generated $want from " "$DIRECTOR_STATE/board.html" && ok "$label: board-html" || bad "$label: board-html" "$(grep -o 'Generated [^<]*' "$DIRECTOR_STATE/board.html" | head -1)"
  env "$@" DWS_TEST_CLOCK=1 DWS_NOW="$at" "$DWS" digest >"$root/digest.out" 2>&1 || bad "$label: digest runs" "$(head -3 "$root/digest.out")"
  head -1 "$root/digest.out" | grep -qF "generated $want by dws digest" && ok "$label: dws digest" || bad "$label: dws digest" "$(head -1 "$root/digest.out")"
}

# no setting, then no profile: the host's own zone, by the rules of each date (a host zone with a clock change)
setzone
shows "no setting, winter" "$WIN" "14:44 EST" "2026-11-12 14:44 EST" TZ=America/New_York
shows "no setting, summer" "$SUM" "15:44 EDT" "2026-07-04 15:44 EDT" TZ=America/New_York
rm -f "$profile"
shows "no profile, winter" "$WIN" "14:44 EST" "2026-11-12 14:44 EST" TZ=America/New_York
shows "no profile, summer" "$SUM" "15:44 EDT" "2026-07-04 15:44 EDT" TZ=America/New_York

# set and not usable: UTC, and why; the hook still exits 0
setzone 'time_zone = "Mars/Olympus"'
why='(time_zone is not a time zone name this host knows: "Mars/Olympus")'
shows "a name that is no zone" "$WIN" "19:44 UTC $why" "2026-11-12 19:44 UTC $why"
setzone 'time_zone = 7'
why='(time_zone must be a string (got 7))'
shows "a value that is not text" "$WIN" "19:44 UTC $why" "2026-11-12 19:44 UTC $why"
printf 'schema_version = 1\ntime_zone = \n' >"$profile"
why="(time_zone not read: the profile $profile could not be read)"
shows "a profile that is not TOML" "$WIN" "19:44 UTC $why" "2026-11-12 19:44 UTC $why"
rm -f "$profile"
shows "a named profile that is not there" "$WIN" "19:44 UTC (time_zone not read: the profile $root/none.toml could not be read)" \
  "2026-11-12 19:44 UTC (time_zone not read: the profile $root/none.toml could not be read)" DIRECTOR_PROFILE="$root/none.toml"

# a value with markup in it reaches the page as text, not as markup
setzone 'time_zone = "<b>x"'
DWS_TEST_CLOCK=1 DWS_NOW="$WIN" "$BOARD_HTML" >/dev/null 2>&1 || bad "board-html runs with a markup value"
grep -qF 'this host knows: "&lt;b&gt;x")' "$DIRECTOR_STATE/board.html" && ! grep -qF '"<b>x"' "$DIRECTOR_STATE/board.html" && ok "board-html escapes the refused value" || bad "board-html escapes the refused value" "$(grep -o 'Generated [^\n]\{0,120\}' "$DIRECTOR_STATE/board.html" | head -1)"

# a setting elsewhere in the profile that check refuses does not take the zone away
setzone 'time_zone = "Europe/Paris"' 'colour = "red"'
shows "a profile with another fault" "$WIN" "20:44 CET" "$WIN_L"

# --- an older python3 -----------------------------------------------------------------------------
# The hook runs under a python3 whose version reads 3.9.6, through runpy, so a host with a newer one can
# still prove both answers.
PY="$(command -v python3)"
old_hook() { # <PATH for the newer-python search>
  env PATH="$1" DWS_TEST_CLOCK=1 DWS_NOW="$WIN" "$PY" -c 'import runpy, sys; sys.version_info = (3, 9, 6, "final", 0); sys.argv = [sys.argv[1]]; runpy.run_path(sys.argv[0], run_name="__main__")' "$H" | sed -n 1p
}
setzone 'time_zone = "Europe/Paris"'
mkdir -p "$root/newbin" "$root/nobin"
printf '#!/bin/sh\nexec "%s" "$@"\n' "$PY" >"$root/newbin/python3.13"; chmod +x "$root/newbin/python3.13"
got="$(old_hook "$root/newbin")"
[[ "$got" == "now 20:44 CET" ]] && ok "an old python3 reads the zone through a newer one" || bad "old python3 with a newer one" "$got"
got="$(old_hook "$root/nobin")"
[[ "$got" == "now 19:44 UTC (time_zone not read: the profile needs python3 3.11 or newer)" ]] && ok "an old python3 alone shows UTC and says why" || bad "old python3 alone" "$got"
rm -f "$profile"
got="$(TZ=America/New_York old_hook "$root/nobin")"
[[ "$got" == "now 14:44 EST" ]] && ok "an old python3 with no profile shows the host's zone" || bad "old python3, no profile" "$got"

# --- what must not pass silently --------------------------------------------------------------------
first_is() { # <label> <expected first line> [env...]
  local label="$1" want="$2" got; shift 2
  got="$(env "$@" DWS_TEST_CLOCK=1 DWS_NOW="$WIN" "$H" 2>/dev/null | sed -n 1p)" || true
  [[ "$got" == "$want" ]] && ok "$label" || bad "$label" "$got"
}
why="(time_zone not used: it is under a table in $profile, and belongs above the first one)"
for t in '[settings]' '[loop]' '[[team]]'; do
  setzone "$t" 'time_zone = "Europe/Paris"'
  first_is "a time_zone under $t is said" "now 19:44 UTC $why"
done
rm -f "$profile"
first_is "a host TZ that is no zone is said" 'now 19:44 UTC (the host zone TZ="Mars/Olympus" is not a time zone this host knows)' TZ=Mars/Olympus
first_is "a host TZ written as a POSIX rule is used" "now 14:44 EST" TZ=EST5EDT,M3.2.0,M11.1.0
first_is "a host TZ with a leading colon is used" "now 14:44 EST" TZ=:America/New_York
if [[ -f /usr/share/zoneinfo/america/new_york ]]; then  # a file system that ignores case
  first_is "a host TZ in another case is used where the file system allows it" "now 14:44 EST" TZ=america/new_york
fi
for z in /etc/hosts EST5EDT,garbage; do
  first_is "a host TZ of $z is said" "now 19:44 UTC (the host zone TZ=\"$z\" is not a time zone this host knows)" TZ="$z"
done
first_is "an empty host TZ is UTC" "now 19:44 UTC" TZ=
first_is "a host TZ of only a colon is UTC" "now 19:44 UTC" TZ=:
for z in "" :; do
  got="$(env TZ="$z" DIRECTOR_PROFILE= DIRECTOR_STATE="$root/empty" "$here/director-profile" time-zone)"
  [[ "$got" == '["UTC", null]' ]] && ok "host TZ '$z' is named UTC, not left to the C library's label" || bad "time-zone verb with TZ '$z'" "$got"
done
setzone
first_is "a profile with no key and a host TZ that is no zone" 'now 19:44 UTC (the host zone TZ="Mars/Olympus" is not a time zone this host knows)' TZ=Mars/Olympus

setzone 'time_zone = "Europe/Paris"'
mkdir -p "$root/slowbin"
for m in 11 12 13 14 15; do printf '#!/bin/sh\nexec /bin/sleep 30\n' >"$root/slowbin/python3.$m"; chmod +x "$root/slowbin/python3.$m"; done
began=$SECONDS; got="$(old_hook "$root/slowbin")"; took=$((SECONDS - began))
[[ "$got" == "now 19:44 UTC (time_zone not read: no newer python3 answered in time)" && $took -le 6 ]] && ok "newer pythons that hang cost one short wait" || bad "newer pythons that hang" "${took}s: $got"

why="(time_zone not read: the profile $profile could not be read)"
chmod 000 "$profile"
first_is "a profile without read permission is said" "now 19:44 UTC $why"
chmod 644 "$profile"; chmod 000 "$DIRECTOR_STATE"
first_is "a state folder that cannot be searched is not 'no profile'" "now 19:44 UTC $why"
chmod 755 "$DIRECTOR_STATE"

# --- the install layouts, built in scratch: links as in ~/.director/bin, and the plugin's copies ------
mkdir -p "$root/linked" "$root/plugin/scripts"
for f in standing-hook board-html dws; do ln -s "$here/$f" "$root/linked/$f"; done
list="$(sed -n 's/^PLUGIN_LOOP_SCRIPTS="\(.*\)"$/\1/p' "$here/../../../scripts/director-install/director-install")"
for f in $list; do cp "$here/$f" "$root/plugin/scripts/$f"; done
was_h="$H" was_b="$BOARD_HTML" was_d="$DWS"
for layout in linked plugin/scripts; do
  H="$root/$layout/standing-hook" BOARD_HTML="$root/$layout/board-html" DWS="$root/$layout/dws"
  shows "from the $layout layout" "$WIN" "20:44 CET" "$WIN_L"
done
H="$was_h" BOARD_HTML="$was_b" DWS="$was_d"

# --- the rule --------------------------------------------------------------------------------------
sec="$(sed -n '/^## Relaying/,/^## Capture triggers/p' "$SKILL")"
printf '%s\n' "$sec" | tr '\n' ' ' | tr -s '[:space:]' ' ' | grep -Eiq 'every time you show the operator is local, with the zone written' && ok "SKILL.md states the local-time rule under Relaying" || bad "SKILL.md states the local-time rule under Relaying"
printf '%s\n' "$sec" | tr '\n' ' ' | tr -s '[:space:]' ' ' | grep -Fiq 'with no `now` line, or one that says UTC, take the zone from the rules text or the profile if one is named there; ask the operator only when neither names one, and until then show the time marked as UTC' && ok "SKILL.md says what to do with no zone" || bad "SKILL.md says what to do with no zone"
printf '%s\n' "$sec" | tr '\n' ' ' | grep -Fq 'time_zone' && ok "SKILL.md names the profile's time_zone under Relaying" || bad "SKILL.md names time_zone"
printf '%s\n' "$sec" | tr '\n' ' ' | grep -Eiq 'records, logs, ledgers and bus text stay UTC' && ok "SKILL.md keeps records, logs, ledgers and bus text UTC" || bad "SKILL.md keeps stored text UTC"
tr '\n' ' ' <"$SKILL" | grep -Eiq 'times shown here are local' && ok "the sweep shape points at the local-time rule" || bad "the sweep shape points at the local-time rule"

# the zone and the unused list are asked for in one call: a slow newer python is waited for once
setzone 'time_zone = "Europe/Paris"'
mkdir -p "$root/oncebin"
printf '#!/bin/sh\n/bin/sleep 1.2\nexec "%s" "$@"\n' "$(command -v "$PY")" >"$root/oncebin/python3.13"; chmod +x "$root/oncebin/python3.13"
got="$(old_hook "$root/oncebin")"; want="$(hookline "$WIN")"
[[ "$got" == "$want" ]] && ok "a slow newer python still gives the zone" || bad "a slow newer python still gives the zone" "want: $want got: $got"

echo "passed $pass, failed $fail"
[[ "$fail" == 0 ]]
