#!/usr/bin/env bash
# Prove the director plugin tree that wires the standing hook (standing loop S8,
# sim/design/director-standing-loop.md section 3 and slice row 8; director's S8 rulings recorded on
# aae-orc-rtz9w). Red first: until plugin/director exists every case below fails on an assertion.
#
# The tree, in the repo at plugin/director (hooks only: no skill, no .mcp.json, no settings file):
#   .claude-plugin/plugin.json   name "director", a version
#   hooks/hooks.json             two events, one script, each command quoting the plugin root:
#                                  UserPromptSubmit  "${CLAUDE_PLUGIN_ROOT}/scripts/standing-hook" --seen
#                                  SessionStart      "${CLAUDE_PLUGIN_ROOT}/scripts/standing-hook" --loop-line --seen
#   scripts/standing-hook        a symlink to skills/director/scripts/standing-hook: one source of truth
# `--seen` stamps $DIRECTOR_STATE/hook-seen and is the only way the hook writes it; `--loop-line` prints only the
# loop line, so a session start adds nothing when there is no tick. SessionStart passes both: a start that
# reached the hook proves the wiring before any prompt.
#
# Run conditions: every run is env -i with a scratch HOME and TMPDIR, no MARVEL_*, NATS_* or DIRECTOR_* variable
# beyond the scratch DIRECTOR_STATE, no write outside scratch. `claude plugin validate` reads the tree and runs no
# model call; it is skipped, with the reason, when claude is not on PATH. It writes only to HOME (scratch here) and,
# measured under a write-deny and network-deny sandbox profile with its controls, tries first-party telemetry
# unless the variables are set. This script sets all three, as measured: DISABLE_TELEMETRY,
# CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC and DISABLE_AUTOUPDATER.
#
# Usage: skills/director/scripts/verify-plugin-hooks.sh   Exit nonzero on any miss.
set -euo pipefail
export DIRECTOR_HOOK_SESSION=1  # the hook speaks only in the director session (standing-hook guard)

here="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
T="$here/plugin/director"
HOOK="$here/skills/director/scripts/standing-hook"
PY="$(command -v python3 || true)"
[[ -n "$PY" ]] || { echo "python3 not on PATH"; exit 2; }
pass=0; fail=0; skipped=0
ok()   { echo "PASS $1"; pass=$((pass+1)); }
bad()  { echo "FAIL $1${2:+ -- $2}"; fail=$((fail+1)); }
skip() { echo "SKIP $1"; skipped=$((skipped+1)); }

root="$(cd "$(mktemp -d "${TMPDIR:-/tmp}/verify-plugin.XXXXXX")" && pwd -P)"
trap 'rm -rf "$root"' EXIT
mkdir -p "$root/tmp" "$root/home" "$root/state"

WANT_PROMPT='"${CLAUDE_PLUGIN_ROOT}/scripts/standing-hook" --seen'
WANT_START='"${CLAUDE_PLUGIN_ROOT}/scripts/standing-hook" --loop-line --rules --seen'
WANT_PARTS=(); for k in 2 3 4 5 6; do WANT_PARTS+=("\"\${CLAUDE_PLUGIN_ROOT}/scripts/standing-hook\" --rules --part=$k"); done

# jq-free reader: pj <file> <python expression over d>
pj() { "$PY" -I -c 'import json,sys;d=json.load(open(sys.argv[1]));print(eval(sys.argv[2]))' "$1" "$2" 2>/dev/null; }

# --- names-standing-hook: the manifest and the hooks file --------------------------------------------------------
M="$T/.claude-plugin/plugin.json"; HJ="$T/hooks/hooks.json"
{ [[ -f "$M" ]] && [[ "$(pj "$M" 'd["name"]')" == director ]] && [[ -n "$(pj "$M" 'd["version"]')" ]]; } \
  && ok "the manifest names the plugin director and carries a version" || bad "manifest" "$M"
{ [[ -f "$HJ" ]] && [[ "$(pj "$HJ" 'sorted(d["hooks"])')" == "['SessionStart', 'UserPromptSubmit']" ]]; } \
  && ok "names-standing-hook: hooks.json wires exactly UserPromptSubmit and SessionStart" || bad "hooks.json events" "$(pj "$HJ" 'sorted(d["hooks"])' || true)"
[[ "$(pj "$HJ" 'd["hooks"]["UserPromptSubmit"][0]["hooks"][0]["command"]')" == "$WANT_PROMPT" ]] \
  && ok "UserPromptSubmit runs the plugin's standing-hook with --seen, the placeholder quoted" || bad "UserPromptSubmit command" "$(pj "$HJ" 'd["hooks"]["UserPromptSubmit"][0]["hooks"][0]["command"]' || true)"
