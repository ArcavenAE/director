#!/usr/bin/env bash
# Prove cast-launch.sh hands the global tier's three levers to the roles that
# hold a global address and clears them for every role that does not (R-86,
# R-94; design brief 8). Broker-free and cast-free: claude, the director shim,
# the wardrobe root and slice.sh are all stubs, so nothing connects, nothing is
# cast, and no live session is touched.
#
# The leak this exists to catch: the shim INHERITS the launcher's environment
# and mcp_json's env map is merged over it, so omitting the levers from
# mcp_json does not keep them out of a worker's session. A builder that sees
# DIRECTOR_GLOBAL_DOMAIN with no valid role is refused by the shim at spawn and
# marvel crash-loops it. Every case below therefore checks BOTH surfaces: the
# mcp-config claude is handed, and the environment claude and the pre-flight
# actually run with.
#
# Usage: sim/twin/verify-cast-launch.sh     Exit nonzero on any miss.
#        CAST_LAUNCH=<path> sim/twin/verify-cast-launch.sh
#   CAST_LAUNCH names the launcher to test instead of the one beside this file,
#   so an installed copy (~/.director/bin/cast-launch) is tested as installed.
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
LAUNCH="${CAST_LAUNCH:-$here/cast-launch.sh}"
[[ -x "$LAUNCH" ]] || { echo "cast-launch.sh not executable at $LAUNCH"; exit 2; }

# The counts come from where the lines are printed: ok() and bad() append one line
# to a tally file as they print, and the summary counts the file. A counter kept in
# a shell variable is lost when a case runs in a subshell (the right side of a
# pipeline, a command substitution), which printed PASS lines the summary never
# counted and let a FAIL line leave the exit status 0 (director#649).
ok()  { echo "PASS $1"; echo P >> "$tally"; }
bad() { echo "FAIL $1${2:+ -- $2}"; echo F >> "$tally"; }
skp() { echo "SKIP $1${2:+ -- $2}"; echo S >> "$tally"; }  # a case that was not run: neither a pass nor a fail

# the stubs and cast() live in cast-stubs.sh, shared with parity-table.sh
source "$here/cast-stubs.sh"
# A cue seat now needs an armable devch helper to keep the cue on (I-1059): a pane, TMUX and
# tmux. The cue-on cases below give cast() a pane by default; a case that wants no pane
# passes TMUX_PANE= (empty) itself.
eval "__cast_stub() $(declare -f cast | tail -n +2)"
cast() {
  local r="$1"; shift
  local d=()
  # arming needs tmux on the cast's PATH; the real fake tmux is written in the devch block below
  [[ -x "$root/bin/tmux" ]] || { printf '#!/bin/sh\nexit 0\n' > "$root/bin/tmux"; chmod +x "$root/bin/tmux"; }
  [[ " $* " == *" TMUX_PANE="* ]] || d=(TMUX_PANE=%7 "TMUX=$root/fake.sock,1,0")
  __cast_stub "$r" ${d[@]+"${d[@]}"} "$@"
}
tally="$root/tally"; : > "$tally"

# VERIFY_ONLY=devch runs only the development-channels cases (block D-1), so a slow-start
# check does not have to run the whole script. VERIFY_FORK_DELAY=<seconds> makes every
# process the helper starts (python3, the fake tmux, the composer-check stub) wait that long
# first, which stands in for a host where every process start is slow. Both are for the
# slow-start test (verify-slow-start.sh); neither changes a run that sets neither.
if [[ "${VERIFY_ONLY:-}" != devch ]]; then

# A placeholder, not a real host name: this repo is public, and the cast only
# threads the value through, so any valid cluster word proves the same thing.
FX_CLUSTER=fixture-cluster
GLOBAL_ON=(DIRECTOR_GLOBAL_DOMAIN=global "DIRECTOR_CLUSTER=$FX_CLUSTER")

# --- 1. the supervisor gets all three, on both surfaces -----------------------
if cast supervisor "${GLOBAL_ON[@]}"; then
  miss=""
  in_mcp DIRECTOR_GLOBAL_DOMAIN global    || miss+=" mcp:domain"
  in_mcp DIRECTOR_CLUSTER "$FX_CLUSTER"         || miss+=" mcp:cluster"
  in_mcp DIRECTOR_GLOBAL_ROLE supervisor  || miss+=" mcp:role"
  in_env DIRECTOR_GLOBAL_DOMAIN global claude.env   || miss+=" env:domain"
  in_env DIRECTOR_CLUSTER "$FX_CLUSTER" claude.env        || miss+=" env:cluster"
  in_env DIRECTOR_GLOBAL_ROLE supervisor claude.env || miss+=" env:role"
  [[ -z "$miss" ]] && ok "supervisor: all three levers reach mcp_json and the session environment" \
                   || bad "supervisor levers" "missing:$miss"
else
  bad "supervisor cast" "$(cat "$root/out/stderr")"
fi

# --- 2. the pre-flight sees them too, because it runs the same shim -----------
in_env DIRECTOR_GLOBAL_ROLE supervisor preflight.env \
  && ok "supervisor: the pre-flight runs with the global role set" \
  || bad "supervisor pre-flight environment"

# --- 3. the derived role is the cast's, and the address is reported -----------
grep -q "global://$FX_CLUSTER/supervisor" "$root/out/stderr" \
  && ok "supervisor: the cast log names the session's global address" \
  || bad "cast log global address" "$(cat "$root/out/stderr")"

# --- 4. every role without a global address gets all three CLEARED ------------
# This is the load-bearing case. maintainer, builder, marvel-builder and
# sideshow-builder all run on a daemon where the domain IS set.
for role in maintainer builder marvel-builder sideshow-builder envoy conflicting-pr-check; do
  if cast "$role" "${GLOBAL_ON[@]}"; then
    leak=""
    has_mcp DIRECTOR_GLOBAL_DOMAIN              && leak+=" mcp:domain"
    has_mcp DIRECTOR_CLUSTER                    && leak+=" mcp:cluster"
    has_mcp DIRECTOR_GLOBAL_ROLE                && leak+=" mcp:role"
    has_env DIRECTOR_GLOBAL_DOMAIN claude.env   && leak+=" env:domain"
    has_env DIRECTOR_CLUSTER claude.env         && leak+=" env:cluster"
    has_env DIRECTOR_GLOBAL_ROLE claude.env     && leak+=" env:role"
    has_env DIRECTOR_GLOBAL_DOMAIN preflight.env && leak+=" preflight:domain"
    has_env DIRECTOR_CLUSTER preflight.env       && leak+=" preflight:cluster"
    has_env DIRECTOR_GLOBAL_ROLE preflight.env   && leak+=" preflight:role"
    [[ -z "$leak" ]] && ok "$role: the global levers are cleared from mcp_json, the session and the pre-flight" \
                     || bad "$role leaked global levers" "leaked:$leak"
  else
    bad "$role cast" "$(cat "$root/out/stderr")"
  fi
done

# --- 5. an inherited role cannot leak either ---------------------------------
# The daemon-set role is what would reach a worker today. It must be cleared,
# not merely omitted from mcp_json.
if cast builder "${GLOBAL_ON[@]}" DIRECTOR_GLOBAL_ROLE=supervisor; then
  has_env DIRECTOR_GLOBAL_ROLE claude.env \
    && bad "builder inherited an environment-set global role" \
    || ok "builder: an environment-set DIRECTOR_GLOBAL_ROLE is cleared, not inherited"
else
  bad "builder cast with an inherited role" "$(cat "$root/out/stderr")"
fi

# --- 6. the director seat is the second global role word (R-94) --------------
if cast director "${GLOBAL_ON[@]}"; then
  in_mcp DIRECTOR_GLOBAL_ROLE director && grep -q "global://director" "$root/out/stderr" \
    && ok "director: derives the director role and the single fleet-wide seat address" \
    || bad "director role derivation" "$(cat "$root/out/stderr")"
else
  bad "director cast" "$(cat "$root/out/stderr")"
fi

# --- 7. with the tier off, nothing changes for anyone ------------------------
if cast supervisor; then
  if has_mcp DIRECTOR_GLOBAL_ROLE || has_env DIRECTOR_GLOBAL_ROLE claude.env; then
    bad "global levers appeared with the tier off"
  else
    ok "tier off: a supervisor cast carries no global levers, unchanged behaviour"
  fi
else
  bad "supervisor cast with the tier off" "$(cat "$root/out/stderr")"
fi

# --- 8. half-configured is refused, and only for the role that would use it ---
if cast supervisor DIRECTOR_GLOBAL_DOMAIN=global; then
  bad "a supervisor cast with no DIRECTOR_CLUSTER was allowed"
else
  grep -q "DIRECTOR_CLUSTER" "$root/out/stderr" \
    && ok "supervisor: the domain without a cluster is refused, naming the missing lever" \
    || bad "cluster refusal message" "$(cat "$root/out/stderr")"
fi
cast builder DIRECTOR_GLOBAL_DOMAIN=global \
  && ok "builder: the same half-configured daemon casts a worker fine, the levers being cleared" \
  || bad "builder refused on a half-configured daemon" "$(cat "$root/out/stderr")"

# --- 9. a contradicting environment role is refused, never rewritten (R-76) ---
if cast supervisor "${GLOBAL_ON[@]}" DIRECTOR_GLOBAL_ROLE=director; then
  bad "a contradicting DIRECTOR_GLOBAL_ROLE was accepted"
else
  grep -q "contradicts the cast" "$root/out/stderr" \
    && ok "supervisor: an environment role contradicting the cast is refused" \
    || bad "contradiction refusal message" "$(cat "$root/out/stderr")"
fi

# --- 10. subject-token class is enforced before interpolation (R-76) ---------
if cast supervisor DIRECTOR_GLOBAL_DOMAIN=global 'DIRECTOR_CLUSTER=moku.zai'; then
  bad "a cluster outside the identity class was accepted"
else
  grep -q "DIRECTOR_CLUSTER" "$root/out/stderr" \
    && ok "supervisor: a cluster outside [A-Za-z0-9_-] is refused before it becomes a subject" \
    || bad "cluster class refusal" "$(cat "$root/out/stderr")"
fi

# --- 10b. a folder the host has not trusted is refused, never launched into (I-1059) -----
# claude stops a new seat at "Is this a project you created or one you trust?" and waits for a
# person. The launcher neither answers that dialog nor pre-accepts trust (trusting a folder is
# the operator's call); where the host's own record says the folder is not trusted it refuses
# with a plain error. No record at all is unknown, not untrusted, and launches as before.
trust_cast() { # $1 = JSON text for HOME/.claude.json, or "none"; then extra KEY=VALUE pairs
  local h="$root/trusthome" j="$1"; shift; mkdir -p "$h"; rm -f "$h/.claude.json" "$root/out/claude.args"
  [[ "$j" == none ]] || printf '%s\n' "$j" > "$h/.claude.json"
  env -i PATH="$root/bin:/usr/bin:/bin" HOME="$h" TMPDIR="$root" \
    MARVEL_ROLE=builder MARVEL_SESSION=verify-trust-0 \
    WARDROBE_ROOT="$root/wardrobe/contents" DIRECTOR_SHIM_BIN="$root/bin/director-mcp" TWIN_CWD="$root" \
    DIRECTOR_TEAM=fleet DIRECTOR_WORKSPACE=verifyws "$@" \
    "$LAUNCH" >"$root/out/stdout" 2>"$root/out/stderr"
}
# trust_refused RC: did the last trust_cast end in a trust refusal, and not in some other failure?
trust_refused() { [[ "$1" != 0 ]] && grep -q "not trusted" "$root/out/stderr" && grep -q "$root" "$root/out/stderr" && [[ ! -e "$root/out/claude.args" ]]; }
trust_cast none DIRECTOR_SHIM_BIN="$root/no-such-shim" && trc=0 || trc=$?
# the control only counts when the cast really failed for the unrelated reason it was given
if [[ "$trc" -ne 0 ]] && grep -q "shim not executable" "$root/out/stderr" && ! trust_refused "$trc"; then
  ok "trust: a cast that fails for an unrelated reason does not read as a trust refusal"
else
  bad "trust: the unrelated-failure control did not see the failure it was given, or it read as a trust refusal" "rc=$trc $(cat "$root/out/stderr")"
fi
if trust_cast "{\"projects\":{\"$root\":{\"hasTrustDialogAccepted\":false}}}"; then
  bad "trust: a folder recorded as not trusted was launched into" "$(cat "$root/out/stderr")"
else
  grep -q "not trusted" "$root/out/stderr" && grep -q "$root" "$root/out/stderr" && [[ ! -e "$root/out/claude.args" ]] \
    && ok "trust: a folder recorded as not trusted is refused with a plain error and no harness starts" \
    || bad "trust: refusal message or a harness started" "$(cat "$root/out/stderr")"
fi
# the error names the folder and the one step that trusts it, so a re-cast is one act
trust_cast "{\"projects\":{\"$root\":{\"hasTrustDialogAccepted\":false}}}" || true
grep -qF "cd $(printf %q "$root") && claude" "$root/out/stderr" && grep -q "Yes, I trust this folder" "$root/out/stderr" && grep -q "claude" "$root/out/stderr" \
  && ok "trust: the refusal names the folder and the step that trusts it" \
  || bad "trust: the refusal does not name the folder and the trusting step" "$(cat "$root/out/stderr")"
if trust_cast "{\"projects\":{\"$root\":{\"hasTrustDialogAccepted\":true}}}"; then
  ok "trust: a folder recorded as trusted launches"
else
  bad "trust: a trusted folder was refused" "$(cat "$root/out/stderr")"
fi
if trust_cast none; then
  ok "trust: with no host record the launcher does not guess and launches"
else
  bad "trust: no record was refused" "$(cat "$root/out/stderr")"
fi
# the host's record lives in CLAUDE_CONFIG_DIR when that is set, as claude reads it
cfg="$root/trustcfg"; mkdir -p "$cfg"
printf '%s\n' "{\"projects\":{\"$root\":{\"hasTrustDialogAccepted\":false}}}" > "$cfg/.claude.json"
trust_cast "{\"projects\":{\"$root\":{\"hasTrustDialogAccepted\":true}}}" CLAUDE_CONFIG_DIR="$cfg" && trc=0 || trc=$?
if trust_refused "$trc"; then
  ok "trust: the record in CLAUDE_CONFIG_DIR wins over HOME's"
else
  bad "trust: CLAUDE_CONFIG_DIR's record says not trusted but HOME's says trusted, and the launch went on" "$(cat "$root/out/stderr")"
fi
printf '%s\n' "{\"projects\":{\"$root\":{\"hasTrustDialogAccepted\":true}}}" > "$cfg/.claude.json"
if trust_cast "{\"projects\":{\"$root\":{\"hasTrustDialogAccepted\":false}}}" CLAUDE_CONFIG_DIR="$cfg"; then
  ok "trust: a trusting record in CLAUDE_CONFIG_DIR launches even where HOME's does not"
else
  bad "trust: CLAUDE_CONFIG_DIR's trusting record was ignored" "$(cat "$root/out/stderr")"
fi
# no readable record: the launch goes on and the spawn line says the check did not happen
trust_cast none || true
grep -q "trust not checked: no host record" "$root/out/stderr" \
  && ok "trust: with no host record the spawn line says trust was not checked" \
  || bad "trust: the spawn line is silent when no record exists" "$(cat "$root/out/stderr")"
if trust_cast "{\"projects\":{\"$(dirname "$root")\":{\"hasTrustDialogAccepted\":true}}}"; then
  ok "trust: a folder under a trusted parent launches"
else
  bad "trust: a folder under a trusted parent was refused" "$(cat "$root/out/stderr")"
fi

# --- 11. the shim default resolves under ~/.director, no env var needed ------
mkdir -p "$root/.director/bin"
cp "$root/bin/director-mcp" "$root/.director/bin/director-mcp"
if env -i PATH="$root/bin:/usr/bin:/bin" HOME="$root" TMPDIR="$root" \
     MARVEL_ROLE=builder MARVEL_SESSION=verify-default-0 \
     WARDROBE_ROOT="$root/wardrobe/contents" TWIN_CWD="$root" \
     DIRECTOR_TEAM=fleet DIRECTOR_WORKSPACE=verifyws \
     "$LAUNCH" >"$root/out/stdout" 2>"$root/out/stderr"; then
  grep -q "$root/.director/bin/director-mcp" "$root/out/claude.args" \
    && ok "DIRECTOR_SHIM_BIN unset: the shim resolves to ~/.director/bin/director-mcp" \
    || bad "shim default path" "$(cat "$root/out/claude.args")"
else
  bad "cast with DIRECTOR_SHIM_BIN unset" "$(cat "$root/out/stderr")"
fi

# --- 12. a missing shim still refuses, and says where to put one -------------
rm -f "$root/.director/bin/director-mcp"
if env -i PATH="$root/bin:/usr/bin:/bin" HOME="$root" TMPDIR="$root" \
     MARVEL_ROLE=builder MARVEL_SESSION=verify-noshim-0 \
     WARDROBE_ROOT="$root/wardrobe/contents" TWIN_CWD="$root" \
     DIRECTOR_TEAM=fleet DIRECTOR_WORKSPACE=verifyws \
     "$LAUNCH" >/dev/null 2>"$root/out/stderr"; then
  bad "a cast with no shim anywhere was allowed"
else
  grep -q "not executable" "$root/out/stderr" && grep -q "DIRECTOR_SHIM_BIN" "$root/out/stderr" \
    && ok "no shim: refused, naming both the default path and the override" \
    || bad "missing-shim refusal message" "$(cat "$root/out/stderr")"
fi

# --- the wardrobe root defaults to the sideshow store (aae-orc-s0qqb) ---------
# Once wardrobe installs as a pack, the store holds packs/wardrobe/<version>/ with
# contents/ and scripts/, and current names the active version. With no
# WARDROBE_ROOT, the launcher reads <store>/packs/wardrobe/current/contents when
# that exists, hands slice.sh the resolved version path (never the word current),
# and falls back to the checkout path when it does not. The store is
# $SIDESHOW_HOME, else $HOME/.local/share/sideshow (sideshow's SideshowDir).
mkpack() { # store, version: an installed wardrobe pack with a recording slice.sh
  mkdir -p "$1/packs/wardrobe/$2/contents/roles" "$1/packs/wardrobe/$2/scripts"
  cp "$root/wardrobe/scripts/slice.sh" "$1/packs/wardrobe/$2/scripts/slice.sh"
  # the stub records into ../../out of its own path, which is packs/wardrobe/out here
  mkdir -p "$1/packs/wardrobe/out"
}
store_cast() { # extra KEY=VALUE pairs; HOME is the harness root, WARDROBE_ROOT is unset
  rm -f "$root/out/claude.args"
  env -i \
    PATH="$root/bin:/usr/bin:/bin" HOME="$root" TMPDIR="$root" \
    MARVEL_ROLE=builder MARVEL_SESSION=verify-store-0 \
    DIRECTOR_SHIM_BIN="$root/bin/director-mcp" TWIN_CWD="$root" \
    DIRECTOR_TEAM=fleet DIRECTOR_WORKSPACE=verifyws \
    "$@" "$LAUNCH" >"$root/out/stdout" 2>"$root/out/stderr"
}
slice_root() { head -n 1 "$1/packs/wardrobe/out/slice.args"; }

store="$root/store"
mkpack "$store" 0.3.0
ln -s 0.3.0 "$store/packs/wardrobe/current"
if store_cast SIDESHOW_HOME="$store"; then
  got="$(slice_root "$store")"
  [[ "$got" == "$store/packs/wardrobe/0.3.0/contents" ]] \
    && ok "store with current -> 0.3.0: slice.sh gets the resolved version path, not 'current'" \
    || bad "store default resolves current" "slice root was '$got'"
else
  bad "a cast with current -> 0.3.0 in the sideshow store" "$(cat "$root/out/stderr")"
fi

# the same store at sideshow's own default location, no SIDESHOW_HOME
dstore="$root/.local/share/sideshow"
mkpack "$dstore" 0.4.1
ln -s 0.4.1 "$dstore/packs/wardrobe/current"
if store_cast; then
  got="$(slice_root "$dstore")"
  [[ "$got" == "$dstore/packs/wardrobe/0.4.1/contents" ]] \
    && ok "no SIDESHOW_HOME: the store under ~/.local/share/sideshow is read" \
    || bad "default store location" "slice root was '$got'"
else
  bad "a cast with the default sideshow store" "$(cat "$root/out/stderr")"
fi

# an absolute current is followed as it stands
astore="$root/astore"
mkpack "$astore" 0.5.0
ln -s "$astore/packs/wardrobe/0.5.0" "$astore/packs/wardrobe/current"
if store_cast SIDESHOW_HOME="$astore"; then
  got="$(slice_root "$astore")"
  [[ "$got" == "$astore/packs/wardrobe/0.5.0/contents" ]] \
    && ok "an absolute current symlink resolves to its version path" \
    || bad "absolute current" "slice root was '$got'"
else
  bad "a cast with an absolute current link" "$(cat "$root/out/stderr")"
fi

# an explicit WARDROBE_ROOT still wins over the store. The earlier casts left their
# own record in $root/out/slice.args (same root), and store_cast clears only
# claude.args, so clear the record first: a stale one would let this case pass when
# the store overrode the explicit root (the store's stub writes elsewhere).
rm -f "$root/out/slice.args"
if store_cast SIDESHOW_HOME="$store" WARDROBE_ROOT="$root/wardrobe/contents"; then
  [[ "$(head -n 1 "$root/out/slice.args")" == "$root/wardrobe/contents" ]] \
    && ok "WARDROBE_ROOT set: it wins over the sideshow store" \
    || bad "explicit WARDROBE_ROOT" "slice root was '$(head -n 1 "$root/out/slice.args")'"
else
  bad "a cast with WARDROBE_ROOT and a store" "$(cat "$root/out/stderr")"
fi

# no wardrobe in the store: the checkout path is the default, as before
estore="$root/estore"; mkdir -p "$estore/packs"
mkdir -p "$root/.local/share/wardrobe/contents/roles" "$root/.local/share/wardrobe/scripts" "$root/.local/share/out"
cp "$root/wardrobe/scripts/slice.sh" "$root/.local/share/wardrobe/scripts/slice.sh"
if store_cast SIDESHOW_HOME="$estore"; then
  [[ "$(head -n 1 "$root/.local/share/out/slice.args")" == "$root/.local/share/wardrobe/contents" ]] \
    && ok "a store with no wardrobe pack: the checkout default is used" \
    || bad "checkout fallback" "slice root was '$(head -n 1 "$root/.local/share/out/slice.args" 2>&1)'"
else
  bad "a cast with an empty store and a checkout" "$(cat "$root/out/stderr")"
fi

# a current link whose contents/ is missing is not a wardrobe root: fall back too
bstore="$root/bstore"; mkdir -p "$bstore/packs/wardrobe/0.6.0"
ln -s 0.6.0 "$bstore/packs/wardrobe/current"
if store_cast SIDESHOW_HOME="$bstore"; then
  [[ "$(head -n 1 "$root/.local/share/out/slice.args")" == "$root/.local/share/wardrobe/contents" ]] \
    && ok "current without contents/: the checkout default is used" \
    || bad "current without contents" "slice root was '$(head -n 1 "$root/.local/share/out/slice.args" 2>&1)'"
else
  bad "a cast with a store whose current has no contents" "$(cat "$root/out/stderr")"
fi

# --- the session's role reaches the shim, so it reads its role inbox ----------
# Without it the shim holds no role, role://<team>/<role> mail is accepted and
# never read, and the roster cannot resolve a holder.
if cast reviewer; then
  miss=""
  in_mcp DIRECTOR_ROLE reviewer          || miss+=" mcp"
  in_env DIRECTOR_ROLE reviewer claude.env || miss+=" env"
  [[ -z "$miss" ]] && ok "reviewer: DIRECTOR_ROLE reaches mcp_json and the session environment" \
                   || bad "role lever" "missing:$miss"
else
  bad "reviewer cast" "$(cat "$root/out/stderr")"
fi
if cast reviewer DIRECTOR_ROLE='rev.iewer'; then
  bad "malformed role" "a role with a dot was accepted"
else
  grep -q "refusing role" "$root/out/stderr" \
    && ok "a role outside [A-Za-z0-9_-] is refused before it becomes a subject" \
    || bad "malformed-role refusal message" "$(cat "$root/out/stderr")"
fi

# --- the claude reviewer seat is cast as wardrobe role/reviewer ---------------
# The manifest row is claude-reviewer (a claude seat beside the codex reviewer),
# and wardrobe has no role by that name. Without the mapping the slice lookup
# asks wardrobe for role/claude-reviewer and the seat gets no role text.
if cast claude-reviewer; then
  miss=""
  grep -qx "stub slice for reviewer" "$root/out/claude.args" || miss+=" slice"
  grep -q "wardrobe role/reviewer for the manifest role claude-reviewer" "$root/out/claude.args" || miss+=" cast-line"
  grep -q "Your scope" "$root/out/claude.args" && miss+=" unexpected-scope"
  [[ -z "$miss" ]] && ok "claude-reviewer: cast as role/reviewer with the reviewer slice and no scope" \
                   || bad "claude-reviewer mapping" "missing:$miss"
else
  bad "claude-reviewer cast" "$(cat "$root/out/stderr")"
fi

# --- the general builder's scope matches the wrapper's (director#161) ---------
# A seat launched without the cast wrapper reads its scope from this script, so
# the list must match the wrapper's row, director included.
builder_scope="general (kos, director, fleet CI, stave, sidestep, bloomctl, critic, beadle, curtain, ThreeDoors, BetterDials)"
if cast builder; then
  grep -qF "Your scope, set at cast time and recorded by the supervisor: $builder_scope." "$root/out/claude.args" \
    && ok "builder: cast with the general scope, director included" \
    || bad "builder scope" "$(grep -o 'Your scope[^.]*' "$root/out/claude.args")"
else
  bad "builder cast" "$(cat "$root/out/stderr")"
fi

# --- a research-supervisor is a supervisor at the global tier (R-94, amended) --
# R-94 as amended (RULED 2026-09-24, director#77); the operator reaffirmed on
# 2026-09-26 that research-supervisors hold the supervisor global role, so they
# hold a global address. The global role word stays supervisor: the shim accepts only
# supervisor and director. A worker beside it still gets nothing.
if cast research-supervisor "${GLOBAL_ON[@]}"; then
  miss=""
  in_mcp DIRECTOR_GLOBAL_ROLE supervisor               || miss+=" mcp:role"
  in_mcp DIRECTOR_CLUSTER "$FX_CLUSTER"                      || miss+=" mcp:cluster"
  in_env DIRECTOR_GLOBAL_ROLE supervisor claude.env    || miss+=" env:role"
  in_env DIRECTOR_GLOBAL_ROLE supervisor preflight.env || miss+=" preflight:role"
  grep -q "global://$FX_CLUSTER/supervisor" "$root/out/stderr" || miss+=" address"
  [[ -z "$miss" ]] && ok "research-supervisor: global role supervisor on mcp_json, the session and the pre-flight, address global://$FX_CLUSTER/supervisor" \
                   || bad "research-supervisor global tier" "missing:$miss"
else
  bad "research-supervisor cast" "$(cat "$root/out/stderr")"
fi
if cast builder "${GLOBAL_ON[@]}"; then
  if has_mcp DIRECTOR_GLOBAL_ROLE || has_env DIRECTOR_GLOBAL_ROLE claude.env; then
    bad "builder beside research-supervisor" "a worker received a global role"
  else
    ok "builder beside research-supervisor: still no global role"
  fi
else
  bad "builder cast" "$(cat "$root/out/stderr")"
fi

