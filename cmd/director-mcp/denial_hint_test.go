package main

// A global send the local broker refuses for lack of permission must say so,
// and must not carry the hint that blames the link (director#157, aae-orc I-927
// B). #313 already names the broker's violation in the error; the hint beside
// it still read "a down link and a credential that does not grant this cluster's
// stream both surface as no responders", so the diagnosis started on the hub.
//
// The broker is a scratch nats-server on a random loopback port with its own
// store dir, never the live bus. One process serves both tiers.

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

const (
	linkOnlyHint   = "a down link and a credential that does not grant this cluster's stream both surface as no responders"
	localRefusal   = "permission denied by the local broker"
	hintNamesLocal = "refuses for lack of permission"
)

// denialRig is a supervisor shim on a scratch server, with a live director row
// to send to. deny lists subjects the seat user may not publish to. With down
// set the hub stream is deleted first, so nothing answers the publish and it
// gets no responders, the way a down leaf link does.
func denialRig(t *testing.T, down bool, deny ...string) (context.Context, *globalTier) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	admin, seat := startScratchServerPublishDeny(t, deny...)
	nc, _ := provision(t, ctx, admin)
	agjs, err := jetstream.NewWithDomain(nc, "global")
	if err != nil {
		t.Fatal(err)
	}
	akv, err := agjs.KeyValue(ctx, globalPresenceBucket)
	if err != nil {
		t.Fatal(err)
	}
	if down {
		if err := agjs.DeleteStream(ctx, globalDirectorStream); err != nil {
			t.Fatal(err)
		}
	}
	putRow(t, ctx, akv, "presence.director.01AAAAAAAAAAAAAAAAAAAAAAAA", directorRow("director", "01AAAAAAAAAAAAAAAAAAAAAAAA"))

	ring := &violationRing{}
	snc, _, err := dialRing(seat, Sender{AgentID: "sup"}, ring)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snc.Close)
	gjs, err := jetstream.NewWithDomain(snc, "global")
	if err != nil {
		t.Fatal(err)
	}
	kv, err := gjs.KeyValue(ctx, globalPresenceBucket)
	if err != nil {
		t.Fatal(err)
	}
	return ctx, &globalTier{violations: ring, cfg: globalConfig{Domain: "global", Cluster: "c1", Role: roleSupervisor}, js: gjs, kv: kv}
}

// POSITIVE: a refused global publish names the subject and the local refusal,
// and does not point at the link.
func TestARefusedGlobalSendNamesTheLocalRefusalAndNotTheLink(t *testing.T) {
	subject := globalSubject("c1", roleDirector)
	ctx, g := denialRig(t, false, subject)
	sctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	err := sendTo(t, sctx, g, "global://director", "m-refused")
	if err == nil {
		t.Fatal("a hub publish the broker denies was accepted")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("the deadline error was lost: %v", err)
	}
	if !strings.Contains(err.Error(), localRefusal) {
		t.Errorf("the error must say %q: %v", localRefusal, err)
	}
	if !strings.Contains(err.Error(), subject) {
		t.Errorf("the error must name the subject %s: %v", subject, err)
	}
	if strings.Contains(err.Error(), linkOnlyHint) {
		t.Errorf("a local refusal must not carry the link-only hint: %v", err)
	}
}

// NEGATIVE: a seat with the grant sends the same message and it is accepted.
func TestAGrantedGlobalSendIsAccepted(t *testing.T) {
	ctx, g := denialRig(t, false)
	sctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := sendTo(t, sctx, g, "global://director", "m-granted"); err != nil {
		t.Fatalf("a granted send failed: %v", err)
	}
}

// NEGATIVE: a genuinely down leaf still reports the link, and the hint now also
// lists the local permission refusal among the causes it cannot tell apart.
func TestADownLeafStillReportsTheLinkNotAPermission(t *testing.T) {
	ctx, g := denialRig(t, true)
	sctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	err := sendTo(t, sctx, g, "global://director", "m-down")
	if err == nil {
		t.Fatal("a send with no responders was accepted")
	}
	if !errors.Is(err, nats.ErrNoResponders) && !errors.Is(err, jetstream.ErrNoStreamResponse) {
		t.Errorf("the down-leaf stand-in must fail as no responders, not as a plain timeout: %v", err)
	}
	if strings.Contains(err.Error(), localRefusal) {
		t.Errorf("a down link must not read as a permission refusal: %v", err)
	}
	if !strings.Contains(err.Error(), "leaf link") {
		t.Errorf("a down link must still name the link: %v", err)
	}
	if !strings.Contains(err.Error(), hintNamesLocal) {
		t.Errorf("the hint must list a local permission refusal beside the link and the grant: %v", err)
	}
}
