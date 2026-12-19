// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package ssereconnect

// suite_ssereconnect.go — HarnessSSEReconnectBusyTruth, the B6 suite:
// forced disconnect (mid-turn / mid-tool-call / idle) × the harness
// handle × 5 reconnect cycles, current-state restore (busy truth
// included), fold accounting, the eventbroker replay-ordering contract
// under the forced cycles, the 2026-12-18 reconnect-storm leg, the
// torn-frame classification arms, the resync-covers-the-gap leg, and
// the tier-2/3 real-LLM legs (realllm_leg.go — loud skip without
// credentials).
//
// Bounds (governance rule 6: bounds are part of the contract — owned
// HERE, parameterized constants, loud-exceed):
//
//	reconnectBudget   per-reconnect convergence bound (contract §2 B6
//	                  "within one reconnect budget")
//	reconnectCycles   the contract's 5× forced cycles per cell
//	stormCycles       the 2026-12-18 incident shape's rapid re-attach count
//	stormSessionCount the re-attached session set
//	wall budgets      loud-exceed: an exceed FAILS with the dump, never truncates

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// ---- the bounds (the suite owns them; changing them is a contract amendment) ----

const (
	reconnectBudget   = 5 * time.Second
	reconnectCycles   = 5
	stormCycles       = 20
	stormSessionCount = 3

	stormWallBudget  = 60 * time.Second
	matrixWallBudget = 90 * time.Second
	resyncWallBudget = 30 * time.Second

	// postSettleQuiesce is the no-latch sampling window: after a settle,
	// the surfaces are re-sampled once more — busy truth that RETURNS is
	// the latch/phantom shape.
	postSettleQuiesce = 150 * time.Millisecond
)

// timing is the forced-disconnect point (the contract B6 matrix's
// timings): WHERE the tear lands in the turn's life.
type timing string

const (
	timingMidTurn     timing = "mid-turn"      // text deltas streaming mid-turn
	timingMidToolCall timing = "mid-tool-call" // a tool call RUNNING mid-turn
	timingIdle        timing = "idle"          // between turns (the caught-up resume arm)
)

