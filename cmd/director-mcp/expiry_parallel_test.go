package main

import (
	"sync"
	"testing"
)

// The expiry tests wait out a stream's max age, so the ones that own their
// broker and change no other package variable run side by side.

var parallelRead struct {
	sync.Mutex
	users   int
	restore func()
}

// parallelExpiry marks the test parallel and holds the long stream read timeout
// (longSampleRead) while any such test runs. Every parallel test here must call
// it before it does anything, which is what keeps the variable free of races:
// parallel tests start only after the serial ones have finished.
func parallelExpiry(t *testing.T) {
	t.Helper()
	t.Parallel()
	parallelRead.Lock()
	defer parallelRead.Unlock()
	if parallelRead.users == 0 {
		old := streamReadTimeout
		streamReadTimeout = 2 * pastMaxAge
		parallelRead.restore = func() { streamReadTimeout = old }
	}
	parallelRead.users++
	t.Cleanup(func() {
		parallelRead.Lock()
		defer parallelRead.Unlock()
		if parallelRead.users--; parallelRead.users == 0 {
			parallelRead.restore()
		}
	})
}
