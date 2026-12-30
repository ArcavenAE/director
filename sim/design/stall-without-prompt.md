# Work that stalls until a human asks: obligations, watches and a clock

Status: design for review, 2026-12-14, revised the same day after reviews
6333230780 and 6334265481 and director's count of seats at the startup prompt.
Owner: the architect role. Docs only; nothing is built by this document, and
nothing in it takes effect on silence. Commission: operator ask I-1154, routed
by director (01M9TFED5S) through the team supervisor (01M9TFF94H).

## 0. Why

The operator asked for a general fix. A change held in one fleet's memories and
context does not help other people who use the software, and they have the same
problem.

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
3. **External waits held only in prose.** Two PRs outside this repo
   passed review at head and then waited on a human merge. The only record
   of the wait was a seat handoff note, so they never reached the operator's
   list, and director later reported them as unreviewed.
4. **A seat stuck before its first poll.** The successor supervisor seat,
   spawned after the 2026-12-13 20:49Z handoff, sat on the development-channels
   startup prompt until director answered it at 2026-12-14 15:14Z. The team
   had no working supervisor for about 18 hours, and both I-1153 sends went
   unread. Nothing reported a seat stuck at startup: `never-polled` lists only
   seats that connected, and this one never did.

   This seat was one of 30. Director's count on 2026-12-14 (01M9TR7JZ3) found
   seats on the same prompt on all three clusters: 22 on corporate (4 new seats
   of one team, 13 of another including its supervisor, 5 of a third including
   its supervisor), 7 on mokuzai including a team supervisor, and 1 on kinu.
   They had waited from 5 hours to 1 day 21 hours. Whole teams had no working
   supervisor, and sends to the predecessors sat unread. Director answered all
   30 between 15:14Z and 17:06Z, under ruling I-41. Director found them by
   reading each seat's pane, because `marvel get sessions` shows a blank
   context and model for these seats and also for some healthy idle ones, so
   the blanks alone prove nothing. Director's reading: failure 4 is the
   dominant stall of the day, not an edge case.

Under all four: nothing works a follow-up unless a human prompts.

## 2. Premises checked

One command each, run 2026-12-14 between 14:32Z and 14:45Z on kinu, read-only.
Director code read at `240729f`.

In this table `<n1>` and `<n2>` are the numbers of the two PRs.

