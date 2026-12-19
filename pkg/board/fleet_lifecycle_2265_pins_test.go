// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

// fleet_lifecycle_2265_pins_test.go — the #2265 born-red pins (design
// 0076 §8): one pin per mechanism, each proving its mechanism is
// LOAD-BEARING by pairing an ARMED arm (the mechanism installed — the
// pin is red if the mechanism is removed) with a SEVERED arm (the
// mechanism's inert configuration — the failure mode the mechanism
// exists to prevent, asserted where it is observable):
//
//   - M1 auto-archive: a story driven to done archives its worker
//     session (the index marker); severed — no archiver seam — the
//     session accumulates unarchived (the incident's shape, asserted:
//     the archive verb never fires). The census pin: a session serving
//     two stories survives the first terminal and archives at the
//     LAST. The sweep pin: a failed archive verb re-converges on the
//     next RC6 pass (idempotent, deterministic events).
//
//   - M2 workspace admission: N projects × worker_slots no longer
//     bound anything — a single project past its slots keeps granting
//     (the preference orders, never walls), and with the sibling caps
//     lifted the fleet stops dead at the workspace cap (8) while both
//     projects run past their slots; severed (cap set absurdly high —
//     the predicate can never bind), claims keep flowing past every
//     project's slots (unbounded, the incident's arithmetic).
//
//   - M3 memory guard: a workspace below the spawn-admission floor
//     mints NOTHING (the row stays backlog, attempts unchanged, zero
//     spawn_failed events, the deferral WARNED — never silent), and
//     the mint resumes when the sample clears (the retry, the row
//     never rejected); severed (no defer verdict in the sample —
//     today's shape), claims mint freely into the same starved
//     numbers.
package board_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"testing"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// archiveRecorder is the M1 archiver seam fake: the index side records
// (workspace, session, task, reason) tuples in call order; err, when
// set, fails the NEXT verb (the sweep pin's crash shape).
type archiveRecorder struct {
	mu    sync.Mutex
	calls []boardSessionArchiveCall
	err   error
}

type boardSessionArchiveCall struct {
	workspace, session, task, reason string
}

func (r *archiveRecorder) Archive(_ context.Context, workspace, session, task, reason string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, boardSessionArchiveCall{workspace, session, task, reason})
	if r.err != nil {
		return r.err
	}
	return nil
}

func (r *archiveRecorder) sessions() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, 0, len(r.calls))
	for _, c := range r.calls {
		out = append(out, c.session)
	}
	return out
}

func (r *archiveRecorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.calls)
}

// fleetSvc builds a Service with the fleet-lifecycle seams explicit
// (the harness default carries NO archiver — the severed arm's shape).
func (s *BoardSuite) fleetSvc(spawner board.WorkerSpawner, archiver board.SessionArchiver) *board.Service {
	opts := []board.Option{
		board.WithWorkerSpawner(spawner),
		board.WithWorkerAborter(s.aborter.Abort),
		board.WithPRDriftSource(s.drift),
		board.WithPendingInputSource(s.pending),
		board.WithFailpoint(s.fps.fp),
	}
	if archiver != nil {
		opts = append(opts, board.WithSessionArchiver(archiver))
	}
	return board.NewService(s.pool, s.cfg, opts...)
}

// fixedSpawner mints ONE fixed session id for every spawn (the
// one-session-many-stories census shape — R9's fresh-per-claim is the
// production rule, the census guard must hold for every legal shape).
type fixedSpawner struct {
	mu  sync.Mutex
	id  string
	n   int
	err error
}

func (f *fixedSpawner) Spawn(_ context.Context, _ *board.Claim) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.n++
	if f.err != nil {
		return "", f.err
	}
	return f.id, nil
}

func (f *fixedSpawner) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.n
}

// doneFromProgress finishes a claimed story to done through the real
// stage machinery (criteria met + evidence + the worker's token).
func (s *BoardSuite) doneFromProgress(svc *board.Service, ws, taskID, token, shortID string) {
	ctx := context.Background()
	t := s.reloadTask(taskID)
	crit := t.AcceptanceCriteria
	if len(crit) == 0 {
		crit = []board.AcceptanceCriterion{{Text: "done", Met: true}}
	}
	for i := range crit {
		crit[i].Met = true
	}
	_, err := svc.UpdateTask(ctx, s.owner(), taskID, "", board.TaskInput{Title: t.Title, AcceptanceCriteria: crit}, "")
	s.Require().NoError(err)
	_, err = svc.MoveStage(ctx, s.agent("worker", token), taskID, "", board.StageDone, "https://evidence.example/"+shortID, "")
	s.Require().NoError(err)
}

