// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package board_test

// pressure_integration_test.go — the 2026-12-27 board backpressure pins
// against a real PostgreSQL (the BoardSuite):
//
//   - BP-A (events + one state): a debounced backpressure transition
//     writes ONE backpressure_started row per affected project (archived
//     projects excluded), publishes it post-commit (the subscription
//     matcher's feed), and the same state rides the project read
//     (board_list's project row) and both board_health perimeters; the
//     clear writes backpressure_cleared and the state reads inactive.
//   - BP-B (the incident, the ladder): a lease that lapses while its
//     pod is under active backpressure — progress clock 2h stale, the
//     worker mid-tool-call — is NOT nudged, NOT wedged, NOT reclaimed:
//     it is held (renewed in place, source=backpressure, one audit row).
//     After the pressure clears, the same row takes the ordinary ladder
//     again (the heartbeat-lapse nudge lands — normal aging resumed).
//   - BP-C (the shared hub): the reconciler's Service reads the samples
//     pushed to the API's Service (the pre-fix wiring held two maps).
//   - BP-D / BP-D2: the per-task waiting_on + note (the guard's states,
//     then the debounced clear dwell).
//   - BP-E: a reviewer (persona) claim is held the same way, and takes
//     the ordinary persona lapse after the clear.

import (
	"context"
	"sync"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// pressureCfg collapses the debounce dwell so two pushes are an episode.
func (s *BoardSuite) pressureCfg() board.EngineConfig {
	cfg := s.cfg
	cfg.PressureStartDwell = time.Nanosecond
	cfg.PressureClearDwell = time.Nanosecond
	cfg.PressureMinActive = time.Nanosecond
	return cfg
}

func incidentPressure() board.PressureSample {
	return board.PressureSample{CPU: true, CPURate: 1, Memory: true, MemRate: 0.99, SpawnDefer: true,
		MemAvailBytes: 197_000_000, MemFloorBytes: 2_576_980_377, MemLimitBytes: 17_179_869_184,
		MemReopenBytes: 6_871_947_673}
}

// pressurize pushes two pressured samples (start dwell collapsed → the
// second push is the started edge).
func (s *BoardSuite) pressurize(svc *board.Service, ws string) {
	ctx := context.Background()
	s.Require().NoError(svc.ReportResourcePressure(ctx, ws, incidentPressure()))
	time.Sleep(2 * time.Millisecond)
	s.Require().NoError(svc.ReportResourcePressure(ctx, ws, incidentPressure()))
}

func (s *BoardSuite) relieve(svc *board.Service, ws string) {
	ctx := context.Background()
	s.Require().NoError(svc.ReportResourcePressure(ctx, ws, board.PressureSample{CPURate: 0.2, MemRate: 0.3}))
	time.Sleep(2 * time.Millisecond)
	s.Require().NoError(svc.ReportResourcePressure(ctx, ws, board.PressureSample{CPURate: 0.2, MemRate: 0.3}))
}

func (s *BoardSuite) projectEvents(action, projectID string) int {
	var n int
	s.Require().NoError(s.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM board_events WHERE action=$1 AND project_id=$2 AND item_kind='project' AND item_id=$2`,
		action, projectID).Scan(&n))
	return n
}

func (s *BoardSuite) TestPin_BPA_TransitionEventsAndOneState() {
	ws := s.seedWorkspace()
	p1 := s.seedProject(ws, 2)
	p2 := s.seedProject(ws, 2)
	archived := s.seedProject(ws, 2)
	_, err := s.pool.Exec(context.Background(), `UPDATE projects SET status='archived' WHERE id=$1`, archived.ID)
	s.Require().NoError(err)

	svc := board.NewService(s.pool, s.pressureCfg())
	var mu sync.Mutex
	var published []board.Event
	svc.SetEventPublisher(func(evt board.Event) {
		mu.Lock()
		published = append(published, evt)
		mu.Unlock()
	})

	s.pressurize(svc, ws)
	s.Equal(1, s.projectEvents(board.ActionBackpressureStarted, p1.ID), "one started row per affected project")
	s.Equal(1, s.projectEvents(board.ActionBackpressureStarted, p2.ID))
	s.Equal(0, s.projectEvents(board.ActionBackpressureStarted, archived.ID), "an archived project has no watchers to wake")
	mu.Lock()
	var startedPub int
	for _, e := range published {
		if e.Action == board.ActionBackpressureStarted {
			startedPub++
			s.Equal("project", e.ItemKind)
			s.Contains(string(e.Payload), "cpu 100%", "the numbers ride the payload")
			s.Contains(string(e.Payload), `"detail"`, "the wake's detail line rides the payload")
		}
	}
	mu.Unlock()
	s.Equal(2, startedPub, "published post-commit — the subscription matcher's feed")

	// A further pressured push inside the episode: no second event.
	s.Require().NoError(svc.ReportResourcePressure(context.Background(), ws, incidentPressure()))
	s.Equal(1, s.projectEvents(board.ActionBackpressureStarted, p1.ID), "debounced — never one per sample")

	// The ONE state on every surface.
	proj, err := svc.GetProject(context.Background(), "", p1.ID)
	s.Require().NoError(err)
	s.Require().NotNil(proj.Pressure, "board_list's project row carries the pressure state")
	s.True(proj.Pressure.Active)
	s.Require().NotNil(proj.Pressure.Since)
	s.Equal(board.PressureGated, proj.Pressure.Gated)
	s.Require().Len(proj.Pressure.Reasons, 2)
	tasks, lp, err := svc.ListTasksInWorkspace(context.Background(), ws, p1.ShortID, "", "", "")
	s.Require().NoError(err)
	_ = tasks
	s.Require().NotNil(lp.Pressure, "the board_list response's project")
	s.True(lp.Pressure.Active)
	h, err := svc.BoardHealthInWorkspace(context.Background(), ws)
	s.Require().NoError(err)
	s.Require().NotNil(h.Backpressure)
	s.True(h.Backpressure.Active, "board_health (workspace perimeter)")
	s.Require().Len(h.Backpressure.Workspaces, 1)
	s.Equal(ws, h.Backpressure.Workspaces[0].WorkspaceID)
	uh, err := svc.BoardHealth(context.Background(), testUser)
	s.Require().NoError(err)
	s.Require().NotNil(uh.Backpressure)
	s.True(uh.Backpressure.Active, "board_health (owner perimeter)")

	// The clear.
	s.relieve(svc, ws)
	s.Equal(1, s.projectEvents(board.ActionBackpressureCleared, p1.ID))
	s.Equal(1, s.projectEvents(board.ActionBackpressureCleared, p2.ID))
	proj, err = svc.GetProject(context.Background(), "", p1.ID)
	s.Require().NoError(err)
	s.Require().NotNil(proj.Pressure)
	s.False(proj.Pressure.Active)
	s.Nil(proj.Pressure.Since)
}

func (s *BoardSuite) TestPin_BPB_LeaseUnderBackpressureIsHeldNotWedged() {
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 4)
	e := s.seedEpic(p, board.EpicActive)
	task := s.seedTask(e, "starved-worker", nil, false)
	c := s.claimOrFail(ws)
	assignee := s.reloadTask(task.ID).AssigneeSession
	s.Require().NotEmpty(assignee)

	hub := board.NewPressureHub()
	cfg := s.pressureCfg()
	api := board.NewService(s.pool, cfg, board.WithPressureHub(hub))
	lives := &fakeLiveness{}
	// Mid-tool-call on a starved pod: busy, no fresh frames.
	lives.set(assignee, board.AssigneeObservation{Observed: true, Exists: true, Busy: true})
	nudger := &fakeNudger{}
	recon := board.NewReconciler(s.pool, cfg,
		board.WithLivenessSource(lives),
		board.WithNudgeSender(nudger.Send),
		board.WithWorkerAborter(s.aborter.Abort),
		board.WithPRDriftSource(s.drift),
		board.WithPendingInputSource(s.pending),
		board.WithFailpoint(s.fps.fp),
		board.WithPressureHub(hub),
	)

	s.pressurize(api, ws)
	// The incident's shape: progress 2h stale on wall time, lease lapsed.
	s.ageProgress(task.ID, 2*time.Hour)
	s.expireLease(task.ID)
	s.rc1Sweep(recon)

	row := s.rawTask(task.ID)
	s.Equal(board.StageInProgress, row.Stage, "starvation is not a wedge")
	s.Require().NotNil(row.ClaimToken)
	s.Equal(c.ClaimToken, *row.ClaimToken, "the claim is held")
	s.Equal(0, nudger.count(), "no sentinel a starved worker cannot answer")
	s.Equal(0, s.countEventsFor("wedge", task.ID))
	s.Equal(1, s.countEventsFor(board.ActionPressureHold, task.ID), "the hold is audited (one row per lapse)")
	s.leaseFuture(task.ID)

	// A second lapse inside the episode: held again, still no ladder.
	s.expireLease(task.ID)
	s.rc1Sweep(recon)
	s.Equal(board.StageInProgress, s.rawTask(task.ID).Stage)
	s.Equal(0, nudger.count())

	// The pressure clears: normal aging resumes — the 2h-stale progress
	// clock (the pressured interval here is milliseconds) takes the
	// heartbeat-lapse arm exactly as before the fix.
	s.relieve(api, ws)
	s.expireLease(task.ID)
	s.rc1Sweep(recon)
	row = s.rawTask(task.ID)
	s.Equal(board.StageInProgress, row.Stage)
	s.Equal(1, nudger.count(), "after the clear the ordinary ladder runs: the lapse nudge lands")
	s.Require().Equal(1, len(nudger.sent))
	s.Equal(board.NudgeReasonHeartbeatLapse, nudger.sent[0].Payload.Reason)
}

func (s *BoardSuite) TestPin_BPC_ReconcilerSharesTheHub() {
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	hub := board.NewPressureHub()
	api := board.NewService(s.pool, s.pressureCfg(), board.WithPressureHub(hub))
	other := board.NewService(s.pool, s.pressureCfg(), board.WithPressureHub(hub))
	s.pressurize(api, ws)
	proj, err := other.GetProject(context.Background(), "", p.ID)
	s.Require().NoError(err)
	s.Require().NotNil(proj.Pressure, "the second Service reads the first's samples")
	s.True(proj.Pressure.Active)
	// The sweep side keeps the state (the guard still reads deferring).
	other.SweepPressure(context.Background())
	proj, err = api.GetProject(context.Background(), "", p.ID)
	s.Require().NoError(err)
	s.True(proj.Pressure.Active)
}

// BP-D: the per-task fields stay (waiting_on + the backpressure note),
// and the note is truthful in the recovering band: a CPU-latch-only
// sample now says why the ready row waits (waiting_on=backpressure —
// the latch defers admission exactly like the floor); the memory floor
// keeps memory_guard; the hysteresis band's note names the release mark.
func (s *BoardSuite) TestPin_BPD_TaskWaitingOnAndTruthfulNote() {
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	t := s.seedTask(e, "ready-held", nil, false)
	svc := board.NewService(s.pool, s.cfg)
	ctx := context.Background()

	s.Require().NoError(svc.ReportResourcePressure(ctx, ws, board.PressureSample{CPU: true, CPURate: 1}))
	row, err := svc.GetTask(ctx, t.ID, "")
	s.Require().NoError(err)
	s.Equal("backpressure", row.WaitingOn, "the pressure latch defers admission — the row says so")
	s.Contains(row.Backpressure, "cpu 100%")

	s.Require().NoError(svc.ReportResourcePressure(ctx, ws, incidentPressure()))
	row, err = svc.GetTask(ctx, t.ID, "")
	s.Require().NoError(err)
	s.Equal("memory_guard", row.WaitingOn)
	s.Contains(row.Backpressure, "below the spawn-admission floor 2.4 GiB")

	recovering := board.PressureSample{SpawnDefer: true, MemAvailBytes: 4_831_838_208, MemFloorBytes: 2_576_980_377,
		MemLimitBytes: 17_179_869_184, MemReopenBytes: 6_871_947_673}
	s.Require().NoError(svc.ReportResourcePressure(ctx, ws, recovering))
	row, err = svc.GetTask(ctx, t.ID, "")
	s.Require().NoError(err)
	s.Equal("memory_guard", row.WaitingOn)
	s.NotContains(row.Backpressure, "below", "4.5 GiB is above the 2.4 GiB floor — the note must not say otherwise")
	s.Contains(row.Backpressure, "admission reopens above 6.4 GiB")
}

// BP-D2 (review r0 bp-clear-dwell-waiting-on-untested): the clear-dwell
// arm. After the guard reopens, the debounced state stays active until
// the clear dwell elapses, and admission stays gated (admissionDeferred
// reads the debounced state). For that window the ready row must say why
// it waits (waiting_on=backpressure + the "backpressure clearing" note).
// Otherwise every clear dwell repeats the incident's symptom: ready rows
// that look idle for no visible reason.
func (s *BoardSuite) TestPin_BPD2_ClearDwellKeepsTheRowExplained() {
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	t := s.seedTask(e, "ready-in-clear-dwell", nil, false)
	cfg := s.pressureCfg()
	cfg.PressureClearDwell = time.Hour // the dwell outlives the test
	svc := board.NewService(s.pool, cfg)
	ctx := context.Background()

	s.pressurize(svc, ws)
	active, err := svc.GetProject(ctx, "", p.ID)
	s.Require().NoError(err)
	s.Require().NotNil(active.Pressure)
	s.Require().True(active.Pressure.Active, "precondition: the debounced state is active")

	// The guard reopens: an open sample (not pressured, no spawn defer).
	s.Require().NoError(svc.ReportResourcePressure(ctx, ws, board.PressureSample{CPURate: 0.2, MemRate: 0.3}))
	proj, err := svc.GetProject(ctx, "", p.ID)
	s.Require().NoError(err)
	s.Require().NotNil(proj.Pressure)
	s.True(proj.Pressure.Active, "inside the clear dwell the episode is still active")

	row, err := svc.GetTask(ctx, t.ID, "")
	s.Require().NoError(err)
	s.Equal("backpressure", row.WaitingOn, "the clear dwell still gates admission, so the row says so")
	s.Contains(row.Backpressure, "backpressure clearing (active since ")
}

// BP-E (review r0 bp-persona-hold-untested): a reviewer (stage-persona)
// claim is a worker on the same starved pod, so its lapse is held like
// the implementer's. Lease renewed in place, the claim kept, no reclaim
// and no #1813 accounting, one pressure_hold audit row, and the S4
// projection says source=backpressure. After the clear, the ordinary
// persona lapse runs again (claim cleared, reclaim reason
// persona_lapse), so the hold is scoped to the episode.
func (s *BoardSuite) TestPin_BPE_PersonaClaimHeldUnderPressure() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	task := s.seedTask(e, "starved-reviewer", nil, false)

	hub := board.NewPressureHub()
	cfg := s.pressureCfg()
	svc := board.NewService(s.pool, cfg,
		board.WithWorkerSpawner(s.spawner.Spawn),
		board.WithWorkerAborter(s.aborter.Abort),
		board.WithPRDriftSource(s.drift),
		board.WithPendingInputSource(s.pending),
		board.WithFailpoint(s.fps.fp),
		board.WithRoleDirectory(personaRoleDirectory()),
		board.WithPressureHub(hub),
	)
	sink := &recordingLeaseSink{}
	recon := board.NewReconciler(s.pool, cfg,
		board.WithWorkerSpawner(s.spawner.Spawn),
		board.WithWorkerAborter(s.aborter.Abort),
		board.WithPRDriftSource(s.drift),
		board.WithPendingInputSource(s.pending),
		board.WithFailpoint(s.fps.fp),
		board.WithRoleDirectory(personaRoleDirectory()),
		board.WithLeaseEventSink(sink.Sink),
		board.WithPressureHub(hub),
	)
	s.setStagePersonas(svc, p, map[string]board.PersonaConfig{"in_review": {RoleID: "reviewer"}})

	c, err := svc.ClaimNext(ctx, "w-"+ws, ws)
	s.Require().NoError(err)
	_, err = svc.MoveStage(ctx, s.agent(c.Assignee, c.ClaimToken), "", c.ShortID, board.StageInReview, "", "")
	s.Require().NoError(err)
	before := s.rawTask(task.ID)
	s.Require().NotNil(before.ClaimToken, "the reviewer persona holds the in_review claim")
	reviewToken := *before.ClaimToken

	// Pressure arrives mid-review; the persona lease lapses.
	s.pressurize(svc, ws)
	s.expireLease(task.ID)
	s.sweepFull(recon)

	row := s.rawTask(task.ID)
	s.Equal(board.StageInReview, row.Stage, "starvation is not a reviewer death")
	s.Require().NotNil(row.ClaimToken)
	s.Equal(reviewToken, *row.ClaimToken, "the reviewer's claim is held")
	s.Require().NotNil(row.LeaseExp)
	s.True(row.LeaseExp.After(time.Now()), "the persona lease is renewed in place")
	s.Equal(before.Attempts, row.Attempts, "no attempt burn")
	s.Equal(before.FailureCount, row.FailureCount, "no #1813 accounting")
	s.Equal(0, s.countEventsFor("reclaim", task.ID), "no reclaim")
	s.Equal(1, s.countEventsFor(board.ActionPressureHold, task.ID), "the hold is audited like the implementer's")

	evs, _ := sink.snapshot()
	var renewed, reclaimed int
	for _, ev := range evs {
		if ev.TaskID != task.ID {
			continue
		}
		switch ev.Kind {
		case board.LeaseEventRenewed:
			renewed++
			s.Equal(board.RenewSourceBackpressure, ev.Source, "attributed to the backpressure hold, not to suspension")
		case board.LeaseEventReclaimed:
			reclaimed++
		}
	}
	s.Equal(1, renewed)
	s.Equal(0, reclaimed)

	// The pressure clears: the ordinary persona lapse runs.
	s.relieve(svc, ws)
	s.expireLease(task.ID)
	s.sweepFull(recon)

	row = s.rawTask(task.ID)
	s.Equal(board.StageInReview, row.Stage, "a persona lapse re-arms, it never moves the stage")
	s.True(row.ClaimToken == nil || *row.ClaimToken != reviewToken, "after the clear the lapsed reviewer's claim is released")
	s.Equal(1, s.countEventsFor(board.ActionPressureHold, task.ID), "no further hold after the clear")
	evs, _ = sink.snapshot()
	var lapse bool
	for _, ev := range evs {
		if ev.TaskID == task.ID && ev.Kind == board.LeaseEventReclaimed && ev.Reason == board.ReclaimReasonPersonaLapse {
			lapse = true
		}
	}
	s.True(lapse, "after the clear the lapse is the ordinary persona_lapse reclaim")
}

// pressureNotices counts the manager-lane notice rows for a workspace
// and phase (2027-01-02 — ONE row per episode edge, never per project).
func (s *BoardSuite) pressureNotices(ws, phase string) int {
	var n int
	s.Require().NoError(s.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM board_events WHERE action=$1 AND payload->>'workspace_id'=$2 AND payload->>'phase'=$3`,
		board.ActionPressureNotice, ws, phase).Scan(&n))
	return n
}

