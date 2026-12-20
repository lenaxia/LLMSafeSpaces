// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package board_test

// spawn_fire_scan_resolution_integration_test.go — the 2026-12-20
// pickup-starvation storm's verdict-class pins, engine side. The storm:
// the spawn-death scan minted 64 spawn_failed events in 30 hours —
// many on PHRASE-form assignees (the session_index.short_id identity,
// never a session_id row) that the unresolved death consult read as
// "provably gone", while the workers' turns ran and streamed (the live
// proof: ses_d6f790ad's index row held 112 messages against its
// zero_turn_evidence verdict). The pins:
//
//	resolution      the scan consults the RAW id (phrase→raw resolved
//	                before either consult — the redispatchBounce
//	                parity); a phrase-form assignee whose registry row
//	                is live and turned never fires.
//	unknown         a consult that cannot answer skips the row — never
//	                a verdict from an unreachable consult (the
//	                production adapters answer unknown for an absent
//	                row; that mapping is pinned in api/internal/app).
//	true-positives  the REAL evidence classes survive: a zero-turn
//	                consult on the raw id fires zero_turn_evidence; a
//	                scripted gone fires session_record_gone — and both
//	                payloads carry the consulted id (the verdict's own
//	                reachability audit).

import (
	"context"
	"errors"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// errScanConsultBlip is the unknown posture the production adapters
// answer for an unreachable consult (the adapters pin the mapping; the
// scan's contract under it is pinned here).
var errScanConsultBlip = errors.New("consult blip: unknown")

// newScanService builds a service with the scan's seams installed (the
// shared suite service has none — its nil-seam behavior is pinned in
// the 2124 suite).
func (s *BoardSuite) newScanService(death board.AssigneeDeathSource, turns board.TurnEvidenceSource) *board.Service {
	opts := []board.Option{board.WithWorkerSpawner(s.spawner.Spawn)}
	if death != nil {
		opts = append(opts, board.WithDeathSource(death))
	}
	if turns != nil {
		opts = append(opts, board.WithTurnEvidenceSource(turns))
	}
	return board.NewService(s.pool, s.cfg, opts...)
}

// scanRecon builds the reconciler with the same seams (the sweep leg's
// consults ride the reconciler's own seam set).
func (s *BoardSuite) scanRecon(death board.AssigneeDeathSource, turns board.TurnEvidenceSource) *board.Reconciler {
	opts := []board.Option{
		board.WithPRDriftSource(s.drift),
		board.WithPendingInputSource(s.pending),
	}
	if death != nil {
		opts = append(opts, board.WithDeathSource(death))
	}
	if turns != nil {
		opts = append(opts, board.WithTurnEvidenceSource(turns))
	}
	return board.NewReconciler(s.pool, s.cfg, opts...)
}

// agePastScanGrace rewinds the claim mint past the DeadClaimGrace bound
// (the 2124 recipe — the scan only consults past the grace).
func (s *BoardSuite) agePastScanGrace(taskID string) {
	_, err := s.pool.Exec(context.Background(),
		`UPDATE tasks SET stage_entered_at = now() - interval '1 hour' WHERE id=$1`, taskID)
	s.Require().NoError(err)
}

// The resolution pin: a phrase-form assignee whose registry row is LIVE
// and TURNED (message_count 2) must reach the consults as its RAW id —
// the death consult on the raw id, the phrase itself never consulted —
// and mint NOTHING. Born-RED: the unresolved scan consulted the phrase,
// the production death adapter's absent-row arm answered gone for it,
// and a live worker was declared record-gone mid-turn.
func (s *BoardSuite) TestSpawnFireScan_PhraseAssigneeResolvesBeforeConsults() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	t := s.seedTask(e, "scan-phrase-resolve", nil, false)

	phrase := "quiet-harbor-resolves"
	raw := "ses_scan_phrase_raw_1"
	_, err := s.pool.Exec(ctx,
		`INSERT INTO session_index (workspace_id, session_id, short_id, message_count)
		 VALUES ($1::uuid, $2, $3, 2)`, ws, raw, phrase)
	s.Require().NoError(err)
	s.T().Cleanup(func() {
		_, _ = s.pool.Exec(context.Background(),
			`DELETE FROM session_index WHERE workspace_id=$1::uuid AND session_id=$2`, ws, raw)
	})

	death := &fakeDeath{} // zero scripting: record-present (alive)
	turns := &fakeTurnSource{counts: map[string]int{raw: 2}}
	s.svc = s.newScanService(death, turns)
	c := s.claimOrFail(ws)
	s.Require().Equal(t.ID, c.TaskID)

	// The row HOLDS the phrase (the storm's stored shape — the live
	// 0.44.3 indictment, #1850/#1816).
	_, err = s.pool.Exec(ctx, `UPDATE tasks SET assignee_session=$2 WHERE id=$1`, t.ID, phrase)
	s.Require().NoError(err)
	s.agePastScanGrace(t.ID)

	res, err := s.scanRecon(death, turns).Sweep(ctx)
	s.Require().NoError(err)
	s.Require().Equal(0, res.FailedSpawns, "a live, turned, phrase-resolved session never fires")

	evts := s.spawnFailedEvents(t.ID)
	s.Require().Len(evts, 0, "no failed-fire verdict for a session the consults can actually reach")
	s.Require().GreaterOrEqual(death.askedFor(raw), 1, "the death consult ran on the RAW id")
	s.Require().Equal(0, death.askedFor(phrase), "the phrase itself was never consulted (the storm's false-gone shape)")
}