// --- PIN 1: auto-archive -----------------------------------------------------

// TestPin_2265_AutoArchive_TerminalDrainsWorker — the armed arm: a
// story's terminal transition archives the worker session (one verb
// call, the worker's identity, the done reason), and nothing else
// archives (the reviewer-less shape).
func (s *BoardSuite) TestPin_2265_AutoArchive_TerminalDrainsWorker() {
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	task := s.seedTask(e, "drain-me", nil, false)

	rec := &archiveRecorder{}
	svc := s.fleetSvc(s.spawner.Spawn, rec.Archive)

	c, err := svc.ClaimNext(context.Background(), "worker", ws)
	s.Require().NoError(err)
	s.Require().NotNil(c.Task)
	s.Require().Equal(task.ID, c.TaskID)

	s.Equal(0, rec.count(), "nothing archives before the terminal transition")
	s.doneFromProgress(svc, ws, c.TaskID, c.ClaimToken, c.ShortID)

	// The terminal write archived exactly the worker's session.
	s.Equal(1, rec.count(), "the done transition archives the worker session (one verb call)")
	s.Equal([]string{"sess-" + c.ShortID}, rec.sessions())
	if got := rec.calls[0].reason; got != board.ArchiveReasonDone {
		s.T().Fatalf("archive reason: got %q, want %q", got, board.ArchiveReasonDone)
	}
	s.Equal(ws, rec.calls[0].workspace, "the archive carries the target workspace")

	// The row is terminal and the audit trail records the drain (the
	// #2124 discipline: a record, never just a warn log).
	n := s.countBoardEvents(p.ID, "session_archive")
	s.Equal(1, n, "the archive wrote its deterministic audit event")
}

// TestPin_2265_AutoArchive_SeveredAccumulates — the born-red arm: with
// the seam severed (no archiver — the pre-#2265 wiring), the SAME
// terminal transition leaves the session unarchived: the accumulation
// the incident measured. Red-under-removal proof: the armed arm above
// fails without the mechanism; this arm pins what the removal costs.
func (s *BoardSuite) TestPin_2265_AutoArchive_SeveredAccumulates() {
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	s.seedTask(e, "accumulate", nil, false)

	// NOTE: no WithSessionArchiver — the severed seam.
	svc := s.fleetSvc(s.spawner.Spawn, nil)
	rec := &archiveRecorder{}

	c, err := svc.ClaimNext(context.Background(), "worker", ws)
	s.Require().NoError(err)
	s.Require().NotNil(c.Task)
	s.doneFromProgress(svc, ws, c.TaskID, c.ClaimToken, c.ShortID)

	s.Equal(0, rec.count(), "nothing archives — the severed seam accumulates sessions (the incident's shape)")
	s.Equal(0, s.countBoardEvents(p.ID, "session_archive"), "no audit trail without the verb")
	// The session identity is durably recorded on the terminal row and
	// never drained: the re-attachable pool grew by one, exactly the
	// accumulation half of #2265.
	row := s.reloadTask(c.TaskID)
	s.Equal("sess-"+c.ShortID, row.AssigneeSession, "the terminal done row retains the worker identity — unarchived, re-attachable")
}

// TestPin_2265_AutoArchive_CensusLastStory — the one-session-many-stories
// guard (the charter's exact sentence): a session that worked multiple
// stories archives when its LAST story closes — the first terminal is a
// census no-op, the second drains.
func (s *BoardSuite) TestPin_2265_AutoArchive_CensusLastStory() {
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	first := s.seedTask(e, "first", nil, false)
	second := s.seedTask(e, "second", nil, false)

	rec := &archiveRecorder{}
	fixed := &fixedSpawner{id: "sess-shared"}
	svc := s.fleetSvc(fixed.Spawn, rec.Archive)

	c1, err := svc.ClaimNext(context.Background(), "worker", ws)
	s.Require().NoError(err)
	s.Require().Equal(first.ID, c1.TaskID)
	c2, err := svc.ClaimNext(context.Background(), "worker", ws)
	s.Require().NoError(err)
	s.Require().Equal(second.ID, c2.TaskID)
	s.Equal(2, fixed.count(), "both stories claimed by the SAME session (the census shape)")

	// First story closes: the session still holds the second claim —
	// census > 0, NO archive (the multi-story session survives).
	s.doneFromProgress(svc, ws, c1.TaskID, c1.ClaimToken, c1.ShortID)
	s.Equal(0, rec.count(), "the first terminal is a census no-op — the session's LAST story has not closed")

	// Last story closes: the census answers zero, the session drains.
	s.doneFromProgress(svc, ws, c2.TaskID, c2.ClaimToken, c2.ShortID)
	s.Equal(1, rec.count(), "the LAST story's terminal archives the session")
	s.Equal([]string{"sess-shared"}, rec.sessions())
}

