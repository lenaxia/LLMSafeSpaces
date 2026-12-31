// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

// admitctl_share_0082_integration_test.go — design 0082 §8.2's
// PostgreSQL pins for story S3 (weighted fair-share floors and the seat
// handoff, the `hierarchical` policy). The numbering is the design doc's.
// Each pin is born red: run it under main's decision maker (legacy) or
// under S2's flat pick (BOARD_0082_S3_POLICY=legacy|flat) and it fails on
// the drive-mechanics handoff §1.2 describes; under hierarchical it is
// green.

package board_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// s3Policy is the policy the S3 pins run under: hierarchical, or the
// red-demonstration override.
func s3Policy() board.AdmissionPolicy {
	if v := os.Getenv("BOARD_0082_S3_POLICY"); v != "" {
		return board.AdmissionPolicy(v)
	}
	return board.AdmissionPolicyHierarchical
}

// hier0082 is flat0082 under the S3 pins' policy.
func (s *BoardSuite) hier0082(userCap, workerCap int) {
	s.flat0082(userCap, workerCap)
	s.setPolicy(s3Policy())
}

// setVFT skews S2's min-vft pick toward the low-vft epics: the shape in
// which a flat drive hands every freed seat back to the same place.
func (s *BoardSuite) setVFT(e *board.Epic, vft int) {
	_, err := s.pool.Exec(context.Background(), `UPDATE epics SET vft = $1 WHERE id = $2`, vft, e.ID)
	s.Require().NoError(err)
}

// releaseSeat ends one live claim (the story completes): a seat-release
// site. The caller then pokes the releasing project, as the release
// sites do (stage.go's →done poke).
func (s *BoardSuite) releaseSeat(taskID string) {
	_, err := s.pool.Exec(context.Background(), `
		UPDATE tasks SET stage='done', claim_token=NULL, assignee_session=NULL, lease_expires_at=NULL,
		  claim_admission=NULL, stage_entered_at=now()
		WHERE id=$1`, taskID)
	s.Require().NoError(err)
}

func (s *BoardSuite) liveClaim(taskID string) bool {
	var ok bool
	s.Require().NoError(s.pool.QueryRow(context.Background(), `
		SELECT stage='in_progress' AND claim_token IS NOT NULL FROM tasks WHERE id=$1`, taskID).Scan(&ok))
	return ok
}

// §8.2.1 (the S3 half) — the incident replay at owner cap 8: W1 holds 7
// with a new 1-slot project P_new (0 held, one ready release-blocker), W2
// holds 1 with 1 ready. Freeing seats admits per §4.4.6: the first freed
// seat (in W1) goes to W2, the next freed seat in W1 goes to P_new. Red on
// main: the release poke drives the releasing workspace only, and W1's
// old project re-takes both seats. (The reserve half — the human
// task_start admitting at once — is S4a's.)
func (s *BoardSuite) TestAdmit0082_01_IncidentReplayFairShareHandoff() {
	s.hier0082(8, 25)
	ctx := context.Background()
	w1, w2 := s.seedWorkspace(), s.seedWorkspace()
	pOld, pNew, pW2 := s.seedProject(w1, 10), s.seedProject(w1, 1), s.seedProject(w2, 4)
	eOld, eNew, eW2 := s.seedEpic(pOld, board.EpicActive), s.seedEpic(pNew, board.EpicActive), s.seedEpic(pW2, board.EpicActive)
	for _, e := range []*board.Epic{eOld, eNew, eW2} {
		s.wideQuantum(e)
	}
	s.setVFT(eOld, 0)
	s.setVFT(eNew, 100)
	s.setVFT(eW2, 100)
	var held []*board.Task
	for i := 0; i < 7; i++ {
		t := s.seedTask(eOld, fmt.Sprintf("w1-held-%d", i), nil, false)
		s.stampSeat(t, board.StageInProgress, 60-i)
		held = append(held, t)
	}
	for i := 0; i < 3; i++ {
		s.seedTask(eOld, fmt.Sprintf("w1-ready-%d", i), nil, false)
	}
	blocker := s.seedTask(eNew, "tsk-insular-teapot-tasks", nil, false)
	s.stampSeat(s.seedTask(eW2, "w2-held", nil, false), board.StageInProgress, 30)
	w2Ready := s.seedTask(eW2, "tsk-valued-echo-blooms", nil, false)
	s.Require().Equal(8, s.ownerSeats())

	// First freed seat, in W1: W2 is furthest below its share (1/2
	// against W1's 6/6).
	s.releaseSeat(held[0].ID)
	_, err := s.svc.DriveProject(ctx, pOld.ID)
	s.Require().NoError(err)
	s.True(s.liveClaim(w2Ready.ID), "the first freed seat goes to W2 (furthest below its share), not back to the releasing workspace")
	s.False(s.liveClaim(blocker.ID))
	s.Equal(8, s.ownerSeats())

	// Next freed seat in W1: W1 at 5/6, W2 at 2/2 → W1; inside W1 the
	// zero-holding P_new takes its floor seat.
	s.releaseSeat(held[1].ID)
	_, err = s.svc.DriveProject(ctx, pOld.ID)
	s.Require().NoError(err)
	s.True(s.liveClaim(blocker.ID), "the next freed seat admits the release-blocker in P_new (its project floor)")
	s.Equal(8, s.ownerSeats())

	if s3Policy() == board.AdmissionPolicyHierarchical {
		var n int
		s.Require().NoError(s.pool.QueryRow(ctx, `
			SELECT count(*) FROM board_admission_last
			WHERE (node_kind='owner' AND node_id=$1) OR (node_kind='workspace' AND node_id IN ($2,$3))
			   OR (node_kind='project' AND node_id IN ($4,$5))`,
			testUser, w1, w2, pNew.ID, pW2.ID).Scan(&n))
		s.Equal(5, n, "every admission stamps last_admitted_at for owner, workspace and project")
	}
}

