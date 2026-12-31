#!/usr/bin/env bash
# Prove `dws status-page`: one GitHub Markdown page, open decisions first, then one entry for each
# feature in $DIRECTOR_STATE/features.toml. Decisions due within two days come first. Open decisions come from `director-mcp questions list`
# (a fake here), then from Desk cards while the snapshot is fresh. It reads only; a source that cannot
# be read says so.
# All names are made up.
#
# Usage: skills/director/scripts/verify-dws-status-page.sh   Exit nonzero on any miss.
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
  python3 - "$DIRECTOR_STATE" "$@" <<'EOF'
import json, sys
state, cid, q = sys.argv[1:4]
data = {"title": q, "question": q, "rec": "Take Option 1, the small one.", "expiry": sys.argv[4] if len(sys.argv) > 4 else "2026-11-13", "opened": "2026-11-10T08:00:00Z"}
json.dump({"writes": [{"op": "set", "doc_id": cid, "data": data}]}, open(f"{state}/card-ingest/{cid}.json", "w"))
open(f"{state}/desk/cards.jsonl", "a").write(json.dumps({"at": "2026-11-10T08:00:00Z", "slug": cid, "op": "set", "batch": f"{cid}.json"}) + "\n")
EOF
}
snapshot() { printf '{"read_at":"%s","open":%s}\n' "$1" "$2" >"$DIRECTOR_STATE/desk-snapshot.json"; }

# --- a full fixture ------------------------------------------------------------------------------
fresh full
card c-open "Should the upload retry by itself?"
card c-loose "Which colour for the badge?"
card c-shut "An old settled question?"
snapshot 2026-11-12T11:00:00Z '["c-open","c-loose","c-bare"]'
questions '[{"q":"Q-4","state":"open","text":"Ship the sync on Friday?","options":["ship","wait"],"recommend":"wait","valid_until":"2026-11-14","project":"photo app","feature":"offline upload","if_nothing":"the release waits"},{"q":"Q-5","state":"open","text":"Keep the old icons?","valid_until":"2026-11-12"}]' '[{"q":"Q-2","state":"open","text":"An imported one?","unchecked":true}]'
at 2026-11-11T09:00:00Z "$DWS" open offline-upload --title 'offline upload' --owner mobile --stage building \
  --next "test on a slow network" --link ask:c-open 'pr:example/app#12' >/dev/null
at 2026-11-12T10:00:00Z "$DWS" open album-search --title 'album search' --owner web --stage designed --next "write the query" >/dev/null
cat >"$DIRECTOR_STATE/features.toml" <<'EOF'
[[feature]]
project = "photo app"
name = "offline upload"
team = "mobile"
host = "laptop-1"
finish = "a photo taken offline appears in the album without a tap"
links = ["ws:offline-upload", "pr:example/app#12"]

[[feature]]
project = "photo app"
name = "album search"
team = "web"
finish = "a search by date finds the album"
links = ["ws:album-search"]

[[feature]]
project = "photo app"
name = "print order"
team = "shop"
state = "waiting on a supplier"
next = "ask @someone about <paper> sizes"
finish = "an order reaches the printer"

[[feature]]
project = "photo app"
name = "old importer"
team = "web"
state = "finished (as of 2026-10-30)"
finish = "the old files are imported"

[[feature]]
project = "photo app"
name = "half described"

[[feature]]
project = "photo app"
name = "face tags"
team = "web"
state = "building it (as of 2026-11-01)"
finish = "a face can be named once"
links = ["pr:example/app#31", "ws:no-such-row"]
EOF
(cd "$DIRECTOR_STATE" && find . -type f -exec shasum {} + | LC_ALL=C sort) >"$root/before"
P="$root/full.md"; render "$P"
(cd "$DIRECTOR_STATE" && find . -type f -exec shasum {} + | LC_ALL=C sort) >"$root/after"

before "decisions come before features" "## Waiting for you" "## Features" "$P"
has "both counts are stated" "Features in progress: 5. Recorded decisions waiting: 6." "$P"
has "an open card shows its question" "Should the upload retry by itself?" "$P"
has "an open card shows the recommendation" "Recommendation: Take Option 1, the small one." "$P"
has "doing nothing is stated" "If you do nothing: nothing happens on its own; the recommendation is to be re-checked by 2026-11-13." "$P"
has "an open card says since when, in local time" "Waiting since: 2026-11-10 09:00 CET" "$P"
has "a card is tied to its feature through the row's ask link" "### photo app / offline upload: Should the upload retry by itself?" "$P"
has "a card with no feature says so" "### project not recorded: Which colour for the badge?" "$P"
has "an open card with no text on disk is listed" "c-bare: text not recorded here" "$P"
has "a recorded question leads with project and feature" "### photo app / offline upload: Ship the sync on Friday?" "$P"
has "its options are listed" "Options: ship; wait" "$P"
has "its recommendation is shown" "Recommendation: wait" "$P"
has "what happens with no answer is shown when recorded" "If you do nothing: the release waits" "$P"
has "a question without the fields says not recorded" "If you do nothing: not recorded" "$P"
has "an imported question is marked unchecked" "Q-2, imported and not checked since" "$P"
before "a card due sooner comes before a question due later" "Should the upload retry by itself?" "Ship the sync on Friday?" "$P"
hasnt "a card that is not open is left out" "An old settled question?" "$P"
has "state comes from the linked row" "State: building" "$P"
has "team and host are shown" "Team: mobile on laptop-1" "$P"
has "next step comes from the linked row" "Next: test on a slow network" "$P"
has "last movement comes from the linked row" "Last moved: 2026-11-11 10:00 CET" "$P"
has "the finish line is shown" "Done when: a photo taken offline appears in the album without a tap" "$P"
if grep -qxF "pr:example/app#$(printf '\342\200\213')12" "$P"; then ok "an unobserved pr link is printed alone"; else bad "an unobserved pr link is printed alone"; fi
before "newest movement comes first" "Done when: a search by date finds the album" "Done when: a photo taken offline appears" "$P"
before "finished features are folded" "<summary>Finished (1)</summary>" "### photo app / old importer" "$P"
has "a missing required field is not settled yet" "Not settled yet: team, finish" "$P"
has "unsettled rows are counted in one line" "1 feature has fields not settled yet." "$P"
has "a typed state with its date is printed as written" "State: building it (as of 2026-11-01)" "$P"
hasnt "a dated typed state gets no date note" "(as of 2026-11-01) (typed" "$P"
has "a typed state with no date says so" "State: waiting on a supplier (typed, date unknown)" "$P"
has "a typed finished state with a date still folds" "Features in progress: 5." "$P"
has "a question and its card both listed is said on the page" "A question and its card can both be listed." "$P"
has "a ws link with no row says so" "ws:no-such-row: not found in the ledger" "$P"
has "a mention cannot notify anyone" "ask @$(printf '\342\200\213')someone about &lt;paper&gt; sizes" "$P"
if head -1 "$P" | grep -qF "Checked at 2026-11-12 13:00 CET. If that is more than two hours ago, this page has stopped."
then ok "the first line says when it was checked and when to distrust it"
else bad "the first line says when it was checked and when to distrust it" "$(head -1 "$P")"; fi
if cmp -s "$root/before" "$root/after"; then ok "it reads only"; else bad "it reads only" "$(diff "$root/before" "$root/after" || true)"; fi

