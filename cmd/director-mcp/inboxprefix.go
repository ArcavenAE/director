package main

import (
	"os"
	"regexp"
	"strings"
)

// busUserName is the shape of a bus user this process can name an inbox for: a
// team, a team and a role joined by a dot, or the director.
var busUserName = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)

// ownInboxPrefix is the reply-subject prefix for this process's connection:
// _INBOX.<bus user>, with a dot in the name written as "~" so the user stays one
// subject token. It stays under _INBOX. so an existing grant on _INBOX.> still
// covers it. Empty means the client library's default: no user name, a creds
// file (which wins over the user in natsAuthOption), or a name that cannot be a
// subject token. Sessions that share a bus user share the prefix; the library
// adds a token of its own for each connection.
//
// Only DIRECTOR_NATS_USER is read. A user written inside NATS_URL is not: alone
// it keeps the default inbox, and beside DIRECTOR_NATS_USER it wins when
// connecting while the inbox still carries the variable's name. look opens its
// own connection from the URL and keeps the default too.
func ownInboxPrefix() string {
	user := os.Getenv("DIRECTOR_NATS_USER")
	if os.Getenv("DIRECTOR_NATS_CREDS") != "" || !busUserName.MatchString(user) {
		return ""
	}
	return "_INBOX." + strings.ReplaceAll(user, ".", "~")
}
