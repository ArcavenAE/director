# The question record

A file that keeps each question put to the operator, and each answer, so that
an open question stays in view until something closes it. It is off unless the
shim starts with `DIRECTOR_QUESTIONS=1`. Unset, the tools are not offered and
nothing is written.

This page is the authority on the format of the file.

## Where it is

`questions.jsonl` in the seat's state directory: the directory the seat keeps
its own records in, or `DIRECTOR_STATE` when set. Beside it are
`questions.lock` and `questions.next`, the number counter.

## Writing and reading

Tools: `record_question` (returns the Q number; with `q`, revises that
question) and `close_question` (closes with an answer and a reason, or reopens).

The subcommand does the same without a bus:

```
director-mcp questions record --text <text> [--option <o>]... [--raised-by <message id>]...
director-mcp questions close --q Q-3 --as answered --reason <answer>
director-mcp questions list [--json]
director-mcp questions import <path>
director-mcp questions repair [--to <n>]
```

So that a question can be read cold, `record` also takes `--project`,
`--feature` and `--if-nothing` (what happens if nothing is decided), and
`record_question` takes `project`, `feature` and `if_nothing`. All are optional,
and a row without them is valid. `list --json` gives these three, `recommend`,
`valid_until` and `reply_by` (when work stops without an answer) on each question
that has them. A revision that leaves one out
keeps the earlier value. `import` does not set them.

Run it with the seat's identity variables: they decide which directory it uses
and who each row says wrote it.

A tool or subcommand returns success only after the row is synced to disk. On
"not confirmed" the row may or may not be there. For a record or a close, repeat
the call with the same `op`, never a new one, and the same other arguments; a
repeat that differs is refused. `import` and `repair` take no `op`: run the same
command again.

## Rows

One JSON object per line, append only. Nothing rewrites a line. A reader folds
the whole file.

Every line carries:

| field | required | meaning |
|---|---|---|
| `schema` | yes | format number, now 1 |
| `event` | yes | what happened, below |
| `at` | written lines | RFC 3339 time, UTC. On a `close` made by import it is the register's time, turned to UTC, or kept as written when it is not RFC 3339 (and the time of the write when the register gives none) |
| `by` | written lines | who wrote it, below |

`by` is taken from the writer's own environment, never from the caller's
arguments: `agent_id`, `instance`, `cluster` (always present, empty when no
cluster is set). A
write by the subcommand has no shim: it carries `via: "cli"`, and its
`instance` is one made for that process.

Events. `record`, `revise`, `close`, `reopen`, `baseline` and `import_other` are
written by the tools and the subcommand. `open`, `cancel`, `ack`, `reply` and `run` are for
rows taken from mail; a reader handles them, and nothing writes them yet. The
names `claim` and `release` are reserved: nothing writes them now.

| event | required | optional |
|---|---|---|
| `record` | `op`, `q`, `text` (left out when an imported question has none) | `options`, `recommend`, `valid_until`, `reply_by`, `raised_by`, `ask`, `card`, `waits_on`, `project`, `feature`, `if_nothing`, `source`, `unchecked` |
| `revise` | `op`, `q`, `text` | the optional fields of `record` |
| `close` | `op`, `q` or `key`, `decision`, `as`, `reason` | `ref`, `basis` (required with `as: director`), `source` |
| `reopen` | `op`, `q` or `key`, `decision`, `reason` | `ref` |
| `baseline` | `op`, `q`, `reason` | |
| `import_other` | `op`, `source` | `q` |
| `open` | `key` | `tier`, `sequence`, `sender`, `performative`, `shown_class`, `shown_reason`, `kind`, `sent_at`, `read_at`, `reply_by`, `line`, `question`, `parts`, `run`, `n` |
| `cancel` | `key`, `cancel_id` | `sender`, `read_at`, `run`, `n` |
| `ack` | `key`, `reply_id` | `run`, `n` |
| `reply` | `key`, `reply_id` | `performative`, `run`, `n` |
| `run` | `run` | |

Types: `schema`, `sequence`, `parts`, `decision` and `n` are numbers;
`options` and `raised_by` are arrays of strings; `unchecked` is a boolean; `by`
and `sender` are objects; every other field is a string. A field with no value
(empty, zero or false) is left out, except `schema`, `event` and `by.cluster`.

`sender` is `agent_id`, `role`, `workspace`. `as` is `answered`, `director`
(answered for the operator by the seat that directs), `withdrawn`,
`superseded` or `not-a-question`.

A reader that meets a field or an event it does not know keeps it and goes on.
It never fails on one. A row of an unknown event is left out of the state and
counted (`unknown_rows`). A row with an unknown field is read, and counted too.
An unknown field inside `by` or `sender` is the exception: it stays in the file,
and the reader neither shows nor counts it. A line that is not a JSON object,
`null` included, is counted (`unreadable_lines`) and skipped. A higher `schema`
is read the same way.

## Ids

`op` is a random id and the key of a tool event: the same `op` counts once.
`q` (`Q-<n>`) is a label for people, minted by the one file it lives in. Two
files can mint the same number, so a reader that merges files must key on `op`.
Nothing here merges files.

## State

The state of a row depends on the set of its events, not their order in the
file, with one exception: of two lines that differ and share an `op` (or, for
`open`, a `key`; for `ack` and `reply`, a `key` and `reply_id`; for `cancel`, a
`cancel_id` and `read_at`), the first in the file stands. The tools refuse to
write such a pair under one `op`. The first line that applies:

| condition | state |
|---|---|
| no `open` or `record` | not shown; a reply or ack counts as unmatched |
| the highest `decision` is a `close` | `closed`, with its `as` |
| a `cancel` from the asker | `withdrawn` |
| a `reply` other than QUERY | `answered` |
| a QUERY `reply` | `asked_back` |
| an `ack` | `acknowledged` |
| otherwise | `open` |

After a `reopen`, a `reply`, `ack` or `cancel` counts only if it happened later.

## The counter

A number is written to `questions.next` before its row, so a crash skips a
number and never repeats one. When the counter and the highest recorded number
disagree by more than that, no number is given: `questions repair` prints both,
and `questions repair --to <n>` sets both.

## Import

`questions import <path>` reads a register kept by hand, one JSON object per
line, in either of two shapes:

- `{"q_id": "Q-12", "opened_at": ..., "text": ...}`
- `{"event": "opened" or "closed", "id": "Q-12", "at": ..., "ref": ..., "text": ...}`

It keeps the ids. A question with a `closed` row arrives closed, with that
row's time, `ref` and `text` as its answer (`closed in the imported register`
when that text is empty). A second `closed` row for an id is kept as a further
decision, the later line standing; what is already imported keeps its
order, whatever the register does later: a line added above it, lines swapped,
or an exact copy of an older line. For such a copy, an import into an empty
record could give another answer. A line added above an imported one is not
taken and stays only in the register. In both cases the id is reported as
`closed_more_than_once`. A question already decided with the tools keeps that
decision. Every other one arrives open and
`unchecked`, and `list` shows those apart until the question is revised or
closed. An object in neither shape is kept whole in `source` as an
`import_other` row, counted and reported by line number. A line that is not
JSON stops the import, and so do two different texts for the same id inside the
register, or an id already held with other text. Run again, it adds only what
is missing. While a file named
`questions-interim.jsonl` sits in the state directory and nothing is recorded,
no number is given until `import` has run.
