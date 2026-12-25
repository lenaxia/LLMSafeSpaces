// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package statusprop

// concurrent.go — the charter's SIXTH lifecycle edge: concurrent
// sessions (the charter's edge list — spawn, restore, restart,
// re-claim, upgrade, concurrent sessions — the first five are the
// matrix's cells; the sixth is this leg). TWO live sessions on ONE
// harness at the same time: each session's truth row must answer its
// OWN phase — never the other's.
//
// The pinned incident class: the 2026-12-14 pod-wide delivery ledger's
// cross-session pollution (a delivery-addressed ledger keyed pod-wide
// replayed one session's rows into another session's fold — the
// ssereconnect suite's "constant entry id replayed a FAILED row" is
// the same class at the delivery plane; this leg pins it at the TRUTH
// plane, where the pollution actually reddens: a busy answer that
// belongs to session A appearing on session B's projection).
//
// The legs (harness-blind — the ONE implementation over the handle,
// tier-1 over the fake, tier-2/3 over the registry-built real handle;
// no capability flag gates it: concurrent sessions are UNIVERSAL at
// the interface, every registered harness drives per-session truth
// rows keyed by Spawn's SessionRef):
//
//	spawn ×2      — BOTH rows at rest (never busy at spawn, per
//	                session, not just per harness).
//	both-live     — two turns in flight AT THE SAME TIME: both rows
//	                read busy at one sampled point, each for its OWN
//	                session (the fold kept them separate — a collapsed
//	                ledger bleeds one session's deltas into the other's
//	                row).
//	cross-phase   — A settled at rest while B's turn is live: B's live
//	                activity must NEVER manufacture busy truth on A's
//	                row (the phantom-busy class across sessions), and
//	                one sampled point carries B busy + A not-busy —
//	                each row answering its own phase SIMULTANEOUSLY.
//	both-settled  — both rows at rest together (no row holds the
//	                other's busy).
//	ledger        — the per-session turn ledger counts its OWN
//	                session's drives only, where the surface can count.
//	transcript    — the exactly-once oracle PER SESSION and ZERO
//	                cross-session entries (A's transcript never carries
//	                B's prompts and vice versa — the pod-wide-ledger
//	                replay class's durable witness).
//	release ×2    — both sessions release: no phantom busy across the
//	                fold window on EITHER row (the ledger-pollution
//	                class's post-edge arm).
//
// Every await is window-bounded (the same contract-owned windows the
// matrix cells use); a breach fails LOUD with the pair's sampled tail.

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

// awaitPair polls BOTH sessions' truths back-to-back (one pair per
// cadence tick — the same bounded cadence discipline AwaitTruth uses)
// until want(vA, vB) holds or the window expires. Every sampled pair
// crosses the UNIVERSAL per-pair invariants first:
//
//   - the D9 one-answer discipline on each non-absent view
//     (assertOneBusyAnswer — busy ⇔ the components say why),
//   - the identity rule: each view names ITS OWN session (a truth row
//     answering under another session's identity IS the bleed shape),
//   - the caller's invariant (when non-nil) — e.g. the cross-phase
//     leg's "A stays not-busy at EVERY sampled pair".
//
// An invariant violation returns immediately (a violated invariant is
// the defect, not a pending transition — waiting cannot fix it); only
// the want is window-eligible. On expiry it returns a *pairBreach
// carrying BOTH rows' sampled tail.
func awaitPair(ctx context.Context, t *testing.T, h HarnessHandle, w Window, edge Edge, label string,
	sA, sB SessionRef, want func(vA, vB TruthView) bool, invariant func(vA, vB TruthView) bool) (TruthView, TruthView, error) {
	t.Helper()
	sampleA := truthOf(ctx, h, sA)
	sampleB := truthOf(ctx, h, sB)
	bound := w.effective()
	start := time.Now()
	cadence := bound / 20
	if cadence < 5*time.Millisecond {
		cadence = 5 * time.Millisecond
	}
	if cadence > 50*time.Millisecond {
		cadence = 50 * time.Millisecond
	}
	var tail []string
	for {
		vA, errA := sampleA()
		vB, errB := sampleB()
		// The universal invariants (immediate, never window-eligible).
		if errA == nil && errB == nil {
			if vA.SessionID != sA.ID {
				return vA, vB, fmt.Errorf("%s: session A's truth row answers under %q — the cross-session bleed shape itself (expected %q)",
					label, vA.SessionID, sA.ID)
			}
			if vB.SessionID != sB.ID {
				return vA, vB, fmt.Errorf("%s: session B's truth row answers under %q — the cross-session bleed shape itself (expected %q)",
					label, vB.SessionID, sB.ID)
			}
			assertOneBusyAnswer(t, vA, label+"/A")
			assertOneBusyAnswer(t, vB, label+"/B")
			if invariant != nil && !invariant(vA, vB) {
				return vA, vB, fmt.Errorf("%s: the cross-row invariant broke at a sampled pair — A[%s] B[%s] (the defect is live NOW, not pending)",
					label, vA.Render(), vB.Render())
			}
		}
		if errA == nil && errB == nil && want(vA, vB) {
			return vA, vB, nil
		}
		line := fmt.Sprintf("A[%s] err=%v | B[%s] err=%v", vA.Render(), errA, vB.Render(), errB)
		tail = append(tail, line)
		if n := len(tail); n > 24 { // the dump keeps the tail — bounded
			tail = tail[n-24:]
		}
		if time.Since(start) >= bound {
			return vA, vB, &pairBreach{
				window:  w,
				edge:    edge,
				harness: string(h.ID()),
				label:   label,
				elapsed: time.Since(start),
				tail:    tail,
				scale:   windowScale(),
			}
		}
		select {
		case <-ctx.Done():
			return vA, vB, ctx.Err()
		case <-time.After(cadence):
		}
	}
}

