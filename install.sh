#!/usr/bin/env bash
# Install the director skill and command into a Claude Code configuration,
# plus harness-neutral tools into ~/.director/bin (usable from any harness).
#
#   ./install.sh              symlink into ~/.claude (development default)
#   ./install.sh --copy       copy instead, for a machine that does not have
#                             this repo checked out
#   ./install.sh --target DIR install somewhere other than ~/.claude
#
# The repo is the authoritative source. In link mode the Claude skill and command links
# edit live, but the skill scripts in ~/.director/bin do not: they are copied as one set
# into lib/skill-scripts/<id>/ (id = a content hash) and bin links to that, so a branch
# switch or an edit in this checkout cannot change an installed command (director#811).
# Run install.sh again to pick up a change. director and director-install stay linked
# into this checkout, and scripts/verify-bin-links.sh names them as exempt.
# The launcher is not installed here: director-install (installed below)
# installs it from a commit, versioned, verified, and behind an atomic switch.
set -euo pipefail

SRC="$(cd "$(dirname "$0")" && pwd)"
TARGET="${CLAUDE_HOME:-$HOME/.claude}"
MODE=link

while [ $# -gt 0 ]; do
  case "$1" in
    --copy) MODE=copy ;;
    --link) MODE=link ;;
    --target) TARGET="$2"; shift ;;
    -h|--help) sed -n '2,12p' "$0"; exit 0 ;;
    *) echo "unknown argument: $1" >&2; exit 2 ;;
  esac
  shift
done

# Step 0: name every tool this install needs and does not find, before anything is written.
# A required tool that is missing or too old (exit 1), or a manifest that cannot be read
# (exit 2), stops the install here; an optional tool that is absent is only named.
echo "preflight: scripts/director-preflight"
if ! "$SRC/scripts/director-preflight"; then
  echo "install stopped: install the tools marked MISSING, OLD or UNREADABLE above, then run ./install.sh again" >&2
  exit 1
fi

mkdir -p "$TARGET/skills" "$TARGET/commands"

# A refusal is recorded and the rest still installs, so one stale plain file
# cannot leave every later target behind (an old renderer did). The refusals
# are reported together at the end and the script exits nonzero.
REFUSED=()

install_one() {
  src="$1"; dst="$2"
  if [ -e "$dst" ] && [ ! -L "$dst" ]; then
    echo "refusing to replace non-symlink: $dst" >&2
    REFUSED+=("$dst")
    return 0
  fi
  rm -f "$dst"
  if [ "$MODE" = link ]; then
    ln -s "$src" "$dst"
  else
    cp -R "$src" "$dst"
  fi
  printf '  %s -> %s\n' "$dst" "$src"
}

# Skill scripts. In link mode they are copied as one set into a directory named by a content
# hash, so the same content is the same directory and a change makes a new one; old ones stay
# for rollback. The set is copied whole because scripts such as board-html and director-tick
# run their siblings from beside themselves. In copy mode nothing changes.
SKILL_SCRIPTS_SRC="$SRC/skills/director/scripts"
SKILL_SCRIPTS_DIR=""

build_skill_scripts() {
  local f n sums id dst stage lib
  [ "$MODE" = link ] || return 0
  sums="$(for f in "$SKILL_SCRIPTS_SRC"/*; do
    n="$(basename "$f")"
    [ -f "$f" ] && [ -x "$f" ] || continue
    if [ "${n#verify-}" != "$n" ]; then continue; fi
    printf '%s %s\n' "$n" "$(shasum -a 256 < "$f" | cut -d' ' -f1)"
  done | LC_ALL=C sort)"
  id="$(printf '%s\n' "$sums" | shasum -a 256 | cut -c1-12)"
  lib="$DIRECTOR_HOME/lib/skill-scripts"
  dst="$lib/$id"
  mkdir -p "$lib"
  if [ ! -d "$dst" ]; then
    stage="$(mktemp -d "$lib/.stage.XXXXXX")"
    printf '%s\n' "$sums" | while read -r n _; do cp -p "$SKILL_SCRIPTS_SRC/$n" "$stage/$n"; done
    # rename(2) of a whole directory: the version directory appears complete or not at all. It
    # fails when another install put the same content there first, and then our stage is dropped
    # (mv would instead nest the stage inside that directory).
    if ! perl -e 'rename($ARGV[0], $ARGV[1]) or exit 1' "$stage" "$dst" 2>/dev/null; then
      if [ -d "$dst" ]; then rm -rf "$stage"; else echo "could not move $stage to $dst" >&2; exit 1; fi
    fi
  fi
  SKILL_SCRIPTS_DIR="$dst"
  printf '  skill scripts -> %s\n' "$dst"
}