// HarnessSSEReconnectBusyTruth is B6's completing suite (contract §2
// B6, §6's tier-2/3 column). The tier wiring (tsk-ivory-musket-generates)
// calls it from the nightly/gate lanes; TestHarnessSSEReconnectBusyTruth
// runs it for go test. The fake legs run WITHOUT credentials (tier 1 —
// CI's -short pass exercises them); the real-LLM legs skip loudly
// naming every missing credential (tier 2/3).
func HarnessSSEReconnectBusyTruth(t *testing.T) {
	t.Helper()

	t.Run("matrix", func(t *testing.T) {
		// forced disconnect (mid-turn / mid-tool-call / idle) × the
		// handle × 5 reconnect cycles — ONE implementation, every
		// registered harness driven by the handle.
		for _, h := range RegistryHandles() {
			for _, tm := range []timing{timingMidTurn, timingMidToolCall, timingIdle} {
				t.Run(fmt.Sprintf("%s/%s", h.ID, tm), func(t *testing.T) {
					runReconnectMatrixCell(t, h, tm)
				})
			}
		}
	})

	t.Run("replay-ordering-under-forced-cycles", func(t *testing.T) {
		// The eventbroker replay-ordering CONTRACT under the forced
		// cycles: publish order == apply order across every reconnect,
		// no re-delivery of consumed events, no interleave — the
		// TestSSEReplayOrdering/TestUserBroker tier-1 pins' contract
		// re-asserted at the interface with busy truth in the loop
		// (extended, not duplicated: the broker-internal ring mechanics
		// stay pinned in their owning package).
		for _, h := range RegistryHandles() {
			t.Run(string(h.ID), func(t *testing.T) {
				runReplayOrderingLeg(t, h)
			})
		}
	})

	t.Run("reconnect-storm", func(t *testing.T) {
		// The 2026-12-18 incident shape: N rapid reconnect cycles
		// re-attaching the session set — no wedged stream, no phantom
		// busy (asserted against the aggregator's settle contract).
		for _, h := range RegistryHandles() {
			t.Run(string(h.ID), func(t *testing.T) {
				runStormLeg(t, h)
			})
		}
	})

	t.Run("resync-covers-the-gap", func(t *testing.T) {
		// An unhonored cursor (below the ring's low-water) emits resync —
		// the honest snapshot-first fallback; the dropped events are
		// dropped-with-record, never a silent empty replay.
		for _, h := range RegistryHandles() {
			t.Run(string(h.ID), func(t *testing.T) {
				runResyncLeg(t, h)
			})
		}
	})

	t.Run("torn-frames-classified", func(t *testing.T) {
		// Torn/malformed payloads are classified (nothing-projectable
		// dropped+counted; claimed-projectable decode failure logged+
		// counted), never fatal, never silently swallowed — and they
		// consume no seq (silence never moves the stream).
		for _, h := range RegistryHandles() {
			t.Run(string(h.ID), func(t *testing.T) {
				runTornFrameLeg(t, h)
			})
		}
	})

	t.Run("real-llm", func(t *testing.T) {
		// Tier 2/3: the real harness handle's adapter + the pod's agentd
		// ABI surface across REAL forced disconnects. The legs'
		// CONSTRUCTION lives in a _test.go file (the agent-import
		// boundary's test exclusion — Epic 65 US-65.6: only test files
		// may import the adapter implementations), wired into the suite
		// through the realLLMLegsHook. Without the hook (a non-test
		// consumer) the arm skips loudly — never silently untested.
		t.Run("adapter-registry-note", func(t *testing.T) {
			if realLLMLegsHook == nil {
				t.Skip("SKIP (typed, loud): the real-LLM adapter legs construct the ADAPTER IMPLEMENTATIONS " +
					"(pkg/agent/{pi,opencode}) — allowed only in test files (the agent-import boundary, Epic 65 US-65.6); " +
					"run the suite through its go-test entry (TestHarnessSSEReconnectBusyTruth), which wires the hook")
			}
		})
		if realLLMLegsHook != nil {
			realLLMLegsHook(t)
		}
	})
}

// realLLMLegsHook is the go-test entry's wiring point for the tier-2/3
// legs (realllm_leg_test.go): the hook pattern keeps this non-test file
// free of adapter-implementation imports (the agent-import boundary,
// Epic 65 US-65.6 — platform code imports pkg/agent's interface; only
// test files may import the implementations).
var realLLMLegsHook func(t *testing.T)

// ---- the 5-cycle matrix cell -----------------------------------------------

