#!/usr/bin/env bash
# Prove the phone alert line of `dws status-page`: it shows only with a setting in the operating
# profile, reads a scheduled role from a stand-in marvel, and never copies what marvel said.
# All names are made up.
#
# Usage: skills/director/scripts/verify-dws-phone-alert.sh   Exit nonzero on any miss.
set -euo pipefail
export DIRECTOR_PAGE_NAMESPACE_TEST=1 GH=/usr/bin/false DWS_TEST_CLOCK=1 DWS_NO_RERENDER=1 PYTHONDONTWRITEBYTECODE=1
unset DIRECTOR_PROFILE DIRECTOR_TZ

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
DWS="${DWS:-$here/dws}"
pass=0; fail=0
ok()  { echo "PASS $1"; pass=$((pass+1)); }
bad() { echo "FAIL $1${2:+ -- $2}"; fail=$((fail+1)); }
has()  { if grep -qF -- "$2" "$3"; then ok "$1"; else bad "$1" "no line with: $2"; fi; }
hasnt() { if [[ -s "$3" ]] && ! grep -qF -- "$2" "$3"; then ok "$1"; else bad "$1" "empty page, or it holds: $2"; fi; }
line() { { grep -nF -- "$1" "$2" || true; } | head -1 | cut -d: -f1; }
before() { local a b; a="$(line "$2" "$4")"; b="$(line "$3" "$4")"
  if [[ -n "$a" && -n "$b" && $a -lt $b ]]; then ok "$1"; else bad "$1" "'$2' at ${a:-none}, '$3' at ${b:-none}"; fi; }

root="$(mktemp -d)"
trap 'rm -rf "$root"' EXIT
export HOME="$root/home"; mkdir -p "$HOME"
NOW=2026-11-12T12:00:00Z
at() { local t=$1; shift; DWS_NOW="$t" "$@"; }
# A fake director-mcp: prints $DIRECTOR_STATE/fake-questions.json, or fails when there is none.
cat >"$root/director-mcp" <<'EOF'
#!/usr/bin/env bash
[[ "$*" == "questions list --json" && -f "$DIRECTOR_STATE/fake-questions.json" ]] || { echo "usage" >&2; exit 2; }
cat "$DIRECTOR_STATE/fake-questions.json"
EOF
chmod +x "$root/director-mcp"
export DIRECTOR_MCP="$root/director-mcp"
questions() { printf '{"waiting_on_operator":%s,"imported_not_checked":%s,"unreadable_lines":0}\n' "$1" "$2" >"$DIRECTOR_STATE/fake-questions.json"; : >>"$DIRECTOR_STATE/questions.jsonl"; }
render() { local out=$1; at "$NOW" "$DWS" status-page >"$out" 2>"$out.err" || true; }
fresh() { export DIRECTOR_STATE="$root/$1"; mkdir -p "$DIRECTOR_STATE/desk" "$DIRECTOR_STATE/card-ingest"
  printf '%s\n' 'schema_version = 1' 'time_zone = "Europe/Paris"' >"$DIRECTOR_STATE/operating-profile.toml"; }

# card ID QUESTION: one card as card-ingest leaves it (a cards.jsonl line naming a batch that holds the text).
card() {
  python3 - "$DIRECTOR_STATE" "$1" "$2" <<'EOF'
import json, sys
state, cid, q = sys.argv[1:]
data = {"title": q, "question": q, "rec": "Take Option 1, the small one.", "expiry": "2026-11-20", "opened": "2026-11-10T08:00:00Z"}
json.dump({"writes": [{"op": "set", "doc_id": cid, "data": data}]}, open(f"{state}/card-ingest/{cid}.json", "w"))
open(f"{state}/desk/cards.jsonl", "a").write(json.dumps({"at": "2026-11-10T08:00:00Z", "slug": cid, "op": "set", "batch": f"{cid}.json"}) + "\n")
EOF
}
snapshot() { printf '{"read_at":"%s","open":%s}\n' "$1" "$2" >"$DIRECTOR_STATE/desk-snapshot.json"; }

