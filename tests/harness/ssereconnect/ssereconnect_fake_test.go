// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package ssereconnect

// ssereconnect_fake_test.go — the unit pins over the FAKE harness, NO
// credentials (go test -short ./... exercises every one of them in CI):
//
//   - the skip-shape pins: the cred-less skip names EVERY missing
//     credential; the flag-off arm's skip names the flag and cites the
//     documented absence (#755) — a SKIP is never a pass, and a
//     flag-off arm is never a fake arm (governance rule 5);
//   - the handle pin: the suite's handles mirror the ONE registry
//     (agent.KnownHarnesses) — a third harness is driven automatically;
//     a drift between the mirror and the registry goes red;
//   - the fold-accounting ledger pins: the clean episode verifies, and
//     every incident shape (loss, duplication, re-order, phantom,
//     unexplained tear) goes red with the named diagnosis — the born-red
//     discipline (contract rule 2) at the accounting layer;
//   - the busy-truth assertion's born-red pin: the stale-busy-after-
//     reconnect shape (B6's incident class) goes red — a suite whose
//     assertions cannot fail pins nothing;
//   - the scripted disconnect points: current-state restore per phase
//     (mid-turn busy / mid-tool RUNNING / idle) driven directly.

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
	"github.com/lenaxia/llmsafespaces/pkg/agent"
)

// ---- the skip-shape pins (governance rule 5) --------------------------------

// TestSkipShape_CredLessLegsNameEveryMissingCredential: the typed skip
// names EVERY missing credential (the operator sees the whole gap at
// once), and a complete triple produces no skip at all.
func TestSkipShape_CredLessLegsNameEveryMissingCredential(t *testing.T) {
	allMissing := Credentials{}
	reason := allMissing.SkipReason("adapter reconnect")
	assert.Contains(t, reason, "LLM_BASE_URL", "the skip names the base URL credential")
	assert.Contains(t, reason, "LLM_API_KEY", "the skip names the API key credential")
	assert.Contains(t, reason, "LLM_MODEL", "the skip names the model credential")
	assert.Contains(t, reason, "local/test.sh", "the skip names the credential PATTERN")
	assert.Contains(t, reason, "never pass silently", "the skip states the rule: a SKIP is never a pass")
	assert.Equal(t, []string{"LLM_BASE_URL", "LLM_API_KEY", "LLM_MODEL"}, allMissing.Missing(),
		"the missing set is complete and ordered")

	partial := Credentials{BaseURL: "https://gw.example/v1", Model: "default"}
	missing := partial.Missing()
	assert.Equal(t, []string{"LLM_API_KEY"}, missing, "a partial triple names exactly the missing member")
	assert.Contains(t, partial.SkipReason("x"), "LLM_API_KEY", "the skip names the one missing credential")

	complete := Credentials{BaseURL: "https://gw.example/v1", APIKey: "k", Model: "default"}
	assert.Empty(t, complete.Missing(), "a complete triple is not missing anything")
	assert.Empty(t, complete.SkipReason("x"), "a complete triple never skips")
}

// TestSkipShape_FlagOffArmsNameTheFlagAndCiteTheAbsence: a flag-off
// arm's skip NAMES the flag (delivery.async_queue), cites the documented
// absence (#755, the CLOSED SEV1; #1959 its root cause), and the ON/n-a
// handles never produce a skip reason. Flag OFF = skipped AND
// documented — never silently untested, never a fake arm.
func TestSkipShape_FlagOffArmsNameTheFlagAndCiteTheAbsence(t *testing.T) {
	for _, h := range RegistryHandles() {
		reason := h.AsyncQueueSkipReason("send-async")
		if !h.AsyncQueueOff() {
			assert.Empty(t, reason, "%s: a non-OFF flag never produces a skip reason", h.ID)
			continue
		}
		assert.Contains(t, reason, flagDeliveryAsyncQueue, "%s: the skip NAMES the flag", h.ID)
		assert.Contains(t, reason, "#755", "%s: the skip cites the documented absence (the CLOSED SEV1)", h.ID)
		assert.Contains(t, reason, "#1959", "%s: the skip cites the root cause", h.ID)
	}
}

