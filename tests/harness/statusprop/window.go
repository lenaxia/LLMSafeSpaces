// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package statusprop

import (
	"context"
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/lenaxia/llmsafespaces/cmd/workspace-agentd/sessionstate"
)

// window.go — B3's bounded-window assertion mechanics.
//
// "Bounds are part of the contract" (governance rule 6): every window
// a behavior promises is bounded and parameterized; a behavior without
// a bound is not testable. The windows below are the suite-owned
// parameterized constants for B3's propagation arms — each names the
// edge it bounds, each is env-overridable ONLY through the one scale
// knob (STATUSPROP_WINDOW_SCALE, reported in every breach dump so a
// scaled run can never pass silently as unscaled), and every await
// expires into a typed breach that names the window, the edge, and
// carries the partial truth dump (B0: the absence of a transition is
// itself the typed fact).
//
// The default bounds express B3's stated default — "≤ one
// authority/statusz interval + the settle gate's bound" — at the
// magnitudes the suite's compositions converge in; the REAL arms on a
// live pod scale via the knob, never by editing the contract constants.

// Window is one bounded propagation window.
type Window struct {
	// Name is the window's contract name (renders in every breach).
	Name string
	// Bound is the default bound (before the scale knob).
	Bound time.Duration
}

// String renders "name(bound)".
func (w Window) String() string { return fmt.Sprintf("%s(%s)", w.Name, w.effective()) }

// effective returns the bound after the scale knob.
func (w Window) effective() time.Duration {
	return scaleDuration(w.Bound, windowScale())
}

// The suite's windows (rule 6: contract-owned constants; the name is
// the vocabulary the breach messages cite).
var (
	// WindowSpawnAtRest bounds the spawn arm: a spawned session's truth
	// is idle-or-absent — never busy at spawn (the never-prompted
	// footprint is not turn activity).
	WindowSpawnAtRest = Window{"spawn.at_rest", 3 * time.Second}
	// WindowBusyPropagate bounds busy truth's propagation after a drive.
	WindowBusyPropagate = Window{"busy.propagate", 5 * time.Second}
	// WindowSettlePropagate bounds the settle gate's clear: idle truth
	// lands only against the settle witness, within the window.
	WindowSettlePropagate = Window{"settle.propagate", 5 * time.Second}
	// WindowFailureTyped bounds the typed failure's propagation (B2 at
	// the B3 edge: not-busy + typed, never silence).
	WindowFailureTyped = Window{"failure.typed", 5 * time.Second}
	// WindowDeathConvergence is the boot-epoch convergence bound: a
	// harness process death mid-turn converges idle-or-error within it,
	// NEVER latched busy (IC-4).
	WindowDeathConvergence = Window{"death.convergence", 10 * time.Second}
	// WindowReseed bounds the generation-change boundary (the upgrade
	// edge): reseed + busy reset + orphan fold complete within it.
	WindowReseed = Window{"upgrade.reseed", 5 * time.Second}
	// WindowClaim is the re-claim edge's window — DERIVED from the
	// authority's own lease clock (sessionstate.LeaseConvergenceBound):
	// one drive sweep's convergence, not a second dial.
	WindowClaim = Window{"claim.convergence", leaseBoundDefault()}
	// WindowReapFold bounds a released session's truth fold to
	// idle-or-absent (the reap arm; the phantom guard samples across
	// it).
	WindowReapFold = Window{"reap.fold", 5 * time.Second}
)

// leaseBoundDefault returns the authority's lease clock so
// WindowClaim derives from the owning machinery's constant (one
// convergence vocabulary — the suite never re-states the bound).
func leaseBoundDefault() time.Duration {
	return sessionstate.LeaseConvergenceBound
}

func scaleDuration(d time.Duration, scale float64) time.Duration {
	if scale <= 0 || scale == 1 {
		return d
	}
	scaled := time.Duration(float64(d) * scale)
	if scaled < time.Millisecond {
		scaled = time.Millisecond
	}
	return scaled
}

