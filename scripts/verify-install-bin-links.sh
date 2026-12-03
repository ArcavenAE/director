#!/usr/bin/env bash
# Prove install.sh places the skill scripts in a versioned directory under lib/ and links bin to
# it, so no installed command depends on the checkout that ran the install (ArcavenAE/director#811).
#
# Covered:
#  - controls on the check itself (scripts/verify-bin-links.sh): a link to a non-git directory
#    passes; a link into a git work tree fails and names the link; the two repo-bound tools are
#    printed as exempt and do not fail it; an empty bin home is an error, not a pass;
#  - the install: after a clean install, the check passes; every skill-script link resolves to
#    one directory under lib/skill-scripts/<id>/ that holds the whole set, so the scripts that
#    run siblings from beside themselves still find them;
#  - versioning: a second install of the same content keeps the same id; a changed script gives
#    a new id and leaves the old directory for rollback; each switch is one atomic rename, so a
#    link is never missing between the two;
#  - the exemption is exact: director and director-install still link to the checkout.
#
# Every run is env -i with a scratch HOME, TMPDIR, CLAUDE_HOME, DIRECTOR_HOME and DIRECTOR_STATE
# under one mktemp directory; no MARVEL_*, DIRECTOR_* (beyond those) or NATS_* variable reaches
# install.sh, nothing reads a real ~/.director, and there is no network. The scratch directory
# is left in place and named in the last line, so a failure can be read; it holds copies only.
#
# Usage: scripts/verify-install-bin-links.sh   Exit nonzero on any miss.
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
root="$(cd "$(mktemp -d "${TMPDIR:-/tmp}/vibl.XXXXXX")" && pwd -P)"
mkdir -p "$root/tmp"
pass=0; fail=0
ok()  { echo "PASS $1"; pass=$((pass+1)); }
bad() { echo "FAIL $1${2:+ -- $2}"; fail=$((fail+1)); }
# chk runs the check; PRIMARY, when set, is the configured primary checkout (DIRECTOR_PRIMARY_CHECKOUT)
chk() { local e=(); [[ -n "${PRIMARY:-}" ]] && e=(DIRECTOR_PRIMARY_CHECKOUT="$PRIMARY"); env -i HOME="$root/home" PATH="/usr/bin:/bin:/usr/local/bin:/opt/homebrew/bin" TMPDIR="$root/tmp" ${e[@]+"${e[@]}"} "$here/scripts/verify-bin-links.sh" "$@"; }

# ---- controls on the check ----
c="$root/ctl"; mkdir -p "$c/plain" "$c/repo" "$c/lib/v1" "$c/bin-ok" "$c/bin-bad" "$c/bin-exempt" "$c/bin-empty"
echo '#!/bin/sh' >"$c/plain/tool"; chmod +x "$c/plain/tool"
git -C "$c/repo" init -q; echo '#!/bin/sh' >"$c/repo/tool"; chmod +x "$c/repo/tool"
ln -s "$c/plain/tool" "$c/bin-ok/tool"
if out="$(chk "$c/bin-ok" 2>&1)"; then ok "control: a link to a non-git directory passes"; else bad "control: a link to a non-git directory passes" "$out"; fi
ln -s "$c/repo/tool" "$c/bin-bad/tool"
if out="$(chk "$c/bin-bad" 2>&1)"; then bad "control: a link into a git work tree fails" "exit 0"; else
  grep -q 'BAD  tool resolves into a git work tree' <<<"$out" && ok "control: a link into a git work tree fails and names the link" || bad "control: a link into a git work tree fails and names the link" "$out"; fi
