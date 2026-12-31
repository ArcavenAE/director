#!/usr/bin/env bash
# Prove director-session, the installed launcher for a hand-started director
# session (the ID-A launcher promoted out of probe/).
#
# Broker-free: claude and the shim are stubs, nothing connects. The stub claude
# records its argv, one word per line, and the directory it ran from.
#
# Covered:
#  - own-config mode (--own-config ID): the launcher's own strict MCP config, a
#    distinct agent id per launch, the id class refused when wrong, a missing
#    shim named before claude starts;
#  - the orc-root refusal, now opt-in with --require-orc-root (aae-orc-skw0b):
#    refuses every other directory, and without the flag a plain directory runs;
#  - default mode: claude runs on the user's own config, and the channel flag's
#    server name is looked up, keys only, from the top-level mcpServers and the
#    current directory's project mcpServers in the user's Claude config;
#    none or several director-shaped names stop the launch and name what was
#    found; no value of any server entry reaches the output;
#  - the channel flag: absent unless asked, exactly one when asked, announced,
#    one prompt notice, never answered; --receiver refuses with no terminal.
#
# Usage: skills/director/scripts/verify-director-session.sh   Exit nonzero on any miss.
#        DIRECTOR_SESSION=<path> to test another copy.
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
SESSION="${DIRECTOR_SESSION:-$here/director-session}"
[[ -x "$SESSION" ]] || { echo "director-session not executable at $SESSION"; exit 2; }
command -v jq >/dev/null 2>&1 || { echo "jq not on PATH"; exit 2; }
command -v python3 >/dev/null 2>&1 || { echo "python3 not on PATH (the terminal case needs a pty)"; exit 2; }

work="$(cd "$(mktemp -d "${TMPDIR:-/tmp}/director-session-verify.XXXXXX")" && pwd -P)"
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/bin" "$work/state"
# The launcher reads the operating profile, so no case may reach a real one or a shell's own levers.
export DIRECTOR_STATE="$work/state"
unset DIRECTOR_PROFILE DIRECTOR_LEVERS_SET DIRECTOR_AUTO_COMPACT_WINDOW DIRECTOR_AUTO_COMPACT_SET DIRECTOR_CUE_HOLD_SECONDS DIRECTOR_CUE_STRICT DIRECTOR_QUESTIONS
marker="$work/claude-ran"
argvf="$work/claude-argv"
envf="$work/claude-natsurl"
hookf="$work/claude-hookmark"
pwf="$work/claude-presencewatch"
cwf="$work/claude-compactwindow"
cmf="$work/claude-compactmark"
levf="$work/claude-levers"
levmf="$work/claude-levermark"
# A stub harness records its argv, one word per line, and where it ran. It is
# written with printf, not a here-document, which bash 3.2 puts in a file under /tmp.
mkstub() {
  printf '%s\n' '#!/usr/bin/env bash' "pwd -P >\"$marker\"" "printf '%s\\n' \"\$@\" >\"$argvf\"" "printf '%s' \"\$NATS_URL\" >\"$envf\"" "printf '%s' \"\${DIRECTOR_HOOK_SESSION-unset}\" >\"$hookf\"" "printf '%s' \"\${DIRECTOR_PRESENCE_WATCH-unset}\" >\"$pwf\"" "printf '%s' \"\${CLAUDE_CODE_AUTO_COMPACT_WINDOW-unset}\" >\"$cwf\"" "printf '%s' \"\${DIRECTOR_AUTO_COMPACT_SET-}\" >\"$cmf\"" "printf '%s|%s|%s' \"\${DIRECTOR_CUE_HOLD_SECONDS-unset}\" \"\${DIRECTOR_CUE_STRICT-unset}\" \"\${DIRECTOR_QUESTIONS-unset}\" >\"$levf\"" "printf '%s' \"\${DIRECTOR_LEVERS_SET-}\" >\"$levmf\"" "printf '%s' \"\${DIRECTOR_LOGIN_EXPIRY_CMD-unset}\" >\"$work/claude-lecmd\"" >"$work/bin/$1"
}
mkstub claude
chmod +x "$work/bin/claude"
printf '#!/bin/sh\n' >"$work/shim"
chmod +x "$work/shim"

fail=0
miss() { echo "MISS: $*"; fail=1; }