// runReconnectMatrixCell drives ONE cell: the handle × timing × 5
// forced reconnect cycles, asserting per cycle:
//
//   - the reconnect restores the CURRENT live state (busy truth
//     included) on every surface — the reconnecting fold, the
//     authority projection, a fresh GetSnapshot (the ONE busy answer);
//   - no event loss across the disconnect (the missed range replays
//     from the durable seq cursor, in order — or is explicitly
//     dropped-with-record);
//   - the settle-after-reconnect path works (the turn completes
//     post-reconnect; idle propagates; busy never latches).
func runReconnectMatrixCell(t *testing.T, h Handle, tm timing) {
	t.Helper()
	start := time.Now()
	t.Cleanup(func() {
		if time.Since(start) > matrixWallBudget {
			t.Errorf("the %s/%s matrix cell exceeded its wall budget (%v) — the exceed must fail loudly, never truncate quietly",
				h.ID, tm, matrixWallBudget)
		}
	})

	w := newWorld(t, h, worldOptions{sessions: 1})
	c := w.newClient()

	c.attach() // connection 1: the seed snapshot (the fold did not exist)
	c.waitFoldSeeded("the first connection's stamped snapshot seeded the fold")
	require.NoError(t, w.ledger.verify(), "the seed connection alone must account cleanly")

	for cycle := 1; cycle <= reconnectCycles; cycle++ {
		runOneCycle(w, c, cycle, tm)
	}

	// The episode's fold accounting: no loss, no duplication, no
	// re-ordering, every tear explained.
	require.NoError(t, w.ledger.verify(), "the 5-cycle episode's fold accounting (%s/%s)", h.ID, tm)
	emitted, applied, dropped := w.ledger.counts()
	t.Logf("%s/%s: %d emitted → %d applied, %d dropped-with-record; resyncs=%d resumes=%d",
		h.ID, tm, emitted, applied, dropped, w.ledger.resyncTotal(), w.ledger.resumeTotal())

	// The matrix's mid-turn timings MUST have restored by ring replay
	// (the durable cursor honored): a cell whose every gap was covered
	// by snapshot would mean the replay contract never fired.
	if tm != timingIdle {
		replayed := 0
		for _, d := range w.ledger.dispositions() {
			if d == dispReplayed {
				replayed++
			}
		}
		require.Greater(t, replayed, 0, "the %s timing must restore the missed events by RING REPLAY (the durable seq cursor honored) — a snapshot-only restore is a weaker contract than B6 promises", tm)
	}
}

