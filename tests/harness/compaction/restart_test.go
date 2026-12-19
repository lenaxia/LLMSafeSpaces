// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package compaction

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// restart_test.go — the B5 restart-mid-compaction arm (tier 1, scripted
// only): "a restart mid-compaction resumes-or-fails TYPED (never a
// half-compaction silently presented as history)" — the contract §2 B5
// interface assertion's restart clause, owned at L2 by the machinery
// that keeps the compact promise. The assertion shape is the suite's
// own walk/accounting battery (suite.go): typed findings, evidence
// over the verb's word, the #987 walk completeness, the IC-5 marker
// accounting, and the started/completed pair over the typed record.
//
// The restart model (the scripted harness's tier-1 rendering of a
// process death): the scheduling driver's context dies — the awaiting
// machinery is gone — while the HARNESS SURVIVES. That is exactly the
// opencode model (the compact item is enqueued server-side in the
// SQLite inbox; the awaiting agentd process is disposable), and it is
// the honest bound of what a tier-1 fake can express: a real process
// death kills the in-process machinery without any delivery. The two
// dispositions the arm owes, per witness:
//
//   - server_side_queue (opencode): the queue keeps itself — the
//     driver's death must NOT kill the queue; the compaction completes
//     and the typed pair + record land in the post-restart history
//     (RESUME). The fake's drain therefore watches the SESSION's
//     lifetime, never the scheduling call's ctx (fake.go's
//     runServerSideQueue — the fidelity fix this pin rides).
//   - scheduled_at_boundary (pi): the boundary watcher IS the
//     machinery — its death ends the queue, and the honest exit is
//     TYPED (the outcome resolves with the error; the walked history
//     carries NO compaction record). The slot frees, so a fresh
//     compact queues post-restart and completes (the operator's resume
//     path). PRODUCTION GAP, pinned and documented at the production
//     seam (cmd/workspace-agentd compact_pi_boundary restart pins): on
//     a real agentd process death nothing delivers the typed verdict —
//     the in-memory queue dies silently, neither resuming nor failing
//     typed. The scripted typed exit is the machinery contract the
//     production fix must honor everywhere the machinery CAN speak.
//
// The born-red battery (governance rule 2) drives the two scripted
// deviations: the silent queue abandon (neither resume nor typed) and
// the half compaction record rendered into history.

// tinyRestartCompaction is the restart scripts' compaction: the happy
// completion with a summarization turn long enough that the runner's
// poll can land the restart injection MID-compaction (after the START,
// before the END) deterministically.
func tinyRestartCompaction() compactScript {
	script := tinyCompaction()
	script.delay = 250 * time.Millisecond
	return script
}

// restartPoll is the runner's observation cadence — finer than the
// suite default so the mid-compaction injection lands inside the
// script's summarization window.
const restartPoll = 5 * time.Millisecond

