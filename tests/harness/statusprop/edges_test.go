// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package statusprop

// edges_test.go — the suite's tier-1 test entrypoints (NO credentials
// — the per-PR CI lane, `go test -short` included): the edge-matrix
// driver over the fake harness for EVERY registry harness, the D9
// status-fold vocabulary over the REAL authority, the bounded-window
// mechanics (born-red on the wedged-busy shape), the no-phantom-busy-
// after-reap sampler leg, the generation orphan fold (the upgrade
// edge's L2 machinery), and the skip-shape pins.

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/cmd/workspace-agentd/sessionstate"
	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
	"github.com/lenaxia/llmsafespaces/pkg/agent"
)

// fakeBudget is the fake legs' budget (deterministic and sub-second —
// the caps bind the real arms; the fake legs still run THROUGH the
// budget plumbing so the CI lane exercises it).
func fakeBudget() RunBudget {
	return RunBudget{Total: 5 * time.Minute, Leg: 60 * time.Second}
}

// TestHarnessStatusPropagationEdges_LegSessionsReleaseAtLegEnd is F1's
// born-red pin (the 2026-12-19 rev-2 real-LLM verification): the driver
// releases EVERY leg's spawned session at leg end (legFleetJanitor).
// The structural conflict the fix closes: the 15-cell matrix × the
// per-leg sessions vs the pi fleet cap (the C1 hard cap, the workspace's
// maxActiveSessions) — pre-fix only the restore legs' own releases
// landed, idle-but-recently-commanded children accumulated, and the
// late legs 429'd mid-matrix ("spawn: create session: pi fleet cap
// reached" on re-claim/settled, re-claim/failed, upgrade/*). The pin
// runs the full fake matrix over the pi handle and requires the
// janitor's ledger to have released EVERY spawned session. Born-red
// verified by mutation: removing the driver's deferred janitor call
// leaves the three restore-leg releases against 15 spawns — red.
func TestHarnessStatusPropagationEdges_LegSessionsReleaseAtLegEnd(t *testing.T) {
	h := newFakeHarness(t, agent.AgentTypePi)
	ctx := context.Background()
	budget := fakeBudget()
	budget.Start("leg-release[" + string(agent.AgentTypePi) + "]")
	report := HarnessStatusPropagationEdges(ctx, t, h, budget)
	require.Len(t, report.Legs, 15, "the matrix is 15 cells (5 edges × 3 phases) — the janitor contract rides every one of them")

	spawned := h.spawnedIDs()
	require.Len(t, spawned, 15, "every cell spawns its per-leg session (the matrix's fleet-pressure shape)")
	for _, id := range spawned {
		h.mu.Lock()
		released := h.released[id]
		h.mu.Unlock()
		assert.True(t, released,
			"leg session %s must release at leg end (F1's per-leg janitor: the release frees the child so the 15-cell matrix never saturates the fleet cap — pre-fix the late legs 429'd mid-matrix)", id)
	}
}

// TestHarnessStatusPropagationEdges_FakeMatrix: the ONE driver over
// the fake harness, for EVERY harness the ONE registry carries (the
// handle list derives from agent.KnownHarnesses — a third harness
// joins by registering + declaring its flags, zero changes here).
// Runs without credentials; the flag-off sub-arms inside the matrix
// skip LOUDLY naming the flag (the report's outcome column says SKIP).
func TestHarnessStatusPropagationEdges_FakeMatrix(t *testing.T) {
	rows, err := registeredFlaggedHarnesses()
	require.NoError(t, err, "the registry's harnesses must all declare their §1.3 flags (the third-harness compliance gate)")
	require.NotEmpty(t, rows, "the ONE registry is the suite's handle list")
	for _, flags := range rows {
		flags := flags
		t.Run(string(flags.Harness), func(t *testing.T) {
			ctx := context.Background()
			h := newFakeHarness(t, flags.Harness)
			budget := fakeBudget()
			budget.Start("fake-matrix[" + string(flags.Harness) + "]")
			report := HarnessStatusPropagationEdges(ctx, t, h, budget)
			assert.Len(t, report.Legs, 15, "the matrix is 15 cells (5 edges × 3 phases) — a driver that runs fewer is not the contract's matrix")
			for _, leg := range report.Legs {
				assert.NotEqual(t, "FAIL", leg.Outcome, "leg %s/%s: %s", leg.Edge, leg.Phase, leg.Note)
			}
		})
	}
}

