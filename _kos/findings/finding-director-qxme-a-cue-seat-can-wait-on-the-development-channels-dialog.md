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

| Outcome | Logs |
|---|---|
| dismissed, composer reached | 91 |
| gave up after the limit; last screen "director-mcp preflight: ok" | 3 |
| dialog text did not match, pressed nothing | 1 |

The not-armed case leaves no helper log, so these counts cannot show it. The spawn line that records it goes to stderr and is not in `~/.local/state/wardrobe/spawn.log` here (0 matches for "devch helper").

Other hosts, read by director: kinu had 40 helper logs in the same 14 days and every one ends "devch: dismissed, composer reached", so no kinu seat stopped. Corporate has **one known case**, a research supervisor seat cast on the 2026-11-25 launcher, whose spawn line read "channel cue ON (DIRECTOR_CUE=1), devch helper not armed (it needs dismiss-devch beside this launcher, a tmux pane and tmux on PATH)". That is one case, not an estimate. Mokuzai was not counted beyond the helper logs above.

## 5. What `--channels` does for us

Finding-016 already recorded that `--channels server:<name>` does not bind a server that is not a plugin, so only the development flag reached director-mcp when it was measured. The corporate pane also showed "server:director - no MCP server configured with that name" while the cue self-test still arrived. One bounded probe was run on mokuzai (claude 2.1.336, a scratch tmux session on its own socket, `claude --channels server:director`, 25 seconds, pane captured, session ended). It stopped at the workspace trust dialog ("Quick safety check: Is this a project you created or one you trust?", default "No, exit") because the scratch folder was new, so it never reached a channel notice. That is a second startup dialog class: a seat cast into a folder the host has not trusted waits there too. Whether an approved channel removes the development-channels dialog for our server is **not measured**; the only evidence is finding-016's, that `--channels` does not bind a server that is not a plugin.

## 6. The /autocompact dialog

Not yet read. The pane showed a choice dialog that settled itself; whether it can stop a seat is open.

## 7. Relevant paths

`sim/twin/cast-launch.sh`, `sim/twin/dismiss-devch`, `sim/twin/verify-cast-launch.sh`, `_kos/findings/finding-016-the-channel-cue-on-one-seat-c0-results.md`, `_kos/findings/finding-017-a-merged-launcher-change-is-not-live-until-the-shared-checkout-moves.md`, `docs/procedure-dark-host.md`.
