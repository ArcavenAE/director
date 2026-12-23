# Director token use: seeing at a glance what the seat spends and what director-mcp puts in its context

- **Status:** idea (pre-hypothesis, no commitment).
- **Date:** 2026-12-15
- **Subject:** director. The sources are director's own: the director seat's turns, what director-mcp (the shim the seat's harness loads) returns into that seat's context, and the standing hook's output, which a plugin hook prints into it.
- **Asked by:** the operator, relayed by director. Verbatim: "same idea for director, we should be able to easily know how director (seat and mcp) tokens are used".
- **Sibling:** beadle's idea "Refresh token attribution: how to tell what beadle spends from what it spends it on" (in beadle's graph, not yet merged when this was written). It asks the same question for board refreshes. It uses beadle's field names, mapped as follows. `spender` is `director` for everything in this file. `component` is director's sub-split of that spender: `director-seat`, `director-mcp` or `standing-hook`. `target_group` has no counterpart for director, since a director turn is not spent on one project's board; whether it should carry the team or workspace a seat serves is an open question below, and until it is answered a report leaves it empty. The consumers are the same.
- **Related, in this graph:** finding-023 (every supervisor pays to read other supervisors' global traffic), finding-director-3vlc (idle seats pay for empty bus waits), question-director-idle-wait-spend, role-lifetime-economics and agent-bus-message-truncation.

## The operator's words

The operator said the same thing about beadle first, and then added a second note on how both fit together: "this relates to other prior art and ideas for 'like performance profiling but for ai and token use'". On beadle's idea the operator named the consumers this way: "including in our ai reports and ai usage and ai cost reports and also by critic". This file calls them "the operator's AI usage and cost reports" and critic.

## The problem

The director seat's tokens go into one number per session. That number cannot say whether a day's spend was drains, reads of scripts and files, relays, sweeps, the text that director-mcp tools handed back (message bodies, roster and inbox summaries), or the standing hook's output. Those three sources need telling apart, because they are fixed in different places. The seat's own turns change with its role text and its habits. What director-mcp returns changes with director's code, which director owns. The hook's output changes with the standing hook script, which director also owns.

## Three sources

- **The director seat itself.** Its turns: draining the inbox, reading files and script output, relaying to other seats, and the sweeps it runs. Spend here is the model's output plus the context it carries from turn to turn.
- **director-mcp.** What a tool result puts into the seat's context: message bodies drained from the bus, and a roster or an inbox summary. A result is paid for once when it arrives and again, as cache reads, on every later request while it stays in the context. So a large result costs more than its size alone says.
- **The standing hook.** A plugin hook (`hooks.json`, on UserPromptSubmit and SessionStart), not a director-mcp call: it prints a clock line, an age line, a checklist and several status lines on each prompt in the director session, and makes no tool call. A shim meter does not see it, and filing it under `director-mcp` would misattribute it, so it has its own component. It is paid like a tool result: once on arrival and again as cache reads while it stays in the context.

Two measurements already in this graph show how large two of the sources can be, and neither was made to split them. finding-023 measured about 90k characters in one drain call and 552 KB over six batches, mostly traffic for other teams. finding-director-3vlc measured idle seats at about 55 requests an hour on empty waits. finding-023 measured one cluster during one pause, and finding-director-3vlc measured one host from transcript structure, plus another host's counts relayed.

## One span label in a profiling picture

This is one label of a larger picture: performance profiling, but for AI and token use. Related work, each read in its own graph or described by title:

- The orchestrator idea on token work profiling (cited by title only; it is in a private repository). It covers token use by section of work, clustering and hot-path detection. A drain, a read or a sweep is a section of work in that picture, and the labels below are keys it would need.
- critic's cost and quality instrumentation: its idea on keeping harness transcripts past the harness's retention, and its requirements C-05 (meter at write time), C-09 to C-11 (the cost meter) and C-12 (session-to-outcome links written at the time), in `sim/requirements.md` in critic.
- The fleet's token-audit work, cited by description (it is in a private repository): it measured tokens per seat and per role, and its files carry host, identity and account columns. It has no column for the activity or the tool.
- marvel's finding-008 (harness-native telemetry) and finding-037 (Codex ignores OTEL environment variables), which bound what OTEL can carry per harness.

## Candidate mechanisms

They may contradict each other. Each keeps its tradeoff.

1. **Meter in the shim.** director-mcp counts the bytes (and an estimated token count) each tool result returns, keyed by tool name and message kind, and keeps running totals in a state file.
   - For: exact at the source, covers message-body bytes drained and summary sizes, and does not depend on the harness. The hook is not among them.
   - Against: bytes are not tokens, and carrying cost depends on what the seat does next. It adds state to the shim, and it sees only the director-mcp source: the hook runs outside the shim, so the hook-size meter in mechanism 2 is the one that sees it.
2. **Hook output size per prompt.** The standing hook records how many bytes it printed on each run.
   - For: the hook's output arrives on each prompt without the seat asking for it, so its size is a standing cost per prompt.
   - Against: the hook writes nothing in a plain run today, and a write changes that. It covers one source, the hook.
3. **Transcript attribution.** Read the seat's transcript, and credit each request's usage to the tool call or activity that opened the turn, using the size of each tool result.
   - For: no change to director, and critic already has a transcript ledger (its component 2), whose C-04 counts each request once on a stated key.
   - Against: it reads after the fact, which C-05 calls a floor when the harness removes older transcripts. Crediting a request to one tool needs a rule, because a result stays in the context for every later request.
4. **Activity marks written by the seat.** The seat writes a one-line mark when it starts a drain, a relay or a sweep, and spend is joined to marks by time.
   - For: it names the activity, which no other mechanism can see.
   - Against: it is self-reported, it spends a turn's attention, and a missed mark is a hole nobody sees.
5. **OTEL attributes.** Set `spender` (`director`), `component` (`director-seat`, `director-mcp` or `standing-hook`) and `activity` as resource attributes, as beadle's finding-007 recommended for project.
   - For: the labels reach every metric the harness emits.
   - Against: per-activity labels change mid-session, and a resource attribute is fixed at session start. Which harnesses carry per-call attributes was not checked.
6. **A split rule agreed first.** Decide what counts as the seat's spend, what counts as director-mcp's and what counts as the hook's: for instance, the seat gets output tokens and its own prompts, and director-mcp gets the result text weighted by how long it stays in context.
   - For: any mechanism above gives a number, and this says what the number means.
   - Against: the weighting is a modelling choice, and a different choice moves cost between the sources.

## What each consumer would read

These are proposed field names, not existing ones.

- **The operator's AI usage and cost reports.** They would read `spender` (`director`), `component` (`director-seat`, `director-mcp` or `standing-hook`), `activity` (drain, read, relay, script-read, sweep) and `tool` (the tool name for the mcp half), with bytes returned and tokens estimated, summed across accounts and hosts. Whether the reports can take new fields depends on how they ingest, which was not checked.
- **critic.** It would read the same fields per session id from whichever record carries them, and join them to its ledger. That would put cost beside outcome for director's work, for instance tokens per relay that reached its seat. critic's input shape was not checked; this names the fields it would need.

## Diagnostic, not a gate

A cost split is a vital sign. It informs the operator and critic, and it never blocks a drain, a relay or a hook. A seat that cuts its spend by reading less of the bus has lost something, which is the Goodhart failure. Each figure should sit beside an outcome, such as messages handled.

## Open questions

- Can the shim's byte count stand in for tokens well enough, or does the split need a tokenizer or the harness's own usage record?
- How should a result's carrying cost be charged: to the tool that returned it, to the activity that asked for it, or to neither?
- Is the hook's size worth metering on its own, given it is paid on every prompt?
- Does `target_group` mean anything for director, such as the team or workspace a seat serves, or does it stay empty?
- Which mechanism could run with no model turn, as a script over records that already exist?
- Which source, seat, mcp or hook, is biggest today? No measurement here separates them, and one would settle where to look first.
- What would show this was worth building: a split that points at a cost director can reduce, or a question critic answers with the label and cannot without it?