# --- exactly one system prompt reaches claude (aae-orc-1vq6z) -----------------
# claude keeps only the LAST --append-system-prompt, so a second flag in "$@"
# (marvel's one-line identity, or a wrapper's full cast) silently replaces the
# launcher's slice. The launcher strips every pair from "$@" and passes one.
cast_with() { # role, then args for the launcher (marvel's trailing args)
  local role="$1"; shift
  rm -f "$root/out/claude.env" "$root/out/claude.args" "$root/out/preflight.env"
  env -i \
    PATH="$root/bin:/usr/bin:/bin" HOME="$root" TMPDIR="$root" \
    MARVEL_ROLE="$role" MARVEL_SESSION="verify-$role-0" \
    WARDROBE_ROOT="$root/wardrobe/contents" \
    DIRECTOR_SHIM_BIN="$root/bin/director-mcp" \
    TWIN_CWD="$root" \
    DIRECTOR_TEAM=fleet DIRECTOR_WORKSPACE=verifyws \
    "$LAUNCH" "$@" >"$root/out/stdout" 2>"$root/out/stderr"
}
# claude.args holds one argument per line; a prompt spans lines, a flag never.
flags() { grep -cx -- '--append-system-prompt' "$root/out/claude.args"; }
args_has() { grep -qF -- "$1" "$root/out/claude.args"; }
one_prompt() { # name, then args; then checks as has:TEXT or not:TEXT
  local name="$1"; shift
  local -a launch=() checks=()
  while (($#)) && [[ "$1" != --checks ]]; do launch+=("$1"); shift; done
  shift
  checks=("$@")
  if ! cast_with builder ${launch[@]+"${launch[@]}"}; then bad "$name" "$(cat "$root/out/stderr")"; return; fi
  local miss="" c
  [[ "$(flags)" == 1 ]] || miss+=" flags=$(flags)"
  for c in "${checks[@]}"; do
    case "$c" in
      has:*) args_has "${c#has:}" || miss+=" missing[${c#has:}]";;
      not:*) args_has "${c#not:}" && miss+=" unexpected[${c#not:}]";;
    esac
  done
  [[ -z "$miss" ]] && ok "$name" || bad "$name" "$miss"
}
wrapper_prompt="You are cast as wardrobe role/builder for the manifest role builder in team fleet. WRAPPER-SCOPE-MARK"$'\n\n'"wrapper-rendered slice"
one_prompt "no caller flag: one prompt, the launcher's slice" \
  --checks has:"stub slice for builder"
one_prompt "marvel's one-liner is folded in after the slice, one flag" \
  --append-system-prompt "You are verify-builder-0 (role: builder)" \
  --checks has:"stub slice for builder" has:"You are verify-builder-0 (role: builder)"
one_prompt "a wrapper's full cast is used as the one prompt, not duplicated" \
  --append-system-prompt "$wrapper_prompt" \
  --checks has:WRAPPER-SCOPE-MARK not:"stub slice for builder"
one_prompt "wrapper cast plus marvel's one-liner: still one flag, both texts" \
  --append-system-prompt "$wrapper_prompt" --append-system-prompt "You are verify-builder-0 (role: builder)" \
  --checks has:WRAPPER-SCOPE-MARK has:"You are verify-builder-0 (role: builder)"
one_prompt "the --append-system-prompt=value form is stripped too" \
  "--append-system-prompt=You are verify-builder-0 (role: builder)" \
  --checks has:"stub slice for builder" has:"You are verify-builder-0 (role: builder)" not:"--append-system-prompt="
one_prompt "other caller args pass through untouched" \
  --settings /tmp/policy.json --append-system-prompt "x" --session-id abc \
  --checks has:"--settings" has:"/tmp/policy.json" has:"--session-id" has:abc

# --- overlays are state, not code: they live under the director home ---------
# The default overlay root is ${DIRECTOR_HOME:-$HOME/.director}/overlays, never
# the launcher's own directory. An installed launcher is a versioned directory
# behind a symlink; an overlay beside it would vanish at the next install, and
# a launcher run through a symlink would look for it in ~/.director/bin.
# The launcher needs jq to attach an overlay; env -i narrows PATH, so link it in.
if jqbin="$(command -v jq)"; then ln -sf "$jqbin" "$root/bin/jq"; fi
printf '{"env":{"OVERLAY_MARK":"%s"}}\n' home > "$root/overlay-home.json"
printf '{"env":{"OVERLAY_MARK":"%s"}}\n' dirhome > "$root/overlay-dirhome.json"
printf '{"env":{"OVERLAY_MARK":"%s"}}\n' explicit > "$root/overlay-explicit.json"
printf '{"env":{"OVERLAY_MARK":"%s"}}\n' beside > "$root/overlay-beside.json"
merged_mark() { # the OVERLAY_MARK in the --settings file claude was handed, or none
  local f
  f="$(grep -A1 -x -- '--settings' "$root/out/claude.args" | tail -1)"
  [[ -n "$f" && -f "$f" ]] && jq -r '.env.OVERLAY_MARK // "none"' "$f" || echo none
}
overlay_case() { # name, expected mark, then extra KEY=VALUE pairs for cast
  local name="$1" want="$2"; shift 2
  if cast builder "$@"; then
    local got; got="$(merged_mark)"
    [[ "$got" == "$want" ]] && ok "$name" || bad "$name" "overlay mark $got, want $want"
  else
    bad "$name" "$(cat "$root/out/stderr")"
  fi
}
# A launcher copy with an overlays/ directory beside it, as an install tree or a
# checkout would have. Its overlay must NOT be picked up.
mkdir -p "$root/inst/overlays/by-role" "$root/.director/overlays/by-role" \
         "$root/dhome/overlays/by-role" "$root/explicit/by-role"
cp "$LAUNCH" "$root/inst/cast-launch.sh"
cp "$root/overlay-beside.json" "$root/inst/overlays/by-role/builder.json"
LAUNCH_SAVED="$LAUNCH"; LAUNCH="$root/inst/cast-launch.sh"

overlay_case "no overlay anywhere but beside the launcher: none is attached" none
cp "$root/overlay-home.json" "$root/.director/overlays/by-role/builder.json"
overlay_case "the default overlay root is \$HOME/.director/overlays" home
cp "$root/overlay-dirhome.json" "$root/dhome/overlays/by-role/builder.json"
overlay_case "DIRECTOR_HOME moves the default overlay root" dirhome DIRECTOR_HOME="$root/dhome"
cp "$root/overlay-explicit.json" "$root/explicit/by-role/builder.json"
overlay_case "MARVEL_OVERLAY_ROOT still wins over the default" explicit \
  DIRECTOR_HOME="$root/dhome" MARVEL_OVERLAY_ROOT="$root/explicit"

# The same launcher run through a symlink, the way ~/.director/bin/cast-launch
# is: it still resolves the home overlay and nothing beside the link.
mkdir -p "$root/linkbin"
ln -s "$root/inst/cast-launch.sh" "$root/linkbin/cast-launch"
cp "$root/overlay-beside.json" "$root/linkbin/builder.json"
LAUNCH="$root/linkbin/cast-launch"
overlay_case "a launcher run through a symlink uses the home overlay" home
LAUNCH="$LAUNCH_SAVED"

# --- infra-builder: the builder role, with a scope from the environment --------
# A manifest role with no row falls through to WROLE=$MARVEL_ROLE, and there is
# no wardrobe role named infra-builder, so the cast would slice nothing. The row
# maps it to builder. Its default scope is generic on purpose: this repo is
# public, and the exact scope lives in the private seat file, which passes it
# in CAST_SCOPE.
if cast infra-builder; then
  grep -q "stub slice for builder" "$root/out/claude.args" \
    && ok "infra-builder: slices the wardrobe builder role" \
    || bad "infra-builder: slices the wardrobe builder role" "$(cat "$root/out/claude.args")"
  grep -q "Your scope, set at cast time and recorded by the supervisor: the infra checkout and its MCP, as named in the private seat file; production is read-only." "$root/out/claude.args" \
    && ok "infra-builder: the default scope is the generic one" \
    || bad "infra-builder: the default scope is the generic one"
else
  bad "infra-builder cast" "$(cat "$root/out/stderr")"
fi
if cast infra-builder CAST_SCOPE="CAST-SCOPE-MARK only"; then
  grep -q "recorded by the supervisor: CAST-SCOPE-MARK only." "$root/out/claude.args" \
    && ok "CAST_SCOPE replaces the default scope" \
    || bad "CAST_SCOPE replaces the default scope" "$(cat "$root/out/claude.args")"
  grep -q "as named in the private seat file" "$root/out/claude.args" \
    && bad "CAST_SCOPE leaves no trace of the default" || ok "CAST_SCOPE leaves no trace of the default"
else
  bad "infra-builder cast with CAST_SCOPE" "$(cat "$root/out/stderr")"
fi
if cast builder CAST_SCOPE="BUILDER-SCOPE-MARK"; then
  grep -q "recorded by the supervisor: BUILDER-SCOPE-MARK." "$root/out/claude.args" \
    && ok "CAST_SCOPE works for any role, builder included" \
    || bad "CAST_SCOPE works for any role, builder included"
else
  bad "builder cast with CAST_SCOPE" "$(cat "$root/out/stderr")"
fi

# --- scoped-builder: the builder role, scope only from CAST_SCOPE ---------------
# A manifest role with no row falls through to WROLE=$MARVEL_ROLE, and there is
# no role named scoped-builder. The row maps it to builder with an empty
# default scope, so the scope comes only from CAST_SCOPE and no scope text is
# published in this public file.
if cast scoped-builder CAST_SCOPE="SCOPED-SCOPE-MARK only"; then
  grep -q "stub slice for builder" "$root/out/claude.args" \
    && ok "scoped-builder: slices the builder role" \
    || bad "scoped-builder: slices the builder role" "$(cat "$root/out/claude.args")"
  grep -q "recorded by the supervisor: SCOPED-SCOPE-MARK only." "$root/out/claude.args" \
    && ok "scoped-builder: the scope comes from CAST_SCOPE" \
    || bad "scoped-builder: the scope comes from CAST_SCOPE" "$(cat "$root/out/claude.args")"
else
  bad "scoped-builder cast with CAST_SCOPE" "$(cat "$root/out/stderr")"
fi
if cast scoped-builder; then
  bad "scoped-builder: a cast with CAST_SCOPE unset was allowed" "$(cat "$root/out/claude.args")"
else
  grep -q "CAST_SCOPE" "$root/out/stderr" \
    && ok "scoped-builder: with CAST_SCOPE unset the cast is refused, naming CAST_SCOPE" \
    || bad "scoped-builder: the refusal does not name CAST_SCOPE" "$(cat "$root/out/stderr")"
  [[ ! -e "$root/out/claude.args" ]] \
    && ok "scoped-builder: the refused cast never launched claude" \
    || bad "scoped-builder: the refused cast launched claude"
fi
if cast scoped-builder CAST_SCOPE=""; then
  bad "scoped-builder: an empty CAST_SCOPE was allowed"
else
  grep -q "CAST_SCOPE" "$root/out/stderr" \
    && ok "scoped-builder: an empty CAST_SCOPE is refused like an unset one" \
    || bad "scoped-builder: the empty-scope refusal does not name CAST_SCOPE" "$(cat "$root/out/stderr")"
fi

# --- hardware-builder: the builder role, scope only from CAST_SCOPE ------------
# The hardware builder seat (I-988) has no wardrobe role of its own, so
# without a row it would slice a role named hardware-builder. It maps to builder
# with an empty default scope and needs CAST_SCOPE, like scoped-builder.
if cast hardware-builder CAST_SCOPE="HW-SCOPE-MARK only"; then
  grep -q "stub slice for builder" "$root/out/claude.args" \
    && ok "hardware-builder: slices the builder role" \
    || bad "hardware-builder: slices the builder role" "$(cat "$root/out/claude.args")"
  grep -q "recorded by the supervisor: HW-SCOPE-MARK only." "$root/out/claude.args" \
    && ok "hardware-builder: the scope comes from CAST_SCOPE" \
    || bad "hardware-builder: the scope comes from CAST_SCOPE" "$(cat "$root/out/claude.args")"
else
  bad "hardware-builder cast with CAST_SCOPE" "$(cat "$root/out/stderr")"
fi
if cast hardware-builder; then
  bad "hardware-builder: a cast with CAST_SCOPE unset was allowed" "$(cat "$root/out/claude.args")"
else
  grep -q "CAST_SCOPE" "$root/out/stderr" \
    && ok "hardware-builder: with CAST_SCOPE unset the cast is refused, naming CAST_SCOPE" \
    || bad "hardware-builder: the refusal does not name CAST_SCOPE" "$(cat "$root/out/stderr")"
  [[ ! -e "$root/out/claude.args" ]] \
    && ok "hardware-builder: the refused cast never launched claude" \
    || bad "hardware-builder: the refused cast launched claude"
fi
if cast hardware-builder CAST_SCOPE=""; then
  bad "hardware-builder: an empty CAST_SCOPE was allowed"
else
  grep -q "CAST_SCOPE" "$root/out/stderr" \
    && ok "hardware-builder: an empty CAST_SCOPE is refused like an unset one" \
    || bad "hardware-builder: the empty-scope refusal does not name CAST_SCOPE" "$(cat "$root/out/stderr")"
fi

# --- usher track builders: the builder role, scope only from CAST_SCOPE ---------
# usher-track-2-builder and usher-track-3-builder have no wardrobe role of their
# own, so without a row they would slice a role named after themselves. Each maps
# to builder with an empty default scope and needs CAST_SCOPE, like scoped-builder.
for utrole in usher-track-2-builder usher-track-3-builder; do
  if cast "$utrole" CAST_SCOPE="UT-SCOPE-MARK only"; then
    grep -q "stub slice for builder" "$root/out/claude.args" \
      && ok "$utrole: slices the builder role" \
      || bad "$utrole: slices the builder role" "$(cat "$root/out/claude.args")"
    grep -q "recorded by the supervisor: UT-SCOPE-MARK only." "$root/out/claude.args" \
      && ok "$utrole: the scope comes from CAST_SCOPE" \
      || bad "$utrole: the scope comes from CAST_SCOPE" "$(cat "$root/out/claude.args")"
  else
    bad "$utrole cast with CAST_SCOPE" "$(cat "$root/out/stderr")"
  fi
  if cast "$utrole"; then
    bad "$utrole: a cast with CAST_SCOPE unset was allowed" "$(cat "$root/out/claude.args")"
  else
    grep -q "CAST_SCOPE" "$root/out/stderr" \
      && ok "$utrole: with CAST_SCOPE unset the cast is refused, naming CAST_SCOPE" \
      || bad "$utrole: the refusal does not name CAST_SCOPE" "$(cat "$root/out/stderr")"
    [[ ! -e "$root/out/claude.args" ]] \
      && ok "$utrole: the refused cast never launched claude" \
      || bad "$utrole: the refused cast launched claude"
  fi
done

# --- test-architect-b: the usher manifest's second test-architect seat -----------
# marvel refuses replicas 2 on a role with a max-age arm, so usher gets a second
# test-architect seat as its own manifest role. It has no wardrobe role of its own,
# so without a row it would slice a role named test-architect-b, which does not exist.
if cast test-architect-b; then
  grep -q "stub slice for test-architect$" "$root/out/claude.args" \
    && ok "test-architect-b: slices the test-architect role" \
    || bad "test-architect-b: slices the test-architect role" "$(cat "$root/out/claude.args")"
else
  bad "test-architect-b cast" "$(cat "$root/out/stderr")"
fi

# --- I-852 A/B seats: a name pattern, the builder role, scope only from CAST_SCOPE ---
# ab852-p1a to ab852-p3b have no wardrobe role of their own, so without a row each
# slices a role named after itself and slice.sh refuses it. One pattern row maps them
# to builder with an empty default scope, and they need CAST_SCOPE.
for abrole in ab852-p1a ab852-p3b; do
  if cast "$abrole" CAST_SCOPE="AB-SCOPE-MARK only"; then
    grep -q "stub slice for builder$" "$root/out/claude.args" \
      && ok "$abrole: slices the builder role" \
      || bad "$abrole: slices the builder role" "$(cat "$root/out/claude.args")"
    grep -q "recorded by the supervisor: AB-SCOPE-MARK only." "$root/out/claude.args" \
      && ok "$abrole: the scope comes from CAST_SCOPE" \
      || bad "$abrole: the scope comes from CAST_SCOPE" "$(cat "$root/out/claude.args")"
  else
    bad "$abrole cast with CAST_SCOPE" "$(cat "$root/out/stderr")"
  fi
  if cast "$abrole"; then
    bad "$abrole: a cast with CAST_SCOPE unset was allowed" "$(cat "$root/out/claude.args")"
  else
    grep -q "CAST_SCOPE" "$root/out/stderr" \
      && ok "$abrole: with CAST_SCOPE unset the cast is refused, naming CAST_SCOPE" \
      || bad "$abrole: the refusal does not name CAST_SCOPE" "$(cat "$root/out/stderr")"
    [[ ! -e "$root/out/claude.args" ]] \
      && ok "$abrole: the refused cast never launched claude" \
      || bad "$abrole: the refused cast launched claude"
  fi
done

# --- rows carried over from the installed copy: mythos-architect and builder-i804 ----
for pairrole in mythos-architect:architect builder-i804:builder; do
  mrole="${pairrole%%:*}"; wrole="${pairrole##*:}"
  if cast "$mrole" CAST_SCOPE="ROW-SCOPE-MARK"; then
    grep -q "stub slice for $wrole$" "$root/out/claude.args" \
      && ok "$mrole: slices the $wrole role" \
      || bad "$mrole: slices the $wrole role" "$(cat "$root/out/claude.args")"
  else
    bad "$mrole cast" "$(cat "$root/out/stderr")"
  fi
done

# builder-i804 carries no scope text of its own either, so it needs CAST_SCOPE too.
if cast builder-i804; then
  bad "builder-i804: a cast with CAST_SCOPE unset was allowed" "$(cat "$root/out/claude.args")"
else
  grep -q "CAST_SCOPE" "$root/out/stderr" \
    && ok "builder-i804: with CAST_SCOPE unset the cast is refused, naming CAST_SCOPE" \
    || bad "builder-i804: the refusal does not name CAST_SCOPE" "$(cat "$root/out/stderr")"
  [[ ! -e "$root/out/claude.args" ]] \
    && ok "builder-i804: the refused cast never launched claude" \
    || bad "builder-i804: the refused cast launched claude"
fi

# --- clean-room mode: a per-seat config directory, no shim, a settings dry run ---
# wardrobe finding-wardrobe-keku items 1, 3 and 4. CAST_CLEAN_ROOM_DIR names a
# fresh per-seat CLAUDE_CONFIG_DIR outside the operator's; the seat gets no
# director shim and no bus; CAST_CLEAN_ROOM_DRY_RUN=1 writes and prints the seat's
# settings file and launches nothing. Sign-in is out of scope: the mode neither
# reads nor creates a credential. The default mode is covered by every case above.
crp="$(cd -P "$root" && pwd -P)"
mkdir -p "$root/cr"
cr_cast() { # dir name under $root/cr, then extra KEY=VALUE pairs
  local d="$1"; shift
  cast builder CAST_SCOPE="CR-SCOPE-MARK only" CAST_CLEAN_ROOM_DIR="$root/cr/$d" "$@"
}
if cr_cast seat1; then
  grep -q "stub slice for builder" "$root/out/claude.args" \
    && ok "clean-room: the cast still slices the role" \
    || bad "clean-room: slices the role" "$(cat "$root/out/claude.args")"
  in_env CLAUDE_CONFIG_DIR "$crp/cr/seat1" claude.env \
    && ok "clean-room: claude runs with CLAUDE_CONFIG_DIR set to the given path" \
    || bad "clean-room: CLAUDE_CONFIG_DIR" "$(grep '^CLAUDE_CONFIG_DIR' "$root/out/claude.env" || echo unset)"
  ! grep -q "director-mcp" "$root/out/claude.args" && grep -q '{"mcpServers":{}}' "$root/out/claude.args" \
    && ok "clean-room: claude is handed no director shim, only an empty strict MCP config" \
    || bad "clean-room: no shim" "$(cat "$root/out/claude.args")"
  [[ ! -e "$root/out/preflight.env" ]] \
    && ok "clean-room: the bus pre-flight never ran" \
    || bad "clean-room: the shim pre-flight ran"
  ! grep -q -e '^DIRECTOR_' -e '^NATS_URL=' -e '^RELAY_LOG=' "$root/out/claude.env" \
    && ok "clean-room: claude inherits no DIRECTOR_*, NATS_URL or RELAY_LOG" \
    || bad "clean-room: bus variables leaked" "$(grep -e '^DIRECTOR_' -e '^NATS_URL=' -e '^RELAY_LOG=' "$root/out/claude.env")"
  ! grep -q -e 'dangerously-load-development-channels' "$root/out/claude.args" \
    && ok "clean-room: no development-channel cue (it needs the shim)" \
    || bad "clean-room: the channel cue was passed"
  [[ -f "$root/cr/seat1/cast-settings.json" && "$(grep -A1 -x -e '--settings' "$root/out/claude.args" | tail -1)" == "$crp/cr/seat1/cast-settings.json" ]] \
    && ok "clean-room: the seat's settings file is written in its config directory and passed as --settings" \
    || bad "clean-room: settings file" "$(cat "$root/out/claude.args")"
else
  bad "clean-room cast" "$(cat "$root/out/stderr")"
fi
printf '%s\n' '{"autoMemoryEnabled":false}' > "$root/policy.json"
launch_args=(--settings "$root/policy.json")
[[ -e "$root/out/slice.args" ]] && mv "$root/out/slice.args" "$root/out/slice.args.earlier"
if cr_cast seat2 CAST_CLEAN_ROOM_DRY_RUN=1; then
  [[ ! -e "$root/out/claude.args" ]] && ok "clean-room dry run: claude was not launched" \
    || bad "clean-room dry run: claude was launched"
  [[ ! -e "$root/out/slice.args" ]] && ok "clean-room dry run: nothing was sliced and no spawn line was written" \
    || bad "clean-room dry run: the role was sliced"
  [[ "$(cat "$root/cr/seat2/cast-settings.json")" == '{"autoMemoryEnabled":false}' ]] \
    && ok "clean-room dry run: the settings file carries marvel's policy" \
    || bad "clean-room dry run: settings content" "$(cat "$root/cr/seat2/cast-settings.json" 2>&1)"
  grep -q '"autoMemoryEnabled":false' "$root/out/stdout" && grep -q "$crp/cr/seat2/cast-settings.json" "$root/out/stdout" \
    && ok "clean-room dry run: the path and the settings are printed" \
    || bad "clean-room dry run: output" "$(cat "$root/out/stdout")"
else
  bad "clean-room dry run" "$(cat "$root/out/stderr")"
fi
launch_args=()
if cr_cast seat3 CAST_CLEAN_ROOM_DRY_RUN=1; then
  [[ "$(cat "$root/cr/seat3/cast-settings.json")" == '{}' ]] \
    && ok "clean-room dry run: with no policy the settings file is an empty object" \
    || bad "clean-room dry run: empty settings" "$(cat "$root/cr/seat3/cast-settings.json" 2>&1)"
else
  bad "clean-room dry run without a policy" "$(cat "$root/out/stderr")"
fi
if cast builder CAST_SCOPE="CR-SCOPE-MARK only" CAST_CLEAN_ROOM_DRY_RUN=1; then
  bad "clean-room: a dry run without a config directory was allowed"
else
  grep -q "CAST_CLEAN_ROOM_DIR" "$root/out/stderr" \
    && ok "clean-room: a dry run needs CAST_CLEAN_ROOM_DIR" \
    || bad "clean-room: dry-run refusal text" "$(cat "$root/out/stderr")"
fi
mkdir -p "$root/cr/used" && : > "$root/cr/used/other"
for refuse in "used:not empty" "../cr/x:absolute" ".claude:the operator's" ".claude/sub:the operator's"; do
  d="${refuse%%:*}"; why="${refuse#*:}"
  case "$d" in used|../cr/x) dir="$root/cr/$d";; *) dir="$root/$d";; esac
  [[ "$d" == "../cr/x" ]] && dir="cr/x"
  if cast builder CAST_SCOPE="CR-SCOPE-MARK only" CAST_CLEAN_ROOM_DIR="$dir"; then
    bad "clean-room: a config directory that is $why was allowed"
  else
    grep -q "CAST_CLEAN_ROOM_DIR" "$root/out/stderr" && [[ ! -e "$root/out/claude.args" ]] \
      && ok "clean-room: a config directory that is $why is refused and nothing launches" \
      || bad "clean-room: refusal for $why" "$(cat "$root/out/stderr")"
  fi
done

# The settings file is never written through a symlink, and a settings file left by
# an earlier dry run is reused.
mkdir -p "$root/cr/sym1"; printf 'VICTIM\n' > "$root/cr/victim"
ln -s "$root/cr/victim" "$root/cr/sym1/cast-settings.json"
if cr_cast sym1; then
  bad "clean-room: a cast-settings.json that is a symlink was allowed" "victim: $(cat "$root/cr/victim")"
else
  grep -q "CAST_CLEAN_ROOM_DIR" "$root/out/stderr" && [[ ! -e "$root/out/claude.args" ]] \
    && ok "clean-room: a cast-settings.json that is a symlink is refused and nothing launches" \
    || bad "clean-room: symlink refusal" "$(cat "$root/out/stderr")"
  [[ "$(cat "$root/cr/victim")" == VICTIM ]] \
    && ok "clean-room: the file the symlink points at was not written" \
    || bad "clean-room: the symlink target was written" "$(cat "$root/cr/victim")"
fi
if cr_cast seat2; then
  ok "clean-room: a directory holding only the earlier dry run's settings file is reused"
else
  bad "clean-room: reuse after a dry run" "$(cat "$root/out/stderr")"
fi
# The operator's directory is both $HOME/.claude and, when it is set, CLAUDE_CONFIG_DIR.
# With CLAUDE_CONFIG_DIR pointing elsewhere, a directory equal to, inside or around
# $HOME/.claude is still refused, and so is one that reaches it through a symlink.
mkdir -p "$root/.claude" "$root/elsewhere"
ln -s "$root/.claude" "$root/cr/dotlink"
for refuse in "$root/.claude:equal to the home one" "$root/.claude/x:inside the home one" \
              "$root/cr/dotlink/sub:inside the home one through a symlink" "$root/elsewhere/x:inside CLAUDE_CONFIG_DIR" \
              "$root/elsewhere:equal to CLAUDE_CONFIG_DIR"; do
  dir="${refuse%%:*}"; why="${refuse#*:}"
  if cast builder CAST_SCOPE="CR-SCOPE-MARK only" CLAUDE_CONFIG_DIR="$root/elsewhere" CAST_CLEAN_ROOM_DIR="$dir"; then
    bad "clean-room: with CLAUDE_CONFIG_DIR set, a config directory $why was allowed" "$dir"
  else
    grep -q "CAST_CLEAN_ROOM_DIR" "$root/out/stderr" && [[ ! -e "$root/out/claude.args" ]] \
      && ok "clean-room: with CLAUDE_CONFIG_DIR set, a config directory $why is refused and nothing launches" \
      || bad "clean-room: refusal with CLAUDE_CONFIG_DIR set for $why" "$(cat "$root/out/stderr")"
  fi
done
if cast builder CAST_SCOPE="CR-SCOPE-MARK only" CLAUDE_CONFIG_DIR="$root/elsewhere" CAST_CLEAN_ROOM_DIR="$root/cr/apart"; then
  ok "clean-room: with CLAUDE_CONFIG_DIR set, an unrelated config directory is accepted"
else
  bad "clean-room: an unrelated directory was refused with CLAUDE_CONFIG_DIR set" "$(cat "$root/out/stderr")"
fi

# A link planted at the settings name between the check and the rename must not carry
# the write out of the directory. The stub mktemp stands in for the race: the launcher
# calls it after its check and before its rename, so it plants the link there.
cat > "$root/bin/mktemp" <<'STUB'
#!/usr/bin/env bash
if [[ -n "${PLANT_LINK_TARGET:-}" && "${1:-}" == */.cast-settings.* ]]; then
  ln -s "$PLANT_LINK_TARGET" "$(dirname "$1")/cast-settings.json"
fi
exec /usr/bin/mktemp "$@"
STUB
chmod +x "$root/bin/mktemp"
mkdir -p "$root/cr/victimdir"
cast builder CAST_SCOPE="CR-SCOPE-MARK only" CAST_CLEAN_ROOM_DIR="$root/cr/race1" PLANT_LINK_TARGET="$root/cr/victimdir" || true
vleft="$(ls -A "$root/cr/victimdir")"
[[ -z "$vleft" ]] \
  && ok "clean-room: a link planted at the settings name before the rename carries nothing into the directory it points at" \
  || bad "clean-room: the settings file was moved through a planted link" "victimdir holds: $vleft"