// windowScale reads the one scale knob (STATUSPROP_WINDOW_SCALE,
// default 1). A malformed value fails LOUD (a silently-defaulting
// scale knob would let a loosened run masquerade as the contract's
// bounds).
func windowScale() float64 {
	raw := strings.TrimSpace(os.Getenv("STATUSPROP_WINDOW_SCALE"))
	if raw == "" {
		return 1
	}
	v, err := strconv.ParseFloat(raw, 64)
	if err != nil || v <= 0 || math.IsNaN(v) || math.IsInf(v, 0) {
		panic(fmt.Sprintf("statusprop: STATUSPROP_WINDOW_SCALE=%q is malformed — a scale must be a positive finite number (loud, never a silent default)", raw))
	}
	return v
}

// TruthSample is one truth read's capture — what the breach dump
// carries (B0: the dump makes the absence diagnosable).
type TruthSample struct {
	At      time.Time
	T       time.Duration // elapsed since the await began
	Summary string        // the truth view's one-line render
	Err     string        // the read's error, if any
}

// busy reports the sample's busy answer (the phantom guard's read —
// a READ-ERROR sample is never busy evidence: the unreadable witness
// degrades conservatively, never idle-by-default and never busy).
func (s TruthSample) busy() bool {
	if s.Err != "" {
		return false
	}
	return strings.Contains(s.Summary, "busy=true")
}

// render renders the sample line.
func (s TruthSample) render() string {
	at := s.At.Format("15:04:05.000")
	if s.Err != "" {
		return fmt.Sprintf("%s +%s READ-ERROR %s", at, s.T.Truncate(time.Millisecond), s.Err)
	}
	return fmt.Sprintf("%s +%s %s", at, s.T.Truncate(time.Millisecond), s.Summary)
}

// AwaitTruth polls the truth surface until want holds or the window
// expires. On expiry it returns a *WindowBreach carrying the typed
// dump (the window, the last samples — the partial state B0 demands).
// The poll cadence is bounded (never a sleep-guess loop); the caller's
// ctx cancels the await (a canceled leg is not a breach).
func AwaitTruth(ctx context.Context, w Window, edge Edge, phase Phase, harness string, sample func() (TruthView, error), want func(TruthView) bool) (TruthView, error) {
	bound := w.effective()
	start := time.Now()
	cadence := bound / 20
	if cadence < 5*time.Millisecond {
		cadence = 5 * time.Millisecond
	}
	if cadence > 50*time.Millisecond {
		cadence = 50 * time.Millisecond
	}
	var last TruthView
	var lastErr error
	samples := make([]TruthSample, 0, 16)
	keep := func(v TruthView, err error) {
		s := TruthSample{At: time.Now(), T: time.Since(start)}
		if err != nil {
			s.Err = err.Error()
			lastErr = err
		} else {
			s.Summary = v.Render()
			last = v
		}
		samples = append(samples, s)
		if n := len(samples); n > 24 { // the dump keeps the tail — bounded, never unbounded memory
			samples = samples[n-24:]
		}
	}
	for {
		v, err := sample()
		keep(v, err)
		if err == nil && want(v) {
			return v, nil
		}
		if time.Since(start) >= bound {
			return last, &WindowBreach{
				Window:  w,
				Edge:    edge,
				Phase:   phase,
				Harness: harness,
				Elapsed: time.Since(start),
				Last:    last,
				LastErr: lastErr,
				Samples: samples,
				Scale:   windowScale(),
			}
		}
		select {
		case <-ctx.Done():
			return last, ctx.Err()
		case <-time.After(cadence):
		}
	}
}

// SampleWindow walks the truth across the WHOLE window — the phantom
// guard's sampler: every read is captured, the window always expires.
// It returns the samples plus the typed breach carrying them (the
// guard asserts over the samples); a canceled ctx returns the samples
// with a nil breach and the ctx error (the only legal non-breach).
func SampleWindow(ctx context.Context, w Window, sample func() (TruthView, error)) ([]TruthSample, *WindowBreach, error) {
	bound := w.effective()
	start := time.Now()
	cadence := bound / 20
	if cadence < 5*time.Millisecond {
		cadence = 5 * time.Millisecond
	}
	if cadence > 50*time.Millisecond {
		cadence = 50 * time.Millisecond
	}
	samples := make([]TruthSample, 0, 64)
	var last TruthView
	var lastErr error
	for {
		v, err := sample()
		s := TruthSample{At: time.Now(), T: time.Since(start)}
		if err != nil {
			s.Err = err.Error()
			lastErr = err
		} else {
			s.Summary = v.Render()
			last = v
		}
		samples = append(samples, s)
		if time.Since(start) >= bound {
			breach := &WindowBreach{
				Window:  w,
				Edge:    EdgeScript,
				Phase:   PhaseSettled,
				Harness: "window-sampler",
				Elapsed: time.Since(start),
				Last:    last,
				LastErr: lastErr,
				Samples: samples,
				Scale:   windowScale(),
			}
			return samples, breach, nil
		}
		select {
		case <-ctx.Done():
			return samples, nil, ctx.Err()
		case <-time.After(cadence):
		}
	}
}