// TestPin_2265_AutoArchive_ReviewerDrainsWithStory — the in_review →
// done arm: the review ended AND the work ended — BOTH sessions (the
// reviewer's stamped claim and the captured implementer) are finished
// with the story and drain together.
func (s *BoardSuite) TestPin_2265_AutoArchive_ReviewerDrainsWithStory() {
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	s.seedTask(e, "reviewed", nil, false)

	rec := &archiveRecorder{}
	svc := s.fleetSvc(s.spawner.Spawn, rec.Archive)

	// The worker claims, moves to in_review (implementer captured),
	// a reviewer session takes the in_review claim, then the story is
	// approved to done.
	c, err := svc.ClaimNext(context.Background(), "worker", ws)
	s.Require().NoError(err)
	s.Require().NotNil(c.Task)
	ctx := context.Background()
	t := s.reloadTask(c.TaskID)
	crit := t.AcceptanceCriteria
	if len(crit) == 0 {
		crit = []board.AcceptanceCriterion{{Text: "done", Met: true}}
	}
	for i := range crit {
		crit[i].Met = true
	}
	_, err = svc.UpdateTask(ctx, s.owner(), c.TaskID, "", board.TaskInput{Title: t.Title, AcceptanceCriteria: crit}, "")
	s.Require().NoError(err)
	_, err = svc.MoveStage(ctx, s.agent("worker", c.ClaimToken), c.TaskID, "", board.StageInReview, "https://evidence.example/"+c.ShortID, "")
	s.Require().NoError(err)

	// Stamp a reviewer claim on the in_review row (the persona mint's
	// shape: assignee = the reviewer, implementer = the captured worker).
	_, err = s.pool.Exec(ctx, `
		UPDATE tasks SET assignee_session=$2, claim_token=gen_random_uuid(),
			lease_expires_at=now()+interval '1 hour'
		WHERE id=$1 AND stage='in_review'`, c.TaskID, "sess-reviewer")
	s.Require().NoError(err)

	_, err = svc.MoveStage(ctx, s.agent("sess-reviewer", ""), c.TaskID, "", board.StageDone, "https://evidence.example/approved", "")
	s.Require().NoError(err)

	s.ElementsMatch([]string{"sess-reviewer", "sess-" + c.ShortID}, rec.sessions(),
		"the approve→done drains BOTH the reviewer's and the implementer's sessions")
}

// TestPin_2265_AutoArchive_SweepReconverges — the RC6 backstop: a verb
// that failed at the hook (the crash window) re-converges on the next
// sweep — idempotent verb, deterministic events, one archive.
func (s *BoardSuite) TestPin_2265_AutoArchive_SweepReconverges() {
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	s.seedTask(e, "sweep-heal", nil, false)

	rec := &archiveRecorder{err: errors.New("index outage (the crash-window shape)")}
	svc := s.fleetSvc(s.spawner.Spawn, rec.Archive)
	recon := board.NewReconciler(s.pool, s.cfg,
		board.WithWorkerSpawner(s.spawner.Spawn),
		board.WithWorkerAborter(s.aborter.Abort),
		board.WithSessionArchiver(rec.Archive),
		board.WithPRDriftSource(s.drift),
		board.WithPendingInputSource(s.pending),
		board.WithFailpoint(s.fps.fp),
	)

	c, err := svc.ClaimNext(context.Background(), "worker", ws)
	s.Require().NoError(err)
	s.Require().NotNil(c.Task)
	s.doneFromProgress(svc, ws, c.TaskID, c.ClaimToken, c.ShortID)

	// The hook fired and failed (the verb's first call) — the session
	// stays unarchived, left for the sweep.
	s.Equal(1, rec.count())
	// Clear the outage: the next sweep's RC6 pass re-runs the verb.
	rec.err = nil
	_, err = recon.Sweep(context.Background())
	s.Require().NoError(err)
	s.GreaterOrEqual(rec.count(), 2, "RC6 re-converged the failed archive (idempotent re-run)")

	// The deterministic event id means the re-run wrote no duplicate
	// trail: exactly one session_archive row for this episode.
	s.Equal(1, s.countBoardEvents(p.ID, "session_archive"))
}

