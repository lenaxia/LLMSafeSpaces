package main

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/cmd/workspace-agentd/sessionstate"
)

// TestArmSidecarAuthorityLoops_OpencodeStartsPresencePublisher pins the
// 2026-12-28 P0: after the 0.44.80 sidecar re-flip, opencode workspaces
// published NO board presence (runSidecarCommand armed reseed + watchdog
// but never the publisher), so the API froze every claim. The opencode
// sidecar must start all three, in single-container mode's order.
func TestArmSidecarAuthorityLoops_OpencodeStartsPresencePublisher(t *testing.T) {
	var order []string
	l := sidecarAuthorityLoops{
		reseed: func(context.Context, *sessionstate.Authority, sessionstate.ReseedReason) {
			order = append(order, "reseed")
		},
		watchdog: func(context.Context, string, *sessionstate.Authority, time.Duration) {
			order = append(order, "watchdog")
		},
		publisher: func(context.Context, *sessionstate.Authority) { order = append(order, "publisher") },
	}
	armSidecarAuthorityLoops(context.Background(), &sessionstate.Authority{}, false, l)
	require.Equal(t, []string{"reseed", "watchdog", "publisher"}, order,
		"the opencode sidecar must start the board presence publisher (else the API freezes claims after 2h)")
}

// TestArmSidecarAuthorityLoops_PiDoesNotStartASecondPublisher: the pi leg
// starts its publisher inside wirePiSidecarAuthority
// (piPresencePublisherStart); arming here too would run two loops.
func TestArmSidecarAuthorityLoops_PiDoesNotStartASecondPublisher(t *testing.T) {
	published := 0
	l := sidecarAuthorityLoops{
		reseed:    func(context.Context, *sessionstate.Authority, sessionstate.ReseedReason) {},
		watchdog:  func(context.Context, string, *sessionstate.Authority, time.Duration) {},
		publisher: func(context.Context, *sessionstate.Authority) { published++ },
	}
	armSidecarAuthorityLoops(context.Background(), &sessionstate.Authority{}, true, l)
	require.Zero(t, published)
}

// TestArmSidecarAuthorityLoops_NilAuthorityStartsNothing: a degraded boot
// (no authority) starts no authority loops.
func TestArmSidecarAuthorityLoops_NilAuthorityStartsNothing(t *testing.T) {
	called := false
	f := func() { called = true }
	l := sidecarAuthorityLoops{
		reseed:    func(context.Context, *sessionstate.Authority, sessionstate.ReseedReason) { f() },
		watchdog:  func(context.Context, string, *sessionstate.Authority, time.Duration) { f() },
		publisher: func(context.Context, *sessionstate.Authority) { f() },
	}
	armSidecarAuthorityLoops(context.Background(), nil, false, l)
	require.False(t, called)
}

// TestSidecarAuthorityLoopStarters_ProductionWiresThePublisher guards the
// production seam itself: the real starter set must carry a publisher.
func TestSidecarAuthorityLoopStarters_ProductionWiresThePublisher(t *testing.T) {
	require.NotNil(t, sidecarAuthorityLoopStarters.reseed)
	require.NotNil(t, sidecarAuthorityLoopStarters.watchdog)
	require.NotNil(t, sidecarAuthorityLoopStarters.publisher)
}
