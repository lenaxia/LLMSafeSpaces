// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// authority_loops.go — the ONE declaration of the authority-side
// background loops every agentd topology arms once its session-state
// authority exists. Before this table, main.go (single-container) and
// runSidecarCommand (sidecar) each carried a hand-maintained copy; the
// 2026-12-29 P0 (#2688) was the sidecar copy missing the board presence
// publisher (claims froze, the board reaped leases). A loop added here
// starts in every topology unless its row names the topology in skip,
// with the reason.
//
// The entry-level starters that stay inline (ordering-bound: boot gates,
// deps construction, the supervisor link) are inventoried per topology
// in authority_loops_inventory_test.go, which fails when a starter is
// added to one entry point without a declared exception.

import (
	"context"
	"os"
	"time"

	"github.com/lenaxia/llmsafespaces/cmd/workspace-agentd/sessionstate"
)

// agentdTopology names the process shape that arms the loops.
type agentdTopology string

const (
	// topologySingleContainer is main.go's mode (agentd is the
	// harness's parent). Being removed (tsk-claret-octave-upholds):
	// delete this constant and every skip entry keyed on it.
	topologySingleContainer agentdTopology = "single-container"
	topologySidecarOpencode agentdTopology = "sidecar-opencode"
	topologySidecarPi       agentdTopology = "sidecar-pi"
)

func sidecarTopology(piWorkspace bool) agentdTopology {
	if piWorkspace {
		return topologySidecarPi
	}
	return topologySidecarOpencode
}

// authorityLoopStarters are the loop entry points the table calls (a
// seam so the wiring is unit-testable; production uses
// productionAuthorityLoopStarters).
type authorityLoopStarters struct {
	reseed        func(context.Context, *sessionstate.Authority, sessionstate.ReseedReason)
	watchdog      func(context.Context, string, *sessionstate.Authority, time.Duration)
	publisher     func(context.Context, *sessionstate.Authority)
	zombieSweeper func(context.Context, *OpenCodeClient)
	zombieArmed   func() bool
	bootReplay    func(context.Context, *OpenCodeClient, bootTurnReplayInputs)
}

// bootTurnReplayInputs is what the boot_turn_replay row needs from its
// entry point: the topology's ONE turn-resume supervisor (the runtime
// #1732 classifier's own, so both arms share one budget and cooldown
// ledger; nil when AGENTD_TURN_AUTO_RESUME=0 wired none), the restart
// marker's pending-turn hint, and an optional gate the replay waits on
// before it fires.
type bootTurnReplayInputs struct {
	supervisor *turnResumeSupervisor
	hint       PendingTurnHint
	hasHint    bool
	ready      func(context.Context)
}

var productionAuthorityLoopStarters = authorityLoopStarters{
	reseed: startStateAuthorityReseed,
	watchdog: func(ctx context.Context, ws string, a *sessionstate.Authority, d time.Duration) {
		go runSessionStateWatchdog(ctx, ws, a, d)
	},
	publisher: startBoardPresencePublisher,
	zombieSweeper: func(ctx context.Context, c *OpenCodeClient) {
		startHarnessZombieSweeper(ctx, c)
	},
	zombieArmed: func() bool { return harnessZombieSweepArmed(os.Getenv) },
	bootReplay: func(ctx context.Context, c *OpenCodeClient, in bootTurnReplayInputs) {
		go func() {
			if in.ready != nil {
				in.ready(ctx)
			}
			startBootTurnReplay(ctx, c, in.hint, in.hasHint, in.supervisor)
		}()
	},
}

type authorityLoop struct {
	name string
	// needsAuthority: a degraded boot (nil authority) skips the row.
	needsAuthority bool
	// skip maps a topology that does NOT start the row here to why.
	skip  map[agentdTopology]string
	start func(ctx context.Context, a *sessionstate.Authority, client *OpenCodeClient, replay bootTurnReplayInputs, s authorityLoopStarters)
}

