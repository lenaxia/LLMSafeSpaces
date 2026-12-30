// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

// admitctl_parity_0082_integration_test.go — design 0082 S2's acceptance
// "decision parity with legacy at the live cap 12 on a recorded corpus,
// except the listed differences" (§7, §11). The corpus is a snapshot of
// the live board (testdata/admission_parity_corpus_2026-12-30.json). The
// replay seeds each corpus state twice — once per policy, with identical
// deterministic ids — drains every workspace through ClaimNext, and
// requires the two decision sequences to be identical.
//
// The listed differences (design §7 "flat … not today's behavior, by
// design") are exactly the shapes the §8.2 pins exercise: the owner-lock
// races (§1.3.1-2), the eviction order/census/victim (§1.3.4-5, MF-C/E),
// the bounded continuations (M4/M5), the gated park exits (M3/M7/M8), the
// fairness belt (agent task_start), the deleted-workspace exclusion. The
// corpus states contain none of them; the replay asserts that they are
// absent (no eviction ran, no class other than admitted was minted).

package board_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

type parityTask struct {
	ID           string `json:"id"`
	Epic         string `json:"epic"`
	Stage        string `json:"stage"`
	PendingInput bool   `json:"pending_input"`
	Paused       bool   `json:"paused"`
	Blocked      bool   `json:"blocked"`
	Attempts     int    `json:"attempts"`
	CreatedAt    string `json:"created_at"`
}

type parityProject struct {
	ShortID     string        `json:"short_id"`
	Workspace   string        `json:"workspace"`
	WorkerSlots int           `json:"worker_slots"`
	Paused      bool          `json:"paused"`
	Tasks       *[]parityTask `json:"tasks"`
}

type parityCorpus struct {
	OwnerClaimCap int             `json:"owner_claim_cap"`
	Projects      []parityProject `json:"projects"`
}

func detID(kind, key string) string {
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte("0082-parity:"+kind+":"+key)).String()
}

// paritySynthesized fills the project the agent read could not see (the
// incident's second workspace, aacdc929: 1 seat held, ready work waiting).
func paritySynthesized() []parityTask {
	return []parityTask{
		{ID: "tsk-synth-held-one", Epic: "synthepc", Stage: board.StageInProgress, Attempts: 1, CreatedAt: "2026-12-29T01:00:00Z"},
		{ID: "tsk-synth-ready-one", Epic: "synthepc", Stage: board.StageBacklog, CreatedAt: "2026-12-29T02:00:00Z"},
		{ID: "tsk-synth-ready-two", Epic: "synthepc", Stage: board.StageBacklog, CreatedAt: "2026-12-29T03:00:00Z"},
		{ID: "tsk-synth-ready-three", Epic: "synthepc", Stage: board.StageBacklog, CreatedAt: "2026-12-29T04:00:00Z"},
	}
}

// seedParityState seeds one corpus state. release frees the first n live
// seats (oldest created first, moved to done); fill adds n extra live
// seats in a filler project so the owner level binds at the live cap.
func (s *BoardSuite) seedParityState(c parityCorpus, release, fill int) []string {
	ctx := context.Background()
	exec := func(q string, args ...any) {
		_, err := s.pool.Exec(ctx, q, args...)
		s.Require().NoError(err, q)
	}
	wsSet := map[string]bool{}
	for _, p := range c.Projects {
		wsSet[p.Workspace] = true
	}
	wsSet["fillerws"] = true
	var wss []string
	for w := range wsSet {
		wss = append(wss, w)
	}
	sort.Strings(wss)
	for _, w := range wss {
		exec(`INSERT INTO workspaces (id, user_id, name, namespace, created_at, updated_at)
			VALUES ($1, $2, $3, 'default', now(), now()) ON CONFLICT (id) DO NOTHING`, detID("ws", w), testUser, "ws-"+w)
	}
	projects := append([]parityProject{}, c.Projects...)
	filler := make([]parityTask, 0, fill)
	for i := 0; i < fill; i++ {
		filler = append(filler, parityTask{ID: fmt.Sprintf("tsk-filler-seat-holds-%d", i+2), Epic: "fillerep", Stage: board.StageInProgress,
			Attempts: 1, CreatedAt: "2026-12-26T00:00:00Z"})
	}
	projects = append(projects, parityProject{ShortID: "prj-filler-seat-holds", Workspace: "fillerws", WorkerSlots: 16, Tasks: &filler})

	// Live seats across the corpus, oldest first: the release order.
	type seat struct{ id, created string }
	var seats []seat
	for _, p := range projects {
		ts := p.Tasks
		if ts == nil {
			syn := paritySynthesized()
			ts = &syn
		}
		for _, t := range *ts {
			if t.Stage == board.StageInProgress && !t.PendingInput && !t.Paused && !strings.HasPrefix(t.ID, "tsk-filler") {
				seats = append(seats, seat{t.ID, t.CreatedAt})
			}
		}
	}
	sort.Slice(seats, func(i, j int) bool { return seats[i].created < seats[j].created })
	released := map[string]bool{}
	for i := 0; i < release && i < len(seats); i++ {
		released[seats[i].id] = true
	}

	epicsDone := map[string]bool{}
	for _, p := range projects {
		pid := detID("prj", p.ShortID)
		exec(`INSERT INTO projects (id, short_id, user_id, name, target_workspace_id, worker_slots, status, paused)
			VALUES ($1, $2, $3, $4, $5, $6, 'active', $7)`, pid, p.ShortID, testUser, p.ShortID, detID("ws", p.Workspace), p.WorkerSlots, p.Paused)
		ts := p.Tasks
		if ts == nil {
			syn := paritySynthesized()
			ts = &syn
		}
		for _, t := range *ts {
			eid := detID("epc", p.ShortID+"/"+t.Epic)
			if !epicsDone[eid] {
				epicsDone[eid] = true
				exec(`INSERT INTO epics (id, project_id, short_id, title, project_name, status)
					VALUES ($1, $2, $3, $4, $5, 'active')`, eid, pid, "epc-"+eid[:8], t.Epic, p.ShortID)
			}
			stage := t.Stage
			if released[t.ID] {
				stage = board.StageDone
			}
			var token, assignee, lease any
			if stage == board.StageInProgress {
				token, assignee, lease = detID("tok", t.ID), "sess-"+t.ID, time.Now().Add(time.Hour)
			}
			var origin any
			if t.PendingInput {
				origin = board.PendingOriginWorker
			}
			created, err := time.Parse(time.RFC3339Nano, t.CreatedAt)
			s.Require().NoError(err)
			exec(`INSERT INTO tasks (id, project_id, epic_id, short_id, title, project_name, epic_name, stage,
					pending_input, pending_origin, paused, is_blocked, attempts, created_at, stage_entered_at,
					claim_token, assignee_session, lease_expires_at, last_progress_at, claim_admission, continuation_credit)
				VALUES ($1, $2, $3, $4, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $13, $14, $15, $16, now(),
					CASE WHEN $14::uuid IS NULL THEN NULL ELSE 'admitted' END, $14::uuid IS NOT NULL)`,
				detID("tsk", t.ID), pid, eid, t.ID, p.ShortID, t.Epic, stage, t.PendingInput, origin, t.Paused, t.Blocked,
				t.Attempts, created, token, assignee, lease)
		}
	}
	out := make([]string, 0, len(wss))
	for _, w := range wss {
		out = append(out, detID("ws", w))
	}
	return out
}

