# Work that stalls until a human asks: obligations, watches and a clock

Status: design for review, 2026-12-14. Owner: the architect role. Docs only;
nothing is built by this document, and nothing in it takes effect on silence.
Commission: operator ask I-1154, routed by director (01M9TFED5S) through the team
supervisor (01M9TFF94H).

## 0. Why

The operator's question, verbatim: "so you're "changing" via memories and
context? we're here to make software OTHER people can use, and this problem
affects everyone else also, what do we need to do to fix this generally?"

Every director install has the same gap. Work restarts when a person types,
and at no other time. On 2026-12-14 one plan stalled four times, and the
operator's questions or director's own pane read were the only things that
restarted it. A fix
made of seat memory or role prose cannot help a second user, because their
seats do not hold this fleet's memory. The fix has to be records the software
keeps and a clock the software runs.

Most of the parts already exist in this repo. None of them runs. That finding
shapes the recommendation: the first slice is wiring and one small reader
change, not a new store.

## 1. The case

The source is the observation entry dated 2026-12-14, with its 15:15Z
addendum, in director's local observation log (`sim/notes/` is not tracked in
this repo, so the case is restated here). Four failures, one plan:

1. **A decision held only in context.** On 2026-12-11 at 16:57Z a team
   supervisor closed the I-1141 plan with four operator decisions in its
   result. Director opened no ledger row and wrote no card, and the decisions
   were lost when director's context was compacted. The seat's handoff then
   listed them as "the operator's I-1141 decisions". Each side believed the
   other held them.
2. **A request with no clock, to a seat that had left.** I-1153 (2026-12-14
   04:05Z) went FOR a supervisor seat that had handed off at 2026-12-13
   20:49Z. The REQUEST had no reply_by, and nothing checked for an AGREE. Ten
   hours passed in silence until the operator asked. A second instance
   happened the same day: 01M9SBMWZS was resent as 01M9TF3Z3X FOR the
   successor seat.
3. **External waits held only in prose.** Two employer infrastructure PRs
   passed review at head and then waited on a human merge. The only record
   of the wait was a seat handoff note, so they never reached the operator's
   list, and director later reported them as unreviewed.
4. **A seat stuck before its first poll.** The successor supervisor seat,
   spawned after the 2026-12-13 20:49Z handoff, sat on the development-channels
   startup prompt until director answered it at 2026-12-14 15:14Z. The team
   had no working supervisor for about 18 hours, and both I-1153 sends went
   unread. Nothing reported a seat stuck at startup: `never-polled` lists only
   seats that connected, and this one never did.

Under all four: nothing works a follow-up unless a human prompts.

## 2. Premises checked

One command each, run 2026-12-14 between 14:32Z and 14:45Z on kinu, read-only.
Director code read at `240729f`.