# whole NAME LINE PAGE: LINE is a line of the page by itself. clean NAME LINE PAGE: the page has the
# alert line and nothing marvel said that could be secret.
whole() { if grep -qxF -- "$2" "$3"; then ok "$1"; else bad "$1" "no whole line: $2"; fi; }
clean() { if grep -qF -- "$2" "$3" && ! grep -qF -- "secret-topic-value" "$3"; then ok "$1"; else bad "$1" "no alert line, or a copied value"; fi; }
# --- the phone alert line: only with a setting, read from marvel on another cluster -------------
mkdir -p "$root/bin"
cat >"$root/bin/marvel" <<'EOF'
#!/usr/bin/env bash
echo "$*" >>"$DIRECTOR_STATE/marvel.calls"
[[ -f "$DIRECTOR_STATE/marvel.out" ]] || { echo "dial tcp: no route to host secret-topic-value" >&2; exit 1; }
cat "$DIRECTOR_STATE/marvel.out"
EOF
chmod +x "$root/bin/marvel"
PATH="$root/bin:$PATH"
alert_state() { fresh "$1"; snapshot 2026-11-12T11:00:00Z '[]'; questions '[]' '[]'; }
alert_set() { printf '\n[phone_alert]\ncluster = "east"\nteam = "home/night"\nrole = "pager"\n' >>"$DIRECTOR_STATE/operating-profile.toml"; }
# answer STALE LAST_SUCCESS "outcome@ended" ... (newest first)
answer() { python3 - "$DIRECTOR_STATE/marvel.out" "$@" <<'EOF'
import json, sys
out, stale, last, *runs = sys.argv[1:]
entry = {"role": "pager", "stale": stale == "stale", "runs": [
    {"outcome": r.split("@")[0], "due_at": r.split("@")[1], "ended_at": r.split("@")[1],
     "result": "secret-topic-value"} for r in runs]}
if last:
    entry["last_succeeded_at"] = last
body = json.dumps({"Admission": {}, "Schedules": [{"role": "other", "stale": True, "runs": []}, entry]}, indent=2)
open(out, "w").write("team home/night\n" + body + "\ntrailing text\n")
EOF
}

alert_state alert-none
P="$root/alert-none.md"; render "$P"
hasnt "no setting, no phone alert line" "Phone alert" "$P"
if [[ -e "$DIRECTOR_STATE/marvel.calls" ]]; then bad "no setting, no marvel call" "marvel was called"; else ok "no setting, no marvel call"; fi

alert_state alert-ok; alert_set
answer fine 2026-11-12T11:55:00Z succeeded@2026-11-12T11:55:00Z
P="$root/alert-ok.md"; render "$P"
whole "a good run reads as working" "Phone alert: working, last run 2026-11-12 12:55 CET" "$P"
has "the call names the cluster and team" "--cluster east describe team home/night" "$DIRECTOR_STATE/marvel.calls"
clean "nothing from a good answer is copied" "Phone alert: working" "$P"

alert_state alert-failing; alert_set
answer stale 2026-11-12T11:40:00Z failed@2026-11-12T11:55:00Z failed@2026-11-12T11:50:00Z succeeded@2026-11-12T11:40:00Z
P="$root/alert-failing.md"; render "$P"
whole "a failed last run reads as failing and gives the last good run" "Phone alert: failing, last good run 2026-11-12 12:40 CET" "$P"
clean "nothing from a failing answer is copied" "Phone alert: failing" "$P"

alert_state alert-long; alert_set
answer fine "" failed@2026-11-12T11:55:00Z failed@2026-11-12T11:50:00Z
P="$root/alert-long.md"; render "$P"
whole "with no success on record failing says so" "Phone alert: failing, no good run recorded" "$P"

# marvel keeps three failed and three good runs, so the oldest failure it lists is not the first one
alert_state alert-kept; alert_set
answer stale 2026-11-12T09:00:00Z failed@2026-11-12T11:55:00Z failed@2026-11-12T11:50:00Z failed@2026-11-12T11:45:00Z succeeded@2026-11-12T09:00:00Z succeeded@2026-11-12T08:55:00Z
P="$root/alert-kept.md"; render "$P"
whole "three failures above older successes give no start of the failing" "Phone alert: failing, last good run 2026-11-12 10:00 CET" "$P"