// §8.2.7 — the floor: with more active children than seats (owner cap 2,
// three workspaces with endless ready work), a zero-holding workspace
// with ready work is admitted within K − 1 = 2 pick-driven handoffs.
// Red on main (the releasing workspace re-takes every seat) and under
// S2's flat pick (min-vft never reaches the third workspace).
func (s *BoardSuite) TestAdmit0082_07_OversubscribedFloorRoundRobin() {
	s.hier0082(2, 25)
	ctx := context.Background()
	type lane struct {
		ws string
		p  *board.Project
	}
	var lanes []lane
	for i := 0; i < 3; i++ {
		ws := s.seedWorkspace()
		p := s.seedProject(ws, 3)
		e := s.seedEpic(p, board.EpicActive)
		s.wideQuantum(e)
		s.setVFT(e, []int{0, 0, 100}[i])
		for j := 0; j < 12; j++ {
			s.seedTask(e, fmt.Sprintf("ws%d-story-%02d", i, j), nil, false)
		}
		lanes = append(lanes, lane{ws, p})
	}
	const k = 3
	// Fill the two seats through the drive.
	_, err := s.svc.DriveProject(ctx, lanes[0].p.ID)
	s.Require().NoError(err)
	s.Require().Equal(2, s.ownerSeats())

	type seat struct{ id, project string }
	seats := func() []seat {
		rows, err := s.pool.Query(ctx, `
			SELECT t.id::text, t.project_id::text FROM tasks t JOIN projects p ON p.id = t.project_id
			WHERE p.user_id = $1 AND t.stage='in_progress' AND t.claim_token IS NOT NULL
			ORDER BY t.stage_entered_at, t.id`, testUser)
		s.Require().NoError(err)
		defer rows.Close()
		var out []seat
		for rows.Next() {
			var x seat
			s.Require().NoError(rows.Scan(&x.id, &x.project))
			out = append(out, x)
		}
		return out
	}
	waiting := map[string]int{} // project → handoffs spent at zero seats
	var admitted []string
	for h := 0; h < 9; h++ {
		cur := seats()
		s.Require().Len(cur, 2)
		// Release the oldest seat and poke its own project (the release
		// site's poke).
		s.releaseSeat(cur[0].id)
		_, err := s.svc.DriveProject(ctx, cur[0].project)
		s.Require().NoError(err)
		next := seats()
		s.Require().Len(next, 2, "handoff %d: the freed seat is re-filled (work-conserving)", h)
		holding := map[string]bool{}
		for _, x := range next {
			holding[x.project] = true
		}
		newest := next[len(next)-1].project
		admitted = append(admitted, newest)
		for _, l := range lanes {
			if holding[l.p.ID] {
				waiting[l.p.ID] = 0
				continue
			}
			waiting[l.p.ID]++
			s.LessOrEqual(waiting[l.p.ID], k-1,
				"handoff %d: workspace %s held zero seats for %d pick-driven handoffs (bound K−1=%d); admitted sequence %v",
				h, l.ws[:8], waiting[l.p.ID], k-1, admitted)
		}
	}
	served := map[string]bool{}
	for _, p := range admitted {
		served[p] = true
	}
	s.Len(served, 3, "every workspace with ready work is served over the handoffs: %v", admitted)
}

