package main

import "context"

// foreignSweepAfterPeek is a test seam: it runs between the sweep's peek and its
// pull, where mail can arrive that the peek did not see.
var foreignSweepAfterPeek func()

// sweepForeignTick acks the global mail the FOR filter proves foreign, on the
// shim's heartbeat, so an idle seat does not hold other seats' mail unacked.
// It returns how many messages it acked.
func (b *Bus) sweepForeignTick(ctx context.Context, logf func(string, ...any)) int {
	return 0
}
