#!/usr/bin/env bash
# Prove the weekly quota section of `dws status-page`: one line per account named in
# $DIRECTOR_STATE/forecast.toml, from `marvel get account-readings` (a fake here). It says where the
# week ends at two paces, advises only when both agree, says in words when a reading is old or
# missing, and never stops or stalls the page. All names are made up.
#
# Usage: skills/director/scripts/verify-dws-forecast.sh   Exit nonzero on any miss.
set -euo pipefail
export DIRECTOR_PAGE_NAMESPACE_TEST=1 GH=/usr/bin/false DWS_TEST_CLOCK=1 DWS_NO_RERENDER=1 PYTHONDONTWRITEBYTECODE=1 DIRECTOR_DESK=0
unset DIRECTOR_PROFILE DIRECTOR_TZ

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
DWS="${DWS:-$here/dws}"
pass=0; fail=0
ok()  { echo "PASS $1"; pass=$((pass+1)); }
bad() { echo "FAIL $1${2:+ -- $2}"; fail=$((fail+1)); }
has()  { if grep -qF -- "$2" "$3"; then ok "$1"; else bad "$1" "no line with: $2"; fi; }
hasnt() { if [[ -s "$3" ]] && ! grep -qF -- "$2" "$3"; then ok "$1"; else bad "$1" "empty page, or it holds: $2"; fi; }
exact() { if grep -qxF -- "$2" "$3"; then ok "$1"; else bad "$1" "no whole line: $2"; fi; }

root="$(mktemp -d)"
trap 'rm -rf "$root"' EXIT
export HOME="$root/home"; mkdir -p "$HOME"
NOW=2026-11-12T12:00:00Z # a Thursday; the zone below is one hour ahead

cat >"$root/director-mcp" <<'EOF'
#!/usr/bin/env bash
printf '{"waiting_on_operator":[],"imported_not_checked":[],"unreadable_lines":0}\n'
EOF
# The fake marvel: logs its arguments, then answers with $DIRECTOR_STATE/fake-<cluster>.json
# (this host is "local"). A .slow file makes the cluster hang; no file makes it fail.
cat >"$root/marvel" <<'EOF'
#!/usr/bin/env bash
echo "$*" >>"$DIRECTOR_STATE/marvel-calls"
cluster=local
[[ "${1:-}" == "--cluster" ]] && cluster=$2
[[ -f "$DIRECTOR_STATE/fake-$cluster.slow" ]] && exec sleep 30
[[ -f "$DIRECTOR_STATE/fake-$cluster.json" ]] || { echo "cannot connect" >&2; exit 1; }
cat "$DIRECTOR_STATE/fake-$cluster.json"
EOF
chmod +x "$root/director-mcp" "$root/marvel"
export DIRECTOR_MCP="$root/director-mcp" DIRECTOR_MARVEL="$root/marvel"

fresh() { export DIRECTOR_STATE="$root/$1"; mkdir -p "$DIRECTOR_STATE"; : >"$DIRECTOR_STATE/marvel-calls"
  printf '%s\n' 'schema_version = 1' 'time_zone = "Europe/Paris"' >"$DIRECTOR_STATE/operating-profile.toml"; }
# account ID [CLUSTER:]MATCH...: one [[account]] in forecast.toml.
account() {
  local id=$1 s; shift
  printf '[[account]]\nid = "%s"\n' "$id" >>"$DIRECTOR_STATE/forecast.toml"
  for s in "$@"; do
    printf '[[account.source]]\nmatch = "%s"\n' "${s#*:}" >>"$DIRECTOR_STATE/forecast.toml"
    [[ "$s" != *:* ]] || printf 'cluster = "%s"\n' "${s%%:*}" >>"$DIRECTOR_STATE/forecast.toml"
  done
}
# readings CLUSTER "KEY PERCENT AT RESET [WINDOW]"...
readings() {
  local cluster=$1; shift
  python3 - "$DIRECTOR_STATE/fake-$cluster.json" "$@" <<'EOF'
import json, sys
out = []
for row in sys.argv[2:]:
    f = row.split()
    out.append({"cluster": "x", "account": "claude default ambient /h/" + f[0], "window": f[4] if len(f) > 4 else "seven_day",
                "used_percent": int(f[1]), "at": f[2], "resets_at": f[3], "session": "s", "source": "statusline"})
json.dump(out, open(sys.argv[1], "w"))
EOF
}
render() { DWS_NOW="$NOW" "$DWS" status-page >"$1" 2>"$1.err" || true; }

W=2026-11-15T00:00:00Z # the week that ends Sunday 01:00 local
DAY=2026-11-11T10:00:00Z # 25 hours before NEWEST
NEWEST=2026-11-12T11:00:00.123456Z

