#!/usr/bin/env bash
# Prove director-profile, the reader and structural check of the operating
# profile (design: sim/design/director-bootstrap.md section 2.3; first build,
# aae-orc-d2sol and director's rulings of 2026-11-12 recorded on that ticket).
#
# Broker-free and fleet-free: nothing connects, nothing reads a real ~/.director.
# Every run is env -i with a scratch HOME and TMPDIR, so no MARVEL_*, DIRECTOR_*
# or NATS_* variable reaches the script.
#
# Covered:
#  - the minimal built-in profile when no file is found, and the lookup order
#    ($DIRECTOR_PROFILE, then $DIRECTOR_STATE/operating-profile.toml);
#  - the accepted shape: schema_version = 1, the closed fleet_sources set, the
#    [[model]] entries printed and not interpreted, [[team]] with match and
#    entry_role and a default rules of ["has-entry"];
#  - refusals, each naming the key or rule: a missing or wrong schema_version,
#    an unknown key (top level, [[team]], [[model]]), a [[team]] without match or
#    entry_role, an unknown fleet source, an unknown team rule, a file that is
#    not TOML, several errors reported together;
#  - roles-from, same-cluster and check are refused as "not in the first build",
#    as a [[team]] key and as a rules entry;
#  - path expansion: ~ and $DIRECTOR_STATE only, a relative path is relative to
#    the profile file's directory;
#  - the [loop] table: seven optional keys with their types, scheduler "none", "launchd" or "cron", an unknown
#    key refused as loop.<key>, printed as loop.<key>: value (P22, standing-keys-accepted);
#  - time_zone: an IANA name, accepted and printed by check, refused with the value named when it is not one;
#  - the python rule: python3 older than 3.11 is refused with one line, and a
#    newer python3.N on PATH is used instead.
#
# Usage: skills/director/scripts/verify-director-profile.sh   Exit nonzero on any miss.
#        DIRECTOR_PROFILE_BIN=<path> to test another copy.
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
BIN="${DIRECTOR_PROFILE_BIN:-$here/director-profile}"
[[ -x "$BIN" ]] || { echo "director-profile not executable at $BIN"; exit 2; }
PY="$(command -v python3 || true)"
[[ -n "$PY" ]] || { echo "python3 not on PATH"; exit 2; }
"$PY" -c 'import sys; sys.exit(0 if sys.version_info >= (3, 11) else 1)' || { echo "python3 3.11 or newer is needed to run this check"; exit 2; }

work="$(cd "$(mktemp -d "${TMPDIR:-/tmp}/director-profile-verify.XXXXXX")" && pwd -P)"
trap 'rm -rf "$work"' EXIT
home="$work/home"
state="$work/state"
mkdir -p "$home" "$state" "$work/tmp"
pydir="$(dirname "$PY")"

fail=0
miss() { echo "MISS: $*"; fail=1; }