# a cancelled run takes a failed run's place in what marvel keeps, so it can hide a failure
alert_state alert-cancelled; alert_set
answer fine 2026-11-12T11:40:00Z cancelled@2026-11-12T11:55:00Z cancelled@2026-11-12T11:50:00Z cancelled@2026-11-12T11:45:00Z succeeded@2026-11-12T11:40:00Z
P="$root/alert-cancelled.md"; render "$P"
whole "a success under three cancelled runs is not working" "Phone alert: not known" "$P"

alert_state alert-old; alert_set
answer fine 2026-11-11T10:00:00Z succeeded@2026-11-11T10:00:00Z
P="$root/alert-old.md"; render "$P"
whole "a good run more than a day old reads as stale" "Phone alert: stale, last good run 2026-11-11 11:00 CET" "$P"

alert_state alert-future; alert_set
answer fine 2026-11-12T13:00:00Z succeeded@2026-11-12T13:00:00Z
P="$root/alert-future.md"; render "$P"
whole "a good run in the future reads as not known" "Phone alert: not known" "$P"

# the two hosts' clocks differ a little: a run up to five minutes ahead of the page still counts
alert_state alert-ahead; alert_set
answer fine 2026-11-12T12:05:00Z succeeded@2026-11-12T12:05:00Z
P="$root/alert-ahead.md"; render "$P"
whole "a run five minutes ahead of the page is working" "Phone alert: working, last run 2026-11-12 13:05 CET" "$P"

alert_state alert-too-far; alert_set
answer fine 2026-11-12T12:05:01Z succeeded@2026-11-12T12:05:01Z
P="$root/alert-too-far.md"; render "$P"
whole "a run more than five minutes ahead is not known" "Phone alert: not known" "$P"

# the order is what the failing and working rules read, so runs out of order are not trusted
alert_state alert-order; alert_set
answer fine 2026-11-12T11:55:00Z succeeded@2026-11-12T11:50:00Z failed@2026-11-12T11:55:00Z
P="$root/alert-order.md"; render "$P"
whole "runs that are not newest first are not known" "Phone alert: not known" "$P"

alert_state alert-equal; alert_set
answer fine 2026-11-12T11:55:00Z succeeded@2026-11-12T11:55:00Z succeeded@2026-11-12T11:55:00Z
P="$root/alert-equal.md"; render "$P"
whole "two runs that ended at the same time are in order" "Phone alert: working, last run 2026-11-12 12:55 CET" "$P"

# odd NAME JSON: a reply whose Schedules are JSON reads as not known.
odd() { alert_state "$1"; alert_set
  printf 'team home/night\n{"Schedules": %s}\n' "$2" >"$DIRECTOR_STATE/marvel.out"
  P="$root/$1.md"; render "$P"; whole "$3 reads as not known" "Phone alert: not known" "$P"; }
good='{"outcome":"succeeded","ended_at":"2026-11-12T11:55:00Z"}'
row="{\"role\":\"pager\",\"stale\":false,\"runs\":[$good]}"
odd alert-two "[$row,$row]" "two rows with the role's name"
odd alert-nostale "[{\"role\":\"pager\",\"runs\":[$good]}]" "a row with no stale value"
odd alert-textstale "[{\"role\":\"pager\",\"stale\":\"\",\"runs\":[$good]}]" "a stale value that is not true or false"
odd alert-outcome "[{\"role\":\"pager\",\"stale\":false,\"runs\":[{\"outcome\":\"skipped\",\"ended_at\":\"2026-11-12T11:58:00Z\"},$good]}]" "an outcome that is not known"

# wrong NAME TABLE-LINE...: a wrong [phone_alert] table is refused, on the page and by the check.
wrong() { local name=$1; shift; alert_state "$name"
  printf '%s\n' '' '[phone_alert]' "$@" >>"$DIRECTOR_STATE/operating-profile.toml"
  answer fine 2026-11-12T11:55:00Z succeeded@2026-11-12T11:55:00Z
  P="$root/$name.md"; render "$P"
  whole "$name: the page says not known" "Phone alert: not known" "$P"
  if [[ -e "$DIRECTOR_STATE/marvel.calls" ]]; then bad "$name: no marvel call" "marvel was called"; else ok "$name: no marvel call"; fi
  if "$here/director-profile" check "$DIRECTOR_STATE/operating-profile.toml" >"$root/check.out" 2>&1; then bad "$name: the check refuses it" "accepted"; else ok "$name: the check refuses it"; fi; }