// runOneCycle drives one forced disconnect/reconnect cycle per timing
// (the disconnect-injection driver's per-cycle body).
func runOneCycle(w *world, c *sseClient, cycle int, tm timing) {
	t := w.t
	h := w.handle
	sid := w.sessions[0]
	where := fmt.Sprintf("cycle-%d %s/%s", cycle, h.ID, tm)

	switch tm {
	case timingMidTurn:
		// ATTACHED: the turn opens and streams; the client witnesses it.
		w.harness.beginTurn(sid)
		w.harness.streamDeltas(sid, 2)
		c.waitFoldSeq(w.currentSeq(), fmt.Sprintf("%s: the attached client witnessed the turn start live", where))

		// FORCED DISCONNECT mid-turn: the transport tears while deltas
		// stream. The turn CONTINUES unseen.
		dropCursor := c.foldSeq()
		c.detach(where)

		w.harness.streamDeltas(sid, 2) // the gap's events — the replay's payload

		// RECONNECT: current live state must be busy (never stale-idle),
		// and the gap replays in order from the durable cursor.
		c.attach()
		assertCurrentBusyTruth(w, c, sid, PhaseTurnStream, where+": the mid-turn reconnect restored CURRENT busy truth")
		assertGapReplayed(t, w, c, dropCursor, where+": the gap replays from the durable seq cursor")

		// The settle-after-reconnect path: the turn completes; idle
		// propagates; busy never latches.
		partID, callID := w.harness.beginTool(sid)
		w.harness.completeTool(sid, partID, callID)
		w.harness.endTurn(sid)
		c.waitFoldSeq(w.currentSeq(), where+": the settle-after-reconnect propagated to the fold")
		assertSettledTruth(w, c, sid, where+": the settle-after-reconnect path")

	case timingMidToolCall:
		// ATTACHED: the turn opens and streams.
		w.harness.beginTurn(sid)
		w.harness.streamDeltas(sid, 2)
		c.waitFoldSeq(w.currentSeq(), fmt.Sprintf("%s: the attached client witnessed the turn start live", where))

		// FORCED DISCONNECT mid-TOOL-CALL: the tool call is RUNNING and
		// stays RUNNING across the tear (the orphaned-tool-call class —
		// here the harness keeps it running; busy-from-data must say so).
		dropCursor := c.foldSeq()
		c.detach(where)

		partID, callID := w.harness.beginTool(sid) // the tool starts UNSEEN

		// RECONNECT: the platform sees the session BUSY with the RUNNING
		// tool part in flight — the live-turn never-idle guard's
		// busy-from-data arm.
		c.attach()
		assertCurrentBusyTruth(w, c, sid, PhaseToolRunning, where+": the mid-tool reconnect restored the RUNNING tool's busy-from-data truth")
		assertGapReplayed(t, w, c, dropCursor, where+": the gap replays from the durable seq cursor")

		// The tool completes; the turn settles; the fold mirrors.
		w.harness.completeTool(sid, partID, callID)
		w.harness.endTurn(sid)
		c.waitFoldSeq(w.currentSeq(), where+": the settle-after-reconnect propagated to the fold")
		assertSettledTruth(w, c, sid, where+": the settle-after-reconnect path")

	case timingIdle:
		// ATTACHED: a full turn runs and settles (the live-settle path).
		w.harness.beginTurn(sid)
		w.harness.streamDeltas(sid, 2)
		partID, callID := w.harness.beginTool(sid)
		w.harness.completeTool(sid, partID, callID)
		w.harness.endTurn(sid)
		c.waitFoldSeq(w.currentSeq(), fmt.Sprintf("%s: the attached client witnessed the whole turn live", where))
		assertSettledTruth(w, c, sid, where+": the live settle")

		// FORCED DISCONNECT AT IDLE: the honest idle gap — nothing
		// emitted while gone.
		dropCursor := c.foldSeq()
		c.detach(where)

		// RECONNECT: the caught-up resume — the cursor is servable, the
		// replay is EMPTY, and a caught-up connection is legitimately
		// SILENT until the next live frame (the steady-state posture).
		// Idle truth restores immediately from the fold's current state.
		c.attach()
		assertCurrentBusyTruth(w, c, sid, PhaseIdle, where+": the idle reconnect restored idle truth")

		// The probe turn: its first live frame decides the opening's
		// shape client-side (a snapshot-first opening would have opened
		// with a SnapshotFrame instead) and proves the stream continues
		// live after the idle reconnect.
		w.harness.beginTurn(sid)
		w.harness.streamDeltas(sid, 1)
		w.harness.endTurn(sid)
		c.waitFoldSeq(w.currentSeq(), where+": the probe turn rode the resumed connection")
		assertSettledTruth(w, c, sid, where+": the live turn after the idle reconnect")

		// The opening shape is now decided: an HONORED resume with an
		// empty replay (never a snapshot re-seed, never a resync).
		frontier, serverSeq, shape, ok := w.ledger.openingOf(c.conn)
		require.True(t, ok, "the healing connection's opening is booked")
		require.Equal(t, openingResume, shape, "a caught-up cursor at idle must be an HONORED resume (never a snapshot re-seed, never a resync) [%s]", where)
		require.Equal(t, serverSeq, frontier, "the idle gap is empty: the presented cursor equals the server frontier (%s)", where)
		require.Equal(t, dropCursor, frontier, "the caught-up resume presented exactly the tear's cursor (%s)", where)
	}
}

// ---- the per-reconnect assertions ------------------------------------------

// assertCurrentBusyTruth waits for the reconnecting fold to converge to
// the phase, then requires ALL surfaces to give the SAME answer NOW:
// the ONE busy answer at one instant (B3's rule at B6's reconnect).
func assertCurrentBusyTruth(w *world, c *sseClient, sid string, want Phase, msg string) {
	t := w.t
	t.Helper()
	require.Eventually(t, func() bool {
		return compareBusyTruth("fold", want, c.truthFromFold(sid)) == nil
	}, reconnectBudget, 2*time.Millisecond, "%s: the reconnecting fold never converged to the harness's actual phase (%s)%s", msg, want, c.streamErrSuffix())
	for surface, truth := range map[string]sessionTruth{
		"fold":           c.truthFromFold(sid),
		"authority":      w.authorityTruth(sid),
		"fresh-snapshot": c.snapshotTruth(sid),
	} {
		if v := compareBusyTruth(surface, want, truth); v != nil {
			t.Errorf("%s: %v", msg, v)
		}
	}
}