# run [env...] -- args...: runs the script env -i with a scratch HOME, TMPDIR
# and DIRECTOR_STATE; sets rc and out (stdout and stderr together).
run() {
  local envs=()
  while [[ $# -gt 0 && "$1" != "--" ]]; do envs+=("$1"); shift; done
  shift
  set +e
  out="$(env -i HOME="$home" TMPDIR="$work/tmp" PATH="$pydir:/usr/bin:/bin" DIRECTOR_STATE="$state" ${envs[@]+"${envs[@]}"} "$BIN" "$@" 2>&1 </dev/null)"
  rc=$?
  set -e
}

# wprof <file> <line>...: write a profile, one argument per line (printf, not a here-document).
wprof() { local f="$1"; shift; printf '%s\n' "$@" >"$f"; }
# rules_text files the fixtures below name must exist, because check now reads them.
for f in "$state/rules.md" "$work/rules.md" "$home/rules.md" "$work/prof/notes.md" "$work/prof/$HOME/literal.md" "$work/prof/\$HOME/literal.md"; do mkdir -p "$(dirname "$f")"; printf 'x\n' >"$f"; done

good=(
  'schema_version = 1'
  'name = "example"'
  'fleet_sources = ["marvel-register", "bus-presence"]'
  'handoff = "$DIRECTOR_STATE/handoff.md"'
  'doc_domain = ["**/*.md"]'
  'write_domain = ["~/notes/*"]'
  'rules_text = ["rules.md"]'
  ''
  '[[model]]'
  'kind = "role-catalog"'
  'pack = "my-roles@0.2.0"'
  'scope = "deployment"'
  ''
  '[[model]]'
  'kind = "anything-at-all"'
  'path = "/some/where"'
  'scope = "weird:scope"'
  ''
  '[[team]]'
  'match = "aae/*"'
  'entry_role = "supervisor"'
)

# ---- P1: the accepted shape, printed ----
wprof "$work/good.toml" "${good[@]}"
run -- check "$work/good.toml"
[[ $rc -eq 0 && "$out" == *"profile ok"* && "$out" == *"name: example"* ]] || miss "P1 good profile: rc=$rc out=$out"
[[ "$out" == *"fleet_sources: marvel-register, bus-presence"* ]] || miss "P1 fleet_sources not printed: $out"
[[ "$out" == *"team aae/*: entry_role supervisor, rules has-entry"* ]] || miss "P1 team line (rules default has-entry): $out"
[[ "$out" == *"model role-catalog pack my-roles@0.2.0 scope deployment"* && "$out" == *"model anything-at-all path /some/where scope weird:scope"* ]] || miss "P1 [[model]] entries must be printed as written, not interpreted: $out"

# ---- P2: no profile, the minimal built-in ----
run -- check
[[ $rc -eq 0 && "$out" == *"minimal profile"* && "$out" == *"fleet_sources: bus-presence"* && "$out" == *"entry_role: unset"* ]] || miss "P2 minimal profile: rc=$rc out=$out"
[[ "$out" == *"routing into a team is refused until an entry role is named"* ]] || miss "P2 minimal profile must say what it means: $out"

# ---- P3 and P4: lookup order ----
wprof "$state/operating-profile.toml" 'schema_version = 1' 'name = "from-state"'
run -- check
[[ $rc -eq 0 && "$out" == *"name: from-state"* ]] || miss "P4 \$DIRECTOR_STATE/operating-profile.toml not used: rc=$rc out=$out"
wprof "$work/env.toml" 'schema_version = 1' 'name = "from-env"'
run DIRECTOR_PROFILE="$work/env.toml" -- check
[[ $rc -eq 0 && "$out" == *"name: from-env"* && "$out" != *"from-state"* ]] || miss "P3 \$DIRECTOR_PROFILE must win: rc=$rc out=$out"
rm -f "$state/operating-profile.toml"

# ---- P5 to P9: refusals name the key ----
refuse() { # <label> <expected text> <profile line>...
  local label="$1" want="$2"; shift 2
  wprof "$work/bad.toml" "$@"
  run -- check "$work/bad.toml"
  [[ $rc -eq 1 && "$out" == *"$want"* ]] || miss "$label: rc=$rc want '$want' in: $out"
}
refuse "P5 missing schema_version" "schema_version" 'name = "x"'
refuse "P6 schema_version 2" "schema_version" 'schema_version = 2'
refuse "P7 unknown top-level key" "unknown key: colour" 'schema_version = 1' 'colour = "red"'
refuse "P8 unknown key in [[team]]" "unknown key: team[1].colour" 'schema_version = 1' '[[team]]' 'match = "*"' 'entry_role = "s"' 'colour = "red"'
refuse "P8 unknown key in [[model]]" "unknown key: model[1].colour" 'schema_version = 1' '[[model]]' 'kind = "k"' 'colour = "red"'
refuse "P9 team without entry_role" "team[1]: entry_role is required" 'schema_version = 1' '[[team]]' 'match = "*"'
refuse "P9 team without match" "team[1]: match is required" 'schema_version = 1' '[[team]]' 'entry_role = "s"'
refuse "P13 unknown fleet source" "unknown fleet source: carrier-pigeon" 'schema_version = 1' 'fleet_sources = ["bus-presence", "carrier-pigeon"]'
refuse "P12 unknown team rule" "unknown team rule: shiny" 'schema_version = 1' '[[team]]' 'match = "*"' 'entry_role = "s"' 'rules = ["has-entry", "shiny"]'
refuse "P17 name must be a string" "name must be a string" 'schema_version = 1' 'name = 7'
refuse "P17 fleet_sources must be a list" "fleet_sources must be a list" 'schema_version = 1' 'fleet_sources = "bus-presence"'

# ---- P18: not TOML (a repeated key is refused by the parser) ----
wprof "$work/dup.toml" 'schema_version = 1' 'name = "a"' 'name = "b"'
run -- check "$work/dup.toml"
[[ $rc -eq 1 && "$out" == *"not valid TOML"* && "$out" == *"dup.toml"* ]] || miss "P18 invalid TOML: rc=$rc out=$out"

# ---- P19: several errors are reported together ----
wprof "$work/two.toml" 'schema_version = 1' 'colour = "red"' 'shape = "round"'
run -- check "$work/two.toml"
[[ $rc -eq 1 && "$out" == *"unknown key: colour"* && "$out" == *"unknown key: shape"* ]] || miss "P19 both unknown keys must be named: rc=$rc out=$out"

# ---- P11: roles-from, same-cluster and check are not in the first build ----
for r in roles-from same-cluster check; do
  refuse "P11 $r as a [[team]] key" "not in the first build: $r" 'schema_version = 1' '[[team]]' 'match = "*"' 'entry_role = "s"' "$r = \"x\""
  refuse "P11 $r as a rules entry" "not in the first build: $r" 'schema_version = 1' '[[team]]' 'match = "*"' 'entry_role = "s"' "rules = [\"has-entry\", \"$r\"]"
done

# ---- P15: path expansion, only ~ and $DIRECTOR_STATE ----
mkdir -p "$work/prof"
wprof "$work/prof/paths.toml" \
  'schema_version = 1' \
  'handoff = "$DIRECTOR_STATE/handoff.md"' \
  'rules_text = ["notes.md", "~/rules.md", "$HOME/literal.md"]' \
  'doc_domain = ["**/*.md", "*.log", "docs/**/*.md"]' \
  'write_domain = ["~/w/*", "sub/*"]'
run -- check "$work/prof/paths.toml"
[[ $rc -eq 0 && "$out" == *"handoff: $state/handoff.md"* ]] || miss "P15 \$DIRECTOR_STATE not expanded: rc=$rc out=$out"
[[ "$out" == *"rules_text: $work/prof/notes.md"* && "$out" == *"rules_text: $home/rules.md"* ]] || miss "P15 relative path must be relative to the profile directory and ~ expanded: $out"
[[ "$out" == *"rules_text: $work/prof/\$HOME/literal.md"* ]] || miss "P15 \$HOME is not expanded in the first build: $out"
[[ "$out" == *"doc_domain: **/*.md"* && "$out" == *"doc_domain: $work/prof/*.log"* && "$out" == *"doc_domain: $work/prof/docs/**/*.md"* ]] || miss "P15 only a pattern that starts with **/ stays unjoined; *.log and docs/**/*.md join the profile directory: $out"
[[ "$out" == *"write_domain: $home/w/*"* && "$out" == *"write_domain: $work/prof/sub/*"* ]] || miss "P15 write_domain patterns expanded: $out"

# ---- P22 standing-keys-accepted: the [loop] table (standing-loop design slice 4) ----
# A closed table, every key optional: state_dir and workspace and ticket_pattern are
# strings, idea_roots a list of strings, tick_interval integer minutes, digest_max_age
# integer hours, scheduler one of "none", "launchd" or "cron" (slice 16). Printed as loop.<key>: value,
# written as in the file (no expansion: no script reads [loop] yet, so nothing resolves it).
wprof "$work/loop.toml" 'schema_version = 1' '[loop]' \
  'state_dir = "/var/lib/d"' 'idea_roots = ["/r/one/*.md", "/r/two/*.md"]' 'ticket_pattern = "PROJ-[0-9]+"' \
  'workspace = "ws1"' 'tick_interval = 15' 'scheduler = "none"' 'digest_max_age = 12'
run -- check "$work/loop.toml"
[[ $rc -eq 0 && "$out" == *"profile ok"* ]] || miss "P22 standing-keys-accepted: a profile with every [loop] key must pass: rc=$rc out=$out"
for want in "loop.state_dir: /var/lib/d" "loop.idea_roots: /r/one/*.md" "loop.idea_roots: /r/two/*.md" \
  "loop.ticket_pattern: PROJ-[0-9]+" "loop.workspace: ws1" "loop.tick_interval: 15" "loop.scheduler: none" "loop.digest_max_age: 12"; do
  [[ "$out" == *"$want"* ]] || miss "P22 standing-keys-accepted: check must print '$want': rc=$rc out=$out"
done
wprof "$work/loop0.toml" 'schema_version = 1' '[loop]'
run -- check "$work/loop0.toml"
[[ $rc -eq 0 && "$out" != *"loop."* ]] || miss "P22 an empty [loop] table is accepted and prints nothing of its own: rc=$rc out=$out"
refuse "P22 unknown key in [loop]" "unknown key: loop.colour" 'schema_version = 1' '[loop]' 'colour = "red"'
for sch in none launchd cron; do
  wprof "$work/sch-$sch.toml" 'schema_version = 1' '[loop]' "scheduler = \"$sch\""
  run -- check "$work/sch-$sch.toml"
  [[ $rc -eq 0 && "$out" == *"loop.scheduler: $sch"* ]] || miss "P22 scheduler = \"$sch\" is accepted (slice 16): rc=$rc out=$out"
done
# scheduler-marvel-accepted: a marvel scheduled role holds the schedule (aae-orc-kt2yg)
wprof "$work/sch-marvel.toml" 'schema_version = 1' '[loop]' 'scheduler = "marvel"'
run -- check "$work/sch-marvel.toml"
[[ $rc -eq 0 && "$out" == *"loop.scheduler: marvel"* ]] || miss "scheduler-marvel-accepted: rc=$rc out=$out"
refuse "P22 scheduler outside none, launchd, cron and marvel" 'loop.scheduler must be one of "none", "launchd", "cron" or "marvel"' 'schema_version = 1' '[loop]' 'scheduler = "systemd"'
refuse "P22 tick_interval must be an integer" "loop.tick_interval must be an integer" 'schema_version = 1' '[loop]' 'tick_interval = "15m"'
refuse "P22 tick_interval is not a boolean" "loop.tick_interval must be an integer" 'schema_version = 1' '[loop]' 'tick_interval = true'
refuse "P22 digest_max_age must be an integer" "loop.digest_max_age must be an integer" 'schema_version = 1' '[loop]' 'digest_max_age = 1.5'
refuse "P22 idea_roots must be a list of strings" "loop.idea_roots must be a list of strings" 'schema_version = 1' '[loop]' 'idea_roots = "/r/*.md"'
refuse "P22 workspace must be a string" "loop.workspace must be a string" 'schema_version = 1' '[loop]' 'workspace = 3'
refuse "P22 loop must be a table" "loop must be a table" 'schema_version = 1' 'loop = 5'

# ---- watch-keys-accepted: what the tick's reviewed_unmerged step watches (aae-orc-qdxp9) ----
wprof "$work/watch.toml" 'schema_version = 1' '[loop]' 'watch_authors = ["op", "bot"]' 'watch_repos = ["acme/*"]' 'reviewer_identities = ["bot"]'
run -- check "$work/watch.toml"
for want in "loop.watch_authors: op" "loop.watch_authors: bot" "loop.watch_repos: acme/*" "loop.reviewer_identities: bot"; do
  [[ $rc -eq 0 && "$out" == *"$want"* ]] || miss "watch-keys-accepted: check must accept and print '$want': rc=$rc out=$out"
done
for k in watch_authors watch_repos reviewer_identities; do
  refuse "watch-keys-accepted: $k must be a list of strings" "loop.$k must be a list of strings" 'schema_version = 1' '[loop]' "$k = \"one\""
done

# ---- intakes-since-accepted: where the tick's open_intakes step starts (aae-orc-dppgo) ----
wprof "$work/since.toml" 'schema_version = 1' '[loop]' 'intakes_since = "2026-11-10T00:00:00Z"'
run -- check "$work/since.toml"
[[ $rc -eq 0 && "$out" == *"loop.intakes_since: 2026-11-10T00:00:00Z"* ]] || miss "intakes-since-accepted: check must accept and print loop.intakes_since: rc=$rc out=$out"
refuse "intakes-since-accepted: intakes_since must be a string" "loop.intakes_since must be a string" 'schema_version = 1' '[loop]' 'intakes_since = 7'

# ---- notify-to-accepted: where the tick's notify step sends its one INFORM (aae-orc-52bji) ----
wprof "$work/notify.toml" 'schema_version = 1' '[loop]' 'notify_to = "role://ops/supervisor"'
run -- check "$work/notify.toml"
[[ $rc -eq 0 && "$out" == *"loop.notify_to: role://ops/supervisor"* ]] || miss "notify-to-accepted: rc=$rc out=$out"
refuse "notify-to-accepted: notify_to must be an address" "loop.notify_to must be a local agent:// or role:// address" 'schema_version = 1' '[loop]' 'notify_to = "--all"'
for to in global://director global://alpha/supervisor role://director; do
  refuse "notify-to-local-only: $to" "loop.notify_to must be a local agent:// or role:// address" 'schema_version = 1' '[loop]' "notify_to = \"$to\""
done

# ---- roster-since-accepted: where the tick's unjoined_seats step starts (aae-orc-q031q) ----
wprof "$work/rs.toml" 'schema_version = 1' '[loop]' 'roster_since = "2026-11-15T00:00:00Z"'
run -- check "$work/rs.toml"
[[ $rc -eq 0 && "$out" == *"loop.roster_since: 2026-11-15T00:00:00Z"* ]] || miss "roster-since-accepted: check must accept and print loop.roster_since: rc=$rc out=$out"
refuse "roster-since-accepted: roster_since must be a string" "loop.roster_since must be a string" 'schema_version = 1' '[loop]' 'roster_since = 7'

# ---- what the tick cannot use or cannot read back is refused at profile read ----
refuse "watch-repos-unmatchable: an entry with no / or wildcard" "loop.watch_repos entry needs a / or a wildcard: app" 'schema_version = 1' '[loop]' 'watch_repos = ["app"]'
refuse "watch-one-line: an entry with a newline" "loop.watch_authors entries must be one line with no edge spaces" 'schema_version = 1' '[loop]' 'watch_authors = ["a\nb"]'
refuse "watch-one-line: an entry with edge spaces" "loop.reviewer_identities entries must be one line with no edge spaces" 'schema_version = 1' '[loop]' 'reviewer_identities = [" bot"]'
wprof "$work/star.toml" 'schema_version = 1' '[loop]' 'watch_repos = ["acme/*", "*"]'
run -- check "$work/star.toml"
[[ $rc -eq 0 ]] || miss "watch-repos-wildcard: a wildcard entry must be accepted: rc=$rc out=$out"

# ---- TZ1: the time_zone key ----
wprof "$work/tz.toml" 'schema_version = 1' 'time_zone = "Europe/Paris"'
run -- check "$work/tz.toml"
[[ $rc -eq 0 && "$out" == *"time_zone: Europe/Paris"* ]] || miss "TZ1 check must accept and print time_zone: rc=$rc out=$out"
run -- check "$work/good.toml"
[[ $rc -eq 0 && "$out" != *"time_zone"* ]] || miss "TZ1 a profile with no time_zone prints no line for it: rc=$rc out=$out"
for bad in 'Mars/Olympus' 'europe/paris' 'Europe' '/etc/localtime' '../Paris' ''; do
  refuse "TZ2 time_zone '$bad' is not a zone name" "time_zone is not a time zone name this host knows: \"$bad\"" 'schema_version = 1' "time_zone = \"$bad\""
done
refuse "TZ3 time_zone must be a string" "time_zone must be a string (got 7)" 'schema_version = 1' 'time_zone = 7'

# ---- P20 and P21: the python rule ----
# The script is run by a python3 whose version reads 3.9.6, through runpy, so a
# host with a newer python3 can still prove the refusal.
old_py() { # <path dir>: run the script as a 3.9.6 interpreter would see it
  set +e
  out="$(env -i HOME="$home" TMPDIR="$work/tmp" PATH="$1" "$PY" -c 'import runpy, sys; sys.version_info = (3, 9, 6, "final", 0); sys.argv = [sys.argv[1], "check"]; runpy.run_path(sys.argv[0], run_name="__main__")' "$BIN" 2>&1 </dev/null)"
  rc=$?
  set -e
}
mkdir -p "$work/emptybin"
old_py "$work/emptybin"
[[ $rc -eq 2 && "$(printf '%s\n' "$out" | wc -l | tr -d ' ')" == "1" && "$out" == *"python3 3.11 or newer"* && "$out" == *"3.9"* ]] || miss "P20 old python3 must be refused with one line naming 3.11: rc=$rc out=$out"
mkdir -p "$work/newbin"
printf '%s\n' '#!/bin/sh' "echo found-python312 >\"$work/found\"" >"$work/newbin/python3.12"
chmod +x "$work/newbin/python3.12"
old_py "$work/newbin"
[[ -f "$work/found" ]] || miss "P21 a python3.12 on PATH must be used when python3 is too old: rc=$rc out=$out"
mkdir -p "$work/badbin"
printf 'not a program\n' >"$work/badbin/python3.12"; chmod +x "$work/badbin/python3.12"
old_py "$work/badbin"
[[ $rc -eq 2 && "$(printf '%s\n' "$out" | wc -l | tr -d ' ')" == "1" && "$out" == *"python3 3.11 or newer"* ]] || miss "L3 a python3.N that cannot be executed must fall through to the one-line refusal: rc=$rc out=$out"

# ---- rules_text must load: check refuses a file it cannot use, rules shows what a session is given ----
r="$work/rules"; mkdir -p "$r/adir"
printf 'keep the lamp lit\nshut the gate\n' >"$r/mine.md"
: >"$r/blank.md"
sha="$(shasum -a 256 "$r/mine.md" | cut -d' ' -f1)"
for c in "absent.md|no such file" "blank.md|empty" "adir|directory"; do
  wprof "$r/p.toml" 'schema_version = 1' "rules_text = [\"mine.md\", \"${c%%|*}\"]"
  run -- check "$r/p.toml"
  [[ $rc -eq 1 && "$out" == *"rules_text: $r/${c%%|*}: "*"${c##*|}"* && "$out" != *"profile ok"* ]] || miss "R1 check must refuse ${c%%|*}: rc=$rc out=$out"
  run -- rules "$r/p.toml"
  [[ $rc -eq 0 && "$out" == *"1 of 2 file(s) loaded"* && "$out" == *"$r/${c%%|*}: CANNOT BE READ"* && "$out" == *"shut the gate"* ]] || miss "R2 rules must say ${c%%|*} was not loaded and show the rest: rc=$rc out=$out"
done
wprof "$r/p.toml" 'schema_version = 1' 'rules_text = ["mine.md"]'
run -- check "$r/p.toml"
[[ $rc -eq 0 && "$out" == *"rules_text: $r/mine.md (2 lines, sha256 $sha)"* ]] || miss "R3 check prints each file's line count and sha256: rc=$rc out=$out"
run -- rules "$r/p.toml"
[[ $rc -eq 0 && "$out" == *"$r/mine.md (2 lines, sha256 $sha)"* && "$out" == *"keep the lamp lit"*"shut the gate"* && "$out" != *CUT* && "${out##*$'\n'}" == "director rules end: $r/mine.md 2 lines, sha256 $sha" ]] || miss "R4 rules prints the text with its count and sha256: rc=$rc out=$out"
run -- rules
[[ $rc -eq 0 && "$out" == "director rules: no rules text configured" ]] || miss "R5 with no profile, one line: rc=$rc out=$out"
wprof "$r/p.toml" 'schema_version = 1'
run -- rules "$r/p.toml"
[[ $rc -eq 0 && "$out" == "director rules: no rules text configured" ]] || miss "R6 with no rules_text, one line: rc=$rc out=$out"
run -- rules "$r/nowhere.toml"
[[ $rc -eq 0 && "$out" == *"NOT LOADED"* ]] || miss "R7 a profile that cannot be read is said: rc=$rc out=$out"
# R8-R11: a text longer than one hook's output comes in parts, cut between lines.
rule='a long rule line that fills the space'
many() { local i; for i in $(seq 1 "$1"); do printf '%s %04d\n' "$rule" "$i"; done; }
wprof "$r/p.toml" 'schema_version = 1' 'rules_text = ["long.md"]'
many 450 >"$r/long.md"
joined=""
for k in 1 2 3; do
  run -- rules "$r/p.toml" --part "$k"
  [[ $rc -eq 0 && ${#out} -le 9000 && "$out" == "director rules: part $k of 3"* ]] || miss "R8 part $k of 3, under the limit: rc=$rc len=${#out} head=${out:0:100}"
  joined+="$out"$'\n'
  [[ $k -eq 3 || "$out" != *"director rules end:"* ]] || miss "R8 only the last part ends with the counts line (part $k)"
done
[[ "$(printf '%s' "$joined" | grep "^$rule")" == "$(cat "$r/long.md")" ]] || miss "R9 the three parts joined must hold every line once, in order"
[[ "${out##*$'\n'}" == "director rules end: $r/long.md 450 lines, sha256 "* && "$joined" != *CUT* ]] || miss "R9 the counts line comes with the last part and nothing is cut: ${out##*$'\n'}"
run -- rules "$r/p.toml" --part 4
[[ $rc -eq 0 && -z "$out" ]] || miss "R9 a part with nothing to print prints nothing: rc=$rc out=${out:0:100}"

many 1600 >"$r/long.md"
joined=""
for k in 1 2 3 4 5 6; do run -- rules "$r/p.toml" --part "$k"; [[ ${#out} -le 9000 ]] || miss "R10 part $k over the limit: ${#out}"; joined+="$out"$'\n'; done
cutn="${joined#director rules: CUT: }"; cutn="${cutn%% of *}"
[[ "$joined" == "director rules: CUT: "* && $((cutn + $(printf '%s' "$joined" | grep -c "^$rule"))) -eq 1600 ]] || miss "R10 more than six parts hold is announced first, with the count: cut=$cutn"
[[ "${out##*$'\n'}" == "director rules end: $r/long.md 1600 lines, sha256 "* ]] || miss "R10 the counts line still ends the last part"

{ printf 'before\n'; printf 'x%.0s' $(seq 1 12000); printf '\nafter\n'; } >"$r/long.md"
run -- rules "$r/p.toml" --part 1
[[ $rc -eq 0 && ${#out} -le 9000 && "$out" == *"before"*"a line of 12000 characters"*"NOT shown"*"after"* ]] || miss "R11 a line longer than a part is announced: rc=$rc len=${#out}"

printf 'short\n' >"$r/long.md"
run -- rules "$r/p.toml" --part 1
[[ $rc -eq 0 && "$out" == *short* && "$out" != *"part 1 of"* ]] || miss "R12 a short file is one part: $out"
run -- rules "$r/p.toml" --part 2
[[ $rc -eq 0 && -z "$out" ]] || miss "R12 a short file has no part 2: $out"

# R13: every part names one set id, so parts read from two versions of a file show it.
many 450 >"$r/long.md"
setof() { sed -n 's/^director rules: part [0-9] of [0-9] (set \([0-9a-f]\{8\}\)).*/\1/p' <<<"$1"; }
run -- rules "$r/p.toml" --part 1; one="$(setof "$out")"
[[ -n "$one" && "$out" == *"if a part is missing or names another set, read the files"* ]] || miss "R13 the first part says what a missing or differing part means: ${out:0:300}"
run -- rules "$r/p.toml" --part 2; [[ "$(setof "$out")" == "$one" ]] || miss "R13 parts of one text share the set id"
printf 'one more\n' >>"$r/long.md"
run -- rules "$r/p.toml" --part 3; [[ -n "$(setof "$out")" && "$(setof "$out")" != "$one" ]] || miss "R13 a file changed between parts gives another set id: $(setof "$out")"

# R14: the limit counts everything printed, in UTF-16 units, the closing line included.
u16() { "$PY" -I -c 'import sys;print(len(sys.stdin.buffer.read().decode().encode("utf-16-le"))//2)'; }
files=""
for i in $(seq 1 50); do n="$(printf 'f%0199d.md' "$i")"; printf 'rule of file %s\n' "$i" >"$r/$n"; files+="\"$n\", "; done
wprof "$r/p.toml" 'schema_version = 1' "rules_text = [${files%, }]"
for k in 1 2 3 4 5 6; do run -- rules "$r/p.toml" --part "$k"; [[ $(printf '%s' "$out" | u16) -le 9000 ]] || miss "R14 50 long names: part $k is $(printf '%s' "$out" | u16) units"; done
wprof "$r/p.toml" 'schema_version = 1' 'rules_text = ["long.md"]'
"$PY" -I -c 'print(("\U0001F512"*40+"\n")*200,end="")' >"$r/long.md"
run -- rules "$r/p.toml" --part 1; [[ $(printf '%s' "$out" | u16) -le 9000 && "$out" == *"part 1 of "* ]] || miss "R14 two-unit characters: $(printf '%s' "$out" | u16) units"

# R15: a profile that is a broken link is not the same as no profile.
ln -s "$r/gone.toml" "$state/operating-profile.toml.new" && mv "$state/operating-profile.toml.new" "$state/operating-profile.toml"
run -- rules; [[ $rc -eq 0 && "$out" == *"NOT LOADED"* ]] || miss "R15 a broken profile link reads NOT LOADED: $out"
printf 'schema_version = 1\n' >"$state/gone-is-back.toml"; ln -s "$state/gone-is-back.toml" "$state/l.new" && mv "$state/l.new" "$state/operating-profile.toml"

# R16: the usage line names --part.
run -- nonsense; [[ $rc -eq 2 && "$out" == *"--part N"* ]] || miss "R16 usage: $out"

# R17: the four launch settings are accepted, printed by check, and handed out by launch-env.
rm -f "$state/operating-profile.toml"
run -- launch-env; [[ $rc -eq 0 && -z "$out" ]] || miss "R17 no profile, no settings: rc=$rc $out"
wprof "$state/operating-profile.toml" 'schema_version = 1' 'compact_window = 200000' 'cue_hold_seconds = 600' 'cue_strict = true' 'questions = false'
run -- check; [[ $rc -eq 0 && "$out" == *"compact_window: 200000"* && "$out" == *"cue_hold_seconds: 600"* && "$out" == *"cue_strict: true"* && "$out" == *"questions: false"* ]] || miss "R17 check prints the settings: rc=$rc $out"
run -- launch-env; [[ $rc -eq 0 && "$out" == $'compact_window=200000\ncue_hold_seconds=600\ncue_strict=1\nquestions=0' ]] || miss "R17 launch-env: rc=$rc $out"
# R18: a bad value is refused by check, and by launch-env with exit 4 and one line.
for bad in 'compact_window = 99999' 'compact_window = 1000001' 'compact_window = "200000"' 'compact_window = 200000.0' 'cue_hold_seconds = 29' 'cue_hold_seconds = 86401' 'cue_hold_seconds = true' 'cue_strict = 1' 'questions = "yes"'; do
  wprof "$state/operating-profile.toml" 'schema_version = 1' "$bad"
  run -- check; [[ $rc -eq 1 && "$out" == *"${bad%% *}"* && "$out" != *"unknown key"* ]] || miss "R18 check refuses '$bad': rc=$rc $out"
  run -- launch-env; [[ $rc -eq 4 && "$out" == *"${bad%% *}"* && "$out" != *$'\n'* ]] || miss "R18 launch-env refuses '$bad': rc=$rc $out"
done
# R19: launch-env judges only its own keys, and a file it cannot read is another exit.
wprof "$state/operating-profile.toml" 'schema_version = 1' 'mystery = 1' 'questions = true'
run -- launch-env; [[ $rc -eq 0 && "$out" == 'questions=1' ]] || miss "R19 other refusals are check's: rc=$rc $out"
wprof "$state/operating-profile.toml" 'not = = toml'
run -- launch-env; [[ $rc -eq 3 && "$out" != *$'\n'* ]] || miss "R19 an unreadable profile: rc=$rc $out"

# unused: the sources a session does not use.
wprof "$state/operating-profile.toml" 'schema_version = 1' 'unused = ["desk", "dashboard", "idea_scan", "loop"]'
run -- check "$state/operating-profile.toml"; [[ $rc -eq 0 ]] || miss "unused with its four names is accepted: rc=$rc $out"
wprof "$state/operating-profile.toml" 'schema_version = 1' 'unused = ["radio"]'
run -- check "$state/operating-profile.toml"; [[ $rc -ne 0 && "$out" == *'unused'*'radio'* ]] || miss "an unknown unused name is refused and named: rc=$rc $out"
wprof "$state/operating-profile.toml" 'schema_version = 1' 'unused = "desk"'
run -- check "$state/operating-profile.toml"; [[ $rc -ne 0 && "$out" == *'unused must be a list'* ]] || miss "unused that is not a list is refused: rc=$rc $out"

if [[ $fail -ne 0 ]]; then echo "FAIL"; exit 1; fi
echo "ok: director-profile reads the first-build profile, refuses what is not in it, and names every key it refuses"