# run <dir> [env...] -- [launcher args...]: launch from dir with stdin from
# /dev/null; sets rc, out (stdout and stderr), ran (marker contents or ""), and
# argv (claude's words, one per line, or "").
run() {
  local dir="$1"; shift
  local envs=()
  while [[ $# -gt 0 && "$1" != "--" ]]; do envs+=("$1"); shift; done
  shift
  rm -f "$marker" "$argvf" "$envf" "$hookf" "$pwf" "$cwf" "$cmf" "$levf" "$levmf"
  set +e
  out="$(cd "$dir" && env ${envs[@]+"${envs[@]}"} PATH="$work/bin:$PATH" DIRECTOR_SHIM_BIN="$work/shim" "$SESSION" "$@" 2>&1 </dev/null)"
  rc=$?
  set -e
  ran=""; argv=""; seen_url=""
  if [[ -f "$marker" ]]; then ran="$(<"$marker")"; fi
  if [[ -f "$argvf" ]]; then argv="$(<"$argvf")"; fi
  if [[ -f "$envf" ]]; then seen_url="$(<"$envf")"; fi
  hookmark=""; if [[ -f "$hookf" ]]; then hookmark="$(<"$hookf")"; fi
  pwmark=""; if [[ -f "$pwf" ]]; then pwmark="$(<"$pwf")"; fi
  window=""; if [[ -f "$cwf" ]]; then window="$(<"$cwf")"; fi
  compactmark=""; if [[ -f "$cmf" ]]; then compactmark="$(<"$cmf")"; fi
}

# runtty: the same, with a pty as stdin and stdout, so the terminal check sees
# one. TTYMODE=nostdin or nostdout points one of the two at /dev/null inside the
# pty, so each half of the check is pinned on its own. The pty is driven by
# pty.fork and a read loop that ends on EOF or EIO: pty.spawn blocks forever on
# macOS's stock python3 3.9, where the master returns b"" at EOF instead of
# raising EIO. The same loop runs on Linux.
PTY_PY='import os, pty, sys
pid, fd = pty.fork()
if pid == 0:
    m = os.environ.get("TTYMODE", "both")
    if m == "nostdin":
        os.dup2(os.open("/dev/null", os.O_RDONLY), 0)
    if m == "nostdout":
        os.dup2(os.open("/dev/null", os.O_WRONLY), 1)
    os.execv(sys.argv[1], sys.argv[1:])
while True:
    try:
        d = os.read(fd, 4096)
    except OSError:
        break
    if not d:
        break
    sys.stdout.buffer.write(d)
    sys.stdout.buffer.flush()
_, st = os.waitpid(pid, 0)
sys.exit(os.WEXITSTATUS(st) if os.WIFEXITED(st) else 128 + os.WTERMSIG(st))'
runtty() {
  local dir="$1"; shift
  local envs=()
  while [[ $# -gt 0 && "$1" != "--" ]]; do envs+=("$1"); shift; done
  shift
  rm -f "$marker" "$argvf" "$cwf" "$levf"
  set +e
  out="$(cd "$dir" && env ${envs[@]+"${envs[@]}"} PATH="$work/bin:$PATH" DIRECTOR_SHIM_BIN="$work/shim" \
    python3 -c "$PTY_PY" "$SESSION" "$@" 2>&1)"
  rc=$?
  set -e
  ran=""; argv=""
  if [[ -f "$marker" ]]; then ran="$(<"$marker")"; fi
  if [[ -f "$argvf" ]]; then argv="$(<"$argvf")"; fi
}

# seen: what the last launch gave the harness, as window then hold|strict|questions.
seen() {
  local w=none l=none
  if [[ -f "$cwf" ]]; then w="$(<"$cwf")"; fi
  if [[ -f "$levf" ]]; then l="$(<"$levf")"; fi
  printf '%s %s' "$w" "$l"
}

count() { printf '%s\n' "$argv" | grep -c -x -- "$1" || true; }

orc="$work/orc"
mkdir -p "$orc/sub/deeper" "$work/plain" "$work/claudeonly" "$work/reposonly"
: >"$orc/CLAUDE.md"; : >"$orc/repos.yaml"
: >"$work/claudeonly/CLAUDE.md"
: >"$work/reposonly/repos.yaml"

# ---- own-config mode: the probe launcher's behavior ----

# Positive control: the orc root launches, with the launcher's own strict config.
run "$orc" X=1 -- --own-config seat-a --require-orc-root
[[ $rc -eq 0 && -n "$ran" ]] || miss "own-config at the orc root: rc=$rc ran='$ran' out=$out"
[[ "$(count --strict-mcp-config)" == 1 ]] || miss "own-config: want exactly one --strict-mcp-config: $argv"
[[ "$argv" == *'"DIRECTOR_AGENT_ID":"seat-a"'* ]] || miss "own-config: the id is not in the MCP config: $argv"

# Two launches get two distinct ids.
run "$orc" X=1 -- --own-config seat-b --require-orc-root
[[ "$argv" == *'"DIRECTOR_AGENT_ID":"seat-b"'* && "$argv" != *'"DIRECTOR_AGENT_ID":"seat-a"'* ]] || miss "own-config: second launch does not carry its own id: $argv"

# The id class is refused, not rewritten (R-76), and claude does not start.
run "$orc" X=1 -- --own-config 'bad id' --require-orc-root
[[ $rc -ne 0 && -z "$ran" && "$out" == *"R-76"* ]] || miss "own-config: bad id rc=$rc ran='$ran' out=$out"

# Arguments after the id pass through to claude.
run "$orc" X=1 -- --own-config seat-a --require-orc-root --resume seat-a
[[ "$(count --resume)" == 1 && "$(count seat-a)" -ge 1 ]] || miss "own-config: --resume seat-a not passed through: $argv"

# A missing shim is named, and the harness never starts.
rc=0; rm -f "$marker"
out="$(cd "$orc" && env X=1 PATH="$work/bin:$PATH" DIRECTOR_SHIM_BIN="$work/nope" "$SESSION" --own-config seat-a 2>&1 </dev/null)" || rc=$?
[[ $rc -ne 0 && ! -f "$marker" && "$out" == *"shim binary not found"* ]] || miss "own-config: missing shim rc=$rc out=$out"

# ---- the orc-root refusal, opt-in ----

# A subdirectory of the orc is refused: a seat started there does not load the
# orc's skills or settings and is limited to the subtree. The refusal names the
# root to cd to.
for sub in "$orc/sub" "$orc/sub/deeper"; do
  run "$sub" X=1 -- --own-config seat-a --require-orc-root
  [[ $rc -ne 0 && -z "$ran" ]] || miss "orc subdirectory $sub: rc=$rc ran='$ran'"
  [[ "$out" == *"$orc"* ]] || miss "orc subdirectory $sub: refusal does not name the root $orc: $out"
done

# Refusals: no marker, one marker, the other marker.
for d in plain claudeonly reposonly; do
  run "$work/$d" X=1 -- --own-config seat-a --require-orc-root
  [[ $rc -ne 0 ]] || miss "$d: rc=0, want a refusal"
  [[ -z "$ran" ]] || miss "$d: claude ran from $ran"
  [[ "$out" == *"CLAUDE.md"* && "$out" == *"repos.yaml"* ]] || miss "$d: refusal does not name what is required: $out"
  [[ "$out" == *"refusing"* ]] || miss "$d: refusal does not say it refused: $out"
done

# A symlink into a subdirectory of the orc: the logical path has no root above
# it, the physical one does. The refusal names the root.
ln -s "$orc/sub" "$work/linksub"
run "$work/linksub" X=1 -- --own-config seat-a --require-orc-root
[[ $rc -ne 0 && -z "$ran" ]] || miss "symlink to a subdirectory: rc=$rc ran='$ran'"
[[ "$out" == *"$orc"* ]] || miss "symlink to a subdirectory: refusal does not name the root $orc: $out"

# A symlink to the orc root itself holds both markers through the link, so it is
# a launch from the root, as for aq and ax.
ln -s "$orc" "$work/linkroot"
run "$work/linkroot" X=1 -- --own-config seat-a --require-orc-root
[[ $rc -eq 0 && -n "$ran" ]] || miss "symlink to the root: rc=$rc ran='$ran' out=$out"

# ORC_ROOT does not rescue a wrong cwd: the seat's context comes from cwd.
run "$work/plain" ORC_ROOT="$orc" -- --own-config seat-a --require-orc-root
[[ $rc -ne 0 && -z "$ran" ]] || miss "ORC_ROOT set, wrong cwd: rc=$rc ran='$ran'"

# Without the flag the check is off, so a plain directory launches (a newcomer's
# checkout holds neither marker).
run "$work/plain" X=1 -- --own-config seat-a
[[ $rc -eq 0 && -n "$ran" ]] || miss "no --require-orc-root, plain directory: rc=$rc ran='$ran' out=$out"

# ---- default mode: the user's own config, the server name looked up ----

mkcfg() { printf '%s\n' "$1" >"$work/claude.json"; }
SECRET="tok-SECRET-4242"
cfgenv=(DIRECTOR_CLAUDE_JSON="$work/claude.json")

# Top-level server, named director-mcp. Its env holds a fixture secret that must
# never reach the output.
mkcfg '{"mcpServers":{"director-mcp":{"command":"x","env":{"DIRECTOR_AGENT_ID":"op","TOKEN":"'$SECRET'"}},"other":{"command":"y"}}}'
run "$work/plain" "${cfgenv[@]}" -- --channel
[[ $rc -eq 0 && -n "$ran" ]] || miss "lookup, top-level: rc=$rc out=$out"
[[ "$(count --dangerously-load-development-channels)" == 1 && "$(count server:director-mcp)" == 1 ]] || miss "lookup, top-level: want one channel flag naming director-mcp: $argv"
[[ "$out" != *"$SECRET"* && "$argv" != *"$SECRET"* ]] || miss "lookup: a server entry's value reached the output"
[[ "$(count --strict-mcp-config)" == 0 && "$(count --mcp-config)" == 0 ]] || miss "default mode must run on the user's config, not its own: $argv"

# Project-scoped: the server lives under projects["<cwd>"].mcpServers, not at the top.
pp="$(cd "$work/plain" && pwd -P)"
mkcfg '{"mcpServers":{},"projects":{"'"$pp"'":{"mcpServers":{"director":{"command":"x","env":{"TOKEN":"'$SECRET'"}}}},"/elsewhere":{"mcpServers":{"director-other":{}}}}}'
run "$work/plain" "${cfgenv[@]}" -- --channel
[[ "$(count server:director)" == 1 ]] || miss "lookup, project-scoped: want server:director: $argv out=$out"
[[ "$out" != *"$SECRET"* ]] || miss "lookup, project-scoped: a value reached the output"

# A project entry for a different directory is not read.
mkcfg '{"projects":{"/elsewhere":{"mcpServers":{"director":{}}}}}'
run "$work/plain" "${cfgenv[@]}" -- --channel
[[ $rc -ne 0 && -z "$ran" && "$out" == *"no director"* ]] || miss "lookup, other project only: rc=$rc ran='$ran' out=$out"

# None found: stop, say so, claude never starts.
mkcfg '{"mcpServers":{"other":{"command":"y"}}}'
run "$work/plain" "${cfgenv[@]}" -- --channel
[[ $rc -ne 0 && -z "$ran" && "$out" == *"no director"* ]] || miss "lookup, none: rc=$rc ran='$ran' out=$out"

# More than one: stop and name each, never guess.
mkcfg '{"mcpServers":{"director":{},"director-mcp":{}}}'
run "$work/plain" "${cfgenv[@]}" -- --channel
[[ $rc -ne 0 && -z "$ran" && "$out" == *"director-mcp"* && "$out" == *"director"* && "$out" == *"more than one"* ]] || miss "lookup, two: rc=$rc ran='$ran' out=$out"

# The same name at both scopes is one server, not two.
mkcfg '{"mcpServers":{"director-mcp":{}},"projects":{"'"$pp"'":{"mcpServers":{"director-mcp":{}}}}}'
run "$work/plain" "${cfgenv[@]}" -- --channel
[[ $rc -eq 0 && "$(count server:director-mcp)" == 1 ]] || miss "lookup, same name at both scopes: rc=$rc argv=$argv out=$out"

# A value that is not an object makes jq quote part of it in its own error; that
# text must never reach the output, whatever the config holds.
SHORT="s3cr3t-9"   # jq quotes at most 10 characters of the value, so the fixture must fit
mkcfg '{"mcpServers":"'$SHORT'"}'
run "$work/plain" "${cfgenv[@]}" -- --channel
[[ $rc -ne 0 && -z "$ran" && "$out" != *"$SHORT"* ]] || miss "lookup, mcpServers is not an object: rc=$rc ran='$ran' out=$out"

# No config file at all: named, claude never starts.
run "$work/plain" DIRECTOR_CLAUDE_JSON="$work/absent.json" -- --channel
[[ $rc -ne 0 && -z "$ran" && "$out" == *"absent.json"* ]] || miss "lookup, no config file: rc=$rc ran='$ran' out=$out"

# ---- the channel flag ----

mkcfg '{"mcpServers":{"director-mcp":{}}}'

# Absent unless asked: no flag in the argv, and no lookup is needed to start.
run "$work/plain" "${cfgenv[@]}" -- --resume director
[[ $rc -eq 0 && "$(count --dangerously-load-development-channels)" == 0 && "$(count --resume)" == 1 ]] || miss "no channel flag requested: rc=$rc argv=$argv"
run "$work/plain" DIRECTOR_CLAUDE_JSON="$work/absent.json" --
[[ $rc -eq 0 && -n "$ran" ]] || miss "no channel flag requested and no config: the launch must not need a lookup: rc=$rc out=$out"

# Asked explicitly: exactly one, announced, with the one-prompt notice, and the
# launcher says it does not answer it.
run "$work/plain" "${cfgenv[@]}" -- --channel
[[ "$out" == *"channel flag ON"* && "$out" == *"one"* && "$out" == *"prompt"* && "$out" == *"does not answer"* ]] || miss "--channel: not announced with the prompt notice: $out"

# --receiver with no terminal is refused, and claude never starts.
run "$work/plain" "${cfgenv[@]}" -- --receiver
[[ $rc -ne 0 && -z "$ran" && "$out" == *"terminal"* ]] || miss "--receiver, no terminal: rc=$rc ran='$ran' out=$out"

# Each half of the terminal check is pinned on its own: a terminal on stdout but
# not stdin is refused, and so is one on stdin but not stdout.
runtty "$work/plain" "${cfgenv[@]}" TTYMODE=nostdin -- --receiver
[[ $rc -ne 0 && -z "$ran" ]] || miss "--receiver, no stdin terminal: rc=$rc ran='$ran' out=$out"
runtty "$work/plain" "${cfgenv[@]}" TTYMODE=nostdout -- --receiver
[[ $rc -ne 0 && -z "$ran" ]] || miss "--receiver, no stdout terminal: rc=$rc ran='$ran' out=$out"

# --receiver with a terminal turns the flag on, announces it, and starts.
runtty "$work/plain" "${cfgenv[@]}" -- --receiver
[[ $rc -eq 0 && -n "$ran" ]] || miss "--receiver, terminal: rc=$rc out=$out"
[[ "$(count --dangerously-load-development-channels)" == 1 && "$(count server:director-mcp)" == 1 ]] || miss "--receiver, terminal: want one channel flag: $argv"
[[ "$out" == *"channel flag ON"* && "$out" == *"does not answer"* ]] || miss "--receiver, terminal: not announced: $out"

# In own-config mode the server is the launcher's own, named director, and the
# shim gets DIRECTOR_CUE=1 so the cue fires.
runtty "$work/plain" X=1 -- --own-config seat-a --receiver
[[ "$(count server:director)" == 1 && "$argv" == *'"DIRECTOR_CUE":"1"'* ]] || miss "own-config receiver: want server:director and DIRECTOR_CUE=1: $argv"

# The launchers never answer the prompt: no keystroke tool in the session launcher, in
# cast-launch.sh or in claude-bedrock-launch. The one exception is sim/twin/dismiss-devch
# (aae-orc-d3rel, route R4; the operator's ruling of 2026-11-09): a separate file the cast
# launcher starts for a cue seat, which may send one key to the dev-channels prompt and
# nothing else. It is checked below to use tmux send-keys and no other tool, and never Enter.
names_keystroke_tool() { grep -q -E 'send-keys|expect |xdotool|osascript|yes \|' "$1"; }
twin="$here/../../../sim/twin"
for f in "$SESSION" "$twin/cast-launch.sh" "$twin/claude-bedrock-launch"; do
  [[ -f "$f" ]] || continue
  if names_keystroke_tool "$f"; then miss "the launcher source $f names a way to answer a prompt"; fi
done
# The check itself fires: a file that names the tool is caught.
printf '%s\n' 'tmux send-keys -t "$pane" 1' > "$work/keystroke-probe"
names_keystroke_tool "$work/keystroke-probe" || miss "the keystroke scan does not catch send-keys"
if [[ -f "$twin/dismiss-devch" ]]; then
  grep -q 'send-keys' "$twin/dismiss-devch" || miss "dismiss-devch does not send its key with tmux send-keys"
  if grep -q -E 'xdotool|osascript|expect |yes \|' "$twin/dismiss-devch"; then miss "dismiss-devch names a keystroke tool other than tmux send-keys"; fi
  # The dialog is answered with Enter alone: the one key is PRESS_KEY = "Enter", and no double-quoted C-m, C-j, KPEnter or the digit 1 appears.
  devch_key_rule_holds() { grep -q -E '^PRESS_KEY = "Enter"$' "$1" && ! grep -q -E '"(C-m|C-j|KPEnter|1)"' "$1"; }
  devch_key_rule_holds "$twin/dismiss-devch" || miss "dismiss-devch does not name Enter as its one key, or it names another key"
  # The check itself fires: a copy that names the digit, or C-m, is caught.
  for badkey in '"1"' '"C-m"'; do
    sed "s/^PRESS_KEY = .*/PRESS_KEY = $badkey/" "$twin/dismiss-devch" > "$work/devch-badkey"
    if devch_key_rule_holds "$work/devch-badkey"; then miss "the dismiss-devch key check does not catch PRESS_KEY = $badkey"; fi
  done
  # The refusal clause fires alone: PRESS_KEY stays "Enter" and another line presses C-m.
  { cat "$twin/dismiss-devch"; printf '%s\n' 'pane.press("C-m")'; } > "$work/devch-extrakey"
  if devch_key_rule_holds "$work/devch-extrakey"; then miss "the dismiss-devch key check does not catch a second key line pane.press(\"C-m\")"; fi
fi

# ---- marvel-role mode (director#461): a marvel role's own command, no role library ----

# A stub codex records its argv the same way claude does.
mkstub codex
chmod +x "$work/bin/codex"
# The caller's own marvel and director env must not leak into these cases.
unset_seat=(-u DIRECTOR_AGENT_ID -u DIRECTOR_TEAM -u DIRECTOR_WORKSPACE -u MARVEL_SESSION -u MARVEL_TEAM
  -u MARVEL_WORKSPACE -u DIRECTOR_CUE -u MARVEL_FIRST_PROMPT -u DIRECTOR_CLUSTER -u NATS_URL
  -u DIRECTOR_NATS_USER -u DIRECTOR_NATS_PASS -u DIRECTOR_NATS_CREDS -u MARVEL_BUS_STATE)
seat_a=(DIRECTOR_AGENT_ID=demo-supervisor-g1-0 DIRECTOR_TEAM=demo DIRECTOR_WORKSPACE=first)

# Positive control: the seat starts under the shim named in its own env, with a
# strict config of the launcher's own and no channel flag.
run "$work/plain" "${unset_seat[@]}" "${seat_a[@]}" -- --marvel-role
[[ $rc -eq 0 && -n "$ran" ]] || miss "marvel-role: rc=$rc out=$out"
[[ "$(count --strict-mcp-config)" == 1 && "$argv" == *'"DIRECTOR_AGENT_ID":"demo-supervisor-g1-0"'* ]] || miss "marvel-role: id not in the config: $argv"
[[ "$argv" == *'"DIRECTOR_TEAM":"demo"'* && "$argv" == *'"DIRECTOR_WORKSPACE":"first"'* ]] || miss "marvel-role: team or workspace not in the config: $argv"
[[ "$(count --dangerously-load-development-channels)" == 0 && "$argv" != *DIRECTOR_CUE* ]] || miss "marvel-role: a cue with no request: $argv"

# Two seats from one manifest get two ids.
run "$work/plain" "${unset_seat[@]}" DIRECTOR_AGENT_ID=demo-worker-g1-0 DIRECTOR_TEAM=demo DIRECTOR_WORKSPACE=first -- --marvel-role
[[ "$argv" == *'"DIRECTOR_AGENT_ID":"demo-worker-g1-0"'* && "$argv" != *demo-supervisor* ]] || miss "marvel-role: the second seat does not carry its own id: $argv"

# marvel's own names stand in for the director ones.
run "$work/plain" "${unset_seat[@]}" MARVEL_SESSION=demo-worker-g1-1 MARVEL_TEAM=demo MARVEL_WORKSPACE=first -- --marvel-role
[[ $rc -eq 0 && "$argv" == *'"DIRECTOR_AGENT_ID":"demo-worker-g1-1"'* ]] || miss "marvel-role: MARVEL_SESSION not used: rc=$rc $argv"

# The role's own prompt is the first message, and the harness args pass through.
run "$work/plain" "${unset_seat[@]}" "${seat_a[@]}" "MARVEL_FIRST_PROMPT=You answer on the bus." -- --marvel-role --model sonnet
last="$(printf '%s\n' "$argv" | tail -1)"
[[ "$last" == "You answer on the bus." && "$(count --model)" == 1 ]] || miss "marvel-role: brief or passthrough wrong: $argv"
run "$work/plain" "${unset_seat[@]}" "${seat_a[@]}" -- --marvel-role
[[ "$(printf '%s\n' "$argv" | tail -1)" != *"answer"* ]] || miss "marvel-role: a brief with no prompt set: $argv"

# No cue unless asked: --channel and DIRECTOR_CUE=1 each give exactly one flag,
# the shim gets DIRECTOR_CUE=1, it is announced, and the prompt is not answered.
for ask in "--channel" "env"; do
  if [[ "$ask" == env ]]; then
    run "$work/plain" "${unset_seat[@]}" "${seat_a[@]}" DIRECTOR_CUE=1 -- --marvel-role
  else
    run "$work/plain" "${unset_seat[@]}" "${seat_a[@]}" -- --marvel-role --channel
  fi
  [[ "$(count --dangerously-load-development-channels)" == 1 && "$(count server:director)" == 1 && "$argv" == *'"DIRECTOR_CUE":"1"'* ]] || miss "marvel-role cue ($ask): want one flag and DIRECTOR_CUE=1: $argv"
  [[ "$out" == *"channel flag ON"* && "$out" == *"does not answer"* ]] || miss "marvel-role cue ($ask): not announced: $out"
done

# --receiver with a terminal carries the cue once and names the prompt; with no
# terminal it is one line and the harness never starts.
runtty "$work/plain" "${unset_seat[@]}" "${seat_a[@]}" -- --marvel-role --receiver
[[ $rc -eq 0 && "$(count --dangerously-load-development-channels)" == 1 && "$out" == *"channel flag ON"* && "$out" == *"prompt"* ]] || miss "marvel-role receiver, terminal: rc=$rc $out"
run "$work/plain" "${unset_seat[@]}" "${seat_a[@]}" -- --marvel-role --receiver
[[ $rc -ne 0 && -z "$ran" && "$(printf '%s\n' "$out" | wc -l | tr -d ' ')" == 1 && "$out" == *"terminal"* ]] || miss "marvel-role receiver, no terminal: rc=$rc ran='$ran' out=$out"

# A missing shim is one line naming the install command, and the harness never starts.
rc=0; rm -f "$marker"
out="$(cd "$work/plain" && env "${unset_seat[@]}" "${seat_a[@]}" PATH="$work/bin:$PATH" DIRECTOR_SHIM_BIN="$work/nope" "$SESSION" --marvel-role 2>&1 </dev/null)" || rc=$?
[[ $rc -ne 0 && ! -f "$marker" && "$(printf '%s\n' "$out" | wc -l | tr -d ' ')" == 1 && "$out" == *"build-director-mcp"* ]] || miss "marvel-role: missing shim rc=$rc out=$out"

# A missing identity names the variable; a wrong class is refused (R-76); neither starts the harness.
run "$work/plain" "${unset_seat[@]}" DIRECTOR_TEAM=demo DIRECTOR_WORKSPACE=first -- --marvel-role
[[ $rc -ne 0 && -z "$ran" && "$out" == *"DIRECTOR_AGENT_ID"* ]] || miss "marvel-role: no id: rc=$rc out=$out"
run "$work/plain" "${unset_seat[@]}" 'DIRECTOR_AGENT_ID=bad id' DIRECTOR_TEAM=demo DIRECTOR_WORKSPACE=first -- --marvel-role
[[ $rc -ne 0 && -z "$ran" && "$out" == *"R-76"* ]] || miss "marvel-role: bad id: rc=$rc out=$out"

# The bus password never reaches the command line.
run "$work/plain" "${unset_seat[@]}" "${seat_a[@]}" DIRECTOR_NATS_PASS=hunter2-sentinel DIRECTOR_NATS_USER=u-sentinel -- --marvel-role
[[ $rc -eq 0 && "$argv" != *hunter2-sentinel* && "$argv" != *u-sentinel* ]] || miss "marvel-role: a bus credential reached argv: $argv"

# A NATS_URL with an @ anywhere never goes on argv or into the output. It is left
# out of the MCP config, the launcher says so in one line without showing it, and the
# shim gets it from the environment: the stub harness records the NATS_URL it was
# launched with, which must be the URL unchanged. Nothing is parsed, so every form
# is covered: userinfo, a server list, an @ in the path, query or fragment, a raw
# / ? or # in a password, a password of digits, a leading space, tls://. Fixture
# URLs only. Under codex the name is forwarded with env_vars.
env_case() { # <url> <fragment of the credential that must not appear>
  local url="$1" frag="$2" form
  for form in claude codex own; do
    case "$form" in
      claude) run "$work/plain" "${unset_seat[@]}" "${seat_a[@]}" "NATS_URL=$url" -- --marvel-role;;
      codex)  run "$work/plain" "${unset_seat[@]}" "${seat_a[@]}" "NATS_URL=$url" -- --marvel-role --harness codex;;
      own)    run "$work/plain" "${unset_seat[@]}" "NATS_URL=$url" -- --own-config seat-a;;
    esac
    if [[ $rc -ne 0 || -z "$ran" ]]; then miss "NATS_URL '$url' ($form): did not start: rc=$rc out=$out"; fi
    if [[ "$argv" == *"$frag"* || "$out" == *"$frag"* ]]; then miss "NATS_URL '$url' ($form): the credential reached argv or the output: $argv / $out"; fi
    if [[ "$argv" == *"127.0.0."* || "$out" == *"127.0.0."* || "$argv" == *'"NATS_URL":'* || "$argv" == *'NATS_URL="'* ]]; then miss "NATS_URL '$url' ($form): the URL or its key is on argv or in the output: $argv / $out"; fi
    if [[ "$seen_url" != "$url" ]]; then miss "NATS_URL '$url' ($form): the shim's environment did not get the URL unchanged: '$seen_url'"; fi
    if [[ "$out" != *"not put on the command line"* ]]; then miss "NATS_URL '$url' ($form): no one-line notice: $out"; fi
    if [[ "$form" == codex && "$argv" != *'env_vars=["NATS_URL"]'* ]]; then miss "NATS_URL '$url' (codex): NATS_URL is not forwarded by name: $argv"; fi
    if grep -r -l -F --exclude=claude-natsurl -e "$frag" "$work" >/dev/null 2>&1; then miss "NATS_URL '$url' ($form): the credential reached a file under the scratch dir"; fi
  done
}
env_case 'nats://u:p@127.0.0.1:1' 'u:p'
env_case 'nats://u:p@ss@127.0.0.1:1' 'ss@'
env_case 'nats://u:p@127.0.0.1:1,nats://u:p@127.0.0.2:1' 'u:p'
env_case 'nats://127.0.0.1:1,nats://u:p@127.0.0.2:1' 'u:p'
env_case 'u:p@127.0.0.1:1,u:p@127.0.0.2:1' 'u:p'
env_case 'nats://127.0.0.1:1/p@th' 'p@th'
env_case 'nats://u:p@127.0.0.1:1/p@th?q=a@b' 'u:p'
env_case 'nats://127.0.0.1:1#fr@g' 'fr@g'
env_case 'nats://u:p@127.0.0.1:1#fr@g' 'u:p'
env_case 'nats://u-s:pw/s@127.0.0.1:1' 'u-s'
env_case 'nats://u-s:pw?s@127.0.0.1:1' 'u-s'
env_case 'nats://u-s:pw#s@127.0.0.1:1' 'u-s'
env_case 'nats://u:123/x@127.0.0.1:1' '123/x'
# Token auth is nats://<token>@host, and a base64 token can hold a raw / (a fixture token).
env_case 'nats://tok-s@127.0.0.1:1' 'tok-s'
env_case 'nats://tok-s/x@127.0.0.1:1' 'tok-s'
env_case 'nats://tok-s?x@127.0.0.1:1' 'tok-s'
env_case 'nats://tok-s#x@127.0.0.1:1' 'tok-s'
env_case 'nats://127.0.0.1:1, nats://u:p@127.0.0.2:1' 'u:p'
env_case ', nats://u:p@127.0.0.2:1' 'u:p'
env_case 'tls://u:p@127.0.0.1:1, tls://u:p@127.0.0.2:1' 'u:p'

# The bus credential names the shim reads are forwarded by NAME under codex and never put
# on argv (fixture values). Under claude the launching environment reaches the shim
# itself, and the value is on neither the command line nor in the output.
for name in DIRECTOR_NATS_CREDS DIRECTOR_NATS_USER DIRECTOR_NATS_PASS MARVEL_BUS_STATE; do
  sentinel="sentinel-$name-value"
  run "$work/plain" "${unset_seat[@]}" "${seat_a[@]}" "$name=$sentinel" -- --marvel-role --harness codex
  [[ $rc -eq 0 && "$argv" == *"env_vars="*"\"$name\""* ]] || miss "codex: $name not forwarded by name: rc=$rc $argv"
  [[ "$argv" != *"$sentinel"* && "$out" != *"$sentinel"* ]] || miss "codex: the value of $name is on argv or in the output: $argv / $out"
  run "$work/plain" "${unset_seat[@]}" "${seat_a[@]}" "$name=$sentinel" -- --marvel-role
  [[ $rc -eq 0 && "$argv" != *"$sentinel"* && "$out" != *"$sentinel"* && "$argv" != *"$name"* ]] || miss "claude: $name reached argv or the output: rc=$rc $argv / $out"
  run "$work/plain" "${unset_seat[@]}" "${seat_a[@]}" -- --marvel-role --harness codex
  [[ "$argv" != *"$name"* ]] || miss "codex: $name forwarded though unset: $argv"
done
# All four and NATS_URL together are forwarded in one list, by name.
run "$work/plain" "${unset_seat[@]}" "${seat_a[@]}" DIRECTOR_NATS_CREDS=c1 DIRECTOR_NATS_USER=u1 DIRECTOR_NATS_PASS=p1 MARVEL_BUS_STATE=/b1 NATS_URL=nats://u:p@127.0.0.1:1 -- --marvel-role --harness codex
[[ "$argv" == *'env_vars=["NATS_URL","DIRECTOR_NATS_CREDS","DIRECTOR_NATS_USER","DIRECTOR_NATS_PASS","MARVEL_BUS_STATE"]'* ]] || miss "codex: the five names are not in one list: $argv"

# The launcher marks every seat it launches, so the shim fails loudly (exit 2, one line)
# instead of joining the local broker when no NATS_URL arrives: the marker is in the
# config of the claude and --own-config forms and in the codex env table.
run "$work/plain" "${unset_seat[@]}" "${seat_a[@]}" -- --marvel-role
[[ "$argv" == *'"DIRECTOR_BUS_REQUIRED":"1"'* ]] || miss "marvel-role (claude): the bus-required marker is not in the config: $argv"
run "$work/plain" "${unset_seat[@]}" "${seat_a[@]}" -- --marvel-role --harness codex
[[ "$argv" == *'DIRECTOR_BUS_REQUIRED="1"'* ]] || miss "marvel-role (codex): the bus-required marker is not in the env table: $argv"
run "$work/plain" "${unset_seat[@]}" -- --own-config seat-a
[[ "$argv" == *'"DIRECTOR_BUS_REQUIRED":"1"'* ]] || miss "--own-config: the bus-required marker is not in the config: $argv"
run "$work/plain" "${unset_seat[@]}" "${seat_a[@]}" 'NATS_URL=nats://u:p@127.0.0.1:1' -- --marvel-role
[[ "$argv" == *'"DIRECTOR_BUS_REQUIRED":"1"'* && "$argv" != *'"NATS_URL"'* ]] || miss "an @ URL: the marker is set and NATS_URL is left to the environment: $argv"

# With no @ the URL (or the local default) goes in the config as before, with no
# notice and no forwarding.
for form in claude codex own; do
  case "$form" in
    claude) run "$work/plain" "${unset_seat[@]}" "${seat_a[@]}" NATS_URL=nats://127.0.0.1:1,nats://127.0.0.2:1 -- --marvel-role;;
    codex)  run "$work/plain" "${unset_seat[@]}" "${seat_a[@]}" NATS_URL=nats://127.0.0.1:1,nats://127.0.0.2:1 -- --marvel-role --harness codex;;
    own)    run "$work/plain" "${unset_seat[@]}" NATS_URL=nats://127.0.0.1:1,nats://127.0.0.2:1 -- --own-config seat-a;;
  esac
  [[ $rc -eq 0 && "$out" != *"not put on the command line"* && "$argv" != *env_vars* ]] || miss "clean NATS_URL list ($form): rc=$rc out=$out argv=$argv"
  [[ "$argv" == *nats://127.0.0.1:1,nats://127.0.0.2:1* ]] || miss "clean NATS_URL list ($form): not in the config: $argv"
  case "$form" in
    claude) run "$work/plain" "${unset_seat[@]}" "${seat_a[@]}" -- --marvel-role;;
    codex)  run "$work/plain" "${unset_seat[@]}" "${seat_a[@]}" -- --marvel-role --harness codex;;
    own)    run "$work/plain" "${unset_seat[@]}" -- --own-config seat-a;;
  esac
  [[ "$argv" == *nats://127.0.0.1:4222* ]] || miss "no NATS_URL ($form): the local default is not in the config: $argv"
done

# codex with DIRECTOR_CUE=1 in the env still starts, and says the cue does not apply.
run "$work/plain" "${unset_seat[@]}" "${seat_a[@]}" DIRECTOR_CUE=1 -- --marvel-role --harness codex
[[ $rc -eq 0 && -n "$ran" && "$out" == *"DIRECTOR_CUE=1"*"no effect"* && "$argv" != *DIRECTOR_CUE* ]] || miss "marvel-role codex with DIRECTOR_CUE=1: rc=$rc out=$out argv=$argv"

# Flag combinations that make no sense are one-line refusals.
run "$work/plain" "${unset_seat[@]}" "${seat_a[@]}" -- --marvel-role --own-config x
[[ $rc -ne 0 && -z "$ran" ]] || miss "marvel-role with --own-config: rc=$rc"
run "$work/plain" "${unset_seat[@]}" "${seat_a[@]}" -- --harness codex
[[ $rc -ne 0 && -z "$ran" ]] || miss "--harness without --marvel-role: rc=$rc"
run "$work/plain" "${unset_seat[@]}" "${seat_a[@]}" -- --marvel-role --harness nope
[[ $rc -ne 0 && -z "$ran" ]] || miss "--harness nope: rc=$rc"

# codex: the shim and its env go in as -c overrides, the prompt is last, and a
# channel request is refused because codex has none.
run "$work/plain" "${unset_seat[@]}" "${seat_a[@]}" "MARVEL_FIRST_PROMPT=You answer on the bus." -- --marvel-role --harness codex
[[ $rc -eq 0 && "$argv" == *"mcp_servers.director.command=\"$work/shim\""* && "$argv" == *'mcp_servers.director.env={'* ]] || miss "marvel-role codex: config not passed: rc=$rc $argv"
[[ "$argv" == *'DIRECTOR_AGENT_ID="demo-supervisor-g1-0"'* && "$(printf '%s\n' "$argv" | tail -1)" == "You answer on the bus." ]] || miss "marvel-role codex: id or brief missing: $argv"
run "$work/plain" "${unset_seat[@]}" "${seat_a[@]}" -- --marvel-role --harness codex --channel
[[ $rc -ne 0 && -z "$ran" && "$out" == *"codex has no channel flag"* ]] || miss "marvel-role codex --channel: rc=$rc out=$out"

# The mode needs no role library: the launcher names none.
if grep -n -E 'OVERLAY_ROOT|slice\.sh' "$SESSION" >/dev/null; then miss "the launcher reaches for the fleet's role-library launcher"; fi

# ---- --harness: each harness dsi inventories is started, or refused with a stated reason ----
# The names are read from dsi's own ADAPTERS table, so a harness added there must be handled here or this fails.
# claude and codex start. Any other adapter is refused with its name, "not started by this script" and
# "no launcher", before it starts, even with a stub of it on PATH, so a missing binary is not the reason.
# A name dsi does not inventory is refused as such.
# The block is a function over a dsi file, so a control below can run it against a dsi that lacks a harness the
# launcher names. hmiss counts a miss and, unless HB_QUIET=1, reports it as every other miss.
hb_misses=0
hmiss() { hb_misses=$((hb_misses+1)); [[ "${HB_QUIET:-0}" == 1 ]] || miss "$@"; }
harness_block() { # harness_block <dsi file>
  local dsi_file="$1" dsi_names refused h
  dsi_names="$(python3 -I -c 'import re,sys
t=open(sys.argv[1]).read()
m=re.search(r"^ADAPTERS = \{(.*?)\}", t, re.S | re.M)
print(" ".join(re.findall(r"\"(\w+)\":\s*adapter_", m.group(1))) if m else "")' "$dsi_file")"
  [[ " $dsi_names " == *" claude "* && " $dsi_names " == *" codex "* ]] || hmiss "dsi's ADAPTERS table was not read: got '$dsi_names'"
  # The names the launcher refuses by name, read from its own case line: each must be a harness dsi inventories,
  # so a name in the launcher's list that dsi lacks cannot pass on the launcher's say-so (the converse of the
  # loop below, which covers every name dsi lists).
  refused="$(python3 -I -c 'import re,sys
t=open(sys.argv[1]).read()
m=re.search(r"claude\|codex\) ;;\n\s+([a-z|]+)\)", t)
print(" ".join(m.group(1).split("|")) if m else "")' "$SESSION")"
  [[ -n "$refused" ]] || hmiss "the launcher's refusal case was not read"
  for h in $refused; do
    [[ " $dsi_names " == *" $h "* ]] || hmiss "the launcher refuses '$h' as a harness dsi inventories, but dsi's ADAPTERS table has no '$h'"
  done
  for h in $dsi_names; do
    case "$h" in
      claude|codex)
        run "$work/plain" "${unset_seat[@]}" "${seat_a[@]}" -- --marvel-role --harness "$h"
        [[ $rc -eq 0 && -n "$ran" ]] || hmiss "--harness $h should start: rc=$rc out=$out"
        ;;
      *)
        mkstub "$h"; chmod +x "$work/bin/$h"
        run "$work/plain" "${unset_seat[@]}" "${seat_a[@]}" -- --marvel-role --harness "$h"
        [[ $rc -ne 0 && -z "$ran" && "$out" == *"--harness $h"* && "$out" == *"not started by this script"* && "$out" == *"no launcher"* ]] \
          || hmiss "--harness $h (inventoried by dsi) should be refused with its reason: rc=$rc ran=$ran out=$out"
        ;;
    esac
  done
  run "$work/plain" "${unset_seat[@]}" "${seat_a[@]}" -- --marvel-role --harness nope
  [[ $rc -ne 0 && -z "$ran" && "$out" == *"'nope'"* && "$out" == *"dsi does not inventory"* ]] || hmiss "--harness nope should say dsi does not inventory it: rc=$rc out=$out"
}
harness_block "$here/dsi"