// assertSettledTruth asserts the settle contract post-turn: idle
// everywhere (the declared witness landed), no RUNNING tool survived,
// and busy does NOT return inside the quiescence window (no latch, no
// phantom resurrection through the reconnect).
func assertSettledTruth(w *world, c *sseClient, sid string, msg string) {
	t := w.t
	t.Helper()
	require.Eventually(t, func() bool {
		return compareBusyTruth("fold", PhaseIdle, c.truthFromFold(sid)) == nil
	}, reconnectBudget, 2*time.Millisecond, "%s: the fold never converged to idle after the settle witness (%s)%s", msg, w.handle.WitnessDescribe(), c.streamErrSuffix())
	for surface, truth := range map[string]sessionTruth{
		"fold":           c.truthFromFold(sid),
		"authority":      w.authorityTruth(sid),
		"fresh-snapshot": c.snapshotTruth(sid),
	} {
		if v := compareBusyTruth(surface, PhaseIdle, truth); v != nil {
			t.Errorf("%s: %v", msg, v)
		}
	}
	// The no-latch arm: busy truth that RETURNS after the settle is the
	// wedged-truth shape (the phantom heal's class).
	time.Sleep(postSettleQuiesce)
	for surface, truth := range map[string]sessionTruth{
		"fold-quiesced":      c.truthFromFold(sid),
		"authority-quiesced": w.authorityTruth(sid),
	} {
		if v := compareBusyTruth(surface, PhaseIdle, truth); v != nil {
			t.Errorf("%s: busy truth RETURNED after the settle (no-latch arm): %v", msg, v)
		}
	}
}

// assertGapReplayed asserts the disconnect gap restored by RING REPLAY:
// the honored resume's replayed set must cover exactly the missed range
// (dropCursor, serverSeq] — no loss, and no weaker snapshot-only
// restore where the ring could serve. The fold first converges to the
// server frontier (the replay's payload landed), then the ledger's
// replay window is checked for exact coverage.
func assertGapReplayed(t *testing.T, w *world, c *sseClient, dropCursor uint64, msg string) {
	t.Helper()
	frontier, _, _, ok := w.ledger.openingOf(c.conn)
	require.True(t, ok, "%s: the healing connection's opening is booked", msg)
	require.Equal(t, dropCursor, frontier, "%s: the resume presented exactly the tear's cursor", msg)
	// The replay's payload must land FIRST: a caught-up-or-replaying
	// connection decides its shape on the first frame — wait for the
	// fold to reach the server frontier, then read the (now decided)
	// opening shape.
	_, serverSeq, _, _ := w.ledger.openingOf(c.conn)
	c.waitFoldSeq(serverSeq, msg+": the replay restored the fold to the server frontier")
	_, serverSeq, shape, ok := w.ledger.openingOf(c.conn)
	require.True(t, ok, "%s: the healing connection's opening is still booked", msg)
	require.Equal(t, openingResume, shape, "%s: the in-ring cursor must be an HONORED resume (the durable seq cursor serves the gap)\nledger: %s", msg, w.ledger.dump())
	replayed := map[uint64]struct{}{}
	for _, s := range w.ledger.replayedSeqs(c.conn) {
		replayed[s] = struct{}{}
	}
	for s := dropCursor + 1; s <= serverSeq; s++ {
		require.Contains(t, replayed, s, "%s: the missed seq %d must replay from the ring — a gap in the replay is event loss", msg, s)
	}
}

// ---- the replay-ordering leg ------------------------------------------------

