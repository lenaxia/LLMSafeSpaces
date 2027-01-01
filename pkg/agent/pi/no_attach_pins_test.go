// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package pi

// no_attach_pins_test.go — the tsk-early-podium-feels born-red pins at
// the adapter layer: the open-class split of the SessionClient
// contract. The MONITORED open (Adapter.Stream — the platform's
// held/reconnecting event streams) must ride EventsNoAttach and spawn
// no child; the PROMPTED open (Adapter.Send's subscribe-before-prompt
// settle gate) keeps the attaching Events. The 2026-12-12 incident's
// loop was a default-attach on a reconnecting monitored open — ~14
// children/minute of inflow against the 5-minute never-prompted TTL,
// ~70 children steady-state. The wire-level (`?attach=0` on the
// request) and reconnect-cycle pins live on the real transport
// (podtransport_test.go); this file pins the adapter's open CLASS.

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// TestAdapter_Stream_RidesNoAttachOpen: the monitoring open never
// carries the attach. Stream is the surface held event streams ride —
// its open must be the no-attach one, and it must never touch the
// attaching Events (one reconnect-per-attach was the incident's
// inflow).
func TestAdapter_Stream_RidesNoAttachOpen(t *testing.T) {
	a, ft := newFixtureAdapter(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	evCh, err := a.Stream(ctx, fUserID, fWorkspaceID, fixtureSessionID)
	require.NoError(t, err)

	// Drive one scripted run through the session client directly — no
	// Send (which would open its own attaching subscription and muddy
	// the open-class counters this pin reads). The fixture replays the
	// event script to the live subscribers.
	sc, serr := ft.Session(ctx, fUserID, fWorkspaceID, fixtureSessionID)
	require.NoError(t, serr)
	fc, ok := sc.(*fixtureClient)
	require.True(t, ok, "the fixture transport's session client")
	_, err = fc.deliver(map[string]any{"type": "prompt", "message": "stream me"}, "prompt")
	require.NoError(t, err)

	// The subscription semantics are byte-identical across the open
	// classes: records flow and the channel closes when the ctx ends
	// (the no-attach open is the SAME subscription, minus the attach).
	select {
	case _, ok := <-evCh:
		require.True(t, ok, "the stream must deliver records")
	case <-time.After(5 * time.Second):
		t.Fatalf("the no-attach stream delivered no record within 5s")
	}

	ft.mu.Lock()
	noAttach, attaching := ft.eventsNoAttachOpens, ft.eventsOpens
	ft.mu.Unlock()
	assert.Equal(t, 1, noAttach,
		"Stream must open the monitoring surface (EventsNoAttach)")
	assert.Zero(t, attaching,
		"Stream must NEVER open the attaching Events — one attach per reconnect was the incident's inflow leak (tsk-early-podium-feels)")
}

// TestAdapter_Send_RidesAttachingOpen — the teeth: the prompted open
// keeps the attaching Events. The default attach is the PROMPTED
// caller's contract (Send's subscribe-before-prompt settle gate wants
// the live child its prompt attaches); a pin that only proved Stream
// childless would not notice the open classes collapsing into each
// other (EventsNoAttach delegating to Events, or Send flipping to the
// no-attach open and losing its settle gate).
func TestAdapter_Send_RidesAttachingOpen(t *testing.T) {
	a, ft := newFixtureAdapter(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	m, err := a.Send(ctx, fUserID, fWorkspaceID, fixtureSessionID,
		"remember the number 42", session.SendOpts{})
	require.NoError(t, err)
	require.Equal(t, session.MessageAssistant, m.Type,
		"the settle gate completes the run (the attaching subscription read it)")

	ft.mu.Lock()
	noAttach, attaching := ft.eventsNoAttachOpens, ft.eventsOpens
	ft.mu.Unlock()
	assert.GreaterOrEqual(t, attaching, 1,
		"Send's subscribe-before-prompt settle gate rides the attaching Events")
	assert.Zero(t, noAttach,
		"the prompted open must not silently become the monitoring open — its settle gate needs the live child")
}
