# finding-director-qxme: a cue seat can stop at the development-channels dialog, and the helper that answers it is not always armed

- **Date:** 2026-12-04
- **Session:** the arcaven-ent builder seat, brief i1059-devch-seat-init (operator ask I-1059)
- **Subject:** why a seat started by sim/twin/cast-launch.sh can wait at the "WARNING: Loading development channels" dialog
- **Confidence:** read-only. Counts come from helper logs and one spawn line that director read on kinu and corporate. No claude run was made to test `--channels`.
- **Not in scope:** the fix, which is the draft PR that follows this finding, and director#818's timing test.

## 0. The sentence

**A seat that is cast with the cue on always meets the dialog, because the launcher passes `--dangerously-load-development-channels server:director`, and the only thing that answers it is a tmux-driven helper that the launcher arms only under four conditions; where one fails, the seat waits for a person.**

## 1. The banner

As finding-016 recorded it (line breaks shown as `/`):

> WARNING: Loading development channels / --dangerously-load-development-channels is for local channel development only. Do not use this option to run channels you have downloaded off the internet. / Please use --channels to run a list of approved channels. / Channels: server:director / 1. I am using this for local development / 2. Exit

## 2. Why a seat stops

- `sim/twin/cast-launch.sh` (about lines 377 to 394) sets `cue_args=(--dangerously-load-development-channels server:director)` whenever the cue is on (`DIRECTOR_CUE=1`, or unset for a supervisor). That flag always asks.
- The launcher arms `dismiss-devch` (about lines 607 to 629) only when all of these hold: the helper is executable beside the launcher (a symlinked launcher is followed first), `TMUX_PANE` and `TMUX` are set, and `tmux` is on PATH. Otherwise the spawn line says "devch helper not armed (it needs dismiss-devch beside this launcher, a tmux pane and tmux on PATH)" and nothing answers the dialog.
- The helper presses a key only when it finds the line `Channels: server:director` after the title. A screen that does not match makes it press nothing.
- The helper gives up after its time limit. A seat that reaches the dialog late, or whose screen the helper cannot read, waits.

## 3. Cases where the helper is not armed

1. No tmux pane: the seat runs outside tmux, so `TMUX_PANE` and `TMUX` are unset.
2. `tmux` is not on the seat's PATH.
3. `dismiss-devch` is missing or not executable beside the launcher that runs. A host that runs an older launcher install has no helper at all (finding-017: a merged launcher change is not live until the shared checkout moves).
4. The launcher itself is an older copy that predates the helper.

Corporate runs the 2026-11-25 launcher. Whether it has the helper beside it is not read here.

## 4. How often, on this host

From `~/.local/state/wardrobe/devch-*.log`, 14 days to 2026-12-04, one log per armed seat:

| Last line of the log | Logs |
|---|---|
| dismissed, composer reached | 91 |
| gave up after 90 s, last screen "director-mcp preflight: ok" | 3 |
| empty log | 1 |

(One more log recorded "dialog text did not match, pressing nothing" and later ended dismissed, so it is counted in the first row.)

**The three that gave up are a different class from a missing helper.** The helper was armed and ran for its full 90 s, and the screen it last read was the director-mcp preflight line, with no dialog text. Their log mtimes: two builder seats of one private team at 2026-12-02T16:29:49 and 16:29:50, and a beadle seat at 2026-11-24T13:08:32. Whether the dialog ever appeared, or the composer was already up under a screen the helper does not read as a composer, is not shown by the logs. The empty log is a beadle seat at 2026-11-24T17:41:59, a helper that wrote nothing.

The not-armed case leaves no helper log, so these counts cannot show it. The spawn line that records it goes to stderr and is not in `~/.local/state/wardrobe/spawn.log` here (0 matches for "devch helper").

Other hosts, read by director: kinu had 40 helper logs in the same 14 days and every one ends "devch: dismissed, composer reached", so no kinu seat stopped. Corporate has **one known case**, a research supervisor seat cast on the 2026-11-25 launcher, whose spawn line read "channel cue ON (DIRECTOR_CUE=1), devch helper not armed (it needs dismiss-devch beside this launcher, a tmux pane and tmux on PATH)". That is one case, not an estimate. Mokuzai was not counted beyond the helper logs above.

## 5. What `--channels` does for us

Finding-016 already recorded that `--channels server:<name>` does not bind a server that is not a plugin, so only the development flag reached director-mcp when it was measured. The corporate pane also showed "server:director - no MCP server configured with that name" while the cue self-test still arrived. Two bounded probes were run on mokuzai (claude 2.1.336, a scratch tmux session on its own socket, 25 seconds, pane captured, session ended).

1. In a new scratch folder, `claude --channels server:director` stopped at the workspace trust dialog: "Quick safety check: Is this a project you created or one you trust? ... Claude Code'll be able to read, edit, and execute files here. / > No, exit / Yes, I trust this folder". It never reached a channel notice. This is a second startup-stop class, below.
2. In an already trusted folder, the same command showed no dialog and reached the composer. Its banner read: "Channels (experimental) messages from server:director inject directly in this session / server:director - no MCP server configured with that name / server:director - server: entries need --dangerously-load-development-channels".

So `--channels` removes the dialog only by not loading the channel: a `server:` entry needs the development flag, which is the flag that asks. An approved channel needs a plugin entry, and director is an MCP server, not a plugin. Packaging director as a plugin is the one route to a cue with no dialog; it is a larger change than this finding or its fix. (The "no MCP server configured" line in probe 2 is that scratch run's own config, which had no director server; the "need --dangerously-load" line is the one that matters.)

## 5a. The workspace trust dialog

A seat cast into a folder the host has not trusted waits at "Quick safety check" with "No, exit" as the default. The launcher neither answers it nor pre-accepts trust: trusting a folder is the operator's call. Seats cast into a fresh folder can hit it; I have not read which marvel seats are cast into a fresh folder, so that list is open.

## 5b. What the new launcher alone fixes at corporate

Corporate's one known case ran the 2026-11-25 launcher and the helper was not armed. Installing the current launcher there is director's act after #818 and the fix land. The fix alone changes the seat from waiting to starting with the cue off, when the helper cannot be armed; it does not make a missing helper, tmux or pane appear.

## 6. The /autocompact dialog

Not measured. The corporate pane showed a choice dialog for /autocompact that settled itself, and nothing in `cast-launch.sh` or `dismiss-devch` names it, so no code here answers it or waits on it. Whether it can stop a seat needs a seat to reach it, which no probe here did. It stays open, with this finding's counts as the baseline: the 91 dismissed logs on this host and the 40 on kinu show no seat stopped before the composer.

## 6a. Options not taken in this fix

Packaging director as a plugin, so that `--channels` can name an approved plugin channel, is the one route found to a cue with no dialog at all (section 5). It is a larger change to how director-mcp is installed and is an option for a later decision, not part of this fix. The fix here keeps the development flag and the helper, and starts the seat with the cue off, visibly, where the helper cannot be armed.

## 7. Relevant paths

`sim/twin/cast-launch.sh`, `sim/twin/dismiss-devch`, `sim/twin/verify-cast-launch.sh`, `_kos/findings/finding-016-the-channel-cue-on-one-seat-c0-results.md`, `_kos/findings/finding-017-a-merged-launcher-change-is-not-live-until-the-shared-checkout-moves.md`, `docs/procedure-dark-host.md`.
