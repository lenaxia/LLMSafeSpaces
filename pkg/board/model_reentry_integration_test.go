// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package board_test

// model_reentry_integration_test.go — the #2307 APPLICATION lane's
// born-red pins for the re-entry arms' pkg/board consumption (design
// 0077 §5.2, the R4 claim amendment): the bounce re-dispatch applies
// the story's model to the ORIGINAL implementer's session BEFORE the
// re-delivery (a switch failure falls back to the fresh-worker spawn —
// the delivery-failure fallback's existing shape), and the
// pending-input RESUME applies it BEFORE the lease re-arm on the SAME
// held session (a switch failure skips the resume — the row stays
// parked and the ladder re-drives). The app concrete's contract (read
// → compare → switch/no-op/error) is pinned in
// api/internal/app/board_worker_comms_model_test.go; these pins hold
// the ORDER and the CONSUMPTION.

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// modelSwitchCapture records the switcher's consults IN ORDER against
// the delivery log (one shared sequence — the pre-step must precede
// the delivery) and can be armed to fail.
type modelSwitchCapture struct {
	mu     sync.Mutex
	events []string // "switch ws|session|task" / "deliver session" — in order
	fail   bool
}

func (c *modelSwitchCapture) SwitchBeforeDelivery(_ context.Context, workspaceID, sessionID, taskRef string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, "switch "+workspaceID+"|"+sessionID+"|"+taskRef)
	if c.fail {
		return errors.New("model switch: act refused")
	}
	return nil
}

func (c *modelSwitchCapture) record(event string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, event)
}

// TestRedispatch_ModelSwitchFiresBeforeRedelivery: the bounce consults
// the model switcher BEFORE the re-delivery, with the ORIGINAL
// implementer's RAW session ref and the task ref (§5.2's exact
// placement). Born-red pre-fix: no consult happens.
func (s *BoardSuite) TestRedispatch_ModelSwitchFiresBeforeRedelivery() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	task := s.seedTask(e, "bounce-model-1", nil, false)

	spawner := &windowSpawner{}
	capture := &modelSwitchCapture{}
	svc := board.NewService(s.pool, s.cfg,
		board.WithWorkerSpawner(spawner.Spawn),
		board.WithBounceRedispatcher(func(_ context.Context, sessionID, _, _ string) error {
			capture.record("deliver " + sessionID)
			return nil
		}),
		board.WithModelSwitcher(capture.SwitchBeforeDelivery),
		board.WithTurnEvidenceSource(turnsEvidence{turns: 3}),
		board.WithRoleDirectory(personaRoleDirectory()),
	)
	s.setStagePersonas(svc, p, map[string]board.PersonaConfig{"in_review": {RoleID: "reviewer"}})
	implementer, reviewerToken := s.armRearmWindow1959(svc, spawner, task, ws)
	// The arming phase spawns through the SAME windowSpawner (the lapsed
	// reviewer's re-arm) — the clean-switch assertion is the DELTA, never
	// an absolute count.
	spawnsBefore := len(spawner.claims)

	_, v, err := svc.RecordVerdict(ctx, s.agent("reviewer-session", reviewerToken), "", task.ShortID, board.VerdictInput{
		Verdict: board.VerdictFail, Reviewer: "rev-model-1",
		Findings: []board.VerdictFinding{{Severity: board.SeverityMajor, Pointer: "criterion 0: no evidence"}},
	}, "")
	s.Require().NoError(err)
	s.Require().True(v.Applied)
	s.reclaimRequeued(svc, ws, task)

	events := capture.events
	s.Require().GreaterOrEqual(len(events), 2, "the switch consult and the delivery both ran: %v", events)
	s.Require().Equal("switch "+ws+"|"+implementer+"|"+task.ShortID, events[0],
		"the switch consult runs FIRST with the raw implementer + the task ref: %v", events)
	s.Require().Equal("deliver "+implementer, events[1],
		"the re-delivery follows the switch (the model must precede the re-entry turn): %v", events)
	s.Require().Len(spawner.claims, spawnsBefore, "a clean switch never falls back — no fresh spawn fires")
}