// ---- the handle pin (the ONE-implementation rule's mechanical form) ---------

// TestHandlePin_HandlesMirrorTheOneRegistry: the suite's handles are
// derived from the ONE registry — every registered harness id appears
// IN ORDER, every binding is declared (a registry entry without a §1.3
// row is a defect the suite refuses to drive blindly), and the witness
// vocabulary is the contract's. A harness registered tomorrow is driven
// by this suite automatically; a binding row that goes missing goes red
// here.
func TestHandlePin_HandlesMirrorTheOneRegistry(t *testing.T) {
	handles := RegistryHandles()
	specs := agent.KnownHarnesses()
	require.Len(t, handles, len(specs), "the handle set mirrors the ONE registry exactly")
	for i, spec := range specs {
		assert.Equal(t, spec.Type, handles[i].ID, "registry order is the matrix's row order")
		assert.NotEmpty(t, handles[i].WitnessSettle, "%s: the witness.settle binding is declared", spec.Type)
		assert.NotEmpty(t, handles[i].DeliveryAsyncQueue, "%s: the delivery.async_queue binding is declared", spec.Type)
		assert.True(t, agent.IsKnownHarness(handles[i].ID), "%s: the handle id is a registry member", spec.Type)
	}
	// The witness vocabulary is the contract's (§1.3's two bindings).
	seen := map[string]bool{}
	for _, h := range handles {
		seen[h.WitnessSettle] = true
	}
	assert.True(t, seen[witnessSettleSyncResponse], "the sync_response binding (opencode) is declared")
	assert.True(t, seen[witnessSettleAgentSettled], "the agent_settled binding (pi) is declared")
	// The settle-shape difference is a WITNESS SHAPE, not an assertion:
	// pi's async witness precedes the idle declaration; opencode's
	// synchronous response carries the settle itself.
	byID := map[agent.AgentType]Handle{}
	for _, h := range handles {
		byID[h.ID] = h
	}
	assert.True(t, byID[agent.AgentTypePi].SettleWitnessPrecedesIdle, "pi: the async settled record precedes the idle declaration")
	assert.False(t, byID[agent.AgentTypeOpenCode].SettleWitnessPrecedesIdle, "opencode: the sync response carries the settle itself")
}

// ---- the fold-accounting ledger pins (born-red at the accounting layer) -----

// ledgerFixture builds a clean two-connection episode: 5 emitted events,
// the seed snapshot covering 1..2 (the fold never applied them — the
// CURRENT projection seeded the fold at stamp 2), one tear at cursor 2,
// and one honored resume replaying 3..5.
func ledgerFixture(t *testing.T) (*foldLedger, []uint64) {
	t.Helper()
	l := newFoldLedger()
	connSeed := l.beginConnection()
	l.recordOpen(connSeed, 0, 2)
	l.markSeeded(connSeed, 2) // the seed's CURRENT projection covered seqs 1..2
	l.recordEmitted(1, "ev-1")
	l.recordEmitted(2, "ev-2")

	l.recordDrop(connSeed, 2, "fixture tear")

	connResume := l.beginConnection()
	l.recordOpen(connResume, 2, 5) // presented cursor 2 (the fold's seed stamp); the server frontier 5
	l.markResumed(connResume)
	for s := uint64(3); s <= 5; s++ {
		l.recordEmitted(s, fmt.Sprintf("ev-%d", s))
		l.recordApplied(connResume, s, &abiv1.Event{MessageId: fmt.Sprintf("ev-%d", s)})
	}
	return l, []uint64{1, 2, 3, 4, 5}
}

