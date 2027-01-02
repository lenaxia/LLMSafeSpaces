// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

// session_activity_unit_test.go — the 2026-12-27 incident's hermetic
// pins (session_activity.go): the wedge verdict is vetoed for a holder
// session the platform observes executing, and stands for an idle,
// tool-silent, dead, or unobservable one. Decision-level: the ladder's
// pure halves (decideVictimV2 / decideVictimV3) produce the verdict,
// vetoWedgeOnSessionActivity re-examines it — exactly the pair
// rc1Reclaims runs per victim. The store-backed end-to-end pins live in
// session_activity_integration_test.go (the CI PG lane).

import (
	"context"
	"strings"
	"testing"
	"time"
)

// incidentVictim is the 2026-12-27 row at the wedge sweep: claimed 100
// minutes ago with no stage move since (last_progress_at is the claim
// mint — progress-lapsed past the 90m threshold), one busy-belt
// deferral already spent (the 04:59 lapse), a sentinel armed 11
// minutes ago (past the 10m measure window) and never answered — the
// worker was mid-turn and could not see it.
func incidentVictim() victim {
	now := time.Now().UTC()
	mint := now.Add(-100 * time.Minute)
	nudged := now.Add(-11 * time.Minute)
	return victim{
		id: "t1", shortID: "tsk-incident", assignee: "ses_x", ws: "ws1",
		nudgeID: "n1", nudgedAt: &nudged,
		lastProgress: &mint, progressLapsed: true,
		noEpochMotion: true, busyRenews: 1,
	}
}

func activityTestService(quiet AssigneeQuietSource, busy fakeBusySource) *Service {
	return NewService(nil, EngineConfig{
		AttemptsCap:             3,
		LeaseDuration:           45 * time.Minute,
		HeartbeatLapseThreshold: 90 * time.Minute,
		NudgeMeasureWindow:      10 * time.Minute,
		NoAdvanceHeartbeatCap:   3,
	},
		WithNudgeSender(func(context.Context, string, NudgePayload) error { return nil }),
		WithBusySource(busy),
		WithQuietSource(quiet),
	)
}

func quietAnswer(quietFor time.Duration, busy bool) AssigneeQuietAnswer {
	q := int(quietFor.Seconds())
	a := AssigneeQuietAnswer{QuietSeconds: &q}
	if busy {
		b := q
		a.BusySeconds = &b
	}
	return a
}

// decideV2Then runs the v2 pair (decision + veto) for one victim with
// the incident's observation: the session observed, existing, and busy
// (the busy evidence the #2043 lapse arm zeroes).
func decideV2Then(s *Service, v victim) *ladderPass {
	p := newLadderPass(1)
	s.decideVictimV2(context.Background(), s.q(), p, v,
		AssigneeObservation{Observed: true, Exists: true, Busy: true}, true)
	return p
}

// THE REGRESSION (v2 graph): board progress stale 100 minutes, the
// session's last worker-activity frame 5 minutes ago → NOT wedged. The
// decision arm still sentences the row (the pre-fix verdict, asserted
// so the pin proves the veto, not a changed premise); the veto turns it
// into the session_active deferral — the claim held, the hold counted
// against the busy cap, the evidence on the audit row.
func TestWedgeVeto_20261227_StaleProgressActiveSession_NotWedged_V2(t *testing.T) {
	quiet := &fakeQuietSource{answers: map[string]AssigneeQuietAnswer{"ses_x": quietAnswer(5*time.Minute, false)}}
	s := activityTestService(quiet, fakeBusySource{"ses_x": true})
	v := incidentVictim()
	p := decideV2Then(s, v)
	if p.decisions[v.id] != ladderWedge {
		t.Fatalf("premise: the pre-veto v2 arm sentences the lapsed, unanswered row to the wedge (the incident), got %v", p.decisions[v.id])
	}
	s.vetoWedgeOnSessionActivity(context.Background(), p, v, nil)
	if p.decisions[v.id] != ladderDefer || p.renewSource[v.id] != RenewSourceSessionActive {
		t.Fatalf("an executing session is never wedged: want the session_active deferral, got %v/%q", p.decisions[v.id], p.renewSource[v.id])
	}
	if !p.busyOnlyRenew[v.id] {
		t.Fatal("the hold counts busy_renews (the cap bounds it — no forever-renewal orbit)")
	}
	if _, ok := p.wedgeEvidence[v.id]; ok {
		t.Fatal("a vetoed verdict carries no wedge evidence")
	}
	if !strings.Contains(p.activityEvidence[v.id], "worker-activity frame 5m0s ago") {
		t.Fatalf("the deferral names the signal that held it, got %q", p.activityEvidence[v.id])
	}
	if len(quiet.asked) != 1 || quiet.asked[0] != "ses_x" {
		t.Fatalf("the veto consults the platform's session signal for the holder, asked %v", quiet.asked)
	}
}

