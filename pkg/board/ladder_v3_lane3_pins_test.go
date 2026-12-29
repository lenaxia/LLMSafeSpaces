// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

// ladder_v3_lane3_pins_test.go — design 0073 lane 3's born-red
// end-to-end pins (the demotions + cleanup): the two acceptance
// criteria that need the STORE —
//
//   - AC1 (#2132 verbatim, the v2 leg): a stale busy map renewing an
//     idle worker fails — the published authority IDLE row vetoes the
//     belt, the row takes the honest first-lapse nudge, no renewal
//     event lands, and the advisory-vs-published disagreement ALERTS
//     (presence_inconsistent, the §2/§8.4 triangulation duty);
//   - AC2 (F8, red-team + the #2151 review's amendment 1): the
//     v3-on/publisher-off skew cannot reach the mid-tool false-wedge —
//     the in-sweep channel-down freeze owns the stale-channel branch
//     (the lane-2 coverage-gate pin, re-pinned above);
//   - the busy BELT's soak posture, end to end (the loud, capped
//     busy_belt deferral — the demoted 2026-10-29 busy-gate);
//   - the board_health presence-channel age line (§3.2: a dead
//     evidence channel must be readable on a surface a human reads).
//
// The hub-deletion posture (AC3) is pinned app-side
// (board_liveness_test.go and friends — the production source answers
// no movement/ordinal fact) and by the surviving suite green.
package board_test