[[ "$(pj "$HJ" '"\n".join(h["command"] for g in d["hooks"]["SessionStart"] for h in g["hooks"])')" == "$(printf '%s\n' "$WANT_START" "${WANT_PARTS[@]}")" ]] \
  && ok "SessionStart runs it with --loop-line --seen, the placeholder quoted" || bad "SessionStart command" "$(pj "$HJ" 'd["hooks"]["SessionStart"][0]["hooks"][0]["command"]' || true)"
[[ "$(pj "$HJ" '[len(g["hooks"]) for e in ("UserPromptSubmit","SessionStart") for g in d["hooks"][e]]')" == "[1, 1, 1, 1, 1, 1, 1]" ]] \
  && ok "one hook on each prompt, and six entries at session start" || bad "hook counts"

# --- the script is the real standing-hook -----------------------------------------------------------------------
{ [[ -L "$T/scripts/standing-hook" && -x "$T/scripts/standing-hook" ]] && [[ "$("$PY" -I -c 'import os,sys;print(os.path.realpath(sys.argv[1]))' "$T/scripts/standing-hook")" == "$("$PY" -I -c 'import os,sys;print(os.path.realpath(sys.argv[1]))' "$HOOK")" ]]; } \
  && ok "scripts/standing-hook is an executable link to skills/director/scripts/standing-hook" || bad "scripts/standing-hook link"

# --- hooks only ------------------------------------------------------------------------------------------------
got="$( [[ -d "$T" ]] && (cd "$T" && find . \( -type f -o -type l \) | LC_ALL=C sort | tr '\n' ' ') || true)"
[[ "$got" == "./.claude-plugin/plugin.json ./hooks/hooks.json ./scripts/standing-hook " ]] \
  && ok "the tree holds the manifest, hooks.json and the script and nothing else (no skill, no .mcp.json, no settings file)" || bad "tree contents" "[$got]"

# --- each command finds its script through the plugin root ------------------------------------------------------
run_cmd() { # run_cmd <name> <command> : the command as Claude Code runs it, plugin root set, scratch state
  local rc=0
  env -i HOME="$root/home" TMPDIR="$root/tmp" PATH="$(dirname "$PY"):/usr/bin:/bin" LANG=C DIRECTOR_HOOK_SESSION=1 CLAUDE_PLUGIN_ROOT="$T" DIRECTOR_STATE="$root/state" \
    DWS_TEST_CLOCK=1 DWS_NOW=2026-11-18T12:00:00Z sh -c "$2" >"$root/$1.out" 2>"$root/$1.err" </dev/null || rc=$?
  printf '%s' "$rc" >"$root/$1.rc"
}
rm -rf "$root/state"; mkdir -p "$root/state"
run_cmd prompt "$WANT_PROMPT"
{ [[ "$(cat "$root/prompt.rc")" == 0 ]] && [[ -s "$root/state/hook-seen" ]] && grep -q '^drain age: ' "$root/prompt.out"; } \
  && ok "the UserPromptSubmit command runs from the plugin root, prints the hook's text and stamps hook-seen" || bad "UserPromptSubmit run" "rc=$(cat "$root/prompt.rc") err=[$(head -c 200 "$root/prompt.err")]"
rm -rf "$root/state"; mkdir -p "$root/state"
run_cmd start "$WANT_START"
{ [[ "$(cat "$root/start.rc")" == 0 ]] && [[ -s "$root/state/hook-seen" ]] && [[ "$(cat "$root/start.out")" == "director rules: no rules text configured" ]]; } \
  && ok "the SessionStart command prints the one rules line with no tick and stamps hook-seen" || bad "SessionStart run" "rc=$(cat "$root/start.rc") out=[$(head -c 200 "$root/start.out")]"

# --- the rules text at session start, and only once when the launcher shows it --------------------------------
[[ "$(pj "$HJ" 'any("matcher" in g for g in d["hooks"]["SessionStart"])')" == False ]] \
  && ok "SessionStart has no matcher, so it also fires after a compaction" || bad "SessionStart matcher"