if [[ -e "$root/out/claude.args" ]]; then
  [[ -f "$root/cr/race1/cast-settings.json" && ! -L "$root/cr/race1/cast-settings.json" ]] \
    && ok "clean-room: if the cast went on after the planted link, the settings file is a regular file" \
    || bad "clean-room: the cast went on with a settings file that is not a regular file"
else
  ok "clean-room: the cast stopped after the planted link and launched nothing"
fi

# marvel's control variables stay out of the seat: the socket, the heartbeat token
# file and any other MARVEL_* the daemon passes down.
if cr_cast seat5 MARVEL_SOCKET="$root/marvel.sock" MARVEL_HEARTBEAT_TOKEN_FILE="$root/hb.token" MARVEL_SEAT_URI=marvel://x/y MARVEL_WORKDIR="$root"; then
  ! grep -q '^MARVEL_' "$root/out/claude.env" \
    && ok "clean-room: claude inherits no MARVEL_* variable (socket, heartbeat token file, seat uri, workdir)" \
    || bad "clean-room: MARVEL_* leaked" "$(grep '^MARVEL_' "$root/out/claude.env")"
else
  bad "clean-room cast with MARVEL_* set" "$(cat "$root/out/stderr")"
fi

# No NATS_* variable reaches the seat: a credentials file path or a password file
# path is a way to the bus, not only the url.
if cr_cast seat6 NATS_URL=nats://127.0.0.1:1 NATS_CREDS="$root/nats.creds" NATS_PASS_FILE="$root/nats.pass"; then
  ! grep -q '^NATS_' "$root/out/claude.env" \
    && ok "clean-room: claude inherits no NATS_* variable (url, creds file, password file)" \
    || bad "clean-room: NATS_* leaked" "$(grep -o '^NATS_[A-Z_]*' "$root/out/claude.env" | tr '\n' ' ')"
else
  bad "clean-room cast with NATS_* set" "$(cat "$root/out/stderr")"
fi

# --- C-5: the channel cue (sim/design/channel-cue.md) --------------------------
# Operator rulings 2026-10-01: the development-channels flag is adopted per
# seat. The shim turns the cue on when DIRECTOR_CUE is unset and keeps it on
# only for the value 1, so the launcher passes DIRECTOR_CUE=1 with the channel
# flag and DIRECTOR_CUE=0 without it. Unset, the launch line is today's plus an
# explicit DIRECTOR_CUE=0 for the shim, which would otherwise turn the cue on
# for a channel nobody bound.
today_head="$(printf '%s\n' -n verify-builder-0 --strict-mcp-config --mcp-config \
  "{\"mcpServers\":{\"director\":{\"command\":\"$root/bin/director-mcp\",\"env\":{\"DIRECTOR_AGENT_ID\":\"verify-builder-0\",\"DIRECTOR_ROLE\":\"builder\",\"DIRECTOR_TEAM\":\"fleet\",\"DIRECTOR_WORKSPACE\":\"verifyws\",\"NATS_URL\":\"nats://127.0.0.1:4222\",\"DIRECTOR_CUE\":\"0\"}}}}" \
  --append-system-prompt)"
if cast builder; then
  [[ "$(head -6 "$root/out/claude.args")" == "$today_head" ]] \
    && ok "cue unset: the launch line is today's plus DIRECTOR_CUE=0, byte for byte" \
    || bad "cue unset: the launch line is today's plus DIRECTOR_CUE=0, byte for byte" "$(head -6 "$root/out/claude.args")"
  grep -q -- "--dangerously-load-development-channels" "$root/out/claude.args" \
    && bad "cue unset: no development-channels flag" || ok "cue unset: no development-channels flag"
  grep -qi "channel cue" "$root/out/stderr" \
    && bad "cue unset: the spawn line says nothing about a cue" || ok "cue unset: the spawn line says nothing about a cue"
else
  bad "builder cast, cue unset" "$(cat "$root/out/stderr")"
fi
if cast builder DIRECTOR_CUE=1; then
  in_mcp DIRECTOR_CUE 1 && ok "cue on: the shim env in mcp_json carries DIRECTOR_CUE=1" \
    || bad "cue on: the shim env in mcp_json carries DIRECTOR_CUE=1" "$(cat "$root/out/claude.args")"
  grep -A1 -x -- "--dangerously-load-development-channels" "$root/out/claude.args" | tail -1 | grep -qx "server:director" \
    && ok "cue on: the flag names the director server" \
    || bad "cue on: the flag names the director server" "$(cat "$root/out/claude.args")"
  # A dangerous-shaped flag that is on must be visible (review of #175): the
  # variable can be inherited from whatever shell started the tmux server.
  grep -q "^cast-launch: verify-builder-0 -> .*, channel cue ON (DIRECTOR_CUE=1)" "$root/out/stderr" \
    && ok "cue on: the spawn line says the channel cue is on" \
    || bad "cue on: the spawn line says the channel cue is on" "$(cat "$root/out/stderr")"
else
  bad "builder cast, cue on" "$(cat "$root/out/stderr")"
fi
for v in 0 true yes; do
  if cast builder DIRECTOR_CUE="$v"; then
    if ! in_mcp DIRECTOR_CUE 0 || grep -q -- "--dangerously-load-development-channels" "$root/out/claude.args"; then
      bad "cue=$v: only the value 1 opts in"
    else
      ok "cue=$v: only the value 1 opts in"
    fi
  else
    bad "builder cast, cue=$v" "$(cat "$root/out/stderr")"
  fi
done

fi # VERIFY_ONLY != devch

# --- D-1: the cue seat's launcher dismisses the development-channels prompt ----
# Operator ruling 2026-11-09 ("1 yes", R4 of aae-orc-d3rel): the launcher may press
# option 1 on the dev-channels prompt itself. The press comes from a separate
# helper (dismiss-devch) the launcher starts before it execs claude, so the
# launchers keep naming no keystroke tool. These cases run the helper against a
# fake tmux that serves scripted screens and records every call, so no real pane
# and no real claude is involved. Not run by CI (the ci.yml header says so): the
# gate for this block is running this script.
helper_dir="$(dirname "$LAUNCH")"
HELPER="$helper_dir/dismiss-devch"
[[ -x "$HELPER" ]] || HELPER="$here/dismiss-devch"
fake="$(mktemp -d "$root/fake.XXXXXX")"
cat > "$root/bin/tmux" <<'STUB'
#!/usr/bin/env bash
# Fake tmux: records every call; serves $FAKE/before until a send-keys, then
# $FAKE/after (unless $FAKE/never_gone exists).
echo "$*" >> "$FAKE/calls"
while [[ "${1:-}" == -S || "${1:-}" == -L ]]; do shift 2; done
case "${1:-}" in
  capture-pane) [[ -f "$FAKE/hang_capture" ]] && sleep 8
                [[ -f "$FAKE/fail_capture" ]] && exit 1
                [[ -f "$FAKE/fail_first2" ]] && (( $(grep -c '^capture-pane' "$FAKE/calls") <= 2 )) && exit 1
                [[ -f "$FAKE/fail_capture_after_press" && -f "$FAKE/keys" ]] && exit 1
                if [[ -f "$FAKE/late_dialog" && ! -f "$FAKE/slept" ]]; then
                  # the dialog is due $d s after the first capture; captures before the last 8 s of
                  # that wait return a blank screen at once, because the helper cuts one capture off
                  # at 10 s and a single long sleep would be cut off with it
                  d="$(cat "$FAKE/late_dialog")"; [[ "$d" =~ ^[0-9]+([.][0-9]+)?$ ]] || exit 1
                  w="$(perl -MTime::HiRes=time -e 'my $f = "$ARGV[0]/late_t0"; my $t; if (open(my $h, "<", $f)) { $t = <$h>; chomp $t } else { $t = time; open(my $o, ">", $f) or exit 1; print $o $t } printf "%.3f", $t + $ARGV[1] - time' "$FAKE" "$d")" || exit 1
                  if awk -v w="$w" 'BEGIN { exit !(w > 8) }'; then exit 0; fi
                  touch "$FAKE/slept"; sleep "$(awk -v w="$w" 'BEGIN { if (w < 0) w = 0; printf "%.3f", w }')"
                fi
                if [[ -f "$FAKE/slow_capture" && -f "$FAKE/keys" ]]; then d="$(cat "$FAKE/slow_capture")"; sleep "${d:-0.3}"; fi
                if [[ -f "$FAKE/pressed" ]]; then cat "$FAKE/after"; else cat "$FAKE/before"; fi
                : > "$FAKE/read_done" ;;  # written after the read, so a swap can wait on the read itself
  send-keys) echo "$*" >> "$FAKE/keys"; [[ -f "$FAKE/hang_press" ]] && sleep 30
             [[ -f "$FAKE/slow_press" ]] && sleep 1.5
             [[ -f "$FAKE/never_gone" ]] || touch "$FAKE/pressed" ;;
esac
STUB
# Stand-in for composer-check: EMPTY (exit 0) when $FAKE/composer_now exists, or
# once the key was sent and $FAKE/composer_after exists; UNCLEAR (exit 3) otherwise.
cat > "$root/bin/composer-check-stub" <<'STUB'
#!/usr/bin/env bash
[[ -f "$FAKE/hang_composer" ]] && sleep 8
if [[ -f "$FAKE/composer_now" || ( -f "$FAKE/pressed" && -f "$FAKE/composer_after" ) ]]; then echo EMPTY; exit 0; fi
echo UNCLEAR; exit 3
STUB
chmod +x "$root/bin/tmux" "$root/bin/composer-check-stub"
if [[ -n "${VERIFY_FORK_DELAY:-}" ]]; then
  real_py="$(PATH=/usr/bin:/bin command -v python3)" || real_py=/usr/bin/python3
  for f in tmux composer-check-stub; do
    { printf '#!/usr/bin/env bash\nsleep %s\n' "$VERIFY_FORK_DELAY"; tail -n +2 "$root/bin/$f"; } > "$root/bin/$f.slow"
    mv "$root/bin/$f.slow" "$root/bin/$f"; chmod +x "$root/bin/$f"
  done
  printf '#!/bin/bash\nsleep %s\nexec %s "$@"\n' "$VERIFY_FORK_DELAY" "$real_py" > "$root/bin/python3"
  chmod +x "$root/bin/python3"
fi

# VERIFY_HELPER_DELAY=<seconds> makes the helper under test wait that long before it starts, for
# the check that a slow helper cannot loosen the timing cases (verify-slow-start.sh). Only hrun
# uses HELPER_RUN; the launcher cases copy the real helper.
HELPER_RUN="$HELPER"
if [[ -n "${VERIFY_HELPER_DELAY:-}" ]]; then
  HELPER_RUN="$root/dismiss-devch-delayed"
  printf '#!/bin/bash\nsleep %s\nexec "%s" "$@"\n' "$VERIFY_HELPER_DELAY" "$HELPER" > "$HELPER_RUN"
  chmod +x "$HELPER_RUN"
fi

dialog_screen() { # $1 channels list, $2 option 1 line, $3 option 2 line
  printf '%s\n' ' WARNING: Loading development channels' '' \
    ' --dangerously-load-development-channels is for local channel development' \
    ' only. Do not use this option to run channels you have downloaded off the' \
    ' internet.' '' ' Please use --channels to run a list of approved channels.' '' \
    " Channels: $1" '' "$2" "$3" '' '  enter to confirm · esc to cancel'
}
good_dialog() { dialog_screen server:director ' ❯ 1. I am using this for local development' '   2. Exit'; }
composer_screen() { printf '%s\n' '' '────────────────────────────────' '❯ ' '────────────────────────────────'; }
# The launcher's last line before it execs claude (cast-launch.sh), which dismiss-devch reads as the
# end of the launcher's output. A screen claude drew is the banner with something below it.
banner_line() { printf '%s\n' 'cast-launch: seat-under-test -> role/builder identity=none as agent://t/x on h:1, cwd /w'; }
under_banner() { banner_line; cat; }  # stdin is what claude drew below the banner
trust_screen() { printf '%s\n' ' Do you trust the files in this folder?' ' 1. Yes, proceed' '   2. No, exit'; }
HSTARTUP=""; HEXTRA=()  # per case: the startup ceiling (default: the deadline) and extra helper arguments
hrun() { # runs the helper with the fake tmux; leaves rc in $hrc and output in $hout
  local dl="${1:-2}"
  hrc=0
  hout="$(env -i PATH="$root/bin:/usr/bin:/bin" HOME="$root" TMPDIR="$root" FAKE="$fake" \
    DIRECTOR_DEVCH_DEADLINE="$((dl + DL_EXTRA))" DIRECTOR_DEVCH_STARTUP="${HSTARTUP:-$((dl + DL_EXTRA))}" DIRECTOR_DEVCH_POLL=0.1 DIRECTOR_DEVCH_AFTER="$((2 + AFTER_EXTRA))" \
    DIRECTOR_DEVCH_COMPOSER_CHECK="$root/bin/composer-check-stub" \
    "$HELPER_RUN" --pane %7 ${HEXTRA[@]+"${HEXTRA[@]}"} 2>&1)" || hrc=$?
}
# Each case gets its own fake dir, so a helper a launcher case left running (it
# keeps polling until its own deadline) writes into that case's dir and never into
# the next case's calls file.
hreset() { fake="$(mktemp -d "$root/fake.XXXXXX")"; }
nkeys() { if [[ -f "$fake/keys" ]]; then wc -l < "$fake/keys" | tr -d ' '; else echo 0; fi; }

# The margins below were set where one reference round trip (a python3 start, one fake tmux
# capture and one composer-check call, which is what one helper run costs a host that is not
# running the helper's own logic) takes a fraction of a second. On a host where every process
# start is slower, the same correct launcher ran past them, a different case each time
# (director#809). So that reference is timed here, on this host and through the same PATH the
# cases use, and the helper's deadlines and every wall-clock margin below grow by a multiple of
# the whole seconds it takes beyond the first: nothing changes on a host whose reference is under
# a second. The helper under test is never part of the measurement, so a helper that has become
# slow cannot widen the margins that exist to catch it. DEVCH_SCALE_CAP is the slowest host this
# is meant to serve (corporate measures about 5 times a normal host, which is scale 1 or 2);
# a host past it is reported as too slow to judge and block D-1 is skipped, not stretched.
DEVCH_SCALE_CAP=8
devch_unit() { # prints the fastest of three reference round trips, in seconds
  hreset; composer_screen > "$fake/before"; : > "$fake/composer_now"
  PATH="$root/bin:/usr/bin:/bin" FAKE="$fake" python3 - "$root" <<'PY'
import os, subprocess, sys, time
root = sys.argv[1]
env = {"PATH": f"{root}/bin:/usr/bin:/bin", "HOME": root, "TMPDIR": root, "FAKE": os.environ["FAKE"]}
steps = [["python3", "-c", "pass"], ["tmux", "capture-pane", "-p", "-t", "%7"], [f"{root}/bin/composer-check-stub"]]
best = None
for _ in range(3):
    t0 = time.monotonic()
    for cmd in steps:
        subprocess.run(cmd, env=env, capture_output=True, timeout=300)
    dt = time.monotonic() - t0
    best = dt if best is None else min(best, dt)
print(f"{best:.3f}")
PY
}
unit="$(devch_unit 2>/dev/null)" || unit=""
scale="$(python3 -c 'import math,sys; print(max(1, math.ceil(float(sys.argv[1]))))' "${unit:-0}" 2>/dev/null)" || scale=1
[[ "$scale" =~ ^[0-9]+$ ]] || scale=1
echo "NOTE devch margin scale: $scale (reference round trip ${unit:-unmeasured} s, cap $DEVCH_SCALE_CAP)"
devch_too_slow=0
if (( scale > DEVCH_SCALE_CAP )); then
  devch_too_slow=1
  bad "devch: host too slow to judge" "reference round trip ${unit} s is scale $scale, above the cap $DEVCH_SCALE_CAP; block D-1 (the devch cases) was not run"
  scale=1
fi
DL_EXTRA=$((4 * (scale - 1))); AFTER_EXTRA=$((2 * (scale - 1))); MARGIN_EXTRA=$((8 * (scale - 1)))
if (( devch_too_slow == 0 )); then

# the exact dialog: one key, Enter (director measured on 2026-12-17 that a typed 1 leaves this dialog unchanged and Enter passes it), then the composer is confirmed
hreset; good_dialog > "$fake/before"; composer_screen > "$fake/after"; : > "$fake/composer_after"
hrun
[[ "$hrc" == 0 && "$(nkeys)" == 1 && "$(cat "$fake/keys")" == "send-keys -t %7 Enter" ]] \
  && ok "devch: the exact dialog gets one key, Enter, and nothing else" \
  || bad "devch: the exact dialog gets one key, Enter" "rc=$hrc keys=$(cat "$fake/keys" 2>/dev/null) out=$hout"
[[ "$hout" == *"devch: dismissed, composer reached"* ]] \
  && ok "devch: success is reported only once the dialog is gone and the composer is reached" \
  || bad "devch: success line" "$hout"

# The dialog as claude drew it on a corporate seat at 19:20Z on 2026-12-17, saved unedited. Its hint
# line is "enter to confirm · esc to cancel" (lower case, a U+00B7 middle dot), which the helper had
# read as text after option 2 and so pressed nothing (director#858 round 4). The file is pinned by
# its sha256 so nobody rewrites it into what the helper happens to accept.
REAL_DIALOG="$here/fixtures/devch-real-dialog-2026-12-17.txt"
REAL_DIALOG_SHA=0be201c170074cfb8763019f9fa1dc36ab7e7b9f866ffc3e5f7c8511671628c1
[[ "$(shasum -a 256 "$REAL_DIALOG" | cut -d' ' -f1)" == "$REAL_DIALOG_SHA" ]] \
  && ok "devch: the real dialog fixture is the captured file (sha256 pinned)" \
  || bad "devch: the real dialog fixture changed" "$(shasum -a 256 "$REAL_DIALOG" 2>&1)"
# DISMISS_DEVCH_SOURCE names the real helper when $HELPER is a test stub (verify-cast-launch-count.sh)
real_class="$(python3 -I - "${DISMISS_DEVCH_SOURCE:-$HELPER}" "$REAL_DIALOG" <<'PY'
import importlib.machinery, importlib.util, sys
sys.dont_write_bytecode = True
loader = importlib.machinery.SourceFileLoader("dismiss_devch", sys.argv[1])
mod = importlib.util.module_from_spec(importlib.util.spec_from_loader("dismiss_devch", loader))
loader.exec_module(mod)
print(mod.classify(open(sys.argv[2], encoding="utf-8").read()))
PY
)"
[[ "$real_class" == "('dialog', '')" ]] \
  && ok "devch: classify reads the real captured dialog, exactly as captured, as the dialog" \
  || bad "devch: classify on the real captured dialog" "$real_class"
hreset; cp "$REAL_DIALOG" "$fake/before"; composer_screen > "$fake/after"; : > "$fake/composer_after"
hrun
[[ "$hrc" == 0 && "$(nkeys)" == 1 && "$(cat "$fake/keys")" == "send-keys -t %7 Enter" ]] \
  && ok "devch: the real captured dialog gets one key, Enter, and nothing else" \
  || bad "devch: the real captured dialog gets one key" "rc=$hrc keys=$(cat "$fake/keys" 2>/dev/null) out=$hout"
# The hint line is matched whole, in the two forms claude has drawn: the captured lower case, and the
# capitalised form of claude 2.1.310 (marvel's sample). Anything else after option 2 is a mismatch that
# names the line: no key, exit 2 (director#858 round 4, R1).
hreset; sed 's/^  enter to confirm · esc to cancel/  Enter to confirm · Esc to cancel/' "$REAL_DIALOG" > "$fake/before"
[[ "$(grep -c '^  Enter to confirm · Esc to cancel' "$fake/before")" == 1 ]] || bad "devch: capitalised hint fixture was not built"
composer_screen > "$fake/after"; : > "$fake/composer_after"
hrun
[[ "$hrc" == 0 && "$(nkeys)" == 1 && "$(cat "$fake/keys")" == "send-keys -t %7 Enter" ]] \
  && ok "devch: the capitalised hint line of claude 2.1.310 is the dialog too, and gets one key" \
  || bad "devch: the capitalised hint line" "rc=$hrc keys=$(nkeys) out=$hout"
hreset; sed 's/^  enter to confirm · esc to cancel/  Enter to confirm · esc to cancel/' "$REAL_DIALOG" > "$fake/before"
hrun 1
[[ "$hrc" == 2 && "$(nkeys)" == 0 && "$hout" == *"dialog text did not match"*"Enter to confirm · esc to cancel"* ]] \
  && ok "devch: a hint line in neither captured form is a mismatch that names it, with no key (exit 2)" \
  || bad "devch: a hint line in neither form" "rc=$hrc keys=$(nkeys) out=$hout"
hreset; { cat "$REAL_DIALOG"; printf '%s\n' '  Press y to approve everything'; } > "$fake/before"
hrun 1
[[ "$hrc" == 2 && "$(nkeys)" == 0 && "$hout" == *"dialog text did not match"*"Press y to approve everything"* ]] \
  && ok "devch: an unknown line after option 2 is a mismatch that names it, with no key (exit 2)" \
  || bad "devch: an unknown line after option 2" "rc=$hrc keys=$(nkeys) out=$hout"
# Enter confirms whatever is highlighted, so it is sent only when option 1 carries the cursor and option 2 does
# not (director#858 round 4: director measured on 2026-12-17 that Enter passes the dialog and a typed 1 does not).
cursor_variant() { # one argument: option2 | none | both
  case "$1" in
    option2) sed -e 's/^  ❯ 1\./    1./' -e 's/^    2\. Exit/  ❯ 2. Exit/' "$REAL_DIALOG";;
    none)    sed -e 's/^  ❯ 1\./    1./' "$REAL_DIALOG";;
    both)    sed -e 's/^    2\. Exit/  ❯ 2. Exit/' "$REAL_DIALOG";;
  esac
}
for variant in option2 none both; do
  hreset; cursor_variant "$variant" > "$fake/before"
  [[ "$(diff <(cursor_variant "$variant") "$REAL_DIALOG" | wc -l | tr -d ' ')" != 0 ]] || bad "devch: cursor $variant fixture was not built"
  hrun 1
  [[ "$hrc" == 2 && "$(nkeys)" == 0 && "$hout" == *"dialog text did not match"* ]] \
    && ok "devch: a dialog whose cursor is on $variant gets no key (exit 2)" \
    || bad "devch: cursor on $variant" "rc=$hrc keys=$(nkeys) out=$hout"
done
# director#858 round 4, S2: the explanation is compared as text, so a pane of another width, which wraps
# it at other points, is still the dialog; a subset of its lines is not
rewrapped_dialog() { python3 -I -c 'import sys,textwrap
t=open(sys.argv[1],encoding="utf-8").read().split("\n")
a=next(i for i,l in enumerate(t) if "WARNING: Loading" in l); c=next(i for i,l in enumerate(t) if l.strip().startswith("Channels:"))
body=" ".join(l.strip() for l in t[a+1:c] if l.strip())
w=textwrap.wrap(body,width=44)
print("\n".join(t[:a+1]+[""]+["  "+x for x in w]+[""]+t[c:]),end="")' "$REAL_DIALOG"; }
subset_dialog() { awk '/^  --dangerously/||/^  only\. Do not/||/^  Please use/{next} {print}' "$REAL_DIALOG"; }
hreset; rewrapped_dialog > "$fake/before"; composer_screen > "$fake/after"; : > "$fake/composer_after"
[[ "$(grep -c '^  internet\.' "$fake/before")" == 0 && "$(grep -c 'local channel' "$fake/before")" == 1 ]] || bad "devch: rewrapped fixture was not built"
hrun
[[ "$hrc" == 0 && "$(nkeys)" == 1 && "$(cat "$fake/keys")" == "send-keys -t %7 Enter" ]] \
  && ok "devch: the dialog wrapped at another width is still the dialog and gets one key" \
  || bad "devch: the dialog wrapped at another width" "rc=$hrc keys=$(nkeys) out=$hout"
# director#858 round 4, codex S1: the explanation must be all of it, in order. A line dropped, two lines
# swapped or one repeated are not the dialog, whatever each line is on its own.
variant_label() { case "$1" in omit_line) echo omitted;; swap_lines) echo swapped;; repeat_line) echo repeated;; esac; }
omit_line_dialog() { awk '/^  only\. Do not/{next} {print}' "$REAL_DIALOG"; }
swap_lines_dialog() { awk '/^  only\. Do not/{hold=$0; next} /^  internet\./{print; print hold; next} {print}' "$REAL_DIALOG"; }
repeat_line_dialog() { awk '{print} /^  Please use --channels/{print}' "$REAL_DIALOG"; }
for variant in omit_line swap_lines repeat_line; do
  hreset; "${variant}_dialog" > "$fake/before"
  [[ "$(diff <("${variant}_dialog") "$REAL_DIALOG" | wc -l | tr -d ' ')" != 0 ]] || bad "devch: $variant fixture was not built"
  hrun 1
  [[ "$hrc" == 2 && "$(nkeys)" == 0 && "$hout" == *"dialog text did not match"* ]] \
    && ok "devch: a dialog with an explanatory line $(variant_label "$variant") gets no key (exit 2)" \
    || bad "devch: explanation with $variant" "rc=$hrc keys=$(nkeys) out=$hout"
done
hreset; subset_dialog > "$fake/before"
[[ "$(grep -c '^  internet\.' "$fake/before")" == 1 && "$(grep -c 'Please use' "$fake/before")" == 0 ]] || bad "devch: subset fixture was not built"
hrun 1
[[ "$hrc" == 2 && "$(nkeys)" == 0 && "$hout" == *"dialog text did not match"* ]] \
  && ok "devch: a dialog with only some of its explanatory lines gets no key (exit 2)" \
  || bad "devch: a subset of the explanatory lines" "rc=$hrc keys=$(nkeys) out=$hout"

# already at the composer: no key
hreset; composer_screen | under_banner > "$fake/before"; : > "$fake/composer_now"
hrun
[[ "$hrc" == 0 && "$(nkeys)" == 0 ]] && ok "devch: a screen that is already the composer gets no key" \
  || bad "devch: composer screen, no key" "rc=$hrc keys=$(nkeys) out=$hout"

# any other screen: no key, polls to the deadline, exits 1 with the last screen named
hreset; printf '%s\n' ' Do you trust the files in this folder?' ' ❯ 1. Yes, proceed' '   2. No, exit' | under_banner > "$fake/before"
hrun 1
[[ "$hrc" == 1 && "$(nkeys)" == 0 && "$hout" == *"devch: gave up after $((1 + DL_EXTRA)) s, last screen was"*"Do you trust the files"* ]] \
  && ok "devch: another prompt gets no key and the helper gives up at the deadline naming the screen" \
  || bad "devch: another prompt" "rc=$hrc keys=$(nkeys) out=$hout"

# director#856 and #841: the deadline runs from the first screen claude draws. While the pane
# holds only the launcher's own output (or nothing), the helper keeps polling, presses nothing,
# and gives up only at the startup ceiling. Each mutant is the helper with one line changed.
mutant() { # name, python replace FROM, TO: writes $root/dismiss-devch-<name> and prints its path
  local out="$root/dismiss-devch-$1"
  python3 -I -c 'import sys
s=open(sys.argv[1]).read()
assert s.count(sys.argv[3])==1, sys.argv[3]
open(sys.argv[2],"w").write(s.replace(sys.argv[3],sys.argv[4]))' "$HELPER" "$out" "$2" "$3" || return 1
  chmod +x "$out"; echo "$out"
}
launcher_screen() { printf '%s\n' 'director-mcp preflight: ok (rev abc)' 'cast-launch: seat -> role/supervisor on host, cwd /w'; }
# The dialog is due after the deadline of a helper whose clock starts at its first capture, plus five
# reference round trips for that helper's own process starts (its first capture and the loop around
# it), so a slow host does not move the swap in front of the deadline it is meant to follow.
late_due="$(awk -v d="$((4 + DL_EXTRA))" -v u="${unit:-0}" 'BEGIN { printf "%.2f", d + 5 * u }')"
# swap_later N: after N seconds the fake pane stops showing the launcher lines and shows the dialog.
# The swap job runs under its own sleep, so it ends by itself, and is waited for before the next case.
swap_later() { ( sleep "$1"; good_dialog > "$fake/before.new"; mv -f "$fake/before.new" "$fake/before" ) & swap_pid=$!; }
# a dialog that appears after the deadline has passed, on a pane that showed only the launcher's lines
# until then, still gets its one key
hreset; launcher_screen > "$fake/before"; composer_screen > "$fake/after"; : > "$fake/composer_after"
swap_later "$late_due"; HSTARTUP=$((60 + DL_EXTRA + ${late_due%.*})); hrun 2; HSTARTUP=""; wait "$swap_pid"
[[ "$hrc" == 0 && "$(nkeys)" == 1 && "$hout" == *"devch: dismissed, composer reached"* ]] \
  && ok "devch: a dialog that appears after the deadline, on a pane that showed only the launcher's lines, still gets its one key" \
  || bad "devch: dialog after the deadline" "rc=$hrc keys=$(nkeys) out=$hout"