# control: a dsi that lacks goose, which the launcher still names, must make the block miss. The check has to read dsi
# to pass, so a hand-written name cannot stand in for it.
python3 -I -c 'import re,sys
t=open(sys.argv[1]).read()
n=re.sub(r",\s*\"goose\":\s*adapter_goose", "", t)
if n == t:
    sys.exit(3)
open(sys.argv[2], "w").write(n)' "$here/dsi" "$work/dsi-nogoose" || miss "control: could not build a dsi without goose from $here/dsi"
hb_misses=0
HB_QUIET=1 harness_block "$work/dsi-nogoose"
[[ $hb_misses -gt 0 ]] || miss "control: the --harness block passed against a dsi that lacks goose, so a hand-added name is standing in for dsi"

# ---- missing claude ----
rc=0
out="$(cd "$work/plain" && env -i HOME="$work" PATH="/usr/bin:/bin" "$SESSION" 2>&1 </dev/null)" || rc=$?
[[ $rc -ne 0 && "$out" == *"claude"* ]] || miss "no claude on PATH: rc=$rc out=$out"

# ---- the standing-hook marker: DIRECTOR_HOOK_SESSION=1 for the director's launch only ----
mkdir -p "$work/plain"
run "$work/plain" -- ;                                  [[ "$hookmark" == 1 ]] || miss "hook marker: default mode did not set it (got '$hookmark')"
run "$work/plain" -- --own-config director;             [[ "$hookmark" == 1 ]] || miss "hook marker: --own-config director did not set it (got '$hookmark')"
run "$work/plain" -- --own-config planner;              [[ "$hookmark" == unset ]] || miss "hook marker: --own-config planner set it (got '$hookmark')"
run "$work/plain" DIRECTOR_HOOK_SESSION=1 -- --own-config planner; [[ "$hookmark" == unset ]] || miss "hook marker: a planner seat inherited it from the shell (got '$hookmark')"
seat_env=(DIRECTOR_AGENT_ID=demo-supervisor-g1-0 DIRECTOR_TEAM=demo DIRECTOR_WORKSPACE=first)
run "$work/plain" "${seat_env[@]}" -- --marvel-role;     [[ "$hookmark" == unset ]] || miss "hook marker: --marvel-role set it (got '$hookmark')"
run "$work/plain" "${seat_env[@]}" DIRECTOR_HOOK_SESSION=1 -- --marvel-role; [[ "$hookmark" == unset ]] || miss "hook marker: a marvel role inherited it from the shell (got '$hookmark')"
run "$work/plain" DIRECTOR_PRESENCE_WATCH=1 -- --own-config planner; [[ "$pwmark" == unset ]] || miss "presence watch: a planner seat inherited it from the shell (got '$pwmark')"
run "$work/plain" "${seat_env[@]}" DIRECTOR_PRESENCE_WATCH=1 -- --marvel-role; [[ "$pwmark" == unset ]] || miss "presence watch: a marvel role inherited it from the shell (got '$pwmark')"
run "$work/plain" DIRECTOR_PRESENCE_WATCH=1 -- --own-config director; [[ "$pwmark" == 1 ]] || miss "presence watch: the director launch lost the value its own shell set (got '$pwmark')"
run "$work/plain" -- --own-config director;             [[ "$pwmark" == unset ]] || miss "presence watch: the director launch set it itself (got '$pwmark')"