// The unknown pin: a consult that cannot answer skips the row — no
// verdict, no event. Both legs: the death consult unknown (the
// production adapter's absent-row answer) and the evidence consult
// unknown. Born-green for the skip path itself; load-bearing after the
// adapter correction turned "absent" into "unknown" at the seams.
func (s *BoardSuite) TestSpawnFireScan_UnreachableConsultSkipsNeverFires() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	t := s.seedTask(e, "scan-unknown-skip", nil, false)

	death := &fakeDeath{}
	turns := &fakeTurnSource{counts: map[string]int{}}
	s.svc = s.newScanService(death, turns)
	c := s.claimOrFail(ws)
	s.Require().Equal(t.ID, c.TaskID)
	assignee := *s.rawTask(t.ID).Assignee

	// Leg 1: the death consult cannot answer → skip (never death).
	death.failWith(errScanConsultBlip)
	s.agePastScanGrace(t.ID)
	res, err := s.scanRecon(death, turns).Sweep(ctx)
	s.Require().NoError(err)
	s.Require().Equal(0, res.FailedSpawns, "an unknown death consult is never a verdict")
	s.Require().Len(s.spawnFailedEvents(t.ID), 0)

	// Leg 2: the death consult answers alive, the evidence consult
	// cannot answer → skip (never zero).
	death.failWith(nil)
	turns.err = errScanConsultBlip
	res, err = s.scanRecon(death, turns).Sweep(ctx)
	s.Require().NoError(err)
	s.Require().Equal(0, res.FailedSpawns, "an unknown evidence consult is never a zero-turn verdict")
	s.Require().Len(s.spawnFailedEvents(t.ID), 0)
	s.Require().GreaterOrEqual(death.askedFor(assignee), 1, "the death consult ran (the skip is post-consult, not pre-consult)")
	_ = assignee
}

// The true-positive guard: the REAL evidence classes survive the
// correction. (a) A zero-turn answer on the consulted raw id — the
// indexed-but-quiet shape — fires zero_turn_evidence with the
// consulted id in the payload. (b) A scripted gone fires
// session_record_gone. The storm fix must never neuter the guard's
// reason to exist.
func (s *BoardSuite) TestSpawnFireScan_TruePositivesSurvive() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)

	// (a) zero turns on the raw id.
	t := s.seedTask(e, "scan-zero-true", nil, false)
	death := &fakeDeath{}
	turns := &fakeTurnSource{counts: map[string]int{}}
	s.svc = s.newScanService(death, turns)
	c := s.claimOrFail(ws)
	s.Require().Equal(t.ID, c.TaskID)
	assignee := *s.rawTask(t.ID).Assignee
	turns.counts[assignee] = 0 // present-and-quiet (the adapter's PRESENT-row shape)
	s.agePastScanGrace(t.ID)

	res, err := s.scanRecon(death, turns).Sweep(ctx)
	s.Require().NoError(err)
	s.Require().Equal(1, res.FailedSpawns, "the zero-turn true positive fires")
	evts := s.spawnFailedEvents(t.ID)
	s.Require().Len(evts, 1)
	s.Require().Equal("zero_turn_evidence", evts[0].Payload["reason"])
	s.Require().Equal(assignee, evts[0].Payload["consulted_id"],
		"the verdict carries the id the consults actually ran on")

	// (b) record gone.
	t2 := s.seedTask(e, "scan-gone-true", nil, false)
	death2 := &fakeDeath{}
	turns2 := &fakeTurnSource{counts: map[string]int{}}
	s.svc = s.newScanService(death2, turns2)
	c2 := s.claimOrFail(ws)
	s.Require().Equal(t2.ID, c2.TaskID)
	assignee2 := *s.rawTask(t2.ID).Assignee
	death2.setGone(assignee2, true)
	s.agePastScanGrace(t2.ID)

	res, err = s.scanRecon(death2, turns2).Sweep(ctx)
	s.Require().NoError(err)
	s.Require().Equal(1, res.FailedSpawns, "the record-gone true positive fires")
	evts2 := s.spawnFailedEvents(t2.ID)
	s.Require().Len(evts2, 1)
	s.Require().Equal("session_record_gone", evts2[0].Payload["reason"])
}