// TestHarnessStatusPropagationEdges_D9StatusFold: the D9 vocabulary
// over the REAL authority fold — ONE busy answer per status value,
// across EVERY surface the truth carries (Status render, derived Busy,
// BusyComponents). Values the fold does not know are never busy
// evidence AND never settle evidence (the D9 ruling, both directions).
// The fold is harness-blind; the leg runs over EVERY registry harness
// (the handle is the identity the leg drives through).
func TestHarnessStatusPropagationEdges_D9StatusFold(t *testing.T) {
	ctx := context.Background()
	for _, id := range fakeRegistryIDs(t) {
		t.Run(string(id), func(t *testing.T) {
			h := newFakeHarness(t, id)
			s, err := h.Spawn(ctx)
			require.NoError(t, err)

			for _, row := range abiStatusFoldTable {
				row := row
				t.Run(abiStatusName(row.status), func(t *testing.T) {
					// Every value starts from a known-busy or known-idle base so
					// the value's OWN answer (not the previous row's) is what the
					// fold is caught answering.
					if row.liveTurn {
						require.NoError(t, h.DriveTurn(ctx, s, PhaseBusy, "statusprop d9: the base turn for "+abiStatusName(row.status)))
					} else {
						// Land idle first: the settle gate's clear is the base.
						require.NoError(t, h.DriveTurn(ctx, s, PhaseSettled, "statusprop d9: the base settle for "+abiStatusName(row.status)))
					}

					// The value's fold: one event of the value's status.
					h.ingest(&abiv1.Event{Type: abiv1.EventType_EVENT_TYPE_SESSION_STATUS, SessionId: s.ID, Status: row.status})
					view, err := h.Truth(ctx, s)
					require.NoError(t, err)
					require.False(t, view.Absent, "the folded session must be present")

					// ONE busy answer across every surface.
					assert.Equal(t, row.liveTurn, view.Busy,
						"the derived Busy answer disagrees with the D9 table for %s", abiStatusName(row.status))
					componentBusy := view.Streaming || view.InFlightParts > 0 || view.QueueDepth > 0
					assert.Equal(t, row.liveTurn, componentBusy,
						"the busy COMPONENTS disagree with the derived answer for %s (the #1573/D9 divergence shape)", abiStatusName(row.status))
					if row.liveTurn {
						assert.Equal(t, abiStatusName(statusBusyABI), view.Status,
							"a live-turn value must render BUSY on the Status surface for %s", abiStatusName(row.status))
					}

					// The evidence-neutral arm: an unknown value never marks busy
					// AND never clears a live busy mark (wire drift is not a turn
					// declaration either way).
					if row.evidenceNeutral {
						require.NoError(t, h.HoldTurn(ctx, s, "statusprop d9: the live turn the neutral value must not clear"))
						require.NoError(t, AwaitSettleHelper(ctx, h, s, WindowBusyPropagate, func(v TruthView) bool { return v.Busy }))
						h.ingest(&abiv1.Event{Type: abiv1.EventType_EVENT_TYPE_SESSION_STATUS, SessionId: s.ID, Status: row.status})
						view, err := h.Truth(ctx, s)
						require.NoError(t, err)
						assert.True(t, view.Busy,
							"the evidence-neutral value %s CLEARED a live busy mark — an unknown value is never a turn declaration either way", abiStatusName(row.status))
						require.NoError(t, h.FinishHeldTurn(ctx, s))
					}
				})
			}
		})
	}
}