| # | claim | command | result |
|---|---|---|---|
| P1 | The ask ledger (`ask-ledger.md`, A1) is built | `grep -n alarmAfter cmd/director-mcp/askledger.go` | Built: one row per REQUEST from AGENT_AUDIT, `alarmAfter = 15 * time.Minute`, a past-sell_by alarm, a no-reply_by gap list and blocked-on chains. |
| P2 | The ask ledger runs | `director-mcp asks --json` | It does not. `reader_down: ["reader has not run: no pass is recorded"]`, with 0 rows. `~/.director/ask-ledger.json` does not exist, and no `ask-reader` process is running. |
| P3 | The standing-loop tick is built and scheduled | `ls skills/director/scripts/director-tick`; `ls ~/.director/state/loop-status.json` | The script exists. `loop-status.json` does not, so the tick has never written a status on this host. Its only install path is `director init --schedule`, which writes a launchd agent or a crontab line. Both are now barred fleet-wide (aae-orc `.claude/rules/no-launchd-or-cron.md`, operator 2026-11-23, I-707). |
| P4 | Approved-but-unmerged PRs are watched | `ls -la ~/.director/state/waiting-prs.json` | Last written 2026-11-02 07:34. `dws waiting write` has not run in six weeks. |
| P5 | `dws waiting` would have listed the two PRs | `sed -n 1525,1560p skills/director/scripts/dws`; `gh pr view 4219 4221 --json reviews,reviewDecision` | No. `approved_at` counts only APPROVED reviews at head. Both PRs carry only COMMENTED reviews at head (`REVIEW_REQUIRED`), because that org is COMMENT-only for agent reviewers. A PASS verdict there is invisible to this reader by design. |
| P6 | The intake ledger has close records | count of `asks.jsonl` | 1154 intakes and 935 close events; 219 are open. 182 of those are older than 7 days, and the oldest is I-1 (2026-10-28). I-1141 has no close event. |
| P7 | The workstream ledger held the plan | `grep -E 'I-1141\|I-1153\|4219\|4221' workstreams.jsonl` | Two rows, both opened 2026-12-14 at 14:28Z, after the operator's question. No earlier row existed. |
| P8 | A send FOR a handed-off seat is lost | `forfilter.go` header | Not by the filter. It delivers a predecessor's mail to its successor (same id, same replica index, another generation), and a name with no roster row goes to the supervisor of record. In this case the successor never reached the bus (failure 4), so the mail sat unread. The defect is that no one noticed the silence, not the routing. |
| P9 | The envelope can carry a typed result | `grep -n 'type Content' -A4 cmd/director-mcp/envelope.go` | `Content.Type` admits `result`, but `Data` is a free string. No field carries a decision. |
| P10 | The stall ring covers this | `docs/stall-ring.md` | It is off (`DIRECTOR_STALL_RING=1` only). It also covers a different stall: unread mail at a seat with no wait open. A request that was read and never answered is outside it. |
| P11 | A seat that never joined is reported | `skills/director/scripts/never-polled` header | No. It lists rows whose state is catching-up, which needs a presence row. A seat held at a startup prompt publishes none. |
| P12 | A detector for that seat exists and runs | `skills/director/scripts/roster-gap` header; `tail -3 ~/.director/state/roster-gap/launchd.out.log` | Built: it compares marvel's running claude seats with the roster and names each seat up more than 10 minutes with no row. It ran under launchd, and its log ends 2026-11-23 06:59, when launchd was barred. Its last run listed 42 of 64 seats with no row, so its raw output was mostly standing noise. Its header says `marvel get sessions --all-clusters` is refused inside a seat. |
| P13 | The startup prompt is answered automatically | `gh issue view 841`; `gh issue view 1728 -R ArcavenAE/marvel` | Two answers exist: the cast-launch helper, which director#841 (open) reports leaving five seats on the prompt on 2026-12-11, and marvel#1728 (merged), a daemon-side answer. Why neither answered this seat is not checked. |

Not checked: the supervisor's route ledger line 641 cited in the observation,
because that ledger lives on another host. The observation is the source for
failure 1's timeline.

## 3. Gap check of brief 3

Brief 3 is `continuous-custody-succession.md` (R-60 to R-66). It specifies a
store: an AGENT_AUDIT journal, a CUSTODY KV view, asks with a raiser, an owner
and a wake condition. It does not specify who reads the store, or when.

| need | brief 3 as written | what exists in code | what is missing |
|---|---|---|---|
| Failure 1: an answer that holds new decisions | An answered ask ages out of the view (CUST-F). That is the wrong outcome here: the answer opened four asks for the operator, and the store marks the work done. | `card-ingest` turns a seat's card file into a Desk card. `Content.Type=result` exists. | A rule that an answer can open asks, and a typed field the shim can read. The same failure was recorded on 2026-11-02 (I-146: 18 of 22 items unrouted for 21.4 h because "the ack that closed the analysis closed the only open ask"). |
| Failure 2: a REQUEST with no reply | An ask is a record (CUST-A), and section 5 checks after a shift that the successor holds the old seat's asks. | The ask ledger (P1) has a 15-minute unacked alarm and a no-reply_by gap. | Anything that runs it (P2). The post-shift check also runs at shift completion, so it misses an ask opened after the handoff, which is exactly I-1153. A send-time check is missing too. |
| Failure 3: waits on the outside world | A parked ask's wake condition must be externalized and may be "a machine predicate" (CUST-D, R-63). A merged PR is such a predicate. | `dws waiting write` (P4, P5) and `pr:` links on dws rows. | A record type for the wait: a passed review is not an ask in anyone's model, so nothing opens one. Also an evaluator. Section 4 leaves "who evaluates a machine-evaluable wake condition" open, and the existing reader does not see COMMENT-only verdicts. |
| Failure 4: a seat that never joined | Presence is the vacancy alarm (section 1.4): "The TTL tells the human (or a later supervisor) that the seat went silent". A successor that never joined has no presence to expire, and its predecessor left cleanly, so nothing goes silent. | `roster-gap` (P12) joins marvel's sessions to the roster. | A runner (P12), and a cut that separates a new seat that failed to join from the standing seats `roster-gap` already lists. |
| The clock | Not in scope. Section 4 lists the evaluator as an open question. | `director-tick` (P3) and the stall ring (P10). | A runner that does not depend on a human. The tick's scheduler path is barred, and by its design (standing loop, section 2) the tick "never sends or acks anything on the bus". Its output reaches no one until someone types. That is finding a53a's standing dissent, still open. |

