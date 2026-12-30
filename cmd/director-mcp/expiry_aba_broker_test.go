package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

// afterStream runs hook once a head has been read, before the look uses it.
type afterStream struct {
	jetstream.JetStream
	hook func()
}

func (j afterStream) Stream(ctx context.Context, name string) (jetstream.Stream, error) {
	st, err := j.JetStream.Stream(ctx, name)
	if h := j.hook; h != nil {
		h()
	}
	return st, err
}

// idleConsumer has nothing delivered and nothing waiting; hook runs on the read.
type idleConsumer struct {
	jetstream.Consumer
	hook func()
}

func (c idleConsumer) Info(context.Context) (*jetstream.ConsumerInfo, error) {
	if c.hook != nil {
		c.hook()
	}
	return &jetstream.ConsumerInfo{}, nil
}

// The stream is replaced, then restored with its old creation time, while a
// look of the first one runs. That look writes nothing, so restored mail that
// expires below the old last is still reported.
func TestASlowLookCoversNothingAfterItsStreamWasReplacedAndRestored(t *testing.T) {
	for _, when := range []string{"between the head and the sync", "after the sync"} {
		t.Run(when, func(t *testing.T) {
			parallelExpiry(t)
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			_, js := shortLocalInbox(t, ctx)
			for _, id := range []string{"a", "b", "c", "d", "e"} {
				pubEnv(t, ctx, js, lineInbox("x"), id, "INFORM", "old")
			}
			h, err := readStreamHead(ctx, js, "AGENT_INBOX")
			if err != nil {
				t.Fatal(err)
			}
			var w expiryWatch
			w.sync(h.created)
			cycled := false
			cycle := func() {
				if !cycled {
					cycled = true
					w.sync(time.Unix(1, 0))
					w.sync(h.created)
				}
			}
			view, cons := afterStream{JetStream: js}, idleConsumer{}
			if when == "after the sync" {
				cons.hook = cycle
			} else {
				view.hook = cycle
			}
			w.checkFrom(ctx, view, "AGENT_INBOX", w.adoptions(), false, cons)
			if !cycled {
				t.Fatal("setup: the stream was never replaced during the look")
			}
			if note := w.note("AGENT_INBOX", 3, 0, time.Minute); !strings.Contains(note, "sequences 1 to 2 ") {
				t.Fatalf("restored mail expired below the old last and no poll said so: %q", note)
			}
		})
	}
}