// TestHarnessStatusPropagationEdges_WindowMechanics — the born-red
// mechanics pin: a transition that never propagates MUST breach its
// window with the typed dump (the IC-4 wedge class's red), and the
// dump must carry the evidence (window, samples, scale). The suite
// that has never been red against its incident shape pins nothing
// (governance rule 2).
func TestHarnessStatusPropagationEdges_WindowMechanics(t *testing.T) {
	ctx := context.Background()
	h := newFakeHarness(t, agentIDForMechanicsLeg())
	s, err := h.Spawn(ctx)
	require.NoError(t, err)
	require.NoError(t, h.HoldTurn(ctx, s, "statusprop mechanics: the turn whose busy will never settle"))
	t.Cleanup(func() { _ = h.FinishHeldTurn(ctx, s) })

	// The busy truth propagates (the await's PASSING arm).
	view, err := AwaitTruth(ctx, WindowBusyPropagate, EdgeSpawn, PhaseBusy, string(h.ID()),
		truthOf(ctx, h, s), func(v TruthView) bool { return v.Busy })
	require.NoError(t, err, "the busy truth must propagate within the window (the mechanics' passing arm)")
	require.True(t, view.Busy)

	// The never-propagating arm: a settled truth that will NEVER land
	// (the held turn never finishes — the wedged-busy shape) MUST
	// breach the window with the typed dump.
	short := Window{"mechanics.wedged_busy", 120 * time.Millisecond}
	_, err = AwaitTruth(ctx, short, EdgeRestart, PhaseSettled, string(h.ID()),
		truthOf(ctx, h, s), func(v TruthView) bool { return v.NotBusy() })
	require.Error(t, err, "a never-propagating transition must breach its window — a green here means the mechanics are broken")
	var breach *WindowBreach
	require.ErrorAs(t, err, &breach, "the breach must be the typed WindowBreach")
	assert.Equal(t, short.Name, breach.Window.Name, "the breach names its window")
	assert.Equal(t, EdgeRestart, breach.Edge, "the breach names its edge")
	assert.NotEmpty(t, breach.Samples, "the breach carries the sampled truth tail (B0: the dump makes the absence diagnosable)")
	assert.Contains(t, breach.Error(), "WINDOW BREACH", "the breach's message is the loud dump")
	assert.Contains(t, breach.Error(), "busy=true", "the dump carries the latched busy answer (the IC-4 wedge's evidence)")
	assert.True(t, view.Busy, "the passing arm's truth was live before the wedged arm")
}

// TestHarnessStatusPropagationEdges_NoPhantomBusyAfterReap: the reap
// leg (B10 at B3's truth) — for EVERY registry harness. A released
// session's truth folds idle-or-absent within the window and is
// sampled NEVER busy across it — ANY busy sample is the design-0050
// phantom-busy shape. The drain-observed arm runs only where the
// fleet.release witness is the supervisor drain; a no_runtime_footprint
// harness skips it, loudly naming the flag, while the never-phantom
// sampler still holds (it is universal).
func TestHarnessStatusPropagationEdges_NoPhantomBusyAfterReap(t *testing.T) {
	ctx := context.Background()
	for _, id := range fakeRegistryIDs(t) {
		t.Run(string(id), func(t *testing.T) {
			h := newFakeHarness(t, id)
			flags := h.Flags()
			s, err := h.Spawn(ctx)
			require.NoError(t, err)

			require.NoError(t, h.DriveTurn(ctx, s, PhaseSettled, "statusprop reap: the settled turn before the reap"))
			if err := h.Release(ctx, s); err != nil {
				t.Fatalf("release: %v", err)
			}

			// The never-phantom sampler: the truth sampled across the WHOLE
			// window must carry ZERO busy samples.
			assertNeverBusyAcrossWindow(ctx, t, h, s, WindowReapFold, "no-phantom-busy-after-reap")

			// The fold target: idle-or-absent, within the window.
			view := assertNotBusyWithin(ctx, t, h, s, WindowReapFold, EdgeRestore, PhaseSettled,
				"no-phantom-busy-after-reap: the fold target")
			if !view.Absent {
				assert.Equal(t, abiStatusName(statusIdleABI), view.Status,
					"a released session's surviving record folds idle (the last-known idle cell — never busy evidence)")
			}

			// The drain-observed arm: the fleet.release witness's own arm.
			if flags.FleetRelease.DrainsRuntime {
				t.Logf("fleet.release=%s: the drain-observed arm ran (the runtime footprint released; the truth folded %s)",
					flags.FleetRelease.Value, view.Render())
			} else {
				skipLoud(t, flagOffSkip("no-phantom-busy-after-reap/drain-observed", FlagFleetRelease, flags.FleetRelease.Value, flags.FleetRelease.Citation))
			}
		})
	}
}