// --- PIN 1b: the orphan-child leak (the 2026-12-18 incident) -----------

// The incident's arithmetic: a lapsed claim's requeue released NOTHING
// pod-side — the deposed session's pi child held its ~90 MiB RSS past
// the reclaim, one orphan per lapse cycle, and the fleet grew to 191
// children under a WorkerCap of 8 because the cap bounds CLAIMS while
// the leak grew with CUMULATIVE failures. The wedge arm has drained its
// victims since #2265 M1 (ArchiveReasonWedge); the plain-lapse arms
// (the reconciler's rc1 reclaim and the DeposeTask requeue) must hold
// the same parity: the deposed session archives with reason
// claim_deposed, the census guard protecting a session that holds a
// live claim elsewhere, and the pod-side fleet-release loop (60s,
// idempotent, full-set-every-pass) drains the child. The charter
// delivery failure that starts the cycle ("unexpected EOF" into a
// saturated container) stays a warn — the LEAK is what the pins kill.

// TestPin_2265_ReclaimArchivesDeposedSession — the rc1 wall-clock lapse
// arm (the storm's main driver): a workerless lapse requeues the row
// (failure_count=1, attempts untouched — today's contract, re-asserted)
// AND archives the deposed session claim_deposed so the release leg
// actually fires.
func (s *BoardSuite) TestPin_2265_ReclaimArchivesDeposedSession() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	s.seedTask(e, "orphan", nil, false)

	rec := &archiveRecorder{}
	svc := s.fleetSvc(s.spawner.Spawn, rec.Archive)
	recon := board.NewReconciler(s.pool, s.cfg,
		board.WithWorkerSpawner(s.spawner.Spawn),
		board.WithWorkerAborter(s.aborter.Abort),
		board.WithSessionArchiver(rec.Archive),
		board.WithPRDriftSource(s.drift),
		board.WithPendingInputSource(s.pending),
		board.WithFailpoint(s.fps.fp),
	)

	c, err := svc.ClaimNext(ctx, "worker", ws)
	s.Require().NoError(err)
	s.Require().NotNil(c.Task)
	deposed := "sess-" + c.ShortID

	// The worker never attests (the charter-delivery-failure shape —
	// "pi event stream: unexpected EOF"): the lease lapses.
	_, err = s.pool.Exec(ctx,
		`UPDATE tasks SET lease_expires_at=now()-interval '1 second' WHERE id=$1`, c.TaskID)
	s.Require().NoError(err)

	_, err = recon.Sweep(ctx)
	s.Require().NoError(err)

	// The pre-existing reclaim contract holds: requeued behind the
	// #1813 overlay, the attempt kept for the next claim.
	var stage string
	var failures, attempts int
	s.Require().NoError(s.pool.QueryRow(ctx,
		`SELECT stage, failure_count, attempts FROM tasks WHERE id=$1`, c.TaskID).
		Scan(&stage, &failures, &attempts))
	s.Equal(board.StageBacklog, stage, "the lapsed claim requeued")
	s.Equal(1, failures, "the lapse counted once")
	s.Equal(1, attempts, "attempts untouched — the increment belongs to the next claim")

	// THE FIX: the deposed session drains (claim_deposed) — without it
	// the child leaks past the reclaim and the fleet grows per cycle.
	s.Contains(rec.sessions(), deposed,
		"the rc1 lapse arm must archive the deposed session")
	var reasons []string
	for _, call := range rec.calls {
		if call.session == deposed {
			reasons = append(reasons, call.reason)
		}
	}
	s.Contains(reasons, board.ArchiveReasonDeposed,
		"the archive reason names the deposal (the operator's why)")

	// The audit trail: exactly one session_archive event for the episode
	// (the deterministic id — a re-sweep writes no duplicate).
	s.Equal(1, s.countBoardEvents(p.ID, "session_archive"))
}

