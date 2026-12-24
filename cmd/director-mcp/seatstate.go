package main

import (
	"os"
	"path/filepath"
	"sync/atomic"
)

// noStateRootSaid holds the log line about a missing state directory to one.
var noStateRootSaid atomic.Bool

// isDirectorProcess reports whether this process is the director: it holds the
// global director role, or it carries the mark of a launcher that starts only
// the director. director-session exports DIRECTOR_HOOK_SESSION for a director
// with the global tier off and unsets it for every seat; director start sets
// DIRECTOR_LAUNCH_ID, and its seat file need not name a global role.
func isDirectorProcess() bool {
	return os.Getenv("DIRECTOR_GLOBAL_ROLE") == roleDirector ||
		os.Getenv("DIRECTOR_HOOK_SESSION") == "1" ||
		os.Getenv("DIRECTOR_LAUNCH_ID") != ""
}

// seatStateDir is where this seat's own records are written: its drain stamp,
// its drain log and its handled ledger. With DIRECTOR_STATE set, and for the
// director, that is stateDir(). Any other seat gets a folder of its own under
// it, so it cannot rewrite the director's records. There is no fallback: an
// agent id that is not a safe folder name is an error.
//
// Shared files (asks.jsonl, thresholds.json and the rest) stay at stateDir().
func seatStateDir() (string, error) {
	root, err := stateDir()
	if err != nil || os.Getenv("DIRECTOR_STATE") != "" || isDirectorProcess() {
		return root, err
	}
	id := os.Getenv("DIRECTOR_AGENT_ID")
	if err := validToken("DIRECTOR_AGENT_ID", id); err != nil {
		return "", err
	}
	return filepath.Join(root, id), nil
}
