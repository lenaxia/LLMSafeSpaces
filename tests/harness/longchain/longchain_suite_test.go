// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package longchain

// longchain_suite_test.go — the suite's named legs:
//
//   - TestHarnessLongchainEndurance_Tier1Mocked: the ≥200-turn +
//     ≥100-tool-call DEPTH witness (the #2387 posted decision: "200+
//     turns rides tier-1's mocked endurance lane instead") — the FULL
//     chain over the interface-level mock, BOTH handles, ONE
//     implementation, with the per-handle process.model witness arms
//     (child_per_session: the recycle/release re-attach bounded edge;
//     multi_session_server: single-process survival, memory bounded,
//     zero starvation false-fires).
//   - TestHarnessLongchainEndurance_Tier1Smoke: the contract §6 tier-1
//     cell's 20-turn smoke variant (deterministic script, both handles).
//   - TestHarnessLongchainEndurance_RealLLM: the tier-2/3 legs — the
//     SAME implementation against the handle's REAL adapter, gated by
//     the §5-rule-5 loud skip (the LLM_* credential pattern + the
//     harness endpoint), driven as ONE posted-cap segment per
//     invocation with the carried ledger.
//   - TestDeclaredFlags_RegistryBinding: the §1.3 binding pins (the
//     flag vocabulary the endurance arms read; every registered handle
//     carries a binding — the registry-exhaustiveness arm).

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/agentd"
	"github.com/lenaxia/llmsafespaces/tests/harness/localspawn"
)

// tier1Budget sizes the mocked endurance lane's budget: the ≥200 depth
// witness drives the WHOLE chain in ONE run, so the run cap is the
// chain's N (the posted 50-turn cap governs the real-LLM nightly
// segment — the #2387 reconciliation, doc.go). The parameterized
// windows are fake-scale.
func tier1Budget(turns int) Budget {
	return Budget{
		MaxTurns:     turns,
		MaxTokens:    200_000,
		MaxWall:      5 * time.Minute,
		NoProgress:   2 * time.Second,
		StatusWindow: 500 * time.Millisecond,
	}
}

// TestHarnessLongchainEndurance_Tier1Mocked is the ≥200-turn endurance
// witness (contract §2 B4's interface-level assertion, the §6 tier-1
// cell's mocked endurance lane per the #2387 posted decision): the full
// chain reaches the final turn, the ledger is complete, status truth
// holds at every sampled point across the whole chain, the transcript
// reconciles, and the process.model witness arm holds per handle.
func TestHarnessLongchainEndurance_Tier1Mocked(t *testing.T) {
	forBothHandles(t, func(t *testing.T, handle agent.AgentType) {
		flags, err := DeclaredFlags(handle)
		require.NoError(t, err)
		fake := NewFakeHarness(flags.ProcessModel)
		cfg := ChainConfig{
			ChainID:      fmt.Sprintf("b4-tier1-%s", handle),
			Harness:      handle,
			Turns:        200,
			MinToolCalls: 100,
			SegmentTurns: 200,
			Budget:       tier1Budget(200),
			ArtifactsDir: t.TempDir(),
		}
		d, err := NewChainDriver(cfg, fake)
		require.NoError(t, err)
		res, err := d.RunToCompletion(context.Background())
		require.NoError(t, err, "reason: %s", res.Reason)

		// The chain reaches the final turn; the end-condition holds.
		assert.Equal(t, VerdictComplete, res.Verdict, "reason: %s", res.Reason)
		assert.True(t, res.ReachedFinalTurn)
		assert.True(t, res.EndConditionMet)
		assert.Equal(t, 200, res.Ledger.Count())
		assert.Equal(t, 200, res.Ledger.SettledCount())
		assert.GreaterOrEqual(t, res.Ledger.ToolCallTotal(), 100)

		// The ledger is COMPLETE: every turn accounted, contiguous.
		require.NoError(t, res.Ledger.Complete(res.RunID))
		for i, r := range res.Ledger.Records() {
			assert.Equal(t, i+1, r.Index)
		}

		// A green chain writes no dump (the no-halt evidence is the
		// verdict, not an artifact).
		assert.Empty(t, res.DumpPath)
		entries, err := os.ReadDir(cfg.ArtifactsDir)
		require.NoError(t, err)
		assert.NotEmpty(t, entries, "the carried ledger is still written (the chain resumable)")
		for _, e := range entries {
			assert.NotContains(t, e.Name(), "dump", "a green chain writes no dump (found %s)", e.Name())
		}

		// The process.model witness arm per handle (the §1.3 binding
		// the suite READS — the assertion wording stays
		// harness-agnostic; only the witness expectation follows the
		// declared flag).
		switch flags.ProcessModel {
		case ProcessModelChildPerSession:
			// The recycle/release re-attach bounded edge: the driver
			// released ONCE mid-chain (turn 100), the child
			// re-attached on demand, the chain completed, the
			// ledger survived the edge.
			assert.Equal(t, 1, fake.Releases(), "the child_per_session bounded edge: ONE mid-chain release")
			assert.Equal(t, 1, fake.Respawns(), "the released child re-attached on demand")
		case ProcessModelMultiSessionServer:
			// Single-process endurance: no release edge; memory
			// bounded; no event-loop starvation false-fires.
			assert.Zero(t, fake.Releases(), "the single-server shape takes no release edge")
			assert.Zero(t, fake.Respawns(), "one process survived the whole chain")
			assert.Zero(t, fake.StarvationFalseFires())
			assert.LessOrEqual(t, fake.EventRingLen(), fakeEventRingCap, "memory bounded: the event ring never grows with the chain")
		default:
			t.Fatalf("unknown process.model binding %q — a difference not in the registry is a defect", flags.ProcessModel)
		}
	})
}

