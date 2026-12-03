#!/usr/bin/env bash
# The check behind ArcavenAE/director#811: no link in a bin home may resolve into a git work
# tree, because a branch switch or an edit there would change what the installed command does
# with no record of it. A link into a versioned directory under lib/ is the shape wanted.
#
# Two links are repo-bound by design and stay linked into a checkout. They are listed in
# EXEMPT below, the one place to change when that stops being true, and each is printed as
# "exempt:" with its reason on every run, never skipped silently:
#   director          director start and prove need the repo beside it
#   director-install  the installer has its own upgrade path
# An exempt link is allowed into the primary checkout and nowhere else. The primary is
# configured, never guessed: DIRECTOR_PRIMARY_CHECKOUT, else the one path on the first line
# of $DIRECTOR_HOME/primary-checkout. With neither set, an exempt link fails and the message
# says no primary checkout is configured. An exempt link into any other work tree (a separate
# clone, say) fails and is named.
#
# Usage: scripts/verify-bin-links.sh [BIN_DIR]   (default: ${DIRECTOR_HOME:-$HOME/.director}/bin)
# Exit 0 when nothing fails; exit 1 and name each offender otherwise; exit 2 when BIN_DIR is
# missing or holds no link (an empty answer is not a pass).
set -euo pipefail

# name|reason, one per exempt link
EXEMPT_LIST=(
  "director|director start and prove need the repo beside it"
  "director-install|the installer has its own upgrade path"
)

home="${DIRECTOR_HOME:-$HOME/.director}"
bin="${1:-$home/bin}"
[[ -d "$bin" ]] || { echo "verify-bin-links: $bin is not a directory" >&2; exit 2; }

realp() { perl -MCwd=realpath -e 'my $p = realpath($ARGV[0]); print $p if defined $p' "$1"; }

primary="${DIRECTOR_PRIMARY_CHECKOUT:-}"
if [[ -z "$primary" && -f "$home/primary-checkout" ]]; then primary="$(head -n 1 "$home/primary-checkout")"; fi
primary_real=""; primary_missing=0
if [[ -n "$primary" ]]; then
  primary_real="$(realp "$primary")"
  if [[ -z "$primary_real" || ! -d "$primary_real" ]]; then primary_missing=1
  else primary_real="$(git -C "$primary_real" rev-parse --show-toplevel 2>/dev/null || echo "$primary_real")"; fi
fi

reason_of() { local e; for e in "${EXEMPT_LIST[@]}"; do [[ "${e%%|*}" == "$1" ]] && { echo "${e#*|}"; return 0; }; done; return 1; }

nlinks=0; nbad=0
while IFS= read -r l; do
  nlinks=$((nlinks + 1))
  name="$(basename "$l")"
  tgt="$(realp "$l")"
  if [[ -z "$tgt" ]]; then echo "BAD  $name -> (dangling link)"; nbad=$((nbad + 1)); continue; fi
  top="$(git -C "$(dirname "$tgt")" rev-parse --show-toplevel 2>/dev/null || true)"
  [[ -n "$top" ]] || continue
  top="$(realp "$top")"
  if reason="$(reason_of "$name")"; then
    if [[ "$primary_missing" -eq 1 ]]; then
      echo "BAD  $name resolves into a work tree and the configured primary checkout $primary does not exist"; nbad=$((nbad + 1))
    elif [[ -z "$primary_real" ]]; then
      echo "BAD  $name resolves into a work tree and no primary checkout is configured (set DIRECTOR_PRIMARY_CHECKOUT or write one path to $home/primary-checkout)"; nbad=$((nbad + 1))
    elif [[ "$top" != "$primary_real" ]]; then
      echo "BAD  $name resolves into a work tree that is not the configured primary checkout ($top, not $primary_real)"; nbad=$((nbad + 1))
    else
      echo "exempt: $name -> $top (repo-bound by design: $reason)"
    fi
  else
    echo "BAD  $name resolves into a git work tree"; nbad=$((nbad + 1))
  fi
done < <(find "$bin" -maxdepth 1 -type l | LC_ALL=C sort)

[[ "$nlinks" -gt 0 ]] || { echo "verify-bin-links: no link in $bin" >&2; exit 2; }
# An exempt link that is not in this bin home prints too, so a reader sees all of them every run.
for e in "${EXEMPT_LIST[@]}"; do
  [[ -L "$bin/${e%%|*}" ]] || echo "exempt: ${e%%|*} -> not linked in this bin home"
done
if [[ "$nbad" -gt 0 ]]; then echo "verify-bin-links: $nbad of $nlinks links fail"; exit 1; fi
echo "verify-bin-links: $nlinks links, none resolves into a git work tree apart from the exempt ones above"