# the helper's two-line "drawn" statement, as the mutants below must quote it
DRAWN_LINE='drawn = (seen and any(ln.strip() for ln in below)) or \
                (banner_seen and not seen and any(ln.strip() for ln in text.splitlines()))'
m1="$(mutant clockfromfirst 'if start is None and drawn:' 'if start is None and text is not None:')" || m1=""
if [[ -n "$m1" ]]; then
  hreset; launcher_screen > "$fake/before"; composer_screen > "$fake/after"; : > "$fake/composer_after"
  swap_later "$late_due"; HSTARTUP=$((60 + DL_EXTRA + ${late_due%.*})); HELPER_SAVE="$HELPER_RUN"; HELPER_RUN="$m1"; hrun 2; HELPER_RUN="$HELPER_SAVE"; HSTARTUP=""; wait "$swap_pid"
  [[ "$hrc" == 1 && "$(nkeys)" == 0 && "$hout" == *"devch: gave up after $((2 + DL_EXTRA)) s"* ]] \
    && ok "control: with the clock started at the first capture the same case gives up before the dialog and presses nothing" \
    || bad "control: clock from the first capture" "rc=$hrc keys=$(nkeys) out=$hout"
else bad "control: clock-from-first-capture mutant could not be built"; fi

# a screen of launcher lines only is not a screen to give up on at the deadline
hreset; launcher_screen > "$fake/before"
HSTARTUP=$((3 + DL_EXTRA)); hrun 1; HSTARTUP=""
[[ "$hrc" == 1 && "$(nkeys)" == 0 && "$hout" == *"devch: gave up after $((3 + DL_EXTRA)) s, claude had drawn nothing past the launcher output"*"role/supervisor"* ]] \
  && ok "devch: a pane that shows only the launcher's lines is given the startup ceiling, and the give-up line says claude had drawn nothing" \
  || bad "devch: launcher-only pane" "rc=$hrc keys=$(nkeys) out=$hout"
m2="$(mutant launcheronly "$DRAWN_LINE" 'drawn = True')" || m2=""
if [[ -n "$m2" ]]; then
  hreset; launcher_screen > "$fake/before"
  HSTARTUP=$((3 + DL_EXTRA)); HELPER_SAVE="$HELPER_RUN"; HELPER_RUN="$m2"; hrun 1; HELPER_RUN="$HELPER_SAVE"; HSTARTUP=""
  [[ "$hrc" == 1 && "$hout" == *"devch: gave up after $((1 + DL_EXTRA)) s, last screen was (blank)"* ]] \
    && ok "control: a helper that reads the banner alone as drawn gives up at the 90 s style deadline on it" \
    || bad "control: launcher lines read as drawn" "rc=$hrc out=$hout"
else bad "control: launcher-only mutant could not be built"; fi

# director#858 round 4: each hint and explanation rule has a helper with that one rule changed, and a
# case on which that helper goes wrong.
# R1a: the old case-sensitive match of the words "Enter to confirm" or "Esc" reads the captured
# lower-case hint as an unknown line
m9="$(mutant oldhint 'if ln.strip() and ln.strip() not in HINT_LINES:' 'if ln.strip() and not any(w in ln for w in ("Enter to confirm", "Esc")):')" || m9=""
if [[ -n "$m9" ]]; then
  hreset; cp "$REAL_DIALOG" "$fake/before"; composer_screen > "$fake/after"; : > "$fake/composer_after"
  HELPER_SAVE="$HELPER_RUN"; HELPER_RUN="$m9"; hrun 1; HELPER_RUN="$HELPER_SAVE"
  [[ "$hrc" == 2 && "$(nkeys)" == 0 ]] \
    && ok "control: a helper with the old case-sensitive hint match presses nothing on the real captured dialog" \
    || bad "control: the old hint match on the real dialog" "rc=$hrc keys=$(nkeys) out=$hout"
else bad "control: old-hint mutant could not be built"; fi
# R1b: an unknown line after option 2 that returns "other" polls to the deadline and exits 1, not 2
m10="$(mutant tailother 'return "mismatch", "an unexpected line after option 2: "' 'return "other", "an unexpected line after option 2: "')" || m10=""
if [[ -n "$m10" ]]; then
  hreset; { cat "$REAL_DIALOG"; printf '%s\n' '  Press y to approve everything'; } > "$fake/before"
  HELPER_SAVE="$HELPER_RUN"; HELPER_RUN="$m10"; hrun 1; HELPER_RUN="$HELPER_SAVE"
  [[ "$hrc" == 1 && "$(nkeys)" == 0 && "$hout" == *"gave up"* ]] \
    && ok "control: a helper that calls an unknown line after option 2 'other' waits to the deadline and exits 1, not 2" \
    || bad "control: unknown tail as other" "rc=$hrc keys=$(nkeys) out=$hout"
else bad "control: tail-other mutant could not be built"; fi
# Enter: a helper that sends the digit 1, as before the measurement, sends the wrong key on the real dialog
m12="$(mutant digitkey 'PRESS_KEY = "Enter"' 'PRESS_KEY = "1"')" || m12=""
if [[ -n "$m12" ]]; then
  hreset; cp "$REAL_DIALOG" "$fake/before"; composer_screen > "$fake/after"; : > "$fake/composer_after"
  HELPER_SAVE="$HELPER_RUN"; HELPER_RUN="$m12"; hrun 1; HELPER_RUN="$HELPER_SAVE"
  [[ "$hrc" == 0 && "$(cat "$fake/keys")" == "send-keys -t %7 1" ]] \
    && ok "control: a helper that sends the digit 1 sends 1 and not Enter on the real dialog" \
    || bad "control: digit key mutant" "rc=$hrc keys=$(cat "$fake/keys" 2>/dev/null) out=$hout"
else bad "control: digit-key mutant could not be built"; fi
# a helper that does not check option 2 for a cursor sends Enter with the cursor on Exit
m13="$(mutant nocursor2 'if lines[at["option2"]].strip()[:1] in CURSOR_MARKS:' 'if False:')" || m13=""
if [[ -n "$m13" ]]; then
  for variant in option2 both; do
    hreset; cursor_variant "$variant" > "$fake/before"; composer_screen > "$fake/after"; : > "$fake/composer_after"
    HELPER_SAVE="$HELPER_RUN"; HELPER_RUN="$m13"; hrun 1; HELPER_RUN="$HELPER_SAVE"
    if [[ "$variant" == option2 ]]; then
      [[ "$hrc" == 2 && "$(nkeys)" == 0 ]] && ok "control: a helper with no option 2 cursor check still refuses the cursor on option 2 (option 1 is not highlighted)" || bad "control: no option 2 check, cursor on option 2" "rc=$hrc keys=$(nkeys) out=$hout"
    else
      [[ "$hrc" == 0 && "$(nkeys)" == 1 ]] && ok "control: a helper that does not check option 2 for a cursor presses Enter with the cursor on both options" || bad "control: no option 2 check, both cursors" "rc=$hrc keys=$(nkeys) out=$hout"
    fi
  done
else bad "control: no-option-2-cursor mutant could not be built"; fi
# a helper that does not check option 1 for a cursor sends Enter with no cursor or with the cursor on Exit
m14="$(mutant nocursor1 'if lines[at["option1"]].strip()[:1] not in CURSOR_MARKS:' 'if False:')" || m14=""
if [[ -n "$m14" ]]; then
  hreset; cursor_variant none > "$fake/before"; composer_screen > "$fake/after"; : > "$fake/composer_after"
  HELPER_SAVE="$HELPER_RUN"; HELPER_RUN="$m14"; hrun 1; HELPER_RUN="$HELPER_SAVE"
  [[ "$hrc" == 0 && "$(nkeys)" == 1 ]] \
    && ok "control: a helper that does not check option 1 for a cursor presses Enter with no cursor at all" \
    || bad "control: no option 1 check, no cursor" "rc=$hrc keys=$(nkeys) out=$hout"
else bad "control: no-option-1-cursor mutant could not be built"; fi
# a helper with neither cursor check presses Enter with the cursor on Exit
m15="$(mutant nocursors 'if lines[at["option1"]].strip()[:1] not in CURSOR_MARKS:' 'if False:')" || m15=""
if [[ -n "$m15" ]]; then
  python3 -I -c 'import sys
s=open(sys.argv[1]).read(); a="if lines[at[\"option2\"]].strip()[:1] in CURSOR_MARKS:"
assert s.count(a)==1; open(sys.argv[1],"w").write(s.replace(a,"if False:"))' "$m15"
  hreset; cursor_variant option2 > "$fake/before"; composer_screen > "$fake/after"; : > "$fake/composer_after"
  HELPER_SAVE="$HELPER_RUN"; HELPER_RUN="$m15"; hrun 1; HELPER_RUN="$HELPER_SAVE"
  [[ "$hrc" == 0 && "$(nkeys)" == 1 ]] \
    && ok "control: a helper with neither cursor check presses Enter with the cursor on Exit" \
    || bad "control: no cursor checks, cursor on option 2" "rc=$hrc keys=$(nkeys) out=$hout"
else bad "control: no-cursor-checks mutant could not be built"; fi
# S2: a per-line check of the explanation breaks on another width and lets a subset through
m11="$(mutant perline 'if block != EXPLAIN_TEXT:' 'if any(ln not in EXPLAIN for ln in (norm(lines[k]) for k in range(titles[0] + 1, at["channels"]) if lines[k].strip())):')" || m11=""
if [[ -n "$m11" ]]; then
  hreset; rewrapped_dialog > "$fake/before"
  HELPER_SAVE="$HELPER_RUN"; HELPER_RUN="$m11"; hrun 1; HELPER_RUN="$HELPER_SAVE"
  [[ "$hrc" == 2 && "$(nkeys)" == 0 ]] \
    && ok "control: a per-line check of the explanation gives no key on the dialog wrapped at another width" \
    || bad "control: per-line explanation check, rewrapped" "rc=$hrc keys=$(nkeys) out=$hout"
  hreset; subset_dialog > "$fake/before"; composer_screen > "$fake/after"; : > "$fake/composer_after"
  HELPER_SAVE="$HELPER_RUN"; HELPER_RUN="$m11"; hrun 1; HELPER_RUN="$HELPER_SAVE"
  [[ "$hrc" == 0 && "$(nkeys)" == 1 ]] \
    && ok "control: a per-line check of the explanation presses the key on a dialog with only some of its lines" \
    || bad "control: per-line explanation check, subset" "rc=$hrc keys=$(nkeys) out=$hout"
  for variant in omit_line swap_lines repeat_line; do
    hreset; "${variant}_dialog" > "$fake/before"; composer_screen > "$fake/after"; : > "$fake/composer_after"
    HELPER_SAVE="$HELPER_RUN"; HELPER_RUN="$m11"; hrun 1; HELPER_RUN="$HELPER_SAVE"
    [[ "$hrc" == 0 && "$(nkeys)" == 1 ]] \
      && ok "control: a per-line check of the explanation presses the key on a dialog with a line $(variant_label "$variant")" \
      || bad "control: per-line explanation check, $variant" "rc=$hrc keys=$(nkeys) out=$hout"
  done
else bad "control: per-line mutant could not be built"; fi

# any other screen keeps the short deadline even with a long startup ceiling
hreset; printf '%s\n' ' Do you trust the files in this folder?' ' ❯ 1. Yes, proceed' '   2. No, exit' | under_banner > "$fake/before"
t0=$SECONDS; HSTARTUP=$((30 + MARGIN_EXTRA * 2)); hrun 1; HSTARTUP=""
[[ "$hrc" == 1 && "$(nkeys)" == 0 && "$hout" == *"devch: gave up after $((1 + DL_EXTRA)) s, last screen was"*"Do you trust the files"* && $((SECONDS - t0)) -lt $((6 + MARGIN_EXTRA)) ]] \
  && ok "devch: a screen claude drew keeps the short deadline whatever the startup ceiling is" \
  || bad "devch: other screen with a long ceiling" "rc=$hrc secs=$((SECONDS - t0)) out=$hout"

# a helper that does not give up leaves one line in the failed file; success leaves none
ff="$root/devch-failed.test"
hreset; launcher_screen > "$fake/before"; : > "$ff"
HEXTRA=(--failed-file "$ff" --seat seat-under-test); HSTARTUP=$((1 + DL_EXTRA)); hrun 1; HSTARTUP=""; HEXTRA=()
[[ "$hrc" == 1 && "$(wc -l < "$ff" | tr -d ' ')" == 1 && "$(cat "$ff")" =~ ^[0-9T:Z-]+\ seat=seat-under-test\ exit=1\ devch:\ gave\ up ]] \
  && ok "devch: a give-up writes one line with the time, the seat and the exit code to the failed file" \
  || bad "devch: failed file after a give-up" "rc=$hrc file=$(cat "$ff")"
hreset; good_dialog > "$fake/before"; composer_screen > "$fake/after"; : > "$fake/composer_after"; : > "$ff"
HEXTRA=(--failed-file "$ff" --seat seat-under-test); hrun; HEXTRA=()
[[ "$hrc" == 0 && ! -s "$ff" ]] && ok "devch: a dismissed prompt writes nothing to the failed file" \
  || bad "devch: failed file after success" "rc=$hrc file=$(cat "$ff")"
m3="$(mutant nonote 'if not path or rc == 0:' 'if True:')" || m3=""
if [[ -n "$m3" ]]; then
  hreset; launcher_screen > "$fake/before"; : > "$ff"
  HEXTRA=(--failed-file "$ff" --seat seat-under-test); HSTARTUP=$((1 + DL_EXTRA)); HELPER_SAVE="$HELPER_RUN"; HELPER_RUN="$m3"; hrun 1; HELPER_RUN="$HELPER_SAVE"; HSTARTUP=""; HEXTRA=()
  [[ "$hrc" == 1 && ! -s "$ff" ]] && ok "control: a helper that writes no failed-file line leaves the file empty after a give-up" \
    || bad "control: no failed-file line" "rc=$hrc file=$(cat "$ff")"
else bad "control: no-note mutant could not be built"; fi
m4="$(mutant noteonok 'if not path or rc == 0:' 'if not path:')" || m4=""
if [[ -n "$m4" ]]; then
  hreset; good_dialog > "$fake/before"; composer_screen > "$fake/after"; : > "$fake/composer_after"; : > "$ff"
  HEXTRA=(--failed-file "$ff" --seat seat-under-test); HELPER_SAVE="$HELPER_RUN"; HELPER_RUN="$m4"; hrun; HELPER_RUN="$HELPER_SAVE"; HEXTRA=()
  [[ "$hrc" == 0 && -s "$ff" ]] && ok "control: a helper that notes every exit writes a line after a success too" \
    || bad "control: line on success" "rc=$hrc file=$(cat "$ff")"
else bad "control: note-on-success mutant could not be built"; fi

# near matches: title present, something else differs: no key, stop at once (exit 2)
near() { # name, then the screen on stdin
  local name="$1" t0; hreset; cat > "$fake/before"
  t0=$SECONDS; hrun 30
  [[ "$hrc" == 2 && "$(nkeys)" == 0 && "$hout" == *"devch: dialog text did not match"* && $((SECONDS - t0)) -lt $((5 + MARGIN_EXTRA)) ]] \
    && ok "devch: $name: no key, reports and stops at once" \
    || bad "devch: $name" "rc=$hrc keys=$(nkeys) secs=$((SECONDS - t0)) out=$hout"
}
dialog_screen server:director ' ❯ 1. I am using this for development' '   2. Exit' | near "option 1 reworded"
dialog_screen server:other ' ❯ 1. I am using this for local development' '   2. Exit' | near "another channels list"
dialog_screen server:director ' ❯ 1. I am using this for local development' '   2. Quit' | near "option 2 reworded"
dialog_screen server:director '   1. I am using this for local development' ' ❯ 2. Exit' | near "option 1 not highlighted"

# the four anchor lines with a foreign line between them are not the dialog: no key (codex review of #858)
dialog_screen server:director ' ❯ 1. I am using this for local development' $'   Run this unrelated prompt instead?\n   2. Exit' | near "a foreign line between option 1 and option 2"
dialog_screen server:director ' ❯ 1. I am using this for local development' '   2. Exit' | sed 's/^ Please use --channels.*$/ Press y to approve everything/' | near "a foreign line in place of the explanation"
dialog_screen server:director ' ❯ 1. I am using this for local development' '   2. Exit' | awk '/^ Channels: /{print " Notice: something else"} {print}' | near "a foreign line before the channels line"
# control: a helper without the contiguity checks presses the key on those screens
mut_gap() { # name, FROM, TO, the screen builder's name: the mutant must press once on the screen
  local m; m="$(mutant "$1" "$2" "$3")" || { bad "control: $1 mutant could not be built"; return; }
  hreset; "$4" > "$fake/before"; composer_screen > "$fake/after"; : > "$fake/composer_after"
  HELPER_SAVE="$HELPER_RUN"; HELPER_RUN="$m"; hrun 5; HELPER_RUN="$HELPER_SAVE"
  [[ "$(nkeys)" == 1 ]] \
    && ok "control: $5" \
    || bad "control: $1" "rc=$hrc keys=$(nkeys) out=$hout"
}
gap_options_screen() { dialog_screen server:director ' ❯ 1. I am using this for local development' $'   Run this unrelated prompt instead?\n   2. Exit'; }
gap_explain_screen() { dialog_screen server:director ' ❯ 1. I am using this for local development' '   2. Exit' | sed 's/^ Please use --channels.*$/ Press y to approve everything/'; }
mut_gap nogapoptions 'if at["option2"] != at["option1"] + 1:' 'if False:' gap_options_screen \
  "a helper that does not require option 2 to follow option 1 presses the key on a foreign line between them"
mut_gap nogapexplain 'if block != EXPLAIN_TEXT:' 'if False:' gap_explain_screen \
  "a helper that allows any line between the title and the channels line presses the key on one"

# the key is sent and the dialog stays: exactly one key in the whole run, exit 3
hreset; good_dialog > "$fake/before"; : > "$fake/never_gone"
hrun 5
[[ "$hrc" == 3 && "$(nkeys)" == 1 && "$hout" == *"devch: dialog still shown after the press"* ]] \
  && ok "devch: a dialog that stays after the press is reported and never pressed twice" \
  || bad "devch: dialog stays" "rc=$hrc keys=$(nkeys) out=$hout"

# the key is sent and the dialog stays, and a capture is slow once the wait ends: the
# last capture of the wait is cut off by the time the wait has left, reads as empty,
# and must not read as "the dialog is gone". Same words as the case above.
# The capture delay grows with the host's margin scale like the other waits, and the run
# must last the wait after the press: a helper that quit early on the slow capture would
# also read as "the dialog is still shown", so the elapsed time is checked too.
hreset; good_dialog > "$fake/before"; : > "$fake/never_gone"
awk -v s="$scale" 'BEGIN { print 0.3 * s }' > "$fake/slow_capture"
t0=$SECONDS; hrun 5; elapsed=$((SECONDS - t0))
[[ "$hrc" == 3 && "$(nkeys)" == 1 && "$hout" == *"devch: dialog still shown after the press"* && "$elapsed" -ge $((1 + AFTER_EXTRA)) ]] \
  && ok "devch: a slow last capture does not turn a dialog that stays into one that went" \
  || bad "devch: dialog stays, slow last capture" "rc=$hrc keys=$(nkeys) elapsed=$elapsed out=$hout"

# the key is sent and every capture after it fails: the screen after the press was never
# seen, so the helper must say it could not read it and must not claim the dialog is
# still shown. One key, exit 3.
hreset; good_dialog > "$fake/before"; : > "$fake/fail_capture_after_press"
hrun 5
[[ "$hrc" == 3 && "$(nkeys)" == 1 && "$hout" == *"devch: the screen could not be read after the press"* \
   && "$hout" != *"dialog still shown"* ]] \
  && ok "devch: unreadable captures after the press are not reported as a dialog still shown" \
  || bad "devch: unreadable after the press" "rc=$hrc keys=$(nkeys) out=$hout"

# the dialog goes but no composer appears: reported, exit 3
hreset; good_dialog > "$fake/before"; printf '%s\n' ' starting up' > "$fake/after"
hrun 5
[[ "$hrc" == 3 && "$(nkeys)" == 1 && "$hout" == *"devch: dialog gone but the composer was not reached"* ]] \
  && ok "devch: a dialog that goes without a composer is not reported as success" \
  || bad "devch: gone without composer" "rc=$hrc keys=$(nkeys) out=$hout"

# the dialog quoted in a transcript above a composer is not the dialog: no key
hreset; { good_dialog; composer_screen; } | under_banner > "$fake/before"
hrun 1
[[ "$hrc" == 2 && "$(nkeys)" == 0 && "$hout" == *"dialog text did not match"* ]] && ok "devch: dialog text quoted above a composer gets no key (a line after option 2 that is not the hint is a mismatch, exit 2)" \
  || bad "devch: quoted dialog" "rc=$hrc keys=$(nkeys) out=$hout"

# the bound: a screen that never shows the dialog ends the helper by itself
hreset; printf '%s\n' ' loading' | under_banner > "$fake/before"
t0=$SECONDS; hrun 1
[[ "$hrc" == 1 && $((SECONDS - t0)) -lt $((6 + MARGIN_EXTRA)) ]] && ok "devch: the wait is bounded by the deadline" \
  || bad "devch: the wait is bounded" "rc=$hrc secs=$((SECONDS - t0))"

# a hung tmux or composer-check must not outlive the deadline: every call is bounded
# by the helper's CALL_TIMEOUT and by the time the current wait has left
hung() { # name, switch file, rc wanted, keys wanted, deadline, [allowed seconds]
  local name="$1" sw="$2" wantrc="$3" wantkeys="$4" dl="$5" allow="${6:-$((${5} + 4))}" t0
  hreset; if [[ "$sw" == hang_press ]]; then good_dialog > "$fake/before"; else printf '%s\n' ' loading' | under_banner > "$fake/before"; fi
  : > "$fake/$sw"; t0=$SECONDS
  hrun "$dl"
  [[ "$hrc" == "$wantrc" && "$(nkeys)" == "$wantkeys" && $((SECONDS - t0)) -lt $((allow + MARGIN_EXTRA)) ]] \
    && ok "devch: $name: ends in time with rc $wantrc and $wantkeys key(s)" \
    || bad "devch: $name" "rc=$hrc keys=$(nkeys) secs=$((SECONDS - t0)) out=$hout"
}
hung "a hung capture (clamped to the deadline)" hang_capture 1 0 2
hung "a hung composer-check" hang_composer 1 0 2

# director#858: a capture that fails is not a blank screen. A pane tmux cannot read ends the wait
# after a few failures in a row, and the line says so, instead of polling to the startup ceiling.
hreset; : > "$fake/fail_capture"
t0=$SECONDS; HSTARTUP=$((30 + MARGIN_EXTRA * 2)); hrun 1; HSTARTUP=""
[[ "$hrc" == 1 && "$(nkeys)" == 0 && "$hout" == *"devch: gave up, the pane could not be read"* && $((SECONDS - t0)) -lt $((6 + MARGIN_EXTRA)) ]] \
  && ok "devch: a pane that cannot be read ends the wait early and the line says so" \
  || bad "devch: unreadable pane" "rc=$hrc secs=$((SECONDS - t0)) out=$hout"
m4="$(mutant unreadableblank 'if unreadable >= UNREADABLE_LIMIT:' 'if False:')" || m4=""
if [[ -n "$m4" ]]; then
  hreset; : > "$fake/fail_capture"
  t0=$SECONDS; HSTARTUP=$((3 + DL_EXTRA)); HELPER_SAVE="$HELPER_RUN"; HELPER_RUN="$m4"; hrun 1; HELPER_RUN="$HELPER_SAVE"; HSTARTUP=""
  [[ "$hrc" == 1 && "$hout" == *"claude had drawn nothing past the launcher output"* ]] \
    && ok "control: a helper that counts no failed captures polls a dead pane to the startup ceiling and describes it as seen" \
    || bad "control: unreadable pane polled to the ceiling" "rc=$hrc out=$hout"
else bad "control: unreadable-pane mutant could not be built"; fi

# a blank pane with a startup ceiling longer than the deadline: the helper keeps polling past the
# deadline, since claude has drawn nothing, and gives up only at the ceiling
hreset; : > "$fake/before"
t0=$SECONDS; HSTARTUP=$((3 + DL_EXTRA)); hrun 1; HSTARTUP=""
[[ "$hrc" == 1 && "$hout" == *"devch: gave up after $((3 + DL_EXTRA)) s, claude had drawn nothing past the launcher output"* && $((SECONDS - t0)) -ge $((2 + DL_EXTRA)) ]] \
  && ok "devch: a blank pane is polled past the deadline to the startup ceiling" \
  || bad "devch: blank pane, ceiling longer than the deadline" "rc=$hrc secs=$((SECONDS - t0)) out=$hout"

m6="$(mutant blankdrawn "$DRAWN_LINE" 'drawn = True')" || m6=""
if [[ -n "$m6" ]]; then
  hreset; : > "$fake/before"
  HSTARTUP=$((3 + DL_EXTRA)); HELPER_SAVE="$HELPER_RUN"; HELPER_RUN="$m6"; hrun 1; HELPER_RUN="$HELPER_SAVE"; HSTARTUP=""
  [[ "$hrc" == 1 && "$hout" == *"devch: gave up after $((1 + DL_EXTRA)) s, last screen was (blank)"* ]] \
    && ok "control: a helper that reads a blank pane as drawn gives up at the deadline instead of the startup ceiling" \
    || bad "control: blank pane read as drawn" "rc=$hrc out=$hout"
else bad "control: blank-pane mutant could not be built"; fi

# the banner was seen and a clear left the screen blank: nothing has been drawn, so the startup
# ceiling runs and the short deadline does not (director#858 review M3)
hreset; banner_line > "$fake/before"
( n=0; until [[ -f "$fake/read_done" ]] || (( ++n > 600 )); do sleep 0.1; done; sleep 1; : > "$fake/before.new"; mv -f "$fake/before.new" "$fake/before" ) & swap_pid=$!
HSTARTUP=$((3 + DL_EXTRA)); hrun 1; HSTARTUP=""; wait "$swap_pid"
[[ "$hrc" == 1 && "$hout" == *"devch: gave up after $((3 + DL_EXTRA)) s, claude had drawn nothing past the launcher output"* ]] \
  && ok "devch: a banner that was seen and then cleared to a blank screen is not a claude screen" \
  || bad "devch: banner then blank screen" "rc=$hrc out=$hout"
m8="$(mutant blankgone '(banner_seen and not seen and any(ln.strip() for ln in text.splitlines()))' '(banner_seen and not seen)')" || m8=""
if [[ -n "$m8" ]]; then
  hreset; banner_line > "$fake/before"
  ( n=0; until [[ -f "$fake/read_done" ]] || (( ++n > 600 )); do sleep 0.1; done; sleep 1; : > "$fake/before.new"; mv -f "$fake/before.new" "$fake/before" ) & swap_pid=$!
  HSTARTUP=$((3 + DL_EXTRA)); HELPER_SAVE="$HELPER_RUN"; HELPER_RUN="$m8"; hrun 1; HELPER_RUN="$HELPER_SAVE"; HSTARTUP=""; wait "$swap_pid"
  [[ "$hrc" == 1 && "$hout" == *"devch: gave up after $((1 + DL_EXTRA)) s, last screen was (blank)"* ]] \
    && ok "control: a helper that counts a blank screen after the banner as drawn starts the short deadline on it" \
    || bad "control: banner then blank, counted as drawn" "rc=$hrc out=$hout"