// runCompactionRestartMidCompaction drives ONE scripted harness's B5
// restart arm end to end: the threshold crossing, the mid-turn queued
// compact, the restart injection (the driver's ctx dies mid-queue or
// mid-compaction while the harness survives), and the post-restart
// judgment — resume-or-typed-failure, never a half-compaction rendered
// as history. Every arm lands a typed finding; the walk/accounting
// arms are the main suite's, reused verbatim.
func runCompactionRestartMidCompaction(ctx context.Context, h *scriptedHarness, cfg suiteConfig) *runReport {
	rep := &runReport{Harness: h.Harness(), Witness: h.Scheduling()}

	if err := validateSchedulingValue(h.Scheduling()); err != nil {
		rep.add("restart.handle", false, "%v", err)
		return rep
	}
	rep.add("restart.handle", true, "harness %s declares %s=%q — the restart arm runs the witness's own disposition", h.Harness(), compactionSchedulingFlag, h.Scheduling())

	runCtx, runCancel := context.WithTimeout(ctx, cfg.WallBudget)
	closeCtx, closeCancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer closeCancel()

	sid, err := h.Spawn(runCtx, cfg.Title)
	if err != nil {
		rep.add("restart.spawn", false, "Spawn: %v", err)
		runCancel()
		return rep
	}
	rep.SessionID = sid

	w, err := h.Watch(runCtx, sid)
	if err != nil {
		rep.add("restart.watch", false, "the restart arm needs the events/history witnesses: %v", err)
		runCancel()
		return rep
	}
	col := newEventCollector(w.Events())
	defer func() {
		runCancel()
		_ = h.Close(closeCtx, sid)
		col.wait()
	}()

	// ---- (1) the threshold crossing (the main suite's fill loop, compressed) ----
	accounted := make([]string, 0, cfg.MaxFillTurns+1)
	preContext := 0
	crossed := false
	for i := 0; i < cfg.MaxFillTurns; i++ {
		if runCtx.Err() != nil {
			rep.add("restart.setup", false, "the run's wall expired during the fill (loud exceed, §5 rule 4): %v", runCtx.Err())
			return rep
		}
		reply, serr := h.Send(runCtx, sid, cfg.Filler(i))
		if serr != nil {
			rep.add("restart.setup", false, "fill turn %d failed typed: %v", i, serr)
			return rep
		}
		if strings.TrimSpace(reply) == "" {
			rep.add("restart.setup", false, "fill turn %d settled EMPTY (the IC-1 class) — never a pass", i)
			return rep
		}
		accounted = append(accounted, fillMarker(i))
		if n, nerr := w.ContextCount(runCtx); nerr == nil {
			preContext = n
			if n >= cfg.Threshold {
				crossed = true
				break
			}
		}
	}
	rep.PreContext = preContext
	if !crossed {
		rep.add("restart.setup", false, "LOUD EXCEED: the context never crossed %d within the fill budget — the restart arm cannot run (§5 rule 4)", cfg.Threshold)
		return rep
	}
	rep.add("restart.setup", true, "the context crossed %d after %d fill turns (in-context=%d)", cfg.Threshold, len(accounted), preContext)

	// ---- (2) the busy turn + the queued compact ----
	turnCh := make(chan turnResult, 1)
	go func() {
		reply, terr := h.Send(runCtx, sid, cfg.BusyPrompt)
		turnCh <- turnResult{reply: reply, err: terr}
	}()
	live, lastStatus := awaitLive(runCtx, w, cfg.BusyWindow, restartPoll)
	if !live {
		rep.add("restart.setup", false, "the busy turn never went live within %s (status %q) — the scheduled shape is a BUSY-session compact", cfg.BusyWindow, lastStatus)
		awaitTurn(rep, turnCh, cfg.SettleWindow, "restart.turn")
		return rep
	}
	accounted = append(accounted, busyMarker)

	// The schedule ctx IS the machinery's lifetime: canceling it is the
	// scripted restart (the awaiting driver dies; the harness survives).
	scheduleCtx, scheduleCancel := context.WithCancel(context.WithoutCancel(runCtx))
	defer scheduleCancel() // the already-fired cancel is a no-op; every return path releases
	outCh := h.ScheduleCompact(scheduleCtx, sid)
	rep.add("restart.queue", true, "the compact is queued under the %s witness — the machinery now holds the promise", h.Scheduling())

	// ---- (3) the restart injection, timed per witness ----
	switch h.Scheduling() {
	case SchedulingServerSideQueue:
		// Mid-COMPACTION: wait for the START event, then kill the
		// driver. The queue must keep itself past the death.
		deadline := time.Now().Add(cfg.CompletionWindow)
		for {
			if hasStart, _, _, _ := col.pairState(); hasStart {
				break
			}
			if runCtx.Err() != nil || time.Now().After(deadline) {
				rep.add("restart.inject", false, "the compaction never STARTED within %s — the restart could not be injected mid-compaction (the queue never lit)", cfg.CompletionWindow)
				awaitTurn(rep, turnCh, cfg.SettleWindow, "restart.turn")
				return rep
			}
			sleepCtx(runCtx, restartPoll)
		}
		scheduleCancel()
		rep.add("restart.inject", true, "the driver died mid-compaction (after the START event) — the harness survives (the opencode model: the item is server-side)")
	case SchedulingScheduledAtBoundary:
		// Mid-WAIT: the boundary machinery holds the promise while the
		// turn runs; the restart lands in that window (the pi queue's
		// whole pre-fire life).
		scheduleCancel()
		rep.add("restart.inject", true, "the machinery died mid-wait (the turn live, the fire pending) — the queue's whole pre-fire life is the window")
	default:
		rep.add("restart.inject", false, "witness %q: no restart injection timed (the registry refuses to guess)", h.Scheduling())
		awaitTurn(rep, turnCh, cfg.SettleWindow, "restart.turn")
		return rep
	}

	// The busy turn settles regardless — the queued compaction must not
	// eat the turn (B1's totality at the compaction edge, restart included).
	awaitTurn(rep, turnCh, cfg.SettleWindow, "restart.turn")

	// ---- (4) the post-restart disposition: resume or typed — never silence ----
	switch h.Scheduling() {
	case SchedulingServerSideQueue:
		// RESUME: the completion evidence decides (never the verb's
		// word — the driver that would carry the word is dead).
		complete := awaitCompletionEvidence(runCtx, w, col, cfg, rep)
		if complete {
			rep.add("restart.resume", true,
				"RESUME: the compaction completed after the driver's death — the started/completed pair (id %s), the typed record in the walked history, in-context %d→%d. The queue kept itself",
				rep.Completion.StartID, rep.PreContext, rep.Completion.PostContext)
		} else {
			rep.add("restart.resume", false,
				"the compaction did NOT complete within %s after the driver's death — the server-side queue did not keep itself: neither resume nor typed failure, the silent-loss shape (the B5 restart arm's red; the 2026-12-11 lost-compaction class)", cfg.CompletionWindow)
		}
	case SchedulingScheduledAtBoundary:
		// TYPED: the machinery's death resolves the queue with an error.
		select {
		case out := <-outCh:
			if out.Err != nil {
				rep.add("restart.typed", true, "TYPED: the machinery's death resolved the queue with a typed error (%v) — never silence", out.Err)
			} else {
				rep.add("restart.typed", false, "the machinery exited WITHOUT firing yet answered success — a success verdict for a compaction that never ran is the false-green class")
			}
		case <-time.After(cfg.CompletionWindow):
			rep.add("restart.typed", false, "the machinery's death never resolved the queue within %s — the loss is silent (neither resume nor typed; the B5 restart arm's red)", cfg.CompletionWindow)
		}
	}

	// ---- (5) never a half-compaction rendered as history ----
	hist, herr := w.History(runCtx)
	if herr != nil {
		rep.add("restart.walk", false, "the post-restart history walk failed (B8): %v", herr)
		return rep
	}
	rep.HistoryWalked = len(hist)
	rec, recCount := findCompactionRecord(hist)
	hasStart, hasEnd, startID, endID := col.pairState()
	if rec != nil {
		id := rec.ID
		switch {
		case !hasStart || !hasEnd:
			rep.add("restart.nohalf", false,
				"HALF-COMPACTION AS HISTORY: the walked history carries a compaction record (id %s) whose completion pair never landed (start=%v end=%v) — a half-compaction silently presented as history is the B5 restart arm's red", id, hasStart, hasEnd)
		case startID != id || endID != id:
			rep.add("restart.nohalf", false,
				"HALF-COMPACTION AS HISTORY: the compaction record (id %s) and the completion pair (start %s / end %s) do not share one id — the presented record has no observable completion", id, startID, endID)
		default:
			rep.add("restart.nohalf", true, "every compaction record in the walked history carries its completion pair (id %s)", id)
		}
	} else {
		if hasStart && !hasEnd {
			rep.add("restart.nohalf", false,
				"HALF-COMPACTION AS HISTORY: a compaction START event fired with no END — the platform cannot render a started-without-completed compaction as history")
		} else {
			rep.add("restart.nohalf", true, "no half-compaction rendered: %d compaction record(s) in the walked history, the event pair consistent (start=%v end=%v)", recCount, hasStart, hasEnd)
		}
	}

	// ---- (6) the walk/accounting arms (the main suite's, reused) ----
	if wa, walok := w.(walkAccounting); walok {
		if walked, total, wok := wa.WalkAccounting(); wok && walked != total {
			rep.add("restart.walk", false, "SILENT TRUNCATION (#987 class): the post-restart walk served %d of the store's %d messages — a cursored walk reads to the EMPTY page", walked, total)
		} else {
			rep.add("restart.walk", true, "the post-restart walk is complete: %d/%d messages", walked, total)
		}
	}
	var lost []string
	for _, m := range accounted {
		if !historyContainsText(hist, m) && (rec == nil || !strings.Contains(recordText(*rec), m)) {
			lost = append(lost, m)
		}
	}
	if len(lost) > 0 {
		rep.add("restart.accounting", false,
			"SILENT TRUNCATION (IC-5/#987): %d pre-compaction turn(s) unaccounted post-restart (markers: %s) — every pre-restart turn is either retained in the walked history or covered by the compaction record", len(lost), strings.Join(lost, ", "))
	} else {
		rep.add("restart.accounting", true, "all %d pre-restart turns accounted (retained in the walk or covered by the compaction record) — no silent truncation across the restart", len(accounted))
	}

	// ---- (7) the post-restart resume path (the boundary witness) ----
	if h.Scheduling() == SchedulingScheduledAtBoundary {
		// The slot freed with the dead machinery: a FRESH compact
		// queues post-restart and completes at the boundary — the
		// operator's resume path (and the dedup registry's contract).
		out2 := h.ScheduleCompact(runCtx, sid)
		complete := awaitCompletionEvidence(runCtx, w, col, cfg, rep)
		select {
		case out := <-out2:
			if out.Err != nil {
				rep.add("restart.reschedule", false, "the post-restart re-queue failed typed: %v", out.Err)
			}
		case <-time.After(cfg.CompletionWindow):
			rep.add("restart.reschedule", false, "the post-restart re-queue never resolved within %s", cfg.CompletionWindow)
		}
		if complete {
			rep.add("restart.reschedule", true,
				"the post-restart re-queue completed — the fresh watcher fired at the boundary, the pair + record landed (id %s), the slot lifecycle is finite", rep.Completion.StartID)
		} else {
			rep.add("restart.reschedule", false,
				"the post-restart re-queue never completed within %s — the resume path is broken (a fresh compact after the restart must complete)", cfg.CompletionWindow)
		}
	}

	return rep
}