// TestRedispatch_ModelSwitchFailureFallsBackToFreshSpawn (§9 pin 11's
// fallback arm): a switch failure NEVER delivers to the mismatched
// session — the bounce falls back to the fresh-worker spawn arm (the
// story's model is the contract; a silent mismatch is what R4 kills).
// Born-red pre-fix: the delivery fires with no consult at all.
func (s *BoardSuite) TestRedispatch_ModelSwitchFailureFallsBackToFreshSpawn() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	task := s.seedTask(e, "bounce-model-2", nil, false)

	spawner := &windowSpawner{}
	capture := &modelSwitchCapture{fail: true}
	svc := board.NewService(s.pool, s.cfg,
		board.WithWorkerSpawner(spawner.Spawn),
		board.WithBounceRedispatcher(func(_ context.Context, sessionID, _, _ string) error {
			capture.record("deliver " + sessionID)
			return nil
		}),
		board.WithModelSwitcher(capture.SwitchBeforeDelivery),
		board.WithTurnEvidenceSource(turnsEvidence{turns: 3}),
		board.WithRoleDirectory(personaRoleDirectory()),
	)
	s.setStagePersonas(svc, p, map[string]board.PersonaConfig{"in_review": {RoleID: "reviewer"}})
	_, reviewerToken := s.armRearmWindow1959(svc, spawner, task, ws)
	spawnsBefore := len(spawner.claims)

	_, v, err := svc.RecordVerdict(ctx, s.agent("reviewer-session", reviewerToken), "", task.ShortID, board.VerdictInput{
		Verdict: board.VerdictFail, Reviewer: "rev-model-2",
		Findings: []board.VerdictFinding{{Severity: board.SeverityMajor, Pointer: "criterion 0: no evidence"}},
	}, "")
	s.Require().NoError(err)
	s.Require().True(v.Applied)
	s.reclaimRequeued(svc, ws, task)

	delivered := 0
	switched := 0
	for _, ev := range capture.events {
		switch {
		case len(ev) > 7 && ev[:7] == "switch ":
			switched++
		case len(ev) > 8 && ev[:8] == "deliver ":
			delivered++
		}
	}
	s.Require().Equal(1, switched, "the switch consult ran (and failed)")
	s.Require().Equal(0, delivered, "a failed switch NEVER delivers to the mismatched session")
	s.Require().Len(spawner.claims, spawnsBefore+1,
		"the failed switch falls back to the FRESH-worker spawn arm (the story's model is the contract)")
}

// TestRedispatch_ResolveFailureFallsBackToFreshSpawn (the round-0
// review's finding 3, the BoardSuite arm): the resolve-failure class
// errors up through the SAME seam verdict — the bounce falls back to
// the fresh-worker spawn and NEVER delivers (the app concrete's
// SwitchBeforeDelivery surfaces the resolve error before any read or
// Act — pinned app-side by TestReentry_ResolveFailureErrorsUp; at the
// pkg/board seam the failure is deliberately indistinguishable from a
// switch failure: ONE fallback, whatever the arm that failed).
func (s *BoardSuite) TestRedispatch_ResolveFailureFallsBackToFreshSpawn() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	task := s.seedTask(e, "bounce-model-3", nil, false)

	spawner := &windowSpawner{}
	capture := &modelSwitchCapture{fail: true}
	svc := board.NewService(s.pool, s.cfg,
		board.WithWorkerSpawner(spawner.Spawn),
		board.WithBounceRedispatcher(func(_ context.Context, sessionID, _, _ string) error {
			capture.record("deliver " + sessionID)
			return nil
		}),
		board.WithModelSwitcher(capture.SwitchBeforeDelivery),
		board.WithTurnEvidenceSource(turnsEvidence{turns: 3}),
		board.WithRoleDirectory(personaRoleDirectory()),
	)
	s.setStagePersonas(svc, p, map[string]board.PersonaConfig{"in_review": {RoleID: "reviewer"}})
	_, reviewerToken := s.armRearmWindow1959(svc, spawner, task, ws)
	spawnsBefore := len(spawner.claims)

	_, v, err := svc.RecordVerdict(ctx, s.agent("reviewer-session", reviewerToken), "", task.ShortID, board.VerdictInput{
		Verdict: board.VerdictFail, Reviewer: "rev-model-3",
		Findings: []board.VerdictFinding{{Severity: board.SeverityMajor, Pointer: "criterion 0: no evidence"}},
	}, "")
	s.Require().NoError(err)
	s.Require().True(v.Applied)
	s.reclaimRequeued(svc, ws, task)

	delivered := 0
	for _, ev := range capture.events {
		if len(ev) > 8 && ev[:8] == "deliver " {
			delivered++
		}
	}
	s.Require().Equal(0, delivered, "a resolve failure NEVER delivers — the story's model is the contract")
	s.Require().Len(spawner.claims, spawnsBefore+1, "the resolve failure takes the FRESH-worker spawn fallback")
}

