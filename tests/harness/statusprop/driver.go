// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package statusprop

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
	"github.com/lenaxia/llmsafespaces/pkg/agent"
)

// driver.go — HarnessStatusPropagationEdges: the B3 edge × phase
// matrix, ONE implementation parameterized by the harness handle.
//
// The driver runs 15 cells (5 lifecycle edges × 3 turn phases) as
// t.Run subtests over ONE handle. Every cell:
//
//  1. sets the session's phase up (drive-to-busy / drive-to-settled /
//     drive-to-failed-typed — each within its own bounded window);
//  2. applies the lifecycle edge;
//  3. asserts the edge's propagation arms within the edge's bounded
//     window — the truth answers the harness's ACTUAL phase, ONE busy
//     answer across every surface (the D9 discipline), record-vs-alive
//     never conflated into busy, phantom busy impossible after a
//     release, and (per B7) the documented recovery HOLDS and is
//     OBSERVED.
//
// Flag-off sub-arms skip LOUDLY naming the flag + the documented
// absence (§1.3's OFF semantics — the skip is emitted AFTER the cell's
// universal arms have run and logged, so a skipped cell's log still
// carries the universal evidence; the ledger keeps the skip row).
// Budget breaches fail LOUDLY naming the cap and dumping the partial
// ledger (#2387); a window breach fails LOUDLY with the sampled truth
// tail (B0's typed absence).

// legFleetJanitor is the optional handle hook the driver defers after
// EVERY leg (F1's fix, the 2026-12-19 rev-2 real-LLM verification): a
// fleet-capped harness (pi: child-per-session against the C1 hard cap
// — the workspace's maxActiveSessions) accumulates idle-but-recently-
// commanded children across the 15-cell matrix — 15 cells × the
// per-leg sessions vs cap 5 saturated the fleet and the late legs 429'd
// mid-matrix ("spawn: create session: pi fleet cap reached"). The
// per-leg release (the supervisor drain — non-destructive, the
// transcript survives, attach-on-demand re-spawns) frees the child at
// leg end so the LRU never saturates. The deferred call runs on failed
// and skipped legs too (Goexit runs defers). Handles without a fleet
// (the tier-1 fakes are fleet-free by construction) may still implement
// the hook to exercise the driver contract; handles that implement
// nothing release nothing.
type legFleetJanitor interface {
	ReleaseLegSessions(ctx context.Context) error
}

// legReleaseBound bounds one leg's janitor pass (the graceful release
// ladder is bounded per child; a hung release is logged, never wedges
// the matrix).
const legReleaseBound = 30 * time.Second

// MatrixReport is one run's leg inventory (the printed outcome per
// cell — the reviewer's map and the budget dump's rows).
type MatrixReport struct {
	Harness agent.AgentType
	Flags   FlagSet
	Legs    []LegOutcome
}

// LegOutcome is one matrix cell's outcome.
type LegOutcome struct {
	Edge    Edge
	Phase   Phase
	Outcome string // pass | SKIP(flag-off) | FAIL
	Note    string
	Spent   time.Duration
}

// Render prints the report (the run's leg inventory).
func (m *MatrixReport) Render() string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "statusprop matrix — %s\n  %s\n", m.Harness, summaryFromFlags(m.Flags))
	for _, l := range m.Legs {
		fmt.Fprintf(&sb, "  %-18s %-18s spent %-10s %s\n",
			string(l.Edge)+"/"+string(l.Phase), l.Outcome, l.Spent.Truncate(time.Millisecond), l.Note)
	}
	return sb.String()
}