// TestPin_2265_DeposeArchivesDeposedSession — the DeposeTask requeue
// arm (the manager-facing twin): same leak, same parity, asserted
// against the manual lever the incident's operator actually pulls.
func (s *BoardSuite) TestPin_2265_DeposeArchivesDeposedSession() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	t := s.seedTask(e, "deposed-orphan", nil, false)

	msg := &fakeMessenger{}
	lives := &fakeLiveness{}
	rec := &archiveRecorder{}
	svc := board.NewService(s.pool, s.cfg,
		board.WithWorkerSpawner(s.spawner.Spawn),
		board.WithWorkerAborter(s.aborter.Abort),
		board.WithWorkerMessenger(msg.Deliver),
		board.WithSessionArchiver(rec.Archive),
		board.WithFailpoint(s.fps.fp),
		board.WithRoleDirectory(personaRoleDirectory()),
		board.WithLivenessSource(lives),
	)

	c, err := svc.ClaimNext(ctx, "worker-"+ws, ws)
	s.Require().NoError(err)
	s.Require().NotNil(c.Task)
	s.Require().False(c.Escalated, "test expected a grant, got escalation")
	deposed := "sess-" + c.ShortID

	s.expireLease(t.ID)
	lives.set(deposed, board.AssigneeObservation{Observed: true, Exists: false})

	_, err = svc.DeposeTask(ctx, s.agentManager(ws, "orchestrator-depose"), "", t.ShortID, deposePtr(), "req-depose-1")
	s.Require().NoError(err)

	// THE FIX: the manual lever drains the child too.
	s.Contains(rec.sessions(), deposed,
		"the DeposeTask requeue must archive the deposed session")
	var reasons []string
	for _, call := range rec.calls {
		if call.session == deposed {
			reasons = append(reasons, call.reason)
		}
	}
	s.Contains(reasons, board.ArchiveReasonDeposed)

	// One audit event: the archive id is per-episode deterministic.
	s.Equal(1, s.countBoardEvents(p.ID, "session_archive"))
}

// --- PIN 2: workspace admission + the project slot gate ----------------

// TestPin_2265_WorkspaceAdmission_CapsTheFleet — the armed arm, three
// assertions of one layered mechanism (the 2026-12-13 slot-gate ruling):
//
//	(1) the PROJECT GATE binds — a single project stops dead at its
//	    worker_slots (the 3rd claim quietly no-grants; red under the
//	    #2265 preference downgrade this ruling supersedes);
//	(2) the WORKSPACE cap binds when project slots don't — with slots
//	    lifted above the fleet cap (4 + 4), two projects' interleaved
//	    claims fill the fleet to exactly 8 and the 9th quietly no-gants
//	    (user 32, global 64: neither can explain a stop at 8);
//	(3) a terminal transition frees the slot — the next claim grants.
func (s *BoardSuite) TestPin_2265_WorkspaceAdmission_CapsTheFleet() {
	ctx := context.Background()

	// (1) the project gate binds: one project, slots=2, the 3rd claim
	// quietly no-grants (the row stays ready; the #1747 quiet-gate class).
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	for i := 0; i < 4; i++ {
		s.seedTask(e, fmt.Sprintf("wall%d", i), nil, false)
	}
	svc := s.fleetSvc(s.spawner.Spawn, nil)
	for i := 0; i < 2; i++ {
		c, err := svc.ClaimNext(ctx, "worker", ws)
		s.Require().NoError(err)
		s.Require().NotNil(c.Task)
		s.Equal(p.ID, c.ProjectID, "claim %d: the single project's own grant", i+1)
	}
	s.Equal(2, s.spawner.count(), "the project filled its configured 2 slots")
	_, err := svc.ClaimNext(ctx, "worker", ws)
	s.Require().ErrorIs(err, board.ErrNoCandidate,
		"the 3rd claim no-grants — the project gate is a claim-time wall (ruling 2026-12-13)")

	// (2) the workspace cap binds when project slots don't: fresh
	// workspace, slots=4 per project (ABOVE the fleet cap of 8), user/
	// global caps lifted so ONLY the workspace cap can stop the fleet.
	ws2 := s.seedWorkspace()
	pa := s.seedProject(ws2, 4)
	pb := s.seedProject(ws2, 4)
	ea := s.seedEpic(pa, board.EpicActive)
	eb := s.seedEpic(pb, board.EpicActive)
	for i := 0; i < 5; i++ {
		s.seedTask(ea, fmt.Sprintf("a%d", i), nil, false)
		s.seedTask(eb, fmt.Sprintf("b%d", i), nil, false)
	}
	cfg := s.cfg
	cfg.UserClaimCap = 32 // lifted: the user cap must not explain the stop at 8
	cfg.GlobalClaimCap = 64
	fleet := board.NewService(s.pool, cfg,
		board.WithWorkerSpawner(s.spawner.Spawn),
		board.WithWorkerAborter(s.aborter.Abort),
		board.WithPRDriftSource(s.drift),
		board.WithPendingInputSource(s.pending),
		board.WithFailpoint(s.fps.fp),
	)
	base := s.spawner.count()
	byProject := map[string]int{}
	var last *board.Claim
	for i := 0; i < 8; i++ {
		c, err := fleet.ClaimNext(ctx, "worker", ws2)
		s.Require().NoError(err)
		s.Require().NotNil(c.Task)
		byProject[c.ProjectID]++
		last = c
	}
	s.Equal(base+8, s.spawner.count(), "the fleet is exactly at the workspace cap")
	s.GreaterOrEqual(byProject[pa.ID], 2, "project A ran to its slots=4 (the DRR interleave)")
	s.GreaterOrEqual(byProject[pb.ID], 2, "project B ran to its slots=4 (the DRR interleave)")

	// The 9th claim quietly no-gants (never an error; rows stay ready):
	// with user 11<32 and global 11<64, ONLY the workspace fleet cap
	// answers the stop.
	_, err = fleet.ClaimNext(ctx, "worker", ws2)
	s.Require().ErrorIs(err, board.ErrNoCandidate)

	// (3) a terminal transition frees the slot: the next claim grants
	// (the freed-slot re-drive — doneCascade pokes, the sweep re-drives;
	// the claim here is the same arbiter both would call).
	s.doneFromProgress(fleet, ws2, last.TaskID, last.ClaimToken, last.ShortID)
	c, err := fleet.ClaimNext(ctx, "worker", ws2)
	s.Require().NoError(err)
	s.Require().NotNil(c.Task)
	s.Equal(base+9, s.spawner.count(), "the freed slot re-drove the next spawn")
}