mkdir -p "$c/repo/scripts"; echo '#!/bin/sh' >"$c/repo/scripts/director"; echo '#!/bin/sh' >"$c/repo/scripts/director-install"
ln -s "$c/repo/scripts/director" "$c/bin-exempt/director"; ln -s "$c/repo/scripts/director-install" "$c/bin-exempt/director-install"
# (a) the two exempt links print as exempt, with the reason, on every run; (b) they must resolve into the configured primary checkout and nothing else
if out="$(PRIMARY="$c/repo" chk "$c/bin-exempt" 2>&1)" && grep -qF 'exempt: director -> ' <<<"$out" && grep -qF '(repo-bound by design: director start and prove need the repo beside it)' <<<"$out" && grep -qF 'exempt: director-install -> ' <<<"$out" && grep -qF '(repo-bound by design: the installer has its own upgrade path)' <<<"$out"; then ok "control (a): with the primary configured, the two repo-bound tools pass and print as exempt with the reason"; else bad "control (a): with the primary configured, the two repo-bound tools pass and print as exempt with the reason" "$out"; fi
mkdir -p "$c/other/scripts"; git -C "$c/other" init -q; echo '#!/bin/sh' >"$c/other/scripts/director"; echo '#!/bin/sh' >"$c/other/scripts/director-install"
mkdir -p "$c/bin-other"; ln -s "$c/other/scripts/director" "$c/bin-other/director"; ln -s "$c/other/scripts/director-install" "$c/bin-other/director-install"
if out="$(PRIMARY="$c/repo" chk "$c/bin-other" 2>&1)"; then bad "control (b): exempt links into another work tree fail" "exit 0"; else
  grep -q 'BAD  director resolves into a work tree that is not the configured primary checkout' <<<"$out" && grep -q 'BAD  director-install resolves into a work tree that is not the configured primary checkout' <<<"$out" && ok "control (b): exempt links into another work tree fail and name each link" || bad "control (b): exempt links into another work tree fail and name each link" "$out"; fi
if out="$(chk "$c/bin-exempt" 2>&1)"; then bad "control (b): with no primary configured, the exempt links fail" "exit 0"; else
  grep -q 'no primary checkout is configured' <<<"$out" && ok "control (b): with no primary configured, the exempt links fail and say so" || bad "control (b): with no primary configured, the exempt links fail and say so" "$out"; fi
mkdir -p "$root/home/.director"; printf '%s\n' "$c/repo" >"$root/home/.director/primary-checkout"
if out="$(chk "$c/bin-exempt" 2>&1)"; then ok "control (b): the primary read from \$DIRECTOR_HOME/primary-checkout is honoured"; else bad "control (b): the primary read from \$DIRECTOR_HOME/primary-checkout is honoured" "$out"; fi
if out="$(chk "$c/bin-other" 2>&1)"; then bad "control (b): the file form also fails another work tree" "exit 0"; else ok "control (b): the file form also fails another work tree"; fi
if out="$(chk "$c/bin-empty" 2>&1)"; then bad "control: a bin home with no link is an error" "exit 0"; else ok "control: a bin home with no link is an error, not a pass"; fi

# ---- the install ----
home="$root/h1"; mkdir -p "$home/home"
run_install() { env -i HOME="$1/home" PATH="/usr/bin:/bin:/usr/local/bin:/opt/homebrew/bin" TMPDIR="$root/tmp" \
  CLAUDE_HOME="$1/claude" DIRECTOR_HOME="$1/director" DIRECTOR_STATE="$1/director/state" "${2:-$here}/install.sh" >"$1/out" 2>&1; }
if run_install "$home"; then ok "a clean scratch install exits 0"; else bad "a clean scratch install exits 0" "$(tail -5 "$home/out")"; fi
bin="$home/director/bin"
if out="$(PRIMARY="$here" chk "$bin" 2>&1)"; then ok "after install, no bin link resolves into a git work tree (apart from the exempt two, which sit in the configured primary)"; else bad "after install, no bin link resolves into a git work tree (apart from the exempt two, which sit in the configured primary)" "$(tail -4 <<<"$out")"; fi
grep -qF 'exempt: director -> ' <<<"$out" && grep -qF '(repo-bound by design: director start and prove need the repo beside it)' <<<"$out" && grep -qF 'exempt: director-install -> ' <<<"$out" && grep -qF '(repo-bound by design: the installer has its own upgrade path)' <<<"$out" && ok "(a) the post-install run prints both exempt links with the reason" || bad "(a) the post-install run prints both exempt links with the reason"
# (b) a primary that is some other work tree catches the exempt two resolving into this one
if out="$(PRIMARY="$c/repo" chk "$bin" 2>&1)"; then bad "(b) a different configured primary fails the post-install exempt links" "exit 0"; else
  grep -q 'BAD  director resolves into a work tree that is not the configured primary checkout' <<<"$out" && ok "(b) a different configured primary fails the post-install exempt links" || bad "(b) a different configured primary fails the post-install exempt links" "$(tail -3 <<<"$out")"; fi
# (c) install.sh says which checkout it linked the two to, and at what commit
sha="$(git -C "$here" rev-parse --short HEAD)"; tops="$(cd "$here" && pwd -P)"
grep -qF -- "linked director and director-install to $tops at $sha" "$home/out" && ok "(c) install.sh names the checkout and commit it linked the two tools to" || bad "(c) install.sh names the checkout and commit it linked the two tools to" "$(grep -i 'linked' "$home/out" | head -2)"