at "$NOW" "$DWS" status-page --out "$root/out.md" >"$root/out.stdout" 2>/dev/null || true
if [[ -s "$root/out.md" ]] && cmp -s "$root/out.md" "$P" && [[ ! -s "$root/out.stdout" ]]; then ok "--out writes the same page to the file"
else bad "--out writes the same page to the file"; fi

# --- sources that cannot be read, and a stale one -------------------------------------------------
fresh broken
printf 'not = [toml\n' >"$DIRECTOR_STATE/features.toml"
P="$root/broken.md"; render "$P"
has "an unreadable feature list says so" "not read: features.toml" "$P"
has "a missing Desk snapshot says so" "not read: desk-snapshot.json" "$P"
has "an unreadable question record says so" "not read: director-mcp questions list" "$P"
has "counts are unknown, not zero" "Features in progress: not read. Recorded decisions waiting: not read." "$P"
hasnt "nothing is called none" "None." "$P"

fresh stale
card c-open "Should the upload retry by itself?"
snapshot 2026-11-09T11:00:00Z '["c-open"]'
questions '[]' '[]'
: >"$DIRECTOR_STATE/features.toml"
P="$root/stale.md"; render "$P"
has "an old snapshot gets one line" "Decision Desk not read since 2026-11-09 12:00 CET." "$P"
hasnt "no old card is listed as open" "Should the upload retry by itself?" "$P"
hasnt "one kind alone gets no note about both" "can both be listed" "$P"
has "the count says it is a floor" "Features in progress: 0. Recorded decisions waiting: at least 0." "$P"

# --- source text stays text -----------------------------------------------------------------------
Z="$(printf '\342\200\213')"
fresh markup
snapshot 2026-11-12T11:00:00Z '[]'
: >"$DIRECTOR_STATE/features.toml"
questions '[{"q":"Q-7","state":"open","text":"see [here](https://example.test/a) ![p](x.png) www.example.test #12 example/app#3 GH-4 *bold* _it_ `run`","at":"[t](https://example.test/t)","valid_until":"2026-11-12"}]' '[]'
P="$root/markup.md"; render "$P"
has "a link and an image are not live" '\[here\](https:'"$Z"'//example.test/a) !\[p\](x.png)' "$P"
has "a bare address is not live" "www$Z.example.test" "$P"
has "an issue number is not live" "#${Z}12 example/app#${Z}3 GH$Z-4" "$P"
has "emphasis and code marks are not live" '\*bold\* \_it\_ \`run\`' "$P"
has "a time in the list output is not used, the record holds it" "Waiting since: not recorded" "$P"

questions '[{"q":"Q-8","state":"open","text":"cost $x$ or $5"}]' '[]'
P="$root/math.md"; render "$P"
has "a dollar sign cannot start math" 'cost <span>$</span>x<span>$</span> or <span>$</span>5' "$P"
questions '[{"q":"Q-9","state":"open","text":"\ud800"}]' '[]'
at "$NOW" "$DWS" status-page --out "$DIRECTOR_STATE/lone.md" >/dev/null 2>&1 || true
if [[ -z "$(find "$DIRECTOR_STATE" -maxdepth 1 -name '.status-page.*')" ]]; then ok "text that cannot be written leaves no temporary file"
else bad "text that cannot be written leaves no temporary file"; fi

# --- a ledger read in part leaves the features count uncertain -------------------------------------
NOTE="(the workstream ledger was not read in full, so a feature may be on the wrong side)"
fresh noledger
printf '[[feature]]\nproject = "p"\nname = "n"\nteam = "t"\nfinish = "f"\n' >"$DIRECTOR_STATE/features.toml"
P="$root/noledger.md"; render "$P"
has "with no ledger the features count says so" "Features in progress: 1 $NOTE." "$P"
echo 'torn' >"$DIRECTOR_STATE/workstreams.jsonl"
P="$root/tornledger.md"; render "$P"
has "with a torn ledger the features count says so" "Features in progress: 1 $NOTE." "$P"