// drainDecisions drains every workspace through ClaimNext and returns
// the decision sequence ("<ws>:<task short id>" / "<ws>:escalated:<id>").
func (s *BoardSuite) drainDecisions(wss []string) []string {
	ctx := context.Background()
	var seq []string
	for _, ws := range wss {
		for i := 0; i < 32; i++ {
			c, err := s.svc.ClaimNext(ctx, "parity", ws)
			if errors.Is(err, board.ErrNoCandidate) {
				seq = append(seq, ws[:8]+":none")
				break
			}
			s.Require().NoError(err)
			if c.Escalated {
				seq = append(seq, ws[:8]+":escalated:"+c.TaskID[:8])
				continue
			}
			seq = append(seq, ws[:8]+":"+c.ShortID)
		}
	}
	return seq
}

func (s *BoardSuite) TestAdmit0082_ParityAtLiveCap12() {
	raw, err := os.ReadFile("testdata/admission_parity_corpus_2026-12-30.json")
	s.Require().NoError(err)
	var c parityCorpus
	s.Require().NoError(json.Unmarshal(raw, &c))
	s.Require().Equal(12, c.OwnerClaimCap)

	type state struct{ release, fill int }
	states := []state{}
	for _, rel := range []int{0, 1, 2, 4, 7, 10} {
		for _, fill := range []int{0, 2, 3, 4, 6} {
			states = append(states, state{rel, fill})
		}
	}
	s.keepCfg0082()
	compared, decisions := 0, 0
	for _, st := range states {
		seqs := map[board.AdmissionPolicy][]string{}
		for _, pol := range []board.AdmissionPolicy{board.AdmissionPolicyLegacy, board.AdmissionPolicyFlat} {
			s.SetupTest()
			s.cfg.UserClaimCap = c.OwnerClaimCap
			s.cfg.LeaseDuration = time.Hour
			s.cfg.WorkerCap = 25
			s.buildService()
			s.setPolicy(pol)
			wss := s.seedParityState(c, st.release, st.fill)
			seqs[pol] = s.drainDecisions(wss)
			var other, evictions int
			s.Require().NoError(s.pool.QueryRow(context.Background(), `
				SELECT count(*) FILTER (WHERE claim_admission IS NOT NULL AND claim_admission <> 'admitted'),
				       (SELECT count(*) FROM board_events WHERE action='reclaim' AND payload->>'reason'='quota_eviction')
				FROM tasks`).Scan(&other, &evictions))
			s.Zero(other, "no listed difference arises in the corpus: every mint is admitted")
			s.Zero(evictions, "no listed difference arises in the corpus: no eviction")
		}
		s.Equal(seqs[board.AdmissionPolicyLegacy], seqs[board.AdmissionPolicyFlat],
			"decision parity at the live cap 12 (release=%d fill=%d)", st.release, st.fill)
		compared++
		decisions += len(seqs[board.AdmissionPolicyLegacy])
	}
	s.T().Logf("parity: %d corpus states, %d decisions each policy, identical", compared, decisions)
}
