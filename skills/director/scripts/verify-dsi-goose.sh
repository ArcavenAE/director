#!/usr/bin/env bash
# Prove dsi reads goose sessions and lists goose beside the other adapters.
#
# No goose session was read to write this. The fixtures are built from what
# marvel's design notes record about goose's session store (marvel
# docs/design/goose-adapter-v1.md, rows G11, G12, P4, P5, section 5): the store
# is <data>/sessions/sessions.db; a session id looks like YYYYMMDD_N; a row
# carries a working_dir, a session_type (User or not) and a parent_session_id; a
# private GOOSE_PATH_ROOT moves the data directory.
#
# ASSUMED, not shown in the notes: the session_type value "User" (the notes say
# "User session type" in prose and give no stored value), the timestamp column
# names created_at and updated_at, and the layout <root>/data/sessions/sessions.db
# under a private root. The reader probes the table for the timestamp columns and
# the fixture carries both text and epoch values. A real goose store may differ,
# and this check says nothing about one.
#
# Covered:
#  - goose is a registered adapter: it is in the default run, has a capability
#    row, and has a row in the roster table;
#  - a User session with no parent is listed, with its id, name and working_dir;
#  - a session with a parent and a session whose type is not User are not;
#  - a session older than the window is not;
#  - a table with a column the reader does not know still reads;
#  - a missing store is an empty result, not an error, and a DSI_GOOSE_DB that names no file leaves a note
#    naming the path (a missing store under GOOSE_PATH_ROOT stays silent);
#  - with neither GOOSE_PATH_ROOT (absolute) nor DSI_GOOSE_DB set, no path is guessed: goose lists
#    nothing and dsi says goose sessions are not located (adapter_notes, the roster, the run's output);
#  - a store whose sessions table lacks the columns the reader needs leaves a note naming the file, and a dsi
#    without that note is caught;
#  - the store file is not touched, on each path that reads it (same bytes, no -wal, -shm or -journal
#    beside it), and a dsi that writes it on the DSI_GOOSE_DB path is caught;
#  - reference/adapters.md names goose in its table and in "Where each adapter reads", and says an immutable
#    read can miss writes still in a -wal file.
#
# The scratch directory lives under TMPDIR and is left in place; this script deletes nothing.
#
# Usage: skills/director/scripts/verify-dsi-goose.sh   Exit nonzero on any miss.
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
DSI="${DSI:-$here/dsi}"
ADAPTERS_MD="${ADAPTERS_MD:-$here/../reference/adapters.md}"
command -v python3 >/dev/null 2>&1 || { echo "python3 not on PATH"; exit 2; }
[[ -x "$DSI" ]] || { echo "dsi not executable at $DSI"; exit 2; }

pass=0; fail=0
ok()  { echo "PASS $1"; pass=$((pass+1)); }
bad() { echo "FAIL $1${2:+ -- $2}"; fail=$((fail+1)); }

root="$(cd "$(mktemp -d "${TMPDIR:-/tmp}/dsi-goose-verify.XXXXXX")" && pwd -P)"
home="$root/home"; state="$root/state"
mkdir -p "$home" "$state" "$root/goose/data/sessions"
db="$root/goose/data/sessions/sessions.db"

# The fixture store. Built with the standard library only.
python3 -I - "$db" <<'PY'
import sqlite3, sys, time
db = sys.argv[1]
now = time.time()
def text(epoch):
    return time.strftime("%Y-%m-%d %H:%M:%S", time.gmtime(epoch))
con = sqlite3.connect(db)
con.execute("""create table sessions (
  id text primary key, name text, working_dir text, session_type text,
  parent_session_id text, created_at text, updated_at text, extra_unknown text)""")