# ---- the rules hook: the director's own claude launch carries it with --settings, a seat's never does ----
want="/standing-hook --rules --from-launcher"
rules_on() { [[ "$rc" -eq 0 && "$(count --settings)" == 1 && "$argv" == *'"SessionStart"'*"$want --part=1"*"$want --part=6"* ]]; }
run "$work/plain" "${cfgenv[@]}" --; rules_on || miss "rules hook: the default launch: rc=$rc argv=$argv out=$out"
run "$work/plain" "${cfgenv[@]}" -- --channel --resume 0000-seat; { rules_on && [[ "$(count --resume)" == 1 && "$(count 0000-seat)" == 1 && "$(count --dangerously-load-development-channels)" == 1 ]]; } || miss "rules hook: a resumed director session keeps --resume and gets the hook: rc=$rc argv=$argv"
runtty "$work/plain" "${cfgenv[@]}" -- --receiver --resume 0000-seat; { rules_on && [[ "$(count --resume)" == 1 && "$(count 0000-seat)" == 1 ]]; } || miss "rules hook: --receiver --resume: rc=$rc argv=$argv out=$out"
run "$work/plain" -- --own-config director; rules_on || miss "rules hook: --own-config director: rc=$rc argv=$argv"
run "$work/plain" -- --own-config planner; [[ "$rc" -eq 0 && "$(count --settings)" == 0 ]] || miss "rules hook: a planner seat must not get it: $argv"
run "$work/plain" "${seat_env[@]}" -- --marvel-role; [[ "$rc" -eq 0 && "$(count --settings)" == 0 ]] || miss "rules hook: a marvel role must not get it: rc=$rc argv=$argv"
run "$work/plain" "${cfgenv[@]}" -- --settings '{}'
[[ "$rc" -eq 0 && "$(count --settings)" == 1 && "$argv" != *"$want"* && "$out" == *"you passed --settings"* ]] || miss "rules hook: a caller's --settings is kept and the loss is said: rc=$rc argv=$argv out=$out"