# --- a source that fails is named, never read as empty ---------------------------------------------
fresh empty
snapshot 2026-11-12T11:00:00Z '[]'
printf '[[featrue]]\nname = "x"\n' >"$DIRECTOR_STATE/features.toml"
printf '{"waiting_on_operator":null,"imported_not_checked":null}\n' >"$DIRECTOR_STATE/fake-questions.json"
P="$root/empty.md"; render "$P"
has "a missing ledger is named" "not read: the workstream ledger" "$P"
has "a missing question file is named" "not read: questions.jsonl" "$P"
has "a key the feature list does not define is named" "not read: features.toml has an unknown key" "$P"
has "with those unread, counts are floors or unknown" "Features in progress: at least 0. Recorded decisions waiting: at least 0." "$P"
hasnt "and no section says none" "None." "$P"

fresh partial
snapshot 2026-11-12T11:00:00Z '[]'
: >"$DIRECTOR_STATE/features.toml"
: >"$DIRECTOR_STATE/questions.jsonl"
printf '{"waiting_on_operator":[],"imported_not_checked":[{"q":"Q-1","text":"ask 1"}],"unreadable_lines":1,"unknown_rows":2,"imported_other_rows":3}\n' >"$DIRECTOR_STATE/fake-questions.json"
P="$root/partial.md"; render "$P"
has "with unread question lines the count is a floor" "Recorded decisions waiting: at least 1." "$P"
has "unknown rows are named" "not read: 2 unknown rows in the question record" "$P"
has "and the other rows are counted" "3 imported rows in the question record have not been checked." "$P"

fresh cards
card c-a "First?"
card c-b "Second?"
printf 'not json' >"$DIRECTOR_STATE/card-ingest/c-b.json"
echo 'torn' >>"$DIRECTOR_STATE/desk/cards.jsonl"
snapshot 2026-11-12T11:00:00Z '["c-a","c-b"]'
questions '[]' '[]'
P="$root/cards.md"; render "$P"
has "an unreadable card batch is named" "not read: card-ingest/c-b.json" "$P"
has "a torn card line is counted" "not read: 1 unreadable lines in desk/cards.jsonl" "$P"

# --- a typed done does not hide a linked row that is still building --------------------------------
fresh typed
snapshot 2026-11-12T11:00:00Z '[]'
questions '[]' '[]'
at 2026-11-11T09:00:00Z "$DWS" open badge --title 'badge' --owner web --stage building --next "colour" --link 'pr:example/app#40' >/dev/null
printf '[[feature]]\nproject = "p"\nname = "badge"\nteam = "web"\nfinish = "f"\nstate = "done"\nlinks = ["pr:example/app#40"]\n' >"$DIRECTOR_STATE/features.toml"
P="$root/typed.md"; render "$P"
has "it stays among the features in progress" "Features in progress: 1." "$P"

mkdir "$DIRECTOR_STATE/adir"
at "$NOW" "$DWS" status-page --out "$DIRECTOR_STATE/adir" >/dev/null 2>&1 || true
if [[ -z "$(find "$DIRECTOR_STATE" -maxdepth 1 -name '.status-page.*')" ]]; then ok "a failed --out leaves no temporary file"
else bad "a failed --out leaves no temporary file"; fi

# A stop just after the rename: the temporary file is gone, and the first error is the one told.
PYTHONDONTWRITEBYTECODE=1 DWS_NOW="$NOW" python3 - "$DWS" "$DIRECTOR_STATE/stopped.md" >"$root/stop.out" 2>&1 <<'EOF' || true
import os, runpy, sys
real = os.replace
def stop(a, b):
    real(a, b)
    raise RuntimeError("stopped after the rename")
os.replace = stop
dws, out = sys.argv[1:]
sys.argv = [dws, "status-page", "--out", out]
runpy.run_path(dws, run_name="__main__")
EOF
if grep -qF "stopped after the rename" "$root/stop.out" && ! grep -qF FileNotFoundError "$root/stop.out"; then ok "a stop after the rename keeps its own error"
else bad "a stop after the rename keeps its own error" "$(tail -n 3 "$root/stop.out")"; fi

# --- what moved in the last day is shown, the rest is folded --------------------------------------
forty() { local i; : >"$DIRECTOR_STATE/features.toml"
  for i in $(seq 1 40); do printf '[[feature]]\nproject = "p"\nname = "f%s"\nteam = "t"\nfinish = "x"\nlinks = ["ws:f%s"]\n' "$i" "$i" >>"$DIRECTOR_STATE/features.toml"; done; }
moved() { at "$1" "$DWS" open "$2" --title "$2" --owner t --stage building --next n >/dev/null; }
shown() { sed -n '/^<details>/q;p' "$1"; }  # what a reader sees before opening a fold
fresh forty; snapshot 2026-11-12T11:00:00Z '[]'; questions '[]' '[]'; forty
for i in 1 2 3; do moved 2026-11-12T10:00:00Z "f$i"; done
moved 2026-11-11T12:00:00Z f4; moved 2026-11-12T12:00:00Z f5; moved 2026-11-10T22:00:00Z f6
P="$root/forty.md"; render "$P"; shown "$P" >"$root/forty.shown"
has "the group that moved says its count" "**Updated today or yesterday (5)**" "$root/forty.shown"
has "the rest is folded with its count" "<summary>No recorded update today or yesterday (35)</summary>" "$P"
has "a move exactly a day old is shown" "### p / f4" "$root/forty.shown"
hasnt "a move older than a day is folded" "### p / f6" "$root/forty.shown"
hasnt "a feature with no recorded move is folded" "### p / f40" "$root/forty.shown"
has "the folded ones are still on the page" "### p / f40" "$P"
has "the total does not change" "Features in progress: 40." "$P"
echo "lines before the first fold, 40 rows with 5 changed: $(grep -c . "$root/forty.shown")"
fresh quiet; snapshot 2026-11-12T11:00:00Z '[]'; questions '[]' '[]'; forty
P="$root/quiet.md"; render "$P"
has "with nothing changed it says so" "No recorded update today or yesterday." "$P"
has "and all are folded" "<summary>No recorded update today or yesterday (40)</summary>" "$P"

