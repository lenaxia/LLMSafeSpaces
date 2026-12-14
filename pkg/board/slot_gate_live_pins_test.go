// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package board_test

// slot_gate_live_pins_test.go — the 2026-12-14 live-validation findings'
// born-red pins (the slot-gate ruling's same-class additions,
// tsk-fragrant-textile-loses). Production reproduced, post-0.44.44
// re-arm burst:
//
//   (1) STORY-PAUSE CANDIDACY — pausing a story (board_pause_story) did
//       not prevent a new claim minting afterwards: the rc2 closed-
//       unmerged drift re-entry minted an in_progress claim for a
//       paused story (the drive's candidate predicate and TaskStart's
//       pre-flight carry the pause gate; the drift re-entry and the
//       TaskStart under-lock re-check did not). Story-pause must
//       remove claim candidacy — pause.go's own prose ("pause gates
//       claiming and claim MINTS").
//
//   (2) POD-RESTART SESSION-RESTORE RESURRECTION — a restored session
//       (the supervisor re-adopted pre-restart sessions) resurrected
//       claims whose story was re-armed (token guards hold — already
//       true) or whose lease lapsed while the pod was down: the
//       heartbeat response arm renewed a LAPSED lease (nudge armed +
//       token match is all it asked), and its advisory arrival record
//       fed the ladder's response-evidence rung. Renewals extend LIVE
//       leases only — a lapsed claim is RC1's to reclaim; no worker
//       write resurrects it (slots.go's lease-liveness ruling).
//
// Every pin here fails against the pre-fix tree (born-red), like
// slot_gate_test.go's burst pin.

import (
	"context"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// refreshLease re-arms a row's lease NOW +5s (the test clock seam's
// forward half — fixtures whose downstream step must not race the
// suite's 200ms lease window).
func (s *BoardSuite) refreshLease(taskID string) {
	_, err := s.pool.Exec(context.Background(),
		`UPDATE tasks SET lease_expires_at=now()+interval '5 seconds' WHERE id=$1`, taskID)
	s.Require().NoError(err)
}

// pauseStory pauses a story through the real lever (the flag + HALT
// directive path, pause.go).
func (s *BoardSuite) pauseStory(ws, shortID string) {
	_, err := s.svc.PauseTask(context.Background(), s.agentManager(ws, "pause-pin"), "", shortID, "")
	s.Require().NoError(err)
}

// lastHeartbeatAt reads the row's last_heartbeat_at (nil = never).
func (s *BoardSuite) lastHeartbeatAt(taskID string) *time.Time {
	var hb *time.Time
	s.Require().NoError(s.pool.QueryRow(context.Background(),
		`SELECT last_heartbeat_at FROM tasks WHERE id=$1`, taskID).Scan(&hb))
	return hb
}

// TestSlotGate_PausedStoryDriftReentryMintsNothing — finding (1)'s
// mint site: a PAUSED story parked in_review whose PR drifts closed-
// unmerged must NOT take the re-entry mint (a fresh in_progress claim
// on a paused story — the exact "pause did not prevent a new claim
// minting afterwards" production shape). The control rides the SAME
// sweep: an unpaused sibling with the same drift anchor re-entries —
// the skip is the pause, never a broken fixture.
func (s *BoardSuite) TestSlotGate_PausedStoryDriftReentryMintsNothing() {
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 4)
	e := s.seedEpic(p, board.EpicActive)
	paused := s.seedTask(e, "paused-drift", []string{"pr:7"}, false)
	live := s.seedTask(e, "live-drift", []string{"pr:7"}, false)

	spawner := &claimCapture{}
	svc := board.NewService(s.pool, s.cfg,
		board.WithWorkerSpawner(spawner.Spawn),
		board.WithRoleDirectory(personaRoleDirectory()))
	s.setStagePersonas(svc, p, map[string]board.PersonaConfig{"in_review": reviewerCfg()})
	stageToReview := func(task *board.Task) *board.Claim {
		c, err := svc.ClaimNext(context.Background(), "w-"+ws, ws)
		s.Require().NoError(err)
		s.Require().Equal(task.ID, c.TaskID)
		_, err = svc.MoveStage(context.Background(), s.agent(c.Assignee, c.ClaimToken), "", c.ShortID, board.StageInReview, "", "")
		s.Require().NoError(err)
		return c
	}
	stageToReview(paused)
	stageToReview(live)
	ptoken, ppersona := s.claimPersona(paused.ID)
	s.Require().NotNil(ptoken, "fixture: the paused row holds a persona claim pre-drift")
	s.Require().NotNil(ppersona)

	// Park one story (story-pause; both persona claims' leases re-armed
	// so the fixture's drift sweep is not racing the suite's 200ms
	// lease window — the pause itself is the variable under test).
	s.pauseStory(ws, paused.ShortID)
	s.refreshLease(paused.ID)
	s.refreshLease(live.ID)
	s.Require().True(s.reloadTask(paused.ID).Paused)

	respawning := board.NewReconciler(s.pool, s.cfg,
		board.WithWorkerSpawner(s.spawner.Spawn),
		board.WithPRDriftSource(s.drift),
		board.WithFailpoint(s.fps.fp))
	s.drift.set(7, board.PRState{Closed: true, URL: "https://git.example/pr/7"})
	res, err := respawning.Sweep(context.Background())
	s.Require().NoError(err)
	s.Require().Equal(1, res.DriftReentry, "exactly the UNPAUSED sibling re-entries; the paused story mints nothing")

	// The paused story: untouched — no fresh token, no stage move.
	row := s.rawTask(paused.ID)
	s.Require().Equal(board.StageInReview, row.Stage, "the paused story stays parked in_review")
	s.Require().NotNil(row.ClaimToken)
	s.Require().Equal(*ptoken, *row.ClaimToken, "no fresh token — the re-entry mint never fired for the paused story")

	// The control: the unpaused sibling took the re-entry mint (worker-
	// class: fresh token, persona provenance cleared).
	liveRow := s.rawTask(live.ID)
	s.Require().Equal(board.StageInProgress, liveRow.Stage, "the unpaused sibling re-entered in_progress")
	s.Require().NotNil(liveRow.ClaimToken)
	_, lp := s.claimPersona(live.ID)
	s.Require().Nil(lp, "the re-entry mint is worker-class: no persona provenance survives it")
}