# --- both paces and the advice ------------------------------------------------------------------
fresh paces
account low-1 acct-low; account high-1 acct-high; account split-1 acct-split
readings local "acct-low 20 $DAY $W" "acct-low 30 $NEWEST $W" "acct-low 99 $NEWEST $W five_hour" \
  "acct-high 55 $DAY $W" "acct-high 80 $NEWEST $W" "acct-split 58 $DAY $W" "acct-split 60 $NEWEST $W"
out="$root/paces.md"; render "$out"
exact "both paces under 80: pull work forward" "\`low-1\` 30% used, 64% of week gone. Ends about 47% at average pace, 54% at the last day's pace. Resets Sun 01:00 CET. Read Thu 12:00 CET. Pull waiting work forward." "$out"
exact "both paces over 100: work can move, to the account with room" "\`high-1\` 80% used, 64% of week gone. Ends about 126% at average pace, 141% at the last day's pace. Resets Sun 01:00 CET. Read Thu 12:00 CET. Work can move: reviews and research to \`low-1\` first, then per-token seats; builds in flight stay." "$out"
exact "paces that do not agree: figures and no advice" "\`split-1\` 60% used, 64% of week gone. Ends about 94% at average pace, 65% at the last day's pace. Resets Sun 01:00 CET. Read Thu 12:00 CET." "$out"
has "the section has its heading" "## Weekly quota" "$out"
hasnt "marvel's account key, a path, is not printed" "/h/acct" "$out"
if awk '/^## Weekly quota$/{q=NR} /^## Features$/{f=NR} END{exit !(q && f && q<f)}' "$out"; then ok "the section comes before Features"; else bad "the section comes before Features"; fi
if [[ "$(cat "$DIRECTOR_STATE/marvel-calls")" == "get account-readings --since 168h -o json" ]]; then ok "marvel is asked once, read only"; else bad "marvel is asked once, read only" "$(cat "$DIRECTOR_STATE/marvel-calls")"; fi

fresh noroom
account high-1 acct-high
readings local "acct-high 55 $DAY $W" "acct-high 80 $NEWEST $W"
out="$root/noroom.md"; render "$out"
has "no account with room is said" "Work can move: no other account has room by both paces, so reviews and research go to per-token seats; builds in flight stay." "$out"

# --- one pace only -------------------------------------------------------------------------------
fresh young
account young-1 acct-young; account gap-1 acct-gap
readings local "acct-young 5 $NEWEST 2026-11-19T00:00:00Z" "acct-gap 20 2026-11-09T11:00:00Z $W" "acct-gap 30 $NEWEST $W"
out="$root/young.md"; render "$out"
exact "a week under a day old: average pace only, no advice" "\`young-1\` 5% used, 7% of week gone. Ends about 76% at average pace; no last-day pace (week under a day old). Resets Thu 01:00 CET. Read Thu 12:00 CET." "$out"
exact "no reading from about a day ago: average pace only, no advice" "\`gap-1\` 30% used, 64% of week gone. Ends about 47% at average pace; no last-day pace (no reading from about a day ago). Resets Sun 01:00 CET. Read Thu 12:00 CET." "$out"

# --- old or missing readings are said, never shown as current ------------------------------------
fresh old
account stale-1 acct-stale; account reset-1 acct-reset; account never-1 acct-never
readings local "acct-stale 42 2026-11-12T07:00:00Z $W" "acct-reset 77 2026-11-11T23:00:00Z 2026-11-12T00:00:00Z"
out="$root/old.md"; render "$out"
exact "a reading over two hours old gives no forecast" "\`stale-1\`: last read 42% at Thu 08:00 CET, 5 h ago; no forecast" "$out"
exact "a reading from last week is not carried over" "\`reset-1\`: no reading since the reset" "$out"
exact "an account never read says the same" "\`never-1\`: no reading since the reset" "$out"
hasnt "no zero stands in for a missing reading" "0% used" "$out"
hasnt "last week's figure is not shown" "77%" "$out"

# --- one account seen from two clusters ----------------------------------------------------------
fresh two
account both-1 acct-here second:acct-there
readings local "acct-here 20 $DAY $W"
readings second "acct-there 30 $NEWEST $W"
out="$root/two.md"; render "$out"
has "one line from both clusters' readings" "\`both-1\` 30% used, 64% of week gone. Ends about 47% at average pace, 54% at the last day's pace." "$out"
if [[ "$(grep -c 'both-1' "$out")" == 1 ]]; then ok "the account has one line"; else bad "the account has one line"; fi
has "the second cluster is asked by name" "--cluster second get account-readings --since 168h -o json" "$DIRECTOR_STATE/marvel-calls"