# --- with no row, the date a typed state carries decides the group and the order ----------------
typed() { printf '[[feature]]\nproject = "p"\nname = "%s"\nteam = "t"\nfinish = "x"\nstate = "%s"\n' "$1" "$2" >>"$DIRECTOR_STATE/features.toml"; }
folded() { sed -n '/^<details>/,$p' "$1"; }
recent() { if shown "$2" | grep -qxF "### p / $3"; then ok "$1"; else bad "$1" "'$3' is not above the fold"; fi; }
old() { if folded "$2" | grep -qxF "### p / $3"; then ok "$1"; else bad "$1" "'$3' is not folded"; fi; }
quiet_state() { fresh "$1"; snapshot "$2" '[]'; questions '[]' '[]'; : >"$DIRECTOR_STATE/features.toml"; }
quiet_state dated 2026-11-12T11:00:00Z
typed three-days "building (as of 2026-11-09)"
typed two-days "building (as of 2026-11-10)"
typed yesterday "building (as of 2026-11-11)"
typed today "building (as of 2026-11-12)"
typed no-such-day "building (as of 2026-02-30)"
typed words "building (as of soon)"
typed first-year "building (as of 0001-01-01)"
typed day-old "building (as of 2026-11-11T12:00:00Z)"
typed over-a-day "building (as of 2026-11-11T11:59:59Z)"
P="$root/dated.md"; render "$P"
recent "a state dated today is updated in the last day" "$P" today
recent "a state dated yesterday is updated in the last day" "$P" yesterday
recent "a full time exactly a day old is updated in the last day" "$P" day-old
old "a state dated two days ago is folded" "$P" two-days
old "a state dated three days ago is folded" "$P" three-days
recent "a typed time yesterday is updated, over a day ago or not" "$P" over-a-day
old "a date that does not exist counts as no date" "$P" no-such-day
old "text that is not a date counts as no date" "$P" words
old "a very early date does not stop the page" "$P" first-year
before "today comes before yesterday" "### p / today" "### p / yesterday" "$P"
before "two days ago comes before three days ago" "### p / two-days" "### p / three-days" "$P"
before "a dated state comes before an undated one" "### p / three-days" "### p / words" "$P"
has "the group says updated, with its count" "**Updated today or yesterday (4)**" "$P"
has "the fold says no recorded update" "<summary>No recorded update today or yesterday (5)</summary>" "$P"
has "a typed date reads as updated" "Updated: 2026-11-12" "$P"
hasnt "a typed date is never called a move" "Last moved: 2026" "$P"

quiet_state rowwins 2026-11-12T11:00:00Z
at 2026-11-09T09:00:00Z "$DWS" open carried --title carried --owner t --stage building --next n >/dev/null
typed carried "building (as of 2026-11-12)"
printf 'links = ["ws:carried"]\n' >>"$DIRECTOR_STATE/features.toml"
P="$root/rowwins.md"; render "$P"
old "a row that carries the feature wins over a newer typed date" "$P" carried
has "with nothing updated it says so" "No recorded update today or yesterday." "$P"

# 00:30 on the 12th in Paris is still the 11th in UTC.
NOW=2026-11-11T23:30:00Z
quiet_state midnight 2026-11-11T23:00:00Z
typed local-today "building (as of 2026-11-12)"
typed local-yesterday "building (as of 2026-11-11)"
typed local-two-days "building (as of 2026-11-10)"
P="$root/midnight.md"; render "$P"
recent "just after local midnight, the local day is today" "$P" local-today
recent "just after local midnight, yesterday is updated" "$P" local-yesterday
old "a date ends at midnight of the page's zone, not of UTC" "$P" local-two-days
NOW=2026-11-12T12:00:00Z

quiet_state fraction 2026-11-12T11:00:00Z
at 2026-11-11T12:00:00.500Z "$DWS" open half --title half --owner t --stage building --next n >/dev/null
printf '[[feature]]\nproject = "p"\nname = "half"\nteam = "t"\nfinish = "x"\nlinks = ["ws:half"]\n' >"$DIRECTOR_STATE/features.toml"
P="$root/fraction.md"; render "$P"
recent "a stored fraction of a second is compared as a time at the edge" "$P" half

# --- with no row, "Updated" shows the typed day --------------------------
moved_is() { local got; got="$(sed -n "/^### p \/ $2\$/,/^Done when/p" "$3" | grep -E '^(Last moved|Updated):' || true)"
  if [[ "$got" == "$4" ]]; then ok "$1"; else bad "$1" "$got"; fi; }