// TestResume_ModelSwitchFailureSkipsRearm: the pending-input RESUME
// consults the switcher BEFORE the lease re-arm on the SAME held
// session; a failure skips the resume (the row stays parked, the
// ladder re-drives) — never a mismatched-session re-arm. Born-red
// pre-fix: the resume re-arms with no consult.
func (s *BoardSuite) TestResume_ModelSwitchFailureSkipsRearm() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	task := s.seedTask(e, "resume-model-1", nil, false)

	// Stage the row exactly where the coupling's resume half looks: a
	// worker-origin park on a held session with a live lease.
	_, err := s.pool.Exec(ctx, `
		UPDATE tasks SET stage='in_progress', assignee_session='ses-held-1',
			lease_expires_at=now()+interval '1 hour',
			pending_input=true, pending_origin='worker', wait_on='user',
			wait_reason='worker session holds: 1 unanswered permission ask'
		WHERE id=$1`, task.ID)
	s.Require().NoError(err)

	// The ask RESOLVED (the coupling's resume predicate) and the budget
	// is fresh (no presence rows — not exhausted).
	s.pending.set("ses-held-1", false)

	for _, tc := range []struct {
		name       string
		fail       bool
		wantResume int
	}{
		{"clean switch resumes", false, 1},
		{"failed switch skips the resume", true, 0},
	} {
		s.T().Run(tc.name, func(t *testing.T) {
			// Reset the park (the failing case's prior pass left it).
			_, err := s.pool.Exec(ctx, `
				UPDATE tasks SET pending_input=true, pending_origin='worker', wait_on='user',
					wait_reason='worker session holds: 1 unanswered permission ask'
				WHERE id=$1`, task.ID)
			require.NoError(t, err)

			capture := &modelSwitchCapture{fail: tc.fail}
			recon := board.NewReconciler(s.pool, s.cfg,
				board.WithWorkerSpawner(func(context.Context, *board.Claim) (string, error) { return "", nil }),
				board.WithPendingInputSource(s.pending),
				board.WithModelSwitcher(capture.SwitchBeforeDelivery),
			)
			res, err := recon.Sweep(ctx)
			require.NoError(t, err)
			require.Equal(t, tc.wantResume, res.Resumes, "%s: the resume count matches the switch verdict", tc.name)
			consulted := false
			for _, ev := range capture.events {
				if len(ev) > 7 && ev[:7] == "switch " {
					consulted = true
					require.Equal(t, "switch "+ws+"|ses-held-1|"+task.ID, ev,
						"the resume consults the switcher with the held session + the task id")
				}
			}
			require.True(t, consulted, "the resume consults the model switcher before re-arming")
			row := s.rawTask(task.ID) //nolint:contextcheck // the suite helper owns its read context (pre-existing harness shape)
			if tc.fail {
				require.True(t, row.PendingInput, "a failed switch leaves the row parked (the ladder re-drives)")
			} else {
				require.False(t, row.PendingInput, "a clean switch resumes: the flag clears")
			}
		})
	}
}
