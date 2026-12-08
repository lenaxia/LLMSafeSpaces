// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package sessionstate_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
)

// permission_ask_bound_wire_2155_test.go — the #2155 wire leg (a
// regression guard, born green): the deny bound's resolution is only
// fixable API-side because the resolution EVENT reaches the API — the
// folded INPUT_RESOLVED frame must land on the subscriber stream (the
// wire the usagestream consumer drinks), not merely clear the internal
// projection. The #1722 incident class is exactly a state transition
// that mutated silently with no publication; this pin holds the deny
// bound's resolution to the ordered-publication bar so a future refactor
// cannot re-silent it (which would strand the inbox terminalization —
// the API-side fix consumes THIS frame).

// TestPin_2155_DenyBoundResolution_LandsInputResolvedOnStream: a
// board-worker permission ask past the bound resolves DENIED through the
// answer forward, and the resolution PUBLISHES — the subscriber sees the
// INPUT_REQUEST publication followed by the INPUT_RESOLVED publication
// (the frame the API's usagestream consumer translates into the bridge's
// InputResolved — the inbox terminalization call site).
func TestPin_2155_DenyBoundResolution_LandsInputResolvedOnStream(t *testing.T) {
	h := newBoundHarness(t, func(string) bool { return true }, 40*time.Millisecond)

	stream, stop, err := h.a.Stream(context.Background())
	require.NoError(t, err)
	defer stop()
	// Drain the connection's mandatory first snapshot frame.
	select {
	case <-stream:
	case <-time.After(2 * time.Second):
		t.Fatal("snapshot frame never arrived")
	}

	h.a.IngestForTest(askPermission("ses_worker", "per_wire"))
	h.store.register("ses_worker", &abiv1.InputRequest{Id: "per_wire", Kind: abiv1.InputKind_INPUT_KIND_PERMISSION})
	time.Sleep(60 * time.Millisecond) // past the injected bound

	stats := h.a.Reconcile(context.Background())
	require.Equal(t, 1, stats.PermissionAskDenied, "the bound denied the ask")
	require.Len(t, h.actor.answersOf(), 1, "the deny forward fired exactly once")

	// The two publications after the snapshot: the ask's INPUT_REQUEST,
	// then the resolution's INPUT_RESOLVED — ON THE WIRE.
	frames := collectFrames(stream, 2)
	require.Len(t, frames, 2, "the ask and its deny-bound resolution both published")
	seen := map[abiv1.EventType]string{}
	for _, f := range frames {
		evt := f.GetEvent().GetEvent()
		seen[evt.GetType()] = evt.GetInput().GetId()
	}
	assert.Equal(t, "per_wire", seen[abiv1.EventType_EVENT_TYPE_INPUT_REQUEST],
		"the ask's INPUT_REQUEST publication is on the stream")
	assert.Equal(t, "per_wire", seen[abiv1.EventType_EVENT_TYPE_INPUT_RESOLVED],
		"the deny-bound resolution PUBLISHES INPUT_RESOLVED — the frame the API-side #2155 fix consumes")
}