quiet_state lastmoved 2026-11-12T11:00:00Z
typed by-day "building (as of 2026-11-11)"
typed by-time "building (as of 2026-11-11T23:30:00Z)"
typed bad-day "building (as of 2026-02-30)"
typed later-time "building (as of 2026-11-12T13:00:00Z)"
typed later-day "building (as of 2026-11-13)"
at 2026-11-09T09:00:00Z "$DWS" open carried --title carried --owner t --stage building --next n >/dev/null
typed carried "building (as of 2026-11-12)"
printf 'links = ["ws:carried"]\n' >>"$DIRECTOR_STATE/features.toml"
P="$root/lastmoved.md"; render "$P"
moved_is "a typed day reads as updated" by-day "$P" "Updated: 2026-11-11"
moved_is "a typed time is shown as its day in the page's zone" by-time "$P" "Updated: 2026-11-12"
moved_is "a bad typed date is not recorded" bad-day "$P" "Last moved: not recorded"
for f in later-time later-day; do
  old "a typed time or date in the future is in the second group: $f" "$P" "$f"
  moved_is "and it is no date: $f" "$f" "$P" "Last moved: not recorded"; done
moved_is "with a row, the row's time stays" carried "$P" "Last moved: 2026-11-09 10:00 CET"

# --- a question waits since the time the record holds for it ---------------------------------------
since_is() { local got; got="$(sed -n "/: ask $2\$/,/^\$/p" "$3" | grep -E -m1 '^(Waiting since|Recorded):' || true)"
  if [[ "$got" == "$4" ]]; then ok "$1"; else bad "$1" "$got"; fi; }