rows = [
  # id, name, working_dir, type, parent, created, updated
  ("20261204_1", "build the thing", "/work/alpha", "User", None, text(now - 7200), text(now - 600)),
  ("20261204_2", "second, epoch stamps", "/work/beta", "User", "", str(now - 7000), str(now - 300)),
  ("20261204_3", "a subagent run", "/work/alpha", "SubAgent", "20261204_1", text(now - 3000), text(now - 120)),
  ("20261204_4", "a child of a user session", "/work/alpha", "User", "20261204_1", text(now - 3000), text(now - 100)),
  ("20200101_1", "long ago", "/work/old", "User", None, text(now - 86400 * 400), text(now - 86400 * 400)),
]
for r in rows:
    con.execute("insert into sessions values (?,?,?,?,?,?,?,?)", r + ("x",))
con.commit()
con.close()
PY
before="$(shasum -a 256 "$db" | cut -d' ' -f1)"

# store_check <label> <store file> <sha256 before>: the file has the same bytes, and no -wal, -shm or
# -journal file sits beside it. Called after every run that reads the store, on every path that reads it.
store_check() {
  local after left
  after="$(shasum -a 256 "$2" | cut -d' ' -f1)"
  [[ "$3" == "$after" ]] && ok "the store file has the same bytes ($1)" || bad "the store file has the same bytes ($1)"
  left="$(find "$(dirname "$2")" -maxdepth 1 \( -name '*-wal' -o -name '*-shm' -o -name '*-journal' \) | wc -l | tr -d ' ')"
  [[ "$left" == 0 ]] && ok "no -wal, -shm or -journal file appeared beside the store ($1)" || bad "no -wal, -shm or -journal file appeared beside the store ($1)" "$left found"
}