// HarnessStatusPropagationEdges runs the full matrix over ONE handle.
// Every cell's failure/skip lands in t (the subtests ARE the report);
// the returned report is the leg inventory for callers that print it.
func HarnessStatusPropagationEdges(ctx context.Context, t *testing.T, h HarnessHandle, budget RunBudget) *MatrixReport {
	t.Helper()
	report := &MatrixReport{Harness: h.ID(), Flags: h.Flags()}
	t.Logf("matrix over %s", HarnessSummary(h))

	cells := []struct {
		edge  Edge
		phase Phase
		run   func(ctx context.Context, t *testing.T, h HarnessHandle, b *RunBudget) (note string, skip *SkipReason, err error)
	}{
		{EdgeSpawn, PhaseBusy, cellSpawnBusy},
		{EdgeSpawn, PhaseSettled, cellSpawnSettled},
		{EdgeSpawn, PhaseFailed, cellSpawnFailed},
		{EdgeRestore, PhaseBusy, cellRestoreBusy},
		{EdgeRestore, PhaseSettled, cellRestoreSettled},
		{EdgeRestore, PhaseFailed, cellRestoreFailed},
		{EdgeRestart, PhaseBusy, cellRestartBusy},
		{EdgeRestart, PhaseSettled, cellRestartSettled},
		{EdgeRestart, PhaseFailed, cellRestartFailed},
		{EdgeReclaim, PhaseBusy, cellReclaimBusy},
		{EdgeReclaim, PhaseSettled, cellReclaimSettled},
		{EdgeReclaim, PhaseFailed, cellReclaimFailed},
		{EdgeUpgrade, PhaseBusy, cellUpgradeBusy},
		{EdgeUpgrade, PhaseSettled, cellUpgradeSettled},
		{EdgeUpgrade, PhaseFailed, cellUpgradeFailed},
	}

	for _, cell := range cells {
		cell := cell
		name := legName(cell.edge, cell.phase)
		t.Run(name, func(t *testing.T) {
			started := time.Now()
			if err := budget.CheckLeg("statusprop[" + string(h.ID()) + "]/" + name); err != nil {
				t.Fatal(err) // the breach's error IS the loud dump (cap + partial ledger)
			}
			legCtx, cancel := timeoutCtx(ctx, &budget)
			defer cancel()
			// F1's per-leg release (legFleetJanitor): deferred so failed
			// and skipped legs release too — the fleet stays cool across
			// the whole matrix, not just until the first red.
			if j, ok := h.(legFleetJanitor); ok {
				defer func() {
					jctx, jcancel := context.WithTimeout(context.WithoutCancel(ctx), legReleaseBound)
					defer jcancel()
					if rerr := j.ReleaseLegSessions(jctx); rerr != nil {
						t.Logf("leg %s: the per-leg fleet release failed (%v) — the fleet may stay hot; the next leg's spawn names it", name, rerr)
					}
				}()
			}
			note, skip, err := cell.run(legCtx, t, h, &budget)
			spent := time.Since(started)
			if err != nil {
				budget.Record("statusprop["+string(h.ID())+"]/"+name, spent, "FAIL")
				t.Fatalf("leg %s [%s]: %v", name, HarnessSummary(h), err)
			}
			outcome := "pass"
			if skip != nil {
				outcome = "SKIP(flag-off)"
			}
			if note == "" {
				note = "the cell's propagation arms held"
			}
			budget.Record("statusprop["+string(h.ID())+"]/"+name, spent, outcome)
			report.Legs = append(report.Legs, LegOutcome{Edge: cell.edge, Phase: cell.phase, Outcome: outcome, Note: note, Spent: spent})
			t.Logf("leg %s: %s", name, note)
			if skip != nil {
				// The loud typed skip — emitted LAST so the subtest's log
				// above carries the universal arms' evidence, and the
				// ledger/report keep the skip row (a SKIP is never a
				// pass: the outcome column says SKIP).
				skipLoud(t, *skip)
			}
		})
	}
	t.Logf("%s", report.Render())
	return report
}

// --- cell helpers --------------------------------------------------------

// summaryFromFlags renders the identity line from a declaration row.
func summaryFromFlags(f FlagSet) string {
	return fmt.Sprintf("harness=%s witness.settle=%s witness.transcript_tail=%s resume.evidence=%s process.model=%s fleet.release=%s delivery.async_queue=%s",
		f.Harness, f.WitnessSettle, f.WitnessTranscriptTail, f.ResumeEvidence, f.ProcessModel, f.FleetRelease.Value, asyncQueueRendering(f))
}

func asyncQueueRendering(f FlagSet) string {
	if f.DeliveryAsyncQueueOff {
		return "OFF (documented absent)"
	}
	return "admitted-path"
}

// truthOf adapts a handle's truth read to the await's sampler.
func truthOf(ctx context.Context, h HarnessHandle, s SessionRef) func() (TruthView, error) {
	return func() (TruthView, error) { return h.Truth(ctx, s) }
}

