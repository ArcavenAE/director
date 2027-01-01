package main

// What a --preflight failure exits with. A caller that runs the preflight before
// it starts a seat tries again on 75 (EX_TEMPFAIL) and holds on anything else,
// so 75 means only that the bus or the hub could not be reached or did not
// answer within its wait. Every choice here is made by the error's type.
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

// redactConnectError is a connect error fit to print. A URL that does not parse
// gets no detail: the parser quotes pieces of it, which can be pieces of a
// password.
func redactConnectError(err error, servers string) error {
	var parse *url.Error
	if errors.As(err, &parse) {
		return redactedError{msg: "NATS_URL does not parse", err: err}
	}
	return redactedError{msg: redactLogins(err.Error(), servers), err: err}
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
