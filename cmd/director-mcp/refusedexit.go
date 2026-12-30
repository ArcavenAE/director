package main

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
)

// A refused credential ends the nats.go reconnect loop and closes the
// connection, and nothing in the shim dials again (director#768, director#835).
// A seat whose password file is then repaired stays off the bus until someone
// restarts it by hand. The harness does not respawn an MCP server that exited
// (connect_retry.go), so the shim does not leave at once: it probes with a bare
// dial, re-reading the password file each try, and leaves with status 1 when
// the repaired file would connect, or when the bound ends, so a restart comes up
// on the repaired file. The restart itself is the launcher's, not the shim's.
// An in-place redial is not built (it is a separate, larger change).

const (
	refusedProbeFirst = time.Second
	refusedProbeCap   = 10 * time.Second
	refusedProbeTotal = 5 * time.Minute
)

// The probe's clock, exit and dial are variables so a test can shorten the wait
// and see the exit; production never changes them.
var (
	refusedProbePolicy = retryPolicy{first: refusedProbeFirst, max: refusedProbeCap, total: refusedProbeTotal}
	refusedLog         = func(format string, a ...any) { fmt.Fprintf(os.Stderr, "director-mcp: "+format+"\n", a...) }
	// refusedDial is one bare dial with the credential read now. A nil error
	// means the broker accepted it; the connection is closed again at once.
	refusedDial = func(servers string) error {
		auth, err := natsAuthOption()
		if err != nil {
			return err
		}
		opts := []nats.Option{nats.Name("director-mcp/refused-probe"), nats.Timeout(2 * time.Second), nats.MaxReconnects(0), nats.IgnoreDiscoveredServers()}
		if auth != nil {
			opts = append(opts, auth)
		}
		nc, err := nats.Connect(servers, opts...)
		if err != nil {
			return err
		}
		nc.Close()
		return nil
	}
)

// refusedExitHook replaces the exit in a test; production leaves it nil. It is
// atomic because a probe goroutine reads it while a test swaps it.
var refusedExitHook atomic.Pointer[func(int)]

// refusedExit leaves the process.
func refusedExit(code int) {
	if f := refusedExitHook.Load(); f != nil {
		(*f)(code)
		return
	}
	os.Exit(code)
}

// probes is the set of running probes. A test stops them (stopRefusedProbes)
// before it restores the exit, so a probe cannot call the real exit from a
// later test; production never stops them.
var probes = struct {
	mu   sync.Mutex
	stop chan struct{}
	wg   sync.WaitGroup
}{stop: make(chan struct{})}

// beginProbe registers one probe and returns the channel that stops it.
func beginProbe() <-chan struct{} {
	probes.mu.Lock()
	defer probes.mu.Unlock()
	probes.wg.Add(1)
	return probes.stop
}

// stopRefusedProbes stops every running probe and waits until each has
// returned, so none can call the exit afterwards. It is for tests.
func stopRefusedProbes() {
	probes.mu.Lock()
	close(probes.stop)
	probes.stop = make(chan struct{})
	probes.mu.Unlock()
	probes.wg.Wait()
}

// refusedCredential reports whether err is the broker refusing the credential.
func refusedCredential(err error) bool {
	if err == nil {
		return false
	}
	for _, e := range []error{nats.ErrAuthorization, nats.ErrAuthExpired, nats.ErrAuthRevoked, nats.ErrAccountAuthExpired} {
		if errors.Is(err, e) {
			return true
		}
	}
	return strings.Contains(strings.ToLower(err.Error()), "authorization violation")
}

// leaveOnRefusedCredential starts the probe for a connection that ended on a
// refused credential. It returns at once; the probe runs on its own goroutine.
func leaveOnRefusedCredential(c *nats.Conn) {
	if !refusedCredential(c.LastError()) {
		return
	}
	servers := strings.Join(c.Opts.Servers, ",")
	why := c.LastError()
	stop := beginProbe()
	go func() {
		defer probes.wg.Done()
		start := time.Now()
		delay := refusedProbePolicy.first
		for {
			select {
			case <-stop:
				return
			default:
			}
			if err := refusedDial(servers); err == nil {
				if stopped(stop) {
					return
				}
				refusedLog("the bus refused this seat's credential (%v) and the password file now connects; leaving so the seat restarts on it", why)
				refusedBeat(busBeatCauseRepaired)
				refusedExit(1)
				return
			}
			if time.Since(start)+delay > refusedProbePolicy.total {
				if stopped(stop) {
					return
				}
				refusedLog("the bus refused this seat's credential (%v) and still refuses it after %s; leaving so the seat can be restarted", why, time.Since(start).Round(time.Second))
				refusedBeat(busBeatCauseRefused)
				refusedExit(1)
				return
			}
			select {
			case <-stop:
				return
			case <-time.After(delay):
			}
			delay = min(delay*2, refusedProbePolicy.max)
		}
	}()
}

// stopped reports whether stop has been closed.
func stopped(stop <-chan struct{}) bool {
	select {
	case <-stop:
		return true
	default:
		return false
	}
}
