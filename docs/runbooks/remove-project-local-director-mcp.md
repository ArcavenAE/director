# Remove the project-local director-mcp entry

A runbook for a machine set up before the launcher existed. It is not part of a first install: a new machine has no such entry. It was the README's "Prove the launcher" step until this file took it over.

Earlier setups left a
project-local `director-mcp` entry for the orchestrator folder in
`$HOME/.claude.json`, which makes every Claude session started there join the
bus as the director. Do not remove it first: it is the only way left to start a
director until the launcher is proven. In order:

1. `scripts/director start`, in a new session.
2. Inside that session, run `scripts/director prove`. It passes only when the
   session was started by the launcher and the director MCP server is running
   under it with the launch variable that only the config's env block sets,
   which a server started by the old entry does not have (it needs `python3`). It writes `$HOME/.director/state/launch-proof`.
3. `scripts/operator-steps/2026-10-20-remove-project-local-director-mcp.sh --check`,
   then `--apply`. Both refuse without a proof from a launch that used the
   current config, written in the last 7 days. `--apply` backs the file up and
   removes that one entry, nothing else.