import (
	"context"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// v2Recon builds the suite's flag-OFF (v2) reconciler with the nudge
// seam and the given observation source — lane 3's v2 graph.
func (s *BoardSuite) v2Recon(nudger *fakeNudger, lives board.AssigneeLivenessSource) *board.Reconciler {
	return board.NewReconciler(s.pool, s.cfg,
		board.WithNudgeSender(nudger.Send),
		board.WithLivenessSource(lives))
}

// TestPin_Lane3_2132_StaleBusyMapRenewsNothing_PublishedIdleWins —
// AC1's v2 leg, the incident verbatim: the derived busy map is
// latched-true (the worker settled long ago; the map never cleared —
// #2132's engine), while the publisher's authority row says IDLE.
// The map renews NOTHING: the belt is vetoed by the published truth,
// the row takes the honest FIRST-LAPSE NUDGE (the same path a clean
// park takes), no busy renewal event lands, busy_renews never counts,
// and the disagreement is LOUD (board_presence_inconsistent_total).
func (s *BoardSuite) TestPin_Lane3_2132_StaleBusyMapRenewsNothing_PublishedIdleWins() {
	ws, taskID, assignee, _ := s.claimForV3("lane3-2132")
	// The published truth: the session SETTLED (idle, fresh, authority).
	s.seedPresence(ws, assignee, board.PresenceStateIdle, 0)
	// The stale-latched busy map (the #2132 engine).
	lives := &fakeLiveness{}
	lives.set(assignee, board.AssigneeObservation{Observed: true, Exists: true, Busy: true})
	nudger := &fakeNudger{}
	recon := s.v2Recon(nudger, lives)

	before := testutil.ToFloat64(board.PresenceInconsistent().WithLabelValues("busy_vs_idle"))
	s.expireLease(taskID)
	s.v3Sweep(recon)

	// The honest first lapse: NUDGED, not renewed, not deferred.
	s.Equal(1, nudger.count(), "the idle-published row is nudged at its first lapse — exactly as a clean park (no silent 90+min hold)")
	s.Equal(board.StageInProgress, s.reloadTask(taskID).Stage, "the claim is challenged, never wedged on first lapse")
	for _, e := range s.boardEventsOf(taskID) {
		s.NotEqual("renew", e.Action, "#2132 BORN-RED: the stale busy map renewed NOTHING (no renewal event exists)")
		s.NotEqual("defer", e.Action, "the belt was vetoed by the published idle row (no busy_belt deferral exists)")
	}
	var busyRenews int
	s.Require().NoError(s.pool.QueryRow(context.Background(),
		`SELECT busy_renews FROM tasks WHERE id=$1`, taskID).Scan(&busyRenews))
	s.Zero(busyRenews, "the busy cap's counter never moved")

	// The triangulation duty (§2/§8.4): the disagreement is LOUD.
	s.Equal(before+1, testutil.ToFloat64(board.PresenceInconsistent().WithLabelValues("busy_vs_idle")),
		"the busy-map-vs-idle-row disagreement alerted presence_inconsistent (diagnostics only)")
}

// TestPin_Lane3_V2BusyBeltDefers_LoudCappedAndBounded — the soak
// posture end to end (§4 busy row's F8 rollout note): a busy map's
// say on a row with NO published truth holds the claim as the
// busy_belt DEFERRAL — the R4-shaped freeze write (renew-in-place,
// source=busy_belt in the audit trail, the nudge slot SURVIVES, no
// sentinel spent) — and the cap bounds it: after boardBusyRenewCap
// consecutive busy-only deferrals the quiet arms own the row (the
// latched-true-forever bound, #2040's secondary).
func (s *BoardSuite) TestPin_Lane3_V2BusyBeltDefers_LoudCappedAndBounded() {
	ws, taskID, assignee, _ := s.claimForV3("lane3-belt")
	_ = ws
	// NO presence row: the map is the only input (the publisher's
	// blind spot — the belt's coverage).
	lives := &fakeLiveness{}
	lives.set(assignee, board.AssigneeObservation{Observed: true, Exists: true, Busy: true})
	nudger := &fakeNudger{}
	recon := s.v2Recon(nudger, lives)

	// Cap−1 deferrals: the belt holds the row, loudly. (The loop bound
	// is boardBusyRenewCap — 3, unexported; the literal is the pin's
	// own documentation of the bound it asserts.)
	const busyCap = 3
	for round := 1; round <= busyCap; round++ {
		s.expireLease(taskID)
		s.v3Sweep(recon)
		s.Equal(board.StageInProgress, s.reloadTask(taskID).Stage,
			"round %d: the mid-tool worker is held by the belt — alive, never wedged", round)
		s.hasEventWith(taskID, "defer", `"source": "busy_belt"`)
		var busyRenews int
		s.Require().NoError(s.pool.QueryRow(context.Background(),
			`SELECT busy_renews FROM tasks WHERE id=$1`, taskID).Scan(&busyRenews))
		s.Equal(round, busyRenews, "round %d: the belt deferral counts busy_renews (the cap's input)", round)
	}
	s.Zero(nudger.count(), "the belt defers without spending a sentinel (the slot survives)")

	// Past the cap: the quiet arms own the row — the nudge lands.
	s.expireLease(taskID)
	s.v3Sweep(recon)
	s.Equal(1, nudger.count(), "past boardBusyRenewCap the quiet arms own the row (the latched-true bound)")
	s.Equal(board.StageInProgress, s.reloadTask(taskID).Stage, "challenged, not wedged")
}

// TestPin_Lane3_PresenceChannelHealthLine — board_health's NEW
// presence-channel age line (§3.2, the #2100 lesson on the new
// evidence channel): a claims-carrying workspace's channel row is
// rendered with its AGE and staleness verdict; a workspace with no
// row counts never_published (the flag-off shape — reported, never
// itself a degraded verdict).
func (s *BoardSuite) TestPin_Lane3_PresenceChannelHealthLine() {
	ws, taskID, assignee, _ := s.claimForV3("lane3-health")
	_ = taskID
	_ = assignee
	svc := board.NewService(s.pool, s.cfg)

	// Fresh channel: the line renders, not stale.
	s.seedPresence(ws, assignee, board.PresenceStateIdle, 0)
	h, err := svc.BoardHealthInWorkspace(context.Background(), ws)
	s.Require().NoError(err)
	s.Require().NotNil(h.PresenceChannel, "the presence-channel line is present when the store is wired")
	s.Require().Len(h.PresenceChannel.Channels, 1)
	s.Equal(ws, h.PresenceChannel.Channels[0].WorkspaceID)
	s.False(h.PresenceChannel.Channels[0].Stale, "a fresh beat reads not stale")
	s.GreaterOrEqual(h.PresenceChannel.Channels[0].LastBeatAgeSeconds, 0.0)
	s.Equal(1, h.PresenceChannel.Fresh)
	s.Zero(h.PresenceChannel.Stale)
	s.Zero(h.PresenceChannel.NeverPublished)
	s.Equal(board.PresenceStateOK, h.PresenceChannel.State, "#2688: a beating channel reads state ok")
	s.Equal(board.PresenceStateOK, h.PresenceChannel.Channels[0].State)
	s.Nil(h.PresenceChannel.Since, "since is only set while down")

	// Stale channel: the line turns stale with its age — readable on
	// the surface a human reads, before any freeze/escalation verdict.
	s.staleChannel(ws)
	h, err = svc.BoardHealthInWorkspace(context.Background(), ws)
	s.Require().NoError(err)
	s.Require().NotNil(h.PresenceChannel)
	s.True(h.PresenceChannel.Channels[0].Stale, "the stale channel reads stale on the health line")
	s.Equal(1, h.PresenceChannel.Stale)
	s.Greater(h.PresenceChannel.Channels[0].LastBeatAgeSeconds, 0.0)
	// #2688: the orchestrator-visible verdict — down, since the last beat.
	s.Equal(board.PresenceStateDown, h.PresenceChannel.State)
	s.Equal(board.PresenceStateDown, h.PresenceChannel.Channels[0].State)
	s.Require().NotNil(h.PresenceChannel.Since)
	s.WithinDuration(time.Now().Add(-time.Duration(h.PresenceChannel.Channels[0].LastBeatAgeSeconds*float64(time.Second))),
		*h.PresenceChannel.Since, 5*time.Second, "since is the down channel's last beat")

	// Never published: the flag-off shape counts, never degrades.
	ws2, task2, assignee2, _ := s.claimForV3("lane3-health-off")
	_ = task2
	_ = assignee2
	h2, err := svc.BoardHealthInWorkspace(context.Background(), ws2)
	s.Require().NoError(err)
	s.Require().NotNil(h2.PresenceChannel)
	s.Empty(h2.PresenceChannel.Channels, "no channel row: no per-workspace entry")
	s.Equal(1, h2.PresenceChannel.NeverPublished, "the claims-carrying never-published workspace is counted (reported, never a verdict)")
	s.Equal(board.PresenceStateNeverPublished, h2.PresenceChannel.State)
}