// assertOneBusyAnswer is the D9 discipline at the truth read: every
// surface the view carries gives THE SAME answer for the same state —
// busy ⇔ the components say why (streaming ∥ in-flight parts ∥ queue
// depth, the #1574 single definition), and the Status render agrees.
// The #1578 r3 terminal veto is the sanctioned exception: an errored
// session's residual parts are DATA (renderable), never busy evidence
// — the busy answer is false and stays false.
func assertOneBusyAnswer(t *testing.T, v TruthView, label string) {
	t.Helper()
	if v.Absent {
		return // absent carries no busy answer to disagree with
	}
	if v.Status == abiStatusName(statusErrorABI) && !v.Busy {
		return // the terminal veto's honest shape (the components report data, not busy)
	}
	componentBusy := v.Streaming || v.InFlightParts > 0 || v.QueueDepth > 0
	if v.Busy != componentBusy {
		t.Fatalf("%s: TWO busy answers for one session — busy=%t but the components say %t (streaming=%t in_flight=%d queue=%d): %s (the #1573/D9 divergence shape)",
			label, v.Busy, componentBusy, v.Streaming, v.InFlightParts, v.QueueDepth, v.Render())
	}
	if v.Busy && v.Status != abiStatusName(statusBusyABI) {
		t.Fatalf("%s: THREE surfaces, three answers — busy=%t and the components agree, but the Status render says %s (the D9 divergence shape): %s",
			label, v.Busy, v.Status, v.Render())
	}
}

// statusBusyABI is the fold's live-turn value (the D9 table's busy row).
var statusBusyABI = abiv1.SessionStatus_SESSION_STATUS_BUSY

// statusErrorABI is the fold's typed-failure mark (B2's plane at the
// event-fold table).
var statusErrorABI = abiv1.SessionStatus_SESSION_STATUS_ERROR

// statusUnknownABI is the fold's evidence-neutral value.
var statusUnknownABI = abiv1.SessionStatus_SESSION_STATUS_UNKNOWN

// assertSpawnAtRest pins the spawn arm: a freshly spawned session's
// truth is idle-or-absent — NEVER busy at spawn (the never-prompted
// footprint is not turn activity).
func assertSpawnAtRest(ctx context.Context, t *testing.T, h HarnessHandle, s SessionRef) {
	t.Helper()
	view, err := AwaitTruth(ctx, WindowSpawnAtRest, EdgeSpawn, PhaseSettled, string(h.ID()),
		truthOf(ctx, h, s),
		func(v TruthView) bool {
			return v.NotBusy() && (v.Absent || v.Status == "" ||
				v.Status == abiStatusName(statusIdleABI) || v.Status == abiStatusName(statusUnknownABI))
		})
	if err != nil {
		t.Fatalf("spawn at rest: %v", err)
	}
	if view.Busy {
		t.Fatalf("spawn at rest: a freshly spawned session reads BUSY — the never-prompted footprint is not turn activity: %s", view.Render())
	}
}

// assertNeverBusyAcrossWindow samples the truth across the WHOLE
// window and fails on ANY busy sample — the phantom guard (a released
// session's fold must never produce a phantom busy; the design-0050
// class's sampler).
func assertNeverBusyAcrossWindow(ctx context.Context, t *testing.T, h HarnessHandle, s SessionRef, w Window, label string) {
	t.Helper()
	samples, breach, err := SampleWindow(ctx, w, truthOf(ctx, h, s))
	if err != nil {
		t.Fatalf("%s: the sampling window was interrupted (%v) — a canceled leg is the only legal non-breach", label, err)
	}
	if breach == nil {
		t.Fatalf("%s: the sampler returned no window breach — the sampler is broken", label)
	}
	if len(samples) == 0 {
		t.Fatalf("%s: the sampler captured NO samples across %s — a silent window is not evidence", label, w)
	}
	for i, sample := range samples {
		if sample.Err == "" && sample.busy() {
			t.Fatalf("%s: PHANTOM BUSY at sample %d/%d (%s): %s\nsampled tail:\n%s",
				label, i+1, len(samples), w, sample.Summary, breachDump(breach))
		}
	}
}

// assertNotBusyWithin asserts the not-busy fold within the window
// (the common propagation target of the failure/restore/restart arms).
func assertNotBusyWithin(ctx context.Context, t *testing.T, h HarnessHandle, s SessionRef, w Window, edge Edge, phase Phase, label string) TruthView {
	t.Helper()
	view, err := AwaitTruth(ctx, w, edge, phase, string(h.ID()),
		truthOf(ctx, h, s), func(v TruthView) bool { return v.NotBusy() })
	if err != nil {
		t.Fatalf("%s: %v", label, err)
	}
	assertOneBusyAnswer(t, view, label)
	if view.Busy {
		t.Fatalf("%s: the truth still reads busy after the window: %s (the IC-4 latched-busy shape)", label, view.Render())
	}
	return view
}