// TestPin_2265_WorkspaceAdmission_SeveredUnbounded — the born-red arm,
// rewritten under the 2026-12-13 slot-gate ruling: with the WORKSPACE
// cap severed (set absurdly high — the fleet predicate can never bind,
// the pre-#2265 arithmetic), the per-project gate STILL binds: two
// projects × slots=1 each stop at exactly one live story claim per
// project (2 total; the rest quietly no-grant). The walls are
// independent: either cap alone stops the fleet.
func (s *BoardSuite) TestPin_2265_WorkspaceAdmission_SeveredUnbounded() {
	ws := s.seedWorkspace()
	pa := s.seedProject(ws, 1)
	pb := s.seedProject(ws, 1)
	ea := s.seedEpic(pa, board.EpicActive)
	eb := s.seedEpic(pb, board.EpicActive)
	for i := 0; i < 5; i++ {
		s.seedTask(ea, fmt.Sprintf("a%d", i), nil, false)
		s.seedTask(eb, fmt.Sprintf("b%d", i), nil, false)
	}

	// The severed shape: the cap cannot bind (set absurdly high — the
	// fleet predicate can never bind, the pre-#2265 wiring's arithmetic).
	// The sibling caps ride at the global default's ceiling (64) so the
	// only limit under test is the PROJECT gate — each project stops at
	// its own worker_slots.
	cfg := s.cfg
	cfg.UserClaimCap = 64
	cfg.GlobalClaimCap = 64
	cfg.WorkerCap = 1 << 30
	svc := board.NewService(s.pool, cfg,
		board.WithWorkerSpawner(s.spawner.Spawn),
		board.WithWorkerAborter(s.aborter.Abort),
		board.WithPRDriftSource(s.drift),
		board.WithPendingInputSource(s.pending),
		board.WithFailpoint(s.fps.fp),
	)

	// 10 claim attempts (5 per project, each project's slots=1): only 2
	// grant — one per project; the rest quietly no-grant at their own
	// project's dial (the born-red arm: red under the preference
	// downgrade, which let all 10 grant with the cap severed).
	granted := 0
	for i := 0; i < 10; i++ {
		c, err := svc.ClaimNext(context.Background(), "worker", ws)
		if err == board.ErrNoCandidate {
			break
		}
		s.Require().NoError(err)
		s.Require().NotNil(c.Task)
		granted++
	}
	s.Equal(2, granted, "severed fleet cap: each project stops at its own slots=1 — the walls are independent")
	s.Equal(2, s.spawner.count(), "one spawn per granted claim — no storm past either wall")
}

// --- PIN 3: memory guard ------------------------------------------------------

// captureWarn swaps the default slog logger for one that records Warn
// lines into a buffer (the never-silent rule's pin: the deferral is a
// Warn, observable in the logs). Restored on cleanup.
func (s *BoardSuite) captureWarn(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &buf
}

// memoryStarvedSample is the reporter's below-floor verdict: available
// 2 GiB of an 8 GiB limit, floor 8 GiB (the absolute default), latched.
func memoryStarvedSample() board.PressureSample {
	return board.PressureSample{
		SpawnDefer:    true,
		MemAvailBytes: 2 << 30,
		MemLimitBytes: 8 << 30,
		MemFloorBytes: 8 << 30,
	}
}