// ---------------------------------------------------------------------------
// the green dispositions — one runner, both witnesses
// ---------------------------------------------------------------------------

// TestScriptedHarness_ServerSideQueue_RestartMidCompactionResumes is
// the opencode disposition: the driver dies MID-COMPACTION (after the
// START event) and the queue keeps itself — the compaction completes,
// the typed pair + record land in the post-restart history, the walk
// and the marker accounting hold. The promise survives the awaiting
// process, which is what makes the "scheduled" answer honest across a
// restart.
func TestScriptedHarness_ServerSideQueue_RestartMidCompactionResumes(t *testing.T) {
	const token = "B5-TOKEN-RESTART-Q"
	h := newScriptedHarness(SchedulingServerSideQueue,
		withProbeToken(token),
		withCompactScript(tinyRestartCompaction()),
	)
	cfg := scriptedSuiteConfig(token)
	cfg.PollInterval = restartPoll
	rep := runCompactionRestartMidCompaction(context.Background(), h, cfg)
	require.Empty(t, rep.Red(), "the server_side_queue witness must RESUME across the driver's death:\n%s", rep.Dump())

	// the injection landed mid-compaction, and the completion is REAL
	require.True(t, rep.Completion.StartEvent && rep.Completion.EndEvent, "the pair landed post-restart")
	require.True(t, rep.Completion.RecordFound, "the typed record is in the walked history")
	require.Less(t, rep.Completion.PostContext, rep.PreContext, "the in-context reset happened even though the driver died mid-compaction")
}

