package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
)

// errNoStateRoot is a seat on a host with no state directory: the seat does
// not create it.
var errNoStateRoot = errors.New("the state directory does not exist and a seat does not create it")

// noStateRootSaid holds the log line about a missing state directory to one.
var noStateRootSaid atomic.Bool

// isDirectorProcess reports whether this process is the director. The shim's
// own claim decides (directorClaim): it refuses a claim its launcher did not
// mark. A director may also carry no claim, with the global tier off and
// another agent id. Then a launcher's mark counts, and only with the role mark
// of this process's own parent, so one inherited from a director's shell does
// not: director start's launch id ends in that pid, and director-session
// exports DIRECTOR_HOOK_SESSION to a director, which holds no role.
func isDirectorProcess() bool {
	role, globalRole := os.Getenv("DIRECTOR_ROLE"), os.Getenv("DIRECTOR_GLOBAL_ROLE")
	if directorClaim(seatAgentID(), role, globalRole) != "" {
		return true
	}
	mark := os.Getenv(roleMarkEnv)
	if mark != strconv.Itoa(os.Getppid()) {
		return false
	}
	if strings.HasSuffix(os.Getenv("DIRECTOR_LAUNCH_ID"), "-"+mark) {
		return true
	}
	return role == "" && globalRole == "" && os.Getenv("DIRECTOR_HOOK_SESSION") == "1"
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
	if err != nil || !keepsOwnFolder() {
		return root, err
	}
	id := seatAgentID()
	if err := validToken("DIRECTOR_AGENT_ID", id); err != nil {
		return "", err
	}
	return filepath.Join(root, id), nil
}

// keepsOwnFolder reports whether this process writes its records into a folder
// of its own: DIRECTOR_STATE is unset and it is not the director.
func keepsOwnFolder() bool {
	return os.Getenv("DIRECTOR_STATE") == "" && !isDirectorProcess()
}

// makeStateDir makes the directory a record is about to be written into. A
// seat's own folder is made one level deep and never its parents, so a host
// with no state directory gets none; Mkdir does that with no check to race.
func makeStateDir(dir string) error {
	if !keepsOwnFolder() {
		return os.MkdirAll(dir, 0o700)
	}
	switch err := os.Mkdir(dir, 0o700); {
	case err == nil:
		return nil
	case errors.Is(err, os.ErrExist):
		// A link is not followed: it could point at the director's records.
		if fi, lerr := os.Lstat(dir); lerr != nil || !fi.IsDir() {
			return fmt.Errorf("%s is not a folder", dir)
		}
		return nil
	case errors.Is(err, os.ErrNotExist):
		return fmt.Errorf("%w: %s", errNoStateRoot, filepath.Dir(dir))
	default:
		return err
	}
}