// THE REGRESSION (v3 graph, the no-row floor): the same incident on a
// v3-active workspace whose presence publisher has no row for the
// holder — the belt refuses on progressLapsed, the floor sentences the
// row; the veto holds it.
func TestWedgeVeto_20261227_StaleProgressActiveSession_NotWedged_V3Floor(t *testing.T) {
	quiet := &fakeQuietSource{answers: map[string]AssigneeQuietAnswer{"ses_x": quietAnswer(5*time.Minute, true)}}
	s := activityTestService(quiet, fakeBusySource{"ses_x": true})
	v := incidentVictim()
	p := newLadderPass(1)
	s.decideVictimV3(context.Background(), p, v, nil)
	if p.decisions[v.id] != ladderWedge {
		t.Fatalf("premise: the v3 floor sentences the lapsed row (the belt refuses on progressLapsed), got %v", p.decisions[v.id])
	}
	s.vetoWedgeOnSessionActivity(context.Background(), p, v, nil)
	if p.decisions[v.id] != ladderDefer || p.renewSource[v.id] != RenewSourceSessionActive {
		t.Fatalf("want the session_active deferral, got %v/%q", p.decisions[v.id], p.renewSource[v.id])
	}
}

// Mid-tool-call: the worker's last frame was 12 minutes ago (outside
// the 10m activity window) because one golangci-lint run has been
// executing that long — the derived-busy truth says a tool call is in
// flight. Alive: not wedged.
func TestWedgeVeto_MidToolCallBusy_NotWedged(t *testing.T) {
	quiet := &fakeQuietSource{answers: map[string]AssigneeQuietAnswer{"ses_x": quietAnswer(12*time.Minute, true)}}
	s := activityTestService(quiet, fakeBusySource{"ses_x": true})
	v := incidentVictim()
	p := decideV2Then(s, v)
	s.vetoWedgeOnSessionActivity(context.Background(), p, v, nil)
	if p.decisions[v.id] != ladderDefer || p.renewSource[v.id] != RenewSourceSessionActive {
		t.Fatalf("a tool call in flight is execution, want session_active, got %v/%q", p.decisions[v.id], p.renewSource[v.id])
	}
	if !strings.Contains(p.activityEvidence[v.id], "busy") {
		t.Fatalf("evidence names the busy leg, got %q", p.activityEvidence[v.id])
	}
}

// DETECTION KEPT: a genuinely idle session — last frame 30 minutes ago,
// not busy — is wedged exactly as before.
func TestWedgeVeto_GenuinelyIdleSession_StillWedged(t *testing.T) {
	quiet := &fakeQuietSource{answers: map[string]AssigneeQuietAnswer{"ses_x": quietAnswer(30*time.Minute, false)}}
	s := activityTestService(quiet, fakeBusySource{})
	v := incidentVictim()
	p := decideV2Then(s, v)
	s.vetoWedgeOnSessionActivity(context.Background(), p, v, nil)
	if p.decisions[v.id] != ladderWedge {
		t.Fatalf("an idle session is still wedged, got %v", p.decisions[v.id])
	}
	if p.wedgeEvidence[v.id] == "" {
		t.Fatal("the standing verdict keeps its evidence")
	}
}