// runReplayOrderingLeg drives the eventbroker replay-ordering CONTRACT
// under forced cycles: a busy stream torn repeatedly; every reconnect's
// replay must arrive in publish order, never re-delivering consumed
// events, never interleaving the disconnected-period events with
// consumed ones. The ledger's tag space (the payload's own identity)
// is the independent witness.
func runReplayOrderingLeg(t *testing.T, h Handle) {
	t.Helper()
	w := newWorld(t, h, worldOptions{sessions: 1})
	sid := w.sessions[0]
	c := w.newClient()
	c.attach()
	c.waitFoldSeeded("the replay-ordering leg's seed")

	for cycle := 1; cycle <= reconnectCycles; cycle++ {
		w.harness.beginTurn(sid)
		w.harness.streamDeltas(sid, 3)
		c.waitFoldSeq(w.currentSeq(), fmt.Sprintf("ordering cycle %d: attached slice witnessed", cycle))
		c.detach(fmt.Sprintf("ordering cycle %d", cycle))
		w.harness.streamDeltas(sid, 3) // the disconnected-period events
		c.attach()
		c.waitFoldSeq(w.currentSeq(), fmt.Sprintf("ordering cycle %d: the replay restored the fold", cycle))
		w.harness.endTurn(sid)
		c.waitFoldSeq(w.currentSeq(), fmt.Sprintf("ordering cycle %d: settled", cycle))
	}
	require.NoError(t, w.ledger.verify(),
		"publish order == apply order across ALL forced cycles (the disconnected-period events replay in send order, no consumed event re-delivered, no interleave)")
}

// ---- the reconnect-storm leg (the 2026-12-18 incident shape) ----------------

// runStormLeg drives the storm: N rapid reconnect cycles re-attaching
// the session set, no settle in between — the shape that wedged the
// stream and produced phantom busy in the 2026-12-18 incident. The
// assertions read the AGGREGATOR's settle contract (the design-0055
// busy authority + the ONE vocabulary): a re-attach's snapshot is the
// CURRENT projection (busy mid-turn — never stale-idle), a settled
// session reads idle on EVERY surface and STAYS idle (no phantom busy,
// no busy resurrection through re-attaches), and the stream keeps
// flowing through and after the storm (no wedge).
func runStormLeg(t *testing.T, h Handle) {
	t.Helper()
	start := time.Now()
	t.Cleanup(func() {
		if time.Since(start) > stormWallBudget {
			t.Errorf("the reconnect storm exceeded its wall budget (%v) — the exceed must fail loudly with the state dump, never truncate quietly", stormWallBudget)
		}
	})

	w := newWorld(t, h, worldOptions{sessions: stormSessionCount})

	// The session set is MID-TURN: every session busy, one with a
	// RUNNING tool call (busy-from-data variety in the storm).
	toolParts := map[string][2]string{}
	for i, sid := range w.sessions {
		w.harness.beginTurn(sid)
		w.harness.streamDeltas(sid, 2)
		if i%2 == 0 {
			partID, callID := w.harness.beginTool(sid)
			toolParts[sid] = [2]string{partID, callID}
		}
	}

	// The long-lived witness attached from BEFORE the storm: it must
	// keep folding THROUGH the storm (the stream does not wedge while
	// the re-attach churn runs).
	witness := w.newClient()
	witness.attach()
	witness.waitFoldSeeded("the storm witness's seed")

	baselineSubs := w.auth.Metrics().Subscribers
	require.Equal(t, 1, baselineSubs, "precondition: only the witness is attached before the storm")

	// THE STORM: N rapid cycles, each re-attaching the session set's
	// rotating session — snapshot-first (a fresh re-attach with no
	// cursor), truth-read, abandoned immediately. No settle in between.
	// The storm clients are OBSERVERS: they read CURRENT truth and
	// account nothing — the WITNESS (attached from before the storm,
	// living to the end) is the episode's accounting fold.
	for i := 0; i < stormCycles; i++ {
		sid := w.sessions[i%len(w.sessions)]
		w.harness.streamDeltas(sid, 1) // the turn advances through the storm
		c := w.newClient()
		c.observeOnly = true
		c.attach()
		c.waitFoldSeeded(fmt.Sprintf("storm cycle %d: the fresh re-attach's snapshot landed (no wedge)", i))
		want := w.harness.phase(sid)
		if v := compareBusyTruth("storm-snapshot", want, c.truthFromFold(sid)); v != nil {
			t.Errorf("storm cycle %d: %v", i, v)
		}
		if v := compareBusyTruth("storm-getsnapshot", want, c.snapshotTruth(sid)); v != nil {
			t.Errorf("storm cycle %d: %v", i, v)
		}
		c.detach(fmt.Sprintf("storm cycle %d", i)) // rapid abandon
	}

	// No wedge: the witness caught up through the storm within the
	// budget, and its stream never errored.
	witness.waitFoldSeq(w.currentSeq(), "the storm witness kept folding THROUGH the storm (the stream did not wedge)")
	if err := witness.streamError(); err != nil {
		t.Errorf("the storm witness's stream errored mid-storm (a wedged stream surfaces as a protocol stall): %v", err)
	}

	// THE SETTLE CONTRACT: end every turn with the declared witness;
	// every surface reads idle for the whole set — and STAYS idle
	// (phantom busy is the storm's incident shape).
	for _, sid := range w.sessions {
		if tp, ok := toolParts[sid]; ok {
			w.harness.completeTool(sid, tp[0], tp[1])
		}
		w.harness.endTurn(sid)
	}
	for _, sid := range w.sessions {
		witness.waitFoldSeq(w.currentSeq(), fmt.Sprintf("storm settle: %s's idle reached the witness fold", sid))
		assertSettledTruth(w, witness, sid, fmt.Sprintf("storm settle: %s", sid))
	}

	// Post-storm liveness: one more full turn is witnessed live
	// end-to-end (the stream survived; the subscriber churn leaked
	// nothing — the authority's subscriber count is back to the witness
	// alone).
	sid := w.sessions[0]
	w.harness.beginTurn(sid)
	w.harness.streamDeltas(sid, 1)
	w.harness.endTurn(sid)
	witness.waitFoldSeq(w.currentSeq(), "the post-storm turn rode the live stream")
	assertSettledTruth(w, witness, sid, "the post-storm turn")
	require.Equal(t, 1, w.auth.Metrics().Subscribers,
		"the storm's rapid attach/detach churn leaked no subscriber (the fanout's book is clean)")

	require.NoError(t, w.ledger.verify(), "the storm episode's fold accounting (the witness's fold + the storm clients' truth reads)")
	emitted, applied, dropped := w.ledger.counts()
	t.Logf("storm: %d emitted → %d applied, %d dropped-with-record", emitted, applied, dropped)
}

