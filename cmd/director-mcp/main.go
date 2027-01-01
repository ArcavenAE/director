// director-mcp: a Phase 0 probe shim. An MCP server over stdio that carries
// director envelopes over a NATS bus, so any MCP-capable harness can send to,
// and poll for, messages from other sessions. This is Mr. RightNow: it proves
// the transport and measures the receive shape. It is not director.
//
// Launch (per agent), by a harness as an MCP stdio server:
//
//	DIRECTOR_AGENT_ID=reviewer-a DIRECTOR_TEAM=ops DIRECTOR_WORKSPACE=aae-orc \
//	NATS_URL=nats://127.0.0.1:4222 director-mcp
//
// The three identity values are subject tokens and must match [A-Za-z0-9_-];
// anything else is refused at startup (director#3). Inside a marvel session
// they come from MARVEL_SESSION, MARVEL_TEAM and MARVEL_WORKSPACE when the
// DIRECTOR_* values are unset, and with neither the shim refuses (seatenv.go).
// Optional broker credentials: DIRECTOR_NATS_CREDS (a .creds file) or
// DIRECTOR_NATS_USER with DIRECTOR_NATS_PASS_FILE or DIRECTOR_NATS_PASS, else user director with the
// cluster's seat password; with none of them the connection is anonymous, as
// before, with a note on stderr.
//
// The global tier (R-86) is off unless DIRECTOR_GLOBAL_DOMAIN names the hub's
// JetStream domain, and needs two more levers when it is on:
//
//	DIRECTOR_GLOBAL_DOMAIN=global DIRECTOR_CLUSTER=mokuzai \
//	DIRECTOR_GLOBAL_ROLE=supervisor director-mcp
//
// The shim then keeps its one connection to the local broker and reaches the
// hub through that broker's leaf link: it consumes its cluster's global inbox,
// beats presence into GLOBAL_PRESENCE, and accepts global:// addresses. It
// holds no hub credential; the leaf link does (sim/design/global-bus-tier.md).
//
// A read-only report of unread mail per seat durable, with each live seat's
// shim revision, and nothing created (LR-3):
//
//	NATS_URL=nats://127.0.0.1:4222 director-mcp unread [--json]
//
// The ask ledger (sim/design/ask-ledger.md, part A1): a long-running reader
// that keeps one row per REQUEST from the local AGENT_AUDIT, and an on-demand
// read of its store:
//
//	NATS_URL=nats://127.0.0.1:4222 director-mcp ask-reader [--once] [--file F] [--interval D]
//	NATS_URL=nats://127.0.0.1:4222 director-mcp asks [--json] [--all] [--help]
//
// Any other argument is refused (director#75).
//
// Logs go to stderr so stdout stays clean JSON-RPC.
package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/nats-io/nats.go"
)

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

// busURL is the broker URL the shim connects to. NATS_URL wins. With none, a
// launched seat (the launcher sets DIRECTOR_BUS_REQUIRED=1) fails loudly, so a
// seat whose URL never reached it cannot quietly join the local broker; a shim
// wired by hand keeps the documented local default.
func busURL(get func(string) string) (string, error) {
	if u := get("NATS_URL"); u != "" {
		return u, nil
	}
	if get("DIRECTOR_BUS_REQUIRED") == "1" {
		return "", fmt.Errorf("DIRECTOR_BUS_REQUIRED is set and no NATS_URL arrived; set NATS_URL for this seat")
	}
	return "nats://127.0.0.1:4222", nil
}

