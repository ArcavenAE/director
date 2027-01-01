package main

import (
	"context"
	"fmt"
	"io"
)

const notifyUsage = "director-mcp notify --status <loop-status.json> [--to <address>]"

// runNotifyCmd is not built yet: it sends nothing and fails.
func runNotifyCmd(_ context.Context, _ string, _ cliArgs, _, errw io.Writer) int {
	_, _ = fmt.Fprintln(errw, "director-mcp notify: not built")
	return 2
}

// parseNotifyArgs reads notify's two flags, each with a value.
func parseNotifyArgs(args []string) (cliArgs, error) {
	out := cliArgs{mode: "notify"}
	for i := 0; i < len(args); i += 2 {
		if i+1 >= len(args) || (args[i] != "--status" && args[i] != "--to") {
			return cliArgs{}, fmt.Errorf("notify: bad argument %q (usage: %s)", args[i], notifyUsage)
		}
		if args[i] == "--status" {
			out.statusPath = args[i+1]
		} else {
			out.notifyTo = args[i+1]
		}
	}
	if out.statusPath == "" {
		return cliArgs{}, fmt.Errorf("notify: --status is required (usage: %s)", notifyUsage)
	}
	return out, nil
}