| # | claim | command | result |
|---|---|---|---|
| P1 | The ask ledger (`ask-ledger.md`, A1) is built | `grep -n alarmAfter cmd/director-mcp/askledger.go` | Built: one row per REQUEST from AGENT_AUDIT, `alarmAfter = 15 * time.Minute`, a past-sell_by alarm, a no-reply_by gap list and blocked-on chains. |
| P2 | The ask ledger runs | `director-mcp asks --json` | It does not. `reader_down: ["reader has not run: no pass is recorded"]`, with 0 rows. `~/.director/ask-ledger.json` does not exist, and no `ask-reader` process is running. |
| P3 | The standing-loop tick is built and scheduled | `ls skills/director/scripts/director-tick`; `ls ~/.director/state/loop-status.json` | The script exists. `loop-status.json` does not, so the tick has never written a status on this host. Its only install path was `director init --schedule --yes`, which wrote a launchd agent or a crontab line. Both are now barred fleet-wide (aae-orc `.claude/rules/no-launchd-or-cron.md`, operator 2026-11-23, I-707), and the command now only prints the entry. |
| P4 | Approved-but-unmerged PRs are watched | `ls -la ~/.director/state/waiting-prs.json` | Last written 2026-11-02 07:34. `dws waiting write` has not written in six weeks. That does not prove it never ran: it writes nothing when any linked PR is unreadable. The tick never ran (P3), so the conclusion holds. |
| P5 | `dws waiting` would have listed the two PRs | `sed -n 1525,1560p skills/director/scripts/dws`; `gh pr view <n1> <n2> --json reviews,reviewDecision` | No. `approved_at` counts only APPROVED reviews at head. Both PRs carry only COMMENTED reviews at head (`REVIEW_REQUIRED`), because agent reviewers only comment in that repository. A PASS verdict there is invisible to this reader by design. |
| P6 | The intake ledger has close records | count of `asks.jsonl` | 1154 intakes and 935 close events; 219 are open. 182 of those are older than 7 days, and the oldest is I-1 (2026-10-28). I-1141 has no close event. |
| P7 | The workstream ledger held the plan | `grep -E 'I-1141\|I-1153\|<n1>\|<n2>' workstreams.jsonl` | Two rows, both opened 2026-12-14 at 14:28Z, after the operator's question. No earlier row existed. |
| P8 | A send FOR a handed-off seat is lost | `forfilter.go` header | Not by the filter. It delivers a predecessor's mail to its successor (same id, same replica index, another generation), and a name with no roster row goes to the supervisor of record. In this case the successor never reached the bus (failure 4), so the mail sat unread. The defect is that no one noticed the silence, not the routing. |
| P9 | The envelope can carry a typed result | `grep -n 'type Content' -A4 cmd/director-mcp/envelope.go` | `Content.Type` admits `result`, but `Data` is a free string. No field carries a decision. |
| P10 | The stall ring covers this | `docs/stall-ring.md` | It is off (`DIRECTOR_STALL_RING=1` only). It also covers a different stall: unread mail at a seat with no wait open. A request that was read and never answered is outside it. |
| P11 | A seat that never joined is reported | `skills/director/scripts/never-polled` header | No. It lists rows whose state is catching-up, which needs a presence row. A seat held at a startup prompt publishes none. |
| P12 | A detector for that seat exists and runs | `skills/director/scripts/roster-gap` header; `tail -3 ~/.director/state/roster-gap/launchd.out.log` | Built: it compares marvel's running claude seats with the roster and names each seat up more than 10 minutes with no row. It ran under launchd, and its log ends 2026-11-23 06:59, when launchd was barred. Its last run listed 42 of 64 seats with no row, so its raw output was mostly standing noise. Its header says `marvel get sessions --all-clusters` is refused inside a seat. |
| P13 | The startup prompt is answered automatically | `gh issue view 841`; `gh pr view 1728 -R ArcavenAE/marvel`; `marvel get sessions -o json` on kinu, reading `harness_state`; marvel `internal/panestate/patterns/claude/` at main | Two answers exist: the cast-launch helper, which director#841 (open) reports leaving five seats on the prompt on 2026-12-11, and marvel#1728 (merged), a daemon-side answer. That answer acts only on a parked `dev-channels-consent` verdict from marvel's harness-state watchdog (`harness_state`, marvel `internal/api/types.go:396-400`). The pattern exists only for claude 2.1.310 and 2.1.345. On kinu all 8 claude seats with a `harness_state` read `uncovered` (2.1.333 to 2.1.346), and review 6336244151 found all 16 on mokuzai `uncovered` (2.1.330 to 2.1.346). So the answerer most likely never fired for the 30 seats. This is inferred: their own versions were not read. Why the cast-launch helper missed them is not checked. |
| P14 | A scheduled tick can read every cluster's sessions | marvel `cmd/marvel/fanout.go:414-416` at `43b20f2f`; `roster-gap` line 149 | No. `fanOutRefusals` refuses a view across clusters whenever `MARVEL_SESSION` is set, and marvel sets it on every session it launches, a scheduled role included. `roster-gap` with no `--sessions` always asks for `--all-clusters`, so inside a role it must be handed a file. A role can read its own cluster with `marvel get sessions -o json`, and `roster-gap` takes that bare list. |
| P15 | `roster-gap` can tell a seat at the startup prompt | `roster-gap` header and `pane_state`; marvel `internal/devchan/devchan.go` | Not yet. Its pane reader (`$ROSTER_GAP_PANE`) separates only "no director MCP configured" from a missed join, and with no reader every seat is "reason unknown". marvel's answerer matches the screen as the pattern `dev-channels-consent` with the line `Channels: server:director`, so the text to match exists. |
| P16 | The intakes check as first drafted would list I-1141 | `grep -n 'I-1141' sim/notes/relay-log.md` | No. I-1141 has three relay entries (R-10148 to R-10150, 16:51Z to 16:55Z on 2026-12-11), so a filter of "no card, relay or row" skips it. |
| P17 | The reviewed-unmerged check as first drafted would list both PRs | `gh pr view <n1> <n2> -R <org>/<repo> --json author,reviews` | No. The second is authored by the operator's identity and reviewed by the review lane's bot identity, so it is listed. The first is authored by the bot identity, and its only reviews at head are by the same identity, so a "non-author review" filter skips it. |
| P18 | The tick already writes the waiting list | `director-tick` lines 14 and 287 | Yes. Its `waiting_write` step runs `dws waiting write`, so slice 1 does not call it again. |