# ---- the login expiry check: director's bus program is told where login-expiry is (director-stopped alert) ----
# Read from the launcher's own MCP config, own-config and marvel-role alike.
lecmd() { printf '"DIRECTOR_LOGIN_EXPIRY_CMD":"%s"' "$1"; }
sdir="$(cd "$(dirname "$SESSION")" && pwd)"
run "$work/plain" -- --own-config director
[[ "$rc" -eq 0 && "$argv" == *"$(lecmd "$sdir/login-expiry")"* ]] || miss "login expiry: --own-config did not point the bus program at the login-expiry beside the launcher: rc=$rc argv=$argv"
run "$work/plain" "${seat_env[@]}" -- --marvel-role
[[ "$rc" -eq 0 && "$argv" == *"$(lecmd "$sdir/login-expiry")"* ]] || miss "login expiry: --marvel-role did not point the bus program at the login-expiry beside the launcher: rc=$rc argv=$argv"
run "$work/plain" DIRECTOR_LOGIN_EXPIRY_CMD=/opt/my/check -- --own-config director
[[ "$rc" -eq 0 && "$argv" == *"$(lecmd /opt/my/check)"* ]] || miss "login expiry: a DIRECTOR_LOGIN_EXPIRY_CMD already in the environment must win: rc=$rc argv=$argv"
# a copy of the launcher with no login-expiry beside it must start, with the variable left out
mkdir -p "$work/alone"
cp "$SESSION" "$work/alone/director-session"
whole="$SESSION"; SESSION="$work/alone/director-session"
run "$work/plain" -- --own-config director
[[ "$rc" -eq 0 && -n "$ran" && "$argv" != *DIRECTOR_LOGIN_EXPIRY_CMD* ]] || miss "login expiry: with no login-expiry the launch must start and leave the variable unset: rc=$rc argv=$argv out=$out"
SESSION="$whole"
# Default mode has no MCP config of the launcher's: claude, and so the bus program it starts, inherits it.
given() { if [[ -f "$work/claude-lecmd" ]]; then cat "$work/claude-lecmd"; else echo none; fi; }
nole=(-u DIRECTOR_LOGIN_EXPIRY_CMD)
: >"$work/claude-lecmd"; runtty "$work/plain" "${nole[@]}" "${cfgenv[@]}" -- --receiver
[[ $rc -eq 0 && "$(given)" == "$sdir/login-expiry" ]] || miss "login expiry: default mode with --receiver did not export the login-expiry beside the launcher: rc=$rc got '$(given)' out=$out"
: >"$work/claude-lecmd"; runtty "$work/plain" "${cfgenv[@]}" DIRECTOR_LOGIN_EXPIRY_CMD=/opt/my/check -- --receiver
[[ $rc -eq 0 && "$(given)" == /opt/my/check ]] || miss "login expiry: default mode must keep a value already set: rc=$rc got '$(given)'"
SESSION="$work/alone/director-session"
: >"$work/claude-lecmd"; runtty "$work/plain" "${nole[@]}" "${cfgenv[@]}" -- --receiver
[[ $rc -eq 0 && "$(given)" == unset ]] || miss "login expiry: default mode with no login-expiry must launch with the variable unset: rc=$rc got '$(given)' out=$out"
SESSION="$whole"