wrong no-role 'cluster = "east"' 'team = "home/night"'
wrong bare-team 'cluster = "east"' 'team = "night"' 'role = "pager"'
wrong option-like 'cluster = "--socket"' 'team = "home/night"' 'role = "pager"'

# a python3 older than 3.11 cannot read the profile: the line must say so, not vanish
PY="$(command -v python3)"
old_render() { at "$NOW" env PATH="$PATH" "$PY" -c 'import runpy, sys; sys.version_info = (3, 9, 6, "final", 0); sys.argv = sys.argv[1:]; runpy.run_path(sys.argv[0], run_name="__main__")' "$DWS" status-page >"$1" 2>"$1.err" || true; }
alert_state alert-oldpy; alert_set
answer fine 2026-11-12T11:55:00Z succeeded@2026-11-12T11:55:00Z
P="$root/alert-oldpy.md"; old_render "$P"
whole "an old python3 reads as not known" "Phone alert: not known" "$P"
rm -f "$DIRECTOR_STATE/operating-profile.toml"
P="$root/alert-oldpy-none.md"; old_render "$P"
hasnt "an old python3 with no profile adds no line" "Phone alert" "$P"

alert_state alert-toml; alert_set; printf 'broken = \n' >>"$DIRECTOR_STATE/operating-profile.toml"
P="$root/alert-toml.md"; render "$P"
whole "a profile with the table that is not TOML reads as not known" "Phone alert: not known" "$P"

alert_state alert-toml-none; printf 'schema_version = \n' >"$DIRECTOR_STATE/operating-profile.toml"
P="$root/alert-toml-none.md"; render "$P"
hasnt "a profile with no table that is not TOML adds no line" "Phone alert" "$P"

alert_state alert-oldpy-table-none
P="$root/alert-oldpy-table-none.md"; old_render "$P"
hasnt "an old python3 with a profile and no table adds no line" "Phone alert" "$P"

# a profile that may be there and cannot be looked at is not "no profile"
alert_state alert-shut; alert_set
mkdir "$root/shut"; cp "$DIRECTOR_STATE/operating-profile.toml" "$root/shut/profile.toml"; chmod 000 "$root/shut"
P="$root/alert-shut.md"; DIRECTOR_PROFILE="$root/shut/profile.toml" render "$P"
chmod 700 "$root/shut"
whole "a profile folder that cannot be read is not known" "Phone alert: not known" "$P"

alert_state alert-stale; alert_set
answer stale 2026-11-12T08:00:00Z succeeded@2026-11-12T08:00:00Z
P="$root/alert-stale.md"; render "$P"
whole "marvel's stale reads as stale" "Phone alert: stale, last good run 2026-11-12 09:00 CET" "$P"
clean "nothing from a stale answer is copied" "Phone alert: stale" "$P"

alert_state alert-gone; alert_set
P="$root/alert-gone.md"; render "$P"
has "an unreachable cluster reads as not known" "Phone alert: not known" "$P"
hasnt "an unreachable cluster is never failing" "failing" "$P"
clean "the error text is not copied" "Phone alert: not known" "$P"
has "the page is still whole" "## Features" "$P"

alert_state alert-junk; alert_set
printf 'team home/night\n"Schedules": [ {broken secret-topic-value\n' >"$DIRECTOR_STATE/marvel.out"
P="$root/alert-junk.md"; render "$P"
has "an answer that cannot be read is not known" "Phone alert: not known" "$P"
clean "nothing from an unreadable answer is copied" "Phone alert: not known" "$P"

alert_state alert-check; alert_set
if "$here/director-profile" check "$DIRECTOR_STATE/operating-profile.toml" >"$root/check.out" 2>&1; then ok "the profile check accepts the setting"; else bad "the profile check accepts the setting" "$(head -3 "$root/check.out")"; fi

echo "dws phone alert: $pass passed, $fail failed"
[[ "$fail" -eq 0 ]]
