// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package board_test

// truth_plane_health_pin_test.go — the truth-plane health surface's
// loudness pin (the reviewer's round-5 finding: the health-surface
// probe's failure must never degrade to a silent zero payload — the
// storm's blindness class). The targeted break: the session_presence
// table RENAMED while the health's earlier queries (the leases, the
// index) succeed — the truth-plane's probe FAILS SPECIFICALLY (the
// table absent) and the health's snapshot lands with UnknownFresh=0
// and Recovering=false — never a fabricated state, never a silent
// swallow. TWO assertions, one per half of the contract:
//
//   LOUD — the probe's failure is LOGGED (the slog warning carries the
//   workspaceID): deleting reads.go's slog.Warn fails this pin (the
//   round-17 mutation — a silent false zero on exactly the visibility
//   surface built to end the storm's blindness can return undetected).
//
//   HONEST — the health call still SUCCEEDS (the probe failure is
//   swallowed into honest zeros, never propagated as a snapshot
//   failure) and the line carries UnknownFresh=0 / Recovering=false.
//
// The RENAME (not DROP): a dropped table cannot be faithfully
// recreated by a hand-rolled DDL — the PK the production upsert's
// ON CONFLICT targets, the CHECK constraints, the FK, and the 000063
// nudge_reaction_seq column would silently vanish and corrupt EVERY
// later pin in the suite (the SQLSTATE 42P10 class this pin's first
// landing shipped to CI). The rename is reversible: the cleanup
// renames back and the schema is byte-identical, guaranteed.

import (
	"context"
	"log/slog"
	"strings"
	"sync"

	"github.com/stretchr/testify/require"
)

// truthPlaneCaptureHandler captures the default slog records — the
// loudness pin's instrument (a log nothing asserts is the storm's
// class: the warn is the ONLY signal the operator gets while the
// drain visibility is blind).
type truthPlaneCaptureHandler struct {
	mu      sync.Mutex
	records []slog.Record
}

func (h *truthPlaneCaptureHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h *truthPlaneCaptureHandler) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.records = append(h.records, r)
	return nil
}
func (h *truthPlaneCaptureHandler) WithAttrs(attrs []slog.Attr) slog.Handler { return h }
func (h *truthPlaneCaptureHandler) WithGroup(name string) slog.Handler       { return h }

func (h *truthPlaneCaptureHandler) contains(substr string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, r := range h.records {
		if strings.Contains(r.Message, substr) {
			return true
		}
	}
	return false
}

// hasAttr reports whether any captured record carries attr key == value
// (the warn's workspaceID — the operator's pointer to WHICH health
// surface went blind; a warn without it is half-blind itself).
func (h *truthPlaneCaptureHandler) hasAttr(key, value string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, r := range h.records {
		found := false
		r.Attrs(func(a slog.Attr) bool {
			if a.Key == key && a.Value.String() == value {
				found = true
				return false
			}
			return true
		})
		if found {
			return true
		}
	}
	return false
}

func (s *BoardSuite) TestBoardHealth_TruthPlaneProbeFailureIsLoud() {
	ctx := context.Background()
	ws := s.seedWorkspace()

	// The targeted break: the probe's table RENAMED away — the health's
	// earlier queries (the leases, the cooldowns, the slots — none
	// touch session_presence) succeed, the truth-plane's probe fails
	// (the relation is absent). Reversible by construction: the cleanup
	// restores the original name and with it the untouched schema.
	_, renameErr := s.pool.Exec(ctx, `ALTER TABLE session_presence RENAME TO session_presence_pinned`)
	require.NoError(s.T(), renameErr)
	s.T().Cleanup(func() {
		_, _ = s.pool.Exec(context.Background(),
			`ALTER TABLE IF EXISTS session_presence_pinned RENAME TO session_presence`)
	})

	// The loudness capture: the default slog handler swapped for the
	// capturing one around the health call (the warn fires on the
	// package-level slog.Warn — the stdlib default, redirected here).
	capture := &truthPlaneCaptureHandler{}
	prevDefault := slog.Default()
	slog.SetDefault(slog.New(capture))
	s.T().Cleanup(func() { slog.SetDefault(prevDefault) })

	// The health call: the FUNCTIONAL assertion — the health call
	// SUCCEEDS (the probe failure is swallowed into honest zeros — the
	// line lands, the snapshot never fails for telemetry), and the line
	// carries the honest shape.
	health, healthErr := s.svc.BoardHealthInWorkspace(ctx, ws)
	require.NoError(s.T(), healthErr,
		"the health call succeeds — the probe failure is swallowed into honest zeros, never propagated as a snapshot failure")
	require.NotNil(s.T(), health, "the health snapshot lands")
	require.NotNil(s.T(), health.TruthPlane, "the truth_plane line lands even on the probe failure")

	// THE LOUD HALF: the probe's failure is LOGGED with the workspace
	// pointer. Born-RED: deleting reads.go's slog.Warn keeps every
	// functional assertion green while the operator's only signal
	// vanishes (the storm's blindness class).
	require.True(s.T(), capture.contains("the truth-plane drain probe failed"),
		"the probe's failure is LOGGED (the loud path) — a swallowed failure is the storm's own silence class")
	require.True(s.T(), capture.hasAttr("workspaceID", ws),
		"the warn carries the workspaceID — the operator's pointer to WHICH health surface went blind")

	// THE HONEST HALF: UnknownFresh=0 (the honest zero — the probe
	// couldn't answer, so the count is unknown, never fabricated) and
	// Recovering=false (the drain's state is unknown, never a
	// fabricated recovery claim). The D9 vocabulary's honest-unknown
	// arm applied to the truth plane: an UNREADABLE witness degrades
	// conservatively (never idle-by-default, never busy-by-default).
	require.Equal(s.T(), 0, health.TruthPlane.UnknownFresh,
		"the failed probe reports UnknownFresh=0 — the honest zero, never a fabricated count")
	require.False(s.T(), health.TruthPlane.Recovering,
		"the failed probe reports Recovering=false — the drain's state is unknown, never a fabricated recovery claim")
}