// assertFailureStaysTyped pins the failed phase's honesty arms at an
// edge: the failed turn stays FAILED-or-absent — never re-presented
// busy, never silently healed into a completed turn (B2 at the B3
// edge).
func assertFailureStaysTyped(ctx context.Context, t *testing.T, h HarnessHandle, s SessionRef, w Window, edge Edge, label string) {
	t.Helper()
	view, err := AwaitTruth(ctx, w, edge, PhaseFailed, string(h.ID()),
		truthOf(ctx, h, s),
		func(v TruthView) bool {
			if v.Absent || v.Status == abiStatusName(statusIdleABI) {
				return v.NotBusy() // honestly dead (absent) or the typed mark cleared by idle evidence
			}
			return v.NotBusy() && v.Status == abiStatusName(statusErrorABI)
		})
	if err != nil {
		t.Fatalf("%s: %v", label, err)
	}
	if view.Busy {
		t.Fatalf("%s: a typed-failed turn resurrected as BUSY across the edge: %s (the IC-4 wedge shape)", label, view.Render())
	}
	if !view.Absent && view.Status == abiStatusName(statusBusyABI) {
		t.Fatalf("%s: the failed turn's mark re-presented busy: %s", label, view.Render())
	}
}

// breachDump renders a breach's tail (the guards' failure context).
func breachDump(b *WindowBreach) string {
	var sb strings.Builder
	for _, s := range b.Samples {
		sb.WriteString(s.render() + "\n")
	}
	return sb.String()
}

// assertExactlyOnce is B1's exactly-once oracle at the edge: the
// prompt's transcript user entries count is exactly 1 (the #2222
// gap-4 / #2319 classes — a redelivery storm's six entries is the
// incident shape).
func assertExactlyOnce(ctx context.Context, t *testing.T, h HarnessHandle, s SessionRef, prompt, label string) {
	t.Helper()
	n, err := h.TranscriptEntries(ctx, s, prompt)
	if err != nil {
		t.Fatalf("%s: transcript read: %v (the durable witness must survive the edge — the witness.transcript_tail binding's arm)", label, err)
	}
	if n != 1 {
		t.Fatalf("%s: the prompt appears %d times in the transcript — EXACTLY ONCE is the edge's dedupe contract (the redelivery-storm class): %q", label, n, prompt)
	}
}

// assertTranscriptSurvives pins #1627's read-only contract at the
// restore edge: the transcript read WORKS after the edge (the durable
// witness survived) and holds the turn.
func assertTranscriptSurvives(ctx context.Context, t *testing.T, h HarnessHandle, s SessionRef, prompt, label string) {
	t.Helper()
	assertExactlyOnce(ctx, t, h, s, prompt, label)
}

// settleClean ends a cell's session honestly (the cleanup drive —
// cells leave settled sessions, never latched busy). The cell's own
// driven turn resolves FIRST, through the handle's settle path: the
// real harness plane serializes a session's turns through its inbox
// (the 2.x queue delivery), so a cleanup drive issued over the
// in-flight turn queues BEHIND it and its settle witness lands only
// after BOTH turns — the restore/busy class the 2026-12-18 live leg
// caught (the cleanup settle breached its window on the serialized
// queue). Resolve-then-drive is the harness-honest order on both
// planes: the fake's FinishHeldTurn is the same scripted settle its
// clean drive arms.
func settleClean(ctx context.Context, t *testing.T, h HarnessHandle, s SessionRef, prompt, label string) {
	t.Helper()
	if err := h.FinishHeldTurn(ctx, s); err != nil {
		t.Fatalf("%s: the held turn's resolve: %v", label, err)
	}
	if _, err := h.AwaitSettle(ctx, s, WindowSettlePropagate); err != nil {
		t.Fatalf("%s: the held turn's settle: %v", label, err)
	}
	if err := h.Drive(ctx, s, prompt); err != nil {
		t.Fatalf("%s: cleanup drive: %v", label, err)
	}
	if _, err := h.AwaitSettle(ctx, s, WindowSettlePropagate); err != nil {
		t.Fatalf("%s: cleanup settle: %v", label, err)
	}
}