# --- a cluster that does not answer --------------------------------------------------------------
fresh dead
account half-1 acct-here gone:acct-there; account lost-1 gone:acct-lost; account slow-1 slow:acct-slow; account junk-1 junk:acct-junk
readings local "acct-here 30 $NEWEST $W"
: >"$DIRECTOR_STATE/fake-slow.slow"
echo 'not json' >"$DIRECTOR_STATE/fake-junk.json"
out="$root/dead.md"; started=$SECONDS; render "$out"; took=$((SECONDS - started))
has "a forecast from what answered, and the silent cluster named" "Resets Sun 01:00 CET. Read Thu 12:00 CET. (gone not reached)" "$out"
exact "a cluster that fails is said" "\`lost-1\`: gone not reached" "$out"
exact "a cluster that hangs is said" "\`slow-1\`: slow not reached" "$out"
exact "an unreadable answer is said" "\`junk-1\`: junk not reached" "$out"
has "the page still has its features" "## Features" "$out"
if (( took < 20 )); then ok "a hung cluster holds the page only a few seconds (${took}s)"; else bad "a hung cluster holds the page only a few seconds" "${took}s"; fi

fresh nohost
account host-1 acct-here
out="$root/nohost.md"; render "$out"
exact "this host's own daemon not answering is said" "\`host-1\`: this host not reached" "$out"

fresh noprogram
account host-1 acct-here
out="$root/noprogram.md"; DIRECTOR_MARVEL="$root/none" render "$out"
exact "no marvel program reads as not reached" "\`host-1\`: this host not reached" "$out"

# --- a reading that cannot be trusted ------------------------------------------------------------
fresh twice
account amb-1 acct-am
readings local "acct-am1 20 $DAY $W" "acct-am2 80 $NEWEST $W"
out="$root/amb.md"; render "$out"
exact "a match that fits two accounts gives no forecast" "\`amb-1\`: the match in forecast.toml fits more than one account; no forecast" "$out"
hasnt "and neither key is printed" "/h/acct" "$out"

fresh future
account near-1 acct-near; account far-1 acct-far
readings local "acct-near 30 2026-11-12T12:05:00Z $W" "acct-far 30 2026-11-12T12:06:00Z $W"
out="$root/future.md"; render "$out"
has "a reading five minutes ahead of the page's clock still counts" "\`near-1\` 30% used" "$out"
exact "a reading further ahead gives no forecast" "\`far-1\`: the last reading has a time in the future; no forecast" "$out"

fresh same
account dup-1 acct-one; account dup-1 acct-two
readings local "acct-one 20 $NEWEST $W" "acct-two 30 $NEWEST $W"
out="$root/same.md"; render "$out"
exact "the same id twice is a settings file that is not read" "not read: forecast.toml" "$out"
hasnt "and gives no line for it" "dup-1" "$out"

# --- a fall in the percent used ------------------------------------------------------------------
fresh fell
account fell-1 acct-fell; account dip-1 acct-dip
readings local "acct-fell 80 $DAY $W" "acct-fell 0 2026-11-11T15:00:00Z $W" "acct-fell 30 $NEWEST $W" \
  "acct-dip 20 $DAY $W" "acct-dip 19 2026-11-11T15:00:00Z $W" "acct-dip 30 $NEWEST $W"
out="$root/fell.md"; render "$out"
exact "a fall in the percent used gives no last-day pace and no advice" "\`fell-1\` 30% used, 64% of week gone. Ends about 47% at average pace; no last-day pace (percent used fell). Resets Sun 01:00 CET. Read Thu 12:00 CET." "$out"
exact "a fall of one point changes nothing" "\`dip-1\` 30% used, 64% of week gone. Ends about 47% at average pace, 54% at the last day's pace. Resets Sun 01:00 CET. Read Thu 12:00 CET. Pull waiting work forward." "$out"

# --- the settings file ----------------------------------------------------------------------------
fresh absent
out="$root/absent.md"; render "$out"
hasnt "with no settings file there is no section" "Weekly quota" "$out"
if [[ ! -s "$DIRECTOR_STATE/marvel-calls" ]]; then ok "and marvel is not asked"; else bad "and marvel is not asked"; fi

for name in broken badid nosource; do
  fresh "$name"
  case $name in
    broken)   echo '[[account' >"$DIRECTOR_STATE/forecast.toml" ;;
    badid)    account 'two words' acct-here ;;
    nosource) printf '[[account]]\nid = "n-1"\n' >"$DIRECTOR_STATE/forecast.toml" ;;
  esac
  out="$root/$name.md"; render "$out"
  exact "a settings file that is $name is said, and the page goes out" "not read: forecast.toml" "$out"
  has "the page is whole with a $name settings file" "## Features" "$out"
done

echo "$pass passed, $fail failed"
(( fail == 0 ))