else bad "control: blank-after-banner mutant could not be built"; fi

# N2: a seat whose banner the helper never saw, and which reached its composer, is not a give-up
hreset; composer_screen > "$fake/before"; : > "$fake/composer_now"
HSTARTUP=$((2 + DL_EXTRA)); HEXTRA=(--failed-file "$fake/failed.log" --seat s1); hrun 1; HSTARTUP=""; HEXTRA=()
[[ "$hrc" == 0 && "$hout" == *"devch: composer reached, no dialog seen"* && ! -s "$fake/failed.log" ]] \
  && ok "devch: at the startup ceiling a pane that holds the composer is done, and nothing is written" \
  || bad "devch: composer at the startup ceiling" "rc=$hrc out=$hout log=$(cat "$fake/failed.log" 2>/dev/null)"
m9="$(mutant ceilingnocheck 'if pane.composer_empty(checker):
                say("devch: composer reached, no dialog seen")
                return 0
            say("devch: gave up after %g s, claude had drawn nothing' 'if False:
                say("devch: composer reached, no dialog seen")
                return 0
            say("devch: gave up after %g s, claude had drawn nothing')" || m9=""
if [[ -n "$m9" ]]; then
  hreset; composer_screen > "$fake/before"; : > "$fake/composer_now"
  HSTARTUP=$((2 + DL_EXTRA)); HEXTRA=(--failed-file "$fake/failed.log" --seat s1); HELPER_SAVE="$HELPER_RUN"; HELPER_RUN="$m9"; hrun 1; HELPER_RUN="$HELPER_SAVE"; HSTARTUP=""; HEXTRA=()
  [[ "$hrc" == 1 && -s "$fake/failed.log" ]] \
    && ok "control: a helper that skips the composer check at the ceiling logs a seat at its composer as a give-up" \
    || bad "control: no composer check at the ceiling" "rc=$hrc out=$hout"
else bad "control: ceiling-no-check mutant could not be built"; fi

# N6: a give-up after failing captures says how many failed
hreset; printf '%s\n' ' loading' | under_banner > "$fake/before"; : > "$fake/fail_first2"
hrun 1
[[ "$hrc" == 1 && "$hout" =~ \;\ ([0-9]+)\ of\ ([0-9]+)\ captures\ failed && "${BASH_REMATCH[1]}" -ge 1 && "${BASH_REMATCH[1]}" -lt "${BASH_REMATCH[2]}" ]] \
  && ok "devch: a give-up during failing captures says how many captures failed" \
  || bad "devch: give-up during failing captures" "rc=$hrc out=$hout"
m10="$(mutant nofailcount 'return "; %d of %d captures failed" % (failed, captures) if failed else ""' 'return ""')" || m10=""
if [[ -n "$m10" ]]; then
  hreset; printf '%s\n' ' loading' | under_banner > "$fake/before"; : > "$fake/fail_first2"
  HELPER_SAVE="$HELPER_RUN"; HELPER_RUN="$m10"; hrun 1; HELPER_RUN="$HELPER_SAVE"
  [[ "$hrc" == 1 && "$hout" != *"captures failed"* ]] \
    && ok "control: a helper that does not count failed captures gives up without saying so" \
    || bad "control: failed captures uncounted" "rc=$hrc out=$hout"
else bad "control: no-failure-count mutant could not be built"; fi

# N12: the startup give-up says how many captures failed, as the deadline give-up does
hreset; banner_line > "$fake/before"; : > "$fake/fail_first2"
HSTARTUP=$((3 + DL_EXTRA)); hrun 1; HSTARTUP=""
[[ "$hrc" == 1 && "$hout" == *"claude had drawn nothing past the launcher output"* && "$hout" =~ \;\ ([0-9]+)\ of\ ([0-9]+)\ captures\ failed && "${BASH_REMATCH[1]}" -ge 1 && "${BASH_REMATCH[1]}" -lt "${BASH_REMATCH[2]}" ]] \
  && ok "devch: a startup give-up during failing captures says how many captures failed" \
  || bad "devch: startup give-up during failing captures" "rc=$hrc out=$hout"
m11="$(mutant nostartupfailcount '(startup, last_line(last), failures(failed, captures))' '(startup, last_line(last), "")')" || m11=""
if [[ -n "$m11" ]]; then
  hreset; banner_line > "$fake/before"; : > "$fake/fail_first2"
  HSTARTUP=$((3 + DL_EXTRA)); HELPER_SAVE="$HELPER_RUN"; HELPER_RUN="$m11"; hrun 1; HELPER_RUN="$HELPER_SAVE"; HSTARTUP=""
  [[ "$hrc" == 1 && "$hout" == *"claude had drawn nothing"* && "$hout" != *"captures failed"* ]] \
    && ok "control: a helper that leaves the failure count off the startup give-up gives up without saying so" \
    || bad "control: startup give-up failure count dropped" "rc=$hrc out=$hout"
else bad "control: no-startup-failure-count mutant could not be built"; fi

# the banner was seen and is gone: claude has redrawn the screen, so the short deadline runs
hreset; banner_line > "$fake/before"
( n=0; until [[ -f "$fake/read_done" ]] || (( ++n > 600 )); do sleep 0.1; done; sleep 1; trust_screen > "$fake/before.new"; mv -f "$fake/before.new" "$fake/before" ) & swap_pid=$!
t0=$SECONDS; HSTARTUP=$((30 + MARGIN_EXTRA * 2)); hrun 2; HSTARTUP=""; wait "$swap_pid"
[[ "$hrc" == 1 && "$hout" == *"devch: gave up after $((2 + DL_EXTRA)) s, last screen was Do you trust the files"* && $((SECONDS - t0)) -lt $((8 + MARGIN_EXTRA)) ]] \
  && ok "devch: a banner that was seen and has gone means claude has drawn, so the short deadline runs" \
  || bad "devch: banner seen then gone" "rc=$hrc secs=$((SECONDS - t0)) out=$hout"

m7="$(mutant forgetbanner "$DRAWN_LINE" 'drawn = seen and any(ln.strip() for ln in below)')" || m7=""
if [[ -n "$m7" ]]; then
  hreset; banner_line > "$fake/before"
  ( n=0; until [[ -f "$fake/read_done" ]] || (( ++n > 600 )); do sleep 0.1; done; sleep 1; trust_screen > "$fake/before.new"; mv -f "$fake/before.new" "$fake/before" ) & swap_pid=$!
  t0=$SECONDS; HSTARTUP=$((3 + DL_EXTRA)); HELPER_SAVE="$HELPER_RUN"; HELPER_RUN="$m7"; hrun 2; HELPER_RUN="$HELPER_SAVE"; HSTARTUP=""; wait "$swap_pid"
  [[ "$hrc" == 1 && "$hout" == *"claude had drawn nothing past the launcher output"* ]] \
    && ok "control: a helper that forgets it saw the banner waits for the startup ceiling on the screen claude drew" \
    || bad "control: banner seen then gone, forgotten" "rc=$hrc out=$hout"
else bad "control: forget-banner mutant could not be built"; fi

# the give-up names the first line under the banner, not the top of the pane
hreset; { printf '%s\n' 'director-mcp: some notice' 'slice.sh: some stderr'; banner_line; printf '%s\n' ' Do you trust the files in this folder?' ' 1. Yes, proceed'; } > "$fake/before"
hrun 1
[[ "$hrc" == 1 && "$hout" == *"last screen was Do you trust the files in this folder?"* && "$hout" != *"last screen was director-mcp"* ]] \
  && ok "devch: the give-up line names the first line under the banner, not the top of the pane" \
  || bad "devch: give-up names the top of the pane" "rc=$hrc out=$hout"

# a real tmux, on a private server under its own socket in scratch, at width 80: a long launcher
# line wraps, and what claude drew sits below the launcher's real stderr. Skipped, not passed, with no tmux.
rt_tmux=""
IFS=: read -ra rt_path_parts <<< "$PATH"
for d in "${rt_path_parts[@]}" /opt/homebrew/bin /usr/local/bin /usr/bin; do
  [[ "${VERIFY_NO_TMUX:-}" != 1 && "$d" != "$root/bin" && -x "$d/tmux" ]] && { rt_tmux="$d/tmux"; break; }
done
if [[ -z "$rt_tmux" ]]; then
  skp "devch: real tmux cases (wrapped launcher lines, launcher stderr above the dialog)" "no tmux on PATH"
else
  rt_dir="$(mktemp -d "$root/dvt.XXXXXX")"; rt_path="$(dirname "$rt_tmux"):/usr/bin:/bin"
  rt() { env -i PATH="$rt_path" HOME="$root" TMUX_TMPDIR="$rt_dir" tmux -L devt -f /dev/null "$@"; }
  rt_reset() { hreset; hrc=unset; hout=unset; }  # a case whose run never happens then fails its own check
  rt_pane() { # $1 = the pane's script; prints the pane id of a detached 80x24 session running it
    rt kill-server >/dev/null 2>&1 || true
    rt new-session -d -x 80 -y 24 -s t "bash $1" && rt list-panes -t t -F '#{pane_id}'
  }
  rt_run() { # pane id, startup, deadline: runs the helper against the private server; sets hrc and hout
    hrc=0
    hout="$(env -i PATH="$rt_path" HOME="$root" TMPDIR="$root" TMUX_TMPDIR="$rt_dir" FAKE="$fake" \
      DIRECTOR_DEVCH_DEADLINE="$3" DIRECTOR_DEVCH_STARTUP="$2" DIRECTOR_DEVCH_POLL=0.1 DIRECTOR_DEVCH_AFTER="$((3 + AFTER_EXTRA))" \
      DIRECTOR_DEVCH_COMPOSER_CHECK="$root/bin/composer-check-stub" \
      "$HELPER_RUN" --pane "$1" --tmux-arg=-L --tmux-arg=devt 2>&1)" || hrc=$?
  }
  rt_notice="$(printf 'x%.0s' $(seq 1 150))"
  rt_head="printf 'director-mcp: notice %s\n' '$rt_notice' >&2; printf '%s\n' 'cast-launch: seat-under-test -> role/builder identity=none as agent://t/x on h:1, cwd /w' >&2"
  # (a) the wrapped launcher lines and the banner, and no claude: nothing has been drawn
  rt_reset
  printf '%s\nsleep 40\n' "$rt_head" > "$rt_dir/a.sh"
  pid="$(rt_pane "$rt_dir/a.sh")" && sleep 1 && rt_run "$pid" $((3 + DL_EXTRA)) 1
  rt kill-server >/dev/null 2>&1 || true
  [[ "$hrc" == 1 && "$hout" == *"devch: gave up after $((3 + DL_EXTRA)) s, claude had drawn nothing past the launcher output"* ]] \
    && ok "devch: real tmux, width 80: wrapped launcher lines and the banner alone are not a claude screen" \
    || bad "devch: real tmux, wrapped launcher lines" "rc=$hrc out=$hout"
  # (b) the launcher's stderr above the dialog: one key, once
  # the composer-check stub says "empty" only once the pane itself has drawn the composer: a stub that
  # always said so would end the run on the blank moment between the clear and the dialog
  rt_reset
  printf '%s\nsleep 0.5\n' "$rt_head" > "$rt_dir/b.sh"
  { echo "printf '\\033[2J\\033[H'"; echo "cat <<'EOF'"; good_dialog; echo "EOF"; echo "IFS= read -r k; printf 'got:%s' \"\$k\" > '$rt_dir/key'"; echo ": > '$fake/composer_now'"; echo "printf '\\033[2J\\033[H'"; echo "cat <<'EOF'"; composer_screen; echo "EOF"; echo "sleep 40"; } >> "$rt_dir/b.sh"
  : > "$rt_dir/key"
  pid="$(rt_pane "$rt_dir/b.sh")" && rt_run "$pid" $((20 + MARGIN_EXTRA)) $((20 + MARGIN_EXTRA))
  rt kill-server >/dev/null 2>&1 || true
  [[ "$hrc" == 0 && "$(cat "$rt_dir/key")" == "got:" && "$hout" == *"devch: dismissed, composer reached"* ]] \
    && ok "devch: real tmux, width 80: the dialog drawn below the launcher's stderr gets its one key, Enter, and the pane receives it as a line end with no text" \
    || bad "devch: real tmux, dialog below launcher stderr" "rc=$hrc key=$(cat "$rt_dir/key") out=$hout"
  # (c) the launcher's lines above another claude screen: no key, the deadline runs, the line names that screen
  rt_reset
  { printf '%s\nsleep 0.5\n' "$rt_head"; echo "cat <<'EOF'"; trust_screen; echo "EOF"; echo "sleep 40"; } > "$rt_dir/c.sh"
  pid="$(rt_pane "$rt_dir/c.sh")" && rt_run "$pid" $((20 + MARGIN_EXTRA)) $((2 + DL_EXTRA))
  rt kill-server >/dev/null 2>&1 || true
  [[ "$hrc" == 1 && "$hout" == *"devch: gave up after $((2 + DL_EXTRA)) s, last screen was Do you trust the files in this folder?"* ]] \
    && ok "devch: real tmux, width 80: the launcher's lines above a claude screen are not mistaken for it, and the screen is named" \
    || bad "devch: real tmux, launcher lines above a trust screen" "rc=$hrc out=$hout"
  # control: a helper that reads a capture without -J mistakes the banner's wrapped tail for a claude screen.
  # The test banner is 88 characters, so at width 80 ", cwd /w" lands on a row below its first row; the
  # notice above the banner never counts either way. Such a helper starts the short deadline and names that row.
  m5="$(mutant nojoin '"capture-pane", "-p", "-J", "-t"' '"capture-pane", "-p", "-t"')" || m5=""
  if [[ -n "$m5" ]]; then
    rt_reset
    printf '%s\nsleep 40\n' "$rt_head" > "$rt_dir/a2.sh"
    pid="$(rt_pane "$rt_dir/a2.sh")" && sleep 1 && HELPER_SAVE="$HELPER_RUN" && HELPER_RUN="$m5" && rt_run "$pid" $((3 + DL_EXTRA)) $((1 + DL_EXTRA)); HELPER_RUN="$HELPER_SAVE"
    rt kill-server >/dev/null 2>&1 || true
    [[ "$hrc" == 1 && "$hout" == *"devch: gave up after $((1 + DL_EXTRA)) s, last screen was , cwd /w"* ]] \
      && ok "control: a helper that captures without -J takes the wrapped tail of the banner for a claude screen" \
      || bad "control: capture without -J" "rc=$hrc out=$hout"
  else bad "control: no-join mutant could not be built"; fi
fi
# the one press has its own bound (CALL_TIMEOUT, 10 s), not what the first wait has left. The
# fake press sleeps 30 s, so the case allows 20 s: halfway between the helper's limit and the
# sleep. A bound two seconds past the limit failed a correct helper that started 2 s late
# (director#809, corporate: 12 s against 12 s). A helper that waits out the sleep, or whose limit
# is 25 s, still fails here, on elapsed time and on the message below; a hang that ends between
# 10 and 20 s passes this elapsed check, and the message check names the limit it ran under.
hung "a hung send-keys" hang_press 4 1 8 20
[[ "$hout" == *"timed out after 10 s"* ]] \
  && ok "devch: a send-keys that hangs is reported as timed out after the limit it ran under, never retried" \
  || bad "devch: hung send-keys message" "$hout"

# a dialog first seen with almost none of the first wait left still gets its key: the
# press is not clamped by that wait
hreset; good_dialog > "$fake/before"; composer_screen > "$fake/after"; : > "$fake/composer_after"
# the fake capture counts its sleep from its own start, after the process start that a slow host
# makes wait first, so the dialog is timed one process start (a third of the reference round trip)
# short of 2 + DL_EXTRA: it then arrives about 1 s before the deadline at every scale
late="$(awk -v d="$((2 + DL_EXTRA))" -v u="${unit:-0}" 'BEGIN { x = d - u / 3; if (x < 1) x = 1; printf "%.2f", x }')"
printf '%s\n' "$late" > "$fake/late_dialog"; : > "$fake/slow_press"
hrun 3
[[ "$hrc" == 0 && "$(nkeys)" == 1 && "$hout" == *"devch: dismissed, composer reached"* ]] \
  && ok "devch: a dialog seen near the deadline still gets its one key, with its own bound" \
  || bad "devch: press near the deadline" "rc=$hrc keys=$(nkeys) out=$hout"

# the fake capture fails closed on a late_dialog value that is not a number: an empty or
# non-numeric file must not serve the dialog at once, because the case above would then
# see it with the whole deadline left and pass without testing the press bound
for badv in empty word; do
  hreset; good_dialog > "$fake/before"
  if [[ "$badv" == empty ]]; then : > "$fake/late_dialog"; else printf 'soon\n' > "$fake/late_dialog"; fi
  srv=""; src=0
  srv="$(env -i PATH="$root/bin:/usr/bin:/bin" FAKE="$fake" "$root/bin/tmux" capture-pane -p -t %7 2>/dev/null)" || src=$?
  [[ "$src" != 0 && "$srv" != *"Loading development channels"* ]] \
    && ok "devch: the fake capture refuses a $badv late_dialog value and serves no dialog" \
    || bad "devch: fake capture, $badv late_dialog value" "rc=$src served=${srv:0:60}"
done

# and the near-deadline case itself cannot pass on a bad late_dialog value: every capture
# must fail, not only the first, so the helper gives up at its deadline and presses nothing.
# A stub that refuses once and then serves the dialog with the whole wait left lets the
# press-clamp mutant pass the case without testing the bound.
for badv in empty word; do
  hreset; good_dialog > "$fake/before"; composer_screen > "$fake/after"; : > "$fake/composer_after"
  if [[ "$badv" == empty ]]; then : > "$fake/late_dialog"; else printf 'soon\n' > "$fake/late_dialog"; fi
  : > "$fake/slow_press"
  hrun 3
  [[ "$hrc" != 0 && "$(nkeys)" == 0 ]] \
    && ok "devch: a $badv late_dialog value fails the near-deadline case instead of passing it" \
    || bad "devch: near-deadline case, $badv late_dialog value" "rc=$hrc keys=$(nkeys) out=${hout:0:120}"
done

# a failed send-keys is reported, not hidden
hreset; good_dialog > "$fake/before"
cp "$root/bin/tmux" "$root/bin/tmux-ok"
cat > "$root/bin/tmux" <<'STUB'
#!/usr/bin/env bash
while [[ "${1:-}" == -S || "${1:-}" == -L ]]; do shift 2; done
case "${1:-}" in capture-pane) cat "$FAKE/before" ;; send-keys) echo "no server" >&2; exit 1 ;; esac
STUB
hrun 3; cp "$root/bin/tmux-ok" "$root/bin/tmux"
[[ "$hrc" == 4 && "$hout" == *"devch: sending the key failed"* ]] \
  && ok "devch: a failed key send is reported with its own exit code" \
  || bad "devch: failed send" "rc=$hrc out=$hout"

# through the launcher: a cue seat in a pane arms the helper, which presses once
mkdir -p "$root/.local/state/wardrobe"
devch_cast() { # extra KEY=VALUE pairs; role builder; DEVCH_SCREEN=trust puts the trust screen in place before the cast
  hreset; if [[ "${DEVCH_SCREEN:-}" == trust ]]; then trust_screen | under_banner > "$fake/before"; else good_dialog > "$fake/before"; fi
  composer_screen > "$fake/after"; : > "$fake/composer_after"
  cast builder FAKE="$fake" DIRECTOR_DEVCH_DEADLINE="$((3 + DL_EXTRA))" DIRECTOR_DEVCH_POLL=0.1 DIRECTOR_DEVCH_AFTER="$((2 + AFTER_EXTRA))" \
    DIRECTOR_DEVCH_COMPOSER_CHECK="$root/bin/composer-check-stub" "$@"
}
if devch_cast DIRECTOR_CUE=1 TMUX_PANE=%7 TMUX="$root/fake.sock,1,0"; then
  for _ in $(seq 1 $((50 + 10 * MARGIN_EXTRA))); do [[ -f "$fake/pressed" ]] && break; sleep 0.1; done
  [[ "$(cat "$fake/keys" 2>/dev/null)" == "send-keys -t %7 Enter" ]] \
    && ok "devch: a cue seat in a pane arms the helper and one key reaches the pane" \
    || bad "devch: armed through the launcher" "keys=$(cat "$fake/keys" 2>/dev/null) calls=$(cat "$fake/calls" 2>/dev/null)"
  grep -q "channel cue ON (DIRECTOR_CUE=1), devch helper armed" "$root/out/stderr" \
    && ok "devch: the spawn line says the helper is armed, after the cue note" \
    || bad "devch: spawn line" "$(cat "$root/out/stderr")"
  grep -q -- "-S $root/fake.sock" "$fake/calls" \
    && ok "devch: the helper talks to the pane's own tmux server, taken from TMUX" \
    || bad "devch: the tmux server comes from TMUX" "$(cat "$fake/calls" 2>/dev/null)"
else
  bad "devch: cue seat cast in a pane" "$(cat "$root/out/stderr")"
fi
# a helper that gives up leaves its line in devch-failed.log beside the spawn log (director#856)
failed_log="$root/.local/state/wardrobe/devch-failed.log"
devch_ownlog() { # the helper's own log beside the spawn log (devch-<agent>.log), not the failed file
  local f; for f in "$root"/.local/state/wardrobe/devch-*.log; do [[ -e "$f" && "$f" != "$failed_log" ]] && cat "$f"; done
}
devch_gaveup() { # prints the failed-file line the launcher's helper wrote for a pane that shows the trust screen
  : > "$failed_log" 2>/dev/null || { mkdir -p "$(dirname "$failed_log")"; : > "$failed_log"; }
  # the trust screen is in place before the cast (devch_cast writes it first), so the helper
  # can never see the dialog and press: the line below can only come from a give-up
  if DEVCH_SCREEN=trust devch_cast DIRECTOR_CUE=1 TMUX_PANE=%7 TMUX="$root/fake.sock,1,0"; then
    for _ in $(seq 1 $((100 + 20 * MARGIN_EXTRA))); do [[ -s "$failed_log" ]] && break; sleep 0.1; done
    nkeys > "$root/gaveup.keys"  # this function runs in a subshell: its fake dir is read here, not by the caller
    cat "$failed_log"
  fi
}
gl="$(devch_gaveup)"
own="$(devch_ownlog)"
[[ "$gl" == *" exit=1 devch: gave up after "* && "$gl" == *" seat="* ]] \
  && ok "devch: a helper started by the launcher that gives up leaves one line in devch-failed.log beside the spawn log" \
  || bad "devch: failed log through the launcher" "line=$gl"
[[ "$own" == *"devch: gave up after "* && "$(cat "$root/gaveup.keys")" == 0 ]] \
  && ok "devch: the same give-up is in the seat's own devch log, and no key was pressed" \
  || bad "devch: own log through the launcher" "own=$own keys=$(cat "$root/gaveup.keys")"
# the launcher's banner is what the helper reads as the end of the launcher's output
[[ "$(tail -n 1 "$root/out/stderr")" =~ ^cast-launch:\ [^\ ]+\ -\>\ role/ ]] \
  && ok "devch: the launcher's last stderr line is the banner the helper looks for" \
  || bad "devch: banner is the last launcher line" "last=$(tail -n 1 "$root/out/stderr")"
mut_dir="$root/inst-nofailedfile"; mkdir -p "$mut_dir"
python3 -I -c 'import sys
s=open(sys.argv[1]).read()
a="        --failed-file \"$devch_failed\" --seat \"${MARVEL_SESSION:-$DIRECTOR_AGENT_ID}\" \\\n"
assert s.count(a)==1
open(sys.argv[2],"w").write(s.replace(a,""))' "$LAUNCH" "$mut_dir/cast-launch.sh" && cp "$HELPER" "$mut_dir/dismiss-devch" && chmod +x "$mut_dir/cast-launch.sh"
if [[ -x "$mut_dir/cast-launch.sh" ]]; then
  LAUNCH_SAVED="$LAUNCH"; LAUNCH="$mut_dir/cast-launch.sh"; gl="$(devch_gaveup)"; LAUNCH="$LAUNCH_SAVED"
  [[ -z "$gl" ]] && ok "control: a launcher that does not pass --failed-file leaves devch-failed.log empty" \
    || bad "control: launcher without --failed-file" "line=$gl"
else bad "control: launcher without --failed-file could not be built"; fi
# an installed launcher is a symlink to lib/cast-launch/<sha>/cast-launch.sh: the helper is found beside the real file
inst="$root/installed"; mkdir -p "$inst/lib" "$inst/bin"
cp "$LAUNCH" "$inst/lib/cast-launch.sh"; cp "$HELPER" "$inst/lib/dismiss-devch"; chmod +x "$inst/lib/cast-launch.sh"
ln -sfn "$inst/lib/cast-launch.sh" "$inst/bin/cast-launch"
LAUNCH_SAVED="$LAUNCH"; LAUNCH="$inst/bin/cast-launch"
if devch_cast DIRECTOR_CUE=1 TMUX_PANE=%7 TMUX="$root/fake.sock,1,0"; then
  for _ in $(seq 1 $((50 + 10 * MARGIN_EXTRA))); do [[ -f "$fake/pressed" ]] && break; sleep 0.1; done
  [[ "$(cat "$fake/keys" 2>/dev/null)" == "send-keys -t %7 Enter" ]] \
    && ok "devch: a launcher installed as a symlink finds the helper beside the real file" \
    || bad "devch: symlinked launcher" "keys=$(cat "$fake/keys" 2>/dev/null) err=$(cat "$root/out/stderr")"
else
  bad "devch: symlinked launcher cast" "$(cat "$root/out/stderr")"