printf 'keep the lamp lit\n' >"$root/state/mine.md"
printf 'schema_version = 1\nrules_text = ["mine.md"]\n' >"$root/state/operating-profile.toml"
run_cmd rules "$WANT_START"
{ [[ "$(cat "$root/rules.rc")" == 0 ]] && grep -q 'keep the lamp lit' "$root/rules.out" && grep -q 'mine.md (1 lines, sha256 ' "$root/rules.out"; } \
  && ok "the SessionStart command shows the rules text with its count and sha256" || bad "rules at start" "[$(head -c 300 "$root/rules.out") $(head -c 200 "$root/rules.err")]"
run_cmd twice "DIRECTOR_RULES_HOOK=launcher $WANT_START"
{ [[ "$(cat "$root/twice.rc")" == 0 ]] && ! grep -q 'director rules' "$root/twice.out"; } \
  && ok "the plugin shows no rules when the launcher's hook does" || bad "double print" "[$(head -c 300 "$root/twice.out")]"
run_cmd launcher "DIRECTOR_RULES_HOOK=launcher \"\${CLAUDE_PLUGIN_ROOT}/scripts/standing-hook\" --rules --from-launcher"
{ [[ "$(cat "$root/launcher.rc")" == 0 ]] && [[ "$(grep -c 'keep the lamp lit' "$root/launcher.out")" == 1 ]]; } \
  && ok "the launcher's hook command shows them once" || bad "launcher command" "[$(head -c 300 "$root/launcher.out") $(head -c 200 "$root/launcher.err")]"

for i in $(seq 1 300); do printf 'an invented rule line number %04d of a long file\n' "$i"; done >"$root/state/mine.md"
run_cmd part2 "${WANT_PARTS[0]}"
{ [[ "$(cat "$root/part2.rc")" == 0 ]] && grep -q '^director rules: part 2 of 2' "$root/part2.out" && grep -q 'number 0300' "$root/part2.out"; } \
  && ok "the second entry prints the second part" || bad "part 2" "[$(head -c 300 "$root/part2.out") $(head -c 200 "$root/part2.err")]"
run_cmd twice2 "DIRECTOR_RULES_HOOK=launcher ${WANT_PARTS[0]}"
{ [[ "$(cat "$root/twice2.rc")" == 0 ]] && [[ ! -s "$root/twice2.out" ]]; } \
  && ok "the plugin's later parts stay quiet when the launcher shows the rules" || bad "double print of part 2"
run_cmd seat "DIRECTOR_HOOK_SESSION= $WANT_START"
{ [[ "$(cat "$root/seat.rc")" == 0 ]] && [[ ! -s "$root/seat.out" ]]; } \
  && ok "a session not marked as the director's is shown no rules" || bad "rules outside a director session" "[$(head -c 300 "$root/seat.out")]"

# --- claude plugin validate, no model call ----------------------------------------------------------------------
CL="$(command -v claude || true)"
if [[ -z "$CL" ]]; then
  skip "claude plugin validate: claude is not on PATH"
else
  rc=0
  env -i HOME="$root/home" TMPDIR="$root/tmp" PATH="$(dirname "$CL"):/usr/bin:/bin" LANG=C \
    DISABLE_TELEMETRY=1 CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1 DISABLE_AUTOUPDATER=1 \
    "$CL" plugin validate "$T" --json >"$root/validate.json" 2>"$root/validate.err" || rc=$?
  [[ "$rc" == 0 ]] && ok "claude plugin validate exits 0 on the tree" || bad "claude plugin validate exit" "rc=$rc $(head -c 200 "$root/validate.err") $(head -c 200 "$root/validate.json")"
  [[ "$(pj "$root/validate.json" 'd["success"] and not d["manifest"]["errors"]')" == True ]] \
    && ok "validate reports success and no manifest error" || bad "validate success"
  [[ "$(pj "$root/validate.json" 'sorted((h["event"],h["command"]) for h in d["provides"]["hooks"])')" == "$("$PY" -I -c 'import sys;print(sorted([("SessionStart",c) for c in sys.argv[2:]]+[("UserPromptSubmit",sys.argv[1])]))' "$WANT_PROMPT" "$WANT_START" "${WANT_PARTS[@]}")" ]] \
    && ok "validate finds both hooks, with the commands pinned above" || bad "validate provides.hooks" "$(pj "$root/validate.json" 'd["provides"]["hooks"]' || true)"
  [[ "$(pj "$root/validate.json" 'sum(len(c["errors"])+len(c["warnings"]) for c in d["contents"] if c["type"]=="hooks")')" == 0 ]] \
    && ok "validate has no error or warning on the hooks file" || bad "validate hooks warnings"
fi

echo "$pass passed, $fail failed, $skipped skipped"
[[ $fail -eq 0 ]]