// TestPin_2265_MemoryGuard_DefersMintNeverRejects — the armed arm: a
// workspace below the spawn-admission floor mints NOTHING (ClaimNext
// quietly no-gants; the manual lever refuses LOUD with the guard's
// reason), the row stays backlog, attempts unchanged, zero
// spawn_failed events — and the deferral is LOGGED (never silent).
// The retry: the moment the sample clears, the same row mints on the
// next drive.
func (s *BoardSuite) TestPin_2265_MemoryGuard_DefersMintNeverRejects() {
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	task := s.seedTask(e, "starved", nil, false)
	ctx := context.Background()

	svc := s.fleetSvc(s.spawner.Spawn, nil)
	buf := s.captureWarn(s.T())

	// The starved sample pushes over the existing seam (the 30s loop's
	// shape, in-memory).
	s.Require().NoError(svc.ReportResourcePressure(ctx, ws, memoryStarvedSample()))

	// The engine's claim path defers: no grant, no error, no spawn.
	_, err := svc.ClaimNext(ctx, "worker", ws)
	s.Require().ErrorIs(err, board.ErrNoCandidate)
	s.Equal(0, s.spawner.count(), "the memory guard deferred the spawn — nothing minted into the starved pod")

	// NEVER a rejection: the row stays backlog-ready, attempts unburned.
	row := s.reloadTask(task.ID)
	s.Equal(board.StageBacklog, row.Stage)
	s.Equal(0, row.Attempts)
	s.Equal(0, s.countBoardEvents(p.ID, "spawn_failed"), "zero spawn_failed events across the deferral episode")

	// The deferral is logged (the charter's hard rule — silent
	// deferral is a bug): one Warn carrying the numbers.
	s.Require().Contains(buf.String(), "spawn admission", "the deferral decision is a Warn line, never silent")
	s.Require().Contains(buf.String(), "memory guard", "the reason names the guard")
	s.Require().Contains(buf.String(), task.ID, "the log names the task")

	// The manual lever refuses LOUD (TaskStart's 409 arm) with the
	// guard's reason — the task still stays ready.
	buf.Reset()
	_, err = svc.TaskStart(ctx, s.owner(), task.ID, "", "")
	s.Require().Error(err)
	var guard *board.GuardError
	s.Require().ErrorAs(err, &guard)
	s.Equal(board.GuardBackpressure, guard.Code)
	s.Require().Contains(err.Error(), "memory guard", "the loud refusal carries the guard's reason")
	s.Require().Contains(buf.String(), "spawn admission", "the manual deferral is logged too")
	s.Equal(board.StageBacklog, s.reloadTask(task.ID).Stage, "the story was never rejected — still backlog-ready")

	// The retry: the sample clears (reporter-side hysteresis answered)
	// and the very next drive mints — FIFO order, no penalty.
	s.Require().NoError(svc.ReportResourcePressure(ctx, ws, board.PressureSample{
		SpawnDefer: false, MemAvailBytes: 7 << 30, MemLimitBytes: 8 << 30, MemFloorBytes: 8 << 30,
	}))
	c, err := svc.ClaimNext(ctx, "worker", ws)
	s.Require().NoError(err)
	s.Require().NotNil(c.Task)
	s.Equal(task.ID, c.TaskID, "the deferred row mints on the next drive after the floor clears")
	s.Equal(1, s.reloadTask(task.ID).Attempts, "the mint — not the deferral — burned the attempt")
}