// pairBreach is the pair sampler's typed expiration — the two-row
// variant of WindowBreach (both rows' tails ride the dump).
type pairBreach struct {
	window  Window
	edge    Edge
	harness string
	label   string
	elapsed time.Duration
	tail    []string
	scale   float64
}

func (b *pairBreach) Error() string {
	var sb strings.Builder
	scaleNote := ""
	if b.scale != 1 {
		scaleNote = fmt.Sprintf(" [STATUSPROP_WINDOW_SCALE=%g — the run's scaled bound]", b.scale)
	}
	fmt.Fprintf(&sb, "PAIR WINDOW BREACH: %s%s — the %s truth never held on harness %q within %s (elapsed %s)\n",
		b.window.Name, scaleNote, b.edge, b.harness, b.window.effective(), b.elapsed.Truncate(time.Millisecond))
	fmt.Fprintf(&sb, "  sampled pair tail (%d):\n", len(b.tail))
	for _, l := range b.tail {
		fmt.Fprintf(&sb, "    %s\n", l)
	}
	return sb.String()
}

// cellConcurrentIsolation runs the concurrent-sessions edge's arms
// (the charter's sixth lifecycle edge). Returns the leg's note; every
// failure is a typed error carrying the leg's label (the caller's
// t.Fatalf IS the loud dump).
func cellConcurrentIsolation(ctx context.Context, t *testing.T, h HarnessHandle) (string, error) {
	t.Helper()
	tag := "statusprop concurrent[" + string(h.ID()) + "]"
	promptA := drivePrompt(tag + " session A turn")
	promptB := drivePrompt(tag + " session B turn")
	promptB2 := drivePrompt(tag + " session B turn (cross-phase leg)")

	// --- spawn ×2: BOTH rows at rest (the spawn arm holds per
	// session, not just per harness). ---
	sA, err := h.Spawn(ctx)
	if err != nil {
		return "", fmt.Errorf("%s spawn A: %w", tag, err)
	}
	sB, err := h.Spawn(ctx)
	if err != nil {
		return "", fmt.Errorf("%s spawn B: %w", tag, err)
	}
	assertSpawnAtRest(ctx, t, h, sA)
	assertSpawnAtRest(ctx, t, h, sB)

	// --- both-live: two turns in flight AT THE SAME TIME; the fold
	// kept them separate (each row busy for its OWN session). ---
	if err := h.HoldTurn(ctx, sA, promptA); err != nil {
		return "", fmt.Errorf("%s both-live: hold A: %w", tag, err)
	}
	if err := h.HoldTurn(ctx, sB, promptB); err != nil {
		return "", fmt.Errorf("%s both-live: hold B: %w", tag, err)
	}
	if _, _, err := awaitPair(ctx, t, h, WindowBusyPropagate, EdgeConcurrent, tag+"/both-live", sA, sB,
		func(vA, vB TruthView) bool { return vA.Busy && vB.Busy }, nil); err != nil {
		return "", fmt.Errorf("%s both-live: %w", tag, err)
	}

	// Settle both (the held turns resolve honestly; the settle witness
	// is the DECLARED binding's — never a silence).
	if err := h.FinishHeldTurn(ctx, sA); err != nil {
		return "", fmt.Errorf("%s settle A: %w", tag, err)
	}
	if err := h.FinishHeldTurn(ctx, sB); err != nil {
		return "", fmt.Errorf("%s settle B: %w", tag, err)
	}
	if _, err := h.AwaitSettle(ctx, sA, WindowSettlePropagate); err != nil {
		return "", fmt.Errorf("%s settle A: %w", tag, err)
	}
	if _, err := h.AwaitSettle(ctx, sB, WindowSettlePropagate); err != nil {
		return "", fmt.Errorf("%s settle B: %w", tag, err)
	}

	// --- cross-phase: A settled at rest while B's turn is live. The
	// invariant arm: vA.NotBusy at EVERY sampled pair (B's live
	// activity never manufactures busy truth on A's row — the
	// phantom-busy class across sessions). The existence arm: one
	// sampled point carries B busy + A not-busy — each row answering
	// its own phase SIMULTANEOUSLY. ---
	if err := h.HoldTurn(ctx, sB, promptB2); err != nil {
		return "", fmt.Errorf("%s cross-phase: hold B: %w", tag, err)
	}
	if _, _, err := awaitPair(ctx, t, h, WindowBusyPropagate, EdgeConcurrent, tag+"/cross-phase", sA, sB,
		func(vA, vB TruthView) bool { return vB.Busy && vA.NotBusy() },
		func(vA, vB TruthView) bool { return vA.NotBusy() }); err != nil {
		return "", fmt.Errorf("%s cross-phase: %w", tag, err)
	}
	if err := h.FinishHeldTurn(ctx, sB); err != nil {
		return "", fmt.Errorf("%s cross-phase: settle B: %w", tag, err)
	}
	if _, err := h.AwaitSettle(ctx, sB, WindowSettlePropagate); err != nil {
		return "", fmt.Errorf("%s cross-phase: settle B: %w", tag, err)
	}

	// --- both-settled: both rows at rest together. ---
	if _, _, err := awaitPair(ctx, t, h, WindowSettlePropagate, EdgeConcurrent, tag+"/both-settled", sA, sB,
		func(vA, vB TruthView) bool { return vA.NotBusy() && vB.NotBusy() }, nil); err != nil {
		return "", fmt.Errorf("%s both-settled: %w", tag, err)
	}

	// --- ledger: the per-session turn ledger counts its OWN session's
	// drives only, where the surface can count (the fake's turnSeq;
	// the real plane's -1 is the documented uncountable — the driver
	// relies on its own drive ledger there). ---
	vA, err := h.Truth(ctx, sA)
	if err != nil {
		return "", fmt.Errorf("%s ledger: read A: %w", tag, err)
	}
	vB, err := h.Truth(ctx, sB)
	if err != nil {
		return "", fmt.Errorf("%s ledger: read B: %w", tag, err)
	}
	if vA.TurnCount >= 0 && vA.TurnCount != 1 {
		return "", fmt.Errorf("%s ledger: session A's turn ledger reads %d, want 1 (one drive, one settle — the per-session chain ledger is A's OWN)", tag, vA.TurnCount)
	}
	if vB.TurnCount >= 0 && vB.TurnCount != 2 {
		return "", fmt.Errorf("%s ledger: session B's turn ledger reads %d, want 2 (B drove twice; the ledger is B's OWN — A's turn never landed in it)", tag, vB.TurnCount)
	}

	// --- transcript: the exactly-once oracle PER SESSION and ZERO
	// cross-session entries (A's transcript never carries B's prompts
	// and vice versa — the pod-wide delivery ledger's replay class's
	// durable witness). ---
	counts := []struct {
		label string
		got   int
		want  int
	}{
		{"A carries its own prompt exactly once", countEntries(ctx, t, h, sA, promptA, tag), 1},
		{"A carries B's first prompt ZERO times", countEntries(ctx, t, h, sA, promptB, tag), 0},
		{"A carries B's second prompt ZERO times", countEntries(ctx, t, h, sA, promptB2, tag), 0},
		{"B carries its own first prompt exactly once", countEntries(ctx, t, h, sB, promptB, tag), 1},
		{"B carries its own second prompt exactly once", countEntries(ctx, t, h, sB, promptB2, tag), 1},
		{"B carries A's prompt ZERO times", countEntries(ctx, t, h, sB, promptA, tag), 0},
	}
	for _, c := range counts {
		if c.got != c.want {
			return "", fmt.Errorf("%s transcript: %s — got %d, want %d (the cross-session replay class reddens here)", tag, c.label, c.got, c.want)
		}
	}

	// --- release ×2: no phantom busy across the fold window on EITHER
	// row (the ledger-pollution class's post-edge arm; the release is
	// non-destructive — the transcripts survive). ---
	if err := h.Release(ctx, sA); err != nil {
		return "", fmt.Errorf("%s release A: %w", tag, err)
	}
	if err := h.Release(ctx, sB); err != nil {
		return "", fmt.Errorf("%s release B: %w", tag, err)
	}
	assertNeverBusyAcrossWindow(ctx, t, h, sA, WindowReapFold, tag+"/release-A")
	assertNeverBusyAcrossWindow(ctx, t, h, sB, WindowReapFold, tag+"/release-B")

	return "both rows answered their own phase at every sampled point; transcripts exactly-once per session with zero cross-session entries; no phantom busy post-release on either row", nil
}

// countEntries reads one session's transcript count (the oracle's
// read; a read error is loud — a silent zero would LOOK like a pass).
func countEntries(ctx context.Context, t *testing.T, h HarnessHandle, s SessionRef, prompt, tag string) int {
	t.Helper()
	n, err := h.TranscriptEntries(ctx, s, prompt)
	if err != nil {
		t.Fatalf("%s transcript: the count read failed: %v", tag, err)
	}
	return n
}
