package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
)

// DIRECTOR_NATS_PASS_FILE names a file that holds the bus password, so a
// launcher need not put the secret in the environment it passes on a command
// line (aae-orc-xs6om, aae-orc-fcgpf part a). The file is read through
// nats.UserInfoHandler, so every connect and reconnect reads it again and a
// rotated file takes effect without a restart.
//
// The file must be a regular file with no group or other permission bits.
// When it is set it is the only source of the password: a missing, unreadable
// or loose file is an error, never a quiet fall back to DIRECTOR_NATS_PASS or
// to an empty password. DIRECTOR_NATS_PASS stays the source when no file is
// named, so a running seat keeps working. Errors name the path and the reason,
// never the password.

// checkNatsPassFile reads path and returns the password: trailing newlines
// stripped, as the seat password file is.
func checkNatsPassFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("DIRECTOR_NATS_PASS_FILE %s: %w", path, err)
	}
	defer f.Close()
	// Stat the open descriptor, so the mode checked is the file read.
	st, err := f.Stat()
	if err != nil {
		return "", fmt.Errorf("DIRECTOR_NATS_PASS_FILE %s: %w", path, err)
	}
	if !st.Mode().IsRegular() {
		return "", fmt.Errorf("DIRECTOR_NATS_PASS_FILE %s: not a regular file", path)
	}
	if st.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("DIRECTOR_NATS_PASS_FILE %s: mode %04o lets group or others read it; chmod it to 0600", path, st.Mode().Perm())
	}
	b, err := readAll(f)
	if err != nil {
		return "", fmt.Errorf("DIRECTOR_NATS_PASS_FILE %s: %w", path, err)
	}
	pass := strings.TrimRight(string(b), "\n")
	if pass == "" {
		return "", fmt.Errorf("DIRECTOR_NATS_PASS_FILE %s: file is empty", path)
	}
	return pass, nil
}

func readAll(f *os.File) ([]byte, error) {
	// A password file is a few dozen bytes; a bound keeps a wrong path from
	// reading a large file into memory.
	const limit = 4096
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if len(b) > limit {
		return nil, errors.New("file is larger than 4096 bytes")
	}
	return b, nil
}

// credsJWT is the shape of a JWT: three base64url parts.
var credsJWT = regexp.MustCompile(`^[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+$`)

// readCreds reads a credentials file once, with the path expanded as the library
// expands it, and returns its JWT and seed when it holds both. A caller that
// logs in with these two sends what was checked, whatever happens to the file.
func readCreds(path string) (jwt, seed string, ok bool) {
	path = os.ExpandEnv(path)
	if strings.HasPrefix(path, "~") {
		home := os.Getenv("HOME")
		if home == "" {
			return "", "", false // the library refuses this too
		}
		path = filepath.Join(home, path[1:])
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", "", false
	}
	kp, err := nkeys.ParseDecoratedNKey(b)
	if err != nil {
		return "", "", false
	}
	defer kp.Wipe()
	raw, err := kp.Seed()
	if err != nil {
		return "", "", false
	}
	// With no decorated block the parser hands back the whole file, and a file
	// with only a seed block hands back the seed. Neither is shaped like a JWT.
	jwt, err = nkeys.ParseDecoratedJWT(b)
	if err != nil || !credsJWT.MatchString(jwt) {
		return "", "", false
	}
	return jwt, string(raw), true
}

// errCredsUnusable names the setting and not the path.
var errCredsUnusable = errors.New("DIRECTOR_NATS_CREDS does not name a readable credentials file with a JWT and a seed")

// checkedCredentials logs in from a credentials file that holds a JWT and a
// seed. The file is read when the option is applied, so a bad one fails at
// start, and again on every connect and reconnect, so a rotated file takes
// effect. The JWT sent and the seed that signs come from the same read. A
// reconnect that meets a bad file fails on this side, which the client retries.
func checkedCredentials(path string) nats.Option {
	return func(o *nats.Options) error {
		if _, _, ok := readCreds(path); !ok {
			return errCredsUnusable
		}
		// The library calls UserJWT and then SignatureCB for each attempt, so
		// the seed is held for that one attempt only.
		var seed []byte
		drop := func() {
			clear(seed)
			seed = nil
		}
		o.UserJWT = func() (string, error) {
			drop()
			jwt, s, ok := readCreds(path)
			if !ok {
				return "", errCredsUnusable
			}
			seed = []byte(s)
			return jwt, nil
		}
		o.SignatureCB = func(nonce []byte) ([]byte, error) {
			defer drop()
			if len(seed) == 0 {
				return nil, errCredsUnusable
			}
			kp, err := nkeys.FromSeed(seed)
			if err != nil {
				return nil, errCredsUnusable
			}
			defer kp.Wipe()
			return kp.Sign(nonce)
		}
		return nil
	}
}

// natsAuthOption is the dial credential, from the environment:
//
//	DIRECTOR_NATS_CREDS      a .creds file, wins when set
//	DIRECTOR_NATS_USER       the user name
//	DIRECTOR_NATS_PASS_FILE  the password file, wins over DIRECTOR_NATS_PASS
//	DIRECTOR_NATS_PASS       the password
//
// A nil option with a nil error is the anonymous connect.
func natsAuthOption() (nats.Option, error) {
	return natsAuthOptionReport(func(err error) { fmt.Fprintf(os.Stderr, "director-mcp: %v\n", err) })
}

// natsAuthOptionReport is natsAuthOption with the caller deciding what happens
// to a password-file error met while connecting. That error names the file.
func natsAuthOptionReport(report func(error)) (nats.Option, error) {
	if creds := os.Getenv("DIRECTOR_NATS_CREDS"); creds != "" {
		return checkedCredentials(creds), nil
	}
	user := os.Getenv("DIRECTOR_NATS_USER")
	file := os.Getenv("DIRECTOR_NATS_PASS_FILE")
	if file == "" {
		if user == "" {
			return nil, nil
		}
		return nats.UserInfo(user, os.Getenv("DIRECTOR_NATS_PASS")), nil
	}
	if user == "" {
		return nil, errors.New("DIRECTOR_NATS_PASS_FILE is set but DIRECTOR_NATS_USER is not; the file holds the password, not the user name")
	}
	// Fail at startup, not on the first reconnect.
	if _, err := checkNatsPassFile(file); err != nil {
		return nil, err
	}
	return nats.UserInfoHandler(func() (string, string) {
		pass, err := checkNatsPassFile(file)
		if err != nil {
			// The handler cannot return an error. An empty password makes the
			// broker refuse the connect, which is the loud outcome; the env
			// value is not tried.
			report(err)
			return user, ""
		}
		return user, pass
	}), nil
}