// The `fair_share` waiting reason (design §4.8, S3 scope): at the owner
// cap, a ready row in W1 (at or over its share) waits on fair share
// naming W2 (below its own); W2's ready row keeps concurrency_limit (the
// next seat is its). Under flat both read concurrency_limit, unchanged.
func (s *BoardSuite) TestAdmit0082_S3_FairShareWaitingReason() {
	ctx := context.Background()
	for _, pol := range []board.AdmissionPolicy{board.AdmissionPolicyHierarchical, board.AdmissionPolicyFlat} {
		s.SetupTest()
		s.flat0082(8, 25)
		s.setPolicy(pol)
		w1, w2 := s.seedWorkspace(), s.seedWorkspace()
		pOld, pW2 := s.seedProject(w1, 10), s.seedProject(w2, 4)
		eOld, eW2 := s.seedEpic(pOld, board.EpicActive), s.seedEpic(pW2, board.EpicActive)
		for i := 0; i < 7; i++ {
			s.stampSeat(s.seedTask(eOld, fmt.Sprintf("w1-held-%d", i), nil, false), board.StageInProgress, 60-i)
		}
		w1Ready := s.seedTask(eOld, "w1-ready", nil, false)
		s.stampSeat(s.seedTask(eW2, "w2-held", nil, false), board.StageInProgress, 30)
		w2Ready := s.seedTask(eW2, "w2-ready", nil, false)
		s.Require().Equal(8, s.ownerSeats())

		r1, err := s.svc.GetTask(ctx, w1Ready.ID, "")
		s.Require().NoError(err)
		r2, err := s.svc.GetTask(ctx, w2Ready.ID, "")
		s.Require().NoError(err)
		s.Equal("concurrency_limit", r2.WaitingOn, "%s: the starved sibling's row waits on the cap alone", pol)
		if pol == board.AdmissionPolicyHierarchical {
			s.Equal(board.WaitingFairShare, r1.WaitingOn)
			s.Contains(r1.WaitingDetail, "per-user claim cap: 8 live claims of cap 8")
			s.Contains(r1.WaitingDetail, "next seat → "+w2[:8])

			// The list path (the badge-poll feed) resolves the fair_share
			// answer once per call, not once per ready row.
			for i := 0; i < 4; i++ {
				s.seedTask(eOld, fmt.Sprintf("w1-ready-more-%d", i), nil, false)
			}
			before := board.FairShareCensusesForTest()
			list, err := s.svc.ListTasks(ctx, pOld.ID, "", "")
			s.Require().NoError(err)
			ready := 0
			for _, t := range list {
				if t.Stage == board.StageBacklog {
					ready++
					s.Equal(board.WaitingFairShare, t.WaitingOn, "list row %s", t.ShortID)
				}
			}
			s.Equal(5, ready)
			s.Equal(int64(1), board.FairShareCensusesForTest()-before, "one owner census per list call")
		} else {
			s.Equal("concurrency_limit", r1.WaitingOn, "flat: no fair_share reason")
		}
	}
}