// TestFoldLedgerPin_CleanEpisodeAccounted: no loss, no duplication, no
// re-ordering, every tear explained — verify is green, and the
// dispositions carry the three-way rule exactly: the seed-covered
// events dropped-with-record (the CURRENT projection restored them),
// the resume's replay replayed.
func TestFoldLedgerPin_CleanEpisodeAccounted(t *testing.T) {
	l, _ := ledgerFixture(t)
	require.NoError(t, l.verify(), "the clean episode accounts cleanly")
	disp := l.dispositions()
	assert.Equal(t, dispDroppedWithRecord, disp[1], "the seed-covered seq is dropped-with-record (the CURRENT projection restored it)")
	assert.Equal(t, dispDroppedWithRecord, disp[2], "the seed-covered seq is dropped-with-record (the CURRENT projection restored it)")
	for _, s := range []uint64{3, 4, 5} {
		assert.Equal(t, dispReplayed, disp[s], "the resume's replay window restored seq %d", s)
	}
	emitted, applied, dropped := l.counts()
	assert.Equal(t, 5, emitted)
	assert.Equal(t, 3, applied)
	assert.Equal(t, 2, dropped, "the seed covered seqs 1..2")
}

// TestFoldLedgerPin_LossGoesRed: an emitted event neither applied nor
// covered is a LOSS — the silent gap goes red with its name.
func TestFoldLedgerPin_LossGoesRed(t *testing.T) {
	l, _ := ledgerFixture(t)
	l.recordEmitted(6, "ev-6") // emitted in the gap, never applied, never covered
	err := l.verify()
	require.Error(t, err, "a lost event must go red")
	assert.Contains(t, err.Error(), "LOSS", "the diagnosis names the loss")
	assert.Contains(t, err.Error(), "ev-6", "the diagnosis carries the lost event's tag")
}

// TestFoldLedgerPin_DuplicationGoesRed: an event applied twice is the
// redelivery-storm shape — red.
func TestFoldLedgerPin_DuplicationGoesRed(t *testing.T) {
	l, _ := ledgerFixture(t)
	l.recordApplied(2, 4, &abiv1.Event{MessageId: "ev-4"}) // seq 4 applied again
	err := l.verify()
	require.Error(t, err, "a duplicated application must go red")
	assert.Contains(t, err.Error(), "DUPLICATION", "the diagnosis names the duplication")
}

// TestFoldLedgerPin_ReorderGoesRed: a replay that delivers the
// disconnected-period events out of publish order (or interleaves them
// with consumed ones) is the TestSSEReplayOrdering class — red.
func TestFoldLedgerPin_ReorderGoesRed(t *testing.T) {
	l, _ := ledgerFixture(t)
	// ev-4 arrives AGAIN under a fresh seq with the SAME payload tag:
	// the tag order breaks (a re-delivered consumed event).
	l.recordEmitted(6, "ev-4")
	l.recordApplied(2, 6, &abiv1.Event{MessageId: "ev-4"})
	err := l.verify()
	require.Error(t, err, "a re-ordered/re-delivered replay must go red")
	assert.Contains(t, err.Error(), "REORDER", "the diagnosis names the re-order")
}

// TestFoldLedgerPin_PhantomGoesRed: an applied event that was never
// emitted is a phantom — red.
func TestFoldLedgerPin_PhantomGoesRed(t *testing.T) {
	l, _ := ledgerFixture(t)
	l.recordApplied(2, 99, &abiv1.Event{MessageId: "ev-99"})
	err := l.verify()
	require.Error(t, err, "a phantom application must go red")
	assert.Contains(t, err.Error(), "PHANTOM", "the diagnosis names the phantom")
}

