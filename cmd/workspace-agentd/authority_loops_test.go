// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/cmd/workspace-agentd/sessionstate"
)

func recordingStarters(order *[]string) authorityLoopStarters {
	return authorityLoopStarters{
		reseed: func(context.Context, *sessionstate.Authority, sessionstate.ReseedReason) {
			*order = append(*order, "reseed")
		},
		watchdog: func(context.Context, string, *sessionstate.Authority, time.Duration) {
			*order = append(*order, "watchdog")
		},
		publisher:     func(context.Context, *sessionstate.Authority) { *order = append(*order, "publisher") },
		zombieSweeper: func(context.Context, *OpenCodeClient) { *order = append(*order, "zombie") },
		zombieArmed:   func() bool { return true },
	}
}

// TestStartAuthorityLoops_PerTopology pins every topology's loop set and
// order. The opencode sidecar row is the 2026-12-29 P0 (#2688): it must
// start the board presence publisher, or the API freezes claims.
func TestStartAuthorityLoops_PerTopology(t *testing.T) {
	cases := map[agentdTopology][]string{
		topologySingleContainer: {"reseed", "watchdog", "publisher", "zombie"},
		topologySidecarOpencode: {"reseed", "watchdog", "publisher", "zombie"},
		// pi: its own publisher (piSidecarLoops), no opencode-store sweep.
		topologySidecarPi: {"reseed", "watchdog"},
	}
	for topo, want := range cases {
		t.Run(string(topo), func(t *testing.T) {
			var order []string
			startAuthorityLoops(context.Background(), &sessionstate.Authority{}, nil, topo, recordingStarters(&order))
			require.Equal(t, want, order)
		})
	}
}

// TestStartAuthorityLoops_NilAuthorityStartsOnlyTheSweeper: a degraded
// boot (no authority) starts no authority loop; the store-side zombie
// sweep does not depend on the authority (pre-refactor behavior in
// both entry points).
func TestStartAuthorityLoops_NilAuthorityStartsOnlyTheSweeper(t *testing.T) {
	for _, topo := range []agentdTopology{topologySingleContainer, topologySidecarOpencode} {
		var order []string
		startAuthorityLoops(context.Background(), nil, nil, topo, recordingStarters(&order))
		require.Equal(t, []string{"zombie"}, order, topo)
	}
	var order []string
	startAuthorityLoops(context.Background(), nil, nil, topologySidecarPi, recordingStarters(&order))
	require.Empty(t, order)
}

// TestStartAuthorityLoops_ZombieHarnessGate: the positive harness gate
// still disarms the sweep (single-container pi boot).
func TestStartAuthorityLoops_ZombieHarnessGate(t *testing.T) {
	var order []string
	s := recordingStarters(&order)
	s.zombieArmed = func() bool { return false }
	startAuthorityLoops(context.Background(), &sessionstate.Authority{}, nil, topologySingleContainer, s)
	require.Equal(t, []string{"reseed", "watchdog", "publisher"}, order)
}

// TestAuthorityLoopTable_SkipsAreExplained: every exception names its
// reason, and only known topologies are keyed.
func TestAuthorityLoopTable_SkipsAreExplained(t *testing.T) {
	known := map[agentdTopology]bool{topologySingleContainer: true, topologySidecarOpencode: true, topologySidecarPi: true}
	for _, l := range authorityLoopTable {
		for topo, why := range l.skip {
			require.True(t, known[topo], "%s: unknown topology %q", l.name, topo)
			require.NotEmpty(t, strings.TrimSpace(why), "%s: skip for %s needs a reason", l.name, topo)
		}
	}
}

// TestProductionAuthorityLoopStarters_AllWired: the production seam
// carries every starter (a nil one would panic at boot, a no-op one is
// the P0 class).
func TestProductionAuthorityLoopStarters_AllWired(t *testing.T) {
	s := productionAuthorityLoopStarters
	require.NotNil(t, s.reseed)
	require.NotNil(t, s.watchdog)
	require.NotNil(t, s.publisher)
	require.NotNil(t, s.zombieSweeper)
	require.NotNil(t, s.zombieArmed)
}

// TestAuthorityLoopsCallSitesPinned pins the CALL SITES (review r1 of
// #2688): the table tests inject their own starters, so deleting the
// production call in either entry point would leave them green.
func TestAuthorityLoopsCallSitesPinned(t *testing.T) {
	src, err := os.ReadFile("authority_loops.go")
	require.NoError(t, err)
	require.Contains(t, string(src), "publisher: startBoardPresencePublisher,",
		"the production starter set must wire the REAL presence publisher, not a no-op")

	require.Contains(t, entryFuncBody(t, "main.go", "main"),
		"startAuthorityLoops(bgCtx, stateAuthority, client, topologySingleContainer, productionAuthorityLoopStarters)")
	require.Contains(t, entryFuncBody(t, "sidecar_mode.go", "runSidecarCommand"),
		"startAuthorityLoops(bgCtx, sidecarAuthority, client, sidecarTopology(piWorkspace), productionAuthorityLoopStarters)",
		"runSidecarCommand must arm the authority loops (incl. the board presence publisher) — the 2026-12-29 P0 was exactly this call missing")
}

// entryFuncBody returns the source of func name in file (up to the next
// top-level func).
func entryFuncBody(t *testing.T, file, name string) string {
	t.Helper()
	body, err := os.ReadFile(file)
	require.NoError(t, err)
	src := string(body)
	start := strings.Index(src, "\nfunc "+name+"(")
	require.GreaterOrEqual(t, start, 0, "func %s not found in %s", name, file)
	rest := src[start+1:]
	if end := strings.Index(rest, "\nfunc "); end > 0 {
		rest = rest[:end]
	}
	return rest
}