// TestHarnessLongchainEndurance_Tier1Smoke is the contract §6 tier-1
// cell's 20-turn mocked smoke variant: the same ONE implementation, a
// deterministic script, the handle driving both harnesses — the cheap
// per-PR canary of the same assertions.
func TestHarnessLongchainEndurance_Tier1Smoke(t *testing.T) {
	forBothHandles(t, func(t *testing.T, handle agent.AgentType) {
		flags, err := DeclaredFlags(handle)
		require.NoError(t, err)
		fake := NewFakeHarness(flags.ProcessModel)
		cfg := ChainConfig{
			ChainID:      fmt.Sprintf("b4-smoke-%s", handle),
			Harness:      handle,
			Turns:        20,
			MinToolCalls: 10,
			SegmentTurns: 20,
			Budget:       tier1Budget(20),
			ArtifactsDir: t.TempDir(),
		}
		d, err := NewChainDriver(cfg, fake)
		require.NoError(t, err)
		res, err := d.RunToCompletion(context.Background())
		require.NoError(t, err, "reason: %s", res.Reason)
		assert.Equal(t, VerdictComplete, res.Verdict)
		assert.Equal(t, 20, res.Ledger.Count())
		assert.GreaterOrEqual(t, res.Ledger.ToolCallTotal(), 10)
		require.NoError(t, res.Ledger.Complete(res.RunID))
	})
}

// realTurnPrompt is the REAL-LLM leg's bounded scripted turn: one
// self-contained line, no tools, no exploration. The endurance the
// segment measures is the chain discipline at depth — the platform's
// settle-or-typed per turn, status truth, count reconciliation, the
// carried ledger — never the model's improvisation on a task-less
// prompt (the 2026-12-18 live leg's turn 1: the open-ended default
// invited the model onto the platform's own MCP surface for minutes;
// the no-progress halt fired loud and CORRECT, and the segment never
// drove). The tool-density depth witness rides tier-1's mocked lane
// per the #2387 posted decision.
func realTurnPrompt(index, total int, chainID string) string {
	return fmt.Sprintf(
		"B4 endurance turn %d/%d (chain %s): reply with exactly one line — \"step %d acknowledged\" — and nothing else. Do not use tools. Do not explore. Do not read or write files.",
		index, total, chainID, index)
}