// TestFoldLedgerPin_ResyncCoverageAccounts: an unhonored cursor's
// fallback covers the torn range explicitly — the dropped events are
// dropped-with-record (never silent), and verify stays green.
func TestFoldLedgerPin_ResyncCoverageAccounts(t *testing.T) {
	l := newFoldLedger()
	conn1 := l.beginConnection()
	l.recordOpen(conn1, 0, 0)
	l.markSeeded(conn1, 0)
	for s := uint64(1); s <= 3; s++ {
		l.recordEmitted(s, fmt.Sprintf("ev-%d", s))
		l.recordApplied(conn1, s, &abiv1.Event{MessageId: fmt.Sprintf("ev-%d", s)})
	}
	l.recordDrop(conn1, 3, "resync-fixture tear")

	// The gap floods 6 events (below the tiny ring's low-water) and the
	// consumer reconnects with a cursor the ring cannot honor: resync.
	for s := uint64(4); s <= 9; s++ {
		l.recordEmitted(s, fmt.Sprintf("ev-%d", s))
	}
	conn2 := l.beginConnection()
	l.recordOpen(conn2, 3, 9)
	l.markResynced(conn2, 9) // the CURRENT projection re-stamped the fold

	// Post-resync live events apply.
	for s := uint64(10); s <= 11; s++ {
		l.recordEmitted(s, fmt.Sprintf("ev-%d", s))
		l.recordApplied(conn2, s, &abiv1.Event{MessageId: fmt.Sprintf("ev-%d", s)})
	}

	require.NoError(t, l.verify(), "the resync episode accounts: the flood dropped-with-record, the rest applied in order")
	emitted, applied, dropped := l.counts()
	assert.Equal(t, 11, emitted)
	assert.Equal(t, 5, applied, "3 pre-tear + 2 post-resync")
	assert.Equal(t, 6, dropped, "the flooded range (4..9) is explicitly dropped-with-record")
	disp := l.dispositions()
	for s := uint64(4); s <= 9; s++ {
		assert.Equal(t, dispDroppedWithRecord, disp[s], "flooded seq %d is dropped-with-record", s)
	}
	for _, s := range []uint64{10, 11} {
		assert.Equal(t, dispLive, disp[s], "post-resync seq %d is delivered-live", s)
	}
}

// TestFoldLedgerPin_UnexplainedTearGoesRed: a forced disconnect whose
// in-flight range nobody accounted is the incident shape — red.
func TestFoldLedgerPin_UnexplainedTearGoesRed(t *testing.T) {
	l, seqs := ledgerFixture(t)
	require.NoError(t, l.verify())
	// Extend the tear's range: emit beyond the resume's frontier and
	// apply nothing there.
	next := seqs[len(seqs)-1] + 1
	l.recordEmitted(next, fmt.Sprintf("ev-%d", next))
	err := l.verify()
	require.Error(t, err, "an unexplained tear range must go red")
	assert.Contains(t, err.Error(), "UNEXPLAINED-DROP", "the diagnosis names the unexplained tear")
}

// ---- the busy-truth assertion's born-red pin --------------------------------