// TestSlotGate_PausedStoryTaskStartRefusesUnderTheRowLock — finding
// (1)'s race close: the pause landing between TaskStart's pre-flight
// resolve and the mint (the failpoint seam holds the row pre-tx) must
// be caught by the UNDER-LOCK re-check — a paused row never mints a
// claim, however late the pause landed. Born-red: pre-fix the under-
// lock re-checks carried stage/blocked/pending_input but not paused,
// and the mint went through.
func (s *BoardSuite) TestSlotGate_PausedStoryTaskStartRefusesUnderTheRowLock() {
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	task := s.seedTask(e, "pause-race", nil, false)

	// The pause lands AFTER the resolve, BEFORE the transaction (the
	// real race window, held open by the fault seam).
	s.fps.armAtFn("taskstart.pre_tx", func() error {
		_, err := s.pool.Exec(context.Background(),
			`UPDATE tasks SET paused=true, updated_at=now() WHERE id=$1`, task.ID)
		s.Require().NoError(err)
		return nil
	})
	defer s.fps.disarm("taskstart.pre_tx")

	_, err := s.svc.TaskStart(context.Background(), s.owner(), "", task.ShortID, "")
	s.Require().Error(err, "a paused row never mints a claim — the under-lock re-check refuses")
	var guard *board.GuardError
	s.Require().ErrorAs(err, &guard)
	s.Require().Equal(board.GuardPaused, guard.Code, "the refusal names the pause")

	row := s.rawTask(task.ID)
	s.Require().Nil(row.ClaimToken, "no claim minted for the paused row")
	s.Require().Equal(board.StageBacklog, row.Stage, "the row stays ready (paused)")
	s.Require().True(row.LeaseExp == nil || row.LeaseExp.Before(time.Now().Add(-time.Second)),
		"no lease minted for the paused row")
}

// TestSlotGate_PausedStoryDriveNeverClaims — the charter's candidacy
// AC: a paused story in the claim pool is never claimed (the drive's
// candidate predicate). Regression pin for the #1747 pause-must-pause
// gate the ruling re-states.
func (s *BoardSuite) TestSlotGate_PausedStoryDriveNeverClaims() {
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	task := s.seedTask(e, "paused-pool", nil, false)

	s.pauseStory(ws, task.ShortID)
	s.expectNoCandidate(ws)
	row := s.rawTask(task.ID)
	s.Require().Nil(row.ClaimToken)
	s.Require().True(s.healthNow().SlotGate.OK)
}

