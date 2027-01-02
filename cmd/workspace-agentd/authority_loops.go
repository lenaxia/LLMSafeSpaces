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
	"sync"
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
	relayLiveness func(context.Context, *sync.WaitGroup, *relayLivenessMonitor, relayLivenessConfig)
}

// authorityLoopInputs are the per-boot values the rows consume.
type authorityLoopInputs struct {
	// authority is nil on a degraded boot (needsAuthority rows skip).
	authority *sessionstate.Authority
	client    *OpenCodeClient
	// relayLiveness is the monitor healthz/readyz/statusz read; the
	// caller assigns the same pointer to serverDeps.relayLiveness. Nil
	// skips the row (no surface to feed).
	relayLiveness *relayLivenessMonitor
	// wg joins loops that runShutdown must drain (bgWg).
	wg *sync.WaitGroup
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
	zombieArmed:   func() bool { return harnessZombieSweepArmed(os.Getenv) },
	relayLiveness: startRelayLiveness,
}

type authorityLoop struct {
	name string
	// needsAuthority: a degraded boot (nil authority) skips the row.
	needsAuthority bool
	// skip maps a topology that does NOT start the row here to why.
	skip  map[agentdTopology]string
	start func(ctx context.Context, in authorityLoopInputs, s authorityLoopStarters)
}

// authorityLoopTable is in start order: reseed → watchdog → presence
// publisher → zombie sweep → relay liveness (the merge adjudication's
// pinned order; async starts, semantically inert, kept for the wiring
// convention).
var authorityLoopTable = []authorityLoop{
	{
		name:           "state_authority_reseed",
		needsAuthority: true,
		start: func(ctx context.Context, in authorityLoopInputs, s authorityLoopStarters) {
			s.reseed(ctx, in.authority, sessionstate.ReseedReasonBoot)
		},
	},
	{
		// US-69.12 + #1311: the convergence watchdog — ledger sweep,
		// stall detection, metric refresh. Half the 30s lease bound.
		name:           "session_state_watchdog",
		needsAuthority: true,
		start: func(ctx context.Context, in authorityLoopInputs, s authorityLoopStarters) {
			s.watchdog(ctx, os.Getenv("WORKSPACE_ID"), in.authority, sessionstate.ReconcileCadence)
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
		start: func(ctx context.Context, in authorityLoopInputs, s authorityLoopStarters) {
			s.publisher(ctx, in.authority)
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
		start: func(ctx context.Context, in authorityLoopInputs, s authorityLoopStarters) {
			// Belt under the skip: the positive harness gate (#2222
			// gap 1) also disarms a single-container pi boot.
			if s.zombieArmed() {
				s.zombieSweeper(ctx, in.client)
			}
		},
	},
	{
		// US-72.4 (design 0058 §4.5/§4.8): relay liveness over the
		// batch's relay-fronted providers, feeding the healthz/readyz/
		// statusz relay slice the controller mirrors into
		// SecretsDelivery (DegradedReason, RelayRevision). Batch-file
		// side: no authority dependency. Every topology, harness-
		// agnostic (the probe is the router's /models, not the harness).
		//
		// Degraded semantics (the same in every topology):
		//   - relay-only OFF (or a migration-mode raw batch): no
		//     relay-marked entries → Present=false, no warning, no
		//     degrade. An intentionally absent relay is never a fault.
		//   - relay-only ON, healthy: Present=true, Reachable=true.
		//   - relay-only ON, degraded: Present=true + DegradedReason →
		//     a degraded:<code> healthz warning and the SecretsDelivery
		//     reason (CredentialStale / CredentialRejected). Healthy and
		//     Ready NEVER flip on a relay state: liveness must not kill
		//     a pod over the relay; the §4.8 remedy is bounded re-arm.
		// The pod cannot tell "flag off" from "flag on, raw batch"; the
		// controller's lineage conjunct (staged revision vs
		// RelayRevision) owns that distinction.
		name: "relay_liveness",
		start: func(ctx context.Context, in authorityLoopInputs, s authorityLoopStarters) {
			if in.relayLiveness != nil {
				s.relayLiveness(ctx, in.wg, in.relayLiveness, relayLivenessConfig{})
			}
		},
	},
}

// startAuthorityLoops arms every authorityLoopTable row for topo, in
// order.
func startAuthorityLoops(ctx context.Context, in authorityLoopInputs, topo agentdTopology, s authorityLoopStarters) {
	for _, l := range authorityLoopTable {
		if _, skipped := l.skip[topo]; skipped {
			continue
		}
		if l.needsAuthority && in.authority == nil {
			continue
		}
		l.start(ctx, in, s)
	}
}