// TestBusyTruthPin_StaleBusyAfterReconnectGoesRed: B6's incident class
// is RED at the assertion layer — a surface reporting busy truth the
// harness no longer holds (phantom), idle during a live turn (the
// reconnect-staleness shape), a lost RUNNING tool, and a blind surface
// all go red with the named diagnosis. A suite whose assertion cannot
// fail pins nothing (contract rule 2).
func TestBusyTruthPin_StaleBusyAfterReconnectGoesRed(t *testing.T) {
	// The incident shape: the harness settled, a stale surface still
	// says busy (the 2026-12-18 storm shape).
	v := compareBusyTruth("stale-surface", PhaseIdle, sessionTruth{
		status: abiv1.SessionStatus_SESSION_STATUS_BUSY, busy: true, seq: 9,
	})
	require.NotNil(t, v, "stale busy after the settle must go red")
	assert.Contains(t, v.Error(), "phantom busy", "the diagnosis names the phantom")
	assert.Contains(t, v.Error(), "stale-surface", "the diagnosis names the surface")

	// The reconnect-staleness shape: the harness is mid-turn, the
	// surface reads idle.
	v = compareBusyTruth("stale-idle", PhaseTurnStream, sessionTruth{
		status: abiv1.SessionStatus_SESSION_STATUS_IDLE, busy: false, seq: 9,
	})
	require.NotNil(t, v, "idle during a live turn must go red")
	assert.Contains(t, v.Error(), "stale-idle-after-reconnect", "the diagnosis names the staleness class")

	// The mid-tool shape: the tool is RUNNING but no RUNNING part is in
	// flight (busy-from-data lost the tool).
	v = compareBusyTruth("tool-lost", PhaseToolRunning, sessionTruth{
		status: abiv1.SessionStatus_SESSION_STATUS_BUSY, busy: true, toolRun: 0, seq: 9,
	})
	require.NotNil(t, v, "a lost RUNNING tool must go red")
	assert.Contains(t, v.Error(), "busy-from-data lost the tool", "the diagnosis names the lost tool")

	// The blind surface: seq 0 answered nothing.
	v = compareBusyTruth("blind", PhaseTurnStream, sessionTruth{})
	require.NotNil(t, v, "a blind surface must go red")
	assert.Contains(t, v.Error(), "blind surface", "the diagnosis names the wedge")

	// And the GREEN arms: current truth verifies on every phase.
	assert.Nil(t, compareBusyTruth("ok-idle", PhaseIdle, sessionTruth{
		status: abiv1.SessionStatus_SESSION_STATUS_IDLE, busy: false, seq: 9,
	}))
	assert.Nil(t, compareBusyTruth("ok-turn", PhaseTurnStream, sessionTruth{
		status: abiv1.SessionStatus_SESSION_STATUS_BUSY, busy: true, inFlight: 1, seq: 9,
	}))
	assert.Nil(t, compareBusyTruth("ok-tool", PhaseToolRunning, sessionTruth{
		status: abiv1.SessionStatus_SESSION_STATUS_BUSY, busy: true, inFlight: 2, toolRun: 1, seq: 9,
	}))
}