// TestSlotGate_LapsedLeaseHeartbeatNeverResurrects — finding (2)'s
// worker-channel close: a restored session's board_heartbeat on a
// claim whose lease LAPSED (the pod went down mid-episode) must not
// resurrect it — the response arm renews LIVE leases only. Born-red:
// pre-fix the response arm asked nudge-armed + token-match and pushed
// the lapsed lease out. Post-fix the heartbeat is the honest charter
// answer — your claim lapsed, re-read — and the ladder's judgment is
// untouched: the sentinel stays armed, the arrival is not recorded
// (no false response evidence for the ladder's rungs), the lease stays
// lapsed (RC1's to reclaim).
func (s *BoardSuite) TestSlotGate_LapsedLeaseHeartbeatNeverResurrects() {
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	task := s.seedTask(e, "lapsed-hb", nil, false)

	c := s.claimOrFail(ws)
	s.Require().Equal(task.ID, c.TaskID)
	s.setNudge(task.ID, "nudge-restored-session")
	s.expireLease(task.ID)

	_, err := s.svc.Heartbeat(context.Background(), s.agent(c.Assignee, c.ClaimToken), "", task.ShortID, time.Now().UTC())
	s.Require().Error(err, "a heartbeat on a LAPSED lease refuses — the charter is dead, no resurrection")
	var guard *board.GuardError
	s.Require().ErrorAs(err, &guard, "the refusal is the claim-token class (re-read the task)")

	row := s.rawTask(task.ID)
	s.Require().NotNil(row.LeaseExp)
	s.Require().True(row.LeaseExp.Before(time.Now()), "the lease stays LAPSED — no renewal extension")
	nid, _ := s.nudgeState(task.ID)
	s.Require().Equal("nudge-restored-session", nid, "the sentinel stays armed — the ladder's judgment is untouched")
	s.Require().Nil(s.lastHeartbeatAt(task.ID), "no arrival record — no false response evidence for the ladder's rungs")
}

// TestSlotGate_LapsedLeaseAdvisoryHeartbeatRefuses — finding (2)'s
// advisory arm: a heartbeat with a LIVE sentinel armed on a LAPSED
// claim must not record its arrival — that record IS the ladder's
// response evidence (hbAfterNudge keys on last_heartbeat_at >
// nudged_at), so recording it resurrects through the reconciler's
// belt. Born-red: pre-fix the advisory UPDATE asked stage+token only
// and recorded the arrival of a dead charter under its armed sentinel.
// The lapsed-NO-sentinel shape stays open (harmless — no renewal rung
// consumes a bare heartbeat; the RC-B back-fill belt keys on it), and
// the live-lease control records exactly as today.
func (s *BoardSuite) TestSlotGate_LapsedLeaseAdvisoryHeartbeatRefuses() {
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	task := s.seedTask(e, "lapsed-advisory", nil, false)

	c := s.claimOrFail(ws)
	s.Require().Equal(task.ID, c.TaskID)
	s.setNudge(task.ID, "nudge-armed-lapsed")
	s.expireLease(task.ID)

	_, err := s.svc.Heartbeat(context.Background(), s.agent(c.Assignee, c.ClaimToken), "", task.ShortID, time.Now().UTC())
	s.Require().Error(err, "the heartbeat on a LAPSED claim under an ARMED sentinel refuses loudly")
	var guard *board.GuardError
	s.Require().ErrorAs(err, &guard)
	s.Require().Nil(s.lastHeartbeatAt(task.ID), "no arrival record — no false response evidence for the ladder's rung")

	// The lapsed-no-sentinel control: the bare arrival records (the
	// RC-B back-fill belt's evidence channel), the lease is NOT
	// extended, and no sentinel exists to mislead.
	task2 := s.seedTask(e, "lapsed-bare", nil, false)
	c2 := s.claimOrFail(ws)
	s.Require().Equal(task2.ID, c2.TaskID)
	s.expireLease(task2.ID)
	_, err = s.svc.Heartbeat(context.Background(), s.agent(c2.Assignee, c2.ClaimToken), "", task2.ShortID, time.Now().UTC())
	s.Require().NoError(err, "a bare arrival on a lapsed, sentinel-less claim records (RC-B back-fill evidence)")
	s.Require().NotNil(s.lastHeartbeatAt(task2.ID))
	nid2, _ := s.nudgeState(task2.ID)
	s.Require().Equal("", nid2)
	row2 := s.rawTask(task2.ID)
	s.Require().NotNil(row2.LeaseExp)
	s.Require().True(row2.LeaseExp.Before(time.Now()), "the bare arrival never extends the lapsed lease")

	// The live-lease control: the advisory arrival records exactly as
	// today (the periodic-report semantics stay dead — no extension).
	task3 := s.seedTask(e, "live-advisory", nil, false)
	c3 := s.claimOrFail(ws)
	s.Require().Equal(task3.ID, c3.TaskID)
	_, err = s.svc.Heartbeat(context.Background(), s.agent(c3.Assignee, c3.ClaimToken), "", task3.ShortID, time.Now().UTC())
	s.Require().NoError(err, "a live claim's advisory heartbeat records its arrival as always")
	s.Require().NotNil(s.lastHeartbeatAt(task3.ID))
}