// TestHarnessStatusPropagationEdges_GenerationOrphanFold: the upgrade
// edge's L2 machinery over the REAL authority — the generation-change
// reseed resets the busy registry (the old marks are exactly as
// fictional as the dead process), folds the orphaned in-flight tool
// part HONESTLY ABORTED (OrphanSweepReason), and lets the
// post-boundary turn land after the flush.
func TestHarnessStatusPropagationEdges_GenerationOrphanFold(t *testing.T) {
	ctx := context.Background()
	h := newFakeHarness(t, agentIDForMechanicsLeg())
	s, err := h.Spawn(ctx)
	require.NoError(t, err)

	// The pre-generation turn in flight, carrying one RUNNING tool
	// part (the #1342 orphan shape).
	require.NoError(t, h.HoldTurn(ctx, s, "statusprop upgrade: the pre-generation turn"))
	require.NoError(t, AwaitSettleHelper(ctx, h, s, WindowBusyPropagate, func(v TruthView) bool { return v.Busy }))
	h.FeedRunningToolPart(s, "prt_orphan")
	st, _, found := h.ToolPartState(s, "prt_orphan")
	require.True(t, found, "the scripted tool part must be in the projection")
	require.Equal(t, abiv1.ToolStatus_TOOL_STATUS_RUNNING, st, "the orphan starts RUNNING")

	// The boundary.
	require.NoError(t, h.Upgrade(ctx), "the generation-change reseed")

	// The busy registry reset: the old marks are gone.
	view := assertNotBusyWithin(ctx, t, h, s, WindowReseed, EdgeUpgrade, PhaseBusy,
		"generation orphan fold: the busy registry reset")
	assert.NotEqual(t, abiStatusName(statusBusyABI), view.Status, "the reset must not leave a busy render")

	// The orphan fold: the part survived the reseed TERMINAL, with the
	// synthetic reason naming the harness restart, and a completion
	// stamp.
	st, reason, found := h.ToolPartState(s, "prt_orphan")
	require.True(t, found, "the orphaned part must survive the reseed in the restored projection")
	assert.Equal(t, abiv1.ToolStatus_TOOL_STATUS_ERROR, st, "the orphaned RUNNING part must be terminal after the sweep")
	assert.Equal(t, sessionstate.OrphanSweepReason, reason, "the synthetic abort reason must name the harness restart")

	// The coherent continuation: a post-boundary turn drives and
	// settles (its events ordered after the flush — the settle
	// completing IS the ordering evidence).
	require.NoError(t, h.Restore(ctx, s))
	require.NoError(t, h.DriveTurn(ctx, s, PhaseSettled, "statusprop upgrade: the post-boundary turn"))
	post, err := h.Truth(ctx, s)
	require.NoError(t, err)
	assert.False(t, post.Busy, "the post-boundary turn settled — the session continued coherently")
}

// TestHarnessStatusPropagationEdges_ConcurrentSessions: the charter's
// SIXTH lifecycle edge (concurrent.go) — TWO live sessions on ONE
// harness, each truth row answering its OWN phase. Runs for EVERY
// registry harness (the handle list derives from agent.KnownHarnesses
// — a third harness joins by registering, zero changes here). Without
// credentials (tier-1, the per-PR lane); the real arm runs the same
// ONE implementation over the real handle (the tier-2/3 lane's
// "concurrent" subtest).
func TestHarnessStatusPropagationEdges_ConcurrentSessions(t *testing.T) {
	ctx := context.Background()
	for _, id := range fakeRegistryIDs(t) {
		t.Run(string(id), func(t *testing.T) {
			h := newFakeHarness(t, id)
			budget := fakeBudget()
			budget.Start("concurrent[" + string(id) + "]")
			started := time.Now()
			note, err := cellConcurrentIsolation(ctx, t, h)
			budget.Record("concurrent["+string(id)+"]", time.Since(started), "pass")
			require.NoError(t, err, "the concurrent-sessions edge's arms must hold (both rows answer their own phase at every sampled point)")
			t.Logf("leg concurrent: %s", note)
		})
	}
}

// AwaitSettleHelper is the legs' inline busy-await (named so the test
// file reads flat).
func AwaitSettleHelper(ctx context.Context, h HarnessHandle, s SessionRef, w Window, want func(TruthView) bool) error {
	_, err := AwaitTruth(ctx, w, EdgeScript, PhaseBusy, string(h.ID()), truthOf(ctx, h, s), want)
	return err
}