// DETECTION KEPT: the remaining stuck shapes — a busy bit latched past
// the busy bound (no frame for 2h: a dead stream), a dead presence row
// with a recent frame (the pod is gone), an unknown session (never
// observed / deleted), and no quiet source at all — all keep the wedge.
func TestWedgeVeto_StuckShapes_StillWedged(t *testing.T) {
	recent := time.Now().UTC().Add(-time.Minute)
	deadRow := &PresenceRow{SessionID: "ses_x", State: PresenceStateDead, EffectiveState: PresenceStateDead,
		Authority: true, LastFrameAt: &recent, PublishedAt: recent}
	cases := []struct {
		name  string
		quiet AssigneeQuietSource
		row   *PresenceRow
	}{
		{"busy latched past the bound", &fakeQuietSource{answers: map[string]AssigneeQuietAnswer{"ses_x": quietAnswer(2*time.Hour, true)}}, nil},
		{"dead presence row", &fakeQuietSource{answers: map[string]AssigneeQuietAnswer{"ses_x": quietAnswer(time.Minute, true)}}, deadRow},
		{"unknown session", &fakeQuietSource{answers: map[string]AssigneeQuietAnswer{"ses_x": {}}}, nil},
		{"holder absent from the answer", &fakeQuietSource{answers: map[string]AssigneeQuietAnswer{}}, nil},
		{"no quiet source wired", nil, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var s *Service
			if c.quiet == nil {
				s = activityTestService(nil, fakeBusySource{})
			} else {
				s = activityTestService(c.quiet, fakeBusySource{})
			}
			v := incidentVictim()
			p := newLadderPass(1)
			p.decisions[v.id] = ladderWedge
			p.wedgeEvidence[v.id] = "pre-veto"
			s.vetoWedgeOnSessionActivity(context.Background(), p, v, c.row)
			if p.decisions[v.id] != ladderWedge || p.wedgeEvidence[v.id] != "pre-veto" {
				t.Fatalf("a stuck worker is still wedged, got %v (evidence %q)", p.decisions[v.id], p.wedgeEvidence[v.id])
			}
		})
	}
}

// The hold is BOUNDED: at the busy cap (or the #2044 no-advance cap) an
// executing session is not deferred again — it escalates to the owner
// question (stuck_turn, the claim held), never a wedge, never a silent
// forever-renewal.
func TestWedgeVeto_AtCap_EscalatesNeverWedges(t *testing.T) {
	for _, c := range []struct {
		name string
		mut  func(*victim)
	}{
		{"busy cap", func(v *victim) { v.busyRenews = boardBusyRenewCap }},
		{"no-advance cap", func(v *victim) { v.noAdvance = 3 }},
	} {
		t.Run(c.name, func(t *testing.T) {
			quiet := &fakeQuietSource{answers: map[string]AssigneeQuietAnswer{"ses_x": quietAnswer(2*time.Minute, false)}}
			s := activityTestService(quiet, fakeBusySource{})
			v := incidentVictim()
			c.mut(&v)
			p := newLadderPass(1)
			p.decisions[v.id] = ladderWedge
			s.vetoWedgeOnSessionActivity(context.Background(), p, v, nil)
			if p.decisions[v.id] != ladderEscalate || p.escalateOrigin[v.id] != PendingOriginStuckTurn {
				t.Fatalf("at the cap an executing session escalates stuck_turn, got %v/%q", p.decisions[v.id], p.escalateOrigin[v.id])
			}
			if r := p.escalateReason[v.id]; !strings.Contains(r, "wedge verdict was vetoed") || !strings.Contains(r, "no board progress for 1h40m") {
				t.Fatalf("the owner question names the veto and the progress gap, got %q", r)
			}
		})
	}
}