**Verdict.** Brief 3 fixes failure 2 for an ask that already exists in custody
when a shift completes. It fixes none of the four as they actually happened.
It lacks four things:

- an answer that opens asks;
- a send-time check;
- a watch record;
- a clock that reaches someone without a prompt.

None of these contradicts brief 3. Each one is an addition.

## 4. The five candidates, tested

**C1. An obligation per REQUEST, settled by a correlated reply or an explicit
close, with a reply_by that surfaces when overdue.** Keep. The ask ledger is
already this obligation, keyed on the REQUEST's message id and closed by a
correlated AGREE, INFORM, REFUSE, FAILURE or CANCEL. Two changes. First, the
shim stamps a default reply_by when a REQUEST has none, instead of only listing
the absence as a gap. Second, an overdue row is sent to its asker, not only
printed. The default value is a convention, so it needs a ruling (section 8).

**C2. Address resolution that follows the successor chain, or refuses a send to
a handed-off seat.** Keep, narrowed. P8 shows delivery already follows the
chain on the read side. What is missing is the sender's knowledge. A send
addressed to, or FOR, a seat whose presence ended in a completed handoff
should return the successor's id in the send result ("delivered; this seat
handed off at T to S") and record S as the obligation's owner. A refusal would
strand the mail if the successor is not yet live, so the result warns and does
not refuse. #629 (team-scoped FOR) and #505 and #750 (successor resume floor)
are the read-side prior art, and this does not change them.

**C3. A typed result envelope whose decisions field goes straight to the
operator queue.** Keep. Add `decisions` to a `result` content: a list of
`{question, options, default, decider, valid_until}`. Each one opens an
obligation owned by the decider, and when the decider is the operator,
`card-ingest` writes a card file. The seat's prose stays as it is, and the
field is the part the software reads. The envelope schema changes, so this
needs a ruling.

**C4. External waits recorded as watches, not prose.** Keep. A watch is
`{subject, condition, owner, blocked_on, opened_by, valid_until}`. Examples:
`pr:<owner>/<repo>#<n>`, the conditions `merged` and `verdict-at-head`, and
`blocked_on` set to the operator or a seat. A reviewer's GATE for a PASS at
head opens one. Recording the verdict as a field, not inferring it from a
COMMENT body, is what makes COMMENT-only orgs work. The tick evaluates
watches, and a watch is a parked ask with a machine wake condition in brief
3's own terms (CUST-D).

**C5. A headless tick, run as a marvel scheduled role, that works the open
obligations and pages a human only for items blocked on a human.** Keep, with
one change to the standing-loop design. The tick may send exactly one INFORM
per pass to director's own address, carrying the set of overdue items, and
only when that set changed since its last send. The cue wakes director, and
director judges. The tick still never acts, merges, rings or writes the Desk.
It reminds (SOUL section 8, ADR-007). Without the send, the tick reaches no one
until someone types, which is the failure this design exists to remove. The
scheduled role is the barred launchd path's replacement, which
`no-launchd-or-cron.md` names. Off marvel, the same script runs under any
scheduler the host's owner allows (ADR-005).

## 5. The first slice