# The director's compaction size (DIRECTOR_AUTO_COMPACT_WINDOW).
base=(-u CLAUDE_CODE_AUTO_COMPACT_WINDOW -u DIRECTOR_AUTO_COMPACT_WINDOW -u DIRECTOR_AUTO_COMPACT_SET)
run "$work/plain" "${base[@]}" -- ;                                             [[ "$window" == unset ]] || miss "compact window: set with the setting unset (got '$window')"
run "$work/plain" "${base[@]}" CLAUDE_CODE_AUTO_COMPACT_WINDOW=300000 -- ;      [[ "$window" == 300000 ]] || miss "compact window: an inherited variable changed with the setting unset (got '$window')"
run "$work/plain" "${base[@]}" DIRECTOR_AUTO_COMPACT_WINDOW=200000 -- ;         [[ "$window" == 200000 ]] || miss "compact window: default mode did not set it (got '$window')"
run "$work/plain" "${base[@]}" DIRECTOR_AUTO_COMPACT_WINDOW=100000 -- --own-config director; [[ "$window" == 100000 ]] || miss "compact window: --own-config director did not set it (got '$window')"
run "$work/plain" "${base[@]}" DIRECTOR_AUTO_COMPACT_WINDOW=200000 CLAUDE_CODE_AUTO_COMPACT_WINDOW=300000 -- ; [[ "$window" == 200000 && "$out" == *"replaces the CLAUDE_CODE_AUTO_COMPACT_WINDOW"* ]] || miss "compact window: the setting did not win and say so (got '$window': $out)"
run "$work/plain" "${base[@]}" DIRECTOR_AUTO_COMPACT_WINDOW=200000 -- --own-config planner; [[ "$window" == unset ]] || miss "compact window: a planner seat got it (got '$window')"
run "$work/plain" "${base[@]}" "${seat_env[@]}" DIRECTOR_AUTO_COMPACT_WINDOW=200000 -- --marvel-role; [[ "$window" == unset ]] || miss "compact window: a marvel role got it (got '$window')"
run "$work/plain" "${base[@]}" DIRECTOR_AUTO_COMPACT_WINDOW=200000 -- ;        mark="$compactmark"; [[ -n "$mark" ]] || miss "compact window: the director's launch left no marker"
run "$work/plain" "${base[@]}" "DIRECTOR_AUTO_COMPACT_SET=$mark" CLAUDE_CODE_AUTO_COMPACT_WINDOW=200000 -- --own-config planner; [[ "$window" == unset ]] || miss "compact window: a seat started from the director's shell kept it (got '$window')"
run "$work/plain" "${base[@]}" CLAUDE_CODE_AUTO_COMPACT_WINDOW=300000 -- --own-config planner; [[ "$window" == 300000 ]] || miss "compact window: a seat lost a variable the director did not set (got '$window')"
# Upper bound, and the size is said at each launch that sets it.
run "$work/plain" "${base[@]}" DIRECTOR_AUTO_COMPACT_WINDOW=1000000 -- ;        [[ "$window" == 1000000 && "$(printf '%s\n' "$out" | grep -c 'compaction size.*1000000')" -eq 1 ]] || miss "compact window: the limit was not set and said in one line (got '$window': $out)"
# A director restarted from its own shell with the setting removed.
run "$work/plain" "${base[@]}" "DIRECTOR_AUTO_COMPACT_SET=$mark" CLAUDE_CODE_AUTO_COMPACT_WINDOW=200000 -- ; [[ "$window" == unset ]] || miss "compact window: a restarted director kept the removed size (got '$window')"
# A user's own size, for a launch from the director's shell.
run "$work/plain" "${base[@]}" "DIRECTOR_AUTO_COMPACT_SET=$mark" CLAUDE_CODE_AUTO_COMPACT_WINDOW=300000 -- --own-config planner; [[ "$window" == 300000 ]] || miss "compact window: a planner lost the user's own size (got '$window')"
run "$work/plain" "${base[@]}" "${seat_env[@]}" "DIRECTOR_AUTO_COMPACT_SET=$mark" CLAUDE_CODE_AUTO_COMPACT_WINDOW=300000 -- --marvel-role; [[ "$window" == 300000 ]] || miss "compact window: a marvel role lost the user's own size (got '$window')"
for bad in 99999 200k 0 -200000 2e5 0200000 ' 200000' 'x' 1000001 2000000 99999999999999999999; do
  run "$work/plain" "${base[@]}" "DIRECTOR_AUTO_COMPACT_WINDOW=$bad" -- ;
  [[ $rc -ne 0 && -z "$ran" && "$(printf '%s\n' "$out" | grep -c .)" -eq 1 && "$out" == *DIRECTOR_AUTO_COMPACT_WINDOW* ]] || miss "compact window: '$bad' was not refused with one line before the launch (rc=$rc: $out)"