// TestHarnessLongchainEndurance_RealLLM is the tier-2/3 leg: the SAME
// ONE implementation against the handle's REAL adapter through the pod
// bridge, gated by the §5-rule-5 loud skip (the LLM_* credential
// pattern — local/test.sh — plus the harness endpoint env). One
// invocation drives ONE posted-cap segment (the nightly shape); the
// partial-carried verdict IS the expected green for an unfinished chain
// — the end-condition evaluates only over the whole carried ledger.
//
// The lane mode (the LOCAL-SPAWN contract, tests/harness/localspawn):
// LONGCHAIN_HARNESS_SPAWN ∈ {local, pod}; unset resolves LOCAL when
// LONGCHAIN_POD_IP is absent and POD when it is set. The LOCAL mode
// spawns the opencode harness and points the env contract at it
// (LONGCHAIN_POD_IP=127.0.0.1, LONGCHAIN_AGENTD_PASSWORD=<spawn>,
// LONGCHAIN_AGENTD_PORT=<spawn's claimed port>) — the gates and the
// driver read the SAME envs on both topologies. The pi handle has no
// local-mode arm (its seam surface is the supervise-pi bridge — the
// platform process): the subtest skips LOUDLY naming the mode.
func TestHarnessLongchainEndurance_RealLLM(t *testing.T) {
	mode, merr := localspawn.ResolveMode("LONGCHAIN", "LONGCHAIN_POD_IP")
	if merr != nil {
		t.Fatal(merr)
	}
	var spawn *localspawn.Server
	if mode == localspawn.ModeLocal {
		// The credential gate BEFORE the spawn (typed, loud): the local
		// mode writes the spawned harness's provider config from the
		// credential pattern — absent credentials skip the real legs,
		// never spawn a model-blind harness.
		if missing := localspawn.MissingCredentials(); len(missing) > 0 {
			t.Skipf("SKIP (typed, loud — the LOCAL-SPAWN mode is the resolved lane): missing %s — the local mode spawns the harness and writes its provider config from the local/test.sh pattern; a SKIP is never a pass (§5 rule 5)", strings.Join(missing, ", "))
		}
		spawn = localspawn.OpenCode(t)
		t.Setenv(EnvPodIP, "127.0.0.1")
		t.Setenv(EnvAgentdPass, spawn.Password)
		t.Setenv(EnvAgentdPort, strconv.Itoa(spawn.Port))
	}
	forBothHandles(t, func(t *testing.T, handle agent.AgentType) {
		if spawn != nil && handle != agent.AgentTypeOpenCode {
			t.Skipf("SKIP (typed, loud — the LOCAL-SPAWN mode is active): the local mode boots the opencode harness; the %s adapter's seam surface is the supervise-pi bridge (the platform process, not the bare pi child) — pod mode on a %s pod serves it", handle, handle)
		}
		// The #2175 wrong-arm guard (the compaction suite's gate — the
		// pod seam serves ONE harness per pod): the pi adapter against
		// an opencode pod 405s at spawn — a typed RED noise shape, not
		// an honest leg. The gate skips naming the knob, the pod's
		// resolved harness, and the refused leg's handle (absent =
		// opencode, the mixed-fleet encoding).
		if handle != agent.AgentTypeOpenCode {
			podHarness := strings.TrimSpace(os.Getenv(agentd.EnvAgentdHarness))
			if podHarness == "" {
				podHarness = string(agent.AgentTypeOpenCode)
			}
			if podHarness != string(handle) {
				t.Skipf("SKIP (typed, loud): harness mismatch — this pod's harness is %q (%s=%q, absent = opencode) but this leg drives %q — the pod seam serves ONE harness per pod (the #2175 wrong-arm class); run the %s leg on a %s pod (a SKIP is never a pass)",
					podHarness, agentd.EnvAgentdHarness, os.Getenv(agentd.EnvAgentdHarness), handle, handle, handle)
			}
		}
		if reason := realLLMSkipReason(); reason != "" {
			t.Skipf("%s", reason)
		}
		harness, err := newRealHarness(handle)
		require.NoError(t, err)
		flags, err := DeclaredFlags(handle)
		require.NoError(t, err)

		cfg := ChainConfig{
			Harness:     handle,
			UserID:      os.Getenv(EnvUserID),
			WorkspaceID: os.Getenv(EnvWorkspaceID),
			Turns:       200,
			// The no-tool prompt can never meet a density bound: the
			// explicit sentinel turns the density end-condition OFF —
			// withDefaults force-fills every other ≤0 value back to
			// DefaultMinToolCalls, so the suite has no other way to
			// express "no bound". The carried ledger's completion over
			// this lane's persistent artifacts dir must not type a
			// guaranteed LossToolDensity red the day the designed
			// cross-night resumption reaches N (the 2026-12-18 r1
			// review's test-integrity finding; the #2387 decision:
			// the tool-density depth witness rides tier-1's mocked
			// lane, which keeps its own MinToolCalls: 100 bound).
			MinToolCalls: NoToolDensityBound,
			SegmentTurns: 50, // ONE posted-cap segment per nightly run
			TurnPrompt:   realTurnPrompt,
			Budget:       Budget{NoProgress: scaleDuration(DefaultNoProgress), StatusWindow: scaleDuration(DefaultStatusWindow)},
			ArtifactsDir: DefaultArtifactDir(),
		}
		if spawn != nil {
			// The chain id carries the topology: a pod chain and a local
			// chain are different chains (different sessions, different
			// stores) — the carried ledger's identity must never resume
			// across topologies (the 2026-12-18 local run resumed the
			// pod ledger's turn 51 against the spawned harness and
			// SessionNotFoundError'd typed — honest, but the identity
			// should make the cross-topology resume structurally
			// impossible, not operationally avoidable).
			cfg.ChainID = fmt.Sprintf("b4-real-%s-local", handle)
		} else {
			cfg.ChainID = fmt.Sprintf("b4-real-%s", handle)
		}
		// The posted caps fill the zero fields (50 turns / 200K tokens
		// / 30 min — the #2387 posted decision).
		d, err := NewChainDriver(cfg, harness)
		require.NoError(t, err)
		res, err := d.RunSegment(context.Background())
		require.NoError(t, err)

		// The leg's assertions are the SAME harness-agnostic ones: the
		// driven segment's ledger is complete for the turns it drove,
		// status truth held at every sampled point, and the verdict is
		// typed (partial-carried while the chain is under N — never a
		// pass of B4; complete when the carried ledger reached N).
		switch res.Verdict {
		case VerdictPartialCarried:
			assert.Contains(t, res.Reason, "NOT a pass of B4")
		case VerdictComplete:
			assert.True(t, res.EndConditionMet)
		default:
			t.Fatalf("the real-LLM segment ended %q: %s (dump: %s)", res.Verdict, res.Reason, res.DumpPath)
		}
		require.NoError(t, res.Ledger.Complete(res.RunID),
			"every driven turn accounted (settled-or-typed) — totality at chain depth")
		assert.NotEmpty(t, flags.ProcessModel)
	})
}

