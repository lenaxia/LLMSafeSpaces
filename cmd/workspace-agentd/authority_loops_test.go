// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"os"
	"strings"
	"sync"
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
		relayLiveness: func(context.Context, *sync.WaitGroup, *relayLivenessMonitor, relayLivenessConfig) {
			*order = append(*order, "relay")
		},
	}
}

// fullInputs is a boot with an authority and a relay monitor.
func fullInputs(t *testing.T) authorityLoopInputs {
	return authorityLoopInputs{
		authority:     &sessionstate.Authority{},
		relayLiveness: newRelayLivenessMonitor(t.TempDir()+"/none.json", nil),
		wg:            &sync.WaitGroup{},
	}
}

// TestStartAuthorityLoops_PerTopology pins every topology's loop set and
// order. The opencode sidecar row is the 2026-12-29 P0 (#2688): it must
// start the board presence publisher, or the API freezes claims. Both
// sidecar rows start relay liveness (tsk-savvy-javelin-recants: the
// inventory's GAP — sidecar healthz carried no relay slice).
func TestStartAuthorityLoops_PerTopology(t *testing.T) {
	cases := map[agentdTopology][]string{
		topologySingleContainer: {"reseed", "watchdog", "publisher", "zombie", "relay"},
		topologySidecarOpencode: {"reseed", "watchdog", "publisher", "zombie", "relay"},
		// pi: its own publisher (piSidecarLoops), no opencode-store sweep.
		topologySidecarPi: {"reseed", "watchdog", "relay"},
	}
	for topo, want := range cases {
		t.Run(string(topo), func(t *testing.T) {
			var order []string
			startAuthorityLoops(context.Background(), fullInputs(t), topo, recordingStarters(&order))
			require.Equal(t, want, order)
		})
	}
}

// TestStartAuthorityLoops_RelayLivenessGetsTheDepsMonitor: the row hands
// the starter the SAME monitor (and wg) the caller wired into
// serverDeps — a second monitor would probe while healthz reads a
// never-evaluated one (Present=false forever: a silent relay outage).
func TestStartAuthorityLoops_RelayLivenessGetsTheDepsMonitor(t *testing.T) {
	for _, topo := range []agentdTopology{topologySingleContainer, topologySidecarOpencode, topologySidecarPi} {
		in := fullInputs(t)
		var gotMon *relayLivenessMonitor
		var gotWg *sync.WaitGroup
		var order []string
		s := recordingStarters(&order)
		s.relayLiveness = func(_ context.Context, wg *sync.WaitGroup, m *relayLivenessMonitor, _ relayLivenessConfig) {
			gotWg, gotMon = wg, m
		}
		startAuthorityLoops(context.Background(), in, topo, s)
		require.Same(t, in.relayLiveness, gotMon, topo)
		require.Same(t, in.wg, gotWg, topo)
	}
}

// TestStartAuthorityLoops_NilRelayMonitorSkipsTheRow: no monitor, no
// loop (nothing would read it).
func TestStartAuthorityLoops_NilRelayMonitorSkipsTheRow(t *testing.T) {
	var order []string
	in := fullInputs(t)
	in.relayLiveness = nil
	startAuthorityLoops(context.Background(), in, topologySidecarOpencode, recordingStarters(&order))
	require.NotContains(t, order, "relay")
}

// TestStartAuthorityLoops_NilAuthorityStartsOnlyAuthorityFreeRows: a
// degraded boot (no authority) starts no authority loop; the store-side
// zombie sweep and the batch-file relay liveness do not depend on the
// authority (relay health must stay visible on exactly the boots that
// are already degraded).
func TestStartAuthorityLoops_NilAuthorityStartsOnlyAuthorityFreeRows(t *testing.T) {
	for _, topo := range []agentdTopology{topologySingleContainer, topologySidecarOpencode} {
		var order []string
		in := fullInputs(t)
		in.authority = nil
		startAuthorityLoops(context.Background(), in, topo, recordingStarters(&order))
		require.Equal(t, []string{"zombie", "relay"}, order, topo)
	}
	var order []string
	in := fullInputs(t)
	in.authority = nil
	startAuthorityLoops(context.Background(), in, topologySidecarPi, recordingStarters(&order))
	require.Equal(t, []string{"relay"}, order)
}

// TestStartAuthorityLoops_ZombieHarnessGate: the positive harness gate
// still disarms the sweep (single-container pi boot).
func TestStartAuthorityLoops_ZombieHarnessGate(t *testing.T) {
	var order []string
	s := recordingStarters(&order)
	s.zombieArmed = func() bool { return false }
	startAuthorityLoops(context.Background(), fullInputs(t), topologySingleContainer, s)
	require.Equal(t, []string{"reseed", "watchdog", "publisher", "relay"}, order)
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
	require.NotNil(t, s.relayLiveness)
}

// TestAuthorityLoopsCallSitesPinned pins the CALL SITES (review r1 of
// #2688): the table tests inject their own starters, so deleting the
// production call in either entry point would leave them green.
func TestAuthorityLoopsCallSitesPinned(t *testing.T) {
	src, err := os.ReadFile("authority_loops.go")
	require.NoError(t, err)
	// Every production field is pinned to its REAL starter: a no-op swap
	// of any one passes the injected-starter tests and silently disarms
	// that loop (the #2688 P0 class).
	for _, line := range []string{
		"reseed: startStateAuthorityReseed,",
		"go runSessionStateWatchdog(ctx, ws, a, d)",
		"publisher: startBoardPresencePublisher,",
		"startHarnessZombieSweeper(ctx, c)",
		"zombieArmed:   func() bool { return harnessZombieSweepArmed(os.Getenv) },",
		"relayLiveness: startRelayLiveness,",
	} {
		require.Contains(t, productionStartersSource(t, string(src)), line,
			"productionAuthorityLoopStarters must wire the REAL starter, not a no-op")
	}

	require.Contains(t, entryFuncBody(t, "main.go", "main"),
		"startAuthorityLoops(bgCtx, authorityLoopInputs{authority: stateAuthority, client: client, relayLiveness: relayLiveness, wg: &bgWg}, topologySingleContainer, productionAuthorityLoopStarters)")
	require.Contains(t, entryFuncBody(t, "sidecar_mode.go", "runSidecarCommand"),
		"startAuthorityLoops(bgCtx, authorityLoopInputs{authority: sidecarAuthority, client: client, relayLiveness: deps.relayLiveness, wg: &bgWg}, sidecarTopology(piWorkspace), productionAuthorityLoopStarters)",
		"runSidecarCommand must arm the authority loops (incl. the board presence publisher) — the 2026-12-29 P0 was exactly this call missing")
}

// productionStartersSource returns the productionAuthorityLoopStarters
// literal only, so a pinned line elsewhere in the file can't satisfy it.
func productionStartersSource(t *testing.T, src string) string {
	t.Helper()
	start := strings.Index(src, "var productionAuthorityLoopStarters = authorityLoopStarters{")
	require.GreaterOrEqual(t, start, 0, "productionAuthorityLoopStarters not found")
	rest := src[start:]
	end := strings.Index(rest, "\n}\n")
	require.Greater(t, end, 0)
	return rest[:end]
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