// TestScriptedHarness_BoundaryWatcher_MachineryDeathFailsTyped is the
// pi disposition at the machinery contract: the watcher's death
// resolves the queue TYPED, the walked history carries NO compaction
// record (never a half-presentation), and the freed slot re-queues —
// the post-restart fresh compact completes.
func TestScriptedHarness_BoundaryWatcher_MachineryDeathFailsTyped(t *testing.T) {
	const token = "B5-TOKEN-RESTART-B"
	h := newScriptedHarness(SchedulingScheduledAtBoundary,
		withProbeToken(token),
		withCompactScript(tinyRestartCompaction()),
	)
	cfg := scriptedSuiteConfig(token)
	cfg.PollInterval = restartPoll
	rep := runCompactionRestartMidCompaction(context.Background(), h, cfg)
	require.Empty(t, rep.Red(), "the scheduled_at_boundary witness must fail TYPED across the machinery's death and re-queue cleanly:\n%s", rep.Dump())

	// the typed exit is a REAL finding carrying the machinery's error,
	// and the reschedule completed with a fresh pair
	detail := okDetail(rep, "restart.typed")
	require.Contains(t, detail, "TYPED:", "the disposition finding names the typed resolution")
	require.Contains(t, detail, "exited before firing", "the machinery's own typed error is carried, not paraphrased")
	require.NotEmpty(t, rep.Completion.StartID, "the post-restart re-queue completed with a fresh pair")
	require.True(t, rep.Completion.RecordFound, "the re-queue's typed record is in the walked history")
}