Not checked: the supervisor's route ledger line 641 cited in the observation,
because that ledger lives on another host. The observation is the source for
failure 1's timeline. Director's count of the 30 seats (01M9TR7JZ3) is
director's own pane read, restated here and not repeated.

## 3. Gap check of brief 3

Brief 3 is `continuous-custody-succession.md` (R-60 to R-66). It specifies a
store: an AGENT_AUDIT journal, a CUSTODY KV view, asks with a raiser, an owner
and a wake condition. It does not specify who reads the store, or when.

| need | brief 3 as written | what exists in code | what is missing |
|---|---|---|---|
| Failure 1: an answer that holds new decisions | An answered ask ages out of the view (CUST-F). That is the wrong outcome here: the answer opened four asks for the operator, and the store marks the work done. | `card-ingest` turns a seat's card file into a Desk card. `Content.Type=result` exists. | A rule that an answer can open asks, and a typed field the shim can read. The same failure was recorded on 2026-11-02 (I-146: 18 of 22 items unrouted for 21.4 h because "the ack that closed the analysis closed the only open ask"). |
| Failure 2: a REQUEST with no reply | An ask is a record (CUST-A), and section 5 checks after a shift that the successor holds the old seat's asks. | The ask ledger (P1) has a 15-minute alarm for a REQUEST with no AGREE or status reply and a no-reply_by gap. | Anything that runs it (P2). The post-shift check also runs at shift completion, so it misses an ask opened after the handoff, which is exactly I-1153. A send-time check is missing too. |
| Failure 3: waits on the outside world | A parked ask's wake condition must be externalized and may be "a machine predicate" (CUST-D, R-63). A merged PR is such a predicate. | `dws waiting write` (P4, P5) and `pr:` links on dws rows. | A record type for the wait: a passed review is not an ask in anyone's model, so nothing opens one. Also an evaluator. Section 4 leaves "who evaluates a machine-evaluable wake condition" open, and the existing reader does not see COMMENT-only verdicts. |
| Failure 4: a seat that never joined | Presence is the vacancy alarm (section 1.4): "The TTL tells the human (or a later supervisor) that the seat went silent". A successor that never joined has no presence to expire, and its predecessor left cleanly, so nothing goes silent. | `roster-gap` (P12) joins marvel's sessions to the roster. | A runner on every cluster, since no session can read across clusters (P14); a pane class for the startup prompt (P15); and a cut that separates a new seat that failed to join from the standing seats `roster-gap` already lists. |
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

**Slice 1: seats stuck before they join, found on every cluster; the readers
already built, run without a person; and one INFORM.**

Failure 4 leads the slice. It held 30 seats and four team supervisors on one
day (section 1), and it also explains failure 2: mail to a seat that never
joined is never read.