quiet_state waits 2026-11-12T11:00:00Z
questions '[{"q":"Q-1","text":"ask 1","valid_until":"2026-11-12"},{"q":"Q-5","text":"ask 5","valid_until":"2026-11-12"},{"q":"Q-6","text":"ask 6","valid_until":"2026-11-12"},{"q":"Q-7","text":"ask 7","valid_until":"2026-11-12"},{"q":"Q-8","text":"ask 8","valid_until":"2026-11-12"},{"q":"Q-9","text":"ask 9","valid_until":"2026-11-12"},{"q":"Q-10","text":"ask 10","valid_until":"2026-11-12"},{"q":"Q-11","text":"ask 11","valid_until":"2026-11-12"}]' '[{"q":"Q-2","text":"ask 2","valid_until":"2026-11-12"},{"q":"Q-3","text":"ask 3","valid_until":"2026-11-12"},{"q":"Q-4","text":"ask 4","valid_until":"2026-11-12"}]'
cat >"$DIRECTOR_STATE/questions.jsonl" <<'EOF'
{"event":"record","q":"Q-1",
[1]
{"event":"record","q":"Q-1","at":"2026-11-10T08:00:00.123456789Z"}
{"event":"revise","q":"Q-1","at":"2026-11-11T08:00:00Z"}
{"event":"record","q":"Q-2","at":"2026-11-12T09:00:00Z","source":"{\"q_id\":\"Q-2\",\"opened_at\":\"2026-11-03T08:00:00Z\"}"}
{"event":"record","q":"Q-3","at":"2026-11-12T09:00:00Z","source":"{\"event\":\"opened\",\"id\":\"Q-3\",\"at\":\"2026-11-04T08:00:00+01:00\"}"}
{"q_id":"Q-4","opened_at":"2026-11-05T08:00:00.5Z"}
{"event":"record","q":"Q-6","at":"soon"}
{"event":"open","q":"Q-7","at":"2026-11-12T09:00:00Z","sent_at":"2026-11-06T08:00:00Z"}
{"event":"record","q":"Q-8","at":"2026-11-07T08:00:00Z","source":"{\"q_id\":\"Q-8\",\"opened_at\":\"2026-11-07T08:00:00Z\"}"}
EOF
for q in 9:'not json' 10:'[1]'; do printf '{"event":"record","q":"Q-%s","at":"2026-11-08T08:00:00Z","source":"%s"}\n' "${q%%:*}" "${q#*:}"; done >>"$DIRECTOR_STATE/questions.jsonl"
python3 -c 'import json; print(json.dumps({"event":"record","q":"Q-11","at":"2026-11-08T08:00:00Z","source":"["*100000}))' >>"$DIRECTOR_STATE/questions.jsonl"
P="$root/waits.md"; render "$P"
since_is "a source that is not JSON keeps the row's own time" 9 "$P" "Recorded: 2026-11-08 09:00 CET"
since_is "a source that is not an object keeps the row's own time" 10 "$P" "Recorded: 2026-11-08 09:00 CET"
since_is "a deeply nested source does not stop the page" 11 "$P" "Recorded: 2026-11-08 09:00 CET"
since_is "a time with a fraction shows as local time" 1 "$P" "Recorded: 2026-11-10 09:00 CET"
since_is "an imported q_id row dates from when it was opened, not imported" 2 "$P" "Waiting since: 2026-11-03 09:00 CET"
since_is "an imported opened row dates from its own time" 3 "$P" "Waiting since: 2026-11-04 08:00 CET"
since_is "a register line kept as it is is read too" 4 "$P" "Waiting since: 2026-11-05 09:00 CET"
since_is "a question with no time is not recorded" 5 "$P" "Waiting since: not recorded"
since_is "a bad time is not recorded" 6 "$P" "Waiting since: not recorded"
since_is "a message's sent time is when it was first asked" 7 "$P" "Waiting since: 2026-11-06 09:00 CET"
since_is "a register time no earlier than the record's own is only recorded" 8 "$P" "Recorded: 2026-11-07 09:00 CET"
has "a torn line does not stop the page" "## Features" "$P"

# --- DIRECTOR_DESK=0 leaves the Desk out, and anything else changes nothing ------------------------
quiet_state desk 2026-11-12T11:00:00Z
card c-open "Should the upload retry by itself?"
snapshot 2026-11-12T11:00:00Z '["c-open"]'
questions '[{"q":"Q-1","text":"ask 1"}]' '[]'
P="$root/desk.md"; render "$P"
for v in 1 no ""; do DIRECTOR_DESK="$v" render "$root/desk-other.md"
  if cmp -s "$P" "$root/desk-other.md"; then ok "DIRECTOR_DESK='$v' changes nothing"; else bad "DIRECTOR_DESK='$v' changes nothing"; fi; done
has "by default the Desk card is listed" "Desk card c-open" "$P"
for when in 2026-11-12T11:00:00Z 2026-11-09T11:00:00Z; do
  snapshot "$when" '["c-open"]'; P="$root/nodesk.md"; DIRECTOR_DESK=0 render "$P"
  hasnt "Desk off, snapshot $when: no Desk line and no card" "Desk" "$P"
  hasnt "Desk off, snapshot $when: no note about both" "can both be listed" "$P"
  has "Desk off, snapshot $when: the count is not a floor" "Recorded decisions waiting: 1." "$P"
done
P="$root/nolist.md"; DIRECTOR_DESK=0 DIRECTOR_MCP=/usr/bin/false render "$P"
has "Desk off and no question list: the count is not read" "Recorded decisions waiting: not read." "$P"

# --- imported rows in neither shape are counted on their own line ------------------
others() { printf '{"waiting_on_operator":[],"imported_not_checked":%s,"unreadable_lines":0,"unknown_rows":%s,"imported_other_rows":%s}\n' "$1" "$2" "$3" >"$DIRECTOR_STATE/fake-questions.json"; P="$root/others.md"; DIRECTOR_DESK=0 render "$P"; }
quiet_state others 2026-11-12T11:00:00Z
: >"$DIRECTOR_STATE/questions.jsonl"
others '[]' 0 3
has "none open: the count is exact" "Recorded decisions waiting: 0." "$P"
has "none open: they have a line of their own" "3 imported rows in the question record have not been checked." "$P"
others '[]' 2 3
has "unknown rows still count, with no zero named" "not read: 2 unknown rows in the question record" "$P"
others '[{"q":"Q-1","text":"ask 1"}]' 0 3
has "one open: the same line" "3 imported rows in the question record have not been checked." "$P"
has "they do not make the count a floor" "Recorded decisions waiting: 1." "$P"
DIRECTOR_IMPORTED_SEEN=2 others '[]' 0 3
has "only rows above the number seen are printed" "1 imported row in the question record has not been checked." "$P"
DIRECTOR_IMPORTED_SEEN=3 others '[]' 0 3
hasnt "seen equal to the count: no line" "imported row" "$P"
DIRECTOR_IMPORTED_SEEN=5 others '[]' 0 3
has "seen above the count counts as 0" "3 imported rows in the question record have not been checked." "$P"
DIRECTOR_IMPORTED_SEEN=2.5 others '[]' 0 3
has "a value that is not a whole number counts as 0" "3 imported rows in the question record have not been checked." "$P"

# --- a row dated after today has no date; another row of the feature still gives one ---------------
quiet_state ahead 2026-11-12T11:00:00Z
for r in only:14 good:11 bad:14; do at "2026-11-${r#*:}T09:00:00Z" "$DWS" open "${r%:*}" --title "${r%:*}" --owner t --stage building --next n >/dev/null; done
printf '[[feature]]\nproject = "p"\nname = "%s"\nteam = "t"\nfinish = "x"\nlinks = [%s]\n' future-only '"ws:only"' future-beside '"ws:good","ws:bad"' >"$DIRECTOR_STATE/features.toml"
P="$root/ahead.md"; render "$P"
old "a row dated after today is not updated today or yesterday" "$P" future-only
moved_is "and its move is not recorded" future-only "$P" "Last moved: not recorded"
recent "beside a future row, the good row dates the feature" "$P" future-beside
moved_is "and the good row's time is shown" future-beside "$P" "Last moved: 2026-11-11 10:00 CET"

# --- State and Next from a named row if any, Last moved from every carrying row, both by parsed time ----------------------
entry_is() { local got; got="$(sed -n "/^### p \/ $2\$/,/^Done when/p" "$3" | grep -E '^(State|Next|Last moved):' | tr '\n' '|' || true)"
  if [[ "$got" == "$4" ]]; then ok "$1"; else bad "$1" "$got"; fi; }
row() { at "$2" "$DWS" open "$1" --title "$1" --owner t --stage "$3" --next "$4" >/dev/null; }
quiet_state lead 2026-11-12T11:00:00Z
row good 2026-11-11T09:00:00Z building "keep going"
row ahead 2026-11-14T09:00:00Z designed "much later"
row offset '2026-11-11T23:00:00+05:00' designed "text says later"
row plain 2026-11-11T20:00:00Z building "time says later"
row unread soon designed "no time"
printf '[[feature]]\nproject = "p"\nname = "%s"\nteam = "t"\nfinish = "x"\nlinks = [%s]\n' \
  future-lead '"ws:good","ws:ahead"' by-time '"ws:offset","ws:plain"' unreadable '"ws:good","ws:unread"' >"$DIRECTOR_STATE/features.toml"
P="$root/lead.md"; render "$P"
entry_is "a future row does not lead" future-lead "$P" "State: building|Next: keep going|Last moved: 2026-11-11 10:00 CET|"
entry_is "rows are ordered by time, not by text" by-time "$P" "State: building|Next: time says later|Last moved: 2026-11-11 21:00 CET|"
entry_is "an unreadable stamp does not lead" unreadable "$P" "State: building|Next: keep going|Last moved: 2026-11-11 10:00 CET|"

# --- a Last moved later than every named row's time says it is linked work ------------------------
linked() { at "$2" "$DWS" open "$1" --title "$1" --owner t --stage building --next "$1 next" --link "pr:example/app#$3" >/dev/null; }
quiet_state linkedwork 2026-11-12T11:00:00Z
row early 2026-11-09T09:00:00Z building "early next"
linked later 2026-11-12T09:00:00Z 50
row blind soon designed "blind next"
linked today 2026-11-12T09:00:00Z 51
row lead 2026-11-12T09:00:00Z building "lead next"
linked older 2026-11-09T09:00:00Z 52
linked alone 2026-11-12T09:00:00Z 53
printf '[[feature]]\nproject = "p"\nname = "%s"\nteam = "t"\nfinish = "x"\nlinks = [%s]\n' \
  named-older '"ws:early","pr:example/app#50"' named-blind '"ws:blind","pr:example/app#51"' \
  named-latest '"ws:lead","pr:example/app#52"' names-none '"pr:example/app#53"' >"$DIRECTOR_STATE/features.toml"
P="$root/linked.md"; render "$P"
moved_is "a linked row later than the named one is marked" named-older "$P" "Last moved: 2026-11-12 10:00 CET (linked work)"
entry_is "a named row with no readable time keeps state, and the move is marked" named-blind "$P" "State: designed|Next: blind next|Last moved: 2026-11-12 10:00 CET (linked work)|"
moved_is "a named row that is the latest is not marked" named-latest "$P" "Last moved: 2026-11-12 10:00 CET"
moved_is "a feature that names no row is not marked" names-none "$P" "Last moved: 2026-11-12 10:00 CET"

# --- what is due comes first -----------------------------------------------------------------------
# Today is 2026-11-12 in Europe/Paris, so "within two days" ends with 2026-11-14 there.
waiting() { sed -n '/^## Waiting for you$/,/^## Features$/p' "$1" | sed '1d;$d' | grep -v '^$' || true; }
starts() { waiting "$1" | grep -E '^(\*\*|### )' || true; }
rest() { waiting "$1" | sed -n '/^\*\*Not due within two days, or no date\*\*$/,$p'; }
same() { if [[ "$2" == "$3" ]]; then ok "$1"; else bad "$1" "want: $2 | got: $3"; fi; }
fresh due; : >"$DIRECTOR_STATE/features.toml"
card c-far "Far card?" 2026-11-25
card c-due "Due card?" 2026-11-12
snapshot 2026-11-12T11:00:00Z '["c-far","c-due"]'
dq() { printf '{"q":"Q-%s","text":"%s","valid_until":"%s"}' "$1" "$2" "$3"; }
questions "[$(dq 1 'thirtieth?' 2026-11-30),$(dq 2 'two dates?' 'by 2026-12-05, or sooner 2026-11-13'),$(dq 3 'overdue?' 2026-11-01),$(dq 4 'last minute of day two?' 2026-11-14T22:59:00Z),$(dq 5 'first minute of day three?' 2026-11-14T23:00:00Z),{\"q\":\"Q-6\",\"text\":\"no date?\"},$(dq 7 'bad date?' 'when it lands, or 2026-13-40'),{\"q\":\"Q-8\",\"text\":\"first line?\\nsecond line\",\"valid_until\":\"2026-11-20\",\"project\":\"photo app\",\"feature\":\"sync\"}]" '[]'
P="$root/due.md"; render "$P"
same "due entries come first, earliest first, then the rest" "**Due within two days**
### project not recorded: bad date?
### project not recorded: overdue?
### project not recorded: Due card?
### project not recorded: two dates?
### project not recorded: last minute of day two?
**Not due within two days, or no date**" "$(starts "$P")"
same "the rest is one line each, earliest first, undated last" "**Not due within two days, or no date**
project not recorded: first minute of day three? (Q-5), re-check by 2026-11-15
photo app / sync: first line? (Q-8), re-check by 2026-11-20
project not recorded: Far card? (Desk card c-far), re-check by 2026-11-25
project not recorded: thirtieth? (Q-1), re-check by 2026-11-30
project not recorded: no date? (Q-6), no re-check date recorded
A question and its card can both be listed." "$(rest "$P")"
has "a due question is in full" "Re-check by: by 2026-12-05, or sooner 2026-11-13" "$P"
has "every decision is still counted" "Recorded decisions waiting: 10." "$P"
if grep -B1 -F '(Q-8), re-check by' "$P" | head -1 | grep -qx ''; then ok "one-line entries are blank-line blocks"; else bad "one-line entries are blank-line blocks"; fi
snapshot 2026-11-12T11:00:00Z '[]'; questions '[{"q":"Q-6","text":"no date?"}]' '[]'
P="$root/nothing-due.md"; render "$P"
same "with nothing due there is no empty heading" "**Not due within two days, or no date**
project not recorded: no date? (Q-6), no re-check date recorded" "$(waiting "$P")"
questions '[]' '[]'; P="$root/none-due.md"; render "$P"
same "with no decision there is no heading at all" "None." "$(waiting "$P")"

# --- the answer deadline, and the forms a date comes in ----------------------------------------------
fresh replyby; : >"$DIRECTOR_STATE/features.toml"; snapshot 2026-11-12T11:00:00Z '[]'
rq() { printf '{"q":"Q-%s","text":"%s","reply_by":"%s","valid_until":"%s"}' "$@"; }
questions "[$(rq 1 'due by the deadline?' 2026-11-13 2026-11-25),$(rq 2 'due by the re-check?' 2026-11-25 2026-11-14),$(rq 3 'later, by the deadline?' 2026-11-18 2026-11-21),$(rq 4 'no seconds?' '' 2026-11-14T23:30Z),$(rq 5 'no seconds, spaced?' '2026-11-14 23:30Z' ''),$(rq 6 'said in words?' '' '2026-11-13; someone re-checks it then')]" '[]'
P="$root/replyby.md"; render "$P"
same "the earlier of the two dates places a question" "**Due within two days**
### project not recorded: due by the deadline?
### project not recorded: said in words?
### project not recorded: due by the re-check?
**Not due within two days, or no date**" "$(starts "$P")"
same "a time without seconds is a time, and the line names the date that placed it" "**Not due within two days, or no date**
project not recorded: no seconds? (Q-4), re-check by 2026-11-15
project not recorded: no seconds, spaced? (Q-5), answer needed by 2026-11-15
project not recorded: later, by the deadline? (Q-3), answer needed by 2026-11-18" "$(rest "$P")"
same "a full entry shows the deadline above the re-check date" "Answer needed by: 2026-11-13
Re-check by: 2026-11-25" "$(waiting "$P" | grep -A1 -m1 '^Answer needed by:')"

# --- a date that cannot be read is never put down the page --------------------------------------------
fresh unread; : >"$DIRECTOR_STATE/features.toml"
card c-bad "c-bad?" someday; card c-none "c-none?" ""
snapshot 2026-11-12T11:00:00Z '["c-bad","c-none"]'
questions "[$(rq 1 'words alone?' 'today 17:00' ''),$(rq 2 'words beside a date?' 'tomorrow' '2027-01-07; someone re-checks it then'),$(rq 3 'a date beside words?' 2027-01-07 '2 January 2027'),$(rq 4 'nothing at all?' '' ''),$(rq 5 'see [here](https://example.test/a) *now*' '' 2027-02-01)]" '[]'
P="$root/unread.md"; render "$P"
same "unreadable dates are among the due, in full" "**Due within two days**
### project not recorded: words alone?
### project not recorded: words beside a date?
### project not recorded: a date beside words?
### project not recorded: c-bad?
**Not due within two days, or no date**" "$(starts "$P")"
same "each warning names its field" 'No readable date in `reply_by`, so it is listed as due.
No readable date in `reply_by`, so it is listed as due.
No readable date in `valid_until`, so it is listed as due.
No readable date in `expiry`, so it is listed as due.' "$(grep '^No readable date' "$P" || true)"
has "the unreadable deadline is still shown" "Answer needed by: tomorrow" "$P"
has "a card with no date stays in the lower list" "c-none? (Desk card c-none), no re-check date recorded" "$P"
has "markdown in a one-line entry is not live" 'see \[here\](https:' "$P"

# --- times are shown in the zone that placed them ------------------------------------------------------
fresh west; printf '%s\n' 'schema_version = 1' 'time_zone = "America/New_York"' >"$DIRECTOR_STATE/operating-profile.toml"
: >"$DIRECTOR_STATE/features.toml"; snapshot 2026-11-12T11:00:00Z '["c-west"]'; card c-west "c-west?" 2026-11-13T03:00:00Z
questions "[$(rq 1 'evening of day two?' '2026-11-15T02:00Z' 'by 2026-11-20 03:00:00Z at the latest'),$(rq 2 'day three?' '' 2026-11-15T06:00:00Z)]" '[]'
P="$root/west.md"; render "$P"
same "west of UTC the user's day places a question" "**Due within two days**
### project not recorded: c-west?
### project not recorded: evening of day two?
**Not due within two days, or no date**" "$(starts "$P")"
has "a deadline that is a time is shown in the user's zone" "Answer needed by: 2026-11-14 21:00 EST" "$P"
has "text around a time stays as written" "Re-check by: by 2026-11-19 22:00 EST at the latest" "$P"
has "a card's expiry time is shown in the user's zone" "to be re-checked by 2026-11-12 22:00 EST." "$P"

# --- near-time words and loose clock times beside a readable date -------------------------------------
fresh near; : >"$DIRECTOR_STATE/features.toml"; snapshot 2026-11-12T11:00:00Z '["c-near"]'
card c-near "c-near?" "2027-01-07, Friday at the latest"
questions "[$(rq 1 'word before?' 'today 17:00; re-check 2027-01-07' ''),$(rq 2 'word after?' '' '2027-01-07, or today'),$(rq 3 'plain words?' '' 're-check 2027-01-07 after the release'),$(rq 4 'clock on the date?' '2027-01-07 17:00' ''),$(rq 5 'clock apart?' '' '2027-01-07, by 17:00'),$(rq 6 'inside a word?' '' '2027-01-07 once known')]" '[]'
P="$root/near.md"; render "$P"
same "a near time beside a date is due, in full" "**Due within two days**
### project not recorded: word before?
### project not recorded: word after?
### project not recorded: clock apart?
### project not recorded: c-near?
**Not due within two days, or no date**" "$(starts "$P")"
same "the rest keep their date and place" "**Not due within two days, or no date**
project not recorded: plain words? (Q-3), re-check by 2027-01-07
project not recorded: clock on the date? (Q-4), answer needed by 2027-01-07
project not recorded: inside a word? (Q-6), re-check by 2027-01-07
A question and its card can both be listed." "$(rest "$P")"
has "the near time is shown" "Answer needed by: today 17:00; re-check 2027-01-07" "$P"
same "each near-time line names its field" 'A near time stands beside the date in `reply_by`, so it is listed as due.
A near time stands beside the date in `valid_until`, so it is listed as due.
A near time stands beside the date in `valid_until`, so it is listed as due.
A near time stands beside the date in `expiry`, so it is listed as due.' "$(grep '^A near time' "$P" || true)"

echo "dws status-page: $pass passed, $fail failed"
[[ "$fail" -eq 0 ]]