# One skill script into the bin home. In link mode the link points into the version directory
# and is switched by a rename onto the old link, so it is never missing in between.
install_skill_script() {
  src="$1"; dst="$2"
  if [ "$MODE" != link ] || [ -z "$SKILL_SCRIPTS_DIR" ]; then install_one "$src" "$dst"; return 0; fi
  if [ -e "$dst" ] && [ ! -L "$dst" ]; then
    echo "refusing to replace non-symlink: $dst" >&2
    REFUSED+=("$dst")
    return 0
  fi
  tmp="$(dirname "$dst")/.$(basename "$dst").new.$$"
  ln -s "$SKILL_SCRIPTS_DIR/$(basename "$src")" "$tmp"
  mv -f "$tmp" "$dst"
  printf '  %s -> %s\n' "$dst" "$SKILL_SCRIPTS_DIR/$(basename "$src")"
}

echo "installing director ($MODE) into $TARGET"
install_one "$SRC/skills/director" "$TARGET/skills/director"
install_one "$SRC/skills/stansfield" "$TARGET/skills/stansfield"
install_one "$SRC/commands/director.md" "$TARGET/commands/director.md"

# Harness-neutral tools. The board is written by whichever session holds the
# director role, Claude Code or not, so these live outside any harness config.
DIRECTOR_HOME="${DIRECTOR_HOME:-$HOME/.director}"
mkdir -p "$DIRECTOR_HOME/bin"
build_skill_scripts
install_skill_script "$SRC/skills/director/scripts/board-html" "$DIRECTOR_HOME/bin/board-html"
# board-html runs dws from beside itself (the board's workstream ledger), so a
# copy install needs dws in the same directory.
install_skill_script "$SRC/skills/director/scripts/dws" "$DIRECTOR_HOME/bin/dws"
# page-namespace: board-html and dws run it from beside themselves to put the install's namespace in a page's
# title and description, and the sweep runs it on the Desk page before publishing.
install_skill_script "$SRC/skills/director/scripts/page-namespace" "$DIRECTOR_HOME/bin/page-namespace"
# The skill's other scripts. SKILL.md calls every one of them from this bin home
# and falls back to the checkout's scripts/ only when the installed copy is missing.
install_skill_script "$SRC/skills/director/scripts/dsi" "$DIRECTOR_HOME/bin/dsi"
install_skill_script "$SRC/skills/director/scripts/dsx" "$DIRECTOR_HOME/bin/dsx"
install_skill_script "$SRC/skills/director/scripts/merge-guard" "$DIRECTOR_HOME/bin/merge-guard"
install_skill_script "$SRC/skills/director/scripts/relay-log" "$DIRECTOR_HOME/bin/relay-log"
# dws refuses --blocked operator without an open Desk card, and desk-snapshot is
# what writes the snapshot it checks (K13), so an install without it would refuse
# every operator-blocked row.
install_skill_script "$SRC/skills/director/scripts/desk-snapshot" "$DIRECTOR_HOME/bin/desk-snapshot"
install_skill_script "$SRC/skills/director/scripts/lane-ledger" "$DIRECTOR_HOME/bin/lane-ledger"
# card-ingest turns a seat's card file into a Desk write and refuses a card missing a part (#320).
install_skill_script "$SRC/skills/director/scripts/card-ingest" "$DIRECTOR_HOME/bin/card-ingest"
# The draft sweep (5yupe): a read-only list of fleet drafts nobody has reviewed and
# fleet PRs merged with no review. It runs from beside nothing, so a copy install is whole.
install_skill_script "$SRC/skills/director/scripts/draft-sweep" "$DIRECTOR_HOME/bin/draft-sweep"
# dbi, the stalled big ideas scan (ld16k): the sweep's Stalled ideas block runs it from the bin home.
install_skill_script "$SRC/skills/director/scripts/dbi" "$DIRECTOR_HOME/bin/dbi"
# freebusy, the read-only free/busy table (idle-scheduler B3): the sweep runs it from the bin home after dbi.
install_skill_script "$SRC/skills/director/scripts/freebusy" "$DIRECTOR_HOME/bin/freebusy"
# idle-shadow, the idle scheduler's shadow run (M2, read side): the sweep runs it from the bin home after freebusy.
install_skill_script "$SRC/skills/director/scripts/idle-shadow" "$DIRECTOR_HOME/bin/idle-shadow"
# sweep-firings (ijrm5, H-6): the sweep runs it from the bin home after idle-shadow; it only reads.
install_skill_script "$SRC/skills/director/scripts/sweep-firings" "$DIRECTOR_HOME/bin/sweep-firings"
# swap-back (5cgtl): the sweep and director-tick run it from the bin home; it writes proposals and sends nothing.
install_skill_script "$SRC/skills/director/scripts/swap-back" "$DIRECTOR_HOME/bin/swap-back"
# dash-writer, the operations dashboard's writer step (ghxv2): the sweep's tick runs it from the bin home.
install_skill_script "$SRC/skills/director/scripts/dash-writer" "$DIRECTOR_HOME/bin/dash-writer"
# dws is installed above; dash-writer reads it from beside itself.
# director-tick (standing loop S5) runs dws, dbi and director-profile from beside itself, all installed here.
install_skill_script "$SRC/skills/director/scripts/director-tick" "$DIRECTOR_HOME/bin/director-tick"
# shelf-row builds Reply Shelf rows (reply-shelf design): the session runs it by name when it relays an answer.
install_skill_script "$SRC/skills/director/scripts/shelf-row" "$DIRECTOR_HOME/bin/shelf-row"
# nav-sync reports which exported pages carry a stale menu (shelf-nav-sync): the sweep runs it by name after a page export.
install_skill_script "$SRC/skills/director/scripts/nav-sync" "$DIRECTOR_HOME/bin/nav-sync"
# introspect, the director introspector (a script director runs, never a seat): the sweep and harvest step 6 call it.
install_skill_script "$SRC/skills/director/scripts/introspect" "$DIRECTOR_HOME/bin/introspect"
# unattached lists agent processes on this host that no marvel owns (read-only); the sweep runs it beside introspect.
install_skill_script "$SRC/skills/director/scripts/unattached" "$DIRECTOR_HOME/bin/unattached"
# never-polled lists seats that connected and never called wait_for_message (read-only); the sweep runs it after unattached.
install_skill_script "$SRC/skills/director/scripts/never-polled" "$DIRECTOR_HOME/bin/never-polled"
# status-publish puts the `dws status-page` output into one private issue; it runs dws from beside itself.
install_skill_script "$SRC/skills/director/scripts/status-publish" "$DIRECTOR_HOME/bin/status-publish"
# composer-check looks at a pane before an inject that ends in Enter; standing-hook prints the drain age before each answer.
# SKILL.md tells the session to run both by name, so a host without them cannot follow it.
install_skill_script "$SRC/skills/director/scripts/composer-check" "$DIRECTOR_HOME/bin/composer-check"
install_skill_script "$SRC/skills/director/scripts/standing-hook" "$DIRECTOR_HOME/bin/standing-hook"
# director-session starts one director session by hand with the channel cue bound when asked; a
# plain `claude` never binds it.
install_skill_script "$SRC/skills/director/scripts/director-session" "$DIRECTOR_HOME/bin/director-session"
# director-profile reads and checks the operating profile; director-init writes it, reports what
# shadows the launcher, and with --check reports drift (aae-orc-d2sol). Both need python3 3.11 or
# newer and refuse with one line otherwise. They install nothing themselves.
install_skill_script "$SRC/skills/director/scripts/director-profile" "$DIRECTOR_HOME/bin/director-profile"
install_skill_script "$SRC/skills/director/scripts/director-init" "$DIRECTOR_HOME/bin/director-init"
# director-doctor (standing loop S9, `director doctor`) runs director-init --check from beside itself, then checks the hook wiring and the ages.
install_skill_script "$SRC/skills/director/scripts/director-doctor" "$DIRECTOR_HOME/bin/director-doctor"
# route-ledger reads a supervisor route ledger by the shared shape (rlel4); the skill names it by its bin-home path.
install_skill_script "$SRC/skills/director/scripts/route-ledger" "$DIRECTOR_HOME/bin/route-ledger"
# schedule-ack: the sweep line for a scheduled firing with no acked result (H-6); the skill names it by its bin-home path.
install_skill_script "$SRC/skills/director/scripts/schedule-ack" "$DIRECTOR_HOME/bin/schedule-ack"
# login-expiry: the daily warning before a harness login lapses. Nothing in the skill calls it yet; the operator schedules it.
install_skill_script "$SRC/skills/director/scripts/login-expiry" "$DIRECTOR_HOME/bin/login-expiry"
# roster-gap: the sweep line for a seat up in marvel and absent from the director roster. director-tick's unjoined_seats step runs it from beside itself.
install_skill_script "$SRC/skills/director/scripts/roster-gap" "$DIRECTOR_HOME/bin/roster-gap"
# roster-gap-pane: the pane reader director-tick hands to roster-gap from beside itself.
install_skill_script "$SRC/skills/director/scripts/roster-gap-pane" "$DIRECTOR_HOME/bin/roster-gap-pane"
# director: the seat launcher's reader of seat.env. `director env` prints the validated lines and works from a
# --copy install; `director start` and `director prove` need the repo beside it (a link finds it).
install_one "$SRC/scripts/director" "$DIRECTOR_HOME/bin/director"
# The component installer. After this, a host upgrades the launcher from a
# commit with no checkout: director-install cast-launch --ref origin/main
install_one "$SRC/scripts/director-install/director-install" "$DIRECTOR_HOME/bin/director-install"
if [ "$MODE" = link ]; then
  # These two stay repo-bound (verify-bin-links.sh names them exempt and wants them in the
  # configured primary checkout), so say which checkout this run linked them to.
  SRC_REAL="$(cd "$SRC" && pwd -P)"
  echo "linked director and director-install to $SRC_REAL at $(git -C "$SRC" rev-parse --short HEAD 2>/dev/null || echo unknown)"
  # The skill scripts now live under lib/, with no checkout above them, so relay-log, dws,
  # standing-hook and director-mcp find the relay log through the primary checkout. It is
  # $DIRECTOR_PRIMARY_CHECKOUT, else the first line of $DIRECTOR_HOME/primary-checkout. That file
  # is written only when absent (the operator's edit is never overwritten), and a run from any
  # other checkout says so.
  PRIMARY_FILE="$DIRECTOR_HOME/primary-checkout"
  if [ -L "$PRIMARY_FILE" ]; then
    echo "refusing to write through a symlink: $PRIMARY_FILE" >&2
    REFUSED+=("$PRIMARY_FILE")
  else
    if [ ! -e "$PRIMARY_FILE" ]; then
      # The seed records the checkout that ran this install. DIRECTOR_PRIMARY_CHECKOUT is a per-process
      # override the readers prefer, so it is not copied into a durable file; the note below says when
      # the two differ.
      printf '%s\n' "$SRC_REAL" > "$PRIMARY_FILE"
      echo "  $PRIMARY_FILE -> $SRC_REAL (the primary checkout; edit the file if another one is)"
    fi
    PRIMARY_NOW="${DIRECTOR_PRIMARY_CHECKOUT:-$(head -n 1 "$PRIMARY_FILE")}"
    PRIMARY_REAL="$(cd "$PRIMARY_NOW" 2>/dev/null && pwd -P || echo "$PRIMARY_NOW")"
    if [ "$PRIMARY_REAL" != "$SRC_REAL" ]; then
      echo "note: $SRC_REAL is not the configured primary checkout $PRIMARY_NOW; the exempt links point here, and scripts/verify-bin-links.sh will fail until they point at the primary" >&2
    fi
  fi
fi

STATE="${DIRECTOR_STATE:-$HOME/.director/state}"
mkdir -p "$STATE"
# The default idea roots for dbi (stalled-big-ideas.md section 3). Written only when the file is
# absent: the operator edits it, and an install never overwrites an operator's file.
if [ -L "$STATE/idea-roots.conf" ]; then
  # cp would write through the link, possibly into a file this script does not own.
  echo "refusing to write through a symlink: $STATE/idea-roots.conf" >&2
  REFUSED+=("$STATE/idea-roots.conf")
elif [ ! -e "$STATE/idea-roots.conf" ]; then
  cp "$SRC/skills/director/idea-roots.conf" "$STATE/idea-roots.conf"
  echo "  $STATE/idea-roots.conf (no roots yet: add one path or glob per line, then run dbi)"
fi
echo "state root: $STATE  (operational; never committed)"
if [ "${#REFUSED[@]}" -gt 0 ]; then
  echo "not installed, because a plain file is in the way (move it aside; this script never deletes your files):" >&2
  printf '  %s\n' "${REFUSED[@]}" >&2
  exit 1
fi
echo "done. /director for a sweep, /director standing to adopt the role."