1. **Unjoined seats, one check per cluster.** No marvel session can read
   another cluster's sessions (P14), so a single tick cannot do this. Each
   cluster runs its own instance of the check, as a scheduled role on that
   cluster, every `tick_interval` minutes. Each instance:
   - writes its own cluster's `marvel get sessions -o json` to a file and runs
     `roster-gap --sessions <file> --roster <file>` with that cluster's roster;
   - names the pane reader, a wrapper over `marvel capture` on the same
     cluster, through `$ROSTER_GAP_PANE`;
   - gains a fourth `roster-gap` class, "at the startup prompt", for a pane
     that shows marvel's `dev-channels-consent` screen with the line
     `Channels: server:director` (P15). The pane is the evidence. A blank
     context and model in the sessions view is not, since healthy idle seats
     show the same blanks. The class is a text match on the pane. It does not
     reuse marvel's `harness_state` verdict, because that verdict is gated on
     pattern coverage, and each new claude release falls outside the coverage
     until a pattern is added (P13);
   - reports a seat at the startup prompt at any age. It reports a rowless seat
     of another class only when that seat was created after a new profile
     key, `[loop] roster_since`, so the standing rows (P12) stay out of the
     signal. The "no director MCP configured" class goes to the status file and
     not to the INFORM, since such a seat never joins by design;
   - sends its own INFORM to director when its set changes (item 4).

   The catch table names the clusters covered: every cluster that runs an
   instance, which is kinu, mokuzai and corporate in this case. A cluster
   with no running instance is not covered, and nothing in slice 1 notices
   that (section 11). An instance answers nothing on the prompt. Answering stays with marvel#1728
   and director#841, and with director under ruling I-41.
2. **The ask reader as a running loop.** `director-mcp ask-reader` runs
   continuously as a marvel native service on director's cluster, not as
   `--once` inside a 30-minute tick. Its owner resolution assumes a pass about
   every 30 seconds (`resolveMargin`, `askledger.go:21-26`), so a 30-minute
   cadence would miss short-lived presence. The tick reads `asks --json`, and a
   `reader_down` entry there is a gap in the tick's status, not zero alarms.
3. **Two checks on director's cluster,** run by `director-tick` beside its
   existing steps (which already include `dws waiting write`, P18):
   - **intakes:** an operator intake received after this slice ships with no
     close event 24 h after the latest of its receipt and its last relay-log
     entry. A card, relay or row does not excuse it: I-1141 had three relay
     entries (P16). The 182 older open intakes (P6) are listed once, as a
     separate triage item, so the line starts honest and not as noise.
   - **reviewed-unmerged:** an open PR whose author is in a new profile key,
     `[loop] watch_authors`, in a repo matching `[loop] watch_repos`. The
     author set holds the operator's own logins and the review lane's bot
     identity, since that identity opens PRs too (the first PR in P17). The PR needs a review at its current head of any state but
     CHANGES_REQUESTED, unmerged for more than 24 h. The review counts when its
     author is not the PR's author, or when its author is in a new profile key,
     `[loop] reviewer_identities`, even if that identity also opened the PR
     (P17). This reads GitHub, not dws rows, because P7 shows the rows did not
     exist.
4. **One INFORM a changed set.** Each instance sends one INFORM to director
   when its overdue set changed, by class: no AGREE or status reply in 15
   minutes, past reply_by, open intake, reviewed-unmerged, at the startup
   prompt, unjoined for another reason.

Against the case:

| failure | caught by | clusters | when |
|---|---|---|---|
| the 30 seats at the startup prompt, the successor among them | unjoined seats, by pane | each seat's own cluster: corporate, mokuzai, kinu | the first pass of that cluster's instance after the seat is 10 minutes old, so within about 40 minutes of each spawn, not 5 hours to 1 day 21 hours later |
| I-1153 FOR a departed seat | the ask reader: no AGREE or status reply in 15 minutes; and the successor's row above | kinu | the alarm at about 04:20Z, sent by the next pass, about 04:50Z on 2026-12-14, not 14:30Z |
| I-1141 decisions | intakes: no close 24 h after the last relay entry | kinu | about 17:00Z on 2026-12-12, not 2026-12-14 |
| The second PR in P17 | reviewed-unmerged: a non-author review | kinu | 24 h after the last review at head |
| The first PR in P17 | reviewed-unmerged: its author, the bot identity, is in `watch_authors`, and its review is by the same identity listed in `reviewer_identities` | kinu | 24 h after the last review at head |
| a non-claude seat (codex, for one) stuck before its first poll | not caught | none | outside slice 1: `roster-gap` keeps only sessions whose runtime Name or Command names claude (`is_claude`, lines 87-94). No case in section 1 had this shape; follow-up F-CODEX in section 11 |