// authorityLoopTable is in start order: reseed → watchdog → presence
// publisher → zombie sweep (the merge adjudication's pinned order;
// async starts, semantically inert, kept for the wiring convention) →
// boot turn replay.
var authorityLoopTable = []authorityLoop{
	{
		name:           "state_authority_reseed",
		needsAuthority: true,
		start: func(ctx context.Context, a *sessionstate.Authority, _ *OpenCodeClient, _ bootTurnReplayInputs, s authorityLoopStarters) {
			s.reseed(ctx, a, sessionstate.ReseedReasonBoot)
		},
	},
	{
		// US-69.12 + #1311: the convergence watchdog — ledger sweep,
		// stall detection, metric refresh. Half the 30s lease bound.
		name:           "session_state_watchdog",
		needsAuthority: true,
		start: func(ctx context.Context, a *sessionstate.Authority, _ *OpenCodeClient, _ bootTurnReplayInputs, s authorityLoopStarters) {
			s.watchdog(ctx, os.Getenv("WORKSPACE_ID"), a, sessionstate.ReconcileCadence)
		},
	},
	{
		// Design 0073 lane 1: the board presence publisher (flag-gated
		// inside — a flag-off boot publishes nothing).
		name:           "board_presence_publisher",
		needsAuthority: true,
		skip: map[agentdTopology]string{
			// pi starts its own publisher from piSidecarLoops
			// (piPresencePublisherStart): the authority's publisher
			// when mounted, the harness-status fold when it is not —
			// so it must run even on a nil-authority boot, and a
			// second start here would run two loops.
			topologySidecarPi: "piSidecarLoops → piPresencePublisherStart",
		},
		start: func(ctx context.Context, a *sessionstate.Authority, _ *OpenCodeClient, _ bootTurnReplayInputs, s authorityLoopStarters) {
			s.publisher(ctx, a)
		},
	},
	{
		// #2151 lane 7: the harness-store zombie repair (boot pass,
		// generation boundaries, interval wake). Store-side: no
		// authority dependency.
		name: "harness_zombie_sweeper",
		skip: map[agentdTopology]string{
			// opencode-store machinery only: a pi pod's agent addr is
			// the supervise-pi bridge (/session/status 404s) and the
			// pi store has no opencode part rows (review r3).
			topologySidecarPi: "opencode-store only",
		},
		start: func(ctx context.Context, _ *sessionstate.Authority, client *OpenCodeClient, _ bootTurnReplayInputs, s authorityLoopStarters) {
			// Belt under the skip: the positive harness gate (#2222
			// gap 1) also disarms a single-container pi boot.
			if s.zombieArmed() {
				s.zombieSweeper(ctx, client)
			}
		},
	},
	{
		// #2420 item 6: the ONE boot pass that re-drives a turn a
		// restart cut (the marker hint + the claim-holder sweep), through
		// the runtime turn-resume supervisor's ledger. No authority
		// dependency (the supervisor's A1 awaiting-input gate reads it
		// when wired).
		name: "boot_turn_replay",
		skip: map[agentdTopology]string{
			// main() fires it inline: after waitForCredentialsVerified
			// and the SSE-connect wait, which run after this table there.
			topologySingleContainer: "main.go → startBootTurnReplay (after the credential + SSE-connect gates)",
			// The replay reads the opencode store. pi's own supervisor
			// scans the durable session tails once the bridge answers
			// (its boot leg); a second pass here would double-fire.
			topologySidecarPi: "startPiTurnResumeSupervisor's boot leg",
		},
		start: func(ctx context.Context, _ *sessionstate.Authority, client *OpenCodeClient, replay bootTurnReplayInputs, s authorityLoopStarters) {
			s.bootReplay(ctx, client, replay)
		},
	},
}

// startAuthorityLoops arms every authorityLoopTable row for topo, in
// order.
func startAuthorityLoops(ctx context.Context, a *sessionstate.Authority, client *OpenCodeClient, topo agentdTopology, replay bootTurnReplayInputs, s authorityLoopStarters) {
	for _, l := range authorityLoopTable {
		if _, skipped := l.skip[topo]; skipped {
			continue
		}
		if l.needsAuthority && a == nil {
			continue
		}
		l.start(ctx, a, client, replay, s)
	}
}