The smallest change that would have restarted all four stalls without the
operator:

**Slice 1: a scheduled tick that runs the readers already built, and one
INFORM.**

1. A scheduled role (cast as a headless director-tick role) runs, every 30
   minutes, `director-tick`, `director-mcp ask-reader --once` and
   `dws waiting write`, plus three new read-only checks:
   - **intakes:** an operator intake received after this slice ships, open
     more than 24 h, with no card, relay or row in `dws asks`. The 182 older
     open intakes (P6) are listed once, as a separate triage item, so the
     line starts honest and not as noise.
   - **reviewed-unmerged:** an open PR authored by the operator's identities
     in a watched repo, with a non-author review at its current head of any
     state but CHANGES_REQUESTED, and unmerged for more than 24 h. This reads
     GitHub, not dws rows, because P7 shows the rows did not exist.
   - **unjoined seats:** the tick runs `roster-gap` and keeps only seats
     created after a new profile key, `[loop] roster_since`, so the standing
     rows (P12) stay out of the signal. Where a seat cannot read marvel's
     sessions view, the runner passes the file `roster-gap --sessions` reads.
2. The tick sends one INFORM to director with the changed overdue set, by
   class: unacked REQUEST, past reply_by, open intake, reviewed-unmerged,
   unjoined seat.

Against the case:

| failure | caught by | when |
|---|---|---|
| I-1153 FOR a departed seat | ask-reader: unacked past 15 minutes | about 04:50Z on 2026-12-14, not 14:30Z |
| I-1141 decisions | intakes: open more than 24 h with no card | about 17:00Z on 2026-12-12, not 2026-12-14 |
| the two PRs | reviewed-unmerged | 24 h after the last review at head |
| the successor stuck at startup | unjoined seats, and indirectly the I-1153 alarm | the first tick past 10 minutes after its spawn, on the evening of 2026-12-13, not 15:14Z the next day |

What slice 1 does not do: it restarts work, and it types nothing. The decisions
are still prose, a request still goes out with no reply_by, and the PR verdict
is still inferred. Those are slices 2 to 5.

## 6. Build order

Flat tickets with blocks edges. None is filed; each is filed after review.

| # | slice | red test (fails today because) | blocked by |
|---|---|---|---|
| 1 | Scheduled tick: runs the built readers and the three new checks, and sends one INFORM on a changed set | `verify-director-tick.sh sends-one-inform-on-change` (the tick never sends) | ruling R1 |
| 2 | Default reply_by on REQUEST, and an overdue row sent to its asker | Go test `TestRequestWithoutReplyByGetsDefault` (the shim leaves it empty) | 1, ruling R2 |
| 3 | Send-time successor note: the send result names the successor of a handed-off seat, and the obligation records it as owner | Go test `TestSendToHandedOffSeatNamesSuccessor` (no such lookup) | 2 |
| 4 | `decisions` on a result content: each opens an obligation, and an operator decider gets a card file | Go test `TestResultDecisionsOpenObligations`; `verify-card-ingest.sh from-result-decisions` | 2, ruling R3 |
| 5 | Watch records opened by a PASS GATE and evaluated by the tick, including COMMENT-only orgs | `verify-director-tick.sh watch-verdict-at-head-unmerged` (no watch record) | 1, ruling R3 |
| 6 | Brief 3's CUSTODY view holds obligations, decisions and watches with owner_generation, and the post-shift check also runs at send time | Go test `TestPostShiftCheckSeesAskOpenedAfterHandoff` | 3, 4, 5 |

Slice 6 is brief 3 itself, narrowed to the record types slices 2 to 5 proved
are needed. The ask ledger's ASK_LEDGER KV, projected from AGENT_AUDIT, is
already brief 3's pattern for REQUESTs, so slice 6 extends that projection and
adds no new store.

## 7. A metric

**Human-resumed share.** A stall is an obligation, watch or intake that passes
its due time with no state change. It resumes at its next state change. The
stall counts as human-resumed when an operator intake that names it (by ask id,
message id or PR) lands between the due time and that change; otherwise it is
system-resumed. Report it weekly:

- human-resumed stalls divided by all resumed stalls;
- median and longest stall duration;
- stalls still open, by class.