What slice 1 does not do: it restarts work, and it types nothing. It answers no
prompt. The decisions are still prose, a request still goes out with no
reply_by, and the PR verdict is still inferred. Those are slices 2 to 5.

## 6. Build order

Flat tickets with blocks edges. None is filed; each is filed after review.

| # | slice | red test (fails today because) | blocked by |
|---|---|---|---|
| 1 | The unjoined-seats check on every cluster, with the startup-prompt pane class; the ask reader as a running loop; the intakes and reviewed-unmerged checks; one INFORM on a changed set | `verify-director-tick.sh sends-one-inform-on-change` (the tick never sends); `verify-roster-gap.sh startup-prompt-class` (no such class) | ruling R1 |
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
  existing 15-minute no-reply mark.
- **R3. Envelope and GATE fields.** Add `decisions` to a `result` content, and
  a verdict field to the PASS GATE that opens a watch. Default: yes, additive,
  schema_version unchanged. Alternative: card files only, with no envelope
  field. That leaves the decisions reachable only by a seat that remembers to
  write the card, which is failure 1.

## 9. Root causes, one issue each

Filed as #847, #848, #849 and #928, in this order.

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
  the two lists, on every cluster where seats run, with the seat's pane as the
  evidence of why. Source: OBSERVED (failure 4, 30 seats on three clusters;
  P11, P12, P14, P15).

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
  writes to the bus beyond one INFORM a changed pass from each instance.
- One instance per cluster multiplies the runner's cost by the number of
  clusters. If marvel can schedule only an agent console (ticket premise), that
  is a model turn per cluster per pass. The alternative is one reader with the
  cross-cluster view, which today only the operator can run (P14). I recommend
  the per-cluster instances, because the 30 seats spanned all three clusters.
- A cluster whose instance is not running is not covered, and slice 1 has no
  check for that. Watching the watchers is left to marvel's own view of its
  scheduled roles.
- `[loop] reviewer_identities` lets the review lane's bot identity count its
  own review of a PR it opened. That is the shape of the first PR in P17, and it is the
  ordinary shape for any PR that identity authors. It adds no new noise class
  beyond the COMMENT-that-was-a-fail item above.
- **Slice 1 covers claude seats only.** The Codex lane's review 6335643146
  noted that `roster-gap` reads only sessions that pass `is_claude`. I state
  the limit, not widen it, because it is the smaller change and the wider one
  has nothing to match yet. The startup prompt in failure 4 is claude's
  development-channels prompt, which marvel#1728 matches. All 30 seats sat on
  that prompt, so the slice-1 rows hold. No stuck screen for a codex seat has
  been observed, so a pane class for one would be a guess. A related codex case
  is a seat that joins but cannot be woken: the product reviewer's own cue
  stays off on "protocol 2025-06-18 not verified". That seat has presence, so
  it is a different stall from failure 4.
  **Follow-up F-CODEX**, filed as its own flat ticket after #846 clears
  review, blocked by the slice-1 unjoined-seats ticket. Widen `roster-gap`'s
  runtime predicate to every runtime the roster expects. Add a pane class per
  runtime once that runtime's stuck screen has been seen. Report a seat whose
  director cue is off as its own class.
- **An `uncovered` harness state is a second signal, left out of slice 1.**
  marvel's sessions view already carries `harness_state`. A seat whose state
  reads `uncovered` runs a harness version with no screen patterns, so marvel
  cannot see that seat parked at any prompt, the startup prompt included
  (P13). The per-cluster instance could count those seats beside its pane
  read at no extra cost. I leave it out of slice 1 because on 2026-12-14
  every claude seat read on kinu and mokuzai was `uncovered`, so the signal
  would list the whole fleet. It would say "marvel's answerer is blind here",
  not "this seat is stuck".
  **Follow-up F-UNCOVERED**, a flat ticket filed after #846 clears review,
  blocked by the slice-1 unjoined-seats ticket. Report the count of
  `uncovered` seats per harness version as one line in the status file, and
  route a new uncovered version to marvel's pattern owners.