done

# The director's settings from the operating profile.
prof="$work/state/operating-profile.toml"
wprof() { printf '%s\n' 'schema_version = 1' "$@" >"$prof"; }
all=('compact_window = 200000' 'cue_hold_seconds = 600' 'cue_strict = true' 'questions = true')
set_all='200000 600|1|1'
none='unset unset|unset|unset'
clean=(-u CLAUDE_CODE_AUTO_COMPACT_WINDOW)
mkcfg '{"mcpServers":{"director-mcp":{}}}'

wprof
run "$work/plain" "${clean[@]}" -- ; [[ "$(seen)" == "$none" && "$out" != *profile* ]] || miss "profile, no key set: something changed (got '$(seen)': $out)"
wprof "${all[@]}"
run "$work/plain" "${clean[@]}" -- ;                        [[ "$(seen)" == "$set_all" ]] || miss "profile: default mode did not hand the four on (got '$(seen)': $out)"
mark="$(cat "$levmf" 2>/dev/null || true)"; cmark="$compactmark"; [[ -n "$mark" ]] || miss "profile: the director's launch left no marker for its settings"
run "$work/plain" "${clean[@]}" -- --own-config director;   [[ "$(seen)" == "$set_all" ]] || miss "profile: --own-config director did not hand the four on (got '$(seen)')"
runtty "$work/plain" "${clean[@]}" "${cfgenv[@]}" -- --receiver
[[ $rc -eq 0 && "$(count server:director-mcp)" == 1 && "$(seen)" == "$set_all" ]] || miss "profile: --receiver on the user's own config did not hand the four on (got '$(seen)': $out)"
run "$work/plain" "${clean[@]}" -- --own-config planner;    [[ "$(seen)" == "$none" ]] || miss "profile: a planner seat got the director's settings (got '$(seen)')"
run "$work/plain" "${clean[@]}" "${seat_env[@]}" -- --marvel-role; [[ "$(seen)" == "$none" ]] || miss "profile: a marvel role got the director's settings (got '$(seen)')"
mv "$prof" "$work/state/other.toml"
run "$work/plain" "${clean[@]}" "DIRECTOR_PROFILE=$work/state/other.toml" -- ; [[ "$(seen)" == "$set_all" ]] || miss "profile: DIRECTOR_PROFILE was not read (got '$(seen)')"
run "$work/plain" "${clean[@]}" -- ;                        [[ "$(seen)" == "$none" ]] || miss "profile: no file, yet something was set (got '$(seen)')"
wprof "${all[@]}"

