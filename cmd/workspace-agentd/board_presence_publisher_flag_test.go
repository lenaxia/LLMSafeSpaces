// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/cmd/workspace-agentd/sessionstate"
	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
)

// board_presence_publisher_flag_test.go — the design-0073 lane-1
// kill-switch pin, wiring side: LLMSAFESPACES_BOARD_PRESENCE_PUBLISHER
// is DEFAULT OFF, and the OFF construction injects NOTHING — the
// sessionstate authority builds with a nil PresenceSink (no loop, no
// publication, no publication CAPABILITY anywhere in the process).
//
// The sync.Once means this is the ONLY test in the package that may
// call boardPresencePublisherEnabled (the once caches the first
// resolution — the boardTransportV2Enabled convention; a second test
// flipping the env would read the stale cache). It pins the OFF
// direction: the kill-switch's default posture.

// TestPin_0073_FlagOff_DefaultOffAndNoSinkInjected — the flag-off path
// compiles, resolves off, and injects no sink (the fold-level no-op is
// presence_pins_test.go's FlagOff pin; this is the wiring's half).
func TestPin_0073_FlagOff_DefaultOffAndNoSinkInjected(t *testing.T) {
	require.False(t, boardPresencePublisherEnabled(),
		"LLMSAFESPACES_BOARD_PRESENCE_PUBLISHER must default OFF (design 0073 §11 lane 1 — the rollout ruling)")
	require.Nil(t, newBoardPresenceSinkForAuthority(),
		"the flag-off construction must inject NO PresenceSink (nil = no loop, no publication, the pre-0073 posture byte-identical)")

	// The loop starter is equally inert: a flag-off boot arms nothing
	// (RunPresencePublisher's nil-sink guard is the fold-level twin).
	a := newAuthorityForPresenceFlagPin(t)
	startBoardPresencePublisher(t.Context(), a)
	// No publication capability exists: the authority's presence seam
	// reports the unwired lane.
	require.Equal(t, int64(0), a.Metrics().PresenceRowsPublished)
	require.Equal(t, int64(0), a.Metrics().PresenceChannelBeats)
}

// newAuthorityForPresenceFlagPin builds a bare authority (the loop
// starter's nil-target shape; no sink, no presence config).
func newAuthorityForPresenceFlagPin(t *testing.T) *sessionstate.Authority {
	t.Helper()
	a, err := sessionstate.New(sessionstate.Config{
		PlatformDir: t.TempDir(),
		Parser:      &nopParser{},
		Passwords:   []string{"agentd-password"},
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = a.Close() })
	return a
}

// nopParser accepts nothing (a bare authority never ingests in this pin).
type nopParser struct{}

func (p *nopParser) Parse(_ []byte) (*abiv1.Event, bool, error) {
	return nil, false, nil
}
