#!/usr/bin/env bash
# The check behind ArcavenAE/director#811: no link in a bin home may resolve into a git work
# tree, because a branch switch or an edit there would change what the installed command does
# with no record of it. A link into a versioned directory under lib/ is the shape wanted.
#
# Two links are repo-bound by design and are named as exempt, never skipped silently:
# `director` (director start and prove need the repo beside it) and `director-install` (the
# installer, which has its own upgrade path). Each prints as "exempt:" so a reader sees them.
#
# Usage: scripts/verify-bin-links.sh [BIN_DIR]   (default: ${DIRECTOR_HOME:-$HOME/.director}/bin)
# Exit 0 when no link resolves into a work tree; exit 1 and name each offender otherwise;
# exit 2 when BIN_DIR is missing or holds no link (an empty answer is not a pass).
set -euo pipefail

bin="${1:-${DIRECTOR_HOME:-$HOME/.director}/bin}"
EXEMPT=" director director-install "

[[ -d "$bin" ]] || { echo "verify-bin-links: $bin is not a directory" >&2; exit 2; }

nlinks=0; nbad=0
while IFS= read -r l; do
  nlinks=$((nlinks + 1))
  name="$(basename "$l")"
  tgt="$(perl -MCwd=realpath -e 'my $p = realpath($ARGV[0]); print $p if defined $p' "$l")"
  if [[ -z "$tgt" ]]; then
    echo "BAD  $name -> (dangling link)"; nbad=$((nbad + 1)); continue
  fi
  if git -C "$(dirname "$tgt")" rev-parse --is-inside-work-tree >/dev/null 2>&1; then
    case "$EXEMPT" in
      *" $name "*) echo "exempt: $name -> a git work tree (repo-bound by design)" ;;
      *) echo "BAD  $name resolves into a git work tree"; nbad=$((nbad + 1)) ;;
    esac
  fi
done < <(find "$bin" -maxdepth 1 -type l | LC_ALL=C sort)

[[ "$nlinks" -gt 0 ]] || { echo "verify-bin-links: no link in $bin" >&2; exit 2; }
if [[ "$nbad" -gt 0 ]]; then echo "verify-bin-links: $nbad of $nlinks links resolve into a git work tree"; exit 1; fi
echo "verify-bin-links: $nlinks links, none resolves into a git work tree (apart from the named exempt ones)"