// okDetail returns the passing finding for one arm ("" when none) —
// the green mirror of redDetail.
func okDetail(rep *runReport, arm string) string {
	for _, f := range rep.Findings {
		if f.Arm == arm && f.OK {
			return f.Detail
		}
	}
	return ""
}

// ---------------------------------------------------------------------------
// the born-red battery (governance rule 2) — the restart arm's class
// ---------------------------------------------------------------------------

// TestBornRed_QueueDiesSilentlyWithDriver is the silent-loss born-red:
// a queue that dies WITH its driver — no typed outcome, no compaction,
// no record. Neither resume nor typed failure: the exact shape the B5
// restart arm forbids (the silent loss, the IC-5 class). The runner
// must RED it on the resume disposition while the walk/accounting arms
// stay green (nothing was lost from history — the loss is the
// compaction itself).
func TestBornRed_QueueDiesSilentlyWithDriver(t *testing.T) {
	const token = "B5-TOKEN-RESTART-SILENT"
	h := newScriptedHarness(SchedulingServerSideQueue,
		withProbeToken(token),
		withCompactScript(tinyRestartCompaction()),
		withSilentQueueAbandon(),
	)
	cfg := scriptedSuiteConfig(token)
	cfg.PollInterval = restartPoll
	rep := runCompactionRestartMidCompaction(context.Background(), h, cfg)

	red := rep.Red()
	require.Contains(t, redArms(red), "restart.resume",
		"the silent queue death must RED the resume disposition:\n%s", rep.Dump())
	detail := redDetail(red, "restart.resume")
	require.Contains(t, detail, "neither resume nor typed", "the failure names the silent-loss class")
	require.Contains(t, detail, "did not keep itself", "the failure names the broken witness promise")
	// the START fired and the END never came — the torn pair is red too
	// (a started-without-completed compaction must never render)
	require.Contains(t, redArms(red), "restart.nohalf",
		"the START event with no END must RED the nohalf arm — the torn pair is a half-presentation")
	require.Contains(t, redDetail(red, "restart.nohalf"), "START event fired with no END")
	// nothing was dropped from history — the truncation arms stay green;
	// the loss is the compaction itself, not the transcript
	require.NotContains(t, redArms(red), "restart.accounting")
	require.NotContains(t, redArms(red), "restart.walk")
}

// TestBornRed_HalfCompactionRenderedAsHistory is the half-compaction
// born-red: the dying machinery renders a compaction record into the
// walked history WITHOUT its completion pair — a half-compaction
// silently presented as history, the exact shape the B5 restart arm's
// parenthetical forbids. The runner must RED it on the nohalf arm even
// though the typed exit itself resolved honestly.
func TestBornRed_HalfCompactionRenderedAsHistory(t *testing.T) {
	const token = "B5-TOKEN-RESTART-HALF"
	h := newScriptedHarness(SchedulingScheduledAtBoundary,
		withProbeToken(token),
		withCompactScript(tinyRestartCompaction()),
		withHalfCompactionRecord(),
	)
	cfg := scriptedSuiteConfig(token)
	cfg.PollInterval = restartPoll
	rep := runCompactionRestartMidCompaction(context.Background(), h, cfg)

	red := rep.Red()
	require.Contains(t, redArms(red), "restart.nohalf",
		"the half record rendered as history must RED the nohalf arm:\n%s", rep.Dump())
	detail := redDetail(red, "restart.nohalf")
	require.Contains(t, detail, "HALF-COMPACTION AS HISTORY", "the failure names the class")
	require.Contains(t, detail, "completion pair", "the failure names the missing completion")
	// the typed exit itself was honest — the disposition arm stays green
	require.NotContains(t, redArms(red), "restart.typed",
		"the machinery's typed exit is honest; the half record is the red, not the disposition")
	// the pre-restart turns were never dropped — the accounting holds
	require.NotContains(t, redArms(red), "restart.accounting")
}
