// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

import (
	"testing"
	"time"

	"github.com/lenaxia/llmsafespaces/api/internal/config"
	"github.com/lenaxia/llmsafespaces/api/internal/handlers"
)

// TestBoardAutomationWiring_1698 mirrors the #407 PodAutomationHandler
// logger guard: app.go constructs the board engine behind cfg.Board and
// installs it on the automation handler via SetBoardService — the
// constructor/building-block contract the wiring depends on (a silently
// nil board service would drop the board routes and the agentd
// board_* tools would 404: the named failure class from the rename
// wiring).
func TestBoardAutomationWiring_1698(t *testing.T) {
	h := handlers.NewPodAutomationHandlerFromClientset(nil, nil, nil, nil, "ns")
	if h.HasBoard() {
		t.Fatalf("freshly-constructed PodAutomationHandler must not carry a board service before SetBoardService")
	}
	// The route gate keys on HasBoard: constructing without installing is
	// the inert (routes-absent) state, not a panic — dark-run safe.
}

// TestBoardEngineConfig_DeadClaimGraceWired (#2124 review r2): the
// deploy surface must reach the ENGINE, not stop at the Config
// struct. The env→struct leg is pinned in config's
// TestBoardEnvOverrides_R6 (LLMSAFESPACES_BOARD_DEADCLAIMGRACESECONDS
// =450); this pin holds the one production mapping site —
// boardEngineConfigOf, app.go's board wiring — so the knob an
// operator tunes actually arms the dead-claim escape and the
// spawn-death scan (the r2 finding: a documented knob riding the
// engine default is a no-op surface). The quiet-threshold wake's
// cadence (LLMSAFESPACES_BOARD_QUIETWAKESECONDS, the 2026-12-16
// starvation leg) rides the same pin with its OWN mapping contract:
// 900→15m, and an explicit zero/negative maps to the DISABLE posture
// (-1s) — never the engine's default clamp, because the loader
// defaults the knob to 900 so a zero here can only be deliberate.
func TestBoardEngineConfig_DeadClaimGraceWired(t *testing.T) {
	cfg := &config.Config{}
	cfg.Board.DeadClaimGraceSeconds = 450
	if got := boardEngineConfigOf(cfg).DeadClaimGrace; got != 450*time.Second {
		t.Fatalf("the deploy knob must reach the engine: DeadClaimGrace=%v", got)
	}
	// Zero passes through untouched — the engine's own <=0 clamp
	// (deadClaimGraceOrDefault → 5m) owns the unset posture, pinned
	// in pkg/board.
	cfg.Board.DeadClaimGraceSeconds = 0
	if got := boardEngineConfigOf(cfg).DeadClaimGrace; got != 0 {
		t.Fatalf("zero must pass through to the engine's default clamp: %v", got)
	}
	// The quiet-wake knob's mapping legs (the review round's pin): the
	// 900→15m production mapping, then the disable postures.
	cfg.Board.QuietWakeSeconds = 900
	if got := boardEngineConfigOf(cfg).QuietWakeThreshold; got != 900*time.Second {
		t.Fatalf("the deploy knob must reach the engine (900s = 15m): QuietWakeThreshold=%v", got)
	}
	cfg.Board.QuietWakeSeconds = 0
	if got := boardEngineConfigOf(cfg).QuietWakeThreshold; got != -time.Second {
		t.Fatalf("an explicit zero maps to the DISABLE posture, not the engine default: QuietWakeThreshold=%v", got)
	}
	cfg.Board.QuietWakeSeconds = -5
	if got := boardEngineConfigOf(cfg).QuietWakeThreshold; got != -time.Second {
		t.Fatalf("a negative maps to the DISABLE posture: QuietWakeThreshold=%v", got)
	}
}

// TestBoardEngineConfig_ResumeReconcileGraceWired (#2402 review r1):
// the resume-time lease reconcile's evidence grace must reach the
// ENGINE through the ONE production construction site, or the
// lease→session→claim-token chain reconcile ships permanently
// disabled in exactly the deployment that starved (the 2026-12-15
// incident) while the integration pins — which arm the grace by hand
// — still pass. The env→struct leg is pinned in config's
// TestBoardEnvOverrides_R6 (LLMSAFESPACES_BOARD_RESUMERECONCILEGRACESECONDS);
// this pin holds the struct→engine leg (the DeadClaimGraceWired
// precedent) AND the production literal: the loader default arms 300s
// (5m — the phantom-reap bound), pinned in config's defaults.
func TestBoardEngineConfig_ResumeReconcileGraceWired(t *testing.T) {
	cfg := &config.Config{}
	cfg.Board.ResumeReconcileGraceSeconds = 900
	if got := boardEngineConfigOf(cfg).ResumeReconcileGrace; got != 900*time.Second {
		t.Fatalf("the deploy knob must reach the engine: ResumeReconcileGrace=%v", got)
	}
	// Zero passes through untouched — the engine's <=0 DISABLES the
	// arm entirely (the born-red control, pinned in pkg/board); the
	// disabled posture must stay reachable from hand-built configs.
	cfg.Board.ResumeReconcileGraceSeconds = 0
	if got := boardEngineConfigOf(cfg).ResumeReconcileGrace; got != 0 {
		t.Fatalf("zero must pass through to the engine's disabled posture: %v", got)
	}
}
