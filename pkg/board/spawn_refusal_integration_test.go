// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package board_test

// spawn_refusal_integration_test.go — the story-surface half of the
// no-silent-fallback contract (tsk-cloven-loggia-thirsts, the
// 2026-12-13 incident): a spawn the pod's model pre-flight REFUSED
// (board.SpawnRefusedError — the model leg does not route) leaves the
// typed refusal ON THE STORY — the wait_reason names the config defect
// (the unresolvable id / the catalog) and the failed-fire event
// classifies the episode spawn_refused with the refusal payload —
// instead of the claim sitting quietly through lease-quiet/nudge
// cycles until the failure terminus (the incident's burn). The claim
// still sits (the ladder owns convergence — a refusal never revokes a
// claim), and the next mint clears the dress (episode state, migration
// 000060).
//
// PG harness (TEST_DATABASE_URL; skips without it) — BoardSuite.

import (
	"context"
	"errors"

	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/agentd"
	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// TestSpawnRefusal_DressesStoryWaitReason — the core pin: the typed
// refusal dresses the story's wait_reason and types the failed-fire
// event; the claim stays live (the ladder owns convergence).
func (s *BoardSuite) TestSpawnRefusal_DressesStoryWaitReason() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	t := s.seedTask(e, "spawn-refused", nil, false)

	msg := &fakeMessenger{}
	s.svc = s.new2124Service(msg, nil, nil, nil)
	s.spawner.failWith(&board.SpawnRefusedError{
		Code:   agentd.ErrorCodeModelUnresolved,
		Detail: `model source "opencode-relay/big-pickle" does not resolve against the rendered provider set`,
	})
	defer s.spawner.failWith(nil)

	c, err := s.svc.ClaimNext(ctx, "worker-"+ws, ws)
	s.Require().NoError(err)
	require.Equal(s.T(), t.ID, c.TaskID)
	require.False(s.T(), c.Escalated, "the grant stands — a refusal never revokes the claim")

	// The story carries the typed refusal: the wait_reason names the
	// code and the pod's detail verbatim (the operator surface).
	var waitReason string
	require.NoError(s.T(), s.pool.QueryRow(ctx,
		`SELECT wait_reason FROM tasks WHERE id=$1`, t.ID).Scan(&waitReason))
	require.Contains(s.T(), waitReason, "spawn_refused ("+agentd.ErrorCodeModelUnresolved+")")
	require.Contains(s.T(), waitReason, "opencode-relay/big-pickle")

	// The failed-fire event classifies the episode as a REFUSAL (a
	// config defect, not a boot death).
	evts := s.spawnFailedEvents(t.ID)
	require.Len(s.T(), evts, 1, "exactly one failed-fire event per claim episode")
	evt := evts[0]
	require.EqualValues(s.T(), board.SpawnReasonRefused, evt.Payload["reason"])
	require.EqualValues(s.T(), agentd.ErrorCodeModelUnresolved, evt.Payload["refusal_code"])
	require.Contains(s.T(), evt.Payload["refusal_detail"], "opencode-relay/big-pickle")

	// The claim sits in_progress with its token — the record, never a
	// state change (the ladder still owns convergence).
	row := s.rawTask(t.ID)
	require.Equal(s.T(), board.StageInProgress, row.Stage)
	require.False(s.T(), row.PendingInput,
		"a refusal is not a user-wait — the ladder must keep converging the row")
	require.Nil(s.T(), row.Assignee, "no session was minted — nothing to stamp")

	// The dress survives until the NEXT mint (episode state): re-mint
	// the row the way the ladder's lapse leaves it (backlog, tokenless —
	// the fixture shape the lapse re-feed produces) and claim again. The
	// mint (engine.go's claim SQL) clears the dress — a fresh episode
	// starts clean, the heal path after the operator fixes the model.
	tag, err := s.pool.Exec(ctx,
		`UPDATE tasks SET stage='backlog', claim_token=NULL, assignee_session=NULL,
			stage_entered_at=now(), lease_expires_at=NULL WHERE id=$1`, t.ID)
	require.NoError(s.T(), err)
	require.EqualValues(s.T(), 1, tag.RowsAffected(), "the fixture row reset to the lapse shape")
	s.spawner.failWith(nil)
	c2, err := s.svc.ClaimNext(ctx, "worker-"+ws, ws)
	s.Require().NoError(err)
	require.Equal(s.T(), t.ID, c2.TaskID)
	var cleared *string
	require.NoError(s.T(), s.pool.QueryRow(ctx,
		`SELECT wait_reason FROM tasks WHERE id=$1`, t.ID).Scan(&cleared))
	require.Nil(s.T(), cleared, "every mint clears wait_reason — episode state (NULL after the mint)")
}

// TestSpawnRefusal_PlainSpawnErrorKeepsLegacyShape — the
// classification is the typed refusal ONLY: an ordinary spawn error
// (the 429-at-boot class) keeps the legacy spawn_error event and does
// NOT dress the wait_reason (the refusal surface is for config
// defects, not outages).
func (s *BoardSuite) TestSpawnRefusal_PlainSpawnErrorKeepsLegacyShape() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	t := s.seedTask(e, "spawn-plain-error", nil, false)

	msg := &fakeMessenger{}
	s.svc = s.new2124Service(msg, nil, nil, nil)
	s.spawner.failWith(errors.New(`APIError 429: "No deployments available for selected model"`))
	defer s.spawner.failWith(nil)

	c, err := s.svc.ClaimNext(ctx, "worker-"+ws, ws)
	s.Require().NoError(err)
	require.Equal(s.T(), t.ID, c.TaskID)

	var waitReason *string
	require.NoError(s.T(), s.pool.QueryRow(ctx,
		`SELECT wait_reason FROM tasks WHERE id=$1`, t.ID).Scan(&waitReason))
	require.Nil(s.T(), waitReason, "a plain spawn error never dresses the wait_reason")

	evts := s.spawnFailedEvents(t.ID)
	require.Len(s.T(), evts, 1)
	require.EqualValues(s.T(), board.SpawnReasonError, evts[0].Payload["reason"],
		"the 429 class keeps the spawn_error classification")
}