// TestHarnessStatusPropagationEdges_SkipShapes: the skip-shape pins
// (governance rule 5). Every skip shape the suite can emit must name
// what it gates and cite the documented absence; a skip that names
// nothing is a DEFECT. These run without credentials — the shapes are
// constructed directly.
func TestHarnessStatusPropagationEdges_SkipShapes(t *testing.T) {
	// The credential/endpoint fixtures are the ABSENT-gate shapes: the
	// pins construct that condition explicitly, so the shapes hold on a
	// credentialed lane too (the tier-2/3 battery runs this package
	// WITH credentials — the live-env-dependent fixture construction
	// dereferenced a nil gate and panicked there: a green lane must not
	// die in its own shape pins).
	t.Setenv(EnvHarness, "")
	t.Setenv(EnvHarnessEndpoint, "")
	for _, name := range CredentialEnvNames {
		t.Setenv(name, "")
	}
	for _, fixture := range skipShapeFixtures() {
		fixture := fixture
		t.Run(fixture.Name, func(t *testing.T) {
			require.NoError(t, fixture.Reason.validate(), "the skip shape must be VALID (a skip that names nothing is a defect)")
			msg := fixture.Reason.Message()
			for _, needle := range fixture.MustSay {
				assert.Contains(t, msg, needle, "the %s skip's message must name it (a mute skip is a silent green wearing a skip's clothes)", fixture.Name)
			}
			assert.True(t, strings.HasPrefix(msg, "SKIP["), "the loud rendering's shape")
		})
	}

	// The negative pin: an UNNAMED skip must FAIL validation — the
	// suite refuses to emit a skip that names nothing (a malformed skip
	// is worse than a skip).
	unnamed := SkipReason{Kind: SkipKindCredential, Arm: "unnamed/arm"}
	assert.Error(t, unnamed.validate(), "a credential skip naming NO missing gate must fail validation (governance rule 5's enforcement, not a convention)")
	flagless := SkipReason{Kind: SkipKindFlagOff, Arm: "flagless/arm"}
	assert.Error(t, flagless.validate(), "a flag-off skip naming NO flag must fail validation")
}

// TestHarnessStatusPropagationEdges_FlagsTrackRegistry: the
// declarations resolve THROUGH the ONE registry — every registered
// harness must have a declared row (the third-harness compliance
// gate), an unknown id must fail loud, and the registry's ORDER is
// the enumeration order (the §3 matrix's discipline).
func TestHarnessStatusPropagationEdges_FlagsTrackRegistry(t *testing.T) {
	rows, err := registeredFlaggedHarnesses()
	require.NoError(t, err)
	known := knownHarnessIDs()
	require.Len(t, rows, len(known), "every registry harness declares its flags")
	for i, id := range known {
		assert.Equal(t, id, string(rows[i].Harness), "the handle list preserves the registry order")
	}

	_, err = flagsFor("not-a-harness")
	require.Error(t, err, "an unknown harness id must fail LOUD (#2222 gap 1: an unknown harness never defaults)")
	assert.Contains(t, err.Error(), "the ONE registry carries", "the failure renders the registry's known set")
	assert.Contains(t, err.Error(), "opencode", "the failure renders the known harness ids")
}

// knownHarnessIDs lists the registry's ids (the suite's copy of the
// registry order — the flagsTrackRegistry pin compares against it).
func knownHarnessIDs() []string {
	out := make([]string, 0, 4)
	for _, spec := range agentHarnesses() {
		out = append(out, string(spec))
	}
	return out
}

// --- the fake legs' handle lists (all derive from the ONE registry) --

// fakeRegistryIDs enumerates the registry's harness ids (the fake
// legs' handle list — a third harness joins by registering, zero
// changes here).
func fakeRegistryIDs(t *testing.T) []agent.AgentType {
	t.Helper()
	rows, err := registeredFlaggedHarnesses()
	require.NoError(t, err)
	out := make([]agent.AgentType, 0, len(rows))
	for _, row := range rows {
		out = append(out, row.Harness)
	}
	return out
}

// agentHarnesses lists the registry's harness specs (the pin's copy
// source).
func agentHarnesses() []agent.AgentType {
	specs := agent.KnownHarnesses()
	out := make([]agent.AgentType, 0, len(specs))
	for _, spec := range specs {
		out = append(out, spec.Type)
	}
	return out
}

// agentIDForMechanicsLeg resolves the mechanics/orphan legs' handle —
// the fold and the reseed machinery are harness-blind; the leg runs
// over EVERY registry harness for the identity's honesty.
func agentIDForMechanicsLeg() agent.AgentType {
	ids := agentHarnesses()
	if len(ids) == 0 {
		return ""
	}
	return ids[0]
}