Today's value is about 1.0 by construction: the case has four stalls, and a human
prompt or director's own hand resumed all four. Slice 1 should move it, and slices 2 to 5 should
shorten the durations. The tick computes it from the records it already reads.
It is a diagnostic, and no check fails on it (aae-orc
`.claude/rules/diagnostic-not-gate.md`).

## 8. Rulings needed

Recommendation valid until 2026-12-21; the architect seat re-checks it then.
Nothing takes effect on silence.

- **R1. The tick may send.** Change the standing-loop never-list from "sends
  nothing on the bus" to "sends at most one INFORM a pass to director, only
  when the overdue set changed". Default: yes. Alternative: the tick writes
  only files. That keeps today's a53a gap, so nothing reaches a session that
  nobody prompts.
- **R2. The default reply_by for a REQUEST with none.** Default: 4 hours.
  Alternatives: 24 hours; or no default, with an overdue alarm only at the
  existing 15-minute unacked mark.
- **R3. Envelope and GATE fields.** Add `decisions` to a `result` content, and
  a verdict field to the PASS GATE that opens a watch. Default: yes, additive,
  schema_version unchanged. Alternative: card files only, with no envelope
  field. That leaves the decisions reachable only by a seat that remembers to
  write the card, which is failure 1.

## 9. Root causes, one issue each

Filed as #847 to #850, in this order.

1. **Nothing runs the follow-up readers without a human.** P2, P3, P4, P12.
   Failure 4 is a fourth instance: `roster-gap` was built to catch it and
   stopped when launchd was barred. Prior art: finding-director-a53a,
   `director-standing-loop.md`, `roster-gap.md`.
2. **A seat's result has no field for the decisions it hands back.** Failure
   1, P9. Prior art: the I-146 observation of 2026-11-02, R-126, R-127, R-137.
3. **A REQUEST carries no obligation the sender is told about.** Failure 2,
   P1, P8. Prior art: R-21, R-60 to R-64, #505, #629, #750.
4. **A wait on the outside world has no record and no evaluator.** Failure 3,
   P5. Prior art: R-63, `dws waiting`.

Failure 4 has a second cause, the startup prompt itself (P13). That cause is
director#841 and marvel#1728, already filed. This design adds no issue for it,
because the stall it covers is the one that goes unreported.

## 10. Candidate requirements

Provisional tags. Numbers are assigned at harvest.

- **STALL-A.** An answer may open asks. A result that carries decisions opens
  one obligation per decision, owned by the decider, in the same act that
  closes the ask it answers. Source: OBSERVED (I-146 on 2026-11-02; I-1141 on
  2026-12-11).
- **STALL-B.** A follow-up reader that nothing runs is not a follow-up. Every
  reader that finds overdue work has a runner that does not depend on a
  prompt, and its output reaches a session by the bus. Source: OBSERVED (P2,
  P3, P4).
- **STALL-C.** A send to a seat that has handed off tells the sender who
  holds the seat now. Source: OBSERVED (I-1153, 01M9SBMWZS).
- **STALL-D.** A wait on the outside world is a record with a machine
  condition, opened by the act that created it, such as a PASS GATE. Source:
  OBSERVED (the two PRs). Sharpens R-63.
- **STALL-E.** The share of stalls a human prompt resumed is measured and
  reported, never gated. Source: JUDGMENT.
- **STALL-F.** A seat that is running and has not joined the bus within a
  bound is reported by the system that started it, or by a reader that joins
  the two lists. Source: OBSERVED (failure 4; P11, P12).

## 11. Dissent and open questions

- The reviewed-unmerged check in slice 1 counts any review at head as a
  possible PASS, so it will list PRs whose COMMENT was a fail. That is
  accepted noise until slice 5 records the verdict. One could argue for
  waiting for slice 5 instead. I recommend the noise, because the PRs in the
  case waited about a day.
- The tick sending to director makes director the single reader. On an
  install without a director session, the INFORM waits like any other mail.
  A page to the operator's own channel, outside the bus, is not designed here.
- Write-through cost (brief 3, section 4) is untouched. Slice 1 adds no
  writes to the bus beyond one INFORM a changed pass.