func main() {
	// --preflight: connect, verify the broker is provisioned, and exit. Used by
	// cast-launch before starting the harness (finding-166, R-93).
	cli, err := parseArgs(os.Args[1:])
	if err != nil {
		fmt.Fprintf(os.Stderr, "director-mcp: %v\n", err)
		os.Exit(2)
	}
	// --version prints one line and exits before any config is read or any
	// connection is made, so an installer can check what it built by running it.
	if cli.mode == "version" {
		fmt.Println(versionLine())
		return
	}
	// The pending-age bound is read once, where the reader runs.
	pendingAgeBound = loadPendingAgeBound(os.Getenv, os.Stderr)
	preflightMode := cli.mode == "preflight"
	// hub manages the global hub's users and settings on the hub's host: no bus
	// connection and no identity of its own.
	if cli.mode == "hub" {
		os.Exit(runHubCmd(cli.hubArgs, os.Getenv, os.Stdout, os.Stderr))
	}
	// unread is a read-only report over every seat's durable: it needs no
	// identity of its own and never registers one (LR-3).
	if cli.mode == "unread" {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		code := runUnreadCmd(ctx, env("NATS_URL", "nats://127.0.0.1:4222"), cli, env("DIRECTOR_GLOBAL_DOMAIN", "global"), os.Stdout, os.Stderr)
		cancel()
		os.Exit(code)
	}
	// look reads one seat's unread mail and writes files; it consumes nothing
	// and registers no identity.
	if cli.mode == "look" {
		os.Exit(runLookMain(cli))
	}
	// marry is a pure computation over a file: no bus, no identity.
	if cli.mode == "marry" {
		os.Exit(runMarryCmd(cli, os.Stdout, os.Stderr))
	}
	// global-advance moves the caller's own global durable forward by acking
	// through its backlog (director#596).
	if cli.mode == "global-advance" {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		code := runGlobalAdvanceCmd(ctx, cli, os.Stdout, os.Stderr)
		cancel()
		os.Exit(code)
	}
	// questions reads and writes the question record in the seat's state
	// directory; it needs no bus.
	if cli.mode == "questions" {
		os.Exit(runQuestionsCmd(cli.questionsArgs, os.Stdout, os.Stderr))
	}
	// asks is a read of the ask ledger's store; ask-reader keeps it. Neither
	// needs an identity of its own.
	if cli.mode == "asks" {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		code := runAsksCmd(ctx, env("NATS_URL", "nats://127.0.0.1:4222"), cli, os.Stdout, os.Stderr)
		cancel()
		os.Exit(code)
	}
	// notify sends the tick's one reminder under the seat's identity.
	if cli.mode == "notify" {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		url, err := busURL(os.Getenv)
		if err != nil {
			cancel()
			fmt.Fprintf(os.Stderr, "director-mcp notify: %v\n", err)
			os.Exit(2)
		}
		code := runNotifyCmd(ctx, url, cli, os.Stdout, os.Stderr)
		cancel()
		os.Exit(code)
	}
	// roster lists the presence rows for a script; like unread it needs no
	// identity of its own.
	if cli.mode == "roster" {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		code := runRosterCmd(ctx, env("NATS_URL", "nats://127.0.0.1:4222"), cli, os.Stdout, os.Stderr)
		cancel()
		os.Exit(code)
	}
	// dossier reads the bus and the state directory and writes only its own
	// files under dossier/; it needs no identity of its own.
	if cli.mode == "dossier" {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		code := runDossierCmd(ctx, env("NATS_URL", "nats://127.0.0.1:4222"), cli, os.Stdout, os.Stderr)
		cancel()
		os.Exit(code)
	}
	if cli.mode == "ask-reader" {
		ctx, stop := askReaderContext()
		code := runAskReaderCmd(ctx, env("NATS_URL", "nats://127.0.0.1:4222"), cli, env("DIRECTOR_GLOBAL_DOMAIN", "global"), os.Stderr)
		stop()
		os.Exit(code)
	}
	// --own-login is checked before the chain below, which would otherwise
	// read the cluster's shared password file for a seat with no login.
	if cli.ownLogin {
		if why := loginNotChecked(os.Getenv); why != "" {
			fmt.Fprintf(os.Stderr, "director-mcp preflight: login not checked: %s\n", why)
			os.Exit(2)
		}
	}
	se, err := resolveSeatEnv()
	if err != nil {
		fmt.Fprintf(os.Stderr, "director-mcp: %v\n", err)
		os.Exit(2)
	}
	self := se.self
	// The seat password reaches dial the way the wrapper's export did, so
	// connect and preflight read one credential.
	if se.natsUser != "" {
		_ = os.Setenv("DIRECTOR_NATS_USER", se.natsUser)
		_ = os.Setenv("DIRECTOR_NATS_PASS", se.natsPass)
	}
	if se.note != "" {
		fmt.Fprintf(os.Stderr, "director-mcp: %s\n", se.note)
	}
	// Reject a malformed identity at spawn (director#3, R-76 and R-78): the
	// launcher-assigned levers are checked against the closed subject-token
	// class and the shim exits before any subject is built. Rejected, never
	// rewritten.
	if err := validateIdentity(self); err != nil {
		fmt.Fprintf(os.Stderr, "director-mcp: %v\n", err)
		os.Exit(2)
	}
	url, err := busURL(os.Getenv)
	if err != nil {
		fmt.Fprintf(os.Stderr, "director-mcp: %v\n", err)
		os.Exit(2)
	}
	// The global levers are validated here, before anything connects, for the
	// same reason the local identity is: a bad role or a cluster name that is
	// not a subject token would build a subject that is not ours, so it is
	// refused at spawn and never rewritten (R-76, R-94).
	gcfg, err := loadGlobalConfig()
	if err != nil {
		fmt.Fprintf(os.Stderr, "director-mcp: %v\n", err)
		os.Exit(2)
	}

	if w := globalOffWarning(gcfg, os.Getenv("DIRECTOR_GLOBAL_ROLE"), self.Role); w != "" {
		fmt.Fprintf(os.Stderr, "director-mcp: WARNING: %s\n", w)
	}

	if preflightMode {
		if err := preflight(context.Background(), url, self, gcfg); err != nil {
			fmt.Fprintf(os.Stderr, "director-mcp preflight: %v\n", err)
			os.Exit(preflightExitCode(err))
		}
		fmt.Fprintf(os.Stderr, "director-mcp preflight: ok (rev %s)\n", shimRevision())
		return
	}

	// Only a launcher-marked shim may hold the director identity, so a plain
	// session in a directory whose config bakes that identity does not
	// register as a second director (aae-orc-20062). The check runs after the
	// preflight return on purpose: cast-launch runs a --preflight child before
	// it sets the mark, so a check above that return would fail every cast
	// director. TestShimStartHoldsTheDirectorIdentityOnlyWithTheMark pins it.
	if err := checkRoleMark(directorClaim(self.AgentID, self.Role, os.Getenv("DIRECTOR_GLOBAL_ROLE")), os.Getenv(roleMarkEnv), os.Getppid()); err != nil {
		fmt.Fprintf(os.Stderr, "director-mcp: %v\n", err)
		os.Exit(2)
	}

	logf := func(format string, a ...any) {
		log.Printf("[director-mcp %s] "+format, append([]any{self.AgentID}, a...)...)
	}
	log.SetOutput(os.Stderr)

	// A signal-aware context so a SIGTERM/SIGINT (the harness stopping the MCP
	// server, or an operator) cancels the heartbeat and the serve loop and
	// reaches the writer-side deregister below, instead of the process dying
	// with defers unrun and a live-looking presence row left behind (BEAT-C).
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	// The shim answers the harness's handshake first and connects to the bus
	// behind it. Claude Code gives an MCP server about 30 seconds to answer
	// initialize (MCP_TIMEOUT), so a connect that retries for minutes must not
	// hold the answer back. Until the bus is up every tool returns the named
	// "bus connecting" error; presence and the cue start after the connect.
	cueCfg := loadCueConfig()
	var connMu sync.Mutex
	connAttempt, connLastErr := 0, ""
	srv := newPendingServer(gcfg, logf, cueCfg.Enabled, os.Getenv("DIRECTOR_HANDLED") == "1",
		os.Getenv("DIRECTOR_PRESENCE_WATCH") == "1" && gcfg != nil && gcfg.Role == roleDirector,
		func() (int, string) {
			connMu.Lock()
			defer connMu.Unlock()
			return connAttempt + 1, connLastErr
		})
	var cueSrc *busCueSource
	var c *cue
	if cueCfg.Enabled {
		cueSrc = &busCueSource{}
		c = newCue(cueCfg, cueSrc, srv.notifyCue, func(ids []string, state string) {
			if b := srv.cur(); b != nil {
				warnUnanswered(ctx, b, logf, ids, state)
			}
		}, time.Now, randomNonce)
		c.giveUp = func(ids []string, state string) {
			if b := srv.cur(); b != nil {
				informGaveUp(ctx, b, logf, ids, state)
			}
		}
		c.logf = logf
		srv.cue = c
	}
	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.serve(ctx, os.Stdin) }()

	// One plan for every attempt, so a retry after a half-finished connect
	// reuses the instance and the start floors (connectPlan).
	plan := newConnectPlan()
	type connected struct {
		bus *Bus
		err error
	}
	connDone := make(chan connected, 1)
	go func() {
		b, err := connectRetry(ctx, connectRetryPolicy(os.Getenv, logf), realRetryClock, logf, func(n int, err error) {
			connMu.Lock()
			connAttempt, connLastErr = n, err.Error()
			connMu.Unlock()
		}, func(ctx context.Context) (*Bus, error) {
			return connectPlanned(ctx, url, self, gcfg, plan)
		})
		connDone <- connected{b, err}
	}()

	var bus *Bus
	select {
	case r := <-connDone:
		if r.err != nil {
			if ctx.Err() != nil {
				logf("shutdown signal received during the bus connect, exiting")
				return
			}
			fmt.Fprintf(os.Stderr, "director-mcp: bus connect failed: %v\n", r.err)
			os.Exit(1)
		}
		bus = r.bus
	case err := <-serveErr:
		// The harness closed the pipe, or the stream broke, before the bus came
		// up: nothing is registered yet, so there is nothing to deregister.
		if err != nil {
			logf("serve ended before the bus connected: %v", err)
		}
		stop()
		if r := <-connDone; r.bus != nil {
			r.bus.close()
		}
		return
	}
	defer bus.close()
	// The inbox lifetime is read from the stream itself, not assumed (aae-orc-t77rr).
	adoptInboxMaxAge(ctx, bus.js, logf)
	// Remove rows a dead predecessor left, before the first write, so the
	// roster never lists this seat twice (aae-orc-4unyk).
	bus.reapDeadPredecessors(ctx, logf)
	// Announce presence on start so a roster lists us immediately.
	bus.beat = newBusBeat(os.Getenv, logf)
	globalWarn, _ := bus.announce(ctx)
	bus.reportGlobalWarn(globalWarn, logf)
	if warn := bus.checkCollision(ctx); warn != "" {
		logf("WARNING: %s", warn)
	}
	// Renew presence on the shim's own timer, not the model's poll (R-56). The
	// presence bucket TTL is 90s; renew at roughly TTL/3. The same tick carries
	// the global row and re-attaches a hub that was down at startup.
	if err := bus.startPresenceWatch(logf); err != nil {
		logf("presence watch not started: %v", err)
	}
	if err := bus.startStallRing(logf); err != nil {
		logf("stall ring not started: %v", err)
	}
	go bus.heartbeat(ctx, 30*time.Second, logf)
	logf("connected to %s as agent://%s/%s instance %s in workspace %s", url, self.Team, self.AgentID, bus.instance, self.Workspace)
	if gcfg != nil {
		logf("global tier on: %s, consuming %s from stream %s in domain %q", gcfg.selfAddress(), gcfg.inboxSubject(), gcfg.streamName(), gcfg.Domain)
	}
	if c != nil {
		cueSrc.b = bus
		bus.attachCue(c)
		bus.nc.SetReconnectHandler(func(*nats.Conn) { c.reconnected() })
		go c.run(ctx)
		logf("channel cue on (default; DIRECTOR_CUE=0 turns it off), push-only waits once live: measured versions %v, poll %s, floor %s, window %s", cueCfg.Versions, cueCfg.Poll, cueCfg.Floor, cueCfg.Window)
		if cueCfg.ClassAware {
			logf("class-aware cue on (DIRECTOR_CUE_CLASS=0 turns it off): act mail cues at once, routine mail is held up to %s", cueCfg.Window)
		}
	}
	// Tools see the bus only now, with presence and the cue running.
	srv.attach(bus)
	select {
	case err := <-serveErr:
		if err != nil {
			logf("serve ended: %v", err)
		}
	case <-ctx.Done():
		logf("shutdown signal received, deregistering presence")
	}
	// BEAT-C: delete this session's presence on an orderly exit. ctx is already
	// cancelled on the signal path, so deregister runs on a fresh bounded
	// context; bus.close() (the deferred drain) then closes the connection.
	dctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	bus.deregister(dctx, logf)
	cancel()
}
