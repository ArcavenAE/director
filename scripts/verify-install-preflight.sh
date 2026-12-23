#!/usr/bin/env bash
# Prove install.sh runs scripts/director-preflight first and stops when a required tool
# is missing (study row D11, aae-orc-qpjtz): with a manifest that names a required tool
# that does not exist, install.sh exits 1, prints the MISSING line, and writes nothing
# into the scratch home. With a manifest whose required tools are present it installs.
# A manifest whose preflight cannot run at all (exit 2) also stops the install.
#
# Usage: scripts/verify-install-preflight.sh   Exit nonzero on any miss. Touches only a temp dir.
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
pass=0; fail=0
ok()  { echo "PASS $1"; pass=$((pass+1)); }
bad() { echo "FAIL $1${2:+ -- $2}"; fail=$((fail+1)); }

# The scratch directory is left under TMPDIR for the OS to clear; the script deletes nothing.
root="$(mktemp -d "${TMPDIR:-/tmp}/vip.XXXXXX")"

run_install() { # $1 = scratch home, $2 = preflight manifest path
  mkdir -p "$1/home" "$root/tmp"
  env -i HOME="$1/home" TMPDIR="$root/tmp" PATH="$PATH" LANG=C \
    DIRECTOR_PREFLIGHT_MANIFEST="$2" CLAUDE_HOME="$1/claude" DIRECTOR_HOME="$1/director" \
    DIRECTOR_STATE="$1/director/state" "$here/install.sh" >"$1/out" 2>&1
}

tab=$'\t'
good="$root/good.tsv"
printf 'bash%srequired%s-%sbash --version%stest%smac hint%slinux hint\n' "$tab" "$tab" "$tab" "$tab" "$tab" "$tab" >"$good"
missing="$root/missing.tsv"
printf 'no-such-tool-xyz%srequired%s-%sno-such-tool-xyz --version%stest%sbrew install no-such-tool-xyz%sapt install no-such-tool-xyz\n' "$tab" "$tab" "$tab" "$tab" "$tab" "$tab" >"$missing"
optional="$root/optional.tsv"
printf 'no-such-tool-xyz%soptional%s-%sno-such-tool-xyz --version%stest%smac hint%slinux hint\n' "$tab" "$tab" "$tab" "$tab" "$tab" "$tab" >"$optional"

# Positive control: a satisfied manifest installs and exits 0.
h1="$root/h1"; mkdir -p "$h1"
if run_install "$h1" "$good"; then ok "a satisfied preflight installs and exits 0"; else bad "a satisfied preflight installs and exits 0" "$(tail -3 "$h1/out")"; fi
[[ -L "$h1/claude/skills/director" ]] && ok "the satisfied run installs the skill" || bad "the satisfied run installs the skill"

# A missing optional tool is a note, never a stop.
h2="$root/h2"; mkdir -p "$h2"
if run_install "$h2" "$optional"; then ok "a missing optional tool does not stop the install"; else bad "a missing optional tool does not stop the install" "$(tail -3 "$h2/out")"; fi

# A missing required tool stops the install before any write.
h3="$root/h3"; mkdir -p "$h3"
rc=0; run_install "$h3" "$missing" || rc=$?
[[ "$rc" == 1 ]] && ok "a missing required tool exits 1" || bad "a missing required tool exits 1" "exit $rc: $(tail -3 "$h3/out")"
grep -q '^MISSING no-such-tool-xyz (required)' "$h3/out" && ok "the MISSING line names the tool" || bad "the MISSING line names the tool" "$(cat "$h3/out")"
[[ ! -e "$h3/claude" && ! -e "$h3/director" ]] && ok "nothing is written when preflight fails" || bad "nothing is written when preflight fails" "$(ls "$h3")"

# A manifest preflight cannot read (exit 2) also stops the install.
h4="$root/h4"; mkdir -p "$h4"
rc=0; run_install "$h4" "$root/absent.tsv" || rc=$?
[[ "$rc" != 0 ]] && ok "an unreadable manifest stops the install" || bad "an unreadable manifest stops the install" "$(tail -3 "$h4/out")"
[[ ! -e "$h4/claude" ]] && ok "nothing is written when the manifest is unreadable" || bad "nothing is written when the manifest is unreadable"

echo "passed $pass, failed $fail"
[[ "$fail" == 0 ]]