// TestWorldBornRed_StaleBusyAfterReconnectRedsTheSuite: the 2026-12-14
// stale-busy-after-reconnect shape REDS the suite through the REAL
// pipeline — the production authority, its REAL ABI surface, and the
// REAL client fold — not merely at the comparator layer (the pin above
// proves the comparator can red; THIS pin proves the DEFECT SURVIVES
// the machinery into the surfaces the suite asserts, and the suite's
// three-surface busy-truth contract catches it). The scripted defect
// (fakeharness.go's markDefect) suppresses ONE state mark while the
// harness's ACTUAL phase — the busy-truth oracle — advances regardless:
// exactly the incident substrate, a harness whose truth the stream's
// consumers never learn. First-hand A/B recorded in the suite's
// verification worklog.
func TestWorldBornRed_StaleBusyAfterReconnectRedsTheSuite(t *testing.T) {
	for _, h := range RegistryHandles() {
		h := h
		t.Run(string(h.ID), func(t *testing.T) {
			// ARM 1 — the stale-idle arm (the owner-observed shape,
			// "not properly reconnect its sse stream to show busy status"):
			// the turn-open BUSY mark never reaches the stream; the
			// reconnecting fold (the session-view surface — the live path
			// trusts the harness-attested mark by contract) reads
			// stale-idle across a forced mid-turn disconnect + honored
			// replay, while the turn runs. The suite's own comparator, fed
			// the SAME fold surface the matrix asserts, must name the
			// violation with the incident class.
			w := newWorld(t, h, worldOptions{sessions: 1})
			w.harness.defect = markDefectBusy
			sid := w.sessions[0]
			c := w.newClient()
			c.attach()
			c.waitFoldSeeded("arm 1: the seed")
			w.harness.beginTurn(sid)
			w.harness.streamDeltas(sid, 2)
			c.waitFoldSeq(w.currentSeq(), "arm 1: the stream still flows (only the busy mark is suppressed)")
			dropCursor := c.foldSeq()
			c.detach("born-red arm 1: the forced mid-turn disconnect")
			w.harness.streamDeltas(sid, 2) // the gap's events — the replay's payload (the replay contract is NOT the defect's casualty)
			c.attach()
			c.waitFoldSeq(w.currentSeq(), "arm 1: the honored resume replayed the gap")
			frontier, _, shape, shapeOK := w.ledger.openingOf(c.conn)
			require.True(t, shapeOK, "arm 1: the healing opening is booked")
			require.Equal(t, dropCursor, frontier, "arm 1: the resume presented exactly the tear's cursor")
			require.Equal(t, openingResume, shape, "arm 1: the cursor is in-ring — the HONORED resume served the gap (the defect rides the replayed payload, not a snapshot)")
			foldTruth := c.truthFromFold(sid)
			v := compareBusyTruth("fold", PhaseTurnStream, foldTruth)
			require.NotNil(t, v, "arm 1 (%s): the suppressed busy mark MUST read as the stale-idle violation on the reconnecting fold — the 2026-12-14 shape survived the pipeline and the suite MUST catch it (fold truth: status=%s busy=%v inFlight=%d seq=%d)",
				h.ID, foldTruth.status, foldTruth.busy, foldTruth.inFlight, foldTruth.seq)
			require.Contains(t, v.Error(), "stale-idle-after-reconnect", "arm 1: the diagnosis names the incident class")
			require.Contains(t, v.Error(), "the platform reads NOT-busy mid-turn", "arm 1: the diagnosis names the live-turn never-idle guard")
			require.NoError(t, w.ledger.verify(), "arm 1: the defect suppresses a MARK, not the accounting — the episode still accounts cleanly (no loss, no duplication)")

			// ARM 2 — the phantom-busy arm (the 2026-12-18 storm shape):
			// the turn-end IDLE declaration never reaches the stream; the
			// settle witness lands, the harness's ACTUAL phase settles, and
			// every surface still answers busy — phantom busy, red on ALL
			// three surfaces (the derived surfaces have no mark of their
			// own to lose: the record still holds the busy mark and the
			// parts the suppressed declaration would have cleared).
			w2 := newWorld(t, h, worldOptions{sessions: 1})
			w2.harness.defect = markDefectIdle
			sid2 := w2.sessions[0]
			c2 := w2.newClient()
			c2.attach()
			c2.waitFoldSeeded("arm 2: the seed")
			w2.harness.beginTurn(sid2)
			w2.harness.streamDeltas(sid2, 2)
			partID, callID := w2.harness.beginTool(sid2)
			w2.harness.completeTool(sid2, partID, callID)
			w2.harness.endTurn(sid2) // the witness lands (pi: session.updated); the IDLE declaration is the suppressed defect
			c2.waitFoldSeq(w2.currentSeq(), "arm 2: every emitted event folded (the settle witness included)")
			require.Equal(t, PhaseIdle, w2.harness.phase(sid2), "arm 2: the harness's ACTUAL phase settled — the oracle is not the defect's casualty")
			for surface, truth := range map[string]sessionTruth{
				"fold":           c2.truthFromFold(sid2),
				"authority":      w2.authorityTruth(sid2),
				"fresh-snapshot": c2.snapshotTruth(sid2),
			} {
				v2 := compareBusyTruth(surface, PhaseIdle, truth)
				require.NotNil(t, v2, "arm 2 (%s): the suppressed idle declaration MUST read as the phantom-busy violation on %s — the storm shape survived the pipeline and the suite MUST catch it", h.ID, surface)
				require.Contains(t, v2.Error(), "phantom busy", "arm 2: the diagnosis names the phantom on %s", surface)
			}
			require.NoError(t, w2.ledger.verify(), "arm 2: the episode still accounts cleanly")
		})
	}
}