run() { # run <extra env...> -- <dsi args...>: HOME is the scratch home, state is scratch
  local envs=()
  while [[ $# -gt 0 && "$1" != "--" ]]; do envs+=("$1"); shift; done
  shift
  env -i PATH="$PATH" HOME="$home" DIRECTOR_STATE="$state" ${envs[@]+"${envs[@]}"} "$DSI" "$@" >"$root/out" 2>&1
}
js() { python3 -I -c 'import json,sys; d=json.load(open(sys.argv[1])); print(eval(sys.argv[2]))' "$state/sessions.json" "$1"; }

# the default run, with the store found through a private root
if run "GOOSE_PATH_ROOT=$root/goose" --; then ok "dsi runs with a goose store in a private root"; else bad "dsi runs with a goose store in a private root" "$(cat "$root/out")"; fi
[[ "$(js '"goose" in d["adapters"]')" == True ]] && ok "goose is in the default adapter list" || bad "goose is in the default adapter list" "$(js 'd["adapters"]')"
[[ "$(js 'd["capabilities"].get("goose", {}).get("identity")')" == yes ]] && ok "goose has a capability row" || bad "goose has a capability row"
[[ "$(js 'd["adapter_errors"]')" == "{}" ]] && ok "no adapter reports an error" || bad "no adapter reports an error" "$(js 'd["adapter_errors"]')"
ids="$(js '",".join(sorted(s["session_id"] for s in d["sessions"] if s["adapter"] == "goose"))')"
[[ "$ids" == "20261204_1,20261204_2" ]] && ok "the two User sessions with no parent are listed, and nothing else" || bad "the two User sessions with no parent are listed, and nothing else" "got: $ids"
[[ "$(js 'next((s["cwd"] for s in d["sessions"] if s["session_id"] == "20261204_1"), "")')" == /work/alpha ]] && ok "the working_dir is the cwd" || bad "the working_dir is the cwd"
[[ "$(js 'next((s["summary"] for s in d["sessions"] if s["session_id"] == "20261204_1"), "")')" == "build the thing" ]] && ok "the session name is the summary" || bad "the session name is the summary"
[[ "$(js 'next((s["address"] for s in d["sessions"] if s["session_id"] == "20261204_1"), "x")')" == "" ]] && ok "goose supplies no address" || bad "goose supplies no address"
grep -qE '^\| goose \| 2 \|' "$state/roster.md" && ok "the roster table has a goose row with 2 sessions" || bad "the roster table has a goose row with 2 sessions"

# the store is read, never written
store_check "after the private-root run" "$db" "$before"

# an explicit store path, with no private root. A function so the control below can run it
# against a dsi that misbehaves on exactly this path.
section_db() { # section_db <store file>
  local d="$1" h
  h="$(shasum -a 256 "$d" | cut -d' ' -f1)"
  if run "DSI_GOOSE_DB=$d" -- --adapters=goose; then ok "dsi runs with DSI_GOOSE_DB"; else bad "dsi runs with DSI_GOOSE_DB" "$(cat "$root/out")"; fi
  [[ "$(js 'len([s for s in d["sessions"] if s["adapter"] == "goose"])')" == 2 ]] && ok "DSI_GOOSE_DB names the store" || bad "DSI_GOOSE_DB names the store"
  store_check "after the DSI_GOOSE_DB run" "$d" "$h"
}
section_db "$db"

# control: a dsi that writes to the store only when DSI_GOOSE_DB is set must make that section FAIL.
# The real dsi never does this, so the check is run against a wrapper that does, on a copy of the store.
mkdir -p "$root/wrap" "$root/ctl"
cp "$db" "$root/ctl/sessions.db"
printf '%s\n' '#!/usr/bin/env bash' 'if [[ -n "${DSI_GOOSE_DB:-}" ]]; then printf x >>"$DSI_GOOSE_DB"; fi' "exec \"$DSI\" \"\$@\"" >"$root/wrap/dsi"
chmod +x "$root/wrap/dsi"
# caught <wrapper dsi>: 0 when section_db, run with that dsi on a copy of the store, reports the store
# check's own FAIL line (the whole line, so a dsi that fails for another reason does not count).
caught() {
  local o
  o="$(DSI="$1" section_db "$root/ctl/sessions.db" || true)"
  grep -qxF 'FAIL the store file has the same bytes (after the DSI_GOOSE_DB run)' <<<"$o"
}
caught "$root/wrap/dsi" && ok "control: a dsi that writes the store on the DSI_GOOSE_DB path is caught" || bad "control: a dsi that writes the store on the DSI_GOOSE_DB path is caught"
# control of the control: a dsi that fails and writes nothing must not count as a catch
printf '%s\n' '#!/usr/bin/env bash' 'exit 1' >"$root/wrap/dsi-exit1"
chmod +x "$root/wrap/dsi-exit1"
caught "$root/wrap/dsi-exit1" && bad "control: a dsi that exits 1 and writes nothing is not a catch of a store write" || ok "control: a dsi that exits 1 and writes nothing is not a catch of a store write"

# no store at all
if run "GOOSE_PATH_ROOT=$root/none" -- --adapters=goose; then ok "dsi runs with no goose store"; else bad "dsi runs with no goose store" "$(cat "$root/out")"; fi
[[ "$(js 'len(d["sessions"])')" == 0 && "$(js 'd["adapter_errors"]')" == "{}" ]] && ok "a missing store is an empty result, not an error" || bad "a missing store is an empty result, not an error"

# DSI_GOOSE_DB naming a file that does not exist is most likely a typo: dsi says so in a note, so the roster does
# not read like a goose store with no sessions. A missing store under a private root stays silent, as above.
typo="$root/goose/typo.db"
if run "DSI_GOOSE_DB=$typo" -- --adapters=goose; then ok "dsi runs with a DSI_GOOSE_DB that names no file"; else bad "dsi runs with a DSI_GOOSE_DB that names no file" "$(cat "$root/out")"; fi
[[ "$(js 'len(d["sessions"])')" == 0 && "$(js 'd["adapter_errors"]')" == "{}" ]] && ok "a DSI_GOOSE_DB that names no file lists nothing and reports no error" || bad "a DSI_GOOSE_DB that names no file lists nothing and reports no error"
note="$(js 'd.get("adapter_notes", {}).get("goose", "")')"
[[ "$note" == *"$typo"* && "$note" == *"names no file"* ]] && ok "a DSI_GOOSE_DB that names no file leaves a note naming the path" || bad "a DSI_GOOSE_DB that names no file leaves a note naming the path" "got: $note"
if run "GOOSE_PATH_ROOT=$root/none" -- --adapters=goose; then ok "dsi runs with a private root that holds no store"; else bad "dsi runs with a private root that holds no store" "$(cat "$root/out")"; fi
[[ "$(js 'd.get("adapter_notes", {}).get("goose", "")')" == "" ]] && ok "a private root that holds no store stays silent" || bad "a private root that holds no store stays silent"

# section_schema: a store whose sessions table lacks working_dir, and a file that is not sqlite, each leave a note that
# names the file. A function so the control below can run it against a dsi that never writes the note.
section_schema() {
  local sd
  sd="$(mktemp -d "$root/schema.XXXXXX")"
  python3 -I - "$sd/nowd.db" <<'PYS'
import sqlite3, sys
con = sqlite3.connect(sys.argv[1])
con.execute("create table sessions (id text primary key, name text, created_at text, updated_at text)")
con.execute("insert into sessions values ('20261204_9', 'no working dir', '2026-12-04 00:00:00', '2026-12-04 00:00:00')")
con.commit()
con.close()
PYS
  printf 'this is not a sqlite file\n' >"$sd/junk.db"
  local f n
  for f in "$sd/nowd.db" "$sd/junk.db"; do
    if run "DSI_GOOSE_DB=$f" -- --adapters=goose; then :; else bad "dsi runs with a store it cannot read ($(basename "$f"))" "$(cat "$root/out")"; fi
    n="$(js 'd.get("adapter_notes", {}).get("goose", "")')"
    if [[ "$f" == */nowd.db ]]; then
      [[ "$n" == *"$f"* && "$n" == *"id and working_dir"* ]] && ok "a store whose sessions table lacks working_dir leaves a note naming the file" || bad "a store whose sessions table lacks working_dir leaves a note naming the file"
    else
      [[ "$n" == *"$f"* && "$n" == *"id and working_dir"* ]] && ok "a file that is not sqlite leaves a note naming the file" || bad "a file that is not sqlite leaves a note naming the file"
    fi
    [[ "$(js 'len(d["sessions"])')" == 0 && "$(js 'd["adapter_errors"]')" == "{}" ]] && ok "an unreadable store lists nothing and reports no error ($(basename "$f"))" || bad "an unreadable store lists nothing and reports no error ($(basename "$f"))"
  done
}
section_schema

# control: a dsi that never writes the schema-mismatch note must make the schema section FAIL on its own line. The
# note is what a real goose store that differs from the design notes would meet first, so the verifier has to reach it.
python3 -I -c 'import re,sys
t=open(sys.argv[1]).read()
n=re.sub(r"^(\s*)NOTES\[\"goose\"\] = f\"\{db\}: no sessions table[^\n]*$", r"\1pass", t, flags=re.M)
if n == t:
    sys.exit(3)
open(sys.argv[2], "w").write(n)' "$DSI" "$root/dsi-noschemanote" || bad "control: could not build a dsi without the schema note from $DSI"
chmod +x "$root/dsi-noschemanote"
schema_caught() { # schema_caught <dsi>: 0 when the schema section, run with that dsi, reports its own FAIL line
  local o
  declare -F section_schema >/dev/null || return 1
  o="$(DSI="$1" section_schema || true)"
  grep -qxF 'FAIL a store whose sessions table lacks working_dir leaves a note naming the file' <<<"$o"
}
schema_caught "$root/dsi-noschemanote" && ok "control: a dsi without the schema note is caught" || bad "control: a dsi without the schema note is caught"

# neither GOOSE_PATH_ROOT nor DSI_GOOSE_DB: no default path is guessed, and dsi says so
if run -- --adapters=goose; then ok "dsi runs with neither GOOSE_PATH_ROOT nor DSI_GOOSE_DB"; else bad "dsi runs with neither GOOSE_PATH_ROOT nor DSI_GOOSE_DB" "$(cat "$root/out")"; fi
[[ "$(js 'len(d["sessions"])')" == 0 && "$(js 'd["adapter_errors"]')" == "{}" ]] && ok "with neither set, goose lists nothing and reports no error" || bad "with neither set, goose lists nothing and reports no error"
note="$(js 'd.get("adapter_notes", {}).get("goose", "")')"
[[ "$note" == *"not located"* && "$note" == *GOOSE_PATH_ROOT* && "$note" == *DSI_GOOSE_DB* ]] && ok "with neither set, adapter_notes.goose says sessions are not located and names both variables" || bad "with neither set, adapter_notes.goose says sessions are not located and names both variables" "got: $note"
grep -q 'goose sessions are not located' "$state/roster.md" && ok "with neither set, the roster says goose sessions are not located" || bad "with neither set, the roster says goose sessions are not located"
grep -q 'goose sessions are not located' "$root/out" && ok "with neither set, the run's output says goose sessions are not located" || bad "with neither set, the run's output says goose sessions are not located"
# a relative private root is ignored by goose (G9), so it counts as not set
if run "GOOSE_PATH_ROOT=relative/root" -- --adapters=goose; then ok "dsi runs with a relative GOOSE_PATH_ROOT"; else bad "dsi runs with a relative GOOSE_PATH_ROOT" "$(cat "$root/out")"; fi
[[ "$(js 'd.get("adapter_notes", {}).get("goose", "")')" == *"not located"* ]] && ok "a relative GOOSE_PATH_ROOT counts as not set" || bad "a relative GOOSE_PATH_ROOT counts as not set"
# a located store raises no note
if run "GOOSE_PATH_ROOT=$root/goose" -- --adapters=goose; then ok "dsi runs again with the private root"; else bad "dsi runs again with the private root" "$(cat "$root/out")"; fi
[[ "$(js 'd.get("adapter_notes", {}).get("goose", "")')" == "" ]] && ok "a located store raises no not-located note" || bad "a located store raises no not-located note"
store_check "after the last run" "$db" "$before"

# an immutable read cannot see writes still in a -wal file, so the reference says so, and the schema note, which is what an
# unreadable-looking store reaches, says its newest writes may be in a -wal file
tr '\n' ' ' <"$ADAPTERS_MD" | grep -qiE 'immutable[^.]*(cannot see|not see|miss)[^.]*-wal' && ok "adapters.md says an immutable read can miss writes not yet checkpointed from the -wal file" || bad "adapters.md says an immutable read can miss writes not yet checkpointed from the -wal file"
nowal="$(mktemp -d "$root/wal.XXXXXX")"
printf 'this is not a sqlite file\n' >"$nowal/junk.db"
run "DSI_GOOSE_DB=$nowal/junk.db" -- --adapters=goose || true
[[ "$(js 'd.get("adapter_notes", {}).get("goose", "")')" == *"-wal"* ]] && ok "the schema note says the newest writes may be in a -wal file" || bad "the schema note says the newest writes may be in a -wal file"

# the reference
grep -qE '^\| goose \|' "$ADAPTERS_MD" && ok "adapters.md has a goose row in the table" || bad "adapters.md has a goose row in the table"
grep -qE '^- \*\*goose\*\*' "$ADAPTERS_MD" && ok "adapters.md says where goose is read" || bad "adapters.md says where goose is read"
grep -q 'not located' "$ADAPTERS_MD" && ok "adapters.md says what dsi reports with no store set" || bad "adapters.md says what dsi reports with no store set"

echo "$pass passed, $fail failed (scratch: $root)"
[[ "$fail" -eq 0 ]]