// BP-F (2027-01-02, cluster thread 149): the gate deferring writes ONE
// started notice (not one per project), the top-level pressure block of
// both board_health perimeters shows it, and the lift writes ONE lifted
// notice. The manager lane resolves project AND epic edges in the
// workspace's projects (the orchestrator watched its epics), never
// story edges, never another workspace's.
func (s *BoardSuite) TestPin_BPF_PressureNoticeAndHealthBlock() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p1 := s.seedProject(ws, 2)
	p2 := s.seedProject(ws, 2)
	e1 := s.seedEpic(p1, board.EpicActive)
	t1 := s.seedTask(e1, "vip story", nil, true)
	otherWS := s.seedWorkspace()
	other := s.seedProject(otherWS, 2)

	st := s.subStore()
	for _, in := range []board.SubscribeInput{
		{EntityKind: board.SubEntityEpic, EntityID: e1.ID, Subscriber: "ses-orch", Events: []string{board.SubEventCompleted}},
		{EntityKind: board.SubEntityProject, EntityID: p2.ID, Subscriber: "ses-proj"},
		{EntityKind: board.SubEntityTask, EntityID: t1.ID, Subscriber: "ses-story"},
		{EntityKind: board.SubEntityProject, EntityID: other.ID, Subscriber: "ses-other"},
	} {
		_, err := st.Subscribe(ctx, in)
		s.Require().NoError(err)
	}
	lane, err := st.ManagerLaneEdges(ctx, ws)
	s.Require().NoError(err)
	subs := map[string]bool{}
	for _, e := range lane {
		subs[e.Subscriber] = true
	}
	s.Equal(map[string]bool{"ses-orch": true, "ses-proj": true}, subs,
		"the manager lane: epic + project edges in the workspace's projects only")

	svc := board.NewService(s.pool, s.pressureCfg())
	var mu sync.Mutex
	var published []board.Event
	svc.SetEventPublisher(func(evt board.Event) {
		mu.Lock()
		published = append(published, evt)
		mu.Unlock()
	})

	s.pressurize(svc, ws)
	s.Equal(1, s.pressureNotices(ws, board.PressureNoticeStarted), "ONE started notice per episode, not one per project")
	s.Require().NoError(svc.ReportResourcePressure(ctx, ws, incidentPressure()))
	s.Equal(1, s.pressureNotices(ws, board.PressureNoticeStarted), "debounced — never one per sample")
	mu.Lock()
	var notices int
	for _, e := range published {
		if e.Action == board.ActionPressureNotice {
			notices++
			s.Equal("project", e.ItemKind)
			s.Contains(string(e.Payload), `"phase":"started"`)
			s.Contains(string(e.Payload), "BOARD PRESSURE GATE DEFERRING")
			s.Contains(string(e.Payload), "Reopens when:")
		}
	}
	mu.Unlock()
	s.Equal(1, notices, "published post-commit — the subscription matcher's feed")

	for _, h := range []func() (*board.Health, error){
		func() (*board.Health, error) { return svc.BoardHealthInWorkspace(ctx, ws) },
		func() (*board.Health, error) { return svc.BoardHealth(ctx, testUser) },
	} {
		health, err := h()
		s.Require().NoError(err)
		s.Require().NotNil(health.Pressure, "board_health's top-level pressure block")
		s.True(health.Pressure.Active)
		s.True(health.Pressure.Deferring)
		s.Equal(ws, health.Pressure.WorkspaceID)
		s.Require().NotNil(health.Pressure.Since)
		s.Require().NotNil(health.Pressure.CPUPct)
		s.InDelta(100.0, *health.Pressure.CPUPct, 1e-9)
		s.Require().NotNil(health.Pressure.MemoryPct)
		s.InDelta(99.0, *health.Pressure.MemoryPct, 1e-9)
		s.Len(health.Pressure.Reasons, 2)
		s.Equal(board.PressureGated, health.Pressure.Gated)
		s.Contains(health.Pressure.DeferringWorkspaces, ws)
	}

	s.relieve(svc, ws)
	s.Equal(1, s.pressureNotices(ws, board.PressureNoticeLifted), "ONE lift notice")
	health, err := svc.BoardHealthInWorkspace(ctx, ws)
	s.Require().NoError(err)
	s.False(health.Pressure.Deferring)
	s.Nil(health.Pressure.Since)
}