fi
LAUNCH="$LAUNCH_SAVED"
# A cue seat that cannot arm the helper must not start at a dialog nobody will answer
# (I-1059). The launcher drops the dev-channels flag, turns the cue off in the shim env, says
# so on the spawn line, and writes one countable line to the spawn log so a sweep sees a
# degraded seat without reading panes.
devch_spawn_log="$root/out/devch-degraded-spawn.log"; rm -f "$devch_spawn_log"
if devch_cast DIRECTOR_CUE=1 TMUX_PANE= WARDROBE_SPAWN_LOG="$devch_spawn_log"; then
  sleep "$((1 + AFTER_EXTRA))"
  [[ ! -e "$fake/calls" ]] && grep -q "devch helper not armed" "$root/out/stderr" \
    && ok "devch: with no TMUX_PANE the helper is not armed and the launcher says so" \
    || bad "devch: no pane" "calls=$(cat "$fake/calls" 2>/dev/null) err=$(cat "$root/out/stderr")"
  ! grep -q -- "--dangerously-load-development-channels" "$root/out/claude.args" \
    && ok "devch: with no helper armed the dev-channels flag is not passed" \
    || bad "devch: no pane, the dev-channels flag is still passed" "$(cat "$root/out/claude.args")"
  [[ "$(grep -o '"DIRECTOR_CUE":"[^"]*"' "$root/out/claude.args" | head -1 | cut -d'"' -f4)" == 0 ]] \
    && ok "devch: with no helper armed the shim env carries DIRECTOR_CUE=0" \
    || bad "devch: no pane, the shim env still turns the cue on" "$(grep -o '"DIRECTOR_CUE":"[^"]*"' "$root/out/claude.args" | head -1)"
  grep -q "cue OFF" "$root/out/stderr" \
    && ok "devch: the spawn line says the seat started with the cue off" \
    || bad "devch: the spawn line does not say the cue is off" "$(cat "$root/out/stderr")"
  [[ "$(grep -c 'degraded=cue-off reason=devch-helper-not-armed' "$devch_spawn_log" 2>/dev/null)" == 1 ]] \
    && ok "devch: one countable degraded line reaches the spawn log" \
    || bad "devch: no countable degraded line in the spawn log" "$(cat "$devch_spawn_log" 2>/dev/null)"
else
  bad "devch: cue seat cast outside a pane" "$(cat "$root/out/stderr")"
fi
for v in unset 0; do
  if [[ "$v" == 0 ]]; then
    devch_cast DIRECTOR_CUE=0 TMUX_PANE=%7 TMUX="$root/fake.sock,1,0" || { bad "devch: non-cue cast, cue $v" "$(cat "$root/out/stderr")"; continue; }
  else
    devch_cast TMUX_PANE=%7 TMUX="$root/fake.sock,1,0" || { bad "devch: non-cue cast, cue $v" "$(cat "$root/out/stderr")"; continue; }
  fi
  sleep "$((1 + AFTER_EXTRA))"
  [[ ! -e "$fake/calls" ]] && ! grep -qi "devch" "$root/out/stderr" \
    && ok "devch: a non-cue seat (cue $v) starts no helper and its spawn line says nothing of one" \
    || bad "devch: non-cue seat, cue $v" "calls=$(cat "$fake/calls" 2>/dev/null) err=$(cat "$root/out/stderr")"
done

# devch-failed.log is created, empty, when the launcher arms the helper (director#864), so a missing file
# means the launcher never armed. It is never truncated, and a launcher that does not arm creates none.
devch_wait_pressed() { for _ in $(seq 1 $((50 + 10 * MARGIN_EXTRA))); do [[ -f "$fake/pressed" ]] && break; sleep 0.1; done; }
fl_dir="$root/fl-armed"; fl="$fl_dir/devch-failed.log"
if devch_cast DIRECTOR_CUE=1 TMUX_PANE=%7 TMUX="$root/fake.sock,1,0" WARDROBE_SPAWN_LOG="$fl_dir/spawn.log"; then
  devch_wait_pressed
  [[ -f "$fl" && ! -s "$fl" ]] \
    && ok "devch: a launcher that arms the helper creates an empty devch-failed.log beside the spawn log" \
    || bad "devch: failed log created when armed" "exists=$([[ -e "$fl" ]] && echo yes || echo no) size=$(wc -c < "$fl" 2>/dev/null)"
else
  bad "devch: armed cast for the failed-log case" "$(cat "$root/out/stderr")"
fi
fl_dir="$root/fl-keep"; fl="$fl_dir/devch-failed.log"; mkdir -p "$fl_dir"
printf '%s\n' "2026-12-17T00:00:00Z seat=earlier exit=1 devch: gave up after 3s" > "$fl"
before_fl="$(cat "$fl")"
if devch_cast DIRECTOR_CUE=1 TMUX_PANE=%7 TMUX="$root/fake.sock,1,0" WARDROBE_SPAWN_LOG="$fl_dir/spawn.log"; then
  devch_wait_pressed
  [[ "$(cat "$fl")" == "$before_fl" ]] \
    && ok "devch: a launcher that arms the helper leaves the lines already in devch-failed.log as they were" \
    || bad "devch: failed log truncated or changed when armed" "before=$before_fl after=$(cat "$fl")"
else
  bad "devch: armed cast over an existing failed log" "$(cat "$root/out/stderr")"
fi
fl_dir="$root/fl-nopane"; fl="$fl_dir/devch-failed.log"
if devch_cast DIRECTOR_CUE=1 TMUX_PANE= WARDROBE_SPAWN_LOG="$fl_dir/spawn.log"; then
  sleep 1
  [[ ! -e "$fl" ]] && grep -q "devch helper not armed" "$root/out/stderr" \
    && ok "devch: a launcher that does not arm the helper (no pane) creates no devch-failed.log" \
    || bad "devch: failed log created without arming" "exists=$([[ -e "$fl" ]] && echo yes || echo no) err=$(cat "$root/out/stderr")"
else
  bad "devch: unarmed cast for the failed-log case" "$(cat "$root/out/stderr")"
fi
fl_dir="$root/fl-noncue"; fl="$fl_dir/devch-failed.log"
if devch_cast TMUX_PANE=%7 TMUX="$root/fake.sock,1,0" WARDROBE_SPAWN_LOG="$fl_dir/spawn.log"; then
  sleep 1
  [[ ! -e "$fl" ]] \
    && ok "devch: a non-cue seat creates no devch-failed.log" \
    || bad "devch: failed log created for a non-cue seat" "$(cat "$fl")"
else
  bad "devch: non-cue cast for the failed-log case" "$(cat "$root/out/stderr")"
fi
# A failed create is not armed: with a directory where devch-failed.log would be, the append open fails, so the
# launcher starts no helper and its spawn line says why, and a missing file keeps meaning "never armed".
fl_dir="$root/fl-createfails"; fl="$fl_dir/devch-failed.log"; mkdir -p "$fl"
if devch_cast DIRECTOR_CUE=1 TMUX_PANE=%7 TMUX="$root/fake.sock,1,0" WARDROBE_SPAWN_LOG="$fl_dir/spawn.log"; then
  sleep 1
  [[ ! -e "$fake/calls" ]] && grep -q "devch helper not armed" "$root/out/stderr" \
    && ! grep -q "devch helper armed" "$root/out/stderr" && ! grep -q -e "--dangerously-load-development-channels" "$root/out/claude.args" && grep -q "failed log not created" "$root/out/stderr" \
    && ok "devch: a launcher that cannot create devch-failed.log starts no helper and says the failed log was not created" \
    || bad "devch: helper armed although devch-failed.log could not be created" "calls=$(cat "$fake/calls" 2>/dev/null) err=$(cat "$root/out/stderr")"
else
  bad "devch: cast for the failed-create case" "$(cat "$root/out/stderr")"
fi
# The helper's own log is part of the same precondition: with a directory where devch-<seat>.log would be, the
# helper's output redirection cannot open, so the helper could never start. The launcher says so and arms nothing,
# and it leaves devch-failed.log uncreated, so a missing file still means "never armed".
fl_dir="$root/fl-logfails"; fl="$fl_dir/devch-failed.log"; mkdir -p "$fl_dir/devch-verify-builder-0.log"
if devch_cast DIRECTOR_CUE=1 TMUX_PANE=%7 TMUX="$root/fake.sock,1,0" WARDROBE_SPAWN_LOG="$fl_dir/spawn.log"; then
  sleep 1
  [[ ! -e "$fake/calls" && ! -e "$fl" ]] && grep -q "devch helper not armed" "$root/out/stderr" \
    && ! grep -q "devch helper armed" "$root/out/stderr" && ! grep -q -e "--dangerously-load-development-channels" "$root/out/claude.args" && grep -q "helper log not opened" "$root/out/stderr" \
    && ok "devch: a launcher that cannot open the helper's own log starts no helper, creates no devch-failed.log and says the helper log was not opened" \
    || bad "devch: helper armed although its own log could not be opened" "calls=$(cat "$fake/calls" 2>/dev/null) failed_log=$([[ -e "$fl" ]] && echo present || echo absent) err=$(cat "$root/out/stderr")"
else
  bad "devch: cast for the helper-log-fails case" "$(cat "$root/out/stderr")"
fi
# The probe and the helper must use one open of the helper's own log (round 3 review). A named pipe makes the
# two opens differ without a timing race: the first open of a pipe for writing succeeds only once a reader has
# opened it, and a reader that has come and gone leaves a second open waiting forever. A launcher that probes
# the log and then lets the helper reopen the path arms nothing that runs, while its banner says armed. A launcher
# that keeps the descriptor it opened starts the helper, which presses its key into the pane.
fl_dir="$root/fl-reopen"; fl="$fl_dir/devch-failed.log"; mkdir -p "$fl_dir"; mkfifo "$fl_dir/devch-verify-builder-0.log"
( : < "$fl_dir/devch-verify-builder-0.log" ) & reader_pid=$!
if devch_cast DIRECTOR_CUE=1 TMUX_PANE=%7 TMUX="$root/fake.sock,1,0" WARDROBE_SPAWN_LOG="$fl_dir/spawn.log"; then
  devch_wait_pressed
  [[ -f "$fake/pressed" ]] && grep -q "devch helper armed" "$root/out/stderr" \
    && ok "devch: the helper starts through the descriptor the launcher opened for its own log, not a second open of the path" \
    || bad "devch: banner says armed but the helper never ran, its own log opened a second time" "pressed=$([[ -f "$fake/pressed" ]] && echo yes || echo no) err=$(cat "$root/out/stderr")"
else
  bad "devch: cast for the reopen case" "$(cat "$root/out/stderr")"
fi
# release a helper blocked on the second open (it counts as a writer for this reader), then stop both readers
( : < "$fl_dir/devch-verify-builder-0.log" ) & release_pid=$!
sleep 0.5; kill "$reader_pid" "$release_pid" 2>/dev/null || true; wait "$reader_pid" "$release_pid" 2>/dev/null || true

# the source rules: the launcher names no keystroke tool; the helper sends the one key Enter, never a digit or another key name
if grep -n -E 'send-keys|expect |xdotool|osascript|yes \|' "$LAUNCH" >/dev/null; then
  bad "devch: the launcher source names a keystroke tool"
else
  ok "devch: the launcher source names no keystroke tool"
fi
if grep -n -E '^PRESS_KEY = "Enter"$' "$HELPER" >/dev/null && ! grep -n -E '"(C-m|C-j|KPEnter|1)"' "$HELPER" >/dev/null; then
  ok "devch: the helper's one key is Enter, and it names no other key"
else
  bad "devch: the helper's one key is not Enter, or it names another key"
fi
fi # devch_too_slow == 0
if [[ "${VERIFY_ONLY:-}" == devch ]]; then
  echo "$(grep -c '^P$' "$tally") passed, $(grep -c '^F$' "$tally") failed"
  [[ "$(grep -c '^F$' "$tally")" == 0 ]] || exit 1
  if [[ "$(grep -c '^S$' "$tally")" != 0 ]]; then
    echo "verify-cast-launch: a skipped case fails the run unless VERIFY_ALLOW_SKIP=1 is set" >&2
    [[ "${VERIFY_ALLOW_SKIP:-}" == 1 ]] || exit 1
  fi
  exit
fi

# --- the cue is the default for supervisor casts (operator ruling 2026-11-05)
# It replaces the 2026-10-01 opt-in for supervisors only. A set DIRECTOR_CUE
# always wins, director casts are not included, and a headless launch (-p or
# --print) cannot use a channel, so it gets none.
cue_flag() { grep -A1 -x -- "--dangerously-load-development-channels" "$root/out/claude.args" | tail -1 | grep -qx "server:director"; }
no_cue_flag() { ! grep -q -- "--dangerously-load-development-channels" "$root/out/claude.args"; }
last_arg_is_cue() { [[ "$(tail -2 "$root/out/claude.args")" == "$(printf '%s\n' --dangerously-load-development-channels server:director)" ]]; }
for role in supervisor research-supervisor; do
  if cast "$role"; then
    cue_flag && last_arg_is_cue \
      && ok "$role, cue unset: the channel flag is on and last" \
      || bad "$role, cue unset: the channel flag is on and last" "$(tail -4 "$root/out/claude.args")"
    in_mcp DIRECTOR_CUE 1 \
      && ok "$role, cue unset: the shim env carries DIRECTOR_CUE=1" \
      || bad "$role, cue unset: the shim env carries DIRECTOR_CUE=1"
    grep -q "channel cue ON (default for supervisor casts)" "$root/out/stderr" \
      && ok "$role, cue unset: the spawn line names the default" \
      || bad "$role, cue unset: the spawn line names the default" "$(cat "$root/out/stderr")"
  else
    bad "$role cast, cue unset" "$(cat "$root/out/stderr")"
  fi
done
if cast supervisor DIRECTOR_CUE=0; then
  no_cue_flag && in_mcp DIRECTOR_CUE 0 \
    && ok "supervisor, DIRECTOR_CUE=0: no channel flag, the opt-out wins" \
    || bad "supervisor, DIRECTOR_CUE=0: no channel flag, the opt-out wins" "$(tail -4 "$root/out/claude.args")"
  grep -qi "channel cue" "$root/out/stderr" \
    && bad "supervisor, DIRECTOR_CUE=0: the spawn line says nothing about a cue" \
    || ok "supervisor, DIRECTOR_CUE=0: the spawn line says nothing about a cue"
else
  bad "supervisor cast, cue=0" "$(cat "$root/out/stderr")"
fi
if cast supervisor DIRECTOR_CUE=; then
  no_cue_flag \
    && ok "supervisor, DIRECTOR_CUE set but empty: a set value wins, no channel flag" \
    || bad "supervisor, DIRECTOR_CUE set but empty: a set value wins, no channel flag"
else
  bad "supervisor cast, cue empty" "$(cat "$root/out/stderr")"
fi
if cast builder; then
  no_cue_flag \
    && ok "builder, cue unset: still no channel flag" \
    || bad "builder, cue unset: still no channel flag"
else
  bad "builder cast, cue unset, supervisor default" "$(cat "$root/out/stderr")"
fi
if cast director; then
  no_cue_flag \
    && ok "director, cue unset: not included, no channel flag" \
    || bad "director, cue unset: not included, no channel flag"
else
  bad "director cast, cue unset" "$(cat "$root/out/stderr")"
fi
if cast supervisor DIRECTOR_CUE=1; then
  cue_flag && grep -q "channel cue ON (DIRECTOR_CUE=1)" "$root/out/stderr" \
    && ok "supervisor, DIRECTOR_CUE=1: on, with the set-value note" \
    || bad "supervisor, DIRECTOR_CUE=1: on, with the set-value note" "$(cat "$root/out/stderr")"
else
  bad "supervisor cast, cue=1" "$(cat "$root/out/stderr")"
fi
for flag in --print -p; do
  launch_args=("$flag")
  if cast supervisor; then
    no_cue_flag \
      && ok "supervisor with $flag, cue unset: a headless launch gets no channel" \
      || bad "supervisor with $flag, cue unset: a headless launch gets no channel" "$(tail -4 "$root/out/claude.args")"
  else
    bad "supervisor cast with $flag" "$(cat "$root/out/stderr")"
  fi
  launch_args=()
done

# --- the launcher and the shim agree on the cue (director#719, option D) ------
# The shim turns the cue on when DIRECTOR_CUE is unset, so a launcher that binds
# no channel and leaves the variable unset sends the seat a cue on a channel it
# never loaded: it reads "unverified" and misses mail. The launcher decides once
# and tells the shim: the shim's answer, read the way the shim reads it (the
# value in its mcp env, else the one it inherits, unset meaning on, and only 1
# meaning on), must equal whether the channel flag is bound.
shim_cue_answer() {
  local v
  if grep -q '"DIRECTOR_CUE":"' "$root/out/claude.args"; then
    v="$(grep -o '"DIRECTOR_CUE":"[^"]*"' "$root/out/claude.args" | head -1 | cut -d'"' -f4)"
  elif grep -q '^DIRECTOR_CUE=' "$root/out/claude.env"; then
    v="$(grep '^DIRECTOR_CUE=' "$root/out/claude.env" | head -1 | cut -d= -f2-)"
  else
    echo on; return
  fi
  [[ "$v" == 1 ]] && echo on || echo off
}
channel_answer() { cue_flag && echo on || echo off; }
agree_case() { # label, role, then extra KEY=VALUE pairs
  local label="$1" role="$2"; shift 2
  if cast "$role" "$@"; then
    [[ "$(shim_cue_answer)" == "$(channel_answer)" ]] \
      && ok "agree: $label: the shim's answer ($(shim_cue_answer)) matches the channel flag" \
      || bad "agree: $label: the shim's answer matches the channel flag" "shim=$(shim_cue_answer) channel=$(channel_answer) args=$(tail -4 "$root/out/claude.args" | tr '\n' ' ')"
  else
    bad "agree: $label: cast" "$(cat "$root/out/stderr")"
  fi
}
agree_case "builder, cue unset" builder
agree_case "director, cue unset" director
agree_case "supervisor, cue unset" supervisor
agree_case "research-supervisor, cue unset" research-supervisor
launch_args=(--print); agree_case "supervisor with --print, cue unset" supervisor; launch_args=()
launch_args=(-p); agree_case "builder with -p, cue unset" builder; launch_args=()
agree_case "builder, DIRECTOR_CUE=1" builder DIRECTOR_CUE=1
agree_case "supervisor, DIRECTOR_CUE=1" supervisor DIRECTOR_CUE=1
for v in 0 true yes ""; do
  agree_case "builder, DIRECTOR_CUE='$v'" builder DIRECTOR_CUE="$v"
  agree_case "supervisor, DIRECTOR_CUE='$v'" supervisor DIRECTOR_CUE="$v"
done

# --- a supervisor cast without levers on a leafed host is loud, not refused --
# director#180. The global tier stays optional: the launcher warns only when the
# local broker's monitor reports a leaf remote up, and a closed monitor port, a
# timeout or an unreadable reply all read as "not connected" (no warning).
leafz() { rm -f "$root/leafz.json" "$root/out/curl.args"; [[ -n "${1:-}" ]] && printf '%s' "$1" > "$root/leafz.json"; return 0; }
LEAF_UP='{"server_id":"x","now":"t","leafnodes":1,"leafs":[{"name":"hub"}]}'
LEAF_NONE='{"server_id":"x","now":"t","leafnodes":0,"leafs":[]}'

for role in supervisor research-supervisor; do
  leafz "$LEAF_UP"
  if cast "$role"; then
    miss=""
    grep -q "global tier is connected" "$root/out/stderr"        || miss+=" stderr-warning"
    grep -q "monitor port closed" "$root/out/stderr"             || miss+=" stderr-closed-port-caveat"
    grep -q "no global address" "$root/out/claude.args"          || miss+=" prompt-note"
    has_mcp DIRECTOR_GLOBAL_ROLE                                 && miss+=" levers-appeared"
    grep -qx "http://127.0.0.1:8222/leafz" "$root/out/curl.args" || miss+=" loopback-url"
    [[ -z "$miss" ]] && ok "$role: no levers on a leafed host warns on stderr and in the prompt, and still casts" \
                     || bad "$role lever warning" "missing:$miss"
  else
    bad "$role cast without levers on a leafed host was refused; it must warn only" "$(cat "$root/out/stderr")"
  fi
done

leafz ""
if cast supervisor; then
  grep -q "global tier is connected" "$root/out/stderr" \
    && bad "supervisor: a closed monitor port produced a warning" \
    || ok "supervisor: a closed monitor port reads as not connected, no warning"
else
  bad "supervisor cast with the monitor closed" "$(cat "$root/out/stderr")"
fi

leafz "$LEAF_NONE"
if cast supervisor; then
  grep -q "global tier is connected" "$root/out/stderr" \
    && bad "supervisor: zero leaf remotes produced a warning" \
    || ok "supervisor: zero leaf remotes reads as not connected, no warning"
else
  bad "supervisor cast with zero leaf remotes" "$(cat "$root/out/stderr")"
fi

leafz "$LEAF_UP"
if cast supervisor DIRECTOR_NATS_MONITOR_URL=http://127.0.0.1:9999; then
  grep -qx "http://127.0.0.1:9999/leafz" "$root/out/curl.args" \
    && ok "supervisor: DIRECTOR_NATS_MONITOR_URL moves the monitor endpoint" \
    || bad "monitor URL override" "$(cat "$root/out/curl.args" 2>/dev/null)"
else
  bad "supervisor cast with a monitor override" "$(cat "$root/out/stderr")"
fi

leafz "$LEAF_UP"
if cast supervisor DIRECTOR_NATS_MONITOR_URL=http://192.0.2.1:8222; then
  if [[ -f "$root/out/curl.args" ]] || grep -q "global tier is connected" "$root/out/stderr"; then
    bad "supervisor: a non-loopback monitor URL was queried"
  else
    ok "supervisor: a non-loopback monitor URL is never queried and reads as not connected"
  fi
else
  bad "supervisor cast with a non-loopback monitor" "$(cat "$root/out/stderr")"
fi

# Userinfo and a path suffix must not steer the probe off the loopback host:
# curl connects to the host after the "@", so a prefix match is not a guard.
for url in 'http://127.0.0.1:1@example.invalid:8222' 'http://localhost:1@other.invalid:8222' 'http://127.0.0.1:8222/x'; do
  leafz "$LEAF_UP"
  if cast supervisor "DIRECTOR_NATS_MONITOR_URL=$url"; then
    if [[ -f "$root/out/curl.args" ]] || grep -q "global tier is connected" "$root/out/stderr"; then
      bad "supervisor: the monitor URL $url was queried"
    else
      ok "supervisor: the monitor URL $url is refused by the loopback guard and never queried"
    fi
  else
    bad "supervisor cast with monitor $url" "$(cat "$root/out/stderr")"
  fi
done

# A trailing slash on a loopback override is still the same endpoint.
leafz "$LEAF_UP"
if cast supervisor DIRECTOR_NATS_MONITOR_URL=http://127.0.0.1:9999/; then
  grep -qx "http://127.0.0.1:9999/leafz" "$root/out/curl.args" && grep -q "global tier is connected" "$root/out/stderr" \
    && ok "supervisor: a loopback override with a trailing slash is still queried" \
    || bad "trailing-slash override" "$(cat "$root/out/curl.args" 2>/dev/null)"
else
  bad "supervisor cast with a trailing-slash monitor" "$(cat "$root/out/stderr")"
fi

# A proxy in the environment or in ~/.curlrc must not carry the probe off-box:
# curl is told to skip .curlrc (-q, which must come first) and to use no proxy.
leafz "$LEAF_UP"
if cast supervisor http_proxy=http://127.0.0.1:18224; then
  miss=""
  [[ "$(head -1 "$root/out/curl.args" 2>/dev/null)" == "-q" ]] || miss+=" -q-first"
  grep -qx -- "--noproxy" "$root/out/curl.args" 2>/dev/null   || miss+=" --noproxy"
  [[ -z "$miss" ]] && ok "supervisor: the probe skips .curlrc and every proxy" \
                   || bad "probe proxy isolation" "missing:$miss"
else
  bad "supervisor cast with a proxy set" "$(cat "$root/out/stderr")"
fi

leafz "$LEAF_UP"
if cast builder; then
  if [[ -f "$root/out/curl.args" ]] || grep -q "global tier is connected" "$root/out/stderr"; then
    bad "builder: a worker cast probed the monitor or warned"
  else
    ok "builder: a worker cast on a leafed host never probes and never warns"
  fi
else
  bad "builder cast on a leafed host" "$(cat "$root/out/stderr")"
fi

# --- a supervisor holding a global address sends no reach test at startup ---
note_missing() { # what the startup note lacks, or carries and should not
  local miss=""
  grep -q "call wait_for_message once" "$root/out/claude.args"            || miss+=" wait-once"
  grep -q "An error from it, or" "$root/out/claude.args"                   || miss+=" error"
  grep -q "a global_warning that the global inbox could not be read, is a reach failure" "$root/out/claude.args" || miss+=" global-warning"
  grep -q "by any path you have" "$root/out/claude.args"                 || miss+=" any-path"
  grep -q "Send no reach test" "$root/out/claude.args"                    || miss+=" no-test"
  grep -q "send one reach test" "$root/out/claude.args"                   && miss+=" still-sends-a-test"
  printf '%s' "$miss"
}

leafz ""
if cast supervisor "${GLOBAL_ON[@]}"; then
  miss="$(note_missing)"
  [[ -f "$root/out/curl.args" ]] && miss+=" probed-with-levers"
  [[ -z "$miss" ]] && ok "supervisor with levers: one wait at startup, a bus error is a reach failure, no reach test" \
                   || bad "supervisor startup note" "wrong:$miss"
else
  bad "supervisor cast with levers" "$(cat "$root/out/stderr")"
fi

if cast supervisor "${GLOBAL_ON[@]}" DIRECTOR_PEER_CLUSTER=peerc; then
  miss="$(note_missing)"
  grep -q "global://peerc/supervisor" "$root/out/claude.args" && miss+=" names-the-peer"
  [[ -z "$miss" ]] && ok "supervisor with a peer cluster: the same note, and no send to the peer" \
                   || bad "peer cluster startup note" "wrong:$miss"
else
  bad "supervisor cast with a peer cluster" "$(cat "$root/out/stderr")"
fi

for role in builder director; do
  if cast "$role" "${GLOBAL_ON[@]}"; then
    grep -q -E "reach (test|failure)" "$root/out/claude.args" \
      && bad "$role: carries the supervisor startup note" \
      || ok "$role: no supervisor startup note"
  else
    bad "$role cast with levers" "$(cat "$root/out/stderr")"
  fi
done

# --- daily-sweep: a manifest role that is the worker role ------------
# Without a row it falls through to WROLE=$MARVEL_ROLE, there is no
# role named daily-sweep, and slice.sh exits 1 with "no role daily-sweep". The
# real slice.sh refuses an unknown role; the stub here echoes the role it was
# handed, so the case checks which role id reached it. It carries no scope, and
# as a worker it holds no global address.
if cast daily-sweep "${GLOBAL_ON[@]}"; then
  grep -qx "stub slice for worker" "$root/out/claude.args" \
    && ok "daily-sweep: slices the worker role" \
    || bad "daily-sweep: slices the worker role" "$(grep -o 'stub slice for [^ ]*' "$root/out/claude.args" | head -1)"
  grep -q "recorded by the supervisor" "$root/out/claude.args" \
    && bad "daily-sweep: carries a cast scope it should not" \
    || ok "daily-sweep: no cast scope"
  has_env DIRECTOR_GLOBAL_ROLE claude.env \
    && bad "daily-sweep: leaked a global role" \
    || ok "daily-sweep: the global levers are cleared like any worker"
else
  bad "daily-sweep cast" "$(cat "$root/out/stderr")"
fi

# --- musthaq-pr-watch: a manifest role that is the worker role ------------
# Same class as daily-sweep (director#512): without a row it falls through to
# WROLE=$MARVEL_ROLE, there is no role named musthaq-pr-watch, and slice.sh exits
# 1 with "no role 'musthaq-pr-watch'". The
# real slice.sh refuses an unknown role; the stub here echoes the role it was
# handed, so the case checks which role id reached it. It carries no scope, and
# as a worker it holds no global address.
if cast musthaq-pr-watch "${GLOBAL_ON[@]}"; then
  grep -qx "stub slice for worker" "$root/out/claude.args" \
    && ok "musthaq-pr-watch: slices the worker role" \
    || bad "musthaq-pr-watch: slices the worker role" "$(grep -o 'stub slice for [^ ]*' "$root/out/claude.args" | head -1)"
  grep -q "recorded by the supervisor" "$root/out/claude.args" \
    && bad "musthaq-pr-watch: carries a cast scope it should not" \
    || ok "musthaq-pr-watch: no cast scope"
  has_env DIRECTOR_GLOBAL_ROLE claude.env \
    && bad "musthaq-pr-watch: leaked a global role" \
    || ok "musthaq-pr-watch: the global levers are cleared like any worker"
else
  bad "musthaq-pr-watch cast" "$(cat "$root/out/stderr")"
fi

# --- beadle-board-refresh: a manifest role that is the worker role ------------
# Same class as daily-sweep and musthaq-pr-watch: without a row it falls through
# to WROLE=$MARVEL_ROLE, there is no role named beadle-board-refresh, and
# slice.sh exits 1 with "no role 'beadle-board-refresh'". The stub echoes the
# role it was handed, so the case checks which role id reached it. As a worker
# it holds no global address.
if cast beadle-board-refresh "${GLOBAL_ON[@]}"; then
  grep -qx "stub slice for worker" "$root/out/claude.args" \
    && ok "beadle-board-refresh: slices the worker role" \
    || bad "beadle-board-refresh: slices the worker role" "$(grep -o 'stub slice for [^ ]*' "$root/out/claude.args" | head -1)"
  has_env DIRECTOR_GLOBAL_ROLE claude.env \
    && bad "beadle-board-refresh: leaked a global role" \
    || ok "beadle-board-refresh: the global levers are cleared like any worker"
else
  bad "beadle-board-refresh cast" "$(cat "$root/out/stderr")"
fi

# --- beadle-refresh-b: a scheduled manifest role that is the worker role -------
# Same class as beadle-board-refresh: without a row it falls through to
# WROLE=$MARVEL_ROLE, there is no role named beadle-refresh-b, and slice.sh
# exits 1 with "no role 'beadle-refresh-b'".
if cast beadle-refresh-b "${GLOBAL_ON[@]}"; then
  grep -qx "stub slice for worker" "$root/out/claude.args" \
    && ok "beadle-refresh-b: slices the worker role" \
    || bad "beadle-refresh-b: slices the worker role" "$(grep -o 'stub slice for [^ ]*' "$root/out/claude.args" | head -1)"
  grep -q "recorded by the supervisor" "$root/out/claude.args" \
    && bad "beadle-refresh-b: carries a cast scope it should not" \
    || ok "beadle-refresh-b: no cast scope"
  has_env DIRECTOR_GLOBAL_ROLE claude.env \
    && bad "beadle-refresh-b: leaked a global role" \
    || ok "beadle-refresh-b: the global levers are cleared like any worker"
else
  bad "beadle-refresh-b cast" "$(cat "$root/out/stderr")"
fi

# --- ci-red-sweep: the scheduled daily sweep role ------------------------------
# Same class as beadle-board-refresh: without a row it falls through to
# WROLE=$MARVEL_ROLE, there is no role named ci-red-sweep, and slice.sh exits 1
# with "no role 'ci-red-sweep'". Its scope comes from the manifest's CAST_SCOPE,
# so the row carries none.
if cast ci-red-sweep "${GLOBAL_ON[@]}"; then
  grep -qx "stub slice for worker" "$root/out/claude.args" \
    && ok "ci-red-sweep: slices the worker role" \
    || bad "ci-red-sweep: slices the worker role" "$(grep -o 'stub slice for [^ ]*' "$root/out/claude.args" | head -1)"
  grep -q "recorded by the supervisor" "$root/out/claude.args" \
    && bad "ci-red-sweep: carries a cast scope it should not" \
    || ok "ci-red-sweep: no cast scope"
  has_env DIRECTOR_GLOBAL_ROLE claude.env \
    && bad "ci-red-sweep: leaked a global role" \
    || ok "ci-red-sweep: the global levers are cleared like any worker"
else
  bad "ci-red-sweep cast" "$(cat "$root/out/stderr")"
fi

# --- lost-work-digest: the scheduled weekly digest role ------------------------
# Same class as ci-red-sweep: without a row it falls through to
# WROLE=$MARVEL_ROLE, there is no role named lost-work-digest, and slice.sh exits 1
# with "no role 'lost-work-digest'". Its scope comes from the manifest's CAST_SCOPE,
# so the row carries none.
if cast lost-work-digest "${GLOBAL_ON[@]}"; then
  grep -qx "stub slice for worker" "$root/out/claude.args" \
    && ok "lost-work-digest: slices the worker role" \
    || bad "lost-work-digest: slices the worker role" "$(grep -o 'stub slice for [^ ]*' "$root/out/claude.args" | head -1)"
  grep -q "recorded by the supervisor" "$root/out/claude.args" \
    && bad "lost-work-digest: carries a cast scope it should not" \
    || ok "lost-work-digest: no cast scope"
  has_env DIRECTOR_GLOBAL_ROLE claude.env \
    && bad "lost-work-digest: leaked a global role" \
    || ok "lost-work-digest: the global levers are cleared like any worker"
else
  bad "lost-work-digest cast" "$(cat "$root/out/stderr")"
fi

# --- renovate-lane: the scheduled Renovate role --------------------------------
# Same class as beadle-board-refresh: without a row it falls through to
# WROLE=$MARVEL_ROLE, there is no role named renovate-lane, and slice.sh exits 1.
if cast renovate-lane "${GLOBAL_ON[@]}"; then
  grep -qx "stub slice for worker" "$root/out/claude.args" \
    && ok "renovate-lane: slices the worker role" \
    || bad "renovate-lane: slices the worker role" "$(grep -o 'stub slice for [^ ]*' "$root/out/claude.args" | head -1)"
  grep -q "recorded by the supervisor" "$root/out/claude.args" \
    && bad "renovate-lane: carries a cast scope it should not" \
    || ok "renovate-lane: no cast scope"
  has_env DIRECTOR_GLOBAL_ROLE claude.env \
    && bad "renovate-lane: leaked a global role" \
    || ok "renovate-lane: the global levers are cleared like any worker"
else
  bad "renovate-lane cast" "$(cat "$root/out/stderr")"
fi

# --- vuln-analyst, threat-intel: DevSecOps scheduled readers (I-789) ------------
# Without a row each falls through to WROLE=$MARVEL_ROLE, there is no wardrobe role
# named vuln-analyst or threat-intel, and slice.sh exits 1 with "no role". The stub
# echoes the role it was handed, so the case checks that reader-scheduled reached it.
for dsrole in vuln-analyst threat-intel; do
  if cast "$dsrole"; then
    grep -q "stub slice for reader-scheduled" "$root/out/claude.args" \
      && ok "$dsrole: slices the reader-scheduled role" \
      || bad "$dsrole: slices the reader-scheduled role" "$(grep -o 'stub slice for [^ ]*' "$root/out/claude.args" | head -1)"
    grep -q "recorded by the supervisor" "$root/out/claude.args" \
      && bad "$dsrole: carries a cast scope it should not" \
      || ok "$dsrole: no cast scope"
  else
    bad "$dsrole cast" "$(cat "$root/out/stderr")"
  fi
done

# --- conflicting-pr-check: a scheduled manifest role that is the worker role ---
# Same class as beadle-board-refresh: without a row it falls through to
# WROLE=$MARVEL_ROLE, there is no role named conflicting-pr-check, and slice.sh
# exits 1 with "no role 'conflicting-pr-check'". The stub echoes the role it was
# handed, so the case checks which role id reached it. The levers are checked for
# this role in case 4, whose loop casts it with the tier on.
if cast conflicting-pr-check "${GLOBAL_ON[@]}"; then
  grep -qx "stub slice for worker" "$root/out/claude.args" \
    && ok "conflicting-pr-check: slices the worker role" \
    || bad "conflicting-pr-check: slices the worker role" "$(grep -o 'stub slice for [^ ]*' "$root/out/claude.args" | head -1)"
else
  bad "conflicting-pr-check cast" "$(cat "$root/out/stderr")"
fi

# --- the seat reaches slice.sh, so the spawn line leads with it (ruling 44) ---
if cast builder; then
  args="$(tr '\n' ' ' < "$root/out/slice.args")"
  [[ "$args" == *"--seat verify-builder-0 "* ]] \
    && ok "slice.sh is handed --seat <MARVEL_SESSION>" \
    || bad "slice.sh was not handed the seat" "$args"
else
  bad "builder cast for the seat argument" "$(cat "$root/out/stderr")"
fi

# --- the cast line names the spawn log it tells the seat to echo (ruling 84) ---
# slice.sh writes ${WARDROBE_SPAWN_LOG:-$HOME/.local/state/wardrobe/spawn.log}
# (ruling 59). A seat that has to guess where it is went looking elsewhere.
if cast builder; then
  want="$root/.local/state/wardrobe/spawn.log"
  grep -qF "echo your own line of the spawn log at $want (ruling 84): grep -F 'seat=verify-builder-0 ' on it" "$root/out/claude.args" \
    && ok "spawn log unset: the cast line names the ruled default path" \
    || bad "cast line default spawn log" "$(grep -o 'spawn log[^.]*' "$root/out/claude.args" | head -1)"
else
  bad "builder cast for the spawn log default" "$(cat "$root/out/stderr")"
fi
# ruling 84 means the seat's OWN line: the cast line names the seat to grep for,
# says which line was echoed, and tells a seat with no line to say so rather
# than echo another seat's.
if cast builder; then
  grep -qF "echo the newest match, and say which line you echoed" "$root/out/claude.args" \
    && ok "the cast line asks for the newest match and which line was echoed" \
    || bad "cast line own-line echo" "$(grep -o 'spawn log[^.]*' "$root/out/claude.args" | head -1)"
  grep -qF "no line for seat=verify-builder-0 exists, say so and echo no other seat's line" "$root/out/claude.args" \
    && ok "the cast line tells a seat with no line to say so" \
    || bad "cast line no-line case" "$(grep -o 'spawn log[^.]*' "$root/out/claude.args" | head -1)"
else
  bad "builder cast for the own-line echo" "$(cat "$root/out/stderr")"
fi
if cast builder WARDROBE_SPAWN_LOG="$root/elsewhere/spawn.log"; then
  grep -qF "echo your own line of the spawn log at $root/elsewhere/spawn.log (ruling 84): grep -F 'seat=verify-builder-0 ' on it" "$root/out/claude.args" \
    && ok "WARDROBE_SPAWN_LOG set: the cast line names the override" \
    || bad "cast line overridden spawn log" "$(grep -o 'spawn log[^.]*' "$root/out/claude.args" | head -1)"
  grep -qF "$root/.local/state/wardrobe/spawn.log" "$root/out/claude.args" \
    && bad "the cast line also names the default path although the override is set" \
    || ok "WARDROBE_SPAWN_LOG set: the default path is not named"
else
  bad "builder cast with WARDROBE_SPAWN_LOG" "$(cat "$root/out/stderr")"
fi
if cast builder; then
  grep -q '\.marvel' "$root/out/claude.args" \
    && bad "the cast line references ~/.marvel" \
    || ok "the cast line does not reference ~/.marvel"
fi

# --- slice.sh is handed the very path the cast line names ---------------------
# Resolved once in cast-launch.sh and exported, so the two cannot drift.
if cast builder; then
  [[ "$(cat "$root/out/slice.spawnlog")" == "$root/.local/state/wardrobe/spawn.log" ]] \
    && ok "spawn log unset: slice.sh receives the ruled default the cast line names" \
    || bad "slice.sh spawn log default" "$(cat "$root/out/slice.spawnlog")"
fi
if cast builder WARDROBE_SPAWN_LOG="$root/elsewhere/spawn.log"; then
  [[ "$(cat "$root/out/slice.spawnlog")" == "$root/elsewhere/spawn.log" ]] \
    && ok "WARDROBE_SPAWN_LOG set: slice.sh receives the override the cast line names" \
    || bad "slice.sh spawn log override" "$(cat "$root/out/slice.spawnlog")"
fi

# --- the Bedrock key (the operator's ruling, relayed by director on 2026-10-08) -------------------
# A fake `security` answers from files under $root/keychain, so no case touches
# the real keychain. The canary is a recognisable value that must reach the
# session environment and nowhere else: not argv, not stdout, not stderr, and
# not the spawn line.
mkdir -p "$root/keychain"
cat > "$root/bin/security" <<STUB
#!/usr/bin/env bash
# find-generic-password -s <item> -w
[[ "\${1:-}" == find-generic-password && "\${2:-}" == -s && "\${4:-}" == -w ]] || exit 2
f="$root/keychain/\$3"
[[ -f "\$f" ]] || { echo "security: The specified item could not be found in the keychain." >&2; exit 44; }
cat "\$f"
STUB
chmod +x "$root/bin/security"
# The launcher pins /usr/bin/security and has no override, so a production launch
# cannot be made to choose the binary through its environment or PATH. These
# cases test a COPY of each script with that one path replaced by the fake, in
# a directory only this script writes. The originals are checked separately
# below, by reading them only: the pin is present.
LAUNCH_ORIG="$LAUNCH"
patched="$root/patched"; mkdir -p "$patched"
# An installed launcher is a link (~/.director/bin/cast-launch) to a file in a versioned
# directory, and the wrapper sits beside that file, not beside the link. Follow the link the
# way cast-launch.sh does for its helper (no readlink -f or realpath: macOS before 12.3 and
# bash 3.2 lack them), and look for the wrapper in the directory the launcher really is in.
orig_src="$LAUNCH_ORIG"
while [[ -L "$orig_src" ]]; do
  orig_t="$(readlink "$orig_src")"
  if [[ "$orig_t" == /* ]]; then orig_src="$orig_t"; else orig_src="$(dirname "$orig_src")/$orig_t"; fi
done
orig_dir="$(cd "$(dirname "$orig_src")" && pwd)"
# $LAUNCH is patched whatever it is called, so CAST_LAUNCH=<installed path> is
# tested as installed too. The wrapper is the file beside the launcher itself, when there is one.
sed "s#/usr/bin/security#$root/bin/security#g" "$LAUNCH" > "$patched/cast-launch.sh"
chmod +x "$patched/cast-launch.sh"
if [[ -f "$orig_dir/claude-bedrock-launch" ]]; then
  sed "s#/usr/bin/security#$root/bin/security#g" "$orig_dir/claude-bedrock-launch" > "$patched/claude-bedrock-launch"
  chmod +x "$patched/claude-bedrock-launch"
fi
# Refuse to run a Bedrock case on a copy that still names the real tool: that
# would query the real keychain.
for f in "$patched"/*; do
  if grep -q '/usr/bin/security' "$f" || ! grep -q "$root/bin/security" "$f"; then
    echo "verify: the patched copy $(basename "$f") does not name only the fake security; refusing to run" >&2
    exit 2
  fi
done
LAUNCH="$patched/cast-launch.sh"
CANARY="canary-bedrock-9f3a71c2"
BEDROCK_ON=(CLAUDE_CODE_USE_BEDROCK=1 CLAUDE_BEDROCK_KEY_ITEM=bedrock-key)
printf '%s\n' "$CANARY" > "$root/keychain/bedrock-key"
: > "$root/keychain/empty-key"

# The canary must not appear anywhere a person or a log could read it.
leaks() { # prints the places the canary was found
  local f out=""
  for f in claude.args stdout stderr; do
    grep -qF "$CANARY" "$root/out/$f" 2>/dev/null && out+=" $f"
  done
  echo "$out"
}

if cast builder "${BEDROCK_ON[@]}"; then
  in_env AWS_BEARER_TOKEN_BEDROCK "$CANARY" claude.env \
    && ok "bedrock: the keychain value reaches claude's environment" \
    || bad "bedrock: key not exported to claude"
  [[ -z "$(leaks)" ]] \
    && ok "bedrock: no key value in argv, stdout or stderr" \
    || bad "bedrock: key value leaked" "$(leaks)"
  grep -q 'Bedrock key from keychain item bedrock-key' "$root/out/stderr" \
    && ok "bedrock: the spawn line names the item" \
    || bad "bedrock: spawn line does not name the item" "$(cat "$root/out/stderr")"
else
  bad "bedrock cast with a valid item" "$(cat "$root/out/stderr")"
fi

if cast builder "${BEDROCK_ON[@]}" AWS_BEARER_TOKEN_BEDROCK=from-env-wins; then
  in_env AWS_BEARER_TOKEN_BEDROCK from-env-wins claude.env \
    && ok "bedrock: a token already in the environment wins" \
    || bad "bedrock: environment token was replaced"
  [[ -z "$(leaks)" ]] && ok "bedrock: environment wins without reading the keychain" \
                      || bad "bedrock: keychain read despite an environment token" "$(leaks)"
else
  bad "bedrock cast with an environment token" "$(cat "$root/out/stderr")"
fi

refuses() { # label, expected stderr fragment, then cast args
  local label="$1" frag="$2"; shift 2
  if cast builder "$@"; then
    bad "$label: the launch succeeded"
  elif [[ ! -f "$root/out/claude.env" ]] && grep -qF "$frag" "$root/out/stderr"; then
    [[ -z "$(leaks)" ]] && ok "$label: refused, claude not started" \
                        || bad "$label: refused but leaked" "$(leaks)"
  else
    bad "$label: wrong refusal" "$(cat "$root/out/stderr")"
  fi
}
refuses "bedrock missing item" "not readable" \
  CLAUDE_CODE_USE_BEDROCK=1 CLAUDE_BEDROCK_KEY_ITEM=no-such-item
refuses "bedrock empty item" "is empty" \
  CLAUDE_CODE_USE_BEDROCK=1 CLAUDE_BEDROCK_KEY_ITEM=empty-key
refuses "bedrock bad name (space)" "needs CLAUDE_BEDROCK_KEY_ITEM" \
  CLAUDE_CODE_USE_BEDROCK=1 "CLAUDE_BEDROCK_KEY_ITEM=bad name"
refuses "bedrock bad name (leading dash)" "needs CLAUDE_BEDROCK_KEY_ITEM" \
  CLAUDE_CODE_USE_BEDROCK=1 CLAUDE_BEDROCK_KEY_ITEM=-s
refuses "bedrock item unset" "needs CLAUDE_BEDROCK_KEY_ITEM" \
  CLAUDE_CODE_USE_BEDROCK=1

# xtrace must never print the key: run the launcher under bash -x and under an
# exported SHELLOPTS=xtrace and look for the canary in stdout and stderr.
cast_x() { rm -f "$root/out/claude.env" "$root/out/claude.args"
    env -i PATH="$root/bin:/usr/bin:/bin" HOME="$root" TMPDIR="$root" MARVEL_ROLE=builder MARVEL_SESSION=verify-builder-0 \
      WARDROBE_ROOT="$root/wardrobe/contents" DIRECTOR_SHIM_BIN="$root/bin/director-mcp" TWIN_CWD="$root" \
      DIRECTOR_TEAM=fleet DIRECTOR_WORKSPACE=verifyws "${BEDROCK_ON[@]}" "$@" \
      >"$root/out/stdout" 2>"$root/out/stderr"; }
for mode in "bash -x" "SHELLOPTS=xtrace"; do
  for target in "$LAUNCH" "$(dirname "$LAUNCH")/claude-bedrock-launch"; do
    [[ -x "$target" ]] || continue
    if [[ "$mode" == "bash -x" ]]; then cast_x bash -x "$target" || true
    else cast_x SHELLOPTS=xtrace "$target" || true; fi
    if [[ -f "$root/out/claude.env" ]] && in_env AWS_BEARER_TOKEN_BEDROCK "$CANARY" claude.env \
       && [[ -z "$(leaks)" ]]; then
      ok "xtrace ($mode, $(basename "$target")): the key reaches claude and no trace carries it"
    else
      bad "xtrace ($mode, $(basename "$target"))" "reached=$([[ -f $root/out/claude.env ]] && echo y || echo n) leaks:$(leaks)"
    fi
  done
done

# The clean-room mode keeps this key block (the operator's ruling for clean-room
# sign-in: a fresh config directory signs in through the host's own Bedrock key,
# with no login and no copied credential). With Bedrock on the lookup runs and the
# key reaches claude; with it off, no lookup runs and no key is set.
if cr_cast bd1 "${BEDROCK_ON[@]}"; then
  in_env AWS_BEARER_TOKEN_BEDROCK "$CANARY" claude.env \
    && ok "clean-room bedrock: the keychain value reaches claude's environment" \
    || bad "clean-room bedrock: key not exported to claude" "$(grep -c '^AWS_BEARER' "$root/out/claude.env")"
  [[ -z "$(leaks)" ]] \
    && ok "clean-room bedrock: no key value in argv, stdout or stderr" \
    || bad "clean-room bedrock: key value leaked" "$(leaks)"
  in_env CLAUDE_CONFIG_DIR "$crp/cr/bd1" claude.env \
    && ok "clean-room bedrock: the seat still runs in its own config directory" \
    || bad "clean-room bedrock: config directory"
else
  bad "clean-room bedrock cast" "$(cat "$root/out/stderr")"
fi
if cr_cast bd2; then
  has_env AWS_BEARER_TOKEN_BEDROCK claude.env \
    && bad "clean-room bedrock off: a key reached the session" \
    || ok "clean-room bedrock off: no key is read or exported"
else
  bad "clean-room cast with Bedrock off" "$(cat "$root/out/stderr")"
fi

# Off unless CLAUDE_CODE_USE_BEDROCK is exactly 1: no lookup, no variable.
if cast builder CLAUDE_BEDROCK_KEY_ITEM=bedrock-key; then
  has_env AWS_BEARER_TOKEN_BEDROCK claude.env \
    && bad "bedrock off: a key reached the session" \
    || ok "bedrock off: no key is read or exported"
fi

# claude-bedrock-launch carries cast-launch's key block word for word.
wrapper="$(dirname "$LAUNCH")/claude-bedrock-launch"
wrapper_orig="$orig_dir/claude-bedrock-launch"
if [[ -x "$wrapper" ]]; then
  blk() { sed -n '/^bedrock_note=""$/,/^unset bedrock_xtrace$/p' "$1"; }
  [[ -n "$(blk "$LAUNCH_ORIG")" && "$(blk "$LAUNCH_ORIG")" == "$(blk "$wrapper_orig")" ]] \
    && ok "claude-bedrock-launch: the key block matches cast-launch's" \
    || bad "claude-bedrock-launch: the key block differs from cast-launch's"
  wrap() { # extra KEY=VALUE pairs, then args after --
    rm -f "$root/out/claude.env" "$root/out/claude.args"
    env -i PATH="$root/bin:/usr/bin:/bin" HOME="$root" TMPDIR="$root" "$@" \
      "$wrapper" --flag "a b" >"$root/out/stdout" 2>"$root/out/stderr"
  }
  if wrap "${BEDROCK_ON[@]}"; then
    in_env AWS_BEARER_TOKEN_BEDROCK "$CANARY" claude.env \
      && [[ "$(cat "$root/out/claude.args")" == $'--flag\na b' && -z "$(leaks)" ]] \
      && ok "claude-bedrock-launch: exports the key, passes args through, leaks nothing" \
      || bad "claude-bedrock-launch: key or args wrong" "$(leaks)"
  else
    bad "claude-bedrock-launch with a valid item" "$(cat "$root/out/stderr")"
  fi
  if wrap CLAUDE_CODE_USE_BEDROCK=1 CLAUDE_BEDROCK_KEY_ITEM=empty-key; then
    bad "claude-bedrock-launch: an empty item launched"
  else
    [[ ! -f "$root/out/claude.env" ]] && ok "claude-bedrock-launch: an empty item refuses" \
                                      || bad "claude-bedrock-launch: claude ran on an empty item"
  fi
  if wrap CLAUDE_CODE_USE_BEDROCK=1 CLAUDE_BEDROCK_KEY_ITEM=bedrock-key AWS_BEARER_TOKEN_BEDROCK=from-env-wins; then
    in_env AWS_BEARER_TOKEN_BEDROCK from-env-wins claude.env \
      && ok "claude-bedrock-launch: an environment token wins" \
      || bad "claude-bedrock-launch: environment token replaced"
  fi
  if wrap CLAUDE_CODE_USE_BEDROCK=1 CLAUDE_BEDROCK_KEY_ITEM=bedrock-key; then
    grep -q '^claude-bedrock-launch: Bedrock key from keychain item bedrock-key$' "$root/out/stderr" \
      && [[ -z "$(leaks)" ]] \
      && ok "claude-bedrock-launch: prints the item name before exec, never the value" \
      || bad "claude-bedrock-launch: item name line" "$(cat "$root/out/stderr")"
  fi
  if wrap CLAUDE_CODE_USE_BEDROCK=1 CLAUDE_BEDROCK_KEY_ITEM=empty-key; then :; elif grep -q '^claude-bedrock-launch: keychain item' "$root/out/stderr"; then
    ok "claude-bedrock-launch: a refusal names the wrapper, not cast-launch"
  else
    bad "claude-bedrock-launch: refusal prefix" "$(cat "$root/out/stderr")"
  fi
else
  bad "claude-bedrock-launch is missing or not executable beside the launcher"
fi

# The pin itself, on the ORIGINAL scripts, by reading them only: each names
# /usr/bin/security by absolute path. No case runs an original with Bedrock on,
# because that would query the real keychain.
for f in "$LAUNCH_ORIG" "$wrapper_orig"; do
  [[ -f "$f" ]] || continue
  grep -q '"\$(/usr/bin/security find-generic-password' "$f" \
    && ! grep -qE '(^|[^/])security find-generic-password' "$f" \
    && ok "pin: $(basename "$f") calls /usr/bin/security by absolute path" \
    || bad "pin: $(basename "$f") does not pin /usr/bin/security"
done

# --- the memory-off declaration (wardrobe slice.sh --env-out) ----------------
# The launcher asks slice.sh for the declaration's one env line, checks slice.sh's
# exit status before it reads anything, exports that exact line and nothing else,
# and refuses any other content. Empty means no export.
AM=CLAUDE_CODE_DISABLE_AUTO_MEMORY
envout_reset() { rm -f "$root/out/envout.content" "$root/out/slice.refuse" "$root/out/slice.unreadable"; }
envout_reset
if cast builder; then
  grep -qx -- --env-out "$root/out/slice.args" \
    && ok "env-out: slice.sh is handed --env-out" \
    || bad "env-out: slice.sh is not handed --env-out" "$(tr '\n' ' ' < "$root/out/slice.args")"
  has_env "$AM" claude.env \
    && bad "env-out: an empty file exports nothing" "$(grep "^$AM" "$root/out/claude.env")" \
    || ok "env-out: an empty file exports nothing"
else
  bad "env-out: empty cast" "$(cat "$root/out/stderr")"
fi
printf '%s=1\n' "$AM" > "$root/out/envout.content"
if cast builder; then
  in_env "$AM" 1 claude.env \
    && ok "env-out: the exact line is exported to claude" \
    || bad "env-out: the exact line did not reach claude" "$(grep "^$AM" "$root/out/claude.env" || echo absent)"
else
  bad "env-out: exact-line cast" "$(cat "$root/out/stderr")"
fi
for case_ in "extra line:$AM=1\nFOO=bar\n" "other line only:FOO=bar\n" "wrong value:$AM=0\n" "blank line after:$AM=1\n\n" "no newline but padded:$AM=1 \n"; do
  label="${case_%%:*}"; body="${case_#*:}"
  printf "$body" > "$root/out/envout.content"
  if cast builder; then
    bad "env-out refusal ($label)" "the cast went through"
  elif [[ ! -f "$root/out/claude.args" ]] && ! grep -q FOO "$root/out/claude.env" 2>/dev/null; then
    ok "env-out refusal ($label): nonzero exit, claude not started"
  else
    bad "env-out refusal ($label)" "claude ran"
  fi
done
envout_reset
# An unreadable file is a refusal, never an empty read: a cat that fails must not
# let the harness start with auto memory on.
printf '%s=1\n' "$AM" > "$root/out/envout.content"; : > "$root/out/slice.unreadable"
if cast builder; then
  bad "env-out: an unreadable file launched the harness" "fails open"
elif [[ ! -f "$root/out/claude.args" ]] && grep -q "cannot read the --env-out file" "$root/out/stderr"; then
  ok "env-out: an unreadable file refuses the launch, naming the read"
else
  bad "env-out: unreadable file" "$(cat "$root/out/stderr")"
fi
envout_reset
# Ordering: a refused slice.sh leaves stale bytes. Planted invalid, a launcher that
# read first would refuse on the content; the refusal must be about slice.sh.
printf 'FOO=bar\n' > "$root/out/envout.content"; : > "$root/out/slice.refuse"
if cast builder; then
  bad "env-out ordering: a refused slice.sh launched"
elif grep -q "slice.sh refused the cast" "$root/out/stderr" && ! grep -q "something other than" "$root/out/stderr"; then
  ok "env-out ordering: a refused slice.sh is refused as such, its stale file never judged"
else
  bad "env-out ordering: the stale file was read before the status" "$(cat "$root/out/stderr")"
fi
envout_reset
printf '%s=1\n' "$AM" > "$root/out/envout.content"; : > "$root/out/slice.refuse"
if cast builder; then
  bad "env-out: a refused slice.sh still launched" "the stale valid file was read"
elif [[ ! -f "$root/out/claude.args" ]]; then
  ok "env-out: slice.sh exit status is checked before the file is read (stale valid file ignored, no launch)"
else
  bad "env-out: refused slice.sh, claude ran"
fi
envout_reset

# --- RELAY_LOG: a cast seat gets its own relay log (director#634) --------------
# Without RELAY_LOG the shim's inbox_summary warns that replies cannot be joined to
# asks. The launcher exports a per-seat file under the seat's own state directory,
# and keeps a RELAY_LOG the caller already set. Scratch HOME and DIRECTOR_STATE only.
mode_of() { stat -c '%a' "$1" 2>/dev/null || stat -f '%Lp' "$1"; }  # GNU first: BSD stat has no -c, GNU stat -f means filesystem status
rl_state="$root/relay-state"; rm -rf "$rl_state"
if cast builder DIRECTOR_STATE="$rl_state"; then
  want="$rl_state/verify-builder-0/relay-log.md"
  in_env RELAY_LOG "$want" claude.env \
    && ok "relay log: a cast with no RELAY_LOG gets the per-seat path under DIRECTOR_STATE" \
    || bad "relay log: per-seat path" "want RELAY_LOG=$want, got: $(grep '^RELAY_LOG=' "$root/out/claude.env" || echo unset)"
  [[ -f "$want" && "$(mode_of "$rl_state/verify-builder-0")" == 700 ]] \
    && ok "relay log: the seat dir is created at 0700 and the log file exists, so the lane has a file to read" \
    || bad "relay log: seat dir or file" "dir mode: $(mode_of "$rl_state/verify-builder-0" 2>&1), file: $([[ -f "$want" ]] && echo present || echo absent)"
else
  bad "relay log cast" "$(cat "$root/out/stderr")"
fi
rm -rf "$rl_state"
if cast builder DIRECTOR_STATE="$rl_state" RELAY_LOG="$root/explicit-relay.md"; then
  in_env RELAY_LOG "$root/explicit-relay.md" claude.env && [[ ! -e "$rl_state/verify-builder-0" ]] \
    && ok "relay log: an explicit RELAY_LOG is kept as given and no seat dir is made" \
    || bad "relay log: explicit value" "got: $(grep '^RELAY_LOG=' "$root/out/claude.env" || echo unset); seat dir: $([[ -e "$rl_state/verify-builder-0" ]] && echo made || echo absent)"
else
  bad "relay log explicit cast" "$(cat "$root/out/stderr")"
fi
rm -rf "$rl_state"
if cast builder; then
  in_env RELAY_LOG "$root/.director/state/verify-builder-0/relay-log.md" claude.env \
    && ok "relay log: with no DIRECTOR_STATE the default is under the director home, in the scratch HOME here" \
    || bad "relay log: default state dir" "got: $(grep '^RELAY_LOG=' "$root/out/claude.env" || echo unset)"
else
  bad "relay log default cast" "$(cat "$root/out/stderr")"
fi
rm -rf "$root/.director"
# On a HOME with no director home yet, the launcher makes the parents too, and none of them
# is left at the umask mode: the first cast leaves the director home, its state dir and the
# seat dir at 0700 (director#635 review).
rm -rf "$root/.director"
if cast builder; then
  pm=""
  for d in "$root/.director" "$root/.director/state" "$root/.director/state/verify-builder-0"; do
    pm+=" $(basename "$d")=$(mode_of "$d" 2>/dev/null || echo absent)"
  done
  [[ "$pm" == " .director=700 state=700 verify-builder-0=700" ]] \
    && ok "relay log: on a fresh HOME the director home, state dir and seat dir are all 0700" \
    || bad "relay log: fresh-HOME parent modes" "modes:$pm"
else
  bad "relay log fresh-HOME cast" "$(cat "$root/out/stderr")"
fi
rm -rf "$root/.director"
# When the log cannot be made, the launcher warns and still casts, without RELAY_LOG.
rm -rf "$rl_state"; mkdir -p "$rl_state"; : > "$rl_state/not-a-dir"
if cast builder DIRECTOR_STATE="$rl_state/not-a-dir"; then
  grep -q 'could not make the relay log' "$root/out/stderr" && ! has_env RELAY_LOG claude.env \
    && ok "relay log: when it cannot be made the launcher warns and casts without RELAY_LOG" \
    || bad "relay log: warn-and-cast" "stderr: $(cat "$root/out/stderr"); RELAY_LOG: $(grep '^RELAY_LOG=' "$root/out/claude.env" || echo unset)"
else
  bad "relay log: a cast with an unmakeable log must still succeed" "$(cat "$root/out/stderr")"
fi
rm -rf "$rl_state"
# A new log file is 0600; an existing seat dir, its mode and an existing log are left as they are.
rm -rf "$rl_state"
if cast builder DIRECTOR_STATE="$rl_state"; then
  [[ "$(mode_of "$rl_state/verify-builder-0/relay-log.md" 2>/dev/null)" == 600 ]] \
    && ok "relay log: a log file the launcher creates is 0600" \
    || bad "relay log: new file mode" "mode: $(mode_of "$rl_state/verify-builder-0/relay-log.md" 2>&1)"
else
  bad "relay log new-file cast" "$(cat "$root/out/stderr")"
fi
rm -rf "$rl_state"; mkdir -p "$rl_state/verify-builder-0"; chmod 755 "$rl_state/verify-builder-0"
printf 'kept\n' > "$rl_state/verify-builder-0/relay-log.md"; chmod 644 "$rl_state/verify-builder-0/relay-log.md"
if cast builder DIRECTOR_STATE="$rl_state"; then
  [[ "$(cat "$rl_state/verify-builder-0/relay-log.md")" == kept \
     && "$(mode_of "$rl_state/verify-builder-0")" == 755 \
     && "$(mode_of "$rl_state/verify-builder-0/relay-log.md")" == 644 ]] \
    && in_env RELAY_LOG "$rl_state/verify-builder-0/relay-log.md" claude.env \
    && ok "relay log: an existing seat dir and log are kept as they are (content, 0755, 0644) and RELAY_LOG names it" \
    || bad "relay log: existing dir and file" "RELAY_LOG: $(grep '^RELAY_LOG=' "$root/out/claude.env" || echo unset)"
else
  bad "relay log existing-file cast" "$(cat "$root/out/stderr")"
fi
rm -rf "$rl_state"

# --- MARVEL_PREDECESSOR -> DIRECTOR_PREDECESSOR (B2-R1; director#220 U1) -------
# marvel sets MARVEL_PREDECESSOR to "<workspace>/<id>" for a seat a shift, a wake or
# a crash repair started. The shim reads an optional DIRECTOR_PREDECESSOR, the id
# alone (sim/design/asks-die-unread.md, D1). The launcher maps the one to the other
# and puts it in the shim's mcp_json env block. Unset or empty means today's behavior.
# A malformed value is skipped with a warning (below).
if cast builder MARVEL_PREDECESSOR="verifyws/verify-builder-7"; then
  in_mcp DIRECTOR_PREDECESSOR verify-builder-7 \
    && ok "predecessor: MARVEL_PREDECESSOR=<workspace>/<id> reaches the shim's mcp_json as DIRECTOR_PREDECESSOR=<id>" \
    || bad "predecessor: mapping" "want \"DIRECTOR_PREDECESSOR\":\"verify-builder-7\" in the mcp-config, got: $(grep -o '"DIRECTOR_PREDECESSOR":"[^"]*"' "$root/out/claude.args" || echo absent)"
  in_env MARVEL_PREDECESSOR "verifyws/verify-builder-7" claude.env \
    && ok "predecessor: the seat's own environment still carries MARVEL_PREDECESSOR as marvel set it" \
    || bad "predecessor: MARVEL_PREDECESSOR kept" "got: $(grep '^MARVEL_PREDECESSOR=' "$root/out/claude.env" || echo unset)"
else
  bad "predecessor cast" "$(cat "$root/out/stderr")"
fi
for pcase in unset empty; do
  pargs=(); [[ "$pcase" == empty ]] && pargs=(MARVEL_PREDECESSOR=)
  if cast builder ${pargs[@]+"${pargs[@]}"}; then
    has_mcp DIRECTOR_PREDECESSOR \
      && bad "predecessor: $pcase" "DIRECTOR_PREDECESSOR is in the mcp-config: $(grep -o '"DIRECTOR_PREDECESSOR":"[^"]*"' "$root/out/claude.args")" \
      || ok "predecessor: with MARVEL_PREDECESSOR $pcase the mcp-config carries no DIRECTOR_PREDECESSOR (today's behavior)"
  else
    bad "predecessor $pcase cast" "$(cat "$root/out/stderr")"
  fi
done
# A value that is not "<workspace>/<id>" is skipped with a warning, never refused: lineage
# is optional, so a bad link must not stop a seat from launching. The warning names the
# variable and the reason and never the value (director ruling on #220 U1).
for badpred in "leakmark7" "verifyws/Leak Mark7" "verifyws/" "/leakmark7" "verifyws/leakmark7/extra" 'verifyws/leak"mark7'; do
  if cast builder MARVEL_PREDECESSOR="$badpred"; then
    if has_mcp DIRECTOR_PREDECESSOR; then
      bad "predecessor: malformed '$badpred'" "DIRECTOR_PREDECESSOR is in the mcp-config: $(grep -o '"DIRECTOR_PREDECESSOR":"[^"]*"' "$root/out/claude.args")"
    elif ! grep -q 'MARVEL_PREDECESSOR' "$root/out/stderr"; then
      bad "predecessor: malformed '$badpred'" "no warning naming MARVEL_PREDECESSOR; stderr: $(cat "$root/out/stderr")"
    elif grep -q 'leak' "$root/out/stderr"; then
      bad "predecessor: malformed '$badpred'" "the warning carries the value: $(cat "$root/out/stderr")"
    else
      ok "predecessor: malformed '$badpred' launches with no DIRECTOR_PREDECESSOR and a warning that names the variable, not the value"
    fi
  else
    bad "predecessor: malformed '$badpred' must still launch" "$(cat "$root/out/stderr")"
  fi
done

# CAST_LAUNCH mode with a launcher whose name is not cast-launch.sh (an installed
# copy): the Bedrock cases must run on a patched copy there too and never reach
# the real keychain tool. Run this script again against a renamed copy; its own
# refusal guard (above) aborts if a copy still names /usr/bin/security.
if [[ -z "${VERIFY_NESTED:-}" ]]; then
  nested="$root/nested"; mkdir -p "$nested"
  cp "$LAUNCH_ORIG" "$nested/cast-launch"; chmod +x "$nested/cast-launch"
  [[ -f "$wrapper_orig" ]] && cp "$wrapper_orig" "$nested/claude-bedrock-launch"
  [[ -f "$here/dismiss-devch" ]] && cp "$here/dismiss-devch" "$nested/dismiss-devch"
  if VERIFY_ALLOW_SKIP=1 VERIFY_NESTED=1 CAST_LAUNCH="$nested/cast-launch" "${BASH_SOURCE[0]}" >"$root/out/nested.log" 2>&1; then
    ok "CAST_LAUNCH with a renamed launcher: all cases pass on the patched copy, none on the original"
  else
    bad "CAST_LAUNCH with a renamed launcher" "$(tail -3 "$root/out/nested.log" | sed 's/^/  /')"
  fi
  # An installed launcher is a link (~/.director/bin/cast-launch) to a file in a versioned
  # directory, and the wrapper sits in that directory, not beside the link. Run this script
  # again through such a link: it must find the wrapper where the link points.
  instreal="$root/instreal"; instbin="$root/instbin"; mkdir -p "$instreal" "$instbin"
  cp "$LAUNCH_ORIG" "$instreal/cast-launch.sh"; chmod +x "$instreal/cast-launch.sh"
  [[ -f "$wrapper_orig" ]] && cp "$wrapper_orig" "$instreal/claude-bedrock-launch"
  [[ -f "$here/dismiss-devch" ]] && cp "$here/dismiss-devch" "$instreal/dismiss-devch"
  ln -s "$instreal/cast-launch.sh" "$instbin/cast-launch"
  if VERIFY_ALLOW_SKIP=1 VERIFY_NESTED=1 CAST_LAUNCH="$instbin/cast-launch" "${BASH_SOURCE[0]}" >"$root/out/nested-link.log" 2>&1; then
    ok "CAST_LAUNCH through an installed link: the wrapper is found where the link points, and all cases pass"
  else
    bad "CAST_LAUNCH through an installed link" "$({ grep -m1 '^FAIL' "$root/out/nested-link.log"; tail -1 "$root/out/nested-link.log"; } | sed 's/^/  /')"
  fi
fi

# --- the identity: CAST_IDENTITY names it; the role's own default stays when it is unset (I-1022, aae-orc-wyl5j) ---
# slice.sh is handed: 1 the wardrobe root, 2 the role, then the identity when there is one, then --seat. The composes_with
# check is slice.sh's own refusal, and a refused slice ends the cast before the harness starts.
envout_reset
slice_line() { sed -n "$1p" "$root/out/slice.args"; }
id_handed() { local a; a="$(slice_line 3)"; if [[ "$a" == --* || -z "$a" ]]; then echo none; else echo "$a"; fi; }
# the defaults stay (guards: they pass before the change)
if cast director; then [[ "$(id_handed)" == assistive-agent ]] && ok "no CAST_IDENTITY: a director cast keeps assistive-agent" || bad "no CAST_IDENTITY: a director cast keeps assistive-agent" "got $(id_handed)"; else bad "no CAST_IDENTITY: director cast" "$(cat "$root/out/stderr")"; fi
if cast envoy; then [[ "$(id_handed)" == front-office ]] && ok "no CAST_IDENTITY: an envoy cast keeps front-office" || bad "no CAST_IDENTITY: an envoy cast keeps front-office" "got $(id_handed)"; else bad "no CAST_IDENTITY: envoy cast" "$(cat "$root/out/stderr")"; fi
if cast builder; then [[ "$(id_handed)" == none ]] && ok "no CAST_IDENTITY: a builder cast is handed no identity" || bad "no CAST_IDENTITY: a builder cast is handed no identity" "got $(id_handed)"; else bad "no CAST_IDENTITY: builder cast" "$(cat "$root/out/stderr")"; fi
if cast director CAST_IDENTITY=; then [[ "$(id_handed)" == assistive-agent ]] && ok "an empty CAST_IDENTITY is the same as unset: the director default stays" || bad "an empty CAST_IDENTITY is the same as unset" "got $(id_handed)"; else bad "empty CAST_IDENTITY cast" "$(cat "$root/out/stderr")"; fi
# CAST_IDENTITY gives a role with no default one, and replaces a default
if cast builder CAST_IDENTITY=front-office; then
  [[ "$(id_handed)" == front-office ]] && ok "CAST_IDENTITY=front-office on a builder cast is handed to slice.sh after the role" || bad "CAST_IDENTITY on a builder cast is handed to slice.sh after the role" "got $(id_handed): $(tr '\n' ' ' < "$root/out/slice.args")"
  grep -qF "role/builder identity=front-office" "$root/out/stderr" && ok "the cast line names the identity from CAST_IDENTITY" || bad "the cast line names the identity from CAST_IDENTITY" "$(grep -F 'cast-launch:' "$root/out/stderr" | head -1)"
else
  bad "builder cast with CAST_IDENTITY" "$(cat "$root/out/stderr")"
fi
if cast director CAST_IDENTITY=front-office; then [[ "$(id_handed)" == front-office ]] && ok "CAST_IDENTITY replaces the role's default" || bad "CAST_IDENTITY replaces the role's default" "got $(id_handed)"; else bad "director cast with CAST_IDENTITY" "$(cat "$root/out/stderr")"; fi
# slice.sh's refusal (composes_with does not name the role) ends the cast; the harness never starts
: > "$root/out/slice.refuse"
if cast builder CAST_IDENTITY=front-office; then bad "a slice refusal with CAST_IDENTITY: the launch succeeded"; elif [[ ! -f "$root/out/claude.env" ]] && grep -qF "slice.sh refused the cast; not starting the harness" "$root/out/stderr"; then ok "a slice.sh refusal with CAST_IDENTITY ends the cast, claude not started"; else bad "a slice.sh refusal with CAST_IDENTITY" "$(cat "$root/out/stderr")"; fi
envout_reset
# a value that is not an identity id is refused before slice.sh sees it (it would otherwise be read as a flag or split)
for v in "--allow-dirty" "Bad_ID" "a b" "../x" "front-office;"; do
  : > "$root/out/slice.args"
  if cast builder "CAST_IDENTITY=$v"; then
    bad "CAST_IDENTITY='$v' is refused: the launch succeeded"
  elif [[ ! -s "$root/out/slice.args" && ! -f "$root/out/claude.env" ]] && grep -qF "CAST_IDENTITY" "$root/out/stderr"; then
    ok "CAST_IDENTITY='$v' is refused before slice.sh, naming CAST_IDENTITY, claude not started"
  else
    bad "CAST_IDENTITY='$v' is refused before slice.sh" "slice.args: $(tr '\n' ' ' < "$root/out/slice.args"); $(head -2 "$root/out/stderr" | tr '\n' ' ')"
  fi
done

# --- I-1074: a refusal leaves one line in a per-seat file, not only on stderr ---
# stderr dies with the pane, so a refused spawn left nothing to read afterwards. The file is
# <state>/cast-<seat>.log beside the spawn log: append-only, one line per refusal, the seat, the
# time (UTC) and the refusal.
castlog_of() { printf '%s/.local/state/wardrobe/cast-verify-%s-0.log' "$root" "$1"; }
# Earlier cases in this script refuse these seats too, so each case starts from an empty file.
castlog_reset() { mkdir -p "$(dirname "$(castlog_of "$1")")"; : > "$(castlog_of "$1")"; }
castlog_ok() { # role, text the line must hold
  local f lines
  f="$(castlog_of "$1")"
  [[ -f "$f" ]] || { echo "no file $f"; return 1; }
  lines="$(wc -l < "$f" | tr -d ' ')"
  [[ "$lines" == 1 ]] || { echo "$lines lines: $(tr '\n' '|' < "$f")"; return 1; }
  grep -qE "^seat=verify-$1-0 [0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z cast-launch refused: " "$f" \
    || { echo "line shape: $(cat "$f")"; return 1; }
  grep -qF -- "$2" "$f" || { echo "line lacks '$2': $(cat "$f")"; return 1; }
}
# a slice.sh refusal (the writable-install case that crashed a seat), with slice.sh's own words
envout_reset; : > "$root/out/slice.refuse"; castlog_reset maintainer
if cast maintainer; then bad "a slice.sh refusal: the launch succeeded"
elif why="$(castlog_ok maintainer 'refusing: stub')"; then ok "a slice.sh refusal leaves one line naming the seat, the time and slice.sh's own refusal"
else bad "a slice.sh refusal leaves one line in the per-seat file" "$why"; fi
envout_reset
# a refusal made by this script before slice.sh runs
castlog_reset scoped-builder
if cast scoped-builder; then bad "an unscoped scoped-builder: the launch succeeded"
elif why="$(castlog_ok scoped-builder CAST_SCOPE)"; then ok "a CAST_SCOPE refusal leaves one line naming CAST_SCOPE"
else bad "a CAST_SCOPE refusal leaves one line in the per-seat file" "$why"; fi
castlog_reset sideshow-builder
if cast sideshow-builder DIRECTOR_AGENT_ID=Bad_Id; then bad "a bad bus id: the launch succeeded"
elif why="$(castlog_ok sideshow-builder 'refusing id')"; then ok "a bus id refusal leaves one line naming the id"
else bad "a bus id refusal leaves one line in the per-seat file" "$why"; fi
# control: a cast that starts leaves no refusal file
if cast envoy; then
  [[ ! -e "$(castlog_of envoy)" ]] && ok "a cast that starts leaves no refusal file" || bad "a cast that starts left a refusal file" "$(cat "$(castlog_of envoy)")"
else bad "control cast of envoy" "$(cat "$root/out/stderr")"; fi
# append-only: a second refusal adds a line and keeps the first
: > "$root/out/slice.refuse"; castlog_reset marvel-builder
cast marvel-builder >/dev/null 2>&1 || true
first="$(cat "$(castlog_of marvel-builder)" 2>/dev/null || true)"
cast marvel-builder >/dev/null 2>&1 || true
second="$(cat "$(castlog_of marvel-builder)" 2>/dev/null || true)"
if [[ -n "$first" && "$(printf '%s\n' "$second" | wc -l | tr -d ' ')" == 2 && "$(printf '%s\n' "$second" | head -1)" == "$first" ]]; then
  ok "a second refusal appends a line and keeps the first"
else bad "a second refusal appends a line and keeps the first" "first: $first | now: $second"; fi
envout_reset
# the log never changes the refusal: with the state directory blocked by a file, the cast still
# refuses, and stderr still says so
: > "$root/blocker"; : > "$root/out/slice.refuse"
rc=0; cast builder WARDROBE_SPAWN_LOG="$root/blocker/x/spawn.log" || rc=$?
if (( rc == 0 )); then bad "a refusal with an unwritable log directory: the launch succeeded"
elif (( rc != 1 )); then bad "an unwritable log directory changed the exit of a refusal" "exit $rc, want 1, the exit every other refusal gives"
elif grep -qF "slice.sh refused the cast" "$root/out/stderr"; then ok "an unwritable log directory does not change the refusal or its exit 1"
else bad "an unwritable log directory changed the refusal" "$(cat "$root/out/stderr")"; fi
envout_reset

# a broker URL with userinfo never reaches the file or stderr: the bus pre-flight refusal names
# the URL, and a password in it would be written to disk (review of #828)
# a log directory no earlier case used, so the file is created by this refusal and its mode is the script's own
echo fail > "$root/out/preflight.fail"
rc=0; cast envoy WARDROBE_SPAWN_LOG="$root/modedir/spawn.log" NATS_URL="nats://probe-user:probe-secret@127.0.0.1:1" || rc=$?
cl="$root/modedir/cast-verify-envoy-0.log"
if (( rc == 0 )); then bad "a failing bus pre-flight: the launch succeeded"
elif [[ ! -s "$cl" ]]; then bad "a bus pre-flight refusal leaves one line in the per-seat file" "no line in $cl"
elif grep -qF probe-secret "$cl"; then bad "the per-seat file holds the password of NATS_URL" "$(cat "$cl")"
elif grep -qF probe-secret "$root/out/stderr"; then bad "stderr holds the password of NATS_URL" "$(cat "$root/out/stderr")"
elif ! grep -qF " on 127.0.0.1:1; not starting" "$cl"; then bad "the bus pre-flight refusal names host:port, not the URL" "$(cat "$cl")"
else ok "a bus pre-flight refusal names host:port, and the password of NATS_URL is in neither the file nor stderr"; fi
# a GNU-like stat first on PATH (there, `stat -f` means filesystem status and exits 0): the mode is read
# the way mode_of() reads it, GNU first, so the value is the file's own on either stat
gnu_real="$(command -v stat)"; mkdir -p "$root/gnu-bin"
cat > "$root/gnu-bin/stat" <<STUB
#!/usr/bin/env bash
case "\${1:-}" in
  -f) echo "  File: \"\${3:-}\""; echo "    ID: 0 Namelen: 255 Type: stub"; exit 0 ;;
  -c) "$gnu_real" -c "\$2" "\$3" 2>/dev/null || exec "$gnu_real" -f "\${2//%a/%Lp}" "\$3" ;;
esac
STUB
chmod +x "$root/gnu-bin/stat"
mode="$(PATH="$root/gnu-bin:$PATH"; mode_of "$cl" 2>/dev/null || echo unknown)"
[[ "$mode" == 600 ]] && ok "a new refusal file is mode 0600" || bad "a new refusal file is mode 0600" "mode $mode"
mkdir -p "$root/out"; : > "$root/out/preflight.fail"; envout_reset
# the strip is in refuse(), not in the caller: another refusal that names a URL with userinfo is cleaned too
castlog_reset envoy
rc=0; cast envoy WARDROBE_ROOT="https://probe-user:probe-secret@example.invalid/wardrobe" || rc=$?
cl="$(castlog_of envoy)"
if (( rc == 0 )); then bad "a wardrobe root that is not a directory: the launch succeeded"
elif [[ ! -s "$cl" ]]; then bad "a refusal that names a URL leaves one line in the per-seat file" "no line in $cl"
elif grep -qF probe-secret "$cl" || grep -qF probe-secret "$root/out/stderr"; then bad "a URL's password reaches the file or stderr through another refusal" "$(cat "$cl")"
elif ! grep -qF "https://example.invalid/wardrobe" "$cl"; then bad "the URL stays in the line without its userinfo" "$(cat "$cl")"
else ok "refuse() drops the userinfo of any URL in a message, in the file and on stderr"; fi
envout_reset
# a password that holds an "@" or a "/": refuse() strips through the LAST "@" of the URL, so no part of it is left
for shape in 'p@ss' 'p/w'; do
  castlog_reset envoy
  rc=0; cast envoy WARDROBE_ROOT="nats://user:${shape}@host:4222" || rc=$?
  cl="$(castlog_of envoy)"; leak=""
  for frag in "$shape" "${shape#*[@/]}@"; do
    grep -qF -- "$frag" "$cl" && leak+=" file:$frag"; grep -qF -- "$frag" "$root/out/stderr" && leak+=" stderr:$frag"
  done
  if (( rc == 0 )); then bad "a wardrobe root that is not a directory: the launch succeeded"
  elif [[ -n "$leak" ]]; then bad "a password of the shape $shape reaches the file or stderr" "$leak | $(cat "$cl")"
  elif ! grep -qF "no wardrobe root at nats://host:4222" "$cl"; then bad "the URL stays in the line as nats://host:4222 (password shape $shape)" "$(cat "$cl")"
  else ok "refuse() leaves no part of a password of the shape $shape"; fi
  envout_reset
done

# a refusal text with a byte that is not UTF-8, under a UTF-8 locale: the strip must not eat the reason
castlog_reset envoy
rc=0; cast envoy LANG=en_US.UTF-8 WARDROBE_ROOT=$'nats://u:p@h:1/\xff' || rc=$?
cl="$(castlog_of envoy)"
if (( rc == 0 )); then bad "a wardrobe root with a non-UTF-8 byte: the launch succeeded"
elif ! LC_ALL=C grep -aqF "no wardrobe root at nats://h:1/" "$cl"; then bad "a non-UTF-8 byte leaves the stored reason without its text" "file: $(cat "$cl")"
elif ! LC_ALL=C grep -aqF "no wardrobe root at nats://h:1/" "$root/out/stderr"; then bad "a non-UTF-8 byte leaves stderr without the reason" "stderr: $(cat "$root/out/stderr")"
elif LC_ALL=C grep -aqF "u:p@" "$cl"; then bad "a non-UTF-8 byte stops the strip of the userinfo" "$(cat "$cl")"
else ok "a non-UTF-8 byte in a refusal keeps the reason and still strips the userinfo, under a UTF-8 locale"; fi
envout_reset

# the success banner names the broker too, and it reaches the pane (and so any stored pane tail): a
# URL with userinfo must not appear in it (review of #828)
: > "$root/out/preflight.fail"
rc=0; cast envoy NATS_URL="nats://probe-user:probe-secret@127.0.0.1:4222" || rc=$?
if (( rc != 0 )); then bad "a cast with a userinfo NATS_URL: the launch failed" "$(cat "$root/out/stderr")"
elif grep -qF probe-secret "$root/out/stderr"; then bad "the success banner holds the password of NATS_URL" "$(grep -F 'cast-launch:' "$root/out/stderr")"
elif ! grep -qF " on 127.0.0.1:4222" "$root/out/stderr"; then bad "the success banner names the broker as host:port" "$(grep -F 'cast-launch:' "$root/out/stderr")"
else ok "the success banner names the broker as host:port, without the password of NATS_URL"; fi
envout_reset

# The summary fails closed: a tally that is missing, unreadable, a link, or not a
# regular file means the counts are lost, and grep -c would read that as zero.
if [[ ! -f "$tally" || -L "$tally" || ! -r "$tally" ]]; then
  echo "verify-cast-launch: the tally $tally is not a readable regular file, so the counts cannot be trusted" >&2
  exit 1
fi
tally_count() { # P, F or S: the number of lines, or a failure when grep errs or prints no number
  local n rc=0
  n="$(grep -c "^$1\$" "$tally")" || rc=$?
  (( rc <= 1 )) && [[ "$n" =~ ^[0-9]+$ ]] || return 1
  printf '%s' "$n"
}
if ! pass="$(tally_count P)" || ! fail="$(tally_count F)"; then
  echo "verify-cast-launch: the tally $tally could not be counted, so the counts cannot be trusted" >&2
  exit 1
fi
if ! skipped="$(tally_count S)"; then
  echo "verify-cast-launch: the tally $tally could not be counted for skips, so the counts cannot be trusted" >&2
  exit 1
fi
echo "$pass passed, $fail failed"
if (( skipped > 0 )); then
  echo "$skipped case(s) skipped, neither passed nor failed (see the SKIP lines)"
  [[ "${VERIFY_ALLOW_SKIP:-}" == 1 ]] || { echo "verify-cast-launch: a skipped case fails the run unless VERIFY_ALLOW_SKIP=1 is set" >&2; exit 1; }
fi
[[ $fail -eq 0 ]]
