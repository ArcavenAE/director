# director and kos: what to read, what to route, what to stop

- **Date:** 2026-11-30.
- **Status:** design for director's ruling. Nothing is built or changed by this document. Requirements are tagged `[P]` (provisional). Tickets in section 7 are proposed and not filed.
- **Owner:** director, for `skills/director/SKILL.md` and its own records.
- **Commission:** the operator's commission of 2026-11-30, to give director the same treatment for kos, both its learning side and its code graph, that the code graph designs got; run by the architect seat as a party of four rounds.

director already learns a great deal and keeps very little of it where a later seat can find it, while reading far more than it needs on every sweep. This design gives director a few cheap reads of kos at the moments where they pay, one narrow use of the code graph, and a set of removals, so the change is less process for director rather than more.

The short version: director never writes kos, it routes a finding to a seat only when director's own goal-work rule allows it, rulings stay in the text that acts on them, the code graph checks a builder's file-count claim and nothing else, and director stops reading 668 KB of board history on every sweep.

## 1. What was checked

Each line was checked with one command on kinu on 2026-11-30. The full list, with commands, is in the party record (section 9).

| | claim | result |
|---|---|---|
| P1 | director's skill mentions kos | 0 mentions in `skills/director/SKILL.md` (52,651 bytes) |
| P2 | where director's records are | `~/.director/state`: board.md 668,294 bytes (4,285 lines), landed.md 67 lines, asks.jsonl 1,507 rows, rulings.jsonl 1 row (2026-10-12), operator-rulings-log.jsonl 4 rows |
| P3 | who writes `director/_kos` | at director main fae8514: 37 findings, 19 ideas, 6 probe briefs, 16 nodes (1 bedrock, 12 frontier, 3 graveyard); every commit since 2026-10-29 by a seat or the operator identity by PR, none by director |
| P4 | the orc relocations index | names director 15 times; 8 orc nodes whose subject is director have waited since 2026-09-10 |
| P5 | kos verbs on kinu | `kos ask` (ranked retrieval over a graph); `kos facts refs`, `impls`, `dependents`; no owner verb |
| P6 | trial savings | 87,422 tokens is the null baseline (an agent that only replied "ready"). The saving over the grep arm's whole run is 6,208 of 97,581 tokens (6.36%, marvel) and 1,434 of 93,223 (1.54%, ThreeDoors) |
| P7 | director's own code store | the code graph trial's director Go ingest failed; director's root has no `go.mod` (only `cmd/director-mcp`, `probe/leaf-fabric/fabtool`) |
| P8 | what `refs` prints | documents, not occurrences (`src/facts/read.rs:37`, `item: "document"`), and it may leave out the declaring file |
| P9 | who owns a repo | prose in `CAST_SCOPE` strings in `ops/teams/*/*.yaml`; no machine-readable field, no CODEOWNERS |
| P10 | where fleet rulings live | the three director ruling ids `.claude/rules` cites appear in neither asks.jsonl nor board.md; asks.jsonl has no ruling field |
| P11 | director's rule on goal work | `skills/director/reference/role.md`: "Route only goal work. Before routing, director asks whether the work serves a goal and ends in a landed result. Other work waits for a goal slot." The same section keeps an ask outside the goals as a board row waiting for a goal slot |
| P12 | board.md shape | no open section; lines 1 to 27 are the contract, the rest is dated history to 2026-09-19 |

## 2. Learning: where each thing director learns goes

The rule underneath is the subject test the orc already uses: a record lives with the project or rule it is about, not with the seat that noticed it. Most of what director learns is not about director.

| what director learns | where it goes | as what |
|---|---|---|
| an operator ruling that binds the fleet | the rule file, ADR or `SKILL.md` that acts on it | verbatim, with ruler, date and bus id (as the 2026-11-12 move of seat-memory rulings into rule files did) |
| a director ruling | the same; one not yet acted on by any text stays in the ask or bus message it came in | no new store |
| a supervisor or operator correction of a seat | that seat's role text or fragment in wardrobe, by PR | a rule line |
| an operator correction of director | `skills/director/SKILL.md`, by PR | a rule line |
| a denial, a seat defect, a recurring failure | a finding in the subject repo's `_kos/`, when section 2.2 allows it | a finding with its evidence and the check that would overturn it |
| a single observation, an ask's state, a landed result | board.md, asks.jsonl, landed.md, as today | not kos |

### 2.1 Who writes

- `[P]` director never writes any `_kos/`. It routes "this is a finding about X" to the builder seat of X's repo, which writes it by PR. This is what already happens (P3); the requirement writes the habit down.
- `[P]` A seat that moves an artifact by PR leaves a forwarding line at the old place.