# every skill-script link resolves into one lib/skill-scripts/<id>/ directory
sk="$here/skills/director/scripts"
dirs=""; missing=0
for f in "$sk"/*; do
  n="$(basename "$f")"; [[ -x "$f" && "$n" != verify-* && ! -d "$f" && -L "$bin/$n" ]] || continue
  t="$(perl -MCwd=realpath -e 'print realpath($ARGV[0])' "$bin/$n" 2>/dev/null || true)"
  case "$t" in "$home/director/lib/skill-scripts/"*/"$n") dirs="$dirs $(dirname "$t")";; *) missing=$((missing+1));; esac
done
[[ "$missing" -eq 0 ]] && ok "every skill-script link resolves under lib/skill-scripts/<id>/" || bad "every skill-script link resolves under lib/skill-scripts/<id>/" "$missing do not"
nd="$(printf '%s\n' $dirs | sort -u | grep -c . || true)"
[[ "$nd" -eq 1 ]] && ok "all of them resolve into one version directory" || bad "all of them resolve into one version directory" "$nd directories"
vdir="$(printf '%s\n' $dirs | sort -u | head -1)"
for n in board-html dws page-namespace dbi director-profile director-tick; do
  [[ -n "$vdir" && -x "$vdir/$n" ]] && ok "the version directory holds $n beside its siblings" || bad "the version directory holds $n beside its siblings"
done
id="$(basename "$vdir")"
[[ "$id" =~ ^[0-9a-f]{12}$ ]] && ok "the version id is 12 hex characters" || bad "the version id is 12 hex characters" "id '$id'"

# the exemption is exact
for n in director director-install; do
  t="$(perl -MCwd=realpath -e 'print realpath($ARGV[0])' "$bin/$n" 2>/dev/null || true)"
  [[ "$t" == "$here/scripts/"* ]] && ok "$n is still linked into the checkout" || bad "$n is still linked into the checkout" "$t"
done

# ---- versioning ----
if run_install "$home"; then ok "a second install of the same content exits 0"; else bad "a second install of the same content exits 0"; fi
n2="$(find "$home/director/lib/skill-scripts" -mindepth 1 -maxdepth 1 -type d 2>/dev/null | grep -c . || true)"
[[ "$n2" -eq 1 ]] && ok "the same content keeps one version directory" || bad "the same content keeps one version directory" "$n2 directories"

# a changed script: install from a scratch copy of the checkout with one script edited
cp="$root/copy"; mkdir -p "$cp"
(cd "$here" && git ls-files -z | xargs -0 -I{} sh -c 'mkdir -p "$1/$(dirname "$2")" && cp -p "$2" "$1/$2"' _ "$cp" {})
printf '\n# edited for the test\n' >>"$cp/skills/director/scripts/merge-guard"
if run_install "$home" "$cp"; then ok "an install of a changed script exits 0"; else bad "an install of a changed script exits 0" "$(tail -3 "$home/out")"; fi
n3="$(find "$home/director/lib/skill-scripts" -mindepth 1 -maxdepth 1 -type d 2>/dev/null | grep -c . || true)"
[[ "$n3" -eq 2 ]] && ok "a changed script gives a new id and keeps the old directory" || bad "a changed script gives a new id and keeps the old directory" "$n3 directories"
t="$(perl -MCwd=realpath -e 'print realpath($ARGV[0])' "$bin/merge-guard" 2>/dev/null || true)"
[[ "$t" != "$vdir/merge-guard" && "$t" == "$home/director/lib/skill-scripts/"*/merge-guard ]] && ok "merge-guard now points at the new version directory" || bad "merge-guard now points at the new version directory" "$t"
[[ "$t" == "$home/director/lib/skill-scripts/"*/merge-guard ]] && grep -q 'edited for the test' "$t" 2>/dev/null && ok "the new directory holds the changed content" || bad "the new directory holds the changed content"
[[ -n "$vdir" && -f "$vdir/merge-guard" ]] && ! grep -q 'edited for the test' "$vdir/merge-guard" && ok "the old directory is untouched" || bad "the old directory is untouched"
# the switch is an atomic rename: the install source holds one, and no stage file is left behind
grep -q 'rename' "$here/install.sh" && ok "install.sh switches a link by rename" || bad "install.sh switches a link by rename"
left="$(find "$home/director/bin" -maxdepth 1 -name '.*.new.*' | grep -c . || true)"
[[ "$left" -eq 0 ]] && ok "no stage link is left in the bin home" || bad "no stage link is left in the bin home" "$left left"

echo "$pass passed, $fail failed; scratch kept at $root"
[[ "$fail" -eq 0 ]]
