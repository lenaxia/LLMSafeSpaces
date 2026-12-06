// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/cmd/workspace-agentd/sessionstate"
	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
)

// board_presence_publisher_flag_test.go — the design-0073 flag pin,
// wiring side, as amended by §11 lane 4: LLMSAFESPACES_BOARD_PRESENCE_
// PUBLISHER is DEFAULT ON (the staged default-on rollout — the
// publisher is the ground-truth channel the v3 consult keys on), and
// env=false is the kill-switch restoring the dark pre-0073 posture
// after a process restart.
//
// The sync.Once means this is the ONLY test in the package that may
// call boardPresencePublisherEnabled (the once caches the first
// resolution — the boardTransportV2Enabled convention; a second test
// flipping the env would read the stale cache). It pins the DEFAULT
// direction and the default-on construction's honest degradation: a
// process without automation deps (this test process) must resolve
// ON yet build NO sink — the flag flip must never fabricate a
// publication capability the environment cannot back (the boot rule).

// TestPin_0073_FlagDefaultOn_UnwiredWithoutDeps — the lane-4 posture:
// the flag defaults ON, and the default-on construction without
// automation deps injects NOTHING (nil PresenceSink — no loop, no
// publication, the unwired degradation pinned; the kill-switch's
// fold-level no-op is presence_pins_test.go's FlagOff pin, which
// constructs the nil sink directly and stays valid verbatim).
func TestPin_0073_FlagDefaultOn_UnwiredWithoutDeps(t *testing.T) {
	require.True(t, boardPresencePublisherEnabled(),
		"LLMSAFESPACES_BOARD_PRESENCE_PUBLISHER must default ON (design 0073 §11 lane 4 — the flag-flip rollout ruling; env=false is the kill-switch)")
	require.Nil(t, newBoardPresenceSinkForAuthority(),
		"no automation deps → NO PresenceSink (the unwired degradation; the default-on flip must never fabricate a publication capability)")

	// The loop starter is equally honest: an authority constructed
	// without a sink (the unwired shape) arms nothing —
	// RunPresencePublisher's nil-sink guard is the fold-level twin.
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