// EXISTING BEHAVIOR: every non-wedge decision passes the veto
// untouched and unconsulted — the nudge, the renewals, the deferrals,
// the reclaims are the decision arms' own.
func TestWedgeVeto_NonWedgeDecisionsUntouched(t *testing.T) {
	quiet := &fakeQuietSource{answers: map[string]AssigneeQuietAnswer{"ses_x": quietAnswer(time.Minute, true)}}
	s := activityTestService(quiet, fakeBusySource{"ses_x": true})
	for _, d := range []ladderDecision{ladderReclaim, ladderRenew, ladderNudge, ladderDefer, ladderEscalate} {
		v := incidentVictim()
		p := newLadderPass(1)
		p.decisions[v.id] = d
		s.vetoWedgeOnSessionActivity(context.Background(), p, v, nil)
		if p.decisions[v.id] != d {
			t.Fatalf("decision %v must pass untouched, got %v", d, p.decisions[v.id])
		}
	}
	if len(quiet.asked) != 0 {
		t.Fatalf("the source is consulted only for wedge verdicts, asked %v", quiet.asked)
	}
	// And the incident row's FIRST lapse (no sentinel yet) still takes
	// the nudge — the veto changes the verdict, not the question.
	v := incidentVictim()
	v.nudgeID, v.nudgedAt = "", nil
	p := decideV2Then(s, v)
	s.vetoWedgeOnSessionActivity(context.Background(), p, v, nil)
	if p.decisions[v.id] != ladderNudge {
		t.Fatalf("the first lapse still nudges, got %v", p.decisions[v.id])
	}
}

// The pure classifier's truth table (the bounds at their edges).
func TestClassifySessionActivity_Table(t *testing.T) {
	now := time.Now().UTC()
	at := func(d time.Duration) *time.Time { x := now.Add(-d); return &x }
	window, busyBound := 10*time.Minute, 60*time.Minute
	q := func(quiet time.Duration, busy bool) *AssigneeQuietAnswer { a := quietAnswer(quiet, busy); return &a }
	idleAuth := &PresenceRow{State: PresenceStateIdle, EffectiveState: PresenceStateIdle, Authority: true}
	cases := []struct {
		name  string
		quiet *AssigneeQuietAnswer
		row   *PresenceRow
		want  bool
	}{
		{"frame at the window edge", q(10*time.Minute, false), nil, true},
		{"frame just past the window", q(10*time.Minute+time.Second, false), nil, false},
		{"busy at the bound edge", q(60*time.Minute, true), nil, true},
		{"busy past the bound", q(61*time.Minute, true), nil, false},
		{"busy vetoed by a published idle authority row", q(20*time.Minute, true), idleAuth, false},
		{"presence last_frame_at inside the window (no hub answer)", nil,
			&PresenceRow{State: PresenceStateUnknown, EffectiveState: PresenceStateUnknown, LastFrameAt: at(3 * time.Minute)}, true},
		{"presence last_frame_at stale", nil,
			&PresenceRow{State: PresenceStateIdle, EffectiveState: PresenceStateIdle, LastFrameAt: at(time.Hour)}, false},
		{"diagnostic-class dead row with a fresh frame", nil,
			&PresenceRow{State: PresenceStateDead, EffectiveState: PresenceStateDead, LastFrameAt: at(time.Minute)}, false},
		{"nothing known", nil, nil, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := ClassifySessionActivity(now, window, busyBound, c.quiet, c.row)
			if got.Active != c.want {
				t.Fatalf("active=%v want %v (evidence %q)", got.Active, c.want, got.Evidence)
			}
			if got.Evidence == "" {
				t.Fatal("every verdict names its evidence")
			}
		})
	}
}