// The round-robin cursor is stamped at every admission, not only the
// drive's (design §4.4.3): agent task_start, human task_start and the M3
// pending exit each move owner, workspace and project last_admitted_at
// under hierarchical. Under flat no cursor row is written.
func (s *BoardSuite) TestAdmit0082_S3_CursorStampedAtEveryAdmission() {
	ctx := context.Background()
	for _, pol := range []board.AdmissionPolicy{board.AdmissionPolicyHierarchical, board.AdmissionPolicyFlat} {
		s.SetupTest()
		s.flat0082(12, 25)
		s.setPolicy(pol)
		ws := s.seedWorkspace()
		p := s.seedProject(ws, 4)
		e := s.seedEpic(p, board.EpicActive)
		s.wideQuantum(e)
		stamps := func() map[string]time.Time {
			rows, err := s.pool.Query(ctx, `
				SELECT node_kind, last_admitted_at FROM board_admission_last
				WHERE (node_kind='owner' AND node_id=$1) OR (node_kind='workspace' AND node_id=$2)
				   OR (node_kind='project' AND node_id=$3)`, testUser, ws, p.ID)
			s.Require().NoError(err)
			defer rows.Close()
			out := map[string]time.Time{}
			for rows.Next() {
				var k string
				var at time.Time
				s.Require().NoError(rows.Scan(&k, &at))
				out[k] = at
			}
			return out
		}
		advanced := func(prev map[string]time.Time, site string) map[string]time.Time {
			cur := stamps()
			if pol != board.AdmissionPolicyHierarchical {
				s.Empty(cur, "%s under flat writes no cursor", site)
				return cur
			}
			s.Len(cur, 3, "%s stamps owner, workspace and project", site)
			for _, k := range []string{"owner", "workspace", "project"} {
				s.True(cur[k].After(prev[k]), "%s advances the %s cursor (%v → %v)", site, k, prev[k], cur[k])
			}
			return cur
		}

		agentStory := s.seedTask(e, "agent-started", nil, false)
		_, err := s.svc.TaskStart(ctx, s.agent("orchestrator", ""), agentStory.ID, "", "")
		s.Require().NoError(err)
		last := advanced(map[string]time.Time{}, "agent task_start")

		humanStory := s.seedTask(e, "human-started", nil, false)
		_, err = s.svc.TaskStart(ctx, s.owner(), humanStory.ID, "", "")
		s.Require().NoError(err)
		last = advanced(last, "human task_start")

		// M3: a manager park exits to in_progress (the pending exit).
		_, err = s.pool.Exec(ctx, `UPDATE tasks SET pending_input=true, pending_origin='manager', wait_on='user' WHERE id=$1`, humanStory.ID)
		s.Require().NoError(err)
		_, err = s.svc.MoveStage(ctx, s.owner(), humanStory.ID, "", board.StageInProgress, "", "")
		s.Require().NoError(err)
		s.False(s.rawTask(humanStory.ID).PendingInput, "the pending exit cleared the park")
		advanced(last, "M3 pending exit")
	}
}

// The S3 acceptance "a one-workspace owner sees decisions identical to
// flat on single-project corpora": every project of the recorded live
// corpus, seeded ALONE (one owner, one workspace, one project), at a
// range of owner caps and released seats, drains to the identical
// decision sequence under flat and hierarchical.
func (s *BoardSuite) TestAdmit0082_S3_SingleProjectParityWithFlat() {
	raw, err := os.ReadFile("testdata/admission_parity_corpus_2026-12-30.json")
	s.Require().NoError(err)
	var c parityCorpus
	s.Require().NoError(json.Unmarshal(raw, &c))
	s.keepCfg0082()
	compared, decisions := 0, 0
	for _, proj := range c.Projects {
		one := parityCorpus{OwnerClaimCap: c.OwnerClaimCap, Projects: []parityProject{proj}}
		for _, ownerCap := range []int{1, 2, 4, c.OwnerClaimCap} {
			for _, release := range []int{0, 1, 3} {
				seqs := map[board.AdmissionPolicy][]string{}
				for _, pol := range []board.AdmissionPolicy{board.AdmissionPolicyFlat, board.AdmissionPolicyHierarchical} {
					s.SetupTest()
					s.cfg.UserClaimCap = ownerCap
					s.cfg.LeaseDuration = time.Hour
					s.cfg.WorkerCap = 25
					s.buildService()
					s.setPolicy(pol)
					wss := s.seedParityStateSingle(one, release)
					seqs[pol] = s.drainDecisions(wss)
					// The owner-keyed drive too (the release-site path).
					n, err := s.svc.DriveOwner(context.Background(), testUser)
					s.Require().NoError(err)
					seqs[pol] = append(seqs[pol], fmt.Sprintf("drive:%d", n))
				}
				s.Equal(seqs[board.AdmissionPolicyFlat], seqs[board.AdmissionPolicyHierarchical],
					"single-project parity with flat (project=%s cap=%d release=%d)", proj.ShortID, ownerCap, release)
				compared++
				decisions += len(seqs[board.AdmissionPolicyFlat])
			}
		}
	}
	s.T().Logf("single-project parity: %d states, %d decisions each policy, identical", compared, decisions)
}

// seedParityStateSingle seeds one single-project corpus state: the
// project's own workspace only (no filler project), the first release
// live seats moved to done. Returns the workspace ids.
func (s *BoardSuite) seedParityStateSingle(c parityCorpus, release int) []string {
	wss := s.seedParityState(c, release, 0)
	_, err := s.pool.Exec(context.Background(), `DELETE FROM projects WHERE short_id = 'prj-filler-seat-holds'`)
	s.Require().NoError(err)
	out := wss[:0]
	for _, w := range wss {
		if w != detID("ws", "fillerws") {
			out = append(out, w)
		}
	}
	sort.Strings(out)
	return out
}
