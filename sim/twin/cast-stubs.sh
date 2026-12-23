#!/usr/bin/env bash
# The cast-launch test harness, sourced by sim/twin/verify-cast-launch.sh and
# sim/twin/parity-table.sh so both drive the launcher the same way: the stubs
# (a role-library root, the shim, claude, curl), cast(), and the lookups over what
# claude was handed and ran with. The caller sets LAUNCH first. Not run on its own.
# A template under TMPDIR: on macOS a template-less mktemp -d ignores TMPDIR, so the
# root would land under the per-user temp directory and a run under a scratch-only
# write profile could not start (director#648, as #434).
#
# Stop here when no root was made. An empty root would send the writes below to
# /wardrobe, /out and /bin, and a shell without set -e would carry on into them.
root="$(mktemp -d "${TMPDIR:-/tmp}/cast-stubs.XXXXXX")" && [[ -d "$root" ]] \
  || { echo "cast-stubs: no harness root (mktemp -d under ${TMPDIR:-/tmp} failed)" >&2; return 1; }
trap 'rm -rf "$root"' EXIT

# --- the stubs ----------------------------------------------------------------
# A wardrobe install root whose slice.sh prints a slice and nothing else.
mkdir -p "$root/wardrobe/contents/roles" "$root/wardrobe/scripts" "$root/bin" "$root/out"
cat > "$root/wardrobe/scripts/slice.sh" <<'STUB'
#!/usr/bin/env bash
printf '%s\n' "${WARDROBE_SPAWN_LOG:-unset}" > "$(dirname "$0")/../../out/slice.spawnlog"
printf '%s\n' "$@" > "$(dirname "$0")/../../out/slice.args"
# --env-out <file> (wardrobe slice.sh): a refusal leaves the file as it was (the real
# script truncates only after its refusals), which a test models by planting
# out/envout.content in it first; otherwise the file is truncated and takes the
# bytes of out/envout.content when that exists.
out="$(dirname "$0")/../../out"
envout=""; prev=""
for a in "$@"; do [[ "$prev" == --env-out ]] && envout="$a"; prev="$a"; done
if [[ -f "$out/slice.refuse" ]]; then
  [[ -n "$envout" && -f "$out/envout.content" ]] && cat "$out/envout.content" > "$envout"
  echo "refusing: stub" >&2; exit 1
fi
if [[ -n "$envout" ]]; then
  : > "$envout"
  [[ -f "$out/envout.content" ]] && cat "$out/envout.content" > "$envout"
  # out/slice.unreadable: the file is there but cat cannot read it.
  [[ -f "$out/slice.unreadable" ]] && chmod 000 "$envout"
fi
echo "stub slice for $2"
STUB
# The shim stub records the environment the pre-flight really runs with.
cat > "$root/bin/director-mcp" <<STUB
#!/usr/bin/env bash
if [[ "\${1:-}" == "--preflight" ]]; then env > "$root/out/preflight.env"; [[ -s "$root/out/preflight.fail" ]] && exit 1; fi
exit 0
STUB
# The claude stub records the environment it inherits and the args it is given,
# then exits instead of starting a session.
cat > "$root/bin/claude" <<STUB
#!/usr/bin/env bash
env > "$root/out/claude.env"
printf '%s\n' "\$@" > "$root/out/claude.args"
exit 0
STUB
chmod +x "$root/wardrobe/scripts/slice.sh" "$root/bin/director-mcp" "$root/bin/claude"
# The curl stub stands in for the local broker's monitor endpoint, so no case
# reaches a real broker on the host running this script. It records its args
# and prints $root/leafz.json when that file exists; otherwise it fails the way
# a closed monitor port does.
cat > "$root/bin/curl" <<STUB
#!/usr/bin/env bash
printf '%s\n' "\$@" > "$root/out/curl.args"
[[ -f "$root/leafz.json" ]] || exit 7
cat "$root/leafz.json"
STUB
chmod +x "$root/bin/curl"

# Run cast-launch.sh with a clean, fully controlled environment. `env -i` is the
# point: it guarantees the only DIRECTOR_* values in play are the ones each case
# names, so a pass cannot come from this shell's own environment.
launch_args=() # arguments handed to the launcher itself, as marvel passes a role's args
cast() { # role, then extra KEY=VALUE pairs
  local role="$1"; shift
  rm -f "$root/out/claude.env" "$root/out/claude.args" "$root/out/preflight.env"
  env -i \
    PATH="$root/bin:/usr/bin:/bin" HOME="$root" TMPDIR="$root" \
    MARVEL_ROLE="$role" MARVEL_SESSION="verify-$role-0" \
    WARDROBE_ROOT="$root/wardrobe/contents" \
    DIRECTOR_SHIM_BIN="$root/bin/director-mcp" \
    TWIN_CWD="$root" \
    DIRECTOR_TEAM=fleet DIRECTOR_WORKSPACE=verifyws \
    "$@" \
    "$LAUNCH" ${launch_args[@]+"${launch_args[@]}"} >"$root/out/stdout" 2>"$root/out/stderr"
}

# Does a lever appear in the mcp-config claude was handed?
in_mcp()  { grep -q "\"$1\":\"$2\"" "$root/out/claude.args"; }
has_mcp() { grep -q "$1" "$root/out/claude.args"; }
# Does a lever appear in an environment dump? (anchored: DIRECTOR_CLUSTER must
# not match DIRECTOR_CLUSTER_SOMETHING, and absence must mean absence.)
in_env()  { grep -qx "$1=$2" "$root/out/$3"; }
has_env() { grep -q "^$1=" "$root/out/$2"; }