# The shell wins, and one line says so for each.
shell=(DIRECTOR_AUTO_COMPACT_WINDOW=150000 DIRECTOR_CUE_HOLD_SECONDS=900 DIRECTOR_CUE_STRICT=0 DIRECTOR_QUESTIONS=0)
run "$work/plain" "${clean[@]}" "${shell[@]}" -- ; [[ "$(seen)" == '150000 900|0|0' ]] || miss "profile: the shell did not win (got '$(seen)': $out)"
for pair in DIRECTOR_AUTO_COMPACT_WINDOW:compact_window DIRECTOR_CUE_HOLD_SECONDS:cue_hold_seconds DIRECTOR_CUE_STRICT:cue_strict DIRECTOR_QUESTIONS:questions; do
  [[ "$(printf '%s\n' "$out" | grep -c "${pair%%:*}.*wins over ${pair#*:}")" -eq 1 ]] || miss "profile: no one line saying ${pair%%:*} wins over ${pair#*:}: $out"
done

# A seat started from the director's shell, a director restarted with the keys gone, and a value the user changed.
from=("DIRECTOR_LEVERS_SET=$mark" DIRECTOR_CUE_HOLD_SECONDS=600 DIRECTOR_CUE_STRICT=1 DIRECTOR_QUESTIONS=1 "DIRECTOR_AUTO_COMPACT_SET=$cmark" CLAUDE_CODE_AUTO_COMPACT_WINDOW=200000)
run "$work/plain" "${from[@]}" -- --own-config planner; [[ "$(seen)" == "$none" ]] || miss "profile: a seat started from the director's shell kept the settings (got '$(seen)')"
run "$work/plain" "${from[@]}" "${seat_env[@]}" -- --marvel-role; [[ "$(seen)" == "$none" ]] || miss "profile: a marvel role started from the director's shell kept the settings (got '$(seen)')"
run "$work/plain" "${from[@]}" DIRECTOR_CUE_HOLD_SECONDS=45 -- --own-config planner; [[ "$(seen)" == 'unset 45|unset|unset' ]] || miss "profile: a value the user changed was lost (got '$(seen)')"
wprof
run "$work/plain" "${from[@]}" -- ; [[ "$(seen)" == "$none" ]] || miss "profile: a restarted director kept removed settings (got '$(seen)')"

# A bad value stops the director's launch with one line; other launches do not read the profile.
for bad in 'compact_window = 99999' 'compact_window = 1000001' 'compact_window = "200000"' 'cue_hold_seconds = 29' 'cue_hold_seconds = 86401' 'cue_hold_seconds = true' 'cue_strict = 1' 'questions = "yes"'; do
  wprof "$bad"
  run "$work/plain" "${clean[@]}" -- ;
  [[ $rc -ne 0 && -z "$ran" && "$(printf '%s\n' "$out" | grep -c .)" -eq 1 && "$out" == *"${bad%% *}"* ]] || miss "profile: '$bad' was not refused with one line before the launch (rc=$rc: $out)"
done
run "$work/plain" "${clean[@]}" -- --own-config planner; [[ $rc -eq 0 && -n "$ran" ]] || miss "profile: a bad value stopped a planner seat (rc=$rc: $out)"
# A profile that cannot be read sets nothing, says so in one line, and does not stop the launch.
printf 'not = = toml\n' >"$prof"
run "$work/plain" "${clean[@]}" -- ; [[ $rc -eq 0 && "$(seen)" == "$none" && "$(printf '%s\n' "$out" | grep -c 'profile could not be read')" -eq 1 ]] || miss "profile: an unreadable profile (rc=$rc got '$(seen)': $out)"

if [[ $fail -ne 0 ]]; then echo "FAIL"; exit 1; fi
echo "ok: director-session looks the channel server up from the user's config, keys only, and keeps every ID-A launch check"
