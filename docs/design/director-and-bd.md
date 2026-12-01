# director and bd: one key, one reader, and less to keep

- **Date:** 2026-11-30
- **Status:** design for review. Nothing is built. Every requirement is provisional (`[P]`). Director ruled the two split items on 2026-11-30 (section 6).
- **Author:** team arcaven, role architect, on a director commission (I-896).
- **Method:** a 4ptdd party of four panelists (bd internals, records, operator attention, adoption), closed at round 3 of 4 by a forced vote. Two items stayed split 2 to 2, and director ruled both (section 6).

A supervisor who wants to know which ticket an ask became, or whether an ask's work is done, answers it by hand today, because director and bd share no key. bd already cites asks (314 open items name an `I-nnn`), but only in prose, and director almost never cites bd (14 lines of the ask ledger, 7 of 160 board rows). This design adds one key that the filing seat writes and one read-only reader in director, removes two parts of an earlier idea that would have added work, and leaves the rest of director's records as they are.

## 1. Premises, checked 2026-11-30

Each line was checked with one command; director main is `fae8514`, bd is the live server.

- director reads bd in three places and writes it nowhere: `skills/director/scripts/idle-shadow` (`bd ready`, counts and ids), `dws` (`bd show` for a row's `bd:` link, `dws:903-909`) and `dbi` (`bd sql`, `dbi:248`). A grep of `cmd/` and `skills/` for `bd create`, `update`, `close` or `dep` finds nothing.
- The director skill names bd only as something it reads: `SKILL.md:105` and `:116-117` say freebusy and idle-shadow write no bd record, `:117-121` read `bd ready` and the label convention, and `:171` and `:224` report bd links; `reference/*.md` never mention bd.
- dws keeps what it last observed for each link and detects a move by comparing with it (`dws:443`, `dws:875-885`). That copy of bd status is the move detector, not a stale cache.
- `dbi` reads each ticket's `description` to match it against an idea's path (`dbi:425-430`), which the board lifecycle relies on.
- In dws an operator ask id travels as an `intake:I-<n>` link on a row; an `ask:` link is a Desk card id, not an ask id (`dws:51-53`, `INTAKE_LINK` at `dws:780`). `ask:` links are read today (`dws:1808`, `:3327`); the comment at `dws:812-813` that calls them unread is out of date.
- idle-shadow (470 lines) pairs items by a `class:` label and a seat-eligibility file that "has no source in director yet" (`idle-shadow:53-55`). 8 of 1,903 open items carry a `class:` label.
- bd, where "open" means status `open` throughout: 1,903 open, 1,462 closed. Weeks 37 to 47 created 2,114 items and closed 901 (Sunday-start weeks, MySQL `week()` mode 0; ISO weeks give 2,001 and 861), so intake runs about 2.3 times closure either way. 1,270 open items have not been updated since 2026-11-01; 897 of them were also created before 2026-10-01. 2 open items have an assignee; 8 items are in progress, and 6 of those have one.
- The ask-to-ticket join today: 314 open items cite an `I-nnn` in description or notes; 57 of them in a `Refs: I-nnn` line. No item has an `ask:` label.
- director's own figures (read by director, "greps and field counts, not an audit"): 897 asks, 570 answered, 287 with no close recorded, and 40 closed another way (not-an-ask, carded, superseded or folded, `dws:48`); 681 link a relay entry and 29 a board row; 14 ask-ledger lines and 7 of 160 board rows mention a bd id.
- A seat on a host that is not bd's cannot read bd without the bd password, and bd credentials are not rotated before the NATS redesign (operator, 2026-11-07, I-259).

## 2. What stays as it is

- `[P]` director reads bd and does not write it. Seats file and close tickets; director reads and proposes.
- `[P]` Asks stay out of bd. An ask is an event with a requester, a reply and an expiry; the ask ledger keeps it. A ticket is filed only when someone intends to close the work, by the fleet's existing three-layer defect rule.
- `[P]` dws keeps its observed link state, and dbi keeps its description read. Both were proposed for removal in round 1 and withdrawn once checked (section 1).
- `[P]` The backlog is an intake problem, and director does not own it. The confirm-close diagnostic stays where it is (`aq hygiene`).
- `[P]` No bd snapshot is built for seats that cannot reach bd. The supervisor proxy stays, and proxy requests are counted for a month before anything is built.

## 3. What to remove

- `[P]` Two parts of the idea `_kos/ideas/bd-for-agent-task-tracking.md` are withdrawn, and the idea file gets a note saying so:
  - "an ask that closes an analysis opens one bd item per resulting piece": it multiplies intake that already runs at 2.3 times closure, and it files work nobody has committed to close;
  - "routes and claims live in bd": 2 open items and 6 in-progress items carry an assignee, routes are messages, and a route in bd would be a second copy of what the ask ledger holds.
- `[P]` idle-shadow's pairing half is measured, not cut yet: if fewer than 20 percent of items created between 2026-11-30 and 2026-12-29 carry a `class:` label, the reading is taken at T5 and the removal of the pairing step, its seat-eligibility file and the skill text that prints them (`SKILL.md:116-127`, the would-pair rows and the GAP seat-eligibility line) is proposed then. The class filter stays as the instrument that measures it. Dissent: section 7.

## 4. What to add

- `[P]` **The ask key.** A seat that files a ticket for an ask writes the ask id on the ticket as a `Refs: I-nnn` line (R-A). Director never writes it.
- `[P]` **One reader.** For each `intake:I-<n>` link on a row, dws derives the row's `bd:` links from the tickets whose key names that `I-<n>`, read-only, and a derived link enters the row's observed state like a typed one, so refresh can still say "moved". `ask:` links are Desk card ids and are not part of this join.
- `[P]` **The unclosed asks.** A supervisor samples 20 of the 287 asks with no close recorded and counts how many were finished and never closed. Then one read-only join of the 287 ids against bd's `I-nnn` citations lists proposed closes. Nothing closes by itself and no ticket is filed.
- `[P]` **Proxy cost.** For a month, count the requests a seat makes to its supervisor for a bd read (T5). That count decides whether a snapshot is ever worth building.

## 5. Proposed tickets (not filed)

Flat, with the edges listed. The five tickets stay unfiled; the operator reads the design before any of it is built, since it changes how director works.

| Ticket | Scope | Depends on |
|---|---|---|
| T1 | the filing rule for the ask key, a `Refs: I-nnn` line (R-A), stated where seats file tickets | |
| T2 | dws derives `bd:` links from the key, joined on the row's `intake:I-<n>` links (not `ask:`, which holds card ids), into observed state, with tests | T1 |
| T3 | the 20-ask sample and the read-only join of the 287, as a list of proposed closes | |
| T4 | the note on the idea file withdrawing its two parts | |
| T5 | the 2026-12-29 reading: key share, derived links, `class:` share and the month's bd proxy-request count; it proposes, never applies, the idle-shadow removal (code, seat-eligibility file and the `SKILL.md:116-127` text) and the R-F removal | T1, T2 |

## 6. Rulings (director, 2026-11-30)

Director ruled both split items on 2026-11-30 (01M8NFWW6T).

- **R-A, the form of the ask key. Ruled:** "a `Refs: I-nnn` line with an anchored pattern, as recommended; no new label convention." The line is read with an anchored pattern (`Refs:`, then `I-`, digits and a word boundary). The vote was split 2 to 2: (a) a label `ask:I-nnn`, exact and held in the labels table; (b) a `Refs: I-nnn` line, a habit already on 57 open items. Its weakness is that it depends on how the author types it; T5 measures that.
- **R-E, the 897 old untouched bd items. Ruled:** "leave the old untouched bd items alone, as recommended." The vote was split 2 to 2: (a) leave them; (b) one proposal to the operator, offered once, defaulting to "leave them".
- **R-F, the kill bar for T1 and T2. Not ruled; the panel's judgement.** On 2026-12-29: if fewer than 20 percent of new tickets for asks carry the key, or dws has derived no link, the reading is taken at T5 and the removal of the key and its reader is proposed then. A date takes a reading; it never applies a removal. The 20 percent figure is the panel's judgement (one panelist proposed 25), not a measured baseline. Recommended: 20 percent, re-read with the first month's numbers. This recommendation is valid until 2026-12-14; the architect re-checks it then.

## 7. Dissent

- R-A (a): the bd and records panelists. A text key drifts with typing; the label is exact.
- R-E (b): the records and adoption panelists. Leaving the 897 old untouched bd items open by silence is a decision nobody made.
- First reader: the records panelist would also show the key in the ask ledger's display, because only 29 of 897 asks reach a board row.
- idle-shadow: the attention panelist would cut the class filter now, since it has read near empty since it shipped.

## 8. Record

The party record (casting call, three rounds of briefs, replies and checks, the tally) is kept by the architect seat and is available to director on request.
