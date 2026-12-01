#!/usr/bin/env bash
# Prove the relay template carries the warning order (WARNO) form: a fixed first
# line, the five fields in order, what each field asks for, "to be determined" on
# Mission only, a "valid until" date on the last field, and the reference line an
# order carries when it follows a WARNO. Receivers key on this shape, so a field
# that is renamed, moved or dropped breaks them.
#
# These are checks that the document is well formed. They read one file and say
# nothing about whether any WARNO was sent or any act followed one.
#
# Usage: skills/director/scripts/verify-relay-template.sh   Exit nonzero on any miss. Reads only.
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
rt="$here/../reference/relay-template.md"
pass=0; fail=0
ok()  { echo "PASS $1"; pass=$((pass+1)); }
bad() { echo "FAIL $1${2:+ -- $2}"; fail=$((fail+1)); }

# One case per call, so every miss shows in one run. Each prints its reason on a miss.
# The program sits in its own function: bash 3.2 misreads a here-document inside $(...).
# It exits 3 on a miss, so a broken program (any other status) reads as broken and not
# as a finding about the template. -I keeps the working directory off its import path.
run_case() { # NAME
  python3 -I - "$rt" "$1" <<'PY'
import re, sys

path, case = sys.argv[1], sys.argv[2]
text = open(path, encoding="utf-8").read()
FIRST = "WARNO <short id>: <one line>"
NAMES = ["Situation", "Mission", "Execution", "Sustainment", "Command and signal"]

def need(cond, why):
    if not cond:
        print(why)
        sys.exit(3)

def squash(s):
    return " ".join(s.split())

def form():
    """The lines of the fenced block whose first line is the WARNO first line."""
    blocks = re.findall(r"^```[^\n]*\n(.*?)^```[ \t]*$", text, re.M | re.S)
    hits = [b.splitlines() for b in blocks if b.splitlines() and b.splitlines()[0].rstrip() == FIRST]
    need(len(hits) == 1, "want one fenced block whose first line is %r, found %d" % (FIRST, len(hits)))
    return hits[0]

def fields():
    """(name, body) for each labelled line of the form; indented lines continue a body."""
    out = []
    for line in form()[1:]:
        m = re.match(r"^([A-Za-z][A-Za-z ]*):(.*)$", line)
        if m:
            out.append([m.group(1), m.group(2)])
        elif line[:1].isspace() and out:
            out[-1][1] += " " + line
        else:
            need(not line.strip(), "a line in the WARNO form is neither a field nor a continuation: %r" % line)
    return [(n, squash(b)) for n, b in out]

def body(name):
    hits = [b for n, b in fields() if n == name]
    need(len(hits) == 1, "want one %r field in the WARNO form, found %d" % (name, len(hits)))
    return hits[0]

def asks(name, *phrases):
    b = body(name)
    missing = [p for p in phrases if p not in b]
    need(not missing, "the %s field does not ask for: %s" % (name, "; ".join(missing)))

if case == "first_line":
    form()
elif case == "five_fields_in_order":
    got = [n for n, _ in fields()]
    need(got == NAMES, "the WARNO fields are %s, want %s" % (got, NAMES))
elif case == "situation":
    asks("Situation", "why now")
elif case == "mission":
    asks("Mission", "what is coming", "end state")
elif case == "execution":
    asks("Execution", "initial intent", "tasks to start now", "boundary and files", "when the OPORD is expected")
elif case == "sustainment":
    asks("Sustainment", "resources to free or move", "proposal", "grant it needs")
elif case == "command_and_signal":
    asks("Command and signal", "issuer", "who acts", "reply address", '"valid until <date>; <role> re-checks then"')
elif case == "only_mission_may_be_to_be_determined":
    got = [n for n, b in fields() if "to be determined" in b]
    need(got == ["Mission"], "'to be determined' is allowed on %s, want Mission only" % got)
elif case == "order_that_follows_carries_the_reference_line":
    want = "An order that follows a WARNO carries the line `WARNO <id>`"
    need(want in squash(text), "the template does not say: %s" % want)
else:
    need(False, "unknown case")
PY
}
check() { # NAME BEHAVIOR
  local out rc=0
  out="$(run_case "$1" 2>&1)" || rc=$?
  case "$rc" in
    0) ok "$1" ;;
    3) bad "$1" "$2: $out" ;;
    *) bad "$1" "the check broke (exit $rc), which says nothing about the template: $out" ;;
  esac
}

check first_line "the WARNO form opens with its fixed first line"
check five_fields_in_order "the form has the five fields, in order, and no other"
check situation "Situation asks why now"
check mission "Mission asks what is coming and its end state"
check execution "Execution asks intent, start-now tasks, boundary and files, timeline"
check sustainment "Sustainment proposes each resource move with the grant it needs"
check command_and_signal "Command and signal names issuer, actors, reply address and the valid-until date"
check only_mission_may_be_to_be_determined "only Mission may read to be determined"
check order_that_follows_carries_the_reference_line "an order that follows a WARNO names it"

echo "verify-relay-template: $pass passed, $fail failed"
[[ $fail -eq 0 ]] || exit 1