### 2.2 When director routes a finding

A trigger is any of: the second instance of one class, the operator saying "capture this", or a measured result.

- `[P]` A trigger becomes work only under director's rule to route only goal work (P11, `role.md`). director routes the finding when the operator said "capture this", or when its subject is one of the goals in flight. Otherwise director writes one dated line on board.md, below the contract block, naming the class, its instances and their sources, and stops. A later instance or a free goal slot picks it up from that line.

### 2.3 What director reads before routing

- `[P]` Before routing a defect or a knowledge artifact, director states the subject test in one line, names the owning repo, and greps `_kos/relocations.md` for that subject. That costs a few hundred tokens.
- `[P]` director runs `kos ask --target <subject graph> --limit 10` only when the routing question is "has this been found before". One measured call returned about 4.5 KB, and its top hit was the right finding (ghlt).
- `[P]` No kos call in the standing sweep.

### 2.4 What director never writes into kos

Ask status, board state, landed lines, ruling text, operator prose that is not a ruling, anything about the operator as a person, client names, a single observation, and a count as the whole content. A finding whose evidence is a count is fine.

## 3. Code graph: one use, and where it is not worth a call

### 3.1 The use

- `[P]` director uses the code graph for one thing: checking a builder's claim of "N files reference X" or "N types implement Y" with `kos facts refs` or `impls`, against a store whose answer states its tree is current.
- `[P]` That use starts only once the answer states the commit it was built at (aae-orc-hypo3, kos#244). Until then a refs count is at an unstated commit, and director does not quote it as a check.
- A claim of "N call sites" cannot be checked: `refs` prints files (P8). It waits for a positions change in kos, which this design does not propose.
- `[P]` A refs or impls figure quoted in a review carries the store's commit and tree state, or is not quoted.

### 3.2 Where a call is not worth it

- **Blast radius before routing a review.** Routing needs a repo and a team; `refs` gives files. It is also a question type the trial did not test. Not proposed.
- **The standing sweep, and every review.** No measured saving exists for director. The 6.36% and 1.54% are savings over a fresh subagent's whole grep run (P6), and director asks inline from a long context. Quote no saving for director.
- **director's own repo.** No store until kos ships below-root Go loads (aae-orc-81dfr, kos#245), since director has no root module (P7).
- **A repo with no current store, or a question the diff already answers.**

### 3.3 Who owns the code

Not kos's job, and nothing is proposed now. kos knows repo, file and symbol, not team (P9). The party found no recorded misroute caused by ownership being prose (0 in asks.jsonl; the one board.md match was unrelated).

- `[P]` When a route goes to the wrong team because ownership was prose, director writes one dated board.md line naming the repo and the wrong team. The first such line reopens the question of a machine-readable `owns:` field in `ops/teams`.

## 4. What to remove

1. **The whole-board read on every sweep.** `SKILL.md` step 2 (line 88) reads all of board.md, 668,294 bytes, roughly 150k to 170k tokens if read whole (bytes over four; not measured). Change it to read the contract block (lines 1 to 27) and the focus file. The history stays where it is and is read on demand.
2. **The two ruling ledgers.** Stop writing `rulings.jsonl` (1 row) and `operator-rulings-log.jsonl` (4 rows). Move their five rows into the rule text that acts on them, and leave a pointer line at each file. Deleting either file is the operator's act.
3. **The seat-memory ruling candidates.** Finish triaging the 2026-11-12 candidates file in director's state (its header says the candidates still need triage, and that some are lessons rather than rulings), then archive it with a pointer.
4. **Anything not added.** No kos or code-graph call in the sweep or on every review, no metric or threshold on graph use, no owner verb in kos, no director-written kos (`.claude/rules/diagnostic-not-gate.md`).

## 5. What to add

Text in `skills/director/SKILL.md`, in three PRs (section 7): the table in section 2 with who writes (2.1), the trigger and the goal-work rule (2.2), the read before routing (2.3), the never-write list (2.4), the misroute line (3.3, D-9), and one free-text phrase on a landed.md line that produced knowledge, "filed as <repo>:<path> (<PR>)" (D-12), in T-skill-kos; the one code-graph use (3.1) in T-skill-graph; the sweep read (D-11) in T-skill-read. No schema change and no new file.

## 6. Requirements

| id | requirement | section |
|---|---|---|
| D-1 | `[P]` director never writes `_kos/`; it routes a finding to the subject repo's builder, who writes it by PR | 2.1 |
| D-2 | `[P]` A trigger becomes work only for a goal subject or the operator's "capture this"; otherwise one dated board.md line below the contract block | 2.2 |
| D-3 | `[P]` Before routing a defect or knowledge artifact: the subject test in one line, the owning repo, a relocations.md grep | 2.3 |
| D-4 | `[P]` `kos ask` only for "has this been found before" | 2.3 |
| D-5 | `[P]` No kos or code-graph call in the standing sweep | 2.3, 3.2 |
| D-6 | `[P]` A ruling's home is the text that acts on it, verbatim with ruler, date and bus id | 2 |
| D-7 | `[P]` The code graph checks a builder's file-count or implementer claim only, once answers state their commit | 3.1 |
| D-8 | `[P]` A quoted refs or impls figure carries the store's commit and tree state | 3.1 |
| D-9 | `[P]` A misroute from prose ownership is one dated board.md line, and the first reopens the owner field | 3.3 |
| D-10 | `[P]` A moved artifact leaves a forwarding line | 2.1 |
| D-11 | `[P]` The sweep reads the contract block and the focus file, not the whole board | 4 |
| D-12 | `[P]` A landed line that produced knowledge says where it was filed | 5 |

## 7. Proposed tickets (not filed)

Flat, with edges. None is goal work, so none takes a builder from goal work. Each waits for a free slot unless director rules otherwise.

| ticket | does | depends on |
|---|---|---|
| T-skill-read | `SKILL.md` step 2 reads the contract block and the focus file; records the sweep's read size in bytes before and after | |
| T-skill-kos | `SKILL.md` gains sections 2, 2.1, 2.2, 2.3 and 2.4 of this design, the misroute line (3.3, D-9) and the landed.md phrase (D-12) | T-skill-read (same file) |
| T-ledgers | the five rows of the two ruling ledgers go into their acting rule text; pointer lines at both files | |
| T-memories | finish the seat-memory candidates triage; archive the file with a pointer | |
| T-skill-graph | `SKILL.md` gains section 3.1 | aae-orc-hypo3, T-skill-kos (same file) |

T-skill-read, T-skill-kos and T-skill-graph all edit `SKILL.md`, so they are a chain in that order, never parallel siblings.

## 8. Rulings asked of director

Each recommendation is valid until 2026-12-07; the architect seat re-checks it then.

| | question | options | recommendation |
|---|---|---|---|
| R-1 | Adopt the learning route of section 2 (D-1 to D-4, D-6, D-10) | adopt / adopt without D-4 / decline | adopt |
| R-2 | The sweep stops reading the whole board (D-11) | adopt / add a size bound to board.md instead / decline | adopt; a size bound is a policy someone has to police |
| R-3 | Retire the two ruling ledgers (T-ledgers) | retire into rule text / keep rulings.jsonl as the one ledger / leave as is | retire into rule text |
| R-4 | The one code-graph use (D-7, D-8), from aae-orc-hypo3 | adopt / adopt with blast radius too / none until measured for director | adopt |
| R-5 | Owner map (D-9) | reopen on the first recorded misroute / propose `owns:` now | reopen on the first recorded misroute |
| R-6 | When to route the five tickets | when a goal slot frees / now, as one docs PR for T-skill-read and T-skill-kos / park | when a goal slot frees |

## 9. Party record and dissent

The record is at `_bmad-output/party-mode/director-kos-i897-4ptdd-2026-11-30/` in the aae-orc checkout on kinu (gitignored): premises with commands, each round's brief, replies and tally, and the architect's checks on panelist claims.

- **Panel:** Marta (records and placement), Remy (context and memory), Orla (team topology), Evalyn (measurement). Remy and Evalyn sat on the code graph design party (kos#244, #245, #247). Seats were picked from the pool descriptions without the casting ceremony, to keep the time band; that is a degrade from that party's method.
- **Rounds:** round 1 positions; round 2 forced vote on eight items; round 3 on the owner map, which had split 2-2; round 4 on one item found after round 3 (the conflict with director's goal-work rule). All four rounds ran. Every item closed, and no split is open.
- **Votes:** rulings in their acting text 4-0; `kos ask` only for "found before" 3-1 (Marta: no kos verb at all); no misroute baseline now 4-0; read the contract block, not the board, 4-0; code graph for claim checks only 3-0, with Marta abstaining as outside her square (forced lean: none until measured); no owner map now 4-0, after Marta and Orla changed from "propose it" when no recorded misroute was found; the three triggers 4-0; the landed.md phrase only 4-0; director's goal-work rule wins over the trigger 4-0.
- **Withdrawn in the party:** a two-labeler misroute baseline of 50 asks before any kos step (Evalyn), since no kos step enters routing; it applies if a later design proposes one. A size bound on board.md (Remy). A finding-path field in asks.jsonl (Marta).
- **Noted for a separate ask:** the contract block's subject is director's behavior, so its home may be `SKILL.md`, with a pointer from board.md (Marta).
