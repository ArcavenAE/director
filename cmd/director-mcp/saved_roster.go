package main

import "context"

// savedRosterMaxAge is how old the saved roster may be and still leave mail
// out of the cue. It is the age at which a presence row stops proving a seat
// (forRowFresh), so the cue never trusts a list longer than the filter trusts
// one row of it.
var savedRosterMaxAge = forRowFresh

// keepRoster wraps the FOR filter's roster read so a complete answer is kept
// for the cue.
func (g *globalTier) keepRoster(read func(context.Context) ([]map[string]any, presenceScan, error)) func(context.Context) ([]map[string]any, error) {
	return func(ctx context.Context) ([]map[string]any, error) {
		rows, _, err := read(ctx)
		return rows, err
	}
}
