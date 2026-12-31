#!/usr/bin/env bash
# Prove status-publish: it puts the status page into one existing private issue, only when the
# repository answers PRIVATE on that run, and writes only when something but the time changed.
# Rows that hold a name on the private withholding list are replaced before the write; with no
# readable list nothing is published. The target comes from the settings file alone. After three
# failures in a row it is stopped: it tries once every four hours from the last try, until a try
# works or a person clears it. gh is a fake on PATH; nothing real is called. All names are made up.
#
# Usage: skills/director/scripts/verify-status-publish.sh   Exit nonzero on any miss.
set -euo pipefail
export DIRECTOR_PAGE_NAMESPACE_TEST=1 DWS_TEST_CLOCK=1 DWS_NO_RERENDER=1 PYTHONDONTWRITEBYTECODE=1
unset DIRECTOR_PROFILE DIRECTOR_TZ

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
PUB="${PUB:-$here/status-publish}"
pass=0; fail=0
ok()  { echo "PASS $1"; pass=$((pass+1)); }
bad() { echo "FAIL $1${2:+ -- $2}"; fail=$((fail+1)); }

root="$(mktemp -d)"
trap 'rm -rf "$root"' EXIT
export HOME="$root/home"; mkdir -p "$HOME"

# The fake gh logs each call, answers the visibility in $FAKE/visibility, keeps the issue body in
# $FAKE/body, and fails the verb named in $FAKE/fail.
cat >"$root/gh" <<'EOF'
#!/usr/bin/env bash
echo "$*" >>"$FAKE/calls"
cp "$DIRECTOR_STATE/status-publish-failures.json" "$FAKE/seen" 2>/dev/null || true
echo "env GH_REPO=${GH_REPO:-unset} GH_HOST=${GH_HOST:-unset}" >>"$FAKE/env"
verb="$1 $2"
if [[ -f "$FAKE/fail" && "$verb" == "$(cat "$FAKE/fail")" ]]; then echo "boom: token ghp_notreal" >&2; exit 1; fi
case "$verb" in
  # The address is answered only when it is asked for, as gh does.
  "repo view") if [[ "$*" == *visibility,url* ]]; then echo "$(cat "$FAKE/visibility") $(cat "$FAKE/repourl" 2>/dev/null || echo https://github.com/example/private-notes)"
    else cat "$FAKE/visibility"; fi ;;
  "issue view") if [[ "$*" == *url,body* ]]; then cat "$FAKE/issueurl" 2>/dev/null || echo https://github.com/example/private-notes/issues/7; fi; cat "$FAKE/body" ;;
  "issue edit") while [[ $# -gt 0 ]]; do if [[ "$1" == --body-file ]]; then cp "$2" "$FAKE/body"; fi; shift; done ;;
  *) exit 9 ;;
esac
EOF
chmod +x "$root/gh"

fresh() { export DIRECTOR_STATE="$root/$1" FAKE="$root/$1.fake"; mkdir -p "$DIRECTOR_STATE" "$FAKE"
  printf '{"repo":"example/private-notes","issue":7,"gh":"%s","withhold":"%s"}\n' "$root/gh" "$DIRECTOR_STATE/names" >"$DIRECTOR_STATE/status-publish.json"
  echo 'Unused-Name' >"$DIRECTOR_STATE/names"
  echo PRIVATE >"$FAKE/visibility"; : >"$FAKE/body"; : >"$FAKE/calls"; }
page() { printf '%s\n' "Checked at $2." "<!-- made: $3 -->" '' '## Features' '' "$1" >"$root/page.md"; }
edits() { grep -c '^issue edit' "$FAKE/calls" || true; }
run() { local now=$1; shift; rc=0; DWS_NOW="$now" "$PUB" "$@" >"$FAKE/out" 2>"$FAKE/err" || rc=$?; }
# A refusal: nonzero, one plain line on stderr, no edit.
refused() { if [[ $rc -ne 0 && $(wc -l <"$FAKE/err") -eq 1 && $(edits) -eq 0 ]] && grep -qF -- "$2" "$FAKE/err"; then ok "$1"
  else bad "$1" "rc=$rc edits=$(edits) err=$(cat "$FAKE/err")"; fi; }

fresh first
page "one" "12:00" 2026-11-12T12:00:00Z
run 2026-11-12T12:00:00Z --file "$root/page.md"
if [[ $rc -eq 0 && $(edits) -eq 1 ]] && cmp -s "$root/page.md" "$FAKE/body"; then ok "a private repository gets the page"; else bad "a private repository gets the page" "rc=$rc $(cat "$FAKE/err")"; fi
if grep -q '^issue edit 7 --repo github.com/example/private-notes --body-file ' "$FAKE/calls"; then ok "it edits the one named issue"; else bad "it edits the one named issue" "$(cat "$FAKE/calls")"; fi
if [[ $(grep -c . "$FAKE/calls") -eq 3 ]] && sed -n 2p "$FAKE/calls" | grep -q '^repo view github.com/example/private-notes '; then ok "visibility is asked last before the write"; else bad "visibility is asked last before the write" "$(cat "$FAKE/calls")"; fi

page "one" "12:30" 2026-11-12T12:30:00Z
run 2026-11-12T12:30:00Z --file "$root/page.md"
if [[ $rc -eq 0 && $(edits) -eq 1 ]]; then ok "only the time changed: no write inside the hour"; else bad "only the time changed: no write inside the hour" "rc=$rc edits=$(edits)"; fi

page "one" "13:01" 2026-11-12T13:01:00Z
run 2026-11-12T13:01:00Z --file "$root/page.md"
if [[ $rc -eq 0 && $(edits) -eq 2 ]]; then ok "only the time changed: refreshed after an hour"; else bad "only the time changed: refreshed after an hour" "rc=$rc edits=$(edits)"; fi

page "two" "13:02" 2026-11-12T13:02:00Z
run 2026-11-12T13:02:00Z --file "$root/page.md"
if [[ $rc -eq 0 && $(edits) -eq 3 ]] && grep -qx two "$FAKE/body"; then ok "a changed page is written at once"; else bad "a changed page is written at once" "rc=$rc edits=$(edits)"; fi
if grep -Eq '^(issue create|repo create|repo edit)' "$FAKE/calls"; then bad "it creates nothing"; elif [[ -s "$FAKE/calls" ]]; then ok "it creates nothing"; else bad "it creates nothing" "no calls"; fi

fresh public; echo PUBLIC >"$FAKE/visibility"; page one 12:00 2026-11-12T12:00:00Z
run 2026-11-12T12:00:00Z --file "$root/page.md"; refused "a public repository is refused" "not PRIVATE"

fresh internal; echo INTERNAL >"$FAKE/visibility"
run 2026-11-12T12:00:00Z --file "$root/page.md"; refused "an internal repository is refused" "not PRIVATE"

fresh blind; echo "repo view" >"$FAKE/fail"
run 2026-11-12T12:00:00Z --file "$root/page.md"; refused "an unanswered visibility check is refused" "could not read GitHub"

fresh big; page one 12:00 2026-11-12T12:00:00Z; { cat "$root/page.md"; head -c 70000 /dev/zero | tr '\0' x; } >"$root/big.md"
run 2026-11-12T12:00:00Z --file "$root/big.md"; refused "a body over GitHub's limit is refused" "65536"

fresh unset; rm "$DIRECTOR_STATE/status-publish.json"; page one 12:00 2026-11-12T12:00:00Z
run 2026-11-12T12:00:00Z --file "$root/page.md"; refused "no settings file is refused" "status-publish.json"

fresh wrong; printf '{"repo":"--web","issue":7,"gh":"%s","withhold":"%s"}\n' "$root/gh" "$DIRECTOR_STATE/names" >"$DIRECTOR_STATE/status-publish.json"
run 2026-11-12T12:00:00Z --file "$root/page.md"; refused "a repository that is not owner/name is refused" "owner/name"
printf '{"repo":"example/private-notes","issue":"7; x","gh":"%s","withhold":"%s"}\n' "$root/gh" "$DIRECTOR_STATE/names" >"$DIRECTOR_STATE/status-publish.json"
run 2026-11-12T12:00:00Z --file "$root/page.md"; refused "an issue that is not a number is refused" "owner/name"

fresh noread; echo "issue view" >"$FAKE/fail"
run 2026-11-12T12:00:00Z --file "$root/page.md"; refused "an issue that cannot be read is refused" "could not read GitHub"

fresh noedit; echo "issue edit" >"$FAKE/fail"
run 2026-11-12T12:00:00Z --file "$root/page.md"
if [[ $rc -ne 0 && $(wc -l <"$FAKE/err") -eq 1 ]] && grep -qF "could not write GitHub" "$FAKE/err"; then ok "a failed write exits nonzero with one line"; else bad "a failed write exits nonzero with one line" "rc=$rc $(cat "$FAKE/err")"; fi
if [[ -s "$FAKE/err" ]] && ! grep -rqF ghp_notreal "$FAKE/err" "$FAKE/out" "$DIRECTOR_STATE"; then ok "what gh prints is neither shown nor stored"; else bad "what gh prints is neither shown nor stored"; fi

fresh held
printf '%s\n' 'Zebulon' 'blue heron' >"$DIRECTOR_STATE/names"
printf '%s\n' 'Checked at 12:00.' '<!-- made: 2026-11-12T12:00:00Z -->' '' '### app / sync' 'Team: web' 'Next: ask Zebulon' '' \
  '### app / search' 'Next: the blue heron run' '' '### app / print' 'Next: nothing listed here' '' '## Features' '' 'end' >"$root/held.md"
run 2026-11-12T12:00:00Z --file "$root/held.md"
if [[ $rc -eq 0 && $(grep -cx 'one row withheld' "$FAKE/body") -eq 2 ]] && ! grep -qE 'Zebulon$|blue heron|app / sync|app / search' "$FAKE/body"; then
  ok "a row holding a listed name is replaced whole"; else bad "a row holding a listed name is replaced whole" "rc=$rc $(cat "$FAKE/body")"; fi
if grep -qF 'nothing listed here' "$FAKE/body"; then ok "a row with no listed name stays"; else bad "a row with no listed name stays"; fi

if grep -qF '2 rows withheld.' "$FAKE/body"; then ok "it says how many rows were withheld"; else bad "it says how many rows were withheld"; fi

fresh forms
printf '\357\273\277Zebulon\n# a note to the reader\nblue  heron\nJose\314\201\n' >"$DIRECTOR_STATE/names"
printf '%s\n' 'Checked at 12:00.' '<!-- made: 2026-11-12T12:00:00Z -->' '' 'r1 ZEBULON' '' "r2 Zeb$(printf '\302\255')ulon" '' 'r3 **Zeb**ulon' '' \
  'r4 the blue' 'heron run' '' 'r5 Jos\&#233;' '' 'r6 Zebulons' '' 'r7 a note to the reader' '' '## Features' '' 'end' >"$root/forms.md"
run 2026-11-12T12:00:00Z --file "$root/forms.md"
if [[ $rc -eq 0 && $(grep -cx 'one row withheld' "$FAKE/body") -eq 6 ]] && grep -qF 'r7 a note' "$FAKE/body"; then ok "a listed name is matched however it is typed"
else bad "a listed name is matched however it is typed" "rc=$rc $(cat "$FAKE/body" "$FAKE/err")"; fi
if [[ -s "$FAKE/body" ]] && ! cat "$FAKE/out" "$FAKE/err" | grep -qiE 'zebulon|heron'; then ok "no listed name is printed"; else bad "no listed name is printed"; fi

fresh nolist; rm "$DIRECTOR_STATE/names"; page one 12:00 2026-11-12T12:00:00Z
run 2026-11-12T12:00:00Z --file "$root/page.md"; refused "a missing withholding list publishes nothing" "withholding list"

fresh listunset; printf '{"repo":"example/private-notes","issue":7,"gh":"%s"}\n' "$root/gh" >"$DIRECTOR_STATE/status-publish.json"
run 2026-11-12T12:00:00Z --file "$root/page.md"; refused "settings with no withholding list publish nothing" "withhold"

fresh bare; printf '{"repo":"example/private-notes","issue":7,"gh":"gh","withhold":"%s"}\n' "$DIRECTOR_STATE/names" >"$DIRECTOR_STATE/status-publish.json"
page one 12:00 2026-11-12T12:00:00Z
run 2026-11-12T12:00:00Z --file "$root/page.md"; refused "gh must be named by its full path" "full path"

fresh who; page one 12:00 2026-11-12T12:00:00Z
printf '%s\n' 'Zebulon' >"$DIRECTOR_STATE/names"
cat >"$root/gh-login" <<'EOF'
#!/usr/bin/env bash
echo "error: login for account somebody-99 (some.body@example.com) is locked" >&2; exit 1
EOF
chmod +x "$root/gh-login"
printf '{"repo":"example/private-notes","issue":7,"gh":"%s","withhold":"%s"}\n' "$root/gh-login" "$DIRECTOR_STATE/names" >"$DIRECTOR_STATE/status-publish.json"
run 2026-11-12T12:00:00Z --file "$root/page.md"
if [[ $rc -ne 0 ]] && grep -qF "could not read GitHub (exit 1)" "$FAKE/err" && ! grep -rqE 'somebody-99|some\.body|locked' "$FAKE/err" "$DIRECTOR_STATE"; then ok "nothing gh says is kept, only its exit"; else bad "nothing gh says is kept, only its exit" "$(cat "$FAKE/err")"; fi

fresh oldwhy; printf '{"count":3,"since":"/x/since","why":"/x/why","tried":"2026-11-12T12:00:00Z"}\n' >"$DIRECTOR_STATE/status-publish-failures.json"
run 2026-11-12T12:30:00Z --file "$root/page.md"
if [[ $rc -eq 1 ]] && grep -qF "previous failure details withheld" "$FAKE/err" && ! grep -qF /x/ "$FAKE/err"; then ok "a stored text it did not write is not repeated"; else bad "a stored text it did not write is not repeated" "$(cat "$FAKE/err")"; fi

fresh empty; : >"$DIRECTOR_STATE/names"; page one 12:00 2026-11-12T12:00:00Z
run 2026-11-12T12:00:00Z --file "$root/page.md"; refused "an empty withholding list publishes nothing" "withholding list is empty"

fresh blank; printf '\n   \n\n' >"$DIRECTOR_STATE/names"
run 2026-11-12T12:00:00Z --file "$root/page.md"; refused "a blank withholding list publishes nothing" "withholding list is empty"
if grep -q '"count": 1' "$DIRECTOR_STATE/status-publish-failures.json" 2>/dev/null; then ok "an empty list counts as a failure"; else bad "an empty list counts as a failure"; fi

# An error nobody expected is counted like any other, and names no path or page text.
counted() { if [[ $rc -eq 1 && $(wc -l <"$FAKE/err") -eq 1 ]] && grep -qF -- "$2" "$FAKE/err" && grep -q '"count": 1' "$DIRECTOR_STATE/status-publish-failures.json" 2>/dev/null \
    && ! grep -qF "$root" "$FAKE/err" "$DIRECTOR_STATE/status-publish-failures.json"; then ok "$1"; else bad "$1" "rc=$rc $(tail -2 "$FAKE/err")"; fi; }
fresh slow; mkdir -p "$root/slowbin"
sed 's/timeout=300)/timeout=1)/' "$PUB" >"$root/slowbin/status-publish"
printf '%s\n' 'import time' 'time.sleep(5)' >"$root/slowbin/dws"
rc=0; DWS_NOW=2026-11-12T12:00:00Z python3 "$root/slowbin/status-publish" >"$FAKE/out" 2>"$FAKE/err" || rc=$?
counted "a page that takes too long is a counted failure" "TimeoutExpired"

fresh odd; page one 12:00 2026-11-12T12:00:00Z; printf '\377\n' >"$FAKE/body"
run 2026-11-12T12:00:00Z --file "$root/page.md"
counted "any other error is a counted failure" "UnicodeDecodeError"

for made in 2026-99-99T00:00:00Z 2027-01-01T00:00:00Z; do
  fresh "made-${made%%-*}"; page one 12:00 2026-11-12T12:00:00Z; sed "s/made: .*-->/made: $made -->/" "$root/page.md" >"$FAKE/body"
  run 2026-11-12T12:00:00Z --file "$root/page.md"
  if [[ $rc -eq 0 && $(edits) -eq 1 ]]; then ok "a made time of $made is due"; else bad "a made time of $made is due" "rc=$rc $(cat "$FAKE/err")"; fi
done

fresh cut; : >"$root/cut.md"
run 2026-11-12T12:00:00Z --file "$root/cut.md"; refused "an empty page is refused" "not whole"
printf '# Status\n' >"$root/cut.md"
run 2026-11-12T12:00:00Z --file "$root/cut.md"; refused "a page without its header lines is refused" "not whole"

page one 12:00 2026-11-12T12:00:00Z
fresh pull; echo https://github.com/example/private-notes/pull/7 >"$FAKE/issueurl"
run 2026-11-12T12:00:00Z --file "$root/page.md"; refused "a pull request number is refused" "not an issue"

fresh eight; echo https://github.com/example/private-notes/issues/8 >"$FAKE/issueurl"
run 2026-11-12T12:00:00Z --file "$root/page.md"; refused "an answer for another issue number is refused" "not an issue"

fresh headonly; printf '%s\n' 'Checked at 12:00.' '<!-- made: 2026-11-12T12:00:00Z -->' '' '## Features' >"$root/cut.md"
run 2026-11-12T12:00:00Z --file "$root/cut.md"; refused "a page cut before its last section is refused" "not whole"
fresh nodate; page one 12:00 2026-99-99T00:00:00Z
run 2026-11-12T12:00:00Z --file "$root/page.md"; refused "a page with a date that does not exist is refused" "not whole"
page one 12:00 2026-11-12T12:00:00Z

fresh steps; printf '%s\n' 'Quartz © Lab' "$(printf 'Vel\007vet')" 'Blue Heron' 'Fish &amp; Chips' >"$DIRECTOR_STATE/names"
printf '%s\n' 'Checked at 12:00.' '<!-- made: 2026-11-12T12:00:00Z -->' '' 'r1 Quartz &copy; Lab' '' 'r2 Velvet' '' \
  'r3 [Blue](https://example.invalid/a_(b)) Heron' '' 'r4 Fish &amp;amp; Chips' '' 'r5 Fish & Chips' '' '## Features' '' 'end' >"$root/steps.md"
run 2026-11-12T12:00:00Z --file "$root/steps.md"
if [[ $rc -eq 0 && $(grep -cx 'one row withheld' "$FAKE/body") -eq 5 ]]; then ok "a list and a row are folded alike at every step"
else bad "a list and a row are folded alike at every step" "rc=$rc $(cat "$FAKE/body" "$FAKE/err")"; fi

fresh joined; printf 'blue heron\n' >"$DIRECTOR_STATE/names"
printf '%s\n' 'Checked at 12:00.' '<!-- made: 2026-11-12T12:00:00Z -->' '' 'r1 ws:blue-heron' '' 'r2 blue_heron' '' 'r3 pr:example/blueheron#4' '' '## Features' '' 'end' >"$root/joined.md"
run 2026-11-12T12:00:00Z --file "$root/joined.md"
if [[ $rc -eq 0 && $(grep -cx 'one row withheld' "$FAKE/body") -eq 3 ]]; then ok "a joined form of a listed name is held"
else bad "a joined form of a listed name is held" "rc=$rc $(cat "$FAKE/body" "$FAKE/err")"; fi

HEADER=('Checked at 12:00.' '<!-- made: 2026-11-12T12:00:00Z -->' '')
fresh comment; printf 'blue heron\n' >"$DIRECTOR_STATE/names"
printf '%s\n' "${HEADER[@]}" 'r1 blue <!-- x --> heron' '' '## Features' '' 'end' >"$root/comment.md"
run 2026-11-12T12:00:00Z --file "$root/comment.md"
if [[ $rc -eq 0 && $(grep -cx 'one row withheld' "$FAKE/body") -eq 1 ]]; then ok "a name around a comment is held"
else bad "a name around a comment is held" "rc=$rc $(cat "$FAKE/body" "$FAKE/err")"; fi

fresh middle; printf 'on&\n' >"$DIRECTOR_STATE/names"
printf '%s\n' "${HEADER[@]}" 'r1 H&#101;r&#111;n&amp;amp;copy;' '' '## Features' '' 'end' >"$root/middle.md"
run 2026-11-12T12:00:00Z --file "$root/middle.md"
if [[ $rc -eq 0 && $(grep -cx 'one row withheld' "$FAKE/body") -eq 1 ]]; then ok "a name seen only part way through decoding is held"
else bad "a name seen only part way through decoding is held" "rc=$rc $(cat "$FAKE/body" "$FAKE/err")"; fi

fresh deep
printf '%s\n' "${HEADER[@]}" "r1 &$(printf 'amp;%.0s' {1..200})" '' '## Features' '' 'end' >"$root/deep.md"
run 2026-11-12T12:00:00Z --file "$root/deep.md"; refused "a row nested too deeply is refused" "too deeply"

fresh short; printf 'x-y\n' >"$DIRECTOR_STATE/names"
printf '%s\n' "${HEADER[@]}" 'r1 fox yard' '' 'r2 x-y' '' '## Features' '' 'end' >"$root/short.md"
run 2026-11-12T12:00:00Z --file "$root/short.md"
if [[ $rc -eq 0 && $(grep -cx 'one row withheld' "$FAKE/body") -eq 1 ]] && grep -qF 'fox yard' "$FAKE/body"; then ok "a very short name is compared only as written"
else bad "a very short name is compared only as written" "rc=$rc $(cat "$FAKE/body" "$FAKE/err")"; fi

fresh folds; printf 'Zebulon\n' >"$DIRECTOR_STATE/names"
printf '%s\n' "${HEADER[@]}" '## Features' '' 'No recorded update in the last day.' '' '<details>' '<summary>No recorded update in the last day (2)</summary>' '' \
  '### p / one' 'Next: ask Zebulon' '' '### p / two' '' '</details>' >"$root/folds.md"
run 2026-11-12T12:00:00Z --file "$root/folds.md"
if [[ $rc -eq 0 && $(grep -cx 'one row withheld' "$FAKE/body") -eq 1 ]] && grep -qx '<details>' "$FAKE/body" && grep -qx '</details>' "$FAKE/body" && grep -qx '### p / two' "$FAKE/body"; then
  ok "a row withheld inside a fold leaves the fold whole"; else bad "a row withheld inside a fold leaves the fold whole" "rc=$rc $(cat "$FAKE/body" "$FAKE/err")"; fi

fresh other; echo https://example.invalid/example/private-notes >"$FAKE/repourl"
run 2026-11-12T12:00:00Z --file "$root/page.md"; refused "an answer from another repository is refused" "another repository"

fresh unsaved; mkdir "$DIRECTOR_STATE/status-publish-failures.json"
run 2026-11-12T12:00:00Z --file "$root/page.md"; refused "a count that cannot be saved stops before any call" "could not be saved"
[[ ! -s "$FAKE/calls" ]] || bad "a count that cannot be saved makes no call" "$(cat "$FAKE/calls")"

fresh busy
rc=0; DWS_NOW=2026-11-12T12:00:00Z python3 - "$PUB" "$root/page.md" <<'EOF' >"$FAKE/out" 2>"$FAKE/err" || rc=$?
import fcntl, os, subprocess, sys
with open(os.path.join(os.environ["DIRECTOR_STATE"], "status-publish.lock"), "a") as f:
    fcntl.flock(f, fcntl.LOCK_EX)
    sys.exit(subprocess.run([sys.argv[1], "--file", sys.argv[2]], timeout=60).returncode)
EOF
refused "a second run at the same time does nothing" "another run"

fresh elsewhere; page one 12:00 2026-11-12T12:00:00Z
GH_REPO=other/place GH_HOST=example.invalid run 2026-11-12T12:00:00Z --file "$root/page.md"
if [[ $rc -eq 0 && $(edits) -eq 1 ]] && ! grep -qE 'other/place|example.invalid' "$FAKE/env" "$FAKE/calls" && grep -q 'GH_HOST=github.com' "$FAKE/env"; then ok "the environment cannot point it elsewhere"; else bad "the environment cannot point it elsewhere" "rc=$rc"; fi
run 2026-11-12T12:00:00Z --repo other/place --file "$root/page.md"
if [[ $rc -eq 2 ]] && ! grep -q other/place "$FAKE/calls"; then ok "no flag can point it elsewhere"; else bad "no flag can point it elsewhere" "rc=$rc"; fi

# Three failures in a row stop it; a success in between resets the count. Stopped, it tries once
# every four hours from the last try.
fresh stops; page one 12:00 2026-11-12T12:00:00Z
echo "issue view" >"$FAKE/fail"
run 2026-11-12T12:00:00Z --file "$root/page.md"; run 2026-11-12T12:30:00Z --file "$root/page.md"
rm "$FAKE/fail"; run 2026-11-12T13:00:00Z --file "$root/page.md"; first=$rc
echo "issue view" >"$FAKE/fail"
for t in 13:30 14:00 14:30; do run "2026-11-12T$t:00Z" --file "$root/page.md"; done
: >"$FAKE/calls"; rm "$FAKE/fail"
run 2026-11-12T18:29:59Z --file "$root/page.md"
# said NAME SINCE WHY NEXT: no call, and one line that says it is stopped, since when, why and when it tries next.
said() { if [[ $rc -eq 1 && ! -s "$FAKE/calls" && $(wc -l <"$FAKE/err") -eq 1 ]] && grep -qF "stopped since $2" "$FAKE/err" && grep -qF -- "$3" "$FAKE/err" \
    && grep -qF "next try at $4" "$FAKE/err"; then ok "$1"; else bad "$1" "rc=$rc calls=$(cat "$FAKE/calls") err=$(cat "$FAKE/err")"; fi; }
[[ $first -eq 0 ]] || bad "a success between failures resets the count" "rc=$first"
said "it says since the first failure, why, and when it tries next" 2026-11-12T13:30:00Z "could not read GitHub" 2026-11-12T18:30:00Z

echo PUBLIC >"$FAKE/visibility"; : >"$FAKE/calls"
run 2026-11-12T18:30:00Z --file "$root/page.md"
if [[ $rc -eq 1 && $(grep -c '^repo view' "$FAKE/calls") -eq 1 ]]; then ok "four hours after the last try it tries once"; else bad "four hours after the last try it tries once" "rc=$rc calls=$(cat "$FAKE/calls")"; fi
if grep -qF '"tried": "2026-11-12T18:30:00Z"' "$FAKE/seen" 2>/dev/null; then ok "the try is recorded before the first call"; else bad "the try is recorded before the first call" "$(cat "$FAKE/seen" 2>/dev/null)"; fi
: >"$FAKE/calls"
run 2026-11-12T19:00:00Z --file "$root/page.md"
said "a try that fails keeps the first time and shows the newest reason" 2026-11-12T13:30:00Z "not PRIVATE" 2026-11-12T22:30:00Z

echo PRIVATE >"$FAKE/visibility"
run 2026-11-12T22:30:00Z --file "$root/page.md"; tried=$rc
if [[ $tried -eq 0 && $(edits) -eq 1 ]] && grep -q '"count": 0' "$DIRECTOR_STATE/status-publish-failures.json"; then ok "a try that works resets the count"; else bad "a try that works resets the count" "rc=$tried edits=$(edits) err=$(cat "$FAKE/err")"; fi

fresh cleared; page one 12:00 2026-11-12T12:00:00Z
echo "issue view" >"$FAKE/fail"
for t in 12:00 12:30 13:00; do run "2026-11-12T$t:00Z" --file "$root/page.md"; done
rm "$FAKE/fail"
run 2026-11-12T13:05:00Z --clear; cleared=$rc
run 2026-11-12T13:10:00Z --file "$root/page.md"
if [[ $cleared -eq 0 && $rc -eq 0 ]] && grep -q '^issue' "$FAKE/calls"; then ok "a person clears the stop"; else bad "a person clears the stop" "cleared=$cleared rc=$rc"; fi

# A count file that cannot be read is a stop, and its four hours run from the file's own time.
garbled() { echo 'not json' >"$DIRECTOR_STATE/status-publish-failures.json"
  TZ=UTC0 touch -t 202611121200.00 "$DIRECTOR_STATE/status-publish-failures.json"; }
fresh garbled; page one 12:00 2026-11-12T12:00:00Z; garbled
run 2026-11-12T15:59:59Z --file "$root/page.md"
said "an unreadable count file is a stop" unknown "cannot be read" 2026-11-12T16:00:00Z
run 2026-11-12T16:00:00Z --file "$root/page.md"
if [[ $rc -eq 0 && $(edits) -eq 1 ]]; then ok "four hours after the file's time it tries"; else bad "four hours after the file's time it tries" "rc=$rc err=$(cat "$FAKE/err")"; fi

fresh garbled2; garbled; echo "repo view" >"$FAKE/fail"
run 2026-11-12T16:00:00Z --file "$root/page.md"
: >"$FAKE/calls"
run 2026-11-12T16:30:00Z --file "$root/page.md"
said "a failed try on an unreadable count stays stopped" unknown "could not read GitHub" 2026-11-12T20:00:00Z

fresh own
run 2026-11-12T12:00:00Z
if [[ $rc -eq 0 && $(edits) -eq 1 ]] && grep -qF "## Waiting for you" "$FAKE/body"; then ok "with no --file it publishes what dws status-page prints"; else bad "with no --file it publishes what dws status-page prints" "rc=$rc $(cat "$FAKE/err")"; fi

"$PUB" --help >"$root/help" 2>&1 || true
for need in DIRECTOR_QUESTIONS=1 DIRECTOR_MCP director-mcp DIRECTOR_DESK=0 DIRECTOR_IMPORTED_SEEN; do
  if grep -qF -- "$need" "$root/help"; then ok "--help names $need"; else bad "--help names $need"; fi
done

echo "status-publish: $pass passed, $fail failed"
[[ "$fail" -eq 0 ]]