// WindowBreach is the typed expiration of one bounded window — the
// IC-4-class red: the transition never propagated within its bound.
// Its message IS the diagnostic dump (the window, the edge, the
// harness, the scale, the sampled truth tail).
type WindowBreach struct {
	Window  Window
	Edge    Edge
	Phase   Phase
	Harness string
	Elapsed time.Duration
	Last    TruthView
	LastErr error
	Samples []TruthSample
	Scale   float64
}

// Error renders the breach as the loud dump (the test failure text).
func (b *WindowBreach) Error() string {
	var sb strings.Builder
	scaleNote := ""
	if b.Scale != 1 {
		scaleNote = fmt.Sprintf(" [STATUSPROP_WINDOW_SCALE=%g — the run's scaled bound]", b.Scale)
	}
	fmt.Fprintf(&sb, "WINDOW BREACH: %s%s — %s truth never propagated on harness %q within %s (elapsed %s)\n",
		b.Window.Name, scaleNote, b.Phase, b.Harness, b.Window.effective(), b.Elapsed.Truncate(time.Millisecond))
	if b.LastErr != nil {
		fmt.Fprintf(&sb, "  last read error: %v\n", b.LastErr)
	}
	fmt.Fprintf(&sb, "  last truth: %s\n", b.Last.Render())
	fmt.Fprintf(&sb, "  sampled tail (%d):\n", len(b.Samples))
	for _, s := range b.Samples {
		fmt.Fprintf(&sb, "    %s\n", s.render())
	}
	fmt.Fprintf(&sb, "  partial state: the truth surface's own dump follows in the failure output (the driver's ledger)")
	return sb.String()
}

// TruthView is the harness-blind platform truth record — what the
// driver reads and asserts. It is the projection's shape (Status, Busy
// and the components that say WHY — the #1574 discipline), plus the
// record-vs-alive markers B3's rule needs.
type TruthView struct {
	// SessionID is the truth surface's session identity.
	SessionID string
	// Status is the folded status (rendered short — e.g. "BUSY").
	Status string
	// Busy is the derived busy answer.
	Busy bool
	// Streaming / InFlightParts / QueueDepth are the busy components
	// (the why — D9's one-answer discipline reads all of them).
	Streaming     bool
	InFlightParts int
	QueueDepth    int
	// Absent marks idle-or-ABSENT truth: the session is absent from the
	// truth surface (a reaped/released footprint's fold target).
	Absent bool
	// TurnCount is the truth surface's busy→idle edge count (the chain
	// ledger); -1 when the surface cannot count (the driver then relies
	// on its own drive ledger).
	TurnCount int
	// Detail carries the surface's raw dump fragment for breaches.
	Detail string
}

// Render renders the one-line truth summary (the sample/dump format).
func (v TruthView) Render() string {
	if v.Absent {
		return fmt.Sprintf("session=%s ABSENT", v.SessionID)
	}
	return fmt.Sprintf("session=%s status=%s busy=%t streaming=%t in_flight=%d queue=%d turns=%d",
		v.SessionID, v.Status, v.Busy, v.Streaming, v.InFlightParts, v.QueueDepth, v.TurnCount)
}

// NotBusy reports the view's not-busy answer (absent counts — idle-or-
// absent is the fold's not-busy target).
func (v TruthView) NotBusy() bool { return v.Absent || !v.Busy }

// IdleOrAbsent reports the view's idle-or-absent answer.
func (v TruthView) IdleOrAbsent() bool {
	return v.Absent || v.Status == abiStatusName(statusIdleABI)
}