// TestDeclaredFlags_RegistryBinding pins the §1.3 bindings the
// endurance arms read (contract §1.3's registry rows, verbatim): the
// flag vocabulary is the ONE registry's, every registered handle
// carries a binding, and the values match the contract's table.
func TestDeclaredFlags_RegistryBinding(t *testing.T) {
	piFlags, err := DeclaredFlags(agent.AgentTypePi)
	require.NoError(t, err)
	assert.Equal(t, ProcessModelChildPerSession, piFlags.ProcessModel,
		"§1.3 process.model: pi = child_per_session (recycle/release re-attach is the bounded edge)")
	assert.Equal(t, "agent_settled", piFlags.SettleWitness)

	ocFlags, err := DeclaredFlags(agent.AgentTypeOpenCode)
	require.NoError(t, err)
	assert.Equal(t, ProcessModelMultiSessionServer, ocFlags.ProcessModel,
		"§1.3 process.model: opencode = multi_session_server (memory bounded, no event-loop starvation false-fires)")
	assert.Equal(t, "sync_response", ocFlags.SettleWitness)

	// The registry-exhaustiveness arm: EVERY registered handle carries
	// a §1.3 binding — a registry entry without one is the
	// difference-not-in-the-registry defect (governance rule 7).
	for _, spec := range agent.KnownHarnesses() {
		flags, err := DeclaredFlags(spec.Type)
		require.NoError(t, err, "handle %q must declare its §1.3 bindings", spec.Type)
		assert.NotEmpty(t, flags.ProcessModel)
		assert.NotEmpty(t, flags.SettleWitness)
	}
}

// TestSegmentationGeometry pins the segmentation arithmetic the
// reconciliation rides: a 200-turn chain under 50-turn segments is
// exactly four segment-runs; an uneven tail rounds UP (never a lost
// residual).
func TestSegmentationGeometry(t *testing.T) {
	flags, err := DeclaredFlags(agent.AgentTypeOpenCode)
	require.NoError(t, err)
	fake := NewFakeHarness(flags.ProcessModel)
	cfg := ChainConfig{Harness: agent.AgentTypeOpenCode, Turns: 200, SegmentTurns: 50, ArtifactsDir: t.TempDir()}
	d, err := NewChainDriver(cfg, fake)
	require.NoError(t, err)
	assert.Equal(t, 4, d.SegmentsTotal())

	cfg.Turns, cfg.SegmentTurns = 205, 50
	d, err = NewChainDriver(cfg, NewFakeHarness(flags.ProcessModel))
	require.NoError(t, err)
	assert.Equal(t, 5, d.SegmentsTotal(), "an uneven tail rounds up — never a lost residual")
}
