package main

// What a --preflight failure exits with. A caller that runs the preflight before
// it starts a seat tries again on 75 (EX_TEMPFAIL) and holds on anything else,
// so 75 means only that the bus or the hub could not be reached or did not
// answer within its wait. Every choice here is made by the error's type, but for
// one: refusedCredential (refusedexit.go) still falls back to the error's text.
//
// One refusal cannot be told from an unreachable hub by type: a wrong hub domain
// name, or a credential without this cluster's stream, answers "no responders"
// as a hub that is down does, so it exits 75 too.

import (
	"context"
	"errors"
	"io"
	"net"
	"net/url"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

const exitUnreachable = 75

// unreachableError marks a preflight failure as one to try again.
type unreachableError struct{ err error }

func (e unreachableError) Error() string { return e.err.Error() }
func (e unreachableError) Unwrap() error { return e.err }

// preflightExitCode is the status a failed preflight exits with.
func preflightExitCode(err error) int {
	var u unreachableError
	if errors.As(err, &u) {
		return exitUnreachable
	}
	return 1
}

// connectUnreachable reports that a first connect failed because no server
// could be reached or finished the handshake.
func connectUnreachable(err error) bool {
	if refusedCredential(err) {
		return false
	}
	// A *url.Error satisfies net.Error and is a setting, not a network.
	var parse *url.Error
	if errors.As(err, &parse) {
		return false
	}
	// A port out of range dials as a *net.OpError too, around this.
	var addr *net.AddrError
	if errors.As(err, &addr) {
		return false
	}
	if errors.Is(err, nats.ErrNoServers) || errors.Is(err, nats.ErrTimeout) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	// A TLS failure is a certificate or a setting unless it ran out of time.
	if errors.Is(err, nats.ErrTLS) {
		var ne net.Error
		return errors.As(err, &ne) && ne.Timeout()
	}
	// A TLS alert is also a *net.OpError, with another Op.
	var op *net.OpError
	return errors.As(err, &op) && (op.Op == "dial" || op.Op == "read" || op.Op == "write")
}

// refusedBesideUnreachable dials each of several servers alone. nats.go returns
// the last server's error, so a credential one server refused can be hidden
// behind another that is down or silent. It returns the first error that is not
// an unreachable server's, and nil when there is none.
func refusedBesideUnreachable(servers string, self Sender) error {
	list := strings.Split(servers, ",")
	if len(list) < 2 {
		return nil
	}
	for _, s := range list {
		nc, _, err := dialConn(strings.TrimSpace(s), self, nil, false)
		if err == nil {
			nc.Close()
			continue
		}
		if !connectUnreachable(err) {
			return err
		}
	}
	return nil
}

// requestUnanswered reports that a JetStream lookup on a connected client failed
// for want of an answer. A refusal the broker made shows as a timeout too: it is
// in the ring, or it is what closed the connection.
func requestUnanswered(err error, nc *nats.Conn, ring *violationRing, since time.Time) bool {
	if refusedCredential(err) || refusedCredential(nc.LastError()) || ring.any(since) {
		return false
	}
	if errors.Is(err, jetstream.ErrBucketNotFound) || errors.Is(err, jetstream.ErrStreamNotFound) {
		return false
	}
	for _, lost := range []error{context.DeadlineExceeded, nats.ErrTimeout, nats.ErrConnectionClosed,
		nats.ErrDisconnected, nats.ErrConnectionReconnecting, nats.ErrReconnectBufExceeded} {
		if errors.Is(err, lost) {
			return true
		}
	}
	return !nc.IsConnected()
}

// hubUnanswered is requestUnanswered through the leaf link, where "no
// responders" is also the shape of a hub that is not there.
func hubUnanswered(err error, nc *nats.Conn, ring *violationRing, since time.Time) bool {
	if errors.Is(err, nats.ErrNoResponders) {
		return !ring.any(since) && !refusedCredential(nc.LastError())
	}
	return requestUnanswered(err, nc, ring, since)
}

// urlLogins lists what each server in a NATS_URL carries before its "@": a
// user and password, or a token.
func urlLogins(servers string) []string {
	var out []string
	for _, s := range strings.Split(servers, ",") {
		s = strings.TrimSpace(s)
		if _, rest, ok := strings.Cut(s, "://"); ok {
			s = rest
		}
		if at := strings.LastIndex(s, "@"); at > 0 {
			out = append(out, s[:at])
		}
	}
	return out
}

// unreadableServers reports that no part of servers, nor an error about it, is
// fit to print: where a login ends cannot be told, so redaction can leave a
// piece of a password behind. nats.go splits the list at every comma, one
// inside a password too, so a list that carries a login is unreadable.
func unreadableServers(servers string) bool {
	hasLogin := strings.Contains(servers, "@")
	list := strings.Split(servers, ",")
	if hasLogin && len(list) > 1 {
		return true
	}
	for _, s := range list {
		s = strings.TrimSpace(s)
		if !strings.Contains(s, "://") {
			s = "nats://" + s
		}
		u, err := url.Parse(s)
		// An "@" that did not parse as a login is in a host, path or query. One
		// in a path or query is held back on purpose, login or not: it may be the
		// end of a login that was cut there.
		if err != nil || u.Hostname() == "" || (hasLogin && u.User == nil) {
			return true
		}
		// The authority ends at the first "/", "?" or "#". An "@" after it is
		// the real end of a login that was cut there. The raw text is read, so
		// an escaped "%40" does not count.
		_, rest, _ := strings.Cut(s, "://")
		if end := strings.IndexAny(rest, "/?#"); end >= 0 && strings.Contains(rest[end:], "@") {
			return true
		}
	}
	return false
}

// redactLogins removes every login in servers from text.
func redactLogins(text, servers string) string {
	for _, login := range urlLogins(servers) {
		text = strings.ReplaceAll(text, login+"@", "***@")
		secret := login
		if _, pass, ok := strings.Cut(login, ":"); ok {
			secret = pass
		}
		if secret != "" {
			text = strings.ReplaceAll(text, secret, "***")
		}
	}
	return text
}

// redactedError prints without the logins and keeps the error's type.
type redactedError struct {
	msg string
	err error
}

func (e redactedError) Error() string { return e.msg }
func (e redactedError) Unwrap() error { return e.err }

// brokerUnreachable is a first connect's failure fit to print. Servers that
// cannot be read safely are not named and their error gets no detail; a URL
// that does not parse gets none either, since the parser quotes pieces of it.
func brokerUnreachable(err error, servers string) error {
	if unreadableServers(servers) {
		return redactedError{msg: "broker unreachable: NATS_URL cannot be read safely, so it and the error about it are not printed", err: err}
	}
	detail := redactLogins(err.Error(), servers)
	var parse *url.Error
	if errors.As(err, &parse) {
		detail = "NATS_URL does not parse"
	}
	return redactedError{msg: "broker unreachable at " + redactLogins(servers, servers) + ": " + detail, err: err}
}

// hasOwnLogin reports that the environment carries a bus login for this seat:
// a credentials file, or a user with a password or a password file.
func hasOwnLogin(get func(string) string) bool {
	if get("DIRECTOR_NATS_CREDS") != "" {
		return true
	}
	return get("DIRECTOR_NATS_USER") != "" && (get("DIRECTOR_NATS_PASS_FILE") != "" || get("DIRECTOR_NATS_PASS") != "")
}

// loginNotChecked is why --own-login cannot check this seat's login, or "".
func loginNotChecked(get func(string) string) string {
	if !hasOwnLogin(get) {
		return "this seat has no bus login of its own in its environment"
	}
	if len(urlLogins(get("NATS_URL"))) > 0 {
		return "NATS_URL carries a login, which would be used instead of the seat's own"
	}
	return ""
}