// TestPin_2265_MemoryGuard_PersonaMintDeferred — the reviewer mint is
// a mint site too: a starved pod does not mint reviewer claims. The
// →in_review transition proceeds (today's no-persona shape), the row
// sits in_review unclaimed, and the re-mint happens when admission
// clears.
func (s *BoardSuite) TestPin_2265_MemoryGuard_PersonaMintDeferred() {
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	s.seedTask(e, "review-defer", nil, false)
	ctx := context.Background()

	svc := board.NewService(s.pool, s.cfg,
		board.WithWorkerSpawner(s.spawner.Spawn),
		board.WithWorkerAborter(s.aborter.Abort),
		board.WithRoleDirectory(personaRoleDirectory()),
		board.WithPRDriftSource(s.drift),
		board.WithPendingInputSource(s.pending),
		board.WithFailpoint(s.fps.fp),
	)
	// The flipped code default fires the reviewer persona on →in_review
	// (the persona suite's TestPersona_FlippedDefault… shape): clear the
	// harness's isolation seed so "no config anywhere" is literally
	// true for this project's owner.
	_, err := s.pool.Exec(ctx, `DELETE FROM board_config_defaults WHERE user_id=$1`, testUser)
	s.Require().NoError(err)

	// The implementer claim FIRST (admission open — the mint's own
	// attempt burns below), THEN the starved sample: the guard's mint
	// site from here on is the persona mint.
	c, err := svc.ClaimNext(ctx, "worker", ws)
	s.Require().NoError(err)
	s.Require().NotNil(c.Task)

	buf := s.captureWarn(s.T())
	// The starved sample pushes over the existing seam (the 30s loop's
	// shape, in-memory).
	s.Require().NoError(svc.ReportResourcePressure(ctx, ws, memoryStarvedSample()))
	_, err = svc.MoveStage(ctx, s.agent("worker", c.ClaimToken), c.TaskID, "", board.StageInReview, "https://evidence.example/"+c.ShortID, "")
	s.Require().NoError(err)
	s.Require().Contains(buf.String(), "spawn admission", "the persona-mint deferral is logged, never silent")

	row := s.reloadTask(c.TaskID)
	s.Equal(board.StageInReview, row.Stage, "the forward transition proceeded — the row sits in_review")
	s.Equal("", row.ClaimToken, "UNCLAIMED: the reviewer mint was deferred (today's no-persona shape)")
	s.Equal(1, s.spawner.count(), "no reviewer spawn into the starved pod")

	// Admission clears: the reconciler's unclaimed-in_review re-mint
	// pass converges the reviewer claim on the next sweep.
	s.Require().NoError(svc.ReportResourcePressure(ctx, ws, board.PressureSample{SpawnDefer: false}))
	recon := board.NewReconciler(s.pool, s.cfg,
		board.WithWorkerSpawner(s.spawner.Spawn),
		board.WithWorkerAborter(s.aborter.Abort),
		board.WithRoleDirectory(personaRoleDirectory()),
		board.WithPRDriftSource(s.drift),
		board.WithPendingInputSource(s.pending),
		board.WithFailpoint(s.fps.fp),
	)
	_, err = recon.Sweep(ctx)
	s.Require().NoError(err)
	row = s.reloadTask(c.TaskID)
	s.Equal(board.StageInReview, row.Stage)
	s.Require().NotEqual("", row.ClaimToken, "the re-mint pass claimed the reviewer once admission cleared")
	s.Equal(2, s.spawner.count(), "the reviewer spawned post-clear")
}

// TestPin_2265_MemoryGuard_SeveredSpawnsIntoExhaustion — the born-red
// arm: with the guard's verdict absent from the sample (today's
// #1747-only shape — CPU/memory/disk fractions, no spawn verdict), the
// engine mints into the SAME starved pod: 2 GiB available, floor never
// consulted, one more worker spawned. This is the exhaustion path the
// guard exists to close.
func (s *BoardSuite) TestPin_2265_MemoryGuard_SeveredSpawnsIntoExhaustion() {
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	task := s.seedTask(e, "exhaust", nil, false)
	ctx := context.Background()

	svc := s.fleetSvc(s.spawner.Spawn, nil)
	// The pre-#2265 sample: pressure fractions only, memory NOT
	// latched (0.25 utilization — far from the 0.90 pressure mark),
	// no SpawnDefer verdict. The pod is starved for ADMISSION (2 GiB
	// available) but nothing in the sample says so.
	s.Require().NoError(svc.ReportResourcePressure(ctx, ws, board.PressureSample{
		MemRate: 0.25, MemAvailBytes: 2 << 30, MemLimitBytes: 8 << 30,
	}))

	c, err := svc.ClaimNext(ctx, "worker", ws)
	// Severed guard: the mint proceeds into the starved pod — the
	// exhaustion the armed arm above refuses.
	s.Require().NoError(err)
	s.Require().NotNil(c.Task)
	s.Equal(task.ID, c.TaskID)
	s.Equal(1, s.spawner.count(), "spawned into 2 GiB available — the unguarded exhaustion path")
	s.Equal(1, s.reloadTask(task.ID).Attempts, "the attempt burned on the unguarded mint")
}

// --- shared helpers -----------------------------------------------------------

func (s *BoardSuite) countBoardEvents(projectID, action string) int {
	var n int
	err := s.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM board_events WHERE project_id=$1 AND action=$2`, projectID, action).Scan(&n)
	s.Require().NoError(err)
	return n
}