// TestBusyArmFloor_ZeroCycleHandoverGoesRed pins the real legs' arm-
// coverage floor (the 2026-12-18 r1 review's zero-run finding): a
// settle-arm handover with the reconnect-while-busy arm NEVER exercised
// (zero cycles) is the born-red shape — a platform regression that
// settles turns instantly must not green undetected while the log
// records a 0-cycle handover — while ≥1 busy cycle greens. The floor is
// a named helper so the red is pin-provable without driving a live pod;
// both real legs (the adapter leg and the ABI twin) require it after
// their cycle loops.
func TestBusyArmFloor_ZeroCycleHandoverGoesRed(t *testing.T) {
	err := busyArmFloorErr("the opencode adapter leg", 0)
	require.Error(t, err, "the zero-run handover must go red")
	assert.Contains(t, err.Error(), "ZERO cycles", "the diagnosis names the unexercised arm")
	assert.Contains(t, err.Error(), "silent zero-run", "the diagnosis names the shape")
	assert.Contains(t, err.Error(), "the opencode adapter leg", "the diagnosis names the leg")

	for _, ran := range []int{1, 5} {
		require.NoError(t, busyArmFloorErr("the agentd-ABI leg", ran),
			"%d exercised cycle(s) greens — the floor pins that the arm ran, never a minimum depth beyond it", ran)
	}
}

// ---- the scripted disconnect points (current-state restore per phase) -------

// TestScriptedDisconnectPoints_RestorePerPhase drives the scripted
// stream's THREE disconnect points directly — one forced cycle each,
// asserting the current-state restore per phase (mid-turn busy, the
// RUNNING tool's busy-from-data, idle truth) plus the settle-after-
// reconnect path. This is the disconnect driver's unit pin; the full
// 5-cycle matrix runs in the suite entry.
func TestScriptedDisconnectPoints_RestorePerPhase(t *testing.T) {
	for _, h := range RegistryHandles() {
		h := h
		t.Run(string(h.ID), func(t *testing.T) {
			// mid-turn
			w := newWorld(t, h, worldOptions{sessions: 1})
			sid := w.sessions[0]
			c := w.newClient()
			c.attach()
			c.waitFoldSeeded("seed")
			w.harness.beginTurn(sid)
			w.harness.streamDeltas(sid, 2)
			c.waitFoldSeq(w.currentSeq(), "attached slice")
			dropCursor := c.foldSeq()
			c.detach("mid-turn pin")
			w.harness.streamDeltas(sid, 2)
			c.attach()
			assertCurrentBusyTruth(w, c, sid, PhaseTurnStream, "mid-turn restore")
			assertGapReplayed(t, w, c, dropCursor, "mid-turn replay")
			partID, callID := w.harness.beginTool(sid)
			w.harness.completeTool(sid, partID, callID)
			w.harness.endTurn(sid)
			c.waitFoldSeq(w.currentSeq(), "settled")
			assertSettledTruth(w, c, sid, "mid-turn settle-after-reconnect")
			require.NoError(t, w.ledger.verify(), "the pin's episode accounts cleanly")

			// mid-tool-call
			w2 := newWorld(t, h, worldOptions{sessions: 1})
			sid2 := w2.sessions[0]
			c2 := w2.newClient()
			c2.attach()
			c2.waitFoldSeeded("seed")
			w2.harness.beginTurn(sid2)
			w2.harness.streamDeltas(sid2, 2)
			c2.waitFoldSeq(w2.currentSeq(), "attached slice")
			drop2 := c2.foldSeq()
			c2.detach("mid-tool pin")
			p2, k2 := w2.harness.beginTool(sid2)
			c2.attach()
			assertCurrentBusyTruth(w2, c2, sid2, PhaseToolRunning, "mid-tool restore (the RUNNING tool)")
			assertGapReplayed(t, w2, c2, drop2, "mid-tool replay")
			w2.harness.completeTool(sid2, p2, k2)
			w2.harness.endTurn(sid2)
			c2.waitFoldSeq(w2.currentSeq(), "settled")
			assertSettledTruth(w2, c2, sid2, "mid-tool settle-after-reconnect")
			require.NoError(t, w2.ledger.verify(), "the pin's episode accounts cleanly")

			// idle
			w3 := newWorld(t, h, worldOptions{sessions: 1})
			sid3 := w3.sessions[0]
			c3 := w3.newClient()
			c3.attach()
			c3.waitFoldSeeded("seed")
			w3.harness.beginTurn(sid3)
			w3.harness.streamDeltas(sid3, 1)
			w3.harness.endTurn(sid3)
			c3.waitFoldSeq(w3.currentSeq(), "the live settle")
			assertSettledTruth(w3, c3, sid3, "live settle")
			drop3 := c3.foldSeq()
			c3.detach("idle pin")
			c3.attach()
			assertCurrentBusyTruth(w3, c3, sid3, PhaseIdle, "idle restore")
			// The caught-up resume is silent until the next live frame —
			// the probe turn's first frame decides the opening's shape.
			w3.harness.beginTurn(sid3)
			w3.harness.streamDeltas(sid3, 1)
			w3.harness.endTurn(sid3)
			c3.waitFoldSeq(w3.currentSeq(), "the probe turn rode the resumed connection")
			assertSettledTruth(w3, c3, sid3, "the post-reconnect live turn")
			_, serverSeq3, shape, ok := w3.ledger.openingOf(c3.conn)
			require.True(t, ok, "the healing opening is booked")
			require.Equal(t, openingResume, shape, "the caught-up idle cursor is an honored resume")
			require.Equal(t, serverSeq3, drop3, "the caught-up resume presented exactly the tear's cursor")
			require.NoError(t, w3.ledger.verify(), "the pin's episode accounts cleanly")
		})
	}
}