// ---- the resync-covers-the-gap leg ------------------------------------------

// runResyncLeg drives the unhonored-cursor arm: a tiny replay ring (the
// design-0069 cap's shape) floods while the consumer is gone; the
// presented cursor falls below the low-water; the fallback is the
// honest snapshot-first RESYNC — the dropped events are dropped-with-
// record (superseded by the CURRENT projection, counted, never a
// silent empty replay), and live delivery continues.
func runResyncLeg(t *testing.T, h Handle) {
	t.Helper()
	start := time.Now()
	t.Cleanup(func() {
		if time.Since(start) > resyncWallBudget {
			t.Errorf("the resync leg exceeded its wall budget (%v)", resyncWallBudget)
		}
	})

	const ringFrames = 4
	w := newWorld(t, h, worldOptions{ringFrames: ringFrames, sessions: 1})
	sid := w.sessions[0]
	c := w.newClient()
	c.attach()
	c.waitFoldSeeded("the resync leg's seed")

	w.harness.beginTurn(sid)
	w.harness.streamDeltas(sid, 2)
	c.waitFoldSeq(w.currentSeq(), "the resync leg's attached slice")

	c.detach("resync leg")

	// FLOOD the ring: far more than ringFrames events in the gap — the
	// presented cursor is below the low-water now.
	const flood = 12
	for i := 0; i < flood; i++ {
		w.harness.streamDeltas(sid, 1)
	}
	serverSeq := w.currentSeq()

	fallbacksBefore := w.auth.Metrics().ReplayFallbacks
	c.attach()
	c.waitFoldSeq(serverSeq, "the resync re-stamped the fold to the CURRENT projection within the budget")
	require.Greater(t, w.auth.Metrics().ReplayFallbacks, fallbacksBefore,
		"an unhonored cursor must take the snapshot-first fallback (ReplayFallbacks ticks — the honest degradation is observable)")
	require.GreaterOrEqual(t, w.ledger.resyncTotal(), 1,
		"the client recognized the resync (the silent empty replay is impossible by construction — the resync NOTICE is the contract's teeth)")

	// The restored fold is CURRENT truth (busy mid-turn — the snapshot
	// carried the live projection, not a replay of stale events).
	assertCurrentBusyTruth(w, c, sid, PhaseTurnStream, "the resync restored CURRENT busy truth")

	// The flood is dropped-WITH-RECORD: the ledger accounts exactly the
	// covered range, and the resync's coverage is explicit.
	_, _, dropped := w.ledger.counts()
	require.GreaterOrEqual(t, dropped, 1, "the flooded events must be dropped-with-record (explicit accounting, never silent)")

	// Live delivery continues: the turn completes post-resync.
	partID, callID := w.harness.beginTool(sid)
	w.harness.completeTool(sid, partID, callID)
	w.harness.endTurn(sid)
	c.waitFoldSeq(w.currentSeq(), "the post-resync turn rode the live connection")
	assertSettledTruth(w, c, sid, "the post-resync settle")

	require.NoError(t, w.ledger.verify(),
		"the resync episode's fold accounting: every flooded event dropped-with-record (superseded by the CURRENT projection), everything else applied in order — no silent loss")
}