// TestCredentialsFromEnv_HonorsTestSHFallbacks pins the local/test.sh
// fallback resolution for the whole credential triple — the Model leg
// dropped OPENAI_DEFAULT_MODEL while the sibling suites honored it
// (contradicting this file's own parity claim): a lane armed via the
// fallback loud-skipped ssereconnect where statusprop and compaction
// ran. The triple resolves as ONE pattern or the skip discipline
// disagrees between suites on the same lane.
func TestCredentialsFromEnv_HonorsTestSHFallbacks(t *testing.T) {
	t.Setenv("LLM_BASE_URL", "")
	t.Setenv("OPENAI_API_BASE", "https://testsh-base-fallback.example")
	t.Setenv("LLM_API_KEY", "")
	t.Setenv("OPENAI_API_KEY", "testsh-key-fallback")
	t.Setenv("LLM_MODEL", "")
	t.Setenv("OPENAI_DEFAULT_MODEL", "testsh-model-fallback")

	c := CredentialsFromEnv()
	assert.Equal(t, "https://testsh-base-fallback.example", c.BaseURL, "the BaseURL leg honors the local/test.sh OPENAI_API_BASE fallback")
	assert.Equal(t, "testsh-key-fallback", c.APIKey, "the APIKey leg honors the local/test.sh OPENAI_API_KEY fallback")
	assert.Equal(t, "testsh-model-fallback", c.Model, "the Model leg honors the local/test.sh OPENAI_DEFAULT_MODEL fallback (parity with statusprop + compaction)")

	// The LLM_* name wins when both layers are set (the pattern's
	// precedence: an explicit override beats the OPENAI_* fallback).
	t.Setenv("LLM_MODEL", "llm-model-primary")
	assert.Equal(t, "llm-model-primary", CredentialsFromEnv().Model, "an explicit LLM_MODEL beats the OPENAI_DEFAULT_MODEL fallback")
}