// ---- the torn-frame leg ------------------------------------------------------

// runTornFrameLeg drives B6's classification arms: nothing-projectable
// payloads are dropped + counted; claimed-projectable decode failures
// are logged + counted (err governs — never ok; the #1291 r5 rule);
// both are never fatal, consume no seq, and the stream stays healthy
// (the next good event applies, the turn settles normally).
func runTornFrameLeg(t *testing.T, h Handle) {
	t.Helper()
	w := newWorld(t, h, worldOptions{sessions: 1})
	sid := w.sessions[0]
	c := w.newClient()
	c.attach()
	c.waitFoldSeeded("the torn-frame leg's seed")

	w.harness.beginTurn(sid)
	w.harness.streamDeltas(sid, 1)
	c.waitFoldSeq(w.currentSeq(), "the torn-frame leg's attached slice")

	before := w.auth.Metrics()
	w.harness.emitNothingProjectable()     // dropped + counted
	w.harness.emitClaimedProjectableTorn() // logged + counted, never fatal
	after := w.auth.Metrics()
	require.Equal(t, before.DroppedEvents+1, after.DroppedEvents,
		"the nothing-projectable payload must be dropped AND counted (never silently swallowed)")
	require.Equal(t, before.ParserFailures+1, after.ParserFailures,
		"the claimed-projectable decode failure must be counted (err governs — wire drift is visible, never fatal)")
	require.Equal(t, before.PanicsContained, after.PanicsContained, "no parser panic escaped to the recover wall in this leg")

	// The stream is healthy after both classifications: the next good
	// event applies, the fold advances, the turn settles.
	w.harness.streamDeltas(sid, 1)
	partID, callID := w.harness.beginTool(sid)
	w.harness.completeTool(sid, partID, callID)
	w.harness.endTurn(sid)
	c.waitFoldSeq(w.currentSeq(), "the torn-frame leg's turn completed after the classifications")
	assertSettledTruth(w, c, sid, "the torn-frame leg's settle (the classifications were never fatal)")

	require.NoError(t, w.ledger.verify(),
		"the torn-frame episode's fold accounting: the classified frames consumed no seq — silence never moves the stream, the ledger shows none")
}

// ---- quiet compile reference (the ABI import is used by the taps) ----
